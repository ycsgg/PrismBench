package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/prismbench/prismbench/internal/domain"
	"gopkg.in/yaml.v3"
)

func TestHarnessPresetCRUDAndSync(t *testing.T) {
	ws := t.TempDir()
	srv, _, _, _, cleanup := newOpsTestServer(t, ws, nil)
	defer cleanup()

	// 1. POST /api/v1/harness-presets with explicit id & mixed scalar/slice params
	createBody := `{
		"id": "claude-200k-nosub",
		"name": "Claude 200k 无 Subagent",
		"description": "Compact at 200k and disable subagents",
		"harness": "claude-code",
		"params": {
			"auto_compact_window": 200000,
			"subagents": [false]
		}
	}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/harness-presets", strings.NewReader(createBody))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /api/v1/harness-presets = %d: %s", rec.Code, rec.Body.String())
	}

	var created domain.Asset
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("unmarshal created preset: %v", err)
	}
	if created.ID != "claude-200k-nosub" || created.Kind != domain.AssetKindHarnessPreset {
		t.Fatalf("unexpected created asset: %+v", created)
	}
	if created.Spec["harness"] != "claude-code" {
		t.Fatalf("expected spec.harness=claude-code, got %#v", created.Spec)
	}

	// Verify YAML file was written under <workspace>/adapters/harness-presets/
	yamlPath := filepath.Join(ws, "adapters", "harness-presets", "claude-200k-nosub.yaml")
	rawYAML, err := os.ReadFile(yamlPath)
	if err != nil {
		t.Fatalf("expected persisted preset YAML at %s: %v", yamlPath, err)
	}
	var persisted domain.Asset
	if err := yaml.Unmarshal(rawYAML, &persisted); err != nil {
		t.Fatalf("parse persisted preset YAML: %v", err)
	}
	if persisted.Kind != domain.AssetKindHarnessPreset || persisted.ID != "claude-200k-nosub" {
		t.Fatalf("unexpected persisted YAML asset: %+v", persisted)
	}

	// 2. POST /api/v1/harness-presets with omitted id and CJK-only name -> auto-generated valid slug
	cjkBody := `{"name":"无子代理预设","harness":"claude-code","params":{"subagents":false}}`
	reqCJK := httptest.NewRequest(http.MethodPost, "/api/v1/harness-presets", strings.NewReader(cjkBody))
	recCJK := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recCJK, reqCJK)
	if recCJK.Code != http.StatusCreated {
		t.Fatalf("POST CJK preset = %d: %s", recCJK.Code, recCJK.Body.String())
	}
	var cjkAsset domain.Asset
	_ = json.Unmarshal(recCJK.Body.Bytes(), &cjkAsset)
	if !strings.HasPrefix(cjkAsset.ID, "claude-code-") {
		t.Fatalf("expected auto-generated claude-code-* slug for CJK name, got %q", cjkAsset.ID)
	}

	// 3. Hand-written YAML in adapters/harness-presets/ synced via POST /api/v1/assets/sync
	manualYAML := `id: codex-compact-manual
name: "Codex Manual Compact"
spec:
  harness: codex-cli
  params:
    auto_compact_limit: 200000
    multi_agent: [true, false]
`
	if err := os.WriteFile(filepath.Join(ws, "adapters", "harness-presets", "codex-compact-manual.yaml"), []byte(manualYAML), 0o644); err != nil {
		t.Fatalf("write manual preset yaml: %v", err)
	}
	syncReq := httptest.NewRequest(http.MethodPost, "/api/v1/assets/sync", nil)
	syncRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(syncRec, syncReq)
	if syncRec.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/assets/sync = %d: %s", syncRec.Code, syncRec.Body.String())
	}

	// 4. GET /api/v1/assets?kind=harness_preset lists all 3 presets
	listReq := httptest.NewRequest(http.MethodGet, "/api/v1/assets?kind=harness_preset", nil)
	listRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(listRec, listReq)
	if listRec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/assets?kind=harness_preset = %d: %s", listRec.Code, listRec.Body.String())
	}
	var listResp struct {
		Items []domain.Asset `json:"items"`
	}
	if err := json.Unmarshal(listRec.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("unmarshal list assets: %v", err)
	}
	if len(listResp.Items) != 3 {
		t.Fatalf("expected 3 harness_preset assets, got %d: %+v", len(listResp.Items), listResp.Items)
	}
	foundManual := false
	for _, it := range listResp.Items {
		if it.ID == "codex-compact-manual" {
			foundManual = true
			paramsMap, _ := it.Spec["params"].(map[string]any)
			limitSlice, ok := paramsMap["auto_compact_limit"].([]any)
			if !ok || len(limitSlice) != 1 || limitSlice[0] != float64(200000) {
				t.Fatalf("expected scalar param normalized to [200000], got %#v", paramsMap["auto_compact_limit"])
			}
		}
	}
	if !foundManual {
		t.Fatalf("synced codex-compact-manual preset not found in GET /api/v1/assets?kind=harness_preset")
	}

	// 5. DELETE /api/v1/harness-presets/{id} removes both SQLite record and YAML file
	delReq := httptest.NewRequest(http.MethodDelete, "/api/v1/harness-presets/claude-200k-nosub", nil)
	delRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(delRec, delReq)
	if delRec.Code != http.StatusOK {
		t.Fatalf("DELETE /api/v1/harness-presets/claude-200k-nosub = %d: %s", delRec.Code, delRec.Body.String())
	}
	var delResp map[string]any
	_ = json.Unmarshal(delRec.Body.Bytes(), &delResp)
	if delResp["deleted"] != "claude-200k-nosub" {
		t.Fatalf("expected {deleted: claude-200k-nosub}, got %#v", delResp)
	}
	if _, err := os.Stat(yamlPath); !os.IsNotExist(err) {
		t.Fatalf("expected preset YAML file removed on delete, stat err=%v", err)
	}

	// Deleting again returns 404
	delReq2 := httptest.NewRequest(http.MethodDelete, "/api/v1/harness-presets/claude-200k-nosub", nil)
	delRec2 := httptest.NewRecorder()
	srv.Handler().ServeHTTP(delRec2, delReq2)
	if delRec2.Code != http.StatusNotFound {
		t.Fatalf("expected 404 on second delete, got %d", delRec2.Code)
	}
}

func TestCreateJobPropagatesTrialHarnessParamsToExtra(t *testing.T) {
	ws := t.TempDir()
	srv, _, _, _, cleanup := newOpsTestServer(t, ws, nil)
	defer cleanup()

	body := map[string]any{
		"mode": "dry_run",
		"spec": map[string]any{
			"name": "hp-propagation-test",
			"sweep": map[string][]string{
				"model":     {"m1"},
				"harness":   {"claude-code", "codex-cli"},
				"benchmark": {"task-1"},
			},
			"harness_params": map[string]map[string]any{
				"claude-code": {
					"auto_compact_window": []any{200000, 1000000},
					"subagents":           false,
				},
			},
		},
	}
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/jobs", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /api/v1/jobs = %d: %s", rec.Code, rec.Body.String())
	}

	var resp struct {
		ID     string         `json:"id"`
		Trials []domain.Trial `json:"trials"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal create job resp: %v", err)
	}
	// 2 (claude-code param combos) + 1 (codex-cli) = 3 trials total!
	if len(resp.Trials) != 3 {
		t.Fatalf("expected 3 trials (2 claude + 1 codex), got %d", len(resp.Trials))
	}
	ccWithParams := 0
	cxNoParams := 0
	for _, tr := range resp.Trials {
		switch tr.Axes[domain.AssetKindHarness] {
		case "claude-code":
			hp, _ := tr.Extra["harness_params"].(map[string]any)
			if hp == nil || hp["subagents"] != false {
				t.Fatalf("expected claude-code trial.Extra.harness_params populated, got %#v", tr.Extra)
			}
			ccWithParams++
		case "codex-cli":
			if tr.Extra != nil && tr.Extra["harness_params"] != nil {
				t.Fatalf("codex-cli must not inherit claude-code harness_params: %#v", tr.Extra)
			}
			cxNoParams++
		}
	}
	if ccWithParams != 2 || cxNoParams != 1 {
		t.Fatalf("unexpected trial breakdown: cc=%d cx=%d", ccWithParams, cxNoParams)
	}
}
