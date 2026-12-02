package main

// v3.33：原「牌谱回放/观战」分析链（getSelfSeat/parseMajsoulRecordAction/
// majsoulRecordAction 等）是油猴脚本私有协议（record_actions 等 key 在真实
// proto 中不存在，CDP 管线永不产出）——已随死分支一并删除；本文件仅保留
// record_list（真实 proto key）解析所需的牌谱基本信息类型。

type _majsoulRecordAccount struct {
	AccountID int `json:"account_id"`
	// 初始座位：0-第一局的东家 1-第一局的南家 2-第一局的西家 3-第一局的北家
	Seat     int    `json:"seat"`
	Nickname string `json:"nickname"`
}

// 牌谱基本信息
type majsoulRecordBaseInfo struct {
	UUID      string `json:"uuid"`
	StartTime int64  `json:"start_time"`
	EndTime   int64  `json:"end_time"`

	Config *majsoulGameConfig `json:"config"`

	Accounts []_majsoulRecordAccount `json:"accounts"`
}
