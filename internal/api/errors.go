package api

import "errors"

// Typed control-plane sentinel errors mapped to structured HTTP status codes.
var (
	ErrJobNotActive  = errors.New("job is not active")
	ErrJobPaused     = errors.New("job is paused")
	ErrTrialTerminal = errors.New("trial is already in terminal state")
	ErrTrialActive   = errors.New("trial is already active")
	ErrNotFound      = errors.New("not found")
	ErrBadRequest    = errors.New("bad request")
)
