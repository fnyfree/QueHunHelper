package util

import (
	"github.com/fnyfree/QueHunHelper/util/model"
	"sort"
)

// clampAgariLeft 和率表索引防御：剩张数超出表长时取末位（v3.19 越界修复的双保险）
func clampAgariLeft(left, tableLen int) int {
	if left < 0 {
		return 0
	}
	if left >= tableLen {
		return tableLen - 1
	}
	return left
}

// 计算各张待牌的和率
// 剩余为 0 则和率为 0
func CalculateAgariRateOfEachTile(waits Waits, playerInfo *model.PlayerInfo) map[int]float64 {
	if playerInfo == nil {
		playerInfo = &model.PlayerInfo{}
	}

	tileAgariRate := map[int]float64{}

	// 振听的话和率简化成和枚数相关
	if playerInfo.IsFuriten(waits) {
		for tile, left := range waits {
			rate := 0.0
			for i := 0; i < left; i++ {
				rate = rate + furitenBaseAgariRate - rate*furitenBaseAgariRate/100
			}
			tileAgariRate[tile] = rate
		}
		return tileAgariRate
	}

	// 特殊处理字牌单骑的情况
	if len(waits) == 1 {
		for tile, left := range waits {
			if tile >= 27 {
				rate := honorTileDankiAgariTable[clampAgariLeft(left, len(honorTileDankiAgariTable))]
				if InInts(tile, playerInfo.DoraTiles) {
					// 调整听宝牌时的和率
					// 忽略 dora 复合的影响
					rate *= honorDoraAgariMulti
				}
				tileAgariRate[tile] = rate
				return tileAgariRate
			}
		}
	}

	// 根据自家舍牌，确定各个牌的类型（无筋、半筋、筋、两筋），从而得出不同的和率
	tileType27 := calcTileType27(playerInfo.DiscardTiles)
	for tile, left := range waits {
		var rate float64
		if tile < 27 { // 数牌
			// v3.20 M3：和率表剩张索引 clamp（防御性双保险，与字牌表同口径）
			rate = agariMap[tileType27[tile]][clampAgariLeft(left, len(agariMap[tileType27[tile]]))]
		} else { // 字牌，非单骑
			rate = honorTileNonDankiAgariTable[clampAgariLeft(left, len(honorTileNonDankiAgariTable))]
		}
		if InInts(tile, playerInfo.DoraTiles) {
			// 调整听宝牌时的和率
			// 忽略 dora 复合的影响
			if tile >= 27 {
				rate *= honorDoraAgariMulti
			} else {
				rate *= numberDoraAgariMulti
			}
		}
		tileAgariRate[tile] = rate
	}

	return tileAgariRate
}

// 计算平均和率
func CalculateAvgAgariRate(waits Waits, playerInfo *model.PlayerInfo) float64 {
	if playerInfo == nil {
		playerInfo = &model.PlayerInfo{}
	}

	// 振听的话和率简化成和枚数相关
	if playerInfo.IsFuriten(waits) {
		rate := 0.0
		for i := 0; i < waits.AllCount(); i++ {
			rate = rate + furitenBaseAgariRate - rate*furitenBaseAgariRate/100
		}
		return rate
	}

	tileAgariRate := CalculateAgariRateOfEachTile(waits, playerInfo)
	agariRate := 0.0
	for _, rate := range tileAgariRate {
		agariRate = agariRate + rate - agariRate*rate/100
	}

	// 调整两面和牌率
	// 需要 waits 恰好是筋牌关系，不能有非筋牌
	waitTiles := []int{}
	for tile, left := range waits {
		if left > 0 {
			if tile >= 27 {
				return agariRate
			}
			waitTiles = append(waitTiles, tile)
		}
	}
	if len(waitTiles) > 1 {
		suitType := waitTiles[0] / 9
		for _, tile := range waitTiles[1:] {
			if tile/9 != suitType {
				return agariRate
			}
		}
		sort.Ints(waitTiles)
		if len(waitTiles) == 2 && waitTiles[0]+3 == waitTiles[1] ||
			len(waitTiles) == 3 && waitTiles[0]+3 == waitTiles[1] && waitTiles[1]+3 == waitTiles[2] {
			agariRate *= ryanmenAgariMulti
		}
	}

	return agariRate
}
