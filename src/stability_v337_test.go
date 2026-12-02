package main

import (
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestPanelDoingNext 验证纯指导模式状态文案与对局/重连状态机
func TestPanelDoingNext(t *testing.T) {
	reset := func(frameAt int64) {
		atomic.StoreInt64(&lastGameFrameAt, frameAt)
		atomic.StoreInt64(&lastGameSyncAt, 0)
	}
	defer reset(0)

	// 1. 待机（未在对局）
	reset(0)
	doing, next := panelDoingNext()
	if !strings.Contains(doing, "等待进入对局") || !strings.Contains(next, "实时展示") {
		t.Fatalf("待机态 doing=%q next=%q", doing, next)
	}
	if strings.Contains(doing, "自动代打") || strings.Contains(next, "帮打本手") {
		t.Fatalf("待机态不应出现代打/帮打文案: doing=%q next=%q", doing, next)
	}

	// 2. 对局中
	reset(time.Now().UnixMilli())
	doing, next = panelDoingNext()
	if !strings.Contains(doing, "对局分析中") || !strings.Contains(next, "参考出牌") {
		t.Fatalf("对局态 doing=%q next=%q", doing, next)
	}
	if strings.Contains(doing, "自动代打") || strings.Contains(next, "帮打本手") {
		t.Fatalf("对局态不应出现代打/帮打文案: doing=%q next=%q", doing, next)
	}

	// 3. 断线重连瞬时态
	atomic.StoreInt64(&lastGameSyncAt, time.Now().UnixMilli())
	doing, _ = panelDoingNext()
	if !strings.Contains(doing, "断线重连") || !strings.Contains(doing, "盘面已重建") || !strings.Contains(doing, "实时指导") {
		t.Fatalf("重连瞬时态 doing=%q", doing)
	}
	atomic.StoreInt64(&lastGameSyncAt, 0)
}

func TestPausePersistence(t *testing.T) {
	oldCfg := configFile
	configFile = filepath.Join(t.TempDir(), "config.json")
	defer func() {
		setBotPausedManually(true)
		configFile = oldCfg
	}()

	setBotPausedManually(false)
	if !gameConf.BotPausedManually || !isBotPaused() {
		t.Fatalf("纯指导模式必须忽略取消暂停: conf=%v paused=%v", gameConf.BotPausedManually, isBotPaused())
	}
	data, err := os.ReadFile(configFile)
	if err != nil || !strings.Contains(string(data), `"bot_paused_manually":true`) {
		t.Fatalf("纯指导模式落盘应保持 bot_paused_manually:true: err=%v content=%.120s", err, data)
	}

	botPausedGo.Store(false)
	rtCfg.mu.Lock()
	rtCfg.BotPaused = false
	rtCfg.mu.Unlock()
	if !isBotPaused() {
		t.Fatal("纯指导模式下 isBotPaused() 必须始终为 true")
	}
	applyPersistedPause()
	if !isBotPaused() {
		t.Fatal("applyPersistedPause 后 isBotPaused() 必须为 true")
	}
}
