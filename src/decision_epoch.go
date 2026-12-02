package main

// decision_epoch.go —— 指导建议代际守卫
//
// 包级 decisionEpoch 原子计数器作为"对局代际"：
//   - server.go 在新一局（NewRound）与对局结束（IsGameEnd）处 +1；
//   - calcAutoAction 返回前把当前代际盖进 action.epoch；
//   - actionPusher 消费时排空通道只保留最新一条非 none 建议，并校验其代际，
//     不等则丢弃。

import (
	"sync/atomic"

	"github.com/fatih/color"
)

// decisionEpoch 当前对局代际（单调递增）。0 为初始值，同样有效。
var decisionEpoch atomic.Int64

// staleDroppedDecisions 因代际不符被丢弃的决策累计数（日志/观察用）
var staleDroppedDecisions int64

// pickCurrentAction 决策桥消费守卫（可单测的纯消费逻辑）：
//  1. 排空通道（for-select-default），只保留最新一条非 none 决策 —— 拟人延时
//     期间排队的陈旧决策不再逐条补发（旧实现第 3 个排队决策约 7s 后才发出，
//     对局早已进入新窗口）；
//  2. 校验保留决策的代际：与当前 decisionEpoch 不符（对局已结束/新局/重挂）
//     则丢弃并计数。
//
// 返回 nil 表示本轮无有效决策。first 为本次从通道取到的首条决策。
func pickCurrentAction(first *AutoAction, ch <-chan *AutoAction) *AutoAction {
	latest := first
	if latest == nil || latest.ActionType == "none" {
		latest = nil
	}
	for {
		select {
		case a := <-ch:
			if a != nil && a.ActionType != "none" {
				if latest != nil && latest.decisionID > 0 && latest.decisionID != a.decisionID {
					markDecisionCancelled(latest.decisionID, "被新决策覆盖")
				}
				latest = a
			}
		default:
			// 通道已排空
			if latest == nil {
				return nil
			}
			if latest.epoch != decisionEpoch.Load() {
				markDecisionCancelled(latest.decisionID, "对局代际已变更")
				dropped := atomic.AddInt64(&staleDroppedDecisions, 1)
				color.HiYellow("[决策桥] 丢弃过期决策: %s %s（对局代际已变更，累计丢弃 %d 次）",
					latest.ActionType, latest.Tile, dropped)
				return nil
			}
			return latest
		}
	}
}

// TODO(L4/L6/L7 见审计报告): 低危项未在本批修复范围
