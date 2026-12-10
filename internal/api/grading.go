package api

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/prismbench/prismbench/internal/analytics"
	"github.com/prismbench/prismbench/internal/domain"
)

const previewCSP = "default-src 'self' 'unsafe-inline' 'unsafe-eval' data: blob:; connect-src 'none';"

// handlePreviewFile serves `<trialDir>/deliverables/<filepath>` safely inside sandboxed CSP headers.
func (s *Server) handlePreviewFile(w http.ResponseWriter, r *http.Request) {
	trialID := r.PathValue("trial_id")
	rawRel := r.PathValue("filepath")

	// Reject obvious traversal attempts immediately
	if trialID == "" || rawRel == "" || strings.Contains(rawRel, "..") || strings.ContainsRune(rawRel, 0) {
		writeError(w, http.StatusBadRequest, "invalid preview path")
		return
	}

	trial, err := s.store.GetTrial(r.Context(), trialID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if trial == nil {
		writeError(w, http.StatusNotFound, fmt.Sprintf("trial %q not found", trialID))
		return
	}

	trialDir := trial.ArtifactDir
	if trialDir == "" {
		trialDir = s.artifacts.TrialDir(trial.JobID, trial.ID)
	}
	delivRoot, err := filepath.Abs(filepath.Join(trialDir, "deliverables"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	cleanRel := filepath.Clean(filepath.FromSlash(strings.TrimLeft(rawRel, "/")))
	if cleanRel == "." || strings.HasPrefix(cleanRel, "..") {
		writeError(w, http.StatusBadRequest, "invalid preview path")
		return
	}

	target, err := filepath.Abs(filepath.Join(delivRoot, cleanRel))
	if err != nil || (target != delivRoot && !strings.HasPrefix(target, delivRoot+string(filepath.Separator))) {
		writeError(w, http.StatusForbidden, "path outside deliverables directory")
		return
	}

	info, err := os.Stat(target)
	if err != nil || info.IsDir() {
		writeError(w, http.StatusNotFound, "deliverable file not found")
		return
	}

	// Verify realpath after symlink resolution stays inside delivRoot
	if realRoot, err1 := filepath.EvalSymlinks(delivRoot); err1 == nil {
		if realTarget, err2 := filepath.EvalSymlinks(target); err2 == nil {
			if realTarget != realRoot && !strings.HasPrefix(realTarget, realRoot+string(filepath.Separator)) {
				writeError(w, http.StatusForbidden, "symlink outside deliverables directory")
				return
			}
		}
	}

	f, err := os.Open(target)
	if err != nil {
		writeError(w, http.StatusNotFound, "deliverable file not found")
		return
	}
	defer f.Close()

	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", previewCSP)
	http.ServeContent(w, r, info.Name(), info.ModTime(), f)
}

func (s *Server) handleListTrialDeliverables(w http.ResponseWriter, r *http.Request) {
	trialID := r.PathValue("id")
	trial, err := s.store.GetTrial(r.Context(), trialID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if trial == nil {
		writeError(w, http.StatusNotFound, fmt.Sprintf("trial %q not found", trialID))
		return
	}
	items, err := s.store.ListDeliverablesByTrial(r.Context(), trialID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleListTrialObservations(w http.ResponseWriter, r *http.Request) {
	trialID := r.PathValue("id")
	trial, err := s.store.GetTrial(r.Context(), trialID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if trial == nil {
		writeError(w, http.StatusNotFound, fmt.Sprintf("trial %q not found", trialID))
		return
	}
	items, err := s.store.ListObservationsByTrial(r.Context(), trialID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleCreateTrialObservation(w http.ResponseWriter, r *http.Request) {
	trialID := r.PathValue("id")
	trial, err := s.store.GetTrial(r.Context(), trialID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if trial == nil {
		writeError(w, http.StatusNotFound, fmt.Sprintf("trial %q not found", trialID))
		return
	}

	var obs domain.Observation
	if err := json.NewDecoder(r.Body).Decode(&obs); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json body: "+err.Error())
		return
	}
	obs.ID = "obs_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:10]
	obs.TrialID = trial.ID
	obs.JobID = trial.JobID
	if strings.TrimSpace(obs.Source) == "" {
		obs.Source = "human"
	}
	obs.CreatedAt = time.Now().UTC()

	if err := s.store.CreateObservation(r.Context(), &obs); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, obs)
}

func (s *Server) handleListJobComparisons(w http.ResponseWriter, r *http.Request) {
	jobID := r.PathValue("id")
	job, err := s.store.GetJob(r.Context(), jobID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if job == nil {
		writeError(w, http.StatusNotFound, fmt.Sprintf("job %q not found", jobID))
		return
	}
	items, err := s.store.ListComparisonsByJob(r.Context(), jobID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleCreateJobComparison(w http.ResponseWriter, r *http.Request) {
	jobID := r.PathValue("id")
	job, err := s.store.GetJob(r.Context(), jobID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if job == nil {
		writeError(w, http.StatusNotFound, fmt.Sprintf("job %q not found", jobID))
		return
	}

	var cmp domain.Comparison
	if err := json.NewDecoder(r.Body).Decode(&cmp); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json body: "+err.Error())
		return
	}

	cmp.Mode = strings.ToLower(strings.TrimSpace(cmp.Mode))
	if cmp.Mode == "" {
		if len(cmp.Ranking) > 0 {
			cmp.Mode = "ranking"
		} else {
			cmp.Mode = "pairwise"
		}
	}
	if cmp.Mode != "pairwise" && cmp.Mode != "ranking" {
		writeError(w, http.StatusBadRequest, "mode must be 'pairwise' or 'ranking'")
		return
	}
	if strings.TrimSpace(cmp.JudgeKind) == "" {
		cmp.JudgeKind = "human"
	}

	trials, err := s.store.ListTrialsByJob(r.Context(), jobID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	trialMap := make(map[string]domain.Trial, len(trials))
	for _, tr := range trials {
		trialMap[tr.ID] = tr
	}

	var referencedIDs []string
	switch cmp.Mode {
	case "pairwise":
		if cmp.TrialAID == "" || cmp.TrialBID == "" {
			writeError(w, http.StatusBadRequest, "pairwise comparison requires trial_a_id and trial_b_id")
			return
		}
		if cmp.TrialAID == cmp.TrialBID {
			writeError(w, http.StatusBadRequest, "trial_a_id and trial_b_id must be distinct")
			return
		}
		cmp.Winner = strings.ToLower(strings.TrimSpace(cmp.Winner))
		switch cmp.Winner {
		case "a", "b", "tie", "both_bad":
		default:
			writeError(w, http.StatusBadRequest, "winner must be one of: a, b, tie, both_bad")
			return
		}
		referencedIDs = []string{cmp.TrialAID, cmp.TrialBID}
	case "ranking":
		if len(cmp.Ranking) < 2 {
			writeError(w, http.StatusBadRequest, "ranking comparison requires at least 2 trial IDs")
			return
		}
		seen := map[string]bool{}
		for _, id := range cmp.Ranking {
			if id == "" || seen[id] {
				writeError(w, http.StatusBadRequest, "ranking trial IDs must be non-empty and unique")
				return
			}
			seen[id] = true
		}
		referencedIDs = cmp.Ranking
	}

	revealed := make(map[string]map[string]any, len(referencedIDs))
	for _, tid := range referencedIDs {
		tr, ok := trialMap[tid]
		if !ok {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("trial %q does not belong to job %q", tid, jobID))
			return
		}
		if cmp.TaskID == "" {
			cmp.TaskID = tr.Axes[domain.AssetKindBenchmark]
		}
		rev := map[string]any{
			"trial_id":  tr.ID,
			"group_key": tr.GroupKey,
			"axes":      tr.Axes,
		}
		if len(tr.ModelSlots) > 0 {
			rev["model_slots"] = tr.ModelSlots
		}
		revealed[tr.ID] = rev
	}

	cmp.ID = "cmp_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:10]
	cmp.JobID = jobID
	cmp.CreatedAt = time.Now().UTC()

	if err := s.store.CreateComparison(r.Context(), &cmp); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if s.artifacts != nil {
		_ = s.artifacts.AppendComparisonJSONL(jobID, cmp)
	}

	// Reconcile pending_evaluation subjective trials so MonitorView & job pass counters
	// immediately reflect human/judge arena decisions instead of staying stuck in pending_evaluation.
	s.applyComparisonToPendingTrials(r.Context(), jobID, &cmp, trialMap)

	writeJSON(w, http.StatusCreated, map[string]any{
		"comparison": cmp,
		"revealed":   revealed,
	})
}

func (s *Server) applyComparisonToPendingTrials(ctx context.Context, jobID string, cmp *domain.Comparison, trialMap map[string]domain.Trial) {
	if cmp == nil {
		return
	}
	type evalOutcome struct {
		passed bool
		score  float64
		status string
		label  string
	}
	updates := map[string]evalOutcome{}
	switch cmp.Mode {
	case "pairwise":
		switch cmp.Winner {
		case "a":
			updates[cmp.TrialAID] = evalOutcome{passed: true, score: 1.0, status: "pass", label: "win"}
			updates[cmp.TrialBID] = evalOutcome{passed: false, score: 0.0, status: "fail", label: "loss"}
		case "b":
			updates[cmp.TrialAID] = evalOutcome{passed: false, score: 0.0, status: "fail", label: "loss"}
			updates[cmp.TrialBID] = evalOutcome{passed: true, score: 1.0, status: "pass", label: "win"}
		case "tie":
			updates[cmp.TrialAID] = evalOutcome{passed: true, score: 0.5, status: "pass", label: "tie"}
			updates[cmp.TrialBID] = evalOutcome{passed: true, score: 0.5, status: "pass", label: "tie"}
		case "both_bad":
			updates[cmp.TrialAID] = evalOutcome{passed: false, score: 0.0, status: "fail", label: "both_bad"}
			updates[cmp.TrialBID] = evalOutcome{passed: false, score: 0.0, status: "fail", label: "both_bad"}
		}
	case "ranking":
		n := len(cmp.Ranking)
		for idx, tid := range cmp.Ranking {
			score := 0.0
			if n > 1 {
				score = float64(n-1-idx) / float64(n-1)
			}
			passed := score >= 0.5
			status := "fail"
			if passed {
				status = "pass"
			}
			updates[tid] = evalOutcome{passed: passed, score: score, status: status, label: fmt.Sprintf("rank_%d", idx+1)}
		}
	}

	now := time.Now().UTC()
	anyUpdated := false
	for tid, out := range updates {
		tr, ok := trialMap[tid]
		if !ok || tr.Status != domain.StatusCompleted {
			continue
		}
		// Only transition trials that are still awaiting evaluation (or previously updated by arena comparison);
		// never overwrite objective auto-graded rewards or explicit rubric human observations.
		isPending := tr.Reward == nil || tr.Reward.Status == "pending_evaluation"
		isArenaScored := tr.Reward != nil && tr.Reward.Extra != nil && tr.Reward.Extra["source"] == "arena_comparison"
		if !isPending && !isArenaScored {
			continue
		}
		extra := map[string]any{}
		if tr.Reward != nil && tr.Reward.Extra != nil {
			for k, v := range tr.Reward.Extra {
				extra[k] = v
			}
		}
		extra["source"] = "arena_comparison"
		extra["comparison_id"] = cmp.ID
		extra["arena_outcome"] = out.label
		tr.Reward = &domain.Reward{
			Passed:   out.passed,
			Score:    out.score,
			Status:   out.status,
			GradedAt: now,
			Extra:    extra,
		}
		if err := s.store.UpdateTrial(ctx, &tr); err == nil {
			anyUpdated = true
			if s.bus != nil {
				s.bus.Publish(jobID, "trial.updated", tr)
			}
		}
	}
	if anyUpdated {
		if updatedJob, err := s.store.RecalculateJobSummary(ctx, jobID); err == nil && updatedJob != nil && s.bus != nil {
			s.bus.Publish(jobID, "job.updated", *updatedJob)
		}
	}
}

func (s *Server) handleJobArenaNext(w http.ResponseWriter, r *http.Request) {
	jobID := r.PathValue("id")
	job, err := s.store.GetJob(r.Context(), jobID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if job == nil {
		writeError(w, http.StatusNotFound, fmt.Sprintf("job %q not found", jobID))
		return
	}

	mode := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("mode")))
	if mode == "" {
		mode = "pairwise"
	}
	if mode != "pairwise" && mode != "ranking" {
		writeError(w, http.StatusBadRequest, "mode must be 'pairwise' or 'ranking'")
		return
	}
	taskFilter := strings.TrimSpace(r.URL.Query().Get("task_id"))
	rankCount := 4
	if rawCount := strings.TrimSpace(r.URL.Query().Get("count")); rawCount != "" {
		if n, perr := strconv.Atoi(rawCount); perr == nil && n >= 2 {
			rankCount = n
		}
	}

	trials, err := s.store.ListTrialsByJob(r.Context(), jobID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	comparisons, err := s.store.ListComparisonsByJob(r.Context(), jobID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	allDelivs, err := s.store.ListDeliverablesByJob(r.Context(), jobID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	delivsByTrial := map[string][]domain.Deliverable{}
	for _, d := range allDelivs {
		delivsByTrial[d.TrialID] = append(delivsByTrial[d.TrialID], d)
	}

	// Count existing comparisons per unordered trial pair and per individual trial
	pairKey := func(a, b string) string {
		if a < b {
			return a + "|" + b
		}
		return b + "|" + a
	}
	pairCounts := map[string]int{}
	trialCmpCounts := map[string]int{}
	for _, c := range comparisons {
		if c.Mode == "ranking" {
			for i := 0; i < len(c.Ranking); i++ {
				trialCmpCounts[c.Ranking[i]]++
				for j := i + 1; j < len(c.Ranking); j++ {
					pairCounts[pairKey(c.Ranking[i], c.Ranking[j])]++
				}
			}
		} else if c.TrialAID != "" && c.TrialBID != "" {
			pairCounts[pairKey(c.TrialAID, c.TrialBID)]++
			trialCmpCounts[c.TrialAID]++
			trialCmpCounts[c.TrialBID]++
		}
	}

	// Group completed trials by task ID
	byTask := map[string][]domain.Trial{}
	for _, tr := range trials {
		if tr.Status != domain.StatusCompleted {
			continue
		}
		tid := tr.Axes[domain.AssetKindBenchmark]
		if taskFilter != "" && tid != taskFilter {
			continue
		}
		byTask[tid] = append(byTask[tid], tr)
	}

	taskIDs := make([]string, 0, len(byTask))
	for tid := range byTask {
		taskIDs = append(taskIDs, tid)
	}
	sort.Strings(taskIDs)

	type candidatePair struct {
		taskID     string
		a          domain.Trial
		b          domain.Trial
		count      int
		needsHuman bool
	}
	var allPairs []candidatePair
	remainingUnseen := 0
	for _, tid := range taskIDs {
		ts := byTask[tid]
		for i := 0; i < len(ts); i++ {
			for j := i + 1; j < len(ts); j++ {
				if ts[i].GroupKey == ts[j].GroupKey {
					continue
				}
				c := pairCounts[pairKey(ts[i].ID, ts[j].ID)]
				if c == 0 {
					remainingUnseen++
				}
				nh := trialNeedsHumanEval(ts[i], delivsByTrial[ts[i].ID]) || trialNeedsHumanEval(ts[j], delivsByTrial[ts[j].ID])
				allPairs = append(allPairs, candidatePair{taskID: tid, a: ts[i], b: ts[j], count: c, needsHuman: nh})
			}
		}
	}

	if len(allPairs) == 0 {
		writeJSON(w, http.StatusOK, domain.ArenaNextResponse{
			JobID:            jobID,
			TaskID:           taskFilter,
			Mode:             mode,
			RemainingPairs:   0,
			TotalComparisons: len(comparisons),
			Candidates:       []domain.ArenaCandidate{},
		})
		return
	}

	var chosenTaskID string
	var chosenTrials []domain.Trial

	if mode == "ranking" {
		// Pick the task with the lowest total comparison density and >= 2 distinct group_keys.
		// When auto-picking (taskFilter == ""), prioritize uncompared needsHumanEval tasks first.
		bestTask := ""
		bestScore := -1
		bestNeedsHuman := false
		for _, tid := range taskIDs {
			byGroup := map[string]domain.Trial{}
			for _, tr := range byTask[tid] {
				if existing, ok := byGroup[tr.GroupKey]; !ok || trialCmpCounts[tr.ID] < trialCmpCounts[existing.ID] {
					byGroup[tr.GroupKey] = tr
				}
			}
			if len(byGroup) < 2 {
				continue
			}
			sum := 0
			taskNeedsHuman := false
			for _, tr := range byGroup {
				sum += trialCmpCounts[tr.ID]
				if trialNeedsHumanEval(tr, delivsByTrial[tr.ID]) {
					taskNeedsHuman = true
				}
			}
			better := false
			if bestTask == "" {
				better = true
			} else if taskFilter == "" && (taskNeedsHuman && sum == 0) && !(bestNeedsHuman && bestScore == 0) {
				better = true
			} else if taskFilter == "" && (bestNeedsHuman && bestScore == 0) && !(taskNeedsHuman && sum == 0) {
				better = false
			} else if sum < bestScore {
				better = true
			} else if sum == bestScore && taskFilter == "" && taskNeedsHuman && !bestNeedsHuman {
				better = true
			}
			if better {
				bestTask = tid
				bestScore = sum
				bestNeedsHuman = taskNeedsHuman
			}
		}
		chosenTaskID = bestTask
		byGroup := map[string]domain.Trial{}
		for _, tr := range byTask[chosenTaskID] {
			if existing, ok := byGroup[tr.GroupKey]; !ok || trialCmpCounts[tr.ID] < trialCmpCounts[existing.ID] {
				byGroup[tr.GroupKey] = tr
			}
		}
		pool := make([]domain.Trial, 0, len(byGroup))
		for _, tr := range byGroup {
			pool = append(pool, tr)
		}
		sort.Slice(pool, func(i, j int) bool {
			ci, cj := trialCmpCounts[pool[i].ID], trialCmpCounts[pool[j].ID]
			if ci != cj {
				return ci < cj
			}
			return pool[i].ID < pool[j].ID
		})
		if len(pool) > rankCount {
			pool = pool[:rankCount]
		}
		chosenTrials = pool
	} else {
		// Pairwise: when auto-picking (taskFilter == ""), prioritize uncompared needsHumanEval pairs FIRST,
		// then fall back to lowest comparison count across all tasks (tie-breaking toward needsHumanEval).
		var best []candidatePair
		if taskFilter == "" {
			for _, p := range allPairs {
				if p.needsHuman && p.count == 0 {
					best = append(best, p)
				}
			}
		}
		if len(best) == 0 {
			minCount := allPairs[0].count
			for _, p := range allPairs[1:] {
				if p.count < minCount {
					minCount = p.count
				}
			}
			var minHuman []candidatePair
			for _, p := range allPairs {
				if p.count == minCount {
					best = append(best, p)
					if taskFilter == "" && p.needsHuman {
						minHuman = append(minHuman, p)
					}
				}
			}
			if len(minHuman) > 0 {
				best = minHuman
			}
		}
		picked := best[rand.IntN(len(best))]
		chosenTaskID = picked.taskID
		chosenTrials = []domain.Trial{picked.a, picked.b}
	}

	// Shuffle display order for single-blind presentation
	rand.Shuffle(len(chosenTrials), func(i, j int) {
		chosenTrials[i], chosenTrials[j] = chosenTrials[j], chosenTrials[i]
	})

	candidates := make([]domain.ArenaCandidate, 0, len(chosenTrials))
	for i, tr := range chosenTrials {
		slot := string(rune('A' + i))
		if i >= 26 {
			slot = fmt.Sprintf("C%d", i+1)
		}
		dlvs := delivsByTrial[tr.ID]
		if dlvs == nil {
			dlvs = []domain.Deliverable{}
		}
		// Strictly single-blind: NO axes, group_key, or model_slots!
		candidates = append(candidates, domain.ArenaCandidate{
			Slot:         slot,
			TrialID:      tr.ID,
			Status:       tr.Status,
			Deliverables: dlvs,
		})
	}

	taskName := chosenTaskID
	instruction := ""
	if chosenTaskID != "" {
		if bench, berr := s.store.GetAsset(r.Context(), domain.AssetKindBenchmark, chosenTaskID); berr == nil && bench != nil {
			if bench.Name != "" {
				taskName = bench.Name
			}
			if bench.Spec != nil {
				if inst, ok := bench.Spec["instruction"].(string); ok {
					instruction = inst
				}
			}
		}
	}

	writeJSON(w, http.StatusOK, domain.ArenaNextResponse{
		JobID:            jobID,
		TaskID:           chosenTaskID,
		TaskName:         taskName,
		Instruction:      instruction,
		Mode:             mode,
		RemainingPairs:   remainingUnseen,
		TotalComparisons: len(comparisons),
		Candidates:       candidates,
	})
}

func (s *Server) handleJobArenaLeaderboard(w http.ResponseWriter, r *http.Request) {
	jobID := r.PathValue("id")
	job, err := s.store.GetJob(r.Context(), jobID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if job == nil {
		writeError(w, http.StatusNotFound, fmt.Sprintf("job %q not found", jobID))
		return
	}
	trials, err := s.store.ListTrialsByJob(r.Context(), jobID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	comparisons, err := s.store.ListComparisonsByJob(r.Context(), jobID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	lb := analytics.ComputeArenaLeaderboard(jobID, trials, comparisons)
	writeJSON(w, http.StatusOK, lb)
}

func trialNeedsHumanEval(tr domain.Trial, delivs []domain.Deliverable) bool {
	if tr.Reward == nil || tr.Reward.Status == "pending_evaluation" {
		return true
	}
	if tr.Reward.Extra != nil {
		if subj, ok := tr.Reward.Extra["subjective"].(bool); ok && subj {
			return true
		}
	}
	for _, d := range delivs {
		switch strings.ToLower(strings.TrimSpace(d.Kind)) {
		case "web_preview", "image", "markdown":
			return true
		}
	}
	return false
}
