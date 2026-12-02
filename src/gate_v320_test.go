package main

// gate_v320_test.go —— v3.20 副露闸门修正回归测试（M1 负值反转 + M2 候选连坐 + L3）
//
// M1：旧闸门 best < cur*0.8 在 cur13.MixedRoundPoint<=0（开放垃圾手）时阈值反转，
//     任何改善型副露都被误拦；修正为仅 cur>0 才拦（cur<=0 的速度型副露放行）。
// M2：旧实现只检查 results14[0]，头部候选被任一守卫拦下时后面更可行的候选被
//     连坐整体放弃；修正为遍历候选取第一个通过全部守卫者。

import (
	"testing"

	"github.com/fnyfree/QueHunHelper/util"
	"github.com/fnyfree/QueHunHelper/util/model"
)

// TestMeldGateNegativeCurSpeedMeldAllowed M1：负 cur 垃圾手（已吃 123m 开放）的
// 改善型副露必须放行（旧闸门 -823 < -928*0.8=-742 会误拦）。
// 手牌：4p5p6p 6z6z 4s5s 1m 9m 2p + 已吃 123m（向听 2，cur 局收支 -928），
// 上家打 6s(23) -> 吃 4s5s+6s 后 1 向听（候选局收支 -823）。
func TestMeldGateNegativeCurSpeedMeldAllowed(t *testing.T) {
	hand := map[int]int{12: 1, 13: 1, 14: 1, 32: 2, 21: 1, 22: 1, 0: 1, 8: 1, 9: 1}
	melds := []*model.Meld{{MeldType: model.MeldTypeChi, Tiles: []int{0, 1, 2}}}
	d := newMeldTestData(hand, melds, 23) // 上家打 6s
	d.msg.Operation = &majsoulOperation{OperationList: []majsoulOperationItem{
		{Type: 2, Combination: []string{"4s|5s"}},
	}}
	// 前置校验：本手牌确实是"负 cur、候选更负"的 M1 场景（若引擎数据变化需换手牌）
	pi := d.roundData.newModelPlayerInfo()
	cur13 := util.CalculateShantenWithImproves13(pi)
	meldShanten, results14, _ := util.CalculateMeld(pi, 23, false, true)
	if cur13.MixedRoundPoint > 0 {
		t.Fatalf("前置失败：cur 局收支应为负，实际 %.0f", cur13.MixedRoundPoint)
	}
	if len(results14) == 0 || results14[0].Result13.MixedRoundPoint > cur13.MixedRoundPoint*0.8 {
		t.Fatalf("前置失败：候选应处于旧闸门误拦区间 cur=%.0f cand=%.0f",
			cur13.MixedRoundPoint, results14[0].Result13.MixedRoundPoint)
	}
	if meldShanten >= cur13.Shanten {
		t.Fatalf("前置失败：副露应改善向听 %d -> %d", cur13.Shanten, meldShanten)
	}
	action := calcMeldAction(d, 23, false, 3, d.msg.Operation)
	if action.ActionType != "chi" {
		t.Fatalf("负 cur 垃圾手的改善型副露应放行（M1 修复），实际: %+v", action)
	}
}

// TestMeldLaterCandidateNotGuiltyByAssociation M2：头部候选匹配不到 operation_list
// 条目（如赤宝牌/组合差异）时不得连坐后面可匹配的候选。
// 手牌 3m4m 6m7m 5p6p7p 3s3s4s4s5s5s（向听 1），上家打 5m；results14 首个候选为
// 4m6m 嵌张吃，但 operation_list 只提供 6m|7m 的吃条目：
// 旧实现取 results14[0]（4m6m）-> findOpIndex 失败 -> 整体 passAction（连坐）；
// 新实现应跳过 4m6m/3m4m，选中 6m7m 的吃。
func TestMeldLaterCandidateNotGuiltyByAssociation(t *testing.T) {
	hand := map[int]int{2: 1, 3: 1, 5: 1, 6: 1, 12: 1, 13: 1, 14: 1, 21: 2, 22: 2, 23: 2}
	d := newMeldTestData(hand, nil, 4) // 上家打 5m
	d.msg.Operation = &majsoulOperation{OperationList: []majsoulOperationItem{
		{Type: 2, Combination: []string{"6m|7m"}},
	}}
	// 前置校验：首个候选确实不是 6m7m（否则无连坐场景）
	pi := d.roundData.newModelPlayerInfo()
	_, results14, _ := util.CalculateMeld(pi, 4, false, true)
	if len(results14) == 0 {
		t.Fatal("前置失败：应有副露候选")
	}
	first := results14[0].OpenTiles
	if len(first) == 2 && first[0] == 5 && first[1] == 6 {
		t.Fatalf("前置失败：首个候选不应是 6m7m，实际 %v", first)
	}
	action := calcMeldAction(d, 4, false, 3, d.msg.Operation)
	if action.ActionType != "chi" || action.OpType != opTypeChi {
		t.Fatalf("后面的 6m7m 候选应被选中执行（不连坐），实际: %+v", action)
	}
}

// TestHandHasNoRonYakuDaburiiExcluded L3：双立直（YakuDaburii）依附立直宣言，
// 不能作为荣和役 -> 排除集合应包含它（只有立直/双立直/自摸的手仍是"无役荣和不可"）
func TestHandHasNoRonYakuDaburiiExcluded(t *testing.T) {
	mk := func(yaku ...int) *util.Hand13AnalysisResult {
		yt := map[int]struct{}{}
		for _, y := range yaku {
			yt[y] = struct{}{}
		}
		return &util.Hand13AnalysisResult{YakuTypes: yt}
	}
	if !handHasNoRonYaku(mk(util.YakuRiichi, util.YakuTsumo, util.YakuDaburii)) {
		t.Fatal("只有立直/双立直/自摸的手应判为无荣和役")
	}
	if handHasNoRonYaku(mk(util.YakuRiichi, util.YakuDaburii, util.YakuYakuhai)) {
		t.Fatal("含役牌的手是有效荣和役路")
	}
}
