package runtime

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/gateway"
	"github.com/prismbench/prismbench/internal/runtime/benchdock"
	"github.com/prismbench/prismbench/internal/runtime/harness"
	"github.com/prismbench/prismbench/internal/shim"
	"gopkg.in/yaml.v3"
)

// runDirectLLM executes a No Harness (Direct LLM) attempt via an ephemeral in-process
// Model Gateway server—zero Docker containers, networks, ToolDock, MCP, or NetDock
// are created during inference. Objective tasks with tests/test.sh still use the
// isolated Docker Grader (--network none) to safely execute untrusted code outputs.
func (s *trialSession) runDirectLLM(ctx context.Context) (shim.AttemptStatus, error) {
	if err := s.checkPreLaunchControl(ctx); err != nil {
		return s.handleSetupError(err)
	}

	// 1. Prepare attempt directories on host.
	attemptDir := s.spec.AttemptDir
	if attemptDir == "" && s.trial != nil {
		attemptDir = s.trial.ArtifactDir
	}
	if attemptDir == "" && s.runner.runsDir != "" {
		attemptDir = filepath.Join(s.runner.runsDir, s.job.ID, "attempts", s.attemptID)
	}
	absAttemptDir, err := filepath.Abs(attemptDir)
	if err != nil {
		return s.failSetup(fmt.Errorf("resolve attempt dir: %w", err))
	}
	s.absAttemptDir = absAttemptDir
	s.configsDir = filepath.Join(absAttemptDir, "configs")
	s.logsDir = filepath.Join(absAttemptDir, "logs")
	s.rawLogsDir = filepath.Join(absAttemptDir, "raw", fmt.Sprintf("slice_%d", s.sliceNo))
	s.workspaceDir = filepath.Join(absAttemptDir, "workspace")
	if s.spec.WorkspaceDir != "" {
		s.workspaceDir = s.spec.WorkspaceDir
	}
	s.verifierDir = filepath.Join(absAttemptDir, "verifier")
	_ = os.RemoveAll(s.rawLogsDir)
	for _, d := range []string{s.configsDir, s.logsDir, s.rawLogsDir, s.workspaceDir, s.verifierDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return s.failSetup(fmt.Errorf("mkdir %s: %w", d, err))
		}
	}

	// 2. Load benchmark Harbor task metadata & enforce opt-in guard defensively.
	if s.benchAsset != nil && strings.TrimSpace(s.benchAsset.SourcePath) != "" {
		th, err := s.runner.benchdock.ResolveTask(s.benchAsset.SourcePath)
		if err != nil {
			return s.failSetup(fmt.Errorf("load benchmark task: %w", err))
		}
		if !th.SupportsNoHarness {
			return s.failSetup(fmt.Errorf("benchmark %q does not support no-harness mode ([runtime] supports_no_harness = true required)", s.benchAsset.ID))
		}
		if reqContainer, reason := domain.BenchmarkContainerRuntimeRequirement(s.benchAsset); reqContainer {
			return s.failSetup(fmt.Errorf("benchmark %q requires container runtime (%s) and cannot run in no-harness mode", s.benchAsset.ID, reason))
		}
		s.taskHandle = th
		s.effectiveResources = resolveEffectiveResources(s.job, s.trial, th)
	} else if s.benchAsset != nil && !domain.BenchmarkSupportsNoHarness(s.benchAsset) {
		return s.failSetup(fmt.Errorf("benchmark %q does not support no-harness mode ([runtime] supports_no_harness = true required)", s.benchAsset.ID))
	}

	// 3. Build in-process Model Gateway config (preserving localhost upstream URLs and full PromptRewrite).
	gwCfg, _, err := BuildMultiSlotGatewayConfigWithOpts(
		s.job,
		s.trial,
		s.slotModels,
		s.slotModelIDs,
		s.promptAssets,
		"offline",
		false, // in-process on host: do NOT rewrite 127.0.0.1 -> host.docker.internal
	)
	if err != nil {
		return s.failSetup(fmt.Errorf("build direct-llm gateway config: %w", err))
	}
	gwCfg.TracePath = filepath.Join(s.rawLogsDir, "llm_trace.jsonl")
	gwCfg.TraceDir = s.rawLogsDir
	if s.runner.coordinatorURL != "" {
		gwCfg.CoordinatorURL = s.runner.coordinatorURL
	}
	auxDisabled := false
	gwCfg.PromptRewrite.AuxiliaryFilter.Enabled = &auxDisabled

	gwBytes, err := yaml.Marshal(gwCfg)
	if err != nil {
		return s.failSetup(fmt.Errorf("marshal gateway config: %w", err))
	}
	_ = os.WriteFile(filepath.Join(s.configsDir, "gateway.yaml"), gwBytes, 0o600)

	// 4. Start ephemeral in-process Model Gateway HTTP server on loopback.
	gwSrv, err := gateway.NewServer(gwCfg)
	if err != nil {
		return s.failSetup(fmt.Errorf("start in-process model gateway: %w", err))
	}
	defer func() { _ = gwSrv.Close() }()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return s.failSetup(fmt.Errorf("listen ephemeral direct-llm gateway: %w", err))
	}
	httpSrv := &http.Server{Handler: gwSrv}
	go func() { _ = httpSrv.Serve(ln) }()
	defer func() {
		shutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shutCtx)
	}()

	// Ingest raw llm_trace.jsonl into flat events.jsonl in real time.
	if s.events != nil {
		s.events.ResetSliceSeqMap()
	}
	s.ingester = newSliceTraceIngester(s.rawLogsDir, s.trial.ID, s.events, func(_ domain.TraceEvent) {
		s.emitLiveMetrics()
	})
	s.stopIngester = s.ingester.Start(ctx, 200*time.Millisecond)

	// 5. Assemble prompt messages (base system + text ContextDock + instruction + optional include_files).
	systemText, userText, err := s.buildDirectLLMMessages()
	if err != nil {
		return s.failSetup(err)
	}

	wallTimeout := s.runner.defaultWallTimeout
	if s.trial.Budget.WallTimeoutSec > 0 {
		wallTimeout = time.Duration(s.trial.Budget.WallTimeoutSec) * time.Second
	} else if s.job != nil && s.job.Manifest != nil && s.job.Manifest.Budget.WallTimeoutSec == 0 && s.trial.Budget.WallTimeoutSec == 0 {
		wallTimeout = 0
	}
	s.wallTimeout = wallTimeout

	var reqCtx context.Context
	var reqCancel context.CancelFunc
	if wallTimeout > 0 {
		reqCtx, reqCancel = context.WithTimeout(ctx, wallTimeout)
	} else {
		reqCtx, reqCancel = context.WithCancel(ctx)
	}
	defer reqCancel()

	// Watch unidirectional ControlWatcher for ModeCancel during inference via broadcast Done().
	cancelWatchDone := make(chan struct{})
	go func() {
		defer close(cancelWatchDone)
		if s.ctrl == nil {
			return
		}
		select {
		case <-s.ctrl.Done():
			reqCancel()
		case <-reqCtx.Done():
		}
	}()

	// Open execution slice & mark running.
	s.openSlice(time.Now().UTC())

	// 6. Execute single-shot streaming completion through the in-process Model Gateway.
	modelAlias := "slot/primary"
	if _, ok := gwCfg.Routes[modelAlias]; !ok {
		modelAlias = strings.TrimSpace(s.trial.Axes[domain.AssetKindModel])
	}
	var nhCfg benchdock.NoHarnessConfig
	if s.taskHandle != nil {
		nhCfg = s.taskHandle.NoHarness
	}
	paramOverrides, err := resolveDirectLLMParamOverrides(s.adapter, extractTrialHarnessParams(s.job, s.trial))
	if err != nil {
		reqCancel()
		<-cancelWatchDone
		s.closeSlice(time.Now().UTC(), "", "")
		return s.failSetup(fmt.Errorf("resolve direct-llm harness params: %w", err))
	}
	contentText, reasoningText, callErr := invokeDirectLLMStream(
		reqCtx,
		"http://"+ln.Addr().String()+"/v1/chat/completions",
		modelAlias,
		systemText,
		userText,
		nhCfg,
		paramOverrides,
	)
	timedOut := reqCtx.Err() == context.DeadlineExceeded
	reqCancel()
	<-cancelWatchDone
	s.closeSlice(time.Now().UTC(), "", "")

	// Ordered teardown barrier: quiesce HTTP -> close gateway -> stop & flush ingester -> prune raw dir.
	shutCtx, shutCancel := context.WithTimeout(context.Background(), 5*time.Second)
	_ = httpSrv.Shutdown(shutCtx)
	shutCancel()
	_ = gwSrv.Close()
	if s.stopIngester != nil {
		s.stopIngester()
		s.stopIngester = nil
	}
	if s.ingester != nil {
		_ = s.ingester.FlushFinal()
	}
	s.cleanupRawLogsDir()

	var allEvents []domain.TraceEvent
	if s.events != nil {
		allEvents, _ = s.events.ReadAllEvents()
	}

	if ctx.Err() != nil || (s.ctrl != nil && s.ctrl.Mode() == shim.ModeCancel) {
		now := time.Now().UTC()
		st := s.buildStatus(domain.AttemptStateCancelled, func(out *shim.AttemptStatus) {
			out.TerminationReason = domain.TerminationCancelled
			out.FinishedAt = &now
		})
		s.pruneIfTerminal()
		s.emitStatus(st)
		return st, nil
	}

	budgetTripped := hasBudgetTrippedEvent(allEvents)

	// 7. Persist raw response, extract deliverables into workspaceDir, and collect deliverables.
	if strings.TrimSpace(contentText) != "" {
		_ = os.WriteFile(filepath.Join(s.logsDir, "harness.log"), []byte(contentText), 0o644)
	}
	if strings.TrimSpace(reasoningText) != "" {
		_ = os.WriteFile(filepath.Join(s.logsDir, "reasoning.txt"), []byte(reasoningText), 0o644)
	}
	if callErr == nil || strings.TrimSpace(contentText) != "" {
		defaultOutPath := resolveDirectLLMOutputPath(nhCfg, s.benchAsset)
		if matErr := materializeDirectLLMOutput(s.workspaceDir, contentText, nhCfg.OutputMode, defaultOutPath, nhCfg.CodeLang); matErr != nil {
			return s.failSetup(fmt.Errorf("materialize direct-llm output: %w", matErr))
		}
	}
	deliverables, _ := CollectDeliverables(s.absAttemptDir, s.workspaceDir, s.logsDir, s.job.ID, s.trial.ID, s.benchAsset)
	for i := range deliverables {
		deliverables[i].AttemptID = s.attemptID
	}

	if timedOut {
		now := time.Now().UTC()
		st := s.buildStatus(domain.AttemptStateCompleted, func(out *shim.AttemptStatus) {
			out.TerminationReason = domain.TerminationWallTimeout
			out.Deliverables = deliverables
			out.Reward = &domain.Reward{
				Passed:         false,
				Score:          0.0,
				Status:         "timeout",
				VerifierOutput: fmt.Sprintf("direct LLM request exceeded wall_timeout (%s)", wallTimeout),
				GradedAt:       now,
				Extra:          map[string]any{"mode": "direct_llm", "timed_out": true},
			}
			out.FinishedAt = &now
		})
		s.pruneIfTerminal()
		s.emitStatus(st)
		return st, nil
	}
	if budgetTripped {
		now := time.Now().UTC()
		st := s.buildStatus(domain.AttemptStateCompleted, func(out *shim.AttemptStatus) {
			out.TerminationReason = domain.TerminationBudgetTripped
			out.Deliverables = deliverables
			out.Reward = &domain.Reward{
				Passed:         false,
				Score:          0.0,
				Status:         "fail",
				VerifierOutput: "direct LLM request stopped by gateway budget policy",
				GradedAt:       now,
				Extra:          map[string]any{"mode": "direct_llm", "budget_tripped": true},
			}
			out.FinishedAt = &now
		})
		s.pruneIfTerminal()
		s.emitStatus(st)
		return st, nil
	}
	if callErr != nil {
		now := time.Now().UTC()
		st := s.buildStatus(domain.AttemptStateFailed, func(out *shim.AttemptStatus) {
			out.TerminationReason = domain.TerminationHarnessCrash
			out.Error = callErr.Error()
			out.Deliverables = deliverables
			out.FinishedAt = &now
		})
		s.pruneIfTerminal()
		s.emitStatus(st)
		return st, nil
	}

	// 8. Grading: objective benchmarks run isolated Docker grader (--network none) honoring ModeCancel;
	// subjective benchmarks complete immediately with zero Docker containers.
	if s.taskHandle != nil && s.taskHandle.HasTestsScript {
		s.emitStatus(s.buildStatus(domain.AttemptStateGrading, func(out *shim.AttemptStatus) {
			out.Deliverables = deliverables
		}))

		var evalSpec *domain.EvaluationSpec
		if s.taskHandle.Task != nil {
			evalSpec = s.taskHandle.Task.EvaluationSpec()
		}
		if evalSpec == nil {
			evalSpec = domain.BenchmarkEvaluationSpec(s.benchAsset)
		}
		gradeOpts := benchdock.GradeOptions{
			JobID:        s.job.ID,
			TrialID:      s.trial.ID,
			AttemptID:    s.attemptID,
			NetworkName:  "", // isolated --network none
			WorkspaceDir: s.workspaceDir,
			VerifierDir:  s.verifierDir,
			Labels:       s.labels,
			Resources:    s.effectiveResources,
			EvalSpec:     evalSpec,
			ActiveSlices: s.toTimeIntervals(),
		}

		gradeCtx, gradeCancel := context.WithCancel(ctx)
		gWatchDone := make(chan struct{})
		go func() {
			defer close(gWatchDone)
			if s.ctrl == nil {
				return
			}
			select {
			case <-s.ctrl.Done():
				gradeCancel()
			case <-gradeCtx.Done():
			}
		}()

		reward, gradeErr := s.runner.benchdock.Grade(gradeCtx, s.taskHandle, gradeOpts)
		gradeCancel()
		<-gWatchDone

		if (s.ctrl != nil && s.ctrl.Mode() == shim.ModeCancel) || (errors.Is(gradeErr, context.Canceled) && ctx.Err() != nil) {
			now := time.Now().UTC()
			st := s.buildStatus(domain.AttemptStateCancelled, func(out *shim.AttemptStatus) {
				out.TerminationReason = domain.TerminationCancelled
				out.Deliverables = deliverables
				out.FinishedAt = &now
			})
			s.pruneIfTerminal()
			s.emitStatus(st)
			return st, nil
		}
		if gradeErr != nil {
			now := time.Now().UTC()
			st := s.buildStatus(domain.AttemptStateFailed, func(out *shim.AttemptStatus) {
				out.TerminationReason = domain.TerminationGraderError
				out.Error = fmt.Sprintf("isolated grader error: %v", gradeErr)
				out.Deliverables = deliverables
				out.FinishedAt = &now
			})
			s.pruneIfTerminal()
			s.emitStatus(st)
			return st, nil
		}
		if reward.Extra == nil {
			reward.Extra = map[string]any{}
		}
		reward.Extra["mode"] = "direct_llm"
		now := time.Now().UTC()
		st := s.buildStatus(domain.AttemptStateCompleted, func(out *shim.AttemptStatus) {
			out.TerminationReason = domain.TerminationNormal
			out.Reward = reward
			out.Deliverables = deliverables
			out.FinishedAt = &now
		})
		s.pruneIfTerminal()
		s.emitStatus(st)
		return st, nil
	}

	now := time.Now().UTC()
	st := s.buildStatus(domain.AttemptStateCompleted, func(out *shim.AttemptStatus) {
		out.TerminationReason = domain.TerminationNormal
		out.Deliverables = deliverables
		out.Reward = &domain.Reward{
			Passed:         false,
			Score:          0.0,
			Status:         "pending_evaluation",
			VerifierOutput: "direct LLM output collected for Blind Arena or human/LLM observation",
			GradedAt:       now,
			Extra: map[string]any{
				"mode":       "direct_llm",
				"subjective": true,
			},
		}
		out.FinishedAt = &now
	})
	s.pruneIfTerminal()
	s.emitStatus(st)
	return st, nil
}

func (s *trialSession) buildDirectLLMMessages() (string, string, error) {
	var sysParts []string
	if s.taskHandle != nil && strings.TrimSpace(s.taskHandle.NoHarness.SystemPrompt) != "" {
		sysParts = append(sysParts, strings.TrimSpace(s.taskHandle.NoHarness.SystemPrompt))
	}
	for _, ca := range s.contextAssets {
		if ca == nil || ca.Spec == nil {
			continue
		}
		if inst := strings.TrimSpace(getString(ca.Spec, "instructions")); inst != "" {
			sysParts = append(sysParts, inst)
		}
		if inst := strings.TrimSpace(getString(ca.Spec, "instruction_append")); inst != "" {
			sysParts = append(sysParts, inst)
		}
		inlineFiles := extractDirectContextFiles(ca.Spec)
		if len(inlineFiles) > 0 {
			keys := make([]string, 0, len(inlineFiles))
			for k := range inlineFiles {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				body := strings.TrimSpace(inlineFiles[k])
				if body == "" {
					continue
				}
				sysParts = append(sysParts, fmt.Sprintf("### Reference: %s\n%s", k, body))
			}
		}
	}

	instruction := ""
	if s.taskHandle != nil && s.taskHandle.Task != nil {
		instruction = strings.TrimSpace(s.taskHandle.Task.Instruction)
	}
	if instruction == "" && s.benchAsset != nil && s.benchAsset.Spec != nil {
		instruction = strings.TrimSpace(getString(s.benchAsset.Spec, "instruction"))
	}
	if instruction == "" {
		return "", "", fmt.Errorf("benchmark %q has empty instruction.md", s.trial.Axes[domain.AssetKindBenchmark])
	}

	var userParts []string
	userParts = append(userParts, instruction)

	if s.taskHandle != nil && len(s.taskHandle.NoHarness.IncludeFiles) > 0 {
		for _, rawRel := range s.taskHandle.NoHarness.IncludeFiles {
			rel := cleanRelDeliverablePath(rawRel)
			if rel == "" {
				continue
			}
			candidates := []string{
				filepath.Join(s.taskHandle.TaskDir, "environment", "workspace", filepath.FromSlash(rel)),
				filepath.Join(s.taskHandle.TaskDir, "environment", filepath.FromSlash(rel)),
				filepath.Join(s.taskHandle.TaskDir, filepath.FromSlash(rel)),
			}
			var data []byte
			var readErr error
			for _, p := range candidates {
				data, readErr = os.ReadFile(p)
				if readErr == nil {
					break
				}
			}
			if readErr != nil {
				return "", "", fmt.Errorf("read no_harness.include_files %q: %w", rel, readErr)
			}
			userParts = append(userParts, fmt.Sprintf("### File: %s\n```\n%s\n```", rel, strings.TrimRight(string(data), "\n")))
		}
	}

	return strings.Join(sysParts, "\n\n"), strings.Join(userParts, "\n\n"), nil
}

func extractDirectContextFiles(spec map[string]any) map[string]string {
	out := map[string]string{}
	addMap := func(raw any) {
		switch m := raw.(type) {
		case map[string]any:
			for k, v := range m {
				if s, ok := v.(string); ok {
					out[k] = s
				}
			}
		case map[string]string:
			for k, v := range m {
				out[k] = v
			}
		}
	}
	if corpus, ok := asMap(spec["corpus"]); ok {
		addMap(corpus["files"])
	}
	addMap(spec["files"])
	return out
}

type directLLMParamOverrides struct {
	Temperature     *float64
	MaxTokens       int
	ReasoningEffort string
}

func resolveDirectLLMParamOverrides(adapter *harness.Adapter, rawParams map[string]any) (directLLMParamOverrides, error) {
	var out directLLMParamOverrides
	var spec *harness.AdapterSpec
	if adapter != nil {
		spec = &adapter.Spec
	}
	projected, err := harness.ResolveAndProjectParams(spec, rawParams)
	if err != nil {
		return out, err
	}
	if rawTemp, ok := projected.Resolved["temperature"]; ok && rawTemp != nil {
		switch v := rawTemp.(type) {
		case string:
			trimmed := strings.TrimSpace(v)
			if trimmed != "" {
				f, parseErr := strconv.ParseFloat(trimmed, 64)
				if parseErr != nil {
					return out, fmt.Errorf("invalid temperature %q: %w", trimmed, parseErr)
				}
				out.Temperature = &f
			}
		case float64:
			f := v
			out.Temperature = &f
		case int:
			f := float64(v)
			out.Temperature = &f
		}
	}
	if rawMax, ok := projected.Resolved["max_tokens"]; ok && rawMax != nil {
		switch v := rawMax.(type) {
		case int:
			if v > 0 {
				out.MaxTokens = v
			}
		case int64:
			if v > 0 {
				out.MaxTokens = int(v)
			}
		case float64:
			if v > 0 {
				out.MaxTokens = int(v)
			}
		}
	}
	if rawEffort, ok := projected.Resolved["reasoning_effort"]; ok && rawEffort != nil {
		if s, ok := rawEffort.(string); ok {
			if trimmed := strings.TrimSpace(s); trimmed != "" {
				out.ReasoningEffort = trimmed
			}
		}
	}
	return out, nil
}

func invokeDirectLLMStream(
	ctx context.Context,
	endpointURL string,
	model string,
	systemText string,
	userText string,
	nhCfg benchdock.NoHarnessConfig,
	paramOverrides directLLMParamOverrides,
) (string, string, error) {
	messages := make([]map[string]any, 0, 2)
	if strings.TrimSpace(systemText) != "" {
		messages = append(messages, map[string]any{"role": "system", "content": systemText})
	}
	messages = append(messages, map[string]any{"role": "user", "content": userText})

	payload := map[string]any{
		"model":          model,
		"messages":       messages,
		"stream":         true,
		"stream_options": map[string]any{"include_usage": true},
	}
	if nhCfg.Temperature != nil {
		payload["temperature"] = *nhCfg.Temperature
	}
	if nhCfg.MaxOutputTokens > 0 {
		payload["max_tokens"] = nhCfg.MaxOutputTokens
	}
	if paramOverrides.Temperature != nil {
		payload["temperature"] = *paramOverrides.Temperature
	}
	if paramOverrides.MaxTokens > 0 {
		payload["max_tokens"] = paramOverrides.MaxTokens
	}
	if paramOverrides.ReasoningEffort != "" {
		payload["reasoning_effort"] = paramOverrides.ReasoningEffort
	}

	rawBody, err := json.Marshal(payload)
	if err != nil {
		return "", "", fmt.Errorf("marshal direct-llm request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpointURL, bytes.NewReader(rawBody))
	if err != nil {
		return "", "", fmt.Errorf("build direct-llm request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer prism-direct-llm")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", "", fmt.Errorf("direct-llm request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		msg := strings.TrimSpace(string(errBody))
		if msg == "" {
			msg = resp.Status
		}
		return "", "", fmt.Errorf("direct-llm upstream HTTP %d: %s", resp.StatusCode, msg)
	}

	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if strings.Contains(ct, "application/json") {
		rawResp, err := io.ReadAll(resp.Body)
		if err != nil {
			return "", "", fmt.Errorf("read direct-llm json response: %w", err)
		}
		return parseDirectJSONResponse(rawResp)
	}

	var contentBuf strings.Builder
	var reasoningBuf strings.Builder
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "" || data == "[DONE]" {
			continue
		}
		var chunk struct {
			Choices []struct {
				Delta struct {
					Content          string `json:"content"`
					ReasoningContent string `json:"reasoning_content"`
					Reasoning        string `json:"reasoning"`
				} `json:"delta"`
			} `json:"choices"`
			Error *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			continue
		}
		if chunk.Error != nil && strings.TrimSpace(chunk.Error.Message) != "" {
			return contentBuf.String(), reasoningBuf.String(), errors.New(strings.TrimSpace(chunk.Error.Message))
		}
		for _, ch := range chunk.Choices {
			if ch.Delta.Content != "" {
				contentBuf.WriteString(ch.Delta.Content)
			}
			if ch.Delta.ReasoningContent != "" {
				reasoningBuf.WriteString(ch.Delta.ReasoningContent)
			} else if ch.Delta.Reasoning != "" {
				reasoningBuf.WriteString(ch.Delta.Reasoning)
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return contentBuf.String(), reasoningBuf.String(), fmt.Errorf("read direct-llm stream: %w", err)
	}
	return contentBuf.String(), reasoningBuf.String(), nil
}

func parseDirectJSONResponse(raw []byte) (string, string, error) {
	var parsed struct {
		Choices []struct {
			Message struct {
				Content          string `json:"content"`
				ReasoningContent string `json:"reasoning_content"`
				Reasoning        string `json:"reasoning"`
			} `json:"message"`
		} `json:"choices"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return "", "", fmt.Errorf("decode direct-llm response: %w", err)
	}
	if parsed.Error != nil && strings.TrimSpace(parsed.Error.Message) != "" {
		return "", "", errors.New(strings.TrimSpace(parsed.Error.Message))
	}
	if len(parsed.Choices) == 0 {
		return "", "", errors.New("direct-llm response returned 0 choices")
	}
	m := parsed.Choices[0].Message
	reasoning := m.ReasoningContent
	if reasoning == "" {
		reasoning = m.Reasoning
	}
	return m.Content, reasoning, nil
}

func resolveDirectLLMOutputPath(nhCfg benchdock.NoHarnessConfig, benchAsset *domain.Asset) string {
	if p := cleanRelDeliverablePath(nhCfg.OutputPath); p != "" {
		return p
	}
	specs := extractDeliverableSpecs(benchAsset)
	for _, sp := range specs {
		if p := cleanRelDeliverablePath(sp.Path); p != "" {
			return p
		}
	}
	return "output.md"
}

var (
	reFencedBlock   = regexp.MustCompile("(?s)```([^\\n`]*)\\n(.*?)```")
	reFileMarkerHdr = regexp.MustCompile(`(?m)^===\s*FILE:\s*([^\n=]+?)\s*===\s*$`)
)

func materializeDirectLLMOutput(workspaceDir, content, outputMode, outputPath, codeLang string) error {
	mode := strings.ToLower(strings.TrimSpace(outputMode))
	if mode == "" {
		mode = "raw"
	}
	targetRel := cleanRelDeliverablePath(outputPath)
	if targetRel == "" {
		targetRel = "output.md"
	}

	writeSafe := func(rel, body string) error {
		cleaned := cleanRelDeliverablePath(rel)
		if cleaned == "" {
			return fmt.Errorf("invalid output path %q", rel)
		}
		dst := filepath.Join(workspaceDir, filepath.FromSlash(cleaned))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		return os.WriteFile(dst, []byte(body), 0o644)
	}

	switch mode {
	case "code_block":
		extracted := extractFencedCodeBlock(content, codeLang)
		return writeSafe(targetRel, extracted)
	case "multi_file":
		files := extractMultiFiles(content)
		if len(files) == 0 {
			return writeSafe(targetRel, content)
		}
		for rel, body := range files {
			if err := writeSafe(rel, body); err != nil {
				return err
			}
		}
		return nil
	default:
		return writeSafe(targetRel, content)
	}
}

func extractFencedCodeBlock(content, preferredLang string) string {
	matches := reFencedBlock.FindAllStringSubmatch(content, -1)
	if len(matches) == 0 {
		return content
	}
	pref := strings.ToLower(strings.TrimSpace(preferredLang))
	if pref != "" {
		for i := len(matches) - 1; i >= 0; i-- {
			info := strings.ToLower(strings.TrimSpace(matches[i][1]))
			fields := strings.Fields(info)
			lang := ""
			if len(fields) > 0 {
				lang = strings.SplitN(fields[0], ":", 2)[0]
			}
			if lang == pref {
				return matches[i][2]
			}
		}
	}
	best := matches[0][2]
	for _, m := range matches[1:] {
		if len(m[2]) >= len(best) {
			best = m[2]
		}
	}
	return best
}

func extractMultiFiles(content string) map[string]string {
	out := map[string]string{}

	for _, m := range reFencedBlock.FindAllStringSubmatch(content, -1) {
		info := strings.TrimSpace(m[1])
		if idx := strings.Index(info, ":"); idx >= 0 {
			rel := cleanRelDeliverablePath(strings.TrimSpace(info[idx+1:]))
			if rel != "" {
				out[rel] = m[2]
			}
		}
	}
	if len(out) > 0 {
		return out
	}

	locs := reFileMarkerHdr.FindAllStringSubmatchIndex(content, -1)
	for i, loc := range locs {
		rel := cleanRelDeliverablePath(strings.TrimSpace(content[loc[2]:loc[3]]))
		if rel == "" {
			continue
		}
		start := loc[1]
		end := len(content)
		if i+1 < len(locs) {
			end = locs[i+1][0]
		}
		body := strings.TrimLeft(content[start:end], "\r\n")
		if trimmed := strings.TrimSpace(body); strings.HasPrefix(trimmed, "```") {
			if m := reFencedBlock.FindStringSubmatch(trimmed); len(m) > 2 {
				body = m[2]
			}
		}
		out[rel] = body
	}
	return out
}
