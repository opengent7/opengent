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
	"os"
	"path/filepath"
	"slices"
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
	managed       bool
	matched       bool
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
		return &oginit.Response{OK: true, Status: &oginit.Status{RuntimeRunning: true, ManagedPolicy: s.managed}}, nil
	}
	if req.Op == oginit.OpVerifyInstalls {
		return &oginit.Response{OK: true, InstallsMatched: s.matched}, nil
	}
	if req.Op == oginit.OpStartRuntime && req.ReserveOnly {
		return &oginit.Response{OK: true, ColdStartReservationID: "reservation"}, nil
	}
	if req.Op == oginit.OpStartRuntime && req.WarmOrReserveOnly {
		return &oginit.Response{OK: true, Warm: true}, nil
	}
	return &oginit.Response{OK: true}, nil
}

func codexOverride(version string) adapter.CLIOverride {
	return adapter.CLIOverride{
		Driver: domain.ProviderDriverCodex, Key: "codex", Bin: "codex", Version: version,
		Package: adapter.ACPPackage{Binary: map[string]adapter.ACPBinaryArtifact{
			binaryPlatform(): {URL: "https://example.com/codex.tgz", SHA256: strings.Repeat("a", 64), Command: "bin/codex"},
		}},
	}
}

func TestInstalledCLIs(t *testing.T) {
	if got := InstalledCLIs(nil, true, nil, nil); got == nil || len(got) != 0 {
		t.Fatalf("known empty manifest = %#v", got)
	}
	ready := []ACPAgentStatus{{Key: "codex", State: ACPReady}}
	if got := InstalledCLIs(nil, false, ready, nil); got != nil {
		t.Fatalf("unknown legacy inventory = %#v", got)
	}
	image := map[string]string{"codex": "1.0.0", "claude-code": "2.0.0"}
	failed := []ACPAgentStatus{{Key: "codex", State: ACPInstallFailed}}
	for _, known := range []bool{false, true} {
		got := InstalledCLIs(image, known, failed, []AgentPackageStatus{{Key: "codex", State: AgentPackageReady}})
		if available, present := got["codex"]; !present || available || !got["claude-code"] {
			t.Errorf("known=%v, failed override = %v", known, got)
		}
		got = InstalledCLIs(image, known, slices.Concat(failed, ready), nil)
		if available, present := got["codex"]; !present || available {
			t.Errorf("known=%v, conflicting override statuses = %v", known, got)
		}
		got = InstalledCLIs(image, known, nil, []AgentPackageStatus{{Key: "codex", State: AgentPackageMissing}, {Key: "codex", State: AgentPackageReady}})
		if available, present := got["codex"]; !present || available {
			t.Errorf("known=%v, conflicting package statuses = %v", known, got)
		}
	}
	if got := InstalledCLIs(image, true, ready, []AgentPackageStatus{{Key: "codex", State: AgentPackageMissing}}); !got["codex"] {
		t.Errorf("confirmed override = %v", got)
	}
}

func TestCLIOverrideFailureSupersedesImageAndPreservedInstalls(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name     string
		manifest *domain.RuntimeManifest
	}{
		{"image", &domain.RuntimeManifest{CLIs: map[string]string{"codex": "1.0.0", "claude-code": "2.0.0"}}},
		{"executable", &domain.RuntimeManifest{CLIs: map[string]string{"claude-code": "2.0.0"}}},
		{"legacy", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.Symlink(executable, filepath.Join(dir, "codex")); err != nil {
				t.Fatal(err)
			}
			stub := &cliInitStub{installedCLIs: []string{"codex"}}
			a := &Agent{cfg: Config{Init: stub, RealBinDir: dir, Logger: quiet}, manifest: tc.manifest}
			ready := []ACPAgentStatus{{Key: "codex", State: ACPReady, Version: "1.0.0"}}
			failed := []ACPAgentStatus{{Key: "codex", State: ACPInstallFailed, Version: "2.0.0"}}
			a.cliOverrides.Store(&ready)
			for _, preserve := range []bool{false, true} {
				got := a.resolveInstalledCLIs(t.Context(), failed, []AgentPackageStatus{{Key: "codex", State: AgentPackageReady}}, preserve)
				if got["codex"] || !got["claude-code"] {
					t.Errorf("override failed, preserve=%v: installed=%v", preserve, got)
				}
			}
			a.cliOverrides.Store(&failed)
			if got := a.resolveInstalledCLIs(t.Context(), nil, nil, true); got == nil || got["codex"] {
				t.Errorf("preserved failure re-enabled codex: %v", got)
			}
			if got := a.resolveInstalledCLIs(t.Context(), ready, nil, true); got != nil && !got["codex"] {
				t.Errorf("confirmed retry did not enable codex: %v", got)
			}
			if got := a.resolveInstalledCLIs(t.Context(), nil, []AgentPackageStatus{{Key: "codex", State: AgentPackageMissing}}, false); got == nil || got["codex"] {
				t.Errorf("missing package fell back to codex: %v", got)
			}
			if tc.manifest == nil && a.resolveInstalledCLIs(t.Context(), nil, nil, false) != nil {
				t.Error("legacy runtime without delivery results lost its unknown inventory")
			}
		})
	}
}

func TestCLIOverrideLegacyFailureSurvivesModelReload(t *testing.T) {
	stub := &cliInitStub{cliFail: "unknown operation"}
	a := newModelAgent(t, &fakeInit{})
	a.cfg.Init = stub
	req := ConfigRequest{
		CLIOverrides:     []adapter.CLIOverride{codexOverride("2.0.0")},
		ModelGatewayOnly: true, EntryModelEnv: true,
		PersonalLoginDrivers: []string{domain.ProviderDriverCodex, domain.ProviderDriverClaudeAgent},
		ModelProviders:       []adapter.ModelProvider{gatewayEntry(adapter.GatewayResponses, "gpt-5"), gatewayEntry(adapter.GatewayAnthropic, "claude")},
	}
	rec := callJSON(t, a.putConfig, req)
	var res SyncResult
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &res) != nil || len(res.CLIOverrides) != 1 || res.CLIOverrides[0].State != ACPInstallFailed {
		t.Fatalf("legacy install status = %d, %+v", rec.Code, res.CLIOverrides)
	}
	start := stub.reqs[len(stub.reqs)-1]
	if start.Op != oginit.OpStartRuntime || !slices.Equal(start.PersonalLoginDrivers, []string{domain.ProviderDriverClaudeAgent}) || start.Env[domain.EnvPersonalLoginDrivers] != domain.ProviderDriverClaudeAgent {
		t.Errorf("unexpected personal login grants: %v, %q", start.PersonalLoginDrivers, start.Env[domain.EnvPersonalLoginDrivers])
	}
	models := ModelsRequest{
		DriverPolicyEnforced:   true,
		DriverPolicies:         []adapter.DriverPolicy{{Driver: domain.ProviderDriverClaudeAgent}, {Driver: domain.ProviderDriverCodex}},
		PersonalLoginPolicySet: true, PersonalLoginDrivers: req.PersonalLoginDrivers, ModelProviders: req.ModelProviders,
	}
	if rec = callJSON(t, a.putModels, models); rec.Code != http.StatusOK {
		t.Fatalf("reload status = %d", rec.Code)
	}
	sync := stub.reqs[len(stub.reqs)-1]
	if sync.Op != oginit.OpSyncModels {
		t.Fatalf("expected hot reload, got %s", sync.Op)
	}
	for _, files := range [][]oginit.File{start.Files, sync.Files} {
		instances, _ := decodeProviderInstances(t, Expanded{Files: files})
		if instances[domain.ProviderDriverCodex] != nil || instances[domain.ProviderDriverClaudeAgent] == nil {
			t.Error("legacy override failure must exclude only the failed CLI")
		}
	}
	models.PersonalLoginDrivers = []string{domain.ProviderDriverCodex}
	rec = callJSON(t, a.putModels, models)
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &res) != nil || !res.SecurityRestartRequired {
		t.Fatalf("login restriction did not trigger a restart: %d", rec.Code)
	}
	scrub := stub.reqs[len(stub.reqs)-1]
	if scrub.Op != oginit.OpSyncPersonalLogin || len(scrub.PersonalLoginDrivers) != 0 {
		t.Errorf("login restriction restored a failed CLI: %s %v", scrub.Op, scrub.PersonalLoginDrivers)
	}
}

func TestCLIOverrideManagedFailureRequiresVerifiedRetry(t *testing.T) {
	t3 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	defer t3.Close()
	for _, tc := range []struct {
		name    string
		managed bool
		repair  bool
		result  []oginit.ACPInstallResult
	}{
		{"missing", true, false, nil},
		{"old-version", false, false, []oginit.ACPInstallResult{{Key: "codex", Version: "1.0.0", OK: true}}},
		{"failed", true, false, []oginit.ACPInstallResult{{Key: "codex", Version: "2.0.0", Error: "install failed"}}},
		{"duplicate", true, false, []oginit.ACPInstallResult{{Key: "codex", Version: "2.0.0", Error: "install failed"}, {Key: "codex", Version: "2.0.0", OK: true}}},
		{"identity-repair", false, true, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stub := &cliInitStub{managed: tc.managed, cliRes: []oginit.ACPInstallResult{{Key: "codex", Version: "1.0.0", OK: true}}}
			a := &Agent{
				cfg:      Config{Init: stub, Logger: quiet, RuntimeAddr: strings.TrimPrefix(t3.URL, "http://"), RealBinDir: t.TempDir()},
				manifest: &domain.RuntimeManifest{Schema: 1, Version: "v1", T3Version: "0.1.15", CLIs: map[string]string{"codex": "1.0.0"}},
			}
			req := ConfigRequest{
				RunOpID: "run", ConfigSeq: 1, ModelGatewayOnly: true, DriverPolicyEnforced: !tc.managed,
				DriverPolicies:       []adapter.DriverPolicy{{Driver: domain.ProviderDriverCodex}},
				PersonalLoginDrivers: []string{domain.ProviderDriverCodex}, CLIOverrides: []adapter.CLIOverride{codexOverride("1.0.0")},
			}
			if rec := callJSON(t, a.putConfig, req); rec.Code != http.StatusOK {
				t.Fatalf("initial config: %d", rec.Code)
			}
			status := func() StatusResponse {
				t.Helper()
				rec := httptest.NewRecorder()
				a.status(rec, httptest.NewRequest(http.MethodGet, "/v1/status", nil))
				var out StatusResponse
				if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
					t.Fatal(err)
				}
				return out
			}
			req.ConfigSeq++
			req.InPlaceIdentityRepair = tc.repair
			req.AllowWarm = true
			req.CLIOverrides = []adapter.CLIOverride{codexOverride("2.0.0")}
			stub.reqs, stub.cliRes = nil, tc.result
			rec := callJSON(t, a.putConfig, req)
			var result SyncResult
			if json.Unmarshal(rec.Body.Bytes(), &result) != nil || rec.Code != http.StatusUnprocessableEntity || result.Warm || result.PolicyReceipt != nil || len(result.CLIOverrides) != 1 || result.CLIOverrides[0].State != ACPInstallFailed {
				t.Errorf("failed upgrade: HTTP %d, statuses %+v", rec.Code, result.CLIOverrides)
			}
			var released bool
			for _, r := range stub.reqs {
				if r.Op == oginit.OpStartRuntime && !r.ReserveOnly {
					t.Error("started runtime after failed install")
				}
				if r.Op == oginit.OpReleaseColdStart && r.ColdStartReservationID == "reservation" {
					released = true
				}
			}
			if tc.repair && !released {
				t.Error("failed repair retained the cold-start reservation")
			}
			if st := status(); st.Ready || st.ConfigApplied || st.PolicyReceipt != nil || len(st.CLIOverrides) != 1 || st.CLIOverrides[0].State != ACPInstallFailed || st.CLIOverrides[0].Version != "2.0.0" {
				t.Errorf("status after failure: ready=%v, applied=%v, statuses=%+v", st.Ready, st.ConfigApplied, st.CLIOverrides)
			}
			if reload := callJSON(t, a.putModels, ModelsRequest{}); reload.Code != http.StatusConflict {
				t.Errorf("model sync accepted a failed install: %d", reload.Code)
			}
			if caps := callJSON(t, a.putCapabilities, Capabilities{}); caps.Code != http.StatusConflict {
				t.Errorf("capability sync accepted a failed install: %d", caps.Code)
			}
			if ide := callJSON(t, a.startIDE, IDEOptions{}); ide.Code != http.StatusConflict {
				t.Errorf("IDE inherited the stale CLI environment: %d", ide.Code)
			}
			previous := req
			previous.ConfigSeq--
			previous.CLIOverrides = []adapter.CLIOverride{codexOverride("1.0.0")}
			stub.cliRes = []oginit.ACPInstallResult{{Key: "codex", Version: "1.0.0", OK: true}}
			if stale := callJSON(t, a.putConfig, previous); stale.Code != http.StatusConflict || status().Ready {
				t.Errorf("stale config restored the old CLI: %d", stale.Code)
			}
			previous.ConfigSeq = req.ConfigSeq
			previous.CLIOverrides = nil
			if changed := callJSON(t, a.putConfig, previous); changed.Code != http.StatusConflict || status().Ready {
				t.Errorf("same-sequence retry dropped the required CLI: %d", changed.Code)
			}
			stub.reqs = nil
			stub.cliRes = []oginit.ACPInstallResult{{Key: "codex", Version: "2.0.0", OK: true}}
			if rec = callJSON(t, a.putConfig, req); rec.Code != http.StatusOK {
				t.Fatalf("retry: %d", rec.Code)
			}
			if st := status(); !st.Ready || !st.ConfigApplied || len(st.CLIOverrides) != 1 || st.CLIOverrides[0].State != ACPReady || st.CLIOverrides[0].Version != "2.0.0" {
				t.Errorf("status after retry: ready=%v, applied=%v, statuses=%+v", st.Ready, st.ConfigApplied, st.CLIOverrides)
			}
			if tc.repair {
				stub.matched, stub.reqs = true, nil
				result = SyncResult{}
				rec = callJSON(t, a.putConfig, req)
				if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &result) != nil || !result.Warm || len(result.CLIOverrides) != 1 || !result.CLIOverrides[0].Cached || result.CLIOverrides[0].State != ACPReady {
					t.Errorf("verified adoption: HTTP %d, statuses %+v", rec.Code, result.CLIOverrides)
				}
			}
		})
	}
}

func TestCLIOverrideFailureInvalidatesPreviousProjectionReceipt(t *testing.T) {
	init := &projectionInit{version: domain.ManagedProjectionVersion, epoch: "boot"}
	a := newModelAgent(t, &init.fakeInit)
	a.cfg.Init = init
	req := ConfigRequest{
		RunOpID: "run", ConfigSeq: 3, PolicyGeneration: 1, ModelGatewayOnly: true, EntryModelEnv: true,
		PersonalLoginDrivers: []string{domain.ProviderDriverCodex},
	}
	if rec := callJSON(t, a.putConfig, req); rec.Code != http.StatusOK || init.loaded == nil {
		t.Fatalf("initial projection: HTTP %d", rec.Code)
	}
	req.ConfigSeq++
	req.CLIOverrides = []adapter.CLIOverride{codexOverride("2.0.0")}
	if rec := callJSON(t, a.putConfig, req); rec.Code != http.StatusUnprocessableEntity || init.last().Op != oginit.OpInstallCLI {
		t.Fatalf("failed install: HTTP %d, last operation %s", rec.Code, init.last().Op)
	}
	rec := httptest.NewRecorder()
	a.status(rec, httptest.NewRequest(http.MethodGet, "/v1/status", nil))
	var st StatusResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if st.PolicyReceipt != nil || st.ConfigApplied || st.Ready || st.ManagedPolicyDigest != "" || st.ObservedConfigSeq != 3 || st.ManagedProjectionVersion != domain.ManagedProjectionVersion {
		t.Fatalf("status returned a stale receipt or advanced past the failed install: applied=%v, seq=%d", st.ConfigApplied, st.ObservedConfigSeq)
	}
}

func TestCLIOverridePreserveReportsBlockedInstall(t *testing.T) {
	stub := &cliInitStub{managed: true, installedCLIs: []string{"codex"}}
	a := &Agent{cfg: Config{Init: stub, Logger: quiet}, manifest: &domain.RuntimeManifest{}}
	req := ConfigRequest{ConfigSeq: 1, CLIOverrides: []adapter.CLIOverride{codexOverride("2.0.0")}}
	if rec := callJSON(t, a.putConfig, req); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("failed install: HTTP %d", rec.Code)
	}
	req = ConfigRequest{ConfigSeq: 2, PreserveCLIOverrides: true}
	rec := callJSON(t, a.putConfig, req)
	var result SyncResult
	if rec.Code != http.StatusUnprocessableEntity || json.Unmarshal(rec.Body.Bytes(), &result) != nil ||
		len(result.CLIOverrides) != 1 || result.CLIOverrides[0].State != ACPInstallFailed || result.CLIOverrides[0].Version != "2.0.0" {
		t.Fatalf("preserved failure: HTTP %d, statuses %+v", rec.Code, result.CLIOverrides)
	}
}

func TestCLIOverrideManagedRequestWithLegacyInit(t *testing.T) {
	for _, repair := range []bool{false, true} {
		stub := &cliInitStub{cliFail: "unknown operation"}
		a := &Agent{cfg: Config{Init: stub, Logger: quiet}}
		req := ConfigRequest{
			ManagedPolicy: true, InPlaceIdentityRepair: repair,
			CLIOverrides: []adapter.CLIOverride{codexOverride("2.0.0")},
		}
		rec := callJSON(t, a.putConfig, req)
		var result SyncResult
		if rec.Code != http.StatusUnprocessableEntity || json.Unmarshal(rec.Body.Bytes(), &result) != nil ||
			len(result.CLIOverrides) != 1 || result.CLIOverrides[0].State != ACPInstallFailed || a.applied != nil {
			t.Errorf("managed request with legacy init, repair=%v: HTTP %d, applied=%v", repair, rec.Code, a.applied != nil)
		}
	}
}

func TestCLIOverrideManagedMissingPackageRequiresMountedRetry(t *testing.T) {
	stub := &cliInitStub{managed: true, matched: true}
	root := t.TempDir()
	a := &Agent{cfg: Config{Init: stub, Logger: quiet, AgentPackagesRoot: root}}
	req := ConfigRequest{
		RunOpID: "run", ConfigSeq: 1, InPlaceIdentityRepair: true,
		AgentPackages:        []AgentPackage{{Key: "codex", Version: "2.0.0"}},
		PersonalLoginDrivers: []string{domain.ProviderDriverCodex},
	}
	rec := callJSON(t, a.putConfig, req)
	var res SyncResult
	if json.Unmarshal(rec.Body.Bytes(), &res) != nil || rec.Code != http.StatusUnprocessableEntity || len(res.AgentPackages) != 1 || res.AgentPackages[0].State != AgentPackageMissing || a.applied != nil {
		t.Errorf("missing package warm adoption: %d, statuses %+v", rec.Code, res.AgentPackages)
	}
	writePackage(t, root, "codex", "2.0.0", "2.0.0", 0o755)
	if rec = callJSON(t, a.putConfig, req); rec.Code != http.StatusOK || a.pkgEnv[domain.AgentPackageEnvName("codex")] != filepath.Join(root, "codex", "2.0.0") {
		t.Errorf("mounted retry: %d", rec.Code)
	}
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

	stub.reqs = nil
	preserveBody, _ := json.Marshal(ConfigRequest{PreserveCLIOverrides: true})
	rec = httptest.NewRecorder()
	a.putConfig(rec, httptest.NewRequest(http.MethodPut, "/v1/config", bytes.NewReader(preserveBody)))
	if rec.Code != http.StatusOK {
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

	a.manifest = &domain.RuntimeManifest{Schema: 1, Version: "v0.2.0", T3Version: "0.1.15", CLIs: map[string]string{}}
	a.cfg.RealBinDir = t.TempDir()
	gotInstalled := a.resolveInstalledCLIs(context.Background(), nil, nil, true)
	if !gotInstalled["opencode"] {
		t.Fatalf("resolveInstalledCLIs(reusePrevOverrides=true) lost confirmed opencode override: %+v", gotInstalled)
	}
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
