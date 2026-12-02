package main

// stability_v331_test.go
// v3.31 修复项的单测：凭证帧过滤 / 日志脱敏 / Origin 防护 / 终局去重 /
// anyRiichi 排除自家 / wire varint 溢出 / rewriteFileLines 清洗。

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// ─── 凭证帧过滤 ──────────────────────────────────────────────────────────────

func TestWsFrameHasCredentials(t *testing.T) {
	// Lobby 登录帧的帧名是明文 ASCII（Lobby 连接不走 XOR 加密）
	login := []byte("\x01\x12.lq.Lobby.oauth2Login" + `{"access_token":"3bf01acb-e239-472f-9be5-000000000000","type":0}`)
	if !wsFrameHasCredentials(login) {
		t.Fatal("oauth2Login 帧应被识别为敏感帧")
	}
	res := []byte("\x01\x0e.lq.ResLogin")
	if !wsFrameHasCredentials(res) {
		t.Fatal("ResLogin 帧应被识别为敏感帧")
	}

	heartbeat := []byte("\x01\x13.lq.Lobby.heatbeat")
	if wsFrameHasCredentials(heartbeat) {
		t.Fatal("心跳帧不应被误判为敏感帧（过滤过宽会饿死恢复链的心跳判据）")
	}
	action := []byte{1, 2, 0, 0, 0x9d, 0x7c} // 密文 Action 帧
	if wsFrameHasCredentials(action) {
		t.Fatal("密文 Action 帧不应被误判")
	}
}

// ─── 日志脱敏 ────────────────────────────────────────────────────────────────

func TestScrubTokens(t *testing.T) {
	in := `{"access_token":"a505eb4c-2e11-2233-4455-667788990011","token":"secret-token-value","refresh_token":"r1","uuid":"keep-me","foo":"bar"}`
	out := scrubTokens(in)
	if strings.Contains(out, "a505eb4c") || strings.Contains(out, "secret-token-value") || strings.Contains(out, `"r1"`) {
		t.Fatalf("token 值未脱敏: %s", out)
	}
	if !strings.Contains(out, `"***"`) {
		t.Fatalf("应保留键名并以 *** 占位: %s", out)
	}
	if !strings.Contains(out, "keep-me") || !strings.Contains(out, "bar") {
		t.Fatalf("非 token 字段不应被误伤: %s", out)
	}
	// echo 日志的转义形态：帧 JSON 被包成字符串，内层引号全是 \"（实测踩坑）
	esc := `{"message":"{\"account\":{\"gold\":3734},\"access_token\":\"a505eb4c-2e4f-49f9-dad87bb02881\"}"}`
	out2 := scrubTokens(esc)
	if strings.Contains(out2, "a505eb4c") {
		t.Fatalf("转义形态 token 值未脱敏: %s", out2)
	}
	if !strings.Contains(out2, `\"access_token\":\"***\"`) {
		t.Fatalf("转义形态脱敏后结构不符: %s", out2)
	}
	if !strings.Contains(out2, `"gold\":3734`) {
		t.Fatalf("转义形态非 token 字段被误伤: %s", out2)
	}
	// 无 token 内容时原样返回（快速路径）
	plain := `{"name":".lq.ActionNewRound"}`
	if scrubTokens(plain) != plain {
		t.Fatal("无 token 内容应原样返回")
	}
}

// ─── Origin 防护 ─────────────────────────────────────────────────────────────

func TestOriginAllowed(t *testing.T) {
	mk := func(host string, hdr map[string]string) *http.Request {
		r, _ := http.NewRequest("GET", "http://"+host+"/stats", nil)
		for k, v := range hdr {
			r.Header.Set(k, v)
		}
		r.Host = host
		return r
	}
	cases := []struct {
		name string
		req  *http.Request
		want bool
	}{
		{"无 Origin/Referer（curl/本机直连）", mk("127.0.0.1:12121", nil), true},
		{"本机 Origin", mk("127.0.0.1:12121", map[string]string{"Origin": "http://127.0.0.1:12121"}), true},
		{"localhost 同端口", mk("127.0.0.1:12121", map[string]string{"Origin": "http://localhost:12121"}), true},
		{"localhost 跨端口拒绝", mk("127.0.0.1:12121", map[string]string{"Origin": "http://localhost:8080"}), false},
		{"IPv6 本机", mk("127.0.0.1:12121", map[string]string{"Origin": "http://[::1]:12121"}), true},
		{"跨站 Origin", mk("127.0.0.1:12121", map[string]string{"Origin": "https://evil.com"}), false},
		{"Origin null（沙箱 iframe）", mk("127.0.0.1:12121", map[string]string{"Origin": "null"}), false},
		{"跨站 Referer", mk("127.0.0.1:12121", map[string]string{"Referer": "http://evil.com/x"}), false},
		{"同源局域网（listen_all）", mk("192.168.1.5:12121", map[string]string{"Origin": "http://192.168.1.5:12121"}), true},
		{"伪造同源 Host 不匹配", mk("127.0.0.1:12121", map[string]string{"Origin": "http://192.168.1.5:12121"}), false},
		{"非法 Origin 值", mk("127.0.0.1:12121", map[string]string{"Origin": "http://[bad"}), false},
	}
	for _, c := range cases {
		if got := originAllowed(c.req); got != c.want {
			t.Errorf("%s: want %v got %v", c.name, c.want, got)
		}
	}
}

// ─── 终局去重（双路径 10 秒窗口）────────────────────────────────────────────

func TestHandleGameEndDedupe(t *testing.T) {
	dir := t.TempDir()
	orig := statsFile
	statsFile = filepath.Join(dir, "stats.json")
	defer func() { statsFile = orig }()
	origGlobal := globalStats
	globalStats = &SessionStats{StartTime: time.Now()}
	defer func() { globalStats = origGlobal }()
	atomic.StoreInt64(&lastGameEndHandledAt, 0) // v3.32：清零去重窗（前面测试触发过的终局会让首次调用被吞）

	d := &majsoulRoundData{selfSeat: 0}
	d.msg = &majsoulMessage{RawGameEndResult: &majsoulGameEndResult{Players: []struct {
		Seat       int `json:"seat"`
		TotalPoint int `json:"total_point"`
		PartPoint1 int `json:"part_point_1"`
		Gold       int `json:"gold"`
		GradingScore int `json:"grading_score"`
	}{{Seat: 0, TotalPoint: 30000}}}}

	d.HandleGameEnd() // 路径一：feedFrame 直调
	d.HandleGameEnd() // 路径二：分析队列毫秒级先后到达 → 应被去重
	if n := globalStats.ToResponse().GamesPlayed; n != 1 {
		t.Fatalf("同一终局双路径应只记 1 场，实得 %d", n)
	}
	if s := globalStats.ToResponse().ScoreDelta; s != 30000 {
		t.Fatalf("v3.34 口径：score_delta 应为 total_point 30000（零和差值不再减 25000），实得 %d", s)
	}
	// v3.33：场胜口径 = 终局自家分数并列最高（唯一玩家 30000 → 胜）
	if w := globalStats.ToResponse().GamesWon; w != 1 {
		t.Fatalf("自家分数并列最高应记场胜 1，实得 %d", w)
	}
}

// TestHandleGameEndWonSemantics v3.33 场胜口径：非最高分不算胜、并列最高算胜
func TestHandleGameEndWonSemantics(t *testing.T) {
	type p = struct {
		Seat       int `json:"seat"`
		TotalPoint int `json:"total_point"`
		PartPoint1 int `json:"part_point_1"`
		Gold       int `json:"gold"`
		GradingScore int `json:"grading_score"`
	}
	mk := func(seats, points []int) []p {
		ps := make([]p, len(seats))
		for i := range seats {
			ps[i] = p{Seat: seats[i], TotalPoint: points[i]}
		}
		return ps
	}

	dir := t.TempDir()
	orig := statsFile
	statsFile = filepath.Join(dir, "stats.json")
	defer func() { statsFile = orig }()
	origGlobal := globalStats
	defer func() { globalStats = origGlobal }()

	// 自家（seat 2）垫底 → 不算胜
	globalStats = &SessionStats{StartTime: time.Now()}
	atomic.StoreInt64(&lastGameEndHandledAt, 0)
	d := &majsoulRoundData{selfSeat: 2}
	d.msg = &majsoulMessage{RawGameEndResult: &majsoulGameEndResult{Players: mk(
		[]int{0, 1, 2, 3}, []int{40000, 32000, 8000, 20000})}}
	d.HandleGameEnd()
	if w := globalStats.ToResponse().GamesWon; w != 0 {
		t.Fatalf("垫底不应记场胜，实得 %d", w)
	}

	// 自家（seat 1）并列最高 → 算胜
	globalStats = &SessionStats{StartTime: time.Now()}
	atomic.StoreInt64(&lastGameEndHandledAt, 0)
	d2 := &majsoulRoundData{selfSeat: 1}
	d2.msg = &majsoulMessage{RawGameEndResult: &majsoulGameEndResult{Players: mk(
		[]int{0, 1, 2, 3}, []int{35000, 35000, 20000, 20000})}}
	d2.HandleGameEnd()
	if w := globalStats.ToResponse().GamesWon; w != 1 {
		t.Fatalf("并列最高应记场胜 1，实得 %d", w)
	}
}

// ─── anyRiichi 排除自家 ──────────────────────────────────────────────────────

func TestAnyRiichiExcludesSelf(t *testing.T) {
	// 设定自家座位为 0
	analysisCacheMu.Lock()
	origSeat := _currentSeat
	_currentSeat = 0
	analysisCacheMu.Unlock()
	defer func() {
		analysisCacheMu.Lock()
		_currentSeat = origSeat
		analysisCacheMu.Unlock()
	}()

	river.mu.Lock()
	origRiichi := river.riichi
	river.riichi = [4]bool{true, false, false, false} // 只有自家立直
	river.mu.Unlock()
	defer func() {
		river.mu.Lock()
		river.riichi = origRiichi
		river.mu.Unlock()
	}()

	if anyRiichi() {
		t.Fatal("自家立直不应触发防守判定（旧 bug：立直中误入防守 → 卡手）")
	}

	river.mu.Lock()
	river.riichi = [4]bool{true, true, false, false}
	river.mu.Unlock()
	if !anyRiichi() {
		t.Fatal("他家立直仍应触发防守判定")
	}
}

// ─── wire varint 溢出（超长长度不得 panic）────────────────────────────────

func TestDecodeWireFieldsVarintOverflow(t *testing.T) {
	// field 1 / wireBytes(2) → tag 0x0A，随后长度 varint = 2^63
	buf := []byte{0x0A}
	var lb [binary.MaxVarintLen64]byte
	n := binary.PutUvarint(lb[:], 1<<63)
	buf = append(buf, lb[:n]...)
	err := decodeWireFields("", nil, buf, map[string]interface{}{})
	if err == nil {
		t.Fatal("超长 varint 应返回错误而非静默通过")
	}
}

// ─── rewriteFileLines 磁盘清洗 ──────────────────────────────────────────────

func TestRewriteFileLines(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "ws.jsonl")
	content := "keep1\nBAD-oauth2Login\nkeep2\nBAD-resLogin\n"
	if err := os.WriteFile(p, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	dropped := rewriteFileLines(p, func(line []byte) []byte {
		if strings.Contains(string(line), "BAD-") {
			return nil
		}
		return line
	})
	if dropped != 2 {
		t.Fatalf("应删除 2 行，实得 %d", dropped)
	}
	data, _ := os.ReadFile(p)
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 2 || lines[0] != "keep1" || lines[1] != "keep2" {
		t.Fatalf("清洗结果不符: %q", string(data))
	}

	// 不存在的文件静默返回
	if n := rewriteFileLines(filepath.Join(dir, "nope"), func(l []byte) []byte { return l }); n != 0 {
		t.Fatal("不存在的文件应返回 0")
	}
}

// ─── 帧语料 hex 敏感行匹配（清洗旧文件用）─────────────────────────────────

func TestScrubHexName(t *testing.T) {
	// wsframes.jsonl 行内是 hex 帧体：oauth2Login 的 hex 必须能被命中
	rec := map[string]interface{}{"hex": "2e6c712e4c6f626279" + hexName("oauth2Login")}
	b, _ := json.Marshal(rec)
	if !strings.Contains(string(b), hexName("oauth2Login")) {
		t.Fatal("hexName 生成不符")
	}
	for _, pat := range wsFrameSensitive {
		s := string(b)
		_ = s
		h := hexName(string(pat))
		if strings.Contains(string(b), h) {
			// 命中任一敏感名的 hex 形态即视为该行需删除
			return
		}
	}
	t.Fatal("含 oauth2Login hex 的行应能被 scrubSensitiveOnDisk 的匹配逻辑命中")
}

// ─── 常量时间 token 比较 ─────────────────────────────────────────────────────

func TestTokenMatch(t *testing.T) {
	if !tokenMatch("abc", "abc") || tokenMatch("abc", "abd") || tokenMatch("", "x") {
		t.Fatal("tokenMatch 判定错误")
	}
}

// ─── webhook 坏 URL 不崩进程 ────────────────────────────────────────────────

func TestPostAlertWebhookBadURL(t *testing.T) {
	// URL 含空格 → http.NewRequest 返回 nil req。旧实现把 nil 交给
	// client.Do 在裸 goroutine 里 panic 杀进程；现在应静默返回
	postAlertWebhook("http://bad url with space/api", "test", "msg")
	// 正常格式但不可达 → client.Do 错误路径
	postAlertWebhook("http://127.0.0.1:1/", "test", "msg")
}

// ─── msLoadXCache 接线（xkeys.json 只写不读的回归）────────────────────────

func TestXCacheRoundtrip(t *testing.T) {
	dir := t.TempDir()
	orig := msXCacheFile
	msXCacheFile = filepath.Join(dir, "xkeys.json")
	defer func() { msXCacheFile = orig }()

	msSolver.mu.Lock()
	origSolved := msSolver.solved
	origCands := msSolver.candidates
	msSolver.solved = map[int]byte{}
	msSolver.candidates = map[int][]byte{}
	msSolver.solved[555] = 0x42
	msSolver.mu.Unlock()
	defer func() {
		msSolver.mu.Lock()
		msSolver.solved = origSolved
		msSolver.candidates = origCands
		msSolver.mu.Unlock()
	}()

	msPersistXCache()
	if _, err := os.Stat(msXCacheFile); err != nil {
		t.Fatalf("xkeys.json 未落盘: %v", err)
	}
	// 清内存后重新加载（v3.31 前 msLoadXCache 从未被调用）
	msSolver.mu.Lock()
	msSolver.solved = map[int]byte{}
	msSolver.mu.Unlock()
	msLoadXCache()
	msSolver.mu.Lock()
	v, ok := msSolver.solved[555]
	msSolver.mu.Unlock()
	if !ok || v != 0x42 {
		t.Fatalf("X 缓存重启加载失败: got (%v,%v) want 0x42", v, ok)
	}
	_ = time.Now
}

// TestStatsScoreSemanticsMigration v3.34 一次性迁移：旧口径 score_delta
// （多减 25000/场）加载时补正，且带 v2 标记后二次加载不重复迁移
func TestStatsScoreSemanticsMigration(t *testing.T) {
	dir := t.TempDir()
	orig := statsFile
	statsFile = filepath.Join(dir, "stats.json")
	defer func() { statsFile = orig }()
	origGlobal := globalStats
	defer func() { globalStats = origGlobal }()

	// 旧格式文件：68 场 -1045100（v3.33 时期的真实存量）
	old := `{"gold_delta":0,"friendship_gained":0,"games_played":68,"games_won":0,"score_delta":-1045100,"rounds_played":176,"rounds_won":20}`
	if err := os.WriteFile(statsFile, []byte(old), 0644); err != nil {
		t.Fatal(err)
	}
	globalStats = &SessionStats{StartTime: time.Now()}
	loadStats()
	if s := globalStats.ScoreDelta; s != -1045100+25000*68 {
		t.Fatalf("旧口径应补正 +25000×68 = %+d，实得 %+d", -1045100+25000*68, s)
	}
	// 落盘后应带 v2 标记
	globalStats.saveStatsLocked()
	data, _ := os.ReadFile(statsFile)
	if !bytes.Contains(data, []byte(`"score_semantics":"v2"`)) {
		t.Fatalf("迁移后落盘应带 v2 标记: %s", data)
	}
	// 二次加载（模拟重启）：不再迁移
	globalStats = &SessionStats{StartTime: time.Now()}
	loadStats()
	if s := globalStats.ScoreDelta; s != -1045100+25000*68 {
		t.Fatalf("v2 标记后二次加载不得重复迁移，实得 %+d", s)
	}
}

// TestDecisionDiskLog v3.34：决策落盘证据链——recordDecision 应在
// decisions.jsonl 追加含 pass_reason/座位/来源的完整行（pass 决策也落盘）
func TestDecisionDiskLog(t *testing.T) {
	dir := t.TempDir()
	orig := decisionsFile
	decisionsFile = filepath.Join(dir, "decisions.jsonl")
	defer func() { decisionsFile = orig }()

	setAnalysisSeat(2)
	pass := passAction("riichi-defense")
	recordDecision(pass, 3, 1, "protocol")
	// appendDecisionDisk 是锁外 goroutine，等它落地
	deadline := time.Now().Add(2 * time.Second)
	var data []byte
	for time.Now().Before(deadline) {
		data, _ = os.ReadFile(decisionsFile)
		if len(data) > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if len(data) == 0 {
		t.Fatal("decisions.jsonl 未落盘")
	}
	var entry struct {
		Seat   int    `json:"seat"`
		Round  int    `json:"round"`
		Source string `json:"source"`
		Action struct {
			ActionType string `json:"action_type"`
			PassReason string `json:"pass_reason"`
		} `json:"action"`
	}
	if err := json.Unmarshal(data[:len(data)-1], &entry); err != nil {
		t.Fatalf("落盘行不是合法 JSON: %v (%s)", err, data)
	}
	if entry.Seat != 2 || entry.Round != 3 || entry.Source != "protocol" {
		t.Fatalf("字段不符: %+v", entry)
	}
	if entry.Action.ActionType != "pass" || entry.Action.PassReason != "riichi-defense" {
		t.Fatalf("pass 原因码未落盘: %+v", entry.Action)
	}
}
