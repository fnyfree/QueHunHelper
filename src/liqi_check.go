package main

// liqi_check.go
// liqi.json 滞后检测（v3.30 P2 版本适应性监控）。
// 背景：本地 proto 绑定（platform/majsoul/proto/lq/liqi.json + liqi.pb.go）
// 落后于服务器时【不会报错】——wire 动态解码退化为 field_N 字段名，下游
// majsoul.go 的 json tag 语义匹配静默失效（历史事故：games_played 恒 0）。
// 本文件在启动时 + 每 24h 拉服务器 liqi.json 做 md5 比对，不一致即告警；
// 网络失败连续 3 次才告警（防 CDN 抖动风暴）。

import (
	"crypto/md5"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/fnyfree/QueHunHelper/platform/majsoul/proto/lq"
	"github.com/fnyfree/QueHunHelper/platform/majsoul/tool"
	"github.com/fatih/color"
)

const localLiqiPath = "platform/majsoul/proto/lq/liqi.json"

var liqiCheckFails int

// errLiqiLocalRead 本地 liqi.json 读取失败（工作目录不对/文件缺失）——
// 与网络失败区分：这不是抖动，3 次宽容不该适用，首次即告警
var errLiqiLocalRead = errors.New("local liqi.json read failure")

// checkLiqiFreshness 比对本地与服务器 liqi.json 的 md5。
// 网络失败返回 err（调用方计数）；内容不一致返回 match=false。
func checkLiqiFreshness() (match bool, err error) {
	local, err := os.ReadFile(localLiqiPath)
	if err != nil || len(local) == 0 {
		if len(lq.EmbeddedLiqiJSON) > 0 {
			local = lq.EmbeddedLiqiJSON
		} else {
			return false, fmt.Errorf("%w: %v", errLiqiLocalRead, err)
		}
	}
	remote, err := tool.FetchLatestLiqiJsonContent()
	if err != nil {
		return false, err
	}
	return md5.Sum(local) == md5.Sum(remote), nil
}

// liqiCheckLoop 滞后检测主循环（独立 goroutine）：启动 30s 后首查，
// 之后每 24h 一次。由 runServer 启动。
func liqiCheckLoop() {
	time.Sleep(30 * time.Second) // 不与服务就绪抢网络/控制台
	check := func() {
		match, err := checkLiqiFreshness()
		switch {
		case errors.Is(err, errLiqiLocalRead):
			// v3.31：本地文件读不到是部署问题（工作目录不对），立即告警
			color.HiRed("[liqi] 本地 liqi.json 读取失败: %v", err)
			raiseAlert("liqi_check", "本地 liqi.json 读取失败（工作目录不对或文件缺失），协议绑定新鲜度检查不可用")
			return
		case err != nil:
			liqiCheckFails++
			color.HiYellow("[liqi] 新鲜度检查失败(连续%d次): %v", liqiCheckFails, err)
			if liqiCheckFails == 3 {
				raiseAlert("liqi_check", "liqi.json 新鲜度检查连续失败（网络/CDN），无法确认协议绑定是否滞后")
			}
			return
		default:
			liqiCheckFails = 0
		}
		if !match {
			color.HiRed("[liqi] 服务器 liqi.json 已更新，本地绑定滞后！字段名将退化 field_N")
			raiseAlert("liqi_stale",
				"服务器 liqi.json 已更新，本地 proto 绑定滞后（字段名退化 field_N，解析/统计可能静默失效）。"+
					"更新：UPDATE_LIQI=1 go test -run 'TestFetchLatestLiqiJson|TestLiqiJsonToProto3' ./platform/majsoul/tool 并按 proto/lq/Makefile 用 protoc 重生成 liqi.pb.go")
		} else {
			color.HiGreen("[liqi] 协议绑定与服务器一致")
		}
	}
	check()
	ticker := time.NewTicker(24 * time.Hour)
	defer ticker.Stop()
	for range ticker.C {
		check()
	}
}
