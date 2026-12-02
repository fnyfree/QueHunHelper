package main

import (
	"bytes"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// v3.36：逐行时间戳泵。多行、EOF 尾部不完整行都应带时间戳前缀且内容完整。
func TestPumpLinesTimestamps(t *testing.T) {
	var out bytes.Buffer
	pumpLines(strings.NewReader("第一行\n第二行\n半行"), &out)

	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("应为 3 行，得到 %d 行: %q", len(lines), out.String())
	}
	pat := regexp.MustCompile(`^\[\d{2}-\d{2} \d{2}:\d{2}:\d{2}\] `)
	want := []string{"第一行", "第二行", "半行"}
	for i, ln := range lines {
		if !pat.MatchString(ln) {
			t.Errorf("第 %d 行缺时间戳前缀: %q", i, ln)
		}
		if got := strings.TrimPrefix(ln, pat.FindString(ln)); got != want[i] {
			t.Errorf("第 %d 行内容 = %q, 期望 %q", i, got, want[i])
		}
	}
}

// 并发写管道不交错：每个 goroutine 整行写入，泵串行化后每行必须完整
func TestPumpLinesConcurrent(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				_, _ = w.Write([]byte(strings.Repeat("x", g+1) + "\n"))
			}
		}(g)
	}
	wg.Wait()
	w.Close()

	var out bytes.Buffer
	pumpLines(r, &out)
	pat := regexp.MustCompile(`^\[\d{2}-\d{2} \d{2}:\d{2}:\d{2}\] (x+)$`)
	seen := map[int]bool{}
	for _, ln := range strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n") {
		m := pat.FindStringSubmatch(ln)
		if m == nil {
			t.Fatalf("出现交错/残缺行: %q", ln)
		}
		seen[len(m[1])] = true
	}
	if len(seen) != 8 {
		t.Fatalf("应看到 8 种行长，得到 %d: %v", len(seen), seen)
	}
	if len(strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")) != 400 {
		t.Fatal("应恰好 400 行")
	}
}

// v3.36：embedRelaunch 强重启依赖 waitStopped 等待浏览器完全停止
func TestWaitStopped(t *testing.T) {
	b := &embedBrowser{running: true}
	go func() {
		time.Sleep(150 * time.Millisecond)
		b.mu.Lock()
		b.running = false
		b.mu.Unlock()
	}()
	if !b.waitStopped(2 * time.Second) {
		t.Fatal("应在超时前观察到 running=false")
	}
	b2 := &embedBrowser{running: true}
	if b2.waitStopped(200 * time.Millisecond) {
		t.Fatal("running 恒 true 时应超时返回 false")
	}
}

// v3.36：世代守卫——旧浏览器的迟到死亡事件不清新一代浏览器状态
func TestMarkDeadEpochGuard(t *testing.T) {
	b := &embedBrowser{running: true, epoch: 2}
	b.markDeadEpoch(1, "旧世代迟到事件")
	if !b.running {
		t.Fatal("旧世代事件不应清掉新一代状态")
	}
	b.markDeadEpoch(2, "当前世代事件")
	if b.running {
		t.Fatal("当前世代事件应清状态")
	}
}
