package main

// gamesync_test.go
// 断线重连盘面重建的契约测试（v3.38，P3 段位场前置 #3）。
// 两个层次：
//  1. JSON 映射：用真实 jsonpb 序列化 lq.ResSyncGame，验证 majsoulMessage
//     的 snake_case 映射能吃下（防 liqi 字段名改版静默断裂）
//  2. 重建语义：快照 → roundData（座位/场局/手牌/牌河/副露扣减/立直推断）

import (
	"encoding/json"
	"testing"
)

func newTestHandlerWithRoundData() *mjHandler {
	hh := &mjHandler{
		majsoulMessageQueue: make(chan []byte, 8),
		autoActionChan:      make(chan *AutoAction, 16),
		majsoulRoundData:    &majsoulRoundData{selfSeat: -1},
	}
	hh.majsoulRoundData.roundData = newGame(hh.majsoulRoundData)
	return hh
}

// TestGameSyncJSONMapping 真实 jsonpb 输出 → majsoulMessage.GameRestore
func TestGameSyncJSONMapping(t *testing.T) {
	// 构造 ResSyncGame 的 jsonpb 形态（snake_case，EmitDefaults=false 省略零值）
	raw := `{"game_restore":{"snapshot":{"chang":1,"ju":2,"ben":1,` +
		`"index_player":3,"left_tile_count":40,` +
		`"hands":["1m","2m","3m","5p","0s","1z"],"doras":["6m","2p"],` +
		`"liqibang":2,` +
		`"players":[{"score":30000,"liqiposition":0,"qipais":["9m"],"mings":[{"type":1,"tile":["1p","1p","1p"],"from":[0,0,2]}]},` +
		`{"score":25000,"liqiposition":3,"qipais":["3s","4s"]},{"score":22000},{"score":23000,"qipais":["7z"]}]}}}`
	var d majsoulMessage
	if err := json.Unmarshal([]byte(raw), &d); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if d.GameRestore == nil || d.GameRestore.Snapshot == nil {
		t.Fatal("game_restore/snapshot 未解析到（字段名映射断裂）")
	}
	sn := d.GameRestore.Snapshot
	if sn.Chang != 1 || sn.Ju != 2 || sn.Ben != 1 || sn.IndexPlayer != 3 {
		t.Fatalf("场局/座位错: %+v", sn)
	}
	if len(sn.Hands) != 6 || len(sn.Doras) != 2 || len(sn.Players) != 4 {
		t.Fatalf("集合长度错: hands=%d doras=%d players=%d", len(sn.Hands), len(sn.Doras), len(sn.Players))
	}
	if sn.Players[0].Mings[0].Type != 1 || len(sn.Players[0].Mings[0].Tile) != 3 {
		t.Fatalf("副露映射错: %+v", sn.Players[0].Mings[0])
	}
}

// TestRebuildFromGameRestore 重建语义契约
func TestRebuildFromGameRestore(t *testing.T) {
	riverResetRound()
	defer riverResetRound()
	hh := newTestHandlerWithRoundData()
	gr := &majsoulGameRestore{Snapshot: &majsoulGameSnapshot{
		Chang: 1, Ju: 2, Ben: 1, IndexPlayer: 3, // 南3局（roundNumber=6），自家绝对 3 号位
		Hands: []string{"1m", "2m", "3m", "5p", "0s", "1z"},
		Doras: []string{"6m", "2p"},
		Players: []*majsoulPlayerSnapshot{
			{Score: 30000, Qipais: []string{"9m"}, Mings: []*majsoulSnapshotFulu{{Type: 1, Tile: []string{"1p", "1p", "1p"}}}}, // 绝对0
			{Score: 25000, Liqiposition: 3, Qipais: []string{"3s", "4s"}},                                                          // 绝对1，已立直
			{Score: 22000}, // 绝对2
			{Score: 23000, Qipais: []string{"7z"}}, // 绝对3=自家
		},
	}}
	if !hh.rebuildFromGameRestore(gr) {
		t.Fatal("重建返回 false")
	}
	d := hh.majsoulRoundData

	if d.selfSeat != 3 || currentAnalysisSeat() != 3 {
		t.Fatalf("座位错: selfSeat=%d global=%d", d.selfSeat, currentAnalysisSeat())
	}
	if d.roundNumber != 4*1+2 || d.benNumber != 1 {
		t.Fatalf("场局错: round=%d ben=%d", d.roundNumber, d.benNumber)
	}
	// 庄家：绝对庄=ju=2 → 相对自家(3)：2-3+4=3=上家
	if d.dealer != 3 {
		t.Fatalf("庄家错: %d（期望 3=上家）", d.dealer)
	}
	// 手牌：1m2m3m + 5p(13) + 0s(索子赤5→22) + 1z(27)
	if d.counts[0] != 1 || d.counts[1] != 1 || d.counts[2] != 1 || d.counts[13] != 1 || d.counts[22] != 1 || d.counts[27] != 1 {
		t.Fatalf("手牌 counts 错: %v", d.counts)
	}
	if d.numRedFives[2] != 1 { // 0s 赤五
		t.Fatalf("赤5未记: %v", d.numRedFives)
	}
	if len(d.doraIndicators) != 2 {
		t.Fatalf("指示牌数错: %v", d.doraIndicators)
	}
	// 牌河归属：绝对1号位（已立直，两张牌河）→ 相对 who=(1-3+4)%4=2=对家
	if len(d.players[2].discardTiles) != 2 || !d.players[2].isReached {
		t.Fatalf("对家牌河/立直错: %v reached=%v", d.players[2].discardTiles, d.players[2].isReached)
	}
	// 绝对0 的 1 张牌河 → who=1=下家；其碰副露 → isNaki
	if len(d.players[1].discardTiles) != 1 || !d.players[1].isNaki {
		t.Fatalf("下家牌河/副露标记错: %v naki=%v", d.players[1].discardTiles, d.players[1].isNaki)
	}
	// 自家（绝对3）牌河 1 张 → players[0]
	if len(d.players[0].discardTiles) != 1 {
		t.Fatalf("自家牌河错: %v", d.players[0].discardTiles)
	}
	// 剩余牌扣减：1m 出现次数 = 手牌1 + 牌河0 + 副露0 → leftCounts[0] = 4-1 = 3
	if d.leftCounts[0] != 3 {
		t.Fatalf("1m 剩余数错: %d（期望 3）", d.leftCounts[0])
	}
	// 1p：副露 3 张 → 4-3 = 1
	if d.leftCounts[9] != 1 {
		t.Fatalf("1p 剩余数错: %d（期望 1）", d.leftCounts[9])
	}
	// river tracker：绝对 1 号位立直
	if !river.riichi[1] || river.riichi[0] {
		t.Fatal("river 立直状态错")
	}
	// 非法输入返回 false
	if hh.rebuildFromGameRestore(nil) || hh.rebuildFromGameRestore(&majsoulGameRestore{}) {
		t.Fatal("非法快照应返回 false")
	}
}
