package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/prismbench/prismbench/internal/analytics"
	"github.com/prismbench/prismbench/internal/compiler"
	"github.com/prismbench/prismbench/internal/domain"
	"gopkg.in/yaml.v3"
)

const maxAssistantToolPayloadChars = 28000

type assistantToolResult struct {
	OK            bool              `json:"ok"`
	Text          string            `json:"text"`
	Summary       string            `json:"summary"`
	ApproxTokens  int               `json:"approx_tokens"`
	DurationMS    int64             `json:"duration_ms"`
	DraftCard     map[string]any    `json:"draft_card,omitempty"`
	ChartCard     map[string]any    `json:"chart_card,omitempty"`
	Figures       []AssistantFigure `json:"figures,omitempty"`
	ActionReceipt map[string]any    `json:"action_receipt,omitempty"`
}

type assistantToolSpec struct {
	Name        string         `json:"name"`
	Source      string         `json:"source"`   // "prismbench" | "prismtraj"
	Category    string         `json:"category"` // "read" | "draft" | "ops" | "high_risk"
	HighRisk    bool           `json:"high_risk"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"input_schema"`
	Handler     func(ctx context.Context, rawArgs json.RawMessage) assistantToolResult
	ImpactFn    func(ctx context.Context, rawArgs json.RawMessage) string
}

func okToolResult(data any, summary string) assistantToolResult {
	b, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return errToolResult("marshal result: " + err.Error())
	}
	text := string(b)
	if len(text) > maxAssistantToolPayloadChars {
		text = text[:maxAssistantToolPayloadChars] + "\n... [truncated; use narrower filters or pagination]"
	}
	return assistantToolResult{
		OK:           true,
		Text:         text,
		Summary:      summary,
		ApproxTokens: int(math.Ceil(float64(len(text)) / 3.5)),
	}
}

func errToolResult(msg string) assistantToolResult {
	b, _ := json.Marshal(map[string]any{"error": msg})
	s := string(b)
	return assistantToolResult{
		OK:           false,
		Text:         s,
		Summary:      msg,
		ApproxTokens: int(math.Ceil(float64(len(s)) / 3.5)),
	}
}

func (s *Server) buildAssistantTools() []assistantToolSpec {
	base := []assistantToolSpec{
		// --- 1. Assets & Benchmark Groups (Read-Only) ---
		{
			Name:        "list_assets",
			Source:      "prismbench",
			Category:    "read",
			Description: "List registered PrismBench assets (models, harnesses, harness_presets, prompts, contexts, toolsets, mcp, net_profiles, benchmarks). Use before drafting experiments to verify exact asset IDs.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"kind": map[string]any{
						"type":        "string",
						"description": "Optional asset kind filter: model, harness, harness_preset, prompt, context, toolset, mcp, net_profile, benchmark",
					},
					"q": map[string]any{
						"type":        "string",
						"description": "Optional substring search across id, name, description, and tags",
					},
					"tag": map[string]any{
						"type":        "string",
						"description": "Optional tag filter",
					},
				},
			},
			Handler: s.toolListAssets,
		},
		{
			Name:        "get_asset",
			Source:      "prismbench",
			Category:    "read",
			Description: "Inspect the full declarative spec of a single PrismBench asset (e.g. harness configurable params & built-in presets, model pricing & protocol, benchmark supports_no_harness).",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"kind", "id"},
				"properties": map[string]any{
					"kind": map[string]any{"type": "string"},
					"id":   map[string]any{"type": "string"},
				},
			},
			Handler: s.toolGetAsset,
		},
		{
			Name:        "list_benchmark_groups",
			Source:      "prismbench",
			Category:    "read",
			Description: "List saved benchmark suites / groups (e.g. curated task subsets) with their task_ids.",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
			Handler: s.toolListBenchmarkGroups,
		},

		// --- 2. Jobs & Cross-Experiment Analytics (Read-Only) ---
		{
			Name:        "list_jobs",
			Source:      "prismbench",
			Category:    "read",
			Description: "List PrismBench experiment jobs (most recent first) with status, pass counts, cost, tokens, and timestamps.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"status": map[string]any{
						"type":        "string",
						"description": "Optional filter: running, pending, paused, completed, failed, cancelled",
					},
					"limit": map[string]any{
						"type":        "integer",
						"description": "Maximum jobs to return (default 20, max 100)",
					},
				},
			},
			Handler: s.toolListJobs,
		},
		{
			Name:        "get_job_detail",
			Source:      "prismbench",
			Category:    "read",
			Description: "Get full metadata and per-trial status/metrics table for one experiment job, including last trace activity age and harness.log tail for failed/running trials.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"job_id"},
				"properties": map[string]any{
					"job_id": map[string]any{"type": "string"},
				},
			},
			Handler: s.toolGetJobDetail,
		},
		{
			Name:        "aggregate_analytics",
			Source:      "prismbench",
			Category:    "read",
			Description: "Run multi-experiment cross-job analytics aggregation (union or intersection benchmark alignment, composable multi-axis group_by such as ['harness','model']).",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"job_ids"},
				"properties": map[string]any{
					"job_ids": map[string]any{
						"type":  "array",
						"items": map[string]any{"type": "string"},
					},
					"benchmark_align": map[string]any{
						"type":        "string",
						"enum":        []string{"union", "intersection"},
						"description": "union (all tasks) or intersection (common tasks only)",
					},
					"group_by": map[string]any{
						"type":        "array",
						"items":       map[string]any{"type": "string"},
						"description": "Optional grouping axes, e.g. ['harness','model'] or ['job']",
					},
				},
			},
			Handler: s.toolAggregateAnalytics,
		},

		// --- 3. Experiment Drafting (Validated Draft Only — User Manually Loads into Builder) ---
		{
			Name:        "draft_experiment",
			Source:      "prismbench",
			Category:    "draft",
			Description: "Validate and compile an experiment draft against PrismBench's real compiler without launching it. Produces an interactive Draft Card that the user can click 'Load into Builder' to review and run manually. ALWAYS call list_assets first so every asset ID exists.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"name":                map[string]any{"type": "string", "description": "Optional experiment name (leave empty if user has not decided)"},
					"description":         map[string]any{"type": "string"},
					"repeats":             map[string]any{"type": "integer", "description": "Optional repeats (Pass@k, >= 1)"},
					"concurrency":         map[string]any{"type": "integer", "description": "Optional concurrency (0 = unlimited)"},
					"models":              map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Uniform model asset IDs"},
					"model_slots":         map[string]any{"type": "object", "description": "Optional per-role model slots map, e.g. {\"primary\":[\"m1\"],\"looper\":[\"m2\"]}"},
					"harnesses":           map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Harness asset IDs"},
					"harness_params":      map[string]any{"type": "object", "description": "Optional harness_id -> { param_name: [val1, val2] } sweep map"},
					"benchmarks":          map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Benchmark task IDs"},
					"benchmark_group_ids": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Optional saved benchmark group IDs whose tasks will be merged into benchmarks"},
					"net_profiles":        map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Network profile asset IDs"},
					"toolsets":            map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Toolset IDs to mount in every trial"},
					"ablate_toolsets":     map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Toolset IDs to ablate (± off/on)"},
					"mcps":                map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "MCP asset IDs to mount"},
					"prompts":             map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Prompt asset IDs to mount"},
					"contexts":            map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Context asset IDs to mount"},
					"budget": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"max_turns":        map[string]any{"type": "integer"},
							"max_tokens":       map[string]any{"type": "integer"},
							"max_cost":         map[string]any{"type": "number"},
							"wall_timeout_sec": map[string]any{"type": "integer"},
							"token_accounting": map[string]any{"type": "string", "enum": []string{"billable", "total"}},
						},
					},
					"job_budget": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"total_max_tokens": map[string]any{"type": "integer"},
							"total_max_cost":   map[string]any{"type": "number"},
						},
					},
					"preemption": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"time_slice_sec":    map[string]any{"type": "integer"},
							"auto_retry_errors": map[string]any{"type": "boolean"},
							"max_error_retries": map[string]any{"type": "integer"},
						},
					},
					"exclude": map[string]any{
						"type":  "array",
						"items": map[string]any{"type": "object"},
					},
					"yaml": map[string]any{"type": "string", "description": "Alternative raw experiment.yaml string"},
				},
			},
			Handler: s.toolDraftExperiment,
		},

		// --- 4. Reversible Lifecycle Ops (Direct Execution) ---
		{
			Name:        "pause_job",
			Source:      "prismbench",
			Category:    "ops",
			Description: "Pause an active running experiment job (cooperatively pauses running trials and halts pending dispatch).",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"job_id"},
				"properties": map[string]any{
					"job_id": map[string]any{"type": "string"},
				},
			},
			Handler: s.toolPauseJob,
		},
		{
			Name:        "resume_job",
			Source:      "prismbench",
			Category:    "ops",
			Description: "Resume a paused experiment job.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"job_id"},
				"properties": map[string]any{
					"job_id": map[string]any{"type": "string"},
				},
			},
			Handler: s.toolResumeJob,
		},
		{
			Name:        "pause_trial",
			Source:      "prismbench",
			Category:    "ops",
			Description: "Pause a single running trial.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"trial_id"},
				"properties": map[string]any{
					"trial_id": map[string]any{"type": "string"},
				},
			},
			Handler: s.toolPauseTrial,
		},
		{
			Name:        "resume_trial",
			Source:      "prismbench",
			Category:    "ops",
			Description: "Resume a single paused trial.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"trial_id"},
				"properties": map[string]any{
					"trial_id": map[string]any{"type": "string"},
				},
			},
			Handler: s.toolResumeTrial,
		},
		{
			Name:        "retry_trial",
			Source:      "prismbench",
			Category:    "ops",
			Description: "Reset and re-run a single terminal trial (completed, failed, or cancelled).",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"trial_id"},
				"properties": map[string]any{
					"trial_id": map[string]any{"type": "string"},
				},
			},
			Handler: s.toolRetryTrial,
		},
		{
			Name:        "retry_failed_trials",
			Source:      "prismbench",
			Category:    "ops",
			Description: "Retry failed/cancelled (and optionally timed-out or explicitly listed) trials of a terminal job while preserving already passed trials.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"job_id"},
				"properties": map[string]any{
					"job_id":          map[string]any{"type": "string"},
					"trial_ids":       map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"include_timeout": map[string]any{"type": "boolean"},
				},
			},
			Handler: s.toolRetryFailedTrials,
		},

		// --- 5. High-Risk Lifecycle Ops (Mandatory Human Approval Gate) ---
		{
			Name:        "cancel_job",
			Source:      "prismbench",
			Category:    "high_risk",
			HighRisk:    true,
			Description: "Terminate an entire running or paused experiment job and stop all active trial containers. Requires explicit user confirmation.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"job_id"},
				"properties": map[string]any{
					"job_id": map[string]any{"type": "string"},
					"reason": map[string]any{"type": "string", "description": "Short explanation shown to the user on the approval card"},
				},
			},
			Handler:  s.toolCancelJob,
			ImpactFn: s.impactCancelJob,
		},
		{
			Name:        "cancel_trial",
			Source:      "prismbench",
			Category:    "high_risk",
			HighRisk:    true,
			Description: "Terminate a single active trial and stop its containers without affecting sibling trials. Requires explicit user confirmation.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"trial_id"},
				"properties": map[string]any{
					"trial_id": map[string]any{"type": "string"},
					"reason":   map[string]any{"type": "string", "description": "Short explanation shown to the user on the approval card"},
				},
			},
			Handler:  s.toolCancelTrial,
			ImpactFn: s.impactCancelTrial,
		},

		// --- 6. PrismTraj Deep Trajectory Tools (Transparent Bridge, Zero Wheel Reinvention) ---
		{
			Name:        "traj_get_trial_digest",
			Source:      "prismtraj",
			Category:    "read",
			Description: "Get a compact, token-budgeted deep trajectory digest for a trial via PrismTraj (conversation outline, tool summary, issues, outcome). Always call this FIRST before reading raw message windows.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"trial_id"},
				"properties": map[string]any{
					"trial_id":       map[string]any{"type": "string"},
					"conv_id":        map[string]any{"type": "string"},
					"outline_offset": map[string]any{"type": "integer"},
					"outline_limit":  map[string]any{"type": "integer"},
				},
			},
			Handler: s.makePrismTrajTrialTool("get_trial_digest"),
		},
		{
			Name:        "traj_list_conversations",
			Source:      "prismtraj",
			Category:    "read",
			Description: "List all conversation threads / subagent trees inside a trial via PrismTraj.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"trial_id"},
				"properties": map[string]any{
					"trial_id": map[string]any{"type": "string"},
				},
			},
			Handler: s.makePrismTrajTrialTool("list_conversations"),
		},
		{
			Name:        "traj_get_conversation_outline",
			Source:      "prismtraj",
			Category:    "read",
			Description: "Get turn-by-turn outline of a conversation in a trial (optionally filtering only_errors=true) via PrismTraj.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"trial_id"},
				"properties": map[string]any{
					"trial_id":    map[string]any{"type": "string"},
					"conv_id":     map[string]any{"type": "string"},
					"offset":      map[string]any{"type": "integer"},
					"limit":       map[string]any{"type": "integer"},
					"only_errors": map[string]any{"type": "boolean"},
				},
			},
			Handler: s.makePrismTrajTrialTool("get_conversation_outline"),
		},
		{
			Name:        "traj_get_message_window",
			Source:      "prismtraj",
			Category:    "read",
			Description: "Read a focused window of messages around a specific turn or msg_ref inside a trial via PrismTraj.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"trial_id"},
				"properties": map[string]any{
					"trial_id":            map[string]any{"type": "string"},
					"turn":                map[string]any{"type": "integer"},
					"msg_ref":             map[string]any{"type": "string"},
					"conv_id":             map[string]any{"type": "string"},
					"before":              map[string]any{"type": "integer"},
					"after":               map[string]any{"type": "integer"},
					"include_thinking":    map[string]any{"type": "boolean"},
					"include_tool_output": map[string]any{"type": "boolean"},
					"max_chars":           map[string]any{"type": "integer"},
				},
			},
			Handler: s.makePrismTrajTrialTool("get_message_window"),
		},
		{
			Name:        "traj_get_block_content",
			Source:      "prismtraj",
			Category:    "read",
			Description: "Read a specific truncated tool output, code block, or message block by block_ref or msg_ref+block_index via PrismTraj.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"trial_id"},
				"properties": map[string]any{
					"trial_id":     map[string]any{"type": "string"},
					"block_ref":    map[string]any{"type": "string"},
					"msg_ref":      map[string]any{"type": "string"},
					"block_index":  map[string]any{"type": "integer"},
					"start_line":   map[string]any{"type": "integer"},
					"end_line":     map[string]any{"type": "integer"},
					"offset_chars": map[string]any{"type": "integer"},
					"max_chars":    map[string]any{"type": "integer"},
				},
			},
			Handler: s.makePrismTrajTrialTool("get_block_content"),
		},
		{
			Name:        "traj_get_file_diff",
			Source:      "prismtraj",
			Category:    "read",
			Description: "Inspect file modifications / diffs produced by the agent during a trial via PrismTraj.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"trial_id"},
				"properties": map[string]any{
					"trial_id":  map[string]any{"type": "string"},
					"path":      map[string]any{"type": "string"},
					"max_chars": map[string]any{"type": "integer"},
				},
			},
			Handler: s.makePrismTrajTrialTool("get_file_diff"),
		},
		{
			Name:        "traj_compare_trial_pair",
			Source:      "prismtraj",
			Category:    "read",
			Description: "Compare two trials side-by-side (divergence point, tool usage differences, outcome) via PrismTraj.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"trial_a_id", "trial_b_id"},
				"properties": map[string]any{
					"trial_a_id":    map[string]any{"type": "string"},
					"trial_b_id":    map[string]any{"type": "string"},
					"window_turns":  map[string]any{"type": "integer"},
					"include_diffs": map[string]any{"type": "boolean"},
				},
			},
			Handler: s.toolPrismTrajComparePair,
		},
		{
			Name:        "traj_search_trajectories",
			Source:      "prismtraj",
			Category:    "read",
			Description: "Full-text / regex search across trajectories of one or more PrismBench jobs (or specific trial_ids) via PrismTraj.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"query"},
				"properties": map[string]any{
					"query":       map[string]any{"type": "string"},
					"job_ids":     map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"trial_ids":   map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"regex":       map[string]any{"type": "boolean"},
					"only_errors": map[string]any{"type": "boolean"},
					"limit":       map[string]any{"type": "integer"},
				},
			},
			Handler: s.toolPrismTrajSearch,
		},
		{
			Name:        "traj_analyze_funnel",
			Source:      "prismtraj",
			Category:    "read",
			Description: "Analyze tool call funnel, Shell AST command breakdown, and failure patterns across one or more PrismBench jobs via PrismTraj.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"job_ids"},
				"properties": map[string]any{
					"job_ids":      map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"trial_ids":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"group_by":     map[string]any{"type": "string"},
					"top_k":        map[string]any{"type": "integer"},
					"include_glue": map[string]any{"type": "boolean"},
				},
			},
			Handler: s.toolPrismTrajFunnel,
		},
	}
	base = append(base, s.buildAssetFileTools()...)
	return append(base, s.buildAdvancedAnalyticsTools()...)
}

// --- PrismBench Control-Plane Tool Handlers ---

func (s *Server) toolListAssets(ctx context.Context, raw json.RawMessage) assistantToolResult {
	var args struct {
		Kind string `json:"kind"`
		Q    string `json:"q"`
		Tag  string `json:"tag"`
	}
	_ = json.Unmarshal(raw, &args)

	items, err := s.store.ListAssets(ctx, strings.TrimSpace(args.Kind))
	if err != nil {
		return errToolResult("list assets: " + err.Error())
	}

	q := strings.ToLower(strings.TrimSpace(args.Q))
	tag := strings.TrimSpace(args.Tag)
	type assetItem struct {
		Kind        string   `json:"kind"`
		ID          string   `json:"id"`
		Name        string   `json:"name"`
		Description string   `json:"description,omitempty"`
		Tags        []string `json:"tags,omitempty"`
		Highlights  any      `json:"highlights,omitempty"`
	}
	out := make([]assetItem, 0, len(items))
	for _, a := range items {
		if q != "" {
			hay := strings.ToLower(a.ID + " " + a.Name + " " + a.Description + " " + strings.Join(a.Tags, " "))
			if !strings.Contains(hay, q) {
				continue
			}
		}
		if tag != "" && !containsStringFold(a.Tags, tag) {
			continue
		}
		hi := map[string]any{}
		if a.Kind == domain.AssetKindModel && a.Spec != nil {
			for _, k := range []string{"protocol", "upstream_model", "max_concurrency"} {
				if v, ok := a.Spec[k]; ok && v != "" {
					hi[k] = v
				}
			}
		} else if a.Kind == domain.AssetKindHarness && a.Spec != nil {
			if em, ok := a.Spec["execution_mode"]; ok {
				hi["execution_mode"] = em
			}
			if params, ok := a.Spec["params"].(map[string]any); ok && len(params) > 0 {
				keys := make([]string, 0, len(params))
				for k := range params {
					keys = append(keys, k)
				}
				sort.Strings(keys)
				hi["param_keys"] = keys
			}
		} else if a.Kind == domain.AssetKindBenchmark && a.Spec != nil {
			if v, ok := a.Spec["supports_no_harness"]; ok {
				hi["supports_no_harness"] = v
			}
		}
		var highlights any
		if len(hi) > 0 {
			highlights = hi
		}
		out = append(out, assetItem{
			Kind:        a.Kind,
			ID:          a.ID,
			Name:        a.Name,
			Description: truncateText(a.Description, 140),
			Tags:        a.Tags,
			Highlights:  highlights,
		})
	}
	return okToolResult(map[string]any{
		"count": len(out),
		"items": out,
	}, fmt.Sprintf("%d assets", len(out)))
}

func (s *Server) toolGetAsset(ctx context.Context, raw json.RawMessage) assistantToolResult {
	var args struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return errToolResult("invalid arguments: " + err.Error())
	}
	a, err := s.store.GetAsset(ctx, strings.TrimSpace(args.Kind), strings.TrimSpace(args.ID))
	if err != nil {
		return errToolResult("get asset: " + err.Error())
	}
	if a == nil {
		return errToolResult(fmt.Sprintf("asset %s/%s not found", args.Kind, args.ID))
	}
	// Recursively redact api_key fields (e.g. model spec or net_profile reviewer_llm).
	sanitized := *a
	if a.Spec != nil {
		if cp, ok := sanitizeSpecRecursive(a.Spec).(map[string]any); ok {
			sanitized.Spec = cp
		}
	}
	payload := map[string]any{
		"asset": sanitized,
	}
	if root, rerr := s.resolveAssetBackingRoot(a); rerr == nil && root != nil {
		payload["backing_files_available"] = true
		payload["backing_root_type"] = root.RootType
	} else {
		payload["backing_files_available"] = false
	}
	return okToolResult(payload, fmt.Sprintf("%s/%s", a.Kind, a.ID))
}

func (s *Server) toolListBenchmarkGroups(ctx context.Context, _ json.RawMessage) assistantToolResult {
	groups, err := s.store.ListBenchmarkGroups(ctx)
	if err != nil {
		return errToolResult("list benchmark groups: " + err.Error())
	}
	return okToolResult(map[string]any{
		"count":  len(groups),
		"groups": groups,
	}, fmt.Sprintf("%d benchmark groups", len(groups)))
}

func (s *Server) toolListJobs(ctx context.Context, raw json.RawMessage) assistantToolResult {
	var args struct {
		Status string `json:"status"`
		Limit  int    `json:"limit"`
	}
	_ = json.Unmarshal(raw, &args)
	if args.Limit <= 0 {
		args.Limit = 20
	}
	if args.Limit > 100 {
		args.Limit = 100
	}

	jobs, err := s.store.ListJobs(ctx)
	if err != nil {
		return errToolResult("list jobs: " + err.Error())
	}
	filterStatus := strings.ToLower(strings.TrimSpace(args.Status))
	type jobRow struct {
		ID              string  `json:"id"`
		Name            string  `json:"name"`
		Status          string  `json:"status"`
		TotalTrials     int     `json:"total_trials"`
		CompletedTrials int     `json:"completed_trials"`
		EvaluatedTrials int     `json:"evaluated_trials,omitempty"`
		BinaryTrials    int     `json:"binary_trials,omitempty"`
		PassedTrials    int     `json:"passed_trials"`
		FailedTrials    int     `json:"failed_trials"`
		PassRatePct     float64 `json:"pass_rate_pct"`
		TotalCostNative float64 `json:"total_cost_native"`
		Currency        string  `json:"currency,omitempty"`
		TotalTokens     int     `json:"total_tokens"`
		CreatedAt       string  `json:"created_at"`
		Imported        bool    `json:"imported,omitempty"`
	}
	out := make([]jobRow, 0, min(len(jobs), args.Limit))
	for _, j := range jobs {
		if filterStatus != "" && strings.ToLower(j.Status) != filterStatus {
			continue
		}
		pr := 0.0
		if j.BinaryTrials > 0 {
			pr = math.Round((float64(j.PassedTrials)/float64(j.BinaryTrials))*1000) / 10
		} else if j.EvaluatedTrials == 0 && j.CompletedTrials > 0 && j.PassedTrials > 0 {
			pr = math.Round((float64(j.PassedTrials)/float64(j.CompletedTrials))*1000) / 10
		}
		cost := j.TotalCostNative
		if cost == 0 {
			cost = j.TotalCostUSD
		}
		imported, _ := j.Extra["imported"].(bool)
		out = append(out, jobRow{
			ID:              j.ID,
			Name:            j.Name,
			Status:          j.Status,
			TotalTrials:     j.TotalTrials,
			CompletedTrials: j.CompletedTrials,
			EvaluatedTrials: j.EvaluatedTrials,
			BinaryTrials:    j.BinaryTrials,
			PassedTrials:    j.PassedTrials,
			FailedTrials:    j.FailedTrials,
			PassRatePct:     pr,
			TotalCostNative: cost,
			Currency:        j.Currency,
			TotalTokens:     j.TotalInputTokens + j.TotalOutputTokens,
			CreatedAt:       j.CreatedAt.UTC().Format(time.RFC3339),
			Imported:        imported,
		})
		if len(out) >= args.Limit {
			break
		}
	}
	return okToolResult(map[string]any{
		"count": len(out),
		"jobs":  out,
	}, fmt.Sprintf("%d jobs", len(out)))
}

func (s *Server) toolGetJobDetail(ctx context.Context, raw json.RawMessage) assistantToolResult {
	var args struct {
		JobID string `json:"job_id"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return errToolResult("invalid arguments: " + err.Error())
	}
	jobID := strings.TrimSpace(args.JobID)
	job, err := s.store.GetJob(ctx, jobID)
	if err != nil {
		return errToolResult("get job: " + err.Error())
	}
	if job == nil {
		return errToolResult(fmt.Sprintf("job %q not found", jobID))
	}
	trials, err := s.store.ListTrialsByJob(ctx, jobID)
	if err != nil {
		return errToolResult("list trials: " + err.Error())
	}

	type trialSummary struct {
		ID                 string                   `json:"id"`
		Status             string                   `json:"status"`
		Passed             *bool                    `json:"passed,omitempty"`
		Score              *float64                 `json:"score,omitempty"`
		RewardStatus       string                   `json:"reward_status,omitempty"`
		MilestonesAchieved int                      `json:"milestones_achieved,omitempty"`
		MilestonesTotal    int                      `json:"milestones_total,omitempty"`
		MilestonesSource   string                   `json:"milestones_source,omitempty"`
		Milestones         []domain.MilestoneResult `json:"milestones,omitempty"`
		Axes               map[string]string        `json:"axes"`
		Turns              int                      `json:"turns"`
		ToolCalls          int                      `json:"tool_calls"`
		NetRequests        int                      `json:"net_requests"`
		InputTokens        int                      `json:"input_tokens"`
		OutputTokens       int                      `json:"output_tokens"`
		CostNative         float64                  `json:"cost_native"`
		Currency           string                   `json:"currency,omitempty"`
		DurationMS         int64                    `json:"duration_ms"`
		Error              string                   `json:"error,omitempty"`
		LastTraceAgeSec    *int64                   `json:"last_trace_age_sec,omitempty"`
		HarnessLogTail     string                   `json:"harness_log_tail,omitempty"`
	}
	rows := make([]trialSummary, 0, len(trials))
	now := time.Now()
	for _, tr := range trials {
		row := trialSummary{
			ID:           tr.ID,
			Status:       tr.Status,
			Axes:         tr.Axes,
			Turns:        tr.Turns,
			ToolCalls:    tr.ToolCalls,
			NetRequests:  tr.NetRequests,
			InputTokens:  tr.InputTokens,
			OutputTokens: tr.OutputTokens,
			CostNative:   tr.CostNative,
			Currency:     tr.Currency,
			DurationMS:   tr.DurationMS,
			Error:        truncateText(tr.Error, 300),
		}
		if row.CostNative == 0 {
			row.CostNative = tr.CostUSD
		}
		if tr.Reward != nil {
			row.Passed = tr.Reward.PassedState()
			if !strings.EqualFold(strings.TrimSpace(tr.Reward.Status), "pending_evaluation") {
				sc := tr.Reward.Score
				row.Score = &sc
			}
			row.RewardStatus = tr.Reward.Status
		}
		if msList, isLive := tr.EffectiveMilestones(); len(msList) > 0 {
			achieved := 0
			for _, ms := range msList {
				if ms.Achieved {
					achieved++
				}
			}
			row.MilestonesAchieved = achieved
			row.MilestonesTotal = len(msList)
			row.Milestones = msList
			if isLive {
				row.MilestonesSource = "live"
			} else {
				row.MilestonesSource = "final"
			}
		}
		// For running or failed trials, surface recent trace file mtime and harness/shim log tail
		if tr.Status == domain.StatusRunning || tr.Status == domain.StatusFailed || tr.Status == domain.StatusGrading {
			tDir := tr.ArtifactDir
			if tDir == "" && s.artifacts != nil && tr.ActiveAttemptID != "" {
				tDir = s.artifacts.AttemptDir(job.ID, tr.ActiveAttemptID)
			}
			if tDir != "" {
				var latestMod time.Time
				for _, rel := range []string{"events.jsonl", "llm_trace.jsonl", "logs/llm_trace.jsonl", "tool_trace.jsonl", "logs/tool_trace.jsonl"} {
					if st, err := os.Stat(filepath.Join(tDir, rel)); err == nil && st.ModTime().After(latestMod) {
						latestMod = st.ModTime()
					}
				}
				if !latestMod.IsZero() {
					age := int64(math.Max(0, now.Sub(latestMod).Seconds()))
					row.LastTraceAgeSec = &age
				}
				if tr.Status == domain.StatusFailed {
					if tail := readTailText(filepath.Join(tDir, "logs", "harness.log"), 600); tail != "" {
						row.HarnessLogTail = tail
					} else if tail := readTailText(filepath.Join(tDir, "shim.log"), 600); tail != "" {
						row.HarnessLogTail = tail
					}
				}
			}
		}
		rows = append(rows, row)
	}

	return okToolResult(map[string]any{
		"job": map[string]any{
			"id":               job.ID,
			"name":             job.Name,
			"status":           job.Status,
			"total_trials":     job.TotalTrials,
			"completed_trials": job.CompletedTrials,
			"evaluated_trials": job.EvaluatedTrials,
			"binary_trials":    job.BinaryTrials,
			"passed_trials":    job.PassedTrials,
			"failed_trials":    job.FailedTrials,
			"total_cost":       job.TotalCostNative,
			"currency":         job.Currency,
			"created_at":       job.CreatedAt.UTC().Format(time.RFC3339),
			"error":            job.Error,
		},
		"trials": rows,
	}, fmt.Sprintf("%s (%s, %d/%d passed)", job.Name, job.Status, job.PassedTrials, job.TotalTrials))
}

func (s *Server) toolAggregateAnalytics(ctx context.Context, raw json.RawMessage) assistantToolResult {
	var args struct {
		JobIDs         []string `json:"job_ids"`
		BenchmarkAlign string   `json:"benchmark_align"`
		GroupBy        []string `json:"group_by"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return errToolResult("invalid arguments: " + err.Error())
	}
	jobIDs := dedupeTrimmedStrings(args.JobIDs)
	if len(jobIDs) == 0 {
		return errToolResult("job_ids must contain at least 1 job ID")
	}
	align := strings.ToLower(strings.TrimSpace(args.BenchmarkAlign))
	if align == "" {
		align = benchmarkAlignUnion
	}
	if align != benchmarkAlignUnion && align != benchmarkAlignIntersection {
		return errToolResult("benchmark_align must be 'union' or 'intersection'")
	}

	type loadedJob struct {
		job        *domain.Job
		manifest   *domain.ManifestLock
		trials     []domain.Trial
		benchmarks map[string]bool
		label      string
	}
	loaded := make([]loadedJob, 0, len(jobIDs))
	nameCounts := map[string]int{}
	for _, jid := range jobIDs {
		job, err := s.store.GetJob(ctx, jid)
		if err != nil {
			return errToolResult("load job " + jid + ": " + err.Error())
		}
		if job == nil {
			return errToolResult(fmt.Sprintf("job %q not found", jid))
		}
		trials, err := s.store.ListTrialsByJob(ctx, jid)
		if err != nil {
			return errToolResult("list trials for " + jid + ": " + err.Error())
		}
		mf := job.Manifest
		if mf == nil && s.artifacts != nil {
			mf, _ = s.artifacts.ReadManifestLock(jid)
		}
		bset := map[string]bool{}
		for _, tr := range trials {
			if b := strings.TrimSpace(tr.Axes[domain.AssetKindBenchmark]); b != "" {
				bset[b] = true
			}
		}
		baseName := strings.TrimSpace(job.Name)
		if baseName == "" {
			baseName = job.ID
		}
		nameCounts[baseName]++
		loaded = append(loaded, loadedJob{job: job, manifest: mf, trials: trials, benchmarks: bset, label: baseName})
	}
	for i := range loaded {
		if nameCounts[loaded[i].label] > 1 {
			loaded[i].label = fmt.Sprintf("%s (%s)", loaded[i].label, loaded[i].job.ID)
		}
	}

	unionSet := map[string]bool{}
	for _, item := range loaded {
		for b := range item.benchmarks {
			unionSet[b] = true
		}
	}
	commonSet := map[string]bool{}
	for b := range unionSet {
		allHave := true
		for _, item := range loaded {
			if !item.benchmarks[b] {
				allHave = false
				break
			}
		}
		if allHave {
			commonSet[b] = true
		}
	}

	var allJobs []*domain.Job
	var allManifests []*domain.ManifestLock
	var merged []domain.Trial
	for _, item := range loaded {
		allJobs = append(allJobs, item.job)
		allManifests = append(allManifests, item.manifest)
		for _, tr := range item.trials {
			merged = append(merged, cloneTrialWithJobAxis(tr, item.label))
		}
	}
	filtered := merged
	if align == benchmarkAlignIntersection {
		filtered = make([]domain.Trial, 0, len(merged))
		for _, tr := range merged {
			if commonSet[strings.TrimSpace(tr.Axes[domain.AssetKindBenchmark])] {
				filtered = append(filtered, tr)
			}
		}
	}

	axesOrder := buildMergedAxesOrder(allJobs, allManifests, merged)
	synthJob := buildSyntheticAggregateJob(allJobs, allManifests, axesOrder)
	filteredSet := make(map[string]bool, len(filtered))
	for _, tr := range filtered {
		filteredSet[tr.ID] = true
	}
	var comparisons []domain.Comparison
	for _, item := range loaded {
		if cmps, err := s.store.ListComparisonsByJob(ctx, item.job.ID); err == nil {
			for _, c := range cmps {
				if comparisonInTrialSet(c, filteredSet) {
					comparisons = append(comparisons, c)
				}
			}
		}
	}
	report := analytics.ComputeAblation(synthJob, filtered, comparisons, dedupeTrimmedStrings(args.GroupBy))

	return okToolResult(map[string]any{
		"job_ids":           jobIDs,
		"benchmark_align":   align,
		"union_benchmarks":  len(unionSet),
		"common_benchmarks": len(commonSet),
		"total_trials":      len(filtered),
		"overall":           report.Overall,
		"groups":            report.Groups,
	}, fmt.Sprintf("%d groups across %d trials (%s)", len(report.Groups), len(filtered), align))
}

func (s *Server) toolDraftExperiment(ctx context.Context, raw json.RawMessage) assistantToolResult {
	var args struct {
		Name              string                      `json:"name"`
		Description       string                      `json:"description"`
		Repeats           *int                        `json:"repeats"`
		Concurrency       *int                        `json:"concurrency"`
		Models            []string                    `json:"models"`
		ModelSlots        map[string][]string         `json:"model_slots"`
		Harnesses         []string                    `json:"harnesses"`
		HarnessParams     map[string]map[string][]any `json:"harness_params"`
		Benchmarks        []string                    `json:"benchmarks"`
		BenchmarkGroupIDs []string                    `json:"benchmark_group_ids"`
		NetProfiles       []string                    `json:"net_profiles"`
		Toolsets          []string                    `json:"toolsets"`
		AblateToolsets    []string                    `json:"ablate_toolsets"`
		MCPs              []string                    `json:"mcps"`
		Prompts           []string                    `json:"prompts"`
		Contexts          []string                    `json:"contexts"`
		Budget            *domain.BudgetPolicy        `json:"budget"`
		JobBudget         *domain.JobBudgetPolicy     `json:"job_budget"`
		Preemption        *domain.PreemptionPolicy    `json:"preemption"`
		Exclude           []map[string]string         `json:"exclude"`
		YAML              string                      `json:"yaml"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return errToolResult("invalid arguments: " + err.Error())
	}

	var spec *domain.ExperimentSpec
	var yamlText string

	if strings.TrimSpace(args.YAML) != "" {
		parsed, err := compiler.ParseExperimentYAML([]byte(args.YAML))
		if err != nil {
			return errToolResult("parse experiment YAML: " + err.Error())
		}
		spec = parsed
		yamlText = args.YAML
	} else {
		// Merge benchmark groups if provided
		benchList := dedupeTrimmedStrings(args.Benchmarks)
		if len(args.BenchmarkGroupIDs) > 0 {
			groups, _ := s.store.ListBenchmarkGroups(ctx)
			byID := map[string]domain.BenchmarkGroup{}
			for _, g := range groups {
				byID[g.ID] = g
			}
			for _, gid := range args.BenchmarkGroupIDs {
				if g, ok := byID[strings.TrimSpace(gid)]; ok {
					benchList = append(benchList, g.TaskIDs...)
				} else {
					return errToolResult(fmt.Sprintf("benchmark group %q not found", gid))
				}
			}
			benchList = dedupeTrimmedStrings(benchList)
		}

		// Provide sensible defaults for net_profile if not pure no-harness and omitted
		netProfiles := dedupeTrimmedStrings(args.NetProfiles)
		if len(netProfiles) == 0 {
			if netAssets, err := s.store.ListAssets(ctx, domain.AssetKindNetProfile); err == nil && len(netAssets) > 0 {
				netProfiles = []string{netAssets[0].ID}
			}
		}

		repeats := 1
		if args.Repeats != nil && *args.Repeats > 0 {
			repeats = *args.Repeats
		}
		spec = &domain.ExperimentSpec{
			Version:       "0.2",
			Name:          strings.TrimSpace(args.Name),
			Description:   strings.TrimSpace(args.Description),
			Repeats:       repeats,
			Concurrency:   args.Concurrency,
			Sweep:         map[string][]string{},
			Compose:       map[string]domain.ComposeAxis{},
			ModelSlots:    args.ModelSlots,
			HarnessParams: args.HarnessParams,
			Exclude:       args.Exclude,
		}
		if len(args.Models) > 0 && len(args.ModelSlots) == 0 {
			spec.Sweep[domain.AssetKindModel] = dedupeTrimmedStrings(args.Models)
		}
		if len(args.Harnesses) > 0 {
			spec.Sweep[domain.AssetKindHarness] = dedupeTrimmedStrings(args.Harnesses)
		}
		if len(benchList) > 0 {
			spec.Sweep[domain.AssetKindBenchmark] = benchList
		}
		if len(netProfiles) > 0 {
			spec.Sweep[domain.AssetKindNetProfile] = netProfiles
		}
		if len(args.Toolsets) > 0 || len(args.AblateToolsets) > 0 {
			spec.Compose[domain.AssetKindToolset] = domain.ComposeAxis{
				Mount:  dedupeTrimmedStrings(args.Toolsets),
				Ablate: dedupeTrimmedStrings(args.AblateToolsets),
			}
		}
		if len(args.MCPs) > 0 {
			spec.Compose[domain.AssetKindMCP] = domain.ComposeAxis{Mount: dedupeTrimmedStrings(args.MCPs)}
		}
		if len(args.Prompts) > 0 {
			spec.Compose[domain.AssetKindPrompt] = domain.ComposeAxis{Mount: dedupeTrimmedStrings(args.Prompts)}
		}
		if len(args.Contexts) > 0 {
			spec.Compose[domain.AssetKindContext] = domain.ComposeAxis{Mount: dedupeTrimmedStrings(args.Contexts)}
		}
		if args.Budget != nil {
			spec.Budget = *args.Budget
			if spec.Budget.TokenAccounting == "" {
				spec.Budget.TokenAccounting = "billable"
			}
		} else {
			spec.Budget = domain.BudgetPolicy{TokenAccounting: "billable"}
		}
		if args.JobBudget != nil {
			spec.JobBudget = *args.JobBudget
		}
		if args.Preemption != nil {
			spec.Preemption = *args.Preemption
		}
		rawYAML, err := yaml.Marshal(spec)
		if err != nil {
			return errToolResult("serialize draft YAML: " + err.Error())
		}
		yamlText = string(rawYAML)
	}

	// Validate strictly against PrismBench's real compiler & registered assets
	compileSpec := *spec
	if compileSpec.Name == "" {
		compileSpec.Name = "draft-preview"
	}
	compileRes, err := compiler.Compile(ctx, &compileSpec, s.store, compiler.CompileOptions{Strict: true})
	if err != nil {
		return errToolResult("experiment draft failed compiler validation: " + err.Error())
	}
	manifest := compileRes.Manifest
	if manifest == nil || len(manifest.Trials) == 0 {
		return errToolResult("compiled draft produces 0 trials; verify model, harness, benchmark, and exclude rules")
	}

	// Build a clean frontend-ready BuilderConfig payload so 'Load into Builder' is 100% lossless
	var repeatsVal any
	if args.Repeats != nil && *args.Repeats >= 1 {
		repeatsVal = *args.Repeats
	}
	var concVal any
	if args.Concurrency != nil && *args.Concurrency >= 0 {
		concVal = *args.Concurrency
	}

	modelMode := "uniform"
	if len(spec.ModelSlots) > 0 {
		modelMode = "by_slot"
	}
	makeCompose := func(kind string) map[string]any {
		ca := spec.Compose[kind]
		mount := ca.Mount
		if mount == nil {
			mount = []string{}
		}
		ablate := ca.Ablate
		if ablate == nil {
			ablate = []string{}
		}
		return map[string]any{
			"mode":   "mount_ablate",
			"mount":  mount,
			"ablate": ablate,
			"variants": []map[string]any{
				{"id": "v1", "name": "Variant 1", "items": mount},
			},
		}
	}
	sweepSlice := func(kind string) []string {
		if list := spec.Sweep[kind]; len(list) > 0 {
			return list
		}
		return []string{}
	}

	builderConfig := map[string]any{
		"version":     "0.2",
		"name":        strings.TrimSpace(spec.Name),
		"description": strings.TrimSpace(spec.Description),
		"repeats":     repeatsVal,
		"concurrency": concVal,
		"budget": map[string]any{
			"max_turns":        spec.Budget.MaxTurns,
			"max_tokens":       spec.Budget.MaxTokens,
			"max_cost":         spec.Budget.MaxCost,
			"max_cost_usd":     spec.Budget.MaxCost,
			"wall_timeout_sec": spec.Budget.WallTimeoutSec,
			"token_accounting": nonEmptyOr(spec.Budget.TokenAccounting, "billable"),
		},
		"job_budget": map[string]any{
			"total_max_tokens": spec.JobBudget.TotalMaxTokens,
			"total_max_cost":   spec.JobBudget.TotalMaxCost,
		},
		"resources": map[string]any{
			"memory_mb":  spec.Resources.MemoryMB,
			"cpus":       spec.Resources.CPUs,
			"pids_limit": spec.Resources.PidsLimit,
		},
		"preemption": map[string]any{
			"time_slice_sec":       spec.Preemption.TimeSliceSec,
			"max_paused_memory_mb": spec.Preemption.MaxPausedMemoryMB,
			"resume_grace_sec":     spec.Preemption.ResumeGraceSec,
			"auto_retry_errors":    spec.Preemption.AutoRetryErrors,
			"max_error_retries":    spec.Preemption.MaxErrorRetries,
		},
		"model_mode":     modelMode,
		"model_slots":    spec.ModelSlots,
		"harness_params": spec.HarnessParams,
		"sweep": map[string]any{
			"model":       sweepSlice(domain.AssetKindModel),
			"harness":     sweepSlice(domain.AssetKindHarness),
			"net_profile": sweepSlice(domain.AssetKindNetProfile),
			"benchmark":   sweepSlice(domain.AssetKindBenchmark),
		},
		"compose": map[string]any{
			"toolset": makeCompose(domain.AssetKindToolset),
			"mcp":     makeCompose(domain.AssetKindMCP),
			"context": makeCompose(domain.AssetKindContext),
			"prompt":  makeCompose(domain.AssetKindPrompt),
		},
		"exclude": spec.Exclude,
	}

	draftCard := map[string]any{
		"name":                   strings.TrimSpace(spec.Name),
		"description":            strings.TrimSpace(spec.Description),
		"trial_count":            len(manifest.Trials),
		"estimated_max_cost_usd": manifest.EstimatedMaxCostUSD,
		"warnings":               manifest.Warnings,
		"models":                 sweepSlice(domain.AssetKindModel),
		"model_slots":            spec.ModelSlots,
		"harnesses":              sweepSlice(domain.AssetKindHarness),
		"benchmarks_count":       len(sweepSlice(domain.AssetKindBenchmark)),
		"benchmarks":             sweepSlice(domain.AssetKindBenchmark),
		"toolsets":               spec.Compose[domain.AssetKindToolset].Mount,
		"yaml":                   yamlText,
		"builder_config":         builderConfig,
	}

	res := okToolResult(map[string]any{
		"validated":              true,
		"trial_count":            len(manifest.Trials),
		"estimated_max_cost_usd": manifest.EstimatedMaxCostUSD,
		"warnings":               manifest.Warnings,
		"note":                   "Draft compiled cleanly. A 'Load into Builder' card has been attached so the user can review required fields (name/repeats/concurrency) and launch manually.",
	}, fmt.Sprintf("Draft validated (%d trials)", len(manifest.Trials)))
	res.DraftCard = draftCard
	return res
}

// --- Reversible Ops Tool Handlers ---

func (s *Server) toolPauseJob(ctx context.Context, raw json.RawMessage) assistantToolResult {
	var args struct {
		JobID string `json:"job_id"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return errToolResult("invalid arguments: " + err.Error())
	}
	job, err := s.PauseJob(ctx, strings.TrimSpace(args.JobID))
	if err != nil {
		return errToolResult(err.Error())
	}
	if job == nil {
		return errToolResult(fmt.Sprintf("job %q not found", args.JobID))
	}
	res := okToolResult(map[string]any{"job_id": job.ID, "status": job.Status}, fmt.Sprintf("Paused %s", job.ID))
	res.ActionReceipt = map[string]any{"action": "pause_job", "target": job.ID, "status": job.Status}
	return res
}

func (s *Server) toolResumeJob(ctx context.Context, raw json.RawMessage) assistantToolResult {
	var args struct {
		JobID string `json:"job_id"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return errToolResult("invalid arguments: " + err.Error())
	}
	job, err := s.ResumeJob(ctx, strings.TrimSpace(args.JobID))
	if err != nil {
		return errToolResult(err.Error())
	}
	if job == nil {
		return errToolResult(fmt.Sprintf("job %q not found", args.JobID))
	}
	res := okToolResult(map[string]any{"job_id": job.ID, "status": job.Status}, fmt.Sprintf("Resumed %s", job.ID))
	res.ActionReceipt = map[string]any{"action": "resume_job", "target": job.ID, "status": job.Status}
	return res
}

func (s *Server) toolPauseTrial(ctx context.Context, raw json.RawMessage) assistantToolResult {
	var args struct {
		TrialID string `json:"trial_id"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return errToolResult("invalid arguments: " + err.Error())
	}
	tr, err := s.PauseTrial(ctx, strings.TrimSpace(args.TrialID))
	if err != nil {
		return errToolResult(err.Error())
	}
	if tr == nil {
		return errToolResult(fmt.Sprintf("trial %q not found", args.TrialID))
	}
	res := okToolResult(map[string]any{"trial_id": tr.ID, "status": tr.Status}, fmt.Sprintf("Paused %s", tr.ID))
	res.ActionReceipt = map[string]any{"action": "pause_trial", "target": tr.ID, "status": tr.Status}
	return res
}

func (s *Server) toolResumeTrial(ctx context.Context, raw json.RawMessage) assistantToolResult {
	var args struct {
		TrialID string `json:"trial_id"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return errToolResult("invalid arguments: " + err.Error())
	}
	tr, err := s.ResumeTrial(ctx, strings.TrimSpace(args.TrialID))
	if err != nil {
		return errToolResult(err.Error())
	}
	if tr == nil {
		return errToolResult(fmt.Sprintf("trial %q not found", args.TrialID))
	}
	res := okToolResult(map[string]any{"trial_id": tr.ID, "status": tr.Status}, fmt.Sprintf("Resumed %s", tr.ID))
	res.ActionReceipt = map[string]any{"action": "resume_trial", "target": tr.ID, "status": tr.Status}
	return res
}

func (s *Server) toolRetryTrial(ctx context.Context, raw json.RawMessage) assistantToolResult {
	var args struct {
		TrialID string `json:"trial_id"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return errToolResult("invalid arguments: " + err.Error())
	}
	job, tr, err := s.RetryTrial(ctx, strings.TrimSpace(args.TrialID))
	if err != nil {
		return errToolResult(err.Error())
	}
	if tr == nil {
		return errToolResult(fmt.Sprintf("trial %q not found", args.TrialID))
	}
	res := okToolResult(map[string]any{"job_id": job.ID, "trial_id": tr.ID, "status": tr.Status}, fmt.Sprintf("Retrying %s", tr.ID))
	res.ActionReceipt = map[string]any{"action": "retry_trial", "target": tr.ID, "status": tr.Status}
	return res
}

func (s *Server) toolRetryFailedTrials(ctx context.Context, raw json.RawMessage) assistantToolResult {
	var args struct {
		JobID          string   `json:"job_id"`
		TrialIDs       []string `json:"trial_ids"`
		IncludeTimeout bool     `json:"include_timeout"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return errToolResult("invalid arguments: " + err.Error())
	}
	jobID := strings.TrimSpace(args.JobID)
	_, retried, err := s.RetryFailedTrials(ctx, jobID, RetryFailedOptions{
		TrialIDs:       dedupeTrimmedStrings(args.TrialIDs),
		IncludeTimeout: args.IncludeTimeout,
	})
	if err != nil {
		return errToolResult(err.Error())
	}
	res := okToolResult(map[string]any{"job_id": jobID, "retried_trial_ids": retried}, fmt.Sprintf("Retrying %d trial(s) in %s", len(retried), jobID))
	res.ActionReceipt = map[string]any{"action": "retry_failed_trials", "target": jobID, "count": len(retried)}
	return res
}

// --- High-Risk Ops Handlers + Impact Descriptions ---

func (s *Server) impactCancelJob(ctx context.Context, raw json.RawMessage) string {
	var args struct {
		JobID  string `json:"job_id"`
		Reason string `json:"reason"`
	}
	_ = json.Unmarshal(raw, &args)
	jobID := strings.TrimSpace(args.JobID)
	label := jobID
	if j, err := s.store.GetJob(ctx, jobID); err == nil && j != nil {
		label = fmt.Sprintf("%s (%s, %d/%d completed)", j.Name, j.ID, j.CompletedTrials, j.TotalTrials)
	}
	if strings.TrimSpace(args.Reason) != "" {
		return fmt.Sprintf("Terminate experiment %s — %s", label, strings.TrimSpace(args.Reason))
	}
	return fmt.Sprintf("Terminate experiment %s and stop all active containers", label)
}

func (s *Server) impactCancelTrial(ctx context.Context, raw json.RawMessage) string {
	var args struct {
		TrialID string `json:"trial_id"`
		Reason  string `json:"reason"`
	}
	_ = json.Unmarshal(raw, &args)
	tid := strings.TrimSpace(args.TrialID)
	label := tid
	if tr, err := s.store.GetTrial(ctx, tid); err == nil && tr != nil {
		label = fmt.Sprintf("%s (%s, %d turns)", tr.ID, tr.Axes["benchmark"], tr.Turns)
	}
	if strings.TrimSpace(args.Reason) != "" {
		return fmt.Sprintf("Terminate trial %s — %s", label, strings.TrimSpace(args.Reason))
	}
	return fmt.Sprintf("Terminate active trial %s and stop its containers", label)
}

func (s *Server) toolCancelJob(ctx context.Context, raw json.RawMessage) assistantToolResult {
	var args struct {
		JobID string `json:"job_id"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return errToolResult("invalid arguments: " + err.Error())
	}
	jobID := strings.TrimSpace(args.JobID)
	job, err := s.CancelJob(ctx, jobID)
	if err != nil {
		return errToolResult(err.Error())
	}
	if job == nil {
		return errToolResult(fmt.Sprintf("job %q not found", jobID))
	}
	res := okToolResult(map[string]any{"job_id": job.ID, "status": job.Status}, fmt.Sprintf("Cancelled %s", job.ID))
	res.ActionReceipt = map[string]any{"action": "cancel_job", "target": job.ID, "status": job.Status}
	return res
}

func (s *Server) toolCancelTrial(ctx context.Context, raw json.RawMessage) assistantToolResult {
	var args struct {
		TrialID string `json:"trial_id"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return errToolResult("invalid arguments: " + err.Error())
	}
	tid := strings.TrimSpace(args.TrialID)
	tr, err := s.CancelTrial(ctx, tid)
	if err != nil {
		return errToolResult(err.Error())
	}
	if tr == nil {
		return errToolResult(fmt.Sprintf("trial %q not found", tid))
	}
	if s.leases != nil {
		s.leases.ReleaseTrialLeases(tid)
	}
	res := okToolResult(map[string]any{"trial_id": tr.ID, "status": tr.Status}, fmt.Sprintf("Cancelled %s", tr.ID))
	res.ActionReceipt = map[string]any{"action": "cancel_trial", "target": tr.ID, "status": tr.Status}
	return res
}

// --- Transparent PrismTraj Deep Trajectory Tool Bridge ---

func (s *Server) computeJobPrismTrajSignature(bundle *jobExportBundle) string {
	h := sha256.New()
	if bundle == nil || bundle.Job == nil {
		return ""
	}
	fmt.Fprintf(h, "job:%s|%s|%d|%d|%d|%d|%d|%d\n",
		bundle.Job.ID, bundle.Job.Status,
		bundle.Job.TotalTrials, bundle.Job.CompletedTrials,
		bundle.Job.PassedTrials, bundle.Job.FailedTrials,
		len(bundle.Observations), len(bundle.Comparisons),
	)
	for _, tr := range bundle.Trials {
		attemptDir := tr.ArtifactDir
		if attemptDir == "" && s.artifacts != nil && tr.ActiveAttemptID != "" {
			attemptDir = s.artifacts.AttemptDir(bundle.Job.ID, tr.ActiveAttemptID)
		}
		var evSize, evMtime int64
		if attemptDir != "" {
			if st, err := os.Stat(filepath.Join(attemptDir, "events.jsonl")); err == nil {
				evSize = st.Size()
				evMtime = st.ModTime().UnixNano()
			} else if st, err := os.Stat(filepath.Join(attemptDir, "llm_trace.jsonl")); err == nil {
				evSize = st.Size()
				evMtime = st.ModTime().UnixNano()
			}
		}
		fmt.Fprintf(h, "tr:%s|%s|%s|%d|%d|%d|%s|%d|%d\n",
			tr.ID, tr.Status, tr.ActiveAttemptID,
			tr.Turns, tr.ToolCalls, tr.NetRequests,
			trialRewardSignature(tr.Reward), evSize, evMtime,
		)
	}
	return hex.EncodeToString(h.Sum(nil)[:16])
}

func (s *Server) ensureJobMountedInPrismTraj(ctx context.Context, jobID string) (internalURL string, datasetID string, trialIDs []string, err error) {
	internalURL, _, enabled := s.prismTrajEndpoints()
	if !enabled {
		return "", "", nil, fmt.Errorf("PrismTraj integration is disabled")
	}
	bundle, _, bErr := s.collectJobExportBundle(ctx, jobID)
	if bErr != nil {
		return "", "", nil, bErr
	}
	label := strings.TrimSpace(bundle.Job.Name)
	if label == "" {
		label = jobID
	} else if !strings.Contains(label, jobID) {
		label = fmt.Sprintf("%s (%s)", label, jobID)
	}

	client := s.prismTrajHTTPClient(90 * time.Second)
	cacheKey := internalURL + "|" + jobID
	sig := s.computeJobPrismTrajSignature(bundle)

	// Fast path: reuse already-uploaded dataset if job metadata and attempt trace files
	// haven't changed and PrismTraj still serves it (avoids re-zipping 60+ trials per tool call).
	if cached, ok := s.assistant.getPrismTrajCache(cacheKey); ok && cached.Signature == sig && cached.DatasetID != "" {
		if tids, fetchErr := fetchPrismTrajDatasetTrialIDs(ctx, client, internalURL, cached.DatasetID); fetchErr == nil && len(tids) > 0 {
			return internalURL, cached.DatasetID, tids, nil
		}
	}

	// PrismBench v2 stores per-attempt trajectories in attempts/<attempt_id>/events.jsonl rather
	// than v1 trials/<trial_id>/{llm,tool,net}_trace.jsonl. Upload a lossless in-memory ZIP
	// matching handleOpenJobInPrismTraj so PrismTraj indexes all conversations & tool calls.
	zipBytes, zipErr := s.buildJobExportZIPBytes(bundle)
	if zipErr != nil {
		return "", "", nil, fmt.Errorf("build export zip for PrismTraj: %w", zipErr)
	}
	filename := sanitizeFilenameSegment(jobID) + "-export.zip"
	ds, unreachable, uploadErr := uploadZIPToPrismTraj(ctx, client, internalURL, filename, jobID, label, zipBytes)
	if unreachable {
		return "", "", nil, fmt.Errorf("PrismTraj is not reachable at %s: %v", internalURL, uploadErr)
	}
	if uploadErr != nil || ds == nil {
		return "", "", nil, fmt.Errorf("upload job %q to PrismTraj: %v", jobID, uploadErr)
	}
	tids, _ := fetchPrismTrajDatasetTrialIDs(ctx, client, internalURL, ds.ID)
	s.assistant.setPrismTrajCache(cacheKey, prismTrajUploadCacheEntry{
		Signature: sig,
		DatasetID: ds.ID,
		TrialIDs:  tids,
	})
	return internalURL, ds.ID, tids, nil
}

func (s *Server) invokePrismTrajTool(ctx context.Context, internalURL, toolName string, payload map[string]any) assistantToolResult {
	body, err := json.Marshal(payload)
	if err != nil {
		return errToolResult("marshal PrismTraj tool args: " + err.Error())
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, internalURL+"/api/v1/tools/"+toolName, bytes.NewReader(body))
	if err != nil {
		return errToolResult("build PrismTraj request: " + err.Error())
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := s.prismTrajHTTPClient(45 * time.Second).Do(req)
	if err != nil {
		return errToolResult("call PrismTraj tool " + toolName + ": " + err.Error())
	}
	defer resp.Body.Close()

	rawResp, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return errToolResult("read PrismTraj tool response: " + err.Error())
	}
	if resp.StatusCode != http.StatusOK {
		return errToolResult(fmt.Sprintf("PrismTraj %s error (HTTP %d): %s", toolName, resp.StatusCode, strings.TrimSpace(string(rawResp))))
	}

	var parsed struct {
		Data any `json:"data"`
		Meta *struct {
			ApproxTokens int    `json:"approx_tokens"`
			Truncated    bool   `json:"truncated"`
			NextHint     string `json:"next_hint"`
		} `json:"meta"`
	}
	if err := json.Unmarshal(rawResp, &parsed); err != nil {
		return errToolResult("decode PrismTraj response: " + err.Error())
	}
	text := string(rawResp)
	if len(text) > maxAssistantToolPayloadChars {
		text = text[:maxAssistantToolPayloadChars] + "\n... [truncated]"
	}
	toks := int(math.Ceil(float64(len(text)) / 3.5))
	if parsed.Meta != nil && parsed.Meta.ApproxTokens > 0 {
		toks = parsed.Meta.ApproxTokens
	}
	return assistantToolResult{
		OK:           true,
		Text:         text,
		Summary:      fmt.Sprintf("PrismTraj %s (~%d tok)", toolName, toks),
		ApproxTokens: toks,
	}
}

func (s *Server) makePrismTrajTrialTool(prismTrajToolName string) func(context.Context, json.RawMessage) assistantToolResult {
	return func(ctx context.Context, raw json.RawMessage) assistantToolResult {
		payload := map[string]any{}
		if err := json.Unmarshal(raw, &payload); err != nil {
			return errToolResult("invalid arguments: " + err.Error())
		}
		trialID, _ := payload["trial_id"].(string)
		trialID = strings.TrimSpace(trialID)
		if trialID == "" {
			return errToolResult("trial_id is required")
		}
		tr, err := s.store.GetTrial(ctx, trialID)
		if err != nil {
			return errToolResult("lookup trial: " + err.Error())
		}
		if tr == nil {
			return errToolResult(fmt.Sprintf("trial %q not found", trialID))
		}
		internalURL, dsID, tids, err := s.ensureJobMountedInPrismTraj(ctx, tr.JobID)
		if err != nil {
			return errToolResult(err.Error())
		}
		resolved := resolvePrismTrajTrialID(dsID, trialID, tids)
		payload["trial_id"] = resolved
		return s.invokePrismTrajTool(ctx, internalURL, prismTrajToolName, payload)
	}
}

func (s *Server) toolPrismTrajComparePair(ctx context.Context, raw json.RawMessage) assistantToolResult {
	payload := map[string]any{}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return errToolResult("invalid arguments: " + err.Error())
	}
	tidA, _ := payload["trial_a_id"].(string)
	tidB, _ := payload["trial_b_id"].(string)
	trA, err := s.store.GetTrial(ctx, strings.TrimSpace(tidA))
	if err != nil || trA == nil {
		return errToolResult(fmt.Sprintf("trial_a_id %q not found", tidA))
	}
	trB, err := s.store.GetTrial(ctx, strings.TrimSpace(tidB))
	if err != nil || trB == nil {
		return errToolResult(fmt.Sprintf("trial_b_id %q not found", tidB))
	}
	internalURL, dsA, tidsA, err := s.ensureJobMountedInPrismTraj(ctx, trA.JobID)
	if err != nil {
		return errToolResult(err.Error())
	}
	payload["trial_a_id"] = resolvePrismTrajTrialID(dsA, trA.ID, tidsA)
	if trB.JobID == trA.JobID {
		payload["trial_b_id"] = resolvePrismTrajTrialID(dsA, trB.ID, tidsA)
	} else {
		_, dsB, tidsB, err := s.ensureJobMountedInPrismTraj(ctx, trB.JobID)
		if err != nil {
			return errToolResult(err.Error())
		}
		payload["trial_b_id"] = resolvePrismTrajTrialID(dsB, trB.ID, tidsB)
	}
	return s.invokePrismTrajTool(ctx, internalURL, "compare_trial_pair", payload)
}

func (s *Server) toolPrismTrajSearch(ctx context.Context, raw json.RawMessage) assistantToolResult {
	var args struct {
		Query      string   `json:"query"`
		JobIDs     []string `json:"job_ids"`
		TrialIDs   []string `json:"trial_ids"`
		Regex      bool     `json:"regex"`
		OnlyErrors bool     `json:"only_errors"`
		Limit      int      `json:"limit"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return errToolResult("invalid arguments: " + err.Error())
	}
	jobIDs := dedupeTrimmedStrings(args.JobIDs)
	trialIDs := dedupeTrimmedStrings(args.TrialIDs)
	// Infer job_ids from trial_ids if omitted
	for _, tid := range trialIDs {
		if tr, err := s.store.GetTrial(ctx, tid); err == nil && tr != nil {
			jobIDs = append(jobIDs, tr.JobID)
		}
	}
	jobIDs = dedupeTrimmedStrings(jobIDs)
	if len(jobIDs) == 0 {
		return errToolResult("provide at least one job_id or trial_id to search")
	}

	var internalURL string
	datasetIDs := make([]string, 0, len(jobIDs))
	resolvedTrials := make([]string, 0, len(trialIDs))
	trialMap := map[string]string{}
	for _, jid := range jobIDs {
		u, dsID, tids, err := s.ensureJobMountedInPrismTraj(ctx, jid)
		if err != nil {
			return errToolResult(err.Error())
		}
		internalURL = u
		datasetIDs = append(datasetIDs, dsID)
		for _, want := range trialIDs {
			if r := resolvePrismTrajTrialID(dsID, want, tids); r != "" {
				trialMap[want] = r
			}
		}
	}
	for _, want := range trialIDs {
		if r, ok := trialMap[want]; ok {
			resolvedTrials = append(resolvedTrials, r)
		}
	}

	payload := map[string]any{
		"query":       args.Query,
		"dataset_ids": datasetIDs,
		"regex":       args.Regex,
		"only_errors": args.OnlyErrors,
	}
	if len(resolvedTrials) > 0 {
		payload["trial_ids"] = resolvedTrials
	}
	if args.Limit > 0 {
		payload["limit"] = args.Limit
	}
	return s.invokePrismTrajTool(ctx, internalURL, "search_trajectories", payload)
}

func (s *Server) toolPrismTrajFunnel(ctx context.Context, raw json.RawMessage) assistantToolResult {
	var args struct {
		JobIDs      []string `json:"job_ids"`
		TrialIDs    []string `json:"trial_ids"`
		GroupBy     string   `json:"group_by"`
		TopK        int      `json:"top_k"`
		IncludeGlue bool     `json:"include_glue"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return errToolResult("invalid arguments: " + err.Error())
	}
	jobIDs := dedupeTrimmedStrings(args.JobIDs)
	if len(jobIDs) == 0 {
		return errToolResult("job_ids is required")
	}
	var internalURL string
	datasetIDs := make([]string, 0, len(jobIDs))
	for _, jid := range jobIDs {
		u, dsID, _, err := s.ensureJobMountedInPrismTraj(ctx, jid)
		if err != nil {
			return errToolResult(err.Error())
		}
		internalURL = u
		datasetIDs = append(datasetIDs, dsID)
	}
	payload := map[string]any{
		"dataset_ids":  datasetIDs,
		"include_glue": args.IncludeGlue,
	}
	if len(args.TrialIDs) > 0 {
		payload["trial_ids"] = dedupeTrimmedStrings(args.TrialIDs)
	}
	if strings.TrimSpace(args.GroupBy) != "" {
		payload["group_by"] = strings.TrimSpace(args.GroupBy)
	}
	if args.TopK > 0 {
		payload["top_k"] = args.TopK
	}
	return s.invokePrismTrajTool(ctx, internalURL, "analyze_funnel", payload)
}

func truncateText(s string, maxLen int) string {
	s = strings.TrimSpace(s)
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen] + "…"
}

func readTailText(path string, maxBytes int) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || info.Size() == 0 {
		return ""
	}
	offset := int64(0)
	if info.Size() > int64(maxBytes) {
		offset = info.Size() - int64(maxBytes)
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return ""
	}
	raw, err := io.ReadAll(f)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

func nonEmptyOr(s, fallback string) string {
	if strings.TrimSpace(s) != "" {
		return strings.TrimSpace(s)
	}
	return fallback
}
