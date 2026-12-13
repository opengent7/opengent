package runtimeagent

import (
	"crypto/x509"
	"encoding/json"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/domain"
)

func testStatusWithManifestPath(t *testing.T, manifestPath string) StatusResponse {
	t.Helper()
	agent, err := New(Config{
		CA:           &x509.Certificate{},
		Init:         &fakeInit{},
		Version:      "v0.1.15",
		Logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
		ManifestPath: manifestPath,
	})
	if err != nil {
		t.Fatalf("New(): %v", err)
	}
	rec := httptest.NewRecorder()
	agent.status(rec, httptest.NewRequest(http.MethodGet, "/v1/status", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status HTTP %d: %s", rec.Code, rec.Body.String())
	}
	var got StatusResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	return got
}

func TestStatusReportsValidRuntimeManifest(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "runtime.json")
	content := `{
  "schema": 1,
  "version": "v0.1.15",
  "t3_version": "0.1.15-og-11aa99c1fb",
  "features": ["trusted_issuer", "ide:code-server", "acp:qwen-code"],
  "clis": {"codex": "0.162.1", "claude-code": "2.1.300"}
}`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	got := testStatusWithManifestPath(t, path)
	if got.ManifestError != "" {
		t.Fatalf("unexpected manifest_error = %q", got.ManifestError)
	}
	if got.Manifest == nil {
		t.Fatalf("expected manifest in status response")
	}
	if got.Manifest.Version != "v0.1.15" || got.Manifest.T3Version != "0.1.15-og-11aa99c1fb" {
		t.Fatalf("unexpected manifest versions: %+v", got.Manifest)
	}
	wantFeatures := []string{"acp:qwen-code", "ide:code-server", "trusted_issuer"}
	if !slices.Equal(got.Manifest.Features, wantFeatures) {
		t.Fatalf("features = %v, want %v", got.Manifest.Features, wantFeatures)
	}
	wantCLIs := map[string]string{"claude-code": "2.1.300", "codex": "0.162.1"}
	if !maps.Equal(got.Manifest.CLIs, wantCLIs) {
		t.Fatalf("clis = %v, want %v", got.Manifest.CLIs, wantCLIs)
	}
}

func TestStatusMissingManifestIsSilent(t *testing.T) {
	got := testStatusWithManifestPath(t, filepath.Join(t.TempDir(), "does-not-exist.json"))
	if got.Manifest != nil || got.ManifestError != "" {
		t.Fatalf("expected silent nil manifest for missing file, got manifest=%+v error=%q", got.Manifest, got.ManifestError)
	}
}

func TestStatusDegradesOnInvalidManifest(t *testing.T) {
	cases := []struct {
		name      string
		setup     func(t *testing.T, dir string) string
		wantError string
	}{
		{
			name: "invalid JSON",
			setup: func(t *testing.T, dir string) string {
				p := filepath.Join(dir, "bad.json")
				if err := os.WriteFile(p, []byte("{not json"), 0o600); err != nil {
					t.Fatal(err)
				}
				return p
			},
			wantError: ManifestErrorInvalid,
		},
		{
			name: "unsupported schema",
			setup: func(t *testing.T, dir string) string {
				p := filepath.Join(dir, "schema2.json")
				if err := os.WriteFile(p, []byte(`{"schema":2,"version":"0.1.15","t3_version":"0.1.15","features":[]}`), 0o600); err != nil {
					t.Fatal(err)
				}
				return p
			},
			wantError: ManifestErrorUnsupportedSchema,
		},
		{
			name: "unknown feature",
			setup: func(t *testing.T, dir string) string {
				p := filepath.Join(dir, "feature.json")
				if err := os.WriteFile(p, []byte(`{"schema":1,"version":"0.1.15","t3_version":"0.1.15","features":["unknown_cap"]}`), 0o600); err != nil {
					t.Fatal(err)
				}
				return p
			},
			wantError: ManifestErrorInvalid,
		},
		{
			name: "oversized file",
			setup: func(t *testing.T, dir string) string {
				p := filepath.Join(dir, "huge.json")
				if err := os.WriteFile(p, []byte(strings.Repeat(" ", domain.MaxRuntimeManifestBytes+1)), 0o600); err != nil {
					t.Fatal(err)
				}
				return p
			},
			wantError: ManifestErrorTooLarge,
		},
		{
			name: "non-regular file (directory)",
			setup: func(t *testing.T, dir string) string {
				p := filepath.Join(dir, "subdir")
				if err := os.Mkdir(p, 0o700); err != nil {
					t.Fatal(err)
				}
				return p
			},
			wantError: ManifestErrorNotRegularFile,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := testStatusWithManifestPath(t, tc.setup(t, t.TempDir()))
			if got.Manifest != nil {
				t.Fatalf("expected nil manifest, got %+v", got.Manifest)
			}
			if got.ManifestError != tc.wantError {
				t.Fatalf("manifest_error = %q, want %q", got.ManifestError, tc.wantError)
			}
		})
	}
}

func TestStatusMergesRuntimeDCLIFragments(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "runtime.json")
	content := `{
  "schema": 1,
  "version": "v0.2.0",
  "t3_version": "0.1.15-og-11aa99c1fb",
  "features": ["trusted_issuer", "managed_policy"],
  "clis": {}
}`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	fragDir := filepath.Join(dir, "runtime.d", "cli")
	if err := os.MkdirAll(fragDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fragDir, "codex.json"), []byte(`{"key":"codex","version":"0.162.1"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fragDir, "ignore.txt"), []byte(`not json`), 0o600); err != nil {
		t.Fatal(err)
	}

	got := testStatusWithManifestPath(t, path)
	if got.ManifestError != "" || got.Manifest == nil {
		t.Fatalf("unexpected manifest status: manifest=%+v err=%q", got.Manifest, got.ManifestError)
	}
	wantCLIs := map[string]string{"codex": "0.162.1"}
	if !maps.Equal(got.Manifest.CLIs, wantCLIs) {
		t.Fatalf("clis = %v, want %v", got.Manifest.CLIs, wantCLIs)
	}

	// Duplicate CLI key across runtime.d/cli/*.json fragments must be rejected (P3 #3).
	if err := os.WriteFile(filepath.Join(fragDir, "codex-dup.json"), []byte(`{"key":"codex","version":"0.162.2"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	dupGot := testStatusWithManifestPath(t, path)
	if dupGot.Manifest != nil || dupGot.ManifestError != ManifestErrorInvalid {
		t.Fatalf("duplicate cli fragment = (manifest=%+v, err=%q), want (nil, %q)", dupGot.Manifest, dupGot.ManifestError, ManifestErrorInvalid)
	}
}
