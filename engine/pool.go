package engine

// engine/pool.go —— 多引擎并行牌效委员会（EnginePool）
//
// 架构：
//   calcAutoAction ──▶ EnginePool.DecideDetailed(view)
//                          │  每个成员一个 goroutine 并行计算（子进程引擎互不阻塞）
//                          │  单引擎超时 / panic / error 的成员被剔除，其余进融合
//                          ▼
//                      fuseCandidates（engine/fusion.go 加权融合）
//                          ▼
//                      sampleFused（engine/sample.go 近优随机采样，保留拟人随机性）
//
// 超时护栏：子进程型引擎（AkochanEngine）自身有 800ms deadline，此处 PerEngineTimeout
//（默认 900ms）与 GlobalTimeout（默认 1200ms）是外层护栏，防止个别引擎卡死拖垮整个回合
//（雀魂出牌窗口约 5s，委员会必须在其中留下足够的网络与操作余量）。

import (
	"fmt"
	"math"
	"math/rand"
	"sort"
	"sync"
	"time"
)

const (
	poolDefaultPerEngineTimeout = 900 * time.Millisecond  // 单引擎默认时限
	poolDefaultGlobalTimeout    = 1200 * time.Millisecond // 委员会整体默认时限
)

// PoolConfig 委员会配置（对应 config.json 的 engines 段）
type PoolConfig struct {
	Enabled          bool          // 是否启用委员会（false 时上层不调用，Decide 直接报错兜底）
	GlobalTimeout    time.Duration // 整体时限，<=0 用默认值
	PerEngineTimeout time.Duration // 单引擎时限，<=0 用默认值
	Epsilon          float64       // 近优等价类宽度（与最优融合分差 ≤ε 内随机）
	Tau              float64       // softmax 温度
	BestLock         float64       // 至少 BestLock 概率直接取最优（保底强度）
}

// PoolMember 委员会成员：引擎 + 权重（权重即融合话语权，见 fusion.go）
type PoolMember struct {
	Engine DecisionEngine
	Weight float64
}

// Candidate 引擎候选（引擎可给出多个候选供融合；见 CandidateProvider）
type Candidate struct {
	OpType  int
	Tile    int
	OpIndex int
	Score   float64
}

// CandidateProvider 候选提供者接口：委员会融合优先使用候选集。
// 未实现该接口的引擎：Decide 成功后由池合成单条候选 {decision, score=decision.Score}。
type CandidateProvider interface {
	DecisionEngine
	// DecideCandidates 返回引擎自己的最优决策与完整候选集（供融合）
	DecideCandidates(view *GameView) (Decision, []Candidate, error)
}

// EngineStatus 引擎状态快照（/admin/engines 管理页用）
type EngineStatus struct {
	Name            string  // 引擎名
	Alive           bool    // 最近一次决策时是否存活（无 Alive() 方法时以成败推断）
	LastLatencyMs   int64   // 最近一次决策耗时（毫秒；超时的引擎记录为 0）
	LastError       string  // 最近一次错误（空表示最近一次成功）
	DecisionsServed int64   // 累计成功贡献次数
	Weight          float64 // 融合权重
}

type engineStat struct {
	name            string
	weight          float64
	alive           bool
	lastLatencyMs   int64
	lastError       string
	decisionsServed int64
}

// CommitteeStatus 委员会整体统计快照（/admin/engines 管理页用）
type CommitteeStatus struct {
	DecisionsTotal int64    // 委员会累计决策次数（每次 DecideDetailed 成功计 1）
	LastFused      Decision // 最近一次融合决策（从未决策过时为 OpType=-1 零值标记）
	LastEngines    []string // 最近一次贡献引擎名（已排序）
}

type committeeStat struct {
	decisionsTotal int64
	lastFused      Decision
	lastEngines    []string
	lastPicks      map[string]int
	lastContribs   map[string][]Candidate
}

// EnginePool 多引擎并行委员会。并发安全：Decide 可被游戏循环调用，
// Status/Close/SetEnabled 可被管理页并发调用。
type EnginePool struct {
	mu        sync.RWMutex
	members   []PoolMember
	stats     []*engineStat // 与 members 一一对应
	committee committeeStat // 委员会级统计
	cfg       PoolConfig
	rand      *rand.Rand // 近优采样随机源（测试可注入）
	sampleMu  sync.Mutex // 保护 rand 的采样调用：rand.Rand 非并发安全，DecideDetailed 可能并发进入
}

// NewEnginePool 创建委员会。成员名应全局唯一（融合权重按名字索引）。
func NewEnginePool(cfg PoolConfig, members ...PoolMember) *EnginePool {
	p := &EnginePool{
		members: members,
		cfg:     cfg,
		rand:    rand.New(rand.NewSource(time.Now().UnixNano())),
	}
	for _, m := range members {
		p.stats = append(p.stats, &engineStat{name: m.Engine.Name(), weight: m.Weight})
	}
	return p
}

// SetRand 注入随机源（测试用，保证采样确定性；生产用时间种子）
func (p *EnginePool) SetRand(r *rand.Rand) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.rand = r
}

// Enabled 委员会开关（config.json engines.enabled，管理页 PATCH 可热切换）
func (p *EnginePool) Enabled() bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.cfg.Enabled
}

// SetEnabled 热切换委员会开关。关闭后 Decide 返回错误，上层自动回退启发式。
func (p *EnginePool) SetEnabled(on bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.cfg.Enabled = on
}

// Name 引擎名（委员会整体作为 DecisionEngine 注册时的名字，engine.Use 用）
func (p *EnginePool) Name() string { return "pool" }

// Decide 实现 DecisionEngine：并行 + 融合 + 采样的最终决策。
// 仅当全部引擎失败（超时/panic/error/无候选）时才返回 error。
func (p *EnginePool) Decide(view *GameView) (Decision, error) {
	dec, _, err := p.DecideDetailed(view)
	return dec, err
}

type poolResult struct {
	idx     int
	err     error
	cands   []Candidate
	latency time.Duration
}

// collectCandidates 收集一个引擎的候选集：
// CandidateProvider → DecideCandidates；否则 → Decide 成功后合成单条候选。
func collectCandidates(e DecisionEngine, view *GameView) ([]Candidate, error) {
	if cp, ok := e.(CandidateProvider); ok {
		_, cands, err := cp.DecideCandidates(view)
		return cands, err
	}
	dec, err := e.Decide(view)
	if err != nil {
		return nil, err
	}
	// v3.22：引擎明确弃权（op_type<=0 或 tile<0，如副露后手牌形态不适用）
	// 不合成候选参与融合 —— 旧实现把弃权票当正常票合成，
	// 高权重引擎（search w2.0）的弃权会毒化融合胜者（实测副露后切牌全回退）
	if dec.OpType <= 0 || dec.Tile < 0 {
		return nil, nil
	}
	return []Candidate{{OpType: dec.OpType, Tile: dec.Tile, OpIndex: dec.OpIndex, Score: dec.Score}}, nil
}

// DecideDetailed 委员会决策，额外返回本次成功贡献的引擎名列表（已排序，日志/管理页用）。
func (p *EnginePool) DecideDetailed(view *GameView) (Decision, []string, error) {
	p.mu.RLock()
	members := append([]PoolMember(nil), p.members...)
	cfg := p.cfg
	r := p.rand
	p.mu.RUnlock()

	if view == nil {
		return Decision{}, nil, fmt.Errorf("引擎委员会收到空视图")
	}
	if !cfg.Enabled {
		return Decision{}, nil, fmt.Errorf("引擎委员会未启用")
	}
	if len(members) == 0 {
		return Decision{}, nil, fmt.Errorf("引擎委员会没有成员")
	}
	perTimeout := cfg.PerEngineTimeout
	if perTimeout <= 0 {
		perTimeout = poolDefaultPerEngineTimeout
	}
	globalTimeout := cfg.GlobalTimeout
	if globalTimeout <= 0 {
		globalTimeout = poolDefaultGlobalTimeout
	}

	// 每个成员一个 goroutine 并行计算；带缓冲 channel 收结果，不阻塞慢引擎。
	results := make(chan poolResult, len(members))
	var wg sync.WaitGroup
	for i, m := range members {
		wg.Add(1)
		go func(i int, m PoolMember) {
			defer wg.Done()
			start := time.Now()
			done := make(chan poolResult, 1)
			go func() {
				res := poolResult{idx: i}
				// panic 隔离：单引擎 panic 不得击穿委员会
				defer func() {
					if rec := recover(); rec != nil {
						res.err = fmt.Errorf("引擎 %s panic: %v", m.Engine.Name(), rec)
						done <- res
					}
				}()
				res.cands, res.err = collectCandidates(m.Engine, view)
				done <- res
			}()
			select {
			case res := <-done:
				res.latency = time.Since(start)
				results <- res
			case <-time.After(perTimeout):
				results <- poolResult{idx: i, err: fmt.Errorf("引擎 %s 超时（>%v）", m.Engine.Name(), perTimeout)}
			}
		}(i, m)
	}

	// 收结果：集齐全部成员或整体超时即止。
	// 注：超时成员的内部 goroutine 会继续运行到引擎自己返回（进程内引擎无法强杀），
	// 但 channel 有缓冲、不会阻塞，委员会决策路径不受影响。
	globalTimer := time.NewTimer(globalTimeout)
	defer globalTimer.Stop()

	// okRes 成功贡献（idx = 成员注册序，用于按注册序重建融合输入）
	type okRes struct {
		idx   int
		cands []Candidate
	}
	var oks []okRes
	var engineNames []string
	var errs []string
	seen := make([]bool, len(members))
	received := 0
collectLoop:
	for received < len(members) {
		select {
		case res := <-results:
			received++
			seen[res.idx] = true
			p.recordStat(members[res.idx], res)
			if res.err != nil {
				errs = append(errs, res.err.Error())
				continue
			}
			oks = append(oks, okRes{idx: res.idx, cands: res.cands})
		case <-globalTimer.C:
			for i, m := range members {
				if !seen[i] {
					p.recordStat(m, poolResult{
						idx:     i,
						err:     fmt.Errorf("全局超时（>%v）", globalTimeout),
						latency: globalTimeout,
					})
				}
			}
			break collectLoop
		}
	}
	// 注意：不再在此处同步 wg.Wait()，避免 GlobalTimeout 到期后被慢成员的 PerEngineTimeout 拖延；
	// results 已缓冲 len(members)，各外层 goroutine 将在其各自 perTimeout 内自然退出。

	if len(oks) == 0 {
		msg := "全部引擎失败"
		if len(errs) > 0 {
			msg += "：" + errs[0] + fmt.Sprintf("（共 %d 个错误）", len(errs))
		}
		return Decision{}, engineNames, fmt.Errorf("%s", msg)
	}

	// 按成员注册序重建融合输入：goroutine 完成顺序不确定，
	// 融合的"同分先到"平局裁决必须与调度无关（保证 seeded rand 下决策可复现）。
	sort.Slice(oks, func(i, j int) bool { return oks[i].idx < oks[j].idx })
	var contribs []engineContrib
	picks := make(map[string]int, len(oks))
	contribsMap := make(map[string][]Candidate, len(oks))
	for _, o := range oks {
		ename := members[o.idx].Engine.Name()
		engineNames = append(engineNames, ename)
		contribs = append(contribs, engineContrib{Name: ename, Cands: o.cands})
		if len(o.cands) > 0 {
			picks[ename] = o.cands[0].Tile
			cpCands := make([]Candidate, len(o.cands))
			copy(cpCands, o.cands)
			contribsMap[ename] = cpCands
		}
	}

	// 融合 + 采样
	weights := map[string]float64{}
	for _, m := range members {
		weights[m.Engine.Name()] = m.Weight
	}
	fused := fuseCandidates(contribs, weights)
	cands := fusedToCands(fused)
	if len(cands) == 0 {
		return Decision{}, engineNames, fmt.Errorf("引擎委员会没有可用候选")
	}
	p.sampleMu.Lock()
	opType, tile, opIndex := sampleFused(fused, r, cfg.Epsilon, cfg.Tau, cfg.BestLock)
	p.sampleMu.Unlock()
	score := 0.0
	if tiles := fused.ByOpType[opType]; tiles != nil {
		if ft, ok := tiles[tile]; ok {
			score = ft.Score
		}
	}
	sort.Strings(engineNames)
	// 记录委员会级统计（/admin/engines & 自学习反馈）
	p.mu.Lock()
	p.committee.decisionsTotal++
	p.committee.lastFused = Decision{OpType: opType, Tile: tile, OpIndex: opIndex, Score: score}
	p.committee.lastEngines = append([]string(nil), engineNames...)
	p.committee.lastPicks = picks
	p.committee.lastContribs = contribsMap
	p.mu.Unlock()
	return Decision{OpType: opType, Tile: tile, OpIndex: opIndex, Score: score}, engineNames, nil
}

// LastEnginePicks 返回最近一次委员会决策中各子引擎各自的首选切牌（tile34）
func (p *EnginePool) LastEnginePicks() map[string]int {
	p.mu.RLock()
	defer p.mu.RUnlock()
	out := make(map[string]int, len(p.committee.lastPicks))
	for k, v := range p.committee.lastPicks {
		out[k] = v
	}
	return out
}

// LastEngineContribs 返回最近一次委员会决策中各子引擎提交的完整候选集副本
func (p *EnginePool) LastEngineContribs() map[string][]Candidate {
	p.mu.RLock()
	defer p.mu.RUnlock()
	out := make(map[string][]Candidate, len(p.committee.lastContribs))
	for k, v := range p.committee.lastContribs {
		cp := make([]Candidate, len(v))
		copy(cp, v)
		out[k] = cp
	}
	return out
}

// SetWeights 动态热更新委员会各成员权重（供自学习元权重调优器使用）
func (p *EnginePool) SetWeights(weights map[string]float64) {
	if p == nil || len(weights) == 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for i := range p.members {
		name := p.members[i].Engine.Name()
		if w, ok := weights[name]; ok && w >= 0 && !math.IsNaN(w) && !math.IsInf(w, 0) {
			p.members[i].Weight = w
			if i < len(p.stats) && p.stats[i] != nil {
				p.stats[i].weight = w
			}
		}
	}
}

// recordStat 更新单个引擎的统计（成功/失败、延迟、存活态、服务次数）
func (p *EnginePool) recordStat(m PoolMember, res poolResult) {
	p.mu.Lock()
	defer p.mu.Unlock()
	st := p.stats[res.idx]
	if st == nil {
		return
	}
	if res.err != nil {
		st.lastError = res.err.Error()
		st.lastLatencyMs = 0 // 超时/失败没有有效延迟
		if alive, ok := m.Engine.(interface{ Alive() bool }); ok {
			st.alive = alive.Alive()
		} else {
			st.alive = false
		}
		return
	}
	st.lastError = ""
	st.lastLatencyMs = res.latency.Milliseconds()
	st.decisionsServed++
	st.alive = true
}

// Status 全部引擎状态快照（/admin/engines）
func (p *EnginePool) Status() []EngineStatus {
	p.mu.RLock()
	defer p.mu.RUnlock()
	out := make([]EngineStatus, 0, len(p.stats))
	for _, s := range p.stats {
		out = append(out, EngineStatus{
			Name:            s.name,
			Alive:           s.alive,
			LastLatencyMs:   s.lastLatencyMs,
			LastError:       s.lastError,
			DecisionsServed: s.decisionsServed,
			Weight:          s.weight,
		})
	}
	return out
}

// CommitteeStatus 委员会整体统计快照（/admin/engines）
func (p *EnginePool) CommitteeStatus() CommitteeStatus {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return CommitteeStatus{
		DecisionsTotal: p.committee.decisionsTotal,
		LastFused:      p.committee.lastFused,
		LastEngines:    append([]string(nil), p.committee.lastEngines...),
	}
}

// Close 逐个关闭子进程型引擎（实现 interface{ Close() } 的成员，如 AkochanEngine）。
// 幂等：可重复调用；进程内引擎（heuristic/greedy）无 Close 自然跳过。
func (p *EnginePool) Close() {
	p.mu.RLock()
	members := append([]PoolMember(nil), p.members...)
	p.mu.RUnlock()
	for _, m := range members {
		if c, ok := m.Engine.(interface{ Close() }); ok {
			c.Close()
		}
	}
}
