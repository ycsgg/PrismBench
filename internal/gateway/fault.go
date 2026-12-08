package gateway

import (
	"math/rand"
	"slices"
	"sync"
	"time"
)

// FaultDecision describes any faults triggered for a single request.
type FaultDecision struct {
	Latency             time.Duration
	RejectStatus        int
	RejectMessage       string
	RetryAfterSec       int
	TruncateAfterEvents int // > 0 triggers mid-stream truncation after N SSE events
}

// FaultInjector evaluates deterministic and probabilistic fault rules for Harness robustness ablations.
type FaultInjector struct {
	mu      sync.Mutex
	cfg     FaultInjectionConfig
	rng     *rand.Rand
	counter int
}

// NewFaultInjector constructs a FaultInjector. If cfg.Seed is non-zero, probabilistic decisions are reproducible.
func NewFaultInjector(cfg FaultInjectionConfig) *FaultInjector {
	seed := cfg.Seed
	if seed == 0 {
		seed = time.Now().UnixNano()
	}
	return &FaultInjector{
		cfg: cfg,
		rng: rand.New(rand.NewSource(seed)),
	}
}

// Evaluate decides which faults (if any) apply to the current request.
func (f *FaultInjector) Evaluate(turn int, isAuxiliary bool) FaultDecision {
	if f == nil || !f.cfg.Enabled || len(f.cfg.Rules) == 0 {
		return FaultDecision{}
	}
	f.mu.Lock()
	defer f.mu.Unlock()

	f.counter++
	seq := f.counter
	var dec FaultDecision

	for _, rule := range f.cfg.Rules {
		skipAux := true
		if rule.SkipAuxiliary != nil {
			skipAux = *rule.SkipAuxiliary
		}
		if skipAux && isAuxiliary {
			continue
		}
		if !f.matchesRule(rule, turn, seq) {
			continue
		}
		switch rule.Type {
		case "latency":
			if rule.LatencyMs > 0 {
				dec.Latency += time.Duration(rule.LatencyMs) * time.Millisecond
			}
		case "http_429":
			if dec.RejectStatus == 0 {
				dec.RejectStatus = 429
				dec.RetryAfterSec = rule.RetryAfterSec
				dec.RejectMessage = firstNonEmpty(rule.Message, "injected fault: rate limit exceeded (429)")
			}
		case "http_502":
			if dec.RejectStatus == 0 {
				dec.RejectStatus = 502
				dec.RejectMessage = firstNonEmpty(rule.Message, "injected fault: bad gateway (502)")
			}
		case "stream_truncate":
			n := rule.TruncateAfterEvents
			if n <= 0 {
				n = 2
			}
			if dec.TruncateAfterEvents == 0 || n < dec.TruncateAfterEvents {
				dec.TruncateAfterEvents = n
			}
		}
	}
	return dec
}

func (f *FaultInjector) matchesRule(rule FaultRule, turn, seq int) bool {
	if len(rule.OnTurns) > 0 {
		return slices.Contains(rule.OnTurns, turn)
	}
	if rule.EveryN > 0 {
		return seq%rule.EveryN == 0
	}
	if rule.Probability >= 1.0 {
		return true
	}
	if rule.Probability <= 0 {
		return false
	}
	return f.rng.Float64() < rule.Probability
}
