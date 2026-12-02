package main

// handsync.go
// 手牌张数不变量防护与漂移自愈。
//
// 背景（实测事故）：向听计算 CalculateShanten 遇 >14 张手牌直接 panic，被逐帧
// recover 吞掉后当回合零决策产出——15 张手牌喂进决策 → panic → 该局我方回合
// 全靠服务器托管（观感即"运行中突然卡住"）。根因：断线重连 rebuild（快照已含
// 当前手牌）之后回灌重放的自家摸牌帧被二次加牌（快照 14 + 重放 1 = 15），或
// 某帧自家舍牌丢失造成本局 +1 偏移。
//
// 三层防护（100% 纯被动只读指导模式）：
//  1. 应用层不变量（core.go）：自家摸牌只允许在 %3==1 且 ≤13 时应用，自家舍牌
//     只允许在 %3==2 且 ≤14 且牌在手时应用；不符判定为重放/漂移帧，整帧跳过
//     （牌山/赤5/新宝牌一并不动）。
//  2. 决策入口兜底（auto_action.go）：calcAutoActionInner 张数非法（%3==0、
//     >14，或与分支期望不符）直接返回 noAction，绝不进 CalculateShanten。
//  3. 漂移告警与被动恢复（本文件）：30s 内 ≥3 次漂移 → 触发 hand_drift 告警
//     （60s 限频），等待客户端自身重连（syncGame/enterGame 被动解析）或下一局自动复位。

import (
	"fmt"
	"sync"
	"time"

	"github.com/fatih/color"
)

var (
	handDriftMu       sync.Mutex
	handDriftEvents   []time.Time // 近期漂移事件（30s 滑窗）
	handDriftResyncAt time.Time   // 上次自愈请求时刻（60s 限频）
	handDriftResyncN  int         // 自愈请求累计（测试观测用）
)

// noteHandDrift 记录一次手牌张数漂移；30s 内累计 ≥3 次则触发盘面重建自愈。
// handsCount < 0 表示张数未知（如消费者 panic 看门狗），仅计数不展示张数。
func noteHandDrift(kind string, handsCount int, counts []int) {
	if handsCount >= 0 {
		color.HiYellow("[手牌防护] %s：当前 %d 张（不变量要求 %%3∈{1,2}），判定为重放/漂移帧，跳过应用", kind, handsCount)
		if debugMode.Load() {
			color.HiYellow("[手牌防护] counts=%v", counts)
		}
	} else {
		color.HiYellow("[手牌防护] %s", kind)
	}

	now := time.Now()
	needResync := false
	handDriftMu.Lock()
	handDriftEvents = append(handDriftEvents, now)
	cut := len(handDriftEvents)
	for i, t := range handDriftEvents {
		if now.Sub(t) <= 30*time.Second {
			cut = i
			break
		}
	}
	handDriftEvents = handDriftEvents[cut:]
	if len(handDriftEvents) >= 3 && now.Sub(handDriftResyncAt) > 60*time.Second {
		handDriftResyncAt = now
		handDriftResyncN++
		needResync = true
	}
	n := len(handDriftEvents)
	handDriftMu.Unlock()

	if needResync {
		raiseAlert("hand_drift", fmt.Sprintf("手牌张数 30s 内漂移 %d 次，等待客户端重连或下一局自动复位", n))
	}
}

// resetHandDrift 盘面被权威重置（NewRound/rebuild）时清空漂移记录
func resetHandDrift() {
	handDriftMu.Lock()
	handDriftEvents = nil
	handDriftMu.Unlock()
}

// noteConsumerPanic 消费者帧处理 panic 看门狗：连续 panic 与手牌漂移共用同一
// 告警通道（多数 panic 即张数/状态异常的表现形态）
func noteConsumerPanic(err interface{}) {
	noteHandDrift(fmt.Sprintf("帧处理 panic：%v（已 recover，本帧丢弃）", err), -1, nil)
}
