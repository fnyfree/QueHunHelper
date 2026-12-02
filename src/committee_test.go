package main

// committee_test.go —— 多引擎委员会接线回归测试（任务 B）
// 验证：开启时决策来自委员会（含引擎名与融合分），关闭时行为与启发式主线一致。

import (
	"testing"

	"github.com/fnyfree/QueHunHelper/util"
	"github.com/fnyfree/QueHunHelper/util/model"
)

// setupCommittee 初始化委员会并返回恢复函数（测试隔离全局 enginePool）
func setupCommittee(t *testing.T, enabled bool) func() {
	t.Helper()
	oldPool := enginePool
	initEnginePool()
	enginePool.SetEnabled(enabled)
	return func() {
		enginePool.Close()
		enginePool = oldPool
	}
}

// newDrawDiscardData 构造自家摸牌后的切牌对局：123456789m 11p 56p + 摸 7s（听牌）
func newDrawDiscardData() *majsoulRoundData {
	d := newTestMajsoulData()
	for _, t := range []int{0, 1, 2, 3, 4, 5, 6, 7, 8} {
		d.counts[t] = 1
	}
	d.counts[10] = 2
	d.counts[14] = 1
	d.counts[15] = 1
	d.counts[24] = 1
	seat := 0
	d.msg.Seat = &seat
	d.msg.Tile = "7s"
	d.msg.Operation = &majsoulOperation{
		OperationList: []majsoulOperationItem{{Type: 1}},
	}
	return d
}

// TestCommitteeDiscardEnabled 委员会开启：决策来自委员会，切牌合法且带引擎名
func TestCommitteeDiscardEnabled(t *testing.T) {
	defer setupCommittee(t, true)()

	d := newDrawDiscardData()
	action := calcDiscardAction(d, d.msg.Operation)
	if action == nil || action.ActionType != "discard" {
		t.Fatalf("决策异常: %+v", action)
	}
	if !action.committeeUsed {
		t.Fatalf("委员会开启时决策应来自委员会: %+v", action)
	}
	if len(action.committeeEngines) == 0 {
		t.Fatal("贡献引擎名不应为空")
	}
	// 切牌必须为手牌中的合法牌（1.5% 次优注入后仍是手牌）
	tile, _, err := util.StrToTile34(action.Tile)
	if err != nil || tile < 0 || tile >= 34 || d.counts[tile] <= 0 {
		t.Fatalf("切牌非法: %q", action.Tile)
	}
	// 委员会级统计：DecisionsTotal >= 1，最近融合即本次决策
	cs := enginePool.CommitteeStatus()
	if cs.DecisionsTotal < 1 {
		t.Fatal("委员会累计决策数应 >= 1")
	}
	if cs.LastFused.OpType != 1 {
		t.Fatalf("最近融合决策 op_type = %d，预期 1", cs.LastFused.OpType)
	}
}

// TestCommitteeDiscardDisabled 委员会关闭：行为与启发式主线一致（回归底线）
func TestCommitteeDiscardDisabled(t *testing.T) {
	defer setupCommittee(t, false)()

	d := newDrawDiscardData()
	action := calcDiscardAction(d, d.msg.Operation)
	if action == nil || action.ActionType != "discard" {
		t.Fatalf("决策异常: %+v", action)
	}
	if action.committeeUsed {
		t.Fatal("委员会关闭时决策不应来自委员会")
	}
	// 主线行为：simpleBestDiscardTile 最优（本手牌为听牌，results14 仅含保听切牌；
	// 1.5% 次优注入要求 len(results14)>=2，此处不触发，恒等于主线最优切牌）
	playerInfo := d.roundData.newModelPlayerInfo()
	_, results14, _ := util.CalculateShantenWithImproves14(playerInfo)
	if len(results14) < 1 {
		t.Fatal("测试手牌应至少有一个切牌候选")
	}
	best := util.Tile34ToStr(results14[0].DiscardTile)
	if action.Tile != best {
		t.Fatalf("关闭时切牌应与主线一致: %q != %q", action.Tile, best)
	}
}

// TestCommitteePostMeldDiscard 碰/吃后切牌同样走委员会（开启时）
func TestCommitteePostMeldDiscard(t *testing.T) {
	defer setupCommittee(t, true)()

	d := newTestMajsoulData()
	// 碰 111p 后手牌 123456789m 55s + 6s + 摸 7s（12 张，含副露）
	for _, t := range []int{0, 1, 2, 3, 4, 5, 6, 7, 8} {
		d.counts[t] = 1
	}
	d.counts[22] = 2
	d.counts[23] = 1
	d.counts[24] = 1
	d.players[0].melds = []*model.Meld{{MeldType: model.MeldTypePon, Tiles: []int{10, 10, 10}}}
	// IsSelfPonChi 需要的消息形态：自家 3 张副露 + 来源
	seat := 0
	d.msg.Seat = &seat
	d.msg.Tiles = []interface{}{"1p", "1p", "1p"}
	d.msg.Froms = []int{1, 1, 1}

	action := calcPostMeldDiscardAction(d)
	if action == nil || action.ActionType != "discard" {
		t.Fatalf("决策异常: %+v", action)
	}
	if !action.committeeUsed {
		t.Fatal("碰后切牌（委员会开启）决策应来自委员会")
	}
	tile, _, err := util.StrToTile34(action.Tile)
	if err != nil || tile < 0 || tile >= 34 || d.counts[tile] <= 0 {
		t.Fatalf("切牌非法: %q", action.Tile)
	}
}
