package main

import (
	"bufio"
	_ "embed"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fnyfree/QueHunHelper/engine"
	"github.com/fatih/color"
	"github.com/labstack/echo/v4"
)

// RuntimeConfig 可在管理面板热调整的运行时参数
type RuntimeConfig struct {
	mu sync.RWMutex

	SimilarityThreshold float64 `json:"similarity_threshold"`
	ClaudeTimeoutSec    int     `json:"claude_timeout_sec"`
	BotPaused           bool    `json:"bot_paused"`
	DebugLog            bool    `json:"debug_log"`
	PopupCheckMs        int     `json:"popup_check_ms"`

	EnginesEnabled *bool `json:"engines_enabled"`
}

var rtCfg = &RuntimeConfig{
	SimilarityThreshold: 0.90,
	ClaudeTimeoutSec:    30,
	BotPaused:           true,
	DebugLog:            false,
	PopupCheckMs:        800,
}

func (c *RuntimeConfig) Get() RuntimeConfig {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return RuntimeConfig{
		SimilarityThreshold: c.SimilarityThreshold,
		ClaudeTimeoutSec:    c.ClaudeTimeoutSec,
		BotPaused:           c.BotPaused,
		DebugLog:            c.DebugLog,
		PopupCheckMs:        c.PopupCheckMs,
		EnginesEnabled:      c.EnginesEnabled,
	}
}

func enginesEffectiveEnabled() bool {
	rtCfg.mu.RLock()
	if rtCfg.EnginesEnabled != nil {
		v := *rtCfg.EnginesEnabled
		rtCfg.mu.RUnlock()
		return v
	}
	rtCfg.mu.RUnlock()
	return gameConf.getEnginesConfig().Enabled
}

func (h *mjHandler) alertsList(c echo.Context) error {
	return c.JSON(http.StatusOK, map[string]interface{}{
		"alerts":          alertRing(),
		"count_last_hour": alertCountLastHour(),
	})
}

func (h *mjHandler) guidanceStatus(c echo.Context) error {
	last := atomic.LoadInt64(&lastGameFrameAt)
	lastStr := ""
	if last > 0 {
		lastStr = time.Since(time.UnixMilli(last)).Round(time.Second).String()
	}
	doing, nextStep := panelDoingNext()
	snap := getRoundSnapshot()
	sum := getDecisionDeliverySummary()
	return c.JSON(http.StatusOK, map[string]interface{}{
		"guidance_only":       guidanceOnlyMode,
		"passive_only":        true,
		"in_match":            inMatch(),
		"last_game_frame_ago": lastStr,
		"last_act":            doing,
		"doing":               doing,
		"next":                nextStep,
		"bot_paused":          true,
		"alerts_last_hour":    alertCountLastHour(),
		"round_snapshot":      snap,
		"delivery_summary":    sum,
	})
}

func (h *mjHandler) adminPage(c echo.Context) error {
	return c.HTML(http.StatusOK, adminHTML)
}

func (h *mjHandler) adminGetConfig(c echo.Context) error {
	cfg := rtCfg.Get()
	return c.JSON(http.StatusOK, map[string]interface{}{
		"guidance_only":        guidanceOnlyMode,
		"passive_only":         true,
		"version":              version,
		"similarity_threshold": cfg.SimilarityThreshold,
		"claude_timeout_sec":   cfg.ClaudeTimeoutSec,
		"bot_paused":           true,
		"debug_log":            cfg.DebugLog,
		"popup_check_ms":       cfg.PopupCheckMs,
		"engines_enabled":      enginesEffectiveEnabled(),
	})
}

func (h *mjHandler) adminSetConfig(c echo.Context) error {
	body := struct {
		SimilarityThreshold *float64 `json:"similarity_threshold"`
		ClaudeTimeoutSec    *int     `json:"claude_timeout_sec"`
		BotPaused           *bool    `json:"bot_paused"`
		DebugLog            *bool    `json:"debug_log"`
		PopupCheckMs        *int     `json:"popup_check_ms"`
		EnginesEnabled      *bool    `json:"engines_enabled"`
		SpeedMode           *string  `json:"speed_mode"`
	}{}
	if err := c.Bind(&body); err != nil {
		return c.String(http.StatusBadRequest, err.Error())
	}

	if body.BotPaused != nil && !*body.BotPaused {
		return c.JSON(http.StatusForbidden, map[string]string{
			"error": "不支持该配置项",
		})
	}
	if body.SpeedMode != nil {
		return c.JSON(http.StatusForbidden, map[string]string{
			"error": "不支持该配置项",
		})
	}

	rtCfg.mu.Lock()
	if body.SimilarityThreshold != nil {
		rtCfg.SimilarityThreshold = *body.SimilarityThreshold
	}
	if body.ClaudeTimeoutSec != nil {
		rtCfg.ClaudeTimeoutSec = *body.ClaudeTimeoutSec
	}
	if body.DebugLog != nil {
		rtCfg.DebugLog = *body.DebugLog
		setDebugMode(*body.DebugLog)
		fmt.Printf("[Config] debug_log → %v\n", *body.DebugLog)
	}
	if body.PopupCheckMs != nil {
		rtCfg.PopupCheckMs = *body.PopupCheckMs
	}
	if body.EnginesEnabled != nil {
		rtCfg.EnginesEnabled = body.EnginesEnabled
	}
	rtCfg.BotPaused = true
	rtCfg.mu.Unlock()
	if body.BotPaused != nil {
		setBotPausedManually(true)
	}

	enginesEnabled := enginesEffectiveEnabled()
	if body.EnginesEnabled != nil {
		pool := getEnginePool()
		if pool == nil {
			initEnginePool()
			pool = getEnginePool()
		}
		if pool != nil {
			pool.SetEnabled(enginesEnabled)
		}
		fmt.Printf("[Config] engines_enabled → %v\n", enginesEnabled)
	}

	return c.JSON(http.StatusOK, map[string]string{"status": "ok"})
}

func (h *mjHandler) adminGetHistory(c echo.Context) error {
	return c.JSON(http.StatusOK, globalStats.History())
}

func (h *mjHandler) adminGetDecisions(c echo.Context) error {
	return c.JSON(http.StatusOK, getDecisions())
}

func (h *mjHandler) adminGetDecisionsSummary(c echo.Context) error {
	return c.JSON(http.StatusOK, getDecisionDeliverySummary())
}

func (h *mjHandler) adminGetLedger(c echo.Context) error {
	return c.JSON(http.StatusOK, getLedgerResponse())
}

func (h *mjHandler) adminClearHistory(c echo.Context) error {
	var body struct {
		Scope string `json:"scope"`
	}
	_ = c.Bind(&body)
	scope := strings.TrimSpace(body.Scope)
	if scope == "" {
		scope = strings.TrimSpace(c.QueryParam("scope"))
	}
	if scope == "" {
		scope = "all"
	}
	switch scope {
	case "subtotal":
		resetSubtotalStats()
		color.HiCyan("[管理控制] 🧹 已清零本次小计统计")
	case "stats":
		resetGlobalStats()
		clearAllLedgerHistory()
		color.HiCyan("[管理控制] 🗑️ 已清空累计战绩、趋势图与场次/小局账本")
	case "decisions":
		clearDecisionsHistory()
		color.HiCyan("[管理控制] 🗑️ 已清空决策历史与 decisions.jsonl")
	case "alerts":
		clearAlerts()
		color.HiCyan("[管理控制] 🧹 已清空告警记录")
	case "all":
		resetGlobalStats()
		clearAllLedgerHistory()
		clearDecisionsHistory()
		clearAlerts()
		color.HiCyan("[管理控制] 🗑️ 已一键清空全部历史记录（战绩/账本/决策/告警）")
	default:
		return c.JSON(http.StatusBadRequest, map[string]string{"error": "unknown clear scope: " + scope})
	}
	go embed.pushHUDNow()
	return c.JSON(http.StatusOK, map[string]interface{}{
		"status": "ok",
		"scope":  scope,
	})
}

func (h *mjHandler) adminGetEngines(c echo.Context) error {
	pool := getEnginePool()
	if pool == nil {
		return c.JSON(http.StatusOK, map[string]interface{}{
			"enabled": false,
			"global": map[string]interface{}{
				"decisions_total": 0,
				"last_fused":      nil,
			},
			"engines": []engine.EngineStatus{},
		})
	}
	cs := pool.CommitteeStatus()
	var lastFused interface{}
	if cs.DecisionsTotal > 0 {
		lastFused = map[string]interface{}{
			"op_type": cs.LastFused.OpType,
			"tile":    cs.LastFused.Tile,
			"score":   cs.LastFused.Score,
			"engines": cs.LastEngines,
		}
	}
	return c.JSON(http.StatusOK, map[string]interface{}{
		"enabled": pool.Enabled(),
		"global": map[string]interface{}{
			"decisions_total": cs.DecisionsTotal,
			"last_fused":      lastFused,
		},
		"engines": pool.Status(),
	})
}

func (h *mjHandler) adminGetLearnStatus(c echo.Context) error {
	return c.JSON(http.StatusOK, buildLearnStatusResponse())
}

func (h *mjHandler) adminLearnAction(c echo.Context) error {
	var body struct {
		Action  string `json:"action"`
		Enabled *bool  `json:"enabled"`
	}
	if err := c.Bind(&body); err != nil {
		return c.JSON(http.StatusBadRequest, map[string]string{"error": err.Error()})
	}
	act := strings.TrimSpace(body.Action)
	switch act {
	case "toggle":
		on := !isSelfLearnEnabled()
		if body.Enabled != nil {
			on = *body.Enabled
		}
		if err := setSelfLearnEnabledPersisted(on); err != nil {
			return c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		}
		color.HiCyan("[自学习] 运行开关已切换为: %v", on)
		return c.JSON(http.StatusOK, map[string]interface{}{
			"status": "ok",
			"action": act,
			"learn":  buildLearnStatusResponse(),
		})
	case "train_logs":
		files, ep, err := trainFromGamedataLogs("log")
		if err != nil {
			return c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		}
		color.HiCyan("[自学习] 手动增量学习完成：扫描 %d 个日志，新增训练 %d 小局", files, ep)
		return c.JSON(http.StatusOK, map[string]interface{}{
			"status":         "ok",
			"action":         act,
			"files_scanned":  files,
			"episodes_added": ep,
			"learn":          buildLearnStatusResponse(),
		})
	case "reset":
		if err := ResetSelfLearnState(); err != nil {
			return c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		}
		color.HiYellow("[自学习] 模型权重与引擎倍率已重置回专家先验")
		return c.JSON(http.StatusOK, map[string]interface{}{
			"status": "ok",
			"action": act,
			"learn":  buildLearnStatusResponse(),
		})
	default:
		return c.JSON(http.StatusBadRequest, map[string]string{"error": "unknown learn action: " + act})
	}
}

func (h *mjHandler) adminGetLogs(c echo.Context) error {
	kind := strings.TrimSpace(c.QueryParam("type"))
	if kind != "console" {
		kind = "game"
	}
	fileName, lines := tailLatestLogByKind(150, kind)
	return c.JSON(http.StatusOK, map[string]interface{}{
		"type":  kind,
		"file":  fileName,
		"lines": lines,
	})
}

func tailLatestLog(n int) []string {
	_, lines := tailLatestLogByKind(n, "game")
	return lines
}

func tailLatestLogByKind(n int, kind string) (string, []string) {
	var files []string
	if kind == "console" {
		if f1, err := filepath.Glob("log/console-*.log"); err == nil {
			files = append(files, f1...)
		}
		if len(files) == 0 {
			if f2, err := filepath.Glob("log/gamedata-console-*.log"); err == nil {
				files = append(files, f2...)
			}
		}
	} else {
		if all, err := filepath.Glob("log/gamedata-*.log"); err == nil {
			for _, p := range all {
				if !strings.HasPrefix(filepath.Base(p), "gamedata-console-") {
					files = append(files, p)
				}
			}
		}
	}
	if len(files) == 0 {
		return "", []string{"no log files found"}
	}
	sort.Strings(files)
	latest := files[len(files)-1]
	if kind != "console" {
		// 对局帧日志优先挑选最近一份有实质对局内容（>=512B）的文件，避免空重启日志掩盖真实对局帧
		for i := len(files) - 1; i >= 0; i-- {
			if st, err := os.Stat(files[i]); err == nil && st.Size() >= 512 {
				latest = files[i]
				break
			}
		}
	}

	f, err := os.Open(latest)
	if err != nil {
		return filepath.Base(latest), []string{err.Error()}
	}
	defer f.Close()

	const maxTailBytes = 256 << 10
	skippedFirstPartial := false
	if fi, serr := f.Stat(); serr == nil && fi.Size() > maxTailBytes {
		if _, seekErr := f.Seek(-maxTailBytes, io.SeekEnd); seekErr == nil {
			skippedFirstPartial = true
		}
	}

	var lines []string
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 256<<10), 1024*1024)
	for scanner.Scan() {
		if skippedFirstPartial {
			skippedFirstPartial = false
			continue
		}
		lines = append(lines, scanner.Text())
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return filepath.Base(latest), lines
}

//go:embed admin.html
var adminHTML string
