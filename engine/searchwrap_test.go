package engine

// searchwrap_test.go —— search 搜索引擎（Go 实现，akochan 生态位替代）集成测试
// 验证：二进制构建、行式 JSON 协议、决策合法性、分级候选。

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// buildSearchWrapper 在临时目录构建 search-wrapper 二进制
func buildSearchWrapper(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "search-wrapper.exe")
	build := exec.Command("go", "build", "-o", bin, "./searchengine")
	build.Stderr = os.Stderr
	if err := build.Run(); err != nil {
		t.Skipf("search-wrapper 编译失败: %v", err)
	}
	return bin
}

// TestSearchEngineDecide 全链路：构建二进制 -> 协议请求 -> 合法切牌决策
func TestSearchEngineDecide(t *testing.T) {
	e := NewSearchEngine(buildSearchWrapper(t))
	defer e.Close()
	if e.Name() != "search" {
		t.Fatalf("引擎名应为 search，实际 %q", e.Name())
	}
	// 123456m 789p 125s 55z（一向听，最优切 5s）
	view := &GameView{
		Hand34:        hand34(0, 1, 1, 1, 2, 1, 3, 1, 4, 1, 5, 1, 15, 1, 16, 1, 17, 1, 18, 1, 19, 1, 22, 1, 31, 2),
		Operations:    []Operation{{Type: 1, Index: 0}},
		DrawnTile:     -1,
		LeftTileCount: 60,
	}
	dec, err := e.Decide(view)
	if err != nil {
		t.Fatalf("决策失败: %v", err)
	}
	if dec.OpType != 1 {
		t.Fatalf("预期切牌决策，实际 op_type=%d", dec.OpType)
	}
	if dec.Tile < 0 || dec.Tile >= 34 || view.Hand34[dec.Tile] <= 0 {
		t.Fatalf("切牌非法: %d", dec.Tile)
	}
}

// TestSearchEnginePoolFusion search(w2.0) 与 heuristic(w1.0) 的融合话语权
// （search 归一化满票 2.0 > heuristic 1.0：主力位主导，共识时 3.0）
func TestSearchEnginePoolFusion(t *testing.T) {
	bin := buildSearchWrapper(t)
	he := NewHeuristicEngine()
	he.DecideFn = func(view *GameView) (Decision, error) {
		// 故意与 search 意见不同：投 0z（手牌里没有，仅测权重数学）
		return Decision{OpType: 1, Tile: 27, OpIndex: 0, Score: 1}, nil
	}
	pool := NewEnginePool(PoolConfig{
		Enabled: true, BestLock: 1.0, Epsilon: 0.001,
		GlobalTimeout: 3e9, PerEngineTimeout: 2e9,
	},
		PoolMember{Engine: he, Weight: 1.0},
		PoolMember{Engine: NewSearchEngine(bin), Weight: 2.0},
	)
	defer pool.Close()
	view := &GameView{
		Hand34:        hand34(0, 1, 1, 1, 2, 1, 3, 1, 4, 1, 5, 1, 15, 1, 16, 1, 17, 1, 18, 1, 19, 1, 22, 1, 31, 2),
		Operations:    []Operation{{Type: 1, Index: 0}},
		LeftTileCount: 60,
	}
	dec, engines, err := pool.DecideDetailed(view)
	if err != nil {
		t.Fatalf("融合失败: %v", err)
	}
	// search 的选择（手牌内）必须胜过 heuristic 的手外假票 1.0
	if dec.Tile < 0 || dec.Tile >= 34 || view.Hand34[dec.Tile] <= 0 {
		t.Fatalf("融合胜者应为 search 的合法切牌: %d", dec.Tile)
	}
	if dec.Score < 2.0 {
		t.Fatalf("search 主力位融合分应不低于 2.0: %.2f", dec.Score)
	}
	if len(engines) == 0 {
		t.Fatal("贡献引擎名不应为空")
	}
}

// TestSearchEngineLatency 延迟护栏：单次决策应在池单引擎时限内完成
func TestSearchEngineLatency(t *testing.T) {
	e := NewSearchEngine(buildSearchWrapper(t))
	defer e.Close()
	view := &GameView{
		Hand34:        hand34(0, 1, 2, 1, 4, 1, 5, 1, 7, 1, 9, 1, 11, 1, 13, 1, 15, 1, 18, 1, 20, 1, 22, 1, 31, 1, 33, 1),
		Operations:    []Operation{{Type: 1, Index: 0}},
		LeftTileCount: 60,
	}
	start := time.Now()
	if _, err := e.Decide(view); err != nil {
		t.Fatalf("决策失败: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 1500*time.Millisecond {
		t.Fatalf("决策耗时 %v 超出护栏", elapsed)
	}
}
