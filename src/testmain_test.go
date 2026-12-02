package main

// testmain_test.go —— 测试基础设施隔离：
// 统一把写回生产状态文件的路径重定向到临时目录，避免污染生产 config.json /
// xkeys.json / stats.json / decisions.jsonl / learned_model.json 或真外发告警。
// 显式校准流程（QH_REGEN_ASSETS=1）见各 gen 测试内的守卫说明。

import (
	"os"
	"path/filepath"
	"testing"
)

func TestMain(m *testing.M) {
	// 主程序源码位于 src/ 子目录时，将测试工作目录切回项目根目录，
	// 使 testdata/、engine-bin/、log/ 等只读相对路径保持可用
	// （所有写回状态文件均在下方重定向至临时目录）。
	if _, err := os.Stat("go.mod"); err != nil {
		if _, err2 := os.Stat(filepath.Join("..", "go.mod")); err2 == nil {
			_ = os.Chdir("..")
		}
	}

	dir, err := os.MkdirTemp("", "quehun-test-")
	if err != nil {
		os.Exit(1)
	}
	defer os.RemoveAll(dir)

	// 运行时状态文件 → 临时目录（照抄 stability_v329 对 statsFile 的模式）
	statsFile = filepath.Join(dir, "stats.json")
	msXCacheFile = filepath.Join(dir, "xkeys.json")
	configFile = filepath.Join(dir, "config.json")
	decisionsFile = filepath.Join(dir, "decisions.jsonl")
	learnedModelFile = filepath.Join(dir, "learned_model.json")

	// 切断告警真外发与生产配置残留（纯指导模式永久锁定）
	gameConf.Notify.Webhook = ""
	gameConf.BotPausedManually = true
	gameConf.Engines.Enabled = false

	os.Exit(m.Run())
}
