package analytics

import (
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/prismbench/prismbench/internal/domain"
)

// ComputeAblation aggregates trial metrics by treatment group (or custom groupByAxes).
// When comparisons are provided, Arena Elo / WinRate / ArenaMatches are automatically
// populated on each matching AblationGroup across ANY groupByAxes.
func ComputeAblation(job *domain.Job, trials []domain.Trial, comparisons []domain.Comparison, groupByAxes []string) *domain.AblationReport {
	if job == nil {
		return nil
	}

	var axesOrder []string
	if job.Manifest != nil && len(job.Manifest.AxesOrder) > 0 {
		axesOrder = job.Manifest.AxesOrder
	}

	type cellStat struct {
		binary int
		passed int
	}
	type acc struct {
		groupKey      string
		axes          map[string]string
		total         int
		completed     int
		evaluated     int
		binary        int
		passed        int
		scoreSum      float64
		costNativeSum float64
		currency      string
		costUSDSum    float64
		inTokSum      int
		outTokSum     int
		turnsSum      int
		durSum        int64
		durations     []float64
		costs         []float64
		ttftSum       float64
		ttftCount     int
		tpsSum        float64
		tpsCount      int
		toolSum       int
		netSum        int
		taskCells     map[string]*cellStat
		byRepeat      map[int]*cellStat
		maxRepeat        int
		evalEntries      []evalTrialEntry
		milestoneEntries []evalTrialEntry
	}

	buckets := map[string]*acc{}
	var overall domain.AblationSummary
	var overallTurns int
	overallTaskCells := map[string]*cellStat{}
	overallByRepeat := map[int]*cellStat{}
	var overallEvalEntries []evalTrialEntry
	var overallMilestoneEntries []evalTrialEntry
	configuredRepeats := 1
	if job.Manifest != nil && job.Manifest.Repeats > 1 {
		configuredRepeats = job.Manifest.Repeats
	}
	overallMaxRepeat := configuredRepeats

	for _, tr := range trials {
		gKey, gAxes := resolveGroupKey(tr, groupByAxes)

		b, ok := buckets[gKey]
		if !ok {
			b = &acc{
				groupKey:  gKey,
				axes:      gAxes,
				taskCells: map[string]*cellStat{},
				byRepeat:  map[int]*cellStat{},
				maxRepeat: configuredRepeats,
			}
			buckets[gKey] = b
		}
		b.total++
		overall.TotalTrials++

		repIdx := tr.RepeatIndex
		if repIdx <= 0 {
			repIdx = 1
		}
		if repIdx > b.maxRepeat {
			b.maxRepeat = repIdx
		}
		if repIdx > overallMaxRepeat {
			overallMaxRepeat = repIdx
		}

		baseKey := tr.GroupKey
		if baseKey == "" {
			baseKey = gKey
		}
		cellKey := baseKey + "|" + tr.Axes[domain.AssetKindBenchmark]
		tc := b.taskCells[cellKey]
		if tc == nil {
			tc = &cellStat{}
			b.taskCells[cellKey] = tc
		}
		otc := overallTaskCells[cellKey]
		if otc == nil {
			otc = &cellStat{}
			overallTaskCells[cellKey] = otc
		}
		rc := b.byRepeat[repIdx]
		if rc == nil {
			rc = &cellStat{}
			b.byRepeat[repIdx] = rc
		}
		orc := overallByRepeat[repIdx]
		if orc == nil {
			orc = &cellStat{}
			overallByRepeat[repIdx] = orc
		}

		isDone := isTrialTerminal(tr)
		if isDone {
			b.completed++
			overall.CompletedTrials++
			b.durations = append(b.durations, float64(tr.DurationMS))
		}

		isEval, isBin, isPass := classifyTrialEval(tr)
		if isEval {
			b.evaluated++
			overall.EvaluatedTrials++
			b.scoreSum += tr.Reward.Score

			entry := buildEvalTrialEntry(tr, cellKey, repIdx)
			b.evalEntries = append(b.evalEntries, entry)
			overallEvalEntries = append(overallEvalEntries, entry)
			if len(entry.milestones) > 0 {
				b.milestoneEntries = append(b.milestoneEntries, entry)
				overallMilestoneEntries = append(overallMilestoneEntries, entry)
			}
		} else if liveMS, _ := tr.EffectiveMilestones(); len(liveMS) > 0 {
			liveEntry := evalTrialEntry{
				cellKey:    cellKey,
				repeatIdx:  repIdx,
				milestones: liveMS,
			}
			b.milestoneEntries = append(b.milestoneEntries, liveEntry)
			overallMilestoneEntries = append(overallMilestoneEntries, liveEntry)
		}
		if isBin {
			b.binary++
			overall.BinaryTrials++
			tc.binary++
			otc.binary++
			rc.binary++
			orc.binary++
			if isPass {
				b.passed++
				overall.PassedTrials++
				tc.passed++
				otc.passed++
				rc.passed++
				orc.passed++
			}
		}

		cn, cur := effectiveTrialCost(tr)
		if isDone {
			b.costs = append(b.costs, cn)
		}
		b.costNativeSum += cn
		b.currency = mergeCurrency(b.currency, cur)
		if cur == "USD" {
			b.costUSDSum += cn
		}
		b.inTokSum += tr.InputTokens
		b.outTokSum += tr.OutputTokens
		b.turnsSum += tr.Turns
		b.durSum += tr.DurationMS
		if tr.AvgTTFTMS > 0 {
			b.ttftSum += tr.AvgTTFTMS
			b.ttftCount++
		}
		if tr.TPS > 0 {
			b.tpsSum += tr.TPS
			b.tpsCount++
		}
		b.toolSum += tr.ToolCalls
		b.netSum += tr.NetRequests

		overall.TotalCostNative += cn
		overall.Currency = mergeCurrency(overall.Currency, cur)
		if cur == "USD" {
			overall.TotalCostUSD += cn
		}
		overall.TotalTokens += tr.InputTokens + tr.OutputTokens
		overallTurns += tr.Turns
	}

	computePassAtK := func(cells map[string]*cellStat, targetK int) *float64 {
		if targetK <= 1 {
			return nil
		}
		var sum float64
		count := 0
		for _, c := range cells {
			if c.binary <= 0 {
				continue
			}
			k := targetK
			if c.binary < k {
				k = c.binary
			}
			sum += unbiasedPassAtK(c.binary, c.passed, k)
			count++
		}
		if count == 0 {
			return nil
		}
		v := round4(sum / float64(count))
		return &v
	}

	computeRepeatPassStdDev := func(byRep map[int]*cellStat) *float64 {
		if len(byRep) <= 1 {
			return nil
		}
		var rates []float64
		for _, c := range byRep {
			if c.binary > 0 {
				rates = append(rates, float64(c.passed)/float64(c.binary))
			}
		}
		if len(rates) <= 1 {
			return nil
		}
		v := round4(popStdDev(rates))
		return &v
	}

	keys := make([]string, 0, len(buckets))
	for k := range buckets {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	groups := make([]domain.AblationGroup, 0, len(keys))
	for _, k := range keys {
		b := buckets[k]
		denom := float64(maxInt(b.completed, 1))
		passRate := 0.0
		if b.binary > 0 {
			passRate = float64(b.passed) / float64(b.binary)
		}
		avgScore := 0.0
		if b.evaluated > 0 {
			avgScore = round4(b.scoreSum / float64(b.evaluated))
		}
		avgTTFT := 0.0
		if b.ttftCount > 0 {
			avgTTFT = round2(b.ttftSum / float64(b.ttftCount))
		}
		avgTPS := 0.0
		if b.tpsCount > 0 {
			avgTPS = round2(b.tpsSum / float64(b.tpsCount))
		}
		effRepeats := b.maxRepeat
		for _, tc := range b.taskCells {
			if tc.binary > effRepeats {
				effRepeats = tc.binary
			}
		}
		durStd := 0.0
		if len(b.durations) > 1 {
			durStd = round2(popStdDev(b.durations))
		}
		costStd := 0.0
		if len(b.costs) > 1 {
			costStd = round4(popStdDev(b.costs))
		}

		metricAggs := computeMetricAggs(b.evalEntries)
		msAggs, msCurve := computeMilestoneStats(b.milestoneEntries)

		groups = append(groups, domain.AblationGroup{
			GroupKey:         b.groupKey,
			Axes:             b.axes,
			TotalTrials:      b.total,
			CompletedTrials:  b.completed,
			PassedTrials:     b.passed,
			EvaluatedTrials:  b.evaluated,
			BinaryTrials:     b.binary,
			PassRate:         round4(passRate),
			Repeats:          effRepeats,
			UniqueTasks:      len(b.taskCells),
			PassAtK:          computePassAtK(b.taskCells, effRepeats),
			PassRateStdDev:   computeRepeatPassStdDev(b.byRepeat),
			AvgScore:         avgScore,
			AvgCostNative:    round4(b.costNativeSum / denom),
			CostStdDevNative: costStd,
			TotalCostNative:  round4(b.costNativeSum),
			Currency:         b.currency,
			AvgCostUSD:       round4(b.costUSDSum / denom),
			TotalCostUSD:     round4(b.costUSDSum),
			AvgInputTokens:   round2(float64(b.inTokSum) / denom),
			AvgOutputTokens:  round2(float64(b.outTokSum) / denom),
			AvgTurns:         round2(float64(b.turnsSum) / denom),
			AvgDurationMS:    round2(float64(b.durSum) / denom),
			DurationStdDevMS: durStd,
			AvgTTFTMS:        avgTTFT,
			AvgTPS:           avgTPS,
			AvgToolCalls:     round2(float64(b.toolSum) / denom),
			AvgNetRequests:   round2(float64(b.netSum) / denom),
			MetricAggs:       metricAggs,
			MilestoneAggs:    msAggs,
			MilestoneCurve:   msCurve,
		})
	}

	if overall.BinaryTrials > 0 {
		overall.PassRate = round4(float64(overall.PassedTrials) / float64(overall.BinaryTrials))
	}
	if overall.CompletedTrials > 0 {
		overall.AvgTurns = round2(float64(overallTurns) / float64(overall.CompletedTrials))
	}
	for _, tc := range overallTaskCells {
		if tc.binary > overallMaxRepeat {
			overallMaxRepeat = tc.binary
		}
	}
	overall.Repeats = overallMaxRepeat
	overall.PassAtK = computePassAtK(overallTaskCells, overallMaxRepeat)
	overall.PassRateStdDev = computeRepeatPassStdDev(overallByRepeat)
	overall.TotalCostNative = round4(overall.TotalCostNative)
	overall.TotalCostUSD = round4(overall.TotalCostUSD)
	overall.MetricAggs = computeMetricAggs(overallEvalEntries)
	overall.MilestoneAggs, overall.MilestoneCurve = computeMilestoneStats(overallMilestoneEntries)

	// Populate Arena Elo / WinRate / ArenaMatches on AblationGroup across ANY groupByAxes.
	if len(comparisons) > 0 {
		lb := ComputeArenaLeaderboardByAxes(job.ID, trials, comparisons, groupByAxes)
		if lb != nil && lb.TotalComparisons > 0 {
			byGroup := make(map[string]domain.ArenaLeaderboardEntry, len(lb.Entries))
			for _, e := range lb.Entries {
				byGroup[e.GroupKey] = e
			}
			for i := range groups {
				if e, ok := byGroup[groups[i].GroupKey]; ok && e.Matches > 0 {
					elo := e.Elo
					wr := e.WinRate
					groups[i].Elo = &elo
					groups[i].WinRate = &wr
					groups[i].ArenaMatches = e.Matches
				}
			}
		}
	}

	return &domain.AblationReport{
		JobID:     job.ID,
		JobName:   job.Name,
		Status:    job.Status,
		AxesOrder: axesOrder,
		Groups:    groups,
		Overall:   overall,
	}
}

// ComputeArenaLeaderboard calculates Elo ratings (initial 1500, K=32) and W/L/T stats
// per default treatment group_key across all chronological comparisons in a job.
// Ranking comparisons [t1, t2, t3] expand into pairwise wins (t1>t2), (t1>t3), (t2>t3).
func ComputeArenaLeaderboard(jobID string, trials []domain.Trial, comparisons []domain.Comparison) *domain.ArenaLeaderboard {
	return ComputeArenaLeaderboardByAxes(jobID, trials, comparisons, nil)
}

// ComputeArenaLeaderboardByAxes calculates Elo ratings (initial 1500, K=32) and W/L/T stats
// projected onto any groupByAxes (or default treatment group_key when groupByAxes is empty).
func ComputeArenaLeaderboardByAxes(jobID string, trials []domain.Trial, comparisons []domain.Comparison, groupByAxes []string) *domain.ArenaLeaderboard {
	type groupStats struct {
		groupKey string
		axes     map[string]string
		elo      float64
		wins     int
		losses   int
		ties     int
		bothBad  int
		matches  int
	}

	groupKeyByTrialID := make(map[string]string, len(trials))
	groups := map[string]*groupStats{}
	for _, tr := range trials {
		gKey, gAxes := resolveGroupKey(tr, groupByAxes)
		groupKeyByTrialID[tr.ID] = gKey
		if _, ok := groups[gKey]; !ok {
			groups[gKey] = &groupStats{
				groupKey: gKey,
				axes:     gAxes,
				elo:      1500.0,
			}
		}
	}

	const kFactor = 32.0
	applyPair := func(gA, gB *groupStats, outcome string) {
		if gA == nil || gB == nil || gA.groupKey == gB.groupKey {
			return
		}
		gA.matches++
		gB.matches++
		expA := 1.0 / (1.0 + math.Pow(10, (gB.elo-gA.elo)/400.0))
		expB := 1.0 - expA

		switch outcome {
		case "a":
			gA.wins++
			gB.losses++
			gA.elo += kFactor * (1.0 - expA)
			gB.elo += kFactor * (0.0 - expB)
		case "b":
			gA.losses++
			gB.wins++
			gA.elo += kFactor * (0.0 - expA)
			gB.elo += kFactor * (1.0 - expB)
		case "tie":
			gA.ties++
			gB.ties++
			gA.elo += kFactor * (0.5 - expA)
			gB.elo += kFactor * (0.5 - expB)
		case "both_bad":
			gA.bothBad++
			gB.bothBad++
			gA.elo += kFactor * (0.5 - expA)
			gB.elo += kFactor * (0.5 - expB)
		}
	}

	for _, cmp := range comparisons {
		switch strings.ToLower(strings.TrimSpace(cmp.Mode)) {
		case "ranking":
			for i := 0; i < len(cmp.Ranking); i++ {
				gKeyI, okI := groupKeyByTrialID[cmp.Ranking[i]]
				if !okI {
					continue
				}
				for j := i + 1; j < len(cmp.Ranking); j++ {
					gKeyJ, okJ := groupKeyByTrialID[cmp.Ranking[j]]
					if !okJ {
						continue
					}
					applyPair(groups[gKeyI], groups[gKeyJ], "a")
				}
			}
		default: // pairwise
			gKeyA, okA := groupKeyByTrialID[cmp.TrialAID]
			gKeyB, okB := groupKeyByTrialID[cmp.TrialBID]
			if !okA || !okB {
				continue
			}
			applyPair(groups[gKeyA], groups[gKeyB], strings.ToLower(strings.TrimSpace(cmp.Winner)))
		}
	}

	entries := make([]domain.ArenaLeaderboardEntry, 0, len(groups))
	for _, g := range groups {
		winRate := 0.0
		if g.matches > 0 {
			winRate = (float64(g.wins) + 0.5*float64(g.ties)) / float64(g.matches)
		}
		entries = append(entries, domain.ArenaLeaderboardEntry{
			GroupKey: g.groupKey,
			Axes:     g.axes,
			Elo:      round2(g.elo),
			Wins:     g.wins,
			Losses:   g.losses,
			Ties:     g.ties,
			BothBad:  g.bothBad,
			Matches:  g.matches,
			WinRate:  round4(winRate),
		})
	}

	sort.Slice(entries, func(i, j int) bool {
		if entries[i].Elo != entries[j].Elo {
			return entries[i].Elo > entries[j].Elo
		}
		if entries[i].Wins != entries[j].Wins {
			return entries[i].Wins > entries[j].Wins
		}
		return entries[i].GroupKey < entries[j].GroupKey
	})
	for i := range entries {
		entries[i].Rank = i + 1
	}

	return &domain.ArenaLeaderboard{
		JobID:            jobID,
		TotalComparisons: len(comparisons),
		Entries:          entries,
	}
}

func resolveGroupKey(tr domain.Trial, groupByAxes []string) (string, map[string]string) {
	if len(groupByAxes) > 0 {
		gAxes := make(map[string]string, len(groupByAxes))
		parts := make([]string, 0, len(groupByAxes))
		for _, ax := range groupByAxes {
			v := tr.Axes[ax]
			gAxes[ax] = v
			parts = append(parts, ax+"="+v)
		}
		return strings.Join(parts, "|"), gAxes
	}
	return tr.GroupKey, treatmentAxes(tr.Axes)
}

func isTrialTerminal(tr domain.Trial) bool {
	return tr.Status == domain.StatusCompleted || tr.Status == domain.StatusFailed || tr.Status == domain.StatusCancelled
}

func classifyTrialEval(tr domain.Trial) (evaluated, binary, passed bool) {
	if tr.Status != domain.StatusCompleted || tr.Reward == nil {
		return false, false, false
	}
	if ps := tr.Reward.PassedState(); ps != nil {
		return true, true, *ps
	}
	if strings.EqualFold(strings.TrimSpace(tr.Reward.Status), "evaluated") {
		return true, false, false
	}
	return false, false, false
}

type evalTrialEntry struct {
	cellKey    string
	repeatIdx  int
	metrics    map[string]domain.MetricValue
	milestones []domain.MilestoneResult
	hasGate    bool
	gateValid  bool
}

func buildEvalTrialEntry(tr domain.Trial, cellKey string, repIdx int) evalTrialEntry {
	metrics := extractTrialMetrics(tr.Reward)
	hasGate := false
	gateValid := true
	for _, mv := range metrics {
		if mv.IsGate {
			hasGate = true
			if mv.Bool == nil || !*mv.Bool {
				gateValid = false
			}
		}
	}
	milestones, _ := tr.EffectiveMilestones()
	return evalTrialEntry{
		cellKey:    cellKey,
		repeatIdx:  repIdx,
		metrics:    metrics,
		milestones: milestones,
		hasGate:    hasGate,
		gateValid:  gateValid,
	}
}

func extractTrialMetrics(r *domain.Reward) map[string]domain.MetricValue {
	if r == nil {
		return nil
	}
	if len(r.Metrics) > 0 {
		return r.Metrics
	}
	scoreVal := r.Score
	out := map[string]domain.MetricValue{
		"score": {Kind: "number", Number: &scoreVal, Direction: "higher"},
	}
	if ps := r.PassedState(); ps != nil {
		out["passed"] = domain.BoolMetric(*ps)
	}
	return out
}

func normalizeMetricKind(mv domain.MetricValue) string {
	k := strings.ToLower(strings.TrimSpace(mv.Kind))
	if k != "" {
		return k
	}
	switch {
	case mv.Bool != nil:
		return "bool"
	case mv.Number != nil:
		return "number"
	case mv.Text != "":
		return "text"
	default:
		return ""
	}
}

func computeMetricAggs(entries []evalTrialEntry) map[string]domain.MetricAgg {
	if len(entries) == 0 {
		return nil
	}

	type boolCell struct {
		n int
		c int
	}
	type numCell struct {
		validVals []float64
	}
	type metricBucket struct {
		name            string
		kind            string
		n               int
		validN          int
		anyTrialHasGate bool
		units           map[string]struct{}
		firstUnit       string
		directions      map[string]struct{}
		firstDirection  string
		trueCount       int
		boolCells       map[string]*boolCell
		validVals       []float64
		numCells        map[string]*numCell
		counts          map[string]int
	}

	groupGateTotal := 0
	groupGatePassed := 0
	byName := map[string]*metricBucket{}

	for _, e := range entries {
		if e.hasGate {
			groupGateTotal++
			if e.gateValid {
				groupGatePassed++
			}
		}
		for name, mv := range e.metrics {
			kind := normalizeMetricKind(mv)
			if kind == "" {
				continue
			}
			mb := byName[name]
			if mb == nil {
				mb = &metricBucket{
					name:       name,
					kind:       kind,
					units:      map[string]struct{}{},
					directions: map[string]struct{}{},
					boolCells:  map[string]*boolCell{},
					numCells:   map[string]*numCell{},
					counts:     map[string]int{},
				}
				byName[name] = mb
			} else if mb.kind == "text" && kind == "category" {
				mb.kind = "category"
			}
			if e.hasGate {
				mb.anyTrialHasGate = true
			}

			switch kind {
			case "bool":
				if mv.Bool == nil {
					continue
				}
				mb.n++
				mb.validN++
				bc := mb.boolCells[e.cellKey]
				if bc == nil {
					bc = &boolCell{}
					mb.boolCells[e.cellKey] = bc
				}
				bc.n++
				if *mv.Bool {
					mb.trueCount++
					bc.c++
				}
			case "number":
				if mv.Number == nil || math.IsNaN(*mv.Number) || math.IsInf(*mv.Number, 0) {
					continue
				}
				mb.n++
				if u := strings.TrimSpace(mv.Unit); u != "" {
					if mb.firstUnit == "" {
						mb.firstUnit = u
					}
					mb.units[u] = struct{}{}
				}
				if d := strings.ToLower(strings.TrimSpace(mv.Direction)); d != "" {
					if mb.firstDirection == "" {
						mb.firstDirection = d
					}
					mb.directions[d] = struct{}{}
				}
				if e.gateValid {
					mb.validN++
					mb.validVals = append(mb.validVals, *mv.Number)
					nc := mb.numCells[e.cellKey]
					if nc == nil {
						nc = &numCell{}
						mb.numCells[e.cellKey] = nc
					}
					nc.validVals = append(nc.validVals, *mv.Number)
				}
			case "category":
				mb.n++
				mb.validN++
				mb.counts[mv.Text]++
			default: // "text"
				mb.n++
				mb.validN++
			}
		}
	}

	if len(byName) == 0 {
		return nil
	}

	kList := []int{1, 2, 3, 5}
	out := make(map[string]domain.MetricAgg, len(byName))

	for name, mb := range byName {
		agg := domain.MetricAgg{
			Name:   mb.name,
			Kind:   mb.kind,
			N:      mb.n,
			ValidN: mb.validN,
		}

		switch mb.kind {
		case "bool":
			if mb.n > 0 {
				pr := round4(float64(mb.trueCount) / float64(mb.n))
				agg.PassRate = &pr

				passAtK := map[string]float64{}
				passPowerK := map[string]float64{}
				for _, k := range kList {
					var sumAt, sumPow float64
					cellsWithK := 0
					for _, bc := range mb.boolCells {
						if bc.n < k {
							continue
						}
						sumAt += unbiasedPassAtK(bc.n, bc.c, k)
						sumPow += unbiasedPassPowerK(bc.n, bc.c, k)
						cellsWithK++
					}
					if cellsWithK > 0 {
						ks := strconv.Itoa(k)
						passAtK[ks] = round4(sumAt / float64(cellsWithK))
						passPowerK[ks] = round4(sumPow / float64(cellsWithK))
					}
				}
				if len(passAtK) > 0 {
					agg.PassAtK = passAtK
				}
				if len(passPowerK) > 0 {
					agg.PassPowerK = passPowerK
				}
			}

		case "number":
			if len(mb.units) > 1 {
				agg.IncompatibleUnits = true
			} else if mb.firstUnit != "" {
				agg.Unit = mb.firstUnit
			}
			if len(mb.directions) > 1 {
				agg.IncompatibleDirections = true
			} else if mb.firstDirection != "" {
				agg.Direction = mb.firstDirection
			}
			if mb.anyTrialHasGate && groupGateTotal > 0 {
				gpr := round4(float64(groupGatePassed) / float64(groupGateTotal))
				agg.GatePassRate = &gpr
			}
			if !agg.IncompatibleUnits && len(mb.validVals) > 0 {
				sorted := make([]float64, len(mb.validVals))
				copy(sorted, mb.validVals)
				sort.Float64s(sorted)

				sum := 0.0
				allPos := true
				logSum := 0.0
				for _, v := range sorted {
					sum += v
					if v > 0 {
						logSum += math.Log(v)
					} else {
						allPos = false
					}
				}
				meanV := round4(sum / float64(len(sorted)))
				medV := round4(medianSortedFloat64(sorted))
				minV := round4(sorted[0])
				maxV := round4(sorted[len(sorted)-1])
				stdV := round4(popStdDev(sorted))

				agg.Mean = &meanV
				agg.Median = &medV
				agg.Min = &minV
				agg.Max = &maxV
				agg.Std = &stdV
				if allPos {
					gmV := round4(math.Exp(logSum / float64(len(sorted))))
					agg.GeoMean = &gmV
				}

				if !agg.IncompatibleDirections && agg.Direction != "none" {
					lowerIsBetter := agg.Direction == "lower"
					bestAtK := map[string]float64{}
					for _, k := range kList {
						var sumBest float64
						cellsWithK := 0
						for _, nc := range mb.numCells {
							if len(nc.validVals) < k {
								continue
							}
							sumBest += expectedBestOfK(nc.validVals, k, lowerIsBetter)
							cellsWithK++
						}
						if cellsWithK > 0 {
							bestAtK[strconv.Itoa(k)] = round4(sumBest / float64(cellsWithK))
						}
					}
					if len(bestAtK) > 0 {
						agg.BestAtK = bestAtK
					}
				}
			}

		case "category":
			if len(mb.counts) > 0 {
				agg.Counts = mb.counts
				bestKey := ""
				bestCount := -1
				for ck, cnt := range mb.counts {
					if cnt > bestCount || (cnt == bestCount && ck < bestKey) {
						bestCount = cnt
						bestKey = ck
					}
				}
				agg.Mode = bestKey
			}
		}

		out[name] = agg
	}
	return out
}

func computeMilestoneStats(entries []evalTrialEntry) ([]domain.MilestoneAgg, []domain.MilestoneTimePoint) {
	if len(entries) == 0 {
		return nil, nil
	}

	type msBucket struct {
		id           string
		label        string
		group        string
		order        int
		totalN       int
		achievedN    int
		values       []float64
		maxValue     *float64
		achievedAtMS []int64
	}
	type msEvent struct {
		elapsedMS int64
		value     float64
	}

	byID := map[string]*msBucket{}
	var events []msEvent
	milestoneTrials := 0

	for _, e := range entries {
		if len(e.milestones) == 0 {
			continue
		}
		milestoneTrials++
		for _, ms := range e.milestones {
			if ms.ID == "" {
				continue
			}
			mb := byID[ms.ID]
			if mb == nil {
				mb = &msBucket{id: ms.ID}
				byID[ms.ID] = mb
			}
			if mb.label == "" && ms.Label != "" {
				mb.label = ms.Label
			}
			if mb.group == "" && ms.Group != "" {
				mb.group = ms.Group
			}
			if mb.order == 0 && ms.Order != 0 {
				mb.order = ms.Order
			}
			if mb.maxValue == nil && ms.MaxValue != nil {
				v := *ms.MaxValue
				mb.maxValue = &v
			}
			mb.totalN++
			if ms.Value != nil {
				mb.values = append(mb.values, *ms.Value)
			}
			if ms.Achieved {
				mb.achievedN++
				if ms.AchievedAtMS != nil {
					t := *ms.AchievedAtMS
					mb.achievedAtMS = append(mb.achievedAtMS, t)
					evVal := 0.0
					if ms.Value != nil {
						evVal = *ms.Value
					}
					events = append(events, msEvent{elapsedMS: t, value: evVal})
				}
			}
		}
	}

	if milestoneTrials == 0 || len(byID) == 0 {
		return nil, nil
	}

	aggs := make([]domain.MilestoneAgg, 0, len(byID))
	for _, mb := range byID {
		rate := 0.0
		if mb.totalN > 0 {
			rate = round4(float64(mb.achievedN) / float64(mb.totalN))
		}
		a := domain.MilestoneAgg{
			ID:          mb.id,
			Label:       mb.label,
			Group:       mb.group,
			Order:       mb.order,
			TotalN:      mb.totalN,
			AchievedN:   mb.achievedN,
			AchieveRate: rate,
			MaxValue:    mb.maxValue,
		}
		if len(mb.values) > 0 {
			sum := 0.0
			for _, v := range mb.values {
				sum += v
			}
			mv := round4(sum / float64(len(mb.values)))
			a.MeanValue = &mv
		}
		if len(mb.achievedAtMS) > 0 {
			med := medianInt64(mb.achievedAtMS)
			a.MedianAchievedAtMS = &med
		}
		aggs = append(aggs, a)
	}

	sort.Slice(aggs, func(i, j int) bool {
		zi, zj := aggs[i].Order == 0, aggs[j].Order == 0
		if zi != zj {
			return !zi
		}
		if aggs[i].Order != aggs[j].Order {
			return aggs[i].Order < aggs[j].Order
		}
		if aggs[i].Group != aggs[j].Group {
			return aggs[i].Group < aggs[j].Group
		}
		return aggs[i].ID < aggs[j].ID
	})

	var curve []domain.MilestoneTimePoint
	if len(events) > 0 {
		sort.Slice(events, func(i, j int) bool {
			return events[i].elapsedMS < events[j].elapsedMS
		})
		allPoints := make([]domain.MilestoneTimePoint, 0, len(events))
		cumAchieved := 0
		cumValue := 0.0
		denom := float64(milestoneTrials)
		for i := 0; i < len(events); {
			t := events[i].elapsedMS
			for i < len(events) && events[i].elapsedMS == t {
				cumAchieved++
				cumValue += events[i].value
				i++
			}
			allPoints = append(allPoints, domain.MilestoneTimePoint{
				ElapsedMS:    t,
				MeanAchieved: round4(float64(cumAchieved) / denom),
				MeanValue:    round4(cumValue / denom),
			})
		}

		const maxCurvePoints = 60
		if len(allPoints) <= maxCurvePoints {
			curve = allPoints
		} else {
			curve = make([]domain.MilestoneTimePoint, 0, maxCurvePoints)
			lastIdx := -1
			for i := 0; i < maxCurvePoints; i++ {
				idx := i * (len(allPoints) - 1) / (maxCurvePoints - 1)
				if idx == lastIdx {
					continue
				}
				lastIdx = idx
				curve = append(curve, allPoints[idx])
			}
		}
	}

	return aggs, curve
}

func treatmentAxes(axes map[string]string) map[string]string {
	out := make(map[string]string, len(axes))
	hasNonBench := false
	for k := range axes {
		if k != domain.AssetKindBenchmark {
			hasNonBench = true
			break
		}
	}
	for k, v := range axes {
		if hasNonBench && k == domain.AssetKindBenchmark {
			continue
		}
		out[k] = v
	}
	return out
}

// unbiasedPassAtK computes Chen et al. (2021) unbiased Pass@k = 1 - C(n-c, k)/C(n, k).
func unbiasedPassAtK(n, c, k int) float64 {
	if n <= 0 || c <= 0 || k <= 0 {
		return 0.0
	}
	if n-c < k {
		return 1.0
	}
	prod := 1.0
	for i := 0; i < k; i++ {
		prod *= float64(n-c-i) / float64(n-i)
	}
	res := 1.0 - prod
	if res < 0 {
		return 0
	}
	if res > 1 {
		return 1
	}
	return res
}

// unbiasedPassPowerK computes Yao et al. (2024) unbiased pass^k = C(c, k)/C(n, k),
// representing the probability that ALL k repeats drawn without replacement pass.
// When k == n, this equals 1.0 iff all n repeats passed, else 0.0.
func unbiasedPassPowerK(n, c, k int) float64 {
	if n <= 0 || k <= 0 || c < k || n < k {
		return 0.0
	}
	prod := 1.0
	for i := 0; i < k; i++ {
		prod *= float64(c-i) / float64(n-i)
	}
	if prod < 0 {
		return 0
	}
	if prod > 1 {
		return 1
	}
	return prod
}

// expectedBestOfK returns the exact expected best value when drawing k samples
// without replacement from vals (len(vals) >= k).
// When lowerIsBetter is true, "best" is minimum; otherwise maximum.
func expectedBestOfK(vals []float64, k int, lowerIsBetter bool) float64 {
	n := len(vals)
	if n == 0 || k <= 0 || k > n {
		return 0
	}
	sorted := make([]float64, n)
	copy(sorted, vals)
	if lowerIsBetter {
		sort.Slice(sorted, func(i, j int) bool { return sorted[i] > sorted[j] })
	} else {
		sort.Float64s(sorted)
	}
	if k == n {
		return sorted[n-1]
	}
	if k == 1 {
		sum := 0.0
		for _, v := range sorted {
			sum += v
		}
		return sum / float64(n)
	}
	logDenom := logComb(n, k)
	acc := 0.0
	for j := k - 1; j < n; j++ {
		w := math.Exp(logComb(j, k-1) - logDenom)
		acc += w * sorted[j]
	}
	return acc
}

func logComb(n, k int) float64 {
	if k < 0 || k > n {
		return math.Inf(-1)
	}
	a, _ := math.Lgamma(float64(n + 1))
	b, _ := math.Lgamma(float64(k + 1))
	c, _ := math.Lgamma(float64(n - k + 1))
	return a - b - c
}

func medianSortedFloat64(sorted []float64) float64 {
	n := len(sorted)
	if n == 0 {
		return 0
	}
	if n%2 == 1 {
		return sorted[n/2]
	}
	return (sorted[n/2-1] + sorted[n/2]) / 2.0
}

func medianInt64(vals []int64) int64 {
	n := len(vals)
	if n == 0 {
		return 0
	}
	sorted := make([]int64, n)
	copy(sorted, vals)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	if n%2 == 1 {
		return sorted[n/2]
	}
	return (sorted[n/2-1] + sorted[n/2]) / 2
}

func popStdDev(vals []float64) float64 {
	if len(vals) <= 1 {
		return 0
	}
	var sum float64
	for _, v := range vals {
		sum += v
	}
	mean := sum / float64(len(vals))
	var sq float64
	for _, v := range vals {
		d := v - mean
		sq += d * d
	}
	return math.Sqrt(sq / float64(len(vals)))
}

func effectiveTrialCost(tr domain.Trial) (float64, string) {
	cn := tr.CostNative
	cur := strings.ToUpper(strings.TrimSpace(tr.Currency))
	if cn == 0 && tr.CostUSD > 0 {
		cn = tr.CostUSD
		if cur == "" {
			cur = "USD"
		}
	}
	return cn, cur
}

func mergeCurrency(existing, next string) string {
	n := strings.ToUpper(strings.TrimSpace(next))
	if n == "" {
		return existing
	}
	if existing == "" {
		return n
	}
	if existing != n {
		return "MIXED"
	}
	return existing
}

func round2(v float64) float64 { return math.Round(v*100) / 100 }
func round4(v float64) float64 { return math.Round(v*10000) / 10000 }

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
