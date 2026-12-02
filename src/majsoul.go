package main

import (
	"encoding/json"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/fnyfree/QueHunHelper/platform/majsoul/proto/lq"
	"github.com/fnyfree/QueHunHelper/util"
	"github.com/fnyfree/QueHunHelper/util/model"
	"github.com/fatih/color"
	"sort"
)

type majsoulMessage struct {
	// 对应到服务器用户数据库中的ID，该值越小表示您的注册时间越早
	//（ResLogin 等登录响应携带，用于账号识别与学习）
	AccountID int `json:"account_id"`

	// 友人列表
	Friends lq.FriendList `json:"friends"`

	// 新获取到的牌谱基本信息列表
	RecordBaseInfoList []*majsoulRecordBaseInfo `json:"record_list"`

	// ResAuthGame
	// {"seat_list":[x,x,x,x],"is_game_start":false,"game_config":{"category":1,"mode":{"mode":1,"ai":true,"detail_rule":{"time_fixed":60,"time_add":0,"dora_count":3,"shiduan":1,"init_point":25000,"fandian":30000,"bianjietishi":true,"ai_level":1,"fanfu":1}},"meta":{"room_id":18269}},"ready_id_list":[0,0,0]}
	IsGameStart *bool              `json:"is_game_start"` // false=新游戏，true=重连
	SeatList    []int              `json:"seat_list"`
	ReadyIDList []int              `json:"ready_id_list"`
	GameConfig  *majsoulGameConfig `json:"game_config"`

	// NotifyPlayerLoadGameReady
	//ReadyIDList []int `json:"ready_id_list"`

	// ActionNewRound
	// {"chang":0,"ju":0,"ben":0,"tiles":["1m","3m","7m","3p","6p","7p","6s","1z","1z","2z","3z","4z","7z"],"dora":"6m","scores":[25000,25000,25000,25000],"liqibang":0,"al":false,"md5":"","left_tile_count":69}
	MD5    string      `json:"md5"`
	Al     *bool       `json:"al"`
	Chang  *int        `json:"chang"`
	Ju     *int        `json:"ju"`
	Ben    *int        `json:"ben"`
	Tiles  interface{} `json:"tiles"` // 一般情况下为 []interface{}, interface{} 即 string，但是暗杠的情况下，该值为一个 string
	Dora     string      `json:"dora"`
	Scores   interface{} `json:"scores"`
	Liqibang *int        `json:"liqibang"`

	// RecordNewRound
	Tiles0 []string `json:"tiles0"`
	Tiles1 []string `json:"tiles1"`
	Tiles2 []string `json:"tiles2"`
	Tiles3 []string `json:"tiles3"`

	// ActionDealTile
	// {"seat":1,"tile":"5m","left_tile_count":23,"operation":{"seat":1,"operation_list":[{"type":1}],"time_add":0,"time_fixed":60000},"zhenting":false}
	// 他家暗杠后的摸牌
	// {"seat":1,"left_tile_count":3,"doras":["7m","0p"],"zhenting":false}
	Seat          *int     `json:"seat"`
	Tile          string   `json:"tile"`
	Doras         []string `json:"doras"` // 暗杠摸牌了，同时翻出杠宝牌指示牌
	LeftTileCount *int     `json:"left_tile_count"`

	// ActionDiscardTile
	// {"seat":0,"tile":"5z","is_liqi":false,"moqie":true,"zhenting":false,"is_wliqi":false}
	// {"seat":0,"tile":"1z","is_liqi":false,"operation":{"seat":1,"operation_list":[{"type":3,"combination":["1z|1z"]}],"time_add":0,"time_fixed":60000},"moqie":false,"zhenting":false,"is_wliqi":false}
	// 吃 碰 和
	// {"seat":0,"tile":"6p","is_liqi":false,"operation":{"seat":1,"operation_list":[{"type":2,"combination":["7p|8p"]},{"type":3,"combination":["6p|6p"]},{"type":9}],"time_add":0,"time_fixed":60000},"moqie":false,"zhenting":true,"is_wliqi":false}
	IsLiqi    *bool             `json:"is_liqi"`
	IsWliqi   *bool             `json:"is_wliqi"`
	Moqie     *bool             `json:"moqie"`
	Zhenting  *bool             `json:"zhenting"`
	Content   string            `json:"content"`
	Operation *majsoulOperation `json:"operation"`

	// ActionChiPengGang || ActionAnGangAddGang
	// 他家吃 {"seat":0,"type":0,"tiles":["2s","3s","4s"],"froms":[0,0,3],"zhenting":false}
	// 他家碰 {"seat":1,"type":1,"tiles":["1z","1z","1z"],"froms":[1,1,0],"operation":{"seat":1,"operation_list":[{"type":1,"combination":["1z"]}],"time_add":0,"time_fixed":60000},"zhenting":false,"tingpais":[{"tile":"4m","zhenting":false,"infos":[{"tile":"6s","haveyi":true},{"tile":"6p","haveyi":true}]},{"tile":"7m","zhenting":false,"infos":[{"tile":"6s","haveyi":true},{"tile":"6p","haveyi":true}]}]}
	// 他家大明杠 {"seat":2,"type":2,"tiles":["3z","3z","3z","3z"],"froms":[2,2,2,0],"zhenting":false}
	// 他家加杠 {"seat":2,"type":2,"tiles":"3z"}
	// 他家暗杠 {"seat":2,"type":3,"tiles":"3s"}
	Type  int   `json:"type"`
	Froms []int `json:"froms"`

	// ActionLiqi

	// ActionHule
	Hules []struct {
		Seat          int  `json:"seat"`
		Zimo          bool `json:"zimo"`
		PointRong     int  `json:"point_rong"`
		PointZimoQin  int  `json:"point_zimo_qin"`
		PointZimoXian int  `json:"point_zimo_xian"`
	} `json:"hules"`

	// ActionNoTile / ActionLiuJu
	Liujumanguan  *bool         `json:"liujumanguan"`
	NoTilePlayers []interface{} `json:"players"`
	Gameend       *bool         `json:"gameend"`

	// ActionBabei

	// ActionEndGame（对局结束）
	// {"game_end_result":{"players":[{"seat":0,"total_point":8000,"part_point_1":8000},...]}}
	GameEndResult *majsoulGameEndResult `json:"game_end_result"`

	// NotifyGameEndResult（含好感值增量）
	// 原始 protobuf 解码后形如 {"result":{"players":[...]}}（字段直接在顶层，无包装键）
	NotifyGameEndResult *struct {
		Result *majsoulGameEndResult `json:"result"`
	} `json:"notify_game_end_result"`
	// 注意：proto 消息体 {"result":{...}} 的 result 值就是 GameEndResult 本体
	//（曾误写成双层包装 struct{Result}，内层键不存在恒为 nil）
	RawGameEndResult *majsoulGameEndResult `json:"result"`

	// NotifyRoomFriendStateChange / NotifyFriendStateChange（好感变化）
	// 原始 protobuf 解码后形如 {"target_id":xxx,"state":{"friendship":{"cur_friendship":120,"delta_friendship":5}}}
	NotifyFriendChange *struct {
		State *struct {
			Friendship *struct {
				CurFriendship   int `json:"cur_friendship"`
				DeltaFriendship int `json:"delta_friendship"`
			} `json:"friendship"`
		} `json:"state"`
	} `json:"notify_friend_change"`
	// RawFriendChange 使用 json.RawMessage 兼容 NotifyPlayerConnectionState 的顶层 string "state":"READY"
	RawFriendChange json.RawMessage `json:"state"`

	// NotifyGameFinishReward（终局奖励：角色好感经验增量）
	// 兼容标准 proto JSON（character_gift.add）与动态 wire 解析兜底（field_5.field_3）
	CharacterGift *struct {
		Origin int `json:"origin"`
		Final  int `json:"final"`
		Add    int `json:"add"`
		Field3 int `json:"field_3"`
	} `json:"character_gift"`
	RawFinishField2 json.RawMessage `json:"field_2"`
	RawFinishField3 json.RawMessage `json:"field_3"`
	RawFinishField5 *struct {
		Field1 int `json:"field_1"`
		Field2 int `json:"field_2"`
		Field3 int `json:"field_3"`
		Field4 int `json:"field_4"`
	} `json:"field_5"`

	// ResSyncGame / ResEnterGame 的 game_restore（v3.38 断线重连盘面重建，
	// P3 段位场前置 #3）。此前掉线后该帧被静默忽略、重放的同局 NewRound 又被
	// 局身份防重丢弃 → 分析态彻底丢失 = 掉线丢局。字段名对齐 jsonpb
	// OrigName（snake_case）；快照数字字段省略 0 值（EmitDefaults=false），
	// 用非指针类型容忍缺失
	GameRestore *majsoulGameRestore `json:"game_restore"`
}

// majsoulGameRestore 断线重连/进局快照（GameRestore{snapshot, actions, ...}
// 的本地映射。注意：主动 syncGame（非客户端重连）的响应只有 actions 历史、
// 没有 snapshot——由 replayRestoreFromActions 重放重建（v3.39-5））
type majsoulGameRestore struct {
	Snapshot *majsoulGameSnapshot   `json:"snapshot"`
	Actions  []majsoulRestoreAction `json:"actions"`
}

// majsoulRestoreAction GameAction：name 如 "ActionNewRound"（无 lq. 前缀），
// data 为对应 Action 消息的 protobuf base64（已解密）
type majsoulRestoreAction struct {
	Name string `json:"name"`
	Data string `json:"data"`
}

// majsoulGameSnapshot GameSnapshot 本地映射（hands 已是扣除副露后的手牌）
type majsoulGameSnapshot struct {
	Chang         uint32                   `json:"chang"`
	Ju            uint32                   `json:"ju"`
	Ben           uint32                   `json:"ben"`
	IndexPlayer   uint32                   `json:"index_player"`
	LeftTileCount uint32                   `json:"left_tile_count"`
	Hands         []string                 `json:"hands"`
	Doras         []string                 `json:"doras"`
	Liqibang      uint32                   `json:"liqibang"`
	Players       []*majsoulPlayerSnapshot `json:"players"`
}

// majsoulPlayerSnapshot PlayerSnapshot 本地映射（座位下标 = 绝对座位）
type majsoulPlayerSnapshot struct {
	Score        int32                 `json:"score"`
	Liqiposition int32                 `json:"liqiposition"` // 立直宣言牌位置（0 无法与未立直区分）
	Tilenum      uint32                `json:"tilenum"`
	Qipais       []string              `json:"qipais"`
	Mings        []*majsoulSnapshotFulu `json:"mings"`
}

// majsoulSnapshotFulu 快照副露（type 枚举对齐 majsoulMeldType*：0吃/1碰/
// 2大明杠加杠/3暗杠）
type majsoulSnapshotFulu struct {
	Type uint32   `json:"type"`
	Tile []string `json:"tile"`
	From []uint32 `json:"from"`
}

// majsoulOperation 对局中可执行的操作（来自 ActionDealTile / ActionDiscardTile 等的 operation 字段）
// operation_list 中 type 的含义（lq.OptionalOperation）：
//
//	1=切牌 2=吃 3=碰 4=暗杠 5=大明杠 6=加杠 7=立直 8=自摸和 9=荣和 10=九种九牌
type majsoulOperation struct {
	Seat          int                    `json:"seat"`
	OperationList []majsoulOperationItem `json:"operation_list"`
}

type majsoulOperationItem struct {
	Type        int      `json:"type"`
	Combination []string `json:"combination"`
}

const (
	majsoulMeldTypeChi = iota
	majsoulMeldTypePon
	majsoulMeldTypeMinkanOrKakan
	majsoulMeldTypeAnkan
)

type majsoulRoundData struct {
	*roundData

	originJSON string
	msg        *majsoulMessage

	selfSeat       int // 自家初始座位：0-第一局的东家 1-第一局的南家 2-第一局的西家 3-第一局的北家
	localAccountID int // 离线日志重放时的本地账号 ID，不污染全局 config
}

func (d *majsoulRoundData) normalTiles(tiles interface{}) (majsoulTiles []string) {
	_tiles, ok := tiles.([]interface{})
	if !ok {
		_tile, ok := tiles.(string)
		if !ok {
			panic(fmt.Sprintln("[normalTiles] 解析错误", tiles))
		}
		return []string{_tile}
	}

	majsoulTiles = make([]string, len(_tiles))
	for i, _tile := range _tiles {
		_t, ok := _tile.(string)
		if !ok {
			panic(fmt.Sprintln("[normalTiles] 解析错误", tiles))
		}
		majsoulTiles[i] = _t
	}
	return majsoulTiles
}

func (d *majsoulRoundData) parseWho(seat int) int {
	// 转换成 0=自家, 1=下家, 2=对家, 3=上家
	// 对三麻四麻均适用
	who := (seat + d.dealer - d.roundNumber%4 + 4) % 4
	return who
}

func (d *majsoulRoundData) mustParseMajsoulTile(humanTile string) (tile34 int, isRedFive bool) {
	tile34, isRedFive, err := util.StrToTile34(humanTile)
	if err != nil {
		panic(err)
	}
	return
}

func (d *majsoulRoundData) mustParseMajsoulTiles(majsoulTiles []string) (tiles []int, numRedFive int) {
	tiles = make([]int, len(majsoulTiles))
	for i, majsoulTile := range majsoulTiles {
		var isRedFive bool
		tiles[i], isRedFive = d.mustParseMajsoulTile(majsoulTile)
		if isRedFive {
			numRedFive++
		}
	}
	return
}

func (d *majsoulRoundData) isNewDora(doras []string) bool {
	return len(doras) > len(d.doraIndicators)
}

func (d *majsoulRoundData) GetDataSourceType() int {
	return dataSourceTypeMajsoul
}

func (d *majsoulRoundData) GetSelfSeat() int {
	return d.selfSeat
}

func (d *majsoulRoundData) GetMessage() string {
	return d.originJSON
}

func (d *majsoulRoundData) syncSelfSeat(seat int) {
	if seat < 0 || seat > 3 {
		return
	}
	d.selfSeat = seat
	if d.roundData == nil || !d.offlineReplay {
		setAnalysisSeat(seat)
	}
	if d.roundData != nil {
		d.dealer = (4 - seat + d.roundNumber) % 4
		for i := 0; i < len(d.players) && i < 4; i++ {
			d.players[i].selfWindTile = 27 + (4-d.dealer+i)%4
		}
		if d.playerNumber == 3 && len(d.players) == 4 {
			d.players = modifySanninPlayerInfoList(d.players, d.roundNumber)
		}
	}
}

func (d *majsoulRoundData) SkipMessage() bool {
	msg := d.msg
	if msg == nil {
		return true
	}

	// 动态自愈座位与对战模式（服务在对局中途重启、错过 ResLogin/ResAuthGame 时自动恢复）：
	// 1) 任何带明文 Tile 的摸牌帧（ActionDealTile），只有自家摸牌才下发明文 Tile，Seat 必为自家绝对座位；
	// 2) 当 selfSeat 未知 (<0) 且收到带 Operation 的帧时，Operation.Seat 为自家绝对座位；
	// 3) 当 selfSeat 未知 (<0) 且收到 14 张起手的 ActionNewRound 时，Ju 即为自家绝对座位（亲家）。
	if msg.Seat != nil && msg.Tile != "" && msg.Moqie == nil && *msg.Seat >= 0 && *msg.Seat <= 3 {
		if d.selfSeat < 0 || d.selfSeat != *msg.Seat {
			d.syncSelfSeat(*msg.Seat)
		}
		d.gameMode = gameModeMatch
	} else if msg.Operation != nil && msg.Operation.Seat >= 0 && msg.Operation.Seat <= 3 {
		if d.selfSeat < 0 {
			d.syncSelfSeat(msg.Operation.Seat)
		}
		d.gameMode = gameModeMatch
	} else if msg.Chang != nil && msg.Ju != nil && msg.Tiles != nil {
		d.gameMode = gameModeMatch
		if d.selfSeat < 0 {
			if len(d.normalTiles(msg.Tiles)) == 14 && *msg.Ju >= 0 && *msg.Ju <= 3 {
				d.syncSelfSeat(*msg.Ju)
			} else {
				d.syncSelfSeat(currentAnalysisSeat())
			}
		}
	}

	isOffline := d.roundData != nil && d.offlineReplay

	// 没有账号且非对局内动作帧时 skip
	if !isOffline && gameConf.getActiveMajsoulAccountID() == -1 && d.gameMode != gameModeMatch {
		return true
	}

	// TODO: 重构
	if msg.SeatList != nil {
		if isOffline {
			d.gameMode = gameModeMatch
			if msg.GameConfig != nil && msg.GameConfig.Meta != nil && d.roundData != nil {
				d.offlineModeID = msg.GameConfig.Meta.ModeID
			} else if d.roundData != nil {
				d.offlineModeID = 0
			}
		} else {
			if msg.GameConfig != nil && msg.GameConfig.Meta != nil {
				setCurrentRoomModeID(msg.GameConfig.Meta.ModeID)
			} else {
				setCurrentRoomModeID(0)
			}
			// 特判古役模式
			isGuyiMode := msg.GameConfig.isGuyiMode()
			util.SetConsiderOldYaku(isGuyiMode)
			if isGuyiMode {
				color.HiGreen("古役模式已开启")
			}
		}
	} else {
		// msg.SeatList 必须为 nil
		if msg.ReadyIDList != nil && !isOffline && !d.skipOutput {
			// 打印准备信息
			fmt.Printf("等待玩家准备 (%d/%d) %v\n", len(msg.ReadyIDList), d.playerNumber, msg.ReadyIDList)
		}
	}

	return false
}

func (d *majsoulRoundData) IsLogin() bool {
	msg := d.msg
	return msg.AccountID > 0 || msg.SeatList != nil
}

func (d *majsoulRoundData) HandleLogin() {
	msg := d.msg

	if accountID := msg.AccountID; accountID > 0 {
		gameConf.addMajsoulAccountID(accountID)
		if accountID != gameConf.getActiveMajsoulAccountID() {
			printAccountInfo(accountID)
			gameConf.setMajsoulAccountID(accountID)
		}
		return
	}

	// 从对战 ID 列表中获取账号 ID
	if seatList := msg.SeatList; seatList != nil {
		// 尝试从中找到缓存账号 ID
		for _, accountID := range seatList {
			if accountID > 0 && gameConf.isIDExist(accountID) {
				// 找到了，更新当前使用的账号 ID
				if gameConf.getActiveMajsoulAccountID() != accountID {
					printAccountInfo(accountID)
					gameConf.setMajsoulAccountID(accountID)
				}
				return
			}
		}

		// 未找到缓存 ID
		if curID := gameConf.getActiveMajsoulAccountID(); curID > 0 {
			color.HiRed("尚未获取到您的账号 ID，请您刷新网页，或开启一局人机对战（错误信息：您的账号 ID %d 不在对战列表 %v 中）", curID, msg.SeatList)
			return
		}

		// 判断是否为人机对战，若为人机对战，则获取账号 ID
		if !util.InInts(0, msg.SeatList) {
			return
		}
		for _, accountID := range msg.SeatList {
			if accountID > 0 {
				gameConf.addMajsoulAccountID(accountID)
				printAccountInfo(accountID)
				gameConf.setMajsoulAccountID(accountID)
				return
			}
		}
	}
}

func (d *majsoulRoundData) IsInit() bool {
	msg := d.msg
	if msg == nil {
		return false
	}
	// ResAuthGame || ActionNewRound RecordNewRound
	// 注意：jsonpb 的 EmitDefaults=false 会省略 false/0 值字段：
	//   - is_game_start=false 被省略 → 不能只依赖 IsGameStart
	//   - md5 为空字符串时被省略 → 不能只依赖 MD5
	// 因此额外用 SeatList（就座）和 Chang+Ju+Tiles（新局）兜底判断
	if msg.IsGameStart != nil || msg.MD5 != "" || msg.SeatList != nil {
		return true
	}
	return msg.Chang != nil && msg.Ju != nil && msg.Tiles != nil
}

func (d *majsoulRoundData) ParseInit() (roundNumber int, benNumber int, dealer int, doraIndicators []int, handTiles []int, numRedFives []int) {
	msg := d.msg

	if playerNumber := len(msg.SeatList); playerNumber >= 3 {
		d.playerNumber = playerNumber
		// 获取自家初始座位：0-第一局的东家 1-第一局的南家 2-第一局的西家 3-第一局的北家
		activeID := gameConf.getActiveMajsoulAccountID()
		if d.roundData != nil && d.offlineReplay && d.localAccountID > 0 {
			activeID = d.localAccountID
		}
		for i, accountID := range msg.SeatList {
			if accountID == activeID {
				d.selfSeat = i
				break
			}
		}
		if d.roundData == nil || !d.offlineReplay {
			setAnalysisSeat(d.selfSeat)
		}
		// dealer: 0=自家, 1=下家, 2=对家, 3=上家
		dealer = (4 - d.selfSeat) % 4
		return
	} else if len(msg.Tiles2) > 0 {
		if len(msg.Tiles3) > 0 {
			d.playerNumber = 4
		} else {
			d.playerNumber = 3
		}
	} else if arr, ok := msg.Scores.([]interface{}); ok && (len(arr) == 3 || len(arr) == 4) {
		d.playerNumber = len(arr)
	}
	dealer = -1

	roundNumber = 4*(*msg.Chang) + *msg.Ju
	benNumber = *msg.Ben
	// 优先读 repeated doras（多指示牌活动场如宝牌双刃开局 3 张指示牌），
	// 防止同时下发 dora + doras 时只读取第 1 张而丢失其余指示牌。
	if len(msg.Doras) > 0 {
		for _, dora := range msg.Doras {
			doraIndicator, _ := d.mustParseMajsoulTile(dora)
			doraIndicators = append(doraIndicators, doraIndicator)
		}
	} else if msg.Dora != "" {
		doraIndicator, _ := d.mustParseMajsoulTile(msg.Dora)
		doraIndicators = append(doraIndicators, doraIndicator)
	}
	numRedFives = make([]int, 3)

	var majsoulTiles []string
	if msg.Tiles != nil { // 实战
		majsoulTiles = d.normalTiles(msg.Tiles)
	} else { // 牌谱、观战
		majsoulTiles = [][]string{msg.Tiles0, msg.Tiles1, msg.Tiles2, msg.Tiles3}[d.selfSeat]
	}
	for _, majsoulTile := range majsoulTiles {
		tile, isRedFive := d.mustParseMajsoulTile(majsoulTile)
		handTiles = append(handTiles, tile)
		if isRedFive {
			numRedFives[tile/9]++
		}
	}

	return
}

func (d *majsoulRoundData) IsSelfDraw() bool {
	msg := d.msg
	if msg == nil {
		return false
	}
	// ActionDealTile RecordDealTile
	return msg.Seat != nil && msg.Tile != "" && msg.Moqie == nil && d.parseWho(*msg.Seat) == 0
}

func (d *majsoulRoundData) ParseSelfDraw() (tile int, isRedFive bool, kanDoraIndicator int) {
	msg := d.msg
	tile, isRedFive = d.mustParseMajsoulTile(msg.Tile)
	kanDoraIndicator = -1
	if d.isNewDora(msg.Doras) {
		kanDoraIndicator, _ = d.mustParseMajsoulTile(msg.Doras[len(msg.Doras)-1])
	}
	return
}

func (d *majsoulRoundData) IsDiscard() bool {
	msg := d.msg
	if msg == nil {
		return false
	}
	// ActionDiscardTile RecordDiscardTile
	return msg.IsLiqi != nil
}

func (d *majsoulRoundData) ParseDiscard() (who int, discardTile int, isRedFive bool, isTsumogiri bool, isReach bool, canBeMeld bool, kanDoraIndicator int) {
	msg := d.msg
	who = d.parseWho(*msg.Seat)
	discardTile, isRedFive = d.mustParseMajsoulTile(msg.Tile)
	isTsumogiri = *msg.Moqie
	isReach = *msg.IsLiqi
	if msg.IsWliqi != nil && !isReach { // 兼容雀魂早期牌谱（无 IsWliqi 字段）
		isReach = *msg.IsWliqi
	}
	canBeMeld = msg.Operation != nil // 注意：观战模式下无此选项
	kanDoraIndicator = -1
	if d.isNewDora(msg.Doras) {
		kanDoraIndicator, _ = d.mustParseMajsoulTile(msg.Doras[len(msg.Doras)-1])
	}
	return
}

func (d *majsoulRoundData) IsOpen() bool {
	msg := d.msg
	if msg == nil {
		return false
	}
	// ActionChiPengGang RecordChiPengGang || ActionAnGangAddGang RecordAnGangAddGang
	return msg.Tiles != nil && len(d.normalTiles(msg.Tiles)) <= 4
}

// IsSelfNewRoundDealer 当前消息是否为"新一局且自家为亲家"的 NewRound。
// 亲家起手 14 张（含开局第一摸），服务器直接在 NewRound 里给 operation_list
// （type=1 切牌），不再发 DealTile 提示帧；非亲家 13 张、无 operation。
// 判定：NewRound 特征（Chang+Ju+Tiles）+ 起手 14 张 + operation 含 type=1。
// （东二局实测：calcAutoAction 缺此分支时亲家开局返回 noAction，卡满整个开局窗口）
func (d *majsoulRoundData) IsSelfNewRoundDealer() bool {
	msg := d.msg
	if msg == nil || msg.Chang == nil || msg.Ju == nil || msg.Tiles == nil {
		return false
	}
	if len(d.normalTiles(msg.Tiles)) != 14 {
		return false
	}
	if msg.Operation == nil {
		return false
	}
	for _, item := range msg.Operation.OperationList {
		if item.Type == 1 {
			return true
		}
	}
	return false
}

// IsSelfPonChi 当前消息是否为"自家碰/吃成功"的确认广播。
// 此时轮到自家出牌，但服务器不会再推送任何提示帧（wsframes.jsonl 实测：
// 碰确认广播后服务器直接等待我方 inputOperation，无 DealTile/operation 帧；
// 真人客户端由本地状态机进入出牌模式）。被动等待提示帧将永久卡住，
// calcAutoAction 需对这种情况主动决策。
// 杠类不适用：大明杠/暗杠/加杠后服务器会送摸牌替换帧（DealTile），走正常路径。
func (d *majsoulRoundData) IsSelfPonChi() bool {
	msg := d.msg
	if msg == nil || msg.Seat == nil || msg.Tiles == nil {
		return false
	}
	if d.parseWho(*msg.Seat) != 0 {
		return false
	}
	tiles, ok := msg.Tiles.([]interface{})
	if !ok || len(tiles) != 3 { // 碰/吃恒为 3 张（暗杠/加杠 1 张、大明杠 4 张）
		return false
	}
	return len(msg.Froms) > 0 // 有来源 = 碰/吃/大明杠（大明杠已被上面长度排除）
}

func (d *majsoulRoundData) ParseOpen() (who int, meld *model.Meld, kanDoraIndicator int) {
	msg := d.msg

	who = d.parseWho(*msg.Seat)

	kanDoraIndicator = -1
	if d.isNewDora(msg.Doras) { // 暗杠（有时会在玩家摸牌后才发送 doras，可能是因为需要考虑抢暗杠的情况）
		kanDoraIndicator, _ = d.mustParseMajsoulTile(msg.Doras[len(msg.Doras)-1])
	}

	var meldType, calledTile int

	majsoulTiles := d.normalTiles(msg.Tiles)
	isSelfKan := len(majsoulTiles) == 1 // 自家加杠或暗杠
	singleRedCount := 0
	if isSelfKan {
		majsoulTile := majsoulTiles[0]
		if _, isR := d.mustParseMajsoulTile(majsoulTile); isR {
			singleRedCount = 1
		}
		majsoulTiles = []string{majsoulTile, majsoulTile, majsoulTile, majsoulTile}
	}
	meldTiles, numRedFive := d.mustParseMajsoulTiles(majsoulTiles)
	if isSelfKan {
		numRedFive = singleRedCount
	}
	containRedFive := numRedFive > 0
	if len(majsoulTiles) == 4 && meldTiles[0] < 27 && meldTiles[0]%9 == 4 {
		// 杠5意味着一定有赤5
		containRedFive = true
		if !isSelfKan && numRedFive == 0 {
			numRedFive = 1
		}
	}

	if isSelfKan {
		calledTile = meldTiles[0]
		// 用 msg.Type 判断是加杠还是暗杠
		// 也可以通过是否有相关碰副露来判断是加杠还是暗杠
		if msg.Type == majsoulMeldTypeMinkanOrKakan {
			meldType = meldTypeKakan // 加杠
		} else if msg.Type == majsoulMeldTypeAnkan {
			meldType = meldTypeAnkan // 暗杠
		}
		meld = &model.Meld{
			MeldType:       meldType,
			Tiles:          meldTiles,
			CalledTile:     calledTile,
			ContainRedFive: containRedFive,
			RedFiveCount:   numRedFive,
		}
		return
	}

	var rawCalledTile string
	for i, seat := range msg.Froms {
		fromWho := d.parseWho(seat)
		if fromWho != who {
			rawCalledTile = majsoulTiles[i]
		}
	}
	if rawCalledTile == "" {
		panic("数据解析异常: 未找到 rawCalledTile")
	}
	calledTile, redFiveFromOthers := d.mustParseMajsoulTile(rawCalledTile)
	redFiveFromOthersCount := 0
	if redFiveFromOthers {
		redFiveFromOthersCount = 1
	}

	if len(meldTiles) == 3 {
		if meldTiles[0] == meldTiles[1] {
			meldType = meldTypePon // 碰
		} else {
			meldType = meldTypeChi // 吃
			sort.Ints(meldTiles)
		}
	} else if len(meldTiles) == 4 {
		meldType = meldTypeMinkan // 大明杠
	} else {
		panic("鸣牌数据解析失败！")
	}
	meld = &model.Meld{
		MeldType:               meldType,
		Tiles:                  meldTiles,
		CalledTile:             calledTile,
		ContainRedFive:         containRedFive,
		RedFiveFromOthers:      redFiveFromOthers,
		RedFiveCount:           numRedFive,
		RedFiveFromOthersCount: redFiveFromOthersCount,
	}
	return
}

func (d *majsoulRoundData) IsReach() bool {
	return false
}

func (d *majsoulRoundData) ParseReach() (who int) {
	return 0
}

func (d *majsoulRoundData) IsFuriten() bool {
	return false
}

func (d *majsoulRoundData) IsRoundWin() bool {
	msg := d.msg
	if msg == nil {
		return false
	}
	// ActionHule RecordHule
	return msg.Hules != nil
}

func (d *majsoulRoundData) ParseRoundWin() (whos []int, points []int) {
	msg := d.msg

	for _, result := range msg.Hules {
		who := d.parseWho(result.Seat)
		whos = append(whos, d.parseWho(result.Seat))
		point := result.PointRong
		if result.Zimo {
			if who == d.dealer {
				point = 3 * result.PointZimoXian
			} else {
				point = result.PointZimoQin + 2*result.PointZimoXian
			}
			if d.playerNumber == 3 {
				// 自摸损（一个子家）
				point -= result.PointZimoXian
			}
		}
		points = append(points, point)
	}
	return
}

func (d *majsoulRoundData) IsRyuukyoku() bool {
	msg := d.msg
	if msg == nil {
		return false
	}
	return msg.Liujumanguan != nil || len(msg.NoTilePlayers) > 0 || (msg.Gameend != nil && len(msg.Hules) == 0)
}

func (d *majsoulRoundData) ParseRyuukyoku() (type_ int, whos []int, points []int) {
	// TODO
	return
}

// 拔北宝牌
func (d *majsoulRoundData) IsNukiDora() bool {
	msg := d.msg
	if msg == nil {
		return false
	}
	// ActionBaBei RecordBaBei
	return msg.Seat != nil && msg.Moqie != nil && msg.Tile == ""
}

func (d *majsoulRoundData) ParseNukiDora() (who int, isTsumogiri bool) {
	msg := d.msg
	return d.parseWho(*msg.Seat), *msg.Moqie
}

// 在最后处理该项
func (d *majsoulRoundData) IsNewDora() bool {
	msg := d.msg
	if msg == nil {
		return false
	}
	// ActionDealTile
	return d.isNewDora(msg.Doras)
}

func (d *majsoulRoundData) ParseNewDora() (kanDoraIndicator int) {
	msg := d.msg

	kanDoraIndicator, _ = d.mustParseMajsoulTile(msg.Doras[len(msg.Doras)-1])
	return
}

// ParseNewDoras 返回本帧尚未录入 d.doraIndicators 的全部新宝牌指示牌（防止单帧多宝牌漏牌或下帧重复）。
func (d *majsoulRoundData) ParseNewDoras() []int {
	msg := d.msg
	if msg == nil || !d.isNewDora(msg.Doras) {
		return nil
	}
	out := make([]int, 0, len(msg.Doras)-len(d.doraIndicators))
	for i := len(d.doraIndicators); i < len(msg.Doras); i++ {
		if ind, _ := d.mustParseMajsoulTile(msg.Doras[i]); ind >= 0 {
			out = append(out, ind)
		}
	}
	return out
}

// ── 终局统计数据 ──────────────────────────────────────────────────────

// majsoulGameEndResult 对局结束后各玩家的得分数据
type majsoulGameEndResult struct {
	Players []struct {
		Seat       int `json:"seat"`
		TotalPoint int `json:"total_point"`  // 最终点数（含顺位补）
		PartPoint1 int `json:"part_point_1"` // 段位点数变化（素点）
		Gold       int `json:"gold"`         // 金币变化（人机房恒 0）
		// GradingScore 段位点（段位场真实战果维度，v3.38 起累计；人机房
		// 恒 0/缺失，不影响既有口径）
		GradingScore int `json:"grading_score"`
	} `json:"players"`
}

// IsGameEnd 是否为对局结束消息
func (d *majsoulRoundData) IsGameEnd() bool {
	msg := d.msg
	if msg == nil {
		return false
	}
	if msg.GameEndResult != nil {
		return true
	}
	if msg.NotifyGameEndResult != nil && msg.NotifyGameEndResult.Result != nil {
		return true
	}
	// 原始 protobuf 帧解码路径（NotifyGameEndResult 的 result 字段直接位于顶层）
	if msg.RawGameEndResult != nil {
		return true
	}
	return false
}

// lastGameEndHandledAt 终局去重（v3.31）：同一终局帧会经 feedFrame 直调与
// 分析队列两条路径先后到达（毫秒级间隔），看过牌谱后两条路径都激活 →
// games_played 双计。10 秒窗口内只记一次——两场对局间隔远大于 10 秒
var lastGameEndHandledAt int64

func claimGameEndHandled() bool {
	now := time.Now().UnixMilli()
	for {
		last := atomic.LoadInt64(&lastGameEndHandledAt)
		if last > 0 && now-last < 10000 {
			return false
		}
		if atomic.CompareAndSwapInt64(&lastGameEndHandledAt, last, now) {
			return true
		}
	}
}

// calcGameEndPlayerRank 计算终局 players[selfIdx] 的真实顺位（1..4），
// 不依赖数组顺序（兼容按座位序或按顺位序返回的载荷）。
func calcGameEndPlayerRank(res *majsoulGameEndResult, selfIdx int) int {
	if res == nil || selfIdx < 0 || selfIdx >= len(res.Players) {
		return 1
	}
	me := res.Players[selfIdx]
	rank := 1
	for i, p := range res.Players {
		if i == selfIdx {
			continue
		}
		if p.TotalPoint > me.TotalPoint {
			rank++
		} else if p.TotalPoint == me.TotalPoint {
			if p.PartPoint1 > me.PartPoint1 {
				rank++
			} else if p.PartPoint1 == me.PartPoint1 && p.Seat < me.Seat {
				rank++
			}
		}
	}
	return rank
}

// HandleGameEnd 处理对局结束，更新统计数据
func (d *majsoulRoundData) HandleGameEnd() {
	if !claimGameEndHandled() {
		return // 同一终局的第二条路径，已记过
	}

	msg := d.msg

	var result *majsoulGameEndResult
	switch {
	case msg.GameEndResult != nil:
		result = msg.GameEndResult
	case msg.NotifyGameEndResult != nil:
		result = msg.NotifyGameEndResult.Result
	case msg.RawGameEndResult != nil:
		result = msg.RawGameEndResult
	}
	if result == nil {
		return
	}

	// 找到自家座位对应的得分变化
	selfSeat := d.selfSeat
	startPt := 25000
	if len(result.Players) == 3 {
		startPt = 35000
	}
	ownScore, maxScore, found := 0, 0, false
	ownRank, ownFinalScore, ownGrading, ownGold := 1, startPt, 0, 0
	for idx, p := range result.Players {
		if idx == 0 || p.TotalPoint > maxScore {
			maxScore = p.TotalPoint
		}
		if p.Seat == selfSeat {
			ownScore = p.TotalPoint
			ownRank = calcGameEndPlayerRank(result, idx)
			ownFinalScore = p.PartPoint1
			if ownFinalScore == 0 && p.TotalPoint != 0 {
				ownFinalScore = startPt + p.TotalPoint
			}
			ownGrading = p.GradingScore
			ownGold = p.Gold
			found = true
		}
	}

	if found {
		recordMatchLedger(time.Now(), getCurrentRoomName(), ownRank, ownFinalScore, ownScore, ownGrading, ownGold)
	}

	// v3.33：场胜口径 = 终局自家分数并列最高（旧口径「gold>0」在 AI 房
	// gold 恒 0 → games_won 恒 0；存量 stats.json 中历史值即该旧口径）
	won := found && ownScore >= maxScore
	globalStats.RecordMatchSummary(ownGold, 0, ownScore, ownGrading, won) // 好感值由 NotifyFriendChange 处理
}

// extractFriendshipDelta 提取好感值正增量（覆盖 NotifyFriendChange 与 NotifyGameFinishReward 标准/动态wire格式）
func (d *majsoulRoundData) extractFriendshipDelta() int {
	if d == nil || d.msg == nil {
		return 0
	}
	msg := d.msg
	if msg.NotifyFriendChange != nil &&
		msg.NotifyFriendChange.State != nil &&
		msg.NotifyFriendChange.State.Friendship != nil &&
		msg.NotifyFriendChange.State.Friendship.DeltaFriendship > 0 {
		return msg.NotifyFriendChange.State.Friendship.DeltaFriendship
	}
	// 原始 protobuf 帧解码路径（state 字段直接位于顶层，需忽略 NotifyPlayerConnectionState 的字符串 "READY"）
	if len(msg.RawFriendChange) > 0 && msg.RawFriendChange[0] == '{' {
		var fc struct {
			Friendship *struct {
				CurFriendship   int `json:"cur_friendship"`
				DeltaFriendship int `json:"delta_friendship"`
			} `json:"friendship"`
			State *struct {
				Friendship *struct {
					CurFriendship   int `json:"cur_friendship"`
					DeltaFriendship int `json:"delta_friendship"`
				} `json:"friendship"`
			} `json:"state"`
		}
		if json.Unmarshal(msg.RawFriendChange, &fc) == nil {
			if fc.Friendship != nil && fc.Friendship.DeltaFriendship > 0 {
				return fc.Friendship.DeltaFriendship
			}
			if fc.State != nil && fc.State.Friendship != nil && fc.State.Friendship.DeltaFriendship > 0 {
				return fc.State.Friendship.DeltaFriendship
			}
		}
	}
	// NotifyGameFinishReward（标准 protobuf JSON）
	if msg.CharacterGift != nil {
		if msg.CharacterGift.Add > 0 {
			return msg.CharacterGift.Add
		}
		if msg.CharacterGift.Field3 > 0 {
			return msg.CharacterGift.Field3
		}
	}
	// NotifyGameFinishReward（动态 wire 解析兜底：field_2 level_change 对象 + field_3 match_chest 对象 + field_5.field_3 好感增量）
	if msg.RawFinishField5 != nil && msg.RawFinishField5.Field3 > 0 &&
		len(msg.RawFinishField2) > 0 && msg.RawFinishField2[0] == '{' &&
		len(msg.RawFinishField3) > 0 && msg.RawFinishField3[0] == '{' {
		return msg.RawFinishField5.Field3
	}
	return 0
}

// IsFriendshipChange 是否为好感值变化消息
func (d *majsoulRoundData) IsFriendshipChange() bool {
	return d.extractFriendshipDelta() > 0
}

// HandleFriendshipChange 处理好感值变化
func (d *majsoulRoundData) HandleFriendshipChange() {
	delta := d.extractFriendshipDelta()
	if delta > 0 {
		globalStats.AddFriendship(delta)
		total := globalStats.ToResponse().FriendshipGained
		color.HiCyan("好感值 +%d（累计 +%d）", delta, total)
	}
}
