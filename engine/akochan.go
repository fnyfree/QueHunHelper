package engine

// engine/akochan.go —— akochan 引擎适配器（P2）
//
// 架构（见 docs/stronger-ai-design.md）：
//   calcAutoAction ──▶ AkochanEngine.Decide(view)
//                        │  ProcManager（常驻子进程，行式 JSON）
//                        │  超时 800ms / 崩溃 → HeuristicEngine 回退
//                        ▼
//   近优随机采样：candidates 中与最高分差 ≤ epsilon 的集合内 softmax(score/tau) 采样
//
// 引擎可执行文件：默认 engine-bin/akochan-wrapper.exe（akochan 的薄包装或 mock）。
// 路径可用环境变量 QH_AKOCHAN_BIN 覆盖；文件不存在时 Decide 走启发式回退，行为与主线一致。

import (
	"math/rand"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const (
	akochanDeadline = 800 * time.Millisecond // 引擎单次决策时限（5s 出牌窗口的安全余量）
	akochanEpsilon  = 0.003                  // 近优等价类：与最优分差 ≤0.3% 内随机
	akochanTau      = 0.15                   // softmax 温度
	akochanMinBest  = 0.20                   // 至少 20% 概率直接取最优（保底强度）
)

// AkochanEngine 子进程引擎（行式 JSON 协议；亦承载 search 等同协议引擎）
type AkochanEngine struct {
	name     string // 引擎名（决定 config.json engines.weights 键与融合话语权归属）
	fallback *HeuristicEngine
	proc     *ProcManager
	rand     *rand.Rand
	deadline time.Duration

	// mu 保护 rand 的采样调用（v3.20 M6）与 deadline 读写：
	// 委员会（EnginePool）可能并发进入 Decide。只包采样段，
	// 不在锁内调 proc.Request（子进程请求本身可并行）。
	mu sync.Mutex
}

// NewAkochanEngine binPath 为空时自动探测（QH_AKOCHAN_BIN 环境变量 → engine-bin/akochan-wrapper.exe）
func NewAkochanEngine(binPath string) *AkochanEngine {
	return newSubprocessEngine("akochan", binPath, "QH_AKOCHAN_BIN", "engine-bin/akochan-wrapper.exe")
}

// NewSearchEngine 搜索型引擎（v3.22：Go 实现，akochan 生态位的同位替代；
// 真 akochan 需 C++ 工具链，本机暂缺，接口已预留可无缝替换）
func NewSearchEngine(binPath string) *AkochanEngine {
	return newSubprocessEngine("search", binPath, "QH_SEARCH_BIN", "engine-bin/search-wrapper.exe")
}

func newSubprocessEngine(name, binPath, envVar, defaultBin string) *AkochanEngine {
	if binPath == "" {
		if v := os.Getenv(envVar); v != "" {
			binPath = v
		} else if _, err := os.Stat(defaultBin); err == nil {
			binPath = defaultBin
		} else if exe, exErr := os.Executable(); exErr == nil {
			alt := filepath.Join(filepath.Dir(exe), defaultBin)
			if _, stErr := os.Stat(alt); stErr == nil {
				binPath = alt
			} else {
				binPath = defaultBin
			}
		} else {
			binPath = defaultBin
		}
	}
	return &AkochanEngine{
		name:     name,
		fallback: NewHeuristicEngine(),
		proc:     NewProcManager(binPath),
		rand:     rand.New(rand.NewSource(time.Now().UnixNano())),
		deadline: akochanDeadline,
	}
}

func (a *AkochanEngine) Name() string { return a.name }
func (a *AkochanEngine) Alive() bool  { return a.proc.Alive() }

func (a *AkochanEngine) SetDeadline(d time.Duration) {
	if d <= 0 {
		return
	}
	a.mu.Lock()
	a.deadline = d
	a.mu.Unlock()
}

func (a *AkochanEngine) getDeadline() time.Duration {
	a.mu.Lock()
	d := a.deadline
	a.mu.Unlock()
	if d <= 0 {
		return akochanDeadline
	}
	return d
}

// Close 终止引擎子进程
func (a *AkochanEngine) Close() { a.proc.Close() }

func (a *AkochanEngine) Decide(view *GameView) (Decision, error) {
	rep, err := a.proc.Request(view, a.getDeadline())
	if err != nil {
		d, ferr := a.fallback.Decide(view)
		if ferr != nil {
			return d, err
		}
		return d, err // 决策用回退结果，错误返回供上层统计引擎不可用
	}
	if len(rep.Candidates) == 0 {
		return rep.Decision, nil
	}
	// 通用近优采样（engine/sample.go）：ε 等价类内 softmax(τ) + 最优锁
	// v3.20 M6：rand.Rand 非并发安全 -> 采样段加锁（不包 proc.Request）
	a.mu.Lock()
	d := sampleNearOptimal(rep.Candidates, a.rand, akochanEpsilon, akochanTau, akochanMinBest)
	a.mu.Unlock()
	return d, nil
}

// DecideCandidates 实现 CandidateProvider 接口：将子进程返回的全量 Top-N 候选分数
// 直接交给 EnginePool 做加权融合，避免单票退化丢失第 2~5 候选的接近度信息。
func (a *AkochanEngine) DecideCandidates(view *GameView) (Decision, []Candidate, error) {
	rep, err := a.proc.Request(view, a.getDeadline())
	if err != nil {
		return Decision{}, nil, err
	}
	if len(rep.Candidates) == 0 {
		// 引擎明确弃权（op_type<=0 或 tile<0）：不合成候选参与融合
		if rep.Decision.OpType <= 0 || rep.Decision.Tile < 0 {
			return rep.Decision, nil, nil
		}
		return rep.Decision, []Candidate{{
			OpType:  rep.Decision.OpType,
			Tile:    rep.Decision.Tile,
			OpIndex: rep.Decision.OpIndex,
			Score:   rep.Decision.Score,
		}}, nil
	}
	cands := make([]Candidate, 0, len(rep.Candidates))
	for _, c := range rep.Candidates {
		if c.OpType <= 0 || c.Tile < 0 {
			continue
		}
		cands = append(cands, Candidate{
			OpType:  c.OpType,
			Tile:    c.Tile,
			OpIndex: c.OpIndex,
			Score:   c.Score,
		})
	}
	return rep.Decision, cands, nil
}

// 近优随机采样实现已抽取到 engine/sample.go（与委员会共用同一套采样逻辑），
// 常量 akochanEpsilon/akochanTau/akochanMinBest 保留在本文件作为 akochan 引擎的默认参数。
