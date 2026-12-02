package main

// gamesync.go
// 断线重连盘面重建（v3.38，P3 段位场前置条件 #3）。
//
// 真人局断线后客户端自动重连并发送 .lq.FastTest.syncGame，服务器返回
// ResSyncGame.game_restore（GameSnapshot 全量快照 + 动作历史）；初次进局
// 的 ResEnterGame 同样携带。此前两者被静默忽略，且重连回灌的同局 NewRound
// 又被局身份防重丢弃（server.go v3.20 H1）——分析态彻底丢失 = 掉线丢局。
//
// 本文件用快照直接重建分析态。v3.38 最小可行范围（降级点均打日志）：
//   - 重建：座位、场/局/本、自家手牌（含赤5）、宝牌指示牌、各家牌河、
//     剩余牌数（手牌+牌河+副露+指示牌全量扣减）、立直（liqiposition>0
//     保守推断——宁漏勿误：漏判仅放松防守，误判会让鸣牌守卫与视觉循环
//     无谓只敢摸切）
//   - 不重建：副露的 model.Meld 明细（仅扣牌+isNaki 标记；影响役种/立直
//     判定精度，远好于丢局）、动作历史回放（快照已是终态）、各家中途分数
//     （决策用不到）、手切/摸切符号（快照无此信息，全记手切——防守用的
//     「现物=牌河出现过」不受符号影响）
//
// 并发：重建在 runAnalysisMajsoulMessageTask 消费者 goroutine 内执行
//（ResSyncGame/ResEnterGame 帧经分析队列投递），与既有帧分析天然串行。
//
// 已知边界（留档）：跨服务重启的重连（局身份表丢失）时，若服务器重放的
// NewRound 在重建之后到达，会把盘面 reset 回起手 13 张——该场景现状即
// 丢局，不因本修复恶化；单进程内的重连（绝大多数）由既有局身份防重
// 正确拦截重放。

import (
	"encoding/base64"
	"encoding/json"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/fnyfree/QueHunHelper/util"
	"github.com/fnyfree/QueHunHelper/util/model"
	"github.com/fatih/color"
)

// lastGameSyncAt 最近一次盘面重建时刻（unix ms）——panelDoingNext 的
// 「断线重连已重建」瞬时态与日志对账用
var lastGameSyncAt int64

// rebuildFromGameRestore 用同步快照重建分析态。快照缺失/非法返回 false
//（调用方仅记日志，不影响后续帧正常处理）。
func (h *mjHandler) rebuildFromGameRestore(gr *majsoulGameRestore) bool {
	if gr == nil || gr.Snapshot == nil || len(gr.Snapshot.Players) < 3 {
		return false
	}
	sn := gr.Snapshot
	d := h.majsoulRoundData

	// runServer 已建 roundData；防御早到帧/测试路径下的 nil（reset 需要它）
	if d.roundData == nil {
		d.roundData = newGame(d)
	}
	d.gameMode = gameModeMatch // calcAutoAction 仅对战模式出决策（reset 会保留）

	selfSeat := int(sn.IndexPlayer) & 3 // 防御：越界钳到 0-3
	d.selfSeat = selfSeat
	// v3.33 同款：全局分析座位同步（和牌判定/立直豁免的归位基准）
	setAnalysisSeat(selfSeat)

	playerNumber := len(sn.Players)
	if playerNumber > 4 {
		playerNumber = 4
	}
	d.playerNumber = playerNumber

	roundNumber := 4*int(sn.Chang) + int(sn.Ju)
	// 绝对庄家 = ju（绝对座位体系下东1局 ju=0 庄=0 号位，与 ParseInit 的
	// (4-selfSeat)%4 在 ju=0 时一致）；转相对：0=自家 1=下家 2=对家 3=上家
	dealer := (int(sn.Ju)-selfSeat+4)%4
	d.reset(roundNumber, int(sn.Ben), dealer)
	// reset/newRoundData 不初始化 numRedFives（正常流程由 ParseInit 赋值），
	// 重建路径手动补——测试实测漏配会越界 panic
	d.numRedFives = make([]int, 3)

	// 宝牌指示牌（reset 已清空，快照重补）
	for _, t := range sn.Doras {
		tile, _ := d.mustParseMajsoulTile(t)
		if tile >= 0 && tile < 34 {
			d.doraIndicators = append(d.doraIndicators, tile)
			d.descLeftCounts(tile)
		}
	}

	// 自家手牌（snapshot.hands 已是扣除副露后的手牌）
	d.handRedFives = [3]int{}
	d.lastDrawnTile34 = -1
	d.lastDrawnIsRed = false
	for _, t := range sn.Hands {
		tile, isRed := d.mustParseMajsoulTile(t)
		if tile < 0 || tile >= 34 {
			continue
		}
		d.counts[tile]++
		if isRed {
			d.numRedFives[tile/9]++
			if tile/9 < 3 {
				d.handRedFives[tile/9]++
			}
		}
		d.descLeftCounts(tile)
	}
	if len(sn.Hands)%3 == 2 && len(sn.Hands) > 0 {
		lastTile, lastRed := d.mustParseMajsoulTile(sn.Hands[len(sn.Hands)-1])
		d.lastDrawnTile34 = lastTile
		d.lastDrawnIsRed = lastRed
	}

	// 各家牌河 + 副露 + 立直（players 下标 = 绝对座位 → 相对 who）
	riverResetRound()
	pNum := 4
	if playerNumber == 3 {
		pNum = 3
	}
	var riverLens [4]int
	var parsedRivers [4][]int
	var reachTargetPos [4]int
	for i := range reachTargetPos {
		reachTargetPos[i] = -1
	}
	maxRiverLen := 0
	for abs, p := range sn.Players {
		if p == nil || abs < 0 || abs >= pNum {
			continue
		}
		who := (abs - selfSeat + 4) % 4
		pi := d.players[who]
		d.scores[who] = int(p.Score)
		// 立直保守推断：liqiposition>0（=0 无法与未立直区分）
		if p.Liqiposition > 0 {
			pi.isReached = true
			pi.canIppatsu = false
			riverSetRiichi(abs) // 并发安全写入 river（绝对座位）
		}
		for _, t := range p.Qipais {
			tile, _ := d.mustParseMajsoulTile(t)
			if tile < 0 || tile >= 34 {
				continue
			}
			pi.discardTiles = append(pi.discardTiles, tile)
			parsedRivers[abs] = append(parsedRivers[abs], tile)
			d.descLeftCounts(tile)
			riverFeed(abs, t, false)
			riverLens[abs]++
		}
		if len(parsedRivers[abs]) > maxRiverLen {
			maxRiverLen = len(parsedRivers[abs])
		}
		if pi.isReached && len(parsedRivers[abs]) > 0 {
			targetPos := int(p.Liqiposition) - 1
			if targetPos < 0 {
				targetPos = 0
			}
			if targetPos >= len(parsedRivers[abs]) {
				targetPos = len(parsedRivers[abs]) - 1
			}
			reachTargetPos[abs] = targetPos
		}
		for _, m := range p.Mings {
			if m == nil {
				continue
			}
			var mTiles []int
			containRed := false
			for _, t := range m.Tile {
				tile, isRed := d.mustParseMajsoulTile(t)
				if tile >= 0 && tile < 34 {
					d.descLeftCounts(tile)
					mTiles = append(mTiles, tile)
					if isRed {
						containRed = true
						if who == 0 && tile/9 < 3 {
							d.numRedFives[tile/9]++
						}
					}
				}
			}
			if len(mTiles) > 0 {
				mt := meldTypePon
				switch m.Type {
				case 0:
					mt = meldTypeChi
					sort.Ints(mTiles)
				case 1:
					mt = meldTypePon
				case 2:
					mt = meldTypeMinkan
				case 3:
					mt = meldTypeAnkan
				}
				pi.melds = append(pi.melds, &model.Meld{
					MeldType:       mt,
					Tiles:          mTiles,
					CalledTile:     mTiles[0],
					ContainRedFive: containRed,
				})
			}
			if m.Type != 3 { // 3=暗杠不算鸣牌（对齐 majsoulMeldTypeAnkan）
				pi.isNaki = true
			}
		}
	}

	// 按从庄家开始的轮次顺序交错重建 globalDiscardTiles，保证立直宣言位置 reachTileAtGlobal 的时序正确性
	dealerAbs := int(sn.Ju) % pNum
	if dealerAbs < 0 {
		dealerAbs = 0
	}
	for qi := 0; qi < maxRiverLen; qi++ {
		for step := 0; step < pNum; step++ {
			abs := (dealerAbs + step) % pNum
			if qi >= len(parsedRivers[abs]) {
				continue
			}
			who := (abs - selfSeat + 4) % 4
			pi := d.players[who]
			tile := parsedRivers[abs][qi]
			d.globalDiscardTiles = append(d.globalDiscardTiles, tile)
			gIdx := len(d.globalDiscardTiles) - 1
			pi.latestDiscardAtGlobal = gIdx
			if pi.isReached && pi.reachTileAtGlobal == -1 && qi == reachTargetPos[abs] {
				pi.reachTileAt = qi
				pi.reachTileAtGlobal = gIdx
			}
		}
	}

	d.msg = nil
	d.invalidateFrameCache()
	d.syncAtomicState()
	atomic.StoreInt64(&lastGameSyncAt, time.Now().UnixMilli())
	// AI/友房每局进局也有 enterGame 快照（起手 13 张、四家零牌河）——后续
	// ActionNewRound 会权威重置，重建只是无害的提前初始化；日志降级为
	// debug，避免每局刷「[重连]」误导排查。真正的断线重连（任一家有牌河）
	// 才高亮
	inProgress := riverLens[0]+riverLens[1]+riverLens[2]+riverLens[3] > 0
	if inProgress || debugMode.Load() {
		color.HiCyan("[重连] 盘面已重建：%d人 东/南%d局%d本%d、自家 %d 张、牌河 %d/%d/%d/%d、指示牌 %d 张",
			playerNumber, roundNumber/4+1, roundNumber%4+1, int(sn.Ben), len(sn.Hands),
			riverLens[0], riverLens[1], riverLens[2], riverLens[3], len(d.doraIndicators))
	}
	return true
}

// gameSyncRecent panelDoingNext 用：最近 60s 内是否发生过盘面重建
func gameSyncRecent() bool {
	last := atomic.LoadInt64(&lastGameSyncAt)
	return last > 0 && time.Since(time.UnixMilli(last)) < 60*time.Second
}

// replayRestoreFromActions 无 snapshot 时的权威重建：把 game_restore 的动作
// 历史（本局 NewRound 起的全部帧，protobuf base64）按序重放到全新盘面。
// 触发场景（实测）：主动 syncGame 自愈的响应只带 actions 不带 snapshot——
// 此前被"快照缺失"拒之门外，自愈失效（立直和牌窗口卡 18 秒事故的放大器）。
// 重放在消费者 goroutine 内串行执行，与快照重建同一并发契约；本帧不出决策。
func (h *mjHandler) replayRestoreFromActions(gr *majsoulGameRestore) bool {
	if gr == nil || len(gr.Actions) == 0 {
		return false
	}
	d := h.majsoulRoundData
	prevSkip := false
	if d.roundData != nil {
		prevSkip = d.skipOutput
	}
	// 全新盘面（NewRound 会权威重置座位/场局；SkipMessage 自愈 selfSeat）
	d.roundData = newGame(d)
	d.gameMode = gameModeMatch
	d.numRedFives = []int{0, 0, 0}
	d.skipOutput = true // 重放期间静默，避免刷屏 100+ 次完整何切分析拖慢自愈
	defer func() {
		if d.roundData != nil {
			d.skipOutput = prevSkip
		}
	}()

	riverResetRound()
	type decodedRestoreAct struct {
		name  string
		jsonb []byte
		msg   majsoulMessage
	}
	decoded := make([]decodedRestoreAct, 0, len(gr.Actions))
	for _, act := range gr.Actions {
		if act.Name == "" || act.Data == "" {
			continue
		}
		data, err := base64.StdEncoding.DecodeString(act.Data)
		if err != nil {
			continue
		}
		name := strings.TrimPrefix(act.Name, ".")
		if !strings.HasPrefix(name, "lq.") {
			name = "lq." + name
		}
		jsonb, _, err := marshalProtoByName(name, data)
		if err != nil {
			continue // 单帧解码失败（新协议/未知消息）：跳过继续逼近终态
		}
		var m majsoulMessage
		if err := json.Unmarshal(jsonb, &m); err != nil {
			continue
		}
		decoded = append(decoded, decodedRestoreAct{name: name, jsonb: jsonb, msg: m})
	}
	// 预扫描确定 selfSeat：避免 selfSeat==-1 时非庄家起手重放首巡错归座并冲毁 mjaiStream
	if d.selfSeat < 0 {
		for _, item := range decoded {
			m := item.msg
			if item.name == "lq.ActionNewRound" && m.Ju != nil {
				if len(d.normalTiles(m.Tiles)) == 14 {
					d.selfSeat = *m.Ju
					break
				}
			} else if item.name == "lq.ActionDealTile" && m.Seat != nil && (m.Tile != "" || m.Operation != nil) {
				d.selfSeat = *m.Seat
				break
			}
		}
	}

	applied := 0
	for i := range decoded {
		item := decoded[i]
		// 同步更新轻量牌河/立直追踪器（anyRiichi 防守判断依赖）
		feedRiverFromActionJSON(item.name, item.jsonb)
		if key := matchNewRoundKey(&item.msg); key != "" {
			roundIdentities.seenOrRecord(key)
		}
		d.msg = &item.msg
		// analysis() 内部自带 recover（逐帧隔离），重放中的展示层异常不中断
		_ = d.analysis()
		applied++
	}

	d.msg = nil
	d.msg = nil
	d.invalidateFrameCache()
	d.syncAtomicState()
	atomic.StoreInt64(&lastGameSyncAt, time.Now().UnixMilli())
	resetHandDrift()
	final := util.CountOfTiles34(d.counts)
	color.HiCyan("[重放重建] 已按动作历史重建：%d 个动作，终态自家 %d 张", applied, final)
	return applied > 0
}
