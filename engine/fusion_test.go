package engine

// engine/fusion_test.go —— 融合数学与采样测试

import (
	"math"
	"math/rand"
	"testing"
)

// TestFuseCandidatesMath 加权融合与规格手算一致
func TestFuseCandidatesMath(t *testing.T) {
	contribs := []engineContrib{
		{Name: "a", Cands: []Candidate{
			{OpType: 1, Tile: 13, OpIndex: 7, Score: 0.9},
			{OpType: 1, Tile: 14, OpIndex: 8, Score: 0.5},
		}},
		{Name: "b", Cands: []Candidate{
			{OpType: 1, Tile: 13, OpIndex: 1, Score: 0.8},
			{OpType: 1, Tile: 14, OpIndex: 2, Score: 0.7},
		}},
		{Name: "c", Cands: []Candidate{
			{OpType: 1, Tile: 15, OpIndex: 3, Score: 1.0},
		}},
	}
	weights := map[string]float64{"a": 2.0, "b": 1.0, "c": 0.5}
	f := fuseCandidates(contribs, weights)

	// 手算：
	//   a: max=0.9 → tile13:1.0, tile14:0.5/0.9
	//   b: max=0.8 → tile13:1.0, tile14:0.875
	//   c: tile15:1.0
	//   fused: 13 = 2*1+1*1 = 3.0；14 = 2*0.5/0.9+1*0.875；15 = 0.5*1 = 0.5
	ft13 := f.ByOpType[1][13]
	if math.Abs(ft13.Score-3.0) > 1e-9 {
		t.Fatalf("tile13 融合分 = %v，预期 3.0", ft13.Score)
	}
	want14 := 2*0.5/0.9 + 0.875
	if ft14 := f.ByOpType[1][14]; math.Abs(ft14.Score-want14) > 1e-9 {
		t.Fatalf("tile14 融合分 = %v，预期 %v", ft14.Score, want14)
	}
	if ft15 := f.ByOpType[1][15]; math.Abs(ft15.Score-0.5) > 1e-9 {
		t.Fatalf("tile15 融合分 = %v，预期 0.5", ft15.Score)
	}

	// OpIndex：tile13 由权重最高的 a（OpIndex=7）提出
	if ft13.OpIndex != 7 {
		t.Fatalf("tile13 OpIndex = %d，预期 7（权重最高引擎 a）", ft13.OpIndex)
	}
	if ft15 := f.ByOpType[1][15]; ft15.OpIndex != 3 {
		t.Fatalf("tile15 OpIndex = %d，预期 3", ft15.OpIndex)
	}

	// ④ op_type 内按融合分排序：13 > 14 > 15
	cands := fusedToCands(f)
	if len(cands) != 3 {
		t.Fatalf("候选数 = %d，预期 3", len(cands))
	}
	if cands[0].Tile != 13 || cands[1].Tile != 14 || cands[2].Tile != 15 {
		t.Fatalf("融合排序 = %v，预期 [13 14 15]", cands)
	}
	if cands[0].OpIndex != 7 || cands[1].OpIndex != 8 {
		t.Fatalf("OpIndex 透传错误: %v", cands)
	}
}

// TestFuseCandidatesUniformNonPositive 引擎最大分 <=0 → 引擎内均匀归一化
func TestFuseCandidatesUniformNonPositive(t *testing.T) {
	contribs := []engineContrib{
		{Name: "a", Cands: []Candidate{
			{OpType: 1, Tile: 1, Score: 0},
			{OpType: 1, Tile: 2, Score: -5},
		}},
	}
	f := fuseCandidates(contribs, map[string]float64{"a": 2.0})
	// 均匀：两候选 s'=1 → fused = 2.0 各
	if ft := f.ByOpType[1][1]; math.Abs(ft.Score-2.0) > 1e-9 {
		t.Fatalf("tile1 融合分 = %v，预期 2.0", ft.Score)
	}
	if ft := f.ByOpType[1][2]; math.Abs(ft.Score-2.0) > 1e-9 {
		t.Fatalf("tile2 融合分 = %v，预期 2.0", ft.Score)
	}
}

// TestFuseCandidatesNonFinite +Inf 最大分 → 均匀归一化
func TestFuseCandidatesNonFinite(t *testing.T) {
	contribs := []engineContrib{
		{Name: "a", Cands: []Candidate{
			{OpType: 1, Tile: 1, Score: math.Inf(1)},
			{OpType: 1, Tile: 2, Score: 100},
		}},
	}
	f := fuseCandidates(contribs, map[string]float64{"a": 1.0})
	if ft := f.ByOpType[1][1]; math.Abs(ft.Score-1.0) > 1e-9 {
		t.Fatalf("tile1 融合分 = %v，预期 1.0（均匀）", ft.Score)
	}
	if ft := f.ByOpType[1][2]; math.Abs(ft.Score-1.0) > 1e-9 {
		t.Fatalf("tile2 融合分 = %v，预期 1.0（均匀）", ft.Score)
	}
}

// TestFuseCandidatesNegInfExcluded v3.20 L1：有限正最大分下，-Inf 候选
// （损坏的引擎分数）不进入融合 —— 旧实现归一化成 -Inf 会毒害融合排序
func TestFuseCandidatesNegInfExcluded(t *testing.T) {
	contribs := []engineContrib{
		{Name: "a", Cands: []Candidate{
			{OpType: 1, Tile: 1, Score: math.Inf(-1)},
			{OpType: 1, Tile: 2, Score: 100},
		}},
	}
	f := fuseCandidates(contribs, map[string]float64{"a": 2.0})
	// tile1（-Inf）不得进入融合（无条目或 0）；tile2 正常归一化 2.0
	if ft, ok := f.ByOpType[1][1]; ok && math.IsInf(ft.Score, 0) {
		t.Fatalf("tile1 融合分 = %v，-Inf 不得进入融合", ft.Score)
	}
	if ft := f.ByOpType[1][2]; math.Abs(ft.Score-2.0) > 1e-9 {
		t.Fatalf("tile2 融合分 = %v，预期 2.0", ft.Score)
	}
}

// TestFuseCandidatesSameEngineSameTile 同引擎同 (op_type,tile) 多候选取 max s'
func TestFuseCandidatesSameEngineSameTile(t *testing.T) {
	contribs := []engineContrib{
		{Name: "a", Cands: []Candidate{
			{OpType: 1, Tile: 13, OpIndex: 1, Score: 0.3},
			{OpType: 1, Tile: 13, OpIndex: 2, Score: 0.6}, // 同 tile 取 max s'=1.0，OpIndex=2
		}},
	}
	f := fuseCandidates(contribs, map[string]float64{"a": 3.0})
	ft := f.ByOpType[1][13]
	if math.Abs(ft.Score-3.0) > 1e-9 {
		t.Fatalf("tile13 融合分 = %v，预期 3.0（0.6/0.6*3）", ft.Score)
	}
	if ft.OpIndex != 2 {
		t.Fatalf("tile13 OpIndex = %d，预期 2（归一化分更高的候选）", ft.OpIndex)
	}
}

// TestFuseCandidatesNaN 无穷/NaN 候选不进入融合
func TestFuseCandidatesNaN(t *testing.T) {
	contribs := []engineContrib{
		{Name: "a", Cands: []Candidate{
			{OpType: 1, Tile: 1, Score: math.NaN()},
			{OpType: 1, Tile: 2, Score: 0.4},
		}},
	}
	f := fuseCandidates(contribs, map[string]float64{"a": 2.0})
	if tiles := f.ByOpType[1]; tiles != nil {
		if _, ok := tiles[1]; ok {
			t.Fatal("NaN 候选不应进入融合")
		}
	}
	if ft := f.ByOpType[1][2]; math.Abs(ft.Score-2.0) > 1e-9 {
		t.Fatalf("tile2 融合分 = %v，预期 2.0（0.4/0.4*2）", ft.Score)
	}
}

// TestSampleFusedBestLock bestLock=1.0 → 恒取最优
func TestSampleFusedBestLock(t *testing.T) {
	f := fusedResult{
		ByOpType: map[int]map[int]fusedTile{
			1: {
				13: {Score: 3.0, OpIndex: 0},
				14: {Score: 1.0, OpIndex: 0},
			},
		},
		TileIndex: map[opTileKey]int{{OpType: 1, Tile: 13}: 0, {OpType: 1, Tile: 14}: 1},
	}
	r := rand.New(rand.NewSource(42))
	for i := 0; i < 100; i++ {
		opType, tile, opIndex := sampleFused(f, r, 0.003, 0.15, 1.0)
		if opType != 1 || tile != 13 || opIndex != 0 {
			t.Fatalf("bestLock=1 应恒取最优，得到 (%d,%d,%d)", opType, tile, opIndex)
		}
	}
}

// TestSampleFusedSeededDeterministic seeded rand → 采样序列确定，且只在近优等价类内
func TestSampleFusedSeededDeterministic(t *testing.T) {
	f := fusedResult{
		ByOpType: map[int]map[int]fusedTile{
			1: {
				13: {Score: 3.0, OpIndex: 1},
				14: {Score: 2.999, OpIndex: 2}, // 差 0.001 < ε=0.003，等价类内
				15: {Score: 1.0, OpIndex: 3},   // 差 2.0，等价类外
			},
		},
		TileIndex: map[opTileKey]int{
			{OpType: 1, Tile: 13}: 0,
			{OpType: 1, Tile: 14}: 1,
			{OpType: 1, Tile: 15}: 2,
		},
	}
	// 同一 seed 两次运行 → 序列完全一致
	seq1 := make([]int, 200)
	r1 := rand.New(rand.NewSource(7))
	for i := range seq1 {
		_, tile, _ := sampleFused(f, r1, 0.003, 0.15, 0.0)
		seq1[i] = tile
	}
	seq2 := make([]int, 200)
	r2 := rand.New(rand.NewSource(7))
	for i := range seq2 {
		_, tile, _ := sampleFused(f, r2, 0.003, 0.15, 0.0)
		seq2[i] = tile
	}
	for i := range seq1 {
		if seq1[i] != seq2[i] {
			t.Fatalf("seeded 采样不确定：第 %d 次 %d != %d", i, seq1[i], seq2[i])
		}
		if seq1[i] != 13 && seq1[i] != 14 {
			t.Fatalf("采样产出等价类之外: tile=%d", seq1[i])
		}
	}
	// bestLock=0 时不保证两种都出现，但应至少出现过等价类内的一种（已由上面断言覆盖）
}

func TestFuseCandidatesSkipsZeroWeightAndClampsNegative(t *testing.T) {
	weights := map[string]float64{"mortal": 2.0, "disabled": 0.0}
	contribs := []engineContrib{
		{
			Name: "disabled",
			Cands: []Candidate{
				{OpType: 1, Tile: 0, Score: 100.0},
			},
		},
		{
			Name: "mortal",
			Cands: []Candidate{
				{OpType: 1, Tile: 5, Score: 10.0},
				{OpType: 1, Tile: 8, Score: -50.0},
			},
		},
	}
	f := fuseCandidates(contribs, weights)
	if _, hasDisabled := f.ByOpType[1][0]; hasDisabled {
		t.Fatal("权重为 0 的引擎候选不得进入融合结果")
	}
	if f.ByOpType[1][8].Score < 0 {
		t.Fatalf("负分候选不得产生负融合分或无界否决: %+v", f.ByOpType[1][8])
	}
}
