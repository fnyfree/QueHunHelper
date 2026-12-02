package main

// crypto_layer.go
// 雀魂新版客户端（Unity, v0.16+）对局内 Action data 字段加密 —— 完整破解（2026-10-10）。
//
// ─── 加密结构（由 wsframes.jsonl 4790 帧语料 + 315 组已知明文对逆向验证）──────────
//
//	密文长度与明文长度一致，逐字节异或：
//	  pt[i] = ct[i] ^ ((KS[i mod 9] + 45*(i/9) + X) & 0xFF)
//
//	· KS 是 9 字节主密钥流：9d 7c 71 6a 66 d4 56 9c 5d
//	· 每 9 字节周期键值 +45（mod 256），已验证至 i=315（NoTile 316B 全解）
//	· X 是"密文长度相关"的单字节偏移：X = XTable[len(ct)]，
//	  与消息名无关（DealTile-14 与 DiscardTile-14 同 X；NoTile-34 与 DiscardTile-34 同 X）
//	· 跨账号、跨对局静态不变 → 表可永久复用；未见过的长度可运行时自动求解
//
// ─── 逆向时间线 ──────────────────────────────────────────────────────────────
//	v3.4（午后） 用 17 组已知明文对差分破解 ActionDiscardTile 14B / DealTile 25B
//	            的"字段级异或"——当时误以为密钥按消息变体×字段位置变化。
//	v3.6（本次） 发现所有变体的密钥流只差一个常量偏移 → 主密钥流 + 长度偏移模型；
//	            用 protobuf 结构做判题器（parse oracle）扫出全部 40+ 变体的 X，
//	            NewRound/Hule/NoTile/ChiPengGang/AnGang 全部实时可解，协议层彻底打通。
//
// ─── 运行时自动求解（应对未来新增长度变体）──────────────────────────────────
//	新长度首次出现时，对 X∈[0,256) 逐个解密并做"protobuf 结构合法性 + 语义域"校验：
//	  · 字段号必须存在于 liqi.json 模式（或按 wire 格式合法透传未知字段）
//	  · wire type 与模式类型一致；tile/dora/hand 限制为 [0-9][mpsz]
//	  · combination 限制为牌组串；字符串须可打印；子消息递归校验
//	唯一命中 → 缓存；多候选 → 与后续同长度帧做交集收敛。缓存持久化到 xkeys.json。

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fatih/color"
	"github.com/golang/protobuf/proto"
)

// ─── 主密钥流 ───────────────────────────────────────────────────────────────

// msKeyStream 9 字节主密钥流（跨版本静态）
var msKeyStream = [9]byte{0x9d, 0x7c, 0x71, 0x6a, 0x66, 0xd4, 0x56, 0x9c, 0x5d}

// msSlope 每个周期(9字节)的键值增量
const msSlope = 45


// msXorStream 用密钥流（含偏移 X）解密
func msXorStream(ct []byte, x byte) []byte {
	pt := make([]byte, len(ct))
	for i, c := range ct {
		pt[i] = c ^ byte(int(msKeyStream[i%9])+msSlope*(i/9)+int(x))
	}
	return pt
}

// ─── 长度偏移表（语料回归得出，X = XTable[len(ct)]）─────────────────────────────

var msXTable = map[int]byte{
	6:   248,
	8:   6,
	40:  38, // 立直宣言切牌含吃/荣和邀请变体（实战实测，X=38 唯一最大信息量）
	14:  0,
	42:  36, // 立直宣言切牌（含 LiQiSuccess 子消息，语料实测唯一候选）
	16:  238,
	23:  231,
	24:  246,
	25:  245,
	27:  243,
	33:  29,
	34:  28,
	35:  27,
	36:  26,
	41:  37,
	43:  35,
	45:  33,
	47:  31,
	48:  14,
	55:  7,
	97:  93,
	130: 124,
	142: 128,
	149: 105,
	152: 118,
	155: 115,
	161: 157,
	164: 154,
	167: 151,
	199: 183,
	205: 193,
	208: 174,
	209: 173,
	216: 182,
	218: 180,
	221: 177,
	230: 216,
	232: 230,
	240: 206,
	251: 211,
	252: 210,
	316: 18,
}

// ─── X 求解缓存（长度 → X / 候选集）─────────────────────────────────────────

// msXCacheFile X 缓存落盘文件（var 以便测试重定向，同 statsFile）
var msXCacheFile = "xkeys.json"

type msKeySolver struct {
	mu         sync.Mutex
	solved     map[int]byte   // 已确定
	candidates map[int][]byte // 收敛中的候选
	failAt     map[int]int64  // 负缓存：全扫仍无解的长度 L → 时间戳（v3.32）
}

var msSolver = &msKeySolver{solved: map[int]byte{}, candidates: map[int][]byte{}, failAt: map[int]int64{}}

// msLoadXCache 启动时加载持久化缓存（与内置表合并）
func msLoadXCache() {
	data, err := os.ReadFile(msXCacheFile)
	if err != nil {
		return
	}
	m := map[int]int{}
	if json.Unmarshal(data, &m) != nil {
		return
	}
	msSolver.mu.Lock()
	n := 0
	for l, x := range m {
		if _, builtin := msXTable[l]; builtin {
			continue // 内置表优先，不覆盖
		}
		msSolver.solved[l] = byte(x)
		n++
	}
	msSolver.mu.Unlock()
	if n > 0 {
		color.HiYellow("[密钥] 已加载 X 缓存 %d 条（%s）", n, msXCacheFile)
	}
}

var msXPersistMu sync.Mutex

// msPersistXCache 落盘（v3.31：tmp+Sync+rename 原子替换并串行化，先持写锁再拍快照防乱序覆盖）
func msPersistXCache() {
	msXPersistMu.Lock()
	defer msXPersistMu.Unlock()

	msSolver.mu.Lock()
	m := make(map[int]int, len(msSolver.solved))
	for l, x := range msSolver.solved {
		m[l] = int(x)
	}
	msSolver.mu.Unlock()
	if b, err := json.MarshalIndent(m, "", " "); err == nil {
		if werr := atomicWriteFile(msXCacheFile, b, 0o644); werr != nil {
			noteWriteErr(msXCacheFile, werr)
		}
	}
}

// ─── protobuf 结构判题器（求解 X 用）────────────────────────────────────────

var (
	msTileRE = regexp.MustCompile(`^[0-9][mpsz]$`)
	msComboRE = regexp.MustCompile(`^([0-9][mpsz][|]?)+$`)
)

// tile 域字段名（liqi.json snake_case）
func msIsTileField(name string) bool {
	switch name {
	case "tile", "tiles", "dora", "doras", "hand", "hu_tile", "allplayertiles":
		return true
	}
	return false
}

// isScalarProtoType 是否为 protobuf 标量类型
func isScalarProtoType(typ string) bool {
	switch typ {
	case "uint32", "int32", "uint64", "int64", "sint32", "sint64",
		"fixed32", "sfixed32", "fixed64", "sfixed64", "float", "double",
		"bool", "enum":
		return true
	}
	return false
}

func msIsPrintable(b []byte) bool {
	for _, c := range b {
		if c < 0x20 && c != 0x09 {
			return false
		}
	}
	return true
}

// msResolveMsgType 把 liqi.json 的类型名解析为消息全名（找不到返回空）
func msResolveMsgType(typ string) string {
	if typ == "" || typ[0] == '.' {
		if len(typ) > 1 {
			typ = typ[1:]
		} else {
			return ""
		}
	}
	switch typ {
	case "uint32", "int32", "uint64", "int64", "sint32", "sint64",
		"fixed32", "sfixed32", "fixed64", "sfixed64", "float", "double",
		"bool", "string", "bytes":
		return ""
	}
	defs := getWireDefs()
	if _, ok := defs[typ]; ok {
		return typ
	}
	full := "lq." + typ
	if _, ok := defs[full]; ok {
		return full
	}
	return ""
}

// msValidateProto 判断 data 是否为 msgName 的合法 protobuf 编码（含语义域检查）。
// def 为 nil 时按 wire 格式 + 宽松规则校验（用于未知子消息）。
func msValidateProto(def *wireMsgDef, data []byte, depth int) bool {
	if depth > 6 {
		return false
	}
	pos := 0
	for pos < len(data) {
		tag, n := msUvarint(data[pos:])
		if n <= 0 {
			return false
		}
		pos += n
		fieldNum := tag >> 3
		wt := tag & 7
		if fieldNum == 0 {
			return false
		}

		var fd *wireFieldDef
		if def != nil {
			if f, ok := def.fields[fieldNum]; ok {
				fd = &f
			} else {
				// 模式外新字段：宽松透传（wire 格式合法即可）
				fd = nil
			}
		}

		switch wt {
		case wireVarint:
			_, n := msUvarint(data[pos:])
			if n <= 0 {
				return false
			}
			pos += n
		case wireFixed64:
			if pos+8 > len(data) {
				return false
			}
			pos += 8
		case wireFixed32:
			if pos+4 > len(data) {
				return false
			}
			pos += 4
		case wireBytes:
			l, n := msUvarint(data[pos:])
			// l 为 uint64：必须先做无符号比较再转 int，否则超长 varint（如 2^63）
			// 转 int 会溢出为负数，绕过边界检查导致切片 panic（语料实测触发过）
			if n <= 0 || l > uint64(len(data)-pos-n) {
				return false
			}
			body := data[pos+n : pos+n+int(l)]
			pos += n + int(l)
			if !msValidateBody(fd, body, depth) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// msValidateBody 校验 bytes 型字段的值域
func msValidateBody(fd *wireFieldDef, body []byte, depth int) bool {
	if fd == nil || fd.typ == "" {
		// 未知字段：合法子消息 或 可打印字符串 或 短载荷 均接受
		if len(body) == 0 || msValidateProto(nil, body, depth+1) || msIsPrintable(body) || len(body) <= 4 {
			return true
		}
		return false
	}
	typ := fd.typ
	if strings.HasPrefix(typ, "repeated:") {
		typ = typ[len("repeated:"):]
	}
	switch {
	case isScalarProtoType(typ):
		// 标量（含 packed repeated）：外层 wire 帧已保证边界，此处放行
		return true
	case typ == "string":
		s := string(body)
		if msIsTileField(fd.name) {
			return msTileRE.MatchString(s)
		}
		if fd.name == "combination" {
			return msComboRE.MatchString(s)
		}
		return msIsPrintable(body)
	case typ == "bytes":
		return true
	default:
		if sub := msResolveMsgType(typ); sub != "" {
			return msValidateProto(getWireDefs()[sub], body, depth+1)
		}
		// 解析不出类型：宽松
		return len(body) == 0 || msValidateProto(nil, body, depth+1) || msIsPrintable(body)
	}
}

// msUvarint 与 binary.Uvarint 一致但避免依赖
func msUvarint(data []byte) (uint64, int) {
	var x uint64
	var s uint
	for i, b := range data {
		if i >= 10 {
			return 0, -1
		}
		if b < 0x80 {
			return x | uint64(b)<<s, i + 1
		}
		x |= uint64(b&0x7f) << s
		s += 7
	}
	return 0, -1
}

// framesDecryptedTotal 累计解密成功的对局帧数（悬浮窗/管理页展示）
var framesDecryptedTotal int64

// framesDecryptFailedTotal 累计解密失败的对局 Action 帧数（v3.30 健康监控：
// 官方轮换密钥时唯一表象是失败率飙升 + 决策静默降级纯视觉，无显式报错）
var framesDecryptFailedTotal int64

// cryptoWindowStale 纯函数：5 分钟窗口计数是否构成"密钥疑似轮换"判定。
// 条件：对局帧增量 ≥20（样本充足）且解密成功占比 <20%。
func cryptoWindowStale(dOK, dFail, dAF int64) (stale bool, ratio float64) {
	if dAF < 20 || dOK+dFail == 0 {
		return false, 0
	}
	ratio = float64(dOK) / float64(dOK+dFail)
	return ratio < 0.2, ratio
}

// cryptoHealthLoop 解密成功率监控（v3.30，独立 goroutine）：每 5 分钟取一次
// 计数快照，窗口判定见 cryptoWindowStale。跳过启动首窗（基线）。由 runServer 启动。
func cryptoHealthLoop() {
	var prevOK, prevFail, prevAF int64
	first := true
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()
	for range ticker.C {
		ok := atomic.LoadInt64(&framesDecryptedTotal)
		fail := atomic.LoadInt64(&framesDecryptFailedTotal)
		af := atomic.LoadInt64(&gameFramesTotal)
		dOK, dFail, dAF := ok-prevOK, fail-prevFail, af-prevAF
		prevOK, prevFail, prevAF = ok, fail, af
		if first {
			first = false
			continue
		}
		if stale, ratio := cryptoWindowStale(dOK, dFail, dAF); stale {
			raiseAlert("crypto_stale", fmt.Sprintf(
				"对局帧解密成功率 %.0f%%（%d 成功/%d 失败）——加密密钥疑似轮换，决策已静默降级纯视觉，需重新逆向（crypto_layer.go）",
				ratio*100, dOK, dFail))
			color.HiRed("[加密] 解密成功率 %.0f%%（%d 成功/%d 失败），疑似密钥轮换", ratio*100, dOK, dFail)
		}
	}
}

// ─── 对外入口 ───────────────────────────────────────────────────────────────


// msConcreteFilter 用编译期 proto 定义做最终裁决：
// 通用 wire 判题器区分不了语义（如吃确认 67B 变体多候选 → 此前直接跳帧，
// 导致吃后无出牌决策）。这里对每个候选 X 尝试按具体消息类型反序列化 +
// tile 域校验，唯一命中即采信。
func msConcreteFilter(name string, ct []byte, cands []byte) ([]byte, bool) {
	if len(cands) <= 1 {
		return cands, len(cands) == 1
	}
	mt := proto.MessageType(name)
	if mt == nil {
		return cands, false // 未注册类型无从严格校验
	}
	// 唯一最大信息量裁决：真帧含 tile/operation 等丰富语义，错误密钥解出
	// 的壳消息信息量极低 —— 取信息量最高者，且须唯一（并列则放弃，保持保守）。
	type scored struct {
		x     byte
		score int
	}
	var survivors []scored
	for _, x := range cands {
		pt := msXorStream(ct, x)
		ptr := reflect.New(mt.Elem())
		pm, ok := ptr.Interface().(proto.Message)
		if !ok || proto.Unmarshal(pt, pm) != nil {
			continue // 严格反序列化失败 → 排除（不走动态兜底：兜底永不失败，无法裁决）
		}
		jb, err := jsonpbMarshaler.MarshalToString(pm)
		if err != nil || !msJSONTilesValid([]byte(jb)) {
			continue
		}
		s := msJSONContentScore([]byte(jb))
		if s <= 0 {
			continue // 全默认壳
		}
		survivors = append(survivors, scored{x, s})
	}
	if len(survivors) == 0 {
		return nil, false
	}
	// 找最大分
	maxScore := -1
	for _, sv := range survivors {
		if sv.score > maxScore {
			maxScore = sv.score
		}
	}
	var best []byte
	for _, sv := range survivors {
		if sv.score == maxScore {
			best = append(best, sv.x)
		}
	}
	return best, len(best) == 1
}

// msJSONContentScore 计算解码 JSON 的语义信息量（非默认叶子计数）。
// 错误密钥常解出合法但近乎全空的壳消息（如只剩 moqie:true）；真实对局
// 动作帧（含 tile/operation 等嵌套结构）信息量显著更高 —— 裁决器据此
// 取"唯一最大信息量"候选，天然排除壳消息（实战荣和邀请丢帧的根因修复）。
func msJSONContentScore(jb []byte) int {
	var m map[string]interface{}
	if json.Unmarshal(jb, &m) != nil {
		return -1
	}
	var score func(v interface{}) int
	score = func(v interface{}) int {
		switch t := v.(type) {
		case nil:
			return 0
		case bool:
			if t {
				return 1
			}
			return 0
		case float64:
			if t != 0 {
				return 1
			}
			return 0
		case string:
			if t != "" {
				return 1
			}
			return 0
		case []interface{}:
			n := 0
			for _, vv := range t {
				n += score(vv)
			}
			return n
		case map[string]interface{}:
			n := 0
			for _, vv := range t {
				n += score(vv)
			}
			return n
		}
		return 1
	}
	n := 0
	for _, v := range m {
		n += score(v)
	}
	return n
}

// msJSONTilesValid 校验解码 JSON 中 tile 类字段的值域（[0-9][mpsz]，0m=赤5）
var msJSONTileStrRe = regexp.MustCompile("^[0-9][mpsz]$")

func msJSONTilesValid(jb []byte) bool {
	var m map[string]interface{}
	if json.Unmarshal(jb, &m) != nil {
		return false
	}
	for _, k := range [6]string{"tile", "dora", "tiles", "doras", "combination", "paishou"} {
		switch v := m[k].(type) {
		case string:
			if k == "combination" {
				for _, part := range strings.Split(v, "|") {
					if part != "" && !msJSONTileStrRe.MatchString(part) {
						return false
					}
				}
			} else if !msJSONTileStrRe.MatchString(v) {
				return false
			}
		case []interface{}:
			for _, e := range v {
				s, ok := e.(string)
				if !ok || !msJSONTileStrRe.MatchString(s) {
					return false
				}
			}
		}
	}
	return true
}

// decryptActionData 解密 ActionPrototype.data，返回明文 protobuf 字节。
// 长度偏移 X 查表（内置 + 持久缓存）并带结构自检；未见过的长度用判题器自动求解，
// 多候选时跨帧交集收敛；缓存 X 失效（协议改版）自动重解。解不出返回 ok=false。
func decryptActionData(name string, ct []byte) ([]byte, bool) {
	if len(ct) == 0 {
		return nil, false
	}
	L := len(ct)
	def := getWireDefs()[name]
	valid := func(x byte) bool {
		if def != nil {
			return msValidateProto(def, msXorStream(ct, x), 0)
		}
		return msValidateProto(nil, msXorStream(ct, x), 0)
	}

	// 查表顺序：内置表优先于运行时缓存 —— 内置值经过语料全量验证，
	// 而运行时多候选收敛可能锁错（通用 wire 判题器无法区分语义），
	// 错误的缓存值不应遮蔽内置表。两者均带 valid 自检，协议改版自动失效重解。
	msSolver.mu.Lock()
	x, haveX := msSolver.solved[L]
	if bx, ok := msXTable[L]; ok {
		x, haveX = bx, true
	}
	cands := msSolver.candidates[L]
	msSolver.mu.Unlock()

	// 1) 缓存 / 内置表（带自检，失效自愈）
	if haveX && valid(x) {
		msSolver.mu.Lock()
		msSolver.solved[L] = x
		msSolver.mu.Unlock()
		return msXorStream(ct, x), true
	}

	// 2) 候选集交集收敛
	if len(cands) > 0 {
		var survivors []byte
		for _, cx := range cands {
			if valid(cx) {
				survivors = append(survivors, cx)
			}
		}
		// 多候选 → 具体消息结构裁决（修吃/碰确认带附加字段变体的跳帧问题）
		if sv, ok := msConcreteFilter(name, ct, survivors); ok {
			msSolver.mu.Lock()
			msSolver.solved[L] = sv[0]
			msSolver.mu.Unlock()
			msPersistXCache()
			return msXorStream(ct, sv[0]), true
		}
		msSolver.mu.Lock()
		msSolver.candidates[L] = survivors
		msSolver.mu.Unlock()
		if len(survivors) == 1 {
			msSolver.mu.Lock()
			msSolver.solved[L] = survivors[0]
			msSolver.mu.Unlock()
			msPersistXCache()
			return msXorStream(ct, survivors[0]), true
		}
		// 仍多候选：不猜。错解比不解更糟（如立直切牌 tile 解空喂进牌河）。
		return nil, false
	}

	// 3) 全量扫描求解 —— 候选池 = 严格反序列化通过 ∪ 通用校验通过。
	// 只用通用校验会漏掉「真 X 恰好过不了通用 wire 校验」的情况（字段模式漂移），
	// 并入严格反序列化兜底，最终由最大信息量裁决器唯一化。
	// v3.32 负缓存：密钥轮换期全部帧解密失败，无解长度若不缓存会每帧重复
	// 256×全量扫描（CPU 热点）——30 秒内只重试一次，解出即清
	msSolver.mu.Lock()
	if t, ok := msSolver.failAt[L]; ok && time.Now().UnixMilli()-t < 30000 {
		msSolver.mu.Unlock()
		return nil, false
	}
	msSolver.mu.Unlock()

	var all []byte
	seen := map[int]bool{}
	if mt := proto.MessageType(name); mt != nil {
		for xx := 0; xx < 256; xx++ {
			ptr := reflect.New(mt.Elem())
			pm, ok2 := ptr.Interface().(proto.Message)
			if ok2 && proto.Unmarshal(msXorStream(ct, byte(xx)), pm) == nil {
				all = append(all, byte(xx))
				seen[xx] = true
			}
		}
	}
	for xx := 0; xx < 256; xx++ {
		if !seen[xx] && valid(byte(xx)) {
			all = append(all, byte(xx))
		}
	}
	if len(all) == 0 {
		msSolver.mu.Lock()
		msSolver.failAt[L] = time.Now().UnixMilli() // 负缓存：30s 内不再全扫此长度
		msSolver.mu.Unlock()
		return nil, false
	}
	msSolver.mu.Lock()
	delete(msSolver.failAt, L) // 有解：清负缓存
	if len(all) == 1 {
		msSolver.solved[L] = all[0]
	} else {
		msSolver.candidates[L] = all // 多候选：先试具体结构裁决，不行再等交集收敛
	}
	msSolver.mu.Unlock()
	if len(all) == 1 {
		msPersistXCache()
		return msXorStream(ct, all[0]), true
	}
	if sv, ok := msConcreteFilter(name, ct, all); ok {
		msSolver.mu.Lock()
		msSolver.solved[L] = sv[0]
		msSolver.mu.Unlock()
		msPersistXCache()
		return msXorStream(ct, sv[0]), true
	}
	return nil, false // 仍多候选不猜，等收敛
}

// msDecryptWithX 指定 X 解密（测试用）
func msDecryptWithX(ct []byte, x byte) []byte {
	return msXorStream(ct, x)
}
