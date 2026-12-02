package main

// decision_epoch_test.go —— 决策代际守卫回归测试（v3.20 H1）
// 背景：对局结束/新局/CDP 重挂期间在途或排队决策照发，inputChiPengGang 的
// index 撞上新邀请窗口的 op_index 时会错误碰吃（实测 26 次 code:6 拒绝）。

import (
	"sync/atomic"
	"testing"
)

// TestPickCurrentActionKeepsLatest 排空通道只保留最新一条非 none 决策
func TestPickCurrentActionKeepsLatest(t *testing.T) {
	decisionEpoch.Store(5)
	defer decisionEpoch.Store(0)
	ch := make(chan *AutoAction, 16)
	// 通道里排了 discard、pass 两条同代际决策，first 为 none
	ch <- &AutoAction{ActionType: "discard", Tile: "1m", epoch: 5}
	ch <- &AutoAction{ActionType: "pass", epoch: 5}
	got := pickCurrentAction(&AutoAction{ActionType: "none"}, ch)
	if got == nil || got.ActionType != "pass" {
		t.Fatalf("应只保留最新一条决策（pass），实际: %+v", got)
	}
	// 通道应已被排空
	if len(ch) != 0 {
		t.Fatalf("通道应排空，剩余 %d 条", len(ch))
	}
}

// TestPickCurrentActionDropsStaleEpoch 代际不符的决策必须丢弃
func TestPickCurrentActionDropsStaleEpoch(t *testing.T) {
	decisionEpoch.Store(6) // 新对局代际
	defer decisionEpoch.Store(0)
	ch := make(chan *AutoAction, 16)
	// 旧代际（5）的在途/排队决策
	if got := pickCurrentAction(&AutoAction{ActionType: "chi", Tile: "2p", epoch: 5}, ch); got != nil {
		t.Fatalf("过期决策应被丢弃，实际: %+v", got)
	}
	// 通道内排队的过期决策同样丢弃
	ch <- &AutoAction{ActionType: "discard", Tile: "1m", epoch: 5}
	if got := pickCurrentAction(&AutoAction{ActionType: "none"}, ch); got != nil {
		t.Fatalf("通道内过期决策应被丢弃，实际: %+v", got)
	}
	if n := atomic.LoadInt64(&staleDroppedDecisions); n < 2 {
		t.Fatalf("丢弃计数应至少为 2，实际 %d", n)
	}
}

// TestPickCurrentActionDrainPicksCurrentEpoch 排空时保留最新代际的决策
// （通道内混有旧代际与新代际时，最新一条若为当前代际则放行）
func TestPickCurrentActionDrainPicksCurrentEpoch(t *testing.T) {
	decisionEpoch.Store(7)
	defer decisionEpoch.Store(0)
	ch := make(chan *AutoAction, 16)
	ch <- &AutoAction{ActionType: "discard", Tile: "3s", epoch: 6} // 旧
	ch <- &AutoAction{ActionType: "pon", Tile: "5z", epoch: 7}     // 新（最新）
	got := pickCurrentAction(&AutoAction{ActionType: "none"}, ch)
	if got == nil || got.ActionType != "pon" || got.epoch != 7 {
		t.Fatalf("应保留最新的当前代际决策（pon），实际: %+v", got)
	}
}

// TestPickCurrentActionAllNone 全 none 时无有效决策
func TestPickCurrentActionAllNone(t *testing.T) {
	decisionEpoch.Store(3)
	defer decisionEpoch.Store(0)
	ch := make(chan *AutoAction, 16)
	ch <- noAction
	if got := pickCurrentAction(noAction, ch); got != nil {
		t.Fatalf("全 none 应无有效决策，实际: %+v", got)
	}
}

// TestCalcAutoActionStampsEpoch calcAutoAction 给非 none 决策盖章当前代际
func TestCalcAutoActionStampsEpoch(t *testing.T) {
	decisionEpoch.Store(7)
	defer decisionEpoch.Store(0)
	d := newDealerNewRoundData()
	action := calcAutoAction(d)
	if action.ActionType != "discard" {
		t.Fatalf("亲家开局应产生切牌决策: %+v", action)
	}
	if action.epoch != 7 {
		t.Fatalf("决策应盖章当前代际 7，实际 %d", action.epoch)
	}
	// none 决策不盖章（noAction 单例不写，避免共享对象数据竞争）
	if a := calcAutoAction(newTestMajsoulData()); a.ActionType != "none" {
		t.Fatalf("空状态应为 none: %+v", a)
	}
}
