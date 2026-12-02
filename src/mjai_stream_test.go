package main

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/fnyfree/QueHunHelper/engine"
	"github.com/fnyfree/QueHunHelper/util"
)

func TestMajsoulToMJAIStreamTranslation(t *testing.T) {
	ms := newTestMajsoulData()
	ms.selfSeat = 1
	ms.playerNumber = 4
	rd := ms.roundData
	rd.skipOutput = true
	rd.offlineReplay = true
	rd.gameMode = gameModeMatch

	chang, ju, ben, lb := 0, 0, 1, 2
	al := false
	// 1) ActionNewRound（非庄家 13 张，ju=0 → oyaRel = (0-1+4)%4 = 3）
	ms.msg = &majsoulMessage{
		Chang:    &chang,
		Ju:       &ju,
		Ben:      &ben,
		Al:       &al,
		Liqibang: &lb,
		Doras:    []string{"5p"},
		Scores:   []interface{}{float64(24000), float64(27000), float64(25000), float64(24000)},
		Tiles:    []interface{}{"1m", "2m", "3m", "0m", "5m", "6m", "2p", "3p", "4p", "5s", "6s", "7s", "1z"},
	}
	rd.reset(0, 1, 3)
	rd.doraIndicators = []int{13}
	for i := 0; i < 4; i++ {
		rd.scores[i] = 25000
	}
	rd.initMajsoulMJAIStream(nil)

	kid, events := rd.snapshotMJAIStream()
	if kid == 0 || len(events) != 2 {
		t.Fatalf("期望 init 后含 start_kyoku + 庄家摸牌 2 条事件，实际 len=%d kid=%d", len(events), kid)
	}
	if events[0]["type"] != "start_kyoku" || events[0]["oya"] != 3 || events[0]["honba"] != 1 || events[0]["kyotaku"] != 2 {
		t.Fatalf("start_kyoku 字段异常: %+v", events[0])
	}
	scoresSlice, _ := events[0]["scores"].([]int)
	if len(scoresSlice) != 4 || scoresSlice[0] != 27000 || scoresSlice[3] != 24000 {
		t.Fatalf("相对座位 scores 旋转异常: %+v", scoresSlice)
	}
	tehaisSlice, _ := events[0]["tehais"].([][]string)
	if len(tehaisSlice) != 4 || tehaisSlice[0][3] != "5mr" || tehaisSlice[0][12] != "E" {
		t.Fatalf("tehais 赤五/字牌编码异常: %+v", tehaisSlice)
	}
	if events[1]["type"] != "tsumo" || events[1]["actor"] != 3 || events[1]["pai"] != "?" {
		t.Fatalf("庄家首摸事件异常: %+v", events[1])
	}

	// 2) 表情帧（content 非空，zhenting=nil）绝不能被当成他家摸牌
	seat3 := 3
	ms.msg = &majsoulMessage{Seat: &seat3, Content: `{"emo":0}`}
	rd.recordMajsoulMJAIFrame()
	if _, ev2 := rd.snapshotMJAIStream(); len(ev2) != 2 {
		t.Fatalf("表情帧误触发了流事件: %+v", ev2)
	}

	// 3) 庄家（abs seat 0 -> rel actor 3）宣告立直切 7z (手切 moqie=false)
	seat0 := 0
	isLiqi := true
	moqieF := false
	zF := false
	ms.msg = &majsoulMessage{Seat: &seat0, Tile: "7z", IsLiqi: &isLiqi, Moqie: &moqieF, Zhenting: &zF}
	rd.recordMajsoulMJAIFrame()

	// 4) 自家（abs seat 1 -> rel actor 0）摸牌：应先 flush reach_accepted(actor=3)，再追加 tsumo(actor=0, pai=5pr)
	seat1 := 1
	ms.msg = &majsoulMessage{Seat: &seat1, Tile: "0p"}
	rd.recordMajsoulMJAIFrame()

	_, ev4 := rd.snapshotMJAIStream()
	if len(ev4) != 6 {
		t.Fatalf("期望立直+切+立直成立+自家摸牌共 6 条事件，实际 %d: %+v", len(ev4), ev4)
	}
	if ev4[2]["type"] != "reach" || ev4[2]["actor"] != 3 ||
		ev4[3]["type"] != "dahai" || ev4[3]["pai"] != "C" || ev4[3]["tsumogiri"] != false ||
		ev4[4]["type"] != "reach_accepted" || ev4[4]["actor"] != 3 ||
		ev4[5]["type"] != "tsumo" || ev4[5]["actor"] != 0 || ev4[5]["pai"] != "5pr" {
		t.Fatalf("事件序列语义错误: %+v", ev4)
	}

	// 5) 碰 + 加杠 + 暗杠
	seat2 := 2
	ms.msg = &majsoulMessage{Seat: &seat2, Type: 1, Tiles: []interface{}{"5m", "0m", "5m"}, Froms: []int{2, 2, 0}}
	rd.recordMajsoulMJAIFrame()
	ms.msg = &majsoulMessage{Seat: &seat2, Type: majsoulMeldTypeMinkanOrKakan, Tiles: "5m"}
	rd.recordMajsoulMJAIFrame()
	ms.msg = &majsoulMessage{Seat: &seat0, Type: majsoulMeldTypeAnkan, Tiles: "0p"}
	rd.recordMajsoulMJAIFrame()

	_, ev7 := rd.snapshotMJAIStream()
	last3 := ev7[len(ev7)-3:]
	if last3[0]["type"] != "pon" || last3[0]["actor"] != 1 || last3[0]["target"] != 3 {
		t.Fatalf("pon 翻译错误: %+v", last3[0])
	}
	if last3[1]["type"] != "kakan" || last3[1]["pai"] != "5m" {
		t.Fatalf("kakan 翻译错误: %+v", last3[1])
	}
	if last3[2]["type"] != "ankan" || last3[2]["actor"] != 3 {
		t.Fatalf("ankan 翻译错误: %+v", last3[2])
	}

	// 6) 自家岭上摸牌同步翻开新宝牌指示牌：dora 必须排在 tsumo 之前，确保 can_act 落到 tsumo 上
	ms.msg = &majsoulMessage{Seat: &seat1, Tile: "9s", Doras: []string{"5p", "2m"}}
	rd.recordMajsoulMJAIFrame()
	_, ev8 := rd.snapshotMJAIStream()
	last2 := ev8[len(ev8)-2:]
	if last2[0]["type"] != "dora" || last2[0]["dora_marker"] != "2m" || last2[1]["type"] != "tsumo" || last2[1]["pai"] != "9s" {
		t.Fatalf("岭上摸牌宝牌顺序错误（应先 dora 再 tsumo）: %+v", last2)
	}
}

func TestSixEngineCommitteeReplayRealLog(t *testing.T) {
	mortalBin := resolveEngineBinPath("engine-bin/mortal-onnx.exe")
	mortalModel := "engine-bin/models/mortal-s42.onnx"
	akagiBin := resolveEngineBinPath("engine-bin/akagi-bot.exe")
	logPath := filepath.Join("log", "gamedata-20261125-160037.log")
	if mortalBin == "" || akagiBin == "" {
		t.Skip("外部引擎二进制不存在，跳过 6 引擎联合回放测试")
	}
	if _, err := os.Stat(mortalModel); err != nil {
		t.Skip("mortal-s42.onnx 模型不存在，跳过 6 引擎联合回放测试")
	}
	if _, err := os.Stat(logPath); err != nil {
		t.Skip("log/gamedata-20261125-160037.log 不存在，跳过")
	}

	origCfg := gameConf.getEnginesConfig()
	origPool := getEnginePool()
	defer func() {
		configMu.Lock()
		gameConf.Engines = origCfg
		configMu.Unlock()
		if p := getEnginePool(); p != nil && p != origPool {
			p.Close()
		}
		enginePoolMu.Lock()
		enginePool = origPool
		enginePoolMu.Unlock()
		if origPool != nil {
			engine.Use(origPool)
		}
	}()

	on := true
	configMu.Lock()
	gameConf.Engines = EngineConfig{
		Enabled:            true,
		GlobalTimeoutMs:    2500,
		PerEngineTimeoutMs: 2000,
		Weights: map[string]float64{
			"mortal":    2.8,
			"search":    2.0,
			"akagi":     1.8,
			"learner":   1.2,
			"heuristic": 1.0,
			"greedy":    0.5,
		},
		ExternalEngines: []ExternalMJAIEntry{
			{Name: "mortal", Bin: mortalBin, Args: []string{"--model", mortalModel}, Weight: 2.8, FourPlayerOnly: true, Enabled: &on},
			{Name: "akagi", Bin: akagiBin, Weight: 1.8, FourPlayerOnly: false, Enabled: &on},
		},
	}
	configMu.Unlock()

	initEnginePool()
	pool := getEnginePool()
	if pool == nil {
		t.Fatal("initEnginePool returned nil")
	}

	f, err := os.Open(logPath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	ms := newTestMajsoulData()
	ms.roundData.skipOutput = true
	ms.roundData.offlineReplay = true
	if envID := strings.TrimSpace(os.Getenv("QH_TEST_ACCOUNT_ID")); envID != "" {
		if id, perr := strconv.Atoi(envID); perr == nil && id > 0 {
			ms.localAccountID = id
		}
	}

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 2<<20)

	turnsTested := 0
	bothNNCount := 0
	var totalLatency time.Duration

	for sc.Scan() && turnsTested < 150 {
		var wrapper struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(sc.Bytes(), &wrapper) != nil || !strings.HasPrefix(wrapper.Message, "{") {
			continue
		}
		var msg majsoulMessage
		if json.Unmarshal([]byte(wrapper.Message), &msg) != nil {
			continue
		}
		if msg.GameEndResult != nil || msg.NotifyGameEndResult != nil || msg.RawGameEndResult != nil || msg.Hules != nil {
			ms.roundData.mjaiStream = nil
			continue
		}
		ms.msg = &msg
		ms.originJSON = wrapper.Message
		_ = ms.roundData.analysis()

		if ms.selfSeat >= 0 && util.CountOfTiles34(ms.counts)%3 == 2 && (ms.IsSelfNewRoundDealer() || ms.IsSelfDraw() || ms.IsSelfPonChi()) {
			view := buildGameView(ms)
			if len(view.Operations) == 0 {
				view.Operations = []engine.Operation{{Type: 1, Index: 0}}
			}
			t0 := time.Now()
			dec, engines, err := pool.DecideDetailed(view)
			dt := time.Since(t0)
			if err != nil {
				t.Fatalf("turn %d 委员会决策失败: %v", turnsTested, err)
			}
			if dec.OpType != 1 || dec.Tile < 0 || dec.Tile >= 34 || ms.counts[dec.Tile] <= 0 {
				t.Fatalf("turn %d 切牌非法: %+v", turnsTested, dec)
			}
			hasMortal, hasAkagi := false, false
			for _, en := range engines {
				if en == "mortal" {
					hasMortal = true
				} else if en == "akagi" {
					hasAkagi = true
				}
			}
			if hasMortal && hasAkagi {
				bothNNCount++
			} else {
				t.Errorf("turn %d 未同时收到 mortal+akagi 投票，参与引擎=%v", turnsTested, engines)
			}
			if turnsTested > 0 {
				totalLatency += dt
			}
			turnsTested++
		}
	}
	if turnsTested < 10 || bothNNCount != turnsTested {
		t.Fatalf("回放不足或神经网络缺失: turns=%d bothNN=%d", turnsTested, bothNNCount)
	}
	avgMs := float64(totalLatency.Milliseconds()) / float64(turnsTested-1)
	t.Logf("实盘日志 %d 手 6 引擎联合验证通过（mortal+akagi 100%% 命中，热平均耗时 %.1f ms/手）", turnsTested, avgMs)

	// 验证三麻盘面自动切换：akagi 参与投票，mortal 安全跳过
	h3 := make([]int, 34)
	for _, tile := range []int{0, 8, 9, 10, 11, 13, 14, 15, 20, 21, 22, 27, 28, 31} {
		h3[tile]++
	}
	v3 := &engine.GameView{
		Hand34:       h3,
		RoundWind:    27,
		SelfWind:     27,
		Scores:       [4]int{35000, 35000, 35000, 0},
		PlayerNumber: 3,
		Operations:   []engine.Operation{{Type: 1, Index: 0}},
		DrawnTile:    31,
	}
	dec3, engines3, err := pool.DecideDetailed(v3)
	if err != nil {
		t.Fatalf("三麻委员会决策失败: %v", err)
	}
	sawAkagi3, sawMortal3 := false, false
	for _, en := range engines3 {
		if en == "akagi" {
			sawAkagi3 = true
		} else if en == "mortal" {
			sawMortal3 = true
		}
	}
	if !sawAkagi3 || sawMortal3 || dec3.Tile < 0 {
		t.Fatalf("三麻路由不符合预期: tile=%d engines=%v", dec3.Tile, engines3)
	}
}

func TestMJAIStreamOpponentRinshanDoraOrderAndGuards(t *testing.T) {
	ms := newTestMajsoulData()
	ms.selfSeat = 0
	ms.playerNumber = 3
	rd := ms.roundData
	rd.skipOutput = true
	rd.offlineReplay = true
	rd.gameMode = gameModeMatch

	chang, ju, ben := 0, 0, 0
	al := false
	// 1) 三麻开局（含 2 张 0p 与 2 张 5p）
	ms.msg = &majsoulMessage{
		Chang:  &chang,
		Ju:     &ju,
		Ben:    &ben,
		Al:     &al,
		Doras:  []string{"1m"},
		Scores: []interface{}{float64(35000), float64(35000), float64(35000)},
		Tiles:  []interface{}{"1m", "9m", "0p", "0p", "5p", "5p", "1s", "2s", "3s", "4s", "6s", "7s", "8s", "1z"},
	}
	if err := rd.analysis(); err != nil {
		t.Fatalf("init 3p failed: %v", err)
	}
	if rd.mjaiStream == nil {
		t.Fatal("init 后应建立 mjaiStream")
	}

	// 2) 自家三麻 5p 暗杠（应含两张 5pr）
	seat0 := 0
	ms.msg = &majsoulMessage{
		Seat:  &seat0,
		Type:  majsoulMeldTypeAnkan,
		Tiles: []interface{}{"5p"},
	}
	if err := rd.analysis(); err != nil {
		t.Fatalf("3p ankan failed: %v", err)
	}
	_, evsAnkan := rd.snapshotMJAIStream()
	lastAnkan := evsAnkan[len(evsAnkan)-1]
	if lastAnkan["type"] != "ankan" {
		t.Fatalf("期望 ankan 事件，实际 %+v", lastAnkan)
	}
	cons, _ := lastAnkan["consumed"].([]string)
	redCnt := 0
	for _, p := range cons {
		if p == "5pr" {
			redCnt++
		}
	}
	if redCnt != 2 {
		t.Fatalf("三麻 5p 暗杠 consumed 应含 2 张 5pr，实际 %v", cons)
	}

	// 3) 他家岭上摸牌同步翻新 dora：应先落他家 tsumo 再落 dora，随后 dahai
	seat1 := 1
	z0 := false
	ms.msg = &majsoulMessage{
		Seat:     &seat0,
		Zhenting: &z0,
		Doras:    []string{"1m", "9p"},
	}
	if err := rd.analysis(); err != nil {
		t.Fatalf("opp rinshan deal failed: %v", err)
	}
	ms.msg = &majsoulMessage{
		Seat:   &seat1,
		Tile:   "9s",
		Moqie:  &z0,
		IsLiqi: &z0,
		Doras:  []string{"1m", "9p"},
	}
	if err := rd.analysis(); err != nil {
		t.Fatalf("opp dahai failed: %v", err)
	}
	_, evsAfter := rd.snapshotMJAIStream()
	if len(evsAfter) < 3 {
		t.Fatalf("事件过短: %+v", evsAfter)
	}
	n := len(evsAfter)
	if evsAfter[n-3]["type"] != "tsumo" || evsAfter[n-2]["type"] != "dora" || evsAfter[n-1]["type"] != "dahai" {
		t.Fatalf("他家岭上顺序应为 [tsumo -> dora -> dahai]，实际: %v -> %v -> %v",
			evsAfter[n-3]["type"], evsAfter[n-2]["type"], evsAfter[n-1]["type"])
	}

	// 4) selfSeat 漂移应清空 mjaiStream
	ms.selfSeat = 1
	rd.recordMajsoulMJAIFrame()
	if rd.mjaiStream != nil {
		t.Fatal("selfSeat 变化时应清空 mjaiStream")
	}

	// 5) initMajsoulMJAIStream 短牌时不得残留旧流
	rd.mjaiStream = &mjaiKyokuStream{kyokuID: 123}
	ms.msg = &majsoulMessage{Tiles: []interface{}{"1m"}}
	rd.initMajsoulMJAIStream(nil)
	if rd.mjaiStream != nil {
		t.Fatal("短牌 initMajsoulMJAIStream 应清理旧 mjaiStream")
	}
}
