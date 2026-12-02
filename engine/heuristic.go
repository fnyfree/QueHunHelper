package engine

// engine/heuristic.go —— 现有启发式的引擎化包装（第一阶段默认引擎）
// 计算逻辑仍调用根包 util（shanten/ukeire/CalculateMeld），
// 通过反向依赖注入避免包循环：根包在 init 时注册实现。

// HeuristicEngine 由根包注入的函数实现（避免 engine → main 循环依赖）
type HeuristicEngine struct {
	DecideFn func(view *GameView) (Decision, error)
}

func NewHeuristicEngine() *HeuristicEngine { return &HeuristicEngine{} }

func (h *HeuristicEngine) Name() string { return "heuristic" }
func (h *HeuristicEngine) Decide(view *GameView) (Decision, error) {
	if h.DecideFn == nil {
		return Decision{}, errNotReady
	}
	return h.DecideFn(view)
}
