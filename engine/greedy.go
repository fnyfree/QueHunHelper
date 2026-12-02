package engine

// engine/greedy.go —— 贪心引擎：纯进张最大化（进程内快速引擎）
//
// 定位：给委员会提供多样性。akochan 是搜索型引擎（打点/期望），heuristic 是
// 规则型引擎，两者在部分局面下会给出"安全但慢"的切牌；greedy 只盯"最快听牌/
// 最快和牌"的进张数，权重给低（默认 0.5），在委员会里扮演"催速度"的角色。
//
// 实现：复用 util.CalculateShantenWithImproves14 一次完整计算（13 张手牌的向听
// 分析天然覆盖所有切牌分支，无需对每个可切牌重复调用），取结果前 5 个
// DiscardTile 作为候选（去重），score = 切后手牌的进张数（Result13.Waits.AllCount()）。
//
// 与根包 newModelPlayerInfo 的区别：GameView 只有剩余牌总数（无逐牌剩余），
// 因此 LeftTiles34 用"4 副牌 - 自家手牌/副露"近似（util 兜底方案），
// 进张数会偏乐观；融合时各引擎做引擎内归一化，绝对数值不影响权重比例。

import (
	"fmt"
	"sort"

	"github.com/fnyfree/QueHunHelper/util"
	"github.com/fnyfree/QueHunHelper/util/model"
)

// greedyMaxCandidates 贪心引擎输出的候选数上限
const greedyMaxCandidates = 5

// GreedyEngine 贪心引擎（无状态，并发安全）
type GreedyEngine struct{}

// NewGreedyEngine 创建贪心引擎
func NewGreedyEngine() *GreedyEngine { return &GreedyEngine{} }

// Name 引擎名
func (g *GreedyEngine) Name() string { return "greedy" }

// Decide 返回进张数最大的切牌（候选集第一名）
func (g *GreedyEngine) Decide(view *GameView) (Decision, error) {
	dec, _, err := g.DecideCandidates(view)
	return dec, err
}

// DecideCandidates 实现 CandidateProvider：返回最优切牌与进张数 Top5 候选。
// 任何 util panic / 异常数据都会转成 error 返回（委员会据此剔除本引擎）。
func (g *GreedyEngine) DecideCandidates(view *GameView) (dec Decision, cands []Candidate, err error) {
	// util 计算可能 panic（畸形手牌），转为 error 上抛
	defer func() {
		if rec := recover(); rec != nil {
			err = fmt.Errorf("greedy 计算 panic: %v", rec)
			dec = Decision{OpType: 0, Tile: -1}
			cands = nil
		}
	}()

	// 无切牌操作 → 空决策 + 空候选（不参与融合，但算成功贡献）
	hasDiscard := false
	for _, op := range view.Operations {
		if op.Type == 1 {
			hasDiscard = true
			break
		}
	}
	if !hasDiscard {
		return Decision{OpType: 0, Tile: -1, OpIndex: 0, Score: 0}, nil, nil
	}

	var playerInfo *model.PlayerInfo
	var shanten int
	var results14, incResults14 util.Hand14AnalysisResultList
	if view.Precomputed != nil && view.Precomputed.PlayerInfo != nil {
		playerInfo = view.Precomputed.PlayerInfo
		shanten = view.Precomputed.Shanten
		results14 = view.Precomputed.Results14
		incResults14 = view.Precomputed.IncResults14
	} else {
		playerInfo = buildGreedyPlayerInfo(view)
		shanten, results14, incResults14 = util.CalculateShantenWithImproves14(playerInfo)
	}
	if shanten < 0 {
		// 手牌已和（14 张含和牌）：上层动作守卫会先走自摸/荣和，走到这里属于
		// 异常视图；greedy 拒绝给出"拆和牌"的切法，返回错误让池剔除。
		return Decision{}, nil, fmt.Errorf("greedy：手牌已和（shanten=%d），拒绝切牌", shanten)
	}

	isNoYaku := func(r *util.Hand13AnalysisResult) bool {
		return r != nil && r.IsNaki && (len(r.YakuTypes) == 0 || (r.Shanten == 0 && r.AvgAgariRate <= 0))
	}

	// util 已按自身规则排序（进张/局收支优先），取前 5 个不重复的 DiscardTile；
	// 副露无役切法将进张分大幅折减，防止压过有役路线。
	seen := map[int]bool{}
	allNoYaku := len(results14) > 0
	for _, r := range results14 {
		if r == nil || r.Result13 == nil {
			continue
		}
		t := r.DiscardTile
		if seen[t] {
			continue
		}
		seen[t] = true
		sc := float64(r.Result13.Waits.AllCount())
		if isNoYaku(r.Result13) {
			sc *= 0.01
		} else {
			allNoYaku = false
		}
		cands = append(cands, Candidate{
			OpType:  1,
			Tile:    t,
			OpIndex: greedyOpIndex(view, t),
			Score:   sc,
		})
		if !allNoYaku && len(cands) >= greedyMaxCandidates {
			break
		}
	}

	// 副露 0 向听全部无役时，补充有役的向听倒退候选，避免在死胡同里硬盯无役进张数
	if shanten == 0 && allNoYaku && playerInfo.LeftDrawTilesCount >= 12 {
		added := 0
		for _, r := range incResults14 {
			if r == nil || r.Result13 == nil || seen[r.DiscardTile] {
				continue
			}
			if len(r.Result13.YakuTypes) == 0 {
				continue
			}
			seen[r.DiscardTile] = true
			cands = append(cands, Candidate{
				OpType:  1,
				Tile:    r.DiscardTile,
				OpIndex: greedyOpIndex(view, r.DiscardTile),
				Score:   float64(r.Result13.Waits.AllCount()),
			})
			added++
			if added >= 3 {
				break
			}
		}
	}

	if len(cands) == 0 {
		return Decision{}, nil, fmt.Errorf("greedy：无可用切牌候选")
	}
	// 分数（进张数）降序，同分按 DiscardTile 稳定排序
	sort.SliceStable(cands, func(i, j int) bool {
		if cands[i].Score != cands[j].Score {
			return cands[i].Score > cands[j].Score
		}
		return cands[i].Tile < cands[j].Tile
	})
	if len(cands) > greedyMaxCandidates {
		cands = cands[:greedyMaxCandidates]
	}
	dec = Decision{OpType: 1, Tile: cands[0].Tile, OpIndex: cands[0].OpIndex, Score: cands[0].Score}
	return dec, cands, nil
}

// greedyOpIndex 尽力而为地找"切这张牌"对应 operation_list 下标（找不到给 0）。
// 上层切牌决策只用 Tile（auto_action.go 校验 counts[dec.Tile]>0），OpIndex 是参考信息。
func greedyOpIndex(view *GameView, tile int) int {
	for _, op := range view.Operations {
		if op.Type != 1 {
			continue
		}
		if len(op.Combination) == 0 {
			return op.Index
		}
		for _, ct := range op.Combination {
			if ct == tile {
				return op.Index
			}
		}
	}
	return 0
}

// buildGreedyPlayerInfo 从 GameView 构造 util 需要的 model.PlayerInfo。
// 注意：DoraIndicators 在 GameView 中已是"宝牌本身"（根包 buildGameView 传入
// d.doraList()），此处直接拷贝。
func buildGreedyPlayerInfo(view *GameView) *model.PlayerInfo {
	hand := make([]int, 34)
	for i := 0; i < 34 && i < len(view.Hand34); i++ {
		hand[i] = view.Hand34[i]
	}
	// 副露转换：engine.Meld.Kind(0碰1吃2明杠3暗杠4加杠) → model.MeldType(0吃1碰2暗杠3明杠4加杠)
	melds := make([]model.Meld, 0, len(view.Melds))
	for _, m := range view.Melds {
		mm := model.Meld{
			MeldType:   engineKindToModel(m.Kind),
			Tiles:      append([]int(nil), m.Tiles...),
			SelfTiles:  append([]int(nil), m.Tiles...),
			CalledTile: -1,
		}
		melds = append(melds, mm)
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

// engineKindToModel engine.Meld.Kind → model.MeldType 映射
func engineKindToModel(kind int) int {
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
