package main

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/fnyfree/QueHunHelper/engine"
	"github.com/fnyfree/QueHunHelper/platform/majsoul/api"
	"github.com/fnyfree/QueHunHelper/platform/majsoul/proto/lq"
	"github.com/fnyfree/QueHunHelper/util"
	"github.com/fnyfree/QueHunHelper/util/model"
)

// TestFindOpCombIndexStandardMajsoulFormat verifies ReqChiPengGang.index semantics:
// 0-based index within the matched opType's Combination slice, not the outer operation_list index.
func TestFindOpCombIndexStandardMajsoulFormat(t *testing.T) {
	op := &majsoulOperation{
		Seat: 0,
		OperationList: []majsoulOperationItem{
			{Type: opTypeChi, Combination: []string{"3m|4m", "4m|6m"}},
			{Type: opTypePon, Combination: []string{"5m|5m"}},
		},
	}

	if got := findOpCombIndex(op, opTypeChi, []string{"3m|4m"}, true); got != 0 {
		t.Fatalf("chi first comb want 0, got %d", got)
	}
	if got := findOpCombIndex(op, opTypeChi, []string{"4m|6m"}, true); got != 1 {
		t.Fatalf("chi second comb want 1, got %d", got)
	}
	if got := findOpCombIndex(op, opTypeChi, []string{"1m|2m"}, true); got != -1 {
		t.Fatalf("chi unmatched exact=true want -1, got %d", got)
	}
	if got := findOpCombIndex(op, opTypeChi, []string{"1m|2m"}, false); got != 0 {
		t.Fatalf("chi unmatched exact=false want 0, got %d", got)
	}
	if got := findOpCombIndex(op, opTypePon, []string{"5m|5m"}, true); got != 0 {
		t.Fatalf("pon after chi must have inner index 0 (not outer index 1), got %d", got)
	}
}

// TestTenpaiFoldNotOverriddenByRiichi ensures that when tactical defense folds on tenpai,
// calcDiscardAction emits a safe discard instead of declaring riichi with the safe/dangerous tile.
func TestTenpaiFoldNotOverriddenByRiichi(t *testing.T) {
	d := &majsoulRoundData{selfSeat: 0}
	d.roundData = newGame(d)
	d.playerNumber = 4
	d.gameMode = gameModeMatch
	d.reset(0, 0, 0)
	d.numRedFives = []int{0, 0, 0}

	// Tenpai hand (cheap, 0 dora): 123m 456p 789s 11z 23p + drawn 5m (discarding 5m reaches tenpai waiting 14p;
	// 1z is genbutsu safe against both riichi players, while 5m is non-suji live dangerous tile).
	hand := []int{0, 1, 2, 12, 13, 14, 24, 25, 26, 27, 27, 10, 11, 4}
	for _, tile := range hand {
		d.counts[tile]++
		d.descLeftCounts(tile)
	}
	d.lastDrawnTile34 = 4
	d.doraIndicators = []int{33} // dora = 31 (white), hand has 0 dora

	// Two opponents riichi late in the round, both discarded 1z (27) so 1z is 100% safe,
	// while 5m (4) is completely unpassed non-suji.
	d.players[0].discardTiles = []int{0, 8, 9, 17, 18, 26, 28, 29, 30, 31, 32, 33}
	for _, opp := range []int{1, 2} {
		d.players[opp].isReached = true
		d.players[opp].discardTiles = []int{27, 0, 8, 9, 17, 18, 26, 28, 29, 30, 31, 32}
		d.players[opp].reachTileAt = 5
		d.players[opp].reachTileAtGlobal = len(d.globalDiscardTiles)
		d.globalDiscardTiles = append(d.globalDiscardTiles, 27)
		for _, dt := range d.players[opp].discardTiles {
			d.descLeftCounts(dt)
		}
	}

	seat := 0
	d.msg = &majsoulMessage{
		Seat: &seat,
		Tile: "5m",
		Operation: &majsoulOperation{
			OperationList: []majsoulOperationItem{
				{Type: opTypeDiscard},
				{Type: opTypeRiichi, Combination: []string{"5m"}},
			},
		},
	}

	act := calcDiscardAction(d, d.msg.Operation)
	if act.ActionType == "riichi" {
		t.Fatalf("folded tenpai must not declare riichi, got %+v", act)
	}
	if act.ActionType != "discard" || act.Tile != "1z" {
		t.Fatalf("expected safe fold discard 1z, got %+v", act)
	}
}

// TestGameRestoreWithRiichiRiskNoPanic verifies rebuildFromGameRestore reconstructs reachTileAtGlobal,
// scores, and atomic mirrors so analysisTilesRisk and updateHUDFromRound never panic.
func TestGameRestoreWithRiichiRiskNoPanic(t *testing.T) {
	riverResetRound()
	defer riverResetRound()

	hh := newTestHandlerWithRoundData()
	gr := &majsoulGameRestore{Snapshot: &majsoulGameSnapshot{
		Chang: 0, Ju: 1, Ben: 2, IndexPlayer: 0,
		Hands: []string{"1m", "2m", "3m", "4p", "5p", "6p", "7s", "8s", "9s", "2m", "2m", "5s", "6s", "9m"},
		Doras: []string{"1m"},
		Players: []*majsoulPlayerSnapshot{
			{Score: 24000, Liqiposition: 0, Qipais: []string{"1z"}},
			{Score: 31000, Liqiposition: 2, Qipais: []string{"9p", "2z", "3z"}},
			{Score: 22000, Liqiposition: 1, Qipais: []string{}}, // degenerate snapshot: empty Qipais
			{Score: 23000, Liqiposition: 0, Qipais: []string{"4z"}},
		},
	}}
	if !hh.rebuildFromGameRestore(gr) {
		t.Fatal("rebuildFromGameRestore returned false")
	}
	d := hh.majsoulRoundData
	if d.scores[0] != 24000 || d.scores[1] != 31000 {
		t.Fatalf("scores not reconstructed: %v", d.scores)
	}
	if d.players[1].reachTileAtGlobal < 0 {
		t.Fatalf("riichi opponent reachTileAtGlobal should be >= 0, got %d", d.players[1].reachTileAtGlobal)
	}
	// players[2] has empty Qipais (degenerate snapshot), so reachTileAtGlobal stays -1;
	// the key invariant is that analysisTilesRisk() handles it safely without out-of-bounds panic.
	if int(currentRoundNumAtomic.Load()) != 1 || int(currentBenNumAtomic.Load()) != 2 {
		t.Fatalf("atomic round/ben mismatch: round=%d ben=%d", currentRoundNumAtomic.Load(), currentBenNumAtomic.Load())
	}

	// Must not panic!
	rt := d.analysisTilesRisk()
	if len(rt) != 4 {
		t.Fatalf("expected 4 risk tables, got %d", len(rt))
	}
	updateHUDFromRound(d, noAction)
}

// TestSelfRiichi14TileHUDNoPanicAndDoraX2Text verifies 14-tile self-riichi HUD does not panic
// and properly displays DoraText (including Dora×2 shadow doras).
func TestSelfRiichi14TileHUDNoPanicAndDoraX2Text(t *testing.T) {
	prevModeID := getCurrentRoomModeID()
	setCurrentRoomModeID(42) // activates isDoraX2Active()
	defer setCurrentRoomModeID(prevModeID)

	d := &majsoulRoundData{selfSeat: 0}
	d.roundData = newGame(d)
	d.playerNumber = 4
	d.gameMode = gameModeMatch
	d.reset(0, 0, 0)
	d.doraIndicators = []int{0} // 1m indicator -> dora 2m, shadow 9m

	// 13-tile tenpai hand (123m 456p 789s 55m 23s waiting 14s) + 14th drawn tile 9p (17)
	for _, tile := range []int{0, 1, 2, 12, 13, 14, 24, 25, 26, 4, 4, 19, 20, 17} {
		d.counts[tile]++
		d.descLeftCounts(tile)
	}
	d.lastDrawnTile34 = 17
	d.players[0].isReached = true
	d.syncAtomicState()

	act := &AutoAction{ActionType: "discard", Tile: "9p", Moqie: true}
	updateHUDFromRound(d, act)
	hud := getLatestHUD()

	if !hud.InMatch {
		t.Fatalf("expected InMatch=true, got %+v", hud)
	}
	if !strings.Contains(hud.DoraText, "双刃·宝×2") {
		t.Fatalf("expected DoraText to contain 双刃·宝×2, got %q", hud.DoraText)
	}
	if !strings.Contains(hud.PrimarySub, "听牌") || !strings.Contains(hud.PrimarySub, "14s") {
		t.Fatalf("expected 14-tile self-riichi HUD to preserve tenpai waits (14s), got PrimarySub=%q", hud.PrimarySub)
	}
}

// TestDoraX2RedFiveMultiplierAndGameView checks that Dora×2 uses RedDoraMultiplier=2
// without corrupting IsOnlyRedFive or losing ShadowTiles/SafeTiles in GameView.
func TestDoraX2RedFiveMultiplierAndGameView(t *testing.T) {
	pi := model.NewSimplePlayerInfo(make([]int, 34), nil)
	pi.HandTiles34[4] = 1
	pi.NumRedFives = []int{1, 0, 0}
	pi.RedDoraMultiplier = 2

	if !pi.IsOnlyRedFive(4) {
		t.Fatal("IsOnlyRedFive(4) must remain true when holding 1 red 5m under Dora×2")
	}
	if got := pi.CountDora(); got != 2 {
		t.Fatalf("CountDora under RedDoraMultiplier=2 want 2, got %d", got)
	}

	prevModeID := getCurrentRoomModeID()
	setCurrentRoomModeID(42) // activates isDoraX2Active()
	defer setCurrentRoomModeID(prevModeID)

	d := &majsoulRoundData{selfSeat: 0}
	d.roundData = newGame(d)
	d.playerNumber = 4
	d.reset(0, 0, 0)
	d.doraIndicators = []int{0}
	d.numRedFives = []int{1, 0, 0}
	d.players[1].isReached = true
	d.players[1].discardTiles = []int{27}
	d.players[1].reachTileAt = 0
	d.players[1].reachTileAtGlobal = 0
	d.globalDiscardTiles = []int{27, 28} // 28 passed after riichi -> safe against players[1]

	view := buildGameView(d)
	if view.RedDoraMultiplier != 2 {
		t.Fatalf("GameView.RedDoraMultiplier want 2, got %d", view.RedDoraMultiplier)
	}
	if len(view.ShadowTiles) == 0 {
		t.Fatal("GameView.ShadowTiles should be populated under Dora×2")
	}
	if view.Opponents[0].SelfWind != d.players[1].selfWindTile {
		t.Fatalf("Opponent[0].SelfWind mismatch: got %d want %d", view.Opponents[0].SelfWind, d.players[1].selfWindTile)
	}
	found27, found28 := false, false
	for _, st := range view.Opponents[0].SafeTiles {
		if st == 27 {
			found27 = true
		}
		if st == 28 {
			found28 = true
		}
	}
	if !found27 || !found28 {
		t.Fatalf("Opponent[0].SafeTiles should include river (27) and post-riichi pass-through (28), got %v", view.Opponents[0].SafeTiles)
	}
	var _ engine.CandidateProvider = (*engine.AkochanEngine)(nil)
}

// TestMeldKeepsYakuPathHonitsu verifies Honitsu/Chinitsu hands with terminals/honors are allowed.
func TestMeldKeepsYakuPathHonitsu(t *testing.T) {
	d := &majsoulRoundData{}
	d.roundData = newGame(d)
	// 13-tile pure souzu + honors hand with terminals (1s, 9s) and non-yakuhai guest winds (2z, 3z):
	// cannot be tanyao, no yakuhai pair, but clearly Honitsu!
	for _, tile := range []int{18, 19, 20, 21, 22, 23, 24, 25, 26, 26, 28, 28, 29} {
		d.counts[tile]++
	}
	if !meldKeepsYakuPath(d, []int{18, 19, 20}) {
		t.Fatal("Honitsu hand calling terminal chi 123s should be allowed by meldKeepsYakuPath")
	}
}

// TestRoundRankAndGapZeroScoreAndThreePlayer verifies 0-point player and 3P seat 3 are ranked properly.
func TestRoundRankAndGapZeroScoreAndThreePlayer(t *testing.T) {
	// 4-player with self at 0 points (not uninitialized!)
	d4 := &majsoulRoundData{selfSeat: 0}
	d4.roundData = newGame(d4)
	d4.playerNumber = 4
	d4.scores = [4]int{0, 25000, 35000, 40000}
	rank, gap := roundRankAndGap(d4.roundData)
	if rank != 4 || gap != 25000 {
		t.Fatalf("4P zero-score player want rank=4 gap=25000, got rank=%d gap=%d", rank, gap)
	}

	// 3-player: players[2] is virtual North seat (selfWindTile=30), players[3] is real opponent with 45000
	d3 := &majsoulRoundData{selfSeat: 0}
	d3.roundData = newGame(d3)
	d3.playerNumber = 3
	d3.players[0].selfWindTile = 27
	d3.players[1].selfWindTile = 28
	d3.players[2].selfWindTile = 30 // virtual North seat in 3P
	d3.players[3].selfWindTile = 29
	d3.scores = [4]int{25000, 35000, 0, 45000}
	rank3, gap3 := roundRankAndGap(d3.roundData)
	if rank3 != 3 || gap3 != 10000 {
		t.Fatalf("3P with who=3 opponent want rank=3 gap=10000, got rank=%d gap=%d", rank3, gap3)
	}
}

// TestProtoBridgeConnIsolation verifies same uint16 idx on two connections do not collide.
func TestProtoBridgeConnIsolation(t *testing.T) {
	makeReq := func(idx uint16, method string) []byte {
		w, err := api.WrapMessage(method, &lq.ReqCommon{})
		if err != nil {
			t.Fatal(err)
		}
		f := make([]byte, 3+len(w))
		f[0] = api.MessageTypeRequest
		binary.LittleEndian.PutUint16(f[1:3], idx)
		copy(f[3:], w)
		return f
	}
	makeResp := func(idx uint16) []byte {
		w, err := api.WrapMessage("", &lq.ResCommon{})
		if err != nil {
			t.Fatal(err)
		}
		f := make([]byte, 3+len(w))
		f[0] = api.MessageTypeResponse
		binary.LittleEndian.PutUint16(f[1:3], idx)
		copy(f[3:], w)
		return f
	}

	const sharedIdx uint16 = 4242
	if _, _, err := decodeMajsoulFrameWithConn("conn-A", makeReq(sharedIdx, ".lq.Lobby.cancelMatch")); err != nil {
		t.Fatalf("req A: %v", err)
	}
	if _, _, err := decodeMajsoulFrameWithConn("conn-B", makeReq(sharedIdx, ".lq.FastTest.syncGame")); err != nil {
		t.Fatalf("req B: %v", err)
	}

	_, nameA, errA := decodeMajsoulFrameWithConn("conn-A", makeResp(sharedIdx))
	_, nameB, errB := decodeMajsoulFrameWithConn("conn-B", makeResp(sharedIdx))
	if errA != nil || nameA != "lq.Lobby.cancelMatch" {
		t.Fatalf("conn-A response want lq.Lobby.cancelMatch, got %q (err=%v)", nameA, errA)
	}
	if errB != nil || nameB != "lq.FastTest.syncGame" {
		t.Fatalf("conn-B response want lq.FastTest.syncGame, got %q (err=%v)", nameB, errB)
	}
}

// TestWireDynamicPackedRepeatedAndSignedInt verifies packed repeated scalar decoding and signed negative int32.
func TestWireDynamicPackedRepeatedAndSignedInt(t *testing.T) {
	var appendVarint func([]byte, uint64) []byte
	appendVarint = func(dst []byte, v uint64) []byte {
		for v >= 0x80 {
			dst = append(dst, byte(v)|0x80)
			v >>= 7
		}
		return append(dst, byte(v))
	}

	// Build packed scores for ActionNewRound (field 6 = repeated int32 scores, wire type 2)
	var packed []byte
	negVal := int64(-3000)
	packed = appendVarint(packed, 25000)
	packed = appendVarint(packed, uint64(negVal)) // negative int32 two's complement
	packed = appendVarint(packed, 30000)
	packed = appendVarint(packed, 48000)

	var wire []byte
	wire = appendVarint(wire, (6<<3)|wireBytes)
	wire = appendVarint(wire, uint64(len(packed)))
	wire = append(wire, packed...)

	decoded, err := dynamicDecodeMessage("lq.ActionNewRound", wire)
	if err != nil {
		t.Fatalf("dynamicDecodeMessage failed: %v", err)
	}
	jb, err := json.Marshal(decoded)
	if err != nil {
		t.Fatalf("json.Marshal failed: %v", err)
	}
	var out struct {
		Scores []int `json:"scores"`
	}
	if err := json.Unmarshal(jb, &out); err != nil {
		t.Fatalf("unmarshal %s: %v", string(jb), err)
	}
	want := []int{25000, -3000, 30000, 48000}
	if len(out.Scores) != len(want) {
		t.Fatalf("scores len=%d (%v), want %v", len(out.Scores), out.Scores, want)
	}
	for i := range want {
		if out.Scores[i] != want[i] {
			t.Fatalf("scores[%d] = %d, want %d (full=%v)", i, out.Scores[i], want[i], out.Scores)
		}
	}
}

// TestLogFilteringIgnoresConsoleLogs verifies game vs console log separation in tailLatestLogByKind.
func TestLogFilteringIgnoresConsoleLogs(t *testing.T) {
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
	_ = os.WriteFile(filepath.Join(logDir, "gamedata-20260101-120000.log"), []byte("{\"message\":\"game-line\"}\n"), 0o644)
	_ = os.WriteFile(filepath.Join(logDir, "gamedata-console-20260101-130000.log"), []byte("[01-01 13:00:00] legacy-console\n"), 0o644)
	_ = os.WriteFile(filepath.Join(logDir, "console-20260101-140000.log"), []byte("[01-01 14:00:00] new-console\n"), 0o644)

	gFile, gLines := tailLatestLogByKind(50, "game")
	if gFile != "gamedata-20260101-120000.log" || len(gLines) != 1 || !strings.Contains(gLines[0], "game-line") {
		t.Fatalf("game log should ignore gamedata-console-*, got file=%q lines=%v", gFile, gLines)
	}

	cFile, cLines := tailLatestLogByKind(50, "console")
	if cFile != "console-20260101-140000.log" || len(cLines) != 1 || !strings.Contains(cLines[0], "new-console") {
		t.Fatalf("console log should pick console-*.log, got file=%q lines=%v", cFile, cLines)
	}
}

// TestEmbeddedScriptsAuditInvariants guards key passive HUD invariants against regressions.
func TestEmbeddedScriptsAuditInvariants(t *testing.T) {
	for _, needle := range []string{
		"setHtmlIfChanged",
		"clampPanelToViewport",
	} {
		if !strings.Contains(embedBotJS, needle) {
			t.Errorf("embedBotJS missing expected symbol %q", needle)
		}
	}
	for _, forbidden := range []string{
		"WebSocket.prototype.send",
		"window.WebSocket",
		"__qhSendFrame",
		"__qhOutSeq",
		"syncGame",
		"resync_game",
		"__qhStartMatch",
		"__qhSendAction",
		"__qhExecNow",
		"__qhConfirm",
		"__qhClearLeaving",
		"startUnifiedMatch",
		"createRoom",
		"addRoomRobot",
		"pause_toggle",
		"play_once",
		"loop_toggle",
		"__qhRecentInFrames",
	} {
		if strings.Contains(embedBotJS, forbidden) {
			t.Errorf("embedBotJS must not contain auto-play/auto-match/injection symbol %q", forbidden)
		}
	}
}

func TestAuditClearedAtStopsBackfillResurrection(t *testing.T) {
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	if err := os.Chdir(tmp); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(origWD) }()

	origStatsFile := statsFile
	origGlobal := globalStats
	statsFile = filepath.Join(tmp, "stats.json")
	globalStats = &SessionStats{StartTime: time.Now()}
	clearAllLedgerHistory()
	defer func() {
		statsFile = origStatsFile
		globalStats = origGlobal
		clearAllLedgerHistory()
	}()

	// 清空历史：写入当前 cleared_at 水位线到 stats.json
	resetGlobalStats()
	clearAllLedgerHistory()
	cleared := getStatsClearedAt()
	if cleared.IsZero() {
		t.Fatal("resetGlobalStats should record non-zero ClearedAt watermark")
	}

	// 验证磁盘重启重新加载后保留 ClearedAt，并拒绝把清空前日志回填复活
	globalStats = &SessionStats{StartTime: time.Now()}
	loadStats()
	if getStatsClearedAt().IsZero() {
		t.Fatal("loadStats should restore ClearedAt watermark from stats.json")
	}

	logDir := filepath.Join(tmp, "log")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatal(err)
	}
	oldTS := cleared.Add(-2 * time.Minute).Format(time.RFC3339Nano)
	newTS := cleared.Add(2 * time.Second).Format(time.RFC3339Nano)
	oldMsg := `{"result":{"players":[{"seat":0,"total_point":12000,"part_point_1":37000,"grading_score":30,"gold":0},{"seat":1,"total_point":-12000,"part_point_1":13000,"grading_score":0,"gold":0}]}}`
	newMsg := `{"result":{"players":[{"seat":0,"total_point":22000,"part_point_1":47000,"grading_score":50,"gold":100},{"seat":1,"total_point":-22000,"part_point_1":3000,"grading_score":0,"gold":0}]}}`

	logContent := fmt.Sprintf(
		"{\"time\":%q,\"message\":%q}\n{\"time\":%q,\"message\":%q}\n",
		oldTS, oldMsg, newTS, newMsg,
	)
	todayName := "gamedata-" + time.Now().Format("20060102") + "-120000.log"
	if err := os.WriteFile(filepath.Join(logDir, todayName), []byte(logContent), 0o644); err != nil {
		t.Fatal(err)
	}

	backfillLedgerFromRecentLogs()
	_, matches, _, _ := getLedgerSnapshot()
	if len(matches) != 1 || matches[0].ScoreDelta != 22000 {
		t.Fatalf("expected only post-clear match (score_delta=22000), got %+v", matches)
	}
}

func TestAuditSeatOrderRankAndFriendshipPersist(t *testing.T) {
	dir := t.TempDir()
	origStatsFile := statsFile
	origGlobal := globalStats
	statsFile = filepath.Join(dir, "stats.json")
	globalStats = &SessionStats{StartTime: time.Now()}
	clearAllLedgerHistory()
	atomic.StoreInt64(&lastGameEndHandledAt, 0)
	defer func() {
		statsFile = origStatsFile
		globalStats = origGlobal
		clearAllLedgerHistory()
		atomic.StoreInt64(&lastGameEndHandledAt, 0)
	}()

	// 1. 按座位序（0..3）而非顺位序返回的终局数据：自家 seat 0 总分排第 3 名
	d := &majsoulRoundData{selfSeat: 0}
	d.msg = &majsoulMessage{
		RawGameEndResult: &majsoulGameEndResult{
			Players: []struct {
				Seat         int `json:"seat"`
				TotalPoint   int `json:"total_point"`
				PartPoint1   int `json:"part_point_1"`
				Gold         int `json:"gold"`
				GradingScore int `json:"grading_score"`
			}{
				{Seat: 0, TotalPoint: -15000, PartPoint1: 10000, GradingScore: -10, Gold: 0},
				{Seat: 1, TotalPoint: 45000, PartPoint1: 45000, GradingScore: 80, Gold: 0},
				{Seat: 2, TotalPoint: 5000, PartPoint1: 30000, GradingScore: 20, Gold: 0},
				{Seat: 3, TotalPoint: -35000, PartPoint1: 15000, GradingScore: -40, Gold: 0},
			},
		},
	}
	d.HandleGameEnd()

	_, matches, _, _ := getLedgerSnapshot()
	if len(matches) != 1 || matches[0].Rank != 3 {
		t.Fatalf("seat-ordered GameEndResult rank want 3, got %+v", matches)
	}

	// 同 10s 窗口内 event_handler 的 handleGameEndResult 必须共享去重，不得双计
	handleGameEndResult([]byte(`{"result":{"players":[{"seat":0,"total_point":-15000,"gold":500}]}}`))
	if gp := globalStats.ToResponse().GamesPlayed; gp != 1 {
		t.Fatalf("event_handler must share 10s dedupe window with HandleGameEnd, got games_played=%d", gp)
	}

	// 2. 好感度增量必须写入 stats.json，重启后不丢失
	msgFriend := &majsoulMessage{
		RawFriendChange: []byte(`{"friendship":{"cur_friendship":120,"delta_friendship":7}}`),
	}
	dF := &majsoulRoundData{msg: msgFriend}
	if !dF.IsFriendshipChange() {
		t.Fatal("IsFriendshipChange should detect delta friendship payload")
	}
	dF.HandleFriendshipChange()
	if g := globalStats.ToResponse().FriendshipGained; g != 7 {
		t.Fatalf("FriendshipGained want 7, got %d", g)
	}

	globalStats = &SessionStats{StartTime: time.Now()}
	loadStats()
	if g := globalStats.ToResponse().FriendshipGained; g != 7 {
		t.Fatalf("reloaded FriendshipGained after HandleFriendshipChange want 7, got %d", g)
	}
}

func TestAuditDecisionsDiskCache(t *testing.T) {
	origDecFile := decisionsFile
	decisionsFile = filepath.Join(t.TempDir(), "decisions.jsonl")
	defer func() {
		decisionsFile = origDecFile
		clearDecisionsDisk()
	}()
	clearDecisionsDisk()

	row := `{"time":"2026-11-23T14:00:00.000","seat":0,"round":1,"ben":0,"source":"server","action":{"action_type":"discard","tile":"1m","delay_ms":800}}` + "\n"
	if err := os.WriteFile(decisionsFile, []byte(row), 0o644); err != nil {
		t.Fatal(err)
	}
	tot, srv, _, _, _ := auditDecisionsDisk()
	if tot != 1 || srv != 1 {
		t.Fatalf("initial disk audit want total=1 server=1, got total=%d server=%d", tot, srv)
	}
	// 再次调用命中缓存应保持一致
	tot2, srv2, _, _, _ := auditDecisionsDisk()
	if tot2 != 1 || srv2 != 1 {
		t.Fatalf("cached disk audit mismatch: total=%d server=%d", tot2, srv2)
	}
	// 清空磁盘后缓存必须立即失效归零
	clearDecisionsDisk()
	tot3, srv3, _, _, _ := auditDecisionsDisk()
	if tot3 != 0 || srv3 != 0 {
		t.Fatalf("after clearDecisionsDisk audit want 0/0, got %d/%d", tot3, srv3)
	}
}

func TestBindServerListenerAutoFallback(t *testing.T) {
	// 1. 活跃监听端口（已有实例在 Listen）必须拒绝顺延，防止重复双开
	activeLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen active port failed: %v", err)
	}
	defer activeLn.Close()
	activePort := activeLn.Addr().(*net.TCPAddr).Port
	if lnFail, pFail, errFail := bindServerListener("127.0.0.1", activePort); errFail == nil {
		if lnFail != nil {
			_ = lnFail.Close()
		}
		t.Fatalf("active listening port %d should refuse fallback, got port=%d", activePort, pFail)
	}

	// 2. 仅 Bind 未 Listen 的 Bound 套接字（模拟 verge-mihomo 占口 / 权限保留口）：
	// DialTimeout 不可达且 Listen 失败，bindServerListener 必须自动顺延到可用端口
	var fd syscall.Handle = syscall.InvalidHandle
	var boundPort int
	for attempt := 0; attempt < 4; attempt++ {
		h, serr := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, syscall.IPPROTO_TCP)
		if serr != nil {
			t.Fatalf("syscall.Socket failed: %v", serr)
		}
		sa := &syscall.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}, Port: 0}
		if berr := syscall.Bind(h, sa); berr != nil {
			_ = syscall.Closesocket(h)
			t.Fatalf("syscall.Bind failed: %v", berr)
		}
		gs, gerr := syscall.Getsockname(h)
		if gerr != nil {
			_ = syscall.Closesocket(h)
			t.Fatalf("syscall.Getsockname failed: %v", gerr)
		}
		p := gs.(*syscall.SockaddrInet4).Port
		if p < 65450 {
			fd = h
			boundPort = p
			break
		}
		_ = syscall.Closesocket(h)
	}
	if fd == syscall.InvalidHandle || boundPort == 0 {
		t.Fatal("failed to allocate bound non-listening port < 65450")
	}
	defer syscall.Closesocket(fd)

	lnFallback, actualPort, err := bindServerListener("127.0.0.1", boundPort)
	if err != nil {
		t.Fatalf("bindServerListener(%d) fallback failed: %v", boundPort, err)
	}
	defer lnFallback.Close()
	if actualPort <= boundPort || actualPort > boundPort+80 {
		t.Fatalf("expected fallback port in (%d, %d], got %d", boundPort, boundPort+80, actualPort)
	}
}

func TestAuditPostGameSettlementAndFinishReward(t *testing.T) {
	dir := t.TempDir()
	origStatsFile := statsFile
	origGlobal := globalStats
	statsFile = filepath.Join(dir, "stats.json")
	globalStats = &SessionStats{StartTime: time.Now()}

	defer func() {
		statsFile = origStatsFile
		globalStats = origGlobal
	}()

	// 实盘 NotifyGameFinishReward 动态 wire 解码载荷应提取 field_5.field_3=+140 好感经验
	rawReward := `{"field_1":8,"field_2":{"field_1":{"field_1":10401,"field_2":1832},"field_2":{"field_1":10401,"field_2":1898}},"field_3":{"field_1":2,"field_2":210,"field_3":470,"field_4":0},"field_5":{"field_1":902,"field_2":42,"field_3":140,"field_4":1}}`
	var msgReward majsoulMessage
	if err := json.Unmarshal([]byte(rawReward), &msgReward); err != nil {
		t.Fatalf("unmarshal finish reward failed: %v", err)
	}
	dReward := &majsoulRoundData{msg: &msgReward}
	if !dReward.IsFriendshipChange() {
		t.Fatal("IsFriendshipChange should detect NotifyGameFinishReward field_5.field_3")
	}
	dReward.HandleFriendshipChange()
	if got := globalStats.ToResponse().FriendshipGained; got != 140 {
		t.Fatalf("FriendshipGained want 140, got %d", got)
	}
}

func TestAuditYakulessTenpaiPreventionAndEscape(t *testing.T) {
	// Case 1 (18:53:41): 113888m 13456p 66z（东1南家），上家打 2m。
	// 虽然手里有 66z 对子，但 13m 吃 2m 后仅剩 4 面子+66z雀头（切1m后听无役2p，和率0%），必须拒绝鸣牌。
	hand1 := map[int]int{0: 2, 2: 1, 7: 3, 9: 1, 11: 1, 12: 1, 13: 1, 14: 1, 32: 2}
	d1 := newMeldTestData(hand1, nil, 1) // 2m
	d1.roundWindTile = 27
	d1.players[0].selfWindTile = 28
	d1.msg.Operation = &majsoulOperation{OperationList: []majsoulOperationItem{
		{Type: opTypeChi, Combination: []string{"1m|3m"}},
	}}
	act1 := calcMeldAction(d1, 1, false, 3, d1.msg.Operation)
	if act1.ActionType != "pass" {
		t.Fatalf("Case 1 (18:53:41) must pass 13m chi 2m into 0%% yaku-less tenpai, got %+v", act1)
	}

	// Case 2 (18:54:52): 888m 13456p 66z # 123m（已处于 0% 无役听牌），上家打 6z（发）。
	// 必须允许同向听（0->0）碰发，立即转入 53% 和率的役牌听牌。
	hand2 := map[int]int{7: 3, 9: 1, 11: 1, 12: 1, 13: 1, 14: 1, 32: 2}
	melds2 := []*model.Meld{{MeldType: model.MeldTypeChi, Tiles: []int{0, 1, 2}}}
	d2 := newMeldTestData(hand2, melds2, 32) // 6z
	d2.roundWindTile = 27
	d2.players[0].selfWindTile = 28
	d2.msg.Operation = &majsoulOperation{OperationList: []majsoulOperationItem{
		{Type: opTypePon, Combination: []string{"6z|6z"}},
	}}
	act2 := calcMeldAction(d2, 32, false, 3, d2.msg.Operation)
	if act2.ActionType != "pon" {
		t.Fatalf("Case 2 (18:54:52) must pon 6z to escape yaku-less tenpai (0->0 upgrade), got %+v", act2)
	}

	// Case 3 (18:54:00): 7888m 13456p 66z # 123m（自摸后14张，余45枚）。
	// 切 7m 虽为 0 向听但 0% 无役，simpleBestDiscardTile 不得再切 7m，应主动拆听退向保留役牌/顺子有役路线。
	d3 := newTestMajsoulData()
	d3.roundWindTile = 27
	d3.players[0].selfWindTile = 28
	d3.players[0].melds = []*model.Meld{{MeldType: model.MeldTypeChi, Tiles: []int{0, 1, 2}}}
	for _, t34 := range []int{0, 1, 2, 6, 7, 7, 7, 9, 11, 12, 13, 14, 32, 32} {
		if d3.leftCounts[t34] > 0 {
			d3.leftCounts[t34]--
		}
	}
	for _, t34 := range []int{6, 7, 7, 7, 9, 11, 12, 13, 14, 32, 32} {
		d3.counts[t34]++
	}
	pi3 := d3.roundData.newModelPlayerInfo()
	shanten3, res3, incRes3 := util.CalculateShantenWithImproves14(pi3)
	if shanten3 != 0 || len(res3) == 0 || len(incRes3) == 0 {
		t.Fatalf("Case 3 precondition failed: shanten=%d res=%d inc=%d", shanten3, len(res3), len(incRes3))
	}
	chosen3 := simpleBestDiscardTileFromResults(pi3, shanten3, res3, incRes3)
	if chosen3 == 6 { // 6 == 7m
		t.Fatalf("Case 3 (18:54:00) should dismantle yaku-less tenpai instead of discarding 7m, got tile=%s", util.Tile34ToStr(chosen3))
	}
}

func TestRegressionEpochCancellation(t *testing.T) {
	origDecFile := decisionsFile
	decisionsFile = filepath.Join(t.TempDir(), "decisions.jsonl")
	origEpoch := decisionEpoch.Load()
	defer func() {
		clearDecisionsHistory()
		decisionsFile = origDecFile
		decisionEpoch.Store(origEpoch)
	}()
	clearDecisionsHistory()

	// pickCurrentAction 应把被覆盖与跨代际丢弃的建议标为 cancelled
	ep := decisionEpoch.Load()
	a1 := &AutoAction{ActionType: "discard", Tile: "2m", epoch: ep}
	id1 := recordDecisionComputed(a1, 1, 0)
	a2 := &AutoAction{ActionType: "discard", Tile: "3m", epoch: ep}
	id2 := recordDecisionComputed(a2, 1, 0)
	ch := make(chan *AutoAction, 4)
	ch <- a2
	got := pickCurrentAction(a1, ch)
	if got != a2 {
		t.Fatalf("expected latest action a2, got %+v", got)
	}
	decisionEpoch.Add(1)
	if dropped := pickCurrentAction(a2, make(chan *AutoAction)); dropped != nil {
		t.Fatalf("expected nil on epoch mismatch, got %+v", dropped)
	}
	statusByID := map[int64]string{}
	for _, d := range getDecisions() {
		statusByID[d.ID] = d.DeliveryStatus
	}
	if statusByID[id1] != "cancelled" || statusByID[id2] != "cancelled" {
		t.Fatalf("expected superseded id1=%q and stale id2=%q to be cancelled", statusByID[id1], statusByID[id2])
	}
}

func TestRegressionDebugModeKeepsPanicRecovery(t *testing.T) {
	origDebug := debugMode.Load()
	defer setDebugMode(origDebug)

	setDebugMode(true)
	// 开启 debug_log 后，descLeftCounts(<0)/analysis() 仍应安全恢复而非崩溃进程
	rd := newGame(nil)
	rd.leftCounts[0] = 0
	rd.descLeftCounts(0)
	if err := rd.analysis(); err != nil {
		t.Fatalf("expected recovered nil error from analysis(), got %v", err)
	}
	if got := getAnalysisCache(-1); got != nil {
		t.Fatalf("expected nil cache for seat -1")
	}
	if got := getAnalysisCache(999); got != nil {
		t.Fatalf("expected nil cache for out-of-range seat 999")
	}
}

func TestRegressionDoraX2RoomModeToggle(t *testing.T) {
	origModeID := getCurrentRoomModeID()
	defer setCurrentRoomModeID(origModeID)

	setCurrentRoomModeID(42)
	if !isDoraX2Active() {
		t.Fatal("expected room mode 42 to activate dora x2")
	}
	setCurrentRoomModeID(0)
	if isDoraX2Active() {
		t.Fatal("expected room mode 0 to deactivate dora x2")
	}
}

func TestRegressionEngineLeftDrawRedFiveHonitsuAndHUD(t *testing.T) {
	// 1) GameView LeftDrawCount + HasLeftDraw 优先于 LeftTileCount
	view := &engine.GameView{
		Hand34:        make([]int, 34),
		LeftTileCount: 55,
		LeftDrawCount: 11,
		HasLeftDraw:   true,
	}
	if got := gameViewToPlayerInfo(view).LeftDrawTilesCount; got != 11 {
		t.Fatalf("LeftDrawTilesCount want 11, got %d", got)
	}
	viewZero := &engine.GameView{
		Hand34:        make([]int, 34),
		LeftTileCount: 40,
		LeftDrawCount: 0,
		HasLeftDraw:   true,
	}
	if got := gameViewToPlayerInfo(viewZero).LeftDrawTilesCount; got != 0 {
		t.Fatalf("LeftDrawTilesCount want 0 when HasLeftDraw=true, got %d", got)
	}

	// 2) HandRedFives 区分副露赤5与手牌赤5
	hand := make([]int, 34)
	hand[4] = 1 // 手中仅 1 张黑 5m，副露有 1 张赤 5m
	pi := &model.PlayerInfo{
		HandTiles34:  hand,
		NumRedFives:  []int{1, 0, 0},
		HandRedFives: []int{0, 0, 0},
	}
	if pi.IsOnlyRedFive(4) {
		t.Fatal("IsOnlyRedFive should be false when red 5m is in melds, not closed hand")
	}
	pi.HandRedFives[0] = 1
	if !pi.IsOnlyRedFive(4) {
		t.Fatal("IsOnlyRedFive should be true when closed hand holds the red 5m")
	}
	pi.DiscardTile(4, true)
	if pi.NumRedFives[0] != 0 || pi.HandRedFives[0] != 0 {
		t.Fatalf("DiscardTile red 5m want both 0, got num=%d hand=%d", pi.NumRedFives[0], pi.HandRedFives[0])
	}
	pi.UndoDiscardTile(4, true)
	if pi.NumRedFives[0] != 1 || pi.HandRedFives[0] != 1 {
		t.Fatalf("UndoDiscardTile red 5m want both 1, got num=%d hand=%d", pi.NumRedFives[0], pi.HandRedFives[0])
	}

	// 3) meldKeepsHonitsuPathWithDiscard 正确扣除鸣牌后打出的孤张他色牌
	hCounts := make([]int, 34)
	for _, idx := range []int{0, 1, 2, 3, 4, 5, 6, 7, 13, 27, 27, 28, 28} { // 13 is 5p
		hCounts[idx]++
	}
	if meldKeepsHonitsuPathWithDiscard(hCounts, nil, []int{8, 6, 7}, -1) {
		t.Fatal("without postDiscard, 5p in hand should keep honitsu false")
	}
	if !meldKeepsHonitsuPathWithDiscard(hCounts, nil, []int{8, 6, 7}, 13) {
		t.Fatal("with postDiscard=5p, pure m+z hand should satisfy honitsu")
	}

	// 4) HUD 对退向/防守首推切牌必须标注 IsBest 并置顶
	d := &majsoulRoundData{selfSeat: 0}
	d.roundData = newGame(d)
	d.playerNumber = 4
	d.gameMode = gameModeMatch
	d.reset(0, 0, 0)
	d.numRedFives = make([]int, 3)
	for _, tile := range []int{0, 1, 2, 3, 12, 13, 14, 19, 20, 21, 24, 25, 31, 31} {
		d.counts[tile]++
		d.descLeftCounts(tile)
	}
	act := &AutoAction{
		ActionType: "discard",
		Tile:       "7s", // 拆 78s（incResults14 退向防守牌）
		OpType:     opTypeDiscard,
		Reason:     "防守兜牌",
	}
	updateHUDFromRound(d, act)
	hud := getLatestHUD()
	if len(hud.Candidates) == 0 || !hud.Candidates[0].IsBest || hud.Candidates[0].Tile != "7s" {
		t.Fatalf("expected top HUD candidate IsBest with tile 7s, got %+v", hud.Candidates)
	}
}

func TestRegressionRewriteModTimeRankStatsAndMeldStats(t *testing.T) {
	// 1) rewriteFileLines 无改动时跳过且保留 ModTime，有改动时也保留原 ModTime
	tmpLog := filepath.Join(t.TempDir(), "test.log")
	if err := os.WriteFile(tmpLog, []byte("hello world\n"), 0644); err != nil {
		t.Fatal(err)
	}
	oldMod := time.Now().Add(-72 * time.Hour).Truncate(time.Second)
	if err := os.Chtimes(tmpLog, oldMod, oldMod); err != nil {
		t.Fatal(err)
	}
	rewriteFileLines(tmpLog, func(line []byte) []byte { return line })
	fi1, err := os.Stat(tmpLog)
	if err != nil || !fi1.ModTime().Equal(oldMod) {
		t.Fatalf("unchanged rewriteFileLines altered ModTime: got %v want %v (err=%v)", fi1.ModTime(), oldMod, err)
	}
	rewriteFileLines(tmpLog, func(line []byte) []byte { return []byte("scrubbed\n") })
	fi2, err := os.Stat(tmpLog)
	if err != nil || !fi2.ModTime().Equal(oldMod) {
		t.Fatalf("changed rewriteFileLines did not preserve ModTime: got %v want %v (err=%v)", fi2.ModTime(), oldMod, err)
	}

	// 2) calcGameEndPlayerRank 同分按 Seat 小者优先，不依赖数组顺序
	res := &majsoulGameEndResult{}
	res.Players = append(res.Players,
		struct {
			Seat         int `json:"seat"`
			TotalPoint   int `json:"total_point"`
			PartPoint1   int `json:"part_point_1"`
			Gold         int `json:"gold"`
			GradingScore int `json:"grading_score"`
		}{Seat: 2, TotalPoint: 1000, PartPoint1: 26000},
		struct {
			Seat         int `json:"seat"`
			TotalPoint   int `json:"total_point"`
			PartPoint1   int `json:"part_point_1"`
			Gold         int `json:"gold"`
			GradingScore int `json:"grading_score"`
		}{Seat: 0, TotalPoint: 1000, PartPoint1: 26000},
	)
	if rSeat0 := calcGameEndPlayerRank(res, 1); rSeat0 != 1 {
		t.Fatalf("seat 0 tied at index 1 should be rank 1, got %d", rSeat0)
	}
	if rSeat2 := calcGameEndPlayerRank(res, 0); rSeat2 != 2 {
		t.Fatalf("seat 2 tied at index 0 should be rank 2, got %d", rSeat2)
	}

	// 3) SessionStats.RecordMatchSummary 单次锁定单次快照原子落盘
	origStatsFile := statsFile
	statsFile = filepath.Join(t.TempDir(), "stats.json")
	defer func() { statsFile = origStatsFile }()
	ss := &SessionStats{StartTime: time.Now()}
	ss.RecordMatchSummary(150, 10, 18000, 45, true)
	if ss.GamesPlayed != 1 || ss.GamesWon != 1 || ss.ScoreDelta != 18000 || ss.GradingDelta != 45 || len(ss.history) != 1 {
		t.Fatalf("RecordMatchSummary unexpected state: %+v history=%d", ss, len(ss.history))
	}

	// 4) computeMeldStats 读取 .1 轮转文件、跳过 hint_only、排除 ankan、仅对非负 dt 去重并支持 decision_id 去重
	origDecFile := decisionsFile
	dir := t.TempDir()
	decisionsFile = filepath.Join(dir, "decisions.jsonl")
	defer func() {
		clearDecisionsHistory()
		decisionsFile = origDecFile
	}()
	clearDecisionsHistory()

	rotContent := strings.Join([]string{
		`{"time":"2026-11-24T10:00:00.000","decision_id":10,"source":"server","action":{"action_type":"chi","tile":"3m","delay_ms":500}}`,
		`{"time":"2026-11-24T10:00:01.000","decision_id":10,"source":"protocol","action":{"action_type":"chi","tile":"3m","delay_ms":500}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(decisionsFile+".1", []byte(rotContent), 0644); err != nil {
		t.Fatal(err)
	}
	mainContent := strings.Join([]string{
		`{"time":"2026-11-24T10:01:00.000","hint_only":true,"source":"server","action":{"action_type":"pon","tile":"5z","delay_ms":0}}`,
		`{"time":"2026-11-24T10:02:00.000","decision_id":11,"source":"server","action":{"action_type":"ankan","tile":"1z","delay_ms":400}}`,
		`{"time":"2026-11-24T10:03:00.000","source":"server","action":{"action_type":"pass","tile":"2p","pass_reason":"no-improve","delay_ms":300}}`,
		`{"time":"2026-11-24T09:50:00.000","source":"server","action":{"action_type":"pass","tile":"2p","pass_reason":"no-improve","delay_ms":300}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(decisionsFile, []byte(mainContent), 0644); err != nil {
		t.Fatal(err)
	}
	ms := computeMeldStats()
	if ms.Chi != 1 || ms.Pon != 0 || ms.MeldExecuted != 1 || ms.Pass != 2 {
		t.Fatalf("unexpected meldstats: %+v", ms)
	}
}

func TestTactical1ShantenRiichiDefense(t *testing.T) {
	d := newTestMajsoulData()
	d.selfSeat = 0
	// 123m 566m 234p 78p 1z1z 5s（14 张，1 向听；5s 为绝对孤张进攻切牌，1z 为立直家现物）
	for _, tile := range []int{0, 1, 2, 4, 5, 5, 10, 11, 12, 15, 16, 27, 27, 22} {
		d.counts[tile]++
		d.descLeftCounts(tile)
	}
	// 自家已巡至第 12 巡，且 22(5s) 对立直家为高危无筋生张、27(1z) 为现物
	for i := 0; i < 11; i++ {
		d.players[0].discardTiles = append(d.players[0].discardTiles, 0)
	}
	oppRiver := []int{0, 8, 9, 17, 18, 26, 27, 28, 29, 30, 31, 32, 33, 1, 7}
	d.players[1].isReached = true
	d.players[1].discardTiles = append([]int(nil), oppRiver...)
	d.players[1].reachTileAtGlobal = len(oppRiver) - 1
	d.globalDiscardTiles = append([]int(nil), oppRiver...)
	d.roundData.dealer = 1 // 亲家立直场景

	pi := d.roundData.newModelPlayerInfo()
	shanten, results14, _ := d.roundData.cachedShanten14(pi)
	if shanten != 1 || len(results14) == 0 {
		t.Fatalf("前置手牌应为 1 向听: shanten=%d len=%d", shanten, len(results14))
	}
	attackTile := results14[0].DiscardTile
	rt := d.roundData.cachedRiskTables()
	mixed := rt.mixedRiskTable()
	if mixed[attackTile] < 6.0 || mixed[27] > 0.5 {
		t.Fatalf("前置危险度异常: attack=%s(%.2f) safe1z=%.2f", util.Tile34ToStr(attackTile), mixed[attackTile], mixed[27])
	}

	chosen, folded := selectTacticalDiscardTile(d, pi, shanten, results14, attackTile)
	if !folded || chosen == attackTile || mixed[chosen] > 3.0 {
		t.Fatalf("亲家晚巡立直下一向听面对高危生张应兜牌/弃和: folded=%v chosen=%s(risk=%.2f) attack=%s(risk=%.2f)",
			folded, util.Tile34ToStr(chosen), mixed[chosen], util.Tile34ToStr(attackTile), mixed[attackTile])
	}
}

func TestRebuildGameRestoreChronologicalGlobalDiscards(t *testing.T) {
	h := &mjHandler{majsoulRoundData: newTestMajsoulData()}
	ok := h.rebuildFromGameRestore(&majsoulGameRestore{
		Snapshot: &majsoulGameSnapshot{
			Chang:       0,
			Ju:          0,
			Ben:         0,
			IndexPlayer: 0,
			Doras:       []string{"1m"},
			Hands:       []string{"1m", "2m", "3m", "4p", "5p", "6p", "7s", "8s", "9s", "1z", "2z", "3z", "4z"},
			Players: []*majsoulPlayerSnapshot{
				{Score: 25000, Qipais: []string{"1m", "9m"}},
				{Score: 25000, Qipais: []string{"1p", "9p"}, Liqiposition: 1},
				{Score: 25000, Qipais: []string{"1s", "9s"}},
				{Score: 25000, Qipais: []string{"1z", "2z"}},
			},
		},
	})
	if !ok {
		t.Fatal("rebuildFromGameRestore 应成功")
	}
	d := h.majsoulRoundData.roundData
	// 轮次交错应为: seat0(1m), seat1(1p), seat2(1s), seat3(1z), seat0(9m), seat1(9p), seat2(9s), seat3(2z)
	want := []int{0, 9, 18, 27, 8, 17, 26, 28}
	if len(d.globalDiscardTiles) != len(want) {
		t.Fatalf("globalDiscardTiles 长度=%d want %d", len(d.globalDiscardTiles), len(want))
	}
	for i, w := range want {
		if d.globalDiscardTiles[i] != w {
			t.Fatalf("globalDiscardTiles[%d]=%d want %d (full=%v)", i, d.globalDiscardTiles[i], w, d.globalDiscardTiles)
		}
	}
	if d.players[1].reachTileAtGlobal != 1 {
		t.Fatalf("立直宣言全局索引应为 1，实际 %d", d.players[1].reachTileAtGlobal)
	}

	// 三麻 selfSeat=2 重建应按 mod 4 映射，与 core.go / parseWho 一致
	h3 := &mjHandler{majsoulRoundData: newTestMajsoulData()}
	if !h3.rebuildFromGameRestore(&majsoulGameRestore{
		Snapshot: &majsoulGameSnapshot{
			Chang:       0,
			Ju:          0,
			Ben:         0,
			IndexPlayer: 2,
			Doras:       []string{"1m"},
			Hands:       []string{"1m", "9m", "1p", "2p", "3p", "4p", "5p", "6p", "7p", "8p", "9p", "1s", "2s"},
			Players: []*majsoulPlayerSnapshot{
				{Score: 41000, Qipais: []string{"1m"}},
				{Score: 32000, Qipais: []string{"9m"}},
				{Score: 32000, Qipais: []string{"1p"}},
			},
		},
	}) {
		t.Fatal("三麻 rebuildFromGameRestore 应成功")
	}
	d3 := h3.majsoulRoundData.roundData
	if d3.scores[2] != 41000 || d3.scores[3] != 32000 || d3.scores[0] != 32000 {
		t.Fatalf("三麻相对座位分数应按 mod 4 对齐 (0/1/2 -> 2/3/0): got=%v", d3.scores)
	}
}

func TestFeedRiverWliqiAndConfigReload(t *testing.T) {
	riverResetRound()
	feedRiverFromActionJSON("lq.ActionDiscardTile", []byte(`{"seat":2,"tile":"4m","is_liqi":false,"is_wliqi":true}`))
	river.mu.Lock()
	seat2Riichi := river.riichi[2]
	river.mu.Unlock()
	if !seat2Riichi {
		t.Fatal("is_wliqi=true 应触发 river 立直标记")
	}

	// 验证 loadConfigFromFile 清理旧切片再加载
	tmp := filepath.Join(t.TempDir(), "config.json")
	oldPath := configFile
	configFile = tmp
	t.Cleanup(func() {
		configFile = oldPath
		loadConfigFromFile()
	})
	_ = os.WriteFile(tmp, []byte(`{"majsoul_account_ids":[101],"engines":{"enabled":true}}`), 0600)
	configMu.Lock()
	gameConf.MajsoulAccountIDs = []int{999}
	gameConf.Engines.ExternalEngines = []ExternalMJAIEntry{{Name: "stale"}}
	configMu.Unlock()
	loadConfigFromFile()
	configMu.Lock()
	defer configMu.Unlock()
	if len(gameConf.Engines.ExternalEngines) != 0 || len(gameConf.MajsoulAccountIDs) != 1 || gameConf.MajsoulAccountIDs[0] != 101 {
		t.Fatalf("loadConfigFromFile 未干净重置旧配置: ext=%+v ids=%v", gameConf.Engines.ExternalEngines, gameConf.MajsoulAccountIDs)
	}
}

func TestWireDynamicNestedSubmessageAndEmbeddedLiqi(t *testing.T) {
	// 确认嵌套短名与父前缀查找可命中子消息定义（即使磁盘未切到根目录也能回退 EmbeddedLiqiJSON）
	name, def := resolveWireMsgDef("lq.NotifyGameFinishReward", "CharacterGift")
	if def == nil || name != "lq.NotifyGameFinishReward.CharacterGift" {
		t.Fatalf("嵌套短名 CharacterGift 解析失败: name=%q def=%v", name, def)
	}
	name2, def2 := resolveWireMsgDef("lq.ActionDealTile", "OptionalOperationList")
	if def2 == nil || name2 != "lq.OptionalOperationList" {
		t.Fatalf("顶层短名 OptionalOperationList 解析失败: name=%q def=%v", name2, def2)
	}
}

func TestKakanDoesNotCorruptChiMeld(t *testing.T) {
	d := &majsoulRoundData{selfSeat: 0}
	d.roundData = newGame(d)
	d.players[0].melds = []*model.Meld{
		{MeldType: meldTypeChi, Tiles: []int{2, 3, 4}, CalledTile: 2},
		{MeldType: meldTypePon, Tiles: []int{2, 2, 2}, CalledTile: 2},
	}
	d.counts[2] = 1
	seat0 := 0
	d.msg = &majsoulMessage{
		Seat:  &seat0,
		Type:  2, // kakan
		Tiles: "3m",
	}
	if err := d.analysis(); err != nil {
		t.Fatalf("kakan analysis error: %v", err)
	}
	if d.players[0].melds[0].MeldType != meldTypeChi || len(d.players[0].melds[0].Tiles) != 3 {
		t.Fatalf("原有吃牌副露被加杠误篡改: %+v", d.players[0].melds[0])
	}
	if d.players[0].melds[1].MeldType != meldTypeKakan || len(d.players[0].melds[1].Tiles) != 4 {
		t.Fatalf("原有碰牌副露未正确升级为加杠: %+v", d.players[0].melds[1])
	}
}

func TestMultipleNewDorasParsedAndAppliedOnce(t *testing.T) {
	d := &majsoulRoundData{roundData: newGame(nil), selfSeat: 0}
	d.doraIndicators = []int{0}
	d.msg = &majsoulMessage{Doras: []string{"1m", "2m", "3m"}}
	got := d.ParseNewDoras()
	if len(got) != 2 || got[0] != 1 || got[1] != 2 {
		t.Fatalf("期望一次返回两张未见宝牌 [1, 2]，实际 %v", got)
	}
}

func TestDriftedSelfDiscardDoesNotMutateDoraOrRiichi(t *testing.T) {
	d := &majsoulRoundData{selfSeat: 0}
	d.roundData = newGame(d)
	d.offlineReplay = true
	// 故意让手牌处于非 %3==2 的 13 张漂移态，且手牌不含 1m
	d.counts[1] = 13
	d.doraIndicators = []int{0}
	isTrue := true
	isFalse := false
	seat0 := 0
	d.msg = &majsoulMessage{
		Seat:   &seat0,
		Tile:   "1m",
		IsLiqi: &isTrue,
		Moqie:  &isFalse,
		Doras:  []string{"1m", "5p"},
	}
	if err := d.analysis(); err != nil {
		t.Fatalf("drifted discard analysis error: %v", err)
	}
	if d.players[0].isReached {
		t.Fatal("被手牌守卫拦截的漂移舍牌不得把自家标为 isReached")
	}
	if len(d.doraIndicators) != 1 {
		t.Fatalf("被手牌守卫拦截的漂移舍牌不得提前追加宝牌指示牌: %v", d.doraIndicators)
	}
}

