package engine

// engine/fusion.go —— 多引擎候选加权融合
//
// 融合数学（精确规格）：
//   ① 每引擎候选集内归一化：maxScore := 该引擎候选最大分；
//      若 maxScore<=0 或非有限，则该引擎每候选归一化分 = 1（均匀）；
//      否则 s' = s / maxScore。
//   ② 对每个 (op_type, tile)：fused = Σ 引擎 weight × s'，
//      同一引擎对同一 (op_type,tile) 提出多个候选时取其中最大的 s'。
//   ③ OpIndex：取"权重最高"的提出该 (op_type,tile) 的引擎的 OpIndex（并列取先到者）。
//   ④ 各 op_type 内按 fused 分排序（排序动作在 fusedToCands 中执行）。
//
// 归一化的动机：各引擎分数体系不同（期望分 / 进张数 / 胜率），直接加权没有意义；
// 引擎内归一化后，weight 即"该引擎意见的相对话语权"。

import (
	"math"
	"math/rand"
	"sort"
)

// engineContrib 一个引擎本次决策贡献的候选集
type engineContrib struct {
	Name  string
	Cands []Candidate
}

// fusedTile 融合后的单张候选牌
type fusedTile struct {
	Score   float64 // 加权融合分（各引擎归一化分的加权和）
	OpIndex int     // 消歧下标（取权重最高提案引擎的 OpIndex）
}

// opTileKey (op_type, tile) 组合键（tile 可为 -1，不能用拼接整数当键）
type opTileKey struct {
	OpType int
	Tile   int
}

// fusedResult 融合结果
type fusedResult struct {
	// ByOpType[op_type][tile] = 融合分与 OpIndex
	ByOpType map[int]map[int]fusedTile
	// TileIndex[(op_type,tile)] = 该键在融合过程中首次出现的全局序号，
	// 用于同分时的稳定排序（保证 seeded rand 下结果确定）。
	TileIndex map[opTileKey]int
}

// fuseCandidates 加权融合各引擎候选（见文件头注释的数学规格）。
// weights: 引擎名 → 权重；缺省按 0 处理，权重 <0 或 NaN 也按 0 处理。
func fuseCandidates(contribs []engineContrib, weights map[string]float64) fusedResult {
	out := fusedResult{
		ByOpType:  map[int]map[int]fusedTile{},
		TileIndex: map[opTileKey]int{},
	}
	// prop: (op_type,tile) → 当前记录的 OpIndex 及其提案引擎权重（规格③）
	type proposer struct {
		weight  float64
		opIndex int
	}
	prop := map[opTileKey]proposer{}
	seq := 0

	for _, c := range contribs {
		w := weights[c.Name]
		if w <= 0 || math.IsNaN(w) || math.IsInf(w, 0) {
			continue
		}
		// ① 引擎内归一化：先求该引擎候选最大分
		maxScore := math.Inf(-1)
		any := false
		for _, cand := range c.Cands {
			if math.IsNaN(cand.Score) {
				continue // NaN 候选不参与比较，也不进入融合
			}
			any = true
			if cand.Score > maxScore {
				maxScore = cand.Score
			}
		}
		useUniform := !any || maxScore <= 0 || math.IsInf(maxScore, 0)

		// norm: (op_type,tile) → 归一化分；同引擎同键多候选取 max s'；
		// NaN 候选无条件跳过（不参与比较，也不进入融合）。
		// v3.20 L1：非均匀模式下 Inf 分数与 NaN 同等对待，不进入融合 ——
		// 有限正 max 下 -Inf 候选会归一化成 -Inf，毒害融合排序；
		// 均匀模式（含 +Inf 最大分）保持旧行为：全体 s'=1（见 fusion_test 的
		// TestFuseCandidatesNonFinite 规格）
		norm := map[opTileKey]float64{}
		opIndexByKey := map[opTileKey]int{}
		for _, cand := range c.Cands {
			if math.IsNaN(cand.Score) {
				continue
			}
			if !useUniform && math.IsInf(cand.Score, 0) {
				continue
			}
			key := opTileKey{OpType: cand.OpType, Tile: cand.Tile}
			s := 1.0
			if !useUniform {
				s = cand.Score / maxScore
				if s < 0 {
					s = 0
				}
			}
			if prev, ok := norm[key]; !ok || s > prev {
				norm[key] = s
				opIndexByKey[key] = cand.OpIndex
			}
		}

		// ② 加权累加 + ③ OpIndex 裁决（先按 (OpType, Tile) 确定性排序，避免 map 遍历随机性影响 TileIndex）
		sortedKeys := make([]opTileKey, 0, len(norm))
		for key := range norm {
			sortedKeys = append(sortedKeys, key)
		}
		sort.Slice(sortedKeys, func(i, j int) bool {
			if sortedKeys[i].OpType != sortedKeys[j].OpType {
				return sortedKeys[i].OpType < sortedKeys[j].OpType
			}
			return sortedKeys[i].Tile < sortedKeys[j].Tile
		})
		for _, key := range sortedKeys {
			s := norm[key]
			tiles := out.ByOpType[key.OpType]
			if tiles == nil {
				tiles = map[int]fusedTile{}
				out.ByOpType[key.OpType] = tiles
			}
			if _, seen := out.TileIndex[key]; !seen {
				out.TileIndex[key] = seq
				seq++
			}
			ft := tiles[key.Tile]
			ft.Score += w * s
			if p, ok := prop[key]; !ok || w > p.weight {
				prop[key] = proposer{weight: w, opIndex: opIndexByKey[key]}
				ft.OpIndex = opIndexByKey[key]
			}
			tiles[key.Tile] = ft
		}
	}
	return out
}

// fusedToCands 把融合结果展平成 []candScore。
// 排序规则（保证 seeded rand 下确定性）：先按 op_type 升序，op_type 内按融合分降序，
// 同分按 TileIndex（首次提出顺序）升序。
func fusedToCands(f fusedResult) []candScore {
	var cands []candScore
	for opType, tiles := range f.ByOpType {
		for tile, ft := range tiles {
			cands = append(cands, candScore{OpType: opType, Tile: tile, OpIndex: ft.OpIndex, Score: ft.Score})
		}
	}
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].OpType != cands[j].OpType {
			return cands[i].OpType < cands[j].OpType
		}
		if cands[i].Score != cands[j].Score {
			return cands[i].Score > cands[j].Score
		}
		ki := opTileKey{OpType: cands[i].OpType, Tile: cands[i].Tile}
		kj := opTileKey{OpType: cands[j].OpType, Tile: cands[j].Tile}
		if f.TileIndex[ki] != f.TileIndex[kj] {
			return f.TileIndex[ki] < f.TileIndex[kj]
		}
		return cands[i].Tile < cands[j].Tile
	})
	return cands
}

// sampleFused 把融合结果转成 []candScore 后走通用近优采样（engine/sample.go），
// 返回最终选择的 (op_type, tile, op_index)。
//
// 关于 op_type 的选择（规格取舍说明）：
// 规格提到"先取融合分最高的 op_type；若与各引擎 Decided 众数冲突且分差 <ε 取众数"。
// 本实现取简单版：全部候选（含所有 op_type）直接进近优采样，融合分最高的 op_type
// 自然拥有最大的采样权重。不做众数纠偏的原因：
//  1. 跨 op_type 分数不可比（切牌分来自进张/期望，鸣牌分来自向听收益），
//     epsilon 是"同量纲近似"阈值，跨类型套用没有意义；
//  2. 上层 calcAutoAction 有严格的动作守卫（荣和优先/立直 moqie/无役守卫），
//     委员会实际只参与"切哪张"的决策，其他 op_type 候选只是参考信息；
//  3. 众数纠偏需耦合"引擎 Decided 意见"与"候选融合"两条路径，复杂度高而收益低。
func sampleFused(f fusedResult, r *rand.Rand, epsilon, tau, bestLock float64) (opType, tile, opIndex int) {
	cands := fusedToCands(f)
	dec := sampleNearOptimal(cands, r, epsilon, tau, bestLock)
	return dec.OpType, dec.Tile, dec.OpIndex
}
