package main

// auto_action_test.go
// v3.15 修复批次的回归测试：
//   - Bug 3：吃/碰 combination 协议格式匹配（单元素管道串 + 赤5归一化）
//   - Bug 4：立直摸切的 moqie 标记透传
//   - Bug 5：无役守卫必须检查已有副露（役牌刻子放行 / 含幺九拦截）

import (
	"testing"

	"github.com/fnyfree/QueHunHelper/util/model"
)

// TestFindOpIndexChiCombination 多候选吃牌：combination 协议格式匹配应选对条目。
// 协议事实：operation_list 每条 combination 是单元素管道串（如 "3m|4m"，见
// replay_test.go 的 Combination: []string{"5m|5m"}）；旧代码构造两个独立元素
// ["7p","8p"] 恒匹配失败 → findOpIndex 回退到该 type 第一条 → 多选项时吃错组合。
func TestFindOpIndexChiCombination(t *testing.T) {
	op := &majsoulOperation{
		Seat: 0,
		OperationList: []majsoulOperationItem{
			{Type: 2, Combination: []string{"3m|4m"}},
			{Type: 2, Combination: []string{"4m|6m"}},
		},
	}
	// 吃 5m 用 4m6m 搭子 → 应选下标 1 而非 0
	if got := findOpIndex(op, opTypeChi, []string{"4m", "6m"}); got != 1 {
		t.Fatalf("多候选吃牌应选下标 1（4m6m），实际 %d", got)
	}
	// calcMeldAction 新构造格式（单元素管道串）同样匹配
	if got := findOpIndex(op, opTypeChi, []string{"4m|6m"}); got != 1 {
		t.Fatalf("管道串组合应选下标 1，实际 %d", got)
	}
	// 无匹配时回退同 type 第一条（保持原有 fallback 语义不变）
	if got := findOpIndex(op, opTypeChi, []string{"1m|2m"}); got != 0 {
		t.Fatalf("无匹配应回退第一条，实际 %d", got)
	}
}

// TestFindOpIndexPonRedFive 赤5归一化：碰 5p5p 应匹配协议的 "0p|5p"
func TestFindOpIndexPonRedFive(t *testing.T) {
	op := &majsoulOperation{
		Seat: 0,
		OperationList: []majsoulOperationItem{
			{Type: 3, Combination: []string{"0p|5p"}},
		},
	}
	if got := findOpIndex(op, opTypePon, []string{"5p", "5p"}); got != 0 {
		t.Fatalf("赤5归一化后应匹配 0p|5p，实际 %d", got)
	}
	// 反向：构造侧带赤5也能匹配
	if got := findOpIndex(op, opTypePon, []string{"0p", "5p"}); got != 0 {
		t.Fatalf("0p|5p 组合应匹配，实际 %d", got)
	}
	// 非同类不匹配
	if got := findOpIndex(op, opTypeChi, []string{"5p", "5p"}); got != -1 {
		t.Fatalf("type 不符应返回 -1，实际 %d", got)
	}
}

// TestMeldKeepsYakuPathExistingMelds 无役守卫必须检查已有副露（v3.15 两个方向的修复）。
func TestMeldKeepsYakuPathExistingMelds(t *testing.T) {
	// 场景 1（漏判→现在放行）：已有役牌刻子副露（碰白 5z），手牌含幺九且无役牌对子。
	// 旧实现不看 players[0].melds → 返回 false 白白 pass 掉改善向听的副露；
	// 修复后役恒在 → 应返回 true。
	d1 := &majsoulRoundData{}
	d1.roundData = newGame(d1)
	d1.players[0].melds = []*model.Meld{{Tiles: []int{31, 31, 31}}} // 已碰白
	d1.counts[0] = 1                                                // 1m
	d1.counts[27] = 1                                               // 1z
	// 本次副露目标牌 2m/5m/6m 均非役牌、均为中张
	if !meldKeepsYakuPath(d1, []int{1, 4, 5}) {
		t.Fatal("已有役牌刻子副露时，任何后续副露都保有役，应放行（漏判）")
	}

	// 场景 2（误判→现在拦截）：已有含幺九的副露（碰 9p），手牌全中张且无役牌对子。
	// 旧实现断幺分支只看 meldTiles 与手牌 → 返回 true 放行 → 无役听牌和不了；
	// 修复后已有副露含幺九 → 应返回 false。
	d2 := &majsoulRoundData{}
	d2.roundData = newGame(d2)
	d2.players[0].melds = []*model.Meld{{Tiles: []int{26, 26, 26}}} // 已碰 9p
	d2.counts[4] = 2                                                // 5m 对子
	d2.counts[13] = 1                                               // 5p
	if meldKeepsYakuPath(d2, []int{1, 4, 5}) {
		t.Fatal("已有副露含幺九牌时断幺不成立，应拦截（误判）")
	}
}
