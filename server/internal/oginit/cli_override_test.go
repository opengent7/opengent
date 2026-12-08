package oginit

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestCLIInstallerSyncPrunesRemovedAndFailedUpgrades(t *testing.T) {
	v1Tar := tarGz(t, map[string]string{"bin/claude": "#!/bin/sh\necho v1\n"}, nil)
	v1Sum := sha256.Sum256(v1Tar)
	v1Hex := hex.EncodeToString(v1Sum[:])

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1.tgz":
			_, _ = w.Write(v1Tar)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	root := filepath.Join(t.TempDir(), ".opengent", "cli")
	inst := &ACPInstaller{Root: root, HTTP: srv.Client()}

	// 1. Install v1 override.
	v1 := ACPInstall{
		Key:     "claude-code",
		Version: "2.1.305",
		Bin:     "claude",
		Binary:  &ACPBinary{URL: srv.URL + "/v1.tgz", SHA256: v1Hex, Command: "bin/claude"},
	}
	res := inst.SyncAll(context.Background(), []ACPInstall{v1}, true)
	if len(res) != 1 || !res[0].OK || res[0].Cached {
		t.Fatalf("initial install = %+v, want OK cached=false", res)
	}
	if _, err := os.Stat(filepath.Join(root, "claude-code", "current", acpEntry)); err != nil {
		t.Fatalf("expected installed entry: %v", err)
	}

	// 2. Second sync with same version hits cache.
	res = inst.SyncAll(context.Background(), []ACPInstall{v1}, true)
	if len(res) != 1 || !res[0].OK || !res[0].Cached {
		t.Fatalf("cached sync = %+v, want OK cached=true", res)
	}

	// 3. Upgrade to v2 fails download -> stale v1 must be pruned so blocked v1 does not linger!
	v2Bad := ACPInstall{
		Key:     "claude-code",
		Version: "2.1.306",
		Bin:     "claude",
		Binary:  &ACPBinary{URL: srv.URL + "/missing.tgz", SHA256: v1Hex, Command: "bin/claude"},
	}
	res = inst.SyncAll(context.Background(), []ACPInstall{v2Bad}, true)
	if len(res) != 1 || res[0].OK {
		t.Fatalf("expected failed upgrade, got %+v", res)
	}
	if _, err := os.Stat(filepath.Join(root, "claude-code")); !os.IsNotExist(err) {
		t.Fatalf("stale v1 directory must be pruned after failed upgrade, stat err = %v", err)
	}

	// 4. Re-install v1, then sync empty desired list (override deleted/blocked) -> prunes directory.
	res = inst.SyncAll(context.Background(), []ACPInstall{v1}, true)
	if len(res) != 1 || !res[0].OK {
		t.Fatalf("re-install = %+v", res)
	}
	res = inst.SyncAll(context.Background(), nil, true)
	if len(res) != 0 {
		t.Fatalf("empty sync results = %+v", res)
	}
	if _, err := os.Stat(filepath.Join(root, "claude-code")); !os.IsNotExist(err) {
		t.Fatalf("removed override must be pruned, stat err = %v", err)
	}
}

func TestOpInstallCLIHandler(t *testing.T) {
	srv := &Server{
		Runtime: &fakeRuntime{},
		Agent:   &fakeAgent{},
		Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	sum := sha256.Sum256([]byte("bin"))
	okReq := Request{
		Op:      OpInstallCLI,
		SyncCLI: true,
		CLI: []ACPInstall{{
			Key:     "opencode",
			Version: "2.4.7",
			Bin:     "opencode",
			Binary:  &ACPBinary{URL: "https://example.com/opencode.tgz", SHA256: hex.EncodeToString(sum[:]), Command: "bin/opencode"},
		}},
	}
	resp := srv.Handle(context.Background(), okReq)
	if !resp.OK || len(resp.CLI) != 1 || !resp.CLI[0].OK {
		t.Fatalf("OpInstallCLI valid = %+v", resp)
	}
	badReq := Request{
		Op:  OpInstallCLI,
		CLI: []ACPInstall{{Key: "BAD KEY", Version: "1.0.0"}},
	}
	if resp := srv.Handle(context.Background(), badReq); resp.OK {
		t.Fatalf("expected invalid CLI install rejected, got %+v", resp)
	}
}
