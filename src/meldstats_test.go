package main

// meldstats_test.go 鸣牌分析聚合的契约测试（v3.38）：
// 双源去重（server/protocol 决策对只计一次）+ 分类计数 + 接受率口径。

import (
	"os"
	"path/filepath"
	"testing"
)

func TestComputeMeldStats(t *testing.T) {
	old := decisionsFile
	decisionsFile = filepath.Join(t.TempDir(), "decisions.jsonl")
	defer func() { decisionsFile = old }()

	lines := []string{
		// 一对 pass（server + protocol，1.8s 间隔，同 delay）→ 计 1 次 no-improve
		`{"time":"2026-10-28T12:05:45.083","source":"server","action":{"action_type":"pass","delay_ms":1751,"pass_reason":"no-improve"}}`,
		`{"time":"2026-10-28T12:05:46.851","source":"protocol","action":{"action_type":"pass","delay_ms":1751,"pass_reason":"no-improve"}}`,
		// 立直防守拒绝 ×1
		`{"time":"2026-10-28T12:06:10.000","source":"server","action":{"action_type":"pass","delay_ms":2200,"pass_reason":"riichi-defense"}}`,
		// 守卫拦截 ×1（cands-rejected 长串）
		`{"time":"2026-10-28T12:06:30.000","source":"server","action":{"action_type":"pass","delay_ms":1800,"pass_reason":"cands-rejected:combo=0,eff=3,pair=0,yaku=0"}}`,
		// 一对碰执行
		`{"time":"2026-10-28T12:16:31.252","source":"server","action":{"action_type":"pon","tile":"7z","delay_ms":2275}}`,
		`{"time":"2026-10-28T12:16:33.540","source":"protocol","action":{"action_type":"pon","tile":"7z","delay_ms":2275}}`,
		// 吃执行 ×1、切牌 ×2（不计入鸣牌口径）、损坏行 ×1（跳过）
		`{"time":"2026-10-28T12:20:01.000","source":"server","action":{"action_type":"chi","tile":"7p","delay_ms":2100}}`,
		`{"time":"2026-10-28T12:21:00.000","source":"server","action":{"action_type":"discard","tile":"1z","delay_ms":3000}}`,
		`{"time":"2026-10-28T12:21:10.000","source":"server","action":{"action_type":"discard","tile":"2z","delay_ms":2800}}`,
		`{broken`,
	}
	data := ""
	for _, l := range lines {
		data += l + "\n"
	}
	if err := os.WriteFile(decisionsFile, []byte(data), 0644); err != nil {
		t.Fatal(err)
	}

	r := computeMeldStats()
	if r.TotalDecisions != 7 { // 9 可解析 - 2 对双源重复（pass 对 + pon 对）
		t.Fatalf("去重后总数错: %d", r.TotalDecisions)
	}
	if r.Pass != 3 || r.NoImprove != 1 || r.RiichiDefense != 1 || r.CandsRejected != 1 {
		t.Fatalf("pass 分类错: %+v", r)
	}
	if r.Pon != 1 || r.Chi != 1 || r.MeldExecuted != 2 {
		t.Fatalf("执行分类错: pon=%d chi=%d exec=%d", r.Pon, r.Chi, r.MeldExecuted)
	}
	if r.Discards != 2 {
		t.Fatalf("切牌计数错: %d", r.Discards)
	}
	if r.MeldOffers != 5 {
		t.Fatalf("鸣牌样本错: %d", r.MeldOffers)
	}
	if got := int(r.AcceptanceRate + 0.5); got != 40 { // 2/5 = 40%
		t.Fatalf("接受率错: %.2f", r.AcceptanceRate)
	}
	if len(r.PassReasons) != 3 || r.PassReasons[0].Count != 1 {
		t.Fatalf("原因分布错: %+v", r.PassReasons)
	}
}

// TestComputeMeldStatsNoFile 文件缺失不报错（空响应）
func TestComputeMeldStatsNoFile(t *testing.T) {
	old := decisionsFile
	decisionsFile = filepath.Join(t.TempDir(), "nope.jsonl")
	defer func() { decisionsFile = old }()
	r := computeMeldStats()
	if r.TotalDecisions != 0 || r.MeldOffers != 0 {
		t.Fatalf("空文件应零值: %+v", r)
	}
}
