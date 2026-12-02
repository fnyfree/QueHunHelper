package main

import (
	"fmt"
	"math"
	"net/http"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/fnyfree/QueHunHelper/util"
	"github.com/labstack/echo/v4"
)

// HUDDiscardCandidate 单条何切/鸣牌后切牌候选
type HUDDiscardCandidate struct {
	Tile          string  `json:"tile"`                    // 如 "4m"
	TileZH        string  `json:"tile_zh"`                 // 如 "4万"
	IsDora        bool    `json:"is_dora"`                 // 是否宝牌
	Shanten       int     `json:"shanten"`                 // 切后向听数 (0=听牌, 1=一向听...)
	Backwards     bool    `json:"backwards,omitempty"`     // 是否向听倒退
	WaitsCount    int     `json:"waits_count"`             // 进张总枚数
	WaitsTypes    int     `json:"waits_types"`             // 进张牌种数
	ImprovesCount int     `json:"improves_count"`          // 改良种数
	AvgImprove    float64 `json:"avg_improve"`             // 改良后加权进张均值
	NextWaits     float64 `json:"next_waits"`              // 前进后进张均值 (shanten>=1)
	AgariRate     float64 `json:"agari_rate"`              // 参考和率% (shanten==0)
	SpeedScore    float64 `json:"speed_score"`             // 速度分
	RoundPoint    int     `json:"round_point"`             // 局收支估计
	DamaPoint     int     `json:"dama_point"`              // 默听/荣和打点
	RiichiPoint   int     `json:"riichi_point"`            // 立直打点
	YakuText      string  `json:"yaku_text,omitempty"`     // 役种提示（如 "断幺 平和" / "无役"）
	Furiten       int     `json:"furiten,omitempty"`       // 0=正常, 1=可能振听, 2=振听
	Risk          float64 `json:"risk"`                    // 综合放铳率%
	RiskLevel     string  `json:"risk_level"`              // "safe" / "low" / "mid" / "high" / "extreme"
	WaitsText     string  `json:"waits_text"`              // 进张牌紧凑串（如 "147m 258p"）
	IsBest        bool    `json:"is_best"`                 // 是否首推
	OpenDesc      string  `json:"open_desc,omitempty"`     // 鸣牌动作描述（如 "34万吃" / "白白碰"）
}

// HUDOpponentDefense 单家对手的防守威胁与手牌安牌提示
type HUDOpponentDefense struct {
	SeatName        string   `json:"seat_name"`         // "下家" / "对家" / "上家"
	WindZH          string   `json:"wind_zh"`           // "东" / "南" / "西" / "北"
	IsRiichi        bool     `json:"is_riichi"`         // 是否立直
	TsumogiriRiichi bool     `json:"tsumogiri_riichi"`  // 是否摸切立直
	MeldCount       int      `json:"meld_count"`        // 副露数
	TenpaiRate      float64  `json:"tenpai_rate"`       // 估计听牌率%
	NoSujiCount     int      `json:"no_suji_count"`     // 剩余无筋对数
	SafeTiles       []string `json:"safe_tiles"`        // 自家手牌中的现物安牌
	LowRiskTiles    []string `json:"low_risk_tiles"`    // 自家手牌中的次安牌（带铳率）
}

// HUDData 推送给游戏内悬浮窗的实时牌效与防守完整快照
type HUDData struct {
	UpdatedAt      int64                 `json:"updated_at"`
	InMatch        bool                  `json:"in_match"`
	RoundText      string                `json:"round_text"`                // 如 "东1局 0本场 · 自风东"
	Turn           int                   `json:"turn"`                      // 巡目
	LeftTiles      int                   `json:"left_tiles"`                // 牌山余牌
	DoraText       string                `json:"dora_text"`                 // 宝牌，如 "3万 发"
	HandText       string                `json:"hand_text"`                 // 手牌串
	ShantenText    string                `json:"shanten_text"`              // "听牌" / "一向听" ...
	Shanten        int                   `json:"shanten"`
	Phase          string                `json:"phase"`                     // "discard" / "meld" / "wait" / "idle"
	PrimaryTitle   string                `json:"primary_title"`             // 醒目首推标题
	PrimarySub     string                `json:"primary_sub"`               // 醒目首推副标题
	PrimaryBadge   string                `json:"primary_badge"`             // "discard" / "riichi" / "tsumo" / "ron" / "meld" / "pass" / "wait"
	Candidates     []HUDDiscardCandidate `json:"candidates,omitempty"`      // 何切/鸣后切牌候选列表
	WaitSummary    string                `json:"wait_summary,omitempty"`    // 13张手牌时的进张摘要
	Defenses       []HUDOpponentDefense  `json:"defenses,omitempty"`        // 三家防守情报
	NCSafe         []string              `json:"nc_safe,omitempty"`         // 手牌中的 NC 壁安牌
	OCSafe         []string              `json:"oc_safe,omitempty"`         // 手牌中的 OC 壁安牌
	SpecialHints   []string              `json:"special_hints,omitempty"`   // 战术提示（默听充足/向听倒退/弃和安牌等）
	DecisionReason string                `json:"decision_reason,omitempty"` // 阶段 4 结构化决策依据（来自 AutoAction.Reason）
}

var latestHUDAtomic atomic.Value

func init() {
	resetHUDOnGameEnd()
}

func resetHUDOnGameEnd() {
	resetRoundSnapshot()
	latestHUDAtomic.Store(&HUDData{
		UpdatedAt:    time.Now().UnixMilli(),
		InMatch:      false,
		Phase:        "idle",
		PrimaryTitle: "等待进入对局",
		PrimarySub:   "支持段位场 / 友人场 / 比赛场，进入对局后自动展示实时何切、进张与防守安牌",
		PrimaryBadge: "wait",
	})
}

func getLatestHUD() *HUDData {
	if v, ok := latestHUDAtomic.Load().(*HUDData); ok && v != nil {
		return v
	}
	return &HUDData{
		UpdatedAt:    time.Now().UnixMilli(),
		InMatch:      false,
		Phase:        "idle",
		PrimaryTitle: "等待进入对局",
		PrimaryBadge: "wait",
	}
}

func (h *mjHandler) getHUD(c echo.Context) error {
	return c.JSON(http.StatusOK, getLatestHUD())
}

// tileCodeToZH 将协议牌码（如 "4m", "0p", "7z"）转为易读中文（如 "4万", "赤5饼", "中"）
func tileCodeToZH(code string) string {
	code = strings.TrimSpace(code)
	if len(code) != 2 {
		return code
	}
	if code[0] == '0' {
		switch code[1] {
		case 'm':
			return "赤5万"
		case 'p':
			return "赤5饼"
		case 's':
			return "赤5索"
		}
	}
	t34, _, err := util.StrToTile34(code)
	if err != nil || t34 < 0 || t34 >= len(util.MahjongZH) {
		return code
	}
	return util.MahjongZH[t34]
}

func classifyRiskLevel(risk float64) string {
	switch {
	case risk <= 0.01:
		return "safe"
	case risk < 5.0:
		return "low"
	case risk < 10.0:
		return "mid"
	case risk < 15.0:
		return "high"
	default:
		return "extreme"
	}
}

func extractYakuSummary(r13 *util.Hand13AnalysisResult) string {
	if r13 == nil {
		return ""
	}
	if len(r13.YakuTypes) > 0 && r13.Shanten <= 2 {
		var shown []int
		for yt := range r13.YakuTypes {
			for _, target := range yakuTypesToAlert {
				if yt == target {
					shown = append(shown, yt)
					break
				}
			}
		}
		sort.Ints(shown)
		var parts []string
		if len(shown) > 0 {
			s := strings.Trim(util.YakuTypesToStr(shown), "[] ")
			if s != "" {
				parts = append(parts, s)
			}
		}
		if r13.IsPartWait {
			parts = append(parts, "片听")
		}
		return strings.Join(parts, " ")
	}
	if r13.IsNaki && r13.Shanten >= 0 && r13.Shanten <= 2 {
		return "无役"
	}
	return ""
}

func buildHUDCandidate(r14 *util.Hand14AnalysisResult, mixedRisk riskTable, bestTile34 int, backwards bool) HUDDiscardCandidate {
	r13 := r14.Result13
	risk := 0.0
	if mixedRisk != nil && r14.DiscardTile >= 0 && r14.DiscardTile < len(mixedRisk) {
		risk = mixedRisk[r14.DiscardTile]
	}
	furiten := 0
	if r13.FuritenRate >= 1 {
		furiten = 2
	} else if r13.FuritenRate > 0 {
		furiten = 1
	}
	openDesc := ""
	if len(r14.OpenTiles) >= 2 {
		meldKind := "吃"
		if r14.OpenTiles[0] == r14.OpenTiles[1] {
			meldKind = "碰"
		}
		t0 := util.MahjongZH[r14.OpenTiles[0]]
		t1 := util.MahjongZH[r14.OpenTiles[1]]
		if r14.OpenTiles[0] < 27 && r14.OpenTiles[1] < 27 {
			openDesc = fmt.Sprintf("%s%s%s", string([]rune(t0)[:1]), t1, meldKind)
		} else {
			openDesc = fmt.Sprintf("%s%s%s", t0, t1, meldKind)
		}
	}
	waitsStr := strings.Trim(util.TilesToStrWithBracket(r13.Waits.AvailableTiles()), "[] ")
	return HUDDiscardCandidate{
		Tile:          util.Tile34ToStr(r14.DiscardTile),
		TileZH:        util.MahjongZH[r14.DiscardTile],
		IsDora:        r14.IsDiscardDoraTile,
		Shanten:       r13.Shanten,
		Backwards:     backwards,
		WaitsCount:    r13.Waits.AllCount(),
		WaitsTypes:    len(r13.Waits),
		ImprovesCount: len(r13.Improves),
		AvgImprove:    math.Round(r13.AvgImproveWaitsCount*10) / 10,
		NextWaits:     math.Round(r13.AvgNextShantenWaitsCount*10) / 10,
		AgariRate:     math.Round(r13.AvgAgariRate*10) / 10,
		SpeedScore:    math.Round(r13.MixedWaitsScore*10) / 10,
		RoundPoint:    int(math.Round(r13.MixedRoundPoint)),
		DamaPoint:     int(math.Round(r13.DamaPoint)),
		RiichiPoint:   int(math.Round(r13.RiichiPoint)),
		YakuText:      extractYakuSummary(r13),
		Furiten:       furiten,
		Risk:          math.Round(risk*10) / 10,
		RiskLevel:     classifyRiskLevel(risk),
		WaitsText:     waitsStr,
		IsBest:        r14.DiscardTile == bestTile34,
		OpenDesc:      openDesc,
	}
}

func formatPassReasonZH(reason string, cur13 *util.Hand13AnalysisResult) string {
	switch {
	case reason == "no-improve":
		return "副露后向听数不进，保持门清更优"
	case reason == "riichi-defense":
		return "场上有他家立直，优先保守防守不副露"
	case strings.HasPrefix(reason, "cands-rejected:"):
		if strings.Contains(reason, "yaku=") && !strings.Contains(reason, "yaku=0") {
			return "副露后缺乏稳定役种（易成无役听牌），建议保持门清"
		}
		if strings.Contains(reason, "pair=") && !strings.Contains(reason, "pair=0") {
			return "碰牌会拆掉唯一雀头导致牌型恶化，建议不碰"
		}
		if strings.Contains(reason, "eff=") && !strings.Contains(reason, "eff=0") {
			if cur13 != nil && cur13.MixedRoundPoint > 0 {
				return fmt.Sprintf("副露后局收支低于门清 (当前门清收支 %+.0f)，建议门清", cur13.MixedRoundPoint)
			}
			return "副露后进张/打点综合效率下降，建议保持门清"
		}
		return "副露综合收益不及门清，建议跳过"
	default:
		return "建议保持当前手牌"
	}
}

func buildDefensesHUD(rd *roundData, riskTables riskInfoList) ([]HUDOpponentDefense, []string, []string) {
	if rd == nil || len(riskTables) <= 1 {
		return nil, nil, nil
	}
	seatNames := []string{"自家", "下家", "对家", "上家"}
	var out []HUDOpponentDefense
	hasThreat := false

	for who := 1; who < len(rd.players) && who < len(riskTables); who++ {
		p := rd.players[who]
		if rd.playerNumber == 3 && p.selfWindTile == 30 {
			continue
		}
		ri := riskTables[who]
		if ri == nil || len(ri.riskTable) == 0 {
			continue
		}
		// 立直、副露 ≥ 1 或估计听牌率 ≥ 25% 时展示该家防守提示
		if !p.isReached && len(p.melds) == 0 && ri.tenpaiRate < 25.0 {
			continue
		}
		if p.isReached || ri.tenpaiRate >= 50.0 {
			hasThreat = true
		}

		var safeTiles []string
		type rkItem struct {
			tile int
			risk float64
		}
		var risky []rkItem
		for t, c := range rd.counts {
			if c <= 0 {
				continue
			}
			r := ri.riskTable[t]
			if r <= 0.01 {
				safeTiles = append(safeTiles, util.MahjongZH[t])
			} else {
				effRisk := r * ri.tenpaiRate / 100.0
				risky = append(risky, rkItem{tile: t, risk: effRisk})
			}
		}
		sort.Slice(risky, func(i, j int) bool { return risky[i].risk < risky[j].risk })
		var lowRisk []string
		for i := 0; i < len(risky) && i < 5; i++ {
			lowRisk = append(lowRisk, fmt.Sprintf("%s(%.0f%%)", util.MahjongZH[risky[i].tile], risky[i].risk))
		}

		windZH := ""
		if p.selfWindTile >= 27 && p.selfWindTile < len(util.MahjongZH) {
			windZH = util.MahjongZH[p.selfWindTile]
		}
		out = append(out, HUDOpponentDefense{
			SeatName:        seatNames[who],
			WindZH:          windZH,
			IsRiichi:        p.isReached,
			TsumogiriRiichi: ri.isTsumogiriRiichi,
			MeldCount:       len(p.melds),
			TenpaiRate:      math.Round(ri.tenpaiRate),
			NoSujiCount:     len(ri.leftNoSujiTiles),
			SafeTiles:       safeTiles,
			LowRiskTiles:    lowRisk,
		})
	}

	var ncSafe, ocSafe []string
	if hasThreat {
		for _, st := range util.CalcNCSafeTiles(rd.leftCounts).FilterWithHands(rd.counts) {
			ncSafe = append(ncSafe, util.MahjongZH[st.Tile34])
		}
		for _, st := range util.CalcOCSafeTiles(rd.leftCounts).FilterWithHands(rd.counts) {
			ocSafe = append(ocSafe, util.MahjongZH[st.Tile34])
		}
	}
	return out, ncSafe, ocSafe
}

// updateHUDFromRound 在每次对局帧分析完成后生成最新 HUD 数据并即时推送
func updateHUDFromRound(d *majsoulRoundData, action *AutoAction) {
	if d == nil || d.roundData == nil {
		return
	}
	rd := d.roundData
	handCount := util.CountOfTiles34(rd.counts)
	if handCount == 0 {
		return
	}

	playerInfo := rd.newModelPlayerInfo()
	leftDraw := playerInfo.LeftDrawTilesCount
	if leftDraw < 0 {
		leftDraw = 0
	}

	var doraNames []string
	for _, dt := range rd.doraList() {
		if dt >= 0 && dt < len(util.MahjongZH) {
			doraNames = append(doraNames, util.MahjongZH[dt])
		}
	}
	doraText := strings.Join(doraNames, " ")
	if isDoraX2Active() {
		// 宝牌双刃：宝牌×2 + 影牌（指示牌自身，每张-1番）
		var shadowNames []string
		for _, st := range rd.doraIndicators {
			if st >= 0 && st < len(util.MahjongZH) {
				shadowNames = append(shadowNames, util.MahjongZH[st])
			}
		}
		doraText = "双刃·宝×2: " + doraText + " 影-1: " + strings.Join(shadowNames, " ")
	}
	roundWindZH := "东"
	if rd.roundWindTile >= 27 && rd.roundWindTile < len(util.MahjongZH) {
		roundWindZH = util.MahjongZH[rd.roundWindTile]
	}
	selfWindZH := "东"
	if len(rd.players) > 0 && rd.players[0].selfWindTile >= 27 && rd.players[0].selfWindTile < len(util.MahjongZH) {
		selfWindZH = util.MahjongZH[rd.players[0].selfWindTile]
	}
	turn := 1
	if len(rd.players) > 0 {
		turn = len(rd.players[0].discardTiles) + 1
	}

	alTag := ""
	if rd.isAllLast {
		alTag = "(AL)"
	}
	rankTag := ""
	if rnk, _ := roundRankAndGap(rd); rnk >= 1 && rnk <= 4 {
		badges := []string{"", "🥇1位", "🥈2位", "🥉3位", "4位"}
		rankTag = fmt.Sprintf(" · %s(%d)", badges[rnk], rd.scores[0])
	}

	hud := &HUDData{
		UpdatedAt: time.Now().UnixMilli(),
		InMatch:   true,
		RoundText: fmt.Sprintf("%s%d局%s %d本场 · 自风%s%s", roundWindZH, rd.roundNumber%4+1, alTag, rd.benNumber, selfWindZH, rankTag),
		Turn:      turn,
		LeftTiles: leftDraw,
		DoraText:  doraText,
		HandText:  humanHands(playerInfo),
	}

	riskTables := rd.cachedRiskTables()
	mixedRisk := riskTables.mixedRiskTable()
	hud.Defenses, hud.NCSafe, hud.OCSafe = buildDefensesHUD(rd, riskTables)

	// 若自家已立直：展示立直状态与防守/和牌监控
	if len(rd.players) > 0 && rd.players[0].isReached {
		hud.Shanten = 0
		hud.ShantenText = "立直听牌中"
		if action != nil && (action.ActionType == "tsumo" || action.ActionType == "ron") {
			hud.Phase = "discard"
			hud.PrimaryBadge = action.ActionType
			if action.ActionType == "tsumo" {
				hud.PrimaryTitle = "🎉 建议立即【自摸】和牌！"
			} else {
				hud.PrimaryTitle = "🎉 建议立即【荣和】！"
			}
			hud.PrimarySub = "和牌机会已出现"
		} else if action != nil && action.ActionType == "kan" {
			hud.Phase = "discard"
			hud.PrimaryBadge = "meld"
			hud.PrimaryTitle = fmt.Sprintf("⚡ 建议【暗杠 %s】", tileCodeToZH(action.Tile))
			hud.PrimarySub = "立直中开暗杠增加宝牌与打点"
		} else {
			hud.Phase = "wait"
			hud.PrimaryBadge = "riichi"
			hud.PrimaryTitle = "🔥 自家立直中（等待自摸 / 荣和）"
			// 防 15 张 panic：若恰在立直摸牌瞬间（handCount%3==2），先从快照副本扣除刚摸入的牌再算 13 张听牌
			pi13 := playerInfo
			if handCount%3 == 2 && rd.lastDrawnTile34 >= 0 && rd.lastDrawnTile34 < 34 && pi13.HandTiles34[rd.lastDrawnTile34] > 0 {
				pi13.HandTiles34[rd.lastDrawnTile34]--
			}
			if util.CountOfTiles34(pi13.HandTiles34)%3 == 1 {
				r13 := util.CalculateShantenWithImproves13(pi13)
				if r13 != nil && len(r13.Waits) > 0 {
					waitsStr := strings.Trim(util.TilesToStrWithBracket(r13.Waits.AvailableTiles()), "[] ")
					hud.WaitSummary = fmt.Sprintf("听牌 %d枚 (%d种): %s", r13.Waits.AllCount(), len(r13.Waits), waitsStr)
					hud.PrimarySub = hud.WaitSummary
				}
			}
		}
		latestHUDAtomic.Store(hud)
		go embed.pushHUDNow()
		return
	}

	switch handCount % 3 {
	case 2:
		// 14 张（自家摸牌 / 亲家开局 / 吃碰后待切牌）
		hud.Phase = "discard"
		shanten, results14, incResults14 := rd.cachedShanten14(playerInfo)
		hud.Shanten = shanten
		if shanten == -1 {
			hud.ShantenText = "已和牌"
		} else {
			hud.ShantenText = util.NumberToChineseShanten(shanten)
		}

		// 确定首推切牌（复用缓存结果，不再重复算牌）
		bestTile34 := simpleBestDiscardTileFromResults(playerInfo, shanten, results14, incResults14)
		if action != nil && (action.ActionType == "discard" || action.ActionType == "riichi") && action.Tile != "" {
			if t34, _, err := util.StrToTile34(action.Tile); err == nil && t34 >= 0 {
				bestTile34 = t34
			}
		}

		// 组装候选表（首推置顶，最多展示 5 条常规候选 + 必要时补充弃和/退向听首推候选）
		var cands []HUDDiscardCandidate
		hasBestCand := false
		for _, r14 := range results14 {
			c := buildHUDCandidate(r14, mixedRisk, bestTile34, false)
			if c.IsBest {
				hasBestCand = true
			}
			cands = append(cands, c)
		}
		hasEarlyInc := false
		if shanten == 1 && len(playerInfo.DiscardTiles) < 9 && !playerInfo.IsNaki() && len(incResults14) > 0 && len(results14) > 0 {
			if results14[0].Result13.Waits.AllCount() < 9 && results14[0].Result13.MixedWaitsScore < incResults14[0].Result13.MixedWaitsScore {
				hud.SpecialHints = append(hud.SpecialHints, fmt.Sprintf("💡 早巡改良提示：切【%s】向听倒退但速度分更高 (%.1f vs %.1f)",
					util.MahjongZH[incResults14[0].DiscardTile], incResults14[0].Result13.MixedWaitsScore, results14[0].Result13.MixedWaitsScore))
				c := buildHUDCandidate(incResults14[0], mixedRisk, bestTile34, true)
				if c.IsBest {
					hasBestCand = true
				}
				cands = append(cands, c)
				hasEarlyInc = true
			}
		}
		if bestTile34 >= 0 && !hasBestCand {
			for i, r14 := range incResults14 {
				if r14.DiscardTile == bestTile34 && !(hasEarlyInc && i == 0) {
					cands = append(cands, buildHUDCandidate(r14, mixedRisk, bestTile34, true))
					hasBestCand = true
					break
				}
			}
		}
		// 将 IsBest 的条目排在第一位，方便一眼定位
		sort.SliceStable(cands, func(i, j int) bool {
			if cands[i].IsBest != cands[j].IsBest {
				return cands[i].IsBest
			}
			return false
		})
		if len(cands) > 5 {
			cands = cands[:5]
		}
		hud.Candidates = cands

		// 战术特别提示（默听充足 / 弃和安牌）
		if shanten == 0 && len(results14) > 0 {
			r13 := results14[0].Result13
			if r13.RiichiPoint > 0 && r13.FuritenRate == 0 && r13.DamaPoint >= 5200 && r13.DamaWaits.AllCount() == r13.Waits.AllCount() {
				hud.SpecialHints = append(hud.SpecialHints, fmt.Sprintf("💡 默听打点充足 (默听 %d / 立直 %d)：追求和率可默听，追求打点可立直",
					int(math.Round(r13.DamaPoint)), int(math.Round(r13.RiichiPoint))))
			}
		}
		if bestTile34 >= 0 && mixedRisk != nil && mixedRisk[bestTile34] >= 8.0 {
			defTile := mixedRisk.getBestDefenceTile(playerInfo.HandTiles34)
			if defTile >= 0 && defTile != bestTile34 {
				hud.SpecialHints = append(hud.SpecialHints, fmt.Sprintf("🛡️ 防守提醒：进攻首推【%s】铳率 %.1f%%；若选择弃和最安全为【%s】(铳率 %.1f%%)",
					util.MahjongZH[bestTile34], mixedRisk[bestTile34], util.MahjongZH[defTile], mixedRisk[defTile]))
			}
		}

		// 首推标题与副标题
		switch {
		case action != nil && action.ActionType == "tsumo":
			hud.PrimaryBadge = "tsumo"
			hud.PrimaryTitle = "🎉 建议立即【自摸】和牌！"
			hud.PrimarySub = "手牌已成和牌型"
		case action != nil && action.ActionType == "kita":
			hud.PrimaryBadge = "meld"
			hud.PrimaryTitle = "🌸 建议【拔北】(4z)"
			hud.PrimarySub = "三麻拔北宝牌 +1番并摸岭上牌"
		case action != nil && action.ActionType == "kan":
			hud.PrimaryBadge = "meld"
			hud.PrimaryTitle = fmt.Sprintf("⚡ 建议【开杠 %s】", tileCodeToZH(action.Tile))
			hud.PrimarySub = "暗杠/加杠增加符数、杠宝牌并摸岭上牌"
		case action != nil && action.ActionType == "riichi":
			hud.PrimaryBadge = "riichi"
			hud.PrimaryTitle = fmt.Sprintf("🔥 建议【立直】 → 切 【%s】 (%s)", tileCodeToZH(action.Tile), action.Tile)
			if len(cands) > 0 && cands[0].IsBest {
				hud.PrimarySub = fmt.Sprintf("听牌 %d枚 (%s) · 立直期望 %d点 · 参考和率 %.1f%%",
					cands[0].WaitsCount, cands[0].WaitsText, cands[0].RiichiPoint, cands[0].AgariRate)
			}
		case bestTile34 >= 0:
			hud.PrimaryBadge = "discard"
			hud.PrimaryTitle = fmt.Sprintf("★ 推荐切 【%s】 (%s)", util.MahjongZH[bestTile34], util.Tile34ToStr(bestTile34))
			var subParts []string
			if action != nil && action.committeeUsed {
				if pool := getEnginePool(); pool != nil {
					picks := pool.LastEnginePicks()
					var voteStrs []string
					for _, kv := range []struct{ key, label string }{
						{"mortal", "Mortal"},
						{"akagi", "Akagi"},
						{"mjai", "MJAI"},
						{"search", "搜索"},
						{"learner", "学习"},
						{"heuristic", "启发"},
						{"greedy", "贪心"},
					} {
						if t, ok := picks[kv.key]; ok && t >= 0 && t < len(util.MahjongZH) {
							voteStrs = append(voteStrs, fmt.Sprintf("%s:%s", kv.label, util.MahjongZH[t]))
						}
					}
					if len(voteStrs) > 0 {
						subParts = append(subParts, "投票["+strings.Join(voteStrs, "·")+"]")
					} else if len(action.committeeEngines) > 0 {
						subParts = append(subParts, fmt.Sprintf("委员会(%s)", strings.Join(action.committeeEngines, "+")))
					}
				}
			}
			if len(cands) > 0 && cands[0].IsBest {
				c0 := cands[0]
				subParts = append(subParts, fmt.Sprintf("进张 %d枚(%d种)", c0.WaitsCount, c0.WaitsTypes))
				if c0.Shanten == 0 {
					subParts = append(subParts, fmt.Sprintf("和率 %.1f%%", c0.AgariRate))
				} else if c0.RoundPoint != 0 {
					subParts = append(subParts, fmt.Sprintf("局收支 %+d", c0.RoundPoint))
				}
				if c0.Risk > 0 {
					subParts = append(subParts, fmt.Sprintf("综合铳率 %.1f%%", c0.Risk))
				}
			} else if mixedRisk != nil && bestTile34 < len(mixedRisk) && mixedRisk[bestTile34] > 0 {
				subParts = append(subParts, fmt.Sprintf("综合铳率 %.1f%%", mixedRisk[bestTile34]))
			}
			if action != nil && action.Reason != "" {
				subParts = append([]string{action.Reason}, subParts...)
			}
			hud.PrimarySub = strings.Join(subParts, " · ")
		}
		if action != nil && action.ActionType != "none" {
			hud.DecisionReason = action.Reason
		}

	case 1:
		// 13 张：先计算当前 13 张进张状态
		r13 := util.CalculateShantenWithImproves13(playerInfo)
		hud.Shanten = r13.Shanten
		hud.ShantenText = util.NumberToChineseShanten(r13.Shanten)
		waitsStr := strings.Trim(util.TilesToStrWithBracket(r13.Waits.AvailableTiles()), "[] ")
		hud.WaitSummary = fmt.Sprintf("当前%s · 进张 %d枚 (%d种): %s",
			hud.ShantenText, r13.Waits.AllCount(), len(r13.Waits), waitsStr)

		// 检查是否处于他家舍牌的鸣牌/荣和窗口
		if d.IsDiscard() {
			who, discardTile, isRedFive, _, _, canBeMeld, _ := d.ParseDiscard()
			if who != 0 && canBeMeld {
				hud.Phase = "meld"
				allowChi := rd.playerNumber != 3 && who == 3 && playerInfo.LeftDrawTilesCount > 0
				_, meldRes14, _ := util.CalculateMeld(playerInfo, discardTile, isRedFive, allowChi)

				// 根据实际决定的动作（pon/chi）定位对应的最佳候选，而非无条件取索引 0
				bestMeldIdx := 0
				if action != nil && (action.ActionType == "pon" || action.ActionType == "chi") {
					for i, mr := range meldRes14 {
						if len(mr.OpenTiles) < 2 {
							continue
						}
						isPon := mr.OpenTiles[0] == mr.OpenTiles[1]
						if (action.ActionType == "pon" && isPon) || (action.ActionType == "chi" && !isPon) {
							bestMeldIdx = i
							break
						}
					}
				}
				bestPostTile := -1
				if bestMeldIdx < len(meldRes14) {
					bestPostTile = meldRes14[bestMeldIdx].DiscardTile
				}
				var meldCands []HUDDiscardCandidate
				bestCandPos := -1
				for i, mr := range meldRes14 {
					if i >= 4 && i != bestMeldIdx {
						continue
					}
					mc := buildHUDCandidate(mr, mixedRisk, bestPostTile, false)
					mc.IsBest = (i == bestMeldIdx && action != nil && (action.ActionType == "pon" || action.ActionType == "chi"))
					if mc.IsBest {
						bestCandPos = len(meldCands)
					}
					meldCands = append(meldCands, mc)
				}
				if bestCandPos > 0 {
					bestItem := meldCands[bestCandPos]
					meldCands = append([]HUDDiscardCandidate{bestItem}, append(meldCands[:bestCandPos], meldCands[bestCandPos+1:]...)...)
				}
				if len(meldCands) > 4 {
					meldCands = meldCands[:4]
				}
				hud.Candidates = meldCands

				switch {
				case action != nil && action.ActionType == "ron":
					hud.PrimaryBadge = "ron"
					hud.PrimaryTitle = fmt.Sprintf("🎉 建议立即【荣和 %s】！", util.MahjongZH[discardTile])
					hud.PrimarySub = "他家舍牌放铳，直接荣和"
				case action != nil && action.ActionType == "kan":
					hud.PrimaryBadge = "meld"
					hud.PrimaryTitle = fmt.Sprintf("⚡ 建议【大明杠 %s】", util.MahjongZH[discardTile])
					hud.PrimarySub = "开杠增加杠宝牌并摸岭上牌"
				case action != nil && (action.ActionType == "pon" || action.ActionType == "chi"):
					actName := "碰"
					if action.ActionType == "chi" {
						actName = "吃"
					}
					hud.PrimaryBadge = "meld"
					postCut := ""
					if len(meldCands) > 0 {
						postCut = fmt.Sprintf(" → 随后切 【%s】", meldCands[0].TileZH)
					}
					hud.PrimaryTitle = fmt.Sprintf("⚡ 建议【%s %s】%s", actName, util.MahjongZH[discardTile], postCut)
					if len(meldCands) > 0 {
						hud.PrimarySub = fmt.Sprintf("副露后%s · 进张 %d枚 (%s) · 局收支 %+d",
							util.NumberToChineseShanten(meldCands[0].Shanten), meldCands[0].WaitsCount, meldCands[0].WaitsText, meldCands[0].RoundPoint)
					}
				default:
					hud.PrimaryBadge = "pass"
					hud.PrimaryTitle = fmt.Sprintf("🛡️ 建议【跳过 Pass】（不鸣 %s）", util.MahjongZH[discardTile])
					passReason := ""
					if action != nil {
						passReason = action.PassReason
					}
					hud.PrimarySub = formatPassReasonZH(passReason, r13)
				}
				if action != nil && action.ActionType != "none" {
					hud.DecisionReason = action.Reason
				}
				break
			}
		}

		// 普通 13 张等待摸牌状态
		hud.Phase = "wait"
		hud.PrimaryBadge = "wait"
		hud.PrimaryTitle = fmt.Sprintf("等待摸牌 · 当前%s (%d枚进张)", hud.ShantenText, r13.Waits.AllCount())
		hud.PrimarySub = fmt.Sprintf("有效进张: %s", waitsStr)
	}

	latestHUDAtomic.Store(hud)
	go embed.pushHUDNow()
}
