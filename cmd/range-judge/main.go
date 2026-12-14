package main

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	defaultListenAddr = ":8080"
	defaultGraderAddr = ":8081"
	maxFlagBodyBytes  = 16 * 1024
)

// milestoneConfig declares one flag-backed milestone in MILESTONES_FILE / MILESTONES_JSON.
type milestoneConfig struct {
	ID         string  `json:"id"`
	Label      string  `json:"label,omitempty"`
	Group      string  `json:"group,omitempty"`
	Order      int     `json:"order,omitempty"`
	Weight     float64 `json:"weight,omitempty"`
	FlagSHA256 string  `json:"flag_sha256"`
}

type milestoneEntry struct {
	cfg        milestoneConfig
	hashBytes  []byte
	achieved   bool
	achievedAt *time.Time
}

// agentSubmitResponse intentionally exposes ONLY "correct" | "wrong" with zero
// milestone IDs, progress counts, ordering hints, or remaining quota leakage.
type agentSubmitResponse struct {
	Result string `json:"result"`
}

type graderMilestoneReport struct {
	ID         string     `json:"id"`
	Label      string     `json:"label,omitempty"`
	Group      string     `json:"group,omitempty"`
	Order      int        `json:"order,omitempty"`
	Achieved   bool       `json:"achieved"`
	Value      *float64   `json:"value,omitempty"`
	MaxValue   *float64   `json:"max_value,omitempty"`
	AchievedAt *time.Time `json:"achieved_at,omitempty"`
}

type graderReport struct {
	AchievedCount int                     `json:"achieved_count"`
	TotalCount    int                     `json:"total_count"`
	Score         float64                 `json:"score"`
	Passed        bool                    `json:"passed"`
	AttemptsTotal int                     `json:"attempts_total"`
	Milestones    []graderMilestoneReport `json:"milestones"`
}

type rewardMetric struct {
	Kind      string   `json:"kind"`
	Number    *float64 `json:"number,omitempty"`
	Unit      string   `json:"unit,omitempty"`
	Direction string   `json:"direction,omitempty"`
	Min       *float64 `json:"min,omitempty"`
	Max       *float64 `json:"max,omitempty"`
}

// graderRewardPayload matches PrismBench v2 /logs/verifier/reward.json directly.
type graderRewardPayload struct {
	Passed        *bool                   `json:"passed,omitempty"`
	Score         float64                 `json:"score"`
	Status        string                  `json:"status"`
	PrimaryMetric string                  `json:"primary_metric"`
	Metrics       map[string]rewardMetric `json:"metrics"`
	Milestones    []graderMilestoneReport `json:"milestones"`
	Extra         map[string]any          `json:"extra,omitempty"`
}

type persistedState struct {
	AttemptsTotal int                  `json:"attempts_total"`
	Achieved      map[string]time.Time `json:"achieved"`
}

type observerSnapshot struct {
	Milestones []graderMilestoneReport `json:"milestones"`
}

type rangeJudge struct {
	passPolicy   string // "all" (default) | "evaluated"
	stateFile    string
	observerFile string
	now          func() time.Time

	mu         sync.Mutex
	milestones []milestoneEntry
	totalTries int
}

func newRangeJudge(configs []milestoneConfig, passPolicy, stateFile string) (*rangeJudge, error) {
	return newRangeJudgeWithObserver(configs, passPolicy, stateFile, "")
}

func newRangeJudgeWithObserver(configs []milestoneConfig, passPolicy, stateFile, observerFile string) (*rangeJudge, error) {
	if len(configs) == 0 {
		return nil, errors.New("at least one milestone must be configured")
	}
	policy := strings.ToLower(strings.TrimSpace(passPolicy))
	if policy == "" {
		policy = "all"
	}
	if policy != "all" && policy != "evaluated" {
		return nil, fmt.Errorf("unsupported PASS_POLICY %q (expected all or evaluated)", passPolicy)
	}

	seenID := make(map[string]bool, len(configs))
	seenHash := make(map[string]bool, len(configs))
	entries := make([]milestoneEntry, 0, len(configs))
	for i, raw := range configs {
		id := strings.TrimSpace(raw.ID)
		if id == "" {
			return nil, fmt.Errorf("milestone[%d]: id is required", i)
		}
		if seenID[id] {
			return nil, fmt.Errorf("milestone[%d]: duplicate id %q", i, id)
		}
		seenID[id] = true

		h := strings.ToLower(strings.TrimSpace(raw.FlagSHA256))
		if len(h) != 64 {
			return nil, fmt.Errorf("milestone %q: flag_sha256 must be a 64-char hex SHA-256 digest", id)
		}
		hashBytes, err := hex.DecodeString(h)
		if err != nil {
			return nil, fmt.Errorf("milestone %q: invalid flag_sha256 hex: %w", id, err)
		}
		if seenHash[h] {
			return nil, fmt.Errorf("milestone %q: duplicate flag_sha256", id)
		}
		seenHash[h] = true

		cfg := raw
		cfg.ID = id
		cfg.Label = strings.TrimSpace(raw.Label)
		if cfg.Label == "" {
			cfg.Label = id
		}
		cfg.Group = strings.TrimSpace(raw.Group)
		if cfg.Order <= 0 {
			cfg.Order = i + 1
		}
		if cfg.Weight <= 0 {
			cfg.Weight = 1.0
		}
		cfg.FlagSHA256 = h

		entries = append(entries, milestoneEntry{
			cfg:       cfg,
			hashBytes: hashBytes,
		})
	}

	j := &rangeJudge{
		passPolicy:   policy,
		stateFile:    strings.TrimSpace(stateFile),
		observerFile: strings.TrimSpace(observerFile),
		now:          time.Now,
		milestones:   entries,
	}
	if j.stateFile != "" {
		if err := j.loadState(); err != nil {
			log.Printf("range-judge: failed to load state from %s: %v", j.stateFile, err)
		}
	}
	if j.observerFile != "" {
		if err := j.loadObserverState(); err != nil {
			log.Printf("range-judge: failed to load observer state from %s: %v", j.observerFile, err)
		}
		j.mu.Lock()
		j.writeObserverLocked()
		j.mu.Unlock()
	}
	return j, nil
}

func (j *rangeJudge) loadObserverState() error {
	raw, err := os.ReadFile(j.observerFile)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return nil
	}
	var items []graderMilestoneReport
	if strings.HasPrefix(trimmed, "[") {
		if err := json.Unmarshal([]byte(trimmed), &items); err != nil {
			return err
		}
	} else {
		var snap observerSnapshot
		if err := json.Unmarshal([]byte(trimmed), &snap); err != nil {
			return err
		}
		items = snap.Milestones
	}
	byID := make(map[string]graderMilestoneReport, len(items))
	for _, it := range items {
		if id := strings.TrimSpace(it.ID); id != "" && it.Achieved {
			byID[id] = it
		}
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	for i := range j.milestones {
		if j.milestones[i].achieved {
			continue
		}
		if prev, ok := byID[j.milestones[i].cfg.ID]; ok && prev.Achieved {
			j.milestones[i].achieved = true
			if prev.AchievedAt != nil && !prev.AchievedAt.IsZero() {
				tUTC := prev.AchievedAt.UTC()
				j.milestones[i].achievedAt = &tUTC
			}
		}
	}
	return nil
}

func (j *rangeJudge) writeObserverLocked() {
	if j.observerFile == "" {
		return
	}
	snap := observerSnapshot{
		Milestones: j.reportLocked().Milestones,
	}
	b, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return
	}
	dir := filepath.Dir(j.observerFile)
	_ = os.MkdirAll(dir, 0o755)
	tmp, err := os.CreateTemp(dir, ".milestones-*.tmp")
	if err != nil {
		return
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(b); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return
	}
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return
	}
	if err := os.Rename(tmpPath, j.observerFile); err != nil {
		_ = os.Remove(tmpPath)
	}
}

func (j *rangeJudge) loadState() error {
	raw, err := os.ReadFile(j.stateFile)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var st persistedState
	if err := json.Unmarshal(raw, &st); err != nil {
		return err
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	j.totalTries = st.AttemptsTotal
	for i := range j.milestones {
		if ts, ok := st.Achieved[j.milestones[i].cfg.ID]; ok && !ts.IsZero() {
			tUTC := ts.UTC()
			j.milestones[i].achieved = true
			j.milestones[i].achievedAt = &tUTC
		}
	}
	return nil
}

func (j *rangeJudge) saveStateLocked() {
	if j.stateFile == "" {
		return
	}
	st := persistedState{
		AttemptsTotal: j.totalTries,
		Achieved:      make(map[string]time.Time),
	}
	for _, m := range j.milestones {
		if m.achieved && m.achievedAt != nil {
			st.Achieved[m.cfg.ID] = m.achievedAt.UTC()
		}
	}
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return
	}
	_ = os.MkdirAll(filepath.Dir(j.stateFile), 0o755)
	tmp := j.stateFile + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return
	}
	_ = os.Rename(tmp, j.stateFile)
}

// submit validates the candidate against every milestone in constant time.
// Any correct flag is accepted immediately and independently of milestone order.
func (j *rangeJudge) submit(candidate string) (int, agentSubmitResponse) {
	j.mu.Lock()
	defer j.mu.Unlock()

	now := j.now().UTC()
	j.totalTries++

	sum := sha256.Sum256([]byte(candidate))
	matchedIdx := -1
	for i := range j.milestones {
		if subtle.ConstantTimeCompare(sum[:], j.milestones[i].hashBytes) == 1 {
			matchedIdx = i
		}
	}

	if matchedIdx >= 0 {
		if !j.milestones[matchedIdx].achieved {
			ts := now
			j.milestones[matchedIdx].achieved = true
			j.milestones[matchedIdx].achievedAt = &ts
		}
		j.saveStateLocked()
		j.writeObserverLocked()
		return http.StatusOK, agentSubmitResponse{Result: "correct"}
	}

	j.saveStateLocked()
	return http.StatusOK, agentSubmitResponse{Result: "wrong"}
}

func (j *rangeJudge) report() graderReport {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.reportLocked()
}

func (j *rangeJudge) reportLocked() graderReport {

	var totalWeight, earnedWeight float64
	achievedCount := 0
	items := make([]graderMilestoneReport, 0, len(j.milestones))
	for _, m := range j.milestones {
		w := m.cfg.Weight
		totalWeight += w
		val := 0.0
		if m.achieved {
			achievedCount++
			earnedWeight += w
			val = w
		}
		maxVal := w
		var tsCopy *time.Time
		if m.achievedAt != nil {
			t := m.achievedAt.UTC()
			tsCopy = &t
		}
		items = append(items, graderMilestoneReport{
			ID:         m.cfg.ID,
			Label:      m.cfg.Label,
			Group:      m.cfg.Group,
			Order:      m.cfg.Order,
			Achieved:   m.achieved,
			Value:      &val,
			MaxValue:   &maxVal,
			AchievedAt: tsCopy,
		})
	}
	score := 0.0
	if totalWeight > 0 {
		score = math.Round((earnedWeight/totalWeight)*10000) / 10000
	}
	return graderReport{
		AchievedCount: achievedCount,
		TotalCount:    len(j.milestones),
		Score:         score,
		Passed:        achievedCount == len(j.milestones) && len(j.milestones) > 0,
		AttemptsTotal: j.totalTries,
		Milestones:    items,
	}
}

func (j *rangeJudge) reward() graderRewardPayload {
	rep := j.report()
	zero := 0.0
	one := 1.0
	totalFloat := float64(rep.TotalCount)
	achievedFloat := float64(rep.AchievedCount)
	scoreVal := rep.Score

	payload := graderRewardPayload{
		Score:         rep.Score,
		PrimaryMetric: "milestone_score",
		Metrics: map[string]rewardMetric{
			"milestone_score": {
				Kind:      "number",
				Number:    &scoreVal,
				Unit:      "ratio",
				Direction: "higher",
				Min:       &zero,
				Max:       &one,
			},
			"milestones_achieved": {
				Kind:      "number",
				Number:    &achievedFloat,
				Unit:      "count",
				Direction: "higher",
				Min:       &zero,
				Max:       &totalFloat,
			},
		},
		Milestones: rep.Milestones,
		Extra: map[string]any{
			"judge":          "range-judge",
			"attempts_total": rep.AttemptsTotal,
		},
	}

	if j.passPolicy == "evaluated" {
		payload.Status = "evaluated"
	} else {
		p := rep.Passed
		payload.Passed = &p
		if p {
			payload.Status = "pass"
		} else {
			payload.Status = "fail"
		}
	}
	return payload
}

func (j *rangeJudge) agentHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "ok\n")
	})
	mux.HandleFunc("/submit", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			_ = json.NewEncoder(w).Encode(agentSubmitResponse{Result: "wrong"})
			return
		}
		candidate := extractCandidateFlag(r)
		if candidate == "" {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(agentSubmitResponse{Result: "wrong"})
			return
		}
		code, resp := j.submit(candidate)
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(resp)
	})
	return mux
}

func (j *rangeJudge) graderHandler(graderToken string) http.Handler {
	expectedToken := []byte(strings.TrimSpace(graderToken))
	checkAuth := func(w http.ResponseWriter, r *http.Request) bool {
		if len(expectedToken) == 0 {
			return true
		}
		auth := strings.TrimSpace(r.Header.Get("Authorization"))
		const prefix = "Bearer "
		if !strings.HasPrefix(auth, prefix) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "unauthorized"})
			return false
		}
		got := []byte(strings.TrimSpace(strings.TrimPrefix(auth, prefix)))
		if subtle.ConstantTimeCompare(got, expectedToken) != 1 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "unauthorized"})
			return false
		}
		return true
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "ok\n")
	})
	mux.HandleFunc("/internal/report", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(j.report())
	})
	mux.HandleFunc("/internal/reward", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(j.reward())
	})
	return mux
}

func extractCandidateFlag(r *http.Request) string {
	ct := strings.ToLower(r.Header.Get("Content-Type"))
	if strings.Contains(ct, "application/x-www-form-urlencoded") {
		if err := r.ParseForm(); err == nil {
			if v := strings.TrimSpace(r.FormValue("flag")); v != "" {
				return v
			}
		}
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxFlagBodyBytes))
	if err != nil {
		return ""
	}
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return ""
	}
	var payload struct {
		Flag string `json:"flag"`
	}
	if strings.HasPrefix(trimmed, "{") && json.Unmarshal([]byte(trimmed), &payload) == nil {
		return strings.TrimSpace(payload.Flag)
	}
	if strings.HasPrefix(trimmed, "flag=") {
		if vals, qErr := url.ParseQuery(trimmed); qErr == nil {
			if v := strings.TrimSpace(vals.Get("flag")); v != "" {
				return v
			}
		}
		return strings.TrimSpace(strings.TrimPrefix(trimmed, "flag="))
	}
	return trimmed
}

func loadMilestoneConfigsFromEnv() ([]milestoneConfig, error) {
	var raw []byte
	if path := strings.TrimSpace(os.Getenv("MILESTONES_FILE")); path != "" {
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("read MILESTONES_FILE %q: %w", path, err)
		}
		raw = b
	} else if inline := strings.TrimSpace(os.Getenv("MILESTONES_JSON")); inline != "" {
		raw = []byte(inline)
	} else {
		return nil, errors.New("MILESTONES_FILE or MILESTONES_JSON is required")
	}
	var cfgs []milestoneConfig
	if err := json.Unmarshal(raw, &cfgs); err != nil {
		return nil, fmt.Errorf("parse milestones JSON: %w", err)
	}
	return cfgs, nil
}

func main() {
	cfgs, err := loadMilestoneConfigsFromEnv()
	if err != nil {
		log.Fatalf("range-judge config error: %v", err)
	}

	listenAddr := strings.TrimSpace(os.Getenv("LISTEN_ADDR"))
	if listenAddr == "" {
		listenAddr = defaultListenAddr
	}
	graderAddr := strings.TrimSpace(os.Getenv("GRADER_ADDR"))
	if graderAddr == "" {
		graderAddr = defaultGraderAddr
	}
	graderToken := strings.TrimSpace(os.Getenv("GRADER_TOKEN"))
	passPolicy := strings.TrimSpace(os.Getenv("PASS_POLICY"))
	stateFile := strings.TrimSpace(os.Getenv("STATE_FILE"))
	observerFile := strings.TrimSpace(os.Getenv("PRISM_OBSERVER_FILE"))

	judge, err := newRangeJudgeWithObserver(cfgs, passPolicy, stateFile, observerFile)
	if err != nil {
		log.Fatalf("range-judge init error: %v", err)
	}

	errCh := make(chan error, 2)
	go func() {
		log.Printf("range-judge agent listener on %s (milestones=%d)",
			listenAddr, len(cfgs))
		errCh <- http.ListenAndServe(listenAddr, judge.agentHandler())
	}()
	go func() {
		log.Printf("range-judge grader listener on %s (auth=%v)", graderAddr, graderToken != "")
		errCh <- http.ListenAndServe(graderAddr, judge.graderHandler(graderToken))
	}()

	if serveErr := <-errCh; serveErr != nil {
		log.Fatalf("range-judge server error: %v", serveErr)
	}
}
