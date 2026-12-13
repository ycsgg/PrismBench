package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/prismbench/prismbench/internal/analytics"
	"github.com/prismbench/prismbench/internal/compiler"
	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/gateway"
	"github.com/prismbench/prismbench/internal/reconciler"
	"github.com/prismbench/prismbench/internal/store"
)

// OracleRunnerFunc executes a Harbor Oracle self-check for a benchmark task directory
// and returns a JSON-serializable result.
type OracleRunnerFunc func(ctx context.Context, taskDir string) (any, error)

// ServerConfig configures the PrismBench HTTP API & SSE server.
type ServerConfig struct {
	Version             string
	WebDistDir          string
	WorkspaceDir        string
	DataDir             string
	Store               *store.Store
	Artifacts           *store.ArtifactStore
	Reconciler          *reconciler.Reconciler
	Bus                 *EventBus
	LeaseManager        *LeaseManager
	ProbeHTTPClient     *http.Client
	PrismTrajURL        string
	PrismTrajPublicURL  string
	PrismTrajHTTPClient *http.Client
	OracleRunner        OracleRunnerFunc
	OnReloadRequest     func()
}

// Server exposes the PrismBench v1 REST + SSE API and optional static WebUI assets.
type Server struct {
	version            string
	startedAt          time.Time
	webDistDir         string
	workspaceDir       string
	store              *store.Store
	artifacts          *store.ArtifactStore
	reconciler         *reconciler.Reconciler
	bus                *EventBus
	leases             *LeaseManager
	probeClient        *http.Client
	prismTrajURL       string
	prismTrajPublicURL string
	prismTrajClient    *http.Client
	liveSync           *liveMetadataSyncer
	assistant          *assistantManager
	analyticsSandbox   *AnalyticsSandbox
	oracleRunner       OracleRunnerFunc
	onReloadRequest    func()
	judgeOnce          sync.Once
	judgeManager       *JudgeManager
	judgeRoutesOnce    sync.Once
	mux                *http.ServeMux
}

// NewServer constructs a configured Server ready to be passed to http.ListenAndServe.
func NewServer(cfg ServerConfig) *Server {
	ver := cfg.Version
	if ver == "" {
		ver = "0.1.0-phase0"
	}
	leases := cfg.LeaseManager
	if leases == nil {
		leases = NewLeaseManager()
	}
	s := &Server{
		version:            ver,
		startedAt:          time.Now().UTC(),
		webDistDir:         cfg.WebDistDir,
		workspaceDir:       cfg.WorkspaceDir,
		store:              cfg.Store,
		artifacts:          cfg.Artifacts,
		reconciler:         cfg.Reconciler,
		bus:                cfg.Bus,
		leases:             leases,
		probeClient:        cfg.ProbeHTTPClient,
		prismTrajURL:       cfg.PrismTrajURL,
		prismTrajPublicURL: cfg.PrismTrajPublicURL,
		prismTrajClient:    cfg.PrismTrajHTTPClient,
		liveSync:           newLiveMetadataSyncer(cfg.Store, cfg.Artifacts),
		assistant:          newAssistantManager(),
		analyticsSandbox:   newAnalyticsSandbox(cfg.Store, cfg.DataDir),
		oracleRunner:       cfg.OracleRunner,
		onReloadRequest:    cfg.OnReloadRequest,
		mux:                http.NewServeMux(),
	}
	if s.bus != nil && s.liveSync != nil {
		s.bus.AddListener(s.liveSync.HandleEvent)
	}
	s.registerRoutes()
	return s
}

// LeaseManager exposes the cross-trial model concurrency lease coordinator.
func (s *Server) LeaseManager() *LeaseManager {
	return s.leases
}

// Handler returns the root http.Handler wrapped with CORS headers.
func (s *Server) Handler() http.Handler {
	return withCORS(s.mux)
}

// Close releases background server resources such as the lazy analytics sandbox container.
func (s *Server) Close() {
	if s.liveSync != nil {
		s.liveSync.Close()
	}
	if s.analyticsSandbox != nil {
		s.analyticsSandbox.Close()
	}
}

func (s *Server) registerRoutes() {
	// Health & zero-downtime hot-reload control
	s.mux.HandleFunc("GET /api/v1/health", s.handleHealth)
	s.mux.HandleFunc("POST /api/v1/system/reload-exit", s.handleReloadExit)

	// Assets (7 docks + MCP + archive upload + harness presets)
	s.mux.HandleFunc("GET /api/v1/assets", s.handleListAssets)
	s.mux.HandleFunc("POST /api/v1/assets", s.handleCreateAsset)
	s.mux.HandleFunc("POST /api/v1/assets/sync", s.handleSyncAssets)
	s.mux.HandleFunc("POST /api/v1/assets/upload", s.handleUploadAssetArchive)
	s.mux.HandleFunc("GET /api/v1/assets/{kind}/{id}", s.handleGetAsset)
	s.mux.HandleFunc("PUT /api/v1/assets/{kind}/{id}", s.handleUpdateAsset)
	s.mux.HandleFunc("DELETE /api/v1/assets/{kind}/{id}", s.handleDeleteAsset)
	s.mux.HandleFunc("POST /api/v1/harness-presets", s.handleCreateHarnessPreset)
	s.mux.HandleFunc("DELETE /api/v1/harness-presets/{id}", s.handleDeleteHarnessPreset)

	// Web-editable Model Gateway Management (CRUD + Discovery + Protocol Probe)
	s.mux.HandleFunc("GET /api/v1/models", s.handleListModels)
	s.mux.HandleFunc("POST /api/v1/models", s.handleCreateModel)
	s.mux.HandleFunc("PUT /api/v1/models/{id}", s.handleUpdateModel)
	s.mux.HandleFunc("DELETE /api/v1/models/{id}", s.handleDeleteModel)
	s.mux.HandleFunc("POST /api/v1/models/discover", s.handleDiscoverModels)
	s.mux.HandleFunc("POST /api/v1/models/probe", s.handleProbeModels)

	// Cross-Trial Model Concurrency Lease Coordinator
	s.mux.HandleFunc("POST /api/v1/runtime/model-leases/acquire", s.handleAcquireModelLease)
	s.mux.HandleFunc("POST /api/v1/runtime/model-leases/release", s.handleReleaseModelLease)
	s.mux.HandleFunc("GET /api/v1/runtime/model-leases/status", s.handleModelLeaseStatus)

	// PrismBench-managed Benchmark Groups (stored in SQLite, independent of task.toml)
	s.mux.HandleFunc("GET /api/v1/benchmark-groups", s.handleListBenchmarkGroups)
	s.mux.HandleFunc("POST /api/v1/benchmark-groups", s.handleCreateBenchmarkGroup)
	s.mux.HandleFunc("PUT /api/v1/benchmark-groups/{id}", s.handleUpdateBenchmarkGroup)
	s.mux.HandleFunc("DELETE /api/v1/benchmark-groups/{id}", s.handleDeleteBenchmarkGroup)

	// Experiment compiler
	s.mux.HandleFunc("POST /api/v1/experiments/compile", s.handleCompileExperiment)

	// Jobs + SSE + Ablation + Blind Arena & Comparisons
	s.mux.HandleFunc("GET /api/v1/jobs", s.handleListJobs)
	s.mux.HandleFunc("POST /api/v1/jobs", s.handleCreateJob)
	s.mux.HandleFunc("POST /api/v1/jobs/import", s.handleImportJob)
	s.mux.HandleFunc("GET /api/v1/jobs/{id}", s.handleGetJob)
	s.mux.HandleFunc("DELETE /api/v1/jobs/{id}", s.handleDeleteJob)
	s.mux.HandleFunc("POST /api/v1/jobs/{id}/pause", s.handlePauseJob)
	s.mux.HandleFunc("POST /api/v1/jobs/{id}/resume", s.handleResumeJob)
	s.mux.HandleFunc("POST /api/v1/jobs/{id}/cancel", s.handleCancelJob)
	s.mux.HandleFunc("PATCH /api/v1/jobs/{id}/concurrency", s.handleUpdateJobConcurrency)
	s.mux.HandleFunc("POST /api/v1/jobs/{id}/retry-failed", s.handleRetryFailedTrials)
	s.mux.HandleFunc("GET /api/v1/jobs/{id}/events", s.handleJobEvents)
	s.mux.HandleFunc("GET /api/v1/jobs/{id}/ablation", s.handleJobAblation)
	s.mux.HandleFunc("POST /api/v1/analytics/aggregate", s.handleAggregateAnalytics)
	s.mux.HandleFunc("GET /api/v1/jobs/{id}/export", s.handleExportJob)
	s.mux.HandleFunc("POST /api/v1/jobs/{id}/prismtraj", s.handleOpenJobInPrismTraj)
	s.mux.HandleFunc("GET /api/v1/integrations/prismtraj", s.handlePrismTrajStatus)
	s.mux.HandleFunc("GET /api/v1/jobs/{id}/comparisons", s.handleListJobComparisons)
	s.mux.HandleFunc("POST /api/v1/jobs/{id}/comparisons", s.handleCreateJobComparison)
	s.mux.HandleFunc("GET /api/v1/jobs/{id}/arena/next", s.handleJobArenaNext)
	s.mux.HandleFunc("GET /api/v1/jobs/{id}/arena/leaderboard", s.handleJobArenaLeaderboard)
	s.registerJudgeRoutes(s.mux)

	// AI Analysis & Operations Assistant (control-plane tools + PrismTraj bridge + high-risk approvals)
	s.mux.HandleFunc("GET /api/v1/assistant/tools", s.handleListAssistantTools)
	s.mux.HandleFunc("GET /api/v1/assistant/sessions", s.handleListAssistantSessions)
	s.mux.HandleFunc("POST /api/v1/assistant/sessions", s.handleCreateAssistantSession)
	s.mux.HandleFunc("GET /api/v1/assistant/sessions/{id}", s.handleGetAssistantSession)
	s.mux.HandleFunc("PATCH /api/v1/assistant/sessions/{id}", s.handleUpdateAssistantSession)
	s.mux.HandleFunc("DELETE /api/v1/assistant/sessions/{id}", s.handleDeleteAssistantSession)
	s.mux.HandleFunc("POST /api/v1/assistant/sessions/{id}/chat", s.handleAssistantChat)
	s.mux.HandleFunc("POST /api/v1/assistant/approvals/{id}", s.handleResolveAssistantApproval)

	// Benchmarks Oracle self-check (Harbor solution/solve.sh + Isolated Grader)
	s.mux.HandleFunc("POST /api/v1/benchmarks/{id}/oracle", s.handleBenchmarkOracle)

	// Trials + Attempts + Merged Three-Stream Traces + ATIF export + Deliverables + Observations
	s.mux.HandleFunc("GET /api/v1/trials/{id}", s.handleGetTrial)
	s.mux.HandleFunc("GET /api/v1/trials/{id}/attempts", s.handleListTrialAttempts)
	s.mux.HandleFunc("POST /api/v1/trials/{id}/pause", s.handlePauseTrial)
	s.mux.HandleFunc("POST /api/v1/trials/{id}/resume", s.handleResumeTrial)
	s.mux.HandleFunc("POST /api/v1/trials/{id}/cancel", s.handleCancelTrial)
	s.mux.HandleFunc("POST /api/v1/trials/{id}/retry", s.handleRetryTrial)
	s.mux.HandleFunc("GET /api/v1/trials/{id}/traces", s.handleGetTrialTraces)
	s.mux.HandleFunc("GET /api/v1/trials/{id}/atif", s.handleGetTrialATIF)
	s.mux.HandleFunc("GET /api/v1/trials/{id}/deliverables", s.handleListTrialDeliverables)
	s.mux.HandleFunc("GET /api/v1/trials/{id}/observations", s.handleListTrialObservations)
	s.mux.HandleFunc("POST /api/v1/trials/{id}/observations", s.handleCreateTrialObservation)

	// Sandboxed Deliverable Previews (with nosniff + strict CSP)
	s.mux.HandleFunc("GET /previews/{trial_id}/{filepath...}", s.handlePreviewFile)

	// Optional static WebUI serving (when web/dist is built)
	s.mux.HandleFunc("/", s.handleStaticWeb)
}

func withCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin == "" {
			origin = "*"
		}
		w.Header().Set("Access-Control-Allow-Origin", origin)
		w.Header().Set("Vary", "Origin")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, X-Requested-With, Accept, Last-Event-ID")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// --- Handlers ---

func (s *Server) handleReloadExit(w http.ResponseWriter, r *http.Request) {
	if s.onReloadRequest == nil {
		writeError(w, http.StatusNotImplemented, "zero-downtime reload-exit is not configured on this server")
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{
		"status":  "reloading",
		"message": "prismd is stopping cleanly for reload while detached prism-shim processes continue running",
	})
	go s.onReloadRequest()
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	assetCount, _ := s.store.CountAssets(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{
		"status":     "ok",
		"version":    s.version,
		"uptime_sec": int64(time.Since(s.startedAt).Seconds()),
		"storage": map[string]any{
			"sqlite_path":   s.store.Path(),
			"artifacts_dir": s.artifacts.RootDir(),
			"assets_count":  assetCount,
		},
	})
}

func (s *Server) handleListAssets(w http.ResponseWriter, r *http.Request) {
	kind := strings.TrimSpace(r.URL.Query().Get("kind"))
	q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	tagFilter := strings.TrimSpace(r.URL.Query().Get("tag"))

	items, err := s.store.ListAssets(r.Context(), kind)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	if q != "" || tagFilter != "" {
		filtered := make([]domain.Asset, 0, len(items))
		for _, a := range items {
			if q != "" {
				haystack := strings.ToLower(a.ID + " " + a.Name + " " + a.Description + " " + a.Kind + " " + strings.Join(a.Tags, " "))
				if !strings.Contains(haystack, q) {
					continue
				}
			}
			if tagFilter != "" && !containsStringFold(a.Tags, tagFilter) {
				continue
			}
			filtered = append(filtered, a)
		}
		items = filtered
	}

	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleGetAsset(w http.ResponseWriter, r *http.Request) {
	kind := r.PathValue("kind")
	id := r.PathValue("id")
	asset, err := s.store.GetAsset(r.Context(), kind, id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if asset == nil {
		writeError(w, http.StatusNotFound, fmt.Sprintf("asset %s/%s not found", kind, id))
		return
	}
	writeJSON(w, http.StatusOK, asset)
}

func (s *Server) handleCreateAsset(w http.ResponseWriter, r *http.Request) {
	var asset domain.Asset
	if err := json.NewDecoder(r.Body).Decode(&asset); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json body: "+err.Error())
		return
	}
	if err := normalizeDeclarativeAsset(&asset); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	asset.UpdatedAt = time.Now().UTC()
	asset.SHA256 = "" // recompute from updated payload
	if yamlPath, err := s.writeDeclarativeAssetYAML(&asset); err != nil {
		writeError(w, http.StatusInternalServerError, "write asset yaml: "+err.Error())
		return
	} else if yamlPath != "" {
		asset.SourcePath = yamlPath
	}
	if err := s.store.UpsertAsset(r.Context(), &asset); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, asset)
}

func (s *Server) handleUpdateAsset(w http.ResponseWriter, r *http.Request) {
	kind := r.PathValue("kind")
	id := r.PathValue("id")
	var asset domain.Asset
	if err := json.NewDecoder(r.Body).Decode(&asset); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json body: "+err.Error())
		return
	}
	asset.Kind = kind
	asset.ID = id
	if err := normalizeDeclarativeAsset(&asset); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	asset.UpdatedAt = time.Now().UTC()
	asset.SHA256 = ""
	if yamlPath, err := s.writeDeclarativeAssetYAML(&asset); err != nil {
		writeError(w, http.StatusInternalServerError, "write asset yaml: "+err.Error())
		return
	} else if yamlPath != "" {
		asset.SourcePath = yamlPath
	}
	if err := s.store.UpsertAsset(r.Context(), &asset); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, asset)
}

func (s *Server) handleDeleteAsset(w http.ResponseWriter, r *http.Request) {
	kind := r.PathValue("kind")
	id := r.PathValue("id")
	existing, _ := s.store.GetAsset(r.Context(), kind, id)
	deleted, err := s.store.DeleteAsset(r.Context(), kind, id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !deleted {
		writeError(w, http.StatusNotFound, fmt.Sprintf("asset %s/%s not found", kind, id))
		return
	}
	if existing != nil {
		s.removeAssetFromDisk(existing)
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "kind": kind, "id": id})
}

func (s *Server) handleCompileExperiment(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, 4*1024*1024))
	if err != nil {
		writeError(w, http.StatusBadRequest, "read request body: "+err.Error())
		return
	}
	spec, _, strict, err := parseExperimentInput(raw, r.Header.Get("Content-Type"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if r.URL.Query().Get("strict") == "true" {
		strict = true
	}

	res, err := compiler.Compile(r.Context(), spec, s.store, compiler.CompileOptions{Strict: strict})
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleListJobs(w http.ResponseWriter, r *http.Request) {
	items, err := s.store.ListJobs(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

type createJobRequest struct {
	YAML     string                 `json:"yaml"`
	Spec     *domain.ExperimentSpec `json:"spec"`
	Manifest *domain.ManifestLock   `json:"manifest"`
	Mode     string                 `json:"mode"`
	Name     string                 `json:"name"`
	Strict   bool                   `json:"strict"`
}

func (s *Server) handleCreateJob(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, 8*1024*1024))
	if err != nil {
		writeError(w, http.StatusBadRequest, "read request body: "+err.Error())
		return
	}

	var req createJobRequest
	var expYAML string
	var manifest *domain.ManifestLock
	var warnings []string

	ct := strings.ToLower(r.Header.Get("Content-Type"))
	if strings.Contains(ct, "yaml") || strings.Contains(ct, "text/plain") {
		expYAML = string(raw)
		spec, err := compiler.ParseExperimentYAML(raw)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		res, err := compiler.Compile(r.Context(), spec, s.store, compiler.CompileOptions{})
		if err != nil {
			writeError(w, http.StatusUnprocessableEntity, err.Error())
			return
		}
		manifest = res.Manifest
		warnings = res.Warnings
	} else {
		if err := json.Unmarshal(raw, &req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid json body: "+err.Error())
			return
		}
		switch {
		case req.Manifest != nil:
			manifest = req.Manifest
			warnings = manifest.Warnings
		case strings.TrimSpace(req.YAML) != "":
			expYAML = req.YAML
			spec, err := compiler.ParseExperimentYAML([]byte(req.YAML))
			if err != nil {
				writeError(w, http.StatusBadRequest, err.Error())
				return
			}
			res, err := compiler.Compile(r.Context(), spec, s.store, compiler.CompileOptions{Strict: req.Strict})
			if err != nil {
				writeError(w, http.StatusUnprocessableEntity, err.Error())
				return
			}
			manifest = res.Manifest
			warnings = res.Warnings
		case req.Spec != nil:
			res, err := compiler.Compile(r.Context(), req.Spec, s.store, compiler.CompileOptions{Strict: req.Strict})
			if err != nil {
				writeError(w, http.StatusUnprocessableEntity, err.Error())
				return
			}
			manifest = res.Manifest
			warnings = res.Warnings
		default:
			// Also allow sending ExperimentSpec directly at top level
			spec, err := compiler.ParseExperimentJSON(raw)
			if err != nil || !spec.HasAxes() {
				writeError(w, http.StatusBadRequest, "provide yaml, spec, or manifest in request body")
				return
			}
			res, err := compiler.Compile(r.Context(), spec, s.store, compiler.CompileOptions{Strict: req.Strict})
			if err != nil {
				writeError(w, http.StatusUnprocessableEntity, err.Error())
				return
			}
			manifest = res.Manifest
			warnings = res.Warnings
		}
	}

	mode := strings.TrimSpace(r.URL.Query().Get("mode"))
	if mode == "" {
		mode = strings.TrimSpace(req.Mode)
	}
	if mode == "" {
		mode = "dry_run"
	}

	jobShort := strings.ReplaceAll(uuid.NewString(), "-", "")[:8]
	jobID := "job_" + jobShort
	jobName := strings.TrimSpace(req.Name)
	if jobName == "" {
		jobName = manifest.ExperimentName
	}

	job := &domain.Job{
		ID:             jobID,
		Name:           jobName,
		Description:    manifest.Description,
		Status:         domain.StatusPending,
		DesiredState:   domain.JobDesiredActive,
		Concurrency:    manifest.Concurrency,
		Mode:           mode,
		ManifestDigest: manifest.LockDigest,
		ExperimentYAML: expYAML,
		Manifest:       manifest,
		TotalTrials:    len(manifest.Trials),
		CreatedAt:      time.Now().UTC(),
	}

	trials := make([]domain.Trial, 0, len(manifest.Trials))
	for i, tl := range manifest.Trials {
		trialID := fmt.Sprintf("tr_%s_%03d", jobShort, i+1)
		var trialExtra map[string]any
		if len(tl.HarnessParams) > 0 {
			hpCopy := make(map[string]any, len(tl.HarnessParams))
			for k, v := range tl.HarnessParams {
				hpCopy[k] = v
			}
			trialExtra = map[string]any{
				"harness_params": hpCopy,
			}
		}
		trials = append(trials, domain.Trial{
			ID:              trialID,
			JobID:           jobID,
			LockTrialID:     tl.TrialID,
			GroupKey:        tl.GroupKey,
			RepeatIndex:     tl.RepeatIndex,
			Status:          domain.StatusPending,
			DesiredState:    domain.TrialDesiredRun,
			Axes:            tl.Axes,
			Mounted:         tl.Mounted,
			ModelSlots:      tl.ModelSlots,
			ResolvedDigests: tl.ResolvedDigests,
			Budget:          tl.Budget,
			Resources:       tl.Resources,
			Extra:           trialExtra,
		})
	}

	if err := s.artifacts.WriteJobArtifacts(jobID, expYAML, manifest); err != nil {
		writeError(w, http.StatusInternalServerError, "write job artifacts: "+err.Error())
		return
	}
	if err := s.store.CreateJob(r.Context(), job, trials); err != nil {
		writeError(w, http.StatusInternalServerError, "persist job: "+err.Error())
		return
	}

	if refreshedJob, gErr := s.store.GetJob(r.Context(), jobID); gErr == nil && refreshedJob != nil {
		job = refreshedJob
	}
	if refreshedTrials, tErr := s.store.ListTrialsByJob(r.Context(), jobID); tErr == nil && len(refreshedTrials) > 0 {
		trials = refreshedTrials
	}
	if s.reconciler != nil {
		s.reconciler.Poke()
	}

	writeJSON(w, http.StatusCreated, map[string]any{
		"id":       job.ID,
		"job":      job,
		"trials":   trials,
		"warnings": warnings,
	})
}

func (s *Server) handleGetJob(w http.ResponseWriter, r *http.Request) {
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
	passRate := 0.0
	if job.CompletedTrials > 0 {
		passRate = float64(job.PassedTrials) / float64(job.CompletedTrials)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"job":    job,
		"trials": trials,
		"summary": map[string]any{
			"total_trials":        job.TotalTrials,
			"completed_trials":    job.CompletedTrials,
			"passed_trials":       job.PassedTrials,
			"failed_trials":       job.FailedTrials,
			"pass_rate":           passRate,
			"total_cost_usd":      job.TotalCostUSD,
			"total_input_tokens":  job.TotalInputTokens,
			"total_output_tokens": job.TotalOutputTokens,
		},
	})
}

func (s *Server) handleCancelJob(w http.ResponseWriter, r *http.Request) {
	jobID := r.PathValue("id")
	job, err := s.CancelJob(r.Context(), jobID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if job == nil {
		writeError(w, http.StatusNotFound, fmt.Sprintf("job %q not found", jobID))
		return
	}
	writeJSON(w, http.StatusOK, job)
}

func (s *Server) handleJobEvents(w http.ResponseWriter, r *http.Request) {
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

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}

	// Parse optional Last-Event-ID header or ?last_event_id= query param (UnixNano commit timestamp).
	rawLastID := strings.TrimSpace(r.Header.Get("Last-Event-ID"))
	if rawLastID == "" {
		rawLastID = strings.TrimSpace(r.URL.Query().Get("last_event_id"))
	}
	var sinceNS int64
	if rawLastID != "" {
		if parsed, pErr := strconv.ParseInt(rawLastID, 10, 64); pErr == nil && parsed > 0 {
			sinceNS = parsed
		}
	}

	// Subscribe BEFORE replaying disk logs so live events emitted during replay are never lost.
	ch, unsubscribe := s.bus.Subscribe(jobID)
	defer unsubscribe()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)

	writeSSEFrame := func(id, eventType string, payload []byte) {
		if id != "" {
			fmt.Fprintf(w, "id: %s\nevent: %s\ndata: %s\n\n", id, eventType, payload)
		} else {
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", eventType, payload)
		}
		flusher.Flush()
	}

	// Send initial job snapshot right away so newly connected or reconnecting UI clients sync immediately.
	// Snapshot frames intentionally omit SSE id so they never advance Last-Event-ID past events.jsonl timestamps.
	initPayload, _ := json.Marshal(job)
	writeSSEFrame("", "job.updated", initPayload)

	seenTraces := make(map[string]bool)
	if sinceNS > 0 {
		trials, tErr := s.store.ListTrialsByJob(r.Context(), jobID)
		if tErr == nil {
			var replay []domain.TraceEvent
			for _, tr := range trials {
				trPayload, _ := json.Marshal(tr)
				writeSSEFrame("", "trial.updated", trPayload)
				if s.artifacts == nil || tr.ActiveAttemptID == "" {
					continue
				}
				evs, rErr := s.artifacts.ReadAttemptEvents(jobID, tr.ActiveAttemptID, 0)
				if rErr != nil {
					continue
				}
				for _, ev := range evs {
					if ev.TS.UnixNano() < sinceNS {
						continue
					}
					if ev.AttemptID == "" {
						ev.AttemptID = tr.ActiveAttemptID
					}
					if ev.TrialID == "" {
						ev.TrialID = tr.ID
					}
					ev.Request = nil
					ev.Response = nil
					replay = append(replay, ev)
				}
			}
			sort.Slice(replay, func(i, j int) bool {
				if !replay[i].TS.Equal(replay[j].TS) {
					return replay[i].TS.Before(replay[j].TS)
				}
				if replay[i].AttemptID != replay[j].AttemptID {
					return replay[i].AttemptID < replay[j].AttemptID
				}
				return replay[i].Seq < replay[j].Seq
			})
			for _, ev := range replay {
				key := traceDedupeKey(ev.AttemptID, ev.TrialID, ev.Seq)
				if seenTraces[key] {
					continue
				}
				seenTraces[key] = true
				data, _ := json.Marshal(ev)
				writeSSEFrame(strconv.FormatInt(ev.TS.UnixNano(), 10), "trace.event", data)
			}
		}
	}

	keepAlive := time.NewTicker(15 * time.Second)
	defer keepAlive.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-keepAlive.C:
			fmt.Fprint(w, ": ping\n\n")
			flusher.Flush()
		case ev := <-ch:
			if ev.Type == "trace.event" {
				if key, ok := sseTraceEventKey(ev.Data); ok {
					if seenTraces[key] {
						continue
					}
					seenTraces[key] = true
				}
			}
			writeSSEFrame(ev.ID, ev.Type, ev.MarshalData())
		}
	}
}

func traceDedupeKey(attemptID, trialID string, seq int64) string {
	if attemptID != "" {
		return fmt.Sprintf("%s:%d", attemptID, seq)
	}
	return fmt.Sprintf("%s:%d", trialID, seq)
}

func sseTraceEventKey(data any) (string, bool) {
	switch v := data.(type) {
	case domain.TraceEvent:
		return traceDedupeKey(v.AttemptID, v.TrialID, v.Seq), true
	case *domain.TraceEvent:
		if v != nil {
			return traceDedupeKey(v.AttemptID, v.TrialID, v.Seq), true
		}
	}
	return "", false
}

func (s *Server) handleJobAblation(w http.ResponseWriter, r *http.Request) {
	jobID := r.PathValue("id")
	var rawGroupBy []string
	for _, raw := range r.URL.Query()["group_by"] {
		for _, part := range strings.Split(raw, ",") {
			if p := strings.TrimSpace(part); p != "" {
				rawGroupBy = append(rawGroupBy, p)
			}
		}
	}
	groupBy := dedupeTrimmedStrings(rawGroupBy)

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
	comparisons, _ := s.store.ListComparisonsByJob(r.Context(), jobID)
	report := analytics.ComputeAblation(job, trials, comparisons, groupBy)
	writeJSON(w, http.StatusOK, report)
}

func (s *Server) handleBenchmarkOracle(w http.ResponseWriter, r *http.Request) {
	if s.oracleRunner == nil {
		writeError(w, http.StatusNotImplemented, "oracle runner is not configured on this server")
		return
	}
	benchID := r.PathValue("id")
	asset, err := s.store.GetAsset(r.Context(), domain.AssetKindBenchmark, benchID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	taskDir := ""
	if asset != nil {
		taskDir = asset.SourcePath
	}
	if taskDir == "" {
		var body struct {
			TaskDir string `json:"task_dir"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err == nil && strings.TrimSpace(body.TaskDir) != "" {
			taskDir = strings.TrimSpace(body.TaskDir)
		}
	}
	if taskDir == "" {
		writeError(w, http.StatusNotFound, fmt.Sprintf("benchmark %q not found or missing source_path", benchID))
		return
	}

	result, err := s.oracleRunner(r.Context(), taskDir)
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) handleGetTrial(w http.ResponseWriter, r *http.Request) {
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
	writeJSON(w, http.StatusOK, trial)
}

func (s *Server) handleListTrialAttempts(w http.ResponseWriter, r *http.Request) {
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
	attempts, err := s.store.ListAttemptsByTrial(r.Context(), trialID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if attempts == nil {
		attempts = []domain.Attempt{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"trial_id":          trial.ID,
		"active_attempt_id": trial.ActiveAttemptID,
		"items":             attempts,
		"attempts":          attempts,
	})
}

func (s *Server) resolveTrialAttemptID(ctx context.Context, trial *domain.Trial, rawAttemptID string) (string, int, string) {
	attemptID := strings.TrimSpace(rawAttemptID)
	if attemptID == "" {
		return trial.ActiveAttemptID, http.StatusOK, ""
	}
	att, err := s.store.GetAttempt(ctx, attemptID)
	if err != nil {
		return "", http.StatusInternalServerError, err.Error()
	}
	if att == nil || att.TrialID != trial.ID {
		return "", http.StatusNotFound, fmt.Sprintf("attempt %q not found for trial %q", attemptID, trial.ID)
	}
	return att.ID, http.StatusOK, ""
}

func (s *Server) handleGetTrialTraces(w http.ResponseWriter, r *http.Request) {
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

	attemptID, code, errMsg := s.resolveTrialAttemptID(r.Context(), trial, r.URL.Query().Get("attempt_id"))
	if code != http.StatusOK {
		writeError(w, code, errMsg)
		return
	}

	var afterSeq int64
	if rawAfter := strings.TrimSpace(r.URL.Query().Get("after_seq")); rawAfter != "" {
		if parsed, pErr := strconv.ParseInt(rawAfter, 10, 64); pErr == nil && parsed > 0 {
			afterSeq = parsed
		}
	}

	var events []domain.TraceEvent
	if s.artifacts != nil && attemptID != "" {
		events, err = s.artifacts.ReadAttemptEvents(trial.JobID, attemptID, afterSeq)
	} else if trial.ArtifactDir != "" {
		events, err = store.ReadAttemptEventsFromPath(filepath.Join(trial.ArtifactDir, "events.jsonl"), afterSeq)
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if events == nil {
		events = []domain.TraceEvent{}
	}

	// Optional stream filter (?stream=llm|tool|net)
	if streamFilter := strings.TrimSpace(r.URL.Query().Get("stream")); streamFilter != "" {
		filtered := make([]domain.TraceEvent, 0, len(events))
		for _, ev := range events {
			if ev.Stream == streamFilter {
				filtered = append(filtered, ev)
			}
		}
		events = filtered
	}

	// Fast WebUI default: omit full raw Request/Response blobs unless ?include_raw=true is requested.
	includeRaw := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("include_raw"))) == "true"
	expandRefs := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("expand_refs"))) == "true"
	if !includeRaw {
		for i := range events {
			events[i].Request = nil
			events[i].Response = nil
		}
	} else if expandRefs {
		// Reconstruct O(N) deduplicated llm request refs (system_ref_seq, tools_ref_seq, messages_prefix_ref) on demand.
		var llmIdx []int
		var llmRecs []gateway.TraceRecord
		for i, ev := range events {
			if ev.Stream == domain.StreamLLM && len(ev.Request) > 0 {
				llmIdx = append(llmIdx, i)
				llmRecs = append(llmRecs, gateway.TraceRecord{
					Seq:     ev.Seq,
					Request: ev.Request,
				})
			}
		}
		if len(llmRecs) > 0 {
			if expanded, err := gateway.ReconstructTraceRequests(llmRecs); err == nil {
				for j, idx := range llmIdx {
					events[idx].Request = expanded[j].Request
				}
			}
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"trial_id":   trial.ID,
		"job_id":     trial.JobID,
		"attempt_id": attemptID,
		"count":      len(events),
		"items":      events,
	})
}

func (s *Server) handleGetTrialATIF(w http.ResponseWriter, r *http.Request) {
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

	attemptID, code, errMsg := s.resolveTrialAttemptID(r.Context(), trial, r.URL.Query().Get("attempt_id"))
	if code != http.StatusOK {
		writeError(w, code, errMsg)
		return
	}
	var events []domain.TraceEvent
	if s.artifacts != nil && attemptID != "" {
		events, err = s.artifacts.ReadAttemptEvents(trial.JobID, attemptID, 0)
	} else if trial.ArtifactDir != "" {
		events, err = store.ReadAttemptEventsFromPath(filepath.Join(trial.ArtifactDir, "events.jsonl"), 0)
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	atif := store.ExportATIF(trial, events)
	w.Header().Set("Content-Disposition", fmt.Sprintf(`inline; filename="%s_trajectory.json"`, trial.ID))
	writeJSON(w, http.StatusOK, atif)
}

func (s *Server) handleStaticWeb(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/api/") {
		writeError(w, http.StatusNotFound, "api route not found")
		return
	}
	if s.webDistDir == "" {
		writeJSON(w, http.StatusOK, map[string]any{
			"service": "prismd",
			"version": s.version,
			"message": "PrismBench API server is running. Build web/dist or run Vite dev server on :5173.",
		})
		return
	}

	indexPath := filepath.Join(s.webDistDir, "index.html")
	if _, err := os.Stat(indexPath); err != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"service": "prismd",
			"version": s.version,
			"message": "PrismBench API server is running (web/dist not found).",
		})
		return
	}

	cleanPath := filepath.Clean(strings.TrimPrefix(r.URL.Path, "/"))
	candidate := filepath.Join(s.webDistDir, cleanPath)
	if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
		http.ServeFile(w, r, candidate)
		return
	}
	// SPA fallback
	http.ServeFile(w, r, indexPath)
}

// --- Request/Response Helpers ---

func parseExperimentInput(raw []byte, contentType string) (*domain.ExperimentSpec, string, bool, error) {
	ct := strings.ToLower(contentType)
	if strings.Contains(ct, "yaml") || strings.Contains(ct, "text/plain") {
		spec, err := compiler.ParseExperimentYAML(raw)
		return spec, string(raw), false, err
	}

	// JSON envelope: { "yaml": "...", "strict": false } or direct ExperimentSpec JSON
	var envelope struct {
		YAML   string                 `json:"yaml"`
		Spec   *domain.ExperimentSpec `json:"spec"`
		Strict bool                   `json:"strict"`
	}
	if err := json.Unmarshal(raw, &envelope); err == nil {
		if strings.TrimSpace(envelope.YAML) != "" {
			spec, err := compiler.ParseExperimentYAML([]byte(envelope.YAML))
			return spec, envelope.YAML, envelope.Strict, err
		}
		if envelope.Spec != nil {
			return envelope.Spec, "", envelope.Strict, nil
		}
	}

	// Fallback: try direct ExperimentSpec JSON, then raw YAML
	if spec, err := compiler.ParseExperimentJSON(raw); err == nil && spec.HasAxes() {
		return spec, "", envelope.Strict, nil
	}
	spec, err := compiler.ParseExperimentYAML(raw)
	return spec, string(raw), envelope.Strict, err
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"error": msg})
}

func containsStringFold(list []string, target string) bool {
	for _, s := range list {
		if strings.EqualFold(s, target) {
			return true
		}
	}
	return false
}
