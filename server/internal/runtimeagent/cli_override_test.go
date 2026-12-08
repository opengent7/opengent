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
	"testing"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
)

type cliInitStub struct {
	reqs    []oginit.Request
	cliRes  []oginit.ACPInstallResult
	cliFail string
}

func (s *cliInitStub) Do(_ context.Context, req oginit.Request) (*oginit.Response, error) {
	s.reqs = append(s.reqs, req)
	if req.Op == oginit.OpInstallCLI {
		if s.cliFail != "" {
			return &oginit.Response{OK: false, Error: s.cliFail}, nil
		}
		return &oginit.Response{OK: true, CLI: s.cliRes}, nil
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
		SyncCLIOverrides: true,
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
	if len(stub.reqs) < 2 || stub.reqs[0].Op != oginit.OpInstallCLI || !stub.reqs[0].SyncCLI || stub.reqs[1].Op != oginit.OpStartRuntime {
		t.Fatalf("unexpected init call order: %+v", stub.reqs)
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
