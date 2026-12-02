package main

// round_identity.go —— 局身份 LRU 去重（v3.20 H1 执行桥第三重守卫）
//
// 背景：CDP 重挂 / 断线重连时 rearm.go 逼重连 syncGame 会把对局历史帧回灌，
// lq.ActionNewRound 重放进入分析会重置局面并触发亲家开局二次出牌等错误决策
//（epoch 守卫拦得住"过期发送"，拦不住"重放帧重新算出的新决策"）。
//
// 判据：字节级同身份（chang+ju+ben+宝牌指示牌+自家起手牌 全等）= 同局重放，丢弃。
// 重赛/新对局的 NewRound 起手牌必不相同，不会误杀。
// 注意：绝不能用 chang/ju 单调性判据 —— friend 房重赛回到东一会永久噎声。

import (
	"fmt"
	"sync"
	"time"
)

const (
	roundIdentityCap = 8                // 覆盖单局窗口内的回灌重放即可
	roundIdentityTTL = 20 * time.Minute // 超过一场对局时长后身份过期
)

// roundIdentityCache 容量受限的局身份缓存（map + FIFO 淘汰；容量 8 无需真 LRU）
type roundIdentityCache struct {
	mu      sync.Mutex
	entries map[string]time.Time
	order   []string
	dropped int // 重放丢弃计数（日志观察用）
}

var roundIdentities = &roundIdentityCache{entries: map[string]time.Time{}}

// matchNewRoundKey 计算对战 NewRound 帧的局身份键；非（对战）NewRound 消息返回空串。
// Tiles 为 interface{}（正常 []interface{} / 暗杠时 string），用 %v 统一字符串化：
// 任何起手牌或宝牌指示牌字节级差异都会产生不同的键。
// （Ben 缺失按 0 处理：proto 解码路径 ensureCriticalFields 会补默认值，此处防御性兜底）
func matchNewRoundKey(msg *majsoulMessage) string {
	if msg == nil || msg.Chang == nil || msg.Ju == nil || msg.Tiles == nil {
		return ""
	}
	ben := 0
	if msg.Ben != nil {
		ben = *msg.Ben
	}
	return fmt.Sprintf("c%d/j%d/b%d|dora=%s|tiles=%v", *msg.Chang, *msg.Ju, ben, msg.Dora, msg.Tiles)
}

// seenOrRecord 记录局身份并查询是否重复。返回 true 表示该身份此前已记录（判为回灌重放）。
// 空键恒返回 false（不参与去重）。
func (c *roundIdentityCache) seenOrRecord(key string) bool {
	if key == "" {
		return false
	}
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if t, ok := c.entries[key]; ok {
		if now.Sub(t) <= roundIdentityTTL {
			c.dropped++
			return true
		}
		// TTL 过期：视作未见，重新记录
		delete(c.entries, key)
		for i, k := range c.order {
			if k == key {
				c.order = append(c.order[:i], c.order[i+1:]...)
				break
			}
		}
	}
	c.entries[key] = now
	c.order = append(c.order, key)
	for len(c.order) > roundIdentityCap { // FIFO 淘汰最老身份
		oldest := c.order[0]
		c.order = c.order[1:]
		delete(c.entries, oldest)
	}
	return false
}

// dropCount 重放丢弃计数
func (c *roundIdentityCache) dropCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.dropped
}
