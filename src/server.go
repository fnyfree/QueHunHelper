package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io/ioutil"
	stdLog "log"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	rdebug "runtime/debug"

	"github.com/fnyfree/QueHunHelper/util/debug"
	"github.com/fatih/color"
	"github.com/labstack/echo/v4"
	"github.com/labstack/echo/v4/middleware"
	"github.com/labstack/gommon/log"
)

const defaultPort = 12121

func newLogFilePath() (filePath string, err error) {
	const logDir = "log"
	if err = os.MkdirAll(logDir, os.ModePerm); err != nil {
		return
	}
	fileName := fmt.Sprintf("gamedata-%s.log", time.Now().Format("20060102-150405"))
	filePath = filepath.Join(logDir, fileName)
	return filepath.Abs(filePath)
}

type mjHandler struct {
	log echo.Logger

	majsoulMessageQueue chan []byte
	majsoulRoundData    *majsoulRoundData

	autoActionChan chan *AutoAction

	majsoulRecordMap map[string]*majsoulRecordBaseInfo
}

func (h *mjHandler) logError(err error) {
	fmt.Fprintln(os.Stderr, err)
	if h.log != nil {
		h.log.Error(err)
	}
}

func (h *mjHandler) index(c echo.Context) error {
	return c.String(http.StatusOK, "ok")
}

func (h *mjHandler) analysisMajsoul(c echo.Context) error {
	data, err := ioutil.ReadAll(c.Request().Body)
	if err != nil {
		h.logError(err)
		return c.String(http.StatusBadRequest, err.Error())
	}

	if strings.Contains(c.Request().Header.Get("Content-Type"), "x-majsoul-b64") {
		decoded, decErr := base64.StdEncoding.DecodeString(strings.TrimSpace(string(data)))
		if decErr != nil {
			return c.JSON(http.StatusOK, noAction)
		}
		data = decoded
	}

	if isLikelyBinaryMajsoulFrame(data) {
		jsonBytes, name, decErr := decodeMajsoulFrame(data)
		if decErr != nil {
			return c.JSON(http.StatusOK, noAction)
		}
		if jsonBytes == nil {
			return c.JSON(http.StatusOK, noAction)
		}
		if debugMode.Load() {
			fmt.Printf("[proto_bridge] %s → %d bytes JSON\n", name, len(jsonBytes))
		}
		data = jsonBytes
	}

	if isEventPayload(data) {
		handleBrowserEvent(data)
		return c.JSON(http.StatusOK, noAction)
	}

	if embed.isRunning() {
		return c.JSON(http.StatusOK, noAction)
	}

	select {
	case h.majsoulMessageQueue <- data:
	case <-time.After(2 * time.Second):
		color.HiYellow("[HTTP] 分析队列已满，帧等待 2 秒后丢弃")
	}

	select {
	case <-h.autoActionChan:
		return c.JSON(http.StatusOK, noAction)
	case <-time.After(3 * time.Second):
		return c.JSON(http.StatusOK, noAction)
	}
}

func (h *mjHandler) getStats(c echo.Context) error {
	return c.JSON(http.StatusOK, globalStats.ToResponse())
}

func (h *mjHandler) runAnalysisMajsoulMessageTask() {
	for msg := range h.majsoulMessageQueue {
		func() {
			if !strictPanicMode.Load() {
				defer func() {
					if err := recover(); err != nil {
						fmt.Println("内部错误：", err)
						// 栈回溯（前 2KB）：15 张类污染的调用路径一锤定音
						if st := rdebug.Stack(); len(st) > 0 {
							fmt.Println(string(st[:min(2048, len(st))]))
						}
						// 看门狗：连续 panic 多为手牌/状态异常的表现形态，与漂移
						// 共用同一自愈通道（连续 3 次触发 syncGame 权威重建）
						noteConsumerPanic(err)
					}
				}()
			}

			d := &majsoulMessage{}
			if err := json.Unmarshal(msg, d); err != nil {
				h.logError(err)
				return
			}

			originJSON := scrubTokens(string(msg))
			if h.log != nil && debug.Lo == 0 {
				h.log.Info(originJSON)
			} else {
				if len(originJSON) > 500 {
					originJSON = originJSON[:500]
				}
				fmt.Println(originJSON)
			}

			switch {
			case len(d.Friends) > 0:
				fmt.Println(d.Friends)
			case d.GameRestore != nil:
				// 重建优先级：快照（客户端重连/进局）→ 动作历史重放
				//（主动 syncGame 自愈的响应只有 actions 没有 snapshot）
				restored := false
				if d.GameRestore.Snapshot != nil {
					restored = h.rebuildFromGameRestore(d.GameRestore)
				}
				if !restored {
					restored = h.replayRestoreFromActions(d.GameRestore)
				}
				if restored {
					decisionEpoch.Add(1)
					resetSelfLearnTurnBuffer()
					updateHUDFromRound(h.majsoulRoundData, noAction)
				} else {
					color.HiYellow("[重连] game_restore 无快照且动作历史为空，跳过重建")
				}
				select {
				case h.autoActionChan <- noAction:
				default:
				}
			case len(d.RecordBaseInfoList) > 0:
				for _, record := range d.RecordBaseInfoList {
					h.majsoulRecordMap[record.UUID] = record
				}
				color.HiGreen("收到 %2d 个雀魂牌谱（已收集 %d 个）", len(d.RecordBaseInfoList), len(h.majsoulRecordMap))
			default:
				h.majsoulRoundData.msg = d
				if h.majsoulRoundData.IsGameEnd() {
					h.majsoulRoundData.HandleGameEnd()
					setCurrentRoomModeID(0)
					decisionEpoch.Add(1)
					resetSelfLearnTurnBuffer()
					atomic.StoreInt64(&lastGameFrameAt, 0)
					if h.majsoulRoundData.roundData != nil {
						h.majsoulRoundData.roundData.newGame()
					}
					resetHUDOnGameEnd()
					go embed.pushHUDNow()
					select {
					case h.autoActionChan <- noAction:
					default:
					}
					return
				}
				if h.majsoulRoundData.IsFriendshipChange() {
					h.majsoulRoundData.HandleFriendshipChange()
				}
				if key := matchNewRoundKey(d); key != "" && roundIdentities.seenOrRecord(key) {
					ben := 0
					if d.Ben != nil {
						ben = *d.Ben
					}
					color.HiYellow("[局身份] NewRound(chang=%d,ju=%d,ben=%d) 疑重连回灌重放，跳过分析（累计丢弃 %d 次）",
						*d.Chang, *d.Ju, ben, roundIdentities.dropCount())
					select {
					case h.autoActionChan <- noAction:
					default:
					}
					return
				}

				h._analysisMajsoulRoundData(d, originJSON)
				isDealTile := d != nil && d.Seat != nil && d.LeftTileCount != nil
				isTurnProgress := h.majsoulRoundData.IsInit() ||
					h.majsoulRoundData.IsSelfDraw() ||
					isDealTile ||
					h.majsoulRoundData.IsDiscard() ||
					h.majsoulRoundData.IsOpen() ||
					h.majsoulRoundData.IsNukiDora()
				isRoundAction := isTurnProgress || h.majsoulRoundData.IsNewDora()
				if h.majsoulRoundData.IsInit() {
					decisionEpoch.Add(1)
					if h.majsoulRoundData.msg != nil && h.majsoulRoundData.msg.SeatList == nil {
						resetSelfLearnTurnBuffer()
					}
				}

				var action *AutoAction = noAction
				if h.majsoulRoundData.gameMode == gameModeMatch {
					action = calcAutoAction(h.majsoulRoundData)
				}
				if h.majsoulRoundData.IsRoundWin() {
					snap := getRoundSnapshot()
					onRoundOutcomeSelfLearn("lq.ActionHule", msg, h.majsoulRoundData.selfSeat, snap.RoundNumber, snap.BenNumber)
				} else if h.majsoulRoundData.IsRyuukyoku() {
					snap := getRoundSnapshot()
					eventName := "lq.ActionNoTile"
					if d.Liujumanguan == nil && len(d.NoTilePlayers) == 0 {
						eventName = "lq.ActionLiuJu"
					}
					onRoundOutcomeSelfLearn(eventName, msg, h.majsoulRoundData.selfSeat, snap.RoundNumber, snap.BenNumber)
				}
				if action.ActionType != "none" {
					snap := getRoundSnapshot()
					recordDecisionComputed(action, snap.RoundNumber+1, snap.BenNumber)
				}

				if isRoundAction {
					updateHUDFromRound(h.majsoulRoundData, action)
				}

				select {
				case h.autoActionChan <- action:
				case <-time.After(5 * time.Second):
					color.HiYellow("[决策通道] 5 秒无消费者，丢弃决策: %s %s", action.ActionType, action.Tile)
				}
				return
			}
			select {
			case h.autoActionChan <- noAction:
			default:
			}
		}()
	}
}

func (h *mjHandler) _analysisMajsoulRoundData(data *majsoulMessage, originJSON string) {
	h.majsoulRoundData.msg = data
	h.majsoulRoundData.originJSON = originJSON
	if err := h.majsoulRoundData.analysis(); err != nil {
		h.logError(err)
	}
}

// restoreFromRecentLog 当服务在对局中途热重启时，从最近活跃的 gamedata 日志中无缝恢复本局手牌、副露与牌河状态
func (h *mjHandler) restoreFromRecentLog(excludePath string) {
	entries, err := os.ReadDir("log")
	if err != nil {
		return
	}
	type logCand struct {
		path string
		mod  time.Time
	}
	var cands []logCand
	absExclude, _ := filepath.Abs(excludePath)
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasPrefix(name, "gamedata-") || strings.HasPrefix(name, "gamedata-console-") || !strings.HasSuffix(name, ".log") {
			continue
		}
		p := filepath.Join("log", name)
		absP, _ := filepath.Abs(p)
		if absP == absExclude {
			continue
		}
		info, err := e.Info()
		if err != nil || info.Size() < 400 || time.Since(info.ModTime()) > 10*time.Minute {
			continue
		}
		cands = append(cands, logCand{path: p, mod: info.ModTime()})
	}
	if len(cands) == 0 {
		return
	}
	sort.Slice(cands, func(i, j int) bool { return cands[i].mod.After(cands[j].mod) })

	var msgs []string
	lastSeatIdx := -1
	lastNewRoundIdx := -1
	for _, cand := range cands {
		raw, err := os.ReadFile(cand.path)
		if err != nil {
			continue
		}
		lines := strings.Split(string(raw), "\n")
		var curMsgs []string
		var lastTime time.Time
		curSeatIdx := -1
		curNewRoundIdx := -1

		for _, line := range lines {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			var entry struct {
				Time    string `json:"time"`
				Message string `json:"message"`
			}
			if json.Unmarshal([]byte(line), &entry) != nil || entry.Message == "" || !strings.HasPrefix(entry.Message, "{") {
				continue
			}
			if ts, err := time.Parse(time.RFC3339Nano, entry.Time); err == nil {
				lastTime = ts
			}
			idx := len(curMsgs)
			curMsgs = append(curMsgs, entry.Message)
			var m majsoulMessage
			if json.Unmarshal([]byte(entry.Message), &m) == nil {
				if len(m.SeatList) >= 3 {
					curSeatIdx = idx
				}
				if m.Chang != nil && m.Ju != nil && m.Tiles != nil {
					curNewRoundIdx = idx
				}
				dTmp := &majsoulRoundData{msg: &m}
				dTmp.roundData = h.majsoulRoundData.roundData
				isRoundEnd := len(m.Hules) > 0 ||
					strings.Contains(entry.Message, `"old_scores":`) ||
					strings.Contains(entry.Message, `"liujumanguan":`) ||
					strings.Contains(entry.Message, `"allplayertiles":`)
				if isRoundEnd || dTmp.IsGameEnd() {
					curNewRoundIdx = -1
				}
			}
		}
		if curNewRoundIdx >= 0 && (lastTime.IsZero() || time.Since(lastTime) <= 3*time.Minute) {
			msgs = curMsgs
			lastSeatIdx = curSeatIdx
			lastNewRoundIdx = curNewRoundIdx
			break
		}
	}
	if lastNewRoundIdx < 0 {
		return
	}

	prevSkip := h.majsoulRoundData.skipOutput
	h.majsoulRoundData.skipOutput = true
	defer func() { h.majsoulRoundData.skipOutput = prevSkip }()

	if lastSeatIdx >= 0 && lastSeatIdx < lastNewRoundIdx {
		var sm majsoulMessage
		if json.Unmarshal([]byte(msgs[lastSeatIdx]), &sm) == nil {
			h._analysisMajsoulRoundData(&sm, msgs[lastSeatIdx])
		}
	}
	riverResetRound()
	for i := lastNewRoundIdx; i < len(msgs); i++ {
		var m majsoulMessage
		if json.Unmarshal([]byte(msgs[i]), &m) == nil {
			if key := matchNewRoundKey(&m); key != "" {
				roundIdentities.seenOrRecord(key)
			}
			h._analysisMajsoulRoundData(&m, msgs[i])
			if m.Seat != nil && m.Tile != "" && m.Moqie != nil {
				isLiqi := (m.IsLiqi != nil && *m.IsLiqi) || (m.IsWliqi != nil && *m.IsWliqi)
				riverFeed(*m.Seat, m.Tile, isLiqi)
			}
		}
	}
	handCount := 0
	for _, c := range h.majsoulRoundData.counts {
		handCount += c
	}
	atomic.StoreInt64(&lastGameFrameAt, time.Now().UnixMilli())
	updateHUDFromRound(h.majsoulRoundData, noAction)
	color.HiGreen("[状态自愈] 已从最近日志无缝恢复在途对局状态（手牌 %d 张，座位 %d）",
		handCount, h.majsoulRoundData.selfSeat)
}

var h *mjHandler

var (
	ephemeralAdminTokenOnce sync.Once
	ephemeralAdminToken     string
)

func effectiveAdminToken() string {
	if tok := strings.TrimSpace(gameConf.getAdminToken()); tok != "" {
		return tok
	}
	if gameConf.getListenAll() {
		ephemeralAdminTokenOnce.Do(func() {
			buf := make([]byte, 16)
			if _, err := rand.Read(buf); err == nil {
				ephemeralAdminToken = hex.EncodeToString(buf)
			} else {
				panic(fmt.Sprintf("crypto/rand.Read failed while generating admin token: %v", err))
			}
			color.HiYellow("[安全] listen_all=true 且未配置 admin_token，已自动生成本次会话访问令牌: %s", ephemeralAdminToken)
			color.HiYellow("[安全] 访问管理页或接口请携带 ?token=%s 或 Header X-Admin-Token", ephemeralAdminToken)
		})
		return ephemeralAdminToken
	}
	return ""
}

func listenForService(listenPort int) (net.Listener, int, int, error) {
	if listenPort <= 0 {
		listenPort = defaultPort
	}
	host := "127.0.0.1"
	if gameConf.getListenAll() {
		host = ""
	}
	ln, actualPort, err := bindServerListener(host, listenPort)
	if err != nil {
		var opErr *net.OpError
		if errors.As(err, &opErr) && opErr.Op == "listen" {
			var syscallErr *os.SyscallError
			if errors.As(opErr.Err, &syscallErr) && syscallErr.Syscall == "bind" {
				color.HiRed(net.JoinHostPort(host, strconv.Itoa(listenPort)) + " 端口已被占用，程序无法启动（是否已经开启了本程序？）")
			}
		}
		return nil, listenPort, 0, err
	}
	port = actualPort
	return ln, listenPort, actualPort, nil
}

func runServer(ln net.Listener) (err error) {
	e := echo.New()

	e.HideBanner = true
	e.HidePort = true
	e.StdLogger = stdLog.New(ioutil.Discard, "", 0)
	e.Logger.SetLevel(log.INFO)

	filePath, err := newLogFilePath()
	if err != nil {
		return
	}
	logFile, err := os.OpenFile(filePath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer logFile.Close()
	setActiveGameLogPath(filePath)
	e.Logger.SetOutput(logFile)

	e.Logger.Info("============================================================================================")
	e.Logger.Info("服务启动")

	h = &mjHandler{
		log:                 e.Logger,
		majsoulMessageQueue: make(chan []byte, 512),
		majsoulRoundData:    &majsoulRoundData{selfSeat: -1},
		autoActionChan:      make(chan *AutoAction, 16),
		majsoulRecordMap:    map[string]*majsoulRecordBaseInfo{},
	}
	h.majsoulRoundData.roundData = newGame(h.majsoulRoundData)
	backfillLedgerFromRecentLogs()
	h.restoreFromRecentLog(filePath)

	go h.runAnalysisMajsoulMessageTask()

	// 若 listen_all=true 且未配置 admin_token，启动时即生成并打印一次性访问令牌
	_ = effectiveAdminToken()
	e.Use(func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			if tok := effectiveAdminToken(); tok != "" {
				if !tokenMatch(c.QueryParam("token"), tok) &&
					!tokenMatch(c.Request().Header.Get("X-Admin-Token"), tok) {
					return c.JSON(http.StatusForbidden, map[string]string{"error": "invalid or missing token"})
				}
			}
			return next(c)
		}
	})
	e.Use(func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			if c.Request().Body != nil {
				c.Request().Body = http.MaxBytesReader(c.Response(), c.Request().Body, 4<<20)
			}
			return next(c)
		}
	})
	e.Use(func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			if !originAllowed(c.Request()) {
				return c.JSON(http.StatusForbidden, map[string]string{"error": "cross-origin request rejected"})
			}
			return next(c)
		}
	})

	enforceLogBudget("log", 14*24*time.Hour, 30)
	scrubSensitiveOnDisk()

	go liqiCheckLoop()
	go cryptoHealthLoop()
	go dailyReportLoop()

	e.Use(middleware.Recover())
	e.GET("/", h.index)
	e.GET("/stats", h.getStats)
	e.GET("/hud", h.getHUD)
	e.GET("/admin", h.adminPage)
	e.GET("/admin/config", h.adminGetConfig)
	e.POST("/admin/config", h.adminSetConfig)
	e.GET("/admin/logs", h.adminGetLogs)
	e.GET("/admin/history", h.adminGetHistory)
	e.POST("/admin/clear", h.adminClearHistory)
	e.GET("/admin/ledger", h.adminGetLedger)
	e.GET("/admin/decisions", h.adminGetDecisions)
	e.GET("/admin/decisions/summary", h.adminGetDecisionsSummary)
	e.GET("/admin/meldstats", h.adminMeldStats)
	e.GET("/admin/engines", h.adminGetEngines)
	e.GET("/admin/learn", h.adminGetLearnStatus)
	e.POST("/admin/learn", h.adminLearnAction)
	e.GET("/browser/status", h.browserStatus)
	e.POST("/browser/launch", h.browserLaunch)
	e.POST("/browser/stop", h.browserStop)
	e.GET("/guidance/status", h.guidanceStatus)
	e.GET("/alerts", h.alertsList)
	e.POST("/majsoul", h.analysisMajsoul)
	e.POST("/", h.analysisMajsoul)
	go func() {
		if isSelfLearnEnabled() {
			if _, n, err := trainFromGamedataLogs("log"); err == nil && n > 0 {
				color.HiCyan("[自学习] 已从历史对局日志增量学习 %d 小局", n)
			}
		}
	}()
	if isBrowser && !noBrowser {
		autoExitOnBrowserClose = true
		go func() {
			time.Sleep(500 * time.Millisecond)
			if err := embed.Launch(""); err != nil {
				color.HiRed("[内置浏览器] %v", err)
			}
		}()
	}
	return startTLS(e, ln)
}

func bindServerListener(host string, preferredPort int) (net.Listener, int, error) {
	if preferredPort <= 0 {
		preferredPort = defaultPort
	}
	addr := net.JoinHostPort(host, strconv.Itoa(preferredPort))
	ln, err := net.Listen("tcp", addr)
	if err == nil {
		return ln, preferredPort, nil
	}
	probeHosts := []string{"127.0.0.1"}
	if host == "" {
		probeHosts = append(probeHosts, "::1")
	}
	for _, ph := range probeHosts {
		probeAddr := net.JoinHostPort(ph, strconv.Itoa(preferredPort))
		if conn, dialErr := net.DialTimeout("tcp", probeAddr, 300*time.Millisecond); dialErr == nil {
			_ = conn.Close()
			return nil, 0, fmt.Errorf("%s 端口已被活跃服务监听占用: %w", addr, err)
		}
	}
	for p := preferredPort + 1; p <= preferredPort+120 && p <= 65535; p++ {
		tryAddr := net.JoinHostPort(host, strconv.Itoa(p))
		if ln2, err2 := net.Listen("tcp", tryAddr); err2 == nil {
			return ln2, p, nil
		}
	}
	return nil, 0, err
}

func ensureCert() (tls.Certificate, error) {
	const certFile = "cert.pem"
	const keyFile = "key.pem"

	if _, e1 := os.Stat(certFile); e1 == nil {
		if _, e2 := os.Stat(keyFile); e2 == nil {
			cert, err := tls.LoadX509KeyPair(certFile, keyFile)
			if err == nil {
				leaf, err2 := x509.ParseCertificate(cert.Certificate[0])
				if err2 == nil && time.Now().Add(30*24*time.Hour).Before(leaf.NotAfter) {
					color.HiGreen("证书有效，直接复用 (%s)", leaf.NotAfter.Format("2006-01-02"))
					return cert, nil
				}
			}
		}
	}

	color.HiYellow("正在生成新的自签名证书（有效期10年）...")
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, err
	}

	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().Unix()),
		Subject:      pkix.Name{CommonName: "localhost"},
		NotBefore:    time.Now().Add(-time.Minute),
		NotAfter:     time.Now().Add(10 * 365 * 24 * time.Hour),
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		DNSNames:     []string{"localhost"},
	}

	certDER, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, err
	}

	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certDER})
	keyDER, _ := x509.MarshalECPrivateKey(key)
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	os.WriteFile(certFile, certPEM, 0644)
	os.WriteFile(keyFile, keyPEM, 0600)
	color.HiGreen("新证书已生成: %s / %s", certFile, keyFile)

	return tls.X509KeyPair(certPEM, keyPEM)
}

func startTLS(e *echo.Echo, ln net.Listener) (err error) {
	s := e.TLSServer
	s.TLSConfig = new(tls.Config)
	s.TLSConfig.Certificates = make([]tls.Certificate, 1)
	s.TLSConfig.Certificates[0], err = ensureCert()
	if err != nil {
		_ = ln.Close()
		return
	}

	s.Addr = ln.Addr().String()
	if !e.DisableHTTP2 {
		s.TLSConfig.NextProtos = append(s.TLSConfig.NextProtos, "h2")
	}
	e.TLSListener = tls.NewListener(ln, s.TLSConfig)
	return e.StartServer(e.TLSServer)
}
