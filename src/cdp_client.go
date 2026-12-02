package main

// cdp_client.go
// 极简 CDP（Chrome DevTools Protocol）客户端：
// 通过 gorilla/websocket 直连 Chrome 的 DevTools 调试端口，
// 支持命令调用（含 session 隔离）与事件订阅，供内置浏览器模块使用。
//
// 不依赖 chromedp —— 避免其版本与新版 Chrome 的兼容性问题，启动握手
// 直接解析 Chrome stderr 输出的 DevTools 监听地址（实测稳定）。

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

// cdpMsg CDP 消息（命令响应与事件共用）
type cdpMsg struct {
	ID        int             `json:"id,omitempty"`
	Method    string          `json:"method,omitempty"`
	Params    json.RawMessage `json:"params,omitempty"`
	SessionID string          `json:"sessionId,omitempty"`
	Result    json.RawMessage `json:"result,omitempty"`
	Error     *cdpError       `json:"error,omitempty"`
}

type cdpError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// cdpClient 单个浏览器连接
type cdpClient struct {
	ws      *websocket.Conn
	sendMu  sync.Mutex
	mu      sync.Mutex
	nextID  int
	pending map[int]chan *cdpMsg

	listeners []func(method, sessionID string, params json.RawMessage)

	closed    chan struct{}
	closeOnce sync.Once
}

// dialCDP 连接浏览器的 DevTools WebSocket
func dialCDP(wsURL string) (*cdpClient, error) {
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		return nil, fmt.Errorf("连接 DevTools 失败: %w", err)
	}
	c := &cdpClient{
		ws:      conn,
		pending: make(map[int]chan *cdpMsg),
		closed:  make(chan struct{}),
	}
	go c.readPump()
	return c, nil
}

// Close 关闭连接
func (c *cdpClient) Close() {
	c.closeOnce.Do(func() {
		close(c.closed)
		c.ws.Close()
	})
}

// OnListener 注册事件回调（可在连接前注册）
func (c *cdpClient) addListener(fn func(method, sessionID string, params json.RawMessage)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.listeners = append(c.listeners, fn)
}

func (c *cdpClient) readPump() {
	for {
		var msg cdpMsg
		if err := c.ws.ReadJSON(&msg); err != nil {
			// 连接断开：唤醒所有等待者并关闭
			c.mu.Lock()
			for id, ch := range c.pending {
				close(ch)
				delete(c.pending, id)
			}
			c.mu.Unlock()
			c.Close()
			return
		}
		if msg.ID != 0 {
			// 命令响应
			c.mu.Lock()
			ch := c.pending[msg.ID]
			delete(c.pending, msg.ID)
			c.mu.Unlock()
			if ch != nil {
				ch <- &msg
			}
			continue
		}
		// 事件
		c.mu.Lock()
		ls := make([]func(string, string, json.RawMessage), len(c.listeners))
		copy(ls, c.listeners)
		c.mu.Unlock()
		for _, fn := range ls {
			fn(msg.Method, msg.SessionID, msg.Params)
		}
	}
}

// call 发送命令并等待结果。sessionID 为空表示浏览器级命令。
func (c *cdpClient) call(sessionID, method string, params interface{}, timeout time.Duration) (json.RawMessage, error) {
	c.mu.Lock()
	c.nextID++
	id := c.nextID
	ch := make(chan *cdpMsg, 1)
	c.pending[id] = ch
	c.mu.Unlock()

	var rawParams json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			c.mu.Lock()
			delete(c.pending, id)
			c.mu.Unlock()
			return nil, err
		}
		rawParams = b
	} else {
		rawParams = json.RawMessage("{}")
	}

	m := struct {
		ID        int             `json:"id"`
		Method    string          `json:"method"`
		Params    json.RawMessage `json:"params"`
		SessionID string          `json:"sessionId,omitempty"`
	}{ID: id, Method: method, Params: rawParams, SessionID: sessionID}
	data, err := json.Marshal(m)
	if err != nil {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return nil, err
	}

	writeTimeout := timeout
	if writeTimeout <= 0 || writeTimeout > 5*time.Second {
		writeTimeout = 5 * time.Second
	}
	c.sendMu.Lock()
	_ = c.ws.SetWriteDeadline(time.Now().Add(writeTimeout))
	err = c.ws.WriteMessage(websocket.TextMessage, data)
	_ = c.ws.SetWriteDeadline(time.Time{})
	c.sendMu.Unlock()
	if err != nil {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return nil, fmt.Errorf("CDP 发送失败: %w", err)
	}

	timer := time.NewTimer(timeout)
	defer timer.Stop()

	select {
	case msg, ok := <-ch:
		if !ok {
			return nil, fmt.Errorf("CDP 连接已断开（%s）", method)
		}
		if msg.Error != nil {
			return nil, fmt.Errorf("CDP %s: %s", method, msg.Error.Message)
		}
		return msg.Result, nil
	case <-timer.C:
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return nil, fmt.Errorf("CDP %s 超时", method)
	case <-c.closed:
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return nil, fmt.Errorf("CDP 连接已关闭（%s）", method)
	}
}

// ─── 高级封装 ─────────────────────────────────────────────────────────────────

// cdpSession 附着到某个标签页后的会话
type cdpSession struct {
	client *cdpClient
	ID     string
}

// attachPage 找到第一个 page 类型的 target 并附着（flatten 模式）
func (c *cdpClient) attachPage(timeout time.Duration) (*cdpSession, string, error) {
	res, err := c.call("", "Target.getTargets", nil, timeout)
	if err != nil {
		return nil, "", err
	}
	var targets struct {
		TargetInfos []struct {
			TargetID string `json:"targetId"`
			Type     string `json:"type"`
			URL      string `json:"url"`
		} `json:"targetInfos"`
	}
	if err := json.Unmarshal(res, &targets); err != nil {
		return nil, "", err
	}
	// 页面选择（两遍扫描）：优先雀魂游戏页，其次首个普通页面；绝不误关既有雀魂页或本地管理页
	var chosen, chosenGame string
	for _, t := range targets.TargetInfos {
		if t.Type != "page" {
			continue
		}
		if (strings.Contains(t.URL, "maj-soul") || strings.Contains(t.URL, "mahjongsoul")) && chosenGame == "" {
			chosenGame = t.TargetID
			continue
		}
		isAdmin := strings.Contains(t.URL, "127.0.0.1") || strings.Contains(t.URL, "localhost")
		if chosen == "" && !isAdmin {
			chosen = t.TargetID
		}
	}
	if chosenGame != "" {
		chosen = chosenGame
	} else if chosen == "" {
		for _, t := range targets.TargetInfos {
			if t.Type == "page" {
				chosen = t.TargetID
				break
			}
		}
	}
	if chosen == "" {
		return nil, "", fmt.Errorf("未找到页面 target")
	}
	for _, t := range targets.TargetInfos {
		if t.Type != "page" || t.TargetID == chosen {
			continue
		}
		if strings.Contains(t.URL, "maj-soul") || strings.Contains(t.URL, "mahjongsoul") ||
			strings.Contains(t.URL, "127.0.0.1") || strings.Contains(t.URL, "localhost") {
			continue
		}
		_, _ = c.call("", "Target.closeTarget", map[string]interface{}{"targetId": t.TargetID}, 5*time.Second)
	}
	res2, err := c.call("", "Target.attachToTarget", map[string]interface{}{
		"targetId": chosen,
		"flatten":  true,
	}, timeout)
	if err != nil {
		return nil, "", err
	}
	var attached struct {
		SessionID string `json:"sessionId"`
	}
	if err := json.Unmarshal(res2, &attached); err != nil {
		return nil, "", err
	}
	return &cdpSession{client: c, ID: attached.SessionID}, chosen, nil
}

// Call 会话级命令
func (s *cdpSession) Call(method string, params interface{}, timeout time.Duration) (json.RawMessage, error) {
	return s.client.call(s.ID, method, params, timeout)
}

// Evaluate 在页面中执行 JS 表达式，返回字符串结果（忽略错误）
func (s *cdpSession) Evaluate(expr string) string {
	res, err := s.Call("Runtime.evaluate", map[string]interface{}{
		"expression":   expr,
		"returnByValue": true,
		"awaitPromise":  false,
	}, 8*time.Second)
	if err != nil {
		return ""
	}
	var out struct {
		Result struct {
			Type  string      `json:"type"`
			Value interface{} `json:"value"`
		} `json:"result"`
	}
	if err := json.Unmarshal(res, &out); err != nil {
		return ""
	}
	if str, ok := out.Result.Value.(string); ok {
		return str
	}
	return ""
}

// Navigate 导航到指定 URL
func (s *cdpSession) Navigate(url string) error {
	_, err := s.Call("Page.navigate", map[string]interface{}{"url": url}, 15*time.Second)
	return err
}

// CaptureScreenshot 截取页面 PNG（base64）
func (s *cdpSession) CaptureScreenshot() []byte {
	// JPEG 75：比 PNG 小 5-8 倍显著提速，压缩伪影对灰度模板影响可控
	res, err := s.Call("Page.captureScreenshot", map[string]interface{}{
		"format": "jpeg", "quality": 75,
	}, 8*time.Second)
	if err != nil {
		return nil
	}
	var out struct {
		Data string `json:"data"`
	}
	if err := json.Unmarshal(res, &out); err != nil || out.Data == "" {
		return nil
	}
	return base64Decode(out.Data)
}
