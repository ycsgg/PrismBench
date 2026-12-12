package runtime

import (
	"errors"
	"strings"
	"testing"

	"github.com/prismbench/prismbench/internal/domain"
)

func TestClassifyOutcomeStateMachine(t *testing.T) {
	graderBoom := errors.New("docker run verifier exited 125")
	waitBoom := errors.New("container wait lost connection")

	tests := []struct {
		name           string
		outcome        sessionWaitResult
		events         []domain.TraceEvent
		reward         *domain.Reward
		gradeErr       error
		wantReason     string
		wantErr        bool
		wantErrContain string
		wantErrExclude string
	}{
		{
			name:       "exit 0 passed -> normal",
			outcome:    sessionWaitResult{exitCode: 0},
			reward:     &domain.Reward{Passed: true, Score: 1.0, Status: "pass"},
			wantReason: domain.TerminationNormal,
			wantErr:    false,
		},
		{
			name:       "exit 0 failed -> normal completed fail",
			outcome:    sessionWaitResult{exitCode: 0},
			reward:     &domain.Reward{Passed: false, Score: 0.0, Status: "fail"},
			wantReason: domain.TerminationNormal,
			wantErr:    false,
		},
		{
			name:       "wall timeout with exit 137 -> wall_timeout completed",
			outcome:    sessionWaitResult{exitCode: 137, timedOut: true, waitErr: waitBoom},
			reward:     &domain.Reward{Passed: false, Score: 0.0, Status: "fail"},
			wantReason: domain.TerminationWallTimeout,
			wantErr:    false,
		},
		{
			name:    "budget tripped with non-zero harness exit -> budget_tripped completed",
			outcome: sessionWaitResult{exitCode: 1},
			events: []domain.TraceEvent{
				{Stream: domain.StreamLLM, Turn: 1},
				{Stream: domain.StreamLLM, Turn: 2, BudgetTripped: "max_turns", Error: "budget exceeded"},
			},
			reward:     &domain.Reward{Passed: false, Score: 0.0, Status: "fail"},
			wantReason: domain.TerminationBudgetTripped,
			wantErr:    false,
		},
		{
			name:    "budget tripped earlier before tool event -> budget_tripped completed",
			outcome: sessionWaitResult{exitCode: 1},
			events: []domain.TraceEvent{
				{Stream: domain.StreamLLM, Turn: 1, BudgetTripped: "max_cost"},
				{Stream: domain.StreamTool, Cmd: "ls"},
			},
			reward:     &domain.Reward{Passed: false, Score: 0.0, Status: "fail"},
			wantReason: domain.TerminationBudgetTripped,
			wantErr:    false,
		},
		{
			name:    "harness crash exit 1 with final LLM error -> harness_crash failed with context",
			outcome: sessionWaitResult{exitCode: 1},
			events: []domain.TraceEvent{
				{Stream: domain.StreamLLM, Turn: 1},
				{Stream: domain.StreamTool, Cmd: "curl"},
				{Stream: domain.StreamLLM, Turn: 2, Error: "upstream connection lost mid-reply: unexpected EOF"},
			},
			reward:         &domain.Reward{Passed: false, Score: 0.0, Status: "fail"},
			wantReason:     domain.TerminationHarnessCrash,
			wantErr:        true,
			wantErrContain: "harness exited with code 1 (last LLM error: upstream connection lost mid-reply: unexpected EOF)",
		},
		{
			name:    "harness crash exit 143 after earlier recovered LLM error -> does not misreport stale error",
			outcome: sessionWaitResult{exitCode: 143},
			events: []domain.TraceEvent{
				{Stream: domain.StreamLLM, Turn: 1, Error: "transient 502 bad gateway"},
				{Stream: domain.StreamLLM, Turn: 2},
				{Stream: domain.StreamTool, Cmd: "python3"},
			},
			reward:         &domain.Reward{Passed: false, Score: 0.0, Status: "fail"},
			wantReason:     domain.TerminationHarnessCrash,
			wantErr:        true,
			wantErrContain: "harness exited with code 143",
			wantErrExclude: "transient 502",
		},
		{
			name:       "non-zero exit when isolated grader passed -> preserves pass as normal",
			outcome:    sessionWaitResult{exitCode: 1},
			events:     []domain.TraceEvent{{Stream: domain.StreamLLM, Turn: 1, Error: "teardown warning"}},
			reward:     &domain.Reward{Passed: true, Score: 1.0, Status: "pass"},
			wantReason: domain.TerminationNormal,
			wantErr:    false,
		},
		{
			name:       "waitErr when isolated grader passed -> preserves pass as normal",
			outcome:    sessionWaitResult{exitCode: -1, waitErr: waitBoom},
			reward:     &domain.Reward{Passed: true, Score: 1.0, Status: "pass"},
			wantReason: domain.TerminationNormal,
			wantErr:    false,
		},
		{
			name:       "non-zero exit when non-binary grader evaluated -> normal",
			outcome:    sessionWaitResult{exitCode: 1},
			reward:     &domain.Reward{Passed: false, Score: 2.41, Status: "evaluated"},
			wantReason: domain.TerminationNormal,
			wantErr:    false,
		},
		{
			name:       "waitErr when non-binary grader evaluated -> normal",
			outcome:    sessionWaitResult{exitCode: -1, waitErr: waitBoom},
			reward:     &domain.Reward{Passed: false, Score: 2.41, Status: "evaluated"},
			wantReason: domain.TerminationNormal,
			wantErr:    false,
		},
		{
			name:           "waitErr when non-passing -> harness_crash",
			outcome:        sessionWaitResult{exitCode: -1, waitErr: waitBoom},
			reward:         &domain.Reward{Passed: false, Score: 0.0, Status: "fail"},
			wantReason:     domain.TerminationHarnessCrash,
			wantErr:        true,
			wantErrContain: waitBoom.Error(),
		},
		{
			name:           "grader error takes precedence over exit 0 and timeout -> grader_error",
			outcome:        sessionWaitResult{exitCode: 0, timedOut: true},
			reward:         nil,
			gradeErr:       graderBoom,
			wantReason:     domain.TerminationGraderError,
			wantErr:        true,
			wantErrContain: graderBoom.Error(),
		},
		{
			name:           "subjective task non-zero exit -> harness_crash rather than pending_evaluation",
			outcome:        sessionWaitResult{exitCode: 2},
			reward:         &domain.Reward{Passed: false, Status: "pending_evaluation"},
			wantReason:     domain.TerminationHarnessCrash,
			wantErr:        true,
			wantErrContain: "harness exited with code 2",
		},
		{
			name:           "continuous optimization benchmark exit 1 with passing baseline -> harness_crash (not masked as completed)",
			outcome:        sessionWaitResult{exitCode: 1},
			events:         []domain.TraceEvent{{Stream: domain.StreamLLM, Turn: 4, Error: "429 Too Many Requests"}},
			reward:         &domain.Reward{Passed: true, Score: 24.4, Status: "pass", PrimaryMetric: "score"},
			wantReason:     domain.TerminationHarnessCrash,
			wantErr:        true,
			wantErrContain: "harness exited with code 1",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			reason, err := classifyOutcome(tc.outcome, tc.events, tc.reward, tc.gradeErr)
			if reason != tc.wantReason {
				t.Fatalf("reason = %q, want %q", reason, tc.wantReason)
			}
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected non-nil error, got nil")
				}
				if tc.wantErrContain != "" && !strings.Contains(err.Error(), tc.wantErrContain) {
					t.Fatalf("error = %q, want substring %q", err.Error(), tc.wantErrContain)
				}
				if tc.wantErrExclude != "" && strings.Contains(err.Error(), tc.wantErrExclude) {
					t.Fatalf("error = %q, should not contain %q", err.Error(), tc.wantErrExclude)
				}
				if tc.gradeErr != nil && !errors.Is(err, tc.gradeErr) {
					t.Fatalf("expected error to wrap gradeErr")
				}
			} else if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}
