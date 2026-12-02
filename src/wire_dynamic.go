package main

// wire_dynamic.go
// 通用 protobuf wire 解码器（无 schema 兜底）。
//
// 背景：新版雀魂客户端（Unity, v0.16+）修改了部分消息结构，编译期
// liqi.pb.go 按旧定义解析新帧会报 "cannot parse reserved wire type"。
// 本解码器直接按 protobuf wire 格式（字段号+wire type+值）解析，
// 字段名通过旧 liqi.json 的编号映射获得 —— 新增字段自动透传
// （field_N），消息结构变化也不会解析失败，彻底免疫版本漂移。
//
// 输出与 jsonpb EmitDefaults=false 风格一致的 map（snake_case 字段名，
// 省略零值），可无缝进入 majsoulMessage 分析管线。

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"
	"sync"

	"github.com/fnyfree/QueHunHelper/platform/majsoul/proto/lq"
)

// ─── liqi.json 字段定义加载 ───────────────────────────────────────────────────

type wireFieldDef struct {
	name string
	typ  string // "uint32","int32","bool","string","bytes",message 全名,"repeated:xxx"
}

type wireMsgDef struct {
	fields map[uint64]wireFieldDef // 字段号 → 定义
}

var (
	wireDefsMu sync.Once
	wireDefs   map[string]*wireMsgDef // "lq.ActionDiscardTile" → 定义
)

// loadWireDefs 从 liqi.json（protobuf.js 的 JSON 格式）加载消息字段映射；
// 若发布包内无外部文件则自动回退内置编译的 lq.EmbeddedLiqiJSON。
func loadWireDefs() map[string]*wireMsgDef {
	defs := map[string]*wireMsgDef{}
	data, err := os.ReadFile("platform/majsoul/proto/lq/liqi.json")
	if err != nil || len(data) == 0 {
		data = lq.EmbeddedLiqiJSON
	}
	if len(data) == 0 {
		return defs
	}
	var root map[string]interface{}
	if err := json.Unmarshal(data, &root); err != nil {
		return defs
	}
	// 递归遍历 nested 结构，收集所有 message
	var walk func(prefix string, node map[string]interface{})
	walk = func(prefix string, node map[string]interface{}) {
		if fields, ok := node["fields"].(map[string]interface{}); ok {
			def := &wireMsgDef{fields: map[uint64]wireFieldDef{}}
			for fname, fv := range fields {
				fm, ok := fv.(map[string]interface{})
				if !ok {
					continue
				}
				idNum, _ := toUint(fm["id"])
				if idNum == 0 {
					continue
				}
				typ, _ := fm["type"].(string)
				if _, isRep := fm["rule"].(string); isRep {
					typ = "repeated:" + typ
				}
				def.fields[idNum] = wireFieldDef{name: fname, typ: typ}
			}
			defs[prefix] = def
		}
		if nested, ok := node["nested"].(map[string]interface{}); ok {
			for name, nv := range nested {
				nm, ok := nv.(map[string]interface{})
				if !ok {
					continue
				}
				np := name
				if prefix != "" {
					np = prefix + "." + name
				}
				walk(np, nm)
			}
		}
	}
	walk("", root)
	return defs
}

func toUint(v interface{}) (uint64, bool) {
	switch x := v.(type) {
	case float64:
		return uint64(x), true
	case string:
		n, err := strconv.ParseUint(x, 10, 64)
		return n, err == nil
	case json.Number:
		n, err := x.Int64()
		return uint64(n), err == nil
	}
	return 0, false
}

// getWireDefs 惰性加载字段定义
func getWireDefs() map[string]*wireMsgDef {
	wireDefsMu.Do(func() {
		wireDefs = loadWireDefs()
	})
	return wireDefs
}

// ─── wire 格式解析 ───────────────────────────────────────────────────────────

const (
	wireVarint     = 0
	wireFixed64    = 1
	wireBytes      = 2
	wireStartGroup = 3 // 已废弃
	wireEndGroup   = 4 // 已废弃
	wireFixed32    = 5
)

// dynamicDecodeMessage 按 wire 格式解析消息，输出字段名→值的 map。
// msgName 形如 "lq.ActionDiscardTile"；未知消息也能解（字段名用 field_N）。
func dynamicDecodeMessage(msgName string, data []byte) (map[string]interface{}, error) {
	var def *wireMsgDef
	if d, ok := getWireDefs()[msgName]; ok {
		def = d
	}
	out := map[string]interface{}{}
	err := decodeWireFields(msgName, def, data, out)
	return out, err
}

func decodeWireFields(parentMsgName string, def *wireMsgDef, data []byte, out map[string]interface{}) error {
	pos := 0
	for pos < len(data) {
		tag, n := binary.Uvarint(data[pos:])
		if n <= 0 {
			return fmt.Errorf("bad tag at %d", pos)
		}
		pos += n
		fieldNum := tag >> 3
		wt := tag & 7
		if fieldNum == 0 {
			return fmt.Errorf("field 0 invalid")
		}

		var raw interface{}
		var rawBytes []byte
		switch wt {
		case wireVarint:
			v, n := binary.Uvarint(data[pos:])
			if n <= 0 {
				return fmt.Errorf("bad varint at %d", pos)
			}
			pos += n
			raw = v
		case wireFixed64:
			if pos+8 > len(data) {
				return fmt.Errorf("trunc fixed64")
			}
			raw = binary.LittleEndian.Uint64(data[pos:])
			pos += 8
		case wireFixed32:
			if pos+4 > len(data) {
				return fmt.Errorf("trunc fixed32")
			}
			raw = uint64(binary.LittleEndian.Uint32(data[pos:]))
			pos += 4
		case wireBytes:
			l, n := binary.Uvarint(data[pos:])
			// v3.31：l 为 uint64，超长 varint（如 2^63）转 int 变负数会让
			// 旧检查 pos+n+int(l)>len(data) 恒通过 → 切片越界 panic
			//（crypto_layer.go 同类 bug 曾实测触发）。改无符号比较；
			// Uvarint 消耗 n 字节保证 pos+n ≤ len(data)，减法不向下溢
			if n <= 0 {
				return fmt.Errorf("bad bytes varint at %d", pos)
			}
			if l > uint64(len(data)-pos-n) {
				return fmt.Errorf("bad bytes len at %d", pos)
			}
			rawBytes = data[pos+n : pos+n+int(l)]
			pos += n + int(l)
		default:
			return fmt.Errorf("unsupported wire type %d (field %d)", wt, fieldNum)
		}

		// 确定字段名与类型
		fname := fmt.Sprintf("field_%d", fieldNum)
		ftyp := ""
		isRepeated := false
		if def != nil {
			if fd, ok := def.fields[fieldNum]; ok {
				fname = fd.name
				ftyp = fd.typ
				if len(ftyp) > 9 && ftyp[:9] == "repeated:" {
					isRepeated = true
					ftyp = ftyp[9:]
				}
			}
		}

		// 值转换（含 proto3 packed repeated 标量数组解包，如 ActionNewRound.scores）
		if rawBytes != nil && isRepeated && isScalarProtoType(ftyp) {
			if elems, ok := decodePackedScalars(ftyp, rawBytes); ok {
				if cur, ok := out[fname].([]interface{}); ok {
					out[fname] = append(cur, elems...)
				} else {
					out[fname] = elems
				}
				continue
			}
		}

		var val interface{}
		if rawBytes != nil {
			val = convertBytesValue(parentMsgName, ftyp, rawBytes)
		} else {
			var numVal uint64
			switch x := raw.(type) {
			case uint64:
				numVal = x
			case float64:
				numVal = uint64(x)
			}
			val = convertScalarValue(ftyp, numVal)
		}

		// 写入（repeated 或标量覆盖/共存为列表）
		if isRepeated {
			switch cur := out[fname].(type) {
			case []interface{}:
				out[fname] = append(cur, val)
			case nil:
				out[fname] = []interface{}{val}
			default:
				out[fname] = []interface{}{cur, val}
			}
		} else {
			if _, exists := out[fname]; exists {
				// 同字段多次出现（未标 repeated）→ 转列表
				switch cur := out[fname].(type) {
				case []interface{}:
					out[fname] = append(cur, val)
				default:
					out[fname] = []interface{}{cur, val}
				}
			} else {
				out[fname] = val
			}
		}
	}
	return nil
}

// convertBytesValue 把 bytes 字段按定义类型转换（字符串/子消息）
func convertBytesValue(parentMsgName, typ string, b []byte) interface{} {
	switch {
	case typ == "string":
		return string(b)
	case typ == "bytes":
		return b
	case typ == "":
		// 无类型信息：优先尝试 UTF-8 字符串，否则尝试子消息
		if isUTF8(b) {
			return string(b)
		}
		if sub, err := tryDecodeSub("", "", b); err == nil {
			return sub
		}
		return b
	default:
		// 子消息（typ 可能为全名 "lq.OptionalOperationList" 或短名 "OptionalOperationList" / "CharacterGift"）
		fullName := typ
		if len(fullName) > 1 && fullName[0] == '.' {
			fullName = fullName[1:]
		}
		if sub, err := tryDecodeSub(parentMsgName, fullName, b); err == nil {
			return sub
		}
		// 子消息解析失败：可能是字符串被误判，退回原始 bytes
		if isUTF8(b) {
			return string(b)
		}
		return b
	}
}

func resolveWireMsgDef(parentMsgName, fullName string) (string, *wireMsgDef) {
	if fullName == "" {
		return "", nil
	}
	defs := getWireDefs()
	if d, ok := defs[fullName]; ok {
		return fullName, d
	}
	if parentMsgName != "" {
		cand := parentMsgName + "." + fullName
		if d, ok := defs[cand]; ok {
			return cand, d
		}
	}
	if !strings.HasPrefix(fullName, "lq.") {
		cand := "lq." + fullName
		if d, ok := defs[cand]; ok {
			return cand, d
		}
	}
	return fullName, nil
}

func tryDecodeSub(parentMsgName, fullName string, b []byte) (map[string]interface{}, error) {
	resolvedName, def := resolveWireMsgDef(parentMsgName, fullName)
	sub := map[string]interface{}{}
	if err := decodeWireFields(resolvedName, def, b, sub); err != nil {
		return nil, err
	}
	return sub, nil
}

// decodePackedScalars 解包 proto3 packed repeated 标量字段（varint / fixed32 / fixed64）
func decodePackedScalars(typ string, b []byte) ([]interface{}, bool) {
	var out []interface{}
	pos := 0
	switch typ {
	case "fixed32", "sfixed32", "float":
		if len(b)%4 != 0 {
			return nil, false
		}
		for pos < len(b) {
			v := uint64(binary.LittleEndian.Uint32(b[pos:]))
			pos += 4
			out = append(out, convertScalarValue(typ, v))
		}
		return out, true
	case "fixed64", "sfixed64", "double":
		if len(b)%8 != 0 {
			return nil, false
		}
		for pos < len(b) {
			v := binary.LittleEndian.Uint64(b[pos:])
			pos += 8
			out = append(out, convertScalarValue(typ, v))
		}
		return out, true
	default:
		// varint 类标量（int32/uint32/int64/uint64/sint32/sint64/bool/enum）
		for pos < len(b) {
			v, n := binary.Uvarint(b[pos:])
			if n <= 0 {
				return nil, false
			}
			pos += n
			out = append(out, convertScalarValue(typ, v))
		}
		return out, true
	}
}

func convertScalarValue(typ string, v uint64) interface{} {
	switch typ {
	case "bool":
		return v != 0
	case "int32", "sfixed32":
		return float64(int32(v))
	case "int64", "sfixed64":
		return float64(int64(v))
	case "sint32":
		return float64(int32((v >> 1) ^ -(v & 1)))
	case "sint64":
		return float64(int64((v >> 1) ^ -(v & 1)))
	case "uint32", "uint64", "fixed32", "fixed64":
		if v <= 0x7fffffffffffffff {
			return float64(v)
		}
		return v // 大数保留原值
	case "float":
		return float64(math.Float32frombits(uint32(v)))
	case "double":
		return math.Float64frombits(v)
	default:
		return float64(v)
	}
}

func isUTF8(b []byte) bool {
	if len(b) == 0 {
		return true
	}
	for _, c := range b {
		if c < 0x09 {
			return false
		}
		if c == 0x0b || c == 0x0c || (c >= 0x0e && c <= 0x1f) {
			return false
		}
	}
	// 尝试标准 UTF-8 校验
	s := string(b)
	for _, r := range s {
		if r == 0xFFFD {
			return false
		}
	}
	return true
}
