package main

// mock 引擎：读取一行 {"view":...}，回一行决策 + 候选。
// 用途：① akochan 包装协议的参考实现 ② 适配层 E2E 测试载体。
//
// 协议（与 engine/process.go 的 ProcManager 对齐）：
//   请求（单行 JSON）: {"view": {"hand_34": [34计数数组], "operations": [...]}}
//   响应（单行 JSON）: {"ok":true,"decision":{...},"candidates":[...]}
//   错误响应:          {"ok":false,"error":"..."}
//
// hand_34 语义：34 索引计数数组（hand_34[t] = 手中第 t 种牌的张数），
// 与根包 buildGameView 的 Hand34 一致。
//
// 决策逻辑（默认）：切 counts>0 的第一个（最小索引）tile；
// 第二候选为第二个非零 tile，分数差 0.0005（落在 epsilon=0.003 等价类内，验证近优采样）。
//
// 环境变量 MOCK_OPINIONS：JSON 数组 [{"op_type":1,"tile":13,"score":0.9},...]，
// 设置后覆盖输出候选（decision = 第一个 opinion），tile 为 34 索引。

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
)

type request struct {
	View view `json:"view"`
}

type view struct {
	Hand34     []int `json:"hand_34"`
	Operations []struct {
		Type  int `json:"type"`
		Index int `json:"index"`
	} `json:"operations"`
}

// opinion MOCK_OPINIONS 覆盖项
type opinion struct {
	OpType  int     `json:"op_type"`
	Tile    int     `json:"tile"`
	OpIndex int     `json:"op_index"`
	Score   float64 `json:"score"`
}

type reply struct {
	OK         bool                     `json:"ok"`
	Error      string                   `json:"error,omitempty"`
	Decision   map[string]interface{}   `json:"decision"`
	Candidates []map[string]interface{} `json:"candidates"`
}

func main() {
	// MOCK_OPINIONS 覆盖（启动时解析一次；解析失败退回默认行为）
	opinions := parseOpinions()

	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 1024*1024), 1024*1024)
	out := json.NewEncoder(os.Stdout)
	for sc.Scan() {
		var req request
		if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
			_ = out.Encode(reply{OK: false, Error: err.Error()})
			continue
		}
		_ = out.Encode(decide(req.View, opinions))
	}
}

// parseOpinions 解析 MOCK_OPINIONS 环境变量
func parseOpinions() []opinion {
	raw := os.Getenv("MOCK_OPINIONS")
	if raw == "" {
		return nil
	}
	var ops []opinion
	if err := json.Unmarshal([]byte(raw), &ops); err != nil {
		fmt.Fprintf(os.Stderr, "mockengine: MOCK_OPINIONS 解析失败，退回默认决策: %v\n", err)
		return nil
	}
	if len(ops) == 0 {
		return nil
	}
	return ops
}

// decide 决策主逻辑
func decide(v view, opinions []opinion) reply {
	// 覆盖模式：decision = 第一个 opinion，候选 = 全部 opinions
	if len(opinions) > 0 {
		rep := reply{OK: true}
		rep.Decision = opinionToMap(opinions[0])
		for _, o := range opinions {
			rep.Candidates = append(rep.Candidates, opinionToMap(o))
		}
		return rep
	}

	// 默认模式：切 counts>0 的最小索引 tile，次选第二个非零 tile
	rep := reply{OK: true}
	first, second := -1, -1
	for t := 0; t < len(v.Hand34); t++ {
		if v.Hand34[t] > 0 {
			if first < 0 {
				first = t
			} else if second < 0 {
				second = t
				break
			}
		}
	}
	opIndex := 0
	for _, op := range v.Operations {
		if op.Type == 1 { // 可切牌
			opIndex = op.Index
			break
		}
	}
	if first >= 0 {
		rep.Decision = map[string]interface{}{"op_type": 1, "tile": first, "op_index": opIndex, "score": 0.5}
		// 两候选：切首牌 0.5 / 切次牌 0.4995（落在 epsilon=0.003 等价类内，用于验证近优采样）
		rep.Candidates = append(rep.Candidates,
			map[string]interface{}{"op_type": 1, "tile": first, "op_index": opIndex, "score": 0.5})
		if second >= 0 {
			rep.Candidates = append(rep.Candidates,
				map[string]interface{}{"op_type": 1, "tile": second, "op_index": opIndex, "score": 0.4995})
		}
	} else {
		rep.Decision = map[string]interface{}{"op_type": 0, "tile": -1, "op_index": 0, "score": 0}
	}
	return rep
}

// opinionToMap opinion → 响应 JSON map
func opinionToMap(o opinion) map[string]interface{} {
	return map[string]interface{}{
		"op_type":  o.OpType,
		"tile":     o.Tile,
		"op_index": o.OpIndex,
		"score":    o.Score,
	}
}
