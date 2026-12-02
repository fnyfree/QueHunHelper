package main

// browser_embed.go
// 内置浏览器模式（实时对局分析与指导）：
//   1) 独立持久配置目录（browser-profile/），保留雀魂登录态，免装任何扩展
//   2) 自由窗口尺寸与分辨率（不锁死视口，支持最大化/全屏/自由缩放）
//   3) 生命周期绑定：关闭内置浏览器窗口时自动清理引擎子进程并退出服务，零僵尸残留
//   4) CDP 协议层无感捕获 WebSocket 帧（主页面 + Web Worker 双覆盖）
//   5) 实时 HUD 推送与战绩账本展示

import (
	"bufio"
	"crypto/md5"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fatih/color"
	"github.com/gorilla/websocket"
	"github.com/labstack/echo/v4"
)

const (
	embedProfileDir = "browser-profile"
	embedMajsoulURL = "https://game.maj-soul.com/1/"
)

// autoExitOnBrowserClose 浏览器关闭后是否自动退出整个进程（由 -browser 启动时开启）
var autoExitOnBrowserClose bool

// ─── 对局帧信号与环形缓存 ───────────────────────────────────────────────────

var (
	lastGameFrameAt int64 // 最近一次收到对局帧的 unix ms
	lastGameEndAt   int64 // 最近一次收到 NotifyGameEndResult 终局帧的 unix ms（防 5ms 后迟到的尾局 ActionHule 重新置位 inMatch）
	gameFramesTotal int64 // 累计对局 Action/FastTest 帧数（供 cryptoHealthLoop 监控）
)

func markGameFrame(name string) {
	if strings.Contains(name, "Action") || strings.Contains(name, "FastTest") {
		now := time.Now().UnixMilli()
		if name == "lq.ActionNewRound" || name == "lq.FastTest.authGame" || name == "lq.FastTest.enterGame" || name == "lq.FastTest.syncGame" {
			atomic.StoreInt64(&lastGameEndAt, 0)
			atomic.StoreInt64(&lastGameFrameAt, now)
		} else if endAt := atomic.LoadInt64(&lastGameEndAt); endAt == 0 || now-endAt > 12000 {
			atomic.StoreInt64(&lastGameFrameAt, now)
		}
		atomic.AddInt64(&gameFramesTotal, 1)
	}
}

// inMatch 对局信号是否新鲜（90 秒内收到过对局帧）
func inMatch() bool {
	last := atomic.LoadInt64(&lastGameFrameAt)
	if last == 0 {
		return false
	}
	return time.Since(time.UnixMilli(last)) < 90*time.Second
}

// ─── 浏览器查找与连接探测 ───────────────────────────────────────────────────

func findBrowserExecutable() string {
	candidates := []string{
		filepath.Join(os.Getenv("ProgramFiles"), "Google", "Chrome", "Application", "chrome.exe"),
		filepath.Join(os.Getenv("ProgramFiles(x86)"), "Google", "Chrome", "Application", "chrome.exe"),
		filepath.Join(os.Getenv("LocalAppData"), "Google", "Chrome", "Application", "chrome.exe"),
		filepath.Join(os.Getenv("ProgramFiles(x86)"), "Microsoft", "Edge", "Application", "msedge.exe"),
		filepath.Join(os.Getenv("ProgramFiles"), "Microsoft", "Edge", "Application", "msedge.exe"),
	}
	for _, p := range candidates {
		if p != "" {
			if _, err := os.Stat(p); err == nil {
				return p
			}
		}
	}
	return ""
}

func base64Decode(s string) []byte {
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return nil
	}
	return b
}

func probeProfileWS(profileDir string) string {
	data, err := os.ReadFile(filepath.Join(profileDir, "DevToolsActivePort"))
	if err != nil {
		return ""
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) < 1 || lines[0] == "" {
		return ""
	}
	port := strings.TrimSpace(lines[0])
	path := "/"
	if len(lines) >= 2 {
		path = strings.TrimSpace(lines[1])
	}
	u := "ws://127.0.0.1:" + port + path
	dialer := websocket.Dialer{HandshakeTimeout: 2 * time.Second}
	conn, _, err := dialer.Dial(u, nil)
	if err != nil {
		return ""
	}
	conn.Close()
	return u
}

// embedBrowser 内置浏览器的运行状态
type embedBrowser struct {
	mu sync.Mutex

	running      bool
	epoch        int
	chromePath   string
	profileDir   string
	startedAt    time.Time
	lastError    string
	pageURL      string
	framesRecv   int64
	framesSent   int64
	lastFrame    time.Time
	cmd          *exec.Cmd
	cdp          *cdpClient
	session      *cdpSession
	pageTargetID string

	// 启动期崩溃自愈（闪退修复）：Chrome 启动即崩（实测 0x80000003 STATUS_BREAKPOINT，
	// Chrome 157 + 残留锁/崩溃报告器竞态，间歇性）或启动阶段失败时自动重拉，
	// 重试穷尽后保持后台服务存活（绝不"打开即退"闪退不留痕）
	everReady       bool      // 本轮是否成功到达"已启动"（区分用户关窗与启动崩溃）
	manualStop      bool      // 由管理页/代码显式调用 Stop() 停止（不应触发 autoExitOnBrowserClose 退出整个进程）
	lastExitCode    int       // Chrome 退出码（0=正常退出/用户关窗；非 0=崩溃）
	startupDeaths   int       // 启动期死亡累计（3 次穷尽）
	lastLaunchURL   string    // 重拉用
	lastLaunchStart time.Time // 防重拉风暴：两次重拉至少间隔 2s

	sessMu          sync.Mutex
	sessions        map[string]bool
	attachedTargets map[string]bool

	hudMu         sync.Mutex
	lastHUDJSON   string
	lastHUDPushAt time.Time
}

func (b *embedBrowser) attachExistingTargets(ep int) {
	b.mu.Lock()
	stale := b.epoch != ep || b.manualStop
	cdp := b.cdp
	mainTID := b.pageTargetID
	b.mu.Unlock()
	if stale || cdp == nil {
		return
	}
	res, err := cdp.call("", "Target.getTargets", nil, 10*time.Second)
	if err != nil {
		return
	}
	var out struct {
		TargetInfos []struct {
			TargetID string `json:"targetId"`
			Type     string `json:"type"`
		} `json:"targetInfos"`
	}
	if json.Unmarshal(res, &out) != nil {
		return
	}
	n := 0
	for _, t := range out.TargetInfos {
		if b.currentEpoch() != ep {
			return
		}
		if t.Type == "page" && t.TargetID == mainTID {
			continue
		}
		b.sessMu.Lock()
		already := b.attachedTargets != nil && b.attachedTargets[t.TargetID]
		b.sessMu.Unlock()
		if already {
			continue
		}
		if _, err := cdp.call("", "Target.attachToTarget", map[string]interface{}{
			"targetId": t.TargetID, "flatten": true,
		}, 5*time.Second); err == nil {
			b.sessMu.Lock()
			if b.attachedTargets == nil {
				b.attachedTargets = map[string]bool{}
			}
			b.attachedTargets[t.TargetID] = true
			b.sessMu.Unlock()
			n++
		}
	}
	if n > 0 {
		color.HiCyan("[内置浏览器] 补附着既有 Worker/子目标 %d 个", n)
	}
}

func (b *embedBrowser) addSession(id string) {
	b.sessMu.Lock()
	defer b.sessMu.Unlock()
	if b.sessions == nil {
		b.sessions = map[string]bool{}
	}
	b.sessions[id] = true
}

func (b *embedBrowser) removeSession(id string) {
	b.sessMu.Lock()
	defer b.sessMu.Unlock()
	delete(b.sessions, id)
}

func (b *embedBrowser) knownSession(id string) bool {
	b.sessMu.Lock()
	defer b.sessMu.Unlock()
	return b.sessions[id]
}

var embed = &embedBrowser{profileDir: embedProfileDir}

func (b *embedBrowser) Status() map[string]interface{} {
	b.mu.Lock()
	defer b.mu.Unlock()
	lastFrame := ""
	if !b.lastFrame.IsZero() {
		lastFrame = time.Since(b.lastFrame).Truncate(time.Second).String() + " 前"
	}
	uptime := ""
	if b.running {
		uptime = time.Since(b.startedAt).Truncate(time.Second).String()
	}
	lastStatus, lastDetail, lastReason := getLastDeliveryMeta()
	return map[string]interface{}{
		"running":              b.running,
		"chrome_path":          b.chromePath,
		"profile_dir":          b.profileDir,
		"uptime":               uptime,
		"last_error":           b.lastError,
		"page_url":             b.pageURL,
		"frames_recv":          b.framesRecv,
		"frames_sent":          b.framesSent,
		"frames_decrypted":     atomic.LoadInt64(&framesDecryptedTotal),
		"decisions":            decisionsComputedTotal.Load(),
		"last_action":          loadLastDecision(),
		"last_delivery_status": lastStatus,
		"last_delivery_detail": lastDetail,
		"last_decision_reason": lastReason,
		"last_frame":           lastFrame,
		"guidance_only":        guidanceOnlyMode,
		"passive_only":         true,
		"in_match":             inMatch(),
	}
}

func (b *embedBrowser) Launch(url string) error {
	b.mu.Lock()
	if b.running {
		b.mu.Unlock()
		return fmt.Errorf("内置浏览器已在运行")
	}
	chromePath := findBrowserExecutable()
	if chromePath == "" {
		b.mu.Unlock()
		return fmt.Errorf("未找到 Chrome 或 Edge，请先安装 Chrome")
	}
	b.chromePath = chromePath
	b.running = true
	b.epoch++
	b.startedAt = time.Now()
	b.lastError = ""
	b.everReady = false
	b.manualStop = false
	b.lastExitCode = -1
	if url == "" {
		url = embedMajsoulURL // main 以 Launch("") 启动；重拉需要真实 URL
	}
	b.lastLaunchURL = url
	b.mu.Unlock()

	go b.run(url)
	return nil
}

// currentEpoch 当前启动代际（重拉会 +1；旧 run() 的延迟失败据此刻意忽略）
func (b *embedBrowser) currentEpoch() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.epoch
}

// absHintDir 提示用户加白名单用的程序目录（绝对路径）
func absHintDir() string {
	if abs, err := filepath.Abs("."); err == nil {
		return abs
	}
	return "本程序所在目录"
}

// maybeStartupRetry 启动期失败/崩溃的自动重拉。返回 true 表示已安排重试
//（调用方不得退出进程）。重试前清理遗留 IPC/崩溃报告文件，并随次数升级
// Chrome 参数（--disable-crash-reporter/--disable-gpu）规避启动崩溃竞态。
//
// 已知无解场景（2026-11 实测定位）：火绒等安全软件的主动防御会拦截
//「非系统盘程序 → 启动带 --remote-debugging-port 的 Chrome」的进程链，
// 杀掉 Chrome 的 crashpad 处理进程 → Chrome 报 "crash server failed to
// launch, self-terminating" 自杀（退出码 0x80000003）。重试无法绕过，
// 唯一解是把本程序目录加入安全软件信任区。
func (b *embedBrowser) maybeStartupRetry(where string) bool {
	b.mu.Lock()
	if b.manualStop || b.startupDeaths >= 3 || b.lastLaunchURL == "" {
		b.mu.Unlock()
		return false
	}
	if time.Since(b.lastLaunchStart) < 2*time.Second && !b.lastLaunchStart.IsZero() {
		b.mu.Unlock()
		return false // 防重拉风暴
	}
	b.startupDeaths++
	n := b.startupDeaths
	ep := b.epoch
	b.lastLaunchStart = time.Now()
	url := b.lastLaunchURL
	b.mu.Unlock()

	color.HiYellow("[内置浏览器] %s：启动期失败（第 %d/3 次），%.0f 秒后自动重拉浏览器…", where, n, float64(2*n))
	go func() {
		time.Sleep(time.Duration(2*n) * time.Second)
		b.mu.Lock()
		aborted := b.manualStop || b.epoch != ep
		b.mu.Unlock()
		if aborted {
			return
		}
		// 清理残留：陈旧 DevTools 端口文件 + 崩溃报告器状态与 PMA 指标文件（taskkill 强杀后的常见残留，
		// 与 Chrome 157 启动期 STATUS_BREAKPOINT 竞态相关）
		_ = os.Remove(filepath.Join(embedProfileDir, "DevToolsActivePort"))
		_ = os.RemoveAll(filepath.Join(embedProfileDir, "Crashpad"))
		_ = os.Remove(filepath.Join(embedProfileDir, "CrashpadMetrics-active.pma"))
		_ = os.Remove(filepath.Join(embedProfileDir, "CrashpadMetrics.pma"))
		if err := b.Launch(url); err != nil {
			color.HiRed("[内置浏览器] 重拉失败：%v（后台服务保持运行，可在管理页重试）", err)
		}
	}()
	return true
}

func killCmd(cmd *exec.Cmd) {
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}

func (b *embedBrowser) Stop() {
	b.mu.Lock()
	b.manualStop = true
	b.epoch++
	b.running = false
	cmd := b.cmd
	cdp := b.cdp
	b.cmd, b.cdp, b.session = nil, nil, nil
	b.mu.Unlock()
	if cdp != nil {
		_, _ = cdp.call("", "Browser.close", nil, 3*time.Second)
		cdp.Close()
	}
	killCmd(cmd)
}

func (b *embedBrowser) fail(err error) {
	b.failEpoch(b.currentEpoch(), err)
}

func (b *embedBrowser) failEpoch(ep int, err error) {
	b.mu.Lock()
	if b.epoch != ep || b.manualStop {
		b.mu.Unlock()
		return
	}
	if b.running {
		b.running = false
		b.lastError = err.Error()
	}
	b.cmd, b.cdp, b.session = nil, nil, nil
	deaths := b.startupDeaths
	b.mu.Unlock()
	color.HiRed("[内置浏览器] %v", err)
	// 启动阶段失败（DevTools 超时/CDP 附着失败/导航失败）同样走自动重拉，
	// 不再让双击启动卡在"无浏览器"的静默状态
	if b.maybeStartupRetry(fmt.Sprintf("启动失败：%v", err)) {
		return
	}
	if autoExitOnBrowserClose && deaths >= 3 {
		color.HiRed("[内置浏览器] 多次启动失败，后台服务保持运行（管理页 https://127.0.0.1:%d/admin 可查看/重试），关闭本窗口即可退出", port)
		color.HiRed("[内置浏览器] 若反复出现「Chrome 启动即退出(0x80000003)」：火绒等安全软件会拦截本程序启动的调试端口 Chrome——请将 %s 整个目录加入安全软件信任区后重试", absHintDir())
	}
}

func (b *embedBrowser) markDead(reason string) {
	b.mu.Lock()
	was := b.running
	b.running = false
	manual := b.manualStop
	b.manualStop = false
	premature := was && !b.everReady // 从未就绪即死亡 = 启动崩溃，而非用户关窗
	crashedEarly := b.lastExitCode != 0 && b.lastExitCode != -1 &&
		!b.startedAt.IsZero() && time.Since(b.startedAt) < 90*time.Second
	b.cmd, b.cdp, b.session = nil, nil, nil
	if was {
		b.lastError = reason
	}
	b.mu.Unlock()
	b.sessMu.Lock()
	b.sessions = map[string]bool{}
	b.sessMu.Unlock()
	if was {
		color.HiYellow("[内置浏览器] 已停止：%s", reason)
		if manual {
			color.HiCyan("[生命周期] 浏览器已由管理端手动停止，后台服务保持运行（可在管理页重新启动）")
			return
		}
		// 启动期崩溃（从未就绪，或非正常退出码）：自动重拉，绝不"打开即退"闪退
		if autoExitOnBrowserClose && (premature || crashedEarly) {
			if b.maybeStartupRetry("浏览器启动期退出") {
				return
			}
			color.HiRed("[内置浏览器] 启动重试已穷尽，后台服务保持运行（管理页 https://127.0.0.1:%d/admin 可查看/重试），关闭本窗口即可退出", port)
			color.HiRed("[内置浏览器] 若反复出现「Chrome 启动即退出(0x80000003)」：火绒等安全软件会拦截本程序启动的调试端口 Chrome——请将 %s 整个目录加入安全软件信任区后重试", absHintDir())
			return
		}
		if autoExitOnBrowserClose {
			color.HiGreen("[生命周期] 浏览器窗口已关闭，正在清理引擎并退出后台服务...")
			gracefulShutdown(nil)
			os.Exit(0)
		}
	}
}

func (b *embedBrowser) markDeadEpoch(epoch int, reason string) {
	b.mu.Lock()
	stale := epoch != b.epoch
	b.mu.Unlock()
	if stale {
		return
	}
	b.markDead(reason)
}

func (b *embedBrowser) waitStopped(timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for {
		b.mu.Lock()
		r := b.running
		b.mu.Unlock()
		if !r {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func (b *embedBrowser) run(url string) {
	if url == "" {
		url = embedMajsoulURL
	}
	b.mu.Lock()
	myEpoch := b.epoch
	b.mu.Unlock()
	b.sessMu.Lock()
	b.sessions = map[string]bool{}
	b.attachedTargets = map[string]bool{}
	b.sessMu.Unlock()
	absProfile, _ := filepath.Abs(embedProfileDir)

	var wsURL string
	reusedInstance := false
	if u := probeProfileWS(absProfile); u != "" {
		wsURL = u
		reusedInstance = true
		color.HiYellow("[内置浏览器] 复用已运行的浏览器实例（不中断现有会话）")
	}

	var cmd *exec.Cmd
	if wsURL == "" {
		// 清理上一次退出可能遗留的 DevToolsActivePort，避免启动轮询误拨陈旧端口
		_ = os.Remove(filepath.Join(absProfile, "DevToolsActivePort"))
		args := []string{
			"--remote-debugging-port=0",
			"--user-data-dir=" + absProfile,
			"--no-first-run",
			"--no-default-browser-check",
			"--no-sandbox",
			"--test-type",
			"--disable-blink-features=AutomationControlled",
			"--disable-backgrounding-occluded-windows",
			"--disable-renderer-backgrounding",
			"--disable-background-timer-throttling",
			"--disable-features=CalculateNativeWinOcclusion",
			"--lang=zh-CN",
			"--window-size=1440,900",
			"--restore-last-session=false",
			"about:blank",
		}
		// 启动崩溃规避（重试时逐级加码）：崩溃报告器与 GPU 是 Chrome 启动期
		// STATUS_BREAKPOINT 的两个常见竞态源
		b.mu.Lock()
		deaths := b.startupDeaths
		chromePath := b.chromePath
		b.mu.Unlock()
		if deaths >= 1 {
			args = append(args[:len(args)-1], "--disable-crash-reporter", "about:blank")
		}
		if deaths >= 2 {
			args = append(args[:len(args)-1], "--disable-gpu", "about:blank")
		}
		cmd = exec.Command(chromePath, args...)
		stderr, err := cmd.StderrPipe()
		if err != nil {
			b.failEpoch(myEpoch, fmt.Errorf("启动失败: %w", err))
			return
		}
		if err := cmd.Start(); err != nil {
			b.failEpoch(myEpoch, fmt.Errorf("启动失败: %w", err))
			return
		}

		b.mu.Lock()
		if b.epoch != myEpoch {
			b.mu.Unlock()
			killCmd(cmd)
			return
		}
		b.cmd = cmd
		b.mu.Unlock()

		procDone := make(chan struct{})
		go func() {
			defer close(procDone)
			waitErr := cmd.Wait()
			code := -1
			if exitErr, ok := waitErr.(*exec.ExitError); ok {
				code = exitErr.ExitCode()
			} else if waitErr == nil {
				code = 0
			}
			// 诊断（闪退排查）：退出码 0 且立即退出 = 向同 profile 的已运行实例让位；
			// 非零 = Chrome 自身崩溃。落日志便于对账
			color.HiYellow("[内置浏览器] Chrome 进程退出（code=%d, err=%v）", code, waitErr)
			if code == 2147483651 || code == -2147483645 {
				color.HiRed("[内置浏览器] 检测到 STATUS_BREAKPOINT (0x80000003)：火绒等安全软件（HipsDaemon）会拦截非系统盘程序启动带 --remote-debugging-port 的 Chrome，请将 %s 加入安全软件信任区", absHintDir())
			}
			b.mu.Lock()
			if b.epoch == myEpoch {
				b.lastExitCode = code
			}
			b.mu.Unlock()
			b.markDeadEpoch(myEpoch, "浏览器进程退出")
		}()

		wsURLCh := make(chan string, 1)
		go func() {
			scanner := bufio.NewScanner(io.LimitReader(stderr, 1<<20))
			stderrLines := 0
			for scanner.Scan() {
				line := scanner.Text()
				if i := strings.Index(line, "DevTools listening on "); i >= 0 {
					u := strings.TrimSpace(line[i+len("DevTools listening on "):])
					select {
					case wsURLCh <- u:
					default:
					}
					continue // 继续回显后续 stderr（诊断用），不再 return
				}
				// 闪退排查：回显 Chrome stderr 前 12 行（ERROR/FATAL 优先级）
				if stderrLines < 12 {
					stderrLines++
					color.HiYellow("[浏览器stderr] %s", line)
				}
			}
			_, _ = io.Copy(io.Discard, stderr)
		}()
		deadline := time.NewTimer(20 * time.Second)
		pollTicker := time.NewTicker(500 * time.Millisecond)
	poll:
		for wsURL == "" {
			select {
			case u := <-wsURLCh:
				wsURL = u
			case <-procDone:
				break poll
			case <-pollTicker.C:
				if u := probeProfileWS(absProfile); u != "" {
					wsURL = u
				}
			case <-deadline.C:
				break poll
			}
		}
		deadline.Stop()
		pollTicker.Stop()
		if wsURL == "" {
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
			// 启动崩溃已被 markDead 捕获并安排重拉时，旧 run() 的 20s 超时是陈旧信号
			if b.currentEpoch() != myEpoch {
				return
			}
			b.failEpoch(myEpoch, fmt.Errorf("等待 DevTools 端口超时"))
			return
		}
		color.HiCyan("[内置浏览器] DevTools 就绪 %s（复用已运行实例=%v）", wsURL, reusedInstance)
	}

	if b.currentEpoch() != myEpoch {
		killCmd(cmd)
		return
	}

	cdp, err := dialCDP(wsURL)
	if err != nil {
		if cmd != nil && cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		b.failEpoch(myEpoch, err)
		return
	}
	b.mu.Lock()
	if b.epoch != myEpoch {
		b.mu.Unlock()
		cdp.Close()
		killCmd(cmd)
		return
	}
	b.cdp = cdp
	b.mu.Unlock()

	session, pageTargetID, err := cdp.attachPage(10 * time.Second)
	if err != nil {
		cdp.Close()
		killCmd(cmd)
		b.failEpoch(myEpoch, fmt.Errorf("附着页面失败: %w", err))
		return
	}
	b.mu.Lock()
	b.pageTargetID = pageTargetID
	b.session = session
	b.mu.Unlock()

	type wsFrameItem struct {
		connID string
		data   []byte
	}
	wsFrameCh := make(chan wsFrameItem, 1024)
	go func() {
		for {
			select {
			case <-cdp.closed:
				return
			case item := <-wsFrameCh:
				feedFrameToPipelineWithConn(item.connID, item.data)
			}
		}
	}()

	cdp.addListener(func(method, sessionID string, params json.RawMessage) {
		switch method {
		case "Network.webSocketFrameReceived", "Network.webSocketFrameSent":
			if !b.knownSession(sessionID) {
				return
			}
			var ev struct {
				RequestID string `json:"requestId"`
				Response  struct {
					Opcode      int    `json:"opcode"`
					PayloadData string `json:"payloadData"`
				} `json:"response"`
			}
			if err := json.Unmarshal(params, &ev); err != nil {
				return
			}
			b.countFrame(method == "Network.webSocketFrameSent")
			var data []byte
			if ev.Response.Opcode == 2 {
				data = base64Decode(ev.Response.PayloadData)
			} else {
				data = []byte(ev.Response.PayloadData)
			}
			if data != nil {
				select {
				case wsFrameCh <- wsFrameItem{connID: ev.RequestID, data: data}:
				case <-cdp.closed:
				default:
					color.HiYellow("[内置浏览器] WS 帧有序队列已满，丢弃 1 帧 (len=%d)", len(data))
				}
			}
		case "Target.attachedToTarget":
			var ev struct {
				SessionID  string `json:"sessionId"`
				TargetInfo struct {
					TargetID string `json:"targetId"`
					Type     string `json:"type"`
					URL      string `json:"url"`
				} `json:"targetInfo"`
			}
			if err := json.Unmarshal(params, &ev); err != nil || ev.SessionID == "" {
				return
			}
			if ev.TargetInfo.Type == "page" {
				b.mu.Lock()
				mainTID, mainSID := b.pageTargetID, ""
				if b.session != nil {
					mainSID = b.session.ID
				}
				b.mu.Unlock()
				if ev.TargetInfo.TargetID != mainTID || ev.SessionID != mainSID {
					// 不强杀用户手动打开的新标签页（如管理页 127.0.0.1 / localhost），仅解除附着防重复捕获
					go cdp.call("", "Target.detachFromTarget", map[string]interface{}{"sessionId": ev.SessionID}, 5*time.Second)
					return
				}
			}
			b.addSession(ev.SessionID)
			if ev.TargetInfo.TargetID != "" {
				b.sessMu.Lock()
				if b.attachedTargets == nil {
					b.attachedTargets = map[string]bool{}
				}
				b.attachedTargets[ev.TargetInfo.TargetID] = true
				b.sessMu.Unlock()
			}
			go func(sid string) {
				_, _ = cdp.call(sid, "Network.enable", nil, 5*time.Second)
			}(ev.SessionID)
		case "Target.detachedFromTarget":
			var ev struct {
				SessionID string `json:"sessionId"`
			}
			if err := json.Unmarshal(params, &ev); err == nil {
				b.removeSession(ev.SessionID)
			}
		}
	})

	if _, err := session.Call("Page.enable", nil, 10*time.Second); err != nil {
		cdp.Close()
		killCmd(cmd)
		b.failEpoch(myEpoch, fmt.Errorf("Page.enable 失败: %w", err))
		return
	}
	if _, err := session.Call("Network.enable", nil, 10*time.Second); err != nil {
		cdp.Close()
		killCmd(cmd)
		b.failEpoch(myEpoch, fmt.Errorf("Network.enable 失败: %w", err))
		return
	}
	assertPageActive(session)

	_, _ = session.Call("Target.setAutoAttach", map[string]interface{}{
		"autoAttach":             true,
		"waitForDebuggerOnStart": false,
		"flatten":                true,
	}, 5*time.Second)

	go func() {
		time.Sleep(6 * time.Second)
		b.attachExistingTargets(myEpoch)
	}()
	b.addSession(session.ID)
	_, _ = session.Call("Debugger.setSkipAllPauses", map[string]interface{}{"skip": true}, 5*time.Second)

	if _, err := session.Call("Page.addScriptToEvaluateOnNewDocument", map[string]interface{}{
		"source": embedBotJS,
	}, 5*time.Second); err != nil {
		cdp.Close()
		killCmd(cmd)
		b.failEpoch(myEpoch, fmt.Errorf("注入脚本失败: %w", err))
		return
	}
	curHref := ""
	if reusedInstance {
		curHref = session.Evaluate("location.href")
	}
	// v3.39-3：复用已运行的浏览器实例时也强制刷新页面重建全部 WebSocket——
	// 注入前已建立的连接对 CDP 帧事件不可见（Network.enable 只覆盖之后新建的
	// 连接；实测「浏览器开了但注入失效」即机器人对旧连接完全失聪）。刷新代价
	// 约 5 秒；对局中刷新由断线重连重建（快照/动作重放）安全接管。
	if curHref != "" && (strings.Contains(curHref, "maj-soul") || strings.Contains(curHref, "mahjongsoul")) {
		url = curHref // 停留的雀魂子页面原址刷新
	}
	if err := session.Navigate(url); err != nil {
		cdp.Close()
		killCmd(cmd)
		b.failEpoch(myEpoch, fmt.Errorf("导航失败: %w", err))
		return
	}

	b.mu.Lock()
	b.cdp = cdp
	b.session = session
	b.pageURL = url
	b.everReady = true
	b.startupDeaths = 0 // 本轮成功就绪：重试计数与参数加码复位
	chromePathUsed := b.chromePath
	b.mu.Unlock()

	modeName := "💡 实时对局指导模式"
	color.HiGreen("[内置浏览器] 已启动 %s", chromePathUsed)
	color.HiGreen("[内置浏览器] 已打开 %s | 当前模式: %s", url, modeName)

	go b.actionPusher(cdp)
	go b.statsFeeder(cdp)
	go b.freezeGuard(cdp)

	<-cdp.closed
	b.markDeadEpoch(myEpoch, "CDP 连接断开")
}

func (b *embedBrowser) countFrame(sent bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if sent {
		b.framesSent++
	} else {
		b.framesRecv++
	}
	b.lastFrame = time.Now()
}

func (b *embedBrowser) currentSession() *cdpSession {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.running {
		return nil
	}
	return b.session
}

func (b *embedBrowser) isRunning() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.running
}

// actionPusher 纯指导模式下仅消费推荐决策并刷新 HUD 展示，绝不自动发包或挂载任何执行看门狗。
func (b *embedBrowser) actionPusher(cdp *cdpClient) {
	for {
		select {
		case <-cdp.closed:
			return
		case action := <-h.autoActionChan:
			select {
			case <-cdp.closed:
				return
			default:
			}
			if action == nil || action.ActionType == "none" {
				continue
			}
			action = pickCurrentAction(action, h.autoActionChan)
			if action == nil {
				continue
			}
			storeLastDecision(action, "guide")
			go b.pushHUDNow()

			if b.currentSession() == nil {
				continue
			}
			color.HiCyan("[辅助指导] 推荐动作: %s %s（纯指导模式，请手动操作）",
				action.ActionType, tileCodeToZH(action.Tile))
		}
	}
}

// ─── 模式状态控制 ───

const guidanceOnlyMode = true

var botPausedGo atomic.Bool

func init() {
	botPausedGo.Store(true)
}

func isBotPaused() bool {
	return true
}

func setBotPausedManually(v bool) {
	rtCfg.mu.Lock()
	rtCfg.BotPaused = true
	rtCfg.mu.Unlock()
	botPausedGo.Store(true)
	if err := gameConf.setPersistedBotPaused(true); err != nil {
		color.HiYellow("[配置] 模式状态落盘失败（仅本次会话生效）: %v", err)
	}
}

func applyPersistedPause() {
	rtCfg.mu.Lock()
	rtCfg.BotPaused = true
	rtCfg.mu.Unlock()
	botPausedGo.Store(true)
	color.HiCyan("[模式] 实时对局指导模式已就绪")
}

func setBotPausedAuto(v bool) {
	botPausedGo.Store(true)
}

func assertPageActive(s *cdpSession) {
	_, _ = s.Call("Emulation.setFocusEmulationEnabled", map[string]interface{}{"enabled": true}, 5*time.Second)
	_, _ = s.Call("Page.setWebLifecycleState", map[string]interface{}{"state": "active"}, 5*time.Second)
}

func (b *embedBrowser) freezeGuard(cdp *cdpClient) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-cdp.closed:
			return
		case <-ticker.C:
			s := b.currentSession()
			if s == nil {
				return
			}
			if strings.TrimSpace(s.Evaluate("document.visibilityState")) == "hidden" {
				assertPageActive(s)
			}
		}
	}
}

// panelDoingNext 悬浮面板顶部状态文案
func panelDoingNext() (doing, next string) {
	if inMatch() {
		if gameSyncRecent() {
			return "💡 断线重连：盘面已重建 — 实时指导中", "根据推荐与候选表参考出牌；Alt+Q 折叠面板，Alt+H 查看战绩"
		}
		return "💡 对局分析中 — 实时提供何切/鸣牌/防守建议", "根据推荐与候选表参考出牌；Alt+Q 折叠面板，Alt+H 查看战绩"
	}
	return "💡 等待进入对局 — 在游戏内选择场次开局", "进入对局后将自动实时展示牌效、何切与防守安牌"
}

// buildPanelPayload 构造推送给页面悬浮窗的完整数据包（含实时 HUD 建议与统计）
func (b *embedBrowser) buildPanelPayload() map[string]interface{} {
	b.mu.Lock()
	framesRecv := b.framesRecv
	lastFrame := b.lastFrame
	b.mu.Unlock()
	healthy := !lastFrame.IsZero() && time.Since(lastFrame) < 60*time.Second

	sr := globalStats.ToResponse()
	doing, nextStep := panelDoingNext()
	hud := getLatestHUD()
	sub, matchLed, roundLed, lastRoundBan := getLedgerSnapshot()
	lastDelivStatus, lastDelivDetail, lastDecReason := getLastDeliveryMeta()

	return map[string]interface{}{
		"gold_delta":           sr.GoldDelta,
		"score_delta":          sr.ScoreDelta,
		"grading_delta":        sr.GradingDelta,
		"friendship_gained":    sr.FriendshipGained,
		"games_played":         sr.GamesPlayed,
		"rounds_played":        sr.RoundsPlayed,
		"win_rate":             sr.WinRate,
		"running_time":         sr.RunningTime,
		"frames_recv":          framesRecv,
		"frames_dec":           atomic.LoadInt64(&framesDecryptedTotal),
		"decisions":            decisionsComputedTotal.Load(),
		"last_action":          loadLastDecision(),
		"last_delivery_status": lastDelivStatus,
		"last_delivery_detail": lastDelivDetail,
		"last_decision_reason": lastDecReason,
		"healthy":              healthy,
		"guidance_only":        guidanceOnlyMode,
		"passive_only":         true,
		"bot_paused":           true,
		"in_match":             inMatch(),
		"doing":                doing,
		"next":                 nextStep,
		"subtotal":             sub,
		"match_ledger":         matchLed,
		"round_ledger":         roundLed,
		"last_round_banner":    lastRoundBan,
		"hud":                  hud,
	}
}

// pushHUDNow 立即把最新 HUD 与状态推送到内置浏览器页面
func (b *embedBrowser) pushHUDNow() {
	b.pushHUD(true)
}

func (b *embedBrowser) pushHUD(force bool) {
	b.hudMu.Lock()
	defer b.hudMu.Unlock()
	s := b.currentSession()
	if s == nil {
		return
	}
	payload := b.buildPanelPayload()
	statsJSON, err := json.Marshal(payload)
	if err != nil {
		return
	}
	raw := string(statsJSON)
	now := time.Now()
	if !force && raw == b.lastHUDJSON && now.Sub(b.lastHUDPushAt) < 5*time.Second {
		return
	}
	b.lastHUDJSON = raw
	b.lastHUDPushAt = now
	s.Evaluate(fmt.Sprintf("window.__qhStats && window.__qhStats(%s)", statsJSON))
}

// statsFeeder 250ms 极速轮询面板控制命令，每 1s 检查并在变化时同步面板状态（空转每 5s 心跳）
func (b *embedBrowser) statsFeeder(cdp *cdpClient) {
	cmdTicker := time.NewTicker(250 * time.Millisecond)
	defer cmdTicker.Stop()
	ticks := 0
	for {
		select {
		case <-cdp.closed:
			return
		case <-cmdTicker.C:
			s := b.currentSession()
			if s == nil {
				return
			}
			drainPanelCommands(s)
			ticks++
			if ticks%4 == 0 {
				b.pushHUD(false)
			}
		}
	}
}

func drainPanelCommands(s *cdpSession) {
	ret := s.Evaluate("(function(){var q=window.__qhCmdQueue;return q&&q.length?JSON.stringify(q.splice(0)):''})()")
	ret = strings.TrimSpace(ret)
	if ret == "" {
		return
	}
	var cmds []struct {
		C string `json:"c"`
	}
	if err := json.Unmarshal([]byte(ret), &cmds); err != nil {
		return
	}
	for _, c := range cmds {
		switch c.C {
		case "reset_subtotal":
			resetSubtotalStats()
			color.HiCyan("[面板控制] 🧹 已清零本次小计统计")
			embed.pushHUDNow()
		case "clear_history":
			resetGlobalStats()
			clearAllLedgerHistory()
			clearDecisionsHistory()
			clearAlerts()
			color.HiCyan("[面板控制] 🗑️ 已清空全部战绩统计、账本记录、决策历史与告警")
			embed.pushHUDNow()
		default:
			color.HiYellow("[面板控制] 忽略未知指令: %s", c.C)
		}
	}
}

var diagCounter int64

var frameDedupe struct {
	mu   sync.Mutex
	seen map[string]int64
}

func frameDuplicate(connID string, payload []byte) bool {
	sum := md5.Sum(payload)
	h := connID + ":" + hex.EncodeToString(sum[:])
	now := time.Now().UnixMilli()
	frameDedupe.mu.Lock()
	defer frameDedupe.mu.Unlock()
	if frameDedupe.seen == nil {
		frameDedupe.seen = make(map[string]int64, 256)
	}
	if t, ok := frameDedupe.seen[h]; ok && now-t < 2000 {
		return true
	}
	frameDedupe.seen[h] = now
	if len(frameDedupe.seen) > 512 {
		for k, ts := range frameDedupe.seen {
			if now-ts > 5000 {
				delete(frameDedupe.seen, k)
			}
		}
	}
	return false
}

func feedFrameToPipeline(payload []byte) {
	feedFrameToPipelineWithConn("", payload)
}

func feedFrameToPipelineWithConn(connID string, payload []byte) {
	defer func() {
		if r := recover(); r != nil {
			fmt.Println("[内置浏览器] feedFrame panic:", r)
		}
	}()

	if len(payload) < 1 {
		return
	}
	if frameDuplicate(connID, payload) {
		return
	}
	t := payload[0]
	if t != 1 && t != 2 && t != 3 {
		return
	}

	jsonBytes, name, err := decodeMajsoulFrameWithConn(connID, payload)
	if err != nil {
		markGameFrame(name)
		if strings.Contains(name, "Action") || strings.Contains(name, "FastTest") {
			atomic.AddInt64(&framesDecryptFailedTotal, 1)
		}
		fmt.Printf("[内置浏览器] 帧解码失败: %v (len=%d type=%d)\n", err, len(payload), t)
		return
	}
	if jsonBytes == nil {
		return
	}
	markGameFrame(name)

	switch name {
	case "lq.FastTest.inputOperation", "lq.FastTest.inputChiPengGang":
		go embed.pushHUDNow()
		return
	case "lq.ActionHule", "lq.ActionLiuJu", "lq.ActionNoTile":
		{
			snap := getRoundSnapshot()
			seat := currentAnalysisSeat()
			won := extractAndRecordRoundOutcome(name, jsonBytes, seat, snap.RoundNumber, snap.BenNumber, time.Now())
			globalStats.RecordRoundResult(0, won)
			go embed.pushHUDNow()
		}
	case "lq.NotifyGameEndResult", "lq.NotifyGameTerminate", "lq.FastTest.terminateGame":
		atomic.StoreInt64(&lastGameEndAt, time.Now().UnixMilli())
		atomic.StoreInt64(&lastGameFrameAt, 0)
		resetHUDOnGameEnd()
		go embed.pushHUDNow()
	}

	if isEventPayload(jsonBytes) {
		handleBrowserEvent(jsonBytes)
		return
	}

	switch name {
	case "lq.ActionDealTile", "lq.ActionDiscardTile", "lq.ActionChiPengGang", "lq.ActionAnGangAddGang",
		"lq.ActionBaBei", "lq.ActionNewRound", "lq.FastTest.authGame", "lq.FastTest.syncGame", "lq.FastTest.enterGame":
		select {
		case h.majsoulMessageQueue <- jsonBytes:
		case <-time.After(2 * time.Second):
			color.HiYellow("[内置浏览器] 分析队列已满，关键帧 %s 等待 2 秒后丢弃", name)
		}
	default:
		select {
		case h.majsoulMessageQueue <- jsonBytes:
		default:
		}
	}
}

// ─── HTTP handlers（内置浏览器控制） ─────────────────────────────────────────

func (h *mjHandler) browserLaunch(c echo.Context) error {
	body := struct {
		URL string `json:"url"`
	}{}
	_ = c.Bind(&body)
	targetURL := strings.TrimSpace(body.URL)
	if targetURL != "" {
		u, err := url.Parse(targetURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
			return c.JSON(http.StatusBadRequest, map[string]interface{}{
				"status": "error",
				"error":  "invalid url scheme: only http/https allowed",
			})
		}
	}
	if err := embed.Launch(targetURL); err != nil {
		return c.JSON(http.StatusConflict, map[string]interface{}{
			"status": "error",
			"error":  err.Error(),
		})
	}
	return c.JSON(http.StatusOK, map[string]interface{}{"status": "ok"})
}

func (h *mjHandler) browserStop(c echo.Context) error {
	embed.Stop()
	return c.JSON(http.StatusOK, map[string]interface{}{"status": "ok"})
}

func (h *mjHandler) browserStatus(c echo.Context) error {
	return c.JSON(http.StatusOK, embed.Status())
}
