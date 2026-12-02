package engine

// engine/pool_test.go —— 多引擎委员会并行/超时/融合/统计测试

import (
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeEngine 测试用进程内假引擎（实现 CandidateProvider）
type fakeEngine struct {
	mu      sync.Mutex
	name    string
	cands   []Candidate
	dec     Decision
	err     error
	sleep   time.Duration
	panicOn bool
	calls   int
}

func newFakeEngine(name string, cands []Candidate) *fakeEngine {
	f := &fakeEngine{name: name, cands: cands}
	if len(cands) > 0 {
		f.dec = Decision{OpType: cands[0].OpType, Tile: cands[0].Tile, OpIndex: cands[0].OpIndex, Score: cands[0].Score}
	}
	return f
}

func (f *fakeEngine) Name() string { return f.name }

func (f *fakeEngine) Decide(view *GameView) (Decision, error) {
	f.mu.Lock()
	f.calls++
	f.mu.Unlock()
	if f.sleep > 0 {
		time.Sleep(f.sleep)
	}
	if f.panicOn {
		panic("fake panic")
	}
	if f.err != nil {
		return Decision{}, f.err
	}
	return f.dec, nil
}

func (f *fakeEngine) DecideCandidates(view *GameView) (Decision, []Candidate, error) {
	dec, err := f.Decide(view)
	if err != nil {
		return Decision{}, nil, err
	}
	return dec, f.cands, nil
}

// plainEngine 仅实现 DecisionEngine（走"Decide 合成单候选"路径）
type plainEngine struct {
	dec Decision
}

func (p *plainEngine) Name() string                            { return "plain" }
func (p *plainEngine) Decide(view *GameView) (Decision, error) { return p.dec, nil }

// closeRecorder 仅实现 DecisionEngine + Close，记录 Close 调用
type closeRecorder struct {
	mu     sync.Mutex
	closed bool
}

func (c *closeRecorder) Name() string { return "closer" }
func (c *closeRecorder) Decide(view *GameView) (Decision, error) {
	return Decision{OpType: 0, Tile: -1}, nil
}
func (c *closeRecorder) Close() {
	c.mu.Lock()
	c.closed = true
	c.mu.Unlock()
}

// discardView 构造一个带 type=1 操作的简单视图
func discardView() *GameView {
	return &GameView{
		Hand34:     hand34(0, 1, 1, 1, 2, 1, 13, 1, 14, 1),
		Operations: []Operation{{Type: 1, Index: 0}},
		DrawnTile:  -1,
	}
}

// TestPoolFusionWinner 意见分歧 → 融合分按加权公式，最强权重引擎的候选胜出
func TestPoolFusionWinner(t *testing.T) {
	a := newFakeEngine("a", []Candidate{
		{OpType: 1, Tile: 13, OpIndex: 7, Score: 0.9},
		{OpType: 1, Tile: 14, OpIndex: 8, Score: 0.5},
	})
	b := newFakeEngine("b", []Candidate{
		{OpType: 1, Tile: 13, OpIndex: 1, Score: 0.8},
		{OpType: 1, Tile: 14, OpIndex: 2, Score: 0.7},
	})
	c := newFakeEngine("c", []Candidate{
		{OpType: 1, Tile: 15, OpIndex: 3, Score: 1.0},
	})
	pool := NewEnginePool(PoolConfig{Enabled: true, BestLock: 1.0, Epsilon: 0.003, Tau: 0.15},
		PoolMember{Engine: a, Weight: 2.0},
		PoolMember{Engine: b, Weight: 1.0},
		PoolMember{Engine: c, Weight: 0.5},
	)
	pool.SetRand(rand.New(rand.NewSource(1)))

	dec, engines, err := pool.DecideDetailed(discardView())
	if err != nil {
		t.Fatalf("委员会决策失败: %v", err)
	}
	// fused: 13=3.0, 14≈1.9861, 15=0.5 → 恒取 13（bestLock=1）
	if dec.OpType != 1 || dec.Tile != 13 {
		t.Fatalf("融合应选 tile13，得到 %+v", dec)
	}
	if dec.Score != 3.0 {
		t.Fatalf("融合分 = %v，预期 3.0", dec.Score)
	}
	if dec.OpIndex != 7 {
		t.Fatalf("OpIndex = %d，预期 7（权重最高引擎 a）", dec.OpIndex)
	}
	if strings.Join(engines, ",") != "a,b,c" {
		t.Fatalf("贡献引擎 = %v，预期 [a b c]", engines)
	}

	// 统计：三引擎各服务 1 次、存活
	sts := pool.Status()
	if len(sts) != 3 {
		t.Fatalf("Status 项数 = %d，预期 3", len(sts))
	}
	for _, s := range sts {
		if s.DecisionsServed != 1 {
			t.Fatalf("引擎 %s DecisionsServed = %d，预期 1", s.Name, s.DecisionsServed)
		}
		if !s.Alive || s.LastError != "" {
			t.Fatalf("引擎 %s 状态异常: %+v", s.Name, s)
		}
	}
}

// TestPoolSlowEngineExcluded 慢引擎（3s）被剔除，其余两引擎照常决策
func TestPoolSlowEngineExcluded(t *testing.T) {
	slow := newFakeEngine("slow", []Candidate{{OpType: 1, Tile: 20, Score: 1.0}})
	slow.sleep = 3 * time.Second
	fast1 := newFakeEngine("fast1", []Candidate{{OpType: 1, Tile: 13, Score: 0.9}})
	fast2 := newFakeEngine("fast2", []Candidate{{OpType: 1, Tile: 14, Score: 0.8}})
	pool := NewEnginePool(PoolConfig{
		Enabled:          true,
		PerEngineTimeout: 200 * time.Millisecond,
		GlobalTimeout:    2 * time.Second,
		BestLock:         1.0,
		Epsilon:          0.003,
		Tau:              0.15,
	},
		PoolMember{Engine: slow, Weight: 1.0},
		PoolMember{Engine: fast1, Weight: 1.0},
		PoolMember{Engine: fast2, Weight: 1.0},
	)
	pool.SetRand(rand.New(rand.NewSource(1)))

	start := time.Now()
	dec, engines, err := pool.DecideDetailed(discardView())
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("委员会决策失败: %v", err)
	}
	if elapsed > 1500*time.Millisecond {
		t.Fatalf("决策耗时 %v，慢引擎未被及时剔除", elapsed)
	}
	if dec.Tile != 13 && dec.Tile != 14 {
		t.Fatalf("决策应来自 fast1/fast2，得到 %+v", dec)
	}
	if strings.Join(engines, ",") != "fast1,fast2" {
		t.Fatalf("贡献引擎 = %v，预期 [fast1 fast2]（slow 被剔除）", engines)
	}
	for _, s := range pool.Status() {
		if s.Name == "slow" {
			if !strings.Contains(s.LastError, "超时") {
				t.Fatalf("slow 引擎错误 = %q，应包含超时", s.LastError)
			}
			if s.DecisionsServed != 0 {
				t.Fatalf("slow 引擎不应计入服务次数")
			}
		}
	}
}

// TestPoolAllEnginesFail 全部引擎失败 → Decide 返回 error
func TestPoolAllEnginesFail(t *testing.T) {
	a := newFakeEngine("a", nil)
	a.err = fmt.Errorf("a 挂了")
	b := newFakeEngine("b", nil)
	b.err = fmt.Errorf("b 挂了")
	pool := NewEnginePool(PoolConfig{Enabled: true},
		PoolMember{Engine: a, Weight: 1.0},
		PoolMember{Engine: b, Weight: 1.0},
	)
	if _, err := pool.Decide(discardView()); err == nil {
		t.Fatal("全部引擎失败应返回 error")
	} else if !strings.Contains(err.Error(), "全部引擎失败") {
		t.Fatalf("错误信息 = %v，应包含 全部引擎失败", err)
	}
}

// TestPoolPanicIsolated 单引擎 panic 被隔离，其余引擎照常融合
func TestPoolPanicIsolated(t *testing.T) {
	bad := newFakeEngine("bad", []Candidate{{OpType: 1, Tile: 20, Score: 1.0}})
	bad.panicOn = true
	good := newFakeEngine("good", []Candidate{{OpType: 1, Tile: 13, Score: 0.9}})
	pool := NewEnginePool(PoolConfig{Enabled: true, BestLock: 1.0, Epsilon: 0.003, Tau: 0.15},
		PoolMember{Engine: bad, Weight: 1.0},
		PoolMember{Engine: good, Weight: 1.0},
	)
	pool.SetRand(rand.New(rand.NewSource(1)))
	dec, engines, err := pool.DecideDetailed(discardView())
	if err != nil {
		t.Fatalf("panic 隔离失败: %v", err)
	}
	if dec.Tile != 13 {
		t.Fatalf("决策应来自 good 引擎，得到 %+v", dec)
	}
	if strings.Join(engines, ",") != "good" {
		t.Fatalf("贡献引擎 = %v，预期 [good]", engines)
	}
	for _, s := range pool.Status() {
		if s.Name == "bad" && !strings.Contains(s.LastError, "panic") {
			t.Fatalf("bad 引擎错误 = %q，应包含 panic", s.LastError)
		}
	}
}

// TestPoolNonProviderSynthesis 未实现 CandidateProvider 的引擎：Decide 合成单候选
func TestPoolNonProviderSynthesis(t *testing.T) {
	plain := &plainEngine{dec: Decision{OpType: 1, Tile: 9, OpIndex: 4, Score: 0.42}}
	fake := newFakeEngine("fake", []Candidate{{OpType: 1, Tile: 13, Score: 0.1}})
	pool := NewEnginePool(PoolConfig{Enabled: true, BestLock: 1.0, Epsilon: 0.003, Tau: 0.15},
		PoolMember{Engine: plain, Weight: 1.0},
		PoolMember{Engine: fake, Weight: 1.0},
	)
	pool.SetRand(rand.New(rand.NewSource(1)))
	// plain: 单候选 s'=1 → fused(1,9)=1.0；fake: s'=1 → fused(1,13)=1.0；同分按先到排序，plain 先注册
	dec, engines, err := pool.DecideDetailed(discardView())
	if err != nil {
		t.Fatalf("决策失败: %v", err)
	}
	if dec.Tile != 9 {
		t.Fatalf("plain 引擎合成候选应胜出（同分先到），得到 %+v", dec)
	}
	if dec.OpIndex != 4 {
		t.Fatalf("OpIndex = %d，预期 4", dec.OpIndex)
	}
	if strings.Join(engines, ",") != "fake,plain" {
		t.Fatalf("贡献引擎 = %v，预期 [fake plain]", engines)
	}
}

// TestPoolDisabled 未启用 → 决策返回错误（上层回退启发式）
func TestPoolDisabled(t *testing.T) {
	pool := NewEnginePool(PoolConfig{Enabled: false},
		PoolMember{Engine: newFakeEngine("a", nil), Weight: 1.0},
	)
	if _, err := pool.Decide(discardView()); err == nil || !strings.Contains(err.Error(), "未启用") {
		t.Fatalf("未启用应报错，得到 %v", err)
	}
	pool.SetEnabled(true)
	if !pool.Enabled() {
		t.Fatal("SetEnabled(true) 后 Enabled() 应为 true")
	}
}

// TestPoolClose 逐个 Close 子进程型引擎
func TestPoolClose(t *testing.T) {
	rec := &closeRecorder{}
	pool := NewEnginePool(PoolConfig{Enabled: true},
		PoolMember{Engine: rec, Weight: 1.0},
		PoolMember{Engine: newFakeEngine("plain2", nil), Weight: 1.0},
	)
	pool.Close()
	rec.mu.Lock()
	closed := rec.closed
	rec.mu.Unlock()
	if !closed {
		t.Fatal("Close 未调用子进程型引擎的 Close()")
	}
	pool.Close() // 幂等
}

// TestPoolWithMockBinary 委员会 E2E：akochan(mock 二进制) + greedy 融合（不依赖运行中服务器）
func TestPoolWithMockBinary(t *testing.T) {
	dir := t.TempDir()
	mockBin := filepath.Join(dir, "mock-wrapper.exe")
	build := exec.Command("go", "build", "-o", mockBin, "./mockengine")
	build.Stderr = os.Stderr
	if err := build.Run(); err != nil {
		t.Skipf("mock 引擎编译失败（环境无 go build）: %v", err)
	}

	ako := NewAkochanEngine(mockBin)
	defer ako.Close()
	pool := NewEnginePool(PoolConfig{
		Enabled:          true,
		PerEngineTimeout: 1500 * time.Millisecond,
		GlobalTimeout:    3 * time.Second,
		BestLock:         1.0,
		Epsilon:          0.003,
		Tau:              0.15,
	},
		PoolMember{Engine: ako, Weight: 2.0},
		PoolMember{Engine: NewGreedyEngine(), Weight: 0.5},
	)
	pool.SetRand(rand.New(rand.NewSource(1)))
	defer pool.Close()

	// 十番听牌视图：123456789m 11p 56p + 摸 7s（14 张，shanten=0）
	view := &GameView{
		Hand34:     hand34(0, 1, 1, 1, 2, 1, 3, 1, 4, 1, 5, 1, 6, 1, 7, 1, 8, 1, 10, 2, 14, 1, 15, 1, 24, 1),
		Operations: []Operation{{Type: 1, Index: 0}},
		DrawnTile:  -1,
	}
	dec, engines, err := pool.DecideDetailed(view)
	if err != nil {
		t.Fatalf("委员会 E2E 决策失败: %v", err)
	}
	if dec.OpType != 1 {
		t.Fatalf("预期切牌决策，得到 %+v", dec)
	}
	if !strings.Contains(strings.Join(engines, ","), "akochan") ||
		!strings.Contains(strings.Join(engines, ","), "greedy") {
		t.Fatalf("贡献引擎 = %v，应包含 akochan 与 greedy", engines)
	}
	// mock 引擎按 MOCK_OPINIONS/默认行为返回候选，akochan 权重 2.0，其第一候选应胜出
	for _, s := range pool.Status() {
		if s.Name == "akochan" && (!s.Alive || s.DecisionsServed != 1) {
			t.Fatalf("akochan 状态异常: %+v", s)
		}
		if s.Name == "greedy" && s.DecisionsServed != 1 {
			t.Fatalf("greedy 状态异常: %+v", s)
		}
	}
}

// TestMockOpinionsEnv MOCK_OPINIONS 环境变量覆盖 mock 引擎输出
func TestMockOpinionsEnv(t *testing.T) {
	dir := t.TempDir()
	mockBin := filepath.Join(dir, "mock-wrapper.exe")
	build := exec.Command("go", "build", "-o", mockBin, "./mockengine")
	build.Stderr = os.Stderr
	if err := build.Run(); err != nil {
		t.Skipf("mock 引擎编译失败: %v", err)
	}
	const envKey = "MOCK_OPINIONS"
	old, had := os.LookupEnv(envKey)
	// opinion: 候选只有 tile13（0.9）与 tile14（0.5），差 0.4 > ε → 恒取 tile13
	if err := os.Setenv(envKey, `[{"op_type":1,"tile":13,"score":0.9},{"op_type":1,"tile":14,"score":0.5}]`); err != nil {
		t.Fatalf("设置环境变量失败: %v", err)
	}
	defer func() {
		if had {
			_ = os.Setenv(envKey, old)
		} else {
			_ = os.Unsetenv(envKey)
		}
	}()

	a := NewAkochanEngine(mockBin)
	defer a.Close()
	view := &GameView{
		Hand34:     hand34(13, 2, 14, 1, 15, 1),
		Operations: []Operation{{Type: 1, Index: 0}},
		DrawnTile:  -1,
	}
	d, err := a.Decide(view)
	if err != nil {
		t.Fatalf("决策失败: %v", err)
	}
	if d.Tile != 13 {
		t.Fatalf("MOCK_OPINIONS 应使引擎恒选 tile13，得到 %+v", d)
	}
}
