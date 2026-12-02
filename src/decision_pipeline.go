package main

import (
	"fmt"
	"strings"

	"github.com/fnyfree/QueHunHelper/util"
)

// decision_pipeline.go —— 阶段 4 结构化决策依据与规则理由码
// 为每一手切牌 / 立直 / 鸣牌 / 跳过 / 副露后切牌赋予明确的 ReasonCode 与可读 Reason，
// 既在游戏内 HUD / 管理页透明展示“为什么这样打”，又支持阶段 1 回放基准的自动化回归断言。

func annotateAttackReason(action *AutoAction, shanten int) {
	if action == nil {
		return
	}
	if action.committeeUsed {
		action.ReasonCode = "committee"
		action.Reason = fmt.Sprintf("委员会融合(%s·%.2f)", strings.Join(action.committeeEngines, "+"), action.committeeScore)
		return
	}
	if shanten < 0 {
		action.ReasonCode = "kataten_keep"
		action.Reason = "片听无役端维持听牌"
		return
	}
	if shanten == 0 {
		action.ReasonCode = "tenpai_best"
		action.Reason = "听牌打点与和率最优"
		return
	}
	action.ReasonCode = "efficiency"
	action.Reason = fmt.Sprintf("%d向听牌效最优", shanten)
}

func annotateTacticalDefenseReason(action *AutoAction, origTile34, chosenTile34 int, folded bool, riskTables riskInfoList) {
	if action == nil {
		return
	}
	if !folded && chosenTile34 == origTile34 {
		return
	}
	var origRisk, newRisk float64
	if len(riskTables) > 1 {
		mr := riskTables.mixedRiskTable()
		if origTile34 >= 0 && origTile34 < len(mr) {
			origRisk = mr[origTile34]
		}
		if chosenTile34 >= 0 && chosenTile34 < len(mr) {
			newRisk = mr[chosenTile34]
		}
	}
	origZH := "?"
	if origTile34 >= 0 && origTile34 < len(util.MahjongZH) {
		origZH = util.MahjongZH[origTile34]
	}
	if folded {
		action.ReasonCode = "tactical_fold"
		action.Reason = fmt.Sprintf("战术弃和(原%s危%.0f%%→安牌%.0f%%)", origZH, origRisk, newRisk)
		return
	}
	action.ReasonCode = "tactical_safe_keep"
	action.Reason = fmt.Sprintf("兜牌保向听(原%s危%.0f%%→%.0f%%)", origZH, origRisk, newRisk)
}

func annotateDamaSuffix(action *AutoAction) {
	if action == nil || action.Reason == "" {
		return
	}
	if !strings.Contains(action.Reason, "默听") {
		action.Reason += " · 默听"
	}
}

func annotatePassReason(action *AutoAction) {
	if action == nil || action.ActionType != "pass" {
		return
	}
	switch {
	case action.PassReason == "no-improve":
		action.ReasonCode = "pass_no_improve"
		action.Reason = "副露后向听不进，保持门清"
	case action.PassReason == "riichi-defense":
		action.ReasonCode = "pass_riichi_defense"
		action.Reason = "他家已立直，弃鸣优先防守"
	case strings.HasPrefix(action.PassReason, "cands-rejected:"):
		action.ReasonCode = "pass_guard_rejected"
		switch {
		case strings.Contains(action.PassReason, "yaku=") && !strings.Contains(action.PassReason, "yaku=0"):
			action.Reason = "役路守卫拦截（防无役听牌）"
		case strings.Contains(action.PassReason, "pair=") && !strings.Contains(action.PassReason, "pair=0"):
			action.Reason = "唯一对子守卫拦截（防失去雀头）"
		case strings.Contains(action.PassReason, "eff=") && !strings.Contains(action.PassReason, "eff=0"):
			action.Reason = "牌效/打点守卫拦截（门清期望更优）"
		default:
			action.Reason = "鸣牌组合守卫拦截"
		}
	default:
		action.ReasonCode = "pass"
		action.Reason = "放弃鸣牌"
	}
}

func annotateMeldReason(action *AutoAction, meldShanten int, isYakuhaiPon, isHonitsu, goodSpeedMeld bool, waitsCnt int) {
	if action == nil {
		return
	}
	switch {
	case meldShanten == 0:
		action.ReasonCode = "meld_tenpai"
		action.Reason = "鸣牌即听牌"
	case isYakuhaiPon:
		action.ReasonCode = "meld_yakuhai"
		action.Reason = "役牌碰确定有役提速"
	case isHonitsu:
		action.ReasonCode = "meld_honitsu"
		action.Reason = "混一色/清一色染手推进"
	case goodSpeedMeld:
		action.ReasonCode = "meld_speed"
		action.Reason = fmt.Sprintf("宽进张提速副露(%d枚进张)", waitsCnt)
	default:
		action.ReasonCode = "meld_value"
		action.Reason = "副露后向听与局收支更优"
	}
}
