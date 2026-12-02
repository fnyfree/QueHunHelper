package main

import (
	"sync/atomic"
	"time"
)

// RoundSnapshot 对局盘面的只读不可变快照。
// 状态写侧（分析消费者 / gamesync）在完成一帧状态更新后调用 publishRoundSnapshot 发布；
// 读侧（browser_embed / admin / 协议执行等后台 goroutine）通过 getRoundSnapshot 无锁只读，
// 避免直接跨 goroutine 访问 roundData 切片/字段产生数据竞争。
type RoundSnapshot struct {
	UpdatedAt          time.Time `json:"updated_at"`
	InMatch            bool      `json:"in_match"`
	PlayerNumber       int       `json:"player_number"`
	SelfSeat           int       `json:"self_seat"`
	RoundNumber        int       `json:"round_number"`
	BenNumber          int       `json:"ben_number"`
	Dealer             int       `json:"dealer"`
	IsAllLast          bool      `json:"is_all_last"`
	LeftDrawTilesCount int       `json:"left_draw_tiles_count"`
	Scores             [4]int    `json:"scores"`
	SelfIsReached      bool      `json:"self_is_reached"`
	AnyOpponentReached bool      `json:"any_opponent_reached"`
	HandCount          int       `json:"hand_count"`
	DoraIndicators     []int     `json:"dora_indicators,omitempty"`
}

var latestRoundSnap atomic.Value

func init() {
	latestRoundSnap.Store(&RoundSnapshot{SelfSeat: -1})
}

func publishRoundSnapshot(d *roundData) {
	if d == nil {
		return
	}
	reached := len(d.players) > 0 && d.players[0] != nil && d.players[0].isReached
	anyOpp := false
	for i := 1; i < len(d.players); i++ {
		if d.players[i] != nil && d.players[i].isReached {
			anyOpp = true
			break
		}
	}
	handCount := 0
	for _, c := range d.counts {
		if c > 0 {
			handCount += c
		}
	}
	doras := make([]int, len(d.doraIndicators))
	copy(doras, d.doraIndicators)

	selfSeat := currentAnalysisSeat()
	if ms, ok := d.parser.(*majsoulRoundData); ok && ms != nil {
		selfSeat = ms.selfSeat
	}

	snap := &RoundSnapshot{
		UpdatedAt:          time.Now(),
		InMatch:            handCount > 0 || inMatch(),
		PlayerNumber:       d.playerNumber,
		SelfSeat:           selfSeat,
		RoundNumber:        d.roundNumber,
		BenNumber:          d.benNumber,
		Dealer:             d.dealer,
		IsAllLast:          d.isAllLast,
		LeftDrawTilesCount: d.calcLeftDrawTilesCount(),
		Scores:             d.scores,
		SelfIsReached:      reached,
		AnyOpponentReached: anyOpp,
		HandCount:          handCount,
		DoraIndicators:     doras,
	}
	latestRoundSnap.Store(snap)

	// 兼容现有原子读取点
	currentRoundNumAtomic.Store(int64(d.roundNumber))
	currentBenNumAtomic.Store(int64(d.benNumber))
	selfIsReachedAtomic.Store(reached)
}

func resetRoundSnapshot() {
	latestRoundSnap.Store(&RoundSnapshot{
		UpdatedAt: time.Now(),
		InMatch:   false,
		SelfSeat:  -1,
	})
	selfIsReachedAtomic.Store(false)
}

func getRoundSnapshot() *RoundSnapshot {
	if v, ok := latestRoundSnap.Load().(*RoundSnapshot); ok && v != nil {
		return v
	}
	return &RoundSnapshot{SelfSeat: -1}
}
