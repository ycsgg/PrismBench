package api

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

func (s *Server) buildAdvancedAnalyticsTools() []assistantToolSpec {
	return []assistantToolSpec{
		{
			Name:        "run_analysis_python",
			Source:      "prismbench",
			Category:    "read",
			Description: "Execute arbitrary Python 3 data analysis inside an isolated, read-only, network-disabled analytics sandbox (pre-installed: pandas, numpy, scipy, sqlite3). A fresh sanitized snapshot of all PrismBench jobs, trials, benchmarks, typed metrics, milestones, observations, and arena comparisons is mounted at /data/analytics.db with helper module `import prism` (`prism.load_trials(job_ids=None)`, `prism.load_metrics(job_ids=None)`, `prism.load_milestones(job_ids=None)`, `prism.load_observations(job_ids=None)`, `prism.load_comparisons(job_ids=None)`, `prism.load_jobs(job_ids=None)`, `prism.load_benchmarks()`, `prism.query_sql(sql)`, `prism.PINNED_JOB_IDS`). Use this for ANY custom filtering, cohort intersections, gated performance/geomean metrics, dataset-level metrics (F1/AUC), milestone progression, Arena comparisons, quantiles, Pareto frontiers, statistical tests, or ad-hoc aggregations. Print concise JSON or structured results to stdout.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"code"},
				"properties": map[string]any{
					"code": map[string]any{
						"type":        "string",
						"description": "Python 3 script to run. Available: `import prism, pandas as pd, numpy as np, scipy, sqlite3, json`. Tables: `trials` (passed is nullable bool: True/False/NaN; outcome: passed|evaluated|pending_evaluation|failed_grade|wall_timeout|budget_tripped|runtime_error|cancelled|in_progress; plus benchmark, model, harness, toolset, mcp, prompt, context, net_profile, harness_params, axes, score, reward_status, cost, currency, turns, tool_calls, tokens, duration_sec, ttft_ms, tps, repeat_index), `trial_metrics` (trial_id, job_id, evaluator_id, metric_name, kind, bool_val, num_val, text_val, unit, direction, baseline, is_gate), `trial_milestones` (trial_id, job_id, milestone_id, label, grp, ord, achieved, value, max_value, achieved_at_ms), `trial_observations` (id, trial_id, job_id, source, evaluator_id, judge_id, input_scope, passed, score, rationale, created_at), `arena_comparisons` (id, job_id, task_id, mode, judge_kind, judge_id, trial_a_id, trial_b_id, winner, ranking_json, rubric, rationale, created_at), `jobs`, `benchmarks`.",
					},
					"job_ids": map[string]any{
						"type":        "array",
						"items":       map[string]any{"type": "string"},
						"description": "Optional list of job IDs exposed to the script as `prism.PINNED_JOB_IDS`.",
					},
					"timeout_sec": map[string]any{
						"type":        "integer",
						"description": "Execution timeout in seconds (1..120, default 45).",
					},
				},
			},
			Handler: s.toolRunAnalysisPython,
		},
		{
			Name:        "render_chart",
			Source:      "prismbench",
			Category:    "read",
			Description: "Render a validated interactive chart card directly inside the chat stream (with hover tooltips, clickable legend toggles, Data Table toggle, and SVG/PNG export). ALWAYS compute exact numbers using run_analysis_python / aggregate_analytics / traj_analyze_funnel first; never fabricate numbers.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"chart_type", "title"},
				"properties": map[string]any{
					"chart_type": map[string]any{
						"type": "string",
						"enum": []string{"bar", "stacked_bar", "line", "scatter", "radar", "heatmap", "pie"},
					},
					"title":    map[string]any{"type": "string"},
					"subtitle": map[string]any{"type": "string", "description": "Optional cohort / filter / alignment note shown under title"},
					"x_label":  map[string]any{"type": "string"},
					"y_label":  map[string]any{"type": "string"},
					"unit":     map[string]any{"type": "string", "description": "Value suffix/unit, e.g. '%', '$', 's', 'min', 'turns', 'k tok'"},
					"categories": map[string]any{
						"type":        "array",
						"items":       map[string]any{"type": "string"},
						"description": "For bar, stacked_bar, line, radar: ordered category labels on X-axis / radar spokes",
					},
					"series": map[string]any{
						"type": "array",
						"items": map[string]any{
							"type":     "object",
							"required": []string{"name", "values"},
							"properties": map[string]any{
								"name": map[string]any{"type": "string"},
								"values": map[string]any{
									"type":  "array",
									"items": map[string]any{"type": []string{"number", "null"}},
								},
							},
						},
						"description": "For bar, stacked_bar, line, radar: named series with values aligned 1-to-1 with categories",
					},
					"points": map[string]any{
						"type": "array",
						"items": map[string]any{
							"type":     "object",
							"required": []string{"label", "x", "y"},
							"properties": map[string]any{
								"label":  map[string]any{"type": "string"},
								"group":  map[string]any{"type": "string"},
								"x":      map[string]any{"type": "number"},
								"y":      map[string]any{"type": "number"},
								"size":   map[string]any{"type": "number"},
								"pareto": map[string]any{"type": "boolean"},
							},
						},
						"description": "For scatter: points with x, y, optional size & pareto flag",
					},
					"show_pareto_frontier": map[string]any{
						"type":        "boolean",
						"description": "For scatter: draw a dashed Pareto frontier connecting pareto=true points",
					},
					"rows": map[string]any{
						"type":        "array",
						"items":       map[string]any{"type": "string"},
						"description": "For heatmap: row labels (e.g. benchmark names)",
					},
					"columns": map[string]any{
						"type":        "array",
						"items":       map[string]any{"type": "string"},
						"description": "For heatmap: column labels (e.g. group names)",
					},
					"cells": map[string]any{
						"type": "array",
						"items": map[string]any{
							"type":     "object",
							"required": []string{"row", "col"},
							"properties": map[string]any{
								"row":    map[string]any{"type": "string"},
								"col":    map[string]any{"type": "string"},
								"value":  map[string]any{"type": []string{"number", "null"}},
								"label":  map[string]any{"type": "string"},
								"status": map[string]any{"type": "string", "enum": []string{"pass", "fail", "error", "na"}},
							},
						},
						"description": "For heatmap: cell entries",
					},
					"slices": map[string]any{
						"type": "array",
						"items": map[string]any{
							"type":     "object",
							"required": []string{"name", "value"},
							"properties": map[string]any{
								"name":  map[string]any{"type": "string"},
								"value": map[string]any{"type": "number"},
							},
						},
						"description": "For pie: named numeric slices",
					},
				},
			},
			Handler: s.toolRenderChart,
		},
	}
}

func (s *Server) toolRunAnalysisPython(ctx context.Context, raw json.RawMessage) assistantToolResult {
	var args struct {
		Code       string   `json:"code"`
		JobIDs     []string `json:"job_ids"`
		TimeoutSec int      `json:"timeout_sec"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return errToolResult("invalid arguments: " + err.Error())
	}
	code := strings.TrimSpace(args.Code)
	if code == "" {
		return errToolResult("code is required")
	}
	if s.analyticsSandbox == nil {
		return errToolResult("analytics python sandbox is not configured")
	}

	timeout := defaultAnalyticsPythonTimeout
	if args.TimeoutSec > 0 {
		timeout = time.Duration(args.TimeoutSec) * time.Second
		if timeout > maxAnalyticsPythonTimeout {
			timeout = maxAnalyticsPythonTimeout
		}
	}

	out, err := s.analyticsSandbox.RunPython(ctx, code, args.JobIDs, timeout)
	if err != nil {
		return errToolResult(err.Error())
	}

	payload := map[string]any{
		"ok":               out.ExitCode == 0 && !out.TimedOut,
		"exit_code":        out.ExitCode,
		"duration_ms":      out.DurationMS,
		"cold_start":       out.ColdStart,
		"timed_out":        out.TimedOut,
		"stdout":           out.Stdout,
		"stderr":           out.Stderr,
		"stdout_truncated": out.StdoutTruncated,
		"stderr_truncated": out.StderrTruncated,
	}

	if out.ExitCode != 0 || out.TimedOut {
		b, _ := json.MarshalIndent(payload, "", "  ")
		summary := fmt.Sprintf("Python exited with code %d (%dms)", out.ExitCode, out.DurationMS)
		if out.TimedOut {
			summary = fmt.Sprintf("Python timed out after %s", timeout)
		}
		return assistantToolResult{
			OK:      false,
			Text:    string(b),
			Summary: summary,
		}
	}

	modeTag := "warm"
	if out.ColdStart {
		modeTag = "cold-start"
	}
	return okToolResult(payload, fmt.Sprintf("Python OK (%s, %dms)", modeTag, out.DurationMS))
}

func (s *Server) toolRenderChart(_ context.Context, raw json.RawMessage) assistantToolResult {
	var spec map[string]any
	if err := json.Unmarshal(raw, &spec); err != nil {
		return errToolResult("invalid chart JSON: " + err.Error())
	}
	chartType, _ := spec["chart_type"].(string)
	chartType = strings.ToLower(strings.TrimSpace(chartType))
	title, _ := spec["title"].(string)
	title = strings.TrimSpace(title)
	if title == "" {
		return errToolResult("chart title is required")
	}

	switch chartType {
	case "bar", "stacked_bar", "line", "radar":
		cats, _ := spec["categories"].([]any)
		series, _ := spec["series"].([]any)
		if len(cats) == 0 || len(series) == 0 {
			return errToolResult(fmt.Sprintf("%s chart requires non-empty categories and series", chartType))
		}
		if len(cats) > 60 {
			return errToolResult("categories exceeds maximum of 60 items; aggregate or filter top items")
		}
		for i, rawS := range series {
			sm, ok := rawS.(map[string]any)
			if !ok {
				return errToolResult(fmt.Sprintf("series[%d] must be an object", i))
			}
			vals, _ := sm["values"].([]any)
			if len(vals) != len(cats) {
				return errToolResult(fmt.Sprintf("series[%d].values length (%d) must match categories length (%d)", i, len(vals), len(cats)))
			}
		}
	case "scatter":
		pts, _ := spec["points"].([]any)
		if len(pts) == 0 {
			return errToolResult("scatter chart requires non-empty points array")
		}
		if len(pts) > 200 {
			return errToolResult("scatter chart supports at most 200 points")
		}
	case "heatmap":
		rows, _ := spec["rows"].([]any)
		cols, _ := spec["columns"].([]any)
		cells, _ := spec["cells"].([]any)
		if len(rows) == 0 || len(cols) == 0 || len(cells) == 0 {
			return errToolResult("heatmap chart requires non-empty rows, columns, and cells")
		}
		if len(rows) > 60 || len(cols) > 20 {
			return errToolResult("heatmap supports at most 60 rows and 20 columns")
		}
	case "pie":
		slices, _ := spec["slices"].([]any)
		if len(slices) == 0 {
			return errToolResult("pie chart requires non-empty slices array")
		}
	default:
		return errToolResult(fmt.Sprintf("unsupported chart_type %q (expected bar, stacked_bar, line, scatter, radar, heatmap, or pie)", chartType))
	}

	spec["chart_type"] = chartType
	spec["title"] = title

	res := okToolResult(map[string]any{
		"rendered":   true,
		"chart_type": chartType,
		"title":      title,
	}, fmt.Sprintf("Chart: %s (%s)", title, chartType))
	res.ChartCard = spec
	return res
}
