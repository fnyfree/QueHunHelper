package main

const (
	majsoulGameConfigCategoryFriends = 1 // 友人
	majsoulGameConfigCategoryMatch   = 2 // 段位 比赛
)

// 古役 {\"category\":2,\"mode\":{\"mode\":1,\"detail_rule\":{\"guyi_mode\":1}}
// 非古役{\"category\":2,\"mode\":{\"mode\":1}
type majsoulGameConfig struct {
	Category int `json:"category"`
	Mode     *struct {
		Mode       int `json:"mode"`
		DetailRule *struct {
			GuyiMode int `json:"guyi_mode"`
		} `json:"detail_rule"`
	} `json:"mode"`
	Meta *struct {
		ModeID int `json:"mode_id"`
		RoomID int `json:"room_id"`
	} `json:"meta"`
}

func (c *majsoulGameConfig) isGuyiMode() bool {
	return c != nil && c.Mode != nil && c.Mode.DetailRule != nil && c.Mode.DetailRule.GuyiMode == 1
}

// isDoraX2Active 宝牌双刃类活动规则（雾眠之岛「宝牌双刃」四人东）：
//   - 宝牌 = 指示牌下一张，每张 +2 番
//   - 影牌 = 指示牌自身，每张 -1 番
//   - 开局翻 3 张指示牌（开杠最多加到 5 张，之后不再增加）
//   - 立直和牌时里宝指示牌产生对应宝牌/影牌；影牌不影响役满
//   - 一番缚：宝牌与影牌不影响起和，和牌番数最低降至 1 番
//
// 判定：活动场 mode id 40~49（与 ledger.roomModeIDToZH 的活动场区间一致，
// authGame 的 game_config.meta.mode_id 权威记录）。换活动只需按新规则调整
// core.go 的 doraTilesForRule/影牌注入。
func isDoraX2Active() bool {
	id := getCurrentRoomModeID()
	return id >= 40 && id <= 49
}
