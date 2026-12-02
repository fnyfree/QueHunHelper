package engine

import (
	"github.com/fnyfree/QueHunHelper/util"
	"github.com/fnyfree/QueHunHelper/util/model"
)

// engine/decision.go —— 决策引擎适配层（feature/stronger-ai）
//
// 目标：把"算牌"从 mahjong-helper 的启发式规则升级为可插拔的强引擎
//（首选 akochan：搜索型日麻 AI，天凤凤凰位级别，单 exe 无依赖），
// 同时保留现有启发式作为离线兜底。
//
// 架构：
//   calcAutoAction (auto_action.go)
//        │ 按 engine.Get().Decide(...) 取决策
//        ▼
//   DecisionEngine 接口 ──┬── HeuristicEngine（现有 simpleBestDiscardTile/CalculateMeld 逻辑）
//                        └── AkochanEngine（子进程：state JSON → stdin → stdout 动作）
//
// akochan 交互协议（参考 akochan-toggle / amatsukaze 的用法）：
//   输入：对局状态 JSON（自家手牌/副露/牌河/剩余牌/场风自风/分数/巡目…）
//   输出：动作（discard tile / pon / chi / riichi / pass …）+ 各候选评分
//
// 拟人化随机（避免机械感）：
//   akochan 输出各候选的期望分 → 用温度 τ 的 softmax 在近优候选中采样
//（EV 损失 <1% 的候选等价类内随机），叠加现有 gaussian 延迟模型。

// GameView 对局快照（由 majsoulRoundData 填充，引擎无关格式；snake_case JSON）
type GameView struct {
	Hand34         []int  `json:"hand_34"` // 自家手牌（34 基准）
	Melds          []Meld `json:"melds"`   // 自家副露
	DoraIndicators []int  `json:"dora_indicators"`
	RoundWind      int    `json:"round_wind"`
	SelfWind       int    `json:"self_wind"`
	Junme          int    `json:"junme"`
	LeftTileCount  int    `json:"left_tile_count"`
	LeftDrawCount  int    `json:"left_draw_count,omitempty"`
	HasLeftDraw    bool   `json:"has_left_draw,omitempty"`
	Scores         [4]int `json:"scores"`
	// 他家信息（牌河/副露/立直态）见 OpponentView
	Opponents [3]OpponentView `json:"opponents"`
	// 可用操作（lq operation_list 语义：1切2吃3碰4暗杠5明杠6加杠7立直8自摸9荣和）
	Operations []Operation `json:"operations"`
	DrawnTile  int         `json:"drawn_tile"` // 本回合刚摸入的牌，-1 表示无

	// 盘面精确真值（供各引擎精确计算进张剩余数、振听、三麻、赤宝牌、庄家打点与拔北）：
	LeftTiles34       []int `json:"left_tiles_34,omitempty"`      // 精确牌山剩余 34 计数
	SelfRiver         []int `json:"self_river,omitempty"`         // 自家牌河（振听判定）
	NumRedFives       []int `json:"num_red_fives,omitempty"`      // 自家赤5数量 [m, p, s]
	HandRedFives      []int `json:"hand_red_fives,omitempty"`     // 门清手牌中的赤5数量 [m, p, s]
	ShadowTiles       []int `json:"shadow_tiles,omitempty"`       // 宝牌双刃影牌（指示牌自身，每张 -1 番）
	RedDoraMultiplier int   `json:"red_dora_multiplier,omitempty"` // 赤5番数倍率（0/1=标准，2=宝牌双刃）
	IsParent          bool  `json:"is_parent,omitempty"`          // 是否亲家（1.5倍打点）
	IsAllLast         bool  `json:"is_all_last,omitempty"`        // 是否 All-Last（终局顺位战）
	PlayerNumber      int                      `json:"player_number,omitempty"` // 3=三麻, 4=四麻
	NukiDoraNum       int                      `json:"nuki_dora_num,omitempty"` // 三麻拔北宝牌数
	Precomputed       *PrecomputedShanten14    `json:"-"`                       // 同进程引擎共享预计算结果（绝不经 JSON 传给子进程）
	MJAIKyokuID       uint64                   `json:"-"`                       // 当前小局单调递增 ID，供 MJAIEngine 做同局增量流式投喂
	MJAIStream        []map[string]interface{} `json:"-"`                       // 真实对局时间序列 MJAI 事件（仅 MJAIEngine 进程使用，绝不传给 search-wrapper）
}

// PrecomputedShanten14 由调用方计算一次并供同进程引擎只读复用（heuristic/greedy/learner），避免多引擎重复计算向听与进张。
type PrecomputedShanten14 struct {
	PlayerInfo   *model.PlayerInfo
	Shanten      int
	Results14    util.Hand14AnalysisResultList
	IncResults14 util.Hand14AnalysisResultList
}

type Meld struct {
	Tiles []int `json:"tiles"`
	From  int   `json:"from"` // 0=自家 1-3=来自哪家
	Kind  int   `json:"kind"` // 0碰 1吃 2明杠 3暗杠 4加杠
}

type OpponentView struct {
	River     []int  `json:"river"`                // 牌河
	Melds     []Meld `json:"melds"`
	IsRiichi  bool   `json:"is_riichi"`
	Discards  int    `json:"discards"`
	SelfWind  int    `json:"self_wind,omitempty"`  // 对手自风（27东 28南 29西 30北；三麻虚拟北家=30）
	SafeTiles []int  `json:"safe_tiles,omitempty"` // 对该家 100% 安全的牌（现物+立直后通牌+同巡振听+杠牌）
}

type Operation struct {
	Type        int   `json:"type"`
	Combination []int `json:"combination"` // 吃/碰组合候选
	Index       int   `json:"index"`       // operation_list 下标
}

// Decision 引擎决策
type Decision struct {
	OpType  int     `json:"op_type"`  // 对应 Operation.Type
	Tile    int     `json:"tile"`     // 切牌/立直指定牌，-1 无
	OpIndex int     `json:"op_index"` // 消歧用下标
	Score   float64 `json:"score"`    // 引擎评估（期望分/胜率，用于日志与随机采样）
}

// DecisionEngine 决策引擎接口
type DecisionEngine interface {
	Name() string
	// Decide 返回最优决策；verbose=false 时无需打印分析
	Decide(view *GameView) (Decision, error)
}

// registry —— 后续在此注册：Get() 返回配置所选引擎（默认 heuristic）
var active DecisionEngine = NewHeuristicEngine()

func Get() DecisionEngine  { return active }
func Use(e DecisionEngine) { active = e }
