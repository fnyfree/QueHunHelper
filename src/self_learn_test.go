package main

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fnyfree/QueHunHelper/engine"
	"github.com/labstack/echo/v4"
)

func saveAndResetSelfLearnForTest(t *testing.T) {
	t.Helper()
	oldPool := enginePool
	origCfg := gameConf.getEnginesConfig()
	_ = ResetSelfLearnState()
	t.Cleanup(func() {
		if enginePool != nil && enginePool != oldPool {
			enginePool.Close()
		}
		enginePool = oldPool
		if oldPool != nil {
			engine.Use(oldPool)
		}
		configMu.Lock()
		gameConf.Engines = origCfg
		configMu.Unlock()
		_ = ResetSelfLearnState()
	})
}

func TestLiveSelfLearnRoundLifecycleAndPersistence(t *testing.T) {
	saveAndResetSelfLearnForTest(t)
	prevAllow := liveSelfLearnAllowWhenGuidanceOnly
	liveSelfLearnAllowWhenGuidanceOnly = true
	defer func() { liveSelfLearnAllowWhenGuidanceOnly = prevAllow }()

	on := true
	configMu.Lock()
	gameConf.Engines.SelfLearn = &on
	configMu.Unlock()

	initEnginePool()
	enginePool.SetEnabled(true)

	// 构造 facing-Riichi 两向听盘面：有现物也有高危牌
	d := newTestMajsoulData()
	d.selfSeat = 0
	for _, tile := range []int{0, 3, 6, 10, 13, 16, 20, 23, 26, 13, 14, 27, 28, 15} {
		d.counts[tile]++
	}
	d.players[1].isReached = true
	d.players[1].discardTiles = []int{27, 28, 0, 26}
	d.globalDiscardTiles = []int{27, 28, 0, 26}
	d.players[1].reachTileAtGlobal = 3
	seat := 0
	d.msg.Seat = &seat
	d.msg.Tile = "7p"
	d.msg.Operation = &majsoulOperation{OperationList: []majsoulOperationItem{{Type: 1}}}

	// 用委员会算出并记录一手机会决策（含引擎候选统计）
	view := buildGameView(d)
	dec, _, err := enginePool.DecideDetailed(view)
	if err != nil {
		t.Fatalf("DecideDetailed 失败: %v", err)
	}
	// 故意记录一次打高危牌 15(7p) 随后放铳的闭环
	recordLiveSelfLearnDecision(d, 15)

	featBefore, _, _, _ := learnerEngine.GetState()
	huleDealin := []byte(`{"hules":[{"seat":1,"zimo":false}],"delta_scores":[-8000,8000,0,0]}`)
	onRoundOutcomeSelfLearn("lq.ActionHule", huleDealin, 0, 2, 1)

	st := snapshotLearnedModelState()
	if st.LiveEpisodes != 1 || st.DealIns != 1 {
		t.Fatalf("放铳闭环统计异常: %+v", st)
	}
	featAfter, _, _, _ := learnerEngine.GetState()
	if featAfter[9] <= featBefore[9] {
		t.Fatalf("放铳后 risk_shanten2(idx 9) 权重偏移应升高: before=%.5f after=%.5f", featBefore[9], featAfter[9])
	}
	_ = dec

	// 相同小局 5 秒内重复推送必须去重
	onRoundOutcomeSelfLearn("lq.ActionHule", huleDealin, 0, 2, 1)
	if st2 := snapshotLearnedModelState(); st2.LiveEpisodes != 1 {
		t.Fatalf("同一小局不应重复学习: episodes=%d", st2.LiveEpisodes)
	}

	// 验证模型从磁盘重载与 EnginePool 权重要求一致
	if _, err := os.Stat(learnedModelFile); err != nil {
		t.Fatalf("模型未落盘 %s: %v", learnedModelFile, err)
	}
	learnerEngine.Reset()
	loadLearnedModelFromDisk()
	reloaded := snapshotLearnedModelState()
	if reloaded.LiveEpisodes != 1 || reloaded.DeltaW[9] != featAfter[9] {
		t.Fatalf("磁盘重载权重不一致: %+v vs %.5f", reloaded, featAfter[9])
	}
}

func TestOfflineTrainFromGamedataLogsIdempotent(t *testing.T) {
	saveAndResetSelfLearnForTest(t)

	initEnginePool()
	snapBefore := *getRoundSnapshot()

	logDir := t.TempDir()
	logPath := filepath.Join(logDir, "gamedata-20261125-010000.log")

	wrapLogLine := func(msgJSON string) string {
		// 使用标准 log line 格式
		b, _ := os.ReadFile(os.DevNull)
		_ = b
		escaped := strings.ReplaceAll(msgJSON, `\`, `\\`)
		escaped = strings.ReplaceAll(escaped, `"`, `\"`)
		return fmt.Sprintf(`{"time":"2026-11-25T01:00:00+08:00","level":"INFO","message":"%s"}`+"\n", escaped)
	}

	var sb strings.Builder
	// 账号与对局席位（自家 100001 在 seat 1）
	sb.WriteString(wrapLogLine(`{"account_id":100001,"seat_list":[111,100001,222,333],"game_config":{"meta":{"mode_id":8}}}`))
	// 东1局0本，seat 0 为庄，自家在 seat 1 拿 13 张手牌
	sb.WriteString(wrapLogLine(`{"al":false,"ben":0,"chang":0,"ju":0,"doras":["4m"],"scores":[25000,25000,25000,25000],"tiles":["1m","2m","3m","4p","5p","6p","4s","5s","6s","2p","3p","1z","9s"]}`))
	// 自家 seat 1 摸入 3z（guest wind），随后打出 3z
	sb.WriteString(wrapLogLine(`{"seat":1,"tile":"3z","left_tile_count":68,"operation":{"seat":1,"operation_list":[{"type":1}]}}`))
	sb.WriteString(wrapLogLine(`{"seat":1,"tile":"3z","is_liqi":false,"moqie":true,"zhenting":false,"is_wliqi":false}`))
	// 自家 seat 1 再摸入 1z，随后打出 1z，自家荣和 +8000
	sb.WriteString(wrapLogLine(`{"seat":1,"tile":"1z","left_tile_count":64,"operation":{"seat":1,"operation_list":[{"type":1}]}}`))
	sb.WriteString(wrapLogLine(`{"seat":1,"tile":"1z","is_liqi":false,"moqie":true,"zhenting":false,"is_wliqi":false}`))
	sb.WriteString(wrapLogLine(`{"hules":[{"seat":1,"zimo":false}],"old_scores":[25000,25000,25000,25000],"delta_scores":[0,8000,-8000,0],"scores":[25000,33000,17000,25000]}`))

	if err := os.WriteFile(logPath, []byte(sb.String()), 0o644); err != nil {
		t.Fatal(err)
	}

	files, ep1, err := trainFromGamedataLogs(logDir)
	if err != nil {
		t.Fatalf("第一次离线训练失败: %v", err)
	}
	if files != 1 || ep1 != 1 {
		t.Fatalf("期望扫描 1 份日志新增 1 小局，实际 files=%d ep=%d", files, ep1)
	}
	// 同一份未更新日志再次扫描必须幂等（不重复训练）
	_, ep2, err := trainFromGamedataLogs(logDir)
	if err != nil || ep2 != 0 {
		t.Fatalf("幂等检查失败: 期望新增 0 小局，实际 ep=%d err=%v", ep2, err)
	}

	// 追加第 2 小局（荒牌流局听牌 +1500）
	var sb2 strings.Builder
	sb2.WriteString(wrapLogLine(`{"al":false,"ben":0,"chang":0,"ju":1,"doras":["2p"],"scores":[25000,33000,17000,25000],"operation":{"seat":1,"operation_list":[{"type":1}]},"tiles":["1m","2m","3m","4p","5p","6p","4s","5s","6s","2p","3p","7p","7p","4z"]}`))
	sb2.WriteString(wrapLogLine(`{"seat":1,"tile":"4z","is_liqi":false,"moqie":true,"zhenting":false,"is_wliqi":false}`))
	sb2.WriteString(wrapLogLine(`{"liujumanguan":false,"players":[{"tingpai":false},{"tingpai":true},{"tingpai":false},{"tingpai":false}],"scores":[{"old_scores":[25000,33000,17000,25000],"delta_scores":[-1000,1500,-1000,500]}]}`))

	f, err := os.OpenFile(logPath, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(sb2.String())
	_ = f.Close()

	_, ep3, err := trainFromGamedataLogs(logDir)
	if err != nil || ep3 != 1 {
		t.Fatalf("增量日志训练期望新增 1 小局，实际 ep=%d err=%v", ep3, err)
	}

	st := snapshotLearnedModelState()
	if st.OfflineEpisodes != 2 || st.Wins != 1 || st.TenpaiDraws != 1 {
		t.Fatalf("离线累计计数异常: %+v", st)
	}
	// 确保离线重放严格隔离全局实时盘面快照
	snapAfter := getRoundSnapshot()
	if snapAfter.SelfSeat != snapBefore.SelfSeat || snapAfter.HandCount != snapBefore.HandCount {
		t.Fatalf("离线训练污染了实时快照: before=%+v after=%+v", snapBefore, snapAfter)
	}
	_ = time.Millisecond
}

func TestAdminLearnEndpoints(t *testing.T) {
	saveAndResetSelfLearnForTest(t)
	initEnginePool()

	e := echo.New()
	h := &mjHandler{}

	reqGet := httptest.NewRequest(http.MethodGet, "/admin/learn", nil)
	recGet := httptest.NewRecorder()
	if err := h.adminGetLearnStatus(e.NewContext(reqGet, recGet)); err != nil {
		t.Fatalf("GET /admin/learn error: %v", err)
	}
	if recGet.Code != http.StatusOK {
		t.Fatalf("GET /admin/learn status = %d", recGet.Code)
	}
	var stResp struct {
		Enabled  bool                 `json:"enabled"`
		Features []LearnFeatureStatus `json:"features"`
	}
	if err := json.Unmarshal(recGet.Body.Bytes(), &stResp); err != nil {
		t.Fatalf("unmarshal /admin/learn: %v", err)
	}
	if len(stResp.Features) != engine.NumLearnerFeatures {
		t.Fatalf("期望 %d 个特征，实际 %d", engine.NumLearnerFeatures, len(stResp.Features))
	}

	// toggle false -> true
	reqTog := httptest.NewRequest(http.MethodPost, "/admin/learn", strings.NewReader(`{"action":"toggle","enabled":false}`))
	reqTog.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	recTog := httptest.NewRecorder()
	if err := h.adminLearnAction(e.NewContext(reqTog, recTog)); err != nil || recTog.Code != http.StatusOK {
		t.Fatalf("POST toggle false failed: code=%d err=%v", recTog.Code, err)
	}
	if isSelfLearnEnabled() {
		t.Fatal("toggle enabled=false 未生效")
	}

	reqReset := httptest.NewRequest(http.MethodPost, "/admin/learn", strings.NewReader(`{"action":"reset"}`))
	reqReset.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	recReset := httptest.NewRecorder()
	if err := h.adminLearnAction(e.NewContext(reqReset, recReset)); err != nil || recReset.Code != http.StatusOK {
		t.Fatalf("POST reset failed: code=%d err=%v", recReset.Code, err)
	}
}

func TestRealGamedataLogsSmokeIfPresent(t *testing.T) {
	saveAndResetSelfLearnForTest(t)
	initEnginePool()

	matches, _ := filepath.Glob("log/gamedata-*.log")
	var realLogs []string
	for _, p := range matches {
		if !strings.HasPrefix(filepath.Base(p), "gamedata-console-") {
			realLogs = append(realLogs, p)
		}
	}
	if len(realLogs) == 0 {
		t.Skip("log/ 下暂无真实对局日志")
	}

	files, ep, err := trainFromGamedataLogs("log")
	if err != nil {
		t.Fatalf("真实日志训练失败: %v", err)
	}
	if files == 0 {
		t.Fatalf("期望扫描到至少 1 份真实日志，实际 files=0")
	}
	st := snapshotLearnedModelState()
	t.Logf("真实日志冷启动学习完成：扫描 %d 份日志，提取 %d 小局 (wins=%d, deal_ins=%d, tenpai_draws=%d, ema=%.4f)",
		files, ep, st.Wins, st.DealIns, st.TenpaiDraws, st.EMAReward)
	// 验证幂等：第二次不重复训练
	_, ep2, err := trainFromGamedataLogs("log")
	if err != nil || ep2 != 0 {
		t.Fatalf("真实日志二次增量训练应幂等返回 0，实际 ep=%d err=%v", ep2, err)
	}
}

func TestApplyTurnOutcomeCenteredDealInAndGeoMean(t *testing.T) {
	saveAndResetSelfLearnForTest(t)
	initEnginePool()

	h := make([]int, 34)
	for _, tile := range []int{0, 3, 6, 10, 13, 16, 20, 23, 26, 13, 14, 27, 28, 15} {
		h[tile]++
	}
	view := &engine.GameView{
		Hand34:        h,
		RoundWind:     27,
		SelfWind:      28,
		Junme:         10,
		LeftDrawCount: 28,
		HasLeftDraw:   true,
		Scores:        [4]int{25000, 25000, 25000, 25000},
		PlayerNumber:  4,
		Operations:    []engine.Operation{{Type: 1, Index: 0}},
		DrawnTile:     15,
	}
	cands, err := engine.ExtractDiscardFeatures(view)
	if err != nil || len(cands) < 2 {
		t.Fatalf("ExtractDiscardFeatures failed: %v len=%d", err, len(cands))
	}

	selfLearnMu.Lock()
	selfLearnState.EngineMultipliers = map[string]float64{
		"heuristic": 1.0,
		"greedy":    1.0,
		"learner":   1.0,
	}
	// 1) 三引擎在同一放铳手上全部推荐同一张牌：中心化+几何均值归一化后乘数不应整体下塌
	agreedTurns := []selfLearnTurnRecord{{
		step:       engine.LearnerStep{ChosenTile: cands[0].Tile, Cands: cands},
		chosenTile: cands[0].Tile,
		engineNorm: map[string]float64{"heuristic": 0.5, "greedy": 0.5, "learner": 0.5},
		engineTop:  map[string]int{"heuristic": cands[0].Tile, "greedy": cands[0].Tile, "learner": cands[0].Tile},
	}}
	for i := 0; i < 6; i++ {
		applyTurnOutcomeLocked(agreedTurns, false, false, true, false, -8000)
	}
	for ename, mult := range selfLearnState.EngineMultipliers {
		if math.Abs(mult-1.0) > 1e-6 {
			selfLearnMu.Unlock()
			t.Fatalf("全部引擎共识放铳时乘数不应整体坍缩: %s=%.6f", ename, mult)
		}
	}

	// 2) 若仅 heuristic 给出避险不同牌，其余引擎同意放铳：heuristic 上升，几何均值仍锚定在 1.0
	disagreeTurns := []selfLearnTurnRecord{{
		step:       engine.LearnerStep{ChosenTile: cands[0].Tile, Cands: cands},
		chosenTile: cands[0].Tile,
		engineNorm: map[string]float64{"heuristic": 0.2, "greedy": 0.8, "learner": 0.8},
		engineTop:  map[string]int{"heuristic": cands[1].Tile, "greedy": cands[0].Tile, "learner": cands[0].Tile},
	}}
	applyTurnOutcomeLocked(disagreeTurns, false, false, true, false, -8000)
	hMult := selfLearnState.EngineMultipliers["heuristic"]
	gMult := selfLearnState.EngineMultipliers["greedy"]
	lMult := selfLearnState.EngineMultipliers["learner"]
	selfLearnMu.Unlock()

	if hMult <= 1.0 || gMult >= 1.0 || lMult >= 1.0 {
		t.Fatalf("非对称放铳反事实归因方向错误: h=%.4f g=%.4f l=%.4f", hMult, gMult, lMult)
	}
	geo := math.Pow(hMult*gMult*lMult, 1.0/3.0)
	if math.Abs(geo-1.0) > 1e-6 {
		t.Fatalf("引擎乘数几何均值应锚定在 1.0，实际 %.6f", geo)
	}
}

func TestGameViewPrecomputedPopulatedAndOmittedFromJSON(t *testing.T) {
	d := newTestMajsoulData()
	d.selfSeat = 0
	for _, tile := range []int{0, 1, 2, 10, 11, 12, 20, 21, 22, 4, 4, 27, 28, 31} {
		d.counts[tile]++
	}
	seat := 0
	d.msg.Seat = &seat
	d.msg.Tile = "5z"
	d.msg.Operation = &majsoulOperation{OperationList: []majsoulOperationItem{{Type: 1}}}

	view := buildGameView(d)
	if view.Precomputed == nil || view.Precomputed.PlayerInfo == nil {
		t.Fatalf("14张切牌场景 buildGameView 应填充 Precomputed")
	}
	raw, err := json.Marshal(view)
	if err != nil {
		t.Fatalf("json.Marshal(view) error: %v", err)
	}
	rawStr := string(raw)
	if strings.Contains(rawStr, "Precomputed") || strings.Contains(rawStr, "Results14") {
		t.Fatalf("Precomputed 不得随 JSON 序列化给子进程: %s", rawStr)
	}

	if dec, err := heuristicDecideFn(view); err != nil || dec.OpType != 1 || dec.Tile < 0 {
		t.Fatalf("heuristicDecideFn(Precomputed) failed: %+v err=%v", dec, err)
	}
	g := engine.NewGreedyEngine()
	if dec, _, err := g.DecideCandidates(view); err != nil || dec.Tile < 0 {
		t.Fatalf("GreedyEngine.DecideCandidates(Precomputed) failed: %+v err=%v", dec, err)
	}
	lrn := engine.NewLearnerEngine()
	if dec, _, err := lrn.DecideCandidates(view); err != nil || dec.Tile < 0 {
		t.Fatalf("LearnerEngine.DecideCandidates(Precomputed) failed: %+v err=%v", dec, err)
	}
}

func TestSelfLearnOfflinePreservesUnscoredEngines(t *testing.T) {
	saveAndResetSelfLearnForTest(t)

	selfLearnMu.Lock()
	selfLearnState.EngineMultipliers["mortal"] = 1.45
	selfLearnState.EngineMultipliers["akagi"] = 0.82
	selfLearnState.EngineMultipliers["search"] = 1.28
	selfLearnMu.Unlock()

	turns := []selfLearnTurnRecord{
		{
			chosenTile: 27,
			engineNorm: map[string]float64{"heuristic": 1.0, "greedy": 0.2, "learner": 0.8},
			engineTop:  map[string]int{"heuristic": 27, "greedy": 28, "learner": 27},
		},
	}

	selfLearnMu.Lock()
	applyTurnOutcomeLocked(turns, true, true, false, false, 8000)
	mortalM := selfLearnState.EngineMultipliers["mortal"]
	akagiM := selfLearnState.EngineMultipliers["akagi"]
	searchM := selfLearnState.EngineMultipliers["search"]
	selfLearnMu.Unlock()

	if mortalM != 1.45 || akagiM != 0.82 || searchM != 1.28 {
		t.Fatalf("离线无评分引擎倍率不得被衰减或重归一化: mortal=%.4f akagi=%.4f search=%.4f",
			mortalM, akagiM, searchM)
	}
}
