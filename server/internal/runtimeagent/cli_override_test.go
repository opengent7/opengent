package runtimeagent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
)

type cliInitStub struct {
	reqs          []oginit.Request
	cliRes        []oginit.ACPInstallResult
	installedCLIs []string
	cliFail       string
}

func (s *cliInitStub) Do(_ context.Context, req oginit.Request) (*oginit.Response, error) {
	s.reqs = append(s.reqs, req)
	if req.Op == oginit.OpInstallCLI {
		if s.cliFail != "" {
			return &oginit.Response{OK: false, Error: s.cliFail}, nil
		}
		return &oginit.Response{OK: true, CLI: s.cliRes}, nil
	}
	if req.Op == oginit.OpListCLIOverrides {
		return &oginit.Response{OK: true, InstalledCLIOverrides: s.installedCLIs}, nil
	}
	if req.Op == oginit.OpStatus {
		return &oginit.Response{OK: true, Status: &oginit.Status{RuntimeRunning: true}}, nil
	}
	return &oginit.Response{OK: true}, nil
}

func TestPutConfigSyncsCLIOverridesWithoutBlockingStartOnFailure(t *testing.T) {
	sum := sha256.Sum256([]byte("override-bin"))
	hexSum := hex.EncodeToString(sum[:])

	stub := &cliInitStub{
		cliRes: []oginit.ACPInstallResult{{Key: "opencode", Version: "2.4.7", OK: true, Cached: false}},
	}
	a := &Agent{cfg: Config{Init: stub, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}}

	cfgReq := ConfigRequest{
		CLIOverrides: []adapter.CLIOverride{{
			Driver:  domain.ProviderDriverOpenCode,
			Key:     "opencode",
			Version: "2.4.7",
			Bin:     "opencode",
			Package: adapter.ACPPackage{
				Binary: map[string]adapter.ACPBinaryArtifact{
					binaryPlatform(): {URL: "https://example.com/opencode.tgz", SHA256: hexSum, Command: "bin/opencode"},
				},
			},
		}},
	}
	b, _ := json.Marshal(cfgReq)
	rec := httptest.NewRecorder()
	a.putConfig(rec, httptest.NewRequest(http.MethodPut, "/v1/config", bytes.NewReader(b)))
	if rec.Code != http.StatusOK {
		t.Fatalf("putConfig = %d: %s", rec.Code, rec.Body.String())
	}
	var res SyncResult
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if len(res.CLIOverrides) != 1 || res.CLIOverrides[0].State != ACPReady {
		t.Fatalf("CLIOverrides = %+v, want ready", res.CLIOverrides)
	}
	if len(stub.reqs) < 3 || stub.reqs[0].Op != oginit.OpStatus || stub.reqs[1].Op != oginit.OpInstallCLI || !stub.reqs[1].SyncCLI || stub.reqs[2].Op != oginit.OpStartRuntime {
		t.Fatalf("unexpected init call order: %+v", stub.reqs)
	}

	// Invalid ConfigRequest (Expand error) must NOT touch CLI overrides (Y6).
	stub.reqs = nil
	badCfg, _ := json.Marshal(ConfigRequest{
		ModelProviders: []adapter.ModelProvider{{Type: "unsupported-provider"}},
		CLIOverrides:   cfgReq.CLIOverrides,
	})
	rec = httptest.NewRecorder()
	a.putConfig(rec, httptest.NewRequest(http.MethodPut, "/v1/config", bytes.NewReader(badCfg)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bad config = %d, want 400", rec.Code)
	}
	for _, r := range stub.reqs {
		if r.Op == oginit.OpInstallCLI {
			t.Fatal("OpInstallCLI must not run before Expand succeeds")
		}
	}

	// PreserveCLIOverrides=true with empty list skips OpInstallCLI so DB failure never wipes overrides (Y7),
	// and retains previously confirmed a.cliOverrides even on first transition (!skipInstallCalls).
	stub.reqs = nil
	preserveBody, _ := json.Marshal(ConfigRequest{PreserveCLIOverrides: true})
	rec = httptest.NewRecorder()
	a.putConfig(rec, httptest.NewRequest(http.MethodPut, "/v1/config", bytes.NewReader(preserveBody)))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("preserve putConfig = %d: %s", rec.Code, rec.Body.String())
	}
	for _, r := range stub.reqs {
		if r.Op == oginit.OpInstallCLI {
			t.Fatal("PreserveCLIOverrides=true must not invoke OpInstallCLI")
		}
	}
	if prev := a.cliOverrides.Load(); prev == nil || len(*prev) != 1 || (*prev)[0].Key != "opencode" || (*prev)[0].State != ACPReady {
		t.Fatalf("a.cliOverrides was wiped by PreserveCLIOverrides=true: got %+v", prev)
	}

	// Verify resolveInstalledCLIs retains preserved override from memory AND discovers on-disk overrides
	// through og-init (UID agent) on cold start where runtime-agent (UID 10002) cannot stat /home/agent.
	a.manifest = &domain.RuntimeManifest{Schema: 1, Version: "v0.2.0", T3Version: "0.1.15", CLIs: map[string]string{}}
	a.cfg.RealBinDir = t.TempDir()
	gotInstalled := a.resolveInstalledCLIs(context.Background(), nil, nil, true)
	if !gotInstalled["opencode"] {
		t.Fatalf("resolveInstalledCLIs(reusePrevOverrides=true) lost confirmed opencode override: %+v", gotInstalled)
	}
	// Simulate cold-started agent with empty in-memory a.cliOverrides but existing on-disk override reported by og-init.
	a.cliOverrides.Store(nil)
	stub.reqs = nil
	stub.installedCLIs = []string{"codex"}
	gotCold := a.resolveInstalledCLIs(context.Background(), nil, nil, true)
	if !gotCold["codex"] {
		t.Fatalf("resolveInstalledCLIs cold start with PreserveCLIOverrides=true missed og-init reported codex override: %+v", gotCold)
	}
	foundListOp := false
	for _, r := range stub.reqs {
		if r.Op == oginit.OpListCLIOverrides {
			foundListOp = true
		}
		if r.Op == oginit.OpInstallCLI {
			t.Fatal("resolveInstalledCLIs must not invoke OpInstallCLI")
		}
	}
	if !foundListOp {
		t.Fatalf("expected OpListCLIOverrides call during cold-start PreserveCLIOverrides, got %+v", stub.reqs)
	}

	// Failure in OpInstallCLI (e.g. old og-init or transient network error) must NOT block T3 start!
	stub.reqs = nil
	stub.cliFail = "unknown operation"
	rec = httptest.NewRecorder()
	a.putConfig(rec, httptest.NewRequest(http.MethodPut, "/v1/config", bytes.NewReader(b)))
	if rec.Code != http.StatusOK {
		t.Fatalf("putConfig on cli override failure must still succeed: %d %s", rec.Code, rec.Body.String())
	}
	res = SyncResult{}
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if len(res.CLIOverrides) != 1 || res.CLIOverrides[0].State != ACPInstallFailed {
		t.Fatalf("expected install_failed status, got %+v", res.CLIOverrides)
	}
}

func TestCLIOverrideInstallOfForwardsSHA512(t *testing.T) {
	sum512 := strings.Repeat("d", 128)
	in, err := cliOverrideInstallOf(adapter.CLIOverride{
		Driver:  domain.ProviderDriverAntigravity,
		Key:     "antigravity",
		Version: "1.5.28",
		Bin:     "agy",
		Package: adapter.ACPPackage{
			Binary: map[string]adapter.ACPBinaryArtifact{
				binaryPlatform(): {
					URL:     "https://storage.googleapis.com/antigravity-public/antigravity-cli/1.5.28-100/linux-x64/cli_linux_x64.tar.gz",
					SHA512:  sum512,
					Command: "antigravity",
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("cliOverrideInstallOf: %v", err)
	}
	if in.Binary == nil || in.Binary.SHA512 != sum512 || in.Binary.SHA256 != "" || in.Binary.Command != "antigravity" {
		t.Fatalf("unexpected oginit binary payload: %+v", in.Binary)
	}
}
