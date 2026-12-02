package main

import (
	"fmt"
	"sync"

	"github.com/fnyfree/QueHunHelper/util"
	"github.com/fatih/color"
)

type analysisOpType int

const (
	analysisOpTypeTsumo     analysisOpType = iota
	analysisOpTypeChiPonKan                // 吃 碰 明杠
	analysisOpTypeKan                      // 加杠 暗杠
)

// TODO: 提醒「此处应该副露，不应跳过」

type analysisCache struct {
	analysisOpType analysisOpType

	selfDiscardTile int
	//isSelfDiscardRedFive bool
	selfDiscardTileRisk float64
	isRiichiWhenDiscard bool
	meldType            int

	// 用手牌中的什么牌去鸣牌，空就是跳过不鸣
	selfOpenTiles []int

	aiAttackDiscardTile      int
	aiDefenceDiscardTile     int
	aiAttackDiscardTileRisk  float64
	aiDefenceDiscardTileRisk float64

	tenpaiRate []float64 // TODO: 三家听牌率
}

type roundAnalysisCache struct {
	isStart bool
	isEnd   bool
	cache   []*analysisCache

	analysisCacheBeforeChiPon *analysisCache
}

func (rc *roundAnalysisCache) print() {
	const (
		baseInfo  = "助手正在计算推荐舍牌，请稍等……（计算结果仅供参考）"
		emptyInfo = "--"
		sep       = "  "
	)

	done := rc != nil && rc.isEnd
	if !done {
		color.HiGreen(baseInfo)
	} else {
		// 检查最后的是否自摸，若为自摸则去掉推荐
		if len(rc.cache) > 0 {
			latestCache := rc.cache[len(rc.cache)-1]
			if latestCache.selfDiscardTile == -1 {
				latestCache.aiAttackDiscardTile = -1
				latestCache.aiDefenceDiscardTile = -1
			}
		}
	}

	fmt.Print("巡目　　")
	if done {
		for i := range rc.cache {
			fmt.Printf("%s%2d", sep, i+1)
		}
	}
	fmt.Println()

	printTileInfo := func(tile int, risk float64, suffix string) {
		info := emptyInfo
		if tile != -1 {
			info = util.Mahjong[tile]
		}
		fmt.Print(sep)
		if info == emptyInfo || risk < 5 {
			fmt.Print(info)
		} else {
			color.New(getNumRiskColor(risk)).Print(info)
		}
		fmt.Print(suffix)
	}

	fmt.Print("自家切牌")
	if done {
		for i, c := range rc.cache {
			suffix := ""
			if c.isRiichiWhenDiscard {
				suffix = "[立直]"
			} else if c.selfDiscardTile == -1 && i == len(rc.cache)-1 {
				//suffix = "[自摸]"
				// TODO: 流局
			}
			printTileInfo(c.selfDiscardTile, c.selfDiscardTileRisk, suffix)
		}
	}
	fmt.Println()

	fmt.Print("进攻推荐")
	if done {
		for _, c := range rc.cache {
			printTileInfo(c.aiAttackDiscardTile, c.aiAttackDiscardTileRisk, "")
		}
	}
	fmt.Println()

	fmt.Print("防守推荐")
	if done {
		for _, c := range rc.cache {
			printTileInfo(c.aiDefenceDiscardTile, c.aiDefenceDiscardTileRisk, "")
		}
	}
	fmt.Println()

	fmt.Println()
}

// （摸牌后、鸣牌后的）实际舍牌
func (rc *roundAnalysisCache) addSelfDiscardTile(tile int, risk float64, isRiichiWhenDiscard bool) {
	latestCache := rc.cache[len(rc.cache)-1]
	latestCache.selfDiscardTile = tile
	latestCache.selfDiscardTileRisk = risk
	latestCache.isRiichiWhenDiscard = isRiichiWhenDiscard
}

// 摸牌时的切牌推荐
func (rc *roundAnalysisCache) addAIDiscardTileWhenDrawTile(attackTile int, defenceTile int, attackTileRisk float64, defenceDiscardTileRisk float64) {
	// 摸牌，巡目+1
	rc.cache = append(rc.cache, &analysisCache{
		analysisOpType:           analysisOpTypeTsumo,
		selfDiscardTile:          -1,
		aiAttackDiscardTile:      attackTile,
		aiDefenceDiscardTile:     defenceTile,
		aiAttackDiscardTileRisk:  attackTileRisk,
		aiDefenceDiscardTileRisk: defenceDiscardTileRisk,
	})
	rc.analysisCacheBeforeChiPon = nil
}

// 加杠 暗杠
func (rc *roundAnalysisCache) addKan(meldType int) {
	// latestCache 是摸牌
	latestCache := rc.cache[len(rc.cache)-1]
	latestCache.analysisOpType = analysisOpTypeKan
	latestCache.meldType = meldType
	// 杠完之后又会摸牌，巡目+1
}

// 吃 碰 明杠
func (rc *roundAnalysisCache) addChiPonKan(meldType int) {
	if meldType == meldTypeMinkan {
		// 暂时忽略明杠，巡目不+1，留给摸牌时+1
		return
	}
	// 巡目+1
	var newCache *analysisCache
	if rc.analysisCacheBeforeChiPon != nil {
		newCache = rc.analysisCacheBeforeChiPon // 见 addPossibleChiPonKan
		newCache.analysisOpType = analysisOpTypeChiPonKan
		newCache.meldType = meldType
		rc.analysisCacheBeforeChiPon = nil
	} else {
		// 此处代码应该不会触发
		if strictPanicMode.Load() {
			panic("rc.analysisCacheBeforeChiPon == nil")
		}
		newCache = &analysisCache{
			analysisOpType:       analysisOpTypeChiPonKan,
			selfDiscardTile:      -1,
			aiAttackDiscardTile:  -1,
			aiDefenceDiscardTile: -1,
			meldType:             meldType,
		}
	}
	rc.cache = append(rc.cache, newCache)
}

// 吃 碰 杠 跳过
func (rc *roundAnalysisCache) addPossibleChiPonKan(attackTile int, attackTileRisk float64) {
	rc.analysisCacheBeforeChiPon = &analysisCache{
		analysisOpType:          analysisOpTypeChiPonKan,
		selfDiscardTile:         -1,
		aiAttackDiscardTile:     attackTile,
		aiDefenceDiscardTile:    -1,
		aiAttackDiscardTileRisk: attackTileRisk,
	}
}

//

type gameAnalysisCache struct {
	// mu 保护 wholeGameCache 的并发访问（v3.20 并发修复）：
	// server.go 多处 go runMajsoulRecordAnalysisTask 并发启动（切局/换座/快进），
	// map/slice 并发读写是 fatal 级 panic
	mu sync.Mutex

	// 局数 本场数
	wholeGameCache [][]*roundAnalysisCache

	majsoulRecordUUID string

	selfSeat int
}

// getRoundCache 读取指定局的分析缓存（读侧加锁；越界返回 nil 而非 panic）
func (c *gameAnalysisCache) getRoundCache(roundNumber, ben int) *roundAnalysisCache {
	if c == nil || roundNumber < 0 || roundNumber >= len(c.wholeGameCache) {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	row := c.wholeGameCache[roundNumber]
	if ben < 0 || ben >= len(row) {
		return nil
	}
	return row[ben]
}

// getOrCreateRoundCache 读取指定局的分析缓存槽，不存在则创建（写侧加锁）。
// existed 表示槽位已存在（调用方可据此跳过重复计算）。
func (c *gameAnalysisCache) getOrCreateRoundCache(roundNumber, ben int) (rc *roundAnalysisCache, existed bool) {
	if c == nil || roundNumber < 0 || roundNumber >= len(c.wholeGameCache) {
		return nil, true // 越界按"已存在"处理：跳过计算，避免 panic
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	row := c.wholeGameCache[roundNumber]
	if ben < 0 || ben >= len(row) {
		return nil, true
	}
	rc = row[ben]
	if rc == nil {
		rc = &roundAnalysisCache{isStart: true}
		row[ben] = rc
		return rc, false
	}
	return rc, true
}

func newGameAnalysisCache(majsoulRecordUUID string, selfSeat int) *gameAnalysisCache {
	cache := make([][]*roundAnalysisCache, 3*4) // 最多到西四
	for i := range cache {
		cache[i] = make([]*roundAnalysisCache, 100) // 最多连庄
	}
	return &gameAnalysisCache{
		wholeGameCache:    cache,
		majsoulRecordUUID: majsoulRecordUUID,
		selfSeat:          selfSeat,
	}
}

//

// v3.29 并发修复：写入方为分析 goroutine，读取方为 CDP 读泵派生的
// feedFrameToPipeline（currentAnalysisSeat 等），跨 goroutine 无同步访问是
// 数据竞争——加锁保护（指针一经写入不再变值，锁只保护切片与座位的读写本身）。
var (
	analysisCacheMu    sync.RWMutex
	_analysisCacheList = make([]*gameAnalysisCache, 4)
	_currentSeat       int
)

// setAnalysisSeat 同步实况自家座位到全局（v3.33：ParseInit 就座时调用）。
// 消费方：ActionHule 和牌判定、终局金币归因、anyRiichi 立直豁免——
// 此前 _currentSeat 在内置浏览器路径从未被写入（setAnalysisCache 只在已
// 删除的油猴牌谱分支调用），恒为零值 0：自建房恰好坐 0 号位所以各归因
// 「碰巧正确」，非 0 号位（重连换座/他人建房）时全部错位
func setAnalysisSeat(seat int) {
	analysisCacheMu.Lock()
	_currentSeat = seat
	analysisCacheMu.Unlock()
}

func getAnalysisCache(seat int) *gameAnalysisCache {
	analysisCacheMu.RLock()
	defer analysisCacheMu.RUnlock()
	if seat < 0 || seat >= len(_analysisCacheList) {
		return nil
	}
	return _analysisCacheList[seat]
}

// currentAnalysisSeat 当前座位（feedFrameToPipeline 直调 HandleGameEnd 用；
// v3.29 前为裸读全局 _currentSeat，与 setAnalysisCache 的写构成竞争）
func currentAnalysisSeat() int {
	analysisCacheMu.RLock()
	defer analysisCacheMu.RUnlock()
	return _currentSeat
}


