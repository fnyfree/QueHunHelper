package main

// replay_test.go
// 端到端回放测试：构造与雀魂客户端完全一致的 WebSocket protobuf 帧，
// POST 到运行中的服务器（https://localhost:12121/majsoul），
// 验证 proto_bridge 解码 → 账号/座位识别 → 对局初始化 → 自动决策整条管线。
//
// 使用方法：
//   1. 启动服务器：quehun.exe -majsoul
//   2. 运行测试：go test -run TestReplayPipeline -v
// 服务器未运行时测试自动跳过。

import (
	"os"
	"bytes"
	"crypto/tls"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/ioutil"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/fnyfree/QueHunHelper/platform/majsoul/api"
	"github.com/fnyfree/QueHunHelper/platform/majsoul/proto/lq"
	"github.com/golang/protobuf/proto"
)

// buildFrame 组装雀魂 WebSocket 二进制帧
// 帧格式：[类型字节][uint16 index LE（Request/Response）][Wrapper 序列化字节]
func buildFrame(frameType byte, index uint16, name string, payload proto.Message) []byte {
	wrapperData, err := api.WrapMessage(name, payload)
	if err != nil {
		panic(err)
	}
	var frame []byte
	if frameType == api.MessageTypeNotify {
		frame = append([]byte{frameType}, wrapperData...)
	} else {
		idx := make([]byte, 2)
		binary.LittleEndian.PutUint16(idx, index)
		frame = append(append([]byte{frameType}, idx...), wrapperData...)
	}
	return frame
}

// buildActionNotify 构造 ActionPrototype 通知帧（对局内的动作通知均由此包裹）
func buildActionNotify(step uint32, actionName string, action proto.Message) []byte {
	inner, err := proto.Marshal(action)
	if err != nil {
		panic(err)
	}
	ap := &lq.ActionPrototype{
		Step: step,
		Name: actionName,
		Data: inner,
	}
	return buildFrame(api.MessageTypeNotify, 0, ".lq.ActionPrototype", ap)
}

// postFrame 以原始二进制 POST 到服务器，返回 AutoAction
func postFrame(t *testing.T, client *http.Client, frame []byte) *AutoAction {
	t.Helper()
	resp, err := client.Post("https://localhost:12121/majsoul", "application/octet-stream", bytes.NewReader(frame))
	if err != nil {
		t.Fatalf("POST /majsoul 失败: %v", err)
	}
	defer resp.Body.Close()
	action := &AutoAction{}
	if err := json.NewDecoder(resp.Body).Decode(action); err != nil {
		t.Fatalf("解析响应失败: %v", err)
	}
	return action
}

// TestReplayPipeline 端到端回放：登录 → 入座 → 开局 → 摸牌 → 自动切牌决策
func TestReplayPipeline(t *testing.T) {
	if os.Getenv("QUEHUN_REPLAY") == "" {
		t.Skip("端到端回放直连生产端口 12121（与运行实例的状态机互踩，结果取决于环境），需 QUEHUN_REPLAY=1 显式开启")
	}
	client := &http.Client{
		Timeout: 10 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, // 自签名证书
		},
	}

	// 服务器未运行则跳过
	if resp, err := client.Get("https://localhost:12121/stats"); err != nil {
		t.Skip("服务器未运行（先启动 quehun.exe -majsoul），跳过回放测试:", err)
	} else {
		resp.Body.Close()
	}
	// v3.21：服务器上有进行中的对局时跳过 —— 本测试直接 POST 生产端口 12121，
	// 与真实对局的状态机互踩（假帧被局身份去重/状态冲突 → 决策 none → 误报失败）。
	// 实测：活对局期间必失败、无对局时全绿（非代码回归）。
	if st, err := client.Get("https://localhost:12121/browser/status"); err == nil {
		var s struct {
			Running    bool  `json:"running"`
			FramesRecv int64 `json:"frames_recv"`
		}
		if json.NewDecoder(st.Body).Decode(&s) == nil {
			st.Body.Close()
			// 有实际流量（含历史对局残留状态）即让路：本测试需要专用的全新空服务器
			if s.FramesRecv > 0 {
				t.Skip("服务器为运行中的实例（frames_recv=", s.FramesRecv, "），回放测试让路")
			}
		} else {
			st.Body.Close()
		}
	}

	const selfAccountID = uint32(12345)

	// ── 1. 登录：oauth2Login 请求 + 响应（携带 account_id） ─────────
	reqFrame := buildFrame(api.MessageTypeRequest, 1, ".lq.Lobby.oauth2Login", &lq.ReqOauth2Login{})
	if action := postFrame(t, client, reqFrame); action.ActionType != "none" {
		t.Logf("login request → %+v（预期 none）", action)
	}
	respFrame := buildFrame(api.MessageTypeResponse, 1, "", &lq.ResLogin{AccountId: selfAccountID})
	if action := postFrame(t, client, respFrame); action.ActionType != "none" {
		t.Logf("login response → %+v（预期 none）", action)
	}

	// 等待后台队列处理登录消息
	time.Sleep(300 * time.Millisecond)

	// ── 2. 进入对局：authGame 请求 + 响应（携带 seat_list） ────────
	reqFrame2 := buildFrame(api.MessageTypeRequest, 2, ".lq.FastTest.authGame", &lq.ReqAuthGame{})
	postFrame(t, client, reqFrame2)
	respFrame2 := buildFrame(api.MessageTypeResponse, 2, "", &lq.ResAuthGame{
		SeatList:    []uint32{selfAccountID, 222, 333, 111},
		IsGameStart: false,
		ReadyIdList: []uint32{selfAccountID, 222, 333, 111},
	})
	postFrame(t, client, respFrame2)
	time.Sleep(300 * time.Millisecond)

	// ── 3. 开局：ActionNewRound（东一局，自家 13 张牌） ─────────────
	handTiles := []string{
		"1m", "2m", "3m", // 万子顺子
		"5m", "5m", // 碰材
		"4p", "5p", "6p", // 饼子顺子
		"7s", "8s", // 索子搭子
		"5z", "5z", // 白板对子（役牌路：无役守卫放行的关键）
		"1s", // 浮牌
		"2z", // 浮牌（第 14 张由 DealTile 摸入）
	}
	// 去掉最后一张作为起手 13 张（第 14 张由 DealTile 摸入）
	// 手牌 123m55m 456p 78s 55z 1s = 两向听；碰 5m 后成 3 面子+搭子+将 = 一向听
	startTiles := handTiles[:13]
	newRound := buildActionNotify(1, "ActionNewRound", &lq.ActionNewRound{
		Chang:         0,
		Ju:            0,
		Ben:           0,
		Tiles:         startTiles,
		Dora:          "6m",
		Scores:        []int32{25000, 25000, 25000, 25000},
		Liqibang:      0,
		Md5:           "test-md5",
		LeftTileCount: 69,
	})
	postFrame(t, client, newRound)
	time.Sleep(300 * time.Millisecond)

	// ── 4. 自家摸牌：ActionDealTile（seat=0，携带 operation type=1） ─
	drawnTile := "2z" // 摸入浮牌字
	opList := &lq.OptionalOperationList{
		Seat: 0,
		OperationList: []*lq.OptionalOperation{
			{Type: 1}, // 可切牌
		},
	}
	dealTile := buildActionNotify(2, "ActionDealTile", &lq.ActionDealTile{
		Seat:          0,
		Tile:          drawnTile,
		LeftTileCount: 68,
		Operation:     opList,
	})
	action := postFrame(t, client, dealTile)

	// ── 5. 断言：应返回切牌决策，且所切牌在 14 张手牌内 ─────────────
	t.Logf("决策结果: %+v", action)
	if action.ActionType != "discard" && action.ActionType != "riichi" {
		t.Fatalf("预期 discard/riichi 决策，实际: %+v", action)
	}
	if action.OpType != 1 && action.OpType != 7 {
		t.Fatalf("预期 op_type=1(切牌) 或 7(立直)，实际: %d", action.OpType)
	}
	valid := map[string]bool{}
	for _, tile := range append(append([]string{}, startTiles...), drawnTile) {
		valid[tile] = true
	}
	if !valid[action.Tile] {
		t.Fatalf("决策切牌 %q 不在手牌 %v 中", action.Tile, handTiles)
	}
	fmt.Printf("✓ 切牌决策：14 张手牌中选择了切 %q\n", action.Tile)

	// ── 6. 副露场景：自家切 2z 保留两张 5m → 他家打 5m → 应碰 ────
	// 自家切牌（回放,使手牌回到 13 张且保留 5m5m）
	selfDiscard := buildActionNotify(3, "ActionDiscardTile", &lq.ActionDiscardTile{
		Seat: 0,
		Tile: "2z",
	})
	if a := postFrame(t, client, selfDiscard); a.ActionType != "none" {
		t.Logf("自家切牌 → %+v（预期 none，自家出牌无需决策）", a)
	}
	time.Sleep(200 * time.Millisecond)

	// 下家（seat=1）打出 5m，携带碰牌操作选项（combination "5m|5m"）
	otherDiscard := buildActionNotify(4, "ActionDiscardTile", &lq.ActionDiscardTile{
		Seat: 1,
		Tile: "5m",
		Operation: &lq.OptionalOperationList{
			Seat: 0,
			OperationList: []*lq.OptionalOperation{
				{Type: 3, Combination: []string{"5m|5m"}}, // 碰
			},
		},
	})
	meldAction := postFrame(t, client, otherDiscard)
	t.Logf("副露决策结果: %+v", meldAction)

	// 手牌 12355m 456p 789s 55z（一向听）碰 5m 后听牌；且持有 5z 役牌对子，
	// 无役守卫放行 → 应该碰
	if meldAction.ActionType != "pon" {
		t.Fatalf("预期 pon 决策（碰 5m 可改善向听），实际: %+v", meldAction)
	}
	if meldAction.OpType != 3 {
		t.Fatalf("预期 op_type=3，实际: %d", meldAction.OpType)
	}
	fmt.Printf("✓ 副露决策：选择碰 %q（op_index=%d）\n", meldAction.Tile, meldAction.OpIndex)

	// ── 7. 碰牌确认广播：服务器此后不送任何提示帧，指导模式主动给出切牌建议 ──
	//（真实对局实测：碰完卡死等提示的 bug）
	ponConfirm := buildActionNotify(5, "ActionChiPengGang", &lq.ActionChiPengGang{
		Seat:  0,
		Type:  1, // 碰
		Tiles: []string{"5m", "5m", "5m"},
		Froms: []uint32{0, 0, 1}, // 第三张来自下家（seat=1）的切牌
	})
	postMeldAction := postFrame(t, client, ponConfirm)
	t.Logf("碰后决策结果: %+v", postMeldAction)

	if postMeldAction.ActionType != "discard" {
		t.Fatalf("预期碰后主动切牌决策，实际: %+v（服务器不送提示帧，被动等待即卡死）", postMeldAction)
	}
	if postMeldAction.OpType != opTypeDiscard {
		t.Fatalf("预期 op_type=1（碰后切牌 type=1 index=0），实际: %d", postMeldAction.OpType)
	}
	// 碰掉 5m5m 后剩余 11 张：123m 456p 78s 1s 55z
	validAfterPon := map[string]bool{"1m": true, "2m": true, "3m": true, "4p": true, "5p": true, "6p": true, "7s": true, "8s": true, "1s": true, "5z": true}
	if !validAfterPon[postMeldAction.Tile] {
		t.Fatalf("碰后切牌 %q 不在剩余 11 张手牌中", postMeldAction.Tile)
	}
	fmt.Printf("✓ 碰后主动切牌：选择切 %q（无需服务器提示帧）\n", postMeldAction.Tile)

	// ── 8. 决策未及执行被超时：服务器强制自动出牌（摸切）→ 管线必须继续 ──
	//（实战复现：碰后卡住 → 超时系统替打 → 此后机器人再无动作。本步验证状态机不会失活）
	forcedDiscard := buildActionNotify(6, "ActionDiscardTile", &lq.ActionDiscardTile{
		Seat:  0,
		Tile:  "1s", // 服务器替我们切的牌（任意剩余手牌）
		Moqie: true, // 强制自动出牌为摸切形式
	})
	if a := postFrame(t, client, forcedDiscard); a.ActionType != "none" {
		t.Logf("强制出牌广播 → %+v（预期 none）", a)
	}
	time.Sleep(200 * time.Millisecond)

	// 我们的下一摸（携带可切牌操作）→ 必须照常产生决策
	nextDraw := buildActionNotify(7, "ActionDealTile", &lq.ActionDealTile{
		Seat:          0,
		Tile:          "5p",
		LeftTileCount: 60,
		Operation:     opList,
	})
	nextAction := postFrame(t, client, nextDraw)
	t.Logf("强制出牌后下一摸决策: %+v", nextAction)
	if nextAction.ActionType != "discard" && nextAction.ActionType != "riichi" {
		t.Fatalf("强制自动出牌后管线失活：下一摸无决策（实际: %+v）", nextAction)
	}
	// 摸切断言：引擎选了刚摸入的 5p → 必须带 moqie=true
	if nextAction.Tile == "5p" && !nextAction.Moqie {
		t.Fatalf("摸切(%s)未带 moqie=true", nextAction.Tile)
	}
	fmt.Printf("✓ 强制自动出牌后管线继续运转：下一摸决策切 %q\n", nextAction.Tile)

	// ── 9. 吃牌全链路（用户实战复现的卡死路径）：带 operation 字段的确认帧 ──
	//（真实对局中吃确认带附加字段是新长度变体，曾在多候选下跳帧 → 吃后卡住）
	chiHand := []string{"3m", "4m", "2p", "3p", "4p", "7s", "8s", "5z", "5z", "1s", "1s", "9p", "2z"}
	chiRound := buildActionNotify(8, "ActionNewRound", &lq.ActionNewRound{
		Chang: 0, Ju: 1, Ben: 0,
		Tiles:         chiHand,
		Dora:          "6m",
		Scores:        []int32{25000, 25000, 25000, 25000},
		LeftTileCount: 69,
	})
	postFrame(t, client, chiRound)
	time.Sleep(200 * time.Millisecond)

	// 上家（seat=3）切 2m，携吃牌邀请（combination "3m|4m"）
	chiInvite := buildActionNotify(9, "ActionDiscardTile", &lq.ActionDiscardTile{
		Seat: 3,
		Tile: "2m",
		Operation: &lq.OptionalOperationList{
			Seat:          0,
			TimeAdd:       20000,
			TimeFixed:     5000,
			OperationList: []*lq.OptionalOperation{{Type: 2, Combination: []string{"3m|4m"}}},
		},
	})
	chiAction := postFrame(t, client, chiInvite)
	t.Logf("吃牌决策: %+v", chiAction)
	if chiAction.ActionType != "chi" {
		t.Fatalf("预期 chi 决策（吃 2m 改善向听 + 5z 对子保役），实际: %+v", chiAction)
	}
	if chiAction.OpType != opTypeChi {
		t.Fatalf("吃牌请求字段异常: op_type=%d", chiAction.OpType)
	}
	fmt.Printf("✓ 吃牌决策：吃 2m（op_index=%d）\n", chiAction.OpIndex)

	// 吃确认广播 —— 关键：带 operation 字段（真实 67B 变体的结构特征）
	chiConfirm := buildActionNotify(10, "ActionChiPengGang", &lq.ActionChiPengGang{
		Seat:  0,
		Type:  0,
		Tiles: []string{"2m", "3m", "4m"},
		Froms: []uint32{0, 0, 3},
		Operation: &lq.OptionalOperationList{
			Seat:          0,
			TimeFixed:     5000,
			OperationList: []*lq.OptionalOperation{{Type: 1, Combination: []string{"3m", "4m"}}},
		},
	})
	postChiAction := postFrame(t, client, chiConfirm)
	t.Logf("吃后决策: %+v", postChiAction)
	if postChiAction.ActionType != "discard" {
		t.Fatalf("预期吃后主动切牌（服务器不送提示帧），实际: %+v", postChiAction)
	}
	chiValid := map[string]bool{"2p": true, "3p": true, "4p": true, "7s": true, "8s": true, "5z": true, "1s": true, "9p": true, "2z": true}
	if !chiValid[postChiAction.Tile] {
		t.Fatalf("吃后切牌 %q 不在剩余手牌中", postChiAction.Tile)
	}
	fmt.Printf("✓ 吃后主动切牌：切 %q——带 operation 确认变体解码正常\n", postChiAction.Tile)
}

// ─── 真实加密流量端到端回放（v3.7）────────────────────────────────────────
// 从 wsframes.jsonl 取实测密文帧（新版客户端加密），POST 到运行中的服务器，
// 验证：接收 → 解密 → 分析 → 决策 全链路。语料对局中我方为 1 号位。

type corpusFrameEntry struct {
	T   int64  `json:"t"`
	Dir string `json:"dir"`
	Hex string `json:"hex"`
}

func loadCorpusFramesForReplay(t *testing.T) []corpusFrameEntry {
	data, err := ioutil.ReadFile("wsframes.jsonl")
	if err != nil {
		t.Skip("wsframes.jsonl 不存在，跳过加密回放")
	}
	var frames []corpusFrameEntry
	for _, line := range strings.Split(string(data), "\n") {
		var fr corpusFrameEntry
		if json.Unmarshal([]byte(line), &fr) == nil && fr.Hex != "" {
			frames = append(frames, fr)
		}
	}
	return frames
}

// TestReplayEncryptedPipeline 真实加密帧端到端：登录 → 入座(1号位) →
// 密文 NewRound → 密文自家摸牌 → 应返回切牌决策
func TestReplayEncryptedPipeline(t *testing.T) {
	if os.Getenv("QUEHUN_REPLAY") == "" {
		t.Skip("端到端回放直连生产端口 12121（与运行实例的状态机互踩，结果取决于环境），需 QUEHUN_REPLAY=1 显式开启")
	}
	client := &http.Client{
		Timeout: 15 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
		},
	}
	if resp, err := client.Get("https://localhost:12121/stats"); err != nil {
		t.Skip("服务器未运行，跳过:", err)
	} else {
		resp.Body.Close()
	}
	// v3.21：有进行中的对局时让路（同 TestReplayPipeline：直连生产端口会互踩）
	if st, err := client.Get("https://localhost:12121/browser/status"); err == nil {
		var s struct {
			Running    bool  `json:"running"`
			FramesRecv int64 `json:"frames_recv"`
		}
		if json.NewDecoder(st.Body).Decode(&s) == nil {
			st.Body.Close()
			// 有实际流量（含历史对局残留状态）即让路：本测试需要专用的全新空服务器
			if s.FramesRecv > 0 {
				t.Skip("服务器为运行中的实例（frames_recv=", s.FramesRecv, "），回放测试让路")
			}
		} else {
			st.Body.Close()
		}
	}

	frames := loadCorpusFramesForReplay(t)
	if len(frames) < 100 {
		t.Skip("语料不足")
	}

	const selfAccountID = uint32(12345)

	// 登录 + 入座：SeatList 把我方放在 1 号位（与语料对局一致）
	postFrame(t, client, buildFrame(api.MessageTypeRequest, 1001, ".lq.Lobby.oauth2Login", &lq.ReqOauth2Login{}))
	postFrame(t, client, buildFrame(api.MessageTypeResponse, 1001, "", &lq.ResLogin{AccountId: selfAccountID}))
	postFrame(t, client, buildFrame(api.MessageTypeRequest, 1002, ".lq.FastTest.authGame", &lq.ReqAuthGame{}))
	postFrame(t, client, buildFrame(api.MessageTypeResponse, 1002, "", &lq.ResAuthGame{
		SeatList:    []uint32{222, selfAccountID, 333, 111},
		IsGameStart: false,
		ReadyIdList: []uint32{selfAccountID, 222, 333, 111},
	}))
	time.Sleep(300 * time.Millisecond)

	// 找一个 NewRound：其 operation 不属于 1 号位（否则决策会立即发生在 NewRound 上）
	var newRoundRaw []byte
	var newRoundIdx int
	for i, fr := range frames {
		raw, err := hex.DecodeString(fr.Hex)
		if err != nil || len(raw) < 1 || raw[0] != 1 {
			continue
		}
		jsonb, name, err := decodeMajsoulFrame(raw)
		if err != nil || name != "lq.ActionNewRound" || len(jsonb) == 0 {
			continue
		}
		var m struct {
			Tiles     []string `json:"tiles"`
			Operation *struct {
				Seat int `json:"seat"`
			} `json:"operation"`
		}
		if json.Unmarshal(jsonb, &m) != nil || len(m.Tiles) < 13 {
			continue
		}
		if m.Operation != nil && m.Operation.Seat == 1 {
			continue // 我方先手局，另选
		}
		newRoundRaw = raw
		newRoundIdx = i
		t.Logf("选中 NewRound（密文 %d 字节）：%d 张起手", len(raw), len(m.Tiles))
		break
	}
	if newRoundRaw == nil {
		t.Fatal("语料中未找到合适的 NewRound")
	}

	// 我方摸牌：NewRound 之后第一个 1 号位的 DealTile（带 operation）
	var drawRaw []byte
	for _, fr := range frames[newRoundIdx+1:] {
		raw, err := hex.DecodeString(fr.Hex)
		if err != nil || len(raw) < 1 || raw[0] != 1 {
			continue
		}
		jsonb, name, err := decodeMajsoulFrame(raw)
		if err != nil || name != "lq.ActionDealTile" || len(jsonb) == 0 {
			continue
		}
		var m struct {
			Seat      *int `json:"seat"`
			Operation *struct {
				Seat int `json:"seat"`
			} `json:"operation"`
		}
		if json.Unmarshal(jsonb, &m) != nil || m.Seat == nil || *m.Seat != 1 {
			continue
		}
		if m.Operation == nil {
			continue
		}
		drawRaw = raw
		break
	}
	if drawRaw == nil {
		t.Fatal("语料中未找到我方摸牌帧")
	}

	// POST 密文 NewRound（真实加密流量）
	if a := postFrame(t, client, newRoundRaw); a.ActionType != "none" {
		t.Logf("密文 NewRound → %+v", a)
	}
	time.Sleep(300 * time.Millisecond)

	// POST 密文自家摸牌 → 应得到切牌决策
	action := postFrame(t, client, drawRaw)
	t.Logf("加密流量决策: %+v", action)
	if action.ActionType != "discard" && action.ActionType != "riichi" {
		t.Fatalf("预期 discard/riichi，实际: %+v（加密链路断裂？）", action)
	}
	t.Logf("✓ 真实加密帧全链路：%d 字节密文 → 解密 → 分析 → 决策切 %q", len(drawRaw), action.Tile)
}
