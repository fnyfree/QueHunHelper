package main

import (
	"encoding/json"
	"fmt"
	"os"
	"sync"
	"time"
)

// SessionStats 记录本次启动后的对局统计数据
type SessionStats struct {
	mu sync.RWMutex

	GoldDelta        int       `json:"gold_delta"`        // 金币净变化（正=赚，负=亏）
	FriendshipGained int       `json:"friendship_gained"` // 累计获得好感值
	GamesPlayed      int       `json:"games_played"`      // 对局场数
	ScoreDelta       int       `json:"score_delta"`       // 累计点数差（对局分，非金币）
	GradingDelta     int       `json:"grading_delta"`     // 累计段位点（段位场真实战果；人机房恒 0）
	GamesWon         int       `json:"games_won"`         // 和牌场数（非本局，是以局为单位）
	RoundsPlayed     int       `json:"rounds_played"`     // 小局数
	RoundsWon        int       `json:"rounds_won"`        // 和牌小局数
	StartTime        time.Time `json:"start_time"`           // 启动时间
	LastUpdateTime   time.Time `json:"last_update_time"`     // 最近更新时间
	ClearedAt        time.Time `json:"cleared_at,omitempty"` // 最近一次手动清空战绩历史的时间水位线

	history []StatsSnapshot `json:"-"` // 统计快照历史（供趋势图）
}

// StatsSnapshot 每次统计变化时记录的快照
type StatsSnapshot struct {
	Time            time.Time `json:"time"`
	GoldDelta       int       `json:"gold_delta"`
	FriendshipGained int      `json:"friendship_gained"`
	GamesPlayed     int       `json:"games_played"`
	ScoreDelta      int       `json:"score_delta"`
	GradingDelta    int       `json:"grading_delta"`
	RoundsPlayed    int       `json:"rounds_played"`
	RoundsWon       int       `json:"rounds_won"`
}

const maxStatsHistory = 600

// appendSnapshotLocked 记录快照（调用方需持锁）
func (s *SessionStats) appendSnapshotLocked() {
	s.history = append(s.history, StatsSnapshot{
		Time:            time.Now(),
		GoldDelta:       s.GoldDelta,
		FriendshipGained: s.FriendshipGained,
		GamesPlayed:     s.GamesPlayed,
		ScoreDelta:      s.ScoreDelta,
		GradingDelta:    s.GradingDelta,
		RoundsPlayed:    s.RoundsPlayed,
		RoundsWon:       s.RoundsWon,
	})
	if len(s.history) > maxStatsHistory {
		s.history = s.history[len(s.history)-maxStatsHistory:]
	}
}

// History 返回统计快照副本（供 /admin/history 趋势图）
func (s *SessionStats) History() []StatsSnapshot {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]StatsSnapshot, len(s.history))
	copy(out, s.history)
	return out
}

// SessionStatsResponse 发送给浏览器的 JSON 响应（含格式化字段）
type SessionStatsResponse struct {
	*SessionStats
	RunningTime   string  `json:"running_time"`
	WinRate       float64 `json:"win_rate"`        // 荣和/自摸率（小局）
	GoldPerGame   float64 `json:"gold_per_game"`   // 每局平均金币变化
	FriendPerGame float64 `json:"friend_per_game"` // 每局平均好感
}

var globalStats = &SessionStats{
	StartTime: time.Now(),
}

// ─── 持久化（v3.29）─────────────────────────────────────────────────────────
// 旧实现纯内存：挂机战果随重启清零，对"挂机攒金币/好感度"的工具等于白挂。
// 每次统计变化原子落盘 stats.json（tmp+rename 防写一半损坏），启动时合并
// 历史累计值继续累加（StartTime 保持本次启动时间，趋势图从本会话起算）。

// statsFile 落盘路径（var 供单测重定向到临时目录）
var statsFile = "stats.json"

// statsPersisted 落盘字段（不含锁/历史快照）
type statsPersisted struct {
	GoldDelta        int       `json:"gold_delta"`
	FriendshipGained int       `json:"friendship_gained"`
	GamesPlayed      int       `json:"games_played"`
	GamesWon         int       `json:"games_won"`
	ScoreDelta       int       `json:"score_delta"`
	GradingDelta     int       `json:"grading_delta"` // v3.38：段位点累计（旧文件缺失=0）
	RoundsPlayed     int       `json:"rounds_played"`
	RoundsWon        int       `json:"rounds_won"`
	PersistedAt      time.Time `json:"persisted_at"`
	ClearedAt        time.Time `json:"cleared_at,omitempty"`
	// ScoreSemantics v2 标记：score_delta 已迁移为「直接累计零和 total_point」
	// 口径（v3.34）。缺失 = 旧口径（多减了 25000×场），加载时一次性补正。
	ScoreSemantics string `json:"score_semantics,omitempty"`
}

func (s *SessionStats) saveStatsLocked() {
	data, err := json.Marshal(statsPersisted{
		GoldDelta:        s.GoldDelta,
		FriendshipGained: s.FriendshipGained,
		GamesPlayed:      s.GamesPlayed,
		GamesWon:         s.GamesWon,
		ScoreDelta:       s.ScoreDelta,
		GradingDelta:     s.GradingDelta,
		RoundsPlayed:     s.RoundsPlayed,
		RoundsWon:        s.RoundsWon,
		PersistedAt:      time.Now(),
		ClearedAt:        s.ClearedAt,
		ScoreSemantics:   "v2",
	})
	if err != nil {
		return
	}
	if err := atomicWriteFile(statsFile, data, 0644); err != nil {
		noteWriteErr(statsFile, err)
	}
}

func decodePersistedStats() (statsPersisted, bool) {
	data, err := os.ReadFile(statsFile)
	if err != nil {
		return statsPersisted{}, false
	}
	var p statsPersisted
	if json.Unmarshal(data, &p) != nil {
		return statsPersisted{}, false
	}
	if p.ScoreSemantics != "v2" && p.GamesPlayed > 0 {
		fixed := p.ScoreDelta + 25000*p.GamesPlayed
		fmt.Printf("[统计] score_delta 口径迁移： %+d + 25000×%d 场 = %+d（total_point 为零和差值，旧口径多减 25000/场）\n",
			p.ScoreDelta, p.GamesPlayed, fixed)
		p.ScoreDelta = fixed
	}
	return p, true
}

// loadStats 启动时合并历史累计（文件缺失/损坏则从零开始，不视为错误）
func loadStats() {
	p, ok := decodePersistedStats()
	if !ok {
		return
	}
	globalStats.mu.Lock()
	defer globalStats.mu.Unlock()
	globalStats.GoldDelta += p.GoldDelta
	globalStats.FriendshipGained += p.FriendshipGained
	globalStats.GamesPlayed += p.GamesPlayed
	globalStats.GamesWon += p.GamesWon
	globalStats.ScoreDelta += p.ScoreDelta
	globalStats.GradingDelta += p.GradingDelta
	globalStats.RoundsPlayed += p.RoundsPlayed
	globalStats.RoundsWon += p.RoundsWon
	if p.ClearedAt.After(globalStats.ClearedAt) {
		globalStats.ClearedAt = p.ClearedAt
	}
	if p.PersistedAt.After(time.Time{}) {
		fmt.Printf("[统计] 已合并历史累计：%d 场 / %d 小局 / 金币 %+d / 点数差 %+d / 段位点 %+d\n",
			p.GamesPlayed, p.RoundsPlayed, p.GoldDelta, p.ScoreDelta, p.GradingDelta)
	}
}

// initializeStats 在工作目录锚定与日志接管后加载历史统计并记录初始趋势快照
func initializeStats() {
	loadStats()
	// 启动时记录初始快照，保证趋势图有起点
	globalStats.mu.Lock()
	globalStats.appendSnapshotLocked()
	globalStats.mu.Unlock()
}

// resetGlobalStats 一键清零累计战绩与趋势快照，并原子覆写 stats.json
func resetGlobalStats() {
	globalStats.mu.Lock()
	defer globalStats.mu.Unlock()
	globalStats.GoldDelta = 0
	globalStats.FriendshipGained = 0
	globalStats.GamesPlayed = 0
	globalStats.GamesWon = 0
	globalStats.ScoreDelta = 0
	globalStats.GradingDelta = 0
	globalStats.RoundsPlayed = 0
	globalStats.RoundsWon = 0
	globalStats.StartTime = time.Now()
	globalStats.LastUpdateTime = time.Time{}
	globalStats.ClearedAt = time.Now()
	globalStats.history = nil
	globalStats.appendSnapshotLocked()
	globalStats.saveStatsLocked()
}

// getStatsClearedAt 返回最近一次清空战绩的时间水位线（用于阻止旧日志回填复活）。
func getStatsClearedAt() time.Time {
	globalStats.mu.RLock()
	defer globalStats.mu.RUnlock()
	return globalStats.ClearedAt
}

// RecordRoundResult 记录一小局结果（在局结束时调用）
// goldDelta: 本小局金币变化，won: 是否和牌（荣和或自摸）
func (s *SessionStats) RecordRoundResult(goldDelta int, won bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.GoldDelta += goldDelta
	s.RoundsPlayed++
	if won {
		s.RoundsWon++
	}
	s.LastUpdateTime = time.Now()
	s.appendSnapshotLocked()
	s.saveStatsLocked()
}

// RecordGameResult 记录一整场对局结果（对局结束时调用）
// 支持两种签名以兼容：
//   RecordGameResult(friendship, won)  —— 来自对局内分析模块
//   RecordGameResult(goldDelta, friendship, won) —— 来自终局事件
func (s *SessionStats) RecordGameResult(a int, b interface{}, c ...bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	switch v := b.(type) {
	case int:
		// 3 参数形式：gold, friendship, won
		s.GoldDelta += a
		s.FriendshipGained += v
		won := false
		if len(c) > 0 {
			won = c[0]
		}
		if won {
			s.GamesWon++
		}
	case bool:
		// 2 参数形式：friendship, won
		s.FriendshipGained += a
		if v {
			s.GamesWon++
		}
	}
	s.GamesPlayed++
	s.LastUpdateTime = time.Now()
	s.appendSnapshotLocked()
	s.saveStatsLocked()
}

// RecordMatchSummary 在单把整场结算时在单把锁/单次快照/单次落盘内原子更新场次胜负、金币、好感、点数差与段位点。
func (s *SessionStats) RecordMatchSummary(goldDelta, friendship, scoreDelta, gradingDelta int, won bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.GoldDelta += goldDelta
	s.FriendshipGained += friendship
	s.ScoreDelta += scoreDelta
	s.GradingDelta += gradingDelta
	s.GamesPlayed++
	if won {
		s.GamesWon++
	}
	s.LastUpdateTime = time.Now()
	s.appendSnapshotLocked()
	s.saveStatsLocked()
}

// AddScoreDelta 记录点数差（对局分数维度，与金币分离）
func (s *SessionStats) AddScoreDelta(v int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ScoreDelta += v
	s.LastUpdateTime = time.Now()
	s.appendSnapshotLocked()
	s.saveStatsLocked()
}

// AddGradingDelta 记录段位点（段位场战果维度，v3.38；0 值不写盘避免
// 人机房每场空转快照）
func (s *SessionStats) AddGradingDelta(v int) {
	if v == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.GradingDelta += v
	s.LastUpdateTime = time.Now()
	s.appendSnapshotLocked()
	s.saveStatsLocked()
}

// AddFriendship 单独记录好感度变化（例如 NotifyGameFinishReward）
func (s *SessionStats) AddFriendship(v int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.FriendshipGained += v
	s.LastUpdateTime = time.Now()
	s.appendSnapshotLocked()
	s.saveStatsLocked()
}

// ToResponse 生成带格式化字段的响应体
func (s *SessionStats) ToResponse() *SessionStatsResponse {
	s.mu.RLock()
	defer s.mu.RUnlock()

	elapsed := time.Since(s.StartTime)
	hours := int(elapsed.Hours())
	minutes := int(elapsed.Minutes()) % 60
	runningTime := fmt.Sprintf("%dh%dm", hours, minutes)

	winRate := 0.0
	if s.RoundsPlayed > 0 {
		winRate = float64(s.RoundsWon) / float64(s.RoundsPlayed) * 100
	}
	goldPerGame := 0.0
	if s.GamesPlayed > 0 {
		goldPerGame = float64(s.GoldDelta) / float64(s.GamesPlayed)
	}
	friendPerGame := 0.0
	if s.GamesPlayed > 0 {
		friendPerGame = float64(s.FriendshipGained) / float64(s.GamesPlayed)
	}

	// 显式拷贝数据字段（避免复制互斥锁）
	// v3.29 修复：漏拷 ScoreDelta —— v3.27 新增该维度时未跟上，API/面板
	// 返回的 score_delta 恒为 0（单测 TestStatsPersistRoundtrip 抓出）
	statsCopy := &SessionStats{
		GoldDelta:        s.GoldDelta,
		FriendshipGained: s.FriendshipGained,
		GamesPlayed:      s.GamesPlayed,
		GamesWon:         s.GamesWon,
		ScoreDelta:       s.ScoreDelta,
		GradingDelta:     s.GradingDelta,
		RoundsPlayed:     s.RoundsPlayed,
		RoundsWon:        s.RoundsWon,
		StartTime:        s.StartTime,
		LastUpdateTime:   s.LastUpdateTime,
		ClearedAt:        s.ClearedAt,
	}
	return &SessionStatsResponse{
		SessionStats:  statsCopy,
		RunningTime:   runningTime,
		WinRate:       winRate,
		GoldPerGame:   goldPerGame,
		FriendPerGame: friendPerGame,
	}
}
