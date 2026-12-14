package api

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func makeTestPNG(t *testing.T, width, height int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	img.Set(0, 0, color.RGBA{R: 37, G: 99, B: 235, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode test png: %v", err)
	}
	return buf.Bytes()
}

func TestIngestSandboxFiguresValidAndPersistence(t *testing.T) {
	runDir := t.TempDir()
	figuresDir := filepath.Join(t.TempDir(), "figures")

	png1 := makeTestPNG(t, 640, 360)
	png2 := makeTestPNG(t, 800, 600)
	if err := os.WriteFile(filepath.Join(runDir, "figure_01.png"), png1, 0o644); err != nil {
		t.Fatalf("write png1: %v", err)
	}
	if err := os.WriteFile(filepath.Join(runDir, "figure_02.png"), png2, 0o644); err != nil {
		t.Fatalf("write png2: %v", err)
	}

	manifest := []sandboxFigureManifestEntry{
		{File: "figure_01.png", Title: "Pass Rate by Model", Subtitle: "Wilson 95% CI", Width: 1, Height: 1},
		{File: "figure_02.png", Title: "   ", Subtitle: "Latency distribution"},
	}
	rawManifest, err := json.Marshal(manifest)
	if err != nil {
		t.Fatalf("marshal manifest: %v", err)
	}
	if err := os.WriteFile(filepath.Join(runDir, "manifest.json"), rawManifest, 0o644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}

	figs, err := ingestSandboxFigures(runDir, figuresDir)
	if err != nil {
		t.Fatalf("ingestSandboxFigures returned error: %v", err)
	}
	if len(figs) != 2 {
		t.Fatalf("expected 2 figures, got %d", len(figs))
	}

	// Figure 1 checks (IHDR dimensions override manifest dimensions)
	f1 := figs[0]
	if !validAssistantFigureID.MatchString(f1.ID) || len(f1.ID) != len("fig_")+10 {
		t.Fatalf("unexpected figure ID %q", f1.ID)
	}
	if f1.Title != "Pass Rate by Model" || f1.Subtitle != "Wilson 95% CI" {
		t.Fatalf("unexpected figure 1 metadata: %+v", f1)
	}
	if f1.URL != assistantFigureURL(f1.ID) {
		t.Fatalf("expected URL %q, got %q", assistantFigureURL(f1.ID), f1.URL)
	}
	if f1.MimeType != "image/png" {
		t.Fatalf("expected image/png, got %q", f1.MimeType)
	}
	if f1.Width != 640 || f1.Height != 360 {
		t.Fatalf("expected IHDR dimensions 640x360, got %dx%d", f1.Width, f1.Height)
	}
	if f1.SizeBytes != int64(len(png1)) {
		t.Fatalf("expected size %d, got %d", len(png1), f1.SizeBytes)
	}
	persisted1, err := os.ReadFile(filepath.Join(figuresDir, f1.ID+".png"))
	if err != nil {
		t.Fatalf("read persisted figure 1: %v", err)
	}
	if !bytes.Equal(persisted1, png1) {
		t.Fatalf("persisted figure 1 bytes mismatch")
	}

	// Figure 2 checks
	f2 := figs[1]
	if f2.Title != "Figure 2" {
		t.Fatalf("expected fallback title 'Figure 2', got %q", f2.Title)
	}
	if f2.Width != 800 || f2.Height != 600 {
		t.Fatalf("expected IHDR dimensions 800x600, got %dx%d", f2.Width, f2.Height)
	}
	if f2.SizeBytes != int64(len(png2)) {
		t.Fatalf("expected size %d, got %d", len(png2), f2.SizeBytes)
	}
}

func TestIngestSandboxFiguresMaxFourLimit(t *testing.T) {
	runDir := t.TempDir()
	figuresDir := filepath.Join(t.TempDir(), "figures")
	pngBytes := makeTestPNG(t, 120, 80)

	var manifest []sandboxFigureManifestEntry
	for i := 1; i <= 6; i++ {
		name := filepath.Base(filepath.Join("figure_" + string(rune('0'+i)) + ".png"))
		if err := os.WriteFile(filepath.Join(runDir, name), pngBytes, 0o644); err != nil {
			t.Fatalf("write png %d: %v", i, err)
		}
		manifest = append(manifest, sandboxFigureManifestEntry{
			File:  name,
			Title: "Chart " + string(rune('0'+i)),
		})
	}
	raw, _ := json.Marshal(manifest)
	if err := os.WriteFile(filepath.Join(runDir, "manifest.json"), raw, 0o644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}

	figs, err := ingestSandboxFigures(runDir, figuresDir)
	if err != nil {
		t.Fatalf("ingestSandboxFigures error: %v", err)
	}
	if len(figs) != maxSandboxFiguresPerRun {
		t.Fatalf("expected at most %d figures, got %d", maxSandboxFiguresPerRun, len(figs))
	}
	entries, err := os.ReadDir(figuresDir)
	if err != nil {
		t.Fatalf("read figuresDir: %v", err)
	}
	if len(entries) != maxSandboxFiguresPerRun {
		t.Fatalf("expected %d persisted files, got %d", maxSandboxFiguresPerRun, len(entries))
	}
}

func TestIngestSandboxFiguresRejectsNonPNGMagic(t *testing.T) {
	runDir := t.TempDir()
	figuresDir := filepath.Join(t.TempDir(), "figures")

	// 1. Plain text disguised as PNG
	if err := os.WriteFile(filepath.Join(runDir, "fake_text.png"), []byte("not a png file at all"), 0o644); err != nil {
		t.Fatalf("write fake_text: %v", err)
	}
	// 2. JPEG header disguised as PNG
	if err := os.WriteFile(filepath.Join(runDir, "fake_jpg.png"), append([]byte{0xff, 0xd8, 0xff, 0xe0}, make([]byte, 32)...), 0o644); err != nil {
		t.Fatalf("write fake_jpg: %v", err)
	}
	// 3. Valid PNG magic but invalid chunk type instead of IHDR
	badChunk := make([]byte, 32)
	copy(badChunk[:8], pngMagicHeader)
	copy(badChunk[12:16], "FAKE")
	binary.BigEndian.PutUint32(badChunk[16:20], 100)
	binary.BigEndian.PutUint32(badChunk[20:24], 100)
	if err := os.WriteFile(filepath.Join(runDir, "bad_ihdr.png"), badChunk, 0o644); err != nil {
		t.Fatalf("write bad_ihdr: %v", err)
	}

	manifest := []sandboxFigureManifestEntry{
		{File: "fake_text.png", Title: "Fake 1"},
		{File: "fake_jpg.png", Title: "Fake 2"},
		{File: "bad_ihdr.png", Title: "Fake 3"},
	}
	raw, _ := json.Marshal(manifest)
	if err := os.WriteFile(filepath.Join(runDir, "manifest.json"), raw, 0o644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}

	figs, err := ingestSandboxFigures(runDir, figuresDir)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(figs) != 0 {
		t.Fatalf("expected 0 figures for invalid PNG magic/headers, got %d: %+v", len(figs), figs)
	}
	if _, statErr := os.Stat(figuresDir); !os.IsNotExist(statErr) {
		t.Fatalf("expected figuresDir not to be created when no valid figures exist")
	}
}

func TestIngestSandboxFiguresRejectsPathTraversalAndSymlink(t *testing.T) {
	baseDir := t.TempDir()
	runDir := filepath.Join(baseDir, "run_12345678")
	if err := os.MkdirAll(filepath.Join(runDir, "sub"), 0o755); err != nil {
		t.Fatalf("mkdir runDir: %v", err)
	}
	figuresDir := filepath.Join(baseDir, "figures")

	secretPNG := filepath.Join(baseDir, "secret.png")
	pngBytes := makeTestPNG(t, 64, 64)
	if err := os.WriteFile(secretPNG, pngBytes, 0o644); err != nil {
		t.Fatalf("write secret.png: %v", err)
	}
	if err := os.WriteFile(filepath.Join(runDir, "sub", "nested.png"), pngBytes, 0o644); err != nil {
		t.Fatalf("write nested.png: %v", err)
	}
	symlinkPath := filepath.Join(runDir, "symlink.png")
	if err := os.Symlink(secretPNG, symlinkPath); err != nil {
		t.Fatalf("create symlink: %v", err)
	}

	manifest := []sandboxFigureManifestEntry{
		{File: "../secret.png", Title: "Parent Traversal"},
		{File: secretPNG, Title: "Absolute Path"},
		{File: "sub/nested.png", Title: "Subdir Path"},
		{File: "symlink.png", Title: "Symlink Escape"},
	}
	raw, _ := json.Marshal(manifest)
	if err := os.WriteFile(filepath.Join(runDir, "manifest.json"), raw, 0o644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}

	figs, err := ingestSandboxFigures(runDir, figuresDir)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(figs) != 0 {
		t.Fatalf("expected 0 figures when rejecting traversal/symlink paths, got %d: %+v", len(figs), figs)
	}
}

func TestIngestSandboxFiguresRejectsOversized(t *testing.T) {
	runDir := t.TempDir()
	figuresDir := filepath.Join(t.TempDir(), "figures")

	oversized := make([]byte, maxSandboxFigureFileBytes+1)
	copy(oversized[:8], pngMagicHeader)
	copy(oversized[12:16], "IHDR")
	binary.BigEndian.PutUint32(oversized[16:20], 1000)
	binary.BigEndian.PutUint32(oversized[20:24], 1000)
	if err := os.WriteFile(filepath.Join(runDir, "huge.png"), oversized, 0o644); err != nil {
		t.Fatalf("write huge.png: %v", err)
	}

	manifest := []sandboxFigureManifestEntry{
		{File: "huge.png", Title: "Too Large"},
	}
	raw, _ := json.Marshal(manifest)
	if err := os.WriteFile(filepath.Join(runDir, "manifest.json"), raw, 0o644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}

	figs, err := ingestSandboxFigures(runDir, figuresDir)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(figs) != 0 {
		t.Fatalf("expected oversized figure (>4MiB) to be rejected, got %d", len(figs))
	}
}

func TestIngestSandboxFiguresMissingManifest(t *testing.T) {
	figs, err := ingestSandboxFigures(t.TempDir(), filepath.Join(t.TempDir(), "figures"))
	if err != nil {
		t.Fatalf("expected nil error for missing manifest, got %v", err)
	}
	if len(figs) != 0 {
		t.Fatalf("expected 0 figures, got %d", len(figs))
	}
}

func TestSandboxContainerCompatibleWithOutMount(t *testing.T) {
	snap := "/tmp/prism/data"
	runs := "/tmp/prism/runs"

	if !isSandboxContainerCompatible(sandboxContainerInspection{
		exists:    true,
		running:   true,
		image:     DefaultAnalyticsSandboxImage,
		dataMount: "/tmp/prism/data/",
		outMount:  "/tmp/prism/runs/",
	}, snap, runs) {
		t.Fatalf("expected container with matching /data and /out mounts to be compatible")
	}
	if isSandboxContainerCompatible(sandboxContainerInspection{
		exists:    true,
		running:   true,
		image:     DefaultAnalyticsSandboxImage,
		dataMount: snap,
		outMount:  "",
	}, snap, runs) {
		t.Fatalf("expected legacy container without /out mount to be incompatible")
	}
	if isSandboxContainerCompatible(sandboxContainerInspection{
		exists:    true,
		running:   true,
		image:     DefaultAnalyticsSandboxImage,
		dataMount: snap,
		outMount:  "/tmp/other/runs",
	}, snap, runs) {
		t.Fatalf("expected container with mismatched /out mount to be incompatible")
	}

	sb := newAnalyticsSandbox(nil, t.TempDir())
	defer sb.Close()
	if sb.FiguresDir() != filepath.Join(filepath.Dir(sb.snapshotDir), "figures") {
		t.Fatalf("unexpected FiguresDir: %q (snapshotDir=%q)", sb.FiguresDir(), sb.snapshotDir)
	}
	if sb.runsDir != filepath.Join(filepath.Dir(sb.snapshotDir), "runs") {
		t.Fatalf("unexpected runsDir: %q (snapshotDir=%q)", sb.runsDir, sb.snapshotDir)
	}
}

func TestSandboxPrismHelperPyCompiles(t *testing.T) {
	python3, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not available in PATH")
	}

	dir := t.TempDir()
	prismPath := filepath.Join(dir, "prism.py")
	if err := os.WriteFile(prismPath, []byte(prismSandboxHelperPy), 0o644); err != nil {
		t.Fatalf("write prism.py: %v", err)
	}

	out, err := exec.Command(python3, "-m", "py_compile", prismPath).CombinedOutput()
	if err != nil {
		t.Fatalf("python3 -m py_compile prism.py failed: %v\n%s", err, string(out))
	}

	// Verify prism imports cleanly (even without matplotlib/plotly installed) and parses PNG dimensions accurately.
	samplePNG := filepath.Join(dir, "sample.png")
	if err := os.WriteFile(samplePNG, makeTestPNG(t, 321, 123), 0o644); err != nil {
		t.Fatalf("write sample.png: %v", err)
	}
	checkScript := `
import prism
assert len(prism.PALETTE) == 8 and prism.PALETTE[0] == "#2563eb"
assert prism.STATUS_COLORS["pass"] == "#059669"
assert prism.PLOTLY_TEMPLATE["colorway"] == prism.PALETTE
assert prism.PLOTLY_TEMPLATE["hoverlabel"]["bgcolor"] == "#0f172a"
w, h = prism._read_png_dimensions(` + string(mustJSON(samplePNG)) + `)
assert (w, h) == (321, 123), f"got {(w, h)}"
try:
    prism.save_figure("Should fail without env")
    raise AssertionError("expected RuntimeError when PRISM_FIGURE_DIR unset")
except RuntimeError as exc:
    assert "PRISM_FIGURE_DIR" in str(exc)
try:
    prism.save_plotly("Should fail without env", fig={"data": []})
    raise AssertionError("expected RuntimeError when PRISM_FIGURE_DIR unset")
except RuntimeError as exc:
    assert "PRISM_FIGURE_DIR" in str(exc)
print("OK")
`
	cmd := exec.Command(python3, "-c", checkScript)
	cmd.Env = append(os.Environ(),
		"PYTHONPATH="+dir,
		"MPLCONFIGDIR="+filepath.Join(dir, "mplconfig"),
		"PRISM_FIGURE_DIR=",
	)
	out, err = cmd.CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "OK" {
		t.Fatalf("prism.py smoke check failed: err=%v out=%s", err, string(out))
	}

	// Verify save_plotly dict serialization + duplicate title stripping + NaN sanitization + Go ingestion.
	plotlyRunDir := filepath.Join(dir, "run_plotly")
	plotlyFiguresDir := filepath.Join(dir, "plotly_figures")
	plotlyScript := `
import json, math, os, prism
spec = {
    "data": [{"type": "scatter", "x": [1, 2, 3], "y": [0.5, float("nan"), 0.9]}],
    "layout": {"title": {"text": "Cost vs Pass Rate"}, "height": 420},
}
meta = prism.save_plotly("Cost vs Pass Rate", subtitle="Log-X Pareto", fig=spec)
assert meta["file"] == "plotly_01.json", meta
assert meta["mime_type"] == "application/vnd.plotly.v1+json", meta
assert meta["height"] == 420
assert meta["size_bytes"] > 0
saved = json.load(open(os.path.join(os.environ["PRISM_FIGURE_DIR"], "plotly_01.json"), "r", encoding="utf-8"))
assert "title" not in saved["layout"], f"duplicate title not stripped: {saved['layout']}"
assert saved["data"][0]["y"][1] is None, f"NaN not sanitized: {saved['data']}"
assert saved["layout"]["template"]["layout"]["colorway"] == prism.PALETTE
print("PLOTLY_OK")
`
	pCmd := exec.Command(python3, "-c", plotlyScript)
	pCmd.Env = append(os.Environ(),
		"PYTHONPATH="+dir,
		"MPLCONFIGDIR="+filepath.Join(dir, "mplconfig"),
		"PRISM_FIGURE_DIR="+plotlyRunDir,
	)
	pOut, pErr := pCmd.CombinedOutput()
	if pErr != nil || strings.TrimSpace(string(pOut)) != "PLOTLY_OK" {
		t.Fatalf("prism.py save_plotly check failed: err=%v out=%s", pErr, string(pOut))
	}
	pFigs, pIngestErr := ingestSandboxFigures(plotlyRunDir, plotlyFiguresDir)
	if pIngestErr != nil {
		t.Fatalf("ingestSandboxFigures after save_plotly: %v", pIngestErr)
	}
	if len(pFigs) != 1 {
		t.Fatalf("expected 1 ingested plotly figure, got %d", len(pFigs))
	}
	if !strings.HasPrefix(pFigs[0].ID, "plt_") || pFigs[0].MimeType != AssistantFigureMimePlotly {
		t.Fatalf("unexpected ingested plotly figure: %+v", pFigs[0])
	}
	if pFigs[0].Height != 420 || pFigs[0].SizeBytes <= 0 {
		t.Fatalf("unexpected plotly figure dimensions/size: %+v", pFigs[0])
	}

	// If matplotlib is installed on the host, also verify save_figure + ingestSandboxFigures end-to-end.
	figRunDir := filepath.Join(dir, "run_mpl")
	figuresDir := filepath.Join(dir, "figures")
	e2eScript := `
import importlib.util
if importlib.util.find_spec("matplotlib") is None:
    print("SKIP_MPL")
    raise SystemExit(0)
import prism
import matplotlib.pyplot as plt
fig, ax = plt.subplots(figsize=(5, 3))
ax.plot([1, 2, 3], [0.4, 0.7, 0.9], label="Model A")
ax.legend()
fig.suptitle("Pass Rate Trend")
meta = prism.save_figure("Pass Rate Trend", subtitle="Demo subtitle", fig=fig)
assert meta["file"] == "figure_01.png"
assert meta["width"] > 0 and meta["height"] > 0
assert meta["size_bytes"] > 0
print("E2E_OK")
`
	e2eCmd := exec.Command(python3, "-c", e2eScript)
	e2eCmd.Env = append(os.Environ(),
		"PYTHONPATH="+dir,
		"MPLCONFIGDIR="+filepath.Join(dir, "mplconfig"),
		"PRISM_FIGURE_DIR="+figRunDir,
	)
	e2eOut, e2eErr := e2eCmd.CombinedOutput()
	if e2eErr != nil {
		t.Fatalf("prism.py matplotlib e2e check failed: err=%v out=%s", e2eErr, string(e2eOut))
	}
	if strings.TrimSpace(string(e2eOut)) == "E2E_OK" {
		figs, ingestErr := ingestSandboxFigures(figRunDir, figuresDir)
		if ingestErr != nil {
			t.Fatalf("ingestSandboxFigures after save_figure: %v", ingestErr)
		}
		if len(figs) != 1 {
			t.Fatalf("expected 1 ingested figure from save_figure, got %d", len(figs))
		}
		if figs[0].Title != "Pass Rate Trend" || figs[0].Subtitle != "Demo subtitle" {
			t.Fatalf("unexpected ingested figure metadata: %+v", figs[0])
		}
		if figs[0].Width <= 0 || figs[0].Height <= 0 || figs[0].SizeBytes <= 0 {
			t.Fatalf("invalid ingested dimensions/size: %+v", figs[0])
		}
	}
}

func TestIngestSandboxFiguresMixedPNGAndPlotly(t *testing.T) {
	runDir := t.TempDir()
	figuresDir := filepath.Join(t.TempDir(), "figures")

	pngBytes := makeTestPNG(t, 640, 360)
	plotlyBytes := []byte(`{"data":[{"type":"bar","x":["a","b"],"y":[1,2]}],"layout":{"width":800,"height":450}}`)
	if err := os.WriteFile(filepath.Join(runDir, "figure_01.png"), pngBytes, 0o644); err != nil {
		t.Fatalf("write png: %v", err)
	}
	if err := os.WriteFile(filepath.Join(runDir, "plotly_02.json"), plotlyBytes, 0o644); err != nil {
		t.Fatalf("write plotly json: %v", err)
	}

	manifest := []sandboxFigureManifestEntry{
		{File: "figure_01.png", Title: "Static PNG", Subtitle: "High DPI", MimeType: AssistantFigureMimePNG},
		{File: "plotly_02.json", Title: "Interactive Plotly", Subtitle: "Hover enabled", MimeType: AssistantFigureMimePlotly},
	}
	raw, _ := json.Marshal(manifest)
	if err := os.WriteFile(filepath.Join(runDir, "manifest.json"), raw, 0o644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}

	figs, err := ingestSandboxFigures(runDir, figuresDir)
	if err != nil {
		t.Fatalf("ingestSandboxFigures error: %v", err)
	}
	if len(figs) != 2 {
		t.Fatalf("expected 2 figures, got %d", len(figs))
	}

	if !strings.HasPrefix(figs[0].ID, "fig_") || figs[0].MimeType != AssistantFigureMimePNG || figs[0].Width != 640 || figs[0].Height != 360 {
		t.Fatalf("unexpected PNG figure: %+v", figs[0])
	}
	if !strings.HasPrefix(figs[1].ID, "plt_") || figs[1].MimeType != AssistantFigureMimePlotly || figs[1].Width != 800 || figs[1].Height != 450 {
		t.Fatalf("unexpected Plotly figure: %+v", figs[1])
	}
	if figs[1].SizeBytes != int64(len(plotlyBytes)) {
		t.Fatalf("expected plotly size %d, got %d", len(plotlyBytes), figs[1].SizeBytes)
	}
	persisted, err := os.ReadFile(filepath.Join(figuresDir, figs[1].ID+".json"))
	if err != nil {
		t.Fatalf("read persisted plotly json: %v", err)
	}
	if !bytes.Equal(persisted, plotlyBytes) {
		t.Fatalf("persisted plotly bytes mismatch")
	}
}

func TestIngestSandboxFiguresRejectsInvalidPlotly(t *testing.T) {
	runDir := t.TempDir()
	figuresDir := filepath.Join(t.TempDir(), "figures")

	cases := map[string][]byte{
		"bad_json.json":   []byte(`{not json`),
		"array_root.json": []byte(`[{"type":"bar"}]`),
		"no_data.json":    []byte(`{"layout":{"height":300}}`),
		"null_data.json":  []byte(`{"data":null}`),
		"obj_data.json":   []byte(`{"data":{"x":[1]}}`),
		"oversized.json":  append([]byte(`{"data":[{"text":"`), append(bytes.Repeat([]byte("a"), maxSandboxPlotlyFileBytes), []byte(`"}]}`)...)...),
		"bad_mime.json":   []byte(`{"data":[]}`),
	}
	var manifest []sandboxFigureManifestEntry
	for name, content := range cases {
		if err := os.WriteFile(filepath.Join(runDir, name), content, 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
		mt := AssistantFigureMimePlotly
		if name == "bad_mime.json" {
			mt = "text/html"
		}
		manifest = append(manifest, sandboxFigureManifestEntry{
			File:     name,
			Title:    name,
			MimeType: mt,
		})
	}
	raw, _ := json.Marshal(manifest)
	if err := os.WriteFile(filepath.Join(runDir, "manifest.json"), raw, 0o644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}

	figs, err := ingestSandboxFigures(runDir, figuresDir)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(figs) != 0 {
		t.Fatalf("expected 0 figures for invalid plotly specs, got %d: %+v", len(figs), figs)
	}
}

func mustJSON(s string) []byte {
	b, _ := json.Marshal(s)
	return b
}
