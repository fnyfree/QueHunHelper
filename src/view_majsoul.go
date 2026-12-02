package main

// view_majsoul.go —— 对局状态快照：majsoulRoundData → engine.GameView（多引擎委员会用）
//
// engine.GameView 是引擎无关格式（engine 包不能 import 根包），
// 本文件把雀魂对局数据（手牌/副露/牌河/剩余牌/操作列表…）转换为该格式，
// 供 EnginePool 并行分发给 heuristic / akochan / greedy 引擎。

import (
	"strings"

	"github.com/fnyfree/QueHunHelper/engine"
	"github.com/fnyfree/QueHunHelper/util"
	"github.com/fnyfree/QueHunHelper/util/model"
)

// buildGameView 把当前对局状态快照成 engine.GameView。
// 字段来源（对应规格）：
//
//	Hand34        → d.counts（恒为 34 计数数组，拷贝避免共享底层）
//	Melds         → d.players[0].melds（Kind 按 model.MeldType → engine.Kind 映射）
//	DoraIndicators→ d.doraList()（注意：内容是"宝牌本身"，不是指示牌）
//	RoundWind     → d.roundWindTile
//	SelfWind      → d.players[0].selfWindTile
//	Junme         → 自家舍牌数（协议无独立巡目字段，用 len(discardTiles) 近似）
//	LeftTileCount → util.CountOfTiles34(d.leftCounts)
//	Opponents     → d.players[1:]（已是下家/对家/上家的相对座位序）
//	Operations    → d.msg.Operation.OperationList（combination 管道串 → 34 索引）
//	DrawnTile     → 自家摸牌时 = ParseSelfDraw 的牌，否则 -1
func buildGameView(d *majsoulRoundData) *engine.GameView {
	rd := d.roundData
	view := &engine.GameView{
		Hand34:            append([]int(nil), rd.counts...),
		DoraIndicators:    rd.doraTilesForRule(),
		RedDoraMultiplier: rd.redDoraMultiplierForRule(),
		RoundWind:         rd.roundWindTile,
		Junme:             0,
		LeftTileCount:     util.CountOfTiles34(rd.leftCounts),
		LeftDrawCount:     rd.calcLeftDrawTilesCount(),
		HasLeftDraw:       true,
		DrawnTile:         -1,
	}
	if rd.redDoraMultiplierForRule() > 1 {
		view.ShadowTiles = append([]int(nil), rd.doraIndicators...)
	}
	// Hand34 恒为 34 长度（防御异常数据）
	if len(view.Hand34) != 34 {
		h := make([]int, 34)
		copy(h, view.Hand34)
		view.Hand34 = h
	}
	if len(rd.leftCounts) == 34 {
		left := make([]int, 34)
		for i := 0; i < 34; i++ {
			v := rd.leftCounts[i]
			maxAvail := 4 - view.Hand34[i]
			if rd.playerNumber == 3 && i >= 1 && i <= 7 {
				maxAvail = 0
			}
			if v > maxAvail {
				v = maxAvail
			}
			if v < 0 {
				v = 0
			}
			left[i] = v
		}
		view.LeftTiles34 = left
	}
	view.NumRedFives = append([]int(nil), rd.numRedFives...)
	view.HandRedFives = append([]int(nil), rd.handRedFives[:]...)
	view.IsParent = rd.dealer == 0
	view.IsAllLast = rd.isAllLast
	view.Scores = rd.scores
	view.PlayerNumber = rd.playerNumber
	if len(rd.players) > 0 {
		self := rd.players[0]
		view.SelfWind = self.selfWindTile
		view.Junme = len(self.discardTiles)
		view.SelfRiver = normalDiscardTiles(self.discardTiles)
		view.NukiDoraNum = self.nukiDoraNum
		for _, m := range self.melds {
			if m == nil {
				continue // 协议数据不完整时防御性跳过
			}
			view.Melds = append(view.Melds, engine.Meld{
				Tiles: append([]int(nil), m.Tiles...),
				From:  0, // model.Meld 不含来源信息，统一填 0
				Kind:  modelMeldTypeToEngineKind(m.MeldType),
			})
		}
	}
	// 他家：d.players[1:] 已经是相对座位（1=下家 2=对家 3=上家），直接对应 Opponents[0..2]
	for i := 1; i < len(rd.players) && i <= 3; i++ {
		p := rd.players[i]
		ov := engine.OpponentView{
			River:    normalDiscardTiles(p.discardTiles),
			IsRiichi: p.isReached,
			Discards: len(p.discardTiles),
			SelfWind: p.selfWindTile,
		}
		// 汇总对该家 100% 安全的牌（自家牌河 + 立直后全桌通牌 + 同巡振听 + 杠牌）
		safeSeen := [34]bool{}
		addSafe := func(t int) {
			if t >= 0 && t < 34 && !safeSeen[t] {
				safeSeen[t] = true
				ov.SafeTiles = append(ov.SafeTiles, t)
			}
		}
		for _, t := range ov.River {
			addSafe(t)
		}
		if p.reachTileAtGlobal >= 0 && p.reachTileAtGlobal < len(rd.globalDiscardTiles) {
			for _, t := range normalDiscardTiles(rd.globalDiscardTiles[p.reachTileAtGlobal:]) {
				addSafe(t)
			}
		} else if p.latestDiscardAtGlobal >= 0 && p.latestDiscardAtGlobal < len(rd.globalDiscardTiles) {
			for _, t := range normalDiscardTiles(rd.globalDiscardTiles[p.latestDiscardAtGlobal:]) {
				addSafe(t)
			}
		}
		for _, m := range p.melds {
			if m == nil {
				continue
			}
			if m.IsKan() && len(m.Tiles) > 0 {
				addSafe(m.Tiles[0])
			}
			ov.Melds = append(ov.Melds, engine.Meld{
				Tiles: append([]int(nil), m.Tiles...),
				From:  0,
				Kind:  modelMeldTypeToEngineKind(m.MeldType),
			})
		}
		view.Opponents[i-1] = ov
	}
	// 可用操作：operation_list → []engine.Operation
	if d.msg != nil && d.msg.Operation != nil {
		for idx, item := range d.msg.Operation.OperationList {
			view.Operations = append(view.Operations, engine.Operation{
				Type:        item.Type,
				Combination: parseCombinationTo34(item.Combination),
				Index:       idx,
			})
		}
	}
	if len(view.Operations) == 0 && d.IsSelfPonChi() {
		view.Operations = append(view.Operations, engine.Operation{Type: 1, Index: 0})
	}
	// 本回合刚摸入的牌（NewRound 亲家开局 = 起手末位）
	if d.IsSelfDraw() {
		if tile, _, _ := d.ParseSelfDraw(); tile >= 0 {
			view.DrawnTile = tile
		}
	} else if d.IsSelfNewRoundDealer() {
		tiles := d.normalTiles(d.msg.Tiles)
		if len(tiles) > 0 {
			if tile, _ := d.mustParseMajsoulTile(tiles[len(tiles)-1]); tile >= 0 {
				view.DrawnTile = tile
			}
		}
	}
	// 若当前处于 3k+2 切牌手牌，预计算一次向听与进张结果（走 frameCache 仅算一遍），
	// 供 heuristic / greedy / learner 同进程引擎只读共享；字段标记 json:"-" 不经 JSON 传给子进程。
	if rd != nil {
		view.MJAIKyokuID, view.MJAIStream = rd.snapshotMJAIStream()
		if cnt := util.CountOfTiles34(view.Hand34); cnt%3 == 2 && cnt <= 14 {
			pi := rd.newModelPlayerInfo()
			sh, res14, inc14 := rd.cachedShanten14(pi)
			view.Precomputed = &engine.PrecomputedShanten14{
				PlayerInfo:   pi,
				Shanten:      sh,
				Results14:    res14,
				IncResults14: inc14,
			}
		}
	}
	return view
}

// parseCombinationTo34 把雀魂 combination（如 ["7p|8p"]，单元素管道串）拆开转成 34 索引。
// 解析失败的牌跳过（防御异常数据）。
func parseCombinationTo34(comb []string) []int {
	var out []int
	for _, s := range comb {
		for _, part := range strings.Split(s, "|") {
			tile, _, err := util.StrToTile34(part)
			if err != nil {
				continue
			}
			out = append(out, tile)
		}
	}
	return out
}

// modelMeldTypeToEngineKind model.MeldType(0吃 1碰 2暗杠 3明杠 4加杠)
// → engine.Meld.Kind(0碰 1吃 2明杠 3暗杠 4加杠)
func modelMeldTypeToEngineKind(mt int) int {
	switch mt {
	case model.MeldTypeChi: // 吃
		return 1
	case model.MeldTypePon: // 碰
		return 0
	case model.MeldTypeMinkan: // 大明杠
		return 2
	case model.MeldTypeAnkan: // 暗杠
		return 3
	case model.MeldTypeKakan: // 加杠
		return 4
	default:
		return 0
	}
}

// engineKindToModelMeldType engine.Meld.Kind → model.MeldType（gameViewToPlayerInfo 用，
// 与 engine/greedy.go 的 engineKindToModel 同映射）。
func engineKindToModelMeldType(kind int) int {
	switch kind {
	case 0: // 碰
		return model.MeldTypePon
	case 1: // 吃
		return model.MeldTypeChi
	case 2: // 明杠
		return model.MeldTypeMinkan
	case 3: // 暗杠
		return model.MeldTypeAnkan
	case 4: // 加杠
		return model.MeldTypeKakan
	default:
		return model.MeldTypePon
	}
}

// gameViewToPlayerInfo engine.GameView → util 用的 model.PlayerInfo。
// 用于 heuristic 引擎的 DecideFn 注入（simpleBestDiscardTile 需要 *model.PlayerInfo）。
// 剩余牌与 engine/greedy.go 同口径：4 副牌 - 自家手牌/副露（偏乐观近似）。
func gameViewToPlayerInfo(view *engine.GameView) *model.PlayerInfo {
	hand := make([]int, 34)
	copy(hand, view.Hand34)
	melds := make([]model.Meld, 0, len(view.Melds))
	for _, m := range view.Melds {
		melds = append(melds, model.Meld{
			MeldType: engineKindToModelMeldType(m.Kind),
			Tiles:    append([]int(nil), m.Tiles...),
		})
	}
	var left []int
	if len(view.LeftTiles34) == 34 {
		left = make([]int, 34)
		copy(left, view.LeftTiles34)
	} else {
		left = util.InitLeftTiles34WithTiles34(hand)
		if view.PlayerNumber == 3 {
			for i := 1; i <= 7; i++ {
				left[i] = 0
			}
		}
		for _, m := range melds {
			for _, t := range m.Tiles {
				if left[t] > 0 {
					left[t]--
				}
			}
		}
		for _, t := range view.SelfRiver {
			if t >= 0 && t < 34 && left[t] > 0 {
				left[t]--
			}
		}
		for _, opp := range view.Opponents {
			for _, t := range opp.River {
				if t >= 0 && t < 34 && left[t] > 0 {
					left[t]--
				}
			}
			for _, m := range opp.Melds {
				for _, t := range m.Tiles {
					if t >= 0 && t < 34 && left[t] > 0 {
						left[t]--
					}
				}
			}
		}
	}
	leftDraw := view.LeftTileCount
	if view.HasLeftDraw {
		leftDraw = view.LeftDrawCount
		if leftDraw < 0 {
			leftDraw = 0
		}
	} else if leftDraw <= 0 {
		leftDraw = util.CountOfTiles34(left)
	}
	numRed := make([]int, 3)
	if len(view.NumRedFives) == 3 {
		copy(numRed, view.NumRedFives)
	}
	var handRed []int
	if len(view.HandRedFives) == 3 {
		handRed = append([]int(nil), view.HandRedFives...)
	}
	return &model.PlayerInfo{
		HandTiles34:        hand,
		Melds:              melds,
		DoraTiles:          append([]int(nil), view.DoraIndicators...),
		NumRedFives:        numRed,
		HandRedFives:       handRed,
		ShadowTiles:        append([]int(nil), view.ShadowTiles...),
		RedDoraMultiplier:  view.RedDoraMultiplier,
		RoundWindTile:      view.RoundWind,
		SelfWindTile:       view.SelfWind,
		IsParent:           view.IsParent || view.SelfWind == 27,
		DiscardTiles:       append([]int(nil), view.SelfRiver...),
		LeftTiles34:        left,
		LeftDrawTilesCount: leftDraw,
		NukiDoraNum:        view.NukiDoraNum,
	}
}
