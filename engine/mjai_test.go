package engine

import (
	"bufio"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"testing"
	"time"
)

// TestMJAIHelperProcess 为子进程测试桩：通过 GO_WANT_MJAI_HELPER=1 激活模拟 Mortal/Akagi 响应。
func TestMJAIHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_MJAI_HELPER") != "1" {
		return
	}
	mode := os.Getenv("GO_MJAI_MODE")
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 1024*1024), 1024*1024)
	sawStartGame := false
	for sc.Scan() {
		var ev struct {
			Type   string `json:"type"`
			CanAct bool   `json:"can_act"`
		}
		if err := json.Unmarshal(sc.Bytes(), &ev); err != nil {
			continue
		}
		if ev.Type == "start_game" {
			sawStartGame = true
		}
		if mode == "hang" && ev.CanAct {
			time.Sleep(2 * time.Second)
			os.Exit(0)
		}
		if ev.CanAct {
			if !sawStartGame {
				fmt.Println(`{"type":"none"}`)
				continue
			}
			// 构造 46 维 Mortal q_values（支持负 Q 值 + 赤五 bit34）
			qv := make([]float64, 46)
			qv[0] = -1.2             // 1m
			qv[4] = -0.8             // 5m
			qv[34] = 0.65            // 5mr (赤5万) -> bit 34，测试最大 Q 归并至 tile34=4
			qv[14] = -2.0            // 6p
			qv[29] = 1.4             // W (3z) -> 最高分
			mask := uint64(1)<<0 | uint64(1)<<4 | uint64(1)<<34 | uint64(1)<<14 | uint64(1)<<29
			rep := map[string]interface{}{
				"type":      "dahai",
				"actor":     0,
				"pai":       "W",
				"tsumogiri": false,
				"meta": map[string]interface{}{
					"q_values":  qv,
					"mask_bits": mask,
				},
			}
			b, _ := json.Marshal(rep)
			fmt.Println(string(b))
			continue
		}
		fmt.Println(`{"type":"none"}`)
	}
	os.Exit(0)
}

func TestMJAITileAndDoraConversion(t *testing.T) {
	if s := Tile34ToMJAI(4, true); s != "5mr" {
		t.Fatalf("Tile34ToMJAI(4,true) = %q, want 5mr", s)
	}
	if s := Tile34ToMJAI(29, false); s != "W" {
		t.Fatalf("Tile34ToMJAI(29,false) = %q, want W", s)
	}
	if t34, red, ok := MJAIToTile34("5pr"); !ok || !red || t34 != 13 {
		t.Fatalf("MJAIToTile34(5pr) = (%d,%v,%v), want (13,true,true)", t34, red, ok)
	}
	if t34, _, ok := MJAIToTile34("C"); !ok || t34 != 33 {
		t.Fatalf("MJAIToTile34(C) = (%d,%v), want (33,true)", t34, ok)
	}

	// 宝牌本身 → 宝牌指示牌
	if m := DoraTileToMJAIMarker(0, 4); m != "9m" { // 4麻宝牌 1m ← 指示牌 9m
		t.Fatalf("4p dora 1m indicator = %q, want 9m", m)
	}
	if m := DoraTileToMJAIMarker(8, 3); m != "1m" { // 3麻宝牌 9m ← 指示牌 1m
		t.Fatalf("3p dora 9m indicator = %q, want 1m", m)
	}
	if m := DoraTileToMJAIMarker(27, 4); m != "N" { // 宝牌 东 ← 指示牌 北
		t.Fatalf("dora E indicator = %q, want N", m)
	}
	if m := DoraTileToMJAIMarker(31, 4); m != "C" { // 宝牌 白 ← 指示牌 中
		t.Fatalf("dora P indicator = %q, want C", m)
	}
}

func TestMJAIEngineMockProcessAndTimeout(t *testing.T) {
	t.Setenv("GO_WANT_MJAI_HELPER", "1")
	t.Setenv("GO_MJAI_MODE", "normal")

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	eng := NewMJAIEngine(exe, "-test.run=^TestMJAIHelperProcess$")
	eng.deadline = 1500 * time.Millisecond
	defer eng.Close()

	h := make([]int, 34)
	for _, tile := range []int{0, 1, 2, 4, 5, 6, 13, 14, 15, 20, 21, 22, 29, 30} {
		h[tile]++
	}
	view := &GameView{
		Hand34:         h,
		HandRedFives:   []int{1, 0, 0},
		DoraIndicators: []int{4}, // 宝牌 5m -> indicator 4m
		RoundWind:      27,
		SelfWind:       28,
		Scores:         [4]int{25000, 25000, 25000, 25000},
		Opponents: [3]OpponentView{
			{River: []int{27, 8}, IsRiichi: true, Discards: 2, SelfWind: 29},
		},
		SelfRiver:    []int{33},
		Operations:   []Operation{{Type: 1, Index: 0}},
		DrawnTile:    30,
		PlayerNumber: 4,
	}

	dec, cands, err := eng.DecideCandidates(view)
	if err != nil {
		t.Fatalf("MJAIEngine DecideCandidates 失败: %v", err)
	}
	if dec.OpType != 1 || dec.Tile != 29 {
		t.Fatalf("期望最优切牌 W(29)，实际 %+v (cands=%+v)", dec, cands)
	}
	// 第二顺位必须是 5m(4)，来自 bit34(5mr) Q=0.65 归一化
	if len(cands) < 2 || cands[1].Tile != 4 {
		t.Fatalf("期望第二顺位来自赤5m(4)，实际 %+v", cands)
	}
	// 再次查询（触发 inKyoku -> end_kyoku -> start_kyoku 状态重开）
	dec2, _, err := eng.DecideCandidates(view)
	if err != nil || dec2.Tile != 29 {
		t.Fatalf("连续查询 mjai 进程失败: %+v err=%v", dec2, err)
	}

	// 超时自愈测试
	eng.Close()
	t.Setenv("GO_MJAI_MODE", "hang")
	eng.deadline = 80 * time.Millisecond
	start := time.Now()
	_, _, err = eng.DecideCandidates(view)
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("超时场景预期返回 error，实际 nil")
	}
	if elapsed > 700*time.Millisecond {
		t.Fatalf("mjai 超时熔断过慢: %v", elapsed)
	}
}

func TestNamedMJAI_3pSkip_DeltaStream_AndReachReply(t *testing.T) {
	t.Setenv("GO_WANT_MJAI_HELPER", "1")
	t.Setenv("GO_MJAI_MODE", "normal")

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	eng := NewNamedMJAIEngine("mortal", exe, true, "-test.run=^TestMJAIHelperProcess$")
	eng.deadline = 1500 * time.Millisecond
	defer eng.Close()

	if eng.Name() != "mortal" {
		t.Fatalf("Name() = %q, want mortal", eng.Name())
	}

	h := make([]int, 34)
	for _, tile := range []int{0, 1, 2, 4, 5, 6, 13, 14, 15, 20, 21, 22, 29, 30} {
		h[tile]++
	}
	view3p := &GameView{
		Hand34:       h,
		PlayerNumber: 3,
		Operations:   []Operation{{Type: 1, Index: 0}},
		DrawnTile:    30,
	}
	if _, _, err := eng.DecideCandidates(view3p); err == nil {
		t.Fatal("fourPlayerOnly=true 在 PlayerNumber=3 时应跳过并返回 error")
	}

	// 同局增量流式投喂验证
	q13 := make([]string, 13)
	for i := range q13 {
		q13[i] = "?"
	}
	h13 := []string{"1m", "2m", "3m", "5mr", "6m", "7m", "5p", "6p", "7p", "3s", "4s", "5s", "W"}
	stream := []map[string]interface{}{
		{
			"type": "start_kyoku", "bakaze": "E", "kyoku": 1, "honba": 0, "kyotaku": 0,
			"oya": 0, "dora_marker": "4m", "scores": []int{25000, 25000, 25000, 25000},
			"tehais": [][]string{h13, q13, q13, q13},
		},
		{"type": "tsumo", "actor": 0, "pai": "N"},
	}
	v1 := &GameView{
		Hand34:       h,
		PlayerNumber: 4,
		Operations:   []Operation{{Type: 1, Index: 0}},
		DrawnTile:    30,
		MJAIKyokuID:  999,
		MJAIStream:   stream,
	}
	dec1, _, err := eng.DecideCandidates(v1)
	if err != nil || dec1.Tile != 29 {
		t.Fatalf("增量首手失败: dec=%+v err=%v", dec1, err)
	}
	if eng.sentEvents != 2 || eng.lastKyokuID != 999 {
		t.Fatalf("期望 sentEvents=2, kyokuID=999，实际 sent=%d id=%d", eng.sentEvents, eng.lastKyokuID)
	}

	stream2 := append(append([]map[string]interface{}{}, stream...),
		map[string]interface{}{"type": "dahai", "actor": 0, "pai": "N", "tsumogiri": true},
		map[string]interface{}{"type": "tsumo", "actor": 0, "pai": "N"},
	)
	v2 := &GameView{
		Hand34:       h,
		PlayerNumber: 4,
		Operations:   []Operation{{Type: 1, Index: 0}},
		DrawnTile:    30,
		MJAIKyokuID:  999,
		MJAIStream:   stream2,
	}
	dec2, _, err := eng.DecideCandidates(v2)
	if err != nil || dec2.Tile != 29 {
		t.Fatalf("同局增量次手失败: dec=%+v err=%v", dec2, err)
	}
	if eng.sentEvents != 4 {
		t.Fatalf("期望增量后 sentEvents=4，实际 %d", eng.sentEvents)
	}

	// reach 无 pai 时从 q_values + mask_bits 提取最高 Q 弃牌
	qv := make([]float64, 46)
	qv[0] = -3.0
	qv[29] = 1.8
	qv[37] = 2.5
	rep := &mjaiReply{
		Type:  "reach",
		Actor: 0,
		Meta: &mjaiMeta{
			QValues:  qv,
			MaskBits: (uint64(1) << 0) | (uint64(1) << 29) | (uint64(1) << 37),
		},
	}
	rDec, rCands, err := parseMJAIReply(v1, rep)
	if err != nil || rDec.Tile != 29 || len(rCands) != 2 {
		t.Fatalf("reach 响应应从 q_values 提取最优切牌 W(29): dec=%+v cands=%+v err=%v", rDec, rCands, err)
	}
}

func TestParseMJAIReplyCompactSoftmaxReachAndBounds(t *testing.T) {
	h := make([]int, 34)
	h[0], h[4], h[29] = 1, 1, 1 // 1m, 5m, W
	view := &GameView{
		Hand34:       h,
		PlayerNumber: 4,
		Operations:   []Operation{{Type: 1, Index: 0}},
		DrawnTile:    29,
	}

	// 1) Compact q_values（仅 3 个置位 bit: 0=1m, 29=W, 34=5mr）+ Reach winner boost
	mask := (uint64(1) << 0) | (uint64(1) << 29) | (uint64(1) << 34)
	rep := &mjaiReply{
		Type:  "reach",
		Actor: 0,
		Pai:   "5mr",
		Meta: &mjaiMeta{
			QValues:  []float64{-1.0, 2.0, 1.5}, // W=2.0 高于 5mr=1.5，Reach 胜出标记应将 5m(4) 提升至首位
			MaskBits: mask,
		},
	}
	dec, cands, err := parseMJAIReply(view, rep)
	if err != nil {
		t.Fatalf("parseMJAIReply compact reach failed: %v", err)
	}
	if dec.Tile != 4 {
		t.Fatalf("Reach winner boost 后首位应为 5m(4)，实际 got %d (cands=%+v)", dec.Tile, cands)
	}
	// 非 reach 紧凑 softmax 总和应严格 ≈ 1.0
	rep2 := &mjaiReply{
		Type:  "dahai",
		Actor: 0,
		Pai:   "W",
		Meta: &mjaiMeta{
			QValues:  []float64{-1.0, 2.0, 1.0},
			MaskBits: mask,
		},
	}
	_, cands2, err := parseMJAIReply(view, rep2)
	if err != nil {
		t.Fatalf("parseMJAIReply compact dahai failed: %v", err)
	}
	sum := 0.0
	for _, c := range cands2 {
		sum += c.Score
	}
	if math.Abs(sum-1.0) > 1e-6 {
		t.Fatalf("softmax 候选分和应约等于 1.0，实际 %.6f", sum)
	}

	// 2) buildMJAIEventStream 三麻越界牌/第5张/最大摸巡边界保护
	h3 := make([]int, 34)
	h3[0], h3[8], h3[9], h3[10], h3[11], h3[13] = 4, 1, 1, 1, 1, 4
	h3[2] = 1 // 非法三麻 3m，应被过滤
	h3[27] = 2
	longRiver := make([]int, 40)
	for i := range longRiver {
		longRiver[i] = 28 // 重复超 4 张 + 超 55 巡
	}
	v3 := &GameView{
		Hand34:       h3,
		PlayerNumber: 3,
		SelfRiver:    longRiver,
		Opponents: [3]OpponentView{
			{River: longRiver},
			{River: longRiver},
		},
		DrawnTile:  27,
		Operations: []Operation{{Type: 1, Index: 0}},
	}
	evs := buildMJAIEventStream(v3)
	if len(evs) == 0 || evs[len(evs)-1]["type"] != "tsumo" {
		t.Fatalf("buildMJAIEventStream(3p) 结尾应为 tsumo，实际 len=%d", len(evs))
	}
	tsumoCount := 0
	for _, ev := range evs {
		if ev["type"] == "tsumo" {
			tsumoCount++
		}
	}
	if tsumoCount > 55 {
		t.Fatalf("三麻流总摸牌数不得超过 55，实际 %d", tsumoCount)
	}

	// 3) brokenKyoku + 显式 error 响应
	if _, _, err := parseMJAIReply(view, &mjaiReply{Type: "none", Error: "mock boom"}); err == nil {
		t.Fatal("type=none 且带 Error 时应报错")
	}
}
