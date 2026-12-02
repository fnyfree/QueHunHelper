package main

import (
	"bufio"
	"flag"
	"io"
	"math/rand"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/fnyfree/QueHunHelper/util"
	"github.com/fnyfree/QueHunHelper/util/model"
	"github.com/fatih/color"
)

var (
	considerOldYaku bool

	isMajsoul     bool
	isInteractive bool
	isBrowser     bool
	noBrowser     bool

	showImproveDetail      bool
	showAgariAboveShanten1 bool
	showScore              bool
	showAllYakuTypes       bool

	humanDoraTiles string

	port int
)

func init() {
	rand.Seed(time.Now().UnixNano())

	flag.BoolVar(&considerOldYaku, "old", false, "允许古役")
	flag.BoolVar(&isMajsoul, "majsoul", false, "雀魂助手")
	flag.BoolVar(&isBrowser, "browser", true, "启动内置浏览器（自动打开雀魂，关闭浏览器自动退出服务）")
	flag.BoolVar(&noBrowser, "no-browser", false, "仅启动后台服务，不自动拉起内置浏览器")
	flag.BoolVar(&isInteractive, "interactive", false, "交互模式")
	flag.BoolVar(&isInteractive, "i", false, "同 -interactive")
	flag.BoolVar(&showImproveDetail, "detail", false, "显示改良细节")
	flag.BoolVar(&showAgariAboveShanten1, "agari", false, "显示听牌前的估计和率")
	flag.BoolVar(&showAgariAboveShanten1, "a", false, "同 -agari")
	flag.BoolVar(&showScore, "score", true, "显示局收支")
	flag.BoolVar(&showScore, "s", true, "同 -score")
	flag.BoolVar(&showAllYakuTypes, "yaku", false, "显示所有役种")
	flag.BoolVar(&showAllYakuTypes, "y", false, "同 -yaku")
	flag.StringVar(&humanDoraTiles, "dora", "", "指定哪些牌是宝牌")
	flag.StringVar(&humanDoraTiles, "d", "", "同 -dora")
	flag.IntVar(&port, "port", 12121, "指定服务端口")
	flag.IntVar(&port, "p", 12121, "同 -port")
}

// anchorWorkingDirToExe 将工作目录锚定到可执行文件所在程序目录（不影响 go test 与 go run 临时目录）。
func anchorWorkingDirToExe(exePath string) error {
	if resolved, err := filepath.EvalSymlinks(exePath); err == nil && resolved != "" {
		exePath = resolved
	}
	dir := filepath.Dir(exePath)
	if isGoRunTempExeDir(dir) {
		wd, err := os.Getwd()
		if err == nil && !hasProgramMarker(wd) {
			parent := filepath.Dir(wd)
			if parent != wd && hasProgramMarker(parent) {
				return os.Chdir(parent)
			}
		}
		return nil
	}
	if hasProgramMarker(dir) {
		return os.Chdir(dir)
	}
	if parent := filepath.Dir(dir); parent != dir && hasProgramMarker(parent) {
		return os.Chdir(parent)
	}
	wd, err := os.Getwd()
	if err == nil {
		if hasProgramMarker(wd) {
			return nil
		}
		if parent := filepath.Dir(wd); parent != wd && hasProgramMarker(parent) {
			return os.Chdir(parent)
		}
	}
	return os.Chdir(dir)
}

func isGoRunTempExeDir(dir string) bool {
	if resolved, err := filepath.EvalSymlinks(dir); err == nil && resolved != "" {
		dir = resolved
	}
	cleanDir := filepath.Clean(dir)
	var roots []string
	for _, r := range []string{os.TempDir(), os.Getenv("GOTMPDIR")} {
		r = strings.TrimSpace(r)
		if r == "" {
			continue
		}
		if resolved, err := filepath.EvalSymlinks(r); err == nil && resolved != "" {
			r = resolved
		}
		roots = append(roots, filepath.Clean(r))
	}
	for _, root := range roots {
		lhs, rhs := root, cleanDir
		if runtime.GOOS == "windows" {
			lhs = strings.ToLower(lhs)
			rhs = strings.ToLower(rhs)
		}
		rel, err := filepath.Rel(lhs, rhs)
		if err != nil {
			continue
		}
		if rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && strings.Contains(strings.ToLower(rel), "go-build") {
			return true
		}
	}
	return false
}

func hasProgramMarker(dir string) bool {
	for _, rel := range []string{"config.json", "engine-bin", "xkeys.json", localLiqiPath} {
		if _, err := os.Stat(filepath.Join(dir, rel)); err == nil {
			return true
		}
	}
	return false
}

var ansiEscapeRe = regexp.MustCompile(`\x1b\[[0-9;]*[a-zA-Z]`)

func pumpLines(src io.Reader, dst io.Writer) {
	br := bufio.NewReaderSize(src, 64<<10)
	for {
		line, err := br.ReadBytes('\n')
		if len(line) > 0 {
			ts := []byte(time.Now().Format("[01-02 15:04:05] "))
			_, _ = dst.Write(ts)
			_, _ = dst.Write(line)
			// 控制台输出同时落盘（剥离 ANSI 颜色码并写入独立 console- 前缀，
			// 避免污染 gamedata-*.log 帧日志恢复与管理页筛选）
			if consoleLogFile != nil {
				cleanLine := ansiEscapeRe.ReplaceAll(line, nil)
				cleanText := string(cleanLine)
				if strings.Contains(cleanText, "会话访问令牌") || strings.Contains(cleanText, "?token=") {
					cleanText = "[安全] 会话访问令牌已在控制台显示（未写入磁盘日志）\n"
				}
				_, _ = consoleLogFile.Write(ts)
				_, _ = consoleLogFile.WriteString(cleanText)
			}
		}
		if err != nil {
			if consoleLogFile != nil {
				_ = consoleLogFile.Sync()
				_ = consoleLogFile.Close()
				consoleLogFile = nil
			}
			if pumpDoneCh != nil {
				close(pumpDoneCh)
			}
			return
		}
	}
}

// consoleLogFile 控制台输出的落盘文件（timestampStdout 创建）
var (
	consoleLogFile   *os.File
	stdoutPipeWriter *os.File
	stdoutOrig       *os.File
	pumpDoneCh       chan struct{}
	shuttingDown     atomic.Bool
	shutdownOnce     sync.Once
)

func gracefulShutdown(listener net.Listener) {
	shutdownOnce.Do(func() {
		shuttingDown.Store(true)
		embed.Stop()
		if pool := getEnginePool(); pool != nil {
			pool.Close()
		}
		flushDecisionsDisk()
		if listener != nil {
			_ = listener.Close()
		}
		if stdoutPipeWriter != nil && stdoutOrig != nil {
			os.Stdout = stdoutOrig
			color.Output = stdoutOrig
			_ = stdoutPipeWriter.Close()
			if pumpDoneCh != nil {
				select {
				case <-pumpDoneCh:
				case <-time.After(300 * time.Millisecond):
				}
			}
		}
	})
}

func timestampStdout() {
	r, w, err := os.Pipe()
	if err != nil {
		return
	}
	orig := os.Stdout
	stdoutOrig = orig
	stdoutPipeWriter = w
	pumpDoneCh = make(chan struct{})
	os.Stdout = w
	color.Output = w
	// 控制台镜像落盘：log/console-<时间>.log（与 gamedata-*.log 分离，并由 diskbudget 统一裁剪）
	if err := os.MkdirAll("log", 0o755); err == nil {
		logName := filepath.Join("log", "console-"+time.Now().Format("20060102-150405")+".log")
		if f, ferr := os.OpenFile(logName, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); ferr == nil {
			consoleLogFile = f
			setActiveConsoleLogPath(logName)
		}
	}
	go pumpLines(r, orig)
}

func main() {
	exe, err := os.Executable()
	if err == nil {
		err = anchorWorkingDirToExe(exe)
	}
	if err != nil {
		errorExit(err)
		return
	}
	flag.Parse()
	initProcessJobObject()
	loadConfigFromFile()

	var listener net.Listener
	if !isInteractive && len(flag.Args()) == 0 {
		var preferredPort, actualPort int
		listener, preferredPort, actualPort, err = listenForService(port)
		if err != nil {
			errorExit(err)
			return
		}
		defer listener.Close()
		timestampStdout()
		if actualPort != preferredPort {
			color.HiYellow("[服务] 端口 %d 被系统或代理软件(如 verge-mihomo)占用，已自动切换至可用端口: %d", preferredPort, actualPort)
			color.HiCyan("[服务] 当前管理页地址: https://127.0.0.1:%d/admin", actualPort)
		}
	}

	initializeStats()
	msLoadXCache()
	applyPersistedPause()

	color.HiGreen("==================================================================")
	color.HiGreen("  ⚡ 雀魂对局指导助手 %s（实时牌效 / 鸣牌 / 防守 HUD）", version)
	color.HiCyan("  * 快捷键 Alt + Q : 折叠 / 展开右上角悬浮面板")
	color.HiCyan("  * 快捷键 Alt + H : 展开 / 收起战绩收支账本")
	color.HiCyan("  * 管理页地址     : https://127.0.0.1:%d/admin", port)
	color.HiGreen("==================================================================")

	util.SetConsiderOldYaku(considerOldYaku)
	loadLearnedModelFromDisk()
	initEnginePool()

	humanTiles := strings.Join(flag.Args(), " ")
	humanTilesInfo := &model.HumanTilesInfo{
		HumanTiles:     humanTiles,
		HumanDoraTiles: humanDoraTiles,
	}

	switch {
	case isInteractive:
		err = interact(humanTilesInfo)
	case len(flag.Args()) > 0:
		_, err = analysisHumanTiles(humanTilesInfo)
	default:
		sigCh := make(chan os.Signal, 2)
		signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
		go func() {
			<-sigCh
			color.HiYellow("[生命周期] 收到退出信号，正在停止浏览器与引擎池...")
			gracefulShutdown(listener)
			os.Exit(0)
		}()
		err = runServer(listener)
		if shuttingDown.Load() {
			err = nil
		}
	}
	if err != nil {
		errorExit(err)
	}
}
