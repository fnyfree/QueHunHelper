package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// configFile 配置文件路径（var 以便测试重定向，同 statsFile/msXCacheFile）
var configFile = "config.json"

var configMu sync.Mutex

type gameConfig struct {
	MajsoulAccountIDs []int `json:"majsoul_account_ids"`

	// Engines 多引擎并行委员会静态配置（见 EngineConfig；默认关闭）
	Engines EngineConfig `json:"engines"`

	// Notify 外部告警出口（alerts.go）：webhook 支持 Bark / Server酱 / 通用
	// JSON POST，按 URL 特征自适应。留空 = 只在本地留痕不发外部通知。
	Notify notifyConfig `json:"notify"`

	// ListenAll 管理服务默认只监听 127.0.0.1；确需远程访问时显式置 true。
	ListenAll bool `json:"listen_all"`

	// AdminToken 管理服务访问令牌；非空时所有端点要求 ?token=<值> 或
	// X-Admin-Token 头匹配，否则 403
	AdminToken string `json:"admin_token"`

	// BotPausedManually 纯指导模式下永久为 true（跨重启保持只读指导状态）
	BotPausedManually bool `json:"bot_paused_manually"`

	currentActiveMajsoulAccountID int    `json:"-"`
	currentActiveTenhouUsername   string `json:"-"`
}

type notifyConfig struct {
	Webhook string `json:"webhook"`
}

// ExternalMJAIEntry 描述单个外部 mjai 协议 AI 子进程（如 mortal / akagi）。
type ExternalMJAIEntry struct {
	Name           string   `json:"name"`
	Bin            string   `json:"bin"`
	Args           []string `json:"args,omitempty"`
	Weight         float64  `json:"weight,omitempty"`
	FourPlayerOnly bool     `json:"four_player_only,omitempty"`
	Enabled        *bool    `json:"enabled,omitempty"`
}

// EngineConfig 多引擎并行牌效委员会配置（config.json engines 段）
type EngineConfig struct {
	Enabled            bool               `json:"enabled"`               // 是否启用委员会（默认开启）
	Weights            map[string]float64 `json:"weights"`               // 各引擎融合权重（mortal/search/akagi/learner/heuristic/greedy/mjai）
	GlobalTimeoutMs    int                `json:"global_timeout_ms"`     // 委员会整体时限（毫秒）
	PerEngineTimeoutMs int                `json:"per_engine_timeout_ms"` // 单引擎时限（毫秒）
	Epsilon            float64            `json:"epsilon"`               // 近优等价类宽度（融合分差 ≤ε 内随机）
	Tau                float64            `json:"tau"`                   // softmax 温度（拟人随机性）
	BestLock           float64            `json:"best_lock"`             // 直接取最优的概率（保底强度）

	// 自学习与可选外部 mjai 引擎（支持多引擎同时并行投票 + 进程隔离）
	SelfLearn       *bool               `json:"self_learn,omitempty"`       // nil 默认开启内置自适应自学习（learned_model.json）
	MJAIBin         string              `json:"mjai_bin,omitempty"`         // 兼容单外部 mjai AI 路径
	MJAIArgs        []string            `json:"mjai_args,omitempty"`        // 兼容单外部 mjai 进程参数
	ExternalEngines []ExternalMJAIEntry `json:"external_engines,omitempty"` // 多外部 mjai 引擎列表（mortal / akagi 等）
}

func defaultGameConfig() gameConfig {
	return gameConfig{
		MajsoulAccountIDs:             []int{},
		currentActiveMajsoulAccountID: -1,
		BotPausedManually:             true,
		Engines: EngineConfig{
			Enabled:            true,
			Weights:            map[string]float64{"heuristic": 1.0, "search": 2.0, "learner": 1.2, "greedy": 0.5},
			GlobalTimeoutMs:    1200,
			PerEngineTimeoutMs: 900,
			Epsilon:            0.003,
			Tau:                0.15,
			BestLock:           0.2,
		},
	}
}

var gameConf = func() *gameConfig {
	c := defaultGameConfig()
	return &c
}()

// loadConfigFromFile 在工作目录锚定后从 configFile 加载配置
func loadConfigFromFile() {
	configMu.Lock()
	defer configMu.Unlock()

	if _, err := os.Stat(configFile); os.IsNotExist(err) {
		return
	}

	data, err := os.ReadFile(configFile)
	if err != nil {
		if strictPanicMode.Load() {
			panic(err)
		}
		fmt.Printf("[Config] 读取配置文件失败 (%s): %v\n", configFile, err)
		return
	}

	next := defaultGameConfig()
	if err := json.NewDecoder(bytes.NewReader(data)).Decode(&next); err != nil {
		if strictPanicMode.Load() {
			panic(err)
		}
		backup := configFile + ".corrupt"
		_ = os.WriteFile(backup, data, 0600)
		fmt.Printf("[Config] 配置文件 JSON 解析失败 (%s): %v（已备份至 %s）\n", configFile, err, backup)
		return
	}
	if len(next.MajsoulAccountIDs) > 0 && next.currentActiveMajsoulAccountID == -1 {
		next.currentActiveMajsoulAccountID = next.MajsoulAccountIDs[len(next.MajsoulAccountIDs)-1]
	}
	next.BotPausedManually = true
	*gameConf = next
}

func (c *gameConfig) saveConfigToFile() error {
	configMu.Lock()
	defer configMu.Unlock()
	return c.saveConfigToFileLocked()
}

func renameWithRetry(src, dst string) error {
	var err error
	for attempt := 0; attempt < 5; attempt++ {
		if err = os.Rename(src, dst); err == nil {
			return nil
		}
		time.Sleep(time.Duration(attempt+1) * 15 * time.Millisecond)
	}
	return err
}

func atomicWriteFile(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if dir == "" {
		dir = "."
	}
	f, err := os.CreateTemp(dir, filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if perm != 0 {
		_ = f.Chmod(perm)
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := renameWithRetry(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func (c *gameConfig) saveConfigToFileLocked() error {
	data, err := json.Marshal(c)
	if err != nil {
		return err
	}
	// v3.31：config.json 含账号凭证，0600 + tmp+Sync+rename 原子替换防并发或崩溃写半截损坏
	return atomicWriteFile(configFile, data, 0600)
}

func (c *gameConfig) getNotifyWebhook() string {
	configMu.Lock()
	defer configMu.Unlock()
	if c == nil {
		return ""
	}
	return c.Notify.Webhook
}

func (c *gameConfig) getEnginesConfig() EngineConfig {
	configMu.Lock()
	defer configMu.Unlock()
	if c == nil {
		return EngineConfig{}
	}
	cfg := c.Engines
	if c.Engines.Weights != nil {
		w := make(map[string]float64, len(c.Engines.Weights))
		for k, v := range c.Engines.Weights {
			w[k] = v
		}
		cfg.Weights = w
	}
	if c.Engines.SelfLearn != nil {
		v := *c.Engines.SelfLearn
		cfg.SelfLearn = &v
	}
	if len(c.Engines.MJAIArgs) > 0 {
		cfg.MJAIArgs = append([]string(nil), c.Engines.MJAIArgs...)
	}
	if len(c.Engines.ExternalEngines) > 0 {
		ext := make([]ExternalMJAIEntry, len(c.Engines.ExternalEngines))
		for i, e := range c.Engines.ExternalEngines {
			ext[i] = e
			if len(e.Args) > 0 {
				ext[i].Args = append([]string(nil), e.Args...)
			}
			if e.Enabled != nil {
				v := *e.Enabled
				ext[i].Enabled = &v
			}
		}
		cfg.ExternalEngines = ext
	}
	return cfg
}

func isSelfLearnEnabled() bool {
	configMu.Lock()
	defer configMu.Unlock()
	if gameConf == nil || gameConf.Engines.SelfLearn == nil {
		return true
	}
	return *gameConf.Engines.SelfLearn
}

func setSelfLearnEnabledPersisted(on bool) error {
	configMu.Lock()
	defer configMu.Unlock()
	if gameConf == nil {
		return nil
	}
	v := on
	gameConf.Engines.SelfLearn = &v
	return gameConf.saveConfigToFileLocked()
}

func (c *gameConfig) getAdminToken() string {
	configMu.Lock()
	defer configMu.Unlock()
	if c == nil {
		return ""
	}
	return c.AdminToken
}

func (c *gameConfig) getListenAll() bool {
	configMu.Lock()
	defer configMu.Unlock()
	if c == nil {
		return false
	}
	return c.ListenAll
}

func (c *gameConfig) isIDExist(majsoulAccountID int) bool {
	configMu.Lock()
	defer configMu.Unlock()
	for _, id := range c.MajsoulAccountIDs {
		if id == majsoulAccountID {
			return true
		}
	}
	return false
}

func (c *gameConfig) addMajsoulAccountID(majsoulAccountID int) error {
	configMu.Lock()
	defer configMu.Unlock()
	for _, id := range c.MajsoulAccountIDs {
		if id == majsoulAccountID {
			return nil
		}
	}
	c.MajsoulAccountIDs = append(c.MajsoulAccountIDs, majsoulAccountID)
	return c.saveConfigToFileLocked()
}

func (c *gameConfig) setMajsoulAccountID(majsoulAccountID int) {
	configMu.Lock()
	defer configMu.Unlock()
	c.currentActiveMajsoulAccountID = majsoulAccountID
}

func (c *gameConfig) getActiveMajsoulAccountID() int {
	configMu.Lock()
	defer configMu.Unlock()
	if c == nil {
		return -1
	}
	return c.currentActiveMajsoulAccountID
}

func (c *gameConfig) getPersistedBotPaused() bool {
	return true
}

func (c *gameConfig) setPersistedBotPaused(v bool) error {
	configMu.Lock()
	defer configMu.Unlock()
	if c == nil {
		return nil
	}
	c.BotPausedManually = true
	return c.saveConfigToFileLocked()
}

// resolveEngineBinPath 解析外部引擎可执行路径（原样或相对工作目录/exe目录，不存在返回空串）。
func resolveEngineBinPath(bin string) string {
	b := strings.TrimSpace(bin)
	if b == "" {
		return ""
	}
	if fi, err := os.Stat(b); err == nil && !fi.IsDir() {
		return b
	}
	if exe, err := os.Executable(); err == nil {
		cand := filepath.Join(filepath.Dir(exe), b)
		if fi, err := os.Stat(cand); err == nil && !fi.IsDir() {
			return cand
		}
	}
	return ""
}

// resolveEngineArgs 将参数列表中的相对模型/文件参数尽量解析到可执行文件同级目录。
func resolveEngineArgs(args []string) []string {
	if len(args) == 0 {
		return nil
	}
	out := make([]string, len(args))
	exeDir := ""
	if exe, err := os.Executable(); err == nil {
		exeDir = filepath.Dir(exe)
	}
	for i, a := range args {
		out[i] = a
		if a == "" || strings.HasPrefix(a, "-") {
			continue
		}
		if _, err := os.Stat(a); err == nil {
			continue
		}
		if exeDir != "" {
			cand := filepath.Join(exeDir, a)
			if _, err := os.Stat(cand); err == nil {
				out[i] = cand
			}
		}
	}
	return out
}
