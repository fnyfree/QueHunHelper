package main

// strategy_test.go —— 立直/副露策略回归测试（v3.19）
// 背景①（东三局实测）：无役振听听牌被"振听不立直"+"剩牌<4"拦下全部 4 次立直机会。
// 背景②（东一局实测）：吃 1p3p+2p 向听 2→1 但进张骤减、立直路线被毁（"吃完反而不好操作"）。

import (
	"testing"

	"github.com/fnyfree/QueHunHelper/util"
	"github.com/fnyfree/QueHunHelper/util/model"
)

// ─── 立直：无役手恒立直 ─────────────────────────────────────────────

func mkRiichi14(yaku []int, furiten float64, riichiPt, damaPt float64) util.Hand14AnalysisResultList {
	yt := map[int]struct{}{}
	for _, y := range yaku {
		yt[y] = struct{}{}
	}
	return util.Hand14AnalysisResultList{{Result13: &util.Hand13AnalysisResult{
		YakuTypes: yt, FuritenRate: furiten, RiichiPoint: riichiPt, DamaPoint: damaPt,
	}}}
}

// TestRiichiNoYakuFuriten 无役振听 + 剩牌<4 → 仍立直（修复前两道规则都会拦）
func TestRiichiNoYakuFuriten(t *testing.T) {
	pi := &model.PlayerInfo{LeftDrawTilesCount: 1} // 牌山将尽
	// 无役：只有立直/门清自摸（来自立直路线计算），振听
	l := mkRiichi14([]int{util.YakuRiichi, util.YakuTsumo}, 1, 5200, 2600)
	if !shouldRiichi(l, pi) {
		t.Fatal("无役振听听牌应立直（立直是唯一役路，自摸打点翻倍起）")
	}
	// 无役、不振听、剩牌少 → 也立直
	l2 := mkRiichi14([]int{util.YakuRiichi}, 0, 5200, 0)
	if !shouldRiichi(l2, pi) {
		t.Fatal("无役听牌（剩牌<4）应立直")
	}
}

// TestRiichiYakuFuritenKeptDama 有役振听 → 保持默听（换听解振听灵活性）
func TestRiichiYakuFuritenKeptDama(t *testing.T) {
	pi := &model.PlayerInfo{LeftDrawTilesCount: 10}
	l := mkRiichi14([]int{util.YakuRiichi, util.YakuYakuhai}, 1, 5200, 2600)
	if shouldRiichi(l, pi) {
		t.Fatal("有役振听应保持默听（策略不变）")
	}
}

// TestRiichiYakuNormalUnchanged 有役非振听：收益比较逻辑不变
func TestRiichiYakuNormalUnchanged(t *testing.T) {
	pi := &model.PlayerInfo{LeftDrawTilesCount: 10}
	if !shouldRiichi(mkRiichi14([]int{util.YakuRiichi, util.YakuYakuhai}, 0, 5200, 2600), pi) {
		t.Fatal("立直收益>默听收益应立直")
	}
	if shouldRiichi(mkRiichi14([]int{util.YakuRiichi, util.YakuYakuhai}, 0, 2000, 5200), pi) {
		t.Fatal("立直收益<默听收益应默听")
	}
}

// ─── 副露：牌效闸门 + 唯一对子保护 ─────────────────────────────────

// newMeldTestData 构造"他家（上家 seat=3）打出 tile、我方可吃/碰"的消息
func newMeldTestData(hand map[int]int, melds []*model.Meld, tile34 int) *majsoulRoundData {
	d := newTestMajsoulData()
	for t, c := range hand {
		d.counts[t] += c
	}
	d.players[0].melds = melds
	seat := 3
	isLiqi, moqie := false, false
	d.msg.Seat = &seat
	d.msg.Tile = util.Tile34ToStr(tile34)
	d.msg.IsLiqi = &isLiqi
	d.msg.Moqie = &moqie
	return d
}

// TestMeldGateBadChiRejected 东一局实测手牌：吃 1p3p+2p 向听降但牌效崩 → 过
// （修复前：只要向听降就吃）
func TestMeldGateBadChiRejected(t *testing.T) {
	// 2m3m 6s7s8s8s9s 1p3p4p6p 6z6z（13 张门清，双对子，五搭子）
	hand := map[int]int{1: 1, 2: 1, 23: 1, 24: 1, 25: 2, 26: 1, 9: 1, 11: 1, 12: 1, 14: 1, 32: 2}
	d := newMeldTestData(hand, nil, 10) // 上家打 2p（tile34=10）
	d.msg.Operation = &majsoulOperation{OperationList: []majsoulOperationItem{
		{Type: 2, Combination: []string{"1p|3p", "3p|4p"}},
	}}
	action := calcMeldAction(d, 10, false, 3, d.msg.Operation)
	if action.ActionType != "pass" {
		t.Fatalf("进张骤减的坏吃应被牌效闸门拦下，实际: %+v", action)
	}
}

// TestMeldGateGoodChiStillWorks 已副露（役确定）手牌的好吃仍执行
// （手牌 123m 46p 57s 99s 1z + 已碰发：一向听；上家打 5p → 吃 4p6p+5p 直接听牌）
func TestMeldGateGoodChiStillWorks(t *testing.T) {
	hand := map[int]int{0: 1, 1: 1, 2: 1, 12: 1, 14: 1, 22: 1, 24: 1, 26: 2, 27: 1}
	melds := []*model.Meld{{MeldType: model.MeldTypePon, Tiles: []int{32, 32, 32}}}
	d := newMeldTestData(hand, melds, 13) // 上家打 5p
	d.msg.Operation = &majsoulOperation{OperationList: []majsoulOperationItem{
		{Type: 2, Combination: []string{"4p|6p"}},
	}}
	action := calcMeldAction(d, 13, false, 3, d.msg.Operation)
	if action.ActionType != "chi" {
		t.Fatalf("役确定+吃后听牌的好吃应执行，实际: %+v", action)
	}
}

// TestMeldPonUniquePairProtected 碰掉唯一对子（非役牌、未听）→ 过
// （手牌 123m 456m 789p 5s 66s... 不：构造唯一对子场景 123m456m789m 12p 55s →
//
//	上家打 5s 碰后无对子）
func TestMeldPonUniquePairProtected(t *testing.T) {
	// 123m 456m 789m 12p 55s（13 张，唯一对子 55s）
	hand := map[int]int{0: 1, 1: 1, 2: 1, 3: 1, 4: 1, 5: 1, 6: 1, 7: 1, 8: 1, 9: 1, 10: 1, 22: 2}
	d := newMeldTestData(hand, nil, 22) // 上家打 5s
	d.msg.Operation = &majsoulOperation{OperationList: []majsoulOperationItem{
		{Type: 3, Combination: []string{"5s|5s"}},
	}}
	action := calcMeldAction(d, 22, false, 3, d.msg.Operation)
	if action.ActionType != "pass" {
		t.Fatalf("碰掉唯一对子（未听、非役牌）应被保护拦下，实际: %+v", action)
	}
}

func TestTacticalFoldDeterministicTieBreakAndRiichiTile(t *testing.T) {
	for trial := 0; trial < 20; trial++ {
		// 123m 566m 234p 78p 1z1z 5s（22=5s 为高危生张，27=1z 为现物 0 风险；1z 仅 2 张以避开孤张字牌歧义，确定性切 1z）
		d := newMeldTestData(map[int]int{0: 1, 1: 1, 2: 1, 4: 1, 5: 2, 10: 1, 11: 1, 12: 1, 15: 1, 16: 1, 27: 2, 22: 1}, nil, 22)
		d.players[0].discardTiles = make([]int, 11)
		oppRiver := []int{0, 8, 9, 17, 18, 26, 27, 28, 29, 30, 31, 32, 33, 1, 7}
		d.players[1].isReached = true
		d.players[1].discardTiles = append([]int(nil), oppRiver...)
		d.players[1].reachTileAtGlobal = len(oppRiver) - 1
		d.globalDiscardTiles = append([]int(nil), oppRiver...)
		d.roundData.dealer = 1

		pi := d.roundData.newModelPlayerInfo()
		sh, r14, _ := d.roundData.cachedShanten14(pi)
		chosen, folded := selectTacticalDiscardTile(d, pi, sh, r14, 22) // attack=5s(22) 高危生张
		if !folded || chosen != 27 {
			t.Fatalf("trial %d 应稳健切出立直现物 1z(27)，实际 folded=%v chosen=%d", trial, folded, chosen)
		}

		// ensureValidRiichiTile 确定性选取最小索引
		rTile := ensureValidRiichiTile(d, []string{"6m|1z"}, r14, 0)
		if rTile != 5 {
			t.Fatalf("trial %d ensureValidRiichiTile 应确定性选结果序/最小索引 6m(5)，实际 %d", trial, rTile)
		}
	}
}
