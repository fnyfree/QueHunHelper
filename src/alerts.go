package main

// alerts.go
// 外部告警出口：无人值守挂机出事（封禁暂停/浏览器重启/恢复失败/磁盘写满/
// 监管者 panic/长时间无帧）时推送到 config.json notify.webhook。
// 支持 Bark / Server酱 / 通用 JSON POST（按 URL 特征自适应）；
// 未配置 webhook 时仅本地留痕（环形缓冲 + 控制台）。
// 每类事件限频 1 条/分钟，异步发送不阻塞调用方。

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/fatih/color"
)

type alertEvent struct {
	Time    time.Time `json:"time"`
	Type    string    `json:"type"`
	Message string    `json:"message"`
}

const (
	maxAlertRing     = 100
	alertRateLimit   = time.Minute
	alertHTTPTimeout = 8 * time.Second
)

var alerts = struct {
	mu   sync.Mutex
	ring []alertEvent
	last map[string]time.Time // 同类型事件最近一次发出时刻（限频）
}{last: map[string]time.Time{}}

// raiseAlert 发出告警：限频（同类型 1 条/分钟）→ 留痕 → 异步推送 webhook
func raiseAlert(typ, msg string) {
	now := time.Now()
	alerts.mu.Lock()
	if t, ok := alerts.last[typ]; ok && now.Sub(t) < alertRateLimit {
		alerts.mu.Unlock()
		return
	}
	alerts.last[typ] = now
	alerts.ring = append(alerts.ring, alertEvent{Time: now, Type: typ, Message: msg})
	if len(alerts.ring) > maxAlertRing {
		alerts.ring = alerts.ring[len(alerts.ring)-maxAlertRing:]
	}
	alerts.mu.Unlock()

	color.HiRed("[告警] %s: %s", typ, msg)

	if wh := strings.TrimSpace(gameConf.getNotifyWebhook()); wh != "" {
		go func() {
			// 告警路径的任何 panic 不得杀进程——出事的时刻恰恰最需要告警
			defer func() {
				if r := recover(); r != nil {
					color.HiYellow("[告警] webhook 推送 goroutine panic: %v", r)
				}
			}()
			postAlertWebhook(wh, typ, msg)
		}()
	}
}

// alertRing 最近告警副本（管理端点 /alerts）
func alertRing() []alertEvent {
	alerts.mu.Lock()
	defer alerts.mu.Unlock()
	out := make([]alertEvent, len(alerts.ring))
	copy(out, alerts.ring)
	return out
}

func redactWebhookURL(wh string) string {
	u, err := url.Parse(wh)
	if err != nil {
		return "<invalid-url>"
	}
	u.User = nil
	u.RawQuery = ""
	u.Fragment = ""
	if u.Path != "" && u.Path != "/" {
		u.Path = "/***"
	}
	return u.String()
}

// postAlertWebhook 按 URL 特征选择推送格式（在独立 goroutine 中运行，
// 失败只打日志，绝不影响主流程）
func postAlertWebhook(wh, typ, msg string) {
	title := "雀魂挂机[" + typ + "]"
	client := &http.Client{Timeout: alertHTTPTimeout}
	redacted := redactWebhookURL(wh)

	var req *http.Request
	// webhook URL 非法（如含空格）时 NewRequest 返回 nil req——
	// 绝不能把 nil 交给 client.Do（http 包内会 nil 解引用 panic），
	// 该函数历史上就运行在无 recover 的裸 goroutine 里，配置拼错即崩进程
	newReq := func(body io.Reader, contentType string) bool {
		var err error
		req, err = http.NewRequest("POST", wh, body)
		if err != nil {
			color.HiYellow("[告警] webhook URL 非法(%s)，无法推送", redacted)
			return false
		}
		req.Header.Set("Content-Type", contentType)
		return true
	}

	switch {
	case strings.Contains(wh, "bark"):
		// Bark: POST https://api.day.app/<key>  {"title","body","group"}
		payload, _ := json.Marshal(map[string]string{"title": title, "body": msg, "group": "quehun"})
		if !newReq(bytes.NewReader(payload), "application/json; charset=utf-8") {
			return
		}
	case strings.Contains(wh, "ftqq.com") || strings.Contains(wh, "sctapi"):
		// Server酱: POST https://sctapi.ftqq.com/<key>.send  表单 title/desp
		form := url.Values{"title": {title}, "desp": {msg}}
		if !newReq(strings.NewReader(form.Encode()), "application/x-www-form-urlencoded") {
			return
		}
	default:
		// 通用 JSON POST: {"title","type","message","time"}
		payload, _ := json.Marshal(map[string]string{
			"title": title, "type": typ, "message": msg,
			"time": time.Now().Format(time.RFC3339),
		})
		if !newReq(bytes.NewReader(payload), "application/json; charset=utf-8") {
			return
		}
	}

	resp, err := client.Do(req)
	if err != nil {
		detail := err.Error()
		if uerr, ok := err.(*url.Error); ok && uerr.Err != nil {
			detail = uerr.Err.Error()
		}
		color.HiYellow("[告警] webhook(%s) 发送失败: %s", redacted, detail)
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	resp.Body.Close()
	if resp.StatusCode >= 300 {
		color.HiYellow("[告警] webhook(%s) 响应异常: HTTP %d", redacted, resp.StatusCode)
	}
}

// alertCountLastHour 供 /guidance/status 与悬浮面板的简要计数
func alertCountLastHour() int {
	cutoff := time.Now().Add(-time.Hour)
	alerts.mu.Lock()
	defer alerts.mu.Unlock()
	n := 0
	for _, a := range alerts.ring {
		if a.Time.After(cutoff) {
			n++
		}
	}
	return n
}

// clearAlerts 清空历史告警环形列表与限频记录
func clearAlerts() {
	alerts.mu.Lock()
	alerts.ring = nil
	alerts.last = map[string]time.Time{}
	alerts.mu.Unlock()
}

// ─── 每日运行日报（v3.30）────────────────────────────────────────────────────
// webhook 已配置时每 24h 直推一条摘要（不进告警环——心跳不是告警）：
// 挂机从"没消息=不知道死活"变成"每天一条心跳"。未配置 webhook 完全静默。
// 首条在启动后 1 分钟发出（即时心跳），内容为累计值 + 自上一份日报的增量。

func dailyReportLoop() {
	var prev struct{ games, gold int }
	hasPrev := false
	time.Sleep(1 * time.Minute)
	for {
		func() {
			defer func() {
				if r := recover(); r != nil {
					color.HiYellow("[日报] 生成/推送异常: %v", r)
				}
			}()
			enforceLogBudget("log", 14*24*time.Hour, 30)
			if wh := strings.TrimSpace(gameConf.getNotifyWebhook()); wh != "" {
				sr := globalStats.ToResponse()
				alerts.mu.Lock()
				n24 := 0
				cutoff := time.Now().Add(-24 * time.Hour)
				for _, a := range alerts.ring {
					if a.Time.After(cutoff) {
						n24++
					}
				}
				alerts.mu.Unlock()
				line := fmt.Sprintf("累计 %d 场/%d 小局，金币 %+d，点数 %+d，和牌率 %.1f%%，24h 告警 %d 条",
					sr.GamesPlayed, sr.RoundsPlayed, sr.GoldDelta, sr.ScoreDelta, sr.WinRate, n24)
				if hasPrev {
					line += fmt.Sprintf("｜自上份日报 %+d 场，金币 %+d",
						sr.GamesPlayed-prev.games, sr.GoldDelta-prev.gold)
				}
				prev.games, prev.gold = sr.GamesPlayed, sr.GoldDelta
				hasPrev = true
				postAlertWebhook(wh, "daily_report", line)
				color.HiCyan("[日报] %s", line)
			}
		}()
		time.Sleep(24 * time.Hour)
	}
}
