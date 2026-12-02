package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/fnyfree/QueHunHelper/util/model"
)

func TestHUDUpdateDiscardAndDefense(t *testing.T) {
	d := &majsoulRoundData{selfSeat: 0}
	d.roundData = newGame(d)
	d.playerNumber = 4
	d.gameMode = gameModeMatch
	d.reset(0, 0, 0)
	d.numRedFives = make([]int, 3)

	// 自家 14 张手牌：123m 456p 78s 234s 55z + 摸 9m（一向听，切 9m 听 69s）
	hand := []int{0, 1, 2, 12, 13, 14, 24, 25, 19, 20, 21, 31, 31, 8}
	for _, tile := range hand {
		d.counts[tile]++
		d.descLeftCounts(tile)
	}
	// 下家（players[1]）立直，且切过 9m（8）和 1m（0）作为现物
	d.players[1].isReached = true
	d.players[1].discardTiles = []int{0, 8}
	d.globalDiscardTiles = []int{0, 8}
	d.players[1].reachTileAtGlobal = 1

	act := &AutoAction{
		ActionType:       "discard",
		Tile:             "9m",
		OpType:           opTypeDiscard,
		committeeUsed:    true,
		committeeEngines: []string{"heuristic", "search"},
	}

	updateHUDFromRound(d, act)
	hud := getLatestHUD()
	if !hud.InMatch || hud.Phase != "discard" {
		t.Fatalf("expected discard phase in match, got inMatch=%v phase=%q", hud.InMatch, hud.Phase)
	}
	if !strings.Contains(hud.PrimaryTitle, "9万") {
		t.Fatalf("expected PrimaryTitle to recommend 9万, got %q", hud.PrimaryTitle)
	}
	if len(hud.Candidates) == 0 || !hud.Candidates[0].IsBest || hud.Candidates[0].Tile != "9m" {
		t.Fatalf("expected 9m as top IsBest candidate, got %+v", hud.Candidates)
	}
	if len(hud.Defenses) == 0 || !hud.Defenses[0].IsRiichi {
		t.Fatalf("expected riichi opponent in Defenses, got %+v", hud.Defenses)
	}
	foundSafe9m := false
	for _, st := range hud.Defenses[0].SafeTiles {
		if st == "9万" || st == "1万" {
			foundSafe9m = true
		}
	}
	if !foundSafe9m {
		t.Fatalf("expected 1万/9万 in safe tiles against riichi player, got %+v", hud.Defenses[0].SafeTiles)
	}
}

// TestResolveDiscardTileRedFiveAndMoqie 锁定 08:43:34 实战卡死根因：
// 赤五（0m/0p/0s）与普通五（5m/5p/5s）的牌码还原及 moqie 判定必须 100% 精确。
func TestResolveDiscardTileRedFiveAndMoqie(t *testing.T) {
	// 场景 1（08:43:34 实战原景）：手牌无 5s，摸入赤五索 "0s" 并选择摸切 -> 必须发 "0s" + moqie=true
	d1 := &majsoulRoundData{selfSeat: 0}
	d1.roundData = newGame(d1)
	d1.counts[22] = 1         // 1 张五索
	d1.handRedFives[2] = 1    // 且是赤五索 0s
	d1.lastDrawnTile34 = 22   // 刚摸入五索
	d1.lastDrawnIsRed = true  // 刚摸入的是赤五索
	code, moqie := resolveDiscardTileAndMoqie(d1, 22)
	if code != "0s" || !moqie {
		t.Fatalf("场景1(摸入0s即切): 期望 (0s, true), 实得 (%s, %v)", code, moqie)
	}

	// 场景 2：13 张手牌原本有赤五饼 "0p"，本巡摸入 "9p"(17)，选择手切手里的五饼 -> 必须发 "0p" + moqie=false
	d2 := &majsoulRoundData{selfSeat: 0}
	d2.roundData = newGame(d2)
	d2.counts[13] = 1
	d2.handRedFives[1] = 1
	d2.lastDrawnTile34 = 17
	d2.lastDrawnIsRed = false
	code, moqie = resolveDiscardTileAndMoqie(d2, 13)
	if code != "0p" || moqie {
		t.Fatalf("场景2(手切唯一0p): 期望 (0p, false), 实得 (%s, %v)", code, moqie)
	}

	// 场景 3：13 张手牌原本有普通 "5s"，本巡摸入赤 "0s"，切掉一张五索（留赤0s、手切5s）-> 必须发 "5s" + moqie=false
	d3 := &majsoulRoundData{selfSeat: 0}
	d3.roundData = newGame(d3)
	d3.counts[22] = 2        // 5s + 0s 共两张
	d3.handRedFives[2] = 1   // 其中 1 张赤
	d3.lastDrawnTile34 = 22  // 刚摸入的是 0s
	d3.lastDrawnIsRed = true
	code, moqie = resolveDiscardTileAndMoqie(d3, 22)
	if code != "5s" || moqie {
		t.Fatalf("场景3(摸0s换出5s): 期望 (5s, false), 实得 (%s, %v)", code, moqie)
	}

	// 场景 4：13 张手牌原本有赤 "0s"，本巡摸入普通 "5s"，直接摸切普通 "5s" -> 必须发 "5s" + moqie=true
	d4 := &majsoulRoundData{selfSeat: 0}
	d4.roundData = newGame(d4)
	d4.counts[22] = 2
	d4.handRedFives[2] = 1
	d4.lastDrawnTile34 = 22
	d4.lastDrawnIsRed = false
	code, moqie = resolveDiscardTileAndMoqie(d4, 22)
	if code != "5s" || !moqie {
		t.Fatalf("场景4(持0s摸切5s): 期望 (5s, true), 实得 (%s, %v)", code, moqie)
	}
}

// TestKuikaeForbiddenFilter 验证吃牌后的同种食替与筋食替禁手过滤
func TestKuikaeForbiddenFilter(t *testing.T) {
	d := &majsoulRoundData{selfSeat: 0}
	d.roundData = newGame(d)
	seat := 0
	d.msg = &majsoulMessage{
		Seat:  &seat,
		Tiles: []interface{}{"3m", "4m", "2m"},
		Froms: []int{0, 0, 3},
	}
	forb := calcKuikaeForbiddenTiles(d)
	// 用 3m4m 吃上家 2m(tile34=1)：2m(1) 与筋牌 5m(4) 均禁止同巡切出
	if !forb[1] || !forb[4] {
		t.Fatalf("3m4m 吃 2m 后应禁切 2m(1) 与 5m(4), got %+v", forb)
	}
}

// TestKitaDecisionIn3P 验证三麻摸到北风(4z)且提供拔北(opTypeKita=11)时优先拔北
func TestKitaDecisionIn3P(t *testing.T) {
	d := &majsoulRoundData{selfSeat: 0}
	d.roundData = newGame(d)
	d.playerNumber = 3
	// 14 张手牌含北风(30)
	for _, tile := range []int{0, 0, 8, 8, 9, 10, 11, 18, 19, 20, 27, 27, 30, 31} {
		d.counts[tile]++
	}
	d.lastDrawnTile34 = 30
	op := &majsoulOperation{
		OperationList: []majsoulOperationItem{
			{Type: opTypeDiscard},
			{Type: opTypeKita},
		},
	}
	act := calcDiscardAction(d, op)
	if act.ActionType != "kita" || act.OpType != opTypeKita || act.Tile != "4z" || !act.Moqie {
		t.Fatalf("三麻有拔北选项时应优先拔北, got %+v", act)
	}
}

// TestGameViewPreservesSelfRiverAnd3PLeftCounts 验证三引擎视图包含自家牌河（防振听）、三麻2-8m清零、赤5与亲家标记
func TestGameViewPreservesSelfRiverAnd3PLeftCounts(t *testing.T) {
	d := &majsoulRoundData{selfSeat: 0}
	d.roundData = newGame(d)
	d.playerNumber = 3
	d.reset(0, 0, 0) // 三麻亲家开局：leftCounts[1..7] 已清零
	d.numRedFives = []int{0, 1, 1}
	d.handRedFives = [3]int{0, 1, 1}
	d.players[0].discardTiles = []int{0, ^9} // 手切 1m(0)，摸切 1p(9 -> ^9=-10)
	d.players[0].nukiDoraNum = 2

	view := buildGameView(d)
	pi := gameViewToPlayerInfo(view)

	if len(pi.DiscardTiles) != 2 || pi.DiscardTiles[0] != 0 || pi.DiscardTiles[1] != 9 {
		t.Fatalf("自家牌河未正确传入引擎 PlayerInfo（将导致振听漏判）: %v", pi.DiscardTiles)
	}
	for i := 1; i <= 7; i++ {
		if pi.LeftTiles34[i] != 0 {
			t.Fatalf("三麻下 2m-8m(idx=%d) 剩余枚数必须为 0，实得 %d", i, pi.LeftTiles34[i])
		}
	}
	if !pi.IsParent || pi.NukiDoraNum != 2 || pi.NumRedFives[1] != 1 {
		t.Fatalf("亲家/拔北/赤5未正确传入引擎 PlayerInfo: parent=%v nuki=%d red=%v",
			pi.IsParent, pi.NukiDoraNum, pi.NumRedFives)
	}
}

func TestEnsureCriticalFieldsAnGangAndBaBei(t *testing.T) {
	// 1. 0号位暗杠/加杠：seat=0 被 jsonpb 省略后必须由 ensureCriticalFields 补齐，防 ParseOpen 空指针
	agOut := ensureCriticalFields([]byte(`{"tiles":"5m","type":3}`), "lq.ActionAnGangAddGang")
	var agMsg majsoulMessage
	if err := json.Unmarshal(agOut, &agMsg); err != nil || agMsg.Seat == nil || *agMsg.Seat != 0 {
		t.Fatalf("ActionAnGangAddGang 未补齐 seat=0: %s", string(agOut))
	}

	// 2. 手牌拔北（moqie=false）：moqie=false 被省略后必须补齐，防 IsNukiDora 返回 false
	bbOut := ensureCriticalFields([]byte(`{"seat":1}`), "lq.ActionBaBei")
	var bbMsg majsoulMessage
	if err := json.Unmarshal(bbOut, &bbMsg); err != nil || bbMsg.Moqie == nil || *bbMsg.Moqie != false {
		t.Fatalf("ActionBaBei 未补齐 moqie=false: %s", string(bbOut))
	}
	d := &majsoulRoundData{selfSeat: 1, msg: &bbMsg}
	d.roundData = newGame(d)
	if !d.IsNukiDora() {
		t.Fatalf("手牌拔北 (moqie=false) 时 IsNukiDora 必须为 true")
	}
}

func TestKatatenNoYakuDrawStillDiscards(t *testing.T) {
	// 副露断幺片听（已碰 2m，手牌 3m4m5m 2p3p 5s5s5s 6s6s -> 听 1p/4p，其中 1p 无役）
	// 当摸入 1p 时：14 张成 4 面子 1 雀头（shanten == -1），但因无役服务器不给 opTypeZimo，只给 opTypeDiscard。
	// 必须正常切牌保持听牌，绝不能返回 noAction 卡死！
	d := &majsoulRoundData{selfSeat: 0}
	d.roundData = newGame(d)
	d.gameMode = gameModeMatch
	d.numRedFives = []int{0, 0, 0}
	// 副露：碰 2m(1)
	d.players[0].melds = []*model.Meld{{
		MeldType:   meldTypePon,
		Tiles:      []int{1, 1, 1},
		CalledTile: 1,
	}}
	d.players[0].isNaki = true
	// 手牌 11 张（含刚摸入的无役 1p(9)）：345m(2,3,4) + 123p(9,10,11) + 555s(22) + 66s(23)
	for _, t34 := range []int{2, 3, 4, 9, 10, 11, 22, 22, 22, 23, 23} {
		d.counts[t34]++
	}
	d.lastDrawnTile34 = 9 // 刚摸入 1p
	seat := 0
	d.msg = &majsoulMessage{
		Seat: &seat,
		Tile: "1p",
		Operation: &majsoulOperation{
			OperationList: []majsoulOperationItem{{Type: opTypeDiscard}},
		},
	}
	act := calcAutoAction(d)
	if act.ActionType != "discard" || act.Tile == "" {
		t.Fatalf("片听摸入无役牌时应正常切牌而非返回 noAction，实得: %+v", act)
	}
}

func TestSyncSelfSeatMidGameRecovery(t *testing.T) {
	// 模拟服务在对局中途重启（selfSeat=-1），随后收到 2 号位自家摸牌帧
	d := &majsoulRoundData{selfSeat: -1}
	d.roundData = newGame(d)
	seat := 2
	d.msg = &majsoulMessage{
		Seat: &seat,
		Tile: "6p",
		Operation: &majsoulOperation{
			Seat:          2,
			OperationList: []majsoulOperationItem{{Type: opTypeDiscard}},
		},
	}
	if d.SkipMessage() {
		t.Fatal("SkipMessage 不应跳过自家摸牌帧")
	}
	if d.selfSeat != 2 {
		t.Fatalf("selfSeat 应自愈为 2，实得 %d", d.selfSeat)
	}
	if !d.IsSelfDraw() {
		t.Fatal("selfSeat 自愈后同一帧的 IsSelfDraw() 必须立即返回 true")
	}
}

func TestAntiGreedDamaAndHonitsuMeld(t *testing.T) {
	// 1. 满贯有役默听（子家 DamaPoint=8000）应保持默听偷袭，不盲目立直报警
	pi := &model.PlayerInfo{LeftDrawTilesCount: 36, IsParent: false}
	manganDama := mkRiichi14([]int{2, 20}, 0, 10000, 8000) // 立直+断幺
	if shouldRiichi(manganDama, pi) {
		t.Fatal("满贯有役默听应保持默听以提高和率，不应盲目立直")
	}

	// 2. 晚巡（LeftDrawTilesCount=18）有役愚型（3枚进张）应保持默听以便摸危险牌随时弃和
	piLate := &model.PlayerInfo{LeftDrawTilesCount: 18, IsParent: false}
	badWaitLate := mkRiichi14([]int{2, 20}, 0, 3900, 2000)
	badWaitLate[0].Result13.Waits = map[int]int{4: 3}
	if shouldRiichi(badWaitLate, piLate) {
		t.Fatal("晚巡有役愚型听牌应保持默听（可攻可守），不应盲目立直锁手")
	}

	// 3. 混一色副露役路识别：万子+字牌共 13 张，吃 123m 应识别为混一色有役放行
	d := &majsoulRoundData{selfSeat: 0}
	d.roundData = newGame(d)
	for _, t34 := range []int{1, 2, 3, 4, 5, 6, 7, 8, 27, 27, 29, 29} { // 12张万子+东+西
		d.counts[t34]++
	}
	if !meldKeepsYakuPath(d, []int{0, 1, 2}) {
		t.Fatal("纯万子+字牌（混一色）副露应被 meldKeepsYakuPath 识别为有役放行")
	}
}

func TestLedgerAndSubtotalReset(t *testing.T) {
	clearAllLedgerHistory()
	defer clearAllLedgerHistory()

	// 1. 记录一小局自家自摸 +9100
	huleJSON := []byte(`{"hules":[{"seat":2,"zimo":true}],"old_scores":[16700,19300,38000,25000],"delta_scores":[-2700,-2700,9100,-2700],"scores":[14000,16600,47100,22300]}`)
	won := extractAndRecordRoundOutcome("lq.ActionHule", huleJSON, 2, 2, 1, time.Time{})
	if !won {
		t.Fatal("自家 2 号位自摸应返回 won=true")
	}

	// 2. 记录一整场终局结算（1位，素点 34700，段位 +80，铜币 +4940）
	recordMatchLedger(time.Time{}, "金之间·四人东", 1, 34700, 24700, 80, 4940)

	sub, matches, rounds, banner := getLedgerSnapshot()
	if sub.GamesPlayed != 1 || sub.Ranks[0] != 1 || sub.GoldDelta != 4940 || sub.GradingDelta != 80 {
		t.Fatalf("小计统计错误: %+v", sub)
	}
	if len(matches) != 1 || matches[0].Room != "金之间·四人东" || matches[0].GoldDelta != 4940 {
		t.Fatalf("场次账本错误: %+v", matches)
	}
	if len(rounds) != 1 || rounds[0].PointDelta != 9100 || rounds[0].CurScore != 47100 {
		t.Fatalf("小局账本错误: %+v", rounds)
	}
	if !strings.Contains(banner, "+9100") {
		t.Fatalf("上局提示条错误: %s", banner)
	}

	// 3. 清零小计（保留历史记录列表）
	resetSubtotalStats()
	subAfter, matchesAfter, _, _ := getLedgerSnapshot()
	if subAfter.GamesPlayed != 0 || subAfter.GoldDelta != 0 || len(matchesAfter) != 1 {
		t.Fatalf("清零小计后应归零且保留历史列表: sub=%+v matches=%d", subAfter, len(matchesAfter))
	}
}

func TestGameEndTrailingHuleDoesNotReArmInMatch(t *testing.T) {
	// 模拟终局时 NotifyGameEndResult 先到、5ms 后最后一局的 ActionHule 才到的竞争场景：
	// ActionHule 绝不能重新把 inMatch() 置回 true（否则会中断终局自动点「确认」回大厅与下一把匹配）
	lastGameEndAt = time.Now().UnixMilli()
	lastGameFrameAt = 0
	defer func() {
		lastGameEndAt = 0
		lastGameFrameAt = 0
	}()

	markGameFrame("lq.ActionHule")
	if inMatch() {
		t.Fatal("终局后 5ms 迟到的 ActionHule 不应重新置位 inMatch()，否则会导致结算界面卡死")
	}

	// 新一局 ActionNewRound 到达时必须正常恢复 inMatch() = true
	markGameFrame("lq.ActionNewRound")
	if !inMatch() {
		t.Fatal("新一局 ActionNewRound 到达后 inMatch() 必须恢复为 true")
	}
}






