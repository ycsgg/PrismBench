package shim

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
)

// Server hosts the per-attempt Unix Domain Socket HTTP server (GET /status, POST /control)
// inside prism-shim and maintains the per-slice atomic <attemptDir>/state.<slice_no>.json snapshot.
type Server struct {
	sockPath  string
	statePath string
	ctrl      *ControlState

	mu       sync.RWMutex
	status   AttemptStatus
	listener net.Listener
	httpSrv  *http.Server
	serveErr chan error
	closed   bool
}

// NewServer immediately writes state.<slice_no>.json (state="starting", pid=pid, slice_no=spec.SliceNo)
// and binds the UDS HTTP server BEFORE any Docker or runtime setup begins.
func NewServer(spec AttemptSpec, pid int) (*Server, error) {
	spec.ResolvePaths()
	if spec.SockPath == "" {
		return nil, fmt.Errorf("shim server requires non-empty sock_path")
	}

	ctrl := NewControlState()
	now := time.Now().UTC()
	initial := AttemptStatus{
		AttemptID:       spec.AttemptID,
		SliceNo:         spec.SliceNo,
		PID:             pid,
		State:           domain.AttemptStateStarting,
		DesiredMode:     ctrl.Mode(),
		CheckpointImage: spec.CheckpointImage,
		LastEventSeq:    spec.PriorLastSeq,
		Slices:          cloneAttemptSlices(spec.PriorSlices),
		UpdatedAt:       now,
	}
	if len(initial.Slices) > 0 {
		t := initial.Slices[0].StartedAt
		initial.StartedAt = &t
	}
	if spec.StatePath != "" {
		if err := WriteStateFile(spec.StatePath, initial); err != nil {
			return nil, fmt.Errorf("write initial state file: %w", err)
		}
	}

	if err := os.MkdirAll(filepath.Dir(spec.SockPath), 0o700); err != nil {
		return nil, fmt.Errorf("mkdir socket dir: %w", err)
	}
	_ = os.Remove(spec.SockPath)

	ln, err := net.Listen("unix", spec.SockPath)
	if err != nil {
		return nil, fmt.Errorf("bind UDS %q: %w", spec.SockPath, err)
	}
	_ = os.Chmod(spec.SockPath, 0o600)

	s := &Server{
		sockPath:  spec.SockPath,
		statePath: spec.StatePath,
		ctrl:      ctrl,
		status:    initial,
		listener:  ln,
		serveErr:  make(chan error, 1),
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /status", s.handleStatus)
	mux.HandleFunc("POST /control", s.handleControl)

	s.httpSrv = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 2 * time.Second,
	}

	go func() {
		err := s.httpSrv.Serve(ln)
		if err != nil && err != http.ErrServerClosed {
			s.serveErr <- err
		}
		close(s.serveErr)
	}()

	return s, nil
}

// Control returns the unidirectional ControlState updated by POST /control.
func (s *Server) Control() *ControlState {
	return s.ctrl
}

// Status returns a snapshot copy of the current AttemptStatus with authoritative DesiredMode.
func (s *Server) Status() AttemptStatus {
	s.mu.RLock()
	cp := s.status.Clone()
	s.mu.RUnlock()
	cp.DesiredMode = s.ctrl.Mode()
	return cp
}

// UpdateStatus mutates the current AttemptStatus under lock and atomically persists state.<slice_no>.json.
// Use on every lifecycle state transition, slice open/close, and terminal exit.
func (s *Server) UpdateStatus(fn func(*AttemptStatus)) error {
	s.mu.Lock()
	if fn != nil {
		fn(&s.status)
	}
	s.status.DesiredMode = s.ctrl.Mode()
	s.status.UpdatedAt = time.Now().UTC()
	snap := s.status.Clone()
	statePath := s.statePath
	s.mu.Unlock()

	if statePath != "" {
		return WriteStateFile(statePath, snap)
	}
	return nil
}

// UpdateStatusMemory mutates the in-memory AttemptStatus without syncing state.<slice_no>.json to disk.
// Use for high-frequency streaming metric/seq updates between state transitions.
func (s *Server) UpdateStatusMemory(fn func(*AttemptStatus)) {
	s.mu.Lock()
	if fn != nil {
		fn(&s.status)
	}
	s.status.DesiredMode = s.ctrl.Mode()
	s.status.UpdatedAt = time.Now().UTC()
	s.mu.Unlock()
}

// Close shuts down the UDS HTTP server and optionally removes the socket file.
func (s *Server) Close(removeSocket bool) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	srv := s.httpSrv
	sockPath := s.sockPath
	s.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err := srv.Shutdown(ctx)
	if removeSocket && sockPath != "" {
		_ = os.Remove(sockPath)
	}
	return err
}

func (s *Server) handleStatus(w http.ResponseWriter, _ *http.Request) {
	snap := s.Status()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(snap)
}

func (s *Server) handleControl(w http.ResponseWriter, r *http.Request) {
	var cmd ControlCmd
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16*1024)).Decode(&cmd); err != nil {
		http.Error(w, fmt.Sprintf("invalid control payload: %v", err), http.StatusBadRequest)
		return
	}
	switch cmd.Mode {
	case ModeRun, ModePause, ModeCancel:
	default:
		http.Error(w, fmt.Sprintf("unsupported control mode %q", cmd.Mode), http.StatusBadRequest)
		return
	}
	// Strictly non-blocking: update desired mode and return 202 Accepted immediately (<1ms).
	applied := s.ctrl.Apply(cmd)
	mode := s.ctrl.Mode()
	s.mu.Lock()
	s.status.DesiredMode = mode
	s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"accepted": true,
		"applied":  applied,
		"mode":     mode,
	})
}

func cloneAttemptSlices(in []domain.AttemptSlice) []domain.AttemptSlice {
	if len(in) == 0 {
		return nil
	}
	out := make([]domain.AttemptSlice, len(in))
	for i, sl := range in {
		if sl.EndedAt != nil {
			t := *sl.EndedAt
			sl.EndedAt = &t
		}
		out[i] = sl
	}
	return out
}
