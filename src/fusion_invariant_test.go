package main

// fusion_invariant_test.go —— 委员会融合数学的实战接线不变量验证（v3.21）
// 用真实接线（heuristicDecideFn + GreedyEngine，权重 1.0/0.5）跑 EnginePool，
// 断言融合分严格等于规格：fused(t) = w_h*[t==heuristic最优] + w_g*greedyNorm(t)。
// 附带结论：w_h=1.0 的单一候选引擎在数学上恒压 w_g=0.5（1.0 > 0.5），
// 即 akochan 缺席时委员会实际追随 heuristic 的切牌——这是权重设计的必然结果，
// 不是融合实现的 bug（日志中 score 恒 1.50 = 双引擎同意见时的正确融合分）。

import (
	"math"
	"testing"

	"github.com/fnyfree/QueHunHelper/engine"
	"github.com/fnyfree/QueHunHelper/util"
)

// runRealPool 用与 initEnginePool 相同的引擎接线跑一次委员会（BestLock=1 强制取最优，消除随机）
func runRealPool(t *testing.T, d *majsoulRoundData) (engine.Decision, map[int]float64, int) {
	t.Helper()
	view := buildGameView(d)
	if len(view.Hand34) != 34 || util.CountOfTiles34(view.Hand34) != 14 {
		t.Fatalf("视图手牌应为 14 张: %v", view.Hand34)
	}
	he := engine.NewHeuristicEngine()
	he.DecideFn = heuristicDecideFn
	pool := engine.NewEnginePool(engine.PoolConfig{
		Enabled: true, BestLock: 1.0, Epsilon: 0.001, Tau: 0.15,
		GlobalTimeout: 2 * 1e9, PerEngineTimeout: 1500 * 1e6,
	},
		engine.PoolMember{Engine: he, Weight: 1.0},
		engine.PoolMember{Engine: engine.NewGreedyEngine(), Weight: 0.5},
	)
	dec, _, err := pool.DecideDetailed(view)
	if err != nil {
		t.Fatalf("委员会决策失败: %v", err)
	}
	// 独立计算期望融合分
	expected := map[int]float64{}
	hTop := simpleBestDiscardTile(gameViewToPlayerInfo(view))
	if hTop < 0 {
		t.Fatal("heuristic 无最优切牌")
	}
	expected[hTop] += 1.0 // heuristic：唯一候选 score=1，归一化 1.0，权重 1.0
	_, gcands, err := engine.NewGreedyEngine().DecideCandidates(view)
	if err == nil && len(gcands) > 0 {
		gmax := gcands[0].Score // 已按分降序
		for _, c := range gcands {
			expected[c.Tile] += 0.5 * c.Score / gmax
		}
	}
	return dec, expected, hTop
}

// TestFusionInvariantRealWiring 多手牌下融合分与胜者均符合规格
func TestFusionInvariantRealWiring(t *testing.T) {
	cases := []struct {
		name string
		hand []int // 14 张（34 索引）
	}{{
		name: "东一实例-双对子散牌",
		hand: []int{1, 2, 23, 24, 25, 25, 26, 9, 11, 12, 14, 32, 32, 24},
	}, {
		name: "标准一向听",
		hand: []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 24},
	}, {
		name: "字牌孤张开局",
		hand: []int{0, 4, 9, 13, 18, 22, 27, 28, 29, 30, 31, 32, 33, 8},
	}}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := newTestMajsoulData()
			for _, tile := range c.hand {
				d.counts[tile]++
			}
			seat := 0
			d.msg.Seat = &seat
			d.msg.Tile = util.Tile34ToStr(c.hand[len(c.hand)-1])
			d.msg.Operation = &majsoulOperation{OperationList: []majsoulOperationItem{{Type: 1}}}
			dec, expected, hTop := runRealPool(t, d)
			// 期望胜者 = argmax(expected)
			bestTile, bestScore := -1, math.Inf(-1)
			for tile, s := range expected {
				if s > bestScore {
					bestTile, bestScore = tile, s
				}
			}
			if dec.Tile != bestTile {
				t.Fatalf("融合胜者 %d != 期望 %d（fused=%v）", dec.Tile, bestTile, expected)
			}
			if math.Abs(dec.Score-bestScore) > 1e-9 {
				t.Fatalf("融合分 %.4f != 期望 %.4f", dec.Score, bestScore)
			}
			t.Logf("切 %s 融合分 %.2f（heuristic 最优 %s，全部=%v）",
				util.Tile34ToStr(dec.Tile), dec.Score, util.Tile34ToStr(hTop), expected)
		})
	}
}
