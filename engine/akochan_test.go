package engine

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// hand34 从 (tile, count) 对构造 34 计数数组（hand_34 语义，与根包 buildGameView 一致）
func hand34(pairs ...int) []int {
	h := make([]int, 34)
	for i := 0; i+1 < len(pairs); i += 2 {
		h[pairs[i]] = pairs[i+1]
	}
	return h
}

// TestAkochanAdapterWithMock 用 mock 引擎做全链路：进程管理 → 请求/响应 → 决策返回
func TestAkochanAdapterWithMock(t *testing.T) {
	dir := t.TempDir()
	mockBin := filepath.Join(dir, "mock-wrapper.exe")
	build := exec.Command("go", "build", "-o", mockBin, "./mockengine")
	build.Stderr = os.Stderr
	if err := build.Run(); err != nil {
		t.Skipf("mock 引擎编译失败（环境无 go build）: %v", err)
	}
	a := NewAkochanEngine(mockBin)
	defer a.Close()
	view := &GameView{
		// hand_34 为 34 计数数组：13×2、14/15/22/23 各 1（共 6 张）
		Hand34: hand34(13, 2, 14, 1, 15, 1, 22, 1, 23, 1),
		Operations: []Operation{
			{Type: 1, Index: 0},
		},
		DrawnTile: -1,
	}
	got, err := a.Decide(view)
	if err != nil {
		t.Fatalf("mock 引擎决策失败: %v", err)
	}
	if got.OpType != 1 {
		t.Fatalf("预期 op_type=1（切牌），实际 %d", got.OpType)
	}
	// 近优候选 {13:0.5, 14:0.4995} 都在 ε 等价类内 —— 采样应只产出这两种
	for i := 0; i < 50; i++ {
		d, err := a.Decide(view)
		if err != nil {
			t.Fatalf("第 %d 次决策失败: %v", i, err)
		}
		if d.Tile != 13 && d.Tile != 14 {
			t.Fatalf("近优采样产出等价类之外的牌 %d", d.Tile)
		}
	}
	if !a.Alive() {
		t.Fatal("引擎进程应常驻")
	}
}

// TestAkochanFallbackEngineMissing 引擎二进制不存在 → 回退启发式（不 panic）
func TestAkochanFallbackEngineMissing(t *testing.T) {
	a := NewAkochanEngine(filepath.Join(t.TempDir(), "nonexistent.exe"))
	view := &GameView{Hand34: hand34(1, 1), Operations: []Operation{{Type: 1, Index: 0}}}
	// 回调未注册时 Decide 返回 errNotReady 决策零值 —— 不 panic 即可
	d, err := a.Decide(view)
	_ = d
	_ = err
}

// TestProcManagerRestart 进程死掉后自动重启
func TestProcManagerRestart(t *testing.T) {
	dir := t.TempDir()
	mockBin := filepath.Join(dir, "mock-wrapper.exe")
	build := exec.Command("go", "build", "-o", mockBin, "./mockengine")
	if err := build.Run(); err != nil {
		t.Skip("编译失败")
	}
	pm := NewProcManager(mockBin)
	defer pm.Close()
	view := &GameView{Hand34: hand34(5, 1), Operations: []Operation{{Type: 1, Index: 0}}}
	if _, err := pm.Request(view, 3*time.Second); err != nil {
		t.Fatalf("首次请求失败: %v", err)
	}
	pm.mu.Lock()
	cmd := pm.killDetachedLocked() // 模拟崩溃
	pm.mu.Unlock()
	if cmd != nil && cmd.Process != nil {
		_, _ = cmd.Process.Wait()
	}
	rep, err := pm.Request(view, 3*time.Second)
	if err != nil {
		t.Fatalf("崩溃后请求应自动重启成功: %v", err)
	}
	if !rep.OK {
		t.Fatal("重启后响应应 OK")
	}
}
