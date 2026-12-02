package main

// handsync_test.go
// 手牌张数不变量防护与漂移自愈的契约测试：
//  1. 断线重连 rebuild 后回灌重放的自家摸牌帧不再双算（15 张 panic 事故的核心形态）
//  2. 决策入口对非法张数手牌返回 noAction 而非 panic
//  3. 丢自家舍牌帧造成的漂移被拦截并触发自愈计数
//  4. 漂移的自家舍牌帧不产生负数 counts

import (
	"testing"
	"time"

	"github.com/fnyfree/QueHunHelper/util"
)

func hsBool(b bool) *bool { return &b }

func newDriftTestRoundData() *majsoulRoundData {
	d := &majsoulRoundData{selfSeat: 0}
	d.roundData = newGame(d)
	d.gameMode = gameModeMatch
	d.numRedFives = []int{0, 0, 0}
	d.skipOutput = true
	return d
}

func resetDriftCountersForTest() {
	resetHandDrift()
	handDriftMu.Lock()
	handDriftResyncAt = time.Time{}
	handDriftResyncN = 0
	handDriftMu.Unlock()
}

// TestReplaySelfDrawAfterRebuildNotDoubleCounted 实测事故形态：
// rebuild 快照已含当前手牌 14 张（含已摸未打），回灌重放的自家 DealTile 再加一张
// → 15 张喂进 CalculateShanten panic → 整局我方回合托管。防护后必须保持 14 张，
// 且决策入口在合法 14 张上照常出决策。
func TestReplaySelfDrawAfterRebuildNotDoubleCounted(t *testing.T) {
	resetDriftCountersForTest()
	riverResetRound()
	defer riverResetRound()
	hh := newTestHandlerWithRoundData()
	gr := &majsoulGameRestore{Snapshot: &majsoulGameSnapshot{
		Chang: 0, Ju: 1, IndexPlayer: 0, // 东1局下家做庄，自家绝对 0 号位
		Hands:  []string{"1m", "2m", "3m", "4m", "5m", "6m", "7m", "8m", "9m", "1p", "2p", "3p", "4p", "5p"},
		Doras:  []string{"6m"},
		Players: []*majsoulPlayerSnapshot{
			{Qipais: []string{"9m"}}, {}, {}, {},
		},
	}}
	if !hh.rebuildFromGameRestore(gr) {
		t.Fatal("重建失败")
	}
	d := hh.majsoulRoundData
	before := util.CountOfTiles34(d.counts)
	if before != 14 {
		t.Fatalf("重建后手牌应 14 张，实得 %d", before)
	}

	// 回灌重放的自家摸牌帧：快照已含手牌，此时 %3==2，必须整帧跳过
	seat := 0
	d.msg = &majsoulMessage{Seat: &seat, Tile: "6p"}
	if err := d.analysis(); err != nil {
		t.Fatalf("analysis: %v", err)
	}
	if after := util.CountOfTiles34(d.counts); after != 14 {
		t.Fatalf("重放摸牌被双算：%d → %d（期望保持 14）", before, after)
	}

	// 合法 14 张上决策照常（不 panic、不 noAction）
	d.msg = &majsoulMessage{Seat: &seat, Tile: "6p", Operation: &majsoulOperation{
		OperationList: []majsoulOperationItem{{Type: opTypeDiscard}},
	}}
	act := calcAutoAction(d)
	if act.ActionType != "discard" || act.Tile == "" {
		t.Fatalf("合法 14 张手牌应正常出切牌决策，实得 %+v", act)
	}
}

// TestCalcAutoActionGuardsIllegalHand 决策入口兜底：15 张手牌（实测事故的
// panic 输入）必须返回 noAction，绝不进 CalculateShanten
func TestCalcAutoActionGuardsIllegalHand(t *testing.T) {
	resetDriftCountersForTest()
	d := newDriftTestRoundData()
	for _, t34 := range []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14} {
		d.counts[t34]++
	}
	seat := 0
	d.msg = &majsoulMessage{Seat: &seat, Tile: "5p", Operation: &majsoulOperation{
		OperationList: []majsoulOperationItem{{Type: opTypeDiscard}},
	}}
	if !d.IsSelfDraw() {
		t.Fatal("前置条件：应识别为自家摸牌帧")
	}
	act := calcAutoAction(d) // 不 panic 即通过
	if act.ActionType != "none" {
		t.Fatalf("15 张手牌应返回 noAction，实得 %+v", act)
	}
}

// TestDriftSelfDiscardGuarded 手牌卡在 13 张（%3==1，非合法已摸态）时自家舍牌帧
// 必须跳过：不得减出负数 counts
func TestDriftSelfDiscardGuarded(t *testing.T) {
	resetDriftCountersForTest()
	d := newDriftTestRoundData()
	for _, t34 := range []int{0, 1, 2, 9, 10, 11, 18, 19, 20, 27, 27, 28, 28} {
		d.counts[t34]++
	}
	seat := 0
	d.msg = &majsoulMessage{Seat: &seat, Tile: "1z", IsLiqi: hsBool(false), Moqie: hsBool(false)}
	if !d.IsDiscard() {
		t.Fatal("前置条件：应识别为舍牌帧")
	}
	if err := d.analysis(); err != nil {
		t.Fatalf("analysis: %v", err)
	}
	if n := util.CountOfTiles34(d.counts); n != 13 {
		t.Fatalf("漂移舍牌被误应用：13 → %d", n)
	}
	for i, c := range d.counts {
		if c < 0 {
			t.Fatalf("counts 出现负数 idx=%d val=%d", i, c)
		}
	}
}

// TestDriftResyncTrigger 30s 内累计 3 次漂移触发自愈请求（计数维度验证；
// 无浏览器连接时 requestGameResync 安静降级，不影响断言）
func TestDriftResyncTrigger(t *testing.T) {
	resetDriftCountersForTest()
	d := newDriftTestRoundData()
	seat := 0
	// 手牌 0 张（%3==0）：连续 3 个自家摸牌帧均被拦截并计漂移
	for i := 0; i < 3; i++ {
		d.msg = &majsoulMessage{Seat: &seat, Tile: "6p"}
		if err := d.analysis(); err != nil {
			t.Fatalf("analysis #%d: %v", i, err)
		}
	}
	handDriftMu.Lock()
	n := handDriftResyncN
	handDriftMu.Unlock()
	if n < 1 {
		t.Fatal("3 次漂移后应触发自愈请求（handDriftResyncN>=1）")
	}
}

// TestPlayerInfoSnapshotCopy 试算层隔离契约：PlayerInfo 的手牌/赤5/剩余牌
// 必须是快照拷贝——DiscardTile/Undo/AddMeld 等"原地改-复原"试算不得污染
// 真实 d.counts（HUD goroutine 与消费者并发试算互相踩踏 = 15 张事故根因）
func TestPlayerInfoSnapshotCopy(t *testing.T) {
	d := newDriftTestRoundData()
	d.counts[3] = 2
	d.counts[5] = 1
	pi := d.newModelPlayerInfo()
	if pi.HandTiles34[3] != 2 {
		t.Fatalf("快照应与真实手牌一致: %d", pi.HandTiles34[3])
	}
	pi.HandTiles34[3] = 99 // 模拟试算层原地修改
	pi.DiscardTile(5, false)
	if d.counts[3] != 2 || d.counts[5] != 1 {
		t.Fatalf("试算层修改泄漏到真实手牌: counts=[%d,%d]", d.counts[3], d.counts[5])
	}
}
