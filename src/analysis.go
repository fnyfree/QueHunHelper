package main

import (
	"github.com/fnyfree/QueHunHelper/util"
	"fmt"
	"strings"
	"github.com/fatih/color"
	"github.com/fnyfree/QueHunHelper/util/model"
)

func simpleBestDiscardTile(playerInfo *model.PlayerInfo) int {
	shanten, results14, incShantenResults14 := util.CalculateShantenWithImproves14(playerInfo)
	return simpleBestDiscardTileFromResults(playerInfo, shanten, results14, incShantenResults14)
}

func isOpenNoYakuResult(r *util.Hand13AnalysisResult) bool {
	return r != nil && r.IsNaki && (len(r.YakuTypes) == 0 || (r.Shanten == 0 && r.AvgAgariRate <= 0))
}

func simpleBestDiscardTileFromResults(playerInfo *model.PlayerInfo, shanten int, results14, incShantenResults14 util.Hand14AnalysisResultList) int {
	bestAttackDiscardTile := -1
	if len(results14) > 0 {
		bestAttackDiscardTile = results14[0].DiscardTile
		chosenRes := results14[0].Result13
		// 听牌选切守卫：若首候选为振听或副露无役（和率=0），而后续存在非振听且有役的听牌切法，优先选非振听有役听牌
		if shanten == 0 && len(results14) > 1 {
			r0 := results14[0].Result13
			if r0.FuritenRate >= 1 || isOpenNoYakuResult(r0) {
				foundClean := false
				for _, cand := range results14[1:] {
					rc := cand.Result13
					if rc.FuritenRate == 0 && rc.AvgAgariRate > 0 && !isOpenNoYakuResult(rc) {
						bestAttackDiscardTile = cand.DiscardTile
						chosenRes = rc
						foundClean = true
						break
					}
				}
				// 若全是振听/无役，且原候选无役，至少选出"有役"听牌（即使振听也可自摸）
				if !foundClean && isOpenNoYakuResult(r0) {
					for _, cand := range results14[1:] {
						rc := cand.Result13
						if !isOpenNoYakuResult(rc) && rc.AvgAgariRate > 0 {
							bestAttackDiscardTile = cand.DiscardTile
							chosenRes = rc
							break
						}
					}
				}
			}
		}
		// 副露无役听牌脱困：所有不退向听切法均无役且余牌 >= 12（非终盘形式听牌），主动拆听退回有役 1 向听
		if shanten == 0 && isOpenNoYakuResult(chosenRes) && playerInfo.LeftDrawTilesCount >= 12 && len(incShantenResults14) > 0 {
			for _, cand := range incShantenResults14 {
				rc := cand.Result13
				if rc != nil && !isOpenNoYakuResult(rc) {
					bestAttackDiscardTile = cand.DiscardTile
					break
				}
			}
		}
	} else if len(incShantenResults14) > 0 {
		bestAttackDiscardTile = incShantenResults14[0].DiscardTile
		if shanten == -1 && len(incShantenResults14) > 1 {
			r0 := incShantenResults14[0].Result13
			if r0.FuritenRate >= 1 || isOpenNoYakuResult(r0) {
				for _, cand := range incShantenResults14[1:] {
					rc := cand.Result13
					if rc.FuritenRate == 0 && rc.AvgAgariRate > 0 && !isOpenNoYakuResult(rc) {
						bestAttackDiscardTile = cand.DiscardTile
						break
					}
				}
			}
		}
	} else {
		return -1
	}
	if shanten == 1 && len(playerInfo.DiscardTiles) < 9 && len(results14) > 0 && len(incShantenResults14) > 0 && !playerInfo.IsNaki() { // 鸣牌时的向听倒退暂不考虑
		if results14[0].Result13.Waits.AllCount() < 9 && results14[0].Result13.MixedWaitsScore < incShantenResults14[0].Result13.MixedWaitsScore {
			bestAttackDiscardTile = incShantenResults14[0].DiscardTile
		}
	}
	return bestAttackDiscardTile
}

// TODO: 重构至 model
func humanMeld(meld model.Meld) string {
	humanMeld := util.TilesToStr(meld.Tiles)
	if meld.MeldType == model.MeldTypeAnkan {
		return strings.ToUpper(humanMeld)
	}
	return humanMeld
}
func humanHands(playerInfo *model.PlayerInfo) string {
	humanHands := util.Tiles34ToStr(playerInfo.HandTiles34)
	if len(playerInfo.Melds) > 0 {
		humanHands += " " + model.SepMeld
		for i := len(playerInfo.Melds) - 1; i >= 0; i-- {
			humanHands += " " + humanMeld(playerInfo.Melds[i])
		}
	}
	return humanHands
}

func analysisPlayerWithRisk(playerInfo *model.PlayerInfo, mixedRiskTable riskTable) error {
	return analysisPlayerWithRiskCached(nil, playerInfo, mixedRiskTable)
}

func analysisPlayerWithRiskCached(rd *roundData, playerInfo *model.PlayerInfo, mixedRiskTable riskTable) error {
	// 手牌
	humanTiles := humanHands(playerInfo)
	fmt.Println(humanTiles)
	fmt.Println(strings.Repeat("=", len(humanTiles)))

	countOfTiles := util.CountOfTiles34(playerInfo.HandTiles34)
	switch countOfTiles % 3 {
	case 1:
		result := util.CalculateShantenWithImproves13(playerInfo)
		fmt.Println("当前" + util.NumberToChineseShanten(result.Shanten) + "：")
		r := &analysisResult{
			discardTile34:  -1,
			result13:       result,
			mixedRiskTable: mixedRiskTable,
		}
		r.printWaitsWithImproves13_oneRow()
	case 2:
		// 分析手牌（若携带 roundData，写入单帧缓存供后续决策与 HUD 复用）
		var shanten int
		var results14, incShantenResults14 util.Hand14AnalysisResultList
		if rd != nil {
			shanten, results14, incShantenResults14 = rd.cachedShanten14(playerInfo)
		} else {
			shanten, results14, incShantenResults14 = util.CalculateShantenWithImproves14(playerInfo)
		}

		// 提示信息
		if shanten == -1 {
			color.HiRed("【已和牌】")
		} else if shanten == 0 {
			if len(results14) > 0 {
				r13 := results14[0].Result13
				if r13.RiichiPoint > 0 && r13.FuritenRate == 0 && r13.DamaPoint >= 5200 && r13.DamaWaits.AllCount() == r13.Waits.AllCount() {
					color.HiGreen("默听打点充足：追求和率默听，追求打点立直")
				}
				// 局收支相近时，提示：局收支相近，追求和率打xx，追求打点打xx
			}
		} else if shanten == 1 {
			// 早巡中巡门清时，提醒向听倒退
			if len(playerInfo.DiscardTiles) < 9 && !playerInfo.IsNaki() {
				alertBackwardToShanten2(results14, incShantenResults14)
			}
		}

		// TODO: 接近流局时提示河底是哪家

		// 何切分析结果
		printResults14WithRisk(results14, mixedRiskTable)
		printResults14WithRisk(incShantenResults14, mixedRiskTable)
	default:
		err := fmt.Errorf("参数错误: %d 张牌", countOfTiles)
		if strictPanicMode.Load() {
			panic(err)
		}
		return err
	}

	fmt.Println()
	return nil
}

// 分析鸣牌
// playerInfo: 自家信息
// targetTile34: 他家舍牌
// isRedFive: 此舍牌是否为赤5
// allowChi: 是否能吃
// mixedRiskTable: 危险度表
func analysisMeld(playerInfo *model.PlayerInfo, targetTile34 int, isRedFive bool, allowChi bool, mixedRiskTable riskTable) error {
	if handsCount := util.CountOfTiles34(playerInfo.HandTiles34); handsCount%3 != 1 {
		return fmt.Errorf("手牌错误：%d 张牌 %v", handsCount, playerInfo.HandTiles34)
	}
	// 原始手牌分析
	result := util.CalculateShantenWithImproves13(playerInfo)
	// 副露分析
	shanten, results14, incShantenResults14 := util.CalculateMeld(playerInfo, targetTile34, isRedFive, allowChi)
	if len(results14) == 0 && len(incShantenResults14) == 0 {
		return nil // fmt.Errorf("输入错误：无法鸣这张牌")
	}

	// 鸣牌
	humanTiles := humanHands(playerInfo)
	handsTobeNaki := humanTiles + " " + model.SepTargetTile + " " + util.Tile34ToStr(targetTile34) + "?"
	fmt.Println(handsTobeNaki)
	fmt.Println(strings.Repeat("=", len(handsTobeNaki)))

	// 原始手牌分析结果
	fmt.Println("当前" + util.NumberToChineseShanten(result.Shanten) + "：")
	r := &analysisResult{
		discardTile34:  -1,
		result13:       result,
		mixedRiskTable: mixedRiskTable,
	}
	r.printWaitsWithImproves13_oneRow()

	// 提示信息
	// TODO: 局收支相近时，提示：局收支相近，追求和率打xx，追求打点打xx
	if shanten == -1 {
		color.HiRed("【已和牌】")
	} else if shanten <= 1 {
		// 鸣牌后听牌或一向听，提示型听
		if len(results14) > 0 && results14[0].LeftDrawTilesCount > 0 && results14[0].LeftDrawTilesCount <= 16 {
			color.HiGreen("考虑型听？")
		}
	}

	// TODO: 接近流局时提示河底是哪家

	// 鸣牌何切分析结果
	printResults14WithRisk(results14, mixedRiskTable)
	printResults14WithRisk(incShantenResults14, mixedRiskTable)
	return nil
}

func analysisHumanTiles(humanTilesInfo *model.HumanTilesInfo) (playerInfo *model.PlayerInfo, err error) {
	defer func() {
		if er := recover(); er != nil {
			if e, ok := er.(error); ok {
				err = e
			} else {
				err = fmt.Errorf("%v", er)
			}
		}
	}()

	if err = humanTilesInfo.SelfParse(); err != nil {
		return
	}

	tiles34, numRedFives, err := util.StrToTiles34(humanTilesInfo.HumanTiles)
	if err != nil {
		return
	}

	tileCount := util.CountOfTiles34(tiles34)
	if tileCount > 14 {
		return nil, fmt.Errorf("输入错误：%d 张牌", tileCount)
	}

	if tileCount%3 == 0 {
		color.HiYellow("%s 是 %d 张牌\n助手随机补了一张牌", humanTilesInfo.HumanTiles, tileCount)
		util.RandomAddTile(tiles34)
	}

	melds := []model.Meld{}
	for _, humanMeld := range humanTilesInfo.HumanMelds {
		tiles, _numRedFives, er := util.StrToTiles(humanMeld)
		if er != nil {
			return nil, er
		}
		isUpper := humanMeld[len(humanMeld)-1] <= 'Z'
		var meldType int
		switch {
		case len(tiles) == 3 && tiles[0] != tiles[1]:
			meldType = model.MeldTypeChi
		case len(tiles) == 3 && tiles[0] == tiles[1]:
			meldType = model.MeldTypePon
		case len(tiles) == 4 && isUpper:
			meldType = model.MeldTypeAnkan
		case len(tiles) == 4 && !isUpper:
			meldType = model.MeldTypeMinkan
		default:
			return nil, fmt.Errorf("输入错误: %s", humanMeld)
		}
		containRedFive := false
		for i, c := range _numRedFives {
			if c > 0 {
				containRedFive = true
				numRedFives[i] += c
			}
		}
		melds = append(melds, model.Meld{
			MeldType:       meldType,
			Tiles:          tiles,
			ContainRedFive: containRedFive,
		})
	}

	playerInfo = model.NewSimplePlayerInfo(tiles34, melds)
	playerInfo.NumRedFives = numRedFives

	if humanTilesInfo.HumanDoraTiles != "" {
		playerInfo.DoraTiles, _, err = util.StrToTiles(humanTilesInfo.HumanDoraTiles)
		if err != nil {
			return
		}
	}

	if humanTilesInfo.HumanTargetTile != "" {
		if tileCount%3 == 2 {
			return nil, fmt.Errorf("输入错误: %s 是 %d 张牌", humanTilesInfo.HumanTiles, tileCount)
		}
		targetTile34, isRedFive, er := util.StrToTile34(humanTilesInfo.HumanTargetTile)
		if er != nil {
			return nil, er
		}
		if er := analysisMeld(playerInfo, targetTile34, isRedFive, true, nil); er != nil {
			return nil, er
		}
		return
	}

	playerInfo.IsTsumo = humanTilesInfo.IsTsumo
	err = analysisPlayerWithRisk(playerInfo, nil)
	return
}
