package main

// self_learn.go —— 线上/离线双闭环自学习核心（TD 策略梯度 + 委员会动态元权重）
//
// 能力闭环：
//   1. 线上小局轨迹收集：每次自家出牌/吃后切牌时抽取 16 维战术特征与各引擎候选分；
//   2. 终局/小局结果归因：在 lq.ActionHule / lq.ActionNoTile / lq.ActionLiuJu 时计算
//      归一化局效用，对放铳手施加集中惩罚归因，更新 LearnerEngine 的 Δw 并在
//      learned_model.json 原子持久化；
//   3. 委员会元权重自适应（Meta-Weight Bandit）：对在和牌局支持胜着、或在放铳手
//      预警避险的成员上调倍率 [0.50, 1.80]，热更新 EnginePool.SetWeights；
//   4. 离线历史日志增量学习：扫描 log/gamedata-*.log（跳过已学习的局序号，幂等），
//      启动后台自动追赶 + 管理页一键触发增量训练。

import (
	"bufio"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/fnyfree/QueHunHelper/engine"
	"github.com/fnyfree/QueHunHelper/util"
	"github.com/fnyfree/QueHunHelper/util/model"
)

const (
	learnedModelVersion = 1
	maxLiveLearnTurns   = 32
	metaMultMin         = 0.50
	metaMultMax         = 1.80
)

// learnedModelFile 自学习模型持久化路径（var 以便 testmain_test.go 隔离）
var learnedModelFile = "learned_model.json"

// learnerEngine 全局单例，跨 initEnginePool() 重建保留训练积累状态
var learnerEngine = engine.NewLearnerEngine()

type LearnedModelState struct {
	Version           int                             `json:"version"`
	UpdatedAt         string                          `json:"updated_at,omitempty"`
	LiveEpisodes      int64                           `json:"live_episodes"`
	OfflineEpisodes   int64                           `json:"offline_episodes"`
	Wins              int64                           `json:"wins"`
	DealIns           int64                           `json:"deal_ins"`
	TenpaiDraws       int64                           `json:"tenpai_draws"`
	EMAReward         float64                         `json:"ema_reward"`
	DeltaW            [engine.NumLearnerFeatures]float64 `json:"delta_w"`
	GradSq            [engine.NumLearnerFeatures]float64 `json:"grad_sq"`
	EngineMultipliers map[string]float64              `json:"engine_multipliers,omitempty"`
	TrainedLogs       map[string]int                  `json:"trained_logs,omitempty"`
}

type selfLearnTurnRecord struct {
	step       engine.LearnerStep
	chosenTile int
	engineNorm map[string]float64
	engineTop  map[string]int
}

var (
	selfLearnMu     sync.Mutex
	trainLogsMu     sync.Mutex
	selfLearnDiskMu sync.Mutex

	selfLearnState = LearnedModelState{
		Version:           learnedModelVersion,
		EngineMultipliers: defaultEngineMultipliers(),
		TrainedLogs:       map[string]int{},
	}
	liveLearnTurns      []selfLearnTurnRecord
	lastLearnOutcomeKey string
	lastLearnOutcomeMs  int64
)

func defaultEngineMultipliers() map[string]float64 {
	return map[string]float64{
		"heuristic": 1.0,
		"search":    1.0,
		"learner":   1.0,
		"greedy":    1.0,
	}
}

func sanitizeMultipliers(in map[string]float64) map[string]float64 {
	out := defaultEngineMultipliers()
	for k, v := range in {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			continue
		}
		if v < metaMultMin {
			v = metaMultMin
		} else if v > metaMultMax {
			v = metaMultMax
		}
		out[k] = v
	}
	return out
}

func resetSelfLearnTurnBuffer() {
	selfLearnMu.Lock()
	liveLearnTurns = nil
	selfLearnMu.Unlock()
}

// loadLearnedModelFromDisk 从磁盘加载历史自学习权重与元倍率（缺失或损坏时保持干净先验）。
func loadLearnedModelFromDisk() {
	data, err := os.ReadFile(learnedModelFile)
	if err != nil {
		return
	}
	var st LearnedModelState
	if err := json.Unmarshal(data, &st); err != nil {
		fmt.Printf("[自学习] 模型文件解析失败 (%s): %v\n", learnedModelFile, err)
		return
	}
	learnerEngine.LoadState(st.DeltaW, st.GradSq, st.EMAReward, st.LiveEpisodes+st.OfflineEpisodes)

	selfLearnMu.Lock()
	st.Version = learnedModelVersion
	st.EngineMultipliers = sanitizeMultipliers(st.EngineMultipliers)
	if st.TrainedLogs == nil {
		st.TrainedLogs = map[string]int{}
	}
	selfLearnState = st
	selfLearnMu.Unlock()

	applyLearnedWeightsToPool()
	if st.LiveEpisodes+st.OfflineEpisodes > 0 {
		fmt.Printf("[自学习] 已加载模型：总样本 %d 小局（实战 %d / 日志 %d，EMA=%.3f）\n",
			st.LiveEpisodes+st.OfflineEpisodes, st.LiveEpisodes, st.OfflineEpisodes, st.EMAReward)
	}
}

func saveLearnedModelToDisk() error {
	selfLearnDiskMu.Lock()
	defer selfLearnDiskMu.Unlock()

	st := snapshotLearnedModelState()
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return atomicWriteFile(learnedModelFile, data, 0o644)
}

func snapshotLearnedModelState() LearnedModelState {
	deltaW, gradSq, ema, _ := learnerEngine.GetState()
	selfLearnMu.Lock()
	defer selfLearnMu.Unlock()

	out := selfLearnState
	out.Version = learnedModelVersion
	out.DeltaW = deltaW
	out.GradSq = gradSq
	out.EMAReward = ema
	out.EngineMultipliers = make(map[string]float64, len(selfLearnState.EngineMultipliers))
	for k, v := range selfLearnState.EngineMultipliers {
		out.EngineMultipliers[k] = v
	}
	out.TrainedLogs = make(map[string]int, len(selfLearnState.TrainedLogs))
	for k, v := range selfLearnState.TrainedLogs {
		out.TrainedLogs[k] = v
	}
	return out
}

func configuredBaseWeights(cfg EngineConfig) map[string]float64 {
	out := map[string]float64{
		"heuristic": engineWeight(cfg, "heuristic", 1.0),
		"search":    engineWeight(cfg, "search", 2.0),
		"learner":   engineWeight(cfg, "learner", 1.2),
		"greedy":    engineWeight(cfg, "greedy", 0.5),
	}
	for _, entry := range cfg.ExternalEngines {
		if entry.Enabled != nil && !*entry.Enabled {
			continue
		}
		name := strings.TrimSpace(entry.Name)
		if name == "" {
			continue
		}
		if resolveEngineBinPath(entry.Bin) == "" {
			continue
		}
		defW := entry.Weight
		if defW <= 0 {
			defW = 2.0
		}
		out[name] = engineWeight(cfg, name, defW)
	}
	mjaiBin := strings.TrimSpace(cfg.MJAIBin)
	if mjaiBin == "" {
		mjaiBin = strings.TrimSpace(os.Getenv("QH_MJAI_BIN"))
	}
	if resolveEngineBinPath(mjaiBin) != "" {
		out["mjai"] = engineWeight(cfg, "mjai", 2.5)
	}
	return out
}

// applyLearnedWeightsToPool 按 config 基础权重 × 自学习倍率热更新委员会各引擎权重。
func applyLearnedWeightsToPool() {
	pool := getEnginePool()
	if pool == nil {
		return
	}
	base := configuredBaseWeights(gameConf.getEnginesConfig())
	selfLearnMu.Lock()
	mults := make(map[string]float64, len(selfLearnState.EngineMultipliers))
	for k, v := range selfLearnState.EngineMultipliers {
		mults[k] = v
	}
	selfLearnMu.Unlock()

	eff := make(map[string]float64, len(base))
	for name, bw := range base {
		m := mults[name]
		if m <= 0 {
			m = 1.0
		}
		eff[name] = math.Round(bw*m*1000) / 1000
	}
	pool.SetWeights(eff)
}

func contribsToNormAndTop(contribs map[string][]engine.Candidate, chosenTile int) (map[string]float64, map[string]int) {
	if len(contribs) == 0 {
		return nil, nil
	}
	norm := make(map[string]float64, len(contribs))
	top := make(map[string]int, len(contribs))
	for ename, cands := range contribs {
		if len(cands) == 0 {
			continue
		}
		top[ename] = cands[0].Tile
		maxSc := math.Inf(-1)
		for _, c := range cands {
			if !math.IsNaN(c.Score) && !math.IsInf(c.Score, 0) && c.Score > maxSc {
				maxSc = c.Score
			}
		}
		bestChosen := 0.0
		for _, c := range cands {
			if c.Tile != chosenTile {
				continue
			}
			var s float64
			if maxSc <= 0 || math.IsInf(maxSc, 0) {
				s = 1.0
			} else {
				s = c.Score / maxSc
			}
			if s > bestChosen {
				bestChosen = s
			}
		}
		norm[ename] = bestChosen
	}
	return norm, top
}

// liveSelfLearnAllowWhenGuidanceOnly 仅供测试覆盖；纯指导模式下默认关闭实时推荐归因，避免玩家未按推荐切牌时误归因。
var liveSelfLearnAllowWhenGuidanceOnly bool

// recordLiveSelfLearnDecision 在自家决策出牌（或副露后切牌）时抓取本手特征与各引擎主张入缓冲。
func recordLiveSelfLearnDecision(d *majsoulRoundData, chosenTile34 int) {
	if !isSelfLearnEnabled() || (isBotPaused() && !liveSelfLearnAllowWhenGuidanceOnly) || d == nil || d.roundData == nil || d.offlineReplay {
		return
	}
	if chosenTile34 < 0 || chosenTile34 >= 34 {
		return
	}
	view := buildGameView(d)
	if view == nil {
		return
	}
	pi := d.roundData.newModelPlayerInfo()
	shanten, res14, inc14 := d.roundData.cachedShanten14(pi)
	cands, err := engine.ExtractDiscardFeaturesWithResults(view, pi, shanten, res14, inc14)
	if err != nil || len(cands) == 0 {
		return
	}
	var contribs map[string][]engine.Candidate
	if pool := getEnginePool(); pool != nil {
		contribs = pool.LastEngineContribs()
	}
	norm, top := contribsToNormAndTop(contribs, chosenTile34)

	rec := selfLearnTurnRecord{
		step: engine.LearnerStep{
			ChosenTile: chosenTile34,
			Cands:      cands,
		},
		chosenTile: chosenTile34,
		engineNorm: norm,
		engineTop:  top,
	}

	selfLearnMu.Lock()
	if len(liveLearnTurns) < maxLiveLearnTurns {
		liveLearnTurns = append(liveLearnTurns, rec)
	}
	selfLearnMu.Unlock()
}

func parseRoundOutcomeForLearn(eventName string, jsonBytes []byte, selfSeat int) (won, selfDealin, tenpaiDraw bool, ptDelta int, valid bool) {
	if selfSeat < 0 || selfSeat > 3 {
		selfSeat = 0
	}
	if eventName == "lq.ActionHule" {
		var hu struct {
			Hules []struct {
				Seat int  `json:"seat"`
				Zimo bool `json:"zimo"`
			} `json:"hules"`
			DeltaScores []int `json:"delta_scores"`
		}
		if json.Unmarshal(jsonBytes, &hu) != nil || len(hu.Hules) == 0 {
			return false, false, false, 0, false
		}
		if selfSeat < len(hu.DeltaScores) {
			ptDelta = hu.DeltaScores[selfSeat]
		}
		for _, h := range hu.Hules {
			if h.Seat == selfSeat {
				won = true
				break
			}
		}
		if !won && ptDelta < 0 && !hu.Hules[0].Zimo {
			selfDealin = true
		}
		return won, selfDealin, false, ptDelta, true
	}

	if eventName == "lq.ActionNoTile" || eventName == "lq.ActionLiuJu" {
		var nt struct {
			Scores []struct {
				DeltaScores []int `json:"delta_scores"`
			} `json:"scores"`
		}
		if json.Unmarshal(jsonBytes, &nt) == nil && len(nt.Scores) > 0 {
			if selfSeat < len(nt.Scores[0].DeltaScores) {
				ptDelta = nt.Scores[0].DeltaScores[selfSeat]
			}
		}
		if eventName == "lq.ActionNoTile" && ptDelta > 0 {
			tenpaiDraw = true
		}
		return false, false, tenpaiDraw, ptDelta, true
	}
	return false, false, false, 0, false
}

// applyTurnOutcomeLocked 需持 selfLearnMu 调用：同时更新特征策略梯度权重与委员会引擎元倍率。
func applyTurnOutcomeLocked(turns []selfLearnTurnRecord, isOffline bool, won, selfDealin, tenpaiDraw bool, ptDelta int) bool {
	if len(turns) == 0 {
		return false
	}
	utility := math.Tanh(float64(ptDelta) / 6000.0)
	if won {
		utility += 0.15
	} else if tenpaiDraw {
		utility += 0.08
	}
	lr := 0.04
	if isOffline {
		lr = 0.035
	}

	steps := make([]engine.LearnerStep, len(turns))
	for i := range turns {
		steps[i] = turns[i].step
	}
	updatedLearner := learnerEngine.UpdateEpisode(steps, utility, selfDealin, lr)

	// 委员会元权重自适应（Centered Agreement + 放铳避险反事实信用分配）
	participated := make(map[string]bool)
	accum := make(map[string]float64)
	invSqrt := 1.0 / math.Sqrt(float64(len(turns)))
	for _, tr := range turns {
		for ename := range tr.engineNorm {
			participated[ename] = true
		}
		if len(tr.engineNorm) < 2 {
			continue
		}
		sumNorm := 0.0
		cnt := 0
		for _, v := range tr.engineNorm {
			sumNorm += v
			cnt++
		}
		meanNorm := sumNorm / float64(cnt)
		for ename, v := range tr.engineNorm {
			accum[ename] += 0.020 * utility * (v - meanNorm) * invSqrt
		}
	}
	if selfDealin {
		last := turns[len(turns)-1]
		for ename := range last.engineTop {
			participated[ename] = true
		}
		if len(last.engineTop) >= 2 {
			rawCredit := make(map[string]float64, len(last.engineTop))
			sumCredit := 0.0
			for ename, topTile := range last.engineTop {
				c := -0.035
				if topTile != last.chosenTile {
					c = 0.035
				}
				rawCredit[ename] = c
				sumCredit += c
			}
			meanCredit := sumCredit / float64(len(rawCredit))
			for ename, c := range rawCredit {
				accum[ename] += c - meanCredit
			}
		}
	}

	for ename, mult := range selfLearnState.EngineMultipliers {
		if !participated[ename] {
			// 未参与本局评估的引擎（例如离线历史日志回放时的 mortal/akagi/search）保持原倍率不被衰减
			continue
		}
		next := mult * math.Exp(accum[ename]-0.015*(mult-1.0))
		if next < metaMultMin {
			next = metaMultMin
		} else if next > metaMultMax {
			next = metaMultMax
		}
		selfLearnState.EngineMultipliers[ename] = next
	}
	for ename, d := range accum {
		if _, exists := selfLearnState.EngineMultipliers[ename]; !exists {
			next := math.Exp(d)
			if next < metaMultMin {
				next = metaMultMin
			} else if next > metaMultMax {
				next = metaMultMax
			}
			selfLearnState.EngineMultipliers[ename] = next
		}
	}
	normalizeEngineMultipliersSubsetLocked(participated)

	if isOffline {
		selfLearnState.OfflineEpisodes++
	} else {
		selfLearnState.LiveEpisodes++
	}
	if won {
		selfLearnState.Wins++
	}
	if selfDealin {
		selfLearnState.DealIns++
	}
	if tenpaiDraw {
		selfLearnState.TenpaiDraws++
	}
	selfLearnState.UpdatedAt = time.Now().Format("2006-01-02 15:04:05")
	return updatedLearner || len(accum) > 0
}

// normalizeEngineMultipliersSubsetLocked 将本次参与评估的引擎乘数几何均值锚定在 1.0，
// 防止多引擎共识时整体乘数同向漂移，同时保持未参与本轮评估的引擎（如离线日志中的外部 NN）倍率不被衰减。
func normalizeEngineMultipliersSubsetLocked(subset map[string]bool) {
	if len(subset) == 0 || len(selfLearnState.EngineMultipliers) == 0 {
		return
	}
	logSum := 0.0
	cnt := 0
	for ename, mult := range selfLearnState.EngineMultipliers {
		if !subset[ename] {
			continue
		}
		if mult > 0 {
			logSum += math.Log(mult)
			cnt++
		}
	}
	if cnt == 0 {
		return
	}
	geoMean := math.Exp(logSum / float64(cnt))
	if geoMean <= 0 || math.Abs(geoMean-1.0) < 1e-9 {
		return
	}
	for ename, mult := range selfLearnState.EngineMultipliers {
		if !subset[ename] {
			continue
		}
		next := mult / geoMean
		if next < metaMultMin {
			next = metaMultMin
		} else if next > metaMultMax {
			next = metaMultMax
		}
		selfLearnState.EngineMultipliers[ename] = next
	}
}

// onRoundOutcomeSelfLearn 在实盘小局结束（和牌/流局）时完成当居全部决策步的信用分配与模型持久化。
func onRoundOutcomeSelfLearn(eventName string, jsonBytes []byte, selfSeat, roundNumber, benNumber int) {
	key := fmt.Sprintf("%s|%d|%d", eventName, roundNumber, benNumber)
	nowMs := time.Now().UnixMilli()

	selfLearnMu.Lock()
	if lastLearnOutcomeKey == key && nowMs-lastLearnOutcomeMs < 5000 {
		liveLearnTurns = nil
		selfLearnMu.Unlock()
		return
	}
	lastLearnOutcomeKey = key
	lastLearnOutcomeMs = nowMs
	turns := liveLearnTurns
	liveLearnTurns = nil
	if !isSelfLearnEnabled() || len(turns) == 0 {
		selfLearnMu.Unlock()
		return
	}

	won, selfDealin, tenpaiDraw, ptDelta, ok := parseRoundOutcomeForLearn(eventName, jsonBytes, selfSeat)
	if !ok {
		selfLearnMu.Unlock()
		return
	}
	applyTurnOutcomeLocked(turns, false, won, selfDealin, tenpaiDraw, ptDelta)
	if activeLog := getActiveGameLogPath(); activeLog != "" {
		base := filepath.Base(activeLog)
		if selfLearnState.TrainedLogs == nil {
			selfLearnState.TrainedLogs = map[string]int{}
		}
		selfLearnState.TrainedLogs[base]++
	}
	selfLearnMu.Unlock()

	applyLearnedWeightsToPool()
	_ = saveLearnedModelToDisk()
}

// ResetSelfLearnState 将自学习权重与委员会倍率全部重置回专家先验锚点。
func ResetSelfLearnState() error {
	trainLogsMu.Lock()
	defer trainLogsMu.Unlock()

	learnerEngine.Reset()
	selfLearnMu.Lock()
	selfLearnState = LearnedModelState{
		Version:           learnedModelVersion,
		UpdatedAt:         time.Now().Format("2006-01-02 15:04:05"),
		EngineMultipliers: defaultEngineMultipliers(),
		TrainedLogs:       map[string]int{},
	}
	liveLearnTurns = nil
	lastLearnOutcomeKey = ""
	lastLearnOutcomeMs = 0
	selfLearnMu.Unlock()

	applyLearnedWeightsToPool()
	return saveLearnedModelToDisk()
}

// trainFromGamedataLogs 离线增量重放 log/gamedata-*.log 中的历史对局帧并训练模型（按文件名+局序号去重，幂等）。
func trainFromGamedataLogs(logDir string) (filesScanned int, episodesAdded int, err error) {
	trainLogsMu.Lock()
	defer trainLogsMu.Unlock()

	entries, rerr := os.ReadDir(logDir)
	if rerr != nil {
		if os.IsNotExist(rerr) {
			return 0, 0, nil
		}
		return 0, 0, rerr
	}
	var paths []string
	for _, e := range entries {
		name := e.Name()
		if !e.IsDir() && strings.HasPrefix(name, "gamedata-") && !strings.HasPrefix(name, "gamedata-console-") && strings.HasSuffix(name, ".log") {
			paths = append(paths, filepath.Join(logDir, name))
		}
	}
	sort.Strings(paths)

	selfLearnMu.Lock()
	trainedSnap := make(map[string]int, len(selfLearnState.TrainedLogs))
	for k, v := range selfLearnState.TrainedLogs {
		trainedSnap[k] = v
	}
	selfLearnMu.Unlock()

	for _, p := range paths {
		baseName := filepath.Base(p)
		fi, serr := os.Stat(p)
		if serr != nil || fi.Size() < 200 {
			continue
		}
		filesScanned++
		alreadyTrained := trainedSnap[baseName]

		f, oerr := os.Open(p)
		if oerr != nil {
			continue
		}

		rd := &majsoulRoundData{selfSeat: -1}
		rd.roundData = newGame(rd)
		rd.skipOutput = true
		rd.offlineReplay = true
		rd.gameMode = gameModeMatch
		if aid := gameConf.getActiveMajsoulAccountID(); aid > 0 {
			rd.localAccountID = aid
		}

		kyokuSeq := 0
		var offlineTurns []selfLearnTurnRecord
		var pendingView *engine.GameView

		scanner := bufio.NewScanner(f)
		scanner.Buffer(make([]byte, 64<<10), 2<<20)
		for scanner.Scan() {
			var line struct {
				Message string `json:"message"`
			}
			if json.Unmarshal(scanner.Bytes(), &line) != nil || !strings.HasPrefix(line.Message, "{") {
				continue
			}
			raw := line.Message

			var msg majsoulMessage
			if json.Unmarshal([]byte(raw), &msg) != nil {
				continue
			}
			if msg.AccountID > 0 {
				rd.localAccountID = msg.AccountID
			}

			// 终局标记仅清理挂起局缓冲，不直接当成小局和牌
			if msg.GameEndResult != nil || (msg.NotifyGameEndResult != nil && msg.NotifyGameEndResult.Result != nil) || msg.RawGameEndResult != nil {
				offlineTurns = nil
				pendingView = nil
				continue
			}

			// 检测小局和牌 / 流局结束并归因训练
			if msg.Hules != nil || (strings.Contains(raw, `"old_scores":`) && strings.Contains(raw, `"players":`)) {
				kyokuSeq++
				if kyokuSeq > alreadyTrained && len(offlineTurns) > 0 {
					evName := "lq.ActionHule"
					if msg.Hules == nil {
						evName = "lq.ActionNoTile"
					}
					seat := rd.selfSeat
					if seat < 0 {
						seat = 0
					}
					if won, selfDealin, tenpaiDraw, ptDelta, ok := parseRoundOutcomeForLearn(evName, []byte(raw), seat); ok {
						selfLearnMu.Lock()
						applyTurnOutcomeLocked(offlineTurns, true, won, selfDealin, tenpaiDraw, ptDelta)
						selfLearnMu.Unlock()
						episodesAdded++
					}
				}
				offlineTurns = nil
				pendingView = nil
				continue
			}

			// 捕捉自家出牌前的切牌动作：必须在 rd.analysis() 扣减 counts 之前读取目标牌并归入轨迹
			rd.msg = &msg
			rd.originJSON = raw
			if pendingView != nil && rd.IsDiscard() && msg.Seat != nil && rd.selfSeat >= 0 && rd.parseWho(*msg.Seat) == 0 && msg.Tile != "" {
				if kyokuSeq >= alreadyTrained {
					if chosenTile, _, terr := util.StrToTile34(msg.Tile); terr == nil && chosenTile >= 0 && chosenTile < 34 {
						if len(pendingView.Operations) == 0 {
							pendingView.Operations = []engine.Operation{{Type: 1, Index: 0}}
						}
						var piView *model.PlayerInfo
						var sh int
						var res14, inc14 util.Hand14AnalysisResultList
						if pendingView.Precomputed != nil && pendingView.Precomputed.PlayerInfo != nil {
							piView = pendingView.Precomputed.PlayerInfo
							sh = pendingView.Precomputed.Shanten
							res14 = pendingView.Precomputed.Results14
							inc14 = pendingView.Precomputed.IncResults14
						} else {
							piView = gameViewToPlayerInfo(pendingView)
							sh, res14, inc14 = util.CalculateShantenWithImproves14(piView)
						}
						if cands, ferr := engine.ExtractDiscardFeaturesWithResults(pendingView, piView, sh, res14, inc14); ferr == nil && len(cands) > 0 {
							contribs := collectOfflineEngineContribsFromResults(piView, sh, res14, inc14, cands)
							norm, top := contribsToNormAndTop(contribs, chosenTile)
							if len(offlineTurns) < maxLiveLearnTurns {
								offlineTurns = append(offlineTurns, selfLearnTurnRecord{
									step: engine.LearnerStep{
										ChosenTile: chosenTile,
										Cands:      cands,
									},
									chosenTile: chosenTile,
									engineNorm: norm,
									engineTop:  top,
								})
							}
						}
					}
				}
				pendingView = nil
			}

			if rd.IsInit() && msg.SeatList == nil {
				// 新一小局重开（清理上一局未完成的残片，防止跨局误拼接）
				offlineTurns = nil
				pendingView = nil
			}

			func() {
				defer func() { _ = recover() }()
				_ = rd.analysis()
			}()

			// 自家 14 张可切态（亲家起手14 / 自家摸牌 / 自家吃碰后），保存局面快照待下一帧 discard 对齐；跳过已立直锁定态的强制摸切
			if kyokuSeq >= alreadyTrained && rd.selfSeat >= 0 && util.CountOfTiles34(rd.counts)%3 == 2 &&
				(len(rd.players) == 0 || !rd.players[0].isReached) &&
				(rd.IsSelfNewRoundDealer() || rd.IsSelfDraw() || rd.IsSelfPonChi()) {
				pv := buildGameView(rd)
				if pv != nil && len(pv.Operations) == 0 {
					pv.Operations = []engine.Operation{{Type: 1, Index: 0}}
				}
				pendingView = pv
			}
		}
		_ = f.Close()

		selfLearnMu.Lock()
		if kyokuSeq > selfLearnState.TrainedLogs[baseName] {
			selfLearnState.TrainedLogs[baseName] = kyokuSeq
		}
		selfLearnMu.Unlock()
	}

	if episodesAdded > 0 {
		applyLearnedWeightsToPool()
		err = saveLearnedModelToDisk()
	} else {
		// 若有新扫描的日志文件记入了 kyokuSeq 但无新增可训回合，也刷新一次映射避免重复扫描
		selfLearnMu.Lock()
		changed := false
		for k, v := range selfLearnState.TrainedLogs {
			if trainedSnap[k] != v {
				changed = true
				break
			}
		}
		selfLearnMu.Unlock()
		if changed {
			err = saveLearnedModelToDisk()
		}
	}
	return filesScanned, episodesAdded, err
}

func collectOfflineEngineContribsFromResults(pi *model.PlayerInfo, shanten int, res14, inc14 util.Hand14AnalysisResultList, featCands []engine.LearnerCandFeatures) map[string][]engine.Candidate {
	contribs := make(map[string][]engine.Candidate, 3)
	if hTile := simpleBestDiscardTileFromResults(pi, shanten, res14, inc14); hTile >= 0 {
		contribs["heuristic"] = []engine.Candidate{{OpType: 1, Tile: hTile, Score: 1.0}}
	}
	if len(res14) > 0 {
		seen := make(map[int]bool, 5)
		gCands := make([]engine.Candidate, 0, 5)
		for _, r := range res14 {
			if r == nil || r.Result13 == nil || seen[r.DiscardTile] {
				continue
			}
			seen[r.DiscardTile] = true
			sc := float64(r.Result13.Waits.AllCount())
			if r.Result13.IsNaki && (len(r.Result13.YakuTypes) == 0 || (r.Result13.Shanten == 0 && r.Result13.AvgAgariRate <= 0)) {
				sc *= 0.01
			}
			gCands = append(gCands, engine.Candidate{OpType: 1, Tile: r.DiscardTile, Score: sc})
			if len(gCands) >= 5 {
				break
			}
		}
		if len(gCands) > 0 {
			sort.SliceStable(gCands, func(i, j int) bool { return gCands[i].Score > gCands[j].Score })
			contribs["greedy"] = gCands
		}
	}
	if _, lCands := learnerEngine.ScoreFeatureCands(featCands); len(lCands) > 0 {
		contribs["learner"] = lCands
	}
	return contribs
}

type LearnFeatureStatus struct {
	Key       string  `json:"key"`
	Label     string  `json:"label"`
	Prior     float64 `json:"prior"`
	Delta     float64 `json:"delta"`
	Effective float64 `json:"effective"`
	MinDelta  float64 `json:"min_delta"`
	MaxDelta  float64 `json:"max_delta"`
}

type LearnEngineWeightStatus struct {
	Name            string  `json:"name"`
	BaseWeight      float64 `json:"base_weight"`
	Multiplier      float64 `json:"multiplier"`
	EffectiveWeight float64 `json:"effective_weight"`
}

// buildLearnStatusResponse 构造 /admin/learn 只读状态响应。
func buildLearnStatusResponse() map[string]interface{} {
	st := snapshotLearnedModelState()
	cfg := gameConf.getEnginesConfig()
	baseWeights := configuredBaseWeights(cfg)
	preferred := []string{"mortal", "akagi", "mjai", "search", "learner", "heuristic", "greedy"}
	order := make([]string, 0, len(baseWeights))
	seen := make(map[string]bool, len(baseWeights))
	for _, name := range preferred {
		if _, ok := baseWeights[name]; ok {
			order = append(order, name)
			seen[name] = true
		}
	}
	var extras []string
	for name := range baseWeights {
		if !seen[name] {
			extras = append(extras, name)
		}
	}
	sort.Strings(extras)
	order = append(order, extras...)

	engList := make([]LearnEngineWeightStatus, 0, len(order))
	for _, name := range order {
		bw := baseWeights[name]
		mult := st.EngineMultipliers[name]
		if mult <= 0 {
			mult = 1.0
		}
		engList = append(engList, LearnEngineWeightStatus{
			Name:            name,
			BaseWeight:      bw,
			Multiplier:      math.Round(mult*1000) / 1000,
			EffectiveWeight: math.Round(bw*mult*1000) / 1000,
		})
	}

	feats := make([]LearnFeatureStatus, 0, engine.NumLearnerFeatures)
	for i, spec := range engine.LearnerFeatureSpecs {
		feats = append(feats, LearnFeatureStatus{
			Key:       spec.Key,
			Label:     spec.LabelZH,
			Prior:     math.Round(spec.Prior*1000) / 1000,
			Delta:     math.Round(st.DeltaW[i]*10000) / 10000,
			Effective: math.Round((spec.Prior+st.DeltaW[i])*10000) / 10000,
			MinDelta:  spec.MinDelta,
			MaxDelta:  spec.MaxDelta,
		})
	}

	totalEp := st.LiveEpisodes + st.OfflineEpisodes
	winRate := 0.0
	dealinRate := 0.0
	if totalEp > 0 {
		winRate = math.Round(float64(st.Wins)/float64(totalEp)*1000) / 10
		dealinRate = math.Round(float64(st.DealIns)/float64(totalEp)*1000) / 10
	}

	return map[string]interface{}{
		"enabled":            isSelfLearnEnabled(),
		"live_episodes":      st.LiveEpisodes,
		"offline_episodes":   st.OfflineEpisodes,
		"total_episodes":     totalEp,
		"wins":               st.Wins,
		"deal_ins":           st.DealIns,
		"tenpai_draws":       st.TenpaiDraws,
		"win_rate":           winRate,
		"deal_in_rate":       dealinRate,
		"ema_reward":         math.Round(st.EMAReward*10000) / 10000,
		"updated_at":         st.UpdatedAt,
		"mjai_configured":    baseWeights["mjai"] > 0,
		"engine_multipliers": engList,
		"features":           feats,
	}
}
