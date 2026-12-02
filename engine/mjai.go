package engine

// engine/mjai.go —— Akagi / Mortal 标准 mjai 协议子进程适配器
//
// 参考 shinkuan/Akagi 的进程隔离架构：
//   - 通过 stdin/stdout JSONL 与外部 mjai 兼容 AI 进程（如 Mortal、Akagi native_bot、
//     akochan-mjai 等 AGPL/Python/Rust/PyTorch/Candle 引擎）通信
//   - 解析 Mortal 扩展元数据（meta.q_values + meta.mask_bits 或 meta.eval），
//     提取 Top-5 合法弃牌候选分送入 EnginePool 加权融合
//   - 支持配置 config.json engines.mjai_bin / engines.mjai_args 或环境变量 QH_MJAI_BIN；
//     未配置或子进程超时/崩溃时安全返回 error，由 EnginePool 剔除，绝不阻塞出牌窗口

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"math/bits"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const mjaiDefaultDeadline = 800 * time.Millisecond

// MJAIEngine 兼容 mjai 协议的外部 AI 子进程引擎（实现 DecisionEngine + CandidateProvider）。
type MJAIEngine struct {
	mu             sync.Mutex
	name           string
	fourPlayerOnly bool
	binPath        string
	args           []string
	deadline       time.Duration

	cmd           *exec.Cmd
	stdin         *json.Encoder
	stdout        *bufio.Scanner
	stdinCloser   io.Closer
	stdoutCloser  io.Closer
	serial        chan struct{}
	gen           uint64
	inKyoku       bool
	brokenKyoku   bool
	lastPlayerNum int
	lastKyokuID   uint64
	sentEvents    int
}

// NewMJAIEngine 创建 mjai 子进程引擎。binPath 为空时尝试读取环境变量 QH_MJAI_BIN。
func NewMJAIEngine(binPath string, args ...string) *MJAIEngine {
	return NewNamedMJAIEngine("mjai", binPath, false, args...)
}

// NewNamedMJAIEngine 创建具名 mjai 子进程引擎（如 "mortal" / "akagi"），可指定仅支持四麻。
func NewNamedMJAIEngine(name, binPath string, fourPlayerOnly bool, args ...string) *MJAIEngine {
	name = strings.TrimSpace(name)
	if name == "" {
		name = "mjai"
	}
	if binPath == "" {
		binPath = strings.TrimSpace(os.Getenv("QH_MJAI_BIN"))
	}
	return &MJAIEngine{
		name:           name,
		fourPlayerOnly: fourPlayerOnly,
		binPath:        binPath,
		args:           append([]string(nil), args...),
		deadline:       mjaiDefaultDeadline,
		serial:         make(chan struct{}, 1),
	}
}

func (m *MJAIEngine) Name() string {
	if m.name != "" {
		return m.name
	}
	return "mjai"
}

func (m *MJAIEngine) SetDeadline(d time.Duration) {
	if d <= 0 {
		return
	}
	m.mu.Lock()
	m.deadline = d
	m.mu.Unlock()
}

func (m *MJAIEngine) Configured() bool {
	return strings.TrimSpace(m.binPath) != ""
}

func (m *MJAIEngine) Alive() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.cmd != nil && m.cmd.Process != nil
}

func (m *MJAIEngine) Close() {
	m.mu.Lock()
	cmd := m.killDetachedLocked()
	m.mu.Unlock()
	if cmd != nil && cmd.Process != nil {
		_, _ = cmd.Process.Wait()
	}
}

func (m *MJAIEngine) killDetachedLocked() *exec.Cmd {
	cmd := m.cmd
	if m.stdinCloser != nil {
		_ = m.stdinCloser.Close()
	}
	if m.stdoutCloser != nil {
		_ = m.stdoutCloser.Close()
	}
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
	m.cmd, m.stdin, m.stdout = nil, nil, nil
	m.stdinCloser, m.stdoutCloser = nil, nil
	m.inKyoku = false
	m.brokenKyoku = false
	m.lastPlayerNum = 0
	m.lastKyokuID = 0
	m.sentEvents = 0
	return cmd
}

func (m *MJAIEngine) killLocked() {
	cmd := m.killDetachedLocked()
	if cmd != nil && cmd.Process != nil {
		_, _ = cmd.Process.Wait()
	}
}

func (m *MJAIEngine) killGen(gen uint64) {
	m.mu.Lock()
	if m.gen != gen {
		m.mu.Unlock()
		return
	}
	cmd := m.killDetachedLocked()
	m.mu.Unlock()
	if cmd != nil && cmd.Process != nil {
		_, _ = cmd.Process.Wait()
	}
}

// Tile34ToMJAI 将内部 0..33 牌索引转换为 mjai 牌码（赤五为 "5mr"/"5pr"/"5sr"，字牌为 E/S/W/N/P/F/C）。
func Tile34ToMJAI(tile34 int, isRed bool) string {
	if tile34 < 0 || tile34 >= 34 {
		return "?"
	}
	if tile34 < 27 {
		suits := [3]string{"m", "p", "s"}
		suit := suits[tile34/9]
		num := tile34%9 + 1
		if isRed && num == 5 {
			return "5" + suit + "r"
		}
		return strconv.Itoa(num) + suit
	}
	honors := [7]string{"E", "S", "W", "N", "P", "F", "C"}
	return honors[tile34-27]
}

// MJAIToTile34 将 mjai 牌码（"5mr" / "0m" / "E" / "1z" 等）解析回内部 0..33 牌索引。
func MJAIToTile34(pai string) (tile34 int, isRed bool, ok bool) {
	s := strings.TrimSpace(pai)
	if s == "" || s == "?" {
		return -1, false, false
	}
	switch s {
	case "E", "1z":
		return 27, false, true
	case "S", "2z":
		return 28, false, true
	case "W", "3z":
		return 29, false, true
	case "N", "4z":
		return 30, false, true
	case "P", "5z":
		return 31, false, true
	case "F", "6z":
		return 32, false, true
	case "C", "7z":
		return 33, false, true
	case "5mr", "0m":
		return 4, true, true
	case "5pr", "0p":
		return 13, true, true
	case "5sr", "0s":
		return 22, true, true
	}
	if len(s) == 2 {
		num := int(s[0] - '0')
		if num >= 1 && num <= 9 {
			switch s[1] {
			case 'm':
				return num - 1, false, true
			case 'p':
				return 9 + num - 1, false, true
			case 's':
				return 18 + num - 1, false, true
			}
		}
	}
	return -1, false, false
}

// DoraTileToMJAIMarker 将 GameView.DoraIndicators 中的“宝牌本身”还原为 mjai start_kyoku/dora 事件所需的“宝牌指示牌”。
func DoraTileToMJAIMarker(doraTile34, playerNumber int) string {
	if doraTile34 < 0 || doraTile34 >= 34 {
		return "1m"
	}
	if doraTile34 < 27 {
		suit := doraTile34 / 9
		num := doraTile34 % 9
		if playerNumber == 3 && suit == 0 {
			// 三麻万子仅使用 1m(0) 与 9m(8)，互为指示牌
			if num == 0 {
				return Tile34ToMJAI(8, false)
			}
			if num == 8 {
				return Tile34ToMJAI(0, false)
			}
		}
		indNum := (num + 8) % 9
		return Tile34ToMJAI(suit*9+indNum, false)
	}
	if doraTile34 <= 30 {
		return Tile34ToMJAI(27+(doraTile34-27+3)%4, false)
	}
	return Tile34ToMJAI(31+(doraTile34-31+2)%3, false)
}

type mjaiMeta struct {
	QValues  []float64       `json:"q_values,omitempty"`
	MaskBits uint64          `json:"mask_bits,omitempty"`
	Eval     [][]interface{} `json:"eval,omitempty"`
}

type mjaiReply struct {
	Type      string    `json:"type"`
	Actor     int       `json:"actor,omitempty"`
	Pai       string    `json:"pai,omitempty"`
	Tsumogiri bool      `json:"tsumogiri,omitempty"`
	Error     string    `json:"error,omitempty"`
	Meta      *mjaiMeta `json:"meta,omitempty"`
}

func (m *MJAIEngine) Decide(view *GameView) (Decision, error) {
	dec, _, err := m.DecideCandidates(view)
	return dec, err
}

func (m *MJAIEngine) DecideCandidates(view *GameView) (Decision, []Candidate, error) {
	if !m.Configured() {
		return Decision{}, nil, fmt.Errorf("mjai 引擎未配置 (mjai_bin)")
	}
	if view == nil {
		return Decision{}, nil, fmt.Errorf("mjai 收到空视图")
	}
	if m.fourPlayerOnly && view.PlayerNumber == 3 {
		return Decision{}, nil, fmt.Errorf("%s 仅支持四麻，三麻自动跳过", m.Name())
	}
	hasDiscard := false
	for _, op := range view.Operations {
		if op.Type == 1 {
			hasDiscard = true
			break
		}
	}
	if !hasDiscard {
		return Decision{OpType: 0, Tile: -1}, nil, nil
	}

	m.mu.Lock()
	deadline := m.deadline
	m.mu.Unlock()
	if deadline <= 0 {
		deadline = mjaiDefaultDeadline
	}

	waitStart := time.Now()
	select {
	case m.serial <- struct{}{}:
	case <-time.After(deadline):
		return Decision{}, nil, fmt.Errorf("mjai 引擎忙（超过 %v）", deadline)
	}
	defer func() { <-m.serial }()

	rem := deadline - time.Since(waitStart)
	if rem < 50*time.Millisecond {
		rem = 50 * time.Millisecond
	}
	start := time.Now()
	rep, err := m.queryOnce(view, rem)
	if err != nil && time.Since(start) < rem/2 {
		if rep2, err2 := m.queryOnce(view, rem-time.Since(start)); err2 == nil {
			rep, err = rep2, nil
		}
	}
	if err != nil {
		return Decision{}, nil, err
	}
	dec, cands, parseErr := parseMJAIReply(view, rep)
	if parseErr != nil && len(view.MJAIStream) > 0 && time.Since(start) < rem*3/4 {
		// 增量流偶发与子进程状态脱同步时：重建子进程并以快照合成重试一次，防止整手丢失 NN 投票
		m.Close()
		fallbackView := *view
		fallbackView.MJAIKyokuID = 0
		fallbackView.MJAIStream = nil
		if rep2, err2 := m.queryOnce(&fallbackView, rem-time.Since(start)); err2 == nil {
			if dec2, cands2, perr2 := parseMJAIReply(&fallbackView, rep2); perr2 == nil {
				return dec2, cands2, nil
			}
		}
	}
	return dec, cands, parseErr
}

func (m *MJAIEngine) ensureAndSendStartGameLocked() (uint64, *json.Encoder, *bufio.Scanner, bool, error) {
	fresh := m.cmd == nil || m.cmd.Process == nil
	if fresh {
		cmd := exec.Command(m.binPath, m.args...)
		cmd.Stderr = os.Stderr
		stdinPipe, err := cmd.StdinPipe()
		if err != nil {
			return 0, nil, nil, false, err
		}
		stdoutPipe, err := cmd.StdoutPipe()
		if err != nil {
			_ = stdinPipe.Close()
			return 0, nil, nil, false, err
		}
		if err := cmd.Start(); err != nil {
			_ = stdinPipe.Close()
			_ = stdoutPipe.Close()
			return 0, nil, nil, false, fmt.Errorf("启动 mjai 引擎 %s 失败: %w", m.binPath, err)
		}
		m.gen++
		m.cmd = cmd
		m.stdinCloser = stdinPipe
		m.stdoutCloser = stdoutPipe
		m.stdin = json.NewEncoder(stdinPipe)
		m.stdout = bufio.NewScanner(stdoutPipe)
		m.stdout.Buffer(make([]byte, 1024*1024), 1024*1024)
		m.inKyoku = false
		m.brokenKyoku = false
	}
	return m.gen, m.stdin, m.stdout, fresh, nil
}

func (m *MJAIEngine) queryOnce(view *GameView, deadline time.Duration) (*mjaiReply, error) {
	pNum := 4
	if view.PlayerNumber == 3 {
		pNum = 3
	}

	m.mu.Lock()
	if m.cmd != nil && m.lastPlayerNum != 0 && m.lastPlayerNum != pNum {
		m.killLocked()
	}
	gen, stdin, stdout, fresh, err := m.ensureAndSendStartGameLocked()
	prevInKyoku := m.inKyoku
	prevBroken := m.brokenKyoku
	prevKyokuID := m.lastKyokuID
	prevSent := m.sentEvents
	m.mu.Unlock()
	if err != nil {
		return nil, err
	}

	watchdog := time.AfterFunc(deadline, func() { m.killGen(gen) })
	defer watchdog.Stop()

	sendAndAck := func(ev interface{}) (*mjaiReply, error) {
		if err := stdin.Encode(ev); err != nil {
			m.killGen(gen)
			return nil, fmt.Errorf("mjai 写失败: %w", err)
		}
		if !stdout.Scan() {
			m.killGen(gen)
			return nil, fmt.Errorf("mjai 输出中断: %w", stdout.Err())
		}
		var rep mjaiReply
		if err := json.Unmarshal(stdout.Bytes(), &rep); err != nil {
			m.killGen(gen)
			return nil, fmt.Errorf("mjai JSON 解析失败: %w", err)
		}
		return &rep, nil
	}

	if fresh {
		names := []string{"0", "1", "2", "3"}
		if pNum == 3 {
			names = []string{"0", "1", "2"}
		}
		if _, err := sendAndAck(map[string]interface{}{
			"type":    "start_game",
			"id":      0,
			"names":   names,
			"can_act": false,
		}); err != nil {
			return nil, err
		}
	}

	var events []map[string]interface{}
	nextSentCount := 0
	nextKyokuID := uint64(0)

	if len(view.MJAIStream) > 0 {
		canDelta := !fresh && prevInKyoku && !prevBroken && view.MJAIKyokuID != 0 && prevKyokuID == view.MJAIKyokuID && prevSent > 0 && prevSent < len(view.MJAIStream)
		if !canDelta && prevInKyoku {
			if _, err := sendAndAck(map[string]interface{}{
				"type":    "end_kyoku",
				"can_act": false,
			}); err != nil {
				return nil, err
			}
		}
		src := view.MJAIStream
		if canDelta {
			src = view.MJAIStream[prevSent:]
		}
		events = make([]map[string]interface{}, len(src))
		for i, item := range src {
			cloned := make(map[string]interface{}, len(item)+1)
			for k, v := range item {
				cloned[k] = v
			}
			cloned["can_act"] = i == len(src)-1
			events[i] = cloned
		}
		nextKyokuID = view.MJAIKyokuID
		nextSentCount = len(view.MJAIStream)
	} else {
		if prevInKyoku {
			if _, err := sendAndAck(map[string]interface{}{
				"type":    "end_kyoku",
				"can_act": false,
			}); err != nil {
				return nil, err
			}
		}
		events = buildMJAIEventStream(view)
	}

	var finalRep *mjaiReply
	for i, ev := range events {
		rep, err := sendAndAck(ev)
		if err != nil {
			m.mu.Lock()
			if m.gen == gen {
				m.brokenKyoku = true
				m.lastKyokuID = 0
				m.sentEvents = 0
			}
			m.mu.Unlock()
			return nil, err
		}
		if rep != nil && rep.Error != "" {
			m.mu.Lock()
			if m.gen == gen {
				m.brokenKyoku = true
				m.lastKyokuID = 0
				m.sentEvents = 0
			}
			m.mu.Unlock()
			return nil, fmt.Errorf("mjai 引擎报错: %s", rep.Error)
		}
		if i == 0 {
			m.mu.Lock()
			if m.gen == gen {
				m.inKyoku = true
				m.brokenKyoku = false
				m.lastPlayerNum = pNum
			}
			m.mu.Unlock()
		}
		if i == len(events)-1 {
			finalRep = rep
		}
	}
	if finalRep == nil {
		return nil, fmt.Errorf("mjai 未返回有效响应")
	}
	m.mu.Lock()
	if m.gen == gen {
		m.inKyoku = true
		m.brokenKyoku = false
		m.lastPlayerNum = pNum
		m.lastKyokuID = nextKyokuID
		m.sentEvents = nextSentCount
	}
	m.mu.Unlock()
	return finalRep, nil
}

// buildMJAIEventStream 将 GameView 快照转化为一段自洽的 mjai 事件序列（结尾为 can_act=true 的自家摸牌）。
func buildMJAIEventStream(view *GameView) []map[string]interface{} {
	pNum := 4
	if view.PlayerNumber == 3 {
		pNum = 3
	}

	// 1) 选择本回合摸入牌（若缺失则取手中最后一张有效牌构造等价局态）
	drawnTile := view.DrawnTile
	if drawnTile < 0 || drawnTile >= 34 || view.Hand34[drawnTile] <= 0 {
		for t := 33; t >= 0; t-- {
			if view.Hand34[t] > 0 {
				drawnTile = t
				break
			}
		}
	}
	preCounts := make([]int, 34)
	for i := 0; i < 34 && i < len(view.Hand34); i++ {
		preCounts[i] = view.Hand34[i]
	}
	redLeft := [3]int{}
	for s := 0; s < 3 && s < len(view.HandRedFives); s++ {
		redLeft[s] = view.HandRedFives[s]
	}
	drawnRed := false
	if drawnTile >= 0 && drawnTile < 34 && preCounts[drawnTile] > 0 {
		preCounts[drawnTile]--
		if drawnTile < 27 && drawnTile%9 == 4 {
			suit := drawnTile / 9
			// 若手牌只剩赤五，则视刚摸入的那张为赤五
			if redLeft[suit] > preCounts[drawnTile] {
				drawnRed = true
				redLeft[suit]--
			}
		}
	}

	isValidTileForPlayers := func(t int) bool {
		if t < 0 || t >= 34 {
			return false
		}
		if pNum == 3 && t >= 1 && t <= 7 {
			return false
		}
		return true
	}

	usedCounts := [34]int{}
	if isValidTileForPlayers(drawnTile) {
		usedCounts[drawnTile]++
	}

	hero13 := make([]string, 0, 13)
	for t := 0; t < 34; t++ {
		if !isValidTileForPlayers(t) {
			continue
		}
		c := preCounts[t]
		for k := 0; k < c && len(hero13) < 13 && usedCounts[t] < 4; k++ {
			isRed := false
			if t < 27 && t%9 == 4 && redLeft[t/9] > 0 {
				isRed = true
				redLeft[t/9]--
			}
			usedCounts[t]++
			hero13 = append(hero13, Tile34ToMJAI(t, isRed))
		}
	}
	for _, m := range view.Melds {
		used := 0
		for _, t := range m.Tiles {
			if used >= 3 || len(hero13) >= 13 {
				break
			}
			if isValidTileForPlayers(t) && usedCounts[t] < 4 {
				usedCounts[t]++
				hero13 = append(hero13, Tile34ToMJAI(t, false))
				used++
			}
		}
	}
	for len(hero13) < 13 {
		hero13 = append(hero13, "?")
	}

	tehais := make([][]string, pNum)
	tehais[0] = hero13
	for p := 1; p < pNum; p++ {
		q := make([]string, 13)
		for i := range q {
			q[i] = "?"
		}
		tehais[p] = q
	}

	// 2) 计算真指示牌列表（若活动双刃加倍了 DoraIndicators，每两张取一张避免重复伪指示牌）
	doraStep := 1
	if view.RedDoraMultiplier > 1 {
		doraStep = 2
	}
	var markers []string
	for i := 0; i < len(view.DoraIndicators); i += doraStep {
		markers = append(markers, DoraTileToMJAIMarker(view.DoraIndicators[i], pNum))
	}
	firstMarker := "1m"
	if len(markers) > 0 {
		firstMarker = markers[0]
	}

	bakaze := "E"
	if view.RoundWind >= 27 && view.RoundWind <= 30 {
		bakaze = Tile34ToMJAI(view.RoundWind, false)
	}
	selfWindOffset := 0
	if view.SelfWind >= 27 && view.SelfWind < 27+pNum {
		selfWindOffset = view.SelfWind - 27
	}
	oya := (pNum - selfWindOffset) % pNum
	kyoku := 1

	// 三麻模式下 view.Opponents / view.Scores 按 4 槽布局，需过滤 SelfWind==30 的虚拟北家槽位
	realOpps := make([]OpponentView, 0, pNum-1)
	realOppScoreIdx := make([]int, 0, pNum-1)
	for i := 0; i < len(view.Opponents); i++ {
		if pNum == 3 && view.Opponents[i].SelfWind == 30 {
			continue
		}
		realOpps = append(realOpps, view.Opponents[i])
		realOppScoreIdx = append(realOppScoreIdx, i+1)
		if len(realOpps) >= pNum-1 {
			break
		}
	}

	scores := make([]int, pNum)
	hasScores := view.Scores != [4]int{}
	if hasScores {
		scores[0] = view.Scores[0]
		for k, sIdx := range realOppScoreIdx {
			if k+1 < pNum && sIdx < len(view.Scores) {
				scores[k+1] = view.Scores[sIdx]
			}
		}
	} else {
		for i := 0; i < pNum; i++ {
			if pNum == 3 {
				scores[i] = 35000
			} else {
				scores[i] = 25000
			}
		}
	}

	events := make([]map[string]interface{}, 0, 32)
	events = append(events, map[string]interface{}{
		"type":        "start_kyoku",
		"bakaze":      bakaze,
		"kyoku":       kyoku,
		"honba":       0,
		"kyotaku":     0,
		"oya":         oya,
		"dora_marker": firstMarker,
		"scores":      scores,
		"tehais":      tehais,
		"can_act":     false,
	})
	for i := 1; i < len(markers); i++ {
		events = append(events, map[string]interface{}{
			"type":        "dora",
			"dora_marker": markers[i],
			"can_act":     false,
		})
	}

	// 3) 用摸切重放各家公开牌河（tsumo pai + tsumogiri dahai），严格满足手牌守恒；他家摸牌用 "?"
	emitTsumogiri := func(actor int, pai string, riichi bool) {
		tsumoPai := "?"
		if actor == 0 {
			tsumoPai = pai
		}
		events = append(events, map[string]interface{}{
			"type":    "tsumo",
			"actor":   actor,
			"pai":     tsumoPai,
			"can_act": false,
		})
		if riichi {
			events = append(events, map[string]interface{}{
				"type":    "reach",
				"actor":   actor,
				"can_act": false,
			})
		}
		events = append(events, map[string]interface{}{
			"type":      "dahai",
			"actor":     actor,
			"pai":       pai,
			"tsumogiri": true,
			"can_act":   false,
		})
		if riichi {
			events = append(events, map[string]interface{}{
				"type":    "reach_accepted",
				"actor":   actor,
				"can_act": false,
			})
		}
	}

	maxRiver := len(view.SelfRiver)
	for oppIdx := 0; oppIdx < len(realOpps); oppIdx++ {
		if n := len(realOpps[oppIdx].River); n > maxRiver {
			maxRiver = n
		}
	}
	maxLiveDraws := 70
	if pNum == 3 {
		maxLiveDraws = 55
	}
	emittedDraws := 1 // 保留结尾自家摸牌的 1 巡配额
	canEmitRiverTile := func(t int) bool {
		if emittedDraws >= maxLiveDraws || !isValidTileForPlayers(t) || usedCounts[t] >= 4 {
			return false
		}
		usedCounts[t]++
		emittedDraws++
		return true
	}
	for turn := 0; turn < maxRiver && emittedDraws < maxLiveDraws; turn++ {
		if turn < len(view.SelfRiver) {
			t := view.SelfRiver[turn]
			if canEmitRiverTile(t) {
				emitTsumogiri(0, Tile34ToMJAI(t, false), false)
			}
		}
		for oppIdx := 0; oppIdx < len(realOpps); oppIdx++ {
			opp := realOpps[oppIdx]
			if turn < len(opp.River) {
				t := opp.River[turn]
				if canEmitRiverTile(t) {
					isReachTurn := opp.IsRiichi && turn == len(opp.River)-1
					emitTsumogiri(oppIdx+1, Tile34ToMJAI(t, false), isReachTurn)
				}
			}
		}
	}

	// 4) 终态自家摸牌（can_act=true 触发 AI 给出动作与 Q-values / eval）
	events = append(events, map[string]interface{}{
		"type":    "tsumo",
		"actor":   0,
		"pai":     Tile34ToMJAI(drawnTile, drawnRed),
		"can_act": true,
	})
	return events
}

func parseMJAIReply(view *GameView, rep *mjaiReply) (Decision, []Candidate, error) {
	if rep == nil {
		return Decision{}, nil, fmt.Errorf("mjai 返回空响应")
	}

	byTile := make(map[int]float64)
	if rep.Meta != nil && len(rep.Meta.QValues) > 0 && rep.Meta.MaskBits != 0 {
		// Mortal / libriichi 46 维动作空间：0..33 标准牌，34/35/36 赤五（5mr/5pr/5sr）
		// 支持紧凑 q_values（仅含置位动作）与完整 46 维 q_values 两种格式
		rawQ := make(map[int]float64)
		maxQ := math.Inf(-1)
		compactQ := len(rep.Meta.QValues) == bits.OnesCount64(rep.Meta.MaskBits) && len(rep.Meta.QValues) < 46
		compactIdx := 0
		for bit := 0; bit < 46; bit++ {
			if (rep.Meta.MaskBits & (uint64(1) << bit)) == 0 {
				continue
			}
			var qIdx int
			if compactQ {
				qIdx = compactIdx
				compactIdx++
			} else {
				qIdx = bit
			}
			if bit >= 37 || qIdx >= len(rep.Meta.QValues) {
				continue
			}
			t34 := bit
			switch bit {
			case 34:
				t34 = 4
			case 35:
				t34 = 13
			case 36:
				t34 = 22
			}
			if t34 < 0 || t34 >= 34 || view.Hand34[t34] <= 0 {
				continue
			}
			q := rep.Meta.QValues[qIdx]
			if math.IsNaN(q) || math.IsInf(q, 0) {
				continue
			}
			if prev, exists := rawQ[t34]; !exists || q > prev {
				rawQ[t34] = q
			}
			if q > maxQ {
				maxQ = q
			}
		}
		if len(rawQ) > 0 {
			sumExp := 0.0
			exps := make(map[int]float64, len(rawQ))
			for t34, q := range rawQ {
				e := math.Exp(q - maxQ)
				exps[t34] = e
				sumExp += e
			}
			if sumExp > 0 {
				for t34, e := range exps {
					byTile[t34] = e / sumExp
				}
			}
		}
	} else if rep.Meta != nil && len(rep.Meta.Eval) > 0 {
		rawE := make(map[int]float64)
		minE := math.Inf(1)
		maxE := math.Inf(-1)
		for _, pair := range rep.Meta.Eval {
			if len(pair) < 2 {
				continue
			}
			paiStr, okS := pair[0].(string)
			valF, okF := pair[1].(float64)
			if !okS || !okF || math.IsNaN(valF) || math.IsInf(valF, 0) {
				continue
			}
			t34, _, okT := MJAIToTile34(paiStr)
			if !okT || t34 < 0 || t34 >= 34 || view.Hand34[t34] <= 0 {
				continue
			}
			if prev, exists := rawE[t34]; !exists || valF > prev {
				rawE[t34] = valF
			}
			if valF < minE {
				minE = valF
			}
			if valF > maxE {
				maxE = valF
			}
		}
		if len(rawE) > 0 {
			if minE < 0 {
				sumExp := 0.0
				exps := make(map[int]float64, len(rawE))
				for t34, v := range rawE {
					e := math.Exp(v - maxE)
					exps[t34] = e
					sumExp += e
				}
				if sumExp > 0 {
					for t34, e := range exps {
						byTile[t34] = e / sumExp
					}
				}
			} else {
				sumV := 0.0
				for _, v := range rawE {
					sumV += v
				}
				if sumV > 0 {
					for t34, v := range rawE {
						byTile[t34] = v / sumV
					}
				} else {
					uniform := 1.0 / float64(len(rawE))
					for t34 := range rawE {
						byTile[t34] = uniform
					}
				}
			}
		}
	}

	if rep.Type == "dahai" || (rep.Type == "reach" && rep.Pai != "") {
		if t34, _, ok := MJAIToTile34(rep.Pai); ok && t34 >= 0 && t34 < 34 && view.Hand34[t34] > 0 {
			if rep.Type == "reach" {
				maxS := 0.0
				for _, sc := range byTile {
					if sc > maxS {
						maxS = sc
					}
				}
				if cur, exists := byTile[t34]; !exists || cur < maxS {
					if maxS <= 0 {
						maxS = 1.0
					}
					byTile[t34] = maxS * 1.15
				}
			} else if _, exists := byTile[t34]; !exists {
				byTile[t34] = 1.0
			}
		}
	}

	if len(byTile) == 0 {
		return Decision{}, nil, fmt.Errorf("mjai 未返回有效切牌候选 (type=%q pai=%q)", rep.Type, rep.Pai)
	}

	cands := make([]Candidate, 0, len(byTile))
	for t34, sc := range byTile {
		cands = append(cands, Candidate{
			OpType:  1,
			Tile:    t34,
			OpIndex: greedyOpIndex(view, t34),
			Score:   sc,
		})
	}
	sort.SliceStable(cands, func(i, j int) bool {
		if cands[i].Score != cands[j].Score {
			return cands[i].Score > cands[j].Score
		}
		return cands[i].Tile < cands[j].Tile
	})
	if len(cands) > 5 {
		cands = cands[:5]
	}
	dec := Decision{
		OpType:  1,
		Tile:    cands[0].Tile,
		OpIndex: cands[0].OpIndex,
		Score:   cands[0].Score,
	}
	return dec, cands, nil
}
