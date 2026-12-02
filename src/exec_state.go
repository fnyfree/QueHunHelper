package main

import (
	"fmt"
	"sync/atomic"
	"time"
)

// exec_state.go —— 纯指导建议状态追踪（只读模式，不发送任何游戏操作帧）

var (
	decisionsComputedTotal  atomic.Int64
	decisionsHintOnlyTotal  atomic.Int64
	decisionsCancelledTotal atomic.Int64

	lastDeliveryStatusV atomic.Value
	lastDeliveryDetailV atomic.Value
	lastDecisionReasonV atomic.Value

	lastDecisionAt     int64
	lastDecisionAtomic atomic.Value
)

func storeLastDecision(action *AutoAction, source string) {
	atomic.StoreInt64(&lastDecisionAt, time.Now().Unix())
	s := fmt.Sprintf("%s %s", action.ActionType, action.Tile)
	if action.ActionType == "pass" {
		s = "pass"
	}
	lastDecisionAtomic.Store(s + " [" + source + "]")
}

// loadLastDecision 原子读取最近指导建议描述（从未写入时返回空串）
func loadLastDecision() string {
	if v, ok := lastDecisionAtomic.Load().(string); ok {
		return v
	}
	return ""
}

func setLastDeliveryMeta(status, detail, reason string) {
	if status != "" {
		lastDeliveryStatusV.Store(status)
	}
	if detail != "" {
		lastDeliveryDetailV.Store(detail)
	}
	if reason != "" {
		lastDecisionReasonV.Store(reason)
	}
}

func getLastDeliveryMeta() (status, detail, reason string) {
	if v, ok := lastDeliveryStatusV.Load().(string); ok {
		status = v
	}
	if v, ok := lastDeliveryDetailV.Load().(string); ok {
		detail = v
	}
	if v, ok := lastDecisionReasonV.Load().(string); ok {
		reason = v
	}
	return
}

// recordDecisionComputed 在服务端计算出推荐建议时建档，生成唯一的内存 DecisionEntry 并返回其 ID。
func recordDecisionComputed(action *AutoAction, round, ben int) int64 {
	if action == nil || action.ActionType == "none" {
		return 0
	}
	decisionsComputedTotal.Add(1)
	decisionsHintOnlyTotal.Add(1)
	nowStr := time.Now().Format("15:04:05")
	const status = "hint_only"
	const detail = "实时分析建议"

	decisionMu.Lock()
	nextDecisionID++
	id := nextDecisionID
	action.decisionID = id
	actCopy := *action
	entry := DecisionEntry{
		ID:             id,
		Time:           nowStr,
		Action:         &actCopy,
		Round:          round,
		Ben:            ben,
		Source:         "server",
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

	setLastDeliveryMeta(status, detail, actCopy.Reason)
	appendDecisionDisk(entry, &actCopy)
	return id
}

func updateDecisionByIDLocked(id int64, fn func(e *DecisionEntry)) bool {
	if id <= 0 {
		return false
	}
	for i := len(decisions) - 1; i >= 0; i-- {
		if decisions[i].ID == id {
			fn(&decisions[i])
			return true
		}
	}
	return false
}

func markDecisionCancelled(id int64, reason string) {
	if id <= 0 {
		return
	}
	changed := false
	decisionMu.Lock()
	updateDecisionByIDLocked(id, func(e *DecisionEntry) {
		if e.DeliveryStatus != "cancelled" {
			changed = true
			e.DeliveryStatus = "cancelled"
			e.DeliveryDetail = reason
		}
	})
	decisionMu.Unlock()

	if changed {
		decisionsCancelledTotal.Add(1)
		setLastDeliveryMeta("cancelled", reason, "")
	}
}

// getDecisionDeliverySummary 返回当前会话与历史落盘的指导建议摘要。
func getDecisionDeliverySummary() DecisionDeliverySummary {
	st, det, rsn := getLastDeliveryMeta()
	totalRows, srvCnt, protoCnt, matched, unmatched := auditDecisionsDisk()
	return DecisionDeliverySummary{
		SessionComputed:   decisionsComputedTotal.Load(),
		SessionHintOnly:   decisionsHintOnlyTotal.Load(),
		SessionCancelled:  decisionsCancelledTotal.Load(),
		LastStatus:        st,
		LastDetail:        det,
		LastActionLabel:   loadLastDecision(),
		LastReason:        rsn,
		DiskTotalRows:     totalRows,
		DiskServerCount:   srvCnt,
		DiskProtocolCount: protoCnt,
		DiskMatchedSent:   matched,
		DiskUnmatchedHint: unmatched,
	}
}

// clearDecisionsHistory 清空内存建议记录、会话计数器与磁盘 decisions.jsonl(.1)
func clearDecisionsHistory() {
	decisionMu.Lock()
	decisions = nil
	nextDecisionID = 0
	decisionMu.Unlock()

	decisionsComputedTotal.Store(0)
	decisionsHintOnlyTotal.Store(0)
	decisionsCancelledTotal.Store(0)
	lastDecisionAtomic.Store("")
	lastDeliveryStatusV.Store("")
	lastDeliveryDetailV.Store("")
	lastDecisionReasonV.Store("")

	clearDecisionsDisk()
}
