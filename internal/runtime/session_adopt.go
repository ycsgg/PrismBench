package runtime

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/execution"
	"github.com/prismbench/prismbench/internal/runtime/benchdock"
)

// runAdopted reattaches to an already-running (or just-exited) Docker trial left alive
// across a zero-downtime prismd reload, without disturbing any running containers.
func (s *trialSession) runAdopted(ctx context.Context) (*execution.TrialRunResult, error) {
	if err := s.prepareAdoptedHandles(ctx); err != nil {
		return nil, err
	}

	// Inspect the existing harness container state BEFORE attaching docker wait.
	status, exitCode, exists, err := s.runner.docker.InspectContainerState(ctx, s.harnessName)
	if err != nil {
		return nil, fmt.Errorf("adopt inspect harness %q: %w", s.harnessName, err)
	}
	if !exists {
		return nil, fmt.Errorf("adopt harness %q: container no longer exists", s.harnessName)
	}

	// If the trial was paused via hot-freeze before reload, unpause it so it can continue.
	if status == "paused" {
		_ = s.unpauseContainers(s.runner.collectTrialFreezeContainers(ctx, s.trial.ID, s.createdContainers), 5*time.Second)
	}

	// Start live trace tailer on existing logs/ directory (catches up events written during reload).
	tailEmit := func(ev domain.TraceEvent) {
		if ev.Stream == domain.StreamLLM && s.firstLLMCh != nil {
			reqStart := ev.TS
			if ev.DurationMS > 0 && !reqStart.IsZero() {
				reqStart = reqStart.Add(-time.Duration(ev.DurationMS) * time.Millisecond)
			}
			select {
			case s.firstLLMCh <- reqStart:
			default:
			}
		}
		if s.emit != nil {
			s.emit(ev)
		}
	}
	s.tailer = newLiveTraceTailerWithOptions(s.logsDir, s.trial.ID, tailEmit, true)
	if s.trial != nil && s.trial.StartedAt != nil {
		// Billable wall clock already started prior to reload; arm timer immediately.
		s.firstLLMCh = nil
	}
	if s.ctrl != nil {
		s.ctrl.NotifyHarnessStarted()
	}

	if status == "exited" || status == "dead" {
		// Harness finished during the ~1s reload window: flow straight into grading & teardown!
		var activeDur time.Duration
		if s.trial != nil && s.trial.Runtime != nil && s.trial.Runtime.DetachedAt != "" {
			if detAt, perr := time.Parse(time.RFC3339Nano, s.trial.Runtime.DetachedAt); perr == nil {
				if gap := time.Since(detAt); gap > 0 {
					activeDur = gap
				}
			}
		}
		outcome := sessionWaitResult{
			exitCode:       exitCode,
			activeDuration: activeDur,
		}
		return s.collectGradeAndFinalize(ctx, outcome)
	}

	s.stopTailer = s.tailer.Start(ctx, 400*time.Millisecond)

	outcome := s.waitWithPreemption(ctx)
	return s.collectGradeAndFinalize(ctx, outcome)
}

func (s *trialSession) prepareAdoptedHandles(ctx context.Context) error {
	trialDir := s.trial.ArtifactDir
	if trialDir == "" && s.runner.artifacts != nil {
		trialDir = s.runner.artifacts.TrialDir(s.job.ID, s.trial.ID)
	}
	absTrialDir, err := filepath.Abs(trialDir)
	if err != nil {
		return fmt.Errorf("adopt resolve trial dir: %w", err)
	}
	s.absTrialDir = absTrialDir
	s.configsDir = filepath.Join(absTrialDir, "configs")
	s.logsDir = filepath.Join(absTrialDir, "logs")
	s.workspaceDir = filepath.Join(absTrialDir, "workspace")
	s.harnessStateDir = filepath.Join(absTrialDir, "harness-state")
	s.caDir = filepath.Join(absTrialDir, "ca")
	s.verifierDir = filepath.Join(absTrialDir, "verifier")

	// Resolve taskHandle & ensure cached ImageTag is populated (without re-seeding /workspace or rewriting configs)
	// so post-trial isolated grading (`tests/test.sh`) runs inside the real task image instead of DefaultFallbackImage.
	if s.runner.benchdock != nil && s.benchAsset != nil && s.benchAsset.SourcePath != "" {
		if th, resolveErr := s.runner.benchdock.ResolveTask(s.benchAsset.SourcePath); resolveErr == nil {
			if th.HasDockerfile {
				_, _ = s.runner.benchdock.EnsureImage(ctx, th)
			}
			s.taskHandle = th
			if th.BenchPodMode == benchdock.BenchPodModeInjectHarness && strings.TrimSpace(s.adapter.Spec.LayerImage) != "" {
				s.useModeB = true
				s.baseModeBImage = th.ImageTag
			}
		}
	}
	s.effectiveResources = resolveEffectiveResources(s.job, s.trial, s.taskHandle)

	// Compute remaining wall timeout after prior accumulated DurationMS.
	wallTimeoutSec := 0
	if s.trial != nil && s.trial.Budget.WallTimeoutSec > 0 {
		wallTimeoutSec = s.trial.Budget.WallTimeoutSec
	}
	if wallTimeoutSec > 0 {
		rem := time.Duration(wallTimeoutSec)*time.Second - time.Duration(s.trial.DurationMS)*time.Millisecond
		if rem < time.Second {
			rem = time.Second
		}
		s.wallTimeout = rem
	} else {
		s.wallTimeout = s.runner.defaultWallTimeout
	}

	// Reconstruct Docker cleanup handles for existing containers, networks, compose stack, and ToolDock.
	s.networkCreated = true
	if _, _, exists, _ := s.runner.docker.InspectContainerState(ctx, s.targetName); exists {
		s.createdContainers = append(s.createdContainers, s.targetName)
	}
	if _, _, exists, _ := s.runner.docker.InspectContainerState(ctx, s.gwName); exists {
		s.createdContainers = append(s.createdContainers, s.gwName)
	}
	if _, _, exists, _ := s.runner.docker.InspectContainerState(ctx, s.ndName); exists {
		s.netEnabled = true
		s.createdContainers = append(s.createdContainers, s.ndName)
	}
	s.createdContainers = append(s.createdContainers, s.harnessName)

	// Reconstruct composeStack if a rendered bench-compose.yaml exists for this trial.
	renderedCompose := filepath.Join(absTrialDir, "bench-compose.yaml")
	if _, statErr := os.Stat(renderedCompose); statErr == nil && s.taskHandle != nil && s.taskHandle.ComposeFile != "" {
		plan, planErr := benchdock.PrepareComposePlan(s.taskHandle, benchdock.ComposeOptions{
			ProjectName:     fmt.Sprintf("prism-%s-bench", s.slug),
			TrialDir:        absTrialDir,
			Labels:          s.labels,
			Resources:       s.effectiveResources,
			ReadyTimeoutSec: s.taskHandle.ReadyTimeoutSec,
		})
		if planErr == nil && plan != nil {
			s.composeStack = &benchdock.ComposeStack{
				ProjectName:    plan.ProjectName,
				RenderedPath:   renderedCompose,
				SidecarCount:   plan.SidecarCount,
				AllNetworks:    plan.AllNetworks,
				AgentNetworks:  plan.AgentNetworks,
				GraderNetworks: plan.GraderNetworks,
				TargetHosts:    plan.TargetHosts,
				MainEnv:        plan.MainEnv,
				MainMounts:     plan.MainMounts,
				MainAliases:    plan.MainAliases,
			}
		}
	}

	// Reconstruct ToolDock cleanup hook if a generated ToolDock compose file exists.
	tdCompose := filepath.Join(absTrialDir, "tooldock", "docker-compose.generated.yml")
	if _, statErr := os.Stat(tdCompose); statErr == nil {
		s.tdCleanup = func(cleanCtx context.Context) error {
			_ = s.runner.docker.ComposeDown(cleanCtx, tdCompose, true)
			_, _ = s.runner.docker.ReapManaged(cleanCtx, map[string]string{
				"prismbench.trial": s.trial.ID,
			})
			return nil
		}
	}

	return nil
}
