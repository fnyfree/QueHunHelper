package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"
)

func TestGuidanceOnlyCannotUnpause(t *testing.T) {
	oldCfg := configFile
	configFile = filepath.Join(t.TempDir(), "config.json")
	defer func() {
		configFile = oldCfg
		loadConfigFromFile()
	}()

	setBotPausedManually(false)
	if !isBotPaused() {
		t.Fatal("setBotPausedManually(false) must not unpause in guidance-only mode")
	}
	setBotPausedAuto(false)
	if !isBotPaused() {
		t.Fatal("setBotPausedAuto(false) must not unpause in guidance-only mode")
	}

	if err := os.WriteFile(configFile, []byte(`{"bot_paused_manually":false}`), 0o600); err != nil {
		t.Fatal(err)
	}
	loadConfigFromFile()
	if !gameConf.BotPausedManually || !gameConf.getPersistedBotPaused() || !isBotPaused() {
		t.Fatalf("loadConfigFromFile must force BotPausedManually=true: conf=%v persisted=%v paused=%v",
			gameConf.BotPausedManually, gameConf.getPersistedBotPaused(), isBotPaused())
	}

	e := echo.New()
	hh := &mjHandler{}
	req := httptest.NewRequest(http.MethodPost, "/admin/config", strings.NewReader(`{"bot_paused":false}`))
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	rec := httptest.NewRecorder()
	c := e.NewContext(req, rec)
	if err := hh.adminSetConfig(c); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusForbidden {
		t.Fatalf("POST /admin/config bot_paused=false want 403, got %d (%s)", rec.Code, rec.Body.String())
	}
	if !isBotPaused() {
		t.Fatal("isBotPaused() must remain true after rejected adminSetConfig")
	}
}

func TestGuidanceOnlyEndpointsAndRemovedRoutes(t *testing.T) {
	e := echo.New()
	hh := &mjHandler{}

	// 1. GET /guidance/status
	reqStatus := httptest.NewRequest(http.MethodGet, "/guidance/status", nil)
	recStatus := httptest.NewRecorder()
	if err := hh.guidanceStatus(e.NewContext(reqStatus, recStatus)); err != nil {
		t.Fatal(err)
	}
	if recStatus.Code != http.StatusOK {
		t.Fatalf("GET /guidance/status want 200, got %d", recStatus.Code)
	}
	var st map[string]interface{}
	if err := json.Unmarshal(recStatus.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if st["guidance_only"] != true || st["passive_only"] != true || st["bot_paused"] != true {
		t.Fatalf("unexpected /guidance/status payload: %+v", st)
	}
	for _, removedKey := range []string{"match_mode", "queued_mode", "speed_mode", "autoplay", "match_loop"} {
		if _, exists := st[removedKey]; exists {
			t.Fatalf("/guidance/status must not expose removed key %q: %+v", removedKey, st)
		}
	}

	// 2. GET /admin/config
	reqCfg := httptest.NewRequest(http.MethodGet, "/admin/config", nil)
	recCfg := httptest.NewRecorder()
	if err := hh.adminGetConfig(e.NewContext(reqCfg, recCfg)); err != nil {
		t.Fatal(err)
	}
	if recCfg.Code != http.StatusOK {
		t.Fatalf("GET /admin/config want 200, got %d", recCfg.Code)
	}
	var cfg map[string]interface{}
	if err := json.Unmarshal(recCfg.Body.Bytes(), &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg["guidance_only"] != true || cfg["passive_only"] != true || cfg["bot_paused"] != true {
		t.Fatalf("unexpected /admin/config payload: %+v", cfg)
	}
	if _, exists := cfg["speed_mode"]; exists {
		t.Fatalf("/admin/config must not expose speed_mode: %+v", cfg)
	}

	// 3. POST /admin/config speed_mode still rejected with 403
	reqSpeed := httptest.NewRequest(http.MethodPost, "/admin/config", strings.NewReader(`{"speed_mode":"fast"}`))
	reqSpeed.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	recSpeed := httptest.NewRecorder()
	if err := hh.adminSetConfig(e.NewContext(reqSpeed, recSpeed)); err != nil {
		t.Fatal(err)
	}
	if recSpeed.Code != http.StatusForbidden {
		t.Fatalf("POST /admin/config speed_mode want 403, got %d (%s)", recSpeed.Code, recSpeed.Body.String())
	}

	// 4. Removed routes must not be registered in server.go
	srvBytes, err := os.ReadFile("server.go")
	if err != nil {
		srvBytes, err = os.ReadFile(filepath.Join("src", "server.go"))
	}
	if err != nil {
		t.Fatal(err)
	}
	srvSrc := string(srvBytes)
	for _, removedRoute := range []string{
		`"/match/start"`,
		`"/fullauto/status"`,
		`"/admin/action"`,
		`"/browser/eval"`,
		`"/browser/cdp"`,
		`"/browser/targets"`,
		`"/browser/frames"`,
	} {
		if strings.Contains(srvSrc, removedRoute) {
			t.Errorf("server.go must not register removed route %s", removedRoute)
		}
	}
}

func TestGuidanceOnlyScriptsAndAdminHTMLHaveNoAutoControls(t *testing.T) {
	for _, forbidden := range []string{
		"WebSocket.prototype.send",
		"window.WebSocket",
		"__qhSendFrame",
		"__qhOutSeq",
		"__qhWireToOrig",
		"__qhBotReqIds",
		"syncGame",
		"resync_game",
		"qb-btn-resync",
		"__qhStartMatch",
		"__qhSendAction",
		"__qhExecNow",
		"__qhConfirm",
		"__qhClearLeaving",
		"startUnifiedMatch",
		"createRoom",
		"addRoomRobot",
		"inputOperation",
		"inputChiPengGang",
		"pause_toggle",
		"play_once",
		"loop_toggle",
		"qb-btn-start_match",
		"qb-btn-pause_toggle",
		"qb-btn-play_once",
		"qb-btn-loop_toggle",
		"qb-btn-speed",
		"set_mode",
		"__qhClientVer",
		"__qhActiveLobbyWs",
		"展开雀魂日常助手",
	} {
		if strings.Contains(embedBotJS, forbidden) {
			t.Errorf("embedBotJS must not contain %q", forbidden)
		}
	}

	for _, required := range []string{
		"qb-primary-box",
		"qb-cands-box",
		"qb-def-box",
		"qb-ledger-box",
	} {
		if !strings.Contains(embedBotJS, required) {
			t.Errorf("embedBotJS missing required guidance element %q", required)
		}
	}

	for _, forbiddenHTML := range []string{
		"/fullauto/status",
		"/admin/action",
		"/match/start",
		"adminCmd",
		"resync",
		"play_once",
		"start_match",
		"loop_toggle",
		"adm-speed-sel",
		"adm-match-mode",
		"ctrl-paused",
		"togglePause",
		"setSpeedMode",
		"QuehunBot",
	} {
		if strings.Contains(adminHTML, forbiddenHTML) {
			t.Errorf("adminHTML must not contain %q", forbiddenHTML)
		}
	}
}

func TestGuidanceOnlyReviewFixes(t *testing.T) {
	// 1. Status() exposes computed decisions count and last_action via storeLastDecision(act, "guide")
	origComputed := decisionsComputedTotal.Load()
	origLast := loadLastDecision()
	defer func() {
		decisionsComputedTotal.Store(origComputed)
		lastDecisionAtomic.Store(origLast)
	}()
	decisionsComputedTotal.Store(7)
	act := &AutoAction{ActionType: "discard", Tile: "4m"}
	storeLastDecision(act, "guide")
	st := (&embedBrowser{}).Status()
	if st["decisions"] != int64(7) {
		t.Fatalf("Status()[decisions] want 7, got %v", st["decisions"])
	}
	if st["passive_only"] != true || st["guidance_only"] != true {
		t.Fatalf("Status() must report passive_only=true and guidance_only=true, got %+v", st)
	}
	if la, _ := st["last_action"].(string); !strings.Contains(la, "discard 4m [guide]") {
		t.Fatalf("Status()[last_action] want contains 'discard 4m [guide]', got %q", la)
	}

	// 2. Online self-learning attribution is disabled by default in guidance-only mode
	resetSelfLearnTurnBuffer()
	d := newTestMajsoulData()
	d.selfSeat = 0
	for _, tile := range []int{0, 1, 2, 12, 13, 14, 24, 25, 26, 27, 27, 10, 11, 33} {
		d.counts[tile]++
	}
	recordLiveSelfLearnDecision(d, 33)
	selfLearnMu.Lock()
	bufLen := len(liveLearnTurns)
	selfLearnMu.Unlock()
	if bufLen != 0 {
		t.Fatalf("guidance-only mode must skip recordLiveSelfLearnDecision by default, got %d turns", bufLen)
	}
}

func TestGuidanceOnlyHUDStillComputesRecommendations(t *testing.T) {
	d := newTestMajsoulData()
	d.selfSeat = 0
	d.gameMode = gameModeMatch
	// 14 张手牌：123m 456p 789s 11z 23p + 9z
	for _, tile := range []int{0, 1, 2, 12, 13, 14, 24, 25, 26, 27, 27, 10, 11, 33} {
		d.counts[tile]++
		d.descLeftCounts(tile)
	}
	d.lastDrawnTile34 = 33
	seat := 0
	d.msg = &majsoulMessage{
		Seat: &seat,
		Tile: "7z",
		Operation: &majsoulOperation{
			OperationList: []majsoulOperationItem{
				{Type: opTypeDiscard},
			},
		},
	}

	act := calcAutoAction(d)
	if act == nil || act.ActionType == "none" {
		t.Fatalf("calcAutoAction should still compute guidance action, got %+v", act)
	}
	updateHUDFromRound(d, act)
	hud := getLatestHUD()
	if !hud.InMatch {
		t.Fatal("expected hud.InMatch == true")
	}
	if hud.PrimaryTitle == "" {
		t.Fatal("expected non-empty hud.PrimaryTitle")
	}
	if len(hud.Candidates) == 0 {
		t.Fatal("expected non-empty hud.Candidates")
	}
}
