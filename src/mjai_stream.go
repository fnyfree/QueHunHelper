package main

// mjai_stream.go —— 雀魂真实对局帧 → 标准 MJAI 小局时间序列记录器
//
// 作用：
//   - 在每局 ActionNewRound 时建立 start_kyoku，后续按真实帧顺序追加
//     tsumo / dahai(含真实 tsumogiri) / reach / reach_accepted / chi / pon /
//     daiminkan / ankan / kakan / dora / nukidora。
//   - 相对座位约定：0=自家，1..playerNum-1=下家..上家；
//     他家摸牌以 pai="?" 脱敏表示，并采用“待实际动作到达时再落他家 tsumo”的策略
//     规避雀魂 ActionDealTile 中他家 seat 省略/置 0 的协议特征。
//   - 重连 syncGame 等缺开局信息场景保持 mjaiStream=nil，由 MJAIEngine 自动回退快照合成。

import (
	"sync/atomic"

	"github.com/fnyfree/QueHunHelper/engine"
	"github.com/fnyfree/QueHunHelper/util"
)

var globalMJAIKyokuSeq atomic.Uint64

type mjaiKyokuStream struct {
	kyokuID             uint64
	playerNum           int
	selfAbsSeat         int
	selfCounts          [34]int
	selfTotal           int
	pendingReachActor   int
	pendingOpponentDraw bool
	pendingDoras        []string
	doraSeen            int
	pons                map[int][][]string
	events              []map[string]interface{}
}

func majsoulTileToMJAI(s string) string {
	t34, isRed, ok := engine.MJAIToTile34(s)
	if !ok {
		return "?"
	}
	return engine.Tile34ToMJAI(t34, isRed)
}

func deakaMJAI(s string) string {
	switch s {
	case "5mr":
		return "5m"
	case "5pr":
		return "5p"
	case "5sr":
		return "5s"
	default:
		return s
	}
}

func (s *mjaiKyokuStream) relActor(absSeat int) int {
	if s.playerNum <= 0 {
		return 0
	}
	return ((absSeat % s.playerNum) - (s.selfAbsSeat % s.playerNum) + s.playerNum) % s.playerNum
}

func (s *mjaiKyokuStream) flushReachAccepted() {
	if s.pendingReachActor >= 0 {
		s.events = append(s.events, map[string]interface{}{
			"type":  "reach_accepted",
			"actor": s.pendingReachActor,
		})
		s.pendingReachActor = -1
	}
}

func (s *mjaiKyokuStream) emitNewDoras(doras []string) {
	for i := s.doraSeen; i < len(doras); i++ {
		if m := majsoulTileToMJAI(doras[i]); m != "?" {
			s.events = append(s.events, map[string]interface{}{
				"type":        "dora",
				"dora_marker": m,
			})
		}
		s.doraSeen = i + 1
	}
}

func (s *mjaiKyokuStream) recordPendingDoras(doras []string) {
	for i := s.doraSeen; i < len(doras); i++ {
		if m := majsoulTileToMJAI(doras[i]); m != "?" {
			s.pendingDoras = append(s.pendingDoras, m)
		}
		s.doraSeen = i + 1
	}
}

func (s *mjaiKyokuStream) flushPendingDoras() {
	for _, m := range s.pendingDoras {
		s.events = append(s.events, map[string]interface{}{
			"type":        "dora",
			"dora_marker": m,
		})
	}
	s.pendingDoras = nil
}

func (s *mjaiKyokuStream) flushPendingOpponentDraw(actor int) {
	if s.pendingOpponentDraw {
		s.flushReachAccepted()
		s.events = append(s.events, map[string]interface{}{
			"type":  "tsumo",
			"actor": actor,
			"pai":   "?",
		})
		s.flushPendingDoras()
		s.pendingOpponentDraw = false
	}
}

func (d *roundData) initMajsoulMJAIStream(hands []int) {
	if d == nil {
		return
	}
	d.mjaiStream = nil
	ms, ok := d.parser.(*majsoulRoundData)
	if !ok || ms == nil || ms.msg == nil || ms.selfSeat < 0 {
		return
	}
	pNum := d.playerNumber
	if pNum != 3 {
		pNum = 4
	}
	msg := ms.msg

	var rawTiles []string
	if msg.Tiles != nil {
		rawTiles = ms.normalTiles(msg.Tiles)
	} else {
		rawTiles = [][]string{msg.Tiles0, msg.Tiles1, msg.Tiles2, msg.Tiles3}[ms.selfSeat]
	}
	if len(rawTiles) < 13 {
		return
	}

	hero13 := make([]string, 13)
	for i := 0; i < 13; i++ {
		hero13[i] = majsoulTileToMJAI(rawTiles[i])
	}
	tehais := make([][]string, pNum)
	tehais[0] = hero13
	for p := 1; p < pNum; p++ {
		q := make([]string, 13)
		for i := range q {
			q[i] = "?"
		}
		tehais[p] = q
	}

	// 读取并按相对座位旋转 scores
	scores := make([]int, pNum)
	defScore := 25000
	if pNum == 3 {
		defScore = 35000
	}
	for i := 0; i < pNum; i++ {
		scores[i] = defScore
	}
	if arr, ok := msg.Scores.([]interface{}); ok && len(arr) >= pNum {
		for rel := 0; rel < pNum; rel++ {
			absSeat := (ms.selfSeat + rel) % pNum
			if fv, ok := arr[absSeat].(float64); ok {
				scores[rel] = int(fv)
			}
		}
	}

	var doras []string
	if len(msg.Doras) > 0 {
		doras = msg.Doras
	} else if msg.Dora != "" {
		doras = []string{msg.Dora}
	}
	firstMarker := "1m"
	if len(doras) > 0 {
		if m := majsoulTileToMJAI(doras[0]); m != "?" {
			firstMarker = m
		}
	}

	dealerAbs := 0
	if msg.Ju != nil {
		dealerAbs = *msg.Ju % pNum
	}
	oyaRel := (dealerAbs - ms.selfSeat + pNum) % pNum

	bakaze := "E"
	if d.roundWindTile >= 27 && d.roundWindTile <= 30 {
		bakaze = engine.Tile34ToMJAI(d.roundWindTile, false)
	}
	kyoku := d.roundNumber%4 + 1
	kyotaku := 0
	if msg.Liqibang != nil && *msg.Liqibang >= 0 {
		kyotaku = *msg.Liqibang
	}

	st := &mjaiKyokuStream{
		kyokuID:           globalMJAIKyokuSeq.Add(1),
		playerNum:         pNum,
		selfAbsSeat:       ms.selfSeat,
		pendingReachActor: -1,
		doraSeen:          len(doras),
		pons:              make(map[int][][]string),
		events:            make([]map[string]interface{}, 0, 64),
	}
	for i := 0; i < 13; i++ {
		if t34, _, okT := engine.MJAIToTile34(hero13[i]); okT && t34 >= 0 && t34 < 34 {
			st.selfCounts[t34]++
			st.selfTotal++
		}
	}
	st.events = append(st.events, map[string]interface{}{
		"type":        "start_kyoku",
		"bakaze":      bakaze,
		"kyoku":       kyoku,
		"honba":       d.benNumber,
		"kyotaku":     kyotaku,
		"oya":         oyaRel,
		"dora_marker": firstMarker,
		"scores":      scores,
		"tehais":      tehais,
	})
	for i := 1; i < len(doras); i++ {
		if m := majsoulTileToMJAI(doras[i]); m != "?" {
			st.events = append(st.events, map[string]interface{}{
				"type":        "dora",
				"dora_marker": m,
			})
		}
	}

	// 亲家开局第 14 张首摸：若自家为亲家则使用第 14 张明牌，若他家为亲家则补一条 ? 摸牌使手牌进入 14 态
	if len(rawTiles) >= 14 {
		p14 := majsoulTileToMJAI(rawTiles[13])
		if t34, _, okT := engine.MJAIToTile34(p14); okT && t34 >= 0 && t34 < 34 {
			st.selfCounts[t34]++
			st.selfTotal++
		}
		st.events = append(st.events, map[string]interface{}{
			"type":  "tsumo",
			"actor": 0,
			"pai":   p14,
		})
	} else if oyaRel != 0 {
		st.events = append(st.events, map[string]interface{}{
			"type":  "tsumo",
			"actor": oyaRel,
			"pai":   "?",
		})
	}
	_ = hands
	d.mjaiStream = st
}

func (d *roundData) recordMajsoulMJAIFrame() {
	if d == nil || d.mjaiStream == nil {
		return
	}
	ms, ok := d.parser.(*majsoulRoundData)
	if !ok || ms == nil || ms.msg == nil {
		return
	}
	msg := ms.msg
	st := d.mjaiStream
	if ms.selfSeat >= 0 && ms.selfSeat != st.selfAbsSeat {
		d.mjaiStream = nil
		return
	}

	switch {
	case ms.IsRoundWin() || ms.IsRyuukyoku() || msg.GameEndResult != nil || msg.NotifyGameEndResult != nil || msg.RawGameEndResult != nil:
		d.mjaiStream = nil
		return

	case ms.IsSelfDraw():
		if cnt := util.CountOfTiles34(d.counts); cnt > 0 && cnt%3 != 1 {
			d.mjaiStream = nil
			return
		}
		st.flushReachAccepted()
		st.flushPendingDoras()
		st.pendingOpponentDraw = false
		// 岭上自摸若同步翻出新宝牌指示牌，必须先 emit dora 再 emit tsumo，
		// 确保最终事件（带 can_act=true）仍为 tsumo，否则 libriichi 的 Dora 更新会清空 can_discard。
		st.emitNewDoras(msg.Doras)
		pai := majsoulTileToMJAI(msg.Tile)
		if pai == "?" {
			d.mjaiStream = nil
			return
		}
		if t34, _, okT := engine.MJAIToTile34(pai); okT && t34 >= 0 && t34 < 34 {
			st.selfCounts[t34]++
			st.selfTotal++
		}
		st.events = append(st.events, map[string]interface{}{
			"type":  "tsumo",
			"actor": 0,
			"pai":   pai,
		})

	case ms.IsDiscard():
		if msg.Seat == nil {
			return
		}
		actor := st.relActor(*msg.Seat)
		if actor == 0 {
			t34, _, okT := engine.MJAIToTile34(msg.Tile)
			if !okT || t34 < 0 || t34 >= 34 || st.selfCounts[t34] <= 0 || st.selfTotal%3 != 2 {
				d.mjaiStream = nil
				return
			}
			st.selfCounts[t34]--
			st.selfTotal--
			st.flushReachAccepted()
		} else {
			st.flushPendingOpponentDraw(actor)
		}
		isReach := msg.IsLiqi != nil && *msg.IsLiqi
		if !isReach && msg.IsWliqi != nil && *msg.IsWliqi {
			isReach = true
		}
		if isReach {
			st.events = append(st.events, map[string]interface{}{
				"type":  "reach",
				"actor": actor,
			})
			st.pendingReachActor = actor
		}
		pai := majsoulTileToMJAI(msg.Tile)
		if pai == "?" {
			d.mjaiStream = nil
			return
		}
		moqie := msg.Moqie != nil && *msg.Moqie
		st.events = append(st.events, map[string]interface{}{
			"type":      "dahai",
			"actor":     actor,
			"pai":       pai,
			"tsumogiri": moqie,
		})
		st.emitNewDoras(msg.Doras)

	case ms.IsOpen():
		if msg.Seat == nil {
			return
		}
		actor := st.relActor(*msg.Seat)
		rawTiles := ms.normalTiles(msg.Tiles)
		if len(rawTiles) == 1 {
			// 自家或他家加杠 / 暗杠
			if actor != 0 {
				st.flushPendingOpponentDraw(actor)
			} else {
				st.flushReachAccepted()
			}
			pai := majsoulTileToMJAI(rawTiles[0])
			plain := deakaMJAI(pai)
			if msg.Type == majsoulMeldTypeMinkanOrKakan {
				consumed := []string{plain, plain, plain}
				if pons := st.pons[actor]; len(pons) > 0 {
					for _, pTiles := range pons {
						if len(pTiles) == 3 && deakaMJAI(pTiles[0]) == plain {
							if pai == plain || st.playerNum == 3 {
								consumed = append([]string(nil), pTiles...)
							} else {
								// 四麻每种花色仅 1 张赤 5：加杠牌本身是赤 5 时，原碰副露均为普通 5
								consumed = []string{plain, plain, plain}
							}
							break
						}
					}
				}
				if actor == 0 {
					if t34, _, okT := engine.MJAIToTile34(pai); okT && t34 >= 0 && t34 < 34 {
						if st.selfCounts[t34] > 0 {
							st.selfCounts[t34]--
							st.selfTotal--
						}
					}
				}
				st.events = append(st.events, map[string]interface{}{
					"type":     "kakan",
					"actor":    actor,
					"pai":      pai,
					"consumed": consumed,
				})
			} else {
				consumed := []string{plain, plain, plain, plain}
				if st.playerNum == 3 && (plain == "5p" || plain == "5s") {
					redCount := 1
					suit := 1
					if plain == "5s" {
						suit = 2
					}
					if actor == 0 && len(d.handRedFives) == 3 {
						redCount = d.handRedFives[suit]
						if redCount < 0 {
							redCount = 0
						} else if redCount > 2 {
							redCount = 2
						}
					} else if len(d.numRedFives) == 3 && d.numRedFives[suit] >= 2 {
						redCount = 2
					}
					for r := 0; r < redCount && r < 4; r++ {
						consumed[r] = plain + "r"
					}
				} else if plain == "5m" || plain == "5p" || plain == "5s" {
					consumed = []string{plain + "r", plain, plain, plain}
				}
				if actor == 0 {
					if t34, _, okT := engine.MJAIToTile34(plain); okT && t34 >= 0 && t34 < 34 {
						rm := st.selfCounts[t34]
						st.selfCounts[t34] = 0
						st.selfTotal -= rm
					}
				}
				st.events = append(st.events, map[string]interface{}{
					"type":     "ankan",
					"actor":    actor,
					"consumed": consumed,
				})
			}
			st.emitNewDoras(msg.Doras)
			return
		}

		// 吃 / 碰 / 大明杠（由某家舍牌触发）
		st.flushReachAccepted()
		st.pendingOpponentDraw = false
		if len(msg.Froms) != len(rawTiles) || len(rawTiles) < 3 {
			d.mjaiStream = nil
			return
		}
		calledPai := ""
		target := -1
		consumed := make([]string, 0, len(rawTiles)-1)
		allTiles := make([]string, 0, len(rawTiles))
		for i, fromAbs := range msg.Froms {
			mTile := majsoulTileToMJAI(rawTiles[i])
			allTiles = append(allTiles, mTile)
			if fromAbs != *msg.Seat && target == -1 {
				target = st.relActor(fromAbs)
				calledPai = mTile
			} else {
				consumed = append(consumed, mTile)
			}
		}
		if calledPai == "" || target < 0 {
			d.mjaiStream = nil
			return
		}
		if len(rawTiles) == 4 {
			st.events = append(st.events, map[string]interface{}{
				"type":     "daiminkan",
				"actor":    actor,
				"target":   target,
				"pai":      calledPai,
				"consumed": consumed,
			})
		} else {
			t0, _, _ := engine.MJAIToTile34(allTiles[0])
			t1, _, _ := engine.MJAIToTile34(allTiles[1])
			evType := "chi"
			if t0 == t1 {
				evType = "pon"
				st.pons[actor] = append(st.pons[actor], allTiles)
			}
			st.events = append(st.events, map[string]interface{}{
				"type":     evType,
				"actor":    actor,
				"target":   target,
				"pai":      calledPai,
				"consumed": consumed,
			})
		}
		if actor == 0 {
			for _, cs := range consumed {
				if t34, _, okT := engine.MJAIToTile34(cs); okT && t34 >= 0 && t34 < 34 && st.selfCounts[t34] > 0 {
					st.selfCounts[t34]--
					st.selfTotal--
				}
			}
		}
		st.emitNewDoras(msg.Doras)

	case ms.IsNukiDora():
		if msg.Seat == nil {
			return
		}
		actor := st.relActor(*msg.Seat)
		if actor != 0 {
			st.flushPendingOpponentDraw(actor)
		} else {
			st.flushReachAccepted()
			if st.selfCounts[30] > 0 {
				st.selfCounts[30]--
				st.selfTotal--
			}
		}
		st.events = append(st.events, map[string]interface{}{
			"type":  "nukidora",
			"actor": actor,
			"pai":   "N",
		})
		st.emitNewDoras(msg.Doras)

	case msg.Seat != nil && msg.Content == "" && msg.Zhenting != nil && msg.Tile == "" && msg.Moqie == nil && msg.IsLiqi == nil && msg.Tiles == nil && msg.Hules == nil && len(msg.RawFriendChange) == 0 && msg.SeatList == nil && msg.ReadyIDList == nil && msg.GameEndResult == nil && msg.NotifyGameEndResult == nil && msg.RawGameEndResult == nil && msg.Al == nil && msg.Scores == nil:
		// 他家摸牌帧（Majsoul 协议常把 seat 置为 0/脱敏），只标记录态，待该家实际出牌/暗杠/加杠/拔北时以真实 actor 补 emit tsumo；
		// 必须排在 ms.IsNewDora() 之前，否则他家岭上摸牌携带新 dora 时会被 IsNewDora 截断。
		st.pendingOpponentDraw = true
		st.recordPendingDoras(msg.Doras)

	case ms.IsNewDora():
		st.emitNewDoras(msg.Doras)
	}
}

func (d *roundData) snapshotMJAIStream() (uint64, []map[string]interface{}) {
	if d == nil || d.mjaiStream == nil || len(d.mjaiStream.events) == 0 {
		return 0, nil
	}
	st := d.mjaiStream
	out := make([]map[string]interface{}, len(st.events))
	copy(out, st.events)
	return st.kyokuID, out
}
