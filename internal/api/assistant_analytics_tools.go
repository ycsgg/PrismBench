package api

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"time"
)

func (s *Server) buildAdvancedAnalyticsTools() []assistantToolSpec {
	return []assistantToolSpec{
		{
			Name:        "run_analysis_python",
			Source:      "prismbench",
			Category:    "read",
			Description: "Execute arbitrary Python 3 data analysis and interactive/publication-grade visualization inside an isolated, read-only, network-disabled analytics sandbox (pre-installed: pandas, numpy, scipy, plotly, matplotlib, seaborn, sqlite3). A fresh sanitized snapshot of all PrismBench jobs, trials, benchmarks, typed metrics, milestones, observations, and arena comparisons is mounted at /data/analytics.db with helper module `import prism` (`prism.load_trials(job_ids=None)`, `prism.load_metrics(job_ids=None)`, `prism.load_milestones(job_ids=None)`, `prism.load_observations(job_ids=None)`, `prism.load_comparisons(job_ids=None)`, `prism.load_jobs(job_ids=None)`, `prism.load_benchmarks()`, `prism.query_sql(sql)`, `prism.PINNED_JOB_IDS`). PrismBench's visual theme is pre-loaded (`prism.PALETTE`, `prism.STATUS_COLORS`, default Plotly template `prismbench`). Use `prism.save_plotly(title, subtitle=\"\", fig=fig)` (preferred for interactive charts with hover tooltips, zoom, legend toggles, and light/dark adaptation: `scatter`, `bar`, `box`, `violin`, `heatmap`, `histogram`, `contour`, `pie`, `subplots`; avoid hardcoding black/#0f172a trace text colors) OR `prism.save_figure(title, subtitle=\"\", fig=None)` for custom Matplotlib/Seaborn static figures (combined max 4 per script). Do NOT duplicate `title` inside `fig.suptitle()` or `layout.title` because the frontend card header already renders `title` and `subtitle`. Print concise JSON or structured results to stdout.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"code"},
				"properties": map[string]any{
					"code": map[string]any{
						"type":        "string",
						"description": "Python 3 script to run. Available: `import prism, pandas as pd, numpy as np, scipy, plotly.express as px, plotly.graph_objects as go, matplotlib.pyplot as plt, seaborn as sns, sqlite3, json`. PrismBench's matching visual theme is auto-applied (`prism.PALETTE`, `prism.STATUS_COLORS`, default Plotly template `prismbench`). Preferred interactive output: `prism.save_plotly(title, subtitle=\"\", fig=fig)` (supported traces: scatter, bar, box, violin, heatmap, histogram, histogram2d, contour, pie; pass `render_mode='svg'` if using px.scatter on >1000 rows; inherit default theme text colors so dark mode stays legible). Custom static output: `prism.save_figure(title, subtitle=\"\", fig=None)` (max 4 charts total per script; do NOT duplicate `title` inside `layout.title` / `fig.suptitle()`). Tables: `trials` (passed is nullable bool: True/False/NaN; outcome: passed|evaluated|pending_evaluation|failed_grade|wall_timeout|budget_tripped|runtime_error|cancelled|in_progress; plus benchmark, model, harness, toolset, mcp, prompt, context, net_profile, harness_params, axes, score, reward_status, cost, currency, turns, tool_calls, tokens, duration_sec, ttft_ms, tps, repeat_index), `trial_metrics` (trial_id, job_id, evaluator_id, metric_name, kind, bool_val, num_val, text_val, unit, direction, baseline, is_gate), `trial_milestones` (trial_id, job_id, milestone_id, label, grp, ord, achieved, value, max_value, achieved_at_ms, source='final'|'live' — includes real-time live_observer milestones even before final grading), `trial_observations` (id, trial_id, job_id, source, evaluator_id, judge_id, input_scope, passed, score, rationale, created_at), `arena_comparisons` (id, job_id, task_id, mode, judge_kind, judge_id, trial_a_id, trial_b_id, winner, ranking_json, rubric, rationale, created_at), `jobs`, `benchmarks`.",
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
			Description: "Render a validated simple interactive chart card directly inside the chat stream (with hover tooltips, clickable legend toggles, Data Table toggle, and SVG/PNG export). Supports `bar`, `stacked_bar`, `line`, `scatter`, `pie`, `heatmap`, and `radar`. For complex or large charts (boxplot/violin, ECDF, >15-cell heatmaps, log-scale plots, multi-panel subplots, UpSet, CI/error bars), use `prism.save_figure(...)` inside `run_analysis_python` instead. ALWAYS compute exact numbers first; never fabricate numbers.",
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
					"x_unit":   map[string]any{"type": "string", "description": "Optional X-axis value suffix/unit for scatter charts (e.g. '$', 's', 'min', 'k tok')"},
					"y_unit":   map[string]any{"type": "string", "description": "Optional Y-axis value suffix/unit for scatter charts (e.g. '%', 'score', 's')"},
					"x_goal": map[string]any{
						"type":        "string",
						"enum":        []string{"min", "max"},
						"description": "For scatter with show_pareto_frontier=true: optimization direction on X-axis (default 'min', e.g. lower cost/time is better)",
					},
					"y_goal": map[string]any{
						"type":        "string",
						"enum":        []string{"min", "max"},
						"description": "For scatter with show_pareto_frontier=true: optimization direction on Y-axis (default 'max', e.g. higher pass rate/score is better)",
					},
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
						"description": "For scatter: points with numeric x, y, optional size & pareto flag (pareto is overwritten server-side when show_pareto_frontier=true)",
					},
					"show_pareto_frontier": map[string]any{
						"type":        "boolean",
						"description": "For scatter: compute exact mathematical Pareto frontier server-side using x_goal (default 'min') and y_goal (default 'max') and draw the dashed frontier line",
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
								"row":   map[string]any{"type": "string"},
								"col":   map[string]any{"type": "string"},
								"value": map[string]any{"type": []string{"number", "null"}},
								"label": map[string]any{"type": "string"},
								"status": map[string]any{
									"type":        "string",
									"enum":        []string{"pass", "warn", "fail", "error", "na"},
									"description": "Semantic color status: pass=green, warn=amber, fail=rose/red, error=violet, na=gray",
								},
							},
						},
						"description": "For heatmap: cell entries. Every cell's row and col MUST exactly match an entry in rows and columns. Semantic status colors: pass=green, warn=amber, fail=rose/red, error=violet, na=gray.",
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
	if len(out.Figures) > 0 {
		payload["figures"] = out.Figures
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
	summary := fmt.Sprintf("Python OK (%s, %dms)", modeTag, out.DurationMS)
	if len(out.Figures) > 0 {
		noun := "figures"
		if len(out.Figures) == 1 {
			noun = "figure"
		}
		summary = fmt.Sprintf("Python OK (%s, %dms, %d %s)", modeTag, out.DurationMS, len(out.Figures), noun)
	}
	res := okToolResult(payload, summary)
	if len(out.Figures) > 0 {
		res.Figures = out.Figures
	}
	return res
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

	resPayload := map[string]any{
		"rendered":   true,
		"chart_type": chartType,
		"title":      title,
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

		xGoal, err := parseScatterGoal(spec["x_goal"], "x_goal", "min")
		if err != nil {
			return errToolResult(err.Error())
		}
		yGoal, err := parseScatterGoal(spec["y_goal"], "y_goal", "max")
		if err != nil {
			return errToolResult(err.Error())
		}

		type scatterCoord struct {
			m     map[string]any
			label string
			x     float64
			y     float64
		}
		coords := make([]scatterCoord, 0, len(pts))
		for i, rawP := range pts {
			pm, ok := rawP.(map[string]any)
			if !ok {
				return errToolResult(fmt.Sprintf("scatter points[%d] must be an object", i))
			}
			x, xOK := asFiniteFloat64(pm["x"])
			y, yOK := asFiniteFloat64(pm["y"])
			if !xOK || !yOK {
				return errToolResult(fmt.Sprintf("scatter points[%d] must have numeric x and y", i))
			}
			lbl, _ := pm["label"].(string)
			coords = append(coords, scatterCoord{m: pm, label: lbl, x: x, y: y})
		}

		if showPareto, _ := spec["show_pareto_frontier"].(bool); showPareto {
			paretoLabels := make([]string, 0, len(coords))
			for i := range coords {
				dominated := false
				for j := range coords {
					if i == j {
						continue
					}
					if paretoDominates(coords[j].x, coords[j].y, coords[i].x, coords[i].y, xGoal, yGoal) {
						dominated = true
						break
					}
				}
				coords[i].m["pareto"] = !dominated
				if !dominated && coords[i].label != "" {
					paretoLabels = append(paretoLabels, coords[i].label)
				}
			}
			spec["x_goal"] = xGoal
			spec["y_goal"] = yGoal
			resPayload["x_goal"] = xGoal
			resPayload["y_goal"] = yGoal
			resPayload["pareto_points"] = paretoLabels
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

		rowSet := make(map[string]struct{}, len(rows))
		rowNames := make([]string, 0, len(rows))
		for i, rawR := range rows {
			rs, ok := rawR.(string)
			if !ok || strings.TrimSpace(rs) == "" {
				return errToolResult(fmt.Sprintf("heatmap rows[%d] must be a non-empty string", i))
			}
			rowSet[rs] = struct{}{}
			rowNames = append(rowNames, rs)
		}

		colSet := make(map[string]struct{}, len(cols))
		colNames := make([]string, 0, len(cols))
		for i, rawC := range cols {
			cs, ok := rawC.(string)
			if !ok || strings.TrimSpace(cs) == "" {
				return errToolResult(fmt.Sprintf("heatmap columns[%d] must be a non-empty string", i))
			}
			colSet[cs] = struct{}{}
			colNames = append(colNames, cs)
		}

		var mismatches []string
		totalMismatches := 0
		for i, rawCell := range cells {
			cm, ok := rawCell.(map[string]any)
			if !ok {
				return errToolResult(fmt.Sprintf("heatmap cells[%d] must be an object", i))
			}
			rVal, rOK := cm["row"].(string)
			cVal, cOK := cm["col"].(string)
			if !rOK || strings.TrimSpace(rVal) == "" || !cOK || strings.TrimSpace(cVal) == "" {
				return errToolResult(fmt.Sprintf("heatmap cells[%d] must have non-empty string row and col", i))
			}
			_, rowFound := rowSet[rVal]
			_, colFound := colSet[cVal]
			if !rowFound || !colFound {
				totalMismatches++
				if len(mismatches) < 5 {
					parts := make([]string, 0, 2)
					if !rowFound {
						parts = append(parts, fmt.Sprintf("row=%q", rVal))
					}
					if !colFound {
						parts = append(parts, fmt.Sprintf("col=%q", cVal))
					}
					mismatches = append(mismatches, fmt.Sprintf("cells[%d](%s)", i, strings.Join(parts, ", ")))
				}
				continue
			}
			if rawStatus, hasStatus := cm["status"]; hasStatus && rawStatus != nil {
				st, ok := rawStatus.(string)
				if !ok {
					return errToolResult(fmt.Sprintf("heatmap cells[%d].status must be a string", i))
				}
				st = strings.ToLower(strings.TrimSpace(st))
				if st != "" {
					switch st {
					case "pass", "warn", "fail", "error", "na":
						cm["status"] = st
					default:
						return errToolResult(fmt.Sprintf("heatmap cells[%d].status %q is invalid (expected pass, warn, fail, error, or na)", i, st))
					}
				}
			}
		}
		if totalMismatches > 0 {
			extra := ""
			if totalMismatches > len(mismatches) {
				extra = fmt.Sprintf(" (+%d more)", totalMismatches-len(mismatches))
			}
			return errToolResult(fmt.Sprintf(
				"heatmap cell row/col mismatch: %s%s do not match declared rows=%v or columns=%v; every cell's row and col must exactly match an entry in rows and columns",
				strings.Join(mismatches, "; "),
				extra,
				previewStringSlice(rowNames, 12),
				previewStringSlice(colNames, 12),
			))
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

	res := okToolResult(resPayload, fmt.Sprintf("Chart: %s (%s)", title, chartType))
	res.ChartCard = spec
	return res
}

func asFiniteFloat64(v any) (float64, bool) {
	f, ok := v.(float64)
	if !ok || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false
	}
	return f, true
}

func parseScatterGoal(raw any, field, defaultGoal string) (string, error) {
	if raw == nil {
		return defaultGoal, nil
	}
	s, ok := raw.(string)
	if !ok {
		return "", fmt.Errorf("scatter %s must be 'min' or 'max'", field)
	}
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return defaultGoal, nil
	}
	if s != "min" && s != "max" {
		return "", fmt.Errorf("scatter %s %q is invalid (expected 'min' or 'max')", field, s)
	}
	return s, nil
}

// paretoDominates reports whether point B (bx, by) dominates point A (ax, ay)
// under the given xGoal and yGoal ("min" or "max"): B is at least as good as A
// on both axes and strictly better on at least one axis.
func paretoDominates(bx, by, ax, ay float64, xGoal, yGoal string) bool {
	xBetterOrEq := bx <= ax
	xStrict := bx < ax
	if xGoal == "max" {
		xBetterOrEq = bx >= ax
		xStrict = bx > ax
	}
	yBetterOrEq := by >= ay
	yStrict := by > ay
	if yGoal == "min" {
		yBetterOrEq = by <= ay
		yStrict = by < ay
	}
	return xBetterOrEq && yBetterOrEq && (xStrict || yStrict)
}

func previewStringSlice(items []string, limit int) []string {
	if len(items) <= limit {
		return items
	}
	out := make([]string, 0, limit+1)
	out = append(out, items[:limit]...)
	out = append(out, fmt.Sprintf("... (+%d more)", len(items)-limit))
	return out
}
