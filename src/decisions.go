package main

// decisions.go
// 指导建议日志追踪（只读指导模式）：
//   - 内存环形表记录最近计算的牌效/鸣牌建议
//   - 磁盘 decisions.jsonl 保留建议历史（兼容 meldstats.go）

import (
	"bufio"
	"encoding/json"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

// DecisionEntry 单条决策记录（供管理页「决策日志」展示与发送核验）
type DecisionEntry struct {
	ID             int64       `json:"id"`
	Time           string      `json:"time"`            // 决策计算时间
	Action         *AutoAction `json:"action"`          // 决策内容
	Round          int         `json:"round"`           // 第几局（1-based，0=未知）
	Ben            int         `json:"ben"`             // 本场数
	Source         string      `json:"source"`          // 来源：server
	Reason         string      `json:"reason,omitempty"`
	DeliveryStatus string      `json:"delivery_status,omitempty"` // hint_only / cancelled
	DeliveryDetail string      `json:"delivery_detail,omitempty"`
	WireIdx        int         `json:"wire_idx,omitempty"`
	PrevWireIdx    int         `json:"-"`
	SentAt         string      `json:"sent_at,omitempty"`
	AckAt          string      `json:"ack_at,omitempty"`
	RetryCount     int         `json:"retry_count,omitempty"`

	// 委员会融合信息（可选：仅决策来自多引擎委员会时非空，旧结构向后兼容）
	CommitteeEngines []string `json:"committee_engines,omitempty"` // 本次胜出的融合贡献引擎名
	CommitteeScore   float64  `json:"committee_score,omitempty"`   // 本次选择的融合分
}

const maxDecisions = 100

var decisionMu sync.Mutex
var decisions []DecisionEntry
var nextDecisionID int64

// recordDecision 追加一条决策记录（兼容旧直接调用路径）
func recordDecision(action *AutoAction, round, ben int, source string) {
	if action == nil || action.ActionType == "none" {
		return
	}
	decisionMu.Lock()
	nextDecisionID++
	id := nextDecisionID
	if action.decisionID == 0 {
		action.decisionID = id
	}
	nowStr := time.Now().Format("15:04:05")
	status := "hint_only"
	detail := "实时分析建议"
	actCopy := *action
	entry := DecisionEntry{
		ID:             id,
		Time:           nowStr,
		Action:         &actCopy,
		Round:          round,
		Ben:            ben,
		Source:         source,
		Reason:         actCopy.Reason,
		DeliveryStatus: status,
		DeliveryDetail: detail,
	}
	if actCopy.committeeUsed {
		entry.CommitteeEngines = actCopy.committeeEngines
		entry.CommitteeScore = actCopy.committeeScore
	}
	decisions = append(decisions, entry)
	if len(decisions) > maxDecisions {
		decisions = decisions[len(decisions)-maxDecisions:]
	}
	decisionMu.Unlock()
	appendDecisionDisk(entry, &actCopy)
}

// getDecisions 返回决策记录副本（最新在前，并深拷贝 Action 与 CommitteeEngines）
func getDecisions() []DecisionEntry {
	decisionMu.Lock()
	defer decisionMu.Unlock()
	out := make([]DecisionEntry, len(decisions))
	copy(out, decisions)
	for i := range out {
		if out[i].Action != nil {
			ac := *out[i].Action
			out[i].Action = &ac
		}
		if len(out[i].CommitteeEngines) > 0 {
			ce := make([]string, len(out[i].CommitteeEngines))
			copy(ce, out[i].CommitteeEngines)
			out[i].CommitteeEngines = ce
		}
	}
	// 反转：最新在前
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

// DecisionDeliverySummary 发送闭环核验摘要（当前会话实时计数器 + 历史 decisions.jsonl 聚合）
type DecisionDeliverySummary struct {
	SessionComputed  int64  `json:"session_computed"`
	SessionHintOnly  int64  `json:"session_hint_only"`
	SessionJsSent    int64  `json:"session_js_sent"`
	SessionWireOut   int64  `json:"session_wire_out"`
	SessionAcked     int64  `json:"session_acked"`
	SessionRetried   int64  `json:"session_retried"`
	SessionCancelled int64  `json:"session_cancelled"`
	SessionFailed    int64  `json:"session_failed"`
	LastStatus       string `json:"last_status"`
	LastDetail       string `json:"last_detail"`
	LastActionLabel  string `json:"last_action_label"`
	LastReason       string `json:"last_reason"`

	DiskTotalRows     int `json:"disk_total_rows"`
	DiskServerCount   int `json:"disk_server_count"`
	DiskProtocolCount int `json:"disk_protocol_count"`
	DiskMatchedSent   int `json:"disk_matched_sent"`
	DiskUnmatchedHint int `json:"disk_unmatched_hint"`
}

type diskAuditCacheEntry struct {
	valid   bool
	path    string
	size    int64
	modNano int64
	total   int
	server  int
	proto   int
	matched int
	unmatch int
}

var (
	diskAuditMu    sync.Mutex
	diskAuditCache diskAuditCacheEntry
)

func auditDecisionsDisk() (totalRows, serverCnt, protocolCnt, matchedSent, unmatched int) {
	flushDecisionsDisk()
	path := decisionsFile
	fi, err := os.Stat(path)
	if err != nil {
		diskAuditMu.Lock()
		diskAuditCache = diskAuditCacheEntry{}
		diskAuditMu.Unlock()
		return 0, 0, 0, 0, 0
	}
	size := fi.Size()
	modNano := fi.ModTime().UnixNano()

	diskAuditMu.Lock()
	if diskAuditCache.valid &&
		diskAuditCache.path == path &&
		diskAuditCache.size == size &&
		diskAuditCache.modNano == modNano {
		c := diskAuditCache
		diskAuditMu.Unlock()
		return c.total, c.server, c.proto, c.matched, c.unmatch
	}
	diskAuditMu.Unlock()

	f, err := os.Open(path)
	if err != nil {
		return 0, 0, 0, 0, 0
	}
	defer f.Close()

	const timeLayout = "2006-01-02T15:04:05.000"
	type lightRow struct {
		t          time.Time
		decisionID int64
		hintOnly   bool
		source     string
		typ        string
		tile       string
	}
	var rows []lightRow
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64<<10), 1<<20)
	for scanner.Scan() {
		var ln struct {
			Time       string `json:"time"`
			DecisionID int64  `json:"decision_id"`
			HintOnly   bool   `json:"hint_only"`
			Source     string `json:"source"`
			Action     struct {
				ActionType string `json:"action_type"`
				Tile       string `json:"tile"`
			} `json:"action"`
		}
		if json.Unmarshal(scanner.Bytes(), &ln) != nil || ln.Action.ActionType == "" {
			continue
		}
		ts, err := time.Parse(timeLayout, ln.Time)
		if err != nil {
			continue
		}
		totalRows++
		switch ln.Source {
		case "server":
			serverCnt++
		case "protocol", "protocol-native", "auto-resume", "play-once", "loop-start", "admin-resume", "http":
			protocolCnt++
		}
		rows = append(rows, lightRow{
			t:          ts,
			decisionID: ln.DecisionID,
			hintOnly:   ln.HintOnly,
			source:     ln.Source,
			typ:        ln.Action.ActionType,
			tile:       ln.Action.Tile,
		})
	}
	for i := 0; i < len(rows); i++ {
		if rows[i].source != "server" {
			continue
		}
		found := false
		if rows[i].decisionID > 0 {
			for j := i + 1; j < len(rows) && j < i+12; j++ {
				if rows[j].source != "server" && rows[j].decisionID == rows[i].decisionID {
					found = true
					break
				}
			}
		}
		if !found {
			for j := i + 1; j < len(rows) && j < i+6; j++ {
				if rows[j].source == "server" {
					continue
				}
				dt := rows[j].t.Sub(rows[i].t)
				if dt >= 0 && dt <= 12*time.Second &&
					rows[j].typ == rows[i].typ &&
					rows[j].tile == rows[i].tile {
					found = true
					break
				}
			}
		}
		if found {
			matchedSent++
		} else {
			unmatched++
		}
	}
	diskAuditMu.Lock()
	diskAuditCache = diskAuditCacheEntry{
		valid:   true,
		path:    path,
		size:    size,
		modNano: modNano,
		total:   totalRows,
		server:  serverCnt,
		proto:   protocolCnt,
		matched: matchedSent,
		unmatch: unmatched,
	}
	diskAuditMu.Unlock()
	return totalRows, serverCnt, protocolCnt, matchedSent, unmatched
}

// ─── 决策落盘（v3.34 证据链）────────────────────────────────────────────────

// decisionsFile 落盘路径（var 供单测重定向到临时目录，同 statsFile 模式）
var decisionsFile = "decisions.jsonl"

const decisionsFileMaxBytes = 5 << 20

// decisionDiskEntry 落盘结构（比管理页环形多带完整时间戳/座位/来源/代际）
type decisionDiskEntry struct {
	Time       string      `json:"time"` // 完整时间戳（含日期，跨重启可分辨）
	DecisionID int64       `json:"decision_id,omitempty"`
	HintOnly   bool        `json:"hint_only,omitempty"`
	Seat       int         `json:"seat"`
	Round      int         `json:"round"`
	Ben        int         `json:"ben"`
	Source     string      `json:"source"`
	Action     *AutoAction `json:"action"`
	Reason     string      `json:"reason,omitempty"`
	WireIdx    int         `json:"wire_idx,omitempty"`
	Committee  []string    `json:"committee,omitempty"`
	Score      float64     `json:"committee_score,omitempty"`
}

type decisionDiskReq struct {
	entry      DecisionEntry
	action     AutoAction
	epoch      uint64
	targetPath string
	flushCh    chan struct{}
}

// decisionDiskMu 串行化落盘写与清空（单 worker FIFO 保序 + epoch 防止清空前滞留任务复活）。
var (
	decisionDiskMu     sync.Mutex
	decisionDiskChOnce sync.Once
	decisionDiskCh     chan decisionDiskReq
	decisionClearEpoch atomic.Uint64
)

func ensureDecisionDiskWorker() chan decisionDiskReq {
	decisionDiskChOnce.Do(func() {
		ch := make(chan decisionDiskReq, 512)
		decisionDiskCh = ch
		go func() {
			for req := range ch {
				if req.flushCh != nil {
					close(req.flushCh)
					continue
				}
				if req.epoch != decisionClearEpoch.Load() {
					continue
				}
				act := req.action
				writeDecisionDiskSync(req.entry, &act, req.epoch, req.targetPath)
			}
		}()
	})
	return decisionDiskCh
}

func flushDecisionsDisk() {
	ch := ensureDecisionDiskWorker()
	done := make(chan struct{})
	ch <- decisionDiskReq{flushCh: done}
	<-done
}

// appendDecisionDisk 入队有序后台落盘（失败静默——证据链不得影响决策主链路；
// 写失败经 noteWriteErr 进 disk_write 告警链）
func appendDecisionDisk(entry DecisionEntry, action *AutoAction) {
	if action == nil {
		return
	}
	ch := ensureDecisionDiskWorker()
	req := decisionDiskReq{
		entry:      entry,
		action:     *action,
		epoch:      decisionClearEpoch.Load(),
		targetPath: decisionsFile,
	}
	select {
	case ch <- req:
	default:
		// 队列极少情况打满时降级直接持锁写，保证证据不丢且保互斥
		act := req.action
		writeDecisionDiskSync(req.entry, &act, req.epoch, req.targetPath)
	}
}

func writeDecisionDiskSync(entry DecisionEntry, action *AutoAction, epoch uint64, targetPath string) {
	if targetPath == "" {
		targetPath = decisionsFile
	}
	decisionDiskMu.Lock()
	defer decisionDiskMu.Unlock()
	if epoch != decisionClearEpoch.Load() {
		return
	}
	f, err := os.OpenFile(targetPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		noteWriteErr("decisions.jsonl", err)
		return
	}
	d := decisionDiskEntry{
		Time:       time.Now().Format("2006-01-02T15:04:05.000"),
		DecisionID: entry.ID,
		HintOnly:   entry.DeliveryStatus == "hint_only",
		Seat:       currentAnalysisSeat(),
		Round:      entry.Round,
		Ben:        entry.Ben,
		Source:     entry.Source,
		Action:     action,
		Reason:     entry.Reason,
		WireIdx:    entry.WireIdx,
		Committee:  entry.CommitteeEngines,
		Score:      entry.CommitteeScore,
	}
	line, err := json.Marshal(d)
	if err != nil {
		f.Close()
		return
	}
	if _, err := f.Write(append(line, '\n')); err != nil {
		noteWriteErr("decisions.jsonl", err)
	}
	f.Close()
	// 超限滚动：保留一代（decisions.jsonl.1），总量上限 ~10MB
	if fi, err := os.Stat(targetPath); err == nil && fi.Size() > decisionsFileMaxBytes {
		_ = os.Remove(targetPath + ".1") // Windows rename 不覆盖已存在目标，先删旧代
		_ = os.Rename(targetPath, targetPath+".1")
	}
}

func clearDecisionsDisk() {
	decisionClearEpoch.Add(1)
	flushDecisionsDisk()
	decisionDiskMu.Lock()
	_ = os.Remove(decisionsFile + ".1")
	if err := os.Remove(decisionsFile); err != nil && !os.IsNotExist(err) {
		_ = os.WriteFile(decisionsFile, nil, 0644)
	}
	decisionDiskMu.Unlock()

	diskAuditMu.Lock()
	diskAuditCache = diskAuditCacheEntry{}
	diskAuditMu.Unlock()
}

func parseWireIdxFromJSRes(res string) int {
	const needle = "idx="
	pos := -1
	for k := 0; k+len(needle) <= len(res); k++ {
		if res[k:k+len(needle)] == needle {
			pos = k + len(needle)
		}
	}
	if pos < 0 {
		return 0
	}
	end := pos
	for end < len(res) && res[end] >= '0' && res[end] <= '9' {
		end++
	}
	if end == pos {
		return 0
	}
	v, err := strconv.Atoi(res[pos:end])
	if err != nil {
		return 0
	}
	return v
}
