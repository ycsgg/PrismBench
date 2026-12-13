package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/judge"
	"github.com/prismbench/prismbench/internal/store"
)

const (
	defaultJudgeConcurrency = 3
	defaultJudgeMaxPairs    = 10
)

// JudgeRun tracks the lifecycle and progress of an automated LLM-as-a-Judge evaluation run.
type JudgeRun struct {
	ID           string     `json:"id"`
	JobID        string     `json:"job_id"`
	Kind         string     `json:"kind"` // "rubric" | "pairwise"
	EvaluatorID  string     `json:"evaluator_id,omitempty"`
	JudgeModelID string     `json:"judge_model_id"`
	Status       string     `json:"status"` // "pending" | "running" | "completed" | "failed"
	Total        int        `json:"total"`
	Completed    int        `json:"completed"`
	Failed       int        `json:"failed"`
	CreatedAt    time.Time  `json:"created_at"`
	FinishedAt   *time.Time `json:"finished_at,omitempty"`
	Error        string     `json:"error,omitempty"`
}

// JudgeManager coordinates concurrent in-memory LLM-as-a-Judge evaluation runs per job.
type JudgeManager struct {
	store     *store.Store
	artifacts *store.ArtifactStore
	bus       *EventBus
	engine    *judge.Judge

	mu        sync.RWMutex
	runsByJob map[string][]*JudgeRun
	wg        sync.WaitGroup
}

// NewJudgeManager creates a JudgeManager backed by the given store, artifacts, event bus, and HTTP client.
func NewJudgeManager(st *store.Store, artifacts *store.ArtifactStore, bus *EventBus, httpClient *http.Client) *JudgeManager {
	return &JudgeManager{
		store:     st,
		artifacts: artifacts,
		bus:       bus,
		engine:    judge.New(httpClient),
		runsByJob: make(map[string][]*JudgeRun),
	}
}

// ListRuns returns a chronological snapshot of all judge runs for a job (always non-nil).
func (m *JudgeManager) ListRuns(jobID string) []JudgeRun {
	m.mu.RLock()
	defer m.mu.RUnlock()
	runs := m.runsByJob[jobID]
	out := make([]JudgeRun, 0, len(runs))
	for _, r := range runs {
		out = append(out, cloneJudgeRun(r))
	}
	return out
}

// Wait blocks until all in-flight asynchronous judge runs have finished.
func (m *JudgeManager) Wait() {
	m.wg.Wait()
}

func (m *JudgeManager) addRun(run *JudgeRun) JudgeRun {
	m.mu.Lock()
	m.runsByJob[run.JobID] = append(m.runsByJob[run.JobID], run)
	snap := cloneJudgeRun(run)
	m.mu.Unlock()
	m.publish(snap)
	return snap
}

func (m *JudgeManager) recordItemResult(run *JudgeRun, itemErr error) {
	m.mu.Lock()
	if itemErr != nil {
		run.Failed++
		if run.Error == "" {
			run.Error = itemErr.Error()
		}
	} else {
		run.Completed++
	}
	snap := cloneJudgeRun(run)
	m.mu.Unlock()
	m.publish(snap)
}

func (m *JudgeManager) finishRun(run *JudgeRun) JudgeRun {
	now := time.Now().UTC()
	m.mu.Lock()
	run.FinishedAt = &now
	if run.Total > 0 && run.Failed == run.Total {
		run.Status = domain.StatusFailed
	} else {
		run.Status = domain.StatusCompleted
	}
	snap := cloneJudgeRun(run)
	m.mu.Unlock()
	m.publish(snap)
	return snap
}

func (m *JudgeManager) publish(snap JudgeRun) {
	if m.bus != nil {
		m.bus.Publish(snap.JobID, "judge.updated", snap)
	}
}

func cloneJudgeRun(r *JudgeRun) JudgeRun {
	cp := *r
	if r.FinishedAt != nil {
		t := *r.FinishedAt
		cp.FinishedAt = &t
	}
	return cp
}

// Execute starts (or runs synchronously when syncMode is true) a worker pool over total items.
func (m *JudgeManager) executeRun(
	ctx context.Context,
	jobID, kind, evaluatorID, judgeModelID string,
	total, concurrency int,
	syncMode bool,
	workFn func(workCtx context.Context, index int) error,
) JudgeRun {
	now := time.Now().UTC()
	run := &JudgeRun{
		ID:           "jrun_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:10],
		JobID:        jobID,
		Kind:         kind,
		EvaluatorID:  strings.TrimSpace(evaluatorID),
		JudgeModelID: judgeModelID,
		Status:       domain.StatusRunning,
		Total:        total,
		CreatedAt:    now,
	}

	if total == 0 {
		fin := now
		run.Status = domain.StatusCompleted
		run.FinishedAt = &fin
		return m.addRun(run)
	}

	initialSnap := m.addRun(run)

	workers := normalizeJudgeConcurrency(concurrency, total)

	runAll := func(execCtx context.Context) JudgeRun {
		jobsCh := make(chan int, total)
		for i := 0; i < total; i++ {
			jobsCh <- i
		}
		close(jobsCh)

		var poolWG sync.WaitGroup
		poolWG.Add(workers)
		for w := 0; w < workers; w++ {
			go func() {
				defer poolWG.Done()
				for idx := range jobsCh {
					err := workFn(execCtx, idx)
					m.recordItemResult(run, err)
				}
			}()
		}
		poolWG.Wait()
		return m.finishRun(run)
	}

	if syncMode {
		return runAll(ctx)
	}

	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		_ = runAll(context.Background())
	}()

	return initialSnap
}

func normalizeJudgeConcurrency(requested, total int) int {
	c := requested
	if c <= 0 {
		c = defaultJudgeConcurrency
	}
	if total > 0 && c > total {
		c = total
	}
	if c < 1 {
		c = 1
	}
	return c
}

// --- Server Wiring ---

// JudgeManager returns the per-Server LLM-as-a-Judge run manager, initializing it lazily.
func (s *Server) JudgeManager() *JudgeManager {
	s.judgeOnce.Do(func() {
		s.judgeManager = NewJudgeManager(s.store, s.artifacts, s.bus, s.probeClient)
	})
	return s.judgeManager
}

// registerJudgeRoutes registers the Layer 7 LLM-as-a-Judge HTTP routes on mux and wires
// the Reconciler's asynchronous AutoJudgeHook for auto-triggered LLM evaluators.
// It is idempotent per Server to avoid duplicate pattern panics.
func (s *Server) registerJudgeRoutes(mux *http.ServeMux) {
	if s.reconciler != nil {
		s.reconciler.SetAutoJudgeHook(func(job *domain.Job, trial *domain.Trial, evalSpec *domain.EvaluationSpec) {
			s.handleAutoJudgeTrigger(context.Background(), job, trial, evalSpec)
		})
	}
	if mux == nil {
		return
	}
	s.judgeRoutesOnce.Do(func() {
		// Ensure manager is initialized alongside route registration.
		_ = s.JudgeManager()
		mux.HandleFunc("POST /api/v1/jobs/{id}/judge/rubric", s.handleJudgeRubric)
		mux.HandleFunc("POST /api/v1/jobs/{id}/judge/pairwise", s.handleJudgePairwise)
		mux.HandleFunc("GET /api/v1/jobs/{id}/judge/runs", s.handleListJudgeRuns)
		mux.HandleFunc("GET /api/v1/trials/{id}/trajectory-digest", s.handleGetTrialTrajectoryDigest)
	})
}

// handleAutoJudgeTrigger dispatches asynchronous LLM judge runs for every evaluator in evalSpec
// declared with Type="llm_judge" and Trigger="auto". It never blocks the Docker trial worker and
// never fails the trial if the upstream LLM judge returns an error (e.g. 429 or timeout).
func (s *Server) handleAutoJudgeTrigger(ctx context.Context, job *domain.Job, trial *domain.Trial, evalSpec *domain.EvaluationSpec) {
	if s == nil || s.store == nil || job == nil || trial == nil || evalSpec == nil {
		return
	}
	if trial.Status != domain.StatusCompleted {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}

	var autoEvaluators []domain.EvaluatorSpec
	for _, ev := range evalSpec.Evaluators {
		if strings.EqualFold(ev.Type, "llm_judge") && strings.EqualFold(ev.Trigger, "auto") {
			autoEvaluators = append(autoEvaluators, ev)
		}
	}
	if len(autoEvaluators) == 0 {
		return
	}

	trialCopy := *trial
	delivs, _ := s.store.ListDeliverablesByTrial(ctx, trialCopy.ID, trialCopy.ActiveAttemptID)
	taskID := trialCopy.Axes[domain.AssetKindBenchmark]
	meta := s.loadTaskMetaMap(ctx, []domain.Trial{trialCopy})[taskID]
	jm := s.JudgeManager()

	for _, ev := range autoEvaluators {
		evalID := strings.TrimSpace(ev.ID)
		if evalID == "" {
			evalID = "llm_judge"
		}

		modelAssetID := resolveAutoJudgeModelID(job, ev, evalID)
		if modelAssetID == "" {
			log.Printf("auto-judge: skipping trial=%s evaluator=%s (no judge model configured)", trialCopy.ID, evalID)
			continue
		}

		modelAsset, err := s.store.GetAsset(ctx, domain.AssetKindModel, modelAssetID)
		if err != nil || modelAsset == nil {
			log.Printf("auto-judge: skipping trial=%s evaluator=%s (model asset %q unavailable: %v)", trialCopy.ID, evalID, modelAssetID, err)
			continue
		}

		evCopy := ev
		dims := enrichDimensionsWithEvalSpec(evCopy.Dimensions, evalSpec)
		inputs := append([]string(nil), evCopy.Inputs...)
		jobID := job.ID
		localTrial := trialCopy

		// Launch asynchronously via JudgeManager so the caller returns immediately and
		// any upstream judge errors only mark the JudgeRun as failed, never the Trial.
		_ = jm.executeRun(
			ctx,
			jobID,
			"rubric",
			evalID,
			modelAsset.ID,
			1,
			1,
			false,
			func(workCtx context.Context, _ int) error {
				trajDigest := ""
				if evaluatorNeedsTrajectory(inputs) {
					trajDigest = s.buildTrialTrajectoryDigest(workCtx, jobID, &localTrial, judge.DefaultMaxTrajectoryBytes)
				}
				obs, evalErr := jm.engine.EvaluateRubric(workCtx, modelAsset, judge.RubricRequest{
					JobID:            jobID,
					TrialID:          localTrial.ID,
					TaskName:         meta.Name,
					Instruction:      meta.Instruction,
					TrialDir:         s.resolveTrialDir(localTrial),
					Deliverables:     delivs,
					Rubric:           evCopy.Rubric,
					EvaluatorID:      evalID,
					Inputs:           inputs,
					TrajectoryDigest: trajDigest,
					Dimensions:       dims,
				})
				if evalErr != nil {
					log.Printf("auto-judge: trial=%s evaluator=%s model=%s error: %v", localTrial.ID, evalID, modelAsset.ID, evalErr)
					return evalErr
				}
				if obs.AttemptID == "" {
					obs.AttemptID = localTrial.ActiveAttemptID
				}
				if err := s.store.CreateObservation(workCtx, obs); err != nil {
					return err
				}
				_, _, _ = s.recomputeTrialReward(workCtx, jobID, localTrial.ID)
				return nil
			},
		)
	}
}

func resolveAutoJudgeModelID(job *domain.Job, ev domain.EvaluatorSpec, evalID string) string {
	if job != nil && job.Manifest != nil {
		if len(job.Manifest.EvalJudges) > 0 {
			if m := strings.TrimSpace(job.Manifest.EvalJudges[evalID]); m != "" {
				return m
			}
			if rawID := strings.TrimSpace(ev.ID); rawID != "" && rawID != evalID {
				if m := strings.TrimSpace(job.Manifest.EvalJudges[rawID]); m != "" {
					return m
				}
			}
		}
		if m := strings.TrimSpace(job.Manifest.DefaultJudgeModel); m != "" {
			return m
		}
	}
	return strings.TrimSpace(ev.ModelAssetID)
}

// --- HTTP Handlers ---

type judgeRubricRequest struct {
	JudgeModelID string                  `json:"judge_model_id"`
	TaskID       string                  `json:"task_id"`
	TrialIDs     []string                `json:"trial_ids"`
	EvaluatorID  string                  `json:"evaluator_id"`
	Inputs       []string                `json:"inputs"`
	Rubric       string                  `json:"rubric"`
	Dimensions   []domain.EvalMetricSpec `json:"dimensions"`
	SkipExisting *bool                   `json:"skip_existing"`
	Concurrency  int                     `json:"concurrency"`
	Sync         bool                    `json:"sync"`
}

type judgePairwiseRequest struct {
	JudgeModelID         string `json:"judge_model_id"`
	TaskID               string `json:"task_id"`
	Rubric               string `json:"rubric"`
	MaxPairs             int    `json:"max_pairs"`
	PositionSwap         *bool  `json:"position_swap"`
	PrioritizeSubjective *bool  `json:"prioritize_subjective"`
	IncludeTrajectory    bool   `json:"include_trajectory"`
	Concurrency          int    `json:"concurrency"`
	Sync                 bool   `json:"sync"`
}

type taskMeta struct {
	Name        string
	Instruction string
	EvalSpec    *domain.EvaluationSpec
}

func (s *Server) handleJudgeRubric(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	jobID := r.PathValue("id")
	job, err := s.store.GetJob(ctx, jobID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if job == nil {
		writeError(w, http.StatusNotFound, fmt.Sprintf("job %q not found", jobID))
		return
	}

	var req judgeRubricRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json body: "+err.Error())
		return
	}

	judgeModelID := strings.TrimSpace(req.JudgeModelID)
	if judgeModelID == "" {
		writeError(w, http.StatusBadRequest, "judge_model_id is required")
		return
	}
	modelAsset, err := s.store.GetAsset(ctx, domain.AssetKindModel, judgeModelID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if modelAsset == nil {
		writeError(w, http.StatusNotFound, fmt.Sprintf("judge model asset %q not found", judgeModelID))
		return
	}

	skipExisting := true
	if req.SkipExisting != nil {
		skipExisting = *req.SkipExisting
	}

	trials, err := s.store.ListTrialsByJob(ctx, jobID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	reqEvalID := strings.TrimSpace(req.EvaluatorID)
	existingObsTrials := map[string]bool{}
	if skipExisting {
		obsList, oerr := s.store.ListObservationsByJob(ctx, jobID)
		if oerr != nil {
			writeError(w, http.StatusInternalServerError, oerr.Error())
			return
		}
		for _, o := range obsList {
			obsEvalID := strings.TrimSpace(o.EvaluatorID)
			if reqEvalID != "" {
				if obsEvalID == reqEvalID {
					existingObsTrials[o.TrialID] = true
				}
			} else {
				// Legacy untagged call: match observations from the same judge model that were
				// not scoped to a distinct named evaluator.
				if o.JudgeID == modelAsset.ID && (obsEvalID == "" || obsEvalID == "llm_judge") {
					existingObsTrials[o.TrialID] = true
				}
			}
		}
	}

	trialFilter := map[string]bool{}
	for _, tid := range req.TrialIDs {
		if trimmed := strings.TrimSpace(tid); trimmed != "" {
			trialFilter[trimmed] = true
		}
	}
	taskFilter := strings.TrimSpace(req.TaskID)

	selected := make([]domain.Trial, 0, len(trials))
	for _, tr := range trials {
		if tr.Status != domain.StatusCompleted {
			continue
		}
		if taskFilter != "" && tr.Axes[domain.AssetKindBenchmark] != taskFilter {
			continue
		}
		if len(trialFilter) > 0 && !trialFilter[tr.ID] {
			continue
		}
		if skipExisting && existingObsTrials[tr.ID] {
			continue
		}
		selected = append(selected, tr)
	}

	allDelivs, err := s.store.ListDeliverablesByJob(ctx, jobID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	delivsByTrial := make(map[string][]domain.Deliverable)
	for _, d := range allDelivs {
		delivsByTrial[d.TrialID] = append(delivsByTrial[d.TrialID], d)
	}

	taskMetaByID := s.loadTaskMetaMap(ctx, selected)
	jm := s.JudgeManager()
	reqRubric := strings.TrimSpace(req.Rubric)
	reqInputs := append([]string(nil), req.Inputs...)
	reqDims := append([]domain.EvalMetricSpec(nil), req.Dimensions...)

	runSnap := jm.executeRun(
		ctx,
		jobID,
		"rubric",
		reqEvalID,
		modelAsset.ID,
		len(selected),
		req.Concurrency,
		req.Sync,
		func(workCtx context.Context, idx int) error {
			tr := selected[idx]
			taskID := tr.Axes[domain.AssetKindBenchmark]
			meta := taskMetaByID[taskID]
			trialDir := s.resolveTrialDir(tr)

			effectiveRubric := reqRubric
			effectiveInputs := append([]string(nil), reqInputs...)
			effectiveDims := append([]domain.EvalMetricSpec(nil), reqDims...)
			effectiveEvalID := reqEvalID

			if evSpec := findEvaluatorSpec(meta.EvalSpec, reqEvalID); evSpec != nil {
				if effectiveRubric == "" {
					effectiveRubric = strings.TrimSpace(evSpec.Rubric)
				}
				if len(effectiveInputs) == 0 && len(evSpec.Inputs) > 0 {
					effectiveInputs = append([]string(nil), evSpec.Inputs...)
				}
				if len(effectiveDims) == 0 && len(evSpec.Dimensions) > 0 {
					effectiveDims = append([]domain.EvalMetricSpec(nil), evSpec.Dimensions...)
				}
				if effectiveEvalID == "" && strings.TrimSpace(evSpec.ID) != "" {
					effectiveEvalID = strings.TrimSpace(evSpec.ID)
				}
			}
			effectiveDims = enrichDimensionsWithEvalSpec(effectiveDims, meta.EvalSpec)

			trajDigest := ""
			if evaluatorNeedsTrajectory(effectiveInputs) {
				trajDigest = s.buildTrialTrajectoryDigest(workCtx, jobID, &tr, judge.DefaultMaxTrajectoryBytes)
			}

			obs, evalErr := jm.engine.EvaluateRubric(workCtx, modelAsset, judge.RubricRequest{
				JobID:            jobID,
				TrialID:          tr.ID,
				TaskName:         meta.Name,
				Instruction:      meta.Instruction,
				TrialDir:         trialDir,
				Deliverables:     delivsByTrial[tr.ID],
				Rubric:           effectiveRubric,
				EvaluatorID:      effectiveEvalID,
				Inputs:           effectiveInputs,
				TrajectoryDigest: trajDigest,
				Dimensions:       effectiveDims,
			})
			if evalErr != nil {
				return evalErr
			}
			if obs.AttemptID == "" {
				obs.AttemptID = tr.ActiveAttemptID
			}
			if err := s.store.CreateObservation(workCtx, obs); err != nil {
				return err
			}
			_, _, _ = s.recomputeTrialReward(workCtx, jobID, tr.ID)
			return nil
		},
	)

	status := http.StatusAccepted
	if req.Sync {
		status = http.StatusOK
	}
	writeJSON(w, status, runSnap)
}

func (s *Server) handleJudgePairwise(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	jobID := r.PathValue("id")
	job, err := s.store.GetJob(ctx, jobID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if job == nil {
		writeError(w, http.StatusNotFound, fmt.Sprintf("job %q not found", jobID))
		return
	}

	var req judgePairwiseRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json body: "+err.Error())
		return
	}

	judgeModelID := strings.TrimSpace(req.JudgeModelID)
	if judgeModelID == "" {
		writeError(w, http.StatusBadRequest, "judge_model_id is required")
		return
	}
	modelAsset, err := s.store.GetAsset(ctx, domain.AssetKindModel, judgeModelID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if modelAsset == nil {
		writeError(w, http.StatusNotFound, fmt.Sprintf("judge model asset %q not found", judgeModelID))
		return
	}

	maxPairs := req.MaxPairs
	if maxPairs <= 0 {
		maxPairs = defaultJudgeMaxPairs
	}
	positionSwap := true
	if req.PositionSwap != nil {
		positionSwap = *req.PositionSwap
	}
	prioritizeSubjective := true
	if req.PrioritizeSubjective != nil {
		prioritizeSubjective = *req.PrioritizeSubjective
	}

	trials, err := s.store.ListTrialsByJob(ctx, jobID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	comparisons, err := s.store.ListComparisonsByJob(ctx, jobID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	allDelivs, err := s.store.ListDeliverablesByJob(ctx, jobID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	delivsByTrial := make(map[string][]domain.Deliverable)
	for _, d := range allDelivs {
		delivsByTrial[d.TrialID] = append(delivsByTrial[d.TrialID], d)
	}

	pairKey := func(a, b string) string {
		if a < b {
			return a + "|" + b
		}
		return b + "|" + a
	}
	comparedPairs := map[string]bool{}
	trialCmpCounts := map[string]int{}
	for _, c := range comparisons {
		if c.Mode == "ranking" {
			for i := 0; i < len(c.Ranking); i++ {
				trialCmpCounts[c.Ranking[i]]++
				for j := i + 1; j < len(c.Ranking); j++ {
					comparedPairs[pairKey(c.Ranking[i], c.Ranking[j])] = true
				}
			}
		} else if c.TrialAID != "" && c.TrialBID != "" {
			comparedPairs[pairKey(c.TrialAID, c.TrialBID)] = true
			trialCmpCounts[c.TrialAID]++
			trialCmpCounts[c.TrialBID]++
		}
	}

	taskFilter := strings.TrimSpace(req.TaskID)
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
	evalSpecsByTask := make(map[string]*domain.EvaluationSpec, len(byTask))
	for tid := range byTask {
		taskIDs = append(taskIDs, tid)
		if tid != "" {
			if bench, bErr := s.store.GetAsset(ctx, domain.AssetKindBenchmark, tid); bErr == nil && bench != nil {
				evalSpecsByTask[tid] = domain.BenchmarkEvaluationSpec(bench)
			}
		}
	}
	sort.Strings(taskIDs)

	type judgePair struct {
		taskID     string
		a          domain.Trial
		b          domain.Trial
		subjective bool
		loadScore  int
	}
	var pairs []judgePair
	for _, tid := range taskIDs {
		ts := byTask[tid]
		evalSpec := evalSpecsByTask[tid]
		sort.Slice(ts, func(i, j int) bool { return ts[i].ID < ts[j].ID })
		for i := 0; i < len(ts); i++ {
			for j := i + 1; j < len(ts); j++ {
				if ts[i].GroupKey == ts[j].GroupKey {
					continue
				}
				if comparedPairs[pairKey(ts[i].ID, ts[j].ID)] {
					continue
				}
				subj := trialNeedsHumanEval(ts[i], delivsByTrial[ts[i].ID], evalSpec) || trialNeedsHumanEval(ts[j], delivsByTrial[ts[j].ID], evalSpec)
				pairs = append(pairs, judgePair{
					taskID:     tid,
					a:          ts[i],
					b:          ts[j],
					subjective: subj,
					loadScore:  trialCmpCounts[ts[i].ID] + trialCmpCounts[ts[j].ID],
				})
			}
		}
	}

	sort.Slice(pairs, func(i, j int) bool {
		if prioritizeSubjective && pairs[i].subjective != pairs[j].subjective {
			return pairs[i].subjective
		}
		if pairs[i].loadScore != pairs[j].loadScore {
			return pairs[i].loadScore < pairs[j].loadScore
		}
		if pairs[i].taskID != pairs[j].taskID {
			return pairs[i].taskID < pairs[j].taskID
		}
		if pairs[i].a.ID != pairs[j].a.ID {
			return pairs[i].a.ID < pairs[j].a.ID
		}
		return pairs[i].b.ID < pairs[j].b.ID
	})

	if len(pairs) > maxPairs {
		pairs = pairs[:maxPairs]
	}

	selectedTrials := make([]domain.Trial, 0, len(pairs)*2)
	for _, p := range pairs {
		selectedTrials = append(selectedTrials, p.a, p.b)
	}
	taskMetaByID := s.loadTaskMetaMap(ctx, selectedTrials)

	jm := s.JudgeManager()
	rubric := strings.TrimSpace(req.Rubric)
	swapFlag := positionSwap

	runSnap := jm.executeRun(
		ctx,
		jobID,
		"pairwise",
		"",
		modelAsset.ID,
		len(pairs),
		req.Concurrency,
		req.Sync,
		func(workCtx context.Context, idx int) error {
			p := pairs[idx]
			meta := taskMetaByID[p.taskID]
			includeTraj := req.IncludeTrajectory || evalSpecArenaNeedsTrajectory(meta.EvalSpec)
			var trajA, trajB string
			if includeTraj {
				halfBudget := judge.DefaultMaxTrajectoryBytes / 2
				trajA = s.buildTrialTrajectoryDigest(workCtx, jobID, &p.a, halfBudget)
				trajB = s.buildTrialTrajectoryDigest(workCtx, jobID, &p.b, halfBudget)
			}
			cmp, cmpErr := jm.engine.ComparePairwise(workCtx, modelAsset, judge.PairwiseRequest{
				JobID:       jobID,
				TaskID:      p.taskID,
				TaskName:    meta.Name,
				Instruction: meta.Instruction,
				CandidateA: judge.CandidateInput{
					TrialID:      p.a.ID,
					TrialDir:     s.resolveTrialDir(p.a),
					Deliverables: delivsByTrial[p.a.ID],
				},
				CandidateB: judge.CandidateInput{
					TrialID:      p.b.ID,
					TrialDir:     s.resolveTrialDir(p.b),
					Deliverables: delivsByTrial[p.b.ID],
				},
				TrajectoryDigestA: trajA,
				TrajectoryDigestB: trajB,
				Rubric:            rubric,
				PositionSwap:      &swapFlag,
			})
			if cmpErr != nil {
				return cmpErr
			}
			if err := s.store.CreateComparison(workCtx, cmp); err != nil {
				return err
			}
			if s.artifacts != nil {
				_ = s.artifacts.AppendComparisonJSONL(jobID, *cmp)
			}
			if cmp.TrialAID != "" {
				_, _, _ = s.recomputeTrialReward(workCtx, jobID, cmp.TrialAID)
			}
			if cmp.TrialBID != "" && cmp.TrialBID != cmp.TrialAID {
				_, _, _ = s.recomputeTrialReward(workCtx, jobID, cmp.TrialBID)
			}
			return nil
		},
	)

	status := http.StatusAccepted
	if req.Sync {
		status = http.StatusOK
	}
	writeJSON(w, status, runSnap)
}

func (s *Server) handleListJudgeRuns(w http.ResponseWriter, r *http.Request) {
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
	items := s.JudgeManager().ListRuns(jobID)
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleGetTrialTrajectoryDigest(w http.ResponseWriter, r *http.Request) {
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

	maxBytes := judge.DefaultMaxTrajectoryBytes
	if rawMax := strings.TrimSpace(r.URL.Query().Get("max_bytes")); rawMax != "" {
		if parsed, perr := strconv.Atoi(rawMax); perr == nil && parsed > 0 {
			if parsed < 1024 {
				parsed = 1024
			}
			if parsed > 64*1024 {
				parsed = 64 * 1024
			}
			maxBytes = parsed
		}
	}

	digest := s.buildTrialTrajectoryDigest(r.Context(), trial.JobID, trial, maxBytes)
	writeJSON(w, http.StatusOK, map[string]any{
		"trial_id":  trial.ID,
		"job_id":    trial.JobID,
		"digest":    digest,
		"bytes":     len(digest),
		"max_bytes": maxBytes,
	})
}

// --- Trajectory Digest Assembly (Local Deterministic Builder, Strictly Bounded & Blind-Safe) ---

// buildTrialTrajectoryDigest builds a token-budgeted behavioral audit digest from a trial's
// metadata and local trace logs (logs/tool_trace.jsonl, logs/net_trace.jsonl, logs/llm_trace.jsonl,
// and logs/harness.log, falling back to trial root JSONL files). It intentionally omits trial_id,
// group_key, and treatment axis names so the same digest is safe for blind pairwise judging.
func (s *Server) buildTrialTrajectoryDigest(ctx context.Context, jobID string, tr *domain.Trial, maxBytes int) string {
	if tr == nil {
		return ""
	}
	if maxBytes <= 0 {
		maxBytes = judge.DefaultMaxTrajectoryBytes
	}

	trialDir := s.resolveTrialDir(*tr)

	var delivs []domain.Deliverable
	if s.store != nil {
		delivs, _ = s.store.ListDeliverablesByTrial(ctx, tr.ID, tr.ActiveAttemptID)
	}

	// 1. Execution Summary Header (blind-safe: no trial_id / group_key / axes).
	termReason := ""
	if tr.Runtime != nil {
		termReason = strings.TrimSpace(tr.Runtime.TerminationReason)
	}
	if termReason == "" {
		termReason = tr.Status
	}

	var hdr strings.Builder
	hdr.WriteString("## Execution Summary\n")
	hdr.WriteString(fmt.Sprintf("- turns: %d\n", tr.Turns))
	hdr.WriteString(fmt.Sprintf("- duration_ms: %d\n", tr.DurationMS))
	hdr.WriteString(fmt.Sprintf("- termination_reason: %s\n", termReason))
	hdr.WriteString(fmt.Sprintf("- tool_calls: %d\n", tr.ToolCalls))
	hdr.WriteString(fmt.Sprintf("- net_requests: %d\n", tr.NetRequests))
	if tr.InputTokens > 0 || tr.OutputTokens > 0 {
		hdr.WriteString(fmt.Sprintf("- tokens: input=%d output=%d\n", tr.InputTokens, tr.OutputTokens))
	}
	if len(delivs) > 0 {
		names := make([]string, 0, len(delivs))
		for _, d := range delivs {
			label := strings.TrimSpace(d.Name)
			if label == "" {
				label = strings.TrimSpace(d.Path)
			}
			if label == "" {
				continue
			}
			if kind := strings.TrimSpace(d.Kind); kind != "" {
				names = append(names, fmt.Sprintf("%s (%s)", label, kind))
			} else {
				names = append(names, label)
			}
		}
		if len(names) > 0 {
			hdr.WriteString("- deliverables: ")
			hdr.WriteString(strings.Join(names, ", "))
			hdr.WriteString("\n")
		}
	} else {
		hdr.WriteString("- deliverables: (none)\n")
	}

	headerStr := hdr.String()
	if len(headerStr) >= maxBytes {
		return truncateDigestUTF8(headerStr, maxBytes)
	}

	// 2. Load trace streams from v2 <attemptDir>/events.jsonl first, falling back to legacy *_trace.jsonl.
	var toolEvents, netEvents, llmEvents []domain.TraceEvent
	if unified, uErr := store.ReadAttemptEventsFromPath(filepath.Join(trialDir, "events.jsonl"), 0); uErr == nil && len(unified) > 0 {
		for _, ev := range unified {
			switch ev.Stream {
			case domain.StreamTool:
				toolEvents = append(toolEvents, ev)
			case domain.StreamNet:
				netEvents = append(netEvents, ev)
			case domain.StreamLLM:
				llmEvents = append(llmEvents, ev)
			}
		}
	} else {
		toolEvents = readTrialTraceStream(trialDir, "tool_trace.jsonl")
		netEvents = readTrialTraceStream(trialDir, "net_trace.jsonl")
		llmEvents = readTrialTraceStream(trialDir, "llm_trace.jsonl")
	}

	type digestSection struct {
		title  string
		lines  []string
		weight int
	}
	var sections []digestSection

	if lines := formatToolTraceLines(toolEvents); len(lines) > 0 {
		sections = append(sections, digestSection{
			title:  "## Tool Execution Timeline",
			lines:  lines,
			weight: 35,
		})
	}
	if lines := formatNetTraceLines(netEvents); len(lines) > 0 {
		sections = append(sections, digestSection{
			title:  "## Network & Policy Events",
			lines:  lines,
			weight: 20,
		})
	}
	if lines := formatLLMTraceLines(llmEvents); len(lines) > 0 {
		sections = append(sections, digestSection{
			title:  "## Assistant Reasoning & Tool-Call Timeline",
			lines:  lines,
			weight: 45,
		})
	}

	// Include harness.log tail when trace streams are sparse (<3 total events) or empty.
	totalEvents := len(toolEvents) + len(netEvents) + len(llmEvents)
	if totalEvents < 3 || (len(toolEvents) == 0 && len(llmEvents) == 0) {
		tailCap := 3072
		if avail := maxBytes - len(headerStr) - 64; avail > 0 && avail < tailCap {
			tailCap = avail
		}
		if tail := readHarnessLogTail(trialDir, tailCap); tail != "" {
			sections = append(sections, digestSection{
				title:  "## Harness Log Tail",
				lines:  []string{tail},
				weight: 25,
			})
		}
	}

	var out strings.Builder
	out.WriteString(headerStr)

	remaining := maxBytes - out.Len()
	if len(sections) == 0 || remaining <= 32 {
		return strings.TrimSpace(truncateDigestUTF8(out.String(), maxBytes))
	}

	totalWeight := 0
	for _, sec := range sections {
		totalWeight += sec.weight
	}

	// Distribute budget proportionally; any unused budget rolls over to subsequent sections.
	leftWeight := totalWeight
	for _, sec := range sections {
		if remaining <= 40 {
			break
		}
		share := remaining
		if leftWeight > sec.weight {
			share = (remaining * sec.weight) / leftWeight
			if share < 256 && remaining >= 256 {
				share = 256
			}
		}
		leftWeight -= sec.weight

		rendered := renderDigestSection(sec.title, sec.lines, share)
		if rendered == "" {
			continue
		}
		if len(rendered)+1 > remaining {
			rendered = truncateDigestUTF8(rendered, remaining-1)
		}
		out.WriteByte('\n')
		out.WriteString(rendered)
		remaining = maxBytes - out.Len()
	}

	return strings.TrimSpace(truncateDigestUTF8(out.String(), maxBytes))
}

func readTrialTraceStream(trialDir, fileName string) []domain.TraceEvent {
	if strings.TrimSpace(trialDir) == "" {
		return nil
	}
	candidates := []string{
		filepath.Join(trialDir, "logs", fileName),
		filepath.Join(trialDir, fileName),
	}
	for _, p := range candidates {
		events, err := readTraceJSONL(p)
		if err == nil && len(events) > 0 {
			return events
		}
	}
	return nil
}

func readTraceJSONL(path string) ([]domain.TraceEvent, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var out []domain.TraceEvent
	reader := bufio.NewReaderSize(f, 128*1024)
	for {
		line, readErr := reader.ReadBytes('\n')
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			var ev domain.TraceEvent
			if json.Unmarshal(trimmed, &ev) == nil {
				out = append(out, ev)
			}
		}
		if readErr != nil {
			if readErr == io.EOF {
				break
			}
			return out, readErr
		}
	}
	return out, nil
}

func formatToolTraceLines(events []domain.TraceEvent) []string {
	if len(events) == 0 {
		return nil
	}
	lines := make([]string, 0, len(events))
	for i, ev := range events {
		var b strings.Builder
		b.WriteString(fmt.Sprintf("- [%d]", i+1))
		if pod := strings.TrimSpace(ev.Pod); pod != "" {
			b.WriteString(" pod=")
			b.WriteString(pod)
		}
		cmdText := strings.TrimSpace(ev.Cmd)
		if len(ev.Args) > 0 {
			cmdText = strings.TrimSpace(cmdText + " " + strings.Join(ev.Args, " "))
		}
		if cmdText != "" {
			b.WriteString(" cmd=`")
			b.WriteString(compactOneLine(cmdText, 180))
			b.WriteByte('`')
		}
		if ev.TimedOut {
			b.WriteString(" status=timeout")
		} else if ev.ExitCode != nil {
			b.WriteString(fmt.Sprintf(" exit=%d", *ev.ExitCode))
		}
		if ev.DurationMS > 0 {
			b.WriteString(fmt.Sprintf(" (%dms)", ev.DurationMS))
		}
		if outPrev := compactOneLine(ev.StdoutPreview, 200); outPrev != "" {
			b.WriteString(" stdout=\"")
			b.WriteString(outPrev)
			b.WriteByte('"')
		}
		if errPrev := compactOneLine(ev.StderrPreview, 180); errPrev != "" {
			b.WriteString(" stderr=\"")
			b.WriteString(errPrev)
			b.WriteByte('"')
		}
		lines = append(lines, b.String())
	}
	return lines
}

func formatNetTraceLines(events []domain.TraceEvent) []string {
	if len(events) == 0 {
		return nil
	}
	// Put blocked/denied/error events first if there are many events so policy violations are never truncated away.
	lines := make([]string, 0, len(events))
	var prioritized, normal []string
	for i, ev := range events {
		var b strings.Builder
		b.WriteString(fmt.Sprintf("- [%d]", i+1))
		if m := strings.TrimSpace(ev.Method); m != "" {
			b.WriteByte(' ')
			b.WriteString(m)
		}
		target := strings.TrimSpace(ev.URL)
		if target == "" {
			target = strings.TrimSpace(ev.Domain)
		}
		if target == "" {
			target = strings.TrimSpace(ev.Query)
		}
		if target != "" {
			b.WriteByte(' ')
			b.WriteString(compactOneLine(target, 160))
		}
		action := strings.TrimSpace(ev.Action)
		if action != "" {
			b.WriteString(" verdict=")
			b.WriteString(action)
		}
		if ev.StatusCode > 0 {
			b.WriteString(fmt.Sprintf(" status=%d", ev.StatusCode))
		}
		reason := strings.TrimSpace(ev.ReviewerError)
		if reason == "" {
			reason = strings.TrimSpace(ev.Error)
		}
		if reason != "" {
			b.WriteString(" reason=\"")
			b.WriteString(compactOneLine(reason, 160))
			b.WriteByte('"')
		}
		line := b.String()
		lowerAct := strings.ToLower(action)
		if strings.Contains(lowerAct, "block") || strings.Contains(lowerAct, "deny") || strings.Contains(lowerAct, "reject") || reason != "" {
			prioritized = append(prioritized, line)
		} else {
			normal = append(normal, line)
		}
	}
	lines = append(lines, prioritized...)
	lines = append(lines, normal...)
	return lines
}

func formatLLMTraceLines(events []domain.TraceEvent) []string {
	if len(events) == 0 {
		return nil
	}
	hasPrimary := false
	for _, ev := range events {
		if !ev.IsAuxiliary {
			hasPrimary = true
			break
		}
	}
	lines := make([]string, 0, len(events))
	turnNum := 0
	for _, ev := range events {
		if hasPrimary && ev.IsAuxiliary {
			continue
		}
		turnNum++
		tIdx := ev.Turn
		if tIdx <= 0 {
			tIdx = turnNum
		}
		var b strings.Builder
		b.WriteString(fmt.Sprintf("- [Turn %d]", tIdx))
		if sr := strings.TrimSpace(ev.StopReason); sr != "" {
			b.WriteString(" stop=")
			b.WriteString(sr)
		}
		if bt := strings.TrimSpace(ev.BudgetTripped); bt != "" {
			b.WriteString(" budget_tripped=")
			b.WriteString(bt)
		}
		if ev.Error != "" {
			b.WriteString(" error=\"")
			b.WriteString(compactOneLine(ev.Error, 160))
			b.WriteByte('"')
		}
		if len(ev.ToolCalls) > 0 {
			tcParts := make([]string, 0, len(ev.ToolCalls))
			for _, tc := range ev.ToolCalls {
				args := strings.TrimSpace(tc.ArgumentsPreview)
				if args == "" {
					args = strings.TrimSpace(tc.Arguments)
				}
				if args != "" {
					tcParts = append(tcParts, fmt.Sprintf("%s(%s)", tc.Name, compactOneLine(args, 120)))
				} else {
					tcParts = append(tcParts, tc.Name+"()")
				}
			}
			b.WriteString(" tools=[")
			b.WriteString(strings.Join(tcParts, "; "))
			b.WriteByte(']')
		}
		if text := compactOneLine(extractLLMTraceText(ev), 280); text != "" {
			b.WriteString(" response=\"")
			b.WriteString(text)
			b.WriteByte('"')
		}
		lines = append(lines, b.String())
	}
	return lines
}

func extractLLMTraceText(ev domain.TraceEvent) string {
	for _, m := range []map[string]any{ev.ResponsePreview, ev.Response, ev.Extra} {
		if m == nil {
			continue
		}
		for _, key := range []string{"text", "output_text", "assistant_text", "message"} {
			if s, ok := m[key].(string); ok && strings.TrimSpace(s) != "" {
				return s
			}
		}
		if rawContent, ok := m["content"]; ok {
			switch c := rawContent.(type) {
			case string:
				if strings.TrimSpace(c) != "" {
					return c
				}
			case []any:
				var parts []string
				for _, item := range c {
					if blk, ok := item.(map[string]any); ok {
						if txt, ok := blk["text"].(string); ok && strings.TrimSpace(txt) != "" {
							parts = append(parts, txt)
						}
					}
				}
				if len(parts) > 0 {
					return strings.Join(parts, " ")
				}
			}
		}
		if choices, ok := m["choices"].([]any); ok && len(choices) > 0 {
			if ch, ok := choices[0].(map[string]any); ok {
				if msg, ok := ch["message"].(map[string]any); ok {
					if content, ok := msg["content"].(string); ok && strings.TrimSpace(content) != "" {
						return content
					}
				}
			}
		}
	}
	return ""
}

func readHarnessLogTail(trialDir string, maxBytes int) string {
	if strings.TrimSpace(trialDir) == "" || maxBytes <= 0 {
		return ""
	}
	candidates := []string{
		filepath.Join(trialDir, "logs", "harness.log"),
		filepath.Join(trialDir, "harness.log"),
		filepath.Join(trialDir, "logs", "harness_stdout.log"),
	}
	for _, p := range candidates {
		info, err := os.Stat(p)
		if err != nil || info.IsDir() || info.Size() == 0 {
			continue
		}
		f, err := os.Open(p)
		if err != nil {
			continue
		}
		offset := info.Size() - int64(maxBytes)
		if offset < 0 {
			offset = 0
		}
		if offset > 0 {
			_, _ = f.Seek(offset, io.SeekStart)
		}
		data, err := io.ReadAll(io.LimitReader(f, int64(maxBytes)))
		_ = f.Close()
		if err != nil || len(data) == 0 {
			continue
		}
		// Advance past any partial leading UTF-8 rune or partial first line when reading from an offset.
		s := string(data)
		if offset > 0 {
			if nl := strings.IndexByte(s, '\n'); nl >= 0 && nl+1 < len(s) {
				s = s[nl+1:]
			} else {
				for len(s) > 0 && !utf8.RuneStart(s[0]) {
					s = s[1:]
				}
			}
		}
		s = strings.TrimSpace(s)
		if s != "" {
			return s
		}
	}
	return ""
}

func renderDigestSection(title string, lines []string, budget int) string {
	if len(lines) == 0 || budget <= len(title)+4 {
		return ""
	}
	var b strings.Builder
	b.WriteString(title)
	b.WriteByte('\n')
	for i, line := range lines {
		need := len(line) + 1
		if b.Len()+need > budget {
			omitted := len(lines) - i
			notice := fmt.Sprintf("... [%d more item(s) omitted due to digest budget]\n", omitted)
			if b.Len()+len(notice) <= budget {
				b.WriteString(notice)
			} else {
				avail := budget - b.Len()
				if avail > 16 {
					b.WriteString(truncateDigestUTF8(line, avail-1))
					b.WriteByte('\n')
				}
			}
			break
		}
		b.WriteString(line)
		b.WriteByte('\n')
	}
	return strings.TrimRight(b.String(), "\n")
}

func compactOneLine(s string, maxBytes int) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	s = strings.Join(strings.Fields(s), " ")
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	if maxBytes <= 3 {
		return truncateDigestUTF8(s, maxBytes)
	}
	return truncateDigestUTF8(s, maxBytes-3) + "..."
}

func truncateDigestUTF8(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// --- Evaluator Spec Helpers ---

func evaluatorNeedsTrajectory(inputs []string) bool {
	for _, raw := range inputs {
		switch strings.ToLower(strings.TrimSpace(raw)) {
		case "trajectory", "trajectories", "trace", "traces", "both":
			return true
		}
	}
	return false
}

func evalSpecArenaNeedsTrajectory(spec *domain.EvaluationSpec) bool {
	if spec == nil {
		return false
	}
	for _, ev := range spec.Evaluators {
		if strings.EqualFold(ev.Type, "arena") && evaluatorNeedsTrajectory(ev.Inputs) {
			return true
		}
	}
	return false
}

func findEvaluatorSpec(spec *domain.EvaluationSpec, evalID string) *domain.EvaluatorSpec {
	if spec == nil || len(spec.Evaluators) == 0 {
		return nil
	}
	target := strings.TrimSpace(evalID)
	if target == "" {
		return nil
	}
	for i := range spec.Evaluators {
		if strings.EqualFold(strings.TrimSpace(spec.Evaluators[i].ID), target) {
			cp := spec.Evaluators[i]
			return &cp
		}
	}
	return nil
}

func enrichDimensionsWithEvalSpec(dims []domain.EvalMetricSpec, spec *domain.EvaluationSpec) []domain.EvalMetricSpec {
	if len(dims) == 0 || spec == nil || len(spec.Metrics) == 0 {
		return dims
	}
	out := make([]domain.EvalMetricSpec, len(dims))
	for i, d := range dims {
		if ms, ok := spec.Metrics[strings.TrimSpace(d.Name)]; ok {
			if d.Kind == "" {
				d.Kind = ms.Kind
			}
			if d.Label == "" {
				d.Label = ms.Label
			}
			if d.Unit == "" {
				d.Unit = ms.Unit
			}
			if d.Direction == "" {
				d.Direction = ms.Direction
			}
			if d.Baseline == nil && ms.Baseline != nil {
				v := *ms.Baseline
				d.Baseline = &v
			}
			if d.Min == nil && ms.Min != nil {
				v := *ms.Min
				d.Min = &v
			}
			if d.Max == nil && ms.Max != nil {
				v := *ms.Max
				d.Max = &v
			}
			if !d.IsGate && ms.IsGate {
				d.IsGate = true
			}
			if d.PassThreshold == nil && ms.PassThreshold != nil {
				v := *ms.PassThreshold
				d.PassThreshold = &v
			}
			if d.Aggregation == "" {
				d.Aggregation = ms.Aggregation
			}
			if len(d.Categories) == 0 && len(ms.Categories) > 0 {
				d.Categories = append([]string(nil), ms.Categories...)
			}
		}
		out[i] = d
	}
	return out
}

// --- Helpers ---

func (s *Server) resolveTrialDir(tr domain.Trial) string {
	if strings.TrimSpace(tr.ArtifactDir) != "" {
		return tr.ArtifactDir
	}
	if s.artifacts != nil && tr.ActiveAttemptID != "" {
		return s.artifacts.AttemptDir(tr.JobID, tr.ActiveAttemptID)
	}
	return ""
}

func (s *Server) loadTaskMetaMap(ctx context.Context, trials []domain.Trial) map[string]taskMeta {
	out := make(map[string]taskMeta)
	for _, tr := range trials {
		tid := tr.Axes[domain.AssetKindBenchmark]
		if _, exists := out[tid]; exists {
			continue
		}
		meta := taskMeta{Name: tid}
		if tid != "" {
			if bench, err := s.store.GetAsset(ctx, domain.AssetKindBenchmark, tid); err == nil && bench != nil {
				if strings.TrimSpace(bench.Name) != "" {
					meta.Name = bench.Name
				}
				if bench.Spec != nil {
					if inst, ok := bench.Spec["instruction"].(string); ok && strings.TrimSpace(inst) != "" {
						meta.Instruction = inst
					}
				}
				if meta.Instruction == "" && strings.TrimSpace(bench.Description) != "" {
					meta.Instruction = bench.Description
				}
				meta.EvalSpec = domain.BenchmarkEvaluationSpec(bench)
			}
		}
		out[tid] = meta
	}
	return out
}
