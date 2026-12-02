package main

import (
	"fmt"
	"math"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/fnyfree/QueHunHelper/engine"
	"github.com/fnyfree/QueHunHelper/util"
	"github.com/fnyfree/QueHunHelper/util/model"
)

// AutoAction 是纯指导模式下展示给 HUD 与管理台的推荐操作建议。
type AutoAction struct {
	// 动作类型: "discard"/"riichi"/"tsumo"/"ron"/"chi"/"pon"/"pass"/"none"
	ActionType string `json:"action_type"`
	// 建议出牌/立直指定的牌，如 "1m"、"0p"（赤5饼）
	Tile string `json:"tile,omitempty"`
	// 摸切标记：所切牌为刚摸入的牌时为 true
	Moqie bool `json:"moqie,omitempty"`
	// lq.OptionalOperation 的 type 编号（1=切 2=吃 3=碰 5=大明杠 7=立直 8=自摸 9=荣和）
	OpType int `json:"op_type,omitempty"`
	// operation_list 中所选条目的下标（吃/碰/杠多选一时用于消歧）
	OpIndex int `json:"op_index,omitempty"`
	// ActionType=="pass" 时的拒绝原因码（鸣牌接受率/拒绝原因分布可观测）：
	// no-improve / riichi-defense / cands-rejected:eff=N,pair=N,yaku=N,combo=N
	PassReason string `json:"pass_reason,omitempty"`
	// 决策依据标签（供 HUD / 管理页展示及回放测试断言）
	ReasonCode string `json:"reason_code,omitempty"`
	Reason     string `json:"reason,omitempty"`

	// 委员会决策元数据（不序列化给浏览器；决策日志/管理页 /admin/engines 用）
	committeeEngines []string  // 本次胜出的融合贡献引擎名
	committeeScore   float64   // 本次选择的融合分
	committeeUsed    bool      // 本次决策是否来自多引擎委员会
	computedAt       time.Time // 决策计算完成时刻（非序列化）

	// 决策代际（不序列化）：calcAutoAction 盖章当时的 decisionEpoch，
	// actionPusher 消费时与当前值比对，不等则丢弃。
	epoch      int64
	decisionID int64 // 关联 DecisionEntry.ID
}

var noAction = &AutoAction{ActionType: "none"}

// 雀魂 lq.OptionalOperation type 枚举
const (
	opTypeDiscard = 1
	opTypeChi     = 2
	opTypePon     = 3
	opTypeAnGang  = 4
	opTypeMinGang = 5
	opTypeAddGang = 6
	opTypeRiichi  = 7
	opTypeZimo    = 8
	opTypeRon     = 9
	opTypeKyuushu = 10
	opTypeKita    = 11 // 三麻拔北宝牌
)

// passAction 建议放弃当前副露/荣和邀请。
func passAction(reason string) *AutoAction {
	act := &AutoAction{
		ActionType: "pass",
		OpType:     0,
		OpIndex:    0,
		PassReason: reason,
	}
	annotatePassReason(act)
	return act
}

// calcAutoAction 根据当前游戏状态计算指导建议决策
// 在 runAnalysisMajsoulMessageTask 处理完消息后调用。
func calcAutoAction(d *majsoulRoundData) *AutoAction {
	startedAt := time.Now()
	action := calcAutoActionInner(d)
	if action.ActionType != "none" {
		action.epoch = decisionEpoch.Load()
		action.computedAt = startedAt
	}
	return action
}

func calcAutoActionInner(d *majsoulRoundData) *AutoAction {
	if d == nil || d.msg == nil || d.roundData == nil {
		return noAction
	}

	// ── 决策入口手牌防护：张数非法（%3==0 或 >14）绝不进向听计算 ──
	// 这是应用层不变量防护（core.go）失效时的最后防线：宁可丢当回合决策
	//（服务器替打收敛 + 漂移自愈重建），也不让 15 张手牌喂进
	// CalculateShanten panic 导致整局托管（实测事故形态）。
	// n==0（局间/对局后的大厅帧）是合法空态：静默 noAction，不计数不刷屏
	if n := util.CountOfTiles34(d.roundData.counts); n > 0 && (n%3 == 0 || n > 14) {
		noteHandDrift("决策入口（张数非法）", n, d.roundData.counts)
		return noAction
	}

	// ── 自家碰/吃成功确认：服务器不再送出牌提示帧，必须主动决策 ──
	//（否则碰完永久卡住等提示——真实对局实测复现的卡死 bug）
	if d.IsSelfPonChi() {
		if n := util.CountOfTiles34(d.roundData.counts); n%3 != 2 {
			noteHandDrift("碰吃后切牌（张数非法）", n, d.roundData.counts)
			return noAction
		}
		return calcPostMeldDiscardAction(d)
	}

	// ── 新一局亲家开局：NewRound 自带 14 张起手 + 切牌操作，无摸牌帧 ──
	// 亲家开局服务器不发 DealTile，被动等待提示帧会卡满整个开局窗口
	//（东二局实测卡 29 秒，靠人工出牌救回）；正常出牌决策与摸牌路径完全一致。
	if d.IsSelfNewRoundDealer() {
		if n := util.CountOfTiles34(d.roundData.counts); n%3 != 2 {
			noteHandDrift("亲家开局切牌（张数非法）", n, d.roundData.counts)
			return noAction
		}
		return calcDiscardAction(d, d.msg.Operation)
	}

	// ── 自家摸牌，需要出牌/自摸和/立直 ───────────────────────────
	if d.IsSelfDraw() {
		if n := util.CountOfTiles34(d.roundData.counts); n%3 != 2 {
			noteHandDrift("摸牌后切牌（张数非法）", n, d.roundData.counts)
			return noAction
		}
		return calcDiscardAction(d, d.msg.Operation)
	}

	// ── 他家出牌，判断是否鸣牌/荣和 ─────────────────────────────
	if d.IsDiscard() {
		who, discardTile, isRedFive, _, _, canBeMeld, _ := d.ParseDiscard()
		// 只有他家出牌且操作窗口出现时才需要决策
		if who != 0 && canBeMeld {
			if n := util.CountOfTiles34(d.roundData.counts); n%3 != 1 {
				noteHandDrift("鸣牌决策（张数非法）", n, d.roundData.counts)
				return noAction
			}
			return calcMeldAction(d, discardTile, isRedFive, who, d.msg.Operation)
		}
	}

	// ── 他家加杠/暗杠/拔北时的抢杠/抢北荣和机会（opTypeRon=9） ──
	if (d.IsOpen() || d.IsNukiDora()) && d.msg.Operation != nil {
		if findOpItem(d.msg.Operation, opTypeRon) != nil {
			return &AutoAction{
				ActionType: "ron",
				OpType:     opTypeRon,
				OpIndex:    0,
				ReasonCode: "ron",
				Reason:     "抢杠/抢北荣和",
			}
		}
	}

	return noAction
}

// findOpItem 返回 operation_list 中首个匹配指定 type 的条目（用于存在性检查或读取立直 combination）。
func findOpItem(op *majsoulOperation, opType int) *majsoulOperationItem {
	if op == nil {
		return nil
	}
	for i := range op.OperationList {
		if op.OperationList[i].Type == opType {
			return &op.OperationList[i]
		}
	}
	return nil
}

// findOpCombIndex 在 operation_list 中查找指定 opType 对应的组合下标（即雀魂 ReqChiPengGang.index 语义：
// 同一 type 下所有 combination 的 0-based 序号，而非 operation_list 的外层下标）。
//
// 兼容两种协议形态：
//  1. 标准雀魂形态：同 type 合并为一条 OptionalOperation，其 Combination 有多项
//     （如 {type:2, combination:["3m|4m","4m|6m"]} → 匹配 "4m|6m" 返回 1）；
//     同时当 operation_list=[{type:2,...},{type:3,...}] 选碰时，碰的组合序号正确返回 0 而非 1。
//  2. 分拆条目形态（历史单测兼容）：同 type 分散在多条 OptionalOperation，每条 1 个 combination
//     → 累计 combIdx 同样返回 0, 1, ...
//
// exact=true 时要求 combination 精确命中（未命中返回 -1，供 calcMeldAction 跳过不匹配的候选）；
// exact=false 时若存在该 type 但组合未命中则回退 0。
func findOpCombIndex(op *majsoulOperation, opType int, combination []string, exact bool) int {
	if op == nil {
		return -1
	}
	foundType := false
	combIdx := 0
	for _, item := range op.OperationList {
		if item.Type != opType {
			continue
		}
		foundType = true
		if combination == nil {
			return 0
		}
		for _, combStr := range item.Combination {
			if singleCombinationMatch(combStr, combination) {
				return combIdx
			}
			combIdx++
		}
	}
	if !foundType || (exact && combIdx > 0) {
		return -1
	}
	return 0
}

// findOpIndex 兼容入口（combination 非空时优先匹配组合下标，未匹配回退同 type 首项 0）
func findOpIndex(op *majsoulOperation, opType int, combination []string) int {
	return findOpCombIndex(op, opType, combination, false)
}

// singleCombinationMatch 判断单条协议 combination 字符串（如 "3m|4m"、"0p|5p"）是否与目标组合一致
func singleCombinationMatch(combStr string, b []string) bool {
	if combStr == "" {
		return false
	}
	return combinationMatch([]string{combStr}, b)
}

// combinationMatch 判断雀魂 operation 的 combination 是否与给定组合一致。
// v3.15 宽容比较：协议中每条 combination 是单元素管道串（如 "7p|8p"、"0p|5p"），
// 但为兼容历史/异常数据（独立多元素数组、混用分隔等），统一把双方每个元素按
// "|" 拆开后经 normalizeTileStr 归一化（赤5→5）再做多重集比较。
// 不原地修改调用方切片（先拷贝再排序）。a 为空时保持原有返回 false 的行为。
func combinationMatch(a, b []string) bool {
	if len(a) == 0 {
		return false
	}
	var as, bs []string
	for _, s := range a {
		as = append(as, strings.Split(s, "|")...)
	}
	for _, s := range b {
		bs = append(bs, strings.Split(s, "|")...)
	}
	if len(as) != len(bs) {
		return false
	}
	for i := range as {
		as[i] = normalizeTileStr(as[i])
	}
	for i := range bs {
		bs[i] = normalizeTileStr(bs[i])
	}
	sort.Strings(as)
	sort.Strings(bs)
	for i := range as {
		if as[i] != bs[i] {
			return false
		}
	}
	return true
}

// normalizeTileStr 把赤宝牌（0m/0p/0s）视作对应的 5，便于组合比较
func normalizeTileStr(t string) string {
	if len(t) == 2 && t[0] == '0' {
		return "5" + t[1:2]
	}
	return t
}

// calcDiscardAction 自家摸牌后的出牌/立直/自摸/拔北决策（基于 operation_list）
func calcDiscardAction(d *majsoulRoundData, op *majsoulOperation) *AutoAction {
	playerInfo := d.roundData.newModelPlayerInfo()

	shanten, results14, incResults14 := d.roundData.cachedShanten14(playerInfo)

	// 1. 自摸机会优先：操作列表提供自摸（opTypeZimo=8）即自摸
	if findOpItem(op, opTypeZimo) != nil {
		return &AutoAction{
			ActionType: "tsumo",
			OpType:     opTypeZimo,
			OpIndex:    0,
			ReasonCode: "tsumo",
			Reason:     "自摸和牌",
		}
	}
	// 注意：若 shanten == -1 但服务器未提供 opTypeZimo（例如副露后片听摸到无役端的假和牌型），
	// 只要服务器下发了 opTypeDiscard，就必须从 incShantenResults14 中选牌切出而不能返回 noAction！
	if shanten == -1 && findOpItem(op, opTypeDiscard) == nil {
		return noAction
	}

	// 2. 三麻拔北宝牌（opTypeKita=11）：手中有 4z（北）且提供拔北操作时优先拔北
	if findOpItem(op, opTypeKita) != nil && d.counts[30] > 0 {
		_, moqie := resolveDiscardTileAndMoqie(d, 30)
		return &AutoAction{
			ActionType: "kita",
			Tile:       "4z",
			Moqie:      moqie,
			OpType:     opTypeKita,
			OpIndex:    0,
			ReasonCode: "kita_3p",
			Reason:     "三麻拔北宝牌(+1番)",
		}
	}

	// 3. 自家已立直（锁手状态）：若因暗杠等弹窗导致客户端未自动摸切，只允许摸切刚摸入的牌
	if len(d.roundData.players) > 0 && d.roundData.players[0].isReached {
		if findOpItem(op, opTypeDiscard) != nil {
			rawTile := d.msg.Tile
			if rawTile == "" && d.lastDrawnTile34 >= 0 {
				rawTile, _ = resolveDiscardTileAndMoqie(d, d.lastDrawnTile34)
			}
			if rawTile != "" {
				return &AutoAction{
					ActionType: "discard",
					Tile:       rawTile,
					Moqie:      true,
					OpType:     opTypeDiscard,
					OpIndex:    0,
					ReasonCode: "riichi_locked",
					Reason:     "立直锁手摸切",
				}
			}
		}
		return noAction
	}

	tile34 := simpleBestDiscardTileFromResults(playerInfo, shanten, results14, incResults14)
	if tile34 < 0 {
		// 兜底：若因服务中途重启等原因导致内存手牌不足 14 张而无法常规何切，
		// 只要服务器要求切牌且当前帧携带摸入牌，给出摸切建议
		if findOpItem(op, opTypeDiscard) != nil && d.msg != nil && d.msg.Tile != "" {
			return &AutoAction{
				ActionType: "discard",
				Tile:       d.msg.Tile,
				Moqie:      true,
				OpType:     opTypeDiscard,
				OpIndex:    0,
				ReasonCode: "fallback_tsumogiri",
				Reason:     "残手保底摸切建议",
			}
		}
		return noAction
	}

	// 多引擎并行牌效委员会：开启且可用时用融合结果覆盖（守卫：必须为手牌中的牌）
	committeeUsed, committeeEngines, committeeScore := false, []string(nil), 0.0
	if pool := getEnginePool(); pool != nil && pool.Enabled() {
		if t34, engs, sc := calcCommitteeDiscardTile(d); t34 >= 0 && d.counts[t34] > 0 {
			tile34 = t34
			committeeUsed = true
			committeeEngines = engs
			committeeScore = sc
		}
	}

	origAttackTile34 := tile34
	// 4. 动态攻防转换（Push/Fold）：当场上有他家立直或高危副露，且自家手牌向听远/巡目深/首推牌极危险时，自动切换为切安牌弃和
	tile34, folded := selectTacticalDiscardTile(d, playerInfo, shanten, results14, tile34)

	// 向听=0（听牌）、未弃和、未鸣牌且未立直 → 考虑立直（需操作列表提供立直选项）
	// 注意：若上一步已决策拆听弃和（folded==true），绝不得被此处强行推翻改打高危牌立直！
	hasRiichiOption := false
	if shanten == 0 && !folded && !playerInfo.IsNaki() && !playerInfo.IsRiichi {
		if riichiItem := findOpItem(op, opTypeRiichi); riichiItem != nil {
			hasRiichiOption = true
			// 按实际选中的切牌 tile34 评估立直/默听（而非盲取 results14[0]）
			var evalList util.Hand14AnalysisResultList
			for _, r := range results14 {
				if r.DiscardTile == tile34 {
					evalList = util.Hand14AnalysisResultList{r}
					break
				}
			}
			if len(evalList) > 0 && shouldRiichi(evalList, playerInfo) {
				riichiTile34 := ensureValidRiichiTile(d, riichiItem.Combination, evalList, tile34)
				// 若选中的切牌合法可立直才立直（不因组合不匹配把安全兜牌反向改回高危牌）
				if isTileInRiichiComb(riichiItem.Combination, riichiTile34) {
					tileName, moqie := resolveDiscardTileAndMoqie(d, riichiTile34)
					action := &AutoAction{
						ActionType: "riichi",
						Tile:       tileName,
						Moqie:      moqie,
						OpType:     opTypeRiichi,
						OpIndex:    0,
						ReasonCode: "riichi_declare",
						Reason:     "立直宣言（打点与和率期望更优）",
					}
					if committeeUsed {
						action.committeeUsed = true
						action.committeeEngines = committeeEngines
						action.committeeScore = committeeScore
					}
					recordLiveSelfLearnDecision(d, riichiTile34)
					return action
				}
			}
		}
	}

	// 普通切牌（精确区分赤5 "0m"/"0p"/"0s" 与普通5 "5m"/"5p"/"5s" 及对应 moqie）
	if findOpItem(op, opTypeDiscard) != nil {
		tileName, moqie := resolveDiscardTileAndMoqie(d, tile34)
		action := &AutoAction{
			ActionType: "discard",
			Tile:       tileName,
			Moqie:      moqie,
			OpType:     opTypeDiscard,
			OpIndex:    0,
		}
		if committeeUsed {
			action.committeeUsed = true
			action.committeeEngines = committeeEngines
			action.committeeScore = committeeScore
		}
		annotateAttackReason(action, shanten)
		annotateTacticalDefenseReason(action, origAttackTile34, tile34, folded, d.roundData.cachedRiskTables())
		if hasRiichiOption && !folded {
			annotateDamaSuffix(action)
		}
		recordLiveSelfLearnDecision(d, tile34)
		return action
	}

	return noAction
}

// calcPostMeldDiscardAction 自家碰/吃成功后的切牌决策（含攻防转换、食替禁手过滤与赤5精确牌码还原）。
func calcPostMeldDiscardAction(d *majsoulRoundData) *AutoAction {
	playerInfo := d.roundData.newModelPlayerInfo()

	shanten, results14, incResults14 := d.roundData.cachedShanten14(playerInfo)
	tile34 := simpleBestDiscardTileFromResults(playerInfo, shanten, results14, incResults14)
	if tile34 < 0 {
		return noAction
	}
	committeeUsed, committeeEngines, committeeScore := false, []string(nil), 0.0
	if pool := getEnginePool(); pool != nil && pool.Enabled() {
		if t34, engs, sc := calcCommitteeDiscardTile(d); t34 >= 0 && d.counts[t34] > 0 {
			tile34 = t34
			committeeUsed = true
			committeeEngines = engs
			committeeScore = sc
		}
	}
	origAttackTile34 := tile34
	// 副露后同样应用攻防转换（若对手已立直且进攻切牌高危，优先切安牌）
	tile34, folded := selectTacticalDiscardTile(d, playerInfo, shanten, results14, tile34)
	// 过滤食替（Kuikae）禁手牌：吃/碰后同巡不得切出被鸣同种牌或筋食替牌
	forbidden := calcKuikaeForbiddenTiles(d)
	kuikaeAvoided := false
	if forbidden[tile34] {
		kuikaeAvoided = true
		if folded {
			// 弃和态下被食替禁手时，在所有非禁手牌里选综合放铳率最低的
			riskTables := d.roundData.cachedRiskTables()
			var mixedRisk riskTable
			if len(riskTables) > 1 {
				mixedRisk = riskTables.mixedRiskTable()
			}
			bestT, bestR := -1, 1e9
			for t, c := range d.counts {
				if c <= 0 || forbidden[t] {
					continue
				}
				r := 0.0
				if mixedRisk != nil {
					r = mixedRisk[t]
				}
				if bestT < 0 || r < bestR {
					bestT, bestR = t, r
				}
			}
			if bestT >= 0 {
				tile34 = bestT
			}
		} else {
			for _, r := range results14 {
				if !forbidden[r.DiscardTile] && d.counts[r.DiscardTile] > 0 {
					tile34 = r.DiscardTile
					break
				}
			}
			if forbidden[tile34] {
				for t, c := range d.counts {
					if c > 0 && !forbidden[t] {
						tile34 = t
						break
					}
				}
			}
		}
	}
	tileName, _ := resolveDiscardTileAndMoqie(d, tile34)
	action := &AutoAction{
		ActionType: "discard",
		Tile:       tileName,
		OpType:     opTypeDiscard,
		OpIndex:    0,
	}
	if committeeUsed {
		action.committeeUsed = true
		action.committeeEngines = committeeEngines
		action.committeeScore = committeeScore
	}
	annotateAttackReason(action, shanten)
	annotateTacticalDefenseReason(action, origAttackTile34, tile34, folded, d.roundData.cachedRiskTables())
	if kuikaeAvoided {
		action.ReasonCode = "post_meld_kuikae"
		action.Reason = "副露后切牌(规避食替禁手)"
	} else if action.ReasonCode == "efficiency" || action.ReasonCode == "tenpai_best" {
		action.ReasonCode = "post_meld_discard"
		action.Reason = "副露后切牌 · " + action.Reason
	}
	recordLiveSelfLearnDecision(d, tile34)
	return action
}

// resolveDiscardTileAndMoqie 将 0..33 的 tile34 还原为雀魂服务器要求的精确牌码（区分 "0m"/"0p"/"0s" 与 "5m"/"5p"/"5s"）
// 并精确计算 moqie（所切具体牌码是否为本回合刚摸入的那张牌）。
// 彻底解决摸入赤5（如 "0s"）却发送普通 "5s" 导致服务器静默拒收、卡满 25s 读秒的暗病。
func resolveDiscardTileAndMoqie(d *majsoulRoundData, tile34 int) (tileCode string, moqie bool) {
	if tile34 < 0 || tile34 >= 34 {
		return "", false
	}
	normCode := util.Tile34ToStr(tile34)
	if d == nil || d.roundData == nil {
		return normCode, false
	}

	// 判定本回合刚摸入的牌（优先取 roundData 在 analysis 时记录的真值，兜底取 msg）
	drawnTile34 := d.lastDrawnTile34
	drawnIsRed := d.lastDrawnIsRed
	if drawnTile34 < 0 && d.msg != nil {
		if d.IsSelfNewRoundDealer() {
			tiles := d.normalTiles(d.msg.Tiles)
			if len(tiles) > 0 {
				drawnTile34, drawnIsRed = d.mustParseMajsoulTile(tiles[len(tiles)-1])
			}
		} else if d.IsSelfDraw() {
			drawnTile34, drawnIsRed, _ = d.ParseSelfDraw()
		}
	}

	// 非 5m/5p/5s：牌码唯一
	if tile34 >= 27 || tile34%9 != 4 {
		return normCode, drawnTile34 == tile34
	}

	// 5m/5p/5s（tile34 = 4, 13, 22）：需精确区分普通五（5x）与赤五（0x）
	suit := tile34 / 9
	redCode := "0" + normCode[1:]
	totalInHand := d.counts[tile34]
	redInHand := d.handRedFives[suit]
	if redInHand == 0 && drawnTile34 == tile34 && drawnIsRed {
		redInHand = 1
	}
	normInHand := totalInHand - redInHand

	// 只要手中有普通五（normInHand > 0），永远优先切普通五、保留赤五宝牌！
	if normInHand > 0 {
		// 若刚摸入的是普通五，则摸切该普通五（moqie=true）；
		// 若刚摸入的是赤五（drawnIsRed=true），则是留赤五、从 13 张手牌切普通五（moqie=false）！
		isMoqie := (drawnTile34 == tile34 && !drawnIsRed)
		return normCode, isMoqie
	}

	// 手里没有普通五（全为赤五）：必须发 "0m"/"0p"/"0s"！
	isMoqie := (drawnTile34 == tile34 && drawnIsRed)
	return redCode, isMoqie
}

// isTileInRiichiComb 判断给定 tile34 是否在立直可切列表内（列表为空时放行）
func isTileInRiichiComb(comb []string, tile34 int) bool {
	if len(comb) == 0 {
		return true
	}
	for _, s := range comb {
		for _, part := range strings.Split(s, "|") {
			if t34, _, err := util.StrToTile34(part); err == nil && t34 == tile34 {
				return true
			}
		}
	}
	return false
}

// ensureValidRiichiTile 校验立直宣言切牌是否在服务器给定的可立直切牌列表（combination）内
func ensureValidRiichiTile(d *majsoulRoundData, comb []string, results14 util.Hand14AnalysisResultList, chosen34 int) int {
	if len(comb) == 0 {
		return chosen34
	}
	allowed := map[int]bool{}
	for _, s := range comb {
		for _, part := range strings.Split(s, "|") {
			if t34, _, err := util.StrToTile34(part); err == nil && t34 >= 0 {
				allowed[t34] = true
			}
		}
	}
	if len(allowed) == 0 || allowed[chosen34] {
		return chosen34
	}
	for _, r := range results14 {
		if allowed[r.DiscardTile] && d.counts[r.DiscardTile] > 0 {
			return r.DiscardTile
		}
	}
	for t34 := 0; t34 < 34; t34++ {
		if allowed[t34] && d.counts[t34] > 0 {
			return t34
		}
	}
	return chosen34
}

// calcKuikaeForbiddenTiles 计算吃/碰后的食替（Kuikae）禁手牌（tile34 集合）
func calcKuikaeForbiddenTiles(d *majsoulRoundData) map[int]bool {
	out := map[int]bool{}
	if d == nil || d.msg == nil {
		return out
	}
	// 1) 优先合并服务器在 ActionChiPengGang.operation_list(type=1) 的 combination 中直接下发的禁切牌列表
	if d.msg.Operation != nil {
		for _, item := range d.msg.Operation.OperationList {
			if item.Type == opTypeDiscard {
				for _, s := range item.Combination {
					for _, part := range strings.Split(s, "|") {
						if t34, _, err := util.StrToTile34(part); err == nil && t34 >= 0 {
							out[t34] = true
						}
					}
				}
			}
		}
	}
	if d.msg.Tiles == nil || len(d.msg.Froms) == 0 {
		return out
	}
	rawTiles := d.normalTiles(d.msg.Tiles)
	if len(rawTiles) != 3 || len(d.msg.Froms) != 3 {
		return out
	}
	calledIdx := -1
	var selfTiles []int
	var called34 int
	for i, seat := range d.msg.Froms {
		t34, _ := d.mustParseMajsoulTile(rawTiles[i])
		if d.parseWho(seat) != 0 {
			calledIdx = i
			called34 = t34
		} else {
			selfTiles = append(selfTiles, t34)
		}
	}
	if calledIdx < 0 || len(selfTiles) != 2 {
		return out
	}
	// 同种牌食替（吃/碰均禁止同巡打出与被鸣牌同种的牌）
	out[called34] = true
	// 顺子筋食替：若用两张相邻顺子搭子（如 3m4m）吃边侧牌（如 2m），另一端筋牌（5m）同巡禁切
	a, b := selfTiles[0], selfTiles[1]
	if a > b {
		a, b = b, a
	}
	if a < 27 && b < 27 && a/9 == b/9 && b == a+1 {
		suit := a / 9
		if called34 == a-1 && b+1 < (suit+1)*9 {
			out[b+1] = true
		} else if called34 == b+1 && a-1 >= suit*9 {
			out[a-1] = true
		}
	}
	return out
}

// selectTacticalDiscardTile 动态攻防转换（Push/Fold）：
// 当场上有他家立直或高听牌率副露时，结合自家向听数、巡目与候选牌放铳率决定是否兜牌/弃和。
// 返回 (选中的切牌, 是否触发弃和/切防御牌)。
func selectTacticalDiscardTile(d *majsoulRoundData, playerInfo *model.PlayerInfo, shanten int, results14 util.Hand14AnalysisResultList, attackTile34 int) (int, bool) {
	if d == nil || d.roundData == nil || attackTile34 < 0 {
		return attackTile34, false
	}
	rd := d.roundData
	riskTables := rd.cachedRiskTables()
	if len(riskTables) <= 1 {
		return attackTile34, false
	}
	mixedRisk := riskTables.mixedRiskTable()
	attackRisk := mixedRisk[attackTile34]
	if attackRisk <= 3.0 {
		return attackTile34, false // 首推进攻牌本身安全（现物或极低危），无需换牌
	}

	hasRiichiThreat := anyRiichi()
	for who := 1; who < len(rd.players); who++ {
		if rd.players[who] != nil && rd.players[who].isReached {
			hasRiichiThreat = true
			break
		}
	}
	maxOpponentTenpai := 0.0
	for who := 1; who < len(riskTables); who++ {
		if riskTables[who] != nil && riskTables[who].tenpaiRate > maxOpponentTenpai {
			maxOpponentTenpai = riskTables[who].tenpaiRate
		}
	}
	if !hasRiichiThreat && maxOpponentTenpai < 70.0 {
		return attackTile34, false // 无明显立直或高危听牌威胁，正常进攻
	}

	turn := 1
	if len(rd.players) > 0 {
		turn = len(rd.players[0].discardTiles) + 1
	}

	riichiCount := 0
	dealerRiichi := false
	minNoSuji := 999
	for who := 1; who < len(rd.players); who++ {
		if rd.players[who] != nil && rd.players[who].isReached {
			riichiCount++
			if rd.dealer == who {
				dealerRiichi = true
			}
			if who < len(riskTables) && riskTables[who] != nil {
				if n := len(riskTables[who].leftNoSujiTiles); n > 0 && n < minNoSuji {
					minNoSuji = n
				}
			}
		}
	}

	hasSafeOutlet := false
	for t, c := range d.counts {
		if c > 0 && mixedRisk[t] <= 3.0 {
			hasSafeOutlet = true
			break
		}
	}

	var attackR13 *util.Hand13AnalysisResult
	for _, cand := range results14 {
		if cand != nil && cand.DiscardTile == attackTile34 && cand.Result13 != nil {
			attackR13 = cand.Result13
			break
		}
	}
	if attackR13 == nil && len(results14) > 0 && results14[0] != nil {
		attackR13 = results14[0].Result13
	}
	attackMixedPt := 0.0
	if attackR13 != nil {
		attackMixedPt = attackR13.MixedRoundPoint
	}

	shouldFold := false
	switch {
	case shanten >= 2 && attackRisk >= 5.0:
		// 两向听及以上面对立直/高危听牌：坚决不打危险牌
		shouldFold = true
	case shanten == 1 && hasRiichiThreat && attackRisk >= 8.5:
		// 一向听面对立直且首推牌较高危（≥8.5%）：优先兜牌/弃和
		shouldFold = true
	case shanten == 1 && hasRiichiThreat && minNoSuji <= 10 && attackRisk >= 6.0 && (hasSafeOutlet || attackMixedPt < 7700):
		// 对手立直剩余无筋 ≤10 时生张极高危（实盘多次 -8000/-12000 铳牌均属此类）：持有安全出口或非满贯打点即兜牌/弃和
		shouldFold = true
	case shanten == 1 && hasRiichiThreat && (dealerRiichi || riichiCount >= 2 || turn >= 10) && attackRisk >= 6.0 && attackMixedPt < 7700:
		// 庄家立直 / 多家立直 / 中晚巡（≥10巡）面对立直：一向听非满贯不再硬冲中危生张
		shouldFold = true
	case shanten == 1 && turn >= 11 && attackRisk >= 7.5:
		// 终盘（≥11巡）一向听面对高听牌率副露且首推牌中危（≥7.5%）：弃和
		shouldFold = true
	case shanten == 0 && hasRiichiThreat && attackRisk >= 14.0:
		// 听牌抗贪弃和：若他家已立直且首推切牌极度危险（≥14%），当自家为振听、或愚型低打点（≤3枚且<5200点）、或终盘（≥13巡且<5200点）时，不硬冲点炮，主动拆听弃和
		if attackR13 != nil {
			bestPt := math.Max(attackR13.RiichiPoint, attackR13.DamaPoint)
			if attackR13.FuritenRate >= 1 || (attackR13.Waits.AllCount() <= 3 && bestPt < 5200) || (turn >= 13 && bestPt < 5200) {
				shouldFold = true
			}
		}
	}
	if !shouldFold {
		return attackTile34, false
	}

	// 先在保持向听不退的候选（results14）中寻找低危牌（兜牌：兼顾牌效与安全）
	for _, r := range results14 {
		if d.counts[r.DiscardTile] > 0 && mixedRisk[r.DiscardTile] <= 2.5 {
			// 若保持听牌且切换了安全牌，shanten==0 下依然视为兜牌非拆听；但仅当未破坏听牌时允许后续立直评估
			return r.DiscardTile, shanten != 0
		}
	}
	// 无安全进攻牌则彻底弃和：选手中综合放铳率最低的牌（同风险下优先切字牌/枚数多的安牌）
	bestDef := attackTile34
	bestRisk := attackRisk
	foundDef := false
	for t, c := range d.counts {
		if c <= 0 {
			continue
		}
		r := mixedRisk[t]
		if !foundDef || r < bestRisk-1e-6 {
			bestRisk = r
			bestDef = t
			foundDef = true
			continue
		}
		if math.Abs(r-bestRisk) <= 1e-6 {
			preferHonor := (t >= 27) && (bestDef < 27)
			sameHonor := (t >= 27) == (bestDef >= 27)
			if preferHonor || (sameHonor && (c > d.counts[bestDef] || (c == d.counts[bestDef] && t < bestDef))) {
				bestRisk = r
				bestDef = t
			}
		}
	}
	return bestDef, true
}

// isTsumogiri 切牌是否为摸切（所切牌==本回合刚摸入的牌）。
// 语义关键：moqie=false 表示从 13 张手牌切牌；摸入的牌不在其中 →
// 摸切必须带 moqie=true，否则服务器游戏层静默忽略（表现为卡住到超时被自动摸切）。
func isTsumogiri(d *majsoulRoundData, tile34 int) bool {
	if d.IsSelfNewRoundDealer() {
		// 亲家开局：起手第 14 张（Tiles 末位）即"刚摸入"的牌
		tiles := d.normalTiles(d.msg.Tiles)
		if len(tiles) == 0 {
			return false
		}
		drawn, _ := d.mustParseMajsoulTile(tiles[len(tiles)-1])
		return drawn == tile34
	}
	if !d.IsSelfDraw() {
		return false // 无摸牌（副露后切牌等）恒为手牌切
	}
	drawn, _, _ := d.ParseSelfDraw()
	return drawn == tile34
}

// shouldRiichi 判断是否应该立直
// 策略：无役手恒立直（立直是唯一役路）；有役时非振听 + 牌山够深 +
// 立直收益 >= 默听收益 → 立直
func shouldRiichi(results14 util.Hand14AnalysisResultList, playerInfo *model.PlayerInfo) bool {
	if len(results14) == 0 {
		return false
	}
	best := results14[0].Result13
	// 无役手（除立直/门清自摸外无役 → 荣和不可）：立直是唯一役路，
	// 无论振听与否、牌山剩多少都应立直（立直翻+里宝+表宝，自摸打点翻倍起；
	// 振听立直合法且门清自摸仍是役）。
	// 特例抗贪：若场上有他家已立直、已入晚巡（余牌<20）且自家仅为 ≤2 枚死听，不盲目立直锁手送铳。
	if handHasNoRonYaku(best) {
		if anyRiichi() && playerInfo.LeftDrawTilesCount < 20 && len(best.Waits) > 0 && best.Waits.AllCount() <= 2 {
			return false
		}
		return best.RiichiPoint > 0
	}
	// 有役振听不立直（默听保留换听解振听的灵活性）
	if best.FuritenRate >= 1 {
		return false
	}
	// 剩余可摸牌太少时默听保留灵活性
	if playerInfo.LeftDrawTilesCount < 4 {
		return false
	}
	// 抗贪规则 1（高打点默听优先）：若默听打点已达满贯级别（子家≥7700 / 亲家≥11600）且默听有效牌不减，
	// 保持默听偷袭可大幅提高荣和率（避免立直警告三家弃和）。
	damaThreshold := 7700.0
	if playerInfo.IsParent {
		damaThreshold = 11600.0
	}
	if best.DamaPoint >= damaThreshold && (len(best.DamaWaits) == 0 || best.DamaWaits.AllCount() == best.Waits.AllCount()) {
		return false
	}
	// 抗贪规则 2（有役愚型追立抑制）：当已有现成荣和役（如断幺/役牌）但听牌为愚型（≤4枚），
	// 且场上已有他家立直或已入晚巡（余牌<24）时，保持默听（既能荣和又能随时抽身弃和）。
	if len(best.Waits) > 0 && best.Waits.AllCount() <= 4 && best.DamaPoint >= 1300 && (anyRiichi() || playerInfo.LeftDrawTilesCount < 24) {
		return false
	}
	// 立直收益 >= 默听收益
	return best.RiichiPoint >= best.DamaPoint
}

// handHasNoRonYaku 除立直/门清自摸外无其他役种（即"荣和不可、只能自摸"的手）。
// YakuRiichi 来自立直路线计算（恒在），YakuTsumo 仅自摸时成立，YakuDaburii
// （双立直）同样依附立直宣言（v3.20 L3 补漏）——三者都不能支撑荣和；
// 存在其他役种（役牌/断幺/平和等）才算"有役"。
func handHasNoRonYaku(r *util.Hand13AnalysisResult) bool {
	for t := range r.YakuTypes {
		if t != util.YakuRiichi && t != util.YakuTsumo && t != util.YakuDaburii {
			return false
		}
	}
	return true
}

// calcMeldAction 他家出牌后的副露/荣和决策（基于 operation_list 精确选择类型与索引）
// who: 出牌方（1=下家, 2=对家, 3=上家）
func calcMeldAction(d *majsoulRoundData, discardTile int, isRedFive bool, who int, op *majsoulOperation) *AutoAction {
	if op == nil || len(op.OperationList) == 0 {
		return noAction
	}

	// 荣和机会优先（几乎总是正确选择）
	if findOpItem(op, opTypeRon) != nil {
		return &AutoAction{
			ActionType: "ron",
			OpType:     opTypeRon,
			OpIndex:    0,
			ReasonCode: "ron",
			Reason:     "荣和",
		}
	}

	playerInfo := d.roundData.newModelPlayerInfo()

	// 当前向听数（13张牌）
	cur13 := util.CalculateShantenWithImproves13(playerInfo)
	currentShanten := cur13.Shanten

	// 吃牌只能来自上家（who=3），三麻不能吃
	allowChi := d.roundData.playerNumber != 3 && who == 3

	meldShanten, results14, _ := util.CalculateMeld(playerInfo, discardTile, isRedFive, allowChi)

	if len(results14) == 0 {
		return passAction("no-improve")
	}

	// 允许在当前处于「无役听牌（和率=0）」或「片听/振听听牌」时，通过碰/吃同向听（0 -> 0）转入有役高和率听牌
	tenpaiUpgrade := false
	if currentShanten == 0 && meldShanten == 0 {
		curNoYaku := len(cur13.YakuTypes) == 0 || cur13.AvgAgariRate <= 0
		for _, cand := range results14 {
			if cand.Result13 == nil || len(cand.Result13.YakuTypes) == 0 || cand.Result13.AvgAgariRate <= 0 {
				continue
			}
			if curNoYaku || ((cur13.IsPartWait || cur13.FuritenRate >= 1) && !cand.Result13.IsPartWait && cand.Result13.FuritenRate == 0 && cand.Result13.AvgAgariRate > cur13.AvgAgariRate+10.0) {
				tenpaiUpgrade = true
				break
			}
		}
	}

	// 副露后向听没有改善（且非听牌无役/劣听救赎）→ 过
	if meldShanten >= currentShanten && !tenpaiUpgrade {
		return passAction("no-improve")
	}

	// 有人立直时不轻易副露（防守优先）
	for i, p := range d.roundData.players {
		if i != 0 && p.isReached {
			return passAction("riichi-defense")
		}
	}

	// v3.20 M2 修复候选连坐：旧实现只检查 results14[0]，头部候选被某守卫拦下时
	// 后面更可行的候选被"连坐"整体放弃（实测场景：头部吃候选的 combination 在
	// operation_list 中无匹配条目时，旧代码直接 passAction，连后面完全可行的
	// 吃组合一起丢）。改为遍历 results14，取第一个通过全部守卫（牌效闸门+唯一
	// 对子保护+役路守卫+findOpIndex 匹配）的候选；豁免判断按每个候选自己的
	// OpenTiles 类型来（役牌碰豁免照旧）。
	// 注：吃与碰候选不会同时出现在 results14（两者消费同一张弃牌，CalculateMeld
	// 只保留达到 minShanten 的候选，两者向听表现必分优劣）——审计设想的"役牌碰
	// 排在吃之后"实际由本遍历 + 役牌碰豁免共同覆盖。
	// results14 已按得分降序排序，第一个通过者即最优可行候选。
	// v3.34：各守卫的拒绝计数（全部候选被拒时落盘原因码，拒绝原因分布可观测）
	rejCombo, rejEff, rejPair, rejYaku := 0, 0, 0, 0
	for _, best := range results14 {
		if len(best.OpenTiles) < 2 {
			continue
		}
		if best.Result13 == nil {
			rejYaku++
			continue
		}

		// OpenTiles 存放自家用于副露的牌：两张相同->碰，两张不同->吃
		var opType int
		var actionType string
		if best.OpenTiles[0] == best.OpenTiles[1] {
			opType = opTypePon
			actionType = "pon"
		} else {
			if !allowChi {
				continue
			}
			opType = opTypeChi
			actionType = "chi"
		}

		// 把 OpenTiles 转为协议格式的 combination：单元素管道串（如 "7p|8p"、"5m|5m"）。
		// v3.15 修复：协议中每条 combination 是单个 "t1|t2" 字符串；旧代码构造两个独立
		// 元素 ["7p","8p"] 恒无法匹配 -> findOpIndex 回退到同 type 第一条 ->
		// 多个吃组合可选时吃错组合（且破坏役路守卫针对原组合的评估）。
		t1, t2 := util.Tile34ToStr(best.OpenTiles[0]), util.Tile34ToStr(best.OpenTiles[1])
		if t2 < t1 {
			t1, t2 = t2, t1
		}
		combination := []string{t1 + "|" + t2}
		idx := findOpCombIndex(op, opType, combination, true)
		if idx < 0 {
			// 该候选在 operation_list 对应 type 的 combination 中无精确匹配 -> 试下一个
			rejCombo++
			continue
		}

		// 牌效闸门（v3.19；v3.20 M1 修复负值反转）：副露后局收支（进张×打点加权）
		// 显著低于继续门清 -> 过该候选。
		// 旧闸门只比向听数（向听降就吃/碰）：东一局实测吃 1p3p+2p 向听 2->1，
		// 但搭子只剩 23m+46p 嵌张、门清立直路线被毁、8s 对子被形状挤死，
		// 后续两巡连拆 4p/6p（"吃完反而不好操作"）。
		// 豁免：①役牌碰（役已确定，速度打法恒允许）；②副露后直接听牌
		//（meldShanten==0，经典速度打法；听牌口径的局收支天然偏低，不适用本闸门）；
		// ③cur13.MixedRoundPoint<=0 的垃圾手（M1）：负 cur 会让 cur*0.8 反转成
		// 负阈值，任何改善型副露都被误拦 —— 垃圾手不设闸，速度型副露放行
		//（cur>0 的好手保持保护：东一坏吃案例 cur=+1210、候选全部退化 -1500
		//  仍会被正确拦下）。
		// All-Last 顺位意识守卫：
		// - 若 All-Last 处于 4 位（末位）且落后 3 位 >=3900 分，副露 0~1 宝牌的 1000~2000 点小牌等于「自杀锁定吃四」，拒绝廉价副露保门清做大；
		// - 若 All-Last 处于 1 位（或平局 1 位 >=32000 分），开启极速流局模式（一向听 >=6 枚进张即放行副露）。
		rank, gapToPrev := roundRankAndGap(d.roundData)
		if d.roundData.isAllLast && rank >= 4 && gapToPrev >= 3900 {
			meldTilesTmp := append([]int{discardTile}, best.OpenTiles...)
			if playerInfo.CountDora() <= 1 && !meldKeepsHonitsuPathWithDiscard(d.counts, d.roundData.players[0].melds, meldTilesTmp, best.DiscardTile) {
				rejEff++
				continue
			}
		}

		waitsCnt := best.Result13.Waits.AllCount()
		isYakuhaiPon := opType == opTypePon && isYakuhaiTile(d, discardTile)
		goodSpeedMeld := false
		if meldShanten > 0 && !isYakuhaiPon {
			const meldEfficiencyThreshold = 0.8
			// 豁免（抗贪提速）：
			// 1) 副露后达宽进张一向听（进张>=10枚 且 局收支>-600）；
			// 2) 手持 2+ 宝牌、或身为庄家、或巡目已过半（余牌<38）时，进张>=8枚 且 局收支>-600 即放行提速副露；
			// 3) 1 位领跑（All-Last 1位或分数>=32000）时，进张>=6枚即放行速和。
			urgentSpeed := playerInfo.CountDora() >= 2 || playerInfo.IsParent || playerInfo.LeftDrawTilesCount < 38
			leadFast := rank == 1 && (d.roundData.isAllLast || d.roundData.scores[0] >= 32000)
			goodSpeedMeld = meldShanten == 1 && best.Result13.MixedRoundPoint > -600 &&
				(waitsCnt >= 10 || (urgentSpeed && waitsCnt >= 8) || (leadFast && waitsCnt >= 6))
			if !goodSpeedMeld && cur13.MixedRoundPoint > 0 &&
				best.Result13.MixedRoundPoint < cur13.MixedRoundPoint*meldEfficiencyThreshold {
				rejEff++ // 未过牌效闸门：不连坐，试下一个候选
				continue
			}
		}

		// 唯一对子保护（碰，v3.19）：碰掉手上唯一对子 -> 雀头消失，后续形状
		// "不好操作"。豁免：役牌碰、碰后已听牌（meldShanten==0）。
		if opType == opTypePon && meldShanten > 0 && !isYakuhaiPon {
			hasOtherPair := false
			for t, c := range d.counts {
				if t != discardTile && c >= 2 {
					hasOtherPair = true
					break
				}
			}
			if !hasOtherPair {
				rejPair++ // 唯一对子保护：不连坐，试下一个候选
				continue
			}
		}

		// 无役守卫（精确结果校验 + 结构兜底）：
		//   1) 直接检查 util 计算出的 Result13.YakuTypes / AvgAgariRate（防止类似 13m 吃 2m 后虽手握 66z 对子但 4 面子已定型、仅余无役 2p 雀头的锁定无役听牌）；
		//   2) 同向听听牌救赎（tenpaiUpgrade）必须严格提高实际和率（并优先摆脱片听/振听）；
		//   3) 结构性役路守卫 meldKeepsYakuPath 作为高向听兜底。
		if (meldShanten <= 1 && len(best.Result13.YakuTypes) == 0) || (meldShanten == 0 && best.Result13.AvgAgariRate <= 0) {
			rejYaku++
			continue
		}
		if tenpaiUpgrade {
			if best.Result13.AvgAgariRate <= cur13.AvgAgariRate {
				rejYaku++
				continue
			}
			curHasYaku := len(cur13.YakuTypes) > 0 && cur13.AvgAgariRate > 0
			if curHasYaku && (best.Result13.IsPartWait || best.Result13.FuritenRate > 0) {
				rejYaku++
				continue
			}
		}

		// 无役守卫：开门后立直不可用，若无任何稳定役路（役牌/断幺/混一色），
		// 副露会锁死成"无役听牌不能和"（实战复现）。此时宁可放过保门清。
		meldTiles := append([]int{discardTile}, best.OpenTiles...)
		if !meldKeepsYakuPathWithDiscard(d, meldTiles, best.DiscardTile) {
			rejYaku++ // 未过役路守卫：不连坐，试下一个候选
			continue
		}

		isHonitsu := meldKeepsHonitsuPathWithDiscard(d.counts, d.roundData.players[0].melds, meldTiles, best.DiscardTile)
		act := &AutoAction{
			ActionType: actionType,
			Tile:       util.Tile34ToStr(discardTile),
			OpType:     opType,
			OpIndex:    idx,
		}
		annotateMeldReason(act, meldShanten, isYakuhaiPon, isHonitsu, goodSpeedMeld, waitsCnt)
		return act
	}

	return passAction(fmt.Sprintf("cands-rejected:combo=%d,eff=%d,pair=%d,yaku=%d", rejCombo, rejEff, rejPair, rejYaku))
}

// roundRankAndGap 计算自家当前局内顺位（1..4）以及与上一名之间的分差（未记录分数时返回 0, 0）
func roundRankAndGap(rd *roundData) (rank int, gapToPrev int) {
	if rd == nil || rd.scores == [4]int{} {
		return 0, 0
	}
	selfSc := rd.scores[0]
	rank = 1
	minHigher := 0
	hasHigher := false
	for i := 1; i < len(rd.scores); i++ {
		// 三麻使用 4 槽位虚拟北家（selfWindTile == 30），跳过虚拟位而非截断下标，避免漏掉 who==3 的对手
		if rd.playerNumber == 3 && i < len(rd.players) && rd.players[i].selfWindTile == 30 {
			continue
		}
		sc := rd.scores[i]
		if sc > selfSc {
			rank++
			if !hasHigher || sc < minHigher {
				minHigher = sc
				hasHigher = true
			}
		}
	}
	if hasHigher && minHigher > selfSc {
		gapToPrev = minHigher - selfSc
	}
	return rank, gapToPrev
}

// isYakuhaiTile 是否役牌（白/发/中/场风/自风）
func isYakuhaiTile(d *majsoulRoundData, tile int) bool {
	if tile >= 27+4 && tile <= 27+6 { // 白发中
		return true
	}
	if rd := d.roundData; rd != nil {
		if tile == rd.roundWindTile {
			return true
		}
		if len(rd.players) > 0 && tile == rd.players[0].selfWindTile {
			return true
		}
	}
	return false
}

// meldKeepsYakuPath 副露后是否仍存在稳定的和牌役路。
// 副露封锁立直/门清役，此后可依赖的役只剩：役牌（含已副露的役牌刻子）与断幺。
// 判定（保守）：
//  1. 本次副露的目标牌本身是役牌（含场风/自风）→ 直接成立
//  2. 手牌（副露后剩余）中仍持有役牌对子 → 之后可碰成役
//  3. 手牌 + 已有副露全部为 2-8 简牌 → 断幺路径成立
//
// 都不满足 → false（副露将导致无役听牌）
func meldKeepsYakuPath(d *majsoulRoundData, meldTiles []int) bool {
	return meldKeepsYakuPathWithDiscard(d, meldTiles, -1)
}

func meldKeepsYakuPathWithDiscard(d *majsoulRoundData, meldTiles []int, postDiscard int) bool {
	yakuhai := map[int]bool{27 + 4: true, 27 + 5: true, 27 + 6: true} // 白发中
	var melds []*model.Meld
	if rd := d.roundData; rd != nil {
		yakuhai[rd.roundWindTile] = true
		if len(rd.players) > 0 {
			yakuhai[rd.players[0].selfWindTile] = true
			melds = rd.players[0].melds
		}
	}
	// 0. v3.15 修复漏判：已有役牌刻子副露（如已碰 5z）→ 役恒在，
	//    任何后续副露都保有役，必须放行（旧实现忽略 melds，白白 pass 改善向听的副露）
	for _, m := range melds {
		if m == nil { // 协议数据不完整时 melds 中可能存在空指针，防御性跳过
			continue
		}
		for _, t := range m.Tiles {
			if yakuhai[t] {
				return true
			}
		}
	}
	// 1. 本次副露的目标牌本身是役牌 → 直接成立
	for _, t := range meldTiles {
		if yakuhai[t] {
			return true
		}
	}
	counts := d.counts // 自家手牌（34 基准）
	// 2. 剩余手牌中的役牌对子（之后可碰成役，排除本巡即将切出的牌）
	for t := range yakuhai {
		c := counts[t]
		if t == postDiscard && c > 0 {
			c--
		}
		if c >= 2 {
			return true
		}
	}
	// 3. 混一色/清一色：在断幺幺九拦截之前先判定染手确定役路
	//（修复此前本次副露或已有副露含 1/9/字牌时在断幺分支直接 return false 导致混一色守卫走不到的 bug）
	if meldKeepsHonitsuPathWithDiscard(counts, melds, meldTiles, postDiscard) {
		return true
	}
	// 4. 断幺：本次副露的牌 + 手牌（扣减即将打出的牌）+ 已有副露全部为 2-8 简牌
	//（v3.15 修复误判：已有含幺九/字牌的副露必须一并检查，
	//  否则旧实现会放行 → 造成无役听牌和不了）
	for _, t := range meldTiles {
		if t >= 27 || t%9 == 0 || t%9 == 8 {
			return false // 副露本身含幺九 → 断幺不成立
		}
	}
	for _, m := range melds {
		if m == nil {
			continue
		}
		for _, t := range m.Tiles {
			if t >= 27 || t%9 == 0 || t%9 == 8 {
				return false // 已有副露含幺九/字牌 → 断幺不成立
			}
		}
	}
	for t := 0; t < 34; t++ {
		c := counts[t]
		if t == postDiscard && c > 0 {
			c--
		}
		if c == 0 {
			continue
		}
		if t >= 27 || t%9 == 0 || t%9 == 8 {
			return false
		}
	}
	return true
}

// meldKeepsHonitsuPath 检查副露后是否构成混一色/清一色确定役路（所有已副露牌+本次副露牌+手牌中的数牌完全集中在同一花色，且总牌数完整）
func meldKeepsHonitsuPath(counts []int, melds []*model.Meld, meldTiles []int) bool {
	return meldKeepsHonitsuPathWithDiscard(counts, melds, meldTiles, -1)
}

// meldKeepsHonitsuPathWithDiscard 在扣除鸣牌后打出的 postDiscard 牌的前提下检查混一色/清一色路径
func meldKeepsHonitsuPathWithDiscard(counts []int, melds []*model.Meld, meldTiles []int, postDiscard int) bool {
	suitMask := 0
	totalTiles := 0
	for _, t := range meldTiles {
		if t < 0 || t >= 34 {
			continue
		}
		if t < 27 {
			suitMask |= 1 << (t / 9)
		}
	}
	if len(meldTiles) > 0 {
		totalTiles++
	}
	for _, m := range melds {
		if m == nil {
			continue
		}
		for _, t := range m.Tiles {
			totalTiles++
			if t >= 0 && t < 27 {
				suitMask |= 1 << (t / 9)
			}
		}
	}
	discarded := false
	for t := 0; t < 34 && t < len(counts); t++ {
		c := counts[t]
		if t == postDiscard && !discarded && c > 0 {
			c--
			discarded = true
		}
		if c <= 0 {
			continue
		}
		totalTiles += c
		if t < 27 {
			suitMask |= 1 << (t / 9)
		}
	}
	// 仅在完整实战手牌（>=12张）且所有数牌严格只含一门花色（suitMask == 1, 2, 4）时成立
	return totalTiles >= 12 && (suitMask == 1 || suitMask == 2 || suitMask == 4)
}

// ─── 多引擎并行牌效委员会 ───────────────────────────────────────────────────
// 多个牌效引擎并行运行，加权融合各引擎候选，选出"最快胡牌"的切牌，
// 并在近优等价类内 softmax 采样保留拟人随机性（默认关闭，管理页手动开启）。
// 成员：heuristic(权重1.0，现有简单启发式) + akochan(权重2.0，搜索型引擎，
// 二进制缺失时自然报错被池剔除) + greedy(权重0.5，纯进张最大化，提供多样性)。

// enginePool 全局委员会实例（config.json engines.enabled 默认 false；
// 管理页 PATCH engines_enabled 时热切换）。nil 表示未初始化 → 走启发式主线。
var (
	enginePoolMu sync.RWMutex
	enginePool   *engine.EnginePool
)

func getEnginePool() *engine.EnginePool {
	enginePoolMu.RLock()
	defer enginePoolMu.RUnlock()
	return enginePool
}

// initEnginePool 按 config.json 的 engines 段初始化委员会（重复调用重建实例并关闭旧池）。
// 由 main() 启动时调用；管理页热开启时若未初始化则懒初始化。
func initEnginePool() {
	cfg := gameConf.getEnginesConfig()
	heuristic := engine.NewHeuristicEngine()
	heuristic.DecideFn = heuristicDecideFn
	poolCfg := engine.PoolConfig{
		Enabled:          cfg.Enabled,
		GlobalTimeout:    time.Duration(cfg.GlobalTimeoutMs) * time.Millisecond,
		PerEngineTimeout: time.Duration(cfg.PerEngineTimeoutMs) * time.Millisecond,
		Epsilon:          cfg.Epsilon,
		Tau:              cfg.Tau,
		BestLock:         cfg.BestLock,
	}
	// v3.20 L2：配置防御性 clamp —— 负 Epsilon/Tau 会让近优采样语义反转
	//（负温度 softmax / 等价类为空），一律取 0
	if poolCfg.Epsilon < 0 {
		poolCfg.Epsilon = 0
	}
	if poolCfg.Tau < 0 {
		poolCfg.Tau = 0
	}
	searchEng := engine.NewSearchEngine("")
	if poolCfg.PerEngineTimeout > 0 {
		searchEng.SetDeadline(poolCfg.PerEngineTimeout)
	}
	members := []engine.PoolMember{
		{Engine: heuristic, Weight: engineWeight(cfg, "heuristic", 1.0)},
		// v3.22：search（Go 搜索引擎，分级打分）占主力位 w2.0
		{Engine: searchEng, Weight: engineWeight(cfg, "search", 2.0)},
		// 内置 TD 策略梯度自学习引擎（从实战与 gamedata 日志增量调优 16 维战术特征）
		{Engine: learnerEngine, Weight: engineWeight(cfg, "learner", 1.2)},
		{Engine: engine.NewGreedyEngine(), Weight: engineWeight(cfg, "greedy", 0.5)},
	}
	seenExternal := map[string]bool{}
	for _, entry := range cfg.ExternalEngines {
		if entry.Enabled != nil && !*entry.Enabled {
			continue
		}
		name := strings.TrimSpace(entry.Name)
		if name == "" || seenExternal[name] {
			continue
		}
		resolvedBin := resolveEngineBinPath(entry.Bin)
		if resolvedBin == "" {
			fmt.Printf("[委员会] 外部引擎 %s 可执行文件不存在 (%q)，已跳过\n", name, entry.Bin)
			continue
		}
		resolvedArgs := resolveEngineArgs(entry.Args)
		defW := entry.Weight
		if defW <= 0 {
			defW = 2.0
		}
		eng := engine.NewNamedMJAIEngine(name, resolvedBin, entry.FourPlayerOnly, resolvedArgs...)
		if eng.Configured() {
			if poolCfg.PerEngineTimeout > 0 {
				eng.SetDeadline(poolCfg.PerEngineTimeout)
			}
			seenExternal[name] = true
			members = append(members, engine.PoolMember{
				Engine: eng,
				Weight: engineWeight(cfg, name, defW),
			})
		}
	}
	mjaiBin := strings.TrimSpace(cfg.MJAIBin)
	if mjaiBin == "" {
		mjaiBin = strings.TrimSpace(os.Getenv("QH_MJAI_BIN"))
	}
	if resolvedLegacy := resolveEngineBinPath(mjaiBin); resolvedLegacy != "" {
		eng := engine.NewMJAIEngine(resolvedLegacy, resolveEngineArgs(cfg.MJAIArgs)...)
		if poolCfg.PerEngineTimeout > 0 {
			eng.SetDeadline(poolCfg.PerEngineTimeout)
		}
		members = append(members, engine.PoolMember{
			Engine: eng,
			Weight: engineWeight(cfg, "mjai", 2.5),
		})
	}
	newPool := engine.NewEnginePool(poolCfg, members...)
	enginePoolMu.Lock()
	oldPool := enginePool
	enginePool = newPool
	enginePoolMu.Unlock()
	if oldPool != nil {
		oldPool.Close()
	}
	applyLearnedWeightsToPool()
	// 保持 engine.Get() 兼容：后续代码取"活跃引擎"时得到委员会
	engine.Use(newPool)
}

// engineWeight 取 config.json engines.weights 中指定引擎的权重，缺省用默认值
func engineWeight(cfg EngineConfig, name string, def float64) float64 {
	if cfg.Weights != nil {
		if w, ok := cfg.Weights[name]; ok {
			return w
		}
	}
	return def
}

// heuristicDecideFn heuristic 引擎的决策函数注入：直接复用现有 simpleBestDiscardTile。
// engine 包不能 import 根包，通过反向依赖注入（HeuristicEngine.DecideFn）解耦。
func heuristicDecideFn(view *engine.GameView) (engine.Decision, error) {
	var tile int
	if view != nil && view.Precomputed != nil && view.Precomputed.PlayerInfo != nil {
		pc := view.Precomputed
		tile = simpleBestDiscardTileFromResults(pc.PlayerInfo, pc.Shanten, pc.Results14, pc.IncResults14)
	} else {
		tile = simpleBestDiscardTile(gameViewToPlayerInfo(view))
	}
	if tile < 0 {
		return engine.Decision{OpType: 0, Tile: -1}, fmt.Errorf("启发式无可用切牌")
	}
	return engine.Decision{OpType: 1, Tile: tile, OpIndex: 0, Score: 1}, nil
}

// calcCommitteeDiscardTile 调用委员会做切牌决策。
// 返回 (tile34, 本次贡献引擎名列表, 融合分)；
// 委员会未启用/全部引擎失败/结果非法时返回 tile34<0（调用方回退启发式）。
func calcCommitteeDiscardTile(d *majsoulRoundData) (tile34 int, engines []string, score float64) {
	pool := getEnginePool()
	if pool == nil {
		return -1, nil, 0
	}
	view := buildGameView(d)
	dec, engines, err := pool.DecideDetailed(view)
	if err != nil {
		fmt.Printf("[委员会] 决策失败，回退启发式: %v\n", err)
		return -1, nil, 0
	}
	// 守卫：只接受切牌决策，且必须为手牌中的牌（防御引擎幻觉）
	if dec.OpType != opTypeDiscard || dec.Tile < 0 || dec.Tile >= 34 || d.counts[dec.Tile] <= 0 {
		fmt.Printf("[委员会] 决策非法（op_type=%d tile=%d），回退启发式\n", dec.OpType, dec.Tile)
		return -1, nil, 0
	}
	fmt.Printf("[委员会] 切 %s（融合分 %.3f，引擎: %s）\n",
		util.Tile34ToStr(dec.Tile), dec.Score, strings.Join(engines, "+"))
	return dec.Tile, engines, dec.Score
}
