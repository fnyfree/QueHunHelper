package engine

// engine/sample.go —— 通用近优随机采样（拟人化随机性的核心）
//
// 从 engine/akochan.go 抽取而来，供 akochan 单引擎与多引擎委员会（pool.go）复用。
// 数学：
//   1. 候选集中取最高分 maxScore；
//   2. 与 maxScore 分差 ≤ epsilon 的候选构成"近优等价类"池；
//   3. 以 bestLock 概率直接取池内最高分（保底强度），
//      否则按 softmax((score-maxPool)/tau) 在池内随机采样。
// 采样目的：分数只差 0.3% 的切牌对胜率影响可忽略，但"永远打同一张"会暴露机器人身份，
// 在等价类内随机可以保留拟人化随机性。

import (
	"math"
	"math/rand"
)

// sampleNearOptimal 近优随机采样（通用实现）。
// cands 建议先按 score 降序传入：池扫描时 pool[0] 即全局最优，保证确定性。
func sampleNearOptimal(cands []candScore, r *rand.Rand, epsilon, tau, bestLock float64) Decision {
	if len(cands) == 0 {
		return Decision{OpType: -1, Tile: -1}
	}
	maxScore := math.Inf(-1)
	for _, c := range cands {
		if c.Score > maxScore {
			maxScore = c.Score
		}
	}
	var pool []candScore
	for _, c := range cands {
		if maxScore-c.Score <= epsilon {
			pool = append(pool, c)
		}
	}
	if len(pool) == 0 {
		pool = []candScore{cands[0]}
	}
	if len(pool) == 1 || r.Float64() < bestLock || tau <= 0 {
		best := pool[0]
		for _, c := range pool {
			if c.Score > best.Score {
				best = c
			}
		}
		return candToDecision(best)
	}
	// v3.15 数值稳健性：先做 max 归一化再 softmax。
	// 分数跨度大时直接 exp 会溢出（全 +Inf 恒选 pool[0]）或下溢（sum=0 恒选
	// pool[0]），随机性完全失效。
	maxPool := math.Inf(-1)
	for _, c := range pool {
		if c.Score > maxPool {
			maxPool = c.Score
		}
	}
	var weights []float64
	sum := 0.0
	for _, c := range pool {
		w := math.Exp((c.Score - maxPool) / tau)
		weights = append(weights, w)
		sum += w
	}
	if sum == 0 || math.IsInf(sum, 0) || math.IsNaN(sum) {
		// 归一化后仍异常（不应发生）：均匀随机保底，随机性不失效
		return candToDecision(pool[r.Intn(len(pool))])
	}
	pick := r.Float64() * sum
	acc := 0.0
	for i, w := range weights {
		acc += w
		if pick <= acc {
			return candToDecision(pool[i])
		}
	}
	return candToDecision(pool[len(pool)-1]) // 浮点边界兜底
}

// candToDecision candScore → Decision
func candToDecision(c candScore) Decision {
	return Decision{OpType: c.OpType, Tile: c.Tile, OpIndex: c.OpIndex, Score: c.Score}
}
