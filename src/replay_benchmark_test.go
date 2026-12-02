package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fnyfree/QueHunHelper/platform/majsoul/api"
	"github.com/fnyfree/QueHunHelper/platform/majsoul/proto/lq"
	"github.com/golang/protobuf/proto"
	"github.com/labstack/echo/v4"
)

// TestInProcessDecisionReplayBenchmark 阶段 1：进程内确定性全链路回放基准集。
// 不依赖运行中的外部端口 12121，从原始雀魂 protobuf 二进制帧一路跑到：
//   proto_bridge 解码 -> majsoulRoundData 盘面更新 -> getRoundSnapshot 只读快照
//   -> calcAutoAction 决策 + ReasonCode/Reason 标注 -> updateHUDFromRound HUD 生成。
func TestInProcessDecisionReplayBenchmark(t *testing.T) {
	wrapNotify := func(step uint32, actionName string, msg proto.Message) []byte {
		inner, err := proto.Marshal(msg)
		if err != nil {
			t.Fatal(err)
		}
		ap := &lq.ActionPrototype{Step: step, Name: actionName, Data: inner}
		w, err := api.WrapMessage(".lq.ActionPrototype", ap)
		if err != nil {
			t.Fatal(err)
		}
		return append([]byte{api.MessageTypeNotify}, w...)
	}
	stepFeed := func(hh *mjHandler, raw []byte) *AutoAction {
		jb, _, err := decodeMajsoulFrameWithConn("bench", raw)
		if err != nil {
			t.Fatalf("decode failed: %v", err)
		}
		var d majsoulMessage
		if err := json.Unmarshal(jb, &d); err != nil {
			t.Fatalf("json unmarshal failed (%s): %v", string(jb), err)
		}
		hh.majsoulRoundData.msg = &d
		hh.majsoulRoundData.originJSON = string(jb)
		if err := hh.majsoulRoundData.analysis(); err != nil {
			t.Fatalf("analysis failed: %v", err)
		}
		act := calcAutoAction(hh.majsoulRoundData)
		updateHUDFromRound(hh.majsoulRoundData, act)
		return act
	}

	// ── 场景 1：东 1 局 13 张开局 + 自家摸牌切牌（必须产出合理切牌与 Reason） ──
	hh1 := newTestHandlerWithRoundData()
	hh1.majsoulRoundData.skipOutput = true
	hh1.majsoulRoundData.gameMode = gameModeMatch
	hh1.majsoulRoundData.selfSeat = 0
	nrValid := wrapNotify(1, "ActionNewRound", &lq.ActionNewRound{
		Chang: 0, Ju: 0, Ben: 0,
		Tiles:         []string{"2m", "3m", "4m", "5m", "5m", "4p", "5p", "6p", "4s", "5s", "7p", "7p", "8m"},
		Dora:          "6m",
		Scores:        []int32{25000, 25000, 25000, 25000},
		LeftTileCount: 69,
	})
	_ = stepFeed(hh1, nrValid)
	snap := getRoundSnapshot()
	if !snap.InMatch || snap.HandCount != 13 || snap.Scores[0] != 25000 {
		t.Fatalf("场景1 快照异常: %+v", snap)
	}
	act1 := stepFeed(hh1, wrapNotify(2, "ActionDealTile", &lq.ActionDealTile{
		Seat:          0,
		Tile:          "2z",
		LeftTileCount: 68,
		Operation: &lq.OptionalOperationList{
			Seat:          0,
			OperationList: []*lq.OptionalOperation{{Type: opTypeDiscard}},
		},
	}))
	if act1.ActionType != "discard" || act1.ReasonCode == "" || act1.Reason == "" {
		t.Fatalf("场景1 切牌缺少决策或 Reason: %+v", act1)
	}
	if getLatestHUD().DecisionReason == "" {
		t.Fatalf("场景1 HUD 缺少 DecisionReason: %+v", getLatestHUD())
	}

	// ── 场景 2：自家打 2z 后，下家打 5m（带碰牌邀请）→ 应碰且标注 Reason ──
	_ = stepFeed(hh1, wrapNotify(3, "ActionDiscardTile", &lq.ActionDiscardTile{Seat: 0, Tile: "2z"}))
	actPon := stepFeed(hh1, wrapNotify(4, "ActionDiscardTile", &lq.ActionDiscardTile{
		Seat: 1,
		Tile: "5m",
		Operation: &lq.OptionalOperationList{
			Seat:          0,
			OperationList: []*lq.OptionalOperation{{Type: opTypePon, Combination: []string{"5m|5m"}}},
		},
	}))
	if actPon.ActionType != "pon" || actPon.OpIndex != 0 || actPon.ReasonCode == "" {
		t.Fatalf("场景2 预期碰 5m (idx=0) 且带 Reason, got %+v", actPon)
	}

	// ── 场景 3：吃确认带食替禁手过滤 + 主动切牌 ───────────────────────
	hh2 := newTestHandlerWithRoundData()
	hh2.majsoulRoundData.skipOutput = true
	hh2.majsoulRoundData.gameMode = gameModeMatch
	hh2.majsoulRoundData.selfSeat = 0
	_ = stepFeed(hh2, wrapNotify(1, "ActionNewRound", &lq.ActionNewRound{
		Chang: 0, Ju: 1, Ben: 0,
		Tiles:         []string{"3m", "4m", "2p", "3p", "4p", "7s", "8s", "5z", "5z", "1s", "1s", "9p", "2z"},
		Dora:          "6m",
		Scores:        []int32{25000, 25000, 25000, 25000},
		LeftTileCount: 69,
	}))
	actChi := stepFeed(hh2, wrapNotify(2, "ActionDiscardTile", &lq.ActionDiscardTile{
		Seat: 3,
		Tile: "2m",
		Operation: &lq.OptionalOperationList{
			Seat:          0,
			OperationList: []*lq.OptionalOperation{{Type: opTypeChi, Combination: []string{"3m|4m"}}},
		},
	}))
	if actChi.ActionType != "chi" || actChi.Reason == "" {
		t.Fatalf("场景3 预期 chi 2m 且带 Reason, got %+v", actChi)
	}
	actPostChi := stepFeed(hh2, wrapNotify(3, "ActionChiPengGang", &lq.ActionChiPengGang{
		Seat:  0,
		Type:  0,
		Tiles: []string{"3m", "4m", "2m"},
		Froms: []uint32{0, 0, 3},
	}))
	if actPostChi.ActionType != "discard" || actPostChi.Tile == "2m" || actPostChi.Tile == "5m" || actPostChi.Reason == "" {
		t.Fatalf("场景3 吃后应主动切非食替牌且带 Reason, got %+v", actPostChi)
	}

	// ── 场景 4：听牌立直机会且无他家立直威胁 → 宣言立直 ─────────────────
	hh3 := newTestHandlerWithRoundData()
	hh3.majsoulRoundData.skipOutput = true
	hh3.majsoulRoundData.gameMode = gameModeMatch
	hh3.majsoulRoundData.selfSeat = 0
	_ = stepFeed(hh3, wrapNotify(1, "ActionNewRound", &lq.ActionNewRound{
		Chang: 0, Ju: 0, Ben: 0,
		Tiles:         []string{"1m", "2m", "3m", "4p", "5p", "6p", "7s", "8s", "9s", "5s", "5s", "2m", "3m"},
		Dora:          "4s",
		Scores:        []int32{25000, 25000, 25000, 25000},
		LeftTileCount: 69,
	}))
	actRiichi := stepFeed(hh3, wrapNotify(2, "ActionDealTile", &lq.ActionDealTile{
		Seat:          0,
		Tile:          "7z",
		LeftTileCount: 68,
		Operation: &lq.OptionalOperationList{
			Seat: 0,
			OperationList: []*lq.OptionalOperation{
				{Type: opTypeDiscard},
				{Type: opTypeRiichi, Combination: []string{"7z"}},
			},
		},
	}))
	if actRiichi.ActionType != "riichi" || actRiichi.Tile != "7z" || !actRiichi.Moqie || actRiichi.ReasonCode != "riichi_declare" {
		t.Fatalf("场景4 预期摸切立直 7z (moqie=true, reason=riichi_declare), got %+v", actRiichi)
	}

	// ── 场景 5：流局/他家立直弃鸣理由标注 ─────────────────────────────
	hh4 := newTestHandlerWithRoundData()
	hh4.majsoulRoundData.skipOutput = true
	hh4.majsoulRoundData.gameMode = gameModeMatch
	hh4.majsoulRoundData.selfSeat = 0
	_ = stepFeed(hh4, wrapNotify(1, "ActionNewRound", &lq.ActionNewRound{
		Chang: 0, Ju: 0, Ben: 0,
		Tiles:         []string{"1m", "2m", "3m", "5m", "5m", "4p", "5p", "6p", "7s", "8s", "5z", "5z", "1z"},
		Dora:          "6m",
		Scores:        []int32{25000, 25000, 25000, 25000},
		LeftTileCount: 69,
	}))
	// 对家立直
	_ = stepFeed(hh4, wrapNotify(2, "ActionDiscardTile", &lq.ActionDiscardTile{Seat: 2, Tile: "9s", IsLiqi: true}))
	actPassRiichi := stepFeed(hh4, wrapNotify(3, "ActionDiscardTile", &lq.ActionDiscardTile{
		Seat: 1,
		Tile: "5m",
		Operation: &lq.OptionalOperationList{
			Seat:          0,
			OperationList: []*lq.OptionalOperation{{Type: opTypePon, Combination: []string{"5m|5m"}}},
		},
	}))
	if actPassRiichi.ActionType != "pass" || actPassRiichi.ReasonCode != "pass_riichi_defense" {
		t.Fatalf("场景5 对家立直下应弃鸣并标 pass_riichi_defense, got %+v", actPassRiichi)
	}
}

// TestDecisionExecutionLifecycleStateMachine 验证纯指导模式下建议记录与摘要汇总。
func TestDecisionExecutionLifecycleStateMachine(t *testing.T) {
	clearDecisionsHistory()

	act := &AutoAction{
		ActionType: "discard",
		Tile:       "0p",
		Moqie:      true,
		OpType:     opTypeDiscard,
		OpIndex:    0,
		ReasonCode: "efficiency",
		Reason:     "1向听牌效最优",
	}

	id := recordDecisionComputed(act, 2, 1)
	if id <= 0 || act.decisionID != id {
		t.Fatalf("recordDecisionComputed 应分配有效 ID，实际 id=%d act.decisionID=%d", id, act.decisionID)
	}
	list := getDecisions()
	if len(list) != 1 || list[0].DeliveryStatus != "hint_only" {
		t.Fatalf("初始应为 1 条 hint_only 记录，实际 %+v", list)
	}

	hintAct := &AutoAction{ActionType: "pass", PassReason: "no-improve", Reason: "向听不进"}
	hid := recordDecisionComputed(hintAct, 2, 1)
	if hid <= id {
		t.Fatalf("应生成新 ID")
	}
	list = getDecisions()
	if len(list) != 2 || list[0].DeliveryStatus != "hint_only" {
		t.Fatalf("纯提示决策应标记为 hint_only，实际 %+v", list)
	}

	// 验证磁盘核验摘要可以正确汇总
	time.Sleep(50 * time.Millisecond)
	sum := getDecisionDeliverySummary()
	if sum.SessionComputed < 2 || sum.SessionHintOnly < 2 {
		t.Fatalf("汇总计数异常: %+v", sum)
	}
}

// TestPurgeStubGameLogsPreservesRealLogs 验证空启动日志清理与管理页优先展示真实对局日志。
func TestPurgeStubGameLogsPreservesRealLogs(t *testing.T) {
	tmp := t.TempDir()
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(tmp); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(origWD) }()

	logDir := filepath.Join(tmp, "log")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// 创建一个 1KB 的真实对局日志（稍早的时间）
	realPath := filepath.Join(logDir, "gamedata-20261120-004000.log")
	realBody := strings.Repeat(`{"message":"{\"tile\":\"5m\"}"}`+"\n", 30)
	_ = os.WriteFile(realPath, []byte(realBody), 0o644)
	_ = os.Chtimes(realPath, time.Now().Add(-30*time.Minute), time.Now().Add(-30*time.Minute))

	// 创建一个 346B 的较新空启动日志（超过 3 分钟前产生）
	stubPath := filepath.Join(logDir, "gamedata-20261122-084622.log")
	_ = os.WriteFile(stubPath, []byte("{\"message\":\"服务启动\"}\n"), 0o644)
	_ = os.Chtimes(stubPath, time.Now().Add(-10*time.Minute), time.Now().Add(-10*time.Minute))

	// tailLatestLogByKind 即使在清理前也应优先读出真实对局日志
	gotFile, gotLines := tailLatestLogByKind(50, "game")
	if gotFile != "gamedata-20261120-004000.log" || len(gotLines) == 0 {
		t.Fatalf("应优先读取有内容的真实对局日志，实际 file=%q lines=%d", gotFile, len(gotLines))
	}

	// enforceLogBudget 应清掉超 3 分钟的空壳日志，保留真实对局日志
	enforceLogBudget(logDir, 14*24*time.Hour, 30)
	if _, err := os.Stat(stubPath); !os.IsNotExist(err) {
		t.Fatalf("超 3 分钟的空启动日志应被清理: %s", stubPath)
	}
	if _, err := os.Stat(realPath); err != nil {
		t.Fatalf("真实对局日志不应被误删: %v", err)
	}
}

// TestClearHistory 验证历史清空（内存+持久化文件+HTTP 接口）。
func TestClearHistory(t *testing.T) {
	defer func() {
		resetGlobalStats()
		clearAllLedgerHistory()
		clearDecisionsHistory()
		clearAlerts()
	}()

	// 1. 构造各类历史数据（战绩、账本、决策、告警）
	globalStats.RecordGameResult(500, 10, true)
	globalStats.AddScoreDelta(12000)
	recordMatchLedger(time.Now(), "金之间·四人南", 1, 42000, 17000, 125, 500)
	id := recordDecisionComputed(&AutoAction{
		ActionType: "discard",
		Tile:       "1m",
		ReasonCode: "test",
		Reason:     "test clear",
	}, 1, 0)
	if id <= 0 {
		t.Fatalf("recordDecisionComputed 应返回正数 ID，实际 %d", id)
	}
	raiseAlert("test-alert", "测试告警")

	if len(getDecisions()) == 0 {
		t.Fatalf("期望已有决策记录")
	}
	if len(alertRing()) == 0 {
		t.Fatalf("期望已有告警记录")
	}
	_, matchesBefore, _, _ := getLedgerSnapshot()
	if len(matchesBefore) == 0 {
		t.Fatalf("期望已有场次账本记录")
	}

	// 确保落盘轮转文件也能被一并清理
	if err := os.WriteFile(decisionsFile+".1", []byte(`{"id":1}`+"\n"), 0o644); err != nil {
		t.Fatalf("写入 decisionsFile.1 失败: %v", err)
	}

	// 2. 通过 /admin/clear HTTP 接口执行一键全清空
	e := echo.New()
	h := &mjHandler{}
	reqClear := httptest.NewRequest(http.MethodPost, "/admin/clear", strings.NewReader(`{"scope":"all"}`))
	reqClear.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	recClear := httptest.NewRecorder()
	if err := h.adminClearHistory(e.NewContext(reqClear, recClear)); err != nil {
		t.Fatalf("adminClearHistory 失败: %v", err)
	}
	if recClear.Code != http.StatusOK {
		t.Fatalf("adminClearHistory HTTP=%d body=%s", recClear.Code, recClear.Body.String())
	}

	if got := len(getDecisions()); got != 0 {
		t.Fatalf("全清空后决策应为 0，实际 %d", got)
	}
	if got := len(alertRing()); got != 0 {
		t.Fatalf("全清空后告警应为 0，实际 %d", got)
	}
	_, matchesAfter, roundsAfter, bannerAfter := getLedgerSnapshot()
	if len(matchesAfter) != 0 || len(roundsAfter) != 0 || bannerAfter != "" {
		t.Fatalf("全清空后账本应为空，实际 matches=%d rounds=%d banner=%q", len(matchesAfter), len(roundsAfter), bannerAfter)
	}
	if _, err := os.Stat(decisionsFile); !os.IsNotExist(err) {
		t.Fatalf("全清空后 decisionsFile 应已删除: %s", decisionsFile)
	}
	if _, err := os.Stat(decisionsFile + ".1"); !os.IsNotExist(err) {
		t.Fatalf("全清空后 decisionsFile.1 应已删除: %s", decisionsFile+".1")
	}

	statsRaw, err := os.ReadFile(statsFile)
	if err != nil {
		t.Fatalf("读取 reset 后的 statsFile 失败: %v", err)
	}
	var statsMap map[string]interface{}
	if err := json.Unmarshal(statsRaw, &statsMap); err != nil {
		t.Fatalf("解析 statsFile JSON 失败: %v", err)
	}
	if g, ok := statsMap["games_played"].(float64); ok && g != 0 {
		t.Fatalf("全清空后 statsFile games_played 应为 0，实际 %v", g)
	}
	respBytes, _ := json.Marshal(globalStats.ToResponse())
	var respMap map[string]interface{}
	_ = json.Unmarshal(respBytes, &respMap)
	if g, _ := respMap["games_played"].(float64); g != 0 {
		t.Fatalf("全清空后 globalStats.ToResponse().games_played 应为 0，实际 %v", g)
	}

	// 3. 测试非法 scope 返回 400
	reqBad := httptest.NewRequest(http.MethodPost, "/admin/clear", strings.NewReader(`{"scope":"bogus"}`))
	reqBad.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	recBad := httptest.NewRecorder()
	if err := h.adminClearHistory(e.NewContext(reqBad, recBad)); err != nil {
		t.Fatalf("adminClearHistory 非法 scope 调用失败: %v", err)
	}
	if recBad.Code != http.StatusBadRequest {
		t.Fatalf("非法 scope 应返回 400，实际 %d", recBad.Code)
	}
}
