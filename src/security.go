package main

// security.go
// v3.31 安全收口——三件事：
//  1. Origin 防护中间件：浏览器对一切跨站请求（fetch/img/script/无预检简单
//     POST）必附 Origin 或 Referer 头，带这些头且来源非本机/非同源 → 403。
//     挡住恶意网页 drive-by 触发本地管理端点
//     （此前 echo CORS 中间件默认 AllowOrigins:["*"]，等于全放行）。
//     本机 curl/直接访问不带这些头，不受影响。
//  2. 登录凭证不落盘、不外泄：Lobby 登录类帧的帧名是明文 ASCII（含
//     access_token），通过 wsFrameHasCredentials 拦截；服务日志侧对 token 值 regex 脱敏。
//  3. 启动时一次性清洗磁盘上历史文件里的凭证（旧版本落下的）。

import (
	"bufio"
	"bytes"
	"crypto/subtle"
	"encoding/hex"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/fatih/color"
)

// ─── Origin 防护 ─────────────────────────────────────────────────────────────

// localHostnames 视为本机来源的 Origin 主机
var localHostnames = map[string]bool{
	"127.0.0.1": true, "localhost": true, "::1": true,
}

// originAllowed 校验请求的 Origin/Referer 来源：任一头存在且既非与请求 Host 严格同源（含端口与 TLS 协议），
// 也不属于同端口的本机回环别名（127.0.0.1 / localhost / ::1）→ 拒绝。两个头都缺失（curl/服务间调用）→ 放行。
func originAllowed(r *http.Request) bool {
	reqHost := strings.TrimSpace(r.Host)
	rh, rp := splitHostPortDefault(reqHost, r.TLS != nil)
	for _, h := range []string{"Origin", "Referer"} {
		v := strings.TrimSpace(r.Header.Get(h))
		if v == "" {
			continue
		}
		if v == "null" { // "null" origin 属不可信上下文，按跨站处理
			return false
		}
		u, err := url.Parse(v)
		if err != nil {
			return false
		}
		if r.TLS != nil && !strings.EqualFold(u.Scheme, "https") {
			return false
		}
		uh := u.Hostname()
		up := u.Port()
		if up == "" {
			if strings.EqualFold(u.Scheme, "https") {
				up = "443"
			} else if strings.EqualFold(u.Scheme, "http") {
				up = "80"
			}
		}
		if uh == "" || (rp != "" && up != "" && up != rp) {
			return false
		}
		if strings.EqualFold(uh, rh) && (rp == "" || up == rp) {
			continue
		}
		if localHostnames[uh] && localHostnames[rh] && (rp == "" || up == rp) {
			continue
		}
		return false
	}
	return true
}

func splitHostPortDefault(hostport string, isTLS bool) (host, portStr string) {
	if h, p, err := net.SplitHostPort(hostport); err == nil {
		return h, p
	}
	if isTLS {
		return hostport, "443"
	}
	return hostport, ""
}

// tokenMatch 常量时间 token 比较（防时序侧信道，代码卫生）
func tokenMatch(provided, expected string) bool {
	return subtle.ConstantTimeCompare([]byte(provided), []byte(expected)) == 1
}

// ─── 登录凭证拦截与脱敏 ──────────────────────────────────────────────────────

// wsFrameSensitive 登录/支付类帧的明文帧名片段——这类帧携带 access_token 等
// 登录凭证，不得落盘或外泄。
// 帧名在密文帧里也是明文 ASCII（Lobby 连接不走 XOR 加密），直接 Contains。
var wsFrameSensitive = [][]byte{
	[]byte(".lq.Lobby.login"), // 账号密码登录请求与 loginBeat
	[]byte("emailLogin"),      // 邮箱密码登录请求
	[]byte("oauth2Login"),     // 登录请求（携带 access_token）
	[]byte("oauth2Check"),     // OAuth2 校验请求（携带 access_token）
	[]byte("authGame"),        // 对局鉴权请求（携带 token）
	[]byte("connect_token"),   // 对局连接令牌
	[]byte("ResLogin"),        // 登录响应（携带 token）
	[]byte("refreshToken"),    // token 续期
	[]byte("createWechatQrcode"),
	[]byte("payRequest"),
	[]byte("Oauth2auth"), // 第三方授权回调
}

// wsFrameHasCredentials 帧内是否含敏感帧名
func wsFrameHasCredentials(data []byte) bool {
	for _, pat := range wsFrameSensitive {
		if bytes.Contains(data, pat) {
			return true
		}
	}
	return false
}

// sensitiveScrubRe 日志文本中的凭证值脱敏（保留键名，值打码）。
// 两种形态都要覆盖（实测踩坑：echo 日志把帧 JSON 包成字符串再落盘，
// 内层引号全部转义为 \"，只匹配裸引号形态会漏）：
//   裸形态   "access_token":"<uuid>"
//   转义形态 \"access_token\":\"<uuid>\"
// 组 1 = 键名+冒号+开引号（含可选反斜杠），值 [^"\\]* 止于闭引号/反斜杠
var sensitiveScrubRe = regexp.MustCompile(`((?:\\?")(?:access_token|refresh_token|connect_token|password|token)(?:\\?")\s*\\?:\s*\\?")[^"\\]*`)

// scrubTokens 对将写入日志/控制台的 JSON 文本脱敏
func scrubTokens(s string) string {
	if !strings.Contains(s, `token`) && !strings.Contains(s, `password`) {
		return s
	}
	return sensitiveScrubRe.ReplaceAllString(s, `${1}***`)
}

// ─── 磁盘历史凭证清洗（启动时一次性）───────────────────────────────────────

// hexName 帧名的 hex 形态（wsframes.jsonl 里存的是 hex 帧体，需按 hex 匹配）
func hexName(s string) string { return hex.EncodeToString([]byte(s)) }

// scrubSensitiveOnDisk 清洗 v3.31 之前落盘的凭证：
// wsframes*.jsonl 删除含登录帧名的整行（hex 匹配）；log/gamedata-*.log 的
// token 值脱敏重写（保留行，维持排障价值）。尽力而为，出错静默跳过。
func scrubSensitiveOnDisk() {
	droppedTotal := 0
	for _, name := range []string{"wsframes.jsonl", "wsframes-1.jsonl", "wsframes-2.jsonl"} {
		n := rewriteFileLines(name, func(line []byte) []byte {
			for _, pat := range wsFrameSensitive {
				if bytes.Contains(line, []byte(pat)) || bytes.Contains(line, []byte(hexName(string(pat)))) {
					return nil
				}
			}
			return line
		})
		droppedTotal += n
	}
	if droppedTotal > 0 {
		color.HiYellow("[安全] 帧语料已清洗：删除 %d 行含登录凭证的帧记录", droppedTotal)
	}
	if names, _ := filepath.Glob("log/gamedata-*.log"); names != nil {
		for _, name := range names {
			if isActiveLogFile(name) {
				continue
			}
			rewriteFileLines(name, func(line []byte) []byte {
				return sensitiveScrubRe.ReplaceAll(line, []byte(`${1}***`))
			})
		}
	}
}

// rewriteFileLines 逐行重写文件：transform 返回 nil 表示删除该行。
// 仅在内容确实发生变化时才通过 tmp+Sync+rename 原子替换并保留原 ModTime；
// 无任何改动时跳过重写，避免无故刷新 log/mtime 触发误判。
func rewriteFileLines(path string, transform func([]byte) []byte) int {
	origInfo, statErr := os.Stat(path)
	f, err := os.Open(path)
	if err != nil {
		return 0
	}
	tmpPath := path + ".scrub"
	tmp, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0644)
	if err != nil {
		f.Close()
		return 0
	}
	nDropped := 0
	changed := false
	r := bufio.NewReader(f)
	for {
		line, rerr := r.ReadBytes('\n')
		if len(line) > 0 {
			out := transform(line)
			if out == nil {
				nDropped++
				changed = true
			} else {
				if !bytes.Equal(out, line) {
					changed = true
				}
				if _, werr := tmp.Write(out); werr != nil {
					tmp.Close()
					f.Close()
					os.Remove(tmpPath)
					return 0
				}
			}
		}
		if rerr != nil {
			if rerr != io.EOF {
				tmp.Close()
				f.Close()
				_ = os.Remove(tmpPath)
				return 0
			}
			break
		}
	}
	f.Close()
	if !changed {
		tmp.Close()
		_ = os.Remove(tmpPath)
		return 0
	}
	_ = tmp.Sync()
	tmp.Close()
	if err := renameWithRetry(tmpPath, path); err != nil {
		os.Remove(tmpPath)
		return 0
	}
	if statErr == nil {
		origMod := origInfo.ModTime()
		_ = os.Chtimes(path, origMod, origMod)
	}
	return nDropped
}
