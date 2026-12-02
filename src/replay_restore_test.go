package main

// replay_restore_test.go
// 用事故现场抓取的 game_restore（无 snapshot、110 条 action 历史）本地重放，
// 定位手牌张数越界（15 张）的确切成因动作。

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"testing"

	"github.com/fnyfree/QueHunHelper/util"
)

type restoreAction struct {
	Step int    `json:"step"`
	Name string `json:"name"`
	Data string `json:"data"`
}

type restoreWrapper struct {
	Actions []restoreAction `json:"actions"`
}

// replayRestoreActions 按序重放 action 历史到全新的 majsoulRoundData，
// 返回处理过程中手牌张数的轨迹（每步一条），以及首个越界步（-1=无）
func replayRestoreActions(t *testing.T, d *majsoulRoundData) (counts []int, firstBadStep int, badDesc string) {
	firstBadStep = -1
	raw, err := os.ReadFile("testdata/restore-15tiles.json")
	if err != nil {
		t.Skipf("缺少重放数据: %v", err)
	}
	var rw restoreWrapper
	if err := json.Unmarshal(raw, &rw); err != nil {
		t.Fatalf("unmarshal restore: %v", err)
	}
	// game_restore 的 actions 乱序（NewRound 带 step=110 在最前），按 step 排序重放
	// 见抓包：step 110 是 NewRound，1..109 是后续动作 → 直接按文件顺序即可
	for i, act := range rw.Actions {
		data, err := base64.StdEncoding.DecodeString(act.Data)
		if err != nil {
			t.Fatalf("action #%d base64: %v", i, err)
		}
		name := act.Name
		if len(name) > 0 && name[0] == '.' {
			name = name[1:]
		}
		jsonb, _, err := marshalProtoByName("lq."+name, data)
		if err != nil {
			t.Fatalf("action #%d (%s) 解码: %v", i, name, err)
		}
		var m majsoulMessage
		if err := json.Unmarshal(jsonb, &m); err != nil {
			t.Fatalf("action #%d (%s) json: %v", i, name, err)
		}
		d.msg = &m
		if err := d.analysis(); err != nil {
			t.Logf("action #%d (%s) analysis err: %v", i, name, err)
		}
		n := util.CountOfTiles34(d.counts)
		counts = append(counts, n)
		if firstBadStep < 0 && (n%3 == 0 || n > 14) && n != 13 && n != 14 && n != 10 && n != 11 && n != 7 && n != 4 {
			// 非法张数（%3==0 或 >14）：13/14/11/10/7/4 合法，其余记录
			if n%3 == 0 || n > 14 {
				firstBadStep = i
				badDesc = name
			}
		}
	}
	return
}

// TestReplayRestore15Tiles 复现 15 张事故：重放过程中张数必须始终 %3∈{1,2} 且 ≤14
func TestReplayRestore15Tiles(t *testing.T) {
	resetDriftCountersForTest()
	riverResetRound()
	defer riverResetRound()
	d := &majsoulRoundData{selfSeat: -1}
	d.roundData = newGame(d)
	d.gameMode = gameModeMatch
	d.numRedFives = []int{0, 0, 0}
	d.skipOutput = false // 关键：走完整展示层路径（向听/切牌试算）——事故只在直播路径出现
	d.gameMode = gameModeRecordCache
	d.gameMode = gameModeMatch

	counts, badStep, badName := replayRestoreActions(t, d)
	if badStep >= 0 {
		// 打印越界前后的轨迹帮助定位
		lo := badStep - 6
		if lo < 0 {
			lo = 0
		}
		hi := badStep + 3
		if hi > len(counts) {
			hi = len(counts)
		}
		for i := lo; hi > lo && i < hi-1; i++ {
			t.Logf("  step[%d] = %d 张", i, counts[i])
		}
		t.Fatalf("第 %d 个 action（%s）后手牌张数非法：%d", badStep, badName, counts[badStep])
	}
	final := counts[len(counts)-1]
	t.Logf("重放 %d 个 action，终态 %d 张", len(counts), final)
}
