package main

import (
	"os"
	"os/exec"
	"runtime"
)

var clearFuncMap = map[string]func(){}

func init() {
	clearFuncMap["linux"] = func() {
		cmd := exec.Command("clear")
		cmd.Stdout = os.Stdout
		cmd.Run()
	}
	clearFuncMap["darwin"] = clearFuncMap["linux"]
	clearFuncMap["windows"] = func() {
		// v3.32：对局中每个 DealTile/Discard 帧都会触发一次清屏——
		// 每次 spawn cmd /c cls（进程创建开销高，且输出重定向到管道/文件时
		// cls 基本无效）。Windows 分支改为 no-op，控制台整洁交给终端滚动
	}
}

func clearConsole() {
	if clearFunc, ok := clearFuncMap[runtime.GOOS]; ok {
		clearFunc()
	}
}
