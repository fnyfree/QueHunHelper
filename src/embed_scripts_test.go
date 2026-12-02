package main

import (
	"encoding/hex"
	"strings"
	"testing"

	"github.com/fnyfree/QueHunHelper/platform/majsoul/proto/lq"
	"github.com/golang/protobuf/proto"
)

// TestEmbeddedScriptsSanity 内嵌 JS 结构完整性守卫：
// v3.7 曾因编辑事故删掉 embedBotJS 的 IIFE 收尾导致整段脚本静默失效
//（悬浮窗不显示、发送桥不存在）。此测试用括号平衡 + 首尾结构断言兜底。
func TestEmbeddedScriptsSanity(t *testing.T) {
	for name, src := range map[string]string{
		"embedBotJS": embedBotJS,
	} {
		s := strings.TrimSpace(src)
		if !strings.HasPrefix(s, "(function") {
			t.Errorf("%s: 应以 (function 开头", name)
		}
		if !strings.HasSuffix(s, "})();") {
			t.Errorf("%s: 应以 })(); 收尾（IIFE 闭合）", name)
		}
		var brace, paren int
		inStr := false
		var strCh byte
		for i := 0; i < len(s); i++ {
			c := s[i]
			if inStr {
				if c == strCh && (i == 0 || s[i-1] != '\\') {
					inStr = false
				}
				continue
			}
			if c == '\'' || c == '"' {
				inStr = true
				strCh = c
				continue
			}
			if c == '/' && i+1 < len(s) && s[i+1] == '/' {
				for i < len(s) && s[i] != '\n' {
					i++
				}
				continue
			}
			switch c {
			case '{':
				brace++
			case '}':
				brace--
			case '(':
				paren++
			case ')':
				paren--
			}
		}
		if brace != 0 || paren != 0 {
			t.Errorf("%s: 括号不平衡 brace=%d paren=%d（脚本将整体失效）", name, brace, paren)
		}
	}
}

// TestConcreteFilterDecrypt 合成加密帧验证多候选裁决器：
// 带 tingpais 等附加字段的副露确认变体（实战 67B 吃确认曾解不开 → 吃后卡住）
// 必须能被具体 proto + tile 域校验唯一恢复。
func TestConcreteFilterDecrypt(t *testing.T) {
	op := &lq.OptionalOperationList{
		Seat: 1,
		OperationList: []*lq.OptionalOperation{
			{Type: 1, Combination: []string{"2m", "5m"}},
		},
		TimeFixed: 5000,
	}
	msg := &lq.ActionChiPengGang{
		Seat:      2,
		Type:      0,
		Tiles:     []string{"3m", "4m", "2m"},
		Froms:     []uint32{1, 1, 0},
		Operation: op,
	}
	pt, err := proto.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}
	// 隔离求解器状态：语料测试可能留下同长度的候选缓存（不含本测试的 X），
	// 全量套件下会确定性污染本用例 —— 清掉重解。
	msSolver.mu.Lock()
	delete(msSolver.solved, len(pt))
	delete(msSolver.candidates, len(pt))
	msSolver.mu.Unlock()
	// 回归 2：实战抓包的荣和邀请帧（40B 立直宣言切牌变体，曾因壳消息候选
	// 并存被跳帧 → 荣和邀请丢失。裁决器取唯一最大信息量后必须可解）
	ctRon, _ := hex.DecodeString("cba28592be9764c2a1e8c7c5afb02fabfdb52c918dd98b46d414d46a8982163b0924610b47570344")
	msSolver.mu.Lock()
	delete(msSolver.solved, len(ctRon))
	delete(msSolver.candidates, len(ctRon))
	msSolver.mu.Unlock()
	ptRon, okRon := decryptActionData("lq.ActionDiscardTile", ctRon)
	if !okRon {
		t.Fatal("实战荣和邀请帧（40B 变体）解密失败 —— 壳消息候选骗过裁决器")
	}
	backRon := &lq.ActionDiscardTile{}
	if err := proto.Unmarshal(ptRon, backRon); err != nil || backRon.Tile != "2m" {
		t.Fatalf("荣和邀请帧语义不符: %+v err=%v", backRon, err)
	}
	foundRon := false
	if backRon.Operation != nil {
		for _, op := range backRon.Operation.OperationList {
			if op.Type == 9 {
				foundRon = true
			}
		}
	}
	if !foundRon {
		t.Fatal("解码结果缺少荣和操作（type=9）—— 荣和检测依赖此字段")
	}

	// 注意：真实协议中 X 由密文长度唯一决定（语料验证的不变量），
	// 故合成用例只用一个 X（同长度多 X 会污染求解器候选缓存）
	const x = byte(36)
	ct := msXorStream(pt, x)
	got, ok := decryptActionData("lq.ActionChiPengGang", ct)
	if !ok {
		t.Fatal("解密失败（吃确认变体跳帧 → 吃后卡住的根因）")
	}
	back := &lq.ActionChiPengGang{}
	if err := proto.Unmarshal(got, back); err != nil {
		t.Fatalf("恢复明文无法反序列化: %v", err)
	}
	if back.Seat != 2 || len(back.Tiles) != 3 || back.Tiles[2] != "2m" {
		t.Fatalf("语义不符: %+v", back)
	}
}
