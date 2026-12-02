package main

// gameconfig_test.go
// 宝牌双刃规则（雾眠之岛活动）的注入契约测试：
//   - 活动对局（mode id 40~49）下：宝牌（指示牌下一张）列表加倍（每张 +2 番）、
//     影牌（指示牌自身）注入 ShadowTiles（每张 -1 番）
//   - 标准对局下：行为与原版完全一致（单倍宝牌、无影牌）

import (
	"testing"
)

func TestDoraX2RulePlumbing(t *testing.T) {
	defer setCurrentRoomModeID(0)

	d := newDriftTestRoundData()
	d.doraIndicators = []int{3} // 指示牌 4m → 宝牌 5m
	// 手牌：5m 5m 4m（4m 即影牌）
	d.counts[4] = 2
	d.counts[3] = 1

	// ── 活动对局（mode id 45）──
	setCurrentRoomModeID(45)
	pi := d.newModelPlayerInfo()
	if len(pi.DoraTiles) != 2 || pi.DoraTiles[0] != 4 || pi.DoraTiles[1] != 4 {
		t.Fatalf("宝牌应加倍为 [5m,5m]（每张+2番），实得 %v", pi.DoraTiles)
	}
	if len(pi.ShadowTiles) != 1 || pi.ShadowTiles[0] != 3 {
		t.Fatalf("影牌应为指示牌自身 [4m]，实得 %v", pi.ShadowTiles)
	}
	// CountDora：宝牌 2 张 ×2 = 4，影牌 1 张 -1 → 3
	if c := pi.CountDora(); c != 3 {
		t.Fatalf("双刃 CountDora 应为 3（5m×2张×2番 - 4m×1张×1番），实得 %d", c)
	}

	// ── 标准对局（mode id 12=玉之间）──
	setCurrentRoomModeID(12)
	pi2 := d.newModelPlayerInfo()
	if len(pi2.DoraTiles) != 1 || pi2.DoraTiles[0] != 4 {
		t.Fatalf("标准规则宝牌应为 [5m] 单张，实得 %v", pi2.DoraTiles)
	}
	if pi2.ShadowTiles != nil {
		t.Fatalf("标准规则不应有影牌，实得 %v", pi2.ShadowTiles)
	}
	if c := pi2.CountDora(); c != 2 {
		t.Fatalf("标准 CountDora 应为 2（5m×2张×1番），实得 %d", c)
	}
}
