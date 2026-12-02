package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// RoundLedgerItem 单小局得失分记录
type RoundLedgerItem struct {
	Time       string `json:"time"`        // 如 "13:21"
	Round      string `json:"round"`       // 如 "东3局1本"
	Outcome    string `json:"outcome"`     // 如 "自家自摸" / "自家荣和" / "自家放铳" / "他家自摸" / "流局听牌"
	PointDelta int    `json:"point_delta"` // 本小局点数变化（如 +9100 / -2700 / 0）
	CurScore   int    `json:"cur_score"`   // 本小局后自家当前点数（如 47100）
}

// MatchLedgerItem 单场完整对局结算记录（含名次、素点、段位分增减、铜币增减）
type MatchLedgerItem struct {
	Time         string `json:"time"`          // 如 "12:55"
	Room         string `json:"room"`          // 如 "金之间·四人东" / "玉之间·四人东"
	Rank         int    `json:"rank"`          // 1..4 位
	FinalScore   int    `json:"final_score"`   // 终局素点（如 34700）
	ScoreDelta   int    `json:"score_delta"`   // 精算点（如 +24700 / -1700）
	GradingDelta int    `json:"grading_delta"` // 段位分变化（如 +80 / -1）
	GoldDelta    int    `json:"gold_delta"`    // 铜币结算变化（如 +4940 / -170）
}

// SubtotalStats 可随时在悬浮窗一键清零的「本次小计」
type SubtotalStats struct {
	GamesPlayed  int    `json:"games_played"`
	Ranks        [4]int `json:"ranks"`         // 1位/2位/3位/4位 场数
	RoundsPlayed int    `json:"rounds_played"` // 小局数
	RoundsWon    int    `json:"rounds_won"`    // 和牌小局数
	GoldDelta    int    `json:"gold_delta"`    // 小计铜币净变化
	GradingDelta int    `json:"grading_delta"` // 小计段位分净变化
	ScoreDelta   int    `json:"score_delta"`   // 小计精算点数净变化
	ResetAt      string `json:"reset_at"`      // 最近清零时刻（如 "13:20"）
}

var (
	ledgerMu          sync.RWMutex
	roundLedger       []RoundLedgerItem
	matchLedger       []MatchLedgerItem
	subtotalStats     SubtotalStats
	currentRoomModeID int
	lastRoundBanner   string
)

func roomModeIDToZH(modeID int) string {
	switch modeID {
	case 2:
		return "铜之间·四人东"
	case 3:
		return "铜之间·四人南"
	case 5:
		return "银之间·四人东"
	case 6:
		return "银之间·四人南"
	case 8:
		return "金之间·四人东"
	case 9:
		return "金之间·四人南"
	case 11:
		return "玉之间·四人东"
	case 12:
		return "玉之间·四人南"
	case 15:
		return "王座·四人东"
	case 16:
		return "王座·四人南"
	case 17:
		return "铜之间·三人东"
	case 18:
		return "铜之间·三人南"
	case 19:
		return "银之间·三人东"
	case 20:
		return "银之间·三人南"
	case 21:
		return "金之间·三人东"
	case 22:
		return "金之间·三人南"
	case 23:
		return "玉之间·三人东"
	case 24:
		return "玉之间·三人南"
	case 25:
		return "王座·三人东"
	case 26:
		return "王座·三人南"
	default:
		if modeID >= 40 && modeID <= 49 {
			return "活动场"
		}
		return "友人/段位场"
	}
}

func setCurrentRoomModeID(modeID int) {
	ledgerMu.Lock()
	currentRoomModeID = modeID
	ledgerMu.Unlock()
}

// getCurrentRoomModeID 当前对局的 startUnifiedMatch mode id（authGame 时记录；
// 段位场 2~26、活动场 40~49——见 roomModeIDToZH）
func getCurrentRoomModeID() int {
	ledgerMu.RLock()
	defer ledgerMu.RUnlock()
	return currentRoomModeID
}

func getCurrentRoomName() string {
	ledgerMu.RLock()
	defer ledgerMu.RUnlock()
	return roomModeIDToZH(currentRoomModeID)
}

func formatRoundShortZH(roundNumber, benNumber int) string {
	if roundNumber < 0 {
		roundNumber = 0
	}
	if benNumber < 0 {
		benNumber = 0
	}
	winds := []string{"东", "南", "西", "北"}
	w := winds[(roundNumber/4)%4]
	return fmt.Sprintf("%s%d局%d本", w, roundNumber%4+1, benNumber)
}

func recordRoundLedger(ts time.Time, roundStr, outcome string, pointDelta, curScore int, won bool) {
	if ts.IsZero() {
		ts = time.Now()
	}
	item := RoundLedgerItem{
		Time:       ts.Format("15:04"),
		Round:      roundStr,
		Outcome:    outcome,
		PointDelta: pointDelta,
		CurScore:   curScore,
	}
	ledgerMu.Lock()
	roundLedger = append(roundLedger, item)
	if len(roundLedger) > 50 {
		roundLedger = roundLedger[len(roundLedger)-50:]
	}
	subtotalStats.RoundsPlayed++
	if won {
		subtotalStats.RoundsWon++
	}
	sign := "+"
	if pointDelta < 0 {
		sign = ""
	}
	lastRoundBanner = fmt.Sprintf("上局(%s): %s %s%d点 → 当前 %d点", roundStr, outcome, sign, pointDelta, curScore)
	ledgerMu.Unlock()
}

func recordMatchLedger(ts time.Time, room string, rank, finalScore, scoreDelta, gradingDelta, goldDelta int) {
	if ts.IsZero() {
		ts = time.Now()
	}
	if room == "" {
		room = getCurrentRoomName()
	}
	item := MatchLedgerItem{
		Time:         ts.Format("15:04"),
		Room:         room,
		Rank:         rank,
		FinalScore:   finalScore,
		ScoreDelta:   scoreDelta,
		GradingDelta: gradingDelta,
		GoldDelta:    goldDelta,
	}
	ledgerMu.Lock()
	matchLedger = append(matchLedger, item)
	if len(matchLedger) > 30 {
		matchLedger = matchLedger[len(matchLedger)-30:]
	}
	subtotalStats.GamesPlayed++
	if rank >= 1 && rank <= 4 {
		subtotalStats.Ranks[rank-1]++
	}
	subtotalStats.ScoreDelta += scoreDelta
	subtotalStats.GradingDelta += gradingDelta
	subtotalStats.GoldDelta += goldDelta
	ledgerMu.Unlock()
}

// resetSubtotalStats 一键清零「本次小计」（保留历史记录列表供查阅）
func resetSubtotalStats() {
	ledgerMu.Lock()
	subtotalStats = SubtotalStats{
		ResetAt: time.Now().Format("15:04"),
	}
	ledgerMu.Unlock()
}

// clearAllLedgerHistory 一键清空战绩记录列表与本次小计
func clearAllLedgerHistory() {
	ledgerMu.Lock()
	roundLedger = nil
	matchLedger = nil
	lastRoundBanner = ""
	subtotalStats = SubtotalStats{
		ResetAt: time.Now().Format("15:04"),
	}
	ledgerMu.Unlock()
}

// getLedgerSnapshot 供 HUD 面板读取的小计与历史战绩快照（倒序返回，最新在前）
func getLedgerSnapshot() (SubtotalStats, []MatchLedgerItem, []RoundLedgerItem, string) {
	ledgerMu.RLock()
	defer ledgerMu.RUnlock()

	sub := subtotalStats
	matches := make([]MatchLedgerItem, len(matchLedger))
	for i := range matchLedger {
		matches[i] = matchLedger[len(matchLedger)-1-i]
	}
	rounds := make([]RoundLedgerItem, len(roundLedger))
	for i := range roundLedger {
		rounds[i] = roundLedger[len(roundLedger)-1-i]
	}
	return sub, matches, rounds, lastRoundBanner
}

func getLedgerResponse() map[string]interface{} {
	sub, matches, rounds, banner := getLedgerSnapshot()
	return map[string]interface{}{
		"subtotal":          sub,
		"match_ledger":      matches,
		"round_ledger":      rounds,
		"last_round_banner": banner,
		"hud":               getLatestHUD(),
	}
}

// extractAndRecordRoundOutcome 从 ActionHule / ActionNoTile 原始 JSON 提取本小局得失点并写入账本
func extractAndRecordRoundOutcome(name string, jsonBytes []byte, selfSeat, roundNumber, benNumber int, ts time.Time) (won bool) {
	if selfSeat < 0 || selfSeat > 3 {
		selfSeat = 0
	}
	roundStr := formatRoundShortZH(roundNumber, benNumber)

	if name == "lq.ActionHule" {
		var hu struct {
			Hules []struct {
				Seat int  `json:"seat"`
				Zimo bool `json:"zimo"`
			} `json:"hules"`
			OldScores   []int `json:"old_scores"`
			DeltaScores []int `json:"delta_scores"`
			Scores      []int `json:"scores"`
		}
		if json.Unmarshal(jsonBytes, &hu) != nil || len(hu.Hules) == 0 {
			return false
		}
		ptDelta := 0
		if selfSeat < len(hu.DeltaScores) {
			ptDelta = hu.DeltaScores[selfSeat]
		}
		curScore := 25000
		if selfSeat < len(hu.Scores) {
			curScore = hu.Scores[selfSeat]
		} else if selfSeat < len(hu.OldScores) {
			curScore = hu.OldScores[selfSeat] + ptDelta
		}
		isZimo := false
		for _, h := range hu.Hules {
			if h.Seat == selfSeat {
				won = true
				isZimo = h.Zimo
				break
			}
		}
		outcome := "他家荣和"
		if won {
			if isZimo {
				outcome = "🎉 自家自摸"
			} else {
				outcome = "🎉 自家荣和"
			}
		} else if ptDelta < 0 {
			if hu.Hules[0].Zimo {
				outcome = "他家自摸"
			} else {
				outcome = "💥 自家放铳"
			}
		}
		recordRoundLedger(ts, roundStr, outcome, ptDelta, curScore, won)
		return won
	}

	if name == "lq.ActionNoTile" || name == "lq.ActionLiuJu" {
		var nt struct {
			Scores []struct {
				OldScores   []int `json:"old_scores"`
				DeltaScores []int `json:"delta_scores"`
			} `json:"scores"`
		}
		ptDelta := 0
		curScore := 25000
		if snapScore := getRoundSnapshot().Scores[0]; snapScore > 0 {
			curScore = snapScore
		}
		if json.Unmarshal(jsonBytes, &nt) == nil && len(nt.Scores) > 0 {
			s0 := nt.Scores[0]
			if selfSeat >= 0 && selfSeat < len(s0.DeltaScores) {
				ptDelta = s0.DeltaScores[selfSeat]
			}
			if selfSeat >= 0 && selfSeat < len(s0.OldScores) {
				curScore = s0.OldScores[selfSeat] + ptDelta
			}
		}
		outcome := "荒牌流局"
		if name == "lq.ActionLiuJu" {
			outcome = "中途流局"
		} else if ptDelta > 0 {
			outcome = "流局听牌"
		} else if ptDelta < 0 {
			outcome = "流局未听"
		}
		recordRoundLedger(ts, roundStr, outcome, ptDelta, curScore, false)
	}
	return false
}

// backfillLedgerFromRecentLogs 启动时扫描今日 gamedata 日志，自动回填今日已打场次与小局收支明细
func backfillLedgerFromRecentLogs() {
	entries, err := os.ReadDir("log")
	if err != nil {
		return
	}
	var paths []string
	todayPrefix := "gamedata-" + time.Now().Format("20060102")
	for _, e := range entries {
		name := e.Name()
		if !e.IsDir() && strings.HasPrefix(name, todayPrefix) && !strings.HasPrefix(name, "gamedata-console-") && strings.HasSuffix(name, ".log") {
			paths = append(paths, filepath.Join("log", name))
		}
	}
	sort.Strings(paths)

	seenMatchTimes := map[string]bool{}
	seenRoundTimes := map[string]bool{}
	clearedAt := getStatsClearedAt()
	accountID := gameConf.getActiveMajsoulAccountID()
	if accountID < 0 {
		accountID = 0
	}

	selfSeat := 0
	roundNum := 0
	benNum := 0
	modeID := 0

	for _, p := range paths {
		raw, err := os.ReadFile(p)
		if err != nil || len(raw) < 200 {
			continue
		}
		for _, line := range strings.Split(string(raw), "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			var entry struct {
				Time    string `json:"time"`
				Message string `json:"message"`
			}
			if json.Unmarshal([]byte(line), &entry) != nil || !strings.HasPrefix(entry.Message, "{") {
				continue
			}
			ts, _ := time.Parse(time.RFC3339Nano, entry.Time)
			if !clearedAt.IsZero() && !ts.After(clearedAt) {
				continue
			}
			msg := entry.Message

			if strings.Contains(msg, `"account_id":`) && strings.Contains(msg, `"account":`) {
				var al struct {
					AccountID int `json:"account_id"`
				}
				if json.Unmarshal([]byte(msg), &al) == nil && al.AccountID > 0 {
					accountID = al.AccountID
				}
			}
			if strings.Contains(msg, `"match_mode_id":`) {
				var mm struct {
					MatchModeID int `json:"match_mode_id"`
				}
				if json.Unmarshal([]byte(msg), &mm) == nil && mm.MatchModeID > 0 {
					modeID = mm.MatchModeID
				}
			}
			if strings.Contains(msg, `"seat_list":`) {
				var sl struct {
					SeatList   []int `json:"seat_list"`
					GameConfig *struct {
						Meta *struct {
							ModeID int `json:"mode_id"`
						} `json:"meta"`
					} `json:"game_config"`
				}
				if json.Unmarshal([]byte(msg), &sl) == nil {
					if accountID > 0 {
						for idx, aid := range sl.SeatList {
							if aid == accountID {
								selfSeat = idx
								break
							}
						}
					}
					if sl.GameConfig != nil && sl.GameConfig.Meta != nil && sl.GameConfig.Meta.ModeID > 0 {
						modeID = sl.GameConfig.Meta.ModeID
					} else {
						modeID = 0
					}
				}
			}
			if strings.Contains(msg, `"tiles":`) && strings.Contains(msg, `"chang":`) {
				var nr struct {
					Chang int `json:"chang"`
					Ju    int `json:"ju"`
					Ben   int `json:"ben"`
				}
				if json.Unmarshal([]byte(msg), &nr) == nil {
					roundNum = nr.Chang*4 + nr.Ju
					benNum = nr.Ben
				}
			}
			if strings.Contains(msg, `"left_tile_count":`) && strings.Contains(msg, `"tile":`) && !strings.Contains(msg, `"is_liqi":`) {
				var dt struct {
					Seat *int   `json:"seat"`
					Tile string `json:"tile"`
				}
				if json.Unmarshal([]byte(msg), &dt) == nil && dt.Seat != nil && dt.Tile != "" {
					selfSeat = *dt.Seat
				}
			}
			if strings.Contains(msg, `"hules":`) {
				key := ts.Format("15:04:05")
				if !seenRoundTimes[key] {
					seenRoundTimes[key] = true
					extractAndRecordRoundOutcome("lq.ActionHule", []byte(msg), selfSeat, roundNum, benNum, ts)
				}
			} else if strings.Contains(msg, `"old_scores":`) && strings.Contains(msg, `"players":`) {
				key := ts.Format("15:04:05")
				if !seenRoundTimes[key] {
					seenRoundTimes[key] = true
					extractAndRecordRoundOutcome("lq.ActionNoTile", []byte(msg), selfSeat, roundNum, benNum, ts)
				}
			}
			if strings.Contains(msg, `"total_point":`) && strings.Contains(msg, `"players":`) {
				key := ts.Format("15:04")
				if seenMatchTimes[key] {
					continue
				}
				var ge majsoulMessage
				if json.Unmarshal([]byte(msg), &ge) == nil {
					var res *majsoulGameEndResult
					if ge.GameEndResult != nil {
						res = ge.GameEndResult
					} else if ge.NotifyGameEndResult != nil {
						res = ge.NotifyGameEndResult.Result
					} else if ge.RawGameEndResult != nil {
						res = ge.RawGameEndResult
					}
					if res != nil && len(res.Players) > 0 {
						seenMatchTimes[key] = true
						startPt := 25000
						if len(res.Players) == 3 {
							startPt = 35000
						}
						for idx, pl := range res.Players {
							if pl.Seat == selfSeat {
								finalPt := pl.PartPoint1
								if finalPt == 0 && pl.TotalPoint != 0 {
									finalPt = startPt + pl.TotalPoint
								}
								recordMatchLedger(ts, roomModeIDToZH(modeID), calcGameEndPlayerRank(res, idx), finalPt, pl.TotalPoint, pl.GradingScore, pl.Gold)
								break
							}
						}
					}
				}
			}
		}
	}
}
