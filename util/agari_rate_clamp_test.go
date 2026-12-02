package util

// agari_rate_clamp_test.go —— v3.20 M3：和率表剩张索引 clamp 回归测试
// 背景：agariMap 表长 5（剩张 0..4），外部传入 left 超界（如 5+）时旧实现
// 直接下标越界 panic；clampAgariLeft 已有但数牌路径漏用。

import (
	"testing"

	"github.com/fnyfree/QueHunHelper/util/model"
)

// TestCalculateAgariRateOfEachTileLeftClamp 剩张数超出表长时不 panic 且返回有限值
func TestCalculateAgariRateOfEachTileLeftClamp(t *testing.T) {
	// 两个数牌待牌（避开字牌单骑分支），其中一个剩张超表长
	waits := Waits{1: 6, 9: 2} // 1m 剩 6 张（表长 5 -> clamp 到 4）、4p 剩 2 张
	playerInfo := &model.PlayerInfo{}
	rates := CalculateAgariRateOfEachTile(waits, playerInfo)
	if len(rates) != 2 {
		t.Fatalf("应返回 2 张待牌的和率，实际 %d", len(rates))
	}
	for tile, rate := range rates {
		if rate < 0 || rate > 100 {
			t.Fatalf("tile %d 和率 %v 越界", tile, rate)
		}
	}
	// 极端值：剩张 0 与超大值
	rates2 := CalculateAgariRateOfEachTile(Waits{4: 0, 13: 99}, &model.PlayerInfo{})
	if len(rates2) != 2 {
		t.Fatalf("极端剩张也应正常返回，实际 %d", len(rates2))
	}
}
