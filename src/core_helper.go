package main

import "sync/atomic"

// debugMode 全局调试开关：管理页「调试日志」（debug_log）热切换 + 测试临时开启。
// 控制：控制台详细诊断输出（绝不禁用 panic recovery 或引发刻意崩溃）。
// 注意：不落盘，重启后复位 false（调试开关不宜常开）。
var debugMode atomic.Bool

// strictPanicMode 仅供底层不变量调试时显式开启（默认 false，不受 Web 管理页 debug_log 影响）。
var strictPanicMode atomic.Bool

// setDebugMode 同步管理页 debug_log 旋钮到全局调试开关（v3.33 起该旋钮真实生效）
func setDebugMode(v bool) { debugMode.Store(v) }

type gameMode int

const (
	// TODO: 感觉有点杂乱需要重构
	gameModeMatch       gameMode = iota // 对战 - IsInit
	gameModeRecord                      // 解析牌谱
	gameModeRecordCache                 // 解析牌谱 - runMajsoulRecordAnalysisTask
	gameModeLive                        // 解析观战
)

const (
	dataSourceTypeTenhou = iota
	dataSourceTypeMajsoul
)

const (
	meldTypeChi    = iota // 吃
	meldTypePon           // 碰
	meldTypeAnkan         // 暗杠
	meldTypeMinkan        // 大明杠
	meldTypeKakan         // 加杠
)

// 负数变正数
func normalDiscardTiles(discardTiles []int) []int {
	newD := make([]int, len(discardTiles))
	copy(newD, discardTiles)
	for i, discardTile := range newD {
		if discardTile < 0 {
			newD[i] = ^discardTile
		}
	}
	return newD
}
