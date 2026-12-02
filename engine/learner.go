package engine

// engine/learner.go —— 内置战术级自适应自学习引擎（TD 策略梯度 + 安全边界约束）
//
// 设计原理：
//   - 与 Mortal 等需百万盘 GPU 自博弈的深度网络不同，实盘挂机面临高方差运势噪声；
//     直接在少数对局上训练百万参数极易灾难性遗忘。
//   - 本引擎在 16 个领域战术特征（打点期望 / 进张速度 / 一巡改良 / 和牌率 / 振听 /
//     宝牌保留 / 副露无役惩罚 / 各向听防铳系数 / 顺位流态偏好 / 门清立直潜力 /
//     断幺好型）上，以手工调优的专家权重为先验锚点 w0，仅在受控边界 [MinDelta, MaxDelta]
//     内通过折扣优势策略梯度（REINFORCE + EMA 基线 + AdaGrad/RMS 正则）自适应微调 Δw。
//   - 安全底线：副露无役死胡同惩罚（open_noyaku_pen）MinDelta=0.00，永不减弱；
//     防铳特征只在场上有立直/高危副露威胁时激活；放铳致命一手承担集中归因梯度。

import (
	"fmt"
	"math"
	"sort"
	"sync"

	"github.com/fnyfree/QueHunHelper/util"
	"github.com/fnyfree/QueHunHelper/util/model"
)

const (
	NumLearnerFeatures = 16
	learnerMaxCands    = 5
)

// FeatureSpec 描述单个战术特征的语义、专家先验权值及安全更新上下界。
type FeatureSpec struct {
	Key      string  `json:"key"`
	LabelZH  string  `json:"label"`
	Prior    float64 `json:"prior"`
	MinDelta float64 `json:"min_delta"`
	MaxDelta float64 `json:"max_delta"`
}

// LearnerFeatureSpecs 16 维日麻战术特征谱与安全先验锚点。
var LearnerFeatureSpecs = [NumLearnerFeatures]FeatureSpec{
	{Key: "ev_mixed", LabelZH: "打点期望/局收支", Prior: 0.95, MinDelta: -0.35, MaxDelta: 0.35},
	{Key: "ukeire_speed", LabelZH: "有效进张速度", Prior: 1.05, MinDelta: -0.35, MaxDelta: 0.35},
	{Key: "improve_waits", LabelZH: "一巡好型改良", Prior: 0.45, MinDelta: -0.30, MaxDelta: 0.30},
	{Key: "agari_rate", LabelZH: "参考和牌率", Prior: 0.70, MinDelta: -0.35, MaxDelta: 0.35},
	{Key: "furiten_pen", LabelZH: "振听规避惩罚", Prior: 0.80, MinDelta: -0.25, MaxDelta: 0.45},
	{Key: "dora_keep", LabelZH: "宝牌/赤五保留", Prior: 0.30, MinDelta: -0.20, MaxDelta: 0.35},
	{Key: "open_noyaku_pen", LabelZH: "副露无役死胡同惩罚", Prior: 3.00, MinDelta: 0.00, MaxDelta: 0.50},
	{Key: "early_honor_cut", LabelZH: "早巡孤张客风先切", Prior: 0.18, MinDelta: -0.18, MaxDelta: 0.25},
	{Key: "late_safe_shield", LabelZH: "中晚巡绝张安牌留盾", Prior: 0.22, MinDelta: -0.15, MaxDelta: 0.30},
	{Key: "risk_shanten2", LabelZH: "两向听以上防铳权重", Prior: 1.15, MinDelta: -0.30, MaxDelta: 0.65},
	{Key: "risk_shanten1", LabelZH: "一向听攻防防铳权重", Prior: 0.70, MinDelta: -0.30, MaxDelta: 0.55},
	{Key: "risk_tenpai", LabelZH: "听牌对日防铳权重", Prior: 0.40, MinDelta: -0.25, MaxDelta: 0.50},
	{Key: "lead_fast_bias", LabelZH: "1位领跑速流倾向", Prior: 0.45, MinDelta: -0.25, MaxDelta: 0.45},
	{Key: "chase_value_bias", LabelZH: "逆境追分做大倾向", Prior: 0.45, MinDelta: -0.25, MaxDelta: 0.45},
	{Key: "menzen_riichi_pot", LabelZH: "门清立直打点潜力", Prior: 0.30, MinDelta: -0.20, MaxDelta: 0.35},
	{Key: "tanyao_goodshape", LabelZH: "断幺中张好型保持", Prior: 0.20, MinDelta: -0.18, MaxDelta: 0.30},
}

// LearnerCandFeatures 单个切牌候选在当前盘面下的 16 维战术特征向量。
type LearnerCandFeatures struct {
	Tile    int                         `json:"tile"`
	OpIndex int                         `json:"op_index"`
	Risk    float64                     `json:"risk"`
	Feats   [NumLearnerFeatures]float64 `json:"feats"`
}

// LearnerStep 轨迹中的单个可学习决策步（用于小局结束后离线/在线回溯归因）。
type LearnerStep struct {
	ChosenTile int                   `json:"chosen_tile"`
	Cands      []LearnerCandFeatures `json:"cands"`
}

// LearnerEngine 内置自学习推理/训练引擎（实现 DecisionEngine + CandidateProvider）。
type LearnerEngine struct {
	mu        sync.RWMutex
	deltaW    [NumLearnerFeatures]float64
	gradSq    [NumLearnerFeatures]float64
	emaReward float64
	episodes  int64
}

func NewLearnerEngine() *LearnerEngine {
	return &LearnerEngine{}
}

func (l *LearnerEngine) Name() string { return "learner" }

func (l *LearnerEngine) GetState() (deltaW, gradSq [NumLearnerFeatures]float64, ema float64, episodes int64) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.deltaW, l.gradSq, l.emaReward, l.episodes
}

func (l *LearnerEngine) LoadState(deltaW, gradSq [NumLearnerFeatures]float64, ema float64, episodes int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for i, spec := range LearnerFeatureSpecs {
		d := deltaW[i]
		if math.IsNaN(d) || math.IsInf(d, 0) {
			d = 0
		}
		if d < spec.MinDelta {
			d = spec.MinDelta
		} else if d > spec.MaxDelta {
			d = spec.MaxDelta
		}
		l.deltaW[i] = d

		g := gradSq[i]
		if math.IsNaN(g) || math.IsInf(g, 0) || g < 0 {
			g = 0
		}
		l.gradSq[i] = g
	}
	if math.IsNaN(ema) || math.IsInf(ema, 0) {
		ema = 0
	}
	l.emaReward = ema
	if episodes < 0 {
		episodes = 0
	}
	l.episodes = episodes
}

func (l *LearnerEngine) Reset() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.deltaW = [NumLearnerFeatures]float64{}
	l.gradSq = [NumLearnerFeatures]float64{}
	l.emaReward = 0
	l.episodes = 0
}

func (l *LearnerEngine) EffectiveWeights() [NumLearnerFeatures]float64 {
	l.mu.RLock()
	defer l.mu.RUnlock()
	var w [NumLearnerFeatures]float64
	for i, spec := range LearnerFeatureSpecs {
		w[i] = spec.Prior + l.deltaW[i]
	}
	return w
}

func (l *LearnerEngine) Decide(view *GameView) (Decision, error) {
	dec, _, err := l.DecideCandidates(view)
	return dec, err
}

func (l *LearnerEngine) DecideCandidates(view *GameView) (Decision, []Candidate, error) {
	if view == nil {
		return Decision{}, nil, fmt.Errorf("learner 收到空视图")
	}
	hasDiscard := false
	for _, op := range view.Operations {
		if op.Type == 1 {
			hasDiscard = true
			break
		}
	}
	if !hasDiscard {
		return Decision{OpType: 0, Tile: -1}, nil, nil
	}

	featCands, err := ExtractDiscardFeatures(view)
	if err != nil {
		return Decision{}, nil, err
	}
	dec, cands := l.ScoreFeatureCands(featCands)
	if len(cands) == 0 {
		return Decision{}, nil, fmt.Errorf("learner 无可用候选")
	}
	return dec, cands, nil
}

// ScoreFeatureCands 基于预先抽取好的特征候选直接打分排序（复用已缓存向听计算，零重复算牌开销）。
func (l *LearnerEngine) ScoreFeatureCands(featCands []LearnerCandFeatures) (Decision, []Candidate) {
	if len(featCands) == 0 {
		return Decision{OpType: 0, Tile: -1}, nil
	}
	w := l.EffectiveWeights()
	cands := make([]Candidate, 0, len(featCands))
	for _, fc := range featCands {
		z := 0.0
		for k := 0; k < NumLearnerFeatures; k++ {
			z += w[k] * fc.Feats[k]
		}
		sc := stableSoftplus(z) + 0.05
		cands = append(cands, Candidate{
			OpType:  1,
			Tile:    fc.Tile,
			OpIndex: fc.OpIndex,
			Score:   sc,
		})
	}
	sort.SliceStable(cands, func(i, j int) bool {
		if cands[i].Score != cands[j].Score {
			return cands[i].Score > cands[j].Score
		}
		return cands[i].Tile < cands[j].Tile
	})
	if len(cands) > learnerMaxCands {
		cands = cands[:learnerMaxCands]
	}
	dec := Decision{
		OpType:  1,
		Tile:    cands[0].Tile,
		OpIndex: cands[0].OpIndex,
		Score:   cands[0].Score,
	}
	return dec, cands
}

// UpdateEpisode 基于小局完整轨迹与终局效用更新特征微调权重 Δw。
//   - terminalUtility: 归一化局效用（和牌正向，点炮负向）
//   - selfDealin: 若本局为自家点炮收尾，则对最后一手决策施加集中负归因（避免误罚早巡正常牌效打法）
func (l *LearnerEngine) UpdateEpisode(steps []LearnerStep, terminalUtility float64, selfDealin bool, lr float64) bool {
	if len(steps) == 0 || lr <= 0 || math.IsNaN(terminalUtility) || math.IsInf(terminalUtility, 0) {
		return false
	}

	// 仅保留至少有 2 个可比候选且能定位实际所切牌的决策步
	type matchedStep struct {
		cands     []LearnerCandFeatures
		chosenIdx int
	}
	valid := make([]matchedStep, 0, len(steps))
	for _, st := range steps {
		if len(st.Cands) < 2 {
			continue
		}
		idx := -1
		for i, c := range st.Cands {
			if c.Tile == st.ChosenTile {
				idx = i
				break
			}
		}
		if idx >= 0 {
			valid = append(valid, matchedStep{cands: st.Cands, chosenIdx: idx})
		}
	}
	if len(valid) == 0 {
		return false
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	var w [NumLearnerFeatures]float64
	for i, spec := range LearnerFeatureSpecs {
		w[i] = spec.Prior + l.deltaW[i]
	}

	advBase := terminalUtility - l.emaReward
	if l.episodes == 0 {
		l.emaReward = terminalUtility
	} else {
		l.emaReward = 0.95*l.emaReward + 0.05*terminalUtility
	}
	l.episodes++

	var grad [NumLearnerFeatures]float64
	invSqrtT := 1.0 / math.Sqrt(float64(len(valid)))

	for t, st := range valid {
		n := len(st.cands)
		logits := make([]float64, n)
		maxL := math.Inf(-1)
		for i, c := range st.cands {
			z := 0.0
			for k := 0; k < NumLearnerFeatures; k++ {
				z += w[k] * c.Feats[k]
			}
			logits[i] = z
			if z > maxL {
				maxL = z
			}
		}
		probs := make([]float64, n)
		sumExp := 0.0
		for i, z := range logits {
			e := math.Exp(z - maxL)
			probs[i] = e
			sumExp += e
		}
		var meanPhi [NumLearnerFeatures]float64
		if sumExp > 0 {
			for i, c := range st.cands {
				p := probs[i] / sumExp
				for k := 0; k < NumLearnerFeatures; k++ {
					meanPhi[k] += p * c.Feats[k]
				}
			}
		}

		disc := math.Pow(0.88, float64(len(valid)-1-t))
		adv := disc * advBase
		if selfDealin {
			if t == len(valid)-1 {
				// 放铳致命手集中归因：强化高危决策惩罚，即使样本不多也能显式抬升防铳权重
				adv = -0.75 + 0.25*advBase
			} else {
				adv *= 0.25
			}
		}

		// 防守风险权重（9=risk_shanten2, 10=risk_shanten1, 11=risk_tenpai）按"是否放铳"反事实基准更新：
		// 未放铳小局（即使因他家自摸/流局微亏）选择安全牌也应保持非负生存基线，防止兜牌反而拉低防铳权重。
		riskAdv := adv
		if !selfDealin {
			if advBase > 0 {
				riskAdv = disc * math.Max(0.06, 0.25*advBase)
			} else {
				riskAdv = disc * 0.06
			}
		} else if riskAdv > -0.02 {
			riskAdv = -0.02
		}

		chosenPhi := st.cands[st.chosenIdx].Feats
		for k := 0; k < NumLearnerFeatures; k++ {
			a := adv
			if k >= 9 && k <= 11 {
				a = riskAdv
			}
			grad[k] += a * (chosenPhi[k] - meanPhi[k]) * invSqrtT
		}
	}

	for k, spec := range LearnerFeatureSpecs {
		g := grad[k] - 0.02*l.deltaW[k] // L2 先验锚点正则防漂移
		if math.IsNaN(g) || math.IsInf(g, 0) {
			continue
		}
		l.gradSq[k] = 0.99*l.gradSq[k] + g*g
		stepSize := lr / math.Sqrt(l.gradSq[k]+1.0)
		d := l.deltaW[k] + stepSize*g
		if d < spec.MinDelta {
			d = spec.MinDelta
		} else if d > spec.MaxDelta {
			d = spec.MaxDelta
		}
		l.deltaW[k] = d
	}
	return true
}

// ExtractDiscardFeatures 将 GameView 中的手牌候选抽取为 16 维规范化战术特征。
func ExtractDiscardFeatures(view *GameView) (out []LearnerCandFeatures, err error) {
	if view == nil {
		return nil, fmt.Errorf("nil view")
	}
	defer func() {
		if rec := recover(); rec != nil {
			out = nil
			err = fmt.Errorf("特征抽取 panic: %v", rec)
		}
	}()

	if n := util.CountOfTiles34(view.Hand34); n%3 != 2 || n > 14 {
		return nil, fmt.Errorf("非切牌手牌张数: %d", n)
	}

	if view.Precomputed != nil && view.Precomputed.PlayerInfo != nil {
		pc := view.Precomputed
		return extractDiscardFeaturesCore(view, pc.PlayerInfo, pc.Shanten, pc.Results14, pc.IncResults14)
	}

	pi := buildGreedyPlayerInfo(view)
	shanten, results14, incResults14 := util.CalculateShantenWithImproves14(pi)
	return extractDiscardFeaturesCore(view, pi, shanten, results14, incResults14)
}

// ExtractDiscardFeaturesWithResults 复用调用方已算好的向听/进张分析结果，避免重复调用 CalculateShantenWithImproves14。
func ExtractDiscardFeaturesWithResults(view *GameView, pi *model.PlayerInfo, shanten int, results14, incResults14 util.Hand14AnalysisResultList) (out []LearnerCandFeatures, err error) {
	if view == nil {
		return nil, fmt.Errorf("nil view")
	}
	defer func() {
		if rec := recover(); rec != nil {
			out = nil
			err = fmt.Errorf("特征抽取 panic: %v", rec)
		}
	}()
	if pi == nil {
		pi = buildGreedyPlayerInfo(view)
	}
	return extractDiscardFeaturesCore(view, pi, shanten, results14, incResults14)
}

func extractDiscardFeaturesCore(view *GameView, pi *model.PlayerInfo, shanten int, results14, incResults14 util.Hand14AnalysisResultList) ([]LearnerCandFeatures, error) {
	if shanten < 0 {
		return nil, fmt.Errorf("手牌已和 (shanten=%d)", shanten)
	}

	riskTable, hasThreat := computeLearnerThreatRisk(view, pi)

	type rawCand struct {
		r          *util.Hand14AnalysisResult
		tile       int
		opIndex    int
		mixed      float64
		speed      float64
		impr       float64
		agari      float64
		furiten    float64
		risk       float64
		doraLoss   bool
		doraNear   bool
		noYaku     bool
		backwards  bool
		bailout    bool
	}

	allOpenNoYaku := shanten == 0 && len(results14) > 0
	for _, r := range results14 {
		if r == nil || r.Result13 == nil || !r.Result13.IsNaki || (len(r.Result13.YakuTypes) > 0 && r.Result13.AvgAgariRate > 0) {
			allOpenNoYaku = false
			break
		}
	}

	type mergeItem struct {
		r         *util.Hand14AnalysisResult
		backwards bool
		bailout   bool
	}
	merged := make([]mergeItem, 0, len(results14)+4)
	for _, r := range results14 {
		merged = append(merged, mergeItem{r: r})
	}
	if shanten == 1 && view.Junme < 9 && len(view.Melds) == 0 && len(incResults14) > 0 {
		if len(results14) == 0 || (results14[0].Result13 != nil && results14[0].Result13.Waits.AllCount() < 9 && incResults14[0].Result13 != nil && incResults14[0].Result13.MixedWaitsScore > results14[0].Result13.MixedWaitsScore) {
			for i := 0; i < len(incResults14) && i < 2; i++ {
				merged = append(merged, mergeItem{r: incResults14[i], backwards: true})
			}
		}
	} else if allOpenNoYaku && pi.LeftDrawTilesCount >= 12 && len(incResults14) > 0 {
		added := 0
		for _, r := range incResults14 {
			if r == nil || r.Result13 == nil || len(r.Result13.YakuTypes) == 0 {
				continue
			}
			merged = append(merged, mergeItem{r: r, backwards: true})
			added++
			if added >= 3 {
				break
			}
		}
	}

	seen := map[int]bool{}
	raws := make([]rawCand, 0, len(merged)+2)
	addCand := func(r *util.Hand14AnalysisResult, backwards, bailout bool) {
		if r == nil || r.Result13 == nil || seen[r.DiscardTile] {
			return
		}
		if r.DiscardTile < 0 || r.DiscardTile >= 34 || view.Hand34[r.DiscardTile] <= 0 {
			return
		}
		seen[r.DiscardTile] = true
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
		doraLoss := r.IsDiscardDoraTile
		if !doraLoss && r.DiscardTile < 27 && r.DiscardTile%9 == 4 && len(view.HandRedFives) == 3 {
			suit := r.DiscardTile / 9
			if view.HandRedFives[suit] > 0 && view.Hand34[r.DiscardTile] <= view.HandRedFives[suit] {
				doraLoss = true
			}
		}
		rk := 0.0
		if hasThreat {
			rk = riskTable[r.DiscardTile]
		}
		raws = append(raws, rawCand{
			r:         r,
			tile:      r.DiscardTile,
			opIndex:   greedyOpIndex(view, r.DiscardTile),
			mixed:     mixedVal,
			speed:     speedVal,
			impr:      r13.AvgImproveWaitsCount,
			agari:     r13.AvgAgariRate,
			furiten:   r13.FuritenRate,
			risk:      rk,
			doraLoss:  doraLoss,
			doraNear:  !doraLoss && isLearnerDoraNeighbour(view, r.DiscardTile),
			noYaku:    r13.IsNaki && (len(r13.YakuTypes) == 0 || (r13.Shanten == 0 && r13.AvgAgariRate <= 0)),
			backwards: backwards,
			bailout:   bailout,
		})
	}

	for _, item := range merged {
		addCand(item.r, item.backwards, item.bailout)
	}

	// 若场上有明确危险威胁且向听>=1，额外纳入最安全的 2 张拆塔兜牌候选，使模型有机会在险恶局势下切安牌弃和
	if hasThreat && shanten >= 1 && len(incResults14) > 0 {
		type safePick struct {
			r    *util.Hand14AnalysisResult
			risk float64
		}
		var safePicks []safePick
		for _, r := range incResults14 {
			if r == nil || r.Result13 == nil || seen[r.DiscardTile] || r.DiscardTile < 0 || r.DiscardTile >= 34 {
				continue
			}
			if riskTable[r.DiscardTile] <= 4.0 {
				safePicks = append(safePicks, safePick{r: r, risk: riskTable[r.DiscardTile]})
			}
		}
		sort.SliceStable(safePicks, func(i, j int) bool {
			if safePicks[i].risk != safePicks[j].risk {
				return safePicks[i].risk < safePicks[j].risk
			}
			return safePicks[i].r.DiscardTile > safePicks[j].r.DiscardTile
		})
		for i := 0; i < len(safePicks) && i < 2; i++ {
			addCand(safePicks[i].r, true, true)
		}
	}

	if len(raws) == 0 {
		return nil, fmt.Errorf("无可用候选")
	}

	// 仅在非退向兜底的正常候选中计算 [0,1] 极差归一化基准，防止拆塔后的宽进张扭曲正常比较
	normOverMain := func(get func(rawCand) float64) []float64 {
		res := make([]float64, len(raws))
		mn, mx := math.Inf(1), math.Inf(-1)
		anyMain := false
		for _, rc := range raws {
			if rc.bailout {
				continue
			}
			v := get(rc)
			anyMain = true
			if v < mn {
				mn = v
			}
			if v > mx {
				mx = v
			}
		}
		if !anyMain {
			return res
		}
		if mx-mn < 1e-9 {
			for i, rc := range raws {
				if rc.bailout {
					res[i] = 0.05
				} else if rc.backwards {
					res[i] = 0.85
				} else {
					res[i] = 1.0
				}
			}
			return res
		}
		for i, rc := range raws {
			if rc.bailout {
				res[i] = 0.05
				continue
			}
			v := (get(rc) - mn) / (mx - mn)
			if rc.backwards {
				v *= 0.85
			}
			res[i] = v
		}
		return res
	}

	nMixed := normOverMain(func(c rawCand) float64 { return c.mixed })
	nSpeed := normOverMain(func(c rawCand) float64 { return c.speed })
	nImpr := normOverMain(func(c rawCand) float64 { return c.impr })
	nAgari := normOverMain(func(c rawCand) float64 { return c.agari })

	placeMode := calcLearnerPlacementMode(view)
	out := make([]LearnerCandFeatures, 0, len(raws))
	for i, rc := range raws {
		var f [NumLearnerFeatures]float64
		f[0] = nMixed[i]
		f[1] = nSpeed[i]
		f[2] = nImpr[i]
		f[3] = nAgari[i]
		if rc.furiten > 0 && shanten <= 1 {
			fr := rc.furiten
			if fr > 1.0 {
				fr = 1.0
			}
			f[4] = -fr
		}
		if shanten >= 1 {
			if rc.doraLoss {
				f[5] = -1.0
			} else if rc.doraNear {
				f[5] = -0.45
			}
		}
		if rc.noYaku {
			f[6] = -1.0
		}

		tile := rc.tile
		if tile >= 27 && tile < 34 && view.Hand34[tile] == 1 {
			isYakuHonor := tile >= 31 || tile == view.RoundWind || tile == view.SelfWind
			if !hasThreat && view.Junme <= 6 && !isYakuHonor && shanten >= 1 {
				f[7] = 1.0
			} else if view.Junme >= 8 && shanten >= 2 && len(pi.LeftTiles34) == 34 && pi.LeftTiles34[tile] == 0 {
				f[8] = -1.0
			}
		}

		if hasThreat {
			rkScaled := -math.Min(rc.risk/12.0, 2.5)
			switch {
			case shanten >= 2:
				f[9] = rkScaled
			case shanten == 1:
				f[10] = rkScaled
			default:
				f[11] = rkScaled
			}
		}

		if placeMode == "lead" && shanten >= 1 && !rc.backwards {
			f[12] = nSpeed[i]
		} else if placeMode == "chase" && shanten >= 1 && !rc.backwards {
			f[13] = nMixed[i]
		}

		if len(view.Melds) == 0 && !rc.backwards && rc.r.Result13.RiichiPoint > rc.r.Result13.DamaPoint {
			diff := (rc.r.Result13.RiichiPoint - rc.r.Result13.DamaPoint) / 8000.0
			if diff > 1.0 {
				diff = 1.0
			}
			f[14] = diff
		}
		if !rc.backwards && (tile >= 27 || tile%9 == 0 || tile%9 == 8) && shanten >= 1 {
			f[15] = 0.5 * nSpeed[i]
		} else if !rc.backwards && rc.r.Result13.MixedWaitsScore > float64(rc.r.Result13.Waits.AllCount()) {
			f[15] = 0.5 * nSpeed[i]
		}

		out = append(out, LearnerCandFeatures{
			Tile:    tile,
			OpIndex: rc.opIndex,
			Risk:    rc.risk,
			Feats:   f,
		})
	}
	return out, nil
}

func stableSoftplus(x float64) float64 {
	if x > 20 {
		return x
	}
	if x < -20 {
		return math.Exp(x)
	}
	return math.Log1p(math.Exp(x))
}

func computeLearnerThreatRisk(v *GameView, pi *model.PlayerInfo) ([]float64, bool) {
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

func isLearnerDoraNeighbour(v *GameView, tile int) bool {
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

func calcLearnerPlacementMode(v *GameView) string {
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
	sort.Ints(otherScores)
	if rank == 1 && (v.IsAllLast || selfSc >= 32000) {
		return "lead"
	}
	if rank == pNum && selfSc < 18000 {
		return "chase"
	}
	if v.IsAllLast && rank >= 3 {
		idx := len(otherScores) - (rank - 1)
		if idx >= 0 && idx < len(otherScores) && otherScores[idx]-selfSc >= 4000 {
			return "chase"
		}
	}
	return "normal"
}
