package main

// roundstart_test.go —— 亲家开局（NewRound 14 张 + operation）决策回归测试
// 背景（东二局实测）：NewRound 帧未触发任何决策，卡满开局窗口直到人工出牌。
// 修复：calcAutoAction 新增 IsSelfNewRoundDealer 分支（v3.18）。

import (
	"testing"

	"github.com/fnyfree/QueHunHelper/util"
)

// newDealerNewRoundData 亲家开局：123456789m 1234p + 7s（末位 7s 为第一摸，共 14 张）
func newDealerNewRoundData() *majsoulRoundData {
	d := newTestMajsoulData()
	for _, t := range []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 24} {
		d.counts[t]++
	}
	chang, ju, ben := 0, 1, 0
	d.msg.Chang = &chang
	d.msg.Ju = &ju
	d.msg.Ben = &ben
	d.msg.Tiles = []interface{}{
		"1m", "2m", "3m", "4m", "5m", "6m", "7m", "8m", "9m",
		"1p", "2p", "3p", "4p", "7s",
	}
	d.msg.Operation = &majsoulOperation{OperationList: []majsoulOperationItem{{Type: 1}}}
	return d
}

// TestDealerNewRoundDiscard 亲家开局必须产生切牌决策（修复前返回 none）
func TestDealerNewRoundDiscard(t *testing.T) {
	d := newDealerNewRoundData()
	action := calcAutoAction(d)
	if action == nil || action.ActionType != "discard" {
		t.Fatalf("亲家开局应产生切牌决策，实际: %+v", action)
	}
	tile, _, err := util.StrToTile34(action.Tile)
	if err != nil || tile < 0 || tile >= 34 || d.counts[tile] <= 0 {
		t.Fatalf("切牌非法: %q", action.Tile)
	}
}

// TestDealerNewRoundMoqie 摸切判定：切末位牌（7s=24）为摸切，其余为手牌切
func TestDealerNewRoundMoqie(t *testing.T) {
	d := newDealerNewRoundData()
	if !isTsumogiri(d, 24) {
		t.Fatal("切起手末位（7s）应为摸切（moqie=true）")
	}
	if isTsumogiri(d, 8) {
		t.Fatal("切 9m（非末位）应为手牌切（moqie=false）")
	}
}

// TestNonDealerNewRoundNoAction 非亲家 NewRound（13 张、无 operation）不触发决策
func TestNonDealerNewRoundNoAction(t *testing.T) {
	d := newDealerNewRoundData()
	// 改成 13 张非亲家：去掉末位 7s
	d.counts[24]--
	d.msg.Tiles = []interface{}{
		"1m", "2m", "3m", "4m", "5m", "6m", "7m", "8m", "9m",
		"1p", "2p", "3p", "4p",
	}
	d.msg.Operation = nil
	if action := calcAutoAction(d); action.ActionType != "none" {
		t.Fatalf("非亲家开局不应决策: %+v", action)
	}
}
