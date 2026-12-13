package api

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/prismbench/prismbench/internal/domain"
	"github.com/prismbench/prismbench/internal/reconciler"
	"github.com/prismbench/prismbench/internal/runtime/contextdock"
	"github.com/prismbench/prismbench/internal/runtime/harness"
	"github.com/prismbench/prismbench/internal/store"
)

func newTestUploadServer(t *testing.T) (*Server, string) {
	t.Helper()
	wsDir := t.TempDir()
	dataDir := t.TempDir()

	st, err := store.OpenSQLite(filepath.Join(dataDir, "prism.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	artifacts, err := store.NewArtifactStore(filepath.Join(dataDir, "runs"))
	if err != nil {
		t.Fatalf("new artifact store: %v", err)
	}

	bus := NewEventBus()
	rec := reconciler.New(reconciler.Config{
		Store:     st,
		Artifacts: artifacts,
		Bus:       bus,
		DataDir:   dataDir,
	})
	srv := NewServer(ServerConfig{
		Version:      "test",
		WorkspaceDir: wsDir,
		DataDir:      dataDir,
		Store:        st,
		Artifacts:    artifacts,
		Reconciler:   rec,
		Bus:          bus,
	})
	return srv, wsDir
}

func makeZipBytes(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("zip create %s: %v", name, err)
		}
		if _, err := w.Write([]byte(content)); err != nil {
			t.Fatalf("zip write %s: %v", name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}
	return buf.Bytes()
}

func makeTarGzBytes(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, content := range files {
		hdr := &tar.Header{
			Name: name,
			Mode: 0o644,
			Size: int64(len(content)),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("tar header %s: %v", name, err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatalf("tar write %s: %v", name, err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("tar close: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	return buf.Bytes()
}

func performMultipartUpload(t *testing.T, srv *Server, filename string, payload []byte, fields map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile("file", filename)
	if err != nil {
		t.Fatalf("create form file: %v", err)
	}
	if _, err := fw.Write(payload); err != nil {
		t.Fatalf("write form file: %v", err)
	}
	for k, v := range fields {
		if err := mw.WriteField(k, v); err != nil {
			t.Fatalf("write field %s: %v", k, err)
		}
	}
	if err := mw.Close(); err != nil {
		t.Fatalf("close multipart: %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/v1/assets/upload", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)
	return rr
}

func TestDeclarativePromptCRUDPersistsYAML(t *testing.T) {
	srv, wsDir := newTestUploadServer(t)

	createBody := `{
		"id": "concise-verifier",
		"kind": "prompt",
		"name": "Concise Verifier",
		"description": "Always run tests before stopping",
		"tags": ["prompt", "verification"],
		"spec": {
			"strategy": "append",
			"text": "Before concluding, run the test suite and verify exit code 0.",
			"skip_auxiliary": true
		}
	}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/assets", strings.NewReader(createBody))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusCreated {
		t.Fatalf("create prompt status=%d body=%s", rr.Code, rr.Body.String())
	}

	yamlPath := filepath.Join(wsDir, "adapters", "prompts", "concise-verifier.yaml")
	raw, err := os.ReadFile(yamlPath)
	if err != nil {
		t.Fatalf("expected persisted yaml at %s: %v", yamlPath, err)
	}
	if !strings.Contains(string(raw), "Before concluding, run the test suite") {
		t.Fatalf("unexpected yaml contents:\n%s", string(raw))
	}

	// Update prompt
	updateBody := `{
		"name": "Concise Verifier v2",
		"tags": ["prompt", "v2"],
		"spec": {
			"strategy": "prepend",
			"text": "Updated verification prompt."
		}
	}`
	req = httptest.NewRequest(http.MethodPut, "/api/v1/assets/prompt/concise-verifier", strings.NewReader(updateBody))
	req.Header.Set("Content-Type", "application/json")
	rr = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("update prompt status=%d body=%s", rr.Code, rr.Body.String())
	}
	raw, _ = os.ReadFile(yamlPath)
	if !strings.Contains(string(raw), "Updated verification prompt.") {
		t.Fatalf("expected updated yaml contents, got:\n%s", string(raw))
	}

	// Delete prompt
	req = httptest.NewRequest(http.MethodDelete, "/api/v1/assets/prompt/concise-verifier", nil)
	rr = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("delete prompt status=%d body=%s", rr.Code, rr.Body.String())
	}
	if _, err := os.Stat(yamlPath); !os.IsNotExist(err) {
		t.Fatalf("expected yaml file removed on delete, err=%v", err)
	}
}

func TestUploadBenchmarkZipAndConflictOverwrite(t *testing.T) {
	srv, wsDir := newTestUploadServer(t)

	zipData := makeZipBytes(t, map[string]string{
		"__MACOSX/._demo-zip-task":     "junk",
		"demo-zip-task/.DS_Store":      "junk",
		"demo-zip-task/task.toml":      "[metadata]\nid = \"demo-zip-task\"\nname = \"Demo Zip Task\"\ntags = [\"python\", \"uploaded\"]\n",
		"demo-zip-task/instruction.md": "# Fix bug\nSolve the issue.\n",
		"demo-zip-task/tests/test.sh":  "#!/bin/sh\necho 1 > /logs/verifier/reward.txt\n",
	})

	// First upload -> created
	rr := performMultipartUpload(t, srv, "demo-zip-task.zip", zipData, map[string]string{"kind": "auto"})
	if rr.Code != http.StatusOK {
		t.Fatalf("upload zip status=%d body=%s", rr.Code, rr.Body.String())
	}
	var resp struct {
		Imported []uploadedAssetRecord `json:"imported"`
		Skipped  []skippedAssetRecord  `json:"skipped"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(resp.Imported) != 1 || resp.Imported[0].Kind != domain.AssetKindBenchmark || resp.Imported[0].ID != "demo-zip-task" || resp.Imported[0].Action != "created" {
		t.Fatalf("unexpected imported records: %+v", resp.Imported)
	}
	if _, err := os.Stat(filepath.Join(wsDir, "benchmarks", "demo-zip-task", "task.toml")); err != nil {
		t.Fatalf("expected benchmark installed on disk: %v", err)
	}
	asset, err := srv.store.GetAsset(context.Background(), domain.AssetKindBenchmark, "demo-zip-task")
	if err != nil || asset == nil {
		t.Fatalf("expected benchmark synced into sqlite: asset=%v err=%v", asset, err)
	}

	// Second upload without overwrite -> 409 Conflict
	rr2 := performMultipartUpload(t, srv, "demo-zip-task.zip", zipData, map[string]string{"kind": "auto", "overwrite": "false"})
	if rr2.Code != http.StatusConflict {
		t.Fatalf("expected 409 conflict on duplicate without overwrite, got %d body=%s", rr2.Code, rr2.Body.String())
	}

	// Third upload with overwrite=true -> 200 updated
	rr3 := performMultipartUpload(t, srv, "demo-zip-task.zip", zipData, map[string]string{"kind": "auto", "overwrite": "true"})
	if rr3.Code != http.StatusOK {
		t.Fatalf("expected 200 on overwrite=true, got %d body=%s", rr3.Code, rr3.Body.String())
	}
	var resp3 struct {
		Imported []uploadedAssetRecord `json:"imported"`
	}
	_ = json.Unmarshal(rr3.Body.Bytes(), &resp3)
	if len(resp3.Imported) != 1 || resp3.Imported[0].Action != "updated" {
		t.Fatalf("expected action=updated, got %+v", resp3.Imported)
	}
}

func TestUploadMixedTarGzBundle(t *testing.T) {
	srv, wsDir := newTestUploadServer(t)

	tarGz := makeTarGzBytes(t, map[string]string{
		"bundle/adapters/prompts/tar-prompt.yaml": "id: tar-prompt\nkind: prompt\nname: Tar Prompt\nspec:\n  strategy: append\n  text: Hello from tar\n",
		"bundle/benchmarks/task-a/task.toml":      "[metadata]\nid = \"task-a\"\nname = \"Task A\"\n",
		"bundle/benchmarks/task-a/instruction.md": "Do A",
		"bundle/benchmarks/task-b/task.toml":      "[metadata]\nid = \"task-b\"\nname = \"Task B\"\n",
		"bundle/benchmarks/task-b/instruction.md": "Do B",
	})

	rr := performMultipartUpload(t, srv, "eval-pack.tar.gz", tarGz, map[string]string{"kind": "auto"})
	if rr.Code != http.StatusOK {
		t.Fatalf("upload tar.gz status=%d body=%s", rr.Code, rr.Body.String())
	}
	var resp struct {
		Imported []uploadedAssetRecord `json:"imported"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(resp.Imported) != 3 {
		t.Fatalf("expected 3 imported items (2 benchmarks + 1 prompt), got %d: %+v", len(resp.Imported), resp.Imported)
	}
	if _, err := os.Stat(filepath.Join(wsDir, "adapters", "prompts", "tar-prompt.yaml")); err != nil {
		t.Fatalf("missing prompt yaml: %v", err)
	}
	if _, err := os.Stat(filepath.Join(wsDir, "benchmarks", "task-a", "task.toml")); err != nil {
		t.Fatalf("missing task-a: %v", err)
	}
	if _, err := os.Stat(filepath.Join(wsDir, "benchmarks", "task-b", "task.toml")); err != nil {
		t.Fatalf("missing task-b: %v", err)
	}
}

func TestUploadContextSkillZipAndContextDockMount(t *testing.T) {
	srv, wsDir := newTestUploadServer(t)

	skillZip := makeZipBytes(t, map[string]string{
		"reverse-skill/SKILL.md":          "# Reverse Engineering Skill\nUse radare2 first.\n",
		"reverse-skill/scripts/helper.sh": "#!/bin/sh\necho hi\n",
	})

	rr := performMultipartUpload(t, srv, "reverse-skill.zip", skillZip, map[string]string{"kind": "auto"})
	if rr.Code != http.StatusOK {
		t.Fatalf("upload skill zip status=%d body=%s", rr.Code, rr.Body.String())
	}
	asset, err := srv.store.GetAsset(context.Background(), domain.AssetKindContext, "reverse-skill")
	if err != nil || asset == nil {
		t.Fatalf("expected context asset in store: asset=%v err=%v", asset, err)
	}

	// Verify ContextDock resolves the host skill path (relative to workspace cwd)
	origWD, _ := os.Getwd()
	if err := os.Chdir(wsDir); err != nil {
		t.Fatalf("chdir: %v", err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWD) })

	trialDir := t.TempDir()
	adapter := &harness.Adapter{}
	adapter.Spec.ContextProjection.InstructionFile = "/workspace/AGENTS.md"
	adapter.Spec.ContextProjection.SkillsDir = "/root/.codex/skills"

	proj, err := contextdock.Prepare(trialDir, []*domain.Asset{asset}, adapter, "")
	if err != nil {
		t.Fatalf("contextdock.Prepare: %v", err)
	}
	if proj.DiscoveryMode != contextdock.DiscoverySkill {
		t.Fatalf("expected discovery=skill, got %q", proj.DiscoveryMode)
	}
	copiedSkillMD := filepath.Join(proj.SkillsHostDir, "reverse-skill", "SKILL.md")
	if _, err := os.Stat(copiedSkillMD); err != nil {
		t.Fatalf("expected copied SKILL.md at %s: %v", copiedSkillMD, err)
	}
	copiedHelper := filepath.Join(proj.SkillsHostDir, "reverse-skill", "scripts", "helper.sh")
	if _, err := os.Stat(copiedHelper); err != nil {
		t.Fatalf("expected copied helper script at %s: %v", copiedHelper, err)
	}
}

func TestUploadRejectsPathTraversal(t *testing.T) {
	srv, _ := newTestUploadServer(t)

	evilZip := makeZipBytes(t, map[string]string{
		"../../evil.txt": "pwned",
	})
	rr := performMultipartUpload(t, srv, "evil.zip", evilZip, map[string]string{"kind": "auto"})
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on zip path traversal, got %d body=%s", rr.Code, rr.Body.String())
	}

	evilTar := makeTarGzBytes(t, map[string]string{
		"../escape.txt": "pwned",
	})
	rr2 := performMultipartUpload(t, srv, "evil.tar.gz", evilTar, map[string]string{"kind": "auto"})
	if rr2.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on tar path traversal, got %d body=%s", rr2.Code, rr2.Body.String())
	}
}
