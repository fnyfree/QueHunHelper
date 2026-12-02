package engine

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"time"
)

// ProcManager 常驻子进程管理：行式 JSON 请求/响应，崩溃自动重启，调用串行化。
// 引擎（akochan 包装器或 mock）协议：
//
//	请求（单行 JSON）: {"view": {...GameView...}}
//	响应（单行 JSON）: {"ok":true,"decision":{...},"candidates":[{"op_type":1,"tile":13,"score":0.42},...]}
//	错误响应:          {"ok":false,"error":"..."}
//
// v3.17 修复：deadline 参数此前完全未生效 —— 旧实现 IO 期间持有 p.mu 且
// stdout.Scan() 无限期阻塞，一个“存活但不输出”的引擎子进程会永久持有锁，
// 连带卡死后续所有 Request/Alive()/Close()（委员会 recordStat 调 Alive() 时
// 整个决策路径挂起，最终服务器替打）。现改为：serial 通道串行化请求、IO 期间
// 不持 mu；watchdog 到期杀掉子进程，管道关闭使 Scan 立即返回，deadline 可执行。
type ProcManager struct {
	mu           sync.Mutex // 保护生命周期字段（短暂持有；IO 期间不持有）
	binPath      string
	args         []string
	cmd          *exec.Cmd
	stdin        *json.Encoder
	stdout       *bufio.Scanner
	stdinCloser  io.Closer
	stdoutCloser io.Closer

	serial chan struct{} // 容量 1：同一引擎同时至多一个在途请求
	gen    uint64        // 生命周期代数：watchdog 只杀自己见到的那一代进程
}

// NewProcManager binPath 为引擎可执行文件；不存在时 Request 返回错误（上层回退启发式）。
func NewProcManager(binPath string, args ...string) *ProcManager {
	return &ProcManager{
		binPath: binPath,
		args:    args,
		serial:  make(chan struct{}, 1),
	}
}

func (p *ProcManager) Alive() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.cmd != nil && p.cmd.Process != nil
}

// ensure 启动或重启子进程（调用方必须已持有 p.mu）
func (p *ProcManager) ensure() error {
	if p.cmd != nil && p.cmd.Process != nil {
		return nil // 进程存活检测由 Request 的 IO 错误兜底（Windows 上 ProcessState 不可靠）
	}
	cmd := exec.Command(p.binPath, p.args...)
	cmd.Stderr = os.Stderr
	stdinPipe, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdinPipe.Close()
		return err
	}
	if err := cmd.Start(); err != nil {
		_ = stdinPipe.Close()
		_ = stdoutPipe.Close()
		return fmt.Errorf("启动引擎 %s 失败: %w", p.binPath, err)
	}
	p.gen++
	p.cmd = cmd
	p.stdinCloser = stdinPipe
	p.stdoutCloser = stdoutPipe
	p.stdin = json.NewEncoder(stdinPipe)
	p.stdout = bufio.NewScanner(stdoutPipe)
	p.stdout.Buffer(make([]byte, 1024*1024), 1024*1024)
	return nil
}

// killDetachedLocked 清理当前子进程句柄并关闭管道（调用方必须已持有 p.mu，在锁外 Wait）
func (p *ProcManager) killDetachedLocked() *exec.Cmd {
	cmd := p.cmd
	if p.stdinCloser != nil {
		_ = p.stdinCloser.Close()
	}
	if p.stdoutCloser != nil {
		_ = p.stdoutCloser.Close()
	}
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
	p.cmd, p.stdin, p.stdout = nil, nil, nil
	p.stdinCloser, p.stdoutCloser = nil, nil
	return cmd
}

// killGen 仅当当前仍是 gen 代进程时终止（watchdog 用：防止迟到的时间器误杀重启后的新进程）
func (p *ProcManager) killGen(gen uint64) {
	p.mu.Lock()
	if p.gen != gen {
		p.mu.Unlock()
		return
	}
	cmd := p.killDetachedLocked()
	p.mu.Unlock()
	if cmd != nil && cmd.Process != nil {
		_, _ = cmd.Process.Wait()
	}
}

// Close 终止引擎进程（测试清理必需：Windows 无法删除运行中的 exe）
func (p *ProcManager) Close() {
	p.mu.Lock()
	cmd := p.killDetachedLocked()
	p.mu.Unlock()
	if cmd != nil && cmd.Process != nil {
		_, _ = cmd.Process.Wait()
	}
}

// engineReply 引擎响应
type engineReply struct {
	OK         bool        `json:"ok"`
	Error      string      `json:"error,omitempty"`
	Decision   Decision    `json:"decision"`
	Candidates []candScore `json:"candidates,omitempty"`
}

type candScore struct {
	OpType  int     `json:"op_type"`
	Tile    int     `json:"tile"`
	OpIndex int     `json:"op_index"`
	Score   float64 `json:"score"`
}

// procRequest 引擎请求包装
type procRequest struct {
	View *GameView `json:"view"`
}

// Request 单次问答（串行）。deadline 到期由 watchdog 杀掉子进程强制返回；
// 快速失败（进程死/管道断/响应坏）用剩余预算重启重试一次；超时不重试
// （重启大概率同样慢，且不能让总时长超过 deadline 拖垮上层出牌窗口）。
func (p *ProcManager) Request(view *GameView, deadline time.Duration) (*engineReply, error) {
	if deadline <= 0 {
		deadline = 800 * time.Millisecond
	}
	// 串行化：至多一个请求在途。正常情况下上一请求总会返回（watchdog 保证），
	// 这里最多再等一个 deadline；不持 mu，Close/Alive 不受在途请求影响。
	waitStart := time.Now()
	select {
	case p.serial <- struct{}{}:
	case <-time.After(deadline):
		return nil, fmt.Errorf("引擎忙（上一请求在途超过 %v）", deadline)
	}
	defer func() { <-p.serial }()

	rem := deadline - time.Since(waitStart)
	if rem < 50*time.Millisecond {
		rem = 50 * time.Millisecond
	}
	start := time.Now()
	rep, err := p.attempt(view, rem)
	if err == nil {
		return rep, nil
	}
	if elapsed := time.Since(start); elapsed < rem/2 {
		// 快速失败 → 重启一次重试（进程可能已死）。剩余预算不足半程时不再试，
		// 保证 Request 总时长不超过约 1.5×deadline。
		if rep2, err2 := p.attempt(view, rem-elapsed); err2 == nil {
			return rep2, nil
		}
	}
	return nil, err
}

// attempt 一次问答尝试：启动进程 → 写请求 → 读响应 → 解析。
// IO 期间不持 p.mu：watchdog/Close 可并发杀进程，管道关闭后 Encode/Scan 立即报错返回。
func (p *ProcManager) attempt(view *GameView, deadline time.Duration) (*engineReply, error) {
	start := time.Now()

	p.mu.Lock()
	if err := p.ensure(); err != nil {
		p.mu.Unlock()
		return nil, err
	}
	gen := p.gen
	stdin, stdout := p.stdin, p.stdout
	p.mu.Unlock()

	watchdog := time.AfterFunc(deadline, func() { p.killGen(gen) })
	defer watchdog.Stop()

	if err := stdin.Encode(procRequest{View: view}); err != nil {
		p.killGen(gen) // 管道状态不确定，重置让下次重启
		return nil, fmt.Errorf("引擎写失败: %w", err)
	}
	if !stdout.Scan() {
		p.killGen(gen)
		if time.Since(start) >= deadline {
			return nil, fmt.Errorf("引擎超时（>%v，已强制终止）", deadline)
		}
		return nil, fmt.Errorf("引擎输出关闭")
	}
	var rep engineReply
	if err := json.Unmarshal(stdout.Bytes(), &rep); err != nil {
		p.killGen(gen) // 协议违例，进程状态不可信
		return nil, fmt.Errorf("引擎响应解析失败: %w", err)
	}
	if !rep.OK {
		// 引擎自身报错：进程健康，不杀，下次请求继续复用
		return nil, fmt.Errorf("引擎报错: %s", rep.Error)
	}
	return &rep, nil
}
