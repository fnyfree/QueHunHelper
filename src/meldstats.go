package main

// meldstats.go
// 鸣牌分析（v3.38）：流式解析 decisions.jsonl，输出鸣牌接受率与 pass 拒绝
// 原因分布。ROADMAP v3.34 约定「先拿一周数据再决定是否放宽守卫」——本工具
// 让拍板有数可依。只读，不改任何决策逻辑。
//
// 口径说明：
//   - 双源去重：同一决策会以 server（决策）+ protocol（执行确认）两条落盘
//     （相隔 1~4s、delay_ms 相同），按「动作指纹 + 15s 时间窗」去重
//   - meld_offers = 鸣牌类执行（chi/pon/gang*）+ pass（拒绝）——即真正进入
//     鸣牌决策的样本；discard 不计入（切牌永远执行，不是邀请）
//   - acceptance_rate = 执行 / (执行 + pass)

import (
	"bufio"
	"encoding/json"
	"net/http"
	"os"
	"sort"
	"strconv"
	"time"

	"github.com/labstack/echo/v4"
)

// meldStatsLine decisions.jsonl 的只读宽松解析（不耦合 AutoAction 结构，
// 字段增删不影响本工具）
type meldStatsLine struct {
	Time       string `json:"time"`
	DecisionID int64  `json:"decision_id"`
	HintOnly   bool   `json:"hint_only"`
	Action     struct {
		ActionType string `json:"action_type"`
		Tile       string `json:"tile"`
		PassReason string `json:"pass_reason"`
		DelayMs    int    `json:"delay_ms"`
	} `json:"action"`
}

type meldReasonCount struct {
	Reason string `json:"reason"`
	Count  int    `json:"count"`
}

type meldStatsResponse struct {
	Since          string           `json:"since"`
	Until          string           `json:"until"`
	TotalDecisions int              `json:"total_decisions"`
	Discards       int              `json:"discards"`
	Pass           int              `json:"pass"`
	PassReasons    []meldReasonCount `json:"pass_reasons"`
	NoImprove      int              `json:"no_improve"`
	RiichiDefense  int              `json:"riichi_defense"`
	CandsRejected  int              `json:"cands_rejected"`
	Chi            int              `json:"chi"`
	Pon            int              `json:"pon"`
	MeldExecuted   int              `json:"meld_executed"`
	Riichi         int              `json:"riichi"`
	Ron            int              `json:"ron"`
	MeldOffers     int              `json:"meld_offers"`
	AcceptanceRate float64          `json:"acceptance_rate"`
}

// computeMeldStats 解析 decisions.jsonl(.1) 聚合鸣牌统计（文件缺失/损坏行跳过）
func computeMeldStats() meldStatsResponse {
	flushDecisionsDisk()
	var resp meldStatsResponse

	const timeLayout = "2006-01-02T15:04:05.000"
	// 双源去重：优先 decision_id，其次动作指纹 + 15s 非负时间窗
	seenID := map[int64]bool{}
	lastSeen := map[string]time.Time{}
	reasons := map[string]int{}

	scanFile := func(path string) {
		f, err := os.Open(path)
		if err != nil {
			return
		}
		defer f.Close()

		scanner := bufio.NewScanner(f)
		scanner.Buffer(make([]byte, 64<<10), 1<<20)
		for scanner.Scan() {
			var ln meldStatsLine
			if json.Unmarshal(scanner.Bytes(), &ln) != nil || ln.Action.ActionType == "" {
				continue
			}
			if ln.HintOnly {
				continue
			}
			t, err := time.Parse(timeLayout, ln.Time)
			if err != nil {
				continue
			}
			if ln.DecisionID > 0 {
				if seenID[ln.DecisionID] {
					continue
				}
				seenID[ln.DecisionID] = true
			} else {
				key := ln.Action.ActionType + "|" + ln.Action.Tile + "|" + ln.Action.PassReason + "|" + strconv.Itoa(ln.Action.DelayMs)
				if last, ok := lastSeen[key]; ok {
					dt := t.Sub(last)
					if dt >= 0 && dt <= 15*time.Second {
						// 同一决策的第二条落盘（server/protocol 双源），跳过
						continue
					}
				}
				lastSeen[key] = t
			}

			if resp.Since == "" {
				resp.Since = ln.Time
			}
			resp.Until = ln.Time
			resp.TotalDecisions++

			switch ln.Action.ActionType {
			case "discard":
				resp.Discards++
			case "pass":
				resp.Pass++
				if ln.Action.PassReason != "" {
					reasons[ln.Action.PassReason]++
				}
				switch {
				case ln.Action.PassReason == "no-improve":
					resp.NoImprove++
				case ln.Action.PassReason == "riichi-defense":
					resp.RiichiDefense++
				case len(ln.Action.PassReason) > len("cands-rejected") && ln.Action.PassReason[:len("cands-rejected")] == "cands-rejected":
					resp.CandsRejected++
				}
			case "chi":
				resp.Chi++
				resp.MeldExecuted++
			case "pon":
				resp.Pon++
				resp.MeldExecuted++
			case "kan", "minkan":
				// 仅统计大明杠等他家牌鸣牌邀请执行（暗杠/加杠属自家摸牌回合动作）
				resp.MeldExecuted++
			case "riichi":
				resp.Riichi++
			case "ron", "tsumo":
				resp.Ron++
			}
		}
	}

	scanFile(decisionsFile + ".1")
	scanFile(decisionsFile)

	resp.MeldOffers = resp.MeldExecuted + resp.Pass
	if resp.MeldOffers > 0 {
		resp.AcceptanceRate = float64(resp.MeldExecuted) / float64(resp.MeldOffers) * 100
	}
	for r, c := range reasons {
		resp.PassReasons = append(resp.PassReasons, meldReasonCount{Reason: r, Count: c})
	}
	sort.Slice(resp.PassReasons, func(i, j int) bool {
		return resp.PassReasons[i].Count > resp.PassReasons[j].Count
	})
	return resp
}

// adminMeldStats GET /admin/meldstats（只读分析端点，v3.38）
func (h *mjHandler) adminMeldStats(c echo.Context) error {
	return c.JSON(http.StatusOK, computeMeldStats())
}
