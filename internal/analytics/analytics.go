package analytics

import (
	"math"
	"sort"
	"strings"

	"github.com/prismbench/prismbench/internal/domain"
)

// ComputeAblation aggregates trial metrics by treatment group (or custom groupByAxes).
// When groupByAxes is empty and comparisons are provided, Arena Elo / WinRate / ArenaMatches
// are automatically populated on each matching AblationGroup.
func ComputeAblation(job *domain.Job, trials []domain.Trial, comparisons []domain.Comparison, groupByAxes []string) *domain.AblationReport {
	if job == nil {
		return nil
	}

	var axesOrder []string
	if job.Manifest != nil && len(job.Manifest.AxesOrder) > 0 {
		axesOrder = job.Manifest.AxesOrder
	}

	type cellStat struct {
		completed int
		passed    int
	}
	type acc struct {
		groupKey        string
		axes            map[string]string
		total           int
		completed       int
		passed          int
		scoreSum        float64
		costNativeSum   float64
		currency        string
		costUSDSum      float64
		inTokSum        int
		outTokSum       int
		turnsSum        int
		durSum          int64
		durations       []float64
		costs           []float64
		ttftSum         float64
		ttftCount       int
		tpsSum          float64
		tpsCount        int
		toolSum         int
		netSum          int
		searchTrials    int
		abandonedTrials int
		taskCells       map[string]*cellStat
		byRepeat        map[int]*cellStat
		maxRepeat       int
	}

	buckets := map[string]*acc{}
	var overall domain.AblationSummary
	var overallTurns, overallSearch, overallAbandoned int
	overallTaskCells := map[string]*cellStat{}
	overallByRepeat := map[int]*cellStat{}
	configuredRepeats := 1
	if job.Manifest != nil && job.Manifest.Repeats > 1 {
		configuredRepeats = job.Manifest.Repeats
	}
	overallMaxRepeat := configuredRepeats

	for _, tr := range trials {
		gKey := tr.GroupKey
		gAxes := map[string]string{}
		if len(groupByAxes) > 0 {
			var parts []string
			for _, ax := range groupByAxes {
				v := tr.Axes[ax]
				gAxes[ax] = v
				parts = append(parts, ax+"="+v)
			}
			gKey = strings.Join(parts, "|")
		} else {
			gAxes = treatmentAxes(tr.Axes)
		}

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

		cellKey := tr.GroupKey + "|" + tr.Axes[domain.AssetKindBenchmark]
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

		isDone := tr.Status == domain.StatusCompleted || tr.Status == domain.StatusFailed || tr.Status == domain.StatusCancelled
		if isDone {
			b.completed++
			overall.CompletedTrials++
			tc.completed++
			otc.completed++
			rc.completed++
			orc.completed++
			b.durations = append(b.durations, float64(tr.DurationMS))
		}
		if tr.Reward != nil {
			b.scoreSum += tr.Reward.Score
			if tr.Reward.Passed {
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
		if tr.NetRequests > 0 {
			b.searchTrials++
			overallSearch++
		}
		if tr.PostSearchAbandoned {
			b.abandonedTrials++
			overallAbandoned++
		}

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
			if c.completed <= 0 {
				continue
			}
			k := targetK
			if c.completed < k {
				k = c.completed
			}
			sum += unbiasedPassAtK(c.completed, c.passed, k)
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
			if c.completed > 0 {
				rates = append(rates, float64(c.passed)/float64(c.completed))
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
		if b.completed > 0 {
			passRate = float64(b.passed) / float64(b.completed)
		}
		abandonRate := 0.0
		if b.searchTrials > 0 {
			abandonRate = float64(b.abandonedTrials) / float64(b.searchTrials)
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
			if tc.completed > effRepeats {
				effRepeats = tc.completed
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
		groups = append(groups, domain.AblationGroup{
			GroupKey:                  b.groupKey,
			Axes:                      b.axes,
			TotalTrials:               b.total,
			CompletedTrials:           b.completed,
			PassedTrials:              b.passed,
			PassRate:                  round4(passRate),
			Repeats:                   effRepeats,
			UniqueTasks:               len(b.taskCells),
			PassAtK:                   computePassAtK(b.taskCells, effRepeats),
			PassRateStdDev:            computeRepeatPassStdDev(b.byRepeat),
			AvgScore:                  round4(b.scoreSum / denom),
			AvgCostNative:             round4(b.costNativeSum / denom),
			CostStdDevNative:          costStd,
			TotalCostNative:           round4(b.costNativeSum),
			Currency:                  b.currency,
			AvgCostUSD:                round4(b.costUSDSum / denom),
			TotalCostUSD:              round4(b.costUSDSum),
			AvgInputTokens:            round2(float64(b.inTokSum) / denom),
			AvgOutputTokens:           round2(float64(b.outTokSum) / denom),
			AvgTurns:                  round2(float64(b.turnsSum) / denom),
			AvgDurationMS:             round2(float64(b.durSum) / denom),
			DurationStdDevMS:          durStd,
			AvgTTFTMS:                 avgTTFT,
			AvgTPS:                    avgTPS,
			AvgToolCalls:              round2(float64(b.toolSum) / denom),
			AvgNetRequests:            round2(float64(b.netSum) / denom),
			PostSearchAbandonmentRate: round4(abandonRate),
		})
	}

	if overall.CompletedTrials > 0 {
		overall.PassRate = round4(float64(overall.PassedTrials) / float64(overall.CompletedTrials))
		overall.AvgTurns = round2(float64(overallTurns) / float64(overall.CompletedTrials))
	}
	for _, tc := range overallTaskCells {
		if tc.completed > overallMaxRepeat {
			overallMaxRepeat = tc.completed
		}
	}
	overall.Repeats = overallMaxRepeat
	overall.PassAtK = computePassAtK(overallTaskCells, overallMaxRepeat)
	overall.PassRateStdDev = computeRepeatPassStdDev(overallByRepeat)
	if overallSearch > 0 {
		overall.PostSearchAbandonmentRate = round4(float64(overallAbandoned) / float64(overallSearch))
	}
	overall.TotalCostNative = round4(overall.TotalCostNative)
	overall.TotalCostUSD = round4(overall.TotalCostUSD)

	// Populate Arena Elo / WinRate / ArenaMatches on AblationGroup when comparisons exist.
	if len(groupByAxes) == 0 && len(comparisons) > 0 {
		lb := ComputeArenaLeaderboard(job.ID, trials, comparisons)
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
// per treatment group_key across all chronological comparisons in a job.
// Ranking comparisons [t1, t2, t3] expand into pairwise wins (t1>t2), (t1>t3), (t2>t3).
func ComputeArenaLeaderboard(jobID string, trials []domain.Trial, comparisons []domain.Comparison) *domain.ArenaLeaderboard {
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

	trialByID := make(map[string]domain.Trial, len(trials))
	groups := map[string]*groupStats{}
	for _, tr := range trials {
		trialByID[tr.ID] = tr
		if _, ok := groups[tr.GroupKey]; !ok {
			groups[tr.GroupKey] = &groupStats{
				groupKey: tr.GroupKey,
				axes:     treatmentAxes(tr.Axes),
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
		switch cmp.Mode {
		case "ranking":
			for i := 0; i < len(cmp.Ranking); i++ {
				trI, okI := trialByID[cmp.Ranking[i]]
				if !okI {
					continue
				}
				for j := i + 1; j < len(cmp.Ranking); j++ {
					trJ, okJ := trialByID[cmp.Ranking[j]]
					if !okJ {
						continue
					}
					applyPair(groups[trI.GroupKey], groups[trJ.GroupKey], "a")
				}
			}
		default: // pairwise
			trA, okA := trialByID[cmp.TrialAID]
			trB, okB := trialByID[cmp.TrialBID]
			if !okA || !okB {
				continue
			}
			applyPair(groups[trA.GroupKey], groups[trB.GroupKey], strings.ToLower(strings.TrimSpace(cmp.Winner)))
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
