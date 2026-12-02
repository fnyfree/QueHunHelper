package main

// engine/searchengine —— 深度搜索型日麻评估引擎（委员会主力位，权重 2.0）
//
// 核心升级（v3.40）：
//   1. 精确盘面真值接入：使用真实牌山剩余表 LeftTiles34（含三麻 2-8m 清零、宝牌指示牌、四家牌河与副露扣减）、
//      自家牌河 DiscardTiles（精确识别舍牌振听 Furiten）、赤五 NumRedFives、亲家 1.5x 加成、三麻拔北宝牌。
//   2. 听牌（shanten==0）真实期望价值：修补 util 在 shanten==0 时 MixedRoundPoint 恒为 0 的盲区，
//      改用 max(RiichiPoint, DamaPoint) × (AvgAgariRate/100) 计算听牌切牌的真实打点期望。
//   3. 早巡向听倒退（incShantenResults14）纳入搜索候选：当门清一向听进张窄（<9枚）且向听倒退速度分更高时，
//      将改良拆搭纳入统一评分。
//   4. 振听与赤宝牌保护：对一向听/听牌振听路线施加惩罚，对同牌效下切宝牌/唯一赤五施加微调负权（优先留宝牌）。
//   5. 定量放铳率防守（util.CalculateRiskTiles34）：结合筋牌、壁牌（NC/OC）、字牌、巡目计算精确铳率惩罚。

import (
	"bufio"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"sort"

	"github.com/fnyfree/QueHunHelper/engine"
	"github.com/fnyfree/QueHunHelper/util"
	"github.com/fnyfree/QueHunHelper/util/model"
)

type request struct {
	View *engine.GameView `json:"view"`
}

type reply struct {
	OK         bool        `json:"ok"`
	Error      string      `json:"error,omitempty"`
	Decision   interface{} `json:"decision"`
	Candidates []cand      `json:"candidates,omitempty"`
}

type cand struct {
	OpType  int     `json:"op_type"`
	Tile    int     `json:"tile"`
	OpIndex int     `json:"op_index"`
	Score   float64 `json:"score"`
}

func main() {
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 1024*1024), 1024*1024)
	out := json.NewEncoder(os.Stdout)
	for sc.Scan() {
		var req request
		if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
			_ = out.Encode(reply{OK: false, Error: err.Error()})
			continue
		}
		_ = out.Encode(decide(req.View))
	}
}

type scoredCand struct {
	cand       cand
	mixed      float64 // 局收支 / 听牌打点期望
	speed      float64 // 综合速度分（兼顾进张与前进后好型率）
	impr       float64 // 一巡改良加权进张均值
	agari      float64 // 参考和率%
	mc         float64 // 独立蒙特卡洛（Monte Carlo）多步摸牌推演到达听牌/和牌率
	furiten    float64 // 振听率 (0~1)
	isDoraLoss bool    // 是否损失宝牌或唯一赤五
	noYaku     bool    // 副露听牌是否无役
	backwards  bool    // 是否向听倒退
}

func decide(v *engine.GameView) (rep reply) {
	if v == nil {
		return reply{OK: false, Error: "nil view"}
	}
	hasDiscard := false
	for _, op := range v.Operations {
		if op.Type == 1 {
			hasDiscard = true
			break
		}
	}
	if !hasDiscard {
		return reply{OK: true, Decision: cand{OpType: 0, Tile: -1}}
	}
	if n := util.CountOfTiles34(v.Hand34); n%3 != 2 || n > 14 {
		return reply{OK: false, Error: fmt.Sprintf("bad hand size: %d", n)}
	}

	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintf(os.Stderr, "searchengine panic: %v\n", r)
			rep = reply{OK: false, Error: fmt.Sprintf("panic: %v", r)}
		}
	}()

	pi := buildPlayerInfo(v)
	shanten, results14, incResults14 := calc14(pi)

	// 合并常规何切、早巡高价值向听倒退、以及副露全无役听牌时的拆听有役脱困候选
	allRes := make([]*util.Hand14AnalysisResult, 0, len(results14)+4)
	backwardsMap := map[int]bool{}
	allOpenNoYaku := shanten == 0 && len(results14) > 0
	for _, r := range results14 {
		allRes = append(allRes, r)
		if r == nil || r.Result13 == nil || !r.Result13.IsNaki || (len(r.Result13.YakuTypes) > 0 && r.Result13.AvgAgariRate > 0) {
			allOpenNoYaku = false
		}
	}
	if shanten == 1 && v.Junme < 9 && len(v.Melds) == 0 && len(incResults14) > 0 {
		if len(results14) == 0 || (results14[0].Result13.Waits.AllCount() < 9 && incResults14[0].Result13.MixedWaitsScore > results14[0].Result13.MixedWaitsScore) {
			for i := 0; i < len(incResults14) && i < 2; i++ {
				allRes = append(allRes, incResults14[i])
				backwardsMap[incResults14[i].DiscardTile] = true
			}
		}
	} else if allOpenNoYaku && pi.LeftDrawTilesCount >= 12 && len(incResults14) > 0 {
		added := 0
		for _, r := range incResults14 {
			if r == nil || r.Result13 == nil || len(r.Result13.YakuTypes) == 0 {
				continue
			}
			allRes = append(allRes, r)
			backwardsMap[r.DiscardTile] = true
			added++
			if added >= 3 {
				break
			}
		}
	}

	var sc []scoredCand
	seen := map[int]bool{}
	for _, r := range allRes {
		if r == nil || r.Result13 == nil || seen[r.DiscardTile] {
			continue
		}
		seen[r.DiscardTile] = true
		opIndex := 0
		for _, op := range v.Operations {
			if op.Type != 1 {
				continue
			}
			if len(op.Combination) == 0 || containsTile(op.Combination, r.DiscardTile) {
				opIndex = op.Index
				break
			}
		}

		// 修正 shanten==0 时 MixedRoundPoint 为 0 的盲区：用真实立直/默听打点 × 和率衡量听牌价值
		r13 := r.Result13
		mixedVal := r13.MixedRoundPoint
		if r13.Shanten == 0 {
			bestPt := math.Max(r13.RiichiPoint, r13.DamaPoint)
			if bestPt <= 0 && len(r13.YakuTypes) > 0 {
				bestPt = 1500
			}
			mixedVal = bestPt * (r13.AvgAgariRate / 100.0)
		}

		speedVal := float64(r13.Waits.AllCount())
		if r13.MixedWaitsScore > 0 {
			speedVal = float64(r13.Waits.AllCount())*0.6 + r13.MixedWaitsScore*0.4
		}

		// 检查是否切掉宝牌或手中唯一赤五
		doraLoss := r.IsDiscardDoraTile
		if !doraLoss && r.DiscardTile < 27 && r.DiscardTile%9 == 4 && len(v.HandRedFives) == 3 {
			suit := r.DiscardTile / 9
			if v.HandRedFives[suit] > 0 && v.Hand34[r.DiscardTile] <= v.HandRedFives[suit] {
				doraLoss = true
			}
		}

		sc = append(sc, scoredCand{
			cand:       cand{OpType: 1, Tile: r.DiscardTile, OpIndex: opIndex},
			mixed:      mixedVal,
			speed:      speedVal,
			impr:       r13.AvgImproveWaitsCount,
			agari:      r13.AvgAgariRate,
			mc:         mcRolloutScore(r13, pi.LeftTiles34, pi.LeftDrawTilesCount),
			furiten:    r13.FuritenRate,
			isDoraLoss: doraLoss,
			noYaku:     r13.IsNaki && (len(r13.YakuTypes) == 0 || (r13.Shanten == 0 && r13.AvgAgariRate <= 0)),
			backwards:  backwardsMap[r.DiscardTile],
		})
	}
	if len(sc) == 0 {
		return reply{OK: false, Error: "no candidates"}
	}

	nMixed := rangeNorm(sc, func(s scoredCand) float64 { return s.mixed })
	nSpeed := rangeNorm(sc, func(s scoredCand) float64 { return s.speed })
	nImpr := rangeNorm(sc, func(s scoredCand) float64 { return s.impr })
	nAgari := rangeNorm(sc, func(s scoredCand) float64 { return s.agari })
	nMC := rangeNorm(sc, func(s scoredCand) float64 { return s.mc })

	// 计算三家定量放铳风险表（立直家权重 1.0，2+副露家按巡目加权）
	riskTable, hasThreat := computeCombinedRisk(v, pi)

	// 结合向听阶段 + 顺位场况（领跑速流 lead / 逆转做大 chase / 均衡 normal）+ 独立蒙特卡洛推演动态分配权重：
	placeMode := calcPlacementMode(v)
	wMixed, wSpeed, wImpr, wAgari, wMC := 0.22, 0.28, 0.12, 0.16, 0.22
	if shanten >= 2 || len(v.Melds) > 0 {
		wMixed, wSpeed, wImpr, wAgari, wMC = 0.16, 0.34, 0.10, 0.18, 0.22
	} else if shanten == 0 {
		wMixed, wSpeed, wImpr, wAgari, wMC = 0.28, 0.22, 0.00, 0.32, 0.18
	}
	if placeMode == "lead" && shanten >= 1 {
		// 领跑速流态：1位大优或 All-Last 1位时，全力加速流局/速和，压低贪打点倾向
		wMixed, wSpeed, wImpr, wAgari, wMC = 0.10, 0.40, 0.08, 0.20, 0.22
	} else if placeMode == "chase" && shanten >= 1 {
		// 逆转追分态：4位大劣或 All-Last 落后时，提高打点权重，追求能翻盘的手役
		wMixed, wSpeed, wImpr, wAgari, wMC = 0.40, 0.20, 0.10, 0.12, 0.18
	}
	for i := range sc {
		score := wMixed*nMixed[i] + wSpeed*nSpeed[i] + wImpr*nImpr[i] + wAgari*nAgari[i] + wMC*nMC[i]

		// 副露无役听牌强惩罚（避免走入无役无法和牌的死胡同，压过拆听有役 1 向听分差）
		if sc[i].noYaku {
			score -= 1.50
		}

		// 振听惩罚（听牌或一向听振听时显著降权，优先无振听好型）
		if sc[i].furiten >= 1.0 && shanten <= 1 {
			score -= 0.25
		} else if sc[i].furiten > 0 && shanten <= 1 {
			score -= 0.10
		}

		// 宝牌/赤五保留微调：牌效接近时优先保留宝牌与赤五及其邻牌搭子潜力
		if sc[i].isDoraLoss && shanten >= 1 {
			score -= 0.055
		} else if shanten >= 1 && isDoraNeighbour(v, sc[i].cand.Tile) {
			score -= 0.03
		}

		// 早巡字牌/中晚巡安牌节奏微调：
		// - 早巡（<=6巡）且无威胁时，孤张客风/死字牌微调加分先切，保留中张靠张弹性；
		// - 中晚巡（>=8巡）且手牌两向听以上较慢时，完全安全的绝张字牌（剩余0枚）微调保留作安牌盾牌。
		tile := sc[i].cand.Tile
		if tile >= 27 && tile < 34 && v.Hand34[tile] == 1 {
			isYakuHonor := tile >= 31 || tile == v.RoundWind || tile == v.SelfWind
			if !hasThreat && v.Junme <= 6 && !isYakuHonor && shanten >= 1 {
				score += 0.025
			} else if v.Junme >= 8 && shanten >= 2 && len(pi.LeftTiles34) == 34 && pi.LeftTiles34[tile] == 0 {
				score -= 0.035
			}
		}

		// 定量防守惩罚
		if hasThreat {
			if tile >= 0 && tile < 34 {
				rk := riskTable[tile] // 0 ~ 30+ (%)
				// 按向听数与顺位场况调节防守敏感度：领跑态极度规避放铳，听牌适度对日
				riskFactor := 0.025
				if shanten >= 2 {
					riskFactor = 0.045
				} else if shanten == 0 {
					riskFactor = 0.015
				}
				if placeMode == "lead" {
					riskFactor *= 1.35
				}
				score -= rk * riskFactor
			}
		}

		sc[i].cand.Score = score
	}
	sort.SliceStable(sc, func(x, y int) bool {
		if sc[x].cand.Score != sc[y].cand.Score {
			return sc[x].cand.Score > sc[y].cand.Score
		}
		return sc[x].cand.Tile < sc[y].cand.Tile
	})
	// 保序正值映射：仅当最低分低于 0.05 时整体平移为正分，绝不在排序前夹断或单抬 sc[0] 破坏风险序
	minScore := sc[len(sc)-1].cand.Score
	if minScore < 0.05 {
		shift := 0.05 - minScore
		for i := range sc {
			sc[i].cand.Score += shift
		}
	}
	top := 5
	if len(sc) < top {
		top = len(sc)
	}
	cands := make([]cand, 0, top)
	for i := 0; i < top; i++ {
		cands = append(cands, sc[i].cand)
	}
	return reply{OK: true, Decision: cands[0], Candidates: cands}
}

// computeCombinedRisk 利用 util.CalculateRiskTiles34 计算各张牌对立直/副露威胁家的综合放铳率
func computeCombinedRisk(v *engine.GameView, pi *model.PlayerInfo) ([]float64, bool) {
	combined := make([]float64, 34)
	hasThreat := false
	for _, opp := range v.Opponents {
		weight := 0.0
		if opp.IsRiichi {
			weight = 1.0
			hasThreat = true
		} else if len(opp.Melds) >= 2 && opp.Discards >= 6 {
			weight = 0.45
			hasThreat = true
		}
		if weight <= 0 {
			continue
		}
		safe := make([]bool, 34)
		for _, t := range opp.River {
			if t >= 0 && t < 34 {
				safe[t] = true
			}
		}
		for _, t := range opp.SafeTiles {
			if t >= 0 && t < 34 {
				safe[t] = true
			}
		}
		turns := opp.Discards
		if turns <= 0 {
			turns = v.Junme
		}
		if turns <= 0 {
			turns = 1
		}
		if turns > util.MaxTurns {
			turns = util.MaxTurns
		}
		oppWind := opp.SelfWind
		if oppWind < 27 || oppWind > 30 {
			oppWind = 28
		}
		rk34 := util.CalculateRiskTiles34(turns, safe, pi.LeftTiles34, pi.DoraTiles, v.RoundWind, oppWind)
		for t := 0; t < 34; t++ {
			r := rk34[t] * weight
			combined[t] = combined[t] + r - (combined[t]*r)/100.0
		}
	}
	return combined, hasThreat
}

// isDoraNeighbour 判断单张数牌是否为宝牌或手中赤五的紧邻靠张（±1 同花色），用于保留宝牌周边成搭潜力
func isDoraNeighbour(v *engine.GameView, tile int) bool {
	if tile < 0 || tile >= 27 || v.Hand34[tile] != 1 {
		return false
	}
	suit := tile / 9
	num := tile % 9
	for _, dt := range v.DoraIndicators {
		if dt >= 0 && dt < 27 && dt/9 == suit {
			dn := dt % 9
			if num+1 == dn || num-1 == dn {
				return true
			}
		}
	}
	if len(v.HandRedFives) == 3 && v.HandRedFives[suit] > 0 && (num == 3 || num == 5) {
		return true
	}
	return false
}

// calcPlacementMode 根据四家当前分数与是否 All-Last 判定战术场况模式：
//   - "lead"  （领跑速流态）：1位且（All-Last 或 >=32000分）
//   - "chase" （逆转做大态）：4位且 <18000分，或 All-Last 3/4位且落后前顺位 >=4000分
//   - "normal"（均衡标准态）
func calcPlacementMode(v *engine.GameView) string {
	// 全 0 表示未记录分数，回退均衡态；0 分或负分对局（未飞/负分继续）仍正常判断顺位
	if v.Scores == [4]int{} {
		return "normal"
	}
	selfSc := v.Scores[0]
	pNum := v.PlayerNumber
	if pNum != 3 {
		pNum = 4
	}
	rank := 1
	var otherScores []int
	for i := 1; i < len(v.Scores); i++ {
		// 三麻使用 4 槽位数组，虚拟北家（SelfWind==30）需跳过而非按下标截断（否则会漏掉 who==3 的真实对手）
		if pNum == 3 && i-1 < len(v.Opponents) && v.Opponents[i-1].SelfWind == 30 {
			continue
		}
		if pNum == 3 && i-1 < len(v.Opponents) && v.Opponents[i-1].SelfWind == 0 && i >= 3 && v.Scores[i] == 0 {
			continue
		}
		otherScores = append(otherScores, v.Scores[i])
		if v.Scores[i] > selfSc {
			rank++
		}
	}
	if len(otherScores) == 0 {
		return "normal"
	}
	sort.Ints(otherScores) // 升序
	if rank == 1 && (v.IsAllLast || selfSc >= 32000) {
		return "lead"
	}
	if rank == pNum && selfSc < 18000 {
		return "chase"
	}
	if v.IsAllLast && rank >= 3 {
		// All-Last 落后于上一顺位 >= 4000 点时，必须做大牌逆转
		idx := len(otherScores) - (rank - 1)
		if idx >= 0 && idx < len(otherScores) && otherScores[idx]-selfSc >= 4000 {
			return "chase"
		}
	}
	return "normal"
}

// mcRolloutScore 独立蒙特卡洛（Monte Carlo）多巡牌山抽样推演：
// 基于真实剩余牌山 leftTiles34 对切牌后的手牌状态进行 160 次无放回多步摸牌模拟，
// 综合评估在未来 horizon 巡内实际摸入有效牌（Waits）、触发改良（Improves）及二段进张（NextShantenWaitsCountMap）的经验概率。
func mcRolloutScore(r13 *util.Hand13AnalysisResult, leftTiles34 []int, leftDraw int) float64 {
	if r13 == nil || len(leftTiles34) != 34 {
		return 0
	}
	totalWall := 0
	for _, c := range leftTiles34 {
		if c > 0 {
			totalWall += c
		}
	}
	if totalWall <= 0 {
		return 0
	}
	waitsCnt := r13.Waits.AllCount()
	if waitsCnt <= 0 {
		return 0
	}
	horizon := leftDraw / 4
	if horizon < 2 {
		horizon = 2
	}
	if horizon > 6 {
		horizon = 6
	}

	// 构造确定性高速 PRNG（xorshift64*，保证相同盘面可复现且耗时 <1ms）
	var seed uint64 = 0x9E3779B97F4A7C15 ^ uint64(waitsCnt*131+r13.Shanten*977+totalWall*31)
	for i, c := range r13.Tiles34 {
		if c > 0 {
			seed ^= uint64((i+1)*c) * 0xBF58476D1CE4E5B9
			seed = (seed << 13) | (seed >> 51)
		}
	}
	nextRand := func(n int) int {
		seed ^= seed >> 12
		seed ^= seed << 25
		seed ^= seed >> 27
		return int((seed * 0x2545F4914F6CDD1D) % uint64(n))
	}

	// 将剩余牌山展开为牌池切片供快速抽样
	deck := make([]int, 0, totalWall)
	for t, c := range leftTiles34 {
		for k := 0; k < c; k++ {
			deck = append(deck, t)
		}
	}
	nDeck := len(deck)
	if nDeck < horizon {
		horizon = nDeck
	}

	const rollouts = 160
	totalUtility := 0.0

	for sim := 0; sim < rollouts; sim++ {
		curWaits := waitsCnt
		curShanten := r13.Shanten
		simUtility := 0.0

		for step := 0; step < horizon; step++ {
			// 在 [step, nDeck) 中随机抽一张牌（部分 Fisher-Yates）
			pickIdx := step + nextRand(nDeck-step)
			drawn := deck[pickIdx]
			deck[step], deck[pickIdx] = deck[pickIdx], deck[step]

			turnDiscount := float64(horizon-step) / float64(horizon)
			if w, ok := r13.Waits[drawn]; ok && w > 0 {
				if curShanten <= 0 {
					// 听牌直接自摸和牌
					simUtility += 1.5 * turnDiscount
					break
				} else if curShanten == 1 {
					// 一向听进听牌：结合进听后的好型进张数加权
					nextW := float64(r13.NextShantenWaitsCountMap[drawn])
					if nextW <= 0 {
						nextW = 4.0
					}
					simUtility += (0.8 + 0.06*nextW) * turnDiscount
					break
				} else {
					// 两向听及以上前进一向听，后续按前进后平均进张概率继续推演
					nextW := float64(r13.NextShantenWaitsCountMap[drawn])
					if nextW <= 0 {
						nextW = r13.AvgNextShantenWaitsCount
					}
					remSteps := float64(horizon - step - 1)
					pTenpai := 1.0 - math.Pow(math.Max(0, 1.0-nextW/float64(totalWall)), remSteps)
					simUtility += (0.45 + 0.55*pTenpai) * turnDiscount
					break
				}
			} else if r13.Improves != nil {
				if impWaits, ok := r13.Improves[drawn]; ok {
					if impCnt := impWaits.AllCount(); impCnt > curWaits {
						// 摸入改良牌：提升后续巡目的有效进张率
						curWaits = impCnt
						simUtility += 0.12 * float64(impCnt-waitsCnt) / 8.0 * turnDiscount
					}
				}
			}
		}
		totalUtility += simUtility
	}
	return totalUtility / float64(rollouts)
}



func containsTile(comb []int, tile int) bool {
	for _, t := range comb {
		if t == tile {
			return true
		}
	}
	return false
}

func rangeNorm(sc []scoredCand, get func(scoredCand) float64) []float64 {
	out := make([]float64, len(sc))
	mn, mx := get(sc[0]), get(sc[0])
	for i, s := range sc {
		v := get(s)
		if v < mn {
			mn = v
		}
		if v > mx {
			mx = v
		}
		out[i] = v
	}
	if mx-mn < 1e-9 {
		for i := range out {
			out[i] = 0
		}
		return out
	}
	for i := range out {
		out[i] = (out[i] - mn) / (mx - mn)
	}
	return out
}

func calc14(pi *model.PlayerInfo) (int, util.Hand14AnalysisResultList, util.Hand14AnalysisResultList) {
	return util.CalculateShantenWithImproves14(pi)
}

func buildPlayerInfo(v *engine.GameView) *model.PlayerInfo {
	hand := make([]int, 34)
	copy(hand, v.Hand34)
	melds := make([]model.Meld, 0, len(v.Melds))
	for _, m := range v.Melds {
		mm := model.Meld{MeldType: kindToModel(m.Kind), Tiles: append([]int(nil), m.Tiles...)}
		melds = append(melds, mm)
	}
	var left []int
	if len(v.LeftTiles34) == 34 {
		left = make([]int, 34)
		copy(left, v.LeftTiles34)
	} else {
		left = util.InitLeftTiles34WithTiles34(hand)
		if v.PlayerNumber == 3 {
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
		for _, t := range v.SelfRiver {
			if t >= 0 && t < 34 && left[t] > 0 {
				left[t]--
			}
		}
		for _, opp := range v.Opponents {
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
	leftDraw := v.LeftTileCount
	if v.HasLeftDraw {
		leftDraw = v.LeftDrawCount
		if leftDraw < 0 {
			leftDraw = 0
		}
	} else if leftDraw <= 0 {
		leftDraw = util.CountOfTiles34(left)
	}
	numRed := make([]int, 3)
	if len(v.NumRedFives) == 3 {
		copy(numRed, v.NumRedFives)
	}
	var handRed []int
	if len(v.HandRedFives) == 3 {
		handRed = append([]int(nil), v.HandRedFives...)
	}
	return &model.PlayerInfo{
		HandTiles34:        hand,
		Melds:              melds,
		DoraTiles:          append([]int(nil), v.DoraIndicators...),
		NumRedFives:        numRed,
		HandRedFives:       handRed,
		ShadowTiles:        append([]int(nil), v.ShadowTiles...),
		RedDoraMultiplier:  v.RedDoraMultiplier,
		RoundWindTile:      v.RoundWind,
		SelfWindTile:       v.SelfWind,
		IsParent:           v.IsParent || v.SelfWind == 27,
		DiscardTiles:       append([]int(nil), v.SelfRiver...),
		LeftTiles34:        left,
		LeftDrawTilesCount: leftDraw,
		NukiDoraNum:        v.NukiDoraNum,
	}
}

func kindToModel(kind int) int {
	switch kind {
	case 0:
		return model.MeldTypePon
	case 1:
		return model.MeldTypeChi
	case 2:
		return model.MeldTypeMinkan
	case 3:
		return model.MeldTypeAnkan
	case 4:
		return model.MeldTypeKakan
	default:
		return model.MeldTypePon
	}
}
