package main

// proto_bridge.go
// 将浏览器转发过来的雀魂 WebSocket 原始 protobuf 二进制帧解码为 JSON，
// 让现有 majsoulMessage 结构体（期待 JSON，字段名为 snake_case）可以继续工作。
//
// 帧格式：
//   data[0] = 类型字节（1=Notify, 2=Request, 3=Response）
//   Notify：  [1][lq.Wrapper序列化的bytes]
//   Request： [2][uint16 index (LE)][lq.Wrapper bytes]
//   Response：[3][uint16 index (LE)][lq.Wrapper bytes]
//
// Notify 特例：Name == "lq.ActionPrototype" 时，其 data 内部是另一个 proto 消息
//（通过 ActionPrototype.Name 指示具体类型），需再次解包。

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fnyfree/QueHunHelper/platform/majsoul/api"
	"github.com/fnyfree/QueHunHelper/platform/majsoul/proto/lq"
	"github.com/fatih/color"
	"github.com/golang/protobuf/jsonpb"
	"github.com/golang/protobuf/proto"
)

// jsonpbMarshaler 使用 OrigName=true 输出 snake_case 字段名（和 majsoulMessage 的 json tag 对齐）
var jsonpbMarshaler = &jsonpb.Marshaler{
	OrigName:     true,
	EmitDefaults: false,
}

// mustBoolFields 这些消息的关键布尔字段必须存在：
// jsonpb 的 EmitDefaults=false 会省略值为 false 的布尔字段，而下游
// majsoulRoundData 通过指针是否为 nil 来判断消息类型（如 IsDiscard 检查
// is_liqi != nil），字段缺失会导致消息被整个忽略、分析流程中断。
var mustBoolFields = map[string][]string{
	"lq.ActionDiscardTile":   {"is_liqi", "moqie", "zhenting", "is_wliqi"},
	"lq.ActionDealTile":      {"zhenting"},
	"lq.ActionNewRound":      {"al"},
	"lq.ActionChiPengGang":   {"zhenting"},
	"lq.ActionAnGangAddGang": {"zhenting"},
	"lq.ActionBaBei":         {"moqie", "zhenting"},
}

// mustNumberFields 这些消息的关键数字字段必须存在：
// jsonpb 同样会省略值为 0 的数字字段（如自家 seat=0、东一局 chang=0），
// 缺失后 IsSelfDraw / ParseInit 等判断将失效甚至空指针崩溃。
var mustNumberFields = map[string][]string{
	"lq.ActionNewRound":      {"chang", "ju", "ben"},
	"lq.ActionDealTile":      {"seat"},
	"lq.ActionDiscardTile":   {"seat"},
	"lq.ActionChiPengGang":   {"seat", "type"},
	"lq.ActionAnGangAddGang": {"seat", "type"},
	"lq.ActionBaBei":         {"seat"},
	"lq.PlayerLeaving":       {"seat"},
}

// ensureCriticalFields 把缺失的布尔/数字关键字段补为默认值（false / 0）
func ensureCriticalFields(jsonBytes []byte, name string) []byte {
	bools := mustBoolFields[name]
	numbers := mustNumberFields[name]
	if len(bools) == 0 && len(numbers) == 0 {
		return jsonBytes
	}
	var m map[string]interface{}
	if err := json.Unmarshal(jsonBytes, &m); err != nil {
		return jsonBytes
	}
	changed := false
	for _, f := range bools {
		if _, ok := m[f]; !ok {
			m[f] = false
			changed = true
		}
	}
	for _, f := range numbers {
		if _, ok := m[f]; !ok {
			m[f] = 0
			changed = true
		}
	}
	if !changed {
		return jsonBytes
	}
	out, err := json.Marshal(m)
	if err != nil {
		return jsonBytes
	}
	return out
}

// 请求上下文：(WebSocket 连接 ID, index) → (methodFullName, 响应类型的 proto.Message 原型)
// 按连接 ID 隔离，彻底消除 Lobby 与 Game 两条连接独立递增 uint16 序号造成的跨连接撞号。
type pendingReqKey struct {
	connID string
	idx    uint16
}

type pendingRequest struct {
	methodName string // e.g. "lq.Lobby.oauth2Login"
	respProto  proto.Message
	createdAt  time.Time
}

var (
	pendingMu       sync.Mutex
	pendingRequests = make(map[pendingReqKey]*pendingRequest)
)

// decodeMajsoulFrame 将浏览器发来的一帧 WebSocket 二进制数据解码为 JSON 字节（无连接 ID 兼容入口）。
// 返回 (jsonBytes, 消息名, error)。若帧类型无需处理（如刚收到 Request 的缓存），
// 则 jsonBytes 为 nil，error 也为 nil。
func decodeMajsoulFrame(data []byte) ([]byte, string, error) {
	return decodeMajsoulFrameWithConn("", data)
}

// decodeMajsoulFrameWithConn 按 WebSocket 连接 ID（CDP requestId）隔离请求/响应配对并解码帧。
func decodeMajsoulFrameWithConn(connID string, data []byte) ([]byte, string, error) {
	if len(data) < 1 {
		return nil, "", nil
	}

	switch data[0] {
	case api.MessageTypeNotify:
		if len(data) < 2 {
			return nil, "", nil
		}
		return decodeNotifyFrame(data[1:])

	case api.MessageTypeRequest:
		if len(data) < 4 {
			return nil, "", nil
		}
		cacheRequestWithConn(connID, data[1:3], data[3:])
		return nil, "", nil

	case api.MessageTypeResponse:
		if len(data) < 3 {
			return nil, "", nil
		}
		return decodeResponseFrameWithConn(connID, data[1:3], data[3:])
	}

	return nil, "", fmt.Errorf("unknown frame type 0x%02x", data[0])
}

// decodeNotifyFrame 解码 Notify 帧：unwrap → 若是 ActionPrototype 再 unwrap → jsonpb.Marshal
func decodeNotifyFrame(body []byte) ([]byte, string, error) {
	name, inner, err := api.UnwrapData(body)
	if err != nil {
		return nil, "", fmt.Errorf("notify UnwrapData: %w", err)
	}
	name = strings.TrimPrefix(name, ".")

	// ActionPrototype 包裹：解出内部真实 action
	if name == "lq.ActionPrototype" {
		ap := &lq.ActionPrototype{}
		if err := proto.Unmarshal(inner, ap); err != nil {
			return nil, "", fmt.Errorf("unmarshal ActionPrototype: %w", err)
		}
		innerName := strings.TrimPrefix(ap.Name, ".")
		if !strings.Contains(innerName, ".") {
			innerName = "lq." + innerName
		}
		jsonb, n, err := marshalProtoByName(innerName, ap.Data)
		if err == nil {
			feedRiverFromActionJSON(innerName, jsonb)
			return jsonb, n, nil
		}
		// data 无法按 protobuf 解析 → 新版客户端加密，走主密钥流解密后重试完整管线
		//（crypto_layer.go：pt[i]=ct[i]^((KS[i%9]+45*(i/9)+X[len])&0xFF)，详见 使用说明.md v3.6）
		//（帧计数由调用方 browser_embed 统一 mark，此处不再重复 +1）
		if pt, ok := decryptActionData(innerName, ap.Data); ok {
			if jsonb2, n2, err2 := marshalProtoByName(innerName, pt); err2 == nil {
				atomic.AddInt64(&framesDecryptedTotal, 1)
				feedRiverFromActionJSON(innerName, jsonb2)
				return jsonb2, n2, nil
			}
		}
		// v3.31：解密失败也要重置牌河——密钥轮换导致全帧解密失败时
		//（cryptoHealthLoop 的 crypto_stale 场景），riichi 与牌河跨局残留
		// 会让视觉循环从此永久防守。帧名是明文，仍可辨识 NewRound
		if strings.Contains(innerName, "ActionNewRound") {
			riverResetRound()
		}
		return nil, n, err
	}

	return marshalProtoByName(name, inner)
}

// feedRiverFromActionJSON 把成功解码的对局动作喂入牌河/立直跟踪（防守决策用）。
// 新版协议解密打通后，ActionNewRound 也能实时解码 → 新局自动重置牌河状态。
func feedRiverFromActionJSON(name string, jsonb []byte) {
	switch name {
	case "lq.ActionNewRound":
		riverResetRound()
	case "lq.ActionDiscardTile":
		var m map[string]interface{}
		if json.Unmarshal(jsonb, &m) == nil {
			seat, _ := m["seat"].(float64)
			tile, _ := m["tile"].(string)
			isLiqi, _ := m["is_liqi"].(bool)
			isWliqi, _ := m["is_wliqi"].(bool)
			riverFeed(int(seat), tile, isLiqi || isWliqi)
		}
	}
}

// cacheRequestWithConn 暂存 Request 的方法名与响应类型原型，以便收到 Response 时解码
func cacheRequestWithConn(connID string, indexBytes []byte, body []byte) {
	index := binary.LittleEndian.Uint16(indexBytes)

	methodName, inner, err := api.UnwrapData(body)
	if err != nil {
		return
	}
	// methodName 形如 ".lq.Lobby.oauth2Login"
	fullName := strings.TrimPrefix(methodName, ".")
	parts := strings.Split(fullName, ".")
	if len(parts) != 3 {
		return
	}
	clientName, method := parts[1], parts[2]
	_ = inner

	mt := lq.FindMethod(clientName, method)
	if mt == nil {
		return
	}
	respType := mt.Out(0)
	if respType == nil {
		return
	}
	respPtr := reflect.New(respType.Elem())
	pm, ok := respPtr.Interface().(proto.Message)
	if !ok {
		return
	}

	now := time.Now()
	key := pendingReqKey{connID: connID, idx: index}
	pendingMu.Lock()
	pendingRequests[key] = &pendingRequest{methodName: fullName, respProto: pm, createdAt: now}
	// 定期清理超龄未回包的陈旧请求，防内存增长与旧连接残留
	if len(pendingRequests) > 512 {
		for k, v := range pendingRequests {
			if now.Sub(v.createdAt) > 2*time.Minute {
				delete(pendingRequests, k)
			}
		}
	}
	pendingMu.Unlock()
}

// decodeResponseFrameWithConn 查找 Request 时缓存的响应类型，解码并输出 JSON
func decodeResponseFrameWithConn(connID string, indexBytes []byte, body []byte) ([]byte, string, error) {
	index := binary.LittleEndian.Uint16(indexBytes)
	key := pendingReqKey{connID: connID, idx: index}

	pendingMu.Lock()
	req, ok := pendingRequests[key]
	if ok {
		delete(pendingRequests, key)
	}
	pendingMu.Unlock()
	if !ok {
		// 启动前就已经产生的请求，无法配对
		return nil, "", nil
	}

	_, inner, err := api.UnwrapData(body)
	if err != nil {
		return nil, "", fmt.Errorf("response UnwrapData: %w", err)
	}
	if err := proto.Unmarshal(inner, req.respProto); err != nil {
		if respType := proto.MessageName(req.respProto); respType != "" {
			if dynMap, dynErr := dynamicDecodeMessage(respType, inner); dynErr == nil && len(dynMap) > 0 {
				if jb, jerr := json.Marshal(dynMap); jerr == nil {
					return jb, req.methodName, nil
				}
			}
		}
		return nil, "", fmt.Errorf("unmarshal response %s: %w", req.methodName, err)
	}
	// 对局内 RPC 被服务器拒绝时高亮告警
	if strings.Contains(req.methodName, ".FastTest.") {
		if errHolder, ok := req.respProto.(interface{ GetError() *lq.Error }); ok {
			if lqErr := errHolder.GetError(); lqErr != nil {
				color.HiRed("[协议层] ⚠ 服务器拒绝 %s: %s", req.methodName, lqErr.String())
			}
		}
	}
	jsonStr, err := jsonpbMarshaler.MarshalToString(req.respProto)
	if err != nil {
		return nil, "", fmt.Errorf("jsonpb marshal response %s: %w", req.methodName, err)
	}
	return []byte(jsonStr), req.methodName, nil
}

// marshalProtoByName 根据 proto 注册名（如 "lq.ActionDiscardTile"）反射生成实例并解码 + JSON 序列化。
// 编译期 proto 定义解析失败时（新版客户端改了消息结构），自动回退到
// 通用 wire 解码器（wire_dynamic.go），保证永不因版本漂移而失败。
func marshalProtoByName(name string, raw []byte) ([]byte, string, error) {
	mt := proto.MessageType(name)
	if mt != nil {
		ptr := reflect.New(mt.Elem())
		pm, ok := ptr.Interface().(proto.Message)
		if ok {
			if err := proto.Unmarshal(raw, pm); err == nil {
				jsonStr, err2 := jsonpbMarshaler.MarshalToString(pm)
				if err2 == nil {
					// 补齐关键的 false 布尔 / 0 数值字段（见 mustBoolFields / mustNumberFields 说明）
					return ensureCriticalFields([]byte(jsonStr), name), name, nil
				}
				// marshal 失败也走兜底
			} else {
				// 编译期定义解析失败 → 动态 wire 解码兜底
				if debugMode.Load() {
					fmt.Printf("[proto_bridge] 编译期解析 %s 失败(%v)，走动态解码\n", name, err)
				}
			}
		}
	}

	// 动态 wire 解码（未知消息 / 新版结构变更）
	m, err := dynamicDecodeMessage(name, raw)
	if err != nil {
		// 诊断：dump 原始字节
		hexLen := len(raw)
		if hexLen > 96 {
			hexLen = 96
		}
		return nil, name, fmt.Errorf("动态解码 %s 失败: %w [hex=%x len=%d]", name, err, raw[:hexLen], len(raw))
	}
	jsonBytes, err := json.Marshal(m)
	if err != nil {
		return nil, name, fmt.Errorf("json marshal 动态 %s: %w", name, err)
	}
	return ensureCriticalFields(jsonBytes, name), name, nil
}

// isLikelyBinaryMajsoulFrame 判断输入是否像 protobuf 二进制帧（而非 JSON）
func isLikelyBinaryMajsoulFrame(data []byte) bool {
	if len(data) < 2 {
		return false
	}
	// JSON 必然以 '{' 或 '[' 或空白开头
	first := data[0]
	if first == '{' || first == '[' || first == ' ' || first == '\t' || first == '\n' || first == '\r' {
		return false
	}
	// 二进制帧首字节固定为 1/2/3
	return first == api.MessageTypeNotify || first == api.MessageTypeRequest || first == api.MessageTypeResponse
}
