package main

import (
	"flag"
	"fmt"
	"io"
	"net/http"
	"strings"
	"text/tabwriter"

	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/gateway"
)

func runModels(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: prism models <discover|probe> [flags]")
	}
	switch args[0] {
	case "discover":
		return runModelsDiscover(args[1:])
	case "probe":
		return runModelsProbe(args[1:])
	default:
		return fmt.Errorf("unknown models subcommand %q (expected discover or probe)", args[0])
	}
}

func runModelsDiscover(args []string) error {
	fs := flag.NewFlagSet("models discover", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	baseURL := fs.String("base-url", "", "Provider base URL (e.g. http://127.0.0.1:3425/v1)")
	apiKey := fs.String("api-key", "", "Optional inline API key")
	apiKeyEnv := fs.String("api-key-env", "", "Optional host env var holding API key")
	serverURL := fs.String("server", defaultServerURL(), "prismd server URL")
	jsonOut := fs.Bool("json", false, "Output raw JSON")
	if _, err := parseFlagsFlexible(fs, args); err != nil {
		return err
	}
	if strings.TrimSpace(*baseURL) == "" {
		return fmt.Errorf("--base-url is required")
	}

	endpoint := strings.TrimRight(*serverURL, "/") + "/api/v1/models/discover"
	var res gateway.DiscoverModelsResponse
	if _, err := doAPIJSON(http.MethodPost, endpoint, gateway.DiscoverModelsRequest{
		BaseURL:   strings.TrimSpace(*baseURL),
		APIKey:    strings.TrimSpace(*apiKey),
		APIKeyEnv: strings.TrimSpace(*apiKeyEnv),
	}, &res); err != nil {
		return err
	}

	if *jsonOut {
		return printJSON(res)
	}
	if !res.OK {
		return fmt.Errorf("discover failed (%dms): %s", res.LatencyMS, res.Error)
	}
	tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tOWNED_BY\tDISPLAY_NAME")
	for _, m := range res.Models {
		fmt.Fprintf(tw, "%s\t%s\t%s\n", m.ID, m.OwnedBy, m.DisplayName)
	}
	_ = tw.Flush()
	fmt.Fprintf(stdout, "Discovered %d model(s) in %dms\n", len(res.Models), res.LatencyMS)
	return nil
}

func runModelsProbe(args []string) error {
	fs := flag.NewFlagSet("models probe", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	baseURL := fs.String("base-url", "", "Provider base URL")
	model := fs.String("model", "", "Upstream model name to probe")
	apiKey := fs.String("api-key", "", "Optional inline API key")
	apiKeyEnv := fs.String("api-key-env", "", "Optional host env var holding API key")
	protocol := fs.String("protocol", "auto", "Protocol to probe (auto|openai_chat|openai_responses|anthropic_messages)")
	serverURL := fs.String("server", defaultServerURL(), "prismd server URL")
	jsonOut := fs.Bool("json", false, "Output raw JSON")
	if _, err := parseFlagsFlexible(fs, args); err != nil {
		return err
	}
	if strings.TrimSpace(*baseURL) == "" || strings.TrimSpace(*model) == "" {
		return fmt.Errorf("--base-url and --model are required")
	}

	endpoint := strings.TrimRight(*serverURL, "/") + "/api/v1/models/probe"
	var res gateway.ProbeResponse
	if _, err := doAPIJSON(http.MethodPost, endpoint, gateway.ProbeRequest{
		BaseURL:       strings.TrimSpace(*baseURL),
		APIKey:        strings.TrimSpace(*apiKey),
		APIKeyEnv:     strings.TrimSpace(*apiKeyEnv),
		UpstreamModel: strings.TrimSpace(*model),
		Protocol:      strings.TrimSpace(*protocol),
	}, &res); err != nil {
		return err
	}

	if *jsonOut {
		return printJSON(res)
	}
	tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "PROTOCOL\tSUPPORTED\tSTATUS\tTTFT_MS\tLATENCY_MS\tREASONING\tERROR")
	for _, r := range res.Results {
		fmt.Fprintf(tw, "%s\t%v\t%d\t%d\t%d\t%v\t%s\n",
			r.Protocol, r.Supported, r.StatusCode, r.TTFTMS, r.LatencyMS, r.HasReasoning, r.Error)
	}
	_ = tw.Flush()
	if res.RecommendedProtocol != "" {
		fmt.Fprintf(stdout, "Recommended protocol: %s (supported: %s)\n",
			res.RecommendedProtocol, strings.Join(res.SupportedProtocols, ", "))
	}
	return nil
}

func runGroups(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: prism groups <list|create|delete> [flags]")
	}
	switch args[0] {
	case "list":
		return runGroupsList(args[1:])
	case "create":
		return runGroupsCreate(args[1:])
	case "delete":
		return runGroupsDelete(args[1:])
	default:
		return fmt.Errorf("unknown groups subcommand %q (expected list, create, or delete)", args[0])
	}
}

func runGroupsList(args []string) error {
	fs := flag.NewFlagSet("groups list", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	serverURL := fs.String("server", defaultServerURL(), "prismd server URL")
	jsonOut := fs.Bool("json", false, "Output raw JSON")
	if _, err := parseFlagsFlexible(fs, args); err != nil {
		return err
	}

	endpoint := strings.TrimRight(*serverURL, "/") + "/api/v1/benchmark-groups"
	var body struct {
		Items []domain.BenchmarkGroup `json:"items"`
	}
	if _, err := doAPIJSON(http.MethodGet, endpoint, nil, &body); err != nil {
		return err
	}
	if body.Items == nil {
		body.Items = []domain.BenchmarkGroup{}
	}
	if *jsonOut {
		return printJSON(body.Items)
	}
	tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tNAME\tTASKS\tDESCRIPTION")
	for _, g := range body.Items {
		fmt.Fprintf(tw, "%s\t%s\t%d\t%s\n", g.ID, g.Name, len(g.TaskIDs), g.Description)
	}
	return tw.Flush()
}

func runGroupsCreate(args []string) error {
	fs := flag.NewFlagSet("groups create", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	tasksRaw := fs.String("tasks", "", "Comma-separated benchmark task IDs")
	desc := fs.String("desc", "", "Optional group description")
	id := fs.String("id", "", "Optional explicit group ID")
	serverURL := fs.String("server", defaultServerURL(), "prismd server URL")
	jsonOut := fs.Bool("json", false, "Output raw JSON")
	pos, err := parseFlagsFlexible(fs, args)
	if err != nil {
		return err
	}
	if len(pos) < 1 || strings.TrimSpace(pos[0]) == "" {
		return fmt.Errorf("usage: prism groups create <name> --tasks id1,id2 [--desc ...] [--server ...] [--json]")
	}
	name := strings.TrimSpace(pos[0])
	taskIDs := splitCSV(*tasksRaw)
	if taskIDs == nil {
		taskIDs = []string{}
	}

	endpoint := strings.TrimRight(*serverURL, "/") + "/api/v1/benchmark-groups"
	var created domain.BenchmarkGroup
	if _, err := doAPIJSON(http.MethodPost, endpoint, map[string]any{
		"id":          strings.TrimSpace(*id),
		"name":        name,
		"description": strings.TrimSpace(*desc),
		"task_ids":    taskIDs,
	}, &created); err != nil {
		return err
	}
	if *jsonOut {
		return printJSON(created)
	}
	fmt.Fprintf(stdout, "Created benchmark group %s (%s) with %d task(s)\n", created.ID, created.Name, len(created.TaskIDs))
	return nil
}

func runGroupsDelete(args []string) error {
	fs := flag.NewFlagSet("groups delete", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	serverURL := fs.String("server", defaultServerURL(), "prismd server URL")
	jsonOut := fs.Bool("json", false, "Output raw JSON")
	pos, err := parseFlagsFlexible(fs, args)
	if err != nil {
		return err
	}
	if len(pos) < 1 || strings.TrimSpace(pos[0]) == "" {
		return fmt.Errorf("usage: prism groups delete <id> [--server ...] [--json]")
	}
	groupID := strings.TrimSpace(pos[0])
	endpoint := strings.TrimRight(*serverURL, "/") + "/api/v1/benchmark-groups/" + groupID
	var res map[string]any
	if _, err := doAPIJSON(http.MethodDelete, endpoint, nil, &res); err != nil {
		return err
	}
	if *jsonOut {
		return printJSON(res)
	}
	fmt.Fprintf(stdout, "Deleted benchmark group %s\n", groupID)
	return nil
}
