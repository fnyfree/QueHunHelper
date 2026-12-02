package main

// view_majsoul_test.go —— buildGameView 快照字段测试（手工构造 majsoulRoundData）

import (
	"testing"

	"github.com/fnyfree/QueHunHelper/util"
	"github.com/fnyfree/QueHunHelper/util/model"
)

// newTestMajsoulData 构造一个带基础状态的 majsoulRoundData（照抄 auto_action_test.go 的 newGame 方式）
func newTestMajsoulData() *majsoulRoundData {
	d := &majsoulRoundData{}
	d.roundData = newGame(d)
	d.msg = &majsoulMessage{}
	// 真实数据路径（majsoul.go）会初始化 numRedFives；测试手工构造需补齐，
	// 否则 util 向听分析里的 IsOnlyRedFive 会下标越界
	d.numRedFives = make([]int, 3)
	return d
}

// TestBuildGameViewFields 断言各字段映射正确
func TestBuildGameViewFields(t *testing.T) {
	d := newTestMajsoulData()
	// 自家手牌：1m×2、5p×1
	d.counts[0] = 2
	d.counts[13] = 1
	// 自家副露：碰 1p（Pon=1 → engine.Kind 0）
	d.players[0].melds = []*model.Meld{{MeldType: model.MeldTypePon, Tiles: []int{10, 10, 10}}}
	// 下家：牌河 [1m, 摸切2m(负数), 3m]，已立直
	d.players[1].discardTiles = []int{1, -2, 3}
	d.players[1].isReached = true
	// 对家：牌河 [5p]
	d.players[2].discardTiles = []int{13}
	// 上家：吃 789s（Chi=0 → engine.Kind 1）
	d.players[3].melds = []*model.Meld{{MeldType: model.MeldTypeChi, Tiles: []int{25, 26, 24}}}
	// 剩余牌：1m 只剩 2 张
	d.leftCounts[0] = 2
	// 宝牌指示牌 6m
	d.doraIndicators = []int{5}
	// 操作列表：切牌 + 吃（combination "7p|8p"）
	d.msg.Operation = &majsoulOperation{
		Seat: 0,
		OperationList: []majsoulOperationItem{
			{Type: 1},
			{Type: 2, Combination: []string{"7p|8p"}},
		},
	}
	// 自家摸牌 7s
	seat := 0
	d.msg.Seat = &seat
	d.msg.Tile = "7s"

	view := buildGameView(d)

	// Hand34：34 计数数组且为拷贝（修改 view 不影响 d.counts）
	if len(view.Hand34) != 34 {
		t.Fatalf("Hand34 长度 = %d，预期 34", len(view.Hand34))
	}
	if view.Hand34[0] != 2 || view.Hand34[13] != 1 {
		t.Fatalf("Hand34 计数错误: %v", view.Hand34)
	}
	view.Hand34[0] = 99
	if d.counts[0] != 2 {
		t.Fatal("Hand34 必须拷贝，不能共享 d.counts 底层数组")
	}
	d.counts[0] = 2

	// 副露：碰 → Kind 0
	if len(view.Melds) != 1 {
		t.Fatalf("自家副露数 = %d，预期 1", len(view.Melds))
	}
	if view.Melds[0].Kind != 0 || len(view.Melds[0].Tiles) != 3 || view.Melds[0].Tiles[0] != 10 {
		t.Fatalf("碰副露转换错误: %+v", view.Melds[0])
	}

	// 风与宝牌
	if view.RoundWind != d.roundWindTile || view.SelfWind != d.players[0].selfWindTile {
		t.Fatalf("场风/自风映射错误: %+v", view)
	}
	if len(view.DoraIndicators) != 1 || view.DoraIndicators[0] != d.doraList()[0] {
		t.Fatalf("宝牌映射错误: %v vs %v", view.DoraIndicators, d.doraList())
	}

	// 巡目 = 自家舍牌数（此处为 0）
	if view.Junme != 0 {
		t.Fatalf("Junme = %d，预期 0", view.Junme)
	}
	d.players[0].discardTiles = []int{1, 2, 3}
	if view = buildGameView(d); view.Junme != 3 {
		t.Fatalf("Junme = %d，预期 3（自家舍牌数）", view.Junme)
	}

	// 剩余牌总数：InitLeftTiles34(136) - 1m 减少的 2 张
	if want := util.CountOfTiles34(d.leftCounts); view.LeftTileCount != want {
		t.Fatalf("LeftTileCount = %d，预期 %d", view.LeftTileCount, want)
	}

	// 他家：下家牌河（负数摸切转正）、立直态；上家副露吃 → Kind 1
	if got := view.Opponents[0].River; len(got) != 3 || got[0] != 1 || got[1] != 1 || got[2] != 3 {
		t.Fatalf("下家牌河错误: %v", got)
	}
	if !view.Opponents[0].IsRiichi || view.Opponents[0].Discards != 3 {
		t.Fatalf("下家立直/舍牌数错误: %+v", view.Opponents[0])
	}
	if got := view.Opponents[1].River; len(got) != 1 || got[0] != 13 {
		t.Fatalf("对家牌河错误: %v", got)
	}
	if len(view.Opponents[2].Melds) != 1 || view.Opponents[2].Melds[0].Kind != 1 {
		t.Fatalf("上家副露转换错误: %+v", view.Opponents[2].Melds)
	}

	// 操作列表：type 与 combination 管道串解析（7p=15, 8p=16）
	if len(view.Operations) != 2 {
		t.Fatalf("操作数 = %d，预期 2", len(view.Operations))
	}
	if view.Operations[0].Type != 1 || view.Operations[0].Index != 0 || len(view.Operations[0].Combination) != 0 {
		t.Fatalf("切牌操作错误: %+v", view.Operations[0])
	}
	if view.Operations[1].Type != 2 || view.Operations[1].Index != 1 ||
		len(view.Operations[1].Combination) != 2 || view.Operations[1].Combination[0] != 15 || view.Operations[1].Combination[1] != 16 {
		t.Fatalf("吃牌操作错误: %+v", view.Operations[1])
	}

	// DrawnTile：自家摸牌 → 摸入牌（7s = 24）
	if view.DrawnTile != 24 {
		t.Fatalf("DrawnTile = %d，预期 24", view.DrawnTile)
	}
}

// TestBuildGameViewNoDrawNoOp 非摸牌、无操作列表 → DrawnTile=-1、Operations 为空
func TestBuildGameViewNoDrawNoOp(t *testing.T) {
	d := newTestMajsoulData()
	view := buildGameView(d)
	if view.DrawnTile != -1 {
		t.Fatalf("非摸牌 DrawnTile = %d，预期 -1", view.DrawnTile)
	}
	if len(view.Operations) != 0 {
		t.Fatalf("Operations = %v，预期空", view.Operations)
	}
	if len(view.Opponents) != 3 {
		t.Fatalf("Opponents 数 = %d，预期 3", len(view.Opponents))
	}
}

// TestModelMeldTypeToEngineKind 副露类型映射全覆盖
func TestModelMeldTypeToEngineKind(t *testing.T) {
	cases := map[int]int{
		model.MeldTypeChi:    1,
		model.MeldTypePon:    0,
		model.MeldTypeMinkan: 2,
		model.MeldTypeAnkan:  3,
		model.MeldTypeKakan:  4,
	}
	for in, want := range cases {
		if got := modelMeldTypeToEngineKind(in); got != want {
			t.Fatalf("MeldType %d → Kind %d，预期 %d", in, got, want)
		}
	}
}
