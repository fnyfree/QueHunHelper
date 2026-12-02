package main

// round_identity_test.go —— 局身份 LRU 去重回归测试（v3.20 H1）
// 背景：CDP 重挂/断线重连 syncGame 回灌的同局 NewRound 重放会重置局面并触发
// 亲家开局二次决策。字节级同身份（chang+ju+ben+宝牌+起手牌）判为重放。

import (
	"strings"
	"testing"
	"time"
)

func newTestNewRoundMsg(chang, ju, ben int, dora string, tiles ...string) *majsoulMessage {
	msg := &majsoulMessage{
		Chang: &chang,
		Ju:    &ju,
		Ben:   &ben,
		Dora:  dora,
	}
	tilesIf := make([]interface{}, len(tiles))
	for i, s := range tiles {
		tilesIf[i] = s
	}
	msg.Tiles = tilesIf
	return msg
}

// TestMatchNewRoundKey 键生成：NewRound 非空且包含关键信息；非 NewRound 为空
func TestMatchNewRoundKey(t *testing.T) {
	key := matchNewRoundKey(newTestNewRoundMsg(0, 1, 2, "6m", "1m", "2m", "3m"))
	if key == "" || !strings.Contains(key, "c0/j1/b2") || !strings.Contains(key, "6m") {
		t.Fatalf("局身份键应包含 chang/ju/ben/dora: %q", key)
	}
	// 换一张起手牌 -> 键必须不同
	key2 := matchNewRoundKey(newTestNewRoundMsg(0, 1, 2, "6m", "1m", "2m", "4m"))
	if key == key2 {
		t.Fatal("起手牌不同的 NewRound 键必须不同")
	}
	// 换宝牌指示牌 -> 键必须不同
	key3 := matchNewRoundKey(newTestNewRoundMsg(0, 1, 2, "7m", "1m", "2m", "3m"))
	if key == key3 {
		t.Fatal("宝牌指示牌不同的 NewRound 键必须不同")
	}
	// 非 NewRound 消息（缺 Chang/Ju/Tiles）-> 空键
	if k := matchNewRoundKey(&majsoulMessage{}); k != "" {
		t.Fatalf("非 NewRound 消息应返回空键: %q", k)
	}
	// Ben 缺失不 panic（防御性兜底）
	m := newTestNewRoundMsg(0, 1, 0, "6m", "1m")
	m.Ben = nil
	if k := matchNewRoundKey(m); k == "" || !strings.Contains(k, "b0") {
		t.Fatalf("Ben 缺失应按 0 处理: %q", k)
	}
}

// TestRoundIdentityReplayDropped 同身份 NewRound 二次到达（回灌重放）必须判重
func TestRoundIdentityReplayDropped(t *testing.T) {
	c := &roundIdentityCache{entries: map[string]time.Time{}}
	key := matchNewRoundKey(newTestNewRoundMsg(1, 2, 0, "1z", "5m", "5p", "5s"))
	if c.seenOrRecord(key) {
		t.Fatal("首次到达不应判重")
	}
	if !c.seenOrRecord(key) {
		t.Fatal("同身份二次到达（重连回灌重放）必须判重丢弃")
	}
	if c.dropCount() != 1 {
		t.Fatalf("重放丢弃计数应为 1，实际 %d", c.dropCount())
	}
	// 空键恒不判重
	if c.seenOrRecord("") {
		t.Fatal("空键不参与去重")
	}
}

// TestRoundIdentityDifferentNotDropped 不同局/重赛的 NewRound 不误杀
// （重赛回到东一：chang/ju 相同但起手牌必不同）
func TestRoundIdentityDifferentNotDropped(t *testing.T) {
	c := &roundIdentityCache{entries: map[string]time.Time{}}
	k1 := matchNewRoundKey(newTestNewRoundMsg(0, 0, 0, "6m", "1m", "2m", "3m"))
	k2 := matchNewRoundKey(newTestNewRoundMsg(0, 0, 0, "6m", "9m", "9p", "9s")) // 重赛新起手
	if c.seenOrRecord(k1) {
		t.Fatal("首次不应判重")
	}
	if c.seenOrRecord(k2) {
		t.Fatal("重赛（起手牌不同）不应判重——不能用 chang/ju 单调性判据")
	}
}

// TestRoundIdentityFIFOEviction 容量受限：最老身份被淘汰后可再次记录
func TestRoundIdentityFIFOEviction(t *testing.T) {
	c := &roundIdentityCache{entries: map[string]time.Time{}}
	first := ""
	for i := 0; i < roundIdentityCap+1; i++ {
		k := matchNewRoundKey(newTestNewRoundMsg(i/4, i%4, 0, "6m", "1m", "2m", "3m"))
		if i == 0 {
			first = k
		}
		c.seenOrRecord(k)
	}
	if len(c.entries) > roundIdentityCap {
		t.Fatalf("缓存容量应 <= %d，实际 %d", roundIdentityCap, len(c.entries))
	}
	if c.seenOrRecord(first) {
		t.Fatal("被 FIFO 淘汰的最老身份不应判重")
	}
}

// TestRoundIdentityTTLExpiry TTL 过期的身份视作未见（防超长场次误拦）
func TestRoundIdentityTTLExpiry(t *testing.T) {
	c := &roundIdentityCache{entries: map[string]time.Time{}}
	key := matchNewRoundKey(newTestNewRoundMsg(2, 3, 1, "2p", "7z", "7z", "7z"))
	c.seenOrRecord(key)
	// 手动把记录时间拨到 TTL 之外
	c.mu.Lock()
	c.entries[key] = time.Now().Add(-(roundIdentityTTL + time.Minute))
	c.mu.Unlock()
	if c.seenOrRecord(key) {
		t.Fatal("TTL 过期的身份应视作未见")
	}
}
