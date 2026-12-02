package engine

import (
	"math"
	"math/rand"
	"testing"
)

func TestLearnerPriorSensibleDiscard(t *testing.T) {
	eng := NewLearnerEngine()

	// 1. 早期孤张客风：234567m 456p 456s 1z + 摸 1z? 不，给 234567m 45656p 456s 1z（东场南家，1z 为唯一孤张字牌）
	h1 := make([]int, 34)
	for _, tile := range []int{1, 2, 3, 4, 5, 6, 12, 13, 14, 13, 14, 21, 22, 23} {
		h1[tile]++
	}
	// 手牌调整为：234567m(6) + 456p(3) + 56p(2) + 45s(2) + 1z(1) = 14 张
	h1 = make([]int, 34)
	for _, tile := range []int{1, 2, 3, 4, 5, 6, 12, 13, 14, 13, 14, 21, 22, 27} {
		h1[tile]++
	}
	view1 := &GameView{
		Hand34:       h1,
		RoundWind:    27,
		SelfWind:     28, // 自风南，1z(27)为场风但仍是唯一孤张字牌；换成 29(西) 保证严格客风
		Junme:        2,
		Scores:       [4]int{25000, 25000, 25000, 25000},
		PlayerNumber: 4,
		Operations:   []Operation{{Type: 1, Index: 0}},
		DrawnTile:    22,
	}
	h1[27] = 0
	h1[29] = 1
	dec1, cands1, err := eng.DecideCandidates(view1)
	if err != nil {
		t.Fatalf("DecideCandidates failed: %v", err)
	}
	if len(cands1) == 0 || dec1.Tile != 29 {
		t.Fatalf("期望优先切出孤张客风 3z(29)，实际 got tile=%d cands=%+v", dec1.Tile, cands1)
	}

	// 2. 副露有役 vs 无役守卫：副露吃 234p 后手牌 345m 56s 77p + 9m（切 9m 维持断幺，切 4m 等非断幺则无役）
	h2 := make([]int, 34)
	for _, tile := range []int{2, 3, 4, 22, 23, 15, 15, 11, 12, 13, 8} {
		h2[tile]++
	}
	view2 := &GameView{
		Hand34:       h2,
		Melds:        []Meld{{Kind: 1, Tiles: []int{10, 11, 12}, From: 3}},
		RoundWind:    27,
		SelfWind:     28,
		Junme:        8,
		Scores:       [4]int{25000, 25000, 25000, 25000},
		PlayerNumber: 4,
		Operations:   []Operation{{Type: 1, Index: 0}},
		DrawnTile:    8,
	}
	dec2, _, err := eng.DecideCandidates(view2)
	if err != nil {
		t.Fatalf("DecideCandidates(open) failed: %v", err)
	}
	if dec2.Tile != 8 {
		t.Fatalf("期望切 9m(8) 保持断幺有役听牌，实际切 tile=%d", dec2.Tile)
	}
}

func TestLearnerDealInShiftsDefensiveWeights(t *testing.T) {
	eng := NewLearnerEngine()

	// 两向听高危手牌面对立直：1m4m7m 2p5p8p 3s6s9s 5p6p 1z2z 7p（多个切牌中含现物也有高危无筋牌）
	h := make([]int, 34)
	for _, tile := range []int{0, 3, 6, 10, 13, 16, 20, 23, 26, 13, 14, 27, 28, 15} {
		h[tile]++
	}
	view := &GameView{
		Hand34:       h,
		RoundWind:    27,
		SelfWind:     28,
		Junme:        10,
		LeftDrawCount: 28,
		HasLeftDraw:   true,
		Scores:       [4]int{25000, 25000, 25000, 25000},
		PlayerNumber: 4,
		Operations:   []Operation{{Type: 1, Index: 0}},
		DrawnTile:    15,
		Opponents: [3]OpponentView{
			{
				River:    []int{27, 28, 0, 26}, // 1z 2z 1m 9s 是绝对现物
				IsRiichi: true,
				Discards: 8,
				SelfWind: 29,
			},
		},
	}

	featCands, err := ExtractDiscardFeatures(view)
	if err != nil || len(featCands) < 2 {
		t.Fatalf("ExtractDiscardFeatures 异常: err=%v len=%d", err, len(featCands))
	}

	// 找到最危险的非现物候选作为“模拟放铳牌”
	riskiest := featCands[0]
	safest := featCands[0]
	for _, fc := range featCands {
		if fc.Risk > riskiest.Risk {
			riskiest = fc
		}
		if fc.Risk < safest.Risk {
			safest = fc
		}
	}
	if riskiest.Risk <= safest.Risk+2.0 {
		t.Fatalf("测试盘面缺少明确风险梯度: riskiest=%.2f safest=%.2f", riskiest.Risk, safest.Risk)
	}

	baseW := eng.EffectiveWeights()
	for ep := 0; ep < 8; ep++ {
		steps := []LearnerStep{{ChosenTile: riskiest.Tile, Cands: featCands}}
		if ok := eng.UpdateEpisode(steps, -0.95, true, 0.08); !ok {
			t.Fatalf("ep %d UpdateEpisode 返回 false", ep)
		}
	}

	afterDelta, _, _, episodes := eng.GetState()
	afterW := eng.EffectiveWeights()
	if episodes != 8 {
		t.Fatalf("episodes 应为 8，实际 %d", episodes)
	}
	// 放铳后两向听以上防铳权重(idx=9)必须显著上升，增强避险倾向
	if afterW[9] <= baseW[9]+0.03 {
		t.Fatalf("多次高危放铳后 risk_shanten2 权重应上升: before=%.4f after=%.4f (delta=%.4f)",
			baseW[9], afterW[9], afterDelta[9])
	}
	// 边界守卫：所有偏移必须落在安全区间 [MinDelta, MaxDelta]，且 open_noyaku_pen 绝不负向减弱
	for i, spec := range LearnerFeatureSpecs {
		if afterDelta[i] < spec.MinDelta-1e-9 || afterDelta[i] > spec.MaxDelta+1e-9 {
			t.Fatalf("特征 %s 偏移越界: %.4f not in [%.2f, %.2f]", spec.Key, afterDelta[i], spec.MinDelta, spec.MaxDelta)
		}
	}
	if afterDelta[6] < 0 {
		t.Fatalf("open_noyaku_pen 不允许减弱: %.4f", afterDelta[6])
	}

	// Reset 恢复先验
	eng.Reset()
	resetDelta, _, _, resetEp := eng.GetState()
	if resetEp != 0 || resetDelta[9] != 0 {
		t.Fatalf("Reset 未清零: ep=%d delta9=%.4f", resetEp, resetDelta[9])
	}
}

func TestLearnerPoolSetWeightsAndContribs(t *testing.T) {
	a := newFakeEngine("alpha", []Candidate{{OpType: 1, Tile: 5, OpIndex: 0, Score: 1.0}})
	b := newFakeEngine("beta", []Candidate{{OpType: 1, Tile: 12, OpIndex: 0, Score: 1.0}})
	pool := NewEnginePool(PoolConfig{Enabled: true, BestLock: 1.0, Epsilon: 0.001, Tau: 0.1},
		PoolMember{Engine: a, Weight: 2.0},
		PoolMember{Engine: b, Weight: 1.0},
	)
	pool.SetRand(rand.New(rand.NewSource(42)))

	dec1, _, err := pool.DecideDetailed(discardView())
	if err != nil || dec1.Tile != 5 {
		t.Fatalf("期望 alpha 胜出(tile=5)，实际 %+v err=%v", dec1, err)
	}
	contribs := pool.LastEngineContribs()
	if len(contribs["alpha"]) != 1 || contribs["beta"][0].Tile != 12 {
		t.Fatalf("LastEngineContribs 记录异常: %+v", contribs)
	}

	pool.SetWeights(map[string]float64{
		"alpha": 0.4,
		"beta":  2.8,
	})
	for _, st := range pool.Status() {
		if st.Name == "beta" && math.Abs(st.Weight-2.8) > 1e-9 {
			t.Fatalf("SetWeights 未生效: %+v", st)
		}
	}
	dec2, _, err := pool.DecideDetailed(discardView())
	if err != nil || dec2.Tile != 12 {
		t.Fatalf("调权后期望 beta 胜出(tile=12)，实际 %+v err=%v", dec2, err)
	}
}

func TestLearnerSafeFoldDoesNotErodeRiskWeight(t *testing.T) {
	eng := NewLearnerEngine()

	h := make([]int, 34)
	for _, tile := range []int{0, 3, 6, 10, 13, 16, 20, 23, 26, 13, 14, 27, 28, 15} {
		h[tile]++
	}
	view := &GameView{
		Hand34:        h,
		RoundWind:     27,
		SelfWind:      28,
		Junme:         10,
		LeftDrawCount: 28,
		HasLeftDraw:   true,
		Scores:        [4]int{25000, 25000, 25000, 25000},
		PlayerNumber:  4,
		Operations:    []Operation{{Type: 1, Index: 0}},
		DrawnTile:     15,
		Opponents: [3]OpponentView{
			{
				River:    []int{27, 28, 0, 26},
				IsRiichi: true,
				Discards: 8,
				SelfWind: 29,
			},
		},
	}

	featCands, err := ExtractDiscardFeatures(view)
	if err != nil || len(featCands) < 2 {
		t.Fatalf("ExtractDiscardFeatures 异常: err=%v len=%d", err, len(featCands))
	}
	safest := featCands[0]
	for _, fc := range featCands {
		if fc.Risk < safest.Risk {
			safest = fc
		}
	}

	// 连续经历 12 局"兜牌未放铳但因他家自摸/流局小负(-0.25)"的生存局
	for ep := 0; ep < 12; ep++ {
		steps := []LearnerStep{{ChosenTile: safest.Tile, Cands: featCands}}
		if ok := eng.UpdateEpisode(steps, -0.25, false, 0.08); !ok {
			t.Fatalf("ep %d UpdateEpisode 返回 false", ep)
		}
	}

	delta, _, _, _ := eng.GetState()
	if delta[9] < -1e-9 || delta[10] < -1e-9 {
		t.Fatalf("安全兜牌生存局不应反向拉低防铳权重: delta[9]=%.4f delta[10]=%.4f", delta[9], delta[10])
	}
}
