package main

// river_state.go
// 轻量牌河/立直状态跟踪：直接由解密后的 ActionDiscardTile 喂入，
// 不依赖完整 NewRound 解密即可支撑防守决策。

import "sync"

type riverTracker struct {
	mu      sync.Mutex
	rivers  [4][]string // 各家牌河（按切出顺序）
	riichi  [4]bool     // 各家是否已立直
	inRound bool
}

var river = &riverTracker{}

// riverFeed 由解密路径调用：seat 0..3
func riverFeed(seat int, tile string, isLiqi bool) {
	if seat < 0 || seat > 3 || tile == "" {
		return
	}
	river.mu.Lock()
	defer river.mu.Unlock()
	river.rivers[seat] = append(river.rivers[seat], tile)
	if isLiqi {
		river.riichi[seat] = true
	}
}

// riverSetRiichi 并发安全标记指定绝对座位已立直（gamesync 快照重建用）
func riverSetRiichi(seat int) {
	if seat < 0 || seat > 3 {
		return
	}
	river.mu.Lock()
	river.riichi[seat] = true
	river.mu.Unlock()
}

// riverResetRound 新的一局（手数重置或对局切换）
func riverResetRound() {
	river.mu.Lock()
	defer river.mu.Unlock()
	for i := 0; i < 4; i++ {
		river.rivers[i] = nil
		river.riichi[i] = false
	}
}


// anyRiichi 除自己外是否有人立直。
// v3.31 修复：此前遍历 0..3 未排除自家——自家立直后视觉循环误入防守
// 模式，而立直中只能摸切，点"安全牌"无效 → 卡手反复点跳过
func anyRiichi() bool {
	self := currentAnalysisSeat()
	river.mu.Lock()
	defer river.mu.Unlock()
	for i := 0; i < 4; i++ {
		if i == self {
			continue
		}
		if river.riichi[i] {
			return true
		}
	}
	return false
}

// safeTilesAgainst 现物安全牌：在某家牌河里出现过的牌 = 对该家 100% 安全
func safeTilesAgainst(riichiSeats []int) map[string]bool {
	safe := map[string]bool{}
	river.mu.Lock()
	defer river.mu.Unlock()
	for _, s := range riichiSeats {
		for _, t := range river.rivers[s] {
			safe[t] = true
		}
	}
	return safe
}

// riichiSeatsAll 返回已立直的座位列表
func riichiSeatsAll() []int {
	river.mu.Lock()
	defer river.mu.Unlock()
	var out []int
	for i := 0; i < 4; i++ {
		if river.riichi[i] {
			out = append(out, i)
		}
	}
	return out
}
