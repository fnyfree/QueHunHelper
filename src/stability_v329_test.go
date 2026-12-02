package main

// stability_v329_test.go
// v3.29 稳定性加固的单测：磁盘预算裁剪、统计落盘/回读、告警限频。

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestEnforceDirBudget 验证按数量+前缀裁剪与超龄删除
func TestEnforceDirBudget(t *testing.T) {
	dir := t.TempDir()

	// 10 个 a- 文件 + 3 个 b- 文件 + 1 个目录（不可被删）
	for i := 0; i < 10; i++ {
		name := filepath.Join(dir, "a-"+string(rune('a'+i))+".png")
		if err := os.WriteFile(name, []byte("x"), 0644); err != nil {
			t.Fatal(err)
		}
		// 前 8 个标成 2 天前（超龄）
		if i < 8 {
			old := time.Now().Add(-48 * time.Hour)
			if err := os.Chtimes(name, old, old); err != nil {
				t.Fatal(err)
			}
		}
	}
	for i := 0; i < 3; i++ {
		os.WriteFile(filepath.Join(dir, "b-"+string(rune('a'+i))+".png"), []byte("x"), 0644)
	}
	os.Mkdir(filepath.Join(dir, "sub"), 0755)

	// 只管 a- 前缀：8 个超龄删除，剩 2 个新文件，上限 5 不再触发
	if n := enforceDirBudget(dir, "a-", 5, 24*time.Hour); n != 8 {
		t.Fatalf("expect 8 aged removals, got %d", n)
	}
	entries, _ := os.ReadDir(dir)
	var aCount, bCount, dirCount int
	for _, e := range entries {
		switch {
		case e.IsDir():
			dirCount++
		case len(e.Name()) > 2 && e.Name()[:2] == "a-":
			aCount++
		case len(e.Name()) > 2 && e.Name()[:2] == "b-":
			bCount++
		}
	}
	if aCount != 2 || bCount != 3 || dirCount != 1 {
		t.Fatalf("expect a=2 b=3 dir=1, got a=%d b=%d dir=%d", aCount, bCount, dirCount)
	}

	// 全前缀 + 数量上限 3：2+3=5 个文件删到 3（最旧优先），目录不动
	if n := enforceDirBudget(dir, "", 3, 0); n != 2 {
		t.Fatalf("expect 2 overflow removals, got %d", n)
	}
	entries, _ = os.ReadDir(dir)
	if len(entries) != 4 { // 3 文件 + 1 目录
		t.Fatalf("expect 4 entries after cap, got %d", len(entries))
	}

	// 不存在的目录静默返回
	if n := enforceDirBudget(filepath.Join(dir, "nope"), "", 10, 0); n != 0 {
		t.Fatalf("expect 0 on missing dir, got %d", n)
	}
}

// TestStatsPersistRoundtrip 记录 → 落盘 → 新会话合并回读
func TestStatsPersistRoundtrip(t *testing.T) {
	dir := t.TempDir()
	orig := statsFile
	statsFile = filepath.Join(dir, "stats.json")
	defer func() { statsFile = orig }()

	s1 := &SessionStats{StartTime: time.Now()}
	s1.RecordGameResult(120, 30, true)  // gold, friendship, won
	s1.RecordRoundResult(0, true)       // goldDelta, won
	s1.AddScoreDelta(15000)

	data, err := os.ReadFile(statsFile)
	if err != nil {
		t.Fatalf("stats.json not written: %v", err)
	}
	t.Logf("persisted: %s", data)

	// 模拟重启：新实例从落盘文件合并历史累计
	origGlobal := globalStats
	globalStats = &SessionStats{StartTime: time.Now()}
	defer func() { globalStats = origGlobal }()
	loadStats()

	r := globalStats.ToResponse()
	if r.GamesPlayed != 1 || r.RoundsPlayed != 1 || r.GoldDelta != 120 ||
		r.FriendshipGained != 30 || r.ScoreDelta != 15000 || r.RoundsWon != 1 || r.GamesWon != 1 {
		t.Fatalf("merged stats mismatch: %+v", r.SessionStats)
	}

	// 继续累加再落盘，值只增不清零
	globalStats.RecordGameResult(10, 5, false)
	if got := globalStats.ToResponse().GamesPlayed; got != 2 {
		t.Fatalf("expect 2 games after continue, got %d", got)
	}
}

// TestRaiseAlertRateLimit 同类型限频 1 条/分钟，异类型各自计数
func TestRaiseAlertRateLimit(t *testing.T) {
	// 清场（告警环形缓冲是全局的）
	alerts.mu.Lock()
	alerts.ring = nil
	alerts.last = map[string]time.Time{}
	alerts.mu.Unlock()

	raiseAlert("t_a", "first")
	raiseAlert("t_a", "second-suppressed")
	raiseAlert("t_b", "other-type")

	ring := alertRing()
	if len(ring) != 2 {
		t.Fatalf("expect 2 alerts (same-type rate-limited), got %d", len(ring))
	}
	if ring[0].Type != "t_a" || ring[1].Type != "t_b" {
		t.Fatalf("unexpected ring order/types: %+v", ring)
	}
	if alertCountLastHour() != 2 {
		t.Fatalf("expect count_last_hour=2, got %d", alertCountLastHour())
	}
}

// TestCryptoWindowStale v3.30 密钥轮换窗口判定：样本不足不判、
// 成功率正常不判、帧量足够且成功率 <20% 才判
func TestCryptoWindowStale(t *testing.T) {
	cases := []struct {
		name            string
		dOK, dFail, dAF int64
		wantStale       bool
	}{
		{"密钥轮换：大量失败", 2, 98, 120, true},
		{"正常：全部成功", 100, 0, 110, false},
		{"正常：偶发失败", 90, 5, 100, false},
		{"样本不足：帧太少", 0, 5, 10, false},
		{"样本不足：无加密帧", 0, 0, 50, false},
		{"边界：恰 20 帧", 1, 19, 20, true},
		{"边界：成功率恰 20%", 20, 80, 120, false},
	}
	for _, c := range cases {
		stale, ratio := cryptoWindowStale(c.dOK, c.dFail, c.dAF)
		if stale != c.wantStale {
			t.Errorf("%s: cryptoWindowStale(%d,%d,%d)=%v(ratio=%.2f), want %v",
				c.name, c.dOK, c.dFail, c.dAF, stale, ratio, c.wantStale)
		}
	}
}
