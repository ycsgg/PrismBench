package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/runtime"
	"github.com/prismbench/prismbench/internal/shim"
)

func main() {
	os.Exit(run())
}

func run() int {
	specPath := flag.String("spec", "", "Path to <attemptDir>/spec.json")
	sockOverride := flag.String("sock", "", "Optional Unix Domain Socket path override")
	flag.Parse()

	if strings.TrimSpace(*specPath) == "" {
		log.Printf("prism-shim: --spec is required")
		return 1
	}

	spec, err := shim.ReadSpecFile(*specPath)
	if err != nil {
		log.Printf("prism-shim: load spec %q: %v", *specPath, err)
		return 1
	}
	if strings.TrimSpace(*sockOverride) != "" {
		spec.SockPath = strings.TrimSpace(*sockOverride)
	}
	if strings.TrimSpace(spec.AttemptID) == "" {
		log.Printf("prism-shim: spec missing attempt_id")
		return 1
	}
	if strings.TrimSpace(spec.SockPath) == "" {
		log.Printf("prism-shim: spec missing sock_path (and --sock not provided)")
		return 1
	}

	// 1. IMMEDIATELY write initial state.<slice_no>.json (state="starting", pid, slice_no) and
	// bind UDS HTTP server (GET /status, POST /control) BEFORE any Docker/runtime setup.
	srv, err := shim.NewServer(spec, os.Getpid())
	if err != nil {
		log.Printf("prism-shim: start UDS server: %v", err)
		return 1
	}
	defer func() {
		_ = srv.Close(true)
	}()

	// 2. Open single append-only <attemptDir>/events.jsonl writer (never opens SQLite!).
	events, err := shim.NewEventLogWriter(spec.EventsPath, spec.AttemptID, spec.TrialID, spec.PriorLastSeq)
	if err != nil {
		now := time.Now().UTC()
		_ = srv.UpdateStatus(func(st *shim.AttemptStatus) {
			st.State = domain.AttemptStateFailed
			st.TerminationReason = domain.TerminationSetupError
			st.Error = fmt.Sprintf("open events.jsonl: %v", err)
			st.FinishedAt = &now
		})
		return 1
	}
	defer func() { _ = events.Close() }()

	// Keep in-memory GET /status metrics synchronized as trace events commit.
	events.SetOnEvent(func(_ domain.TraceEvent) {
		seq := events.LastSeq()
		sum := events.Summary()
		srv.UpdateStatusMemory(func(st *shim.AttemptStatus) {
			st.LastEventSeq = seq
			st.ApplyTelemetry(sum)
		})
	})

	// 3. Translate graceful OS signals (SIGTERM/SIGINT) into ModeCancel.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		select {
		case <-sigCh:
			srv.Control().Apply(shim.ControlCmd{Mode: shim.ModeCancel})
		case <-ctx.Done():
		}
	}()
	defer signal.Stop(sigCh)

	updateStatus := func(fn func(*shim.AttemptStatus)) {
		_ = srv.UpdateStatus(func(st *shim.AttemptStatus) {
			if fn != nil {
				fn(st)
			}
			st.AttemptID = spec.AttemptID
			st.SliceNo = spec.SliceNo
			st.PID = os.Getpid()
			st.LastEventSeq = events.LastSeq()
			st.ApplyTelemetry(events.Summary())
		})
	}

	// 4. Execute attempt slice according to spec.Mode.
	mode := strings.ToLower(strings.TrimSpace(spec.Mode))
	switch mode {
	case shim.ExecModeTestShim, shim.ExecModeDryRun:
		if runErr := shim.RunSimulatedAttempt(ctx, spec, srv.Control(), events, updateStatus); runErr != nil {
			now := time.Now().UTC()
			updateStatus(func(st *shim.AttemptStatus) {
				if !st.State.IsTerminal() {
					st.State = domain.AttemptStateFailed
					st.TerminationReason = domain.TerminationHarnessCrash
					st.Error = runErr.Error()
					st.FinishedAt = &now
				}
			})
		}

	case shim.ExecModeDocker, "":
		finalSt, runErr := runtime.RunAttempt(ctx, spec, srv.Control(), events, updateStatus, srv.UpdateStatusMemory)
		// Persist the authoritative final status returned by runtime.RunAttempt.
		updateStatus(func(st *shim.AttemptStatus) {
			*st = finalSt.Clone()
			if runErr != nil && !st.State.IsTerminal() {
				now := time.Now().UTC()
				st.State = domain.AttemptStateFailed
				if st.TerminationReason == "" {
					st.TerminationReason = domain.TerminationSetupError
				}
				st.Error = runErr.Error()
				st.FinishedAt = &now
			}
		})

	default:
		now := time.Now().UTC()
		updateStatus(func(st *shim.AttemptStatus) {
			st.State = domain.AttemptStateFailed
			st.TerminationReason = domain.TerminationSetupError
			st.Error = fmt.Sprintf("unsupported attempt mode %q", spec.Mode)
			st.FinishedAt = &now
		})
	}

	// Ensure final state.<slice_no>.json is flushed before removing the UDS socket on clean exit.
	final := srv.Status()
	if !final.State.IsTerminal() && !(final.State == domain.AttemptStatePaused && final.SwapMode == shim.SwapModeColdSwap) {
		now := time.Now().UTC()
		updateStatus(func(st *shim.AttemptStatus) {
			if srv.Control().Mode() == shim.ModeCancel {
				st.State = domain.AttemptStateCancelled
				st.TerminationReason = domain.TerminationCancelled
			} else {
				st.State = domain.AttemptStateCompleted
				st.TerminationReason = domain.TerminationNormal
			}
			st.FinishedAt = &now
		})
	}
	return 0
}
