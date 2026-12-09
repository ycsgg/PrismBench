package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/judge"
	"github.com/prismbench/prismbench/internal/store"
)

const (
	defaultJudgeConcurrency = 3
	maxJudgeConcurrency     = 16
	defaultJudgeMaxPairs    = 10
)

// JudgeRun tracks the lifecycle and progress of an automated LLM-as-a-Judge evaluation run.
type JudgeRun struct {
	ID           string     `json:"id"`
	JobID        string     `json:"job_id"`
	Kind         string     `json:"kind"` // "rubric" | "pairwise"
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
	jobID, kind, judgeModelID string,
	total, concurrency int,
	syncMode bool,
	workFn func(workCtx context.Context, index int) error,
) JudgeRun {
	now := time.Now().UTC()
	run := &JudgeRun{
		ID:           "jrun_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:10],
		JobID:        jobID,
		Kind:         kind,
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
	if c > maxJudgeConcurrency {
		c = maxJudgeConcurrency
	}
	if total > 0 && c > total {
		c = total
	}
	if c < 1 {
		c = 1
	}
	return c
}

// --- Server Wiring (zero modifications to Server struct required) ---

var (
	serverJudgeManagers  sync.Map // map[*Server]*JudgeManager
	registeredJudgeMuxes sync.Map // map[*http.ServeMux]struct{}
)

// JudgeManager returns the per-Server LLM-as-a-Judge run manager, initializing it lazily.
func (s *Server) JudgeManager() *JudgeManager {
	if existing, ok := serverJudgeManagers.Load(s); ok {
		return existing.(*JudgeManager)
	}
	jm := NewJudgeManager(s.store, s.artifacts, s.bus, s.probeClient)
	actual, _ := serverJudgeManagers.LoadOrStore(s, jm)
	return actual.(*JudgeManager)
}

// registerJudgeRoutes registers the Layer 7 LLM-as-a-Judge HTTP routes on mux.
// It is idempotent per mux to avoid duplicate pattern panics.
func (s *Server) registerJudgeRoutes(mux *http.ServeMux) {
	if mux == nil {
		return
	}
	if _, loaded := registeredJudgeMuxes.LoadOrStore(mux, struct{}{}); loaded {
		return
	}
	// Ensure manager is initialized alongside route registration.
	_ = s.JudgeManager()
	mux.HandleFunc("POST /api/v1/jobs/{id}/judge/rubric", s.handleJudgeRubric)
	mux.HandleFunc("POST /api/v1/jobs/{id}/judge/pairwise", s.handleJudgePairwise)
	mux.HandleFunc("GET /api/v1/jobs/{id}/judge/runs", s.handleListJudgeRuns)
}

// --- HTTP Handlers ---

type judgeRubricRequest struct {
	JudgeModelID string   `json:"judge_model_id"`
	TaskID       string   `json:"task_id"`
	TrialIDs     []string `json:"trial_ids"`
	Rubric       string   `json:"rubric"`
	SkipExisting *bool    `json:"skip_existing"`
	Concurrency  int      `json:"concurrency"`
	Sync         bool     `json:"sync"`
}

type judgePairwiseRequest struct {
	JudgeModelID         string `json:"judge_model_id"`
	TaskID               string `json:"task_id"`
	Rubric               string `json:"rubric"`
	MaxPairs             int    `json:"max_pairs"`
	PositionSwap         *bool  `json:"position_swap"`
	PrioritizeSubjective *bool  `json:"prioritize_subjective"`
	Concurrency          int    `json:"concurrency"`
	Sync                 bool   `json:"sync"`
}

type taskMeta struct {
	Name        string
	Instruction string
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

	existingObsTrials := map[string]bool{}
	if skipExisting {
		obsList, oerr := s.store.ListObservationsByJob(ctx, jobID)
		if oerr != nil {
			writeError(w, http.StatusInternalServerError, oerr.Error())
			return
		}
		for _, o := range obsList {
			if o.JudgeID == modelAsset.ID {
				existingObsTrials[o.TrialID] = true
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
	rubric := strings.TrimSpace(req.Rubric)

	runSnap := jm.executeRun(
		ctx,
		jobID,
		"rubric",
		modelAsset.ID,
		len(selected),
		req.Concurrency,
		req.Sync,
		func(workCtx context.Context, idx int) error {
			tr := selected[idx]
			taskID := tr.Axes[domain.AssetKindBenchmark]
			meta := taskMetaByID[taskID]
			trialDir := s.resolveTrialDir(tr)
			obs, evalErr := jm.engine.EvaluateRubric(workCtx, modelAsset, judge.RubricRequest{
				JobID:        jobID,
				TrialID:      tr.ID,
				TaskName:     meta.Name,
				Instruction:  meta.Instruction,
				TrialDir:     trialDir,
				Deliverables: delivsByTrial[tr.ID],
				Rubric:       rubric,
			})
			if evalErr != nil {
				return evalErr
			}
			return s.store.CreateObservation(workCtx, obs)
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
	for tid := range byTask {
		taskIDs = append(taskIDs, tid)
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
		sort.Slice(ts, func(i, j int) bool { return ts[i].ID < ts[j].ID })
		for i := 0; i < len(ts); i++ {
			for j := i + 1; j < len(ts); j++ {
				if ts[i].GroupKey == ts[j].GroupKey {
					continue
				}
				if comparedPairs[pairKey(ts[i].ID, ts[j].ID)] {
					continue
				}
				subj := trialNeedsHumanEval(ts[i], delivsByTrial[ts[i].ID]) || trialNeedsHumanEval(ts[j], delivsByTrial[ts[j].ID])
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
		modelAsset.ID,
		len(pairs),
		req.Concurrency,
		req.Sync,
		func(workCtx context.Context, idx int) error {
			p := pairs[idx]
			meta := taskMetaByID[p.taskID]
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
				Rubric:       rubric,
				PositionSwap: &swapFlag,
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

// --- Helpers ---

func (s *Server) resolveTrialDir(tr domain.Trial) string {
	if strings.TrimSpace(tr.ArtifactDir) != "" {
		return tr.ArtifactDir
	}
	if s.artifacts != nil {
		return s.artifacts.TrialDir(tr.JobID, tr.ID)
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
			}
		}
		out[tid] = meta
	}
	return out
}
