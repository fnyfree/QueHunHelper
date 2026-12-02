package main

// gameend_json_test.go —— 验证 GameEnd 帧的 JSON 映射链路：
// proto_bridge 输出 {"result":{"players":[...]}}（无包装键）应命中
// majsoulMessage.RawGameEndResult（tag "result"），而非 NotifyGameEndResult。
// 用法：go test . -run TestGameEndJSONMap -v

import (
	"encoding/json"
	"testing"
)

func TestGameEndJSONMap(t *testing.T) {
	// proto_bridge jsonpb OrigName=true 的实际输出形态
	body := `{"result":{"players":[{"seat":0,"total_point":32000,"part_point_1":120,"part_point_2":0,"grading_score":50,"gold":0},{"seat":1,"total_point":25000,"part_point_1":-40,"part_point_2":0,"grading_score":0,"gold":0}]}}`
	var msg majsoulMessage
	if err := json.Unmarshal([]byte(body), &msg); err != nil {
		t.Fatalf("unmarshal err: %v", err)
	}
	t.Logf("NotifyGameEndResult: %v", msg.NotifyGameEndResult != nil)
	t.Logf("RawGameEndResult:    %v", msg.RawGameEndResult != nil)
	t.Logf("GameEndResult:       %v", msg.GameEndResult != nil)
	// 修复后的判定条件
	if msg.NotifyGameEndResult == nil && msg.RawGameEndResult == nil {
		t.Fatal("三个字段全空 —— 修复条件也会失败")
	}
	// HandleGameEnd 应能取到 players
	d := &majsoulRoundData{selfSeat: 0, msg: &msg}
	var result *majsoulGameEndResult
	switch {
	case msg.GameEndResult != nil:
		result = msg.GameEndResult
	case msg.NotifyGameEndResult != nil:
		result = msg.NotifyGameEndResult.Result
	case msg.RawGameEndResult != nil:
		result = msg.RawGameEndResult
	}
	if result == nil || len(result.Players) == 0 {
		t.Fatal("HandleGameEnd 取不到 players")
	}
	t.Logf("players=%d selfSeat=%d total_point=%d", len(result.Players), d.selfSeat, result.Players[0].TotalPoint)
}
