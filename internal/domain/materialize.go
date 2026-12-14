package domain

import (
	"sort"
	"strings"
	"time"
)

// ApplyMetricSpecDefaults returns a copy of mv enriched with any unset metadata
// declared in spec (kind, unit, direction, baseline, min, max, is_gate).
func ApplyMetricSpecDefaults(mv MetricValue, spec *EvalMetricSpec) MetricValue {
	out := mv
	if out.Kind == "" {
		switch {
		case out.Bool != nil:
			out.Kind = "bool"
		case out.Number != nil:
			out.Kind = "number"
		case out.Text != "":
			out.Kind = "text"
		}
	}
	if spec == nil {
		return out
	}
	specKind := strings.ToLower(strings.TrimSpace(spec.Kind))
	if specKind != "" {
		if out.Kind == "" || (out.Kind == "category" && specKind == "text") || (out.Kind == "text" && specKind == "category") {
			out.Kind = specKind
		}
	}
	if out.Unit == "" && spec.Unit != "" {
		out.Unit = spec.Unit
	}
	if out.Direction == "" && spec.Direction != "" {
		out.Direction = spec.Direction
	}
	if out.Baseline == nil && spec.Baseline != nil {
		v := *spec.Baseline
		out.Baseline = &v
	}
	if out.Min == nil && spec.Min != nil {
		v := *spec.Min
		out.Min = &v
	}
	if out.Max == nil && spec.Max != nil {
		v := *spec.Max
		out.Max = &v
	}
	if !out.IsGate && spec.IsGate {
		out.IsGate = true
	}
	return out
}

// ProjectMilestoneTimestamps converts wall-clock AchievedAt timestamps on milestones
// into exact active elapsed milliseconds (AchievedAtMS) using the trial's ActiveSlices,
// excluding cold-swap/hot-freeze pause windows. Milestones that already have AchievedAtMS
// set or lack AchievedAt are left untouched.
func ProjectMilestoneTimestamps(milestones []MilestoneResult, slices []TimeInterval) {
	if len(milestones) == 0 || len(slices) == 0 {
		return
	}
	valid := make([]TimeInterval, 0, len(slices))
	for _, sl := range slices {
		if sl.Start.IsZero() {
			continue
		}
		item := TimeInterval{Start: sl.Start.UTC()}
		if sl.End != nil && !sl.End.IsZero() {
			endUTC := sl.End.UTC()
			if !endUTC.Before(item.Start) {
				item.End = &endUTC
			} else {
				sCopy := item.Start
				item.End = &sCopy
			}
		}
		valid = append(valid, item)
	}
	if len(valid) == 0 {
		return
	}
	sort.Slice(valid, func(i, j int) bool {
		return valid[i].Start.Before(valid[j].Start)
	})

	for i := range milestones {
		if milestones[i].AchievedAtMS != nil {
			continue
		}
		if milestones[i].AchievedAt == nil || milestones[i].AchievedAt.IsZero() {
			continue
		}
		ts := milestones[i].AchievedAt.UTC()
		var elapsed time.Duration
		for _, sl := range valid {
			if ts.Before(sl.Start) {
				break
			}
			if sl.End == nil || !ts.After(*sl.End) {
				elapsed += ts.Sub(sl.Start)
				break
			}
			elapsed += sl.End.Sub(sl.Start)
		}
		ms := elapsed.Milliseconds()
		if ms < 0 {
			ms = 0
		}
		milestones[i].AchievedAtMS = &ms
	}
}

// MaterializeReward deterministically computes a Trial's materialized Reward snapshot
// from the benchmark's optional EvaluationSpec, all append-only Observations for the trial,
// the count of Arena comparisons involving the trial, and an optional fallback Reward.
func MaterializeReward(evalSpec *EvaluationSpec, observations []Observation, arenaMatchCount int, fallback *Reward) *Reward {
	// 1. Deduplicate active observations by taking latest CreatedAt per EvaluatorID.
	type indexedObs struct {
		evalID string
		idx    int
		obs    Observation
	}
	latestByEval := make(map[string]indexedObs, len(observations))
	for i, o := range observations {
		eid := effectiveEvaluatorID(o)
		prev, exists := latestByEval[eid]
		if !exists || o.CreatedAt.After(prev.obs.CreatedAt) || (o.CreatedAt.Equal(prev.obs.CreatedAt) && i > prev.idx) {
			latestByEval[eid] = indexedObs{evalID: eid, idx: i, obs: o}
		}
	}

	active := make([]indexedObs, 0, len(latestByEval))
	for _, entry := range latestByEval {
		active = append(active, entry)
	}

	primaryEval := ""
	if evalSpec != nil {
		primaryEval = strings.TrimSpace(evalSpec.PrimaryEvaluator)
	}

	// 2. Merge metrics in priority order: primary evaluator first, then human > script > llm, then evaluator_id.
	metricOrder := make([]indexedObs, len(active))
	copy(metricOrder, active)
	sort.Slice(metricOrder, func(i, j int) bool {
		pi := primaryEval != "" && metricOrder[i].evalID == primaryEval
		pj := primaryEval != "" && metricOrder[j].evalID == primaryEval
		if pi != pj {
			return pi
		}
		ri := metricSourceRank(metricOrder[i].obs.Source)
		rj := metricSourceRank(metricOrder[j].obs.Source)
		if ri != rj {
			return ri > rj
		}
		return metricOrder[i].evalID < metricOrder[j].evalID
	})

	mergedMetrics := map[string]MetricValue{}
	hasActiveScript := false
	for _, entry := range metricOrder {
		if strings.EqualFold(strings.TrimSpace(entry.obs.Source), "script") {
			hasActiveScript = true
		}
		if len(entry.obs.Metrics) == 0 {
			continue
		}
		keys := make([]string, 0, len(entry.obs.Metrics))
		for k := range entry.obs.Metrics {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			mv := entry.obs.Metrics[k]
			mv.EvaluatorID = entry.evalID
			if evalSpec != nil && len(evalSpec.Metrics) > 0 {
				if spec, ok := evalSpec.Metrics[k]; ok {
					mv = ApplyMetricSpecDefaults(mv, &spec)
				}
			}
			if _, exists := mergedMetrics[k]; !exists {
				mergedMetrics[k] = mv
			} else {
				mergedMetrics[entry.evalID+"."+k] = mv
			}
		}
	}

	// If no observations provided metrics, inherit fallback.Metrics (applying evalSpec defaults).
	if len(mergedMetrics) == 0 && fallback != nil && len(fallback.Metrics) > 0 {
		for k, mv := range fallback.Metrics {
			if evalSpec != nil && len(evalSpec.Metrics) > 0 {
				if spec, ok := evalSpec.Metrics[k]; ok {
					mv = ApplyMetricSpecDefaults(mv, &spec)
				}
			}
			mergedMetrics[k] = mv
		}
	}

	// 3. Merge milestones: latest observation providing milestones, preferring script > human > llm.
	var mergedMilestones []MilestoneResult
	var bestMS *indexedObs
	for i := range active {
		entry := &active[i]
		if len(entry.obs.Milestones) == 0 {
			continue
		}
		if bestMS == nil {
			bestMS = entry
			continue
		}
		ri := milestoneSourceRank(entry.obs.Source)
		rj := milestoneSourceRank(bestMS.obs.Source)
		if ri > rj || (ri == rj && (entry.obs.CreatedAt.After(bestMS.obs.CreatedAt) || (entry.obs.CreatedAt.Equal(bestMS.obs.CreatedAt) && entry.evalID < bestMS.evalID))) {
			bestMS = entry
		}
	}
	if bestMS != nil {
		mergedMilestones = cloneMilestones(bestMS.obs.Milestones)
	} else if fallback != nil && len(fallback.Milestones) > 0 {
		mergedMilestones = cloneMilestones(fallback.Milestones)
	}

	// 4. Compute PrimaryMetric.
	primaryMetric := ""
	if evalSpec != nil && strings.TrimSpace(evalSpec.PrimaryMetric) != "" {
		primaryMetric = strings.TrimSpace(evalSpec.PrimaryMetric)
	} else if fallback != nil && strings.TrimSpace(fallback.PrimaryMetric) != "" {
		primaryMetric = strings.TrimSpace(fallback.PrimaryMetric)
	} else {
		metricKeys := sortedMetricKeys(mergedMetrics)
		for _, k := range metricKeys {
			mv := mergedMetrics[k]
			if !mv.IsGate && mv.Number != nil {
				primaryMetric = k
				break
			}
		}
	}

	// 5. Compute Status deterministically.
	// 5a. Gate check: all is_gate metrics must be bool == true.
	gateKeys := map[string]bool{}
	for k, mv := range mergedMetrics {
		if mv.IsGate {
			gateKeys[k] = true
		}
	}
	if evalSpec != nil && (len(mergedMetrics) > 0 || hasActiveScript) {
		for k, ms := range evalSpec.Metrics {
			if ms.IsGate {
				gateKeys[k] = true
			}
		}
	}
	hasGates := len(gateKeys) > 0
	gateValid := true
	if hasGates {
		for gk := range gateKeys {
			mv, ok := mergedMetrics[gk]
			if !ok || mv.Bool == nil || !*mv.Bool {
				gateValid = false
				break
			}
		}
	}

	status := ""
	if hasGates && !gateValid {
		status = "fail"
	}

	// 5b. PassThreshold on primary metric (if gates did not already fail).
	if status == "" && evalSpec != nil && primaryMetric != "" {
		if ms, ok := evalSpec.Metrics[primaryMetric]; ok && ms.PassThreshold != nil {
			if mv, ok2 := mergedMetrics[primaryMetric]; ok2 && mv.Number != nil {
				dir := mv.Direction
				if dir == "" {
					dir = ms.Direction
				}
				if strings.EqualFold(dir, "lower") {
					if *mv.Number <= *ms.PassThreshold {
						status = "pass"
					} else {
						status = "fail"
					}
				} else {
					if *mv.Number >= *ms.PassThreshold {
						status = "pass"
					} else {
						status = "fail"
					}
				}
			}
		}
	}

	// Order active observations by verdict precedence: human > script > llm.
	verdictOrder := make([]indexedObs, len(active))
	copy(verdictOrder, active)
	sort.Slice(verdictOrder, func(i, j int) bool {
		ri := metricSourceRank(verdictOrder[i].obs.Source)
		rj := metricSourceRank(verdictOrder[j].obs.Source)
		if ri != rj {
			return ri > rj
		}
		pi := primaryEval != "" && verdictOrder[i].evalID == primaryEval
		pj := primaryEval != "" && verdictOrder[j].evalID == primaryEval
		if pi != pj {
			return pi
		}
		if !verdictOrder[i].obs.CreatedAt.Equal(verdictOrder[j].obs.CreatedAt) {
			return verdictOrder[i].obs.CreatedAt.After(verdictOrder[j].obs.CreatedAt)
		}
		return verdictOrder[i].evalID < verdictOrder[j].evalID
	})

	// 5c. Precedence human > script > llm for first active observation with Passed != nil.
	hasHumanVerdict := false
	if status == "" {
		for _, entry := range verdictOrder {
			if entry.obs.Passed != nil {
				if strings.EqualFold(strings.TrimSpace(entry.obs.Source), "human") {
					hasHumanVerdict = true
				}
				if *entry.obs.Passed {
					status = "pass"
				} else {
					status = "fail"
				}
				break
			}
		}
	}
	if status == "fail" && !hasHumanVerdict && fallback != nil && strings.EqualFold(strings.TrimSpace(fallback.Status), "timeout") {
		status = "timeout"
	}

	// 5d. Non-binary evaluated check (metrics / milestones / arena / scored observations) vs fallback.
	if status == "" {
		hasNonGateMetric := false
		for _, mv := range mergedMetrics {
			if !mv.IsGate {
				hasNonGateMetric = true
				break
			}
		}
		hasObsScore := false
		for _, entry := range verdictOrder {
			if entry.obs.Score != nil {
				hasObsScore = true
				break
			}
		}
		switch {
		case hasNonGateMetric || len(mergedMilestones) > 0 || arenaMatchCount > 0 || hasObsScore:
			status = "evaluated"
		case hasGates && gateValid:
			status = "pass"
		case fallback != nil && strings.TrimSpace(fallback.Status) != "":
			status = strings.ToLower(strings.TrimSpace(fallback.Status))
		default:
			status = "pending_evaluation"
		}
	}

	passed := status == "pass"

	// 6. Compute Score.
	var score float64
	scoreSet := false
	if primaryMetric != "" {
		if mv, ok := mergedMetrics[primaryMetric]; ok && mv.Number != nil {
			score = *mv.Number
			scoreSet = true
		}
	}
	if !scoreSet && len(mergedMilestones) > 0 {
		valSum := 0.0
		anyVal := false
		achievedCnt := 0
		for _, m := range mergedMilestones {
			if m.Value != nil {
				anyVal = true
				if m.Achieved {
					valSum += *m.Value
				}
			}
			if m.Achieved {
				achievedCnt++
			}
		}
		if anyVal {
			score = valSum
		} else {
			score = float64(achievedCnt) / float64(len(mergedMilestones))
		}
		scoreSet = true
	}
	if !scoreSet {
		for _, entry := range verdictOrder {
			if entry.obs.Score != nil {
				score = *entry.obs.Score
				scoreSet = true
				break
			}
		}
	}
	if !scoreSet {
		switch status {
		case "pass":
			score = 1.0
		case "fail", "timeout":
			score = 0.0
		default:
			if fallback != nil {
				score = fallback.Score
			}
		}
	}

	if primaryMetric == "" {
		if scoreSet && status == "evaluated" {
			primaryMetric = "score"
		} else {
			primaryMetric = "passed"
		}
	}

	// 7. Populate legacy Breakdown from numeric metrics.
	breakdown := map[string]float64{}
	for _, k := range sortedMetricKeys(mergedMetrics) {
		mv := mergedMetrics[k]
		if mv.Number != nil {
			breakdown[k] = *mv.Number
		}
	}
	if len(breakdown) == 0 && fallback != nil && len(fallback.Breakdown) > 0 {
		for k, v := range fallback.Breakdown {
			breakdown[k] = v
		}
	}
	if len(breakdown) == 0 {
		breakdown = nil
	}

	// 8. VerifierOutput, GradedAt, and Extra.
	verifierOut := ""
	for _, entry := range active {
		if strings.EqualFold(strings.TrimSpace(entry.obs.Source), "script") && strings.TrimSpace(entry.obs.Rationale) != "" {
			verifierOut = entry.obs.Rationale
			break
		}
	}
	if verifierOut == "" && fallback != nil && strings.TrimSpace(fallback.VerifierOutput) != "" {
		verifierOut = fallback.VerifierOutput
	}
	if verifierOut == "" {
		for _, entry := range verdictOrder {
			if strings.TrimSpace(entry.obs.Rationale) != "" {
				verifierOut = entry.obs.Rationale
				break
			}
		}
	}

	var gradedAt time.Time
	for _, entry := range active {
		if entry.obs.CreatedAt.After(gradedAt) {
			gradedAt = entry.obs.CreatedAt
		}
	}
	if gradedAt.IsZero() && fallback != nil && !fallback.GradedAt.IsZero() {
		gradedAt = fallback.GradedAt
	}
	if gradedAt.IsZero() {
		gradedAt = time.Now().UTC()
	}

	var extra map[string]any
	if fallback != nil && len(fallback.Extra) > 0 {
		extra = make(map[string]any, len(fallback.Extra)+1)
		for k, v := range fallback.Extra {
			extra[k] = v
		}
	}
	if arenaMatchCount > 0 {
		if extra == nil {
			extra = map[string]any{}
		}
		extra["arena_matches"] = arenaMatchCount
	}

	if len(mergedMetrics) == 0 {
		mergedMetrics = nil
	}

	return &Reward{
		Passed:         passed,
		Score:          score,
		Status:         status,
		PrimaryMetric:  primaryMetric,
		Metrics:        mergedMetrics,
		Milestones:     mergedMilestones,
		Breakdown:      breakdown,
		VerifierOutput: verifierOut,
		GradedAt:       gradedAt,
		Extra:          extra,
	}
}

func effectiveEvaluatorID(o Observation) string {
	if id := strings.TrimSpace(o.EvaluatorID); id != "" {
		return id
	}
	if src := strings.ToLower(strings.TrimSpace(o.Source)); src != "" {
		return src
	}
	return "unknown"
}

func metricSourceRank(source string) int {
	switch strings.ToLower(strings.TrimSpace(source)) {
	case "human":
		return 3
	case "script":
		return 2
	case "llm":
		return 1
	default:
		return 0
	}
}

func milestoneSourceRank(source string) int {
	switch strings.ToLower(strings.TrimSpace(source)) {
	case "script":
		return 3
	case "human":
		return 2
	case "llm":
		return 1
	default:
		return 0
	}
}

func sortedMetricKeys(m map[string]MetricValue) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// CloneMilestones returns a deep copy of a MilestoneResult slice.
func CloneMilestones(in []MilestoneResult) []MilestoneResult {
	return cloneMilestones(in)
}

func cloneMilestones(in []MilestoneResult) []MilestoneResult {
	if len(in) == 0 {
		return nil
	}
	out := make([]MilestoneResult, len(in))
	for i, m := range in {
		cp := m
		if m.Value != nil {
			v := *m.Value
			cp.Value = &v
		}
		if m.MaxValue != nil {
			v := *m.MaxValue
			cp.MaxValue = &v
		}
		if m.AchievedAt != nil {
			t := *m.AchievedAt
			cp.AchievedAt = &t
		}
		if m.AchievedAtMS != nil {
			ms := *m.AchievedAtMS
			cp.AchievedAtMS = &ms
		}
		out[i] = cp
	}
	return out
}
