package engine

// engine/greedy_test.go —— 贪心引擎（纯进张最大化）测试

import (
	"testing"
)

// TestGreedyNoDiscardOp 无切牌操作 → 空决策 + 空候选，无错误
func TestGreedyNoDiscardOp(t *testing.T) {
	g := NewGreedyEngine()
	view := &GameView{
		Hand34:     hand34(0, 1, 1, 1, 2, 1),
		Operations: []Operation{{Type: 3, Index: 0}}, // 碰，无切牌
	}
	dec, cands, err := g.DecideCandidates(view)
	if err != nil {
		t.Fatalf("无切牌操作不应报错: %v", err)
	}
	if dec.OpType != 0 || dec.Tile != -1 {
		t.Fatalf("空决策应为 {OpType:0, Tile:-1}，得到 %+v", dec)
	}
	if len(cands) != 0 {
		t.Fatalf("候选应为空，得到 %v", cands)
	}
}

// TestGreedyDiscardCandidates 听牌视图 → 候选非空、均为手牌中的牌、分数随进张数单调
func TestGreedyDiscardCandidates(t *testing.T) {
	g := NewGreedyEngine()
	// 123456789m + 11p + 56p + 摸 7s：14 张听牌（切 7s 听 4p/7p）
	view := &GameView{
		Hand34:     hand34(0, 1, 1, 1, 2, 1, 3, 1, 4, 1, 5, 1, 6, 1, 7, 1, 8, 1, 10, 2, 14, 1, 15, 1, 24, 1),
		Operations: []Operation{{Type: 1, Index: 0}},
		DrawnTile:  -1,
	}
	dec, cands, err := g.DecideCandidates(view)
	if err != nil {
		t.Fatalf("greedy 决策失败: %v", err)
	}
	if len(cands) == 0 {
		t.Fatal("候选不应为空")
	}
	if len(cands) > greedyMaxCandidates {
		t.Fatalf("候选数 %d 超过上限 %d", len(cands), greedyMaxCandidates)
	}
	// 候选都是手牌中的牌
	for _, c := range cands {
		if view.Hand34[c.Tile] <= 0 {
			t.Fatalf("候选 %+v 不在手牌中", c)
		}
		if c.OpType != 1 {
			t.Fatalf("候选 OpType = %d，预期 1（切牌）", c.OpType)
		}
	}
	// 分数随进张数单调（降序排列），第一名即 Decide 结果
	for i := 1; i < len(cands); i++ {
		if cands[i].Score > cands[i-1].Score {
			t.Fatalf("候选未按分数降序: %v", cands)
		}
	}
	if cands[0].Score <= 0 {
		t.Fatalf("最优候选分数应 >0，得到 %+v", cands[0])
	}
	if dec.OpType != 1 || dec.Tile != cands[0].Tile || dec.Score != cands[0].Score {
		t.Fatalf("Decide 应返回候选第一名: %+v vs %+v", dec, cands[0])
	}
	// 同分时按 DiscardTile 稳定排序
	for i := 1; i < len(cands); i++ {
		if cands[i].Score == cands[i-1].Score && cands[i].Tile < cands[i-1].Tile {
			t.Fatalf("同分应按 tile 升序: %v", cands)
		}
	}
}

// TestGreedyCompleteHand 手牌已和（shanten<0）→ 拒绝切牌并返回错误
func TestGreedyCompleteHand(t *testing.T) {
	g := NewGreedyEngine()
	// 123456789m + 11p + 456p = 完整和牌（14 张）
	view := &GameView{
		Hand34:     hand34(0, 1, 1, 1, 2, 1, 3, 1, 4, 1, 5, 1, 6, 1, 7, 1, 8, 1, 10, 2, 12, 1, 13, 1, 14, 1),
		Operations: []Operation{{Type: 1, Index: 0}},
		DrawnTile:  -1,
	}
	_, cands, err := g.DecideCandidates(view)
	if err == nil {
		t.Fatal("已和牌应返回错误（拒绝切牌）")
	}
	if len(cands) != 0 {
		t.Fatalf("候选应为空，得到 %v", cands)
	}
	// 委员会视角：错误 → 引擎被剔除，不 panic
	if _, err := g.Decide(view); err == nil {
		t.Fatal("Decide 也应返回错误")
	}
}

// TestGreedyEmptyHand 空手牌 → 无候选，返回错误不 panic
func TestGreedyEmptyHand(t *testing.T) {
	g := NewGreedyEngine()
	view := &GameView{
		Hand34:     make([]int, 34),
		Operations: []Operation{{Type: 1, Index: 0}},
	}
	if _, _, err := g.DecideCandidates(view); err == nil {
		t.Fatal("空手牌应返回错误")
	}
}

// TestGreedyWithMeld 副露视图 → 正常决策不 panic（验证 meld 类型转换）
func TestGreedyWithMeld(t *testing.T) {
	g := NewGreedyEngine()
	// 碰 111p（Kind=0），手牌 123456789m + 55s + 6s + 摸 7s（12 张）
	view := &GameView{
		Hand34: hand34(0, 1, 1, 1, 2, 1, 3, 1, 4, 1, 5, 1, 6, 1, 7, 1, 8, 1, 22, 2, 23, 1, 24, 1),
		Melds: []Meld{
			{Tiles: []int{10, 10, 10}, From: 2, Kind: 0}, // 碰 1p
		},
		Operations: []Operation{{Type: 1, Index: 0}},
		DrawnTile:  -1,
	}
	_, cands, err := g.DecideCandidates(view)
	if err != nil {
		t.Fatalf("副露视图决策失败: %v", err)
	}
	if len(cands) == 0 {
		t.Fatal("候选不应为空")
	}
}
