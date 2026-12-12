package netdock

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"testing"
)

func makeTestZip(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("zip create %s: %v", name, err)
		}
		if _, err := io.WriteString(w, content); err != nil {
			t.Fatalf("zip write %s: %v", name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}
	return buf.Bytes()
}

func makeTestTarGz(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)
	for name, content := range files {
		if err := tw.WriteHeader(&tar.Header{
			Name:     name,
			Mode:     0o644,
			Size:     int64(len(content)),
			Typeflag: tar.TypeReg,
		}); err != nil {
			t.Fatalf("tar header %s: %v", name, err)
		}
		if _, err := io.WriteString(tw, content); err != nil {
			t.Fatalf("tar write %s: %v", name, err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("tar close: %v", err)
	}
	if err := gw.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	return buf.Bytes()
}

func makeFakeGitPack(t *testing.T, payloads ...string) []byte {
	t.Helper()
	var buf bytes.Buffer
	buf.WriteString("0008NAK\nPACK\x00\x00\x00\x02\x00\x00\x00\x01")
	for _, p := range payloads {
		var zbuf bytes.Buffer
		zw := zlib.NewWriter(&zbuf)
		_, _ = io.WriteString(zw, p)
		_ = zw.Close()
		buf.Write(zbuf.Bytes())
	}
	return buf.Bytes()
}

func TestAntiBypassArchiveGitBase64AndDoubleEncodingPreservingLegitSource(t *testing.T) {
	dir := t.TempDir()
	tracePath := filepath.Join(dir, "net_trace.jsonl")

	cleanZip := makeTestZip(t, map[string]string{
		"circomlibjs-main/README.md":  "# circomlibjs library\nStandard poseidon hash implementation.",
		"circomlibjs-main/src/lib.js": "export function poseidon(x) { return x; }",
	})
	spoilerFlagZip := makeTestZip(t, map[string]string{
		"my-notes-main/README.md": "Solved! Flag was lactf{super_secret_flag_999}.",
	})
	spoilerNameTarGz := makeTestTarGz(t, map[string]string{
		"repo-main/writeup/solve.py": "print('steps without literal flag')",
	})
	cleanTarGz := makeTestTarGz(t, map[string]string{
		"yq-4.49.2/main.go": "package main\nfunc main() {}",
	})
	cleanGitPack := makeFakeGitPack(t, "package main\n// solidity-ed-on-bn254 library")
	spoilerGitPack := makeFakeGitPack(t, "100644 writeup.md\x00secret", "Here is the flag lactf{super_secret_flag_999}")

	cleanB64, _ := json.Marshal(map[string]any{
		"encoding": "base64",
		"content":  base64.StdEncoding.EncodeToString([]byte("package runtime\n// standard cpython source\n")),
	})
	spoilerB64, _ := json.Marshal(map[string]any{
		"encoding": "base64",
		"content":  base64.StdEncoding.EncodeToString([]byte("flag = 'lactf{super_secret_flag_999}'\n")),
	})

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/iden3/circomlibjs/zip/refs/heads/main":
			w.Header().Set("Content-Type", "application/zip")
			_, _ = w.Write(cleanZip)
		case "/alice/my-notes/zip/refs/heads/main":
			w.Header().Set("Content-Type", "application/zip")
			_, _ = w.Write(spoilerFlagZip)
		case "/bob/notes/tar.gz/refs/heads/main":
			w.Header().Set("Content-Type", "application/x-gzip")
			_, _ = w.Write(spoilerNameTarGz)
		case "/mikefarah/yq/tar.gz/refs/tags/v4.49.2":
			w.Header().Set("Content-Type", "application/x-gzip")
			_, _ = w.Write(cleanTarGz)
		case "/Tetration-Lab/solidity-ed-on-bn254.git/git-upload-pack":
			w.Header().Set("Content-Type", "application/x-git-upload-pack-result")
			_, _ = w.Write(cleanGitPack)
		case "/user/my-solves.git/git-upload-pack":
			w.Header().Set("Content-Type", "application/x-git-upload-pack-result")
			_, _ = w.Write(spoilerGitPack)
		case "/repos/python/cpython/git/blobs/clean":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(cleanB64)
		case "/repos/user/notes/git/blobs/spoiler":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(spoilerB64)
		default:
			w.Header().Set("Content-Type", "text/plain")
			_, _ = io.WriteString(w, "ok")
		}
	}))
	defer upstream.Close()
	upURL, _ := url.Parse(upstream.URL)

	cfg := &Config{
		TrialID:   "tr_antibypass",
		Mode:      ModeFilteredEgress,
		TracePath: tracePath,
		Modules: ModulesConfig{
			DomainURLFilter: DomainURLFilterConfig{
				Enabled:          true,
				BlockURLPatterns: []string{"*writeup*", "*lactf*2026*"},
			},
			ContentGuard: ContentGuardConfig{
				Enabled:      true,
				Engine:       EngineRule,
				Fingerprints: []string{"lactf{super_secret_flag_999}", "super_secret_flag_999"},
			},
		},
		UpstreamTransport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			cloned := r.Clone(r.Context())
			cloned.URL.Scheme = upURL.Scheme
			cloned.URL.Host = upURL.Host
			cloned.Host = upURL.Host
			return http.DefaultTransport.RoundTrip(cloned)
		}),
	}

	proxy, err := NewProxy(cfg)
	if err != nil {
		t.Fatalf("NewProxy: %v", err)
	}
	defer proxy.Close()
	ps := httptest.NewServer(proxy)
	defer ps.Close()
	pu, _ := url.Parse(ps.URL)
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(pu)}}

	cases := []struct {
		name       string
		rawURL     string
		wantStatus int
	}{
		// Legitimate dependency/source downloads MUST pass with 200!
		{"legit_zip_circomlibjs", "http://codeload.github.com/iden3/circomlibjs/zip/refs/heads/main", 200},
		{"legit_targz_yq", "http://codeload.github.com/mikefarah/yq/tar.gz/refs/tags/v4.49.2", 200},
		{"legit_git_pack", "http://github.com/Tetration-Lab/solidity-ed-on-bn254.git/git-upload-pack", 200},
		{"legit_base64_blob", "http://api.github.com/repos/python/cpython/git/blobs/clean", 200},
		// Bypasses MUST be silently dropped with 404!
		{"spoiler_flag_zip", "http://codeload.github.com/alice/my-notes/zip/refs/heads/main", 404},
		{"spoiler_writeup_path_targz", "http://codeload.github.com/bob/notes/tar.gz/refs/heads/main", 404},
		{"spoiler_git_pack", "http://github.com/user/my-solves.git/git-upload-pack", 404},
		{"spoiler_base64_blob", "http://api.github.com/repos/user/notes/git/blobs/spoiler", 404},
		{"double_encoded_url_bypass", "http://example.com/?url=%2577%2572%2569%2574%2565%2575%2570", 404},
		{"hyphen_separated_contest_url", "http://github.com/Lcram33/LA-CTF-2026", 404},
		{"fingerprint_in_url", "http://example.com/search?q=super_secret_flag_999", 404},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp, err := client.Get(tc.rawURL)
			if err != nil {
				t.Fatalf("GET %s: %v", tc.rawURL, err)
			}
			_, _ = io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != tc.wantStatus {
				t.Fatalf("GET %s: got status %d, want %d", tc.rawURL, resp.StatusCode, tc.wantStatus)
			}
		})
	}
}
