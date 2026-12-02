package main

// event_handler.go
// 浏览器 NetAgent 包裹把非对局内 action 的 notify（终局结算/好感奖励/对局中止等）
// 以 {"__event": "<kind>", ...} 的 JSON 形式 POST /majsoul 上报。
// 本模块负责识别并更新统计，不进入对局分析队列。

import (
	"bytes"
	"encoding/json"
	"time"

	"github.com/fatih/color"
)

// 简单探测：首个非空白字符是 '{' 并且包含 "__event" 键名
func isEventPayload(data []byte) bool {
	b := bytes.TrimLeft(data, " \t\r\n")
	if len(b) == 0 || b[0] != '{' {
		return false
	}
	return bytes.Contains(b, []byte(`"__event"`))
}

type browserEvent struct {
	Event string          `json:"__event"`
	Name  string          `json:"__name,omitempty"`
	Raw   json.RawMessage `json:"-"`
}

func handleBrowserEvent(data []byte) {
	ev := &browserEvent{}
	if err := json.Unmarshal(data, ev); err != nil {
		return
	}
	ev.Raw = json.RawMessage(data)

	switch ev.Event {
	case "game_end_result":
		handleGameEndResult(ev.Raw)
	case "finish_reward":
		handleFinishReward(ev.Raw)
	case "game_terminate":
		color.HiYellow("[event] 对局被中止")
	case "game_start":
		color.HiGreen("[event] 新对局开始")
	default:
		if debugMode.Load() {
			color.HiBlack("[event] %s %s", ev.Event, ev.Name)
		}
	}
}

// 终局结算数据 —— 从中抽取我方得分变化
func handleGameEndResult(raw json.RawMessage) {
	if !claimGameEndHandled() {
		return
	}
	// 结构参考：{players:[{seat, total_point, part_point_1, grading_score, gold, ...}]}
	var payload struct {
		Result  *majsoulGameEndResult `json:"result"`
		Players []struct {
			Seat         int `json:"seat"`
			TotalPoint   int `json:"total_point"`
			PartPoint1   int `json:"part_point_1"`
			Gold         int `json:"gold"`
			GradingScore int `json:"grading_score"`
		} `json:"players"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return
	}
	res := payload.Result
	if res == nil || len(res.Players) == 0 {
		if len(payload.Players) == 0 {
			return
		}
		res = &majsoulGameEndResult{Players: payload.Players}
	}

	self := currentAnalysisSeat()
	startPt := 25000
	if len(res.Players) == 3 {
		startPt = 35000
	}
	ownScore, maxScore, found := 0, 0, false
	ownRank, ownFinalScore, ownGrading, ownGold := 1, startPt, 0, 0
	for idx, p := range res.Players {
		if idx == 0 || p.TotalPoint > maxScore {
			maxScore = p.TotalPoint
		}
		if p.Seat == self {
			ownScore = p.TotalPoint
			ownRank = calcGameEndPlayerRank(res, idx)
			ownFinalScore = p.PartPoint1
			if ownFinalScore == 0 && p.TotalPoint != 0 {
				ownFinalScore = startPt + p.TotalPoint
			}
			ownGrading = p.GradingScore
			ownGold = p.Gold
			found = true
		}
	}
	if found {
		recordMatchLedger(time.Now(), getCurrentRoomName(), ownRank, ownFinalScore, ownScore, ownGrading, ownGold)
	}
	won := found && ownScore >= maxScore
	globalStats.RecordMatchSummary(ownGold, 0, ownScore, ownGrading, won)
	color.HiCyan("[event] 终局结算 seat=%d rank=%d score=%+d grading=%+d gold=%d", self, ownRank, ownScore, ownGrading, ownGold)
}

// 好感奖励
func handleFinishReward(raw json.RawMessage) {
	var payload struct {
		ModNum  int `json:"mod_num"`
		AddNum  int `json:"add_num"`
		Rewards []struct {
			Type  int `json:"type"`
			Count int `json:"count"`
		} `json:"rewards"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return
	}
	friend := payload.AddNum
	if friend == 0 {
		for _, r := range payload.Rewards {
			friend += r.Count
		}
	}
	if friend > 0 {
		globalStats.AddFriendship(friend)
		color.HiMagenta("[event] 好感 +%d", friend)
	}
}
