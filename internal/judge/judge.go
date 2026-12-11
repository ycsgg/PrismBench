package judge

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/gateway"
)

const (
	// DefaultMaxDeliverableBytes caps total rendered deliverable text per judge prompt (~24KB).
	DefaultMaxDeliverableBytes = 24 * 1024

	// DefaultMaxTrajectoryBytes caps total trajectory digest text per judge prompt (~24KB).
	DefaultMaxTrajectoryBytes = 24 * 1024

	// DefaultCallTimeout bounds a single upstream LLM judge HTTP call.
	DefaultCallTimeout = 90 * time.Second

	// DefaultAnthropicMaxTokens is the fallback required by Anthropic Messages API
	// when neither the caller nor the model asset specifies max_output_tokens.
	DefaultAnthropicMaxTokens = 16384

	// DefaultMaxTokens is 0 (omitted for OpenAI Chat/Responses so reasoning models
	// use their full native output ceiling without truncation).
	DefaultMaxTokens = 0

	// DefaultRubric is used when the caller does not specify a custom evaluation rubric.
	DefaultRubric = "Evaluate how effectively the deliverables fulfill the task instruction across: " +
		"(1) completeness and adherence to all explicit and implicit requirements, " +
		"(2) quality and craftsmanship (for web UI: layout, aesthetics, responsiveness, interactivity; " +
		"for code: correctness, architecture, edge-case handling, maintainability; " +
		"for writing/analysis: accuracy, depth, structure, insight), and " +
		"(3) clarity, polish, and usability."
)

// Judge is the PrismBench Layer 7 LLM-as-a-Judge automated evaluation engine.
type Judge struct {
	HTTPClient          *http.Client
	MaxDeliverableBytes int
	CallTimeout         time.Duration
	MaxTokens           int
}

// New constructs a Judge with sensible defaults. If httpClient is nil, a default client is used.
func New(httpClient *http.Client) *Judge {
	return &Judge{
		HTTPClient:          httpClient,
		MaxDeliverableBytes: DefaultMaxDeliverableBytes,
		CallTimeout:         DefaultCallTimeout,
		MaxTokens:           DefaultMaxTokens,
	}
}

// RubricRequest configures a pointwise rubric evaluation of a single trial's deliverables
// and/or execution trajectory, optionally against structured multi-dimension EvalMetricSpecs.
type RubricRequest struct {
	JobID            string
	TrialID          string
	TaskName         string
	Instruction      string
	TrialDir         string
	Deliverables     []domain.Deliverable
	Rubric           string
	EvaluatorID      string                  // defaults to "llm_judge" when empty
	Inputs           []string                // e.g. ["deliverables"], ["trajectory"], ["deliverables", "trajectory"]
	TrajectoryDigest string                  // optional pre-built token-budgeted trajectory digest text
	Dimensions       []domain.EvalMetricSpec // optional structured rubric dimensions
}

// CandidateInput holds one blind candidate's deliverables for pairwise comparison.
// Only TrialDir and Deliverables are ever shown to the LLM; TrialID is used solely to build the saved Comparison.
type CandidateInput struct {
	TrialID      string
	TrialDir     string
	Deliverables []domain.Deliverable
}

// PairwiseRequest configures a debiased blind 1v1 pairwise comparison between Candidate A and Candidate B.
type PairwiseRequest struct {
	JobID             string
	TaskID            string
	TaskName          string
	Instruction       string
	CandidateA        CandidateInput
	CandidateB        CandidateInput
	TrajectoryDigestA string // optional blind trajectory digest for Candidate A
	TrajectoryDigestB string // optional blind trajectory digest for Candidate B
	Rubric            string
	PositionSwap      *bool // defaults to true when nil
}

// resolvedModelConfig captures the normalized upstream connection parameters derived from a Model asset.
type resolvedModelConfig struct {
	AssetID         string
	Protocol        gateway.Protocol
	BaseURL         string
	EndpointURL     string
	APIKey          string
	UpstreamModel   string
	ReasoningEffort string
	MaxOutputTokens int
	Headers         map[string]string
}

// EvaluateRubric performs pointwise LLM-as-a-Judge evaluation against a rubric (and optional
// structured dimensions + trajectory audit digest) and returns a ready-to-persist domain.Observation
// with Source="llm", JudgeID=modelAsset.ID, EvaluatorID, and InputScope populated.
func (j *Judge) EvaluateRubric(ctx context.Context, modelAsset *domain.Asset, req RubricRequest) (*domain.Observation, error) {
	cfg, err := resolveModelConfig(modelAsset)
	if err != nil {
		return nil, err
	}

	evaluatorID := strings.TrimSpace(req.EvaluatorID)
	if evaluatorID == "" {
		evaluatorID = "llm_judge"
	}

	includeDelivs, includeTraj, inputScope := resolveRubricInputScope(req.Inputs, req.TrajectoryDigest)

	maxBytes := j.effectiveMaxDeliverableBytes()
	renderedDelivs := ""
	if includeDelivs {
		renderedDelivs = RenderDeliverables(req.TrialDir, req.Deliverables, maxBytes)
	}
	boundedTraj := ""
	if includeTraj {
		boundedTraj = boundTrajectoryDigest(req.TrajectoryDigest, DefaultMaxTrajectoryBytes)
	}

	rubric := strings.TrimSpace(req.Rubric)
	if rubric == "" {
		rubric = DefaultRubric
	}

	if len(req.Dimensions) > 0 {
		sysPrompt, userPrompt := buildStructuredRubricPrompts(
			req.TaskName,
			req.Instruction,
			rubric,
			req.Dimensions,
			renderedDelivs,
			includeDelivs,
			boundedTraj,
		)
		rawReply, err := j.callModel(ctx, cfg, sysPrompt, userPrompt)
		if err != nil {
			return nil, err
		}
		metrics, score, passed, rationale, err := parseStructuredRubricResponse(rawReply, req.Dimensions, evaluatorID)
		if err != nil {
			return nil, fmt.Errorf("parse structured rubric judge response: %w", err)
		}
		return &domain.Observation{
			ID:          "obs_" + shortID(),
			TrialID:     req.TrialID,
			JobID:       req.JobID,
			Source:      "llm",
			JudgeID:     cfg.AssetID,
			EvaluatorID: evaluatorID,
			InputScope:  inputScope,
			Passed:      passed,
			Score:       score,
			Metrics:     metrics,
			Rationale:   strings.TrimSpace(rationale),
			CreatedAt:   time.Now().UTC(),
		}, nil
	}

	sysPrompt, userPrompt := buildRubricPrompts(
		req.TaskName,
		req.Instruction,
		rubric,
		renderedDelivs,
		includeDelivs,
		boundedTraj,
	)
	rawReply, err := j.callModel(ctx, cfg, sysPrompt, userPrompt)
	if err != nil {
		return nil, err
	}

	parsed, err := parseRubricResponse(rawReply)
	if err != nil {
		return nil, fmt.Errorf("parse rubric judge response: %w", err)
	}

	score := clamp01(parsed.Score)
	passed := score >= 0.6
	if parsed.Passed != nil {
		passed = *parsed.Passed
	}
	metrics := normalizeLegacyMetrics(parsed.Metrics, evaluatorID)

	return &domain.Observation{
		ID:          "obs_" + shortID(),
		TrialID:     req.TrialID,
		JobID:       req.JobID,
		Source:      "llm",
		JudgeID:     cfg.AssetID,
		EvaluatorID: evaluatorID,
		InputScope:  inputScope,
		Passed:      &passed,
		Score:       &score,
		Metrics:     metrics,
		Rationale:   strings.TrimSpace(parsed.Rationale),
		CreatedAt:   time.Now().UTC(),
	}, nil
}

// ComparePairwise performs strictly blind 1v1 pairwise evaluation with optional (default true)
// position-swap debiasing, returning a ready-to-persist domain.Comparison.
func (j *Judge) ComparePairwise(ctx context.Context, modelAsset *domain.Asset, req PairwiseRequest) (*domain.Comparison, error) {
	cfg, err := resolveModelConfig(modelAsset)
	if err != nil {
		return nil, err
	}

	positionSwap := true
	if req.PositionSwap != nil {
		positionSwap = *req.PositionSwap
	}

	// Allocate half the ~24KB deliverable budget to each candidate so combined context stays bounded.
	perCandidateBudget := j.effectiveMaxDeliverableBytes() / 2
	if perCandidateBudget < 1024 {
		perCandidateBudget = 1024
	}
	delivA := RenderDeliverables(req.CandidateA.TrialDir, req.CandidateA.Deliverables, perCandidateBudget)
	delivB := RenderDeliverables(req.CandidateB.TrialDir, req.CandidateB.Deliverables, perCandidateBudget)

	perCandidateTrajBudget := DefaultMaxTrajectoryBytes / 2
	trajA := boundTrajectoryDigest(req.TrajectoryDigestA, perCandidateTrajBudget)
	trajB := boundTrajectoryDigest(req.TrajectoryDigestB, perCandidateTrajBudget)

	candA := formatPairwiseCandidateContent(delivA, trajA)
	candB := formatPairwiseCandidateContent(delivB, trajB)

	rubric := strings.TrimSpace(req.Rubric)
	effectiveRubric := rubric
	if effectiveRubric == "" {
		effectiveRubric = DefaultRubric
	}

	type passOutcome struct {
		winner    string
		rationale string
		err       error
	}

	runPass := func(firstContent, secondContent string) passOutcome {
		sysPrompt, userPrompt := buildPairwisePrompts(req.TaskName, req.Instruction, effectiveRubric, firstContent, secondContent)
		rawReply, callErr := j.callModel(ctx, cfg, sysPrompt, userPrompt)
		if callErr != nil {
			return passOutcome{err: callErr}
		}
		res, parseErr := parsePairwiseResponse(rawReply)
		if parseErr != nil {
			return passOutcome{err: fmt.Errorf("parse pairwise judge response: %w", parseErr)}
		}
		return passOutcome{winner: res.Winner, rationale: strings.TrimSpace(res.Rationale)}
	}

	var finalWinner string
	var finalRationale string

	if !positionSwap {
		p1 := runPass(candA, candB)
		if p1.err != nil {
			return nil, p1.err
		}
		finalWinner = p1.winner
		finalRationale = p1.rationale
	} else {
		var p1, p2 passOutcome
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			p1 = runPass(candA, candB)
		}()
		go func() {
			defer wg.Done()
			p2 = runPass(candB, candA)
		}()
		wg.Wait()

		if p1.err != nil {
			return nil, fmt.Errorf("pairwise pass 1 (A,B): %w", p1.err)
		}
		if p2.err != nil {
			return nil, fmt.Errorf("pairwise pass 2 (B,A): %w", p2.err)
		}

		// Map Pass 2's verdict (where slot A held original B and slot B held original A) back to original (A, B).
		mappedP2 := invertPairwiseWinner(p2.winner)

		switch {
		case p1.winner == "a" && mappedP2 == "a":
			finalWinner = "a"
			finalRationale = combineConsistentRationale(p1.rationale, p2.rationale)
		case p1.winner == "b" && mappedP2 == "b":
			finalWinner = "b"
			finalRationale = combineConsistentRationale(p1.rationale, p2.rationale)
		case p1.winner == "both_bad" && mappedP2 == "both_bad":
			finalWinner = "both_bad"
			finalRationale = combineConsistentRationale(p1.rationale, p2.rationale)
		case p1.winner == "tie" && mappedP2 == "tie":
			finalWinner = "tie"
			finalRationale = combineConsistentRationale(p1.rationale, p2.rationale)
		default:
			finalWinner = "tie"
			finalRationale = fmt.Sprintf(
				"[position-swap inconsistent -> tie] Pass 1 (A,B) chose %s (%s); Pass 2 (B,A) mapped to %s (%s)",
				p1.winner, p1.rationale, mappedP2, p2.rationale,
			)
		}
	}

	return &domain.Comparison{
		ID:        "cmp_" + shortID(),
		JobID:     req.JobID,
		TaskID:    req.TaskID,
		Mode:      "pairwise",
		JudgeKind: "llm",
		JudgeID:   cfg.AssetID,
		Blind:     true,
		TrialAID:  req.CandidateA.TrialID,
		TrialBID:  req.CandidateB.TrialID,
		Winner:    finalWinner,
		Rubric:    rubric,
		Rationale: finalRationale,
		CreatedAt: time.Now().UTC(),
	}, nil
}

func invertPairwiseWinner(w string) string {
	switch w {
	case "a":
		return "b"
	case "b":
		return "a"
	default:
		return w
	}
}

func combineConsistentRationale(r1, r2 string) string {
	r1 = strings.TrimSpace(r1)
	r2 = strings.TrimSpace(r2)
	switch {
	case r1 != "" && r2 != "" && r1 != r2:
		return fmt.Sprintf("Pass 1 (A,B): %s | Pass 2 (B,A): %s", r1, r2)
	case r1 != "":
		return r1
	default:
		return r2
	}
}

// --- Prompts ---

func formatPairwiseCandidateContent(deliverablesText, trajectoryDigest string) string {
	if strings.TrimSpace(trajectoryDigest) == "" {
		return deliverablesText
	}
	return deliverablesText + "\n\n=== AGENT TRAJECTORY & EXECUTION AUDIT ===\n" + trajectoryDigest
}

func resolveRubricInputScope(inputs []string, trajDigest string) (includeDelivs bool, includeTraj bool, scope string) {
	hasTraj := strings.TrimSpace(trajDigest) != ""
	if len(inputs) == 0 {
		includeDelivs = true
		includeTraj = hasTraj
	} else {
		for _, raw := range inputs {
			switch strings.ToLower(strings.TrimSpace(raw)) {
			case "deliverables", "deliverable", "artifacts", "artifact":
				includeDelivs = true
			case "trajectory", "trajectories", "trace", "traces":
				includeTraj = true
			case "both":
				includeDelivs = true
				includeTraj = true
			}
		}
		if !includeDelivs && !includeTraj {
			includeDelivs = true
			includeTraj = hasTraj
		}
	}
	switch {
	case includeDelivs && includeTraj:
		scope = "both"
	case includeTraj:
		scope = "trajectory"
	default:
		scope = "deliverables"
	}
	return includeDelivs, includeTraj, scope
}

func boundTrajectoryDigest(digest string, maxBytes int) string {
	trimmed := strings.TrimSpace(digest)
	if trimmed == "" {
		return ""
	}
	if maxBytes <= 0 {
		maxBytes = DefaultMaxTrajectoryBytes
	}
	if len(trimmed) <= maxBytes {
		return trimmed
	}
	const truncNotice = "\n...[truncated]"
	cut := maxBytes - len(truncNotice)
	if cut < 0 {
		cut = 0
	}
	return truncateUTF8(trimmed, cut) + truncNotice
}

func buildRubricPrompts(taskName, instruction, rubric, deliverablesText string, includeDelivs bool, trajectoryDigest string) (string, string) {
	sys := `You are an impartial, rigorous automated benchmark judge.
Evaluate the submitted deliverables and/or execution trajectory strictly against the task instruction and rubric.
Respond with ONLY a single valid JSON object (no surrounding commentary) matching this exact schema:
{
  "passed": true,
  "score": 0.85,
  "metrics": {"completeness": 0.9, "quality": 0.85, "clarity": 0.8},
  "rationale": "Concise 2-4 sentence evaluation citing specific strengths and weaknesses."
}
Rules:
- "passed" MUST be a boolean.
- "score" MUST be a float in [0.0, 1.0].
- "metrics" MUST be a JSON object mapping short lowercase metric names to floats in [0.0, 1.0].
- "rationale" MUST be a concise 2-4 sentence justification.`

	var b strings.Builder
	b.WriteString("## Task\n")
	if strings.TrimSpace(taskName) != "" {
		b.WriteString("Name: ")
		b.WriteString(strings.TrimSpace(taskName))
		b.WriteString("\n")
	}
	if strings.TrimSpace(instruction) != "" {
		b.WriteString("Instruction:\n")
		b.WriteString(strings.TrimSpace(instruction))
		b.WriteString("\n")
	} else {
		b.WriteString("Instruction: (not provided)\n")
	}

	b.WriteString("\n## Evaluation Rubric\n")
	b.WriteString(rubric)
	if includeDelivs {
		b.WriteString("\n\n## Submitted Deliverables\n")
		b.WriteString(deliverablesText)
	}
	if strings.TrimSpace(trajectoryDigest) != "" {
		b.WriteString("\n\n=== AGENT TRAJECTORY & EXECUTION AUDIT ===\n")
		b.WriteString(trajectoryDigest)
	}
	b.WriteString("\n\nReturn ONLY the JSON object.")

	return sys, b.String()
}

func buildStructuredRubricPrompts(
	taskName, instruction, rubric string,
	dimensions []domain.EvalMetricSpec,
	deliverablesText string,
	includeDelivs bool,
	trajectoryDigest string,
) (string, string) {
	hasGate := false
	for _, d := range dimensions {
		if d.IsGate {
			hasGate = true
			break
		}
	}

	var sys strings.Builder
	sys.WriteString("You are an impartial, rigorous automated benchmark judge.\n")
	sys.WriteString("Evaluate the submission strictly against the task instruction, rubric, and structured evaluation dimensions.\n")
	sys.WriteString("Respond with ONLY a single valid JSON object (no surrounding commentary) matching this schema:\n")
	sys.WriteString("{\n")
	sys.WriteString("  \"metrics\": { \"<dimension_name>\": <bool | number | string> },\n")
	sys.WriteString("  \"score\": <optional numeric summary score or null>,\n")
	if hasGate {
		sys.WriteString("  \"passed\": <boolean reflecting whether all gate requirements passed>,\n")
	} else {
		sys.WriteString("  \"passed\": <optional boolean ONLY if a binary pass/fail verdict applies, otherwise omit or null>,\n")
	}
	sys.WriteString("  \"rationale\": \"Concise 2-5 sentence justification citing concrete evidence from deliverables and/or trajectory turns.\"\n")
	sys.WriteString("}\n")
	sys.WriteString("Rules:\n")
	sys.WriteString("- \"metrics\" MUST include every declared dimension name as an exact key with the exact required JSON type (boolean, number, or string).\n")
	sys.WriteString("- For numeric dimensions, score using the dimension's declared scale/range (do NOT artificially rescale to 0-1).\n")
	sys.WriteString("- For category dimensions with allowed values, pick one of the exact allowed categories.\n")
	sys.WriteString("- \"rationale\" MUST cite specific evidence from the deliverables and/or agent trajectory turns/tool calls.\n")

	var b strings.Builder
	b.WriteString("## Task\n")
	if strings.TrimSpace(taskName) != "" {
		b.WriteString("Name: ")
		b.WriteString(strings.TrimSpace(taskName))
		b.WriteString("\n")
	}
	if strings.TrimSpace(instruction) != "" {
		b.WriteString("Instruction:\n")
		b.WriteString(strings.TrimSpace(instruction))
		b.WriteString("\n")
	} else {
		b.WriteString("Instruction: (not provided)\n")
	}

	b.WriteString("\n## Evaluation Rubric\n")
	b.WriteString(rubric)

	b.WriteString("\n\n## Required Evaluation Dimensions\n")
	for _, d := range dimensions {
		name := strings.TrimSpace(d.Name)
		if name == "" {
			continue
		}
		kind := strings.ToLower(strings.TrimSpace(d.Kind))
		if kind == "" {
			if len(d.Categories) > 0 {
				kind = "category"
			} else {
				kind = "number"
			}
		}
		b.WriteString("- ")
		b.WriteString(name)
		if strings.TrimSpace(d.Label) != "" && !strings.EqualFold(strings.TrimSpace(d.Label), name) {
			b.WriteString(" (")
			b.WriteString(strings.TrimSpace(d.Label))
			b.WriteString(")")
		}
		b.WriteString(": type=")
		b.WriteString(kind)
		if d.Unit != "" {
			b.WriteString(", unit=")
			b.WriteString(d.Unit)
		}
		if d.Min != nil || d.Max != nil {
			b.WriteString(", range=[")
			if d.Min != nil {
				b.WriteString(fmt.Sprintf("%g", *d.Min))
			} else {
				b.WriteString("-inf")
			}
			b.WriteString(", ")
			if d.Max != nil {
				b.WriteString(fmt.Sprintf("%g", *d.Max))
			} else {
				b.WriteString("+inf")
			}
			b.WriteString("]")
		}
		if d.Direction != "" && d.Direction != "none" {
			b.WriteString(", direction=")
			b.WriteString(d.Direction)
			b.WriteString("_is_better")
		}
		if d.IsGate {
			b.WriteString(" [GATE: must be true to pass]")
		}
		if len(d.Categories) > 0 {
			b.WriteString(", allowed=[")
			b.WriteString(strings.Join(d.Categories, ", "))
			b.WriteString("]")
		}
		b.WriteString("\n")
	}

	if includeDelivs {
		b.WriteString("\n## Submitted Deliverables\n")
		b.WriteString(deliverablesText)
	}
	if strings.TrimSpace(trajectoryDigest) != "" {
		b.WriteString("\n\n=== AGENT TRAJECTORY & EXECUTION AUDIT ===\n")
		b.WriteString(trajectoryDigest)
	}
	b.WriteString("\n\nReturn ONLY the JSON object.")

	return sys.String(), b.String()
}

func buildPairwisePrompts(taskName, instruction, rubric, candidateAText, candidateBText string) (string, string) {
	sys := `You are an impartial, strictly blind benchmark judge performing a 1v1 pairwise comparison between Candidate A and Candidate B.
Do NOT favor Candidate A or Candidate B based on presentation order or verbosity alone.
Evaluate strictly on task adherence, quality, correctness, and the provided rubric.
Respond with ONLY a single valid JSON object (no surrounding commentary) matching this exact schema:
{
  "winner": "a",
  "rationale": "Concise 2-4 sentence comparison explaining the decisive differences between Candidate A and Candidate B."
}
Rules:
- "winner" MUST be one of: "a", "b", "tie", "both_bad".
- Use "both_bad" when neither candidate meaningfully solves the task or both have fatal flaws.
- Use "tie" when both candidates are genuinely equivalent in overall quality.
- "rationale" MUST concisely justify your choice.`

	var b strings.Builder
	b.WriteString("## Task\n")
	if strings.TrimSpace(taskName) != "" {
		b.WriteString("Name: ")
		b.WriteString(strings.TrimSpace(taskName))
		b.WriteString("\n")
	}
	if strings.TrimSpace(instruction) != "" {
		b.WriteString("Instruction:\n")
		b.WriteString(strings.TrimSpace(instruction))
		b.WriteString("\n")
	} else {
		b.WriteString("Instruction: (not provided)\n")
	}

	b.WriteString("\n## Evaluation Rubric\n")
	b.WriteString(rubric)

	b.WriteString("\n\n## Candidate A Deliverables\n")
	b.WriteString(candidateAText)

	b.WriteString("\n\n## Candidate B Deliverables\n")
	b.WriteString(candidateBText)

	b.WriteString("\n\nReturn ONLY the JSON object.")
	return sys, b.String()
}

// --- Deliverable Loading & Safe Truncation ---

// RenderDeliverables loads deliverable content (InlineText or `<trialDir>/deliverables/<path>`)
// and truncates safely to maxTotalBytes (default ~24KB) without exposing trial_id, group_key, or preview_url.
func RenderDeliverables(trialDir string, deliverables []domain.Deliverable, maxTotalBytes int) string {
	if maxTotalBytes <= 0 {
		maxTotalBytes = DefaultMaxDeliverableBytes
	}
	if len(deliverables) == 0 {
		return "(No deliverables produced.)"
	}

	const truncNotice = "\n...[truncated]"
	var b strings.Builder
	used := 0

	for i, d := range deliverables {
		if used >= maxTotalBytes {
			remaining := len(deliverables) - i
			b.WriteString(fmt.Sprintf("\n[... %d more deliverable(s) omitted due to size budget]", remaining))
			break
		}

		name := strings.TrimSpace(d.Name)
		if name == "" {
			name = strings.TrimSpace(d.Path)
		}
		if name == "" {
			name = fmt.Sprintf("deliverable_%d", i+1)
		}
		kind := strings.TrimSpace(d.Kind)
		if kind == "" {
			kind = "file"
		}

		header := fmt.Sprintf("--- Deliverable %d: %s (kind=%s", i+1, name, kind)
		if strings.TrimSpace(d.Path) != "" {
			header += fmt.Sprintf(", path=%s", strings.TrimSpace(d.Path))
		}
		header += ") ---\n"

		content := loadDeliverableContent(trialDir, d, maxTotalBytes-used+1024)
		if content == "" {
			content = "(empty deliverable)"
		}

		if i > 0 {
			header = "\n" + header
		}

		// Check if header alone exceeds remaining budget.
		if used+len(header) >= maxTotalBytes {
			remaining := len(deliverables) - i
			b.WriteString(fmt.Sprintf("\n[... %d more deliverable(s) omitted due to size budget]", remaining))
			break
		}

		b.WriteString(header)
		used += len(header)

		avail := maxTotalBytes - used
		if len(content) <= avail {
			b.WriteString(content)
			used += len(content)
			if !strings.HasSuffix(content, "\n") {
				b.WriteByte('\n')
				used++
			}
		} else {
			cut := avail - len(truncNotice)
			if cut < 0 {
				cut = 0
			}
			truncated := truncateUTF8(content, cut)
			b.WriteString(truncated)
			b.WriteString(truncNotice)
			b.WriteByte('\n')
			used = maxTotalBytes
		}
	}

	return strings.TrimSpace(b.String())
}

func loadDeliverableContent(trialDir string, d domain.Deliverable, readLimit int) string {
	if strings.TrimSpace(d.InlineText) != "" {
		return d.InlineText
	}
	if isBinaryDeliverable(d) {
		return fmt.Sprintf("[Binary/non-text deliverable: %s (kind=%s, mime=%s, size=%d bytes)]", d.Name, d.Kind, d.MIME, d.SizeBytes)
	}
	if trialDir == "" || strings.TrimSpace(d.Path) == "" {
		return ""
	}

	delivRoot, err := filepath.Abs(filepath.Join(trialDir, "deliverables"))
	if err != nil {
		return ""
	}
	rawRel := strings.TrimSpace(d.Path)
	if strings.Contains(rawRel, "..") || strings.ContainsRune(rawRel, 0) {
		return ""
	}
	cleanRel := filepath.Clean(filepath.FromSlash(strings.TrimLeft(rawRel, "/")))
	if cleanRel == "." || strings.HasPrefix(cleanRel, "..") {
		return ""
	}
	target, err := filepath.Abs(filepath.Join(delivRoot, cleanRel))
	if err != nil || (target != delivRoot && !strings.HasPrefix(target, delivRoot+string(filepath.Separator))) {
		return ""
	}

	// Verify symlink resolution stays inside deliverables root.
	if realRoot, err1 := filepath.EvalSymlinks(delivRoot); err1 == nil {
		if realTarget, err2 := filepath.EvalSymlinks(target); err2 == nil {
			if realTarget != realRoot && !strings.HasPrefix(realTarget, realRoot+string(filepath.Separator)) {
				return ""
			}
		}
	}

	f, err := os.Open(target)
	if err != nil {
		return ""
	}
	defer f.Close()

	if readLimit <= 0 {
		readLimit = DefaultMaxDeliverableBytes + 1024
	}
	data, err := io.ReadAll(io.LimitReader(f, int64(readLimit)))
	if err != nil {
		return ""
	}
	if bytes.IndexByte(data, 0) >= 0 {
		return fmt.Sprintf("[Binary deliverable: %s (%d bytes)]", d.Name, d.SizeBytes)
	}
	return string(data)
}

func isBinaryDeliverable(d domain.Deliverable) bool {
	if strings.EqualFold(strings.TrimSpace(d.Kind), "image") {
		return true
	}
	mime := strings.ToLower(strings.TrimSpace(d.MIME))
	if mime == "" {
		return false
	}
	for _, prefix := range []string{"image/", "audio/", "video/", "application/octet-stream", "application/pdf", "application/zip", "application/gzip"} {
		if strings.HasPrefix(mime, prefix) {
			return true
		}
	}
	return false
}

func truncateUTF8(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	// Walk backward from maxBytes to avoid cutting a multi-byte UTF-8 rune in half.
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// --- Model Asset Resolution & Multi-Protocol HTTP Client ---

func resolveModelConfig(asset *domain.Asset) (*resolvedModelConfig, error) {
	if asset == nil {
		return nil, fmt.Errorf("judge model asset is nil")
	}
	spec := asset.Spec
	if spec == nil {
		spec = map[string]any{}
	}

	provider := strings.ToLower(strings.TrimSpace(specString(spec, "provider")))
	protoStr := strings.ToLower(strings.TrimSpace(firstNonEmpty(
		specString(spec, "protocol"),
		specString(spec, "upstream_protocol"),
	)))
	switch protoStr {
	case "openai":
		protoStr = string(gateway.ProtocolOpenAIChat)
	case "responses":
		protoStr = string(gateway.ProtocolOpenAIResponses)
	case "anthropic":
		protoStr = string(gateway.ProtocolAnthropicMessages)
	case "":
		protoStr = domain.InferClientProtocol(provider + " " + asset.ID)
	}

	proto := gateway.Protocol(protoStr)
	if !proto.Valid() {
		return nil, fmt.Errorf("unsupported judge model protocol %q for asset %q", protoStr, asset.ID)
	}

	rawBaseURL := firstNonEmpty(specString(spec, "base_url"), specString(spec, "upstream_base_url"))
	explicitBaseURL := rawBaseURL != ""
	if rawBaseURL == "" {
		if proto == gateway.ProtocolAnthropicMessages {
			rawBaseURL = "https://api.anthropic.com"
		} else {
			rawBaseURL = "https://api.openai.com/v1"
		}
	}
	baseURL := rewriteDockerHostForHostCall(rawBaseURL)
	endpointURL := buildEndpointURL(baseURL, proto)

	apiKey := resolveAPIKey(specString(spec, "api_key"), specString(spec, "api_key_env"), proto, !explicitBaseURL)

	upstreamModel := firstNonEmpty(specString(spec, "upstream_model"), specString(spec, "model"), asset.ID)
	reasoningEffort := strings.TrimSpace(specString(spec, "reasoning_effort"))
	var maxOutputTokens int
	if v, ok := spec["max_output_tokens"]; ok {
		switch n := v.(type) {
		case int:
			maxOutputTokens = n
		case int64:
			maxOutputTokens = int(n)
		case float64:
			maxOutputTokens = int(n)
		}
	}

	headers := map[string]string{}
	if rawHdrs, ok := spec["headers"].(map[string]any); ok {
		for k, v := range rawHdrs {
			if sv, ok := v.(string); ok && strings.TrimSpace(k) != "" && strings.TrimSpace(sv) != "" {
				headers[strings.TrimSpace(k)] = os.ExpandEnv(strings.TrimSpace(sv))
			}
		}
	}

	return &resolvedModelConfig{
		AssetID:         asset.ID,
		Protocol:        proto,
		BaseURL:         baseURL,
		EndpointURL:     endpointURL,
		APIKey:          apiKey,
		UpstreamModel:   upstreamModel,
		ReasoningEffort: reasoningEffort,
		MaxOutputTokens: maxOutputTokens,
		Headers:         headers,
	}, nil
}

func resolveAPIKey(apiKey, apiKeyEnv string, proto gateway.Protocol, allowDefaultEnv bool) string {
	if strings.TrimSpace(apiKey) != "" {
		return os.ExpandEnv(strings.TrimSpace(apiKey))
	}
	if strings.TrimSpace(apiKeyEnv) != "" {
		return os.Getenv(strings.TrimSpace(apiKeyEnv))
	}
	if allowDefaultEnv {
		if proto == gateway.ProtocolAnthropicMessages {
			return os.Getenv("ANTHROPIC_API_KEY")
		}
		return os.Getenv("OPENAI_API_KEY")
	}
	return ""
}

// rewriteDockerHostForHostCall rewrites host.docker.internal -> 127.0.0.1 for host-side LLM judge calls.
func rewriteDockerHostForHostCall(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return trimmed
	}
	if strings.EqualFold(u.Hostname(), "host.docker.internal") {
		if port := u.Port(); port != "" {
			u.Host = "127.0.0.1:" + port
		} else {
			u.Host = "127.0.0.1"
		}
		return u.String()
	}
	return trimmed
}

func buildEndpointURL(baseURL string, proto gateway.Protocol) string {
	base := strings.TrimRight(baseURL, "/")
	switch proto {
	case gateway.ProtocolOpenAIChat:
		if strings.HasSuffix(base, "/chat/completions") {
			return base
		}
		if strings.HasSuffix(base, "/v1") {
			return base + "/chat/completions"
		}
		return base + "/v1/chat/completions"
	case gateway.ProtocolOpenAIResponses:
		if strings.HasSuffix(base, "/responses") {
			return base
		}
		if strings.HasSuffix(base, "/v1") {
			return base + "/responses"
		}
		return base + "/v1/responses"
	case gateway.ProtocolAnthropicMessages:
		if strings.HasSuffix(base, "/messages") {
			return base
		}
		if strings.HasSuffix(base, "/v1") {
			return base + "/messages"
		}
		return base + "/v1/messages"
	default:
		return base
	}
}

func (j *Judge) callModel(ctx context.Context, cfg *resolvedModelConfig, sysPrompt, userPrompt string) (string, error) {
	timeout := j.CallTimeout
	if timeout <= 0 {
		timeout = DefaultCallTimeout
	}
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	maxTokens := j.MaxTokens
	if maxTokens <= 0 && cfg != nil && cfg.MaxOutputTokens > 0 {
		maxTokens = cfg.MaxOutputTokens
	}

	var payload map[string]any
	switch cfg.Protocol {
	case gateway.ProtocolOpenAIChat:
		payload = map[string]any{
			"model":       cfg.UpstreamModel,
			"temperature": 0,
			"stream":      false,
			"messages": []map[string]string{
				{"role": "system", "content": sysPrompt},
				{"role": "user", "content": userPrompt},
			},
		}
		if maxTokens > 0 {
			payload["max_tokens"] = maxTokens
		}
		if cfg.ReasoningEffort != "" {
			payload["reasoning_effort"] = cfg.ReasoningEffort
		}
	case gateway.ProtocolOpenAIResponses:
		payload = map[string]any{
			"model":        cfg.UpstreamModel,
			"instructions": sysPrompt,
			"input":        userPrompt,
			"stream":       false,
		}
		if maxTokens > 0 {
			payload["max_output_tokens"] = maxTokens
		}
		if cfg.ReasoningEffort != "" && cfg.ReasoningEffort != "none" {
			payload["reasoning"] = map[string]any{"effort": cfg.ReasoningEffort}
		}
	case gateway.ProtocolAnthropicMessages:
		anthMax := maxTokens
		if anthMax <= 0 {
			anthMax = DefaultAnthropicMaxTokens
		}
		payload = map[string]any{
			"model":       cfg.UpstreamModel,
			"system":      sysPrompt,
			"temperature": 0,
			"max_tokens":  anthMax,
			"stream":      false,
			"messages": []map[string]string{
				{"role": "user", "content": userPrompt},
			},
		}
	default:
		return "", fmt.Errorf("unsupported protocol %q", cfg.Protocol)
	}

	reqBody, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("marshal judge request: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(callCtx, http.MethodPost, cfg.EndpointURL, bytes.NewReader(reqBody))
	if err != nil {
		return "", fmt.Errorf("build judge HTTP request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json, text/event-stream")
	if cfg.Protocol == gateway.ProtocolAnthropicMessages {
		httpReq.Header.Set("anthropic-version", "2023-06-01")
		if cfg.APIKey != "" {
			httpReq.Header.Set("x-api-key", cfg.APIKey)
		}
	} else if cfg.APIKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+cfg.APIKey)
	}
	for k, v := range cfg.Headers {
		httpReq.Header.Set(k, v)
	}

	client := j.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: timeout + 5*time.Second}
	}

	resp, err := client.Do(httpReq)
	if err != nil {
		return "", fmt.Errorf("judge request to %s failed: %w", cfg.EndpointURL, err)
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return "", fmt.Errorf("read judge response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("judge upstream HTTP %d: %s", resp.StatusCode, extractUpstreamError(respBytes))
	}

	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if strings.Contains(ct, "text/event-stream") {
		text := extractTextFromSSE(cfg.Protocol, respBytes)
		if strings.TrimSpace(text) == "" {
			return "", fmt.Errorf("empty text in judge SSE response")
		}
		return text, nil
	}

	text, err := extractTextFromJSON(cfg.Protocol, respBytes)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(text) == "" {
		return "", fmt.Errorf("judge model returned empty content")
	}
	return text, nil
}

func extractTextFromJSON(proto gateway.Protocol, body []byte) (string, error) {
	switch proto {
	case gateway.ProtocolOpenAIChat:
		var parsed struct {
			Choices []struct {
				Message struct {
					Content json.RawMessage `json:"content"`
				} `json:"message"`
			} `json:"choices"`
		}
		if err := json.Unmarshal(body, &parsed); err != nil {
			return "", fmt.Errorf("decode openai_chat response: %w", err)
		}
		if len(parsed.Choices) == 0 {
			return "", fmt.Errorf("openai_chat response has no choices")
		}
		raw := bytes.TrimSpace(parsed.Choices[0].Message.Content)
		if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
			return "", nil
		}
		var s string
		if err := json.Unmarshal(raw, &s); err == nil {
			return s, nil
		}
		var parts []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if err := json.Unmarshal(raw, &parts); err == nil {
			var sb strings.Builder
			for _, p := range parts {
				if p.Type == "" || p.Type == "text" || p.Type == "output_text" {
					sb.WriteString(p.Text)
				}
			}
			return sb.String(), nil
		}
		return "", fmt.Errorf("unsupported openai_chat message content format")

	case gateway.ProtocolOpenAIResponses:
		var parsed struct {
			OutputText string `json:"output_text"`
			Output     []struct {
				Type    string `json:"type"`
				Content []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
			} `json:"output"`
		}
		if err := json.Unmarshal(body, &parsed); err != nil {
			return "", fmt.Errorf("decode openai_responses response: %w", err)
		}
		if strings.TrimSpace(parsed.OutputText) != "" {
			return parsed.OutputText, nil
		}
		var sb strings.Builder
		for _, item := range parsed.Output {
			for _, c := range item.Content {
				if c.Type == "output_text" || c.Type == "text" {
					sb.WriteString(c.Text)
				}
			}
		}
		return sb.String(), nil

	case gateway.ProtocolAnthropicMessages:
		var parsed struct {
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		}
		if err := json.Unmarshal(body, &parsed); err != nil {
			return "", fmt.Errorf("decode anthropic_messages response: %w", err)
		}
		var sb strings.Builder
		for _, block := range parsed.Content {
			if block.Type == "text" {
				sb.WriteString(block.Text)
			}
		}
		return sb.String(), nil

	default:
		return "", fmt.Errorf("unsupported protocol %q", proto)
	}
}

func extractTextFromSSE(proto gateway.Protocol, body []byte) string {
	var sb strings.Builder
	scanner := bufio.NewScanner(bytes.NewReader(body))
	scanner.Buffer(make([]byte, 0, 64*1024), 2*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "" || data == "[DONE]" {
			continue
		}
		switch proto {
		case gateway.ProtocolOpenAIChat:
			var chunk struct {
				Choices []struct {
					Delta struct {
						Content string `json:"content"`
					} `json:"delta"`
				} `json:"choices"`
			}
			if json.Unmarshal([]byte(data), &chunk) == nil && len(chunk.Choices) > 0 {
				sb.WriteString(chunk.Choices[0].Delta.Content)
			}
		case gateway.ProtocolOpenAIResponses:
			var ev struct {
				Type  string `json:"type"`
				Delta string `json:"delta"`
			}
			if json.Unmarshal([]byte(data), &ev) == nil && ev.Type == "response.output_text.delta" {
				sb.WriteString(ev.Delta)
			}
		case gateway.ProtocolAnthropicMessages:
			var ev struct {
				Type  string `json:"type"`
				Delta struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"delta"`
			}
			if json.Unmarshal([]byte(data), &ev) == nil && ev.Type == "content_block_delta" && ev.Delta.Type == "text_delta" {
				sb.WriteString(ev.Delta.Text)
			}
		}
	}
	return sb.String()
}

func extractUpstreamError(body []byte) string {
	var parsed struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
		Message string `json:"message"`
	}
	if json.Unmarshal(body, &parsed) == nil {
		if msg := strings.TrimSpace(firstNonEmpty(parsed.Error.Message, parsed.Message)); msg != "" {
			return msg
		}
	}
	s := strings.TrimSpace(string(body))
	if len(s) > 300 {
		s = s[:300] + "..."
	}
	if s == "" {
		return "empty error body"
	}
	return s
}

// --- Resilient JSON Extraction & Response Parsing ---

type rubricPayload struct {
	Passed    *bool              `json:"passed"`
	Score     float64            `json:"score"`
	Metrics   map[string]float64 `json:"metrics"`
	Rationale string             `json:"rationale"`
}

type structuredRubricPayload struct {
	Passed    *bool                      `json:"passed"`
	Score     *float64                   `json:"score"`
	Metrics   map[string]json.RawMessage `json:"metrics"`
	Rationale string                     `json:"rationale"`
}

type pairwisePayload struct {
	Winner    string `json:"winner"`
	Rationale string `json:"rationale"`
}

func parseRubricResponse(raw string) (*rubricPayload, error) {
	jsonBytes, err := extractJSONObject(raw)
	if err != nil {
		return nil, err
	}
	var out rubricPayload
	if err := json.Unmarshal(jsonBytes, &out); err != nil {
		return nil, fmt.Errorf("invalid rubric JSON: %w", err)
	}
	return &out, nil
}

func parseStructuredRubricResponse(
	raw string,
	dims []domain.EvalMetricSpec,
	evaluatorID string,
) (map[string]domain.MetricValue, *float64, *bool, string, error) {
	jsonBytes, err := extractJSONObject(raw)
	if err != nil {
		return nil, nil, nil, "", err
	}
	var payload structuredRubricPayload
	if err := json.Unmarshal(jsonBytes, &payload); err != nil {
		return nil, nil, nil, "", fmt.Errorf("invalid structured rubric JSON: %w", err)
	}

	rawByLower := make(map[string]json.RawMessage, len(payload.Metrics))
	for k, v := range payload.Metrics {
		if lk := strings.ToLower(strings.TrimSpace(k)); lk != "" {
			rawByLower[lk] = v
		}
	}

	metrics := make(map[string]domain.MetricValue, len(dims))
	hasGate := false
	allGatesPassed := true
	var numSum float64
	var numCount int

	for _, dim := range dims {
		name := strings.TrimSpace(dim.Name)
		if name == "" {
			continue
		}
		if dim.IsGate {
			hasGate = true
		}

		rawVal, ok := payload.Metrics[name]
		if !ok {
			rawVal, ok = rawByLower[strings.ToLower(name)]
		}
		trimmedVal := bytes.TrimSpace(rawVal)
		if !ok || len(trimmedVal) == 0 || bytes.Equal(trimmedVal, []byte("null")) {
			if dim.IsGate {
				allGatesPassed = false
			}
			continue
		}

		kind := strings.ToLower(strings.TrimSpace(dim.Kind))
		if kind == "" {
			if len(dim.Categories) > 0 {
				kind = "category"
			} else {
				kind = "number"
			}
		}

		dimCopy := dim
		switch kind {
		case "bool":
			b, valid := parseBoolMetricJSON(trimmedVal)
			if !valid {
				if dim.IsGate {
					allGatesPassed = false
				}
				continue
			}
			mv := domain.ApplyMetricSpecDefaults(domain.BoolMetric(b), &dimCopy)
			mv.EvaluatorID = evaluatorID
			metrics[name] = mv
			if dim.IsGate && !b {
				allGatesPassed = false
			}

		case "number":
			num, valid := parseNumberMetricJSON(trimmedVal)
			if !valid || math.IsNaN(num) || math.IsInf(num, 0) {
				continue
			}
			if dim.Min != nil && num < *dim.Min {
				num = *dim.Min
			}
			if dim.Max != nil && num > *dim.Max {
				num = *dim.Max
			}
			mv := domain.ApplyMetricSpecDefaults(domain.NumberMetric(num), &dimCopy)
			mv.EvaluatorID = evaluatorID
			metrics[name] = mv
			if !dim.IsGate {
				numSum += num
				numCount++
			}

		case "category":
			s, valid := parseStringMetricJSON(trimmedVal)
			s = strings.TrimSpace(s)
			if !valid || s == "" {
				continue
			}
			if len(dim.Categories) > 0 {
				matched, okCat := matchAllowedCategory(s, dim.Categories)
				if !okCat {
					continue
				}
				s = matched
			}
			mv := domain.ApplyMetricSpecDefaults(domain.CategoryMetric(s), &dimCopy)
			mv.EvaluatorID = evaluatorID
			metrics[name] = mv

		case "text":
			s, valid := parseStringMetricJSON(trimmedVal)
			s = strings.TrimSpace(s)
			if !valid || s == "" {
				continue
			}
			mv := domain.ApplyMetricSpecDefaults(domain.TextMetric(s), &dimCopy)
			mv.EvaluatorID = evaluatorID
			metrics[name] = mv
		}
	}

	var passed *bool
	if hasGate {
		p := allGatesPassed
		passed = &p
	} else if payload.Passed != nil {
		p := *payload.Passed
		passed = &p
	}

	var score *float64
	if payload.Score != nil && !math.IsNaN(*payload.Score) && !math.IsInf(*payload.Score, 0) {
		sc := *payload.Score
		score = &sc
	} else if numCount > 0 {
		sc := math.Round((numSum/float64(numCount))*10000) / 10000
		score = &sc
	}

	if len(metrics) == 0 {
		metrics = nil
	}
	return metrics, score, passed, payload.Rationale, nil
}

func parseBoolMetricJSON(raw []byte) (bool, bool) {
	var b bool
	if err := json.Unmarshal(raw, &b); err == nil {
		return b, true
	}
	var mv domain.MetricValue
	if err := json.Unmarshal(raw, &mv); err == nil && mv.Bool != nil {
		return *mv.Bool, true
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		switch strings.ToLower(strings.TrimSpace(s)) {
		case "true", "yes", "1", "pass", "passed":
			return true, true
		case "false", "no", "0", "fail", "failed":
			return false, true
		}
	}
	var n float64
	if err := json.Unmarshal(raw, &n); err == nil {
		if n == 1 {
			return true, true
		}
		if n == 0 {
			return false, true
		}
	}
	return false, false
}

func parseNumberMetricJSON(raw []byte) (float64, bool) {
	var n float64
	if err := json.Unmarshal(raw, &n); err == nil {
		return n, true
	}
	var mv domain.MetricValue
	if err := json.Unmarshal(raw, &mv); err == nil && mv.Number != nil {
		return *mv.Number, true
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		var parsed float64
		if _, err := fmt.Sscanf(strings.TrimSpace(s), "%f", &parsed); err == nil {
			return parsed, true
		}
	}
	return 0, false
}

func parseStringMetricJSON(raw []byte) (string, bool) {
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s, true
	}
	var mv domain.MetricValue
	if err := json.Unmarshal(raw, &mv); err == nil && strings.TrimSpace(mv.Text) != "" {
		return mv.Text, true
	}
	return "", false
}

func matchAllowedCategory(candidate string, allowed []string) (string, bool) {
	cand := strings.TrimSpace(candidate)
	for _, a := range allowed {
		if strings.EqualFold(cand, strings.TrimSpace(a)) {
			return strings.TrimSpace(a), true
		}
	}
	norm := func(s string) string {
		s = strings.ToLower(strings.TrimSpace(s))
		s = strings.ReplaceAll(s, "-", "_")
		s = strings.ReplaceAll(s, " ", "_")
		return s
	}
	candNorm := norm(cand)
	for _, a := range allowed {
		if norm(a) == candNorm {
			return strings.TrimSpace(a), true
		}
	}
	return "", false
}

func parsePairwiseResponse(raw string) (*pairwisePayload, error) {
	jsonBytes, err := extractJSONObject(raw)
	if err != nil {
		return nil, err
	}
	var out pairwisePayload
	if err := json.Unmarshal(jsonBytes, &out); err != nil {
		return nil, fmt.Errorf("invalid pairwise JSON: %w", err)
	}
	winner, ok := normalizeWinner(out.Winner)
	if !ok {
		return nil, fmt.Errorf("invalid pairwise winner %q (expected a, b, tie, or both_bad)", out.Winner)
	}
	out.Winner = winner
	return &out, nil
}

func normalizeWinner(raw string) (string, bool) {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.ReplaceAll(s, "-", "_")
	s = strings.ReplaceAll(s, " ", "_")
	switch s {
	case "a", "candidate_a", "1":
		return "a", true
	case "b", "candidate_b", "2":
		return "b", true
	case "tie", "draw", "equal":
		return "tie", true
	case "both_bad", "neither", "both_poor", "none":
		return "both_bad", true
	default:
		return "", false
	}
}

// extractJSONObject strips optional <think> blocks and markdown code fences, then extracts
// the first balanced JSON object from raw model output.
func extractJSONObject(raw string) ([]byte, error) {
	cleaned := stripThinkBlocks(strings.TrimSpace(raw))
	if cleaned == "" {
		return nil, fmt.Errorf("empty judge response")
	}

	// Fast path: raw string is already valid JSON object.
	if strings.HasPrefix(cleaned, "{") && json.Valid([]byte(cleaned)) {
		return []byte(cleaned), nil
	}

	// Try fenced markdown code blocks first (```json ... ``` or ``` ... ```).
	rest := cleaned
	for {
		idx := strings.Index(rest, "```")
		if idx < 0 {
			break
		}
		after := rest[idx+3:]
		nl := strings.IndexByte(after, '\n')
		if nl < 0 {
			break
		}
		body := after[nl+1:]
		end := strings.Index(body, "```")
		if end < 0 {
			break
		}
		block := strings.TrimSpace(body[:end])
		if obj, ok := findBalancedJSONObject(block); ok {
			return []byte(obj), nil
		}
		rest = body[end+3:]
	}

	// Fallback: scan full cleaned text for a balanced JSON object.
	if obj, ok := findBalancedJSONObject(cleaned); ok {
		return []byte(obj), nil
	}

	snippet := cleaned
	if len(snippet) > 200 {
		snippet = snippet[:200] + "..."
	}
	return nil, fmt.Errorf("no valid JSON object found in response: %q", snippet)
}

func stripThinkBlocks(s string) string {
	for {
		lower := strings.ToLower(s)
		start := strings.Index(lower, "<think>")
		if start < 0 {
			return s
		}
		end := strings.Index(lower[start:], "</think>")
		if end < 0 {
			return strings.TrimSpace(s[:start])
		}
		s = strings.TrimSpace(s[:start] + " " + s[start+end+len("</think>"):])
	}
}

func findBalancedJSONObject(s string) (string, bool) {
	for start := 0; start < len(s); start++ {
		if s[start] != '{' {
			continue
		}
		depth := 0
		inStr := false
		escaped := false
		for i := start; i < len(s); i++ {
			ch := s[i]
			if inStr {
				if escaped {
					escaped = false
					continue
				}
				if ch == '\\' {
					escaped = true
					continue
				}
				if ch == '"' {
					inStr = false
				}
				continue
			}
			switch ch {
			case '"':
				inStr = true
			case '{':
				depth++
			case '}':
				depth--
				if depth == 0 {
					cand := s[start : i+1]
					if json.Valid([]byte(cand)) {
						return cand, true
					}
					break
				}
			}
		}
	}
	return "", false
}

// --- Helpers ---

func (j *Judge) effectiveMaxDeliverableBytes() int {
	if j != nil && j.MaxDeliverableBytes > 0 {
		return j.MaxDeliverableBytes
	}
	return DefaultMaxDeliverableBytes
}

func clamp01(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0.0
	}
	if v < 0.0 {
		return 0.0
	}
	if v > 1.0 {
		return 1.0
	}
	return math.Round(v*10000) / 10000
}

func normalizeLegacyMetrics(in map[string]float64, evaluatorID string) map[string]domain.MetricValue {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]domain.MetricValue, len(in))
	for k, v := range in {
		key := strings.ToLower(strings.TrimSpace(k))
		if key == "" || math.IsNaN(v) || math.IsInf(v, 0) {
			continue
		}
		mv := domain.NumberMetric(clamp01(v))
		mv.EvaluatorID = evaluatorID
		out[key] = mv
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func specString(spec map[string]any, key string) string {
	if spec == nil {
		return ""
	}
	if v, ok := spec[key]; ok {
		if s, ok := v.(string); ok {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func shortID() string {
	return strings.ReplaceAll(uuid.NewString(), "-", "")[:10]
}
