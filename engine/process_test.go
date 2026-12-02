package engine

// process_test.go —— ProcManager 超时护栏回归测试（v3.17 修复验证）
// 场景：引擎子进程“存活但不输出”（powershell Start-Sleep）。
// 旧实现 deadline 未生效：Request 卡在 stdout.Scan() 且持有 p.mu，
// 连带 Alive()/Close()/后续 Request 全部挂起。修复后必须按时返回错误。

import (
	"os/exec"
	"testing"
	"time"
)

// TestProcManagerDeadlineEnforced 静默子进程：Request 必须在 deadline 量级内带错误返回
func TestProcManagerDeadlineEnforced(t *testing.T) {
	ps, err := exec.LookPath("powershell.exe")
	if err != nil {
		t.Skip("环境无 powershell，跳过静默子进程场景")
	}
	pm := NewProcManager(ps, "-Command", "Start-Sleep", "-Seconds", "30")
	defer pm.Close()
	view := &GameView{Hand34: make([]int, 34)}

	const deadline = 400 * time.Millisecond
	start := time.Now()
	_, err = pm.Request(view, deadline)
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("静默子进程不应有成功响应")
	}
	// watchdog 触发 + 管道关闭传播留余量：应远小于 2×deadline
	if elapsed > 2*deadline {
		t.Fatalf("Request 超时未生效：耗时 %v（deadline %v）", elapsed, deadline)
	}
}

// TestProcManagerAliveNotBlocked 在途请求挂起期间 Alive()/Close() 必须立即可用
// （旧实现 Request 持有 p.mu，Alive() 会跟着卡死，委员会 recordStat→Alive() 连锁挂起）
func TestProcManagerAliveNotBlocked(t *testing.T) {
	ps, err := exec.LookPath("powershell.exe")
	if err != nil {
		t.Skip("环境无 powershell，跳过静默子进程场景")
	}
	pm := NewProcManager(ps, "-Command", "Start-Sleep", "-Seconds", "30")
	defer pm.Close()
	view := &GameView{Hand34: make([]int, 34)}

	done := make(chan struct{})
	go func() {
		_, _ = pm.Request(view, 400*time.Millisecond)
		close(done)
	}()
	time.Sleep(100 * time.Millisecond) // 请求已进入 Scan 阻塞

	alive := make(chan bool, 1)
	go func() { alive <- pm.Alive() }()
	select {
	case <-alive: // Alive() 未被在途请求阻塞
	case <-time.After(1 * time.Second):
		t.Fatal("Alive() 被在途请求阻塞 —— mu 仍在 IO 期间被持有")
	}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Request 未在 deadline 后返回")
	}
}
