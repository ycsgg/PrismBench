package main

import (
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/gateway"
)

func runJobs(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: prism jobs <list|status|pause|resume|cancel|retry-failed|delete|ablation|export|judge> [flags]")
	}
	switch args[0] {
	case "list":
		return runJobsList(args[1:])
	case "status":
		return runJobsStatus(args[1:])
	case "pause":
		return runJobsAction("pause", "Paused", args[1:])
	case "resume":
		return runJobsAction("resume", "Resumed", args[1:])
	case "cancel":
		return runJobsCancel(args[1:])
	case "retry-failed":
		return runJobsRetryFailed(args[1:])
	case "delete":
		return runJobsDelete(args[1:])
	case "ablation":
		return runJobsAblation(args[1:])
	case "export":
		return runJobsExport(args[1:])
	case "judge":
		return runJobsJudge(args[1:])
	default:
		return fmt.Errorf("unknown jobs subcommand %q (expected list, status, pause, resume, cancel, retry-failed, delete, ablation, export, or judge)", args[0])
	}
}

func runJobsList(args []string) error {
	fs := flag.NewFlagSet("jobs list", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	serverURL := fs.String("server", defaultServerURL(), "prismd server URL")
	jsonOut := fs.Bool("json", false, "Output raw JSON")
	if _, err := parseFlagsFlexible(fs, args); err != nil {
		return err
	}

	endpoint := strings.TrimRight(*serverURL, "/") + "/api/v1/jobs"
	var body struct {
		Items []domain.Job `json:"items"`
	}
	if _, err := doAPIJSON(http.MethodGet, endpoint, nil, &body); err != nil {
		return err
	}
	if body.Items == nil {
		body.Items = []domain.Job{}
	}
	if *jsonOut {
		return printJSON(body.Items)
	}
	tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tNAME\tSTATUS\tMODE\tPROGRESS\tPASSED\tCOST")
	for _, j := range body.Items {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%d/%d\t%d\t%s\n",
			j.ID, j.Name, j.Status, j.Mode, j.CompletedTrials, j.TotalTrials, j.PassedTrials, formatNativeCost(j.TotalCostNative, j.Currency, j.TotalCostUSD))
	}
	return tw.Flush()
}

type jobDetailPayload struct {
	Job     *domain.Job    `json:"job"`
	Trials  []domain.Trial `json:"trials"`
	Summary map[string]any `json:"summary,omitempty"`
}

func fetchJobStatusSnapshot(serverURL, jobID string) (*jobDetailPayload, []gateway.LaneStatus, error) {
	base := strings.TrimRight(serverURL, "/")
	var detail jobDetailPayload
	if _, err := doAPIJSON(http.MethodGet, base+"/api/v1/jobs/"+jobID, nil, &detail); err != nil {
		return nil, nil, err
	}
	var leasesResp struct {
		Items []gateway.LaneStatus `json:"items"`
	}
	// Best-effort fetch of live model leases
	_, _ = doAPIJSON(http.MethodGet, base+"/api/v1/runtime/model-leases/status", nil, &leasesResp)
	if leasesResp.Items == nil {
		leasesResp.Items = []gateway.LaneStatus{}
	}
	return &detail, leasesResp.Items, nil
}

func isTerminalJobStatus(status string) bool {
	return status == domain.StatusCompleted || status == domain.StatusFailed || status == domain.StatusCancelled
}

func watchJobStatus(serverURL, jobID string, interval time.Duration, jsonOut bool) error {
	if interval <= 0 {
		interval = 3 * time.Second
	}
	for {
		detail, leases, err := fetchJobStatusSnapshot(serverURL, jobID)
		if err != nil {
			return err
		}
		terminal := detail.Job != nil && isTerminalJobStatus(detail.Job.Status)
		if terminal || !jsonOut {
			if jsonOut {
				return printJSON(map[string]any{
					"job":          detail.Job,
					"trials":       detail.Trials,
					"summary":      detail.Summary,
					"model_leases": leases,
				})
			}
			renderJobStatusText(detail, leases)
		}
		if terminal {
			return nil
		}
		time.Sleep(interval)
	}
}

func runJobsStatus(args []string) error {
	fs := flag.NewFlagSet("jobs status", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	watch := fs.Bool("watch", false, "Poll until job reaches a terminal state")
	interval := fs.Duration("interval", 3*time.Second, "Polling interval when --watch is set")
	serverURL := fs.String("server", defaultServerURL(), "prismd server URL")
	jsonOut := fs.Bool("json", false, "Output raw JSON")
	pos, err := parseFlagsFlexible(fs, args)
	if err != nil {
		return err
	}
	if len(pos) < 1 || strings.TrimSpace(pos[0]) == "" {
		return fmt.Errorf("usage: prism jobs status <job_id> [--watch] [--interval 3s] [--server ...] [--json]")
	}
	jobID := strings.TrimSpace(pos[0])
	if *watch {
		return watchJobStatus(*serverURL, jobID, *interval, *jsonOut)
	}
	detail, leases, err := fetchJobStatusSnapshot(*serverURL, jobID)
	if err != nil {
		return err
	}
	if *jsonOut {
		return printJSON(map[string]any{
			"job":          detail.Job,
			"trials":       detail.Trials,
			"summary":      detail.Summary,
			"model_leases": leases,
		})
	}
	renderJobStatusText(detail, leases)
	return nil
}

func renderJobStatusText(detail *jobDetailPayload, leases []gateway.LaneStatus) {
	if detail == nil || detail.Job == nil {
		return
	}
	j := detail.Job
	passRate := 0.0
	if j.CompletedTrials > 0 {
		passRate = float64(j.PassedTrials) / float64(j.CompletedTrials) * 100
	}
	fmt.Fprintf(stdout, "Job %s (%s)  status=%s  mode=%s\n", j.ID, j.Name, j.Status, j.Mode)
	fmt.Fprintf(stdout, "  Progress: %d/%d completed  passed=%d (%.1f%%)  failed=%d  cost=%s  tokens=%d in / %d out\n",
		j.CompletedTrials, j.TotalTrials, j.PassedTrials, passRate, j.FailedTrials,
		formatNativeCost(j.TotalCostNative, j.Currency, j.TotalCostUSD), j.TotalInputTokens, j.TotalOutputTokens)
	if j.Error != "" {
		fmt.Fprintf(stdout, "  Error:    %s\n", j.Error)
	}
	if len(leases) > 0 {
		var parts []string
		for _, ln := range leases {
			parts = append(parts, fmt.Sprintf("%s=%d/%d(q=%d)", ln.ModelKey, ln.Busy, ln.Limit, ln.Queued))
		}
		fmt.Fprintf(stdout, "  Leases:   %s\n", strings.Join(parts, ", "))
	}

	tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "TRIAL_ID\tSTATUS\tREWARD\tTURNS\tTOKENS\tTTFT_MS\tTPS\tCOST\tGROUP")
	for _, tr := range detail.Trials {
		rw := "-"
		if tr.Reward != nil {
			rw = fmt.Sprintf("%s(%.2f)", tr.Reward.Status, tr.Reward.Score)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%d/%d\t%.0f\t%.1f\t%s\t%s\n",
			tr.ID, tr.Status, rw, tr.Turns, tr.InputTokens, tr.OutputTokens,
			tr.AvgTTFTMS, tr.TPS, formatNativeCost(tr.CostNative, tr.Currency, tr.CostUSD), tr.GroupKey)
	}
	_ = tw.Flush()
}

func formatNativeCost(native float64, currency string, usd float64) string {
	cur := strings.ToUpper(strings.TrimSpace(currency))
	val := native
	if val == 0 && usd > 0 {
		val = usd
		if cur == "" {
			cur = "USD"
		}
	}
	if cur == "" || cur == "USD" {
		return fmt.Sprintf("$%.4f", val)
	}
	return fmt.Sprintf("%.4f %s", val, cur)
}

func runJobsAction(action, verb string, args []string) error {
	fs := flag.NewFlagSet("jobs "+action, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	serverURL := fs.String("server", defaultServerURL(), "prismd server URL")
	jsonOut := fs.Bool("json", false, "Output raw JSON")
	pos, err := parseFlagsFlexible(fs, args)
	if err != nil {
		return err
	}
	if len(pos) < 1 || strings.TrimSpace(pos[0]) == "" {
		return fmt.Errorf("usage: prism jobs %s <job_id> [--server ...] [--json]", action)
	}
	jobID := strings.TrimSpace(pos[0])
	endpoint := strings.TrimRight(*serverURL, "/") + "/api/v1/jobs/" + jobID + "/" + action
	var job domain.Job
	if _, err := doAPIJSON(http.MethodPost, endpoint, nil, &job); err != nil {
		return err
	}
	if *jsonOut {
		return printJSON(job)
	}
	fmt.Fprintf(stdout, "%s job %s (status=%s)\n", verb, job.ID, job.Status)
	return nil
}

func runJobsCancel(args []string) error {
	fs := flag.NewFlagSet("jobs cancel", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	serverURL := fs.String("server", defaultServerURL(), "prismd server URL")
	jsonOut := fs.Bool("json", false, "Output raw JSON")
	pos, err := parseFlagsFlexible(fs, args)
	if err != nil {
		return err
	}
	if len(pos) < 1 || strings.TrimSpace(pos[0]) == "" {
		return fmt.Errorf("usage: prism jobs cancel <job_id> [--server ...] [--json]")
	}
	jobID := strings.TrimSpace(pos[0])
	endpoint := strings.TrimRight(*serverURL, "/") + "/api/v1/jobs/" + jobID + "/cancel"
	var job domain.Job
	if _, err := doAPIJSON(http.MethodPost, endpoint, nil, &job); err != nil {
		return err
	}
	if *jsonOut {
		return printJSON(job)
	}
	fmt.Fprintf(stdout, "Cancelled job %s (status=%s)\n", job.ID, job.Status)
	return nil
}

func runJobsRetryFailed(args []string) error {
	fs := flag.NewFlagSet("jobs retry-failed", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	includeTimeout := fs.Bool("include-timeout", false, "Also retry completed trials whose reward status is timeout")
	trialsRaw := fs.String("trials", "", "Optional comma-separated explicit trial IDs to retry")
	serverURL := fs.String("server", defaultServerURL(), "prismd server URL")
	jsonOut := fs.Bool("json", false, "Output raw JSON")
	pos, err := parseFlagsFlexible(fs, args)
	if err != nil {
		return err
	}
	if len(pos) < 1 || strings.TrimSpace(pos[0]) == "" {
		return fmt.Errorf("usage: prism jobs retry-failed <job_id> [--include-timeout] [--trials id1,id2] [--server ...] [--json]")
	}
	jobID := strings.TrimSpace(pos[0])
	endpoint := strings.TrimRight(*serverURL, "/") + "/api/v1/jobs/" + jobID + "/retry-failed"
	reqBody := map[string]any{
		"include_timeout": *includeTimeout,
	}
	if tids := splitCSV(*trialsRaw); len(tids) > 0 {
		reqBody["trial_ids"] = tids
	}
	var res map[string]any
	if _, err := doAPIJSON(http.MethodPost, endpoint, reqBody, &res); err != nil {
		return err
	}
	if *jsonOut {
		return printJSON(res)
	}
	fmt.Fprintf(stdout, "Retried failed trials for job %s: retried=%v\n", jobID, res["retried_trial_ids"])
	return nil
}

func runJobsDelete(args []string) error {
	fs := flag.NewFlagSet("jobs delete", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	force := fs.Bool("force", false, "Cancel running job before deleting")
	serverURL := fs.String("server", defaultServerURL(), "prismd server URL")
	jsonOut := fs.Bool("json", false, "Output raw JSON")
	pos, err := parseFlagsFlexible(fs, args)
	if err != nil {
		return err
	}
	if len(pos) < 1 || strings.TrimSpace(pos[0]) == "" {
		return fmt.Errorf("usage: prism jobs delete <job_id> [--force] [--server ...] [--json]")
	}
	jobID := strings.TrimSpace(pos[0])
	endpoint := strings.TrimRight(*serverURL, "/") + "/api/v1/jobs/" + jobID
	if *force {
		endpoint += "?force=true"
	}
	var res map[string]any
	if _, err := doAPIJSON(http.MethodDelete, endpoint, nil, &res); err != nil {
		return err
	}
	if *jsonOut {
		return printJSON(res)
	}
	fmt.Fprintf(stdout, "Deleted job %s\n", jobID)
	return nil
}

func runJobsAblation(args []string) error {
	fs := flag.NewFlagSet("jobs ablation", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	groupBy := fs.String("group-by", "", "Optional comma-separated axes to group by")
	serverURL := fs.String("server", defaultServerURL(), "prismd server URL")
	jsonOut := fs.Bool("json", false, "Output raw JSON")
	pos, err := parseFlagsFlexible(fs, args)
	if err != nil {
		return err
	}
	if len(pos) < 1 || strings.TrimSpace(pos[0]) == "" {
		return fmt.Errorf("usage: prism jobs ablation <job_id> [--group-by axis1,axis2] [--server ...] [--json]")
	}
	jobID := strings.TrimSpace(pos[0])
	endpoint := strings.TrimRight(*serverURL, "/") + "/api/v1/jobs/" + jobID + "/ablation"
	if strings.TrimSpace(*groupBy) != "" {
		endpoint += "?group_by=" + url.QueryEscape(strings.TrimSpace(*groupBy))
	}
	var report domain.AblationReport
	if _, err := doAPIJSON(http.MethodGet, endpoint, nil, &report); err != nil {
		return err
	}
	if *jsonOut {
		return printJSON(report)
	}
	fmt.Fprintf(stdout, "Ablation Report: %s (%s, status=%s)\n", report.JobID, report.JobName, report.Status)
	tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "GROUP\tTRIALS\tPASS_RATE\tAVG_SCORE\tAVG_TURNS\tAVG_TTFT\tAVG_TPS\tAVG_COST\tELO")
	for _, g := range report.Groups {
		elo := "-"
		if g.Elo != nil {
			elo = fmt.Sprintf("%.0f", *g.Elo)
		}
		fmt.Fprintf(tw, "%s\t%d/%d\t%.1f%%\t%.3f\t%.1f\t%.0fms\t%.1f\t%s\t%s\n",
			g.GroupKey, g.CompletedTrials, g.TotalTrials, g.PassRate*100, g.AvgScore,
			g.AvgTurns, g.AvgTTFTMS, g.AvgTPS, formatNativeCost(g.AvgCostNative, g.Currency, g.AvgCostUSD), elo)
	}
	return tw.Flush()
}

func runJobsExport(args []string) error {
	fs := flag.NewFlagSet("jobs export", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	format := fs.String("format", "zip", "Export format (zip | csv | json)")
	outPath := fs.String("o", "", "Output file path (default <job_id>-export.<ext>)")
	serverURL := fs.String("server", defaultServerURL(), "prismd server URL")
	pos, err := parseFlagsFlexible(fs, args)
	if err != nil {
		return err
	}
	if len(pos) < 1 || strings.TrimSpace(pos[0]) == "" {
		return fmt.Errorf("usage: prism jobs export <job_id> [--format zip|csv|json] [-o path] [--server ...]")
	}
	jobID := strings.TrimSpace(pos[0])
	fmtVal := strings.ToLower(strings.TrimSpace(*format))
	if fmtVal != "zip" && fmtVal != "csv" && fmtVal != "json" {
		return fmt.Errorf("invalid --format %q (expected zip, csv, or json)", *format)
	}

	endpoint := fmt.Sprintf("%s/api/v1/jobs/%s/export?format=%s", strings.TrimRight(*serverURL, "/"), jobID, fmtVal)
	raw, _, _, err := doAPIRaw(http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}

	target := strings.TrimSpace(*outPath)
	if target == "" {
		if fmtVal == "csv" {
			target = fmt.Sprintf("%s-trials.csv", jobID)
		} else {
			target = fmt.Sprintf("%s-export.%s", jobID, fmtVal)
		}
	}
	if dir := filepath.Dir(target); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	if err := os.WriteFile(target, raw, 0o644); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Exported job %s (%s) -> %s (%d bytes)\n", jobID, fmtVal, target, len(raw))
	return nil
}

func runJobsJudge(args []string) error {
	fs := flag.NewFlagSet("jobs judge", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	mode := fs.String("mode", "rubric", "Judge mode (rubric | pairwise)")
	modelID := fs.String("model", "", "Registered judge model asset ID")
	taskID := fs.String("task", "", "Optional benchmark task ID filter")
	rubric := fs.String("rubric", "", "Optional custom grading rubric")
	maxPairs := fs.Int("max-pairs", 10, "Max pairwise comparisons (pairwise mode)")
	posSwap := fs.Bool("position-swap", true, "Run A/B + B/A position swap debiasing (pairwise mode)")
	syncFlag := fs.Bool("sync", false, "Wait synchronously for judge run to complete")
	serverURL := fs.String("server", defaultServerURL(), "prismd server URL")
	jsonOut := fs.Bool("json", false, "Output raw JSON")
	pos, err := parseFlagsFlexible(fs, args)
	if err != nil {
		return err
	}
	if len(pos) < 1 || strings.TrimSpace(pos[0]) == "" {
		return fmt.Errorf("usage: prism jobs judge <job_id> --mode rubric|pairwise --model <judge_model_id> [--task ...] [--rubric ...] [--max-pairs 10] [--position-swap=true] [--sync] [--server ...] [--json]")
	}
	jobID := strings.TrimSpace(pos[0])
	m := strings.ToLower(strings.TrimSpace(*mode))
	if m != "rubric" && m != "pairwise" {
		return fmt.Errorf("invalid --mode %q (expected rubric or pairwise)", *mode)
	}
	if strings.TrimSpace(*modelID) == "" {
		return fmt.Errorf("--model <judge_model_id> is required")
	}

	reqBody := map[string]any{
		"judge_model_id": strings.TrimSpace(*modelID),
		"sync":           *syncFlag,
	}
	if strings.TrimSpace(*taskID) != "" {
		reqBody["task_id"] = strings.TrimSpace(*taskID)
	}
	if strings.TrimSpace(*rubric) != "" {
		reqBody["rubric"] = strings.TrimSpace(*rubric)
	}
	if m == "pairwise" {
		reqBody["max_pairs"] = *maxPairs
		reqBody["position_swap"] = *posSwap
	}

	endpoint := fmt.Sprintf("%s/api/v1/jobs/%s/judge/%s", strings.TrimRight(*serverURL, "/"), jobID, m)
	var res map[string]any
	if _, err := doAPIJSON(http.MethodPost, endpoint, reqBody, &res); err != nil {
		return err
	}
	if *jsonOut {
		return printJSON(res)
	}
	fmt.Fprintf(stdout, "Judge (%s) for job %s using model %s: status=%v completed=%v/%v\n",
		m, jobID, *modelID, res["status"], res["completed"], res["total"])
	return nil
}

func runTrials(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: prism trials <pause|resume|retry|cancel|traces> <trial_id> [flags]")
	}
	switch args[0] {
	case "pause":
		return runTrialsAction("pause", "Paused", args[1:])
	case "resume":
		return runTrialsAction("resume", "Resumed", args[1:])
	case "retry":
		return runTrialsRetry(args[1:])
	case "cancel":
		return runTrialsCancel(args[1:])
	case "traces":
		return runTrialsTraces(args[1:])
	default:
		return fmt.Errorf("unknown trials subcommand %q (expected pause, resume, retry, cancel, or traces)", args[0])
	}
}

func runTrialsRetry(args []string) error {
	fs := flag.NewFlagSet("trials retry", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	serverURL := fs.String("server", defaultServerURL(), "prismd server URL")
	jsonOut := fs.Bool("json", false, "Output raw JSON")
	pos, err := parseFlagsFlexible(fs, args)
	if err != nil {
		return err
	}
	if len(pos) < 1 || strings.TrimSpace(pos[0]) == "" {
		return fmt.Errorf("usage: prism trials retry <trial_id> [--server ...] [--json]")
	}
	trialID := strings.TrimSpace(pos[0])
	endpoint := strings.TrimRight(*serverURL, "/") + "/api/v1/trials/" + trialID + "/retry"
	var res struct {
		Job   *domain.Job   `json:"job"`
		Trial *domain.Trial `json:"trial"`
	}
	if _, err := doAPIJSON(http.MethodPost, endpoint, nil, &res); err != nil {
		return err
	}
	if *jsonOut {
		return printJSON(res)
	}
	jobID := ""
	if res.Job != nil {
		jobID = res.Job.ID
	}
	status := "pending"
	if res.Trial != nil && res.Trial.Status != "" {
		status = res.Trial.Status
	}
	fmt.Fprintf(stdout, "Retried trial %s (job=%s status=%s)\n", trialID, jobID, status)
	return nil
}

func runTrialsAction(action, verb string, args []string) error {
	fs := flag.NewFlagSet("trials "+action, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	serverURL := fs.String("server", defaultServerURL(), "prismd server URL")
	jsonOut := fs.Bool("json", false, "Output raw JSON")
	pos, err := parseFlagsFlexible(fs, args)
	if err != nil {
		return err
	}
	if len(pos) < 1 || strings.TrimSpace(pos[0]) == "" {
		return fmt.Errorf("usage: prism trials %s <trial_id> [--server ...] [--json]", action)
	}
	trialID := strings.TrimSpace(pos[0])
	endpoint := strings.TrimRight(*serverURL, "/") + "/api/v1/trials/" + trialID + "/" + action
	var trial domain.Trial
	if _, err := doAPIJSON(http.MethodPost, endpoint, nil, &trial); err != nil {
		return err
	}
	if *jsonOut {
		return printJSON(trial)
	}
	fmt.Fprintf(stdout, "%s trial %s (status=%s)\n", verb, trial.ID, trial.Status)
	return nil
}

func runTrialsCancel(args []string) error {
	fs := flag.NewFlagSet("trials cancel", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	serverURL := fs.String("server", defaultServerURL(), "prismd server URL")
	jsonOut := fs.Bool("json", false, "Output raw JSON")
	pos, err := parseFlagsFlexible(fs, args)
	if err != nil {
		return err
	}
	if len(pos) < 1 || strings.TrimSpace(pos[0]) == "" {
		return fmt.Errorf("usage: prism trials cancel <trial_id> [--server ...] [--json]")
	}
	trialID := strings.TrimSpace(pos[0])
	endpoint := strings.TrimRight(*serverURL, "/") + "/api/v1/trials/" + trialID + "/cancel"
	var trial domain.Trial
	if _, err := doAPIJSON(http.MethodPost, endpoint, nil, &trial); err != nil {
		return err
	}
	if *jsonOut {
		return printJSON(trial)
	}
	fmt.Fprintf(stdout, "Cancelled trial %s (status=%s)\n", trial.ID, trial.Status)
	return nil
}

func runTrialsTraces(args []string) error {
	fs := flag.NewFlagSet("trials traces", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	stream := fs.String("stream", "", "Optional stream filter (llm | tool | net)")
	includeRaw := fs.Bool("include-raw", false, "Include full untruncated request & response payloads")
	expandRefs := fs.Bool("expand-refs", false, "Expand O(N) deduplicated request references into full per-turn payloads (implies --include-raw)")
	serverURL := fs.String("server", defaultServerURL(), "prismd server URL")
	jsonOut := fs.Bool("json", false, "Output raw JSON")
	pos, err := parseFlagsFlexible(fs, args)
	if err != nil {
		return err
	}
	if len(pos) < 1 || strings.TrimSpace(pos[0]) == "" {
		return fmt.Errorf("usage: prism trials traces <trial_id> [--stream llm|tool|net] [--include-raw] [--expand-refs] [--server ...] [--json]")
	}
	trialID := strings.TrimSpace(pos[0])
	u, err := url.Parse(strings.TrimRight(*serverURL, "/") + "/api/v1/trials/" + trialID + "/traces")
	if err != nil {
		return err
	}
	qv := u.Query()
	if strings.TrimSpace(*stream) != "" {
		qv.Set("stream", strings.TrimSpace(*stream))
	}
	if *includeRaw || *expandRefs {
		qv.Set("include_raw", "true")
	}
	if *expandRefs {
		qv.Set("expand_refs", "true")
	}
	u.RawQuery = qv.Encode()

	var body struct {
		TrialID string              `json:"trial_id"`
		Count   int                 `json:"count"`
		Items   []domain.TraceEvent `json:"items"`
	}
	if _, err := doAPIJSON(http.MethodGet, u.String(), nil, &body); err != nil {
		return err
	}
	if *jsonOut {
		return printJSON(body)
	}
	tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "SEQ\tSTREAM\tTURN\tMODEL/CMD\tTOKENS\tTTFT_MS\tDUR_MS\tSTATUS/ACTION")
	for _, ev := range body.Items {
		what := ev.Model
		status := fmt.Sprintf("%d", ev.StatusCode)
		if ev.Stream == domain.StreamTool {
			what = ev.Cmd
			status = "ok"
			if ev.ExitCode != nil {
				status = fmt.Sprintf("exit=%d", *ev.ExitCode)
			}
		} else if ev.Stream == domain.StreamNet {
			what = ev.Domain
			status = ev.Action
		}
		fmt.Fprintf(tw, "%d\t%s\t%d\t%s\t%d/%d\t%d\t%d\t%s\n",
			ev.Seq, ev.Stream, ev.Turn, what, ev.InputTokens, ev.OutputTokens, ev.TTFTMS, ev.DurationMS, status)
	}
	return tw.Flush()
}
