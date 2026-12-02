package main

// diskbudget.go
// 磁盘预算：无人值守挂机的截图/语料/日志只增不减（实测 screenshots/tiles/
// 一度积到 10874 个文件、log/ 179 个文件），磁盘写满后所有写错误被静默吞掉、
// 系统带病运行且无任何告警。本文件提供两类治理：
//   1) enforceDirBudget —— 目录按数量+年龄裁剪（写入点内联调用）
//   2) noteWriteErr    —— 写失败计数，首次失败告警（磁盘满是无人值守最常见死因）
// 裁剪是正常运维动作只打日志；只有写失败才走 raiseAlert。

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/fatih/color"
)

var (
	activeGameLogPath    atomic.Value
	activeConsoleLogPath atomic.Value
)

func cleanAbsPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	if abs, err := filepath.Abs(p); err == nil {
		return filepath.Clean(abs)
	}
	return filepath.Clean(p)
}

func setActiveGameLogPath(path string) {
	activeGameLogPath.Store(cleanAbsPath(path))
}

func getActiveGameLogPath() string {
	if g, ok := activeGameLogPath.Load().(string); ok {
		return g
	}
	return ""
}

func setActiveConsoleLogPath(path string) {
	activeConsoleLogPath.Store(cleanAbsPath(path))
}

func isActiveLogFile(path string) bool {
	target := cleanAbsPath(path)
	if target == "" {
		return false
	}
	if g, ok := activeGameLogPath.Load().(string); ok && g != "" && strings.EqualFold(target, g) {
		return true
	}
	if c, ok := activeConsoleLogPath.Load().(string); ok && c != "" && strings.EqualFold(target, c) {
		return true
	}
	return false
}

var writeFailCount int64

// writeFailLastAlert 上次 disk_write 告警时刻（unix ms）。
// v3.31：旧实现只在 n==1（历史首次）告警，计数永不复位——磁盘恢复后
// 再度写满的第二次独立故障永远无告警。改为失败期间每小时最多提醒一次，
// 新一轮故障（即使距首次很久）一定会再告警
var writeFailLastAlert int64

// noteWriteErr 记录写失败；首次失败或距上次告警超 1 小时发告警（持续
// 失败按小时节流，避免每帧一条告警风暴）。返回值即 err!=nil，方便调用方
// `if noteWriteErr(...) { return }` 一行式接入。
func noteWriteErr(scope string, err error) bool {
	if err == nil {
		return false
	}
	n := atomic.AddInt64(&writeFailCount, 1)
	now := time.Now().UnixMilli()
	if n == 1 || now-atomic.LoadInt64(&writeFailLastAlert) > int64(time.Hour/time.Millisecond) {
		atomic.StoreInt64(&writeFailLastAlert, now)
		color.HiRed("[磁盘] %s 写入失败: %v（累计 %d 次，检查磁盘空间/权限）", scope, err, n)
		raiseAlert("disk_write", scope+" 写入失败: "+err.Error())
	} else if n%1000 == 0 {
		color.HiRed("[磁盘] %s 写入失败已累计 %d 次", scope, n)
	}
	return true
}

// enforceDirBudget 裁剪目录：prefix 为空匹配所有文件，否则只删匹配前缀的；
// maxAge>0 时删除超龄文件；maxFiles>0 时再按最旧优先削到上限。
// 目录不存在静默返回 0。写入点低频调用（秒级间隔），ReadDir 开销可忽略。
func enforceDirBudget(dir string, prefix string, maxFiles int, maxAge time.Duration) int {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	type finfo struct {
		name    string
		modTime time.Time
	}
	now := time.Now()
	var files []finfo
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if prefix != "" && !strings.HasPrefix(e.Name(), prefix) {
			continue
		}
		if isActiveLogFile(filepath.Join(dir, e.Name())) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		files = append(files, finfo{e.Name(), info.ModTime()})
	}

	removed := 0
	var kept []finfo
	for _, f := range files {
		if maxAge > 0 && now.Sub(f.modTime) > maxAge {
			if os.Remove(filepath.Join(dir, f.name)) == nil {
				removed++
			}
			continue
		}
		kept = append(kept, f)
	}
	if maxFiles > 0 && len(kept) > maxFiles {
		sort.Slice(kept, func(i, j int) bool { return kept[i].modTime.Before(kept[j].modTime) })
		for _, f := range kept[:len(kept)-maxFiles] {
			if os.Remove(filepath.Join(dir, f.name)) == nil {
				removed++
			}
		}
	}
	if removed > 0 {
		color.HiYellow("[磁盘] %s 按预算清理 %d 个文件（上限 %d/前缀 %q）", dir, removed, maxFiles, prefix)
	}
	return removed
}

// purgeStubGameLogs 清理超 3 分钟且体积 <512B 的空启动日志（仅含「服务启动」两行的空壳 gamedata-*.log），
// 防止频繁重启服务把真实对局帧日志挤出 30 份预算。
func purgeStubGameLogs(dir string) int {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	now := time.Now()
	removed := 0
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasPrefix(name, "gamedata-") || strings.HasPrefix(name, "gamedata-console-") || !strings.HasSuffix(name, ".log") {
			continue
		}
		if isActiveLogFile(filepath.Join(dir, name)) {
			continue
		}
		info, err := e.Info()
		if err != nil || info.Size() >= 512 || now.Sub(info.ModTime()) < 3*time.Minute {
			continue
		}
		if os.Remove(filepath.Join(dir, name)) == nil {
			removed++
		}
	}
	return removed
}

// enforceLogBudget 清理过期的服务帧日志（log/gamedata-*.log）与控制台日志（log/console-*.log）：
// 先淘汰超 3 分钟的空壳启动日志，再按超 14 天或超量删除。启动时调用一次。
func enforceLogBudget(dir string, maxAge time.Duration, maxFiles int) {
	n0 := purgeStubGameLogs(dir)
	n1 := enforceDirBudget(dir, "gamedata-", maxFiles, maxAge)
	n2 := enforceDirBudget(dir, "console-", maxFiles, maxAge)
	if n0+n1+n2 > 0 {
		color.HiYellow("[磁盘] 已清理过期服务日志 %d 个（空启动 %d / 帧日志 %d / 控制台 %d）", n0+n1+n2, n0, n1, n2)
	}
}
