package runtimeagent

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pki"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
	"github.com/opengent7/opengent/server/internal/tunnel"
)

func testActiveIdentity(t *testing.T, dir string) *Identity {
	t.Helper()
	ca, _, _, err := pki.GenerateCA("test", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	instID := ids.New(ids.Instance)
	key, csr, err := pki.NewKeyAndCSR(instID)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := ca.SignInstance(csr, instID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return &Identity{
		dir: dir,
		CA:  ca.Certificate(),
		crt: tls.Certificate{Certificate: [][]byte{leaf.Raw}, PrivateKey: key, Leaf: leaf},
	}
}

func TestLoadOrEnrollIdentityReplacesStaleCertsAndPollsTokenFile(t *testing.T) {
	instID := ids.New(ids.Instance)
	const freshToken = "ogi_fresh-file-token" //nolint:gosec // test-only token
	cfg := bootstrapServer(t, instID, func(tok string) error {
		if tok != freshToken {
			return tunnel.ErrInvalidToken
		}
		return nil
	})
	cfg.Token = ""
	cfg.WaitForTokenFile = true
	cfg.Dir = filepath.Join(t.TempDir(), "identity")
	if err := os.MkdirAll(cfg.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{identityCert, identityKey, identityCA} {
		if err := os.WriteFile(filepath.Join(cfg.Dir, f), []byte("corrupt"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	done := make(chan struct {
		id  *Identity
		err error
	}, 1)
	go func() {
		id, err := LoadOrEnrollIdentity(ctx, cfg)
		done <- struct {
			id  *Identity
			err error
		}{id: id, err: err}
	}()

	marker := filepath.Join(cfg.Dir, NeedsTokenFile)
	deadline := time.Now().Add(3 * time.Second)
	for {
		info, err := os.Stat(marker)
		if err == nil {
			if info.Mode().Perm() != 0o600 {
				t.Fatalf("marker mode = %04o, want 0600", info.Mode().Perm())
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected %s to be written on stale cert failure", marker)
		}
		time.Sleep(20 * time.Millisecond)
	}
	for _, f := range []string{identityCert, identityKey, identityCA} {
		if _, err := os.Stat(filepath.Join(cfg.Dir, f)); !os.IsNotExist(err) {
			t.Fatalf("stale file %s should be removed before polling: %v", f, err)
		}
	}

	if err := writeFileAtomic(filepath.Join(cfg.Dir, BootstrapTokenFile), []byte(freshToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	res := <-done
	if res.err != nil || res.id == nil {
		t.Fatalf("LoadOrEnrollIdentity failed: id=%v err=%v", res.id, res.err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("marker %s must be removed after enrollment: %v", marker, err)
	}
	if _, err := loadIdentity(cfg.Dir, instID, cfg.CAFingerprint); err != nil {
		t.Fatalf("enrolled identity did not persist cleanly: %v", err)
	}
}

func TestRenewLoopExpiresClearsIdentityWritesMarkerAndReenrolls(t *testing.T) {
	ca, _, _, err := pki.GenerateCA("test", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	instID := ids.New(ids.Instance)
	key, csr, err := pki.NewKeyAndCSR(instID)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := ca.SignInstance(csr, instID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "identity")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	origCert := tls.Certificate{Certificate: [][]byte{leaf.Raw}, PrivateKey: key, Leaf: leaf}
	if err := writeIdentity(dir, origCert, ca.Certificate()); err != nil {
		t.Fatal(err)
	}

	key2, csr2, err := pki.NewKeyAndCSR(instID)
	if err != nil {
		t.Fatal(err)
	}
	leaf2, err := ca.SignInstance(csr2, instID, 2*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	newCert := tls.Certificate{Certificate: [][]byte{leaf2.Raw}, PrivateKey: key2, Leaf: leaf2}

	agent, err := New(Config{
		ForwardAddr: "127.0.0.1:0", ControlAddr: "127.0.0.1:0", RuntimeAddr: "127.0.0.1:1",
		CA: ca.Certificate(), Init: &fakeInit{}, Version: "test", Logger: quiet,
	})
	if err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	now := leaf.NotAfter.Add(time.Second)
	reenrollCalled := make(chan struct{}, 1)
	releaseReenroll := make(chan struct{})
	clearedAtCall := false
	markerAtCall := false
	certRemovedAtCall := false

	id := &Identity{
		dir: dir,
		CA:  ca.Certificate(),
		crt: origCert,
		nowFunc: func() time.Time {
			mu.Lock()
			defer mu.Unlock()
			return now
		},
		onReenroll: func(ctx context.Context, _ IdentityConfig) (*Identity, error) {
			clearedAtCall = agent.activeIdentity(time.Now()) == nil
			_, merr := os.Stat(filepath.Join(dir, NeedsTokenFile))
			markerAtCall = merr == nil
			_, cerr := os.Stat(filepath.Join(dir, identityCert))
			certRemovedAtCall = os.IsNotExist(cerr)
			select {
			case reenrollCalled <- struct{}{}:
			default:
			}
			select {
			case <-releaseReenroll:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			mu.Lock()
			now = leaf2.NotBefore.Add(time.Minute)
			mu.Unlock()
			if err := writeIdentity(dir, newCert, ca.Certificate()); err != nil {
				return nil, err
			}
			removeNeedsTokenMarker(dir)
			return &Identity{dir: dir, CA: ca.Certificate(), crt: newCert}, nil
		},
	}
	agent.SetIdentity(id)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		id.RenewLoop(ctx, "127.0.0.1:1", "credentials.test", "", quiet)
	}()

	select {
	case <-reenrollCalled:
	case <-time.After(3 * time.Second):
		t.Fatal("RenewLoop did not enter re-enrollment after expiry")
	}
	if !clearedAtCall || !markerAtCall || !certRemovedAtCall {
		t.Fatalf("expiry cleanup mismatch: cleared=%v marker=%v certRemoved=%v", clearedAtCall, markerAtCall, certRemovedAtCall)
	}
	close(releaseReenroll)

	deadline := time.Now().Add(3 * time.Second)
	for agent.activeIdentity(time.Now()) == nil {
		if time.Now().After(deadline) {
			t.Fatal("agent identity was not restored after re-enrollment")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
}

func TestActiveIdentityRejectsExpiredAcrossAllCallSitesAndPlaceholderReadOnlyNeverWrites(t *testing.T) {
	ca, _, _, err := pki.GenerateCA("test", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	instID := ids.New(ids.Instance)
	key, csr, err := pki.NewKeyAndCSR(instID)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := ca.SignInstance(csr, instID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	validID := &Identity{dir: dir, CA: ca.Certificate(), crt: tls.Certificate{Certificate: [][]byte{leaf.Raw}, PrivateKey: key, Leaf: leaf}}
	if _, err := validID.PlaceholderReadOnly(); err == nil {
		t.Fatal("PlaceholderReadOnly must fail when placeholder file does not exist")
	}
	if _, err := os.Stat(filepath.Join(dir, placeholderFile)); !os.IsNotExist(err) {
		t.Fatalf("PlaceholderReadOnly must never create files: %v", err)
	}

	expiredLeaf := *leaf
	expiredLeaf.NotAfter = time.Now().Add(-time.Minute)
	expiredID := &Identity{dir: dir, CA: ca.Certificate(), crt: tls.Certificate{Certificate: [][]byte{leaf.Raw}, PrivateKey: key, Leaf: &expiredLeaf}}

	a, err := New(Config{
		ForwardAddr: "127.0.0.1:0", ControlAddr: "127.0.0.1:0", RuntimeAddr: "127.0.0.1:1",
		CA: ca.Certificate(), Init: &fakeInit{}, Version: "test", Logger: quiet,
		ModelAddr: "127.0.0.1:0", CredentialEndpoint: "127.0.0.1:1", CredentialServerName: "credentials.test",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Listen(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = a.fwd.Close()
		_ = a.ctl.Close()
		_ = a.mdl.Close()
	}()

	a.SetIdentity(expiredID)
	if a.activeIdentity(time.Now()) != nil {
		t.Fatal("activeIdentity must return nil for expired cert")
	}
	if got := a.credentialProxyState(); got != CredentialProxyPending {
		t.Fatalf("credentialProxyState = %q, want %q", got, CredentialProxyPending)
	}
	if _, _, err := a.substituteProviders([]adapter.ModelProvider{{ID: "mdp_1", Substitute: true, Type: "openai"}}); err == nil {
		t.Fatal("substituteProviders must reject expired identity")
	}
	if _, _, err := a.substituteMCPCapabilities(&Capabilities{MCP: []MCPPayload{{ID: "mcp_1", Kind: "remote", GatewayProxy: true}}}); err == nil {
		t.Fatal("substituteMCPCapabilities must reject expired identity")
	}
	rec := httptest.NewRecorder()
	a.status(rec, httptest.NewRequest(http.MethodGet, "/v1/status", nil))
	var st StatusResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if st.Identity {
		t.Fatalf("Status.Identity must be false for expired identity: %+v", st)
	}
	proxyRec := httptest.NewRecorder()
	(&modelProxy{a: a}).ServeHTTP(proxyRec, httptest.NewRequest(http.MethodPost, "/p/mdp_1/v1/chat/completions", nil))
	if proxyRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("modelProxy status = %d, want 503", proxyRec.Code)
	}
}

type repairFakeInit struct {
	mu              sync.Mutex
	reqs            []oginit.Request
	installsMatched bool
	warmAdopt       bool
	drainHeld       bool
	reservationID   string
	failPhaseB      bool
	status          oginit.Status
}

func (f *repairFakeInit) Do(_ context.Context, req oginit.Request) (*oginit.Response, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reqs = append(f.reqs, req)
	switch req.Op {
	case oginit.OpStatus:
		st := f.status
		return &oginit.Response{OK: true, Status: &st}, nil
	case oginit.OpVerifyInstalls:
		return &oginit.Response{OK: true, InstallsMatched: f.installsMatched}, nil
	case oginit.OpInstallACP:
		res := make([]oginit.ACPInstallResult, 0, len(req.ACP))
		for _, in := range req.ACP {
			res = append(res, oginit.ACPInstallResult{Key: in.Key, Version: in.Version, OK: true})
		}
		return &oginit.Response{OK: true, ACP: res}, nil
	case oginit.OpInstallCLI:
		res := make([]oginit.ACPInstallResult, 0, len(req.CLI))
		for _, in := range req.CLI {
			res = append(res, oginit.ACPInstallResult{Key: in.Key, Version: in.Version, OK: true})
		}
		return &oginit.Response{OK: true, CLI: res}, nil
	case oginit.OpReleaseColdStart:
		return &oginit.Response{OK: true}, nil
	case oginit.OpStartRuntime:
		if req.WarmOrReserveOnly && f.warmAdopt {
			var dr *oginit.DrainState
			if f.drainHeld {
				dr = &oginit.DrainState{RuntimeRunning: true, StillHeld: true}
			}
			return &oginit.Response{
				OK:                   true,
				Warm:                 true,
				EffectiveRunOpID:     "op_prev_run",
				AppliedPolicyRunOpID: "op_prev_run",
				Drain:                dr,
				OgInitBootEpoch:      "ogb_epoch1",
				ObservedConfigSeq:    req.ConfigSeq,
				CurrentProcessBootID: 3,
			}, nil
		}
		if req.WarmOrReserveOnly || req.ReserveOnly {
			return &oginit.Response{
				OK:                     true,
				ColdStartReservationID: f.reservationID,
			}, nil
		}
		if f.failPhaseB {
			return &oginit.Response{OK: false, Error: "cold start boom"}, nil
		}
		return &oginit.Response{
			OK:                   true,
			EffectiveRunOpID:     req.RunOpID,
			AppliedPolicyRunOpID: req.RunOpID,
			OgInitBootEpoch:      "ogb_epoch1",
			ObservedConfigSeq:    req.ConfigSeq,
			CurrentProcessBootID: 4,
		}, nil
	}
	return &oginit.Response{OK: true}, nil
}

func TestPutConfigInPlaceIdentityRepairWarmAdoptAndDrainRestore(t *testing.T) {
	ca, _, _, err := pki.GenerateCA("test", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	instID := ids.New(ids.Instance)
	key, csr, _ := pki.NewKeyAndCSR(instID)
	leaf, _ := ca.SignInstance(csr, instID, time.Hour)
	dir := t.TempDir()
	id := &Identity{dir: dir, CA: ca.Certificate(), crt: tls.Certificate{Certificate: [][]byte{leaf.Raw}, PrivateKey: key, Leaf: leaf}}
	ph, err := id.Placeholder()
	if err != nil {
		t.Fatal(err)
	}

	init := &repairFakeInit{
		installsMatched: true,
		warmAdopt:       true,
		drainHeld:       true,
		status: oginit.Status{
			RuntimeRunning:       true,
			RunOpID:              "op_prev_run",
			RuntimeIdentityReady: true,
			SecretInjectionReady: true,
			T3EphemeralReady:     true,
			OgInitBootEpoch:      "ogb_epoch1",
			ObservedConfigSeq:    7,
			CurrentProcessBootID: 3,
		},
	}
	a, err := New(Config{
		ForwardAddr: "127.0.0.1:0", ControlAddr: "127.0.0.1:0", RuntimeAddr: "127.0.0.1:1",
		CA: ca.Certificate(), Init: init, Version: "test", Logger: quiet,
		ModelAddr: "127.0.0.1:0", CredentialEndpoint: "127.0.0.1:1", CredentialServerName: "credentials.test",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Listen(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = a.fwd.Close()
		_ = a.ctl.Close()
		_ = a.mdl.Close()
	}()
	a.SetIdentity(id)

	body, err := json.Marshal(ConfigRequest{
		RunOpID:               "op_repair_1",
		ConfigSeq:             7,
		InPlaceIdentityRepair: true,
		AllowWarm:             true,
		T3SecretStoreKey:      "ephemeral-key-1",
		ModelProviders:        []adapter.ModelProvider{{ID: "mdp_1", Substitute: true, Type: "openai", Models: []adapter.Model{{Slug: "gpt-x"}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	a.putConfig(rec, httptest.NewRequest(http.MethodPut, "/v1/config", bytes.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("putConfig status = %d body=%s", rec.Code, rec.Body.String())
	}
	var res SyncResult
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if !res.Warm || res.EffectiveRunOpID != "op_prev_run" || !res.DrainHeld || res.OgInitBootEpoch != "ogb_epoch1" || res.ObservedConfigSeq != 7 || res.CurrentProcessBootID != 3 {
		t.Fatalf("unexpected warm SyncResult: %+v", res)
	}
	if !a.drain.isDraining() {
		t.Fatal("warm adopt with Drain.StillHeld must restore local a.drain.setDraining(true)")
	}
	var sawVerify, sawWarmStart bool
	for _, r := range init.reqs {
		if r.Op == oginit.OpVerifyInstalls {
			sawVerify = true
		}
		if r.Op == oginit.OpStartRuntime {
			sawWarmStart = true
			if !r.WarmOrReserveOnly || !r.InPlaceIdentityRepair || r.T3SecretStoreKey != "ephemeral-key-1" || r.Env["OPENAI_API_KEY"] != ph {
				t.Fatalf("Phase A start request missing 7-field digest inputs: %+v", r)
			}
		}
		if r.Op == oginit.OpInstallACP || r.Op == oginit.OpInstallCLI {
			t.Fatalf("Phase A warm adopt must not invoke mutating op %s", r.Op)
		}
	}
	if !sawVerify || !sawWarmStart {
		t.Fatalf("expected OpVerifyInstalls and Phase A OpStartRuntime; got reqs=%+v", init.reqs)
	}

	stRec := httptest.NewRecorder()
	a.status(stRec, httptest.NewRequest(http.MethodGet, "/v1/status", nil))
	var st StatusResponse
	if err := json.Unmarshal(stRec.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if !st.ConfigApplied || !st.RuntimeIdentityReady || !st.SecretInjectionReady || !st.T3EphemeralReady || st.OgInitBootEpoch != "ogb_epoch1" || st.ObservedConfigSeq != 7 || st.CurrentProcessBootID != 3 {
		t.Fatalf("unexpected StatusResponse: %+v", st)
	}
}

func TestPutConfigInPlaceIdentityRepairPhaseBAndReleaseOnFailure(t *testing.T) {
	ca, _, _, err := pki.GenerateCA("test", clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	instID := ids.New(ids.Instance)
	key, csr, _ := pki.NewKeyAndCSR(instID)
	leaf, _ := ca.SignInstance(csr, instID, time.Hour)

	for _, failPhaseB := range []bool{false, true} {
		name := "cold_start_success"
		if failPhaseB {
			name = "cold_start_failure_releases_reservation"
		}
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			id := &Identity{dir: dir, CA: ca.Certificate(), crt: tls.Certificate{Certificate: [][]byte{leaf.Raw}, PrivateKey: key, Leaf: leaf}}
			init := &repairFakeInit{
				installsMatched: false,
				reservationID:   "res_123",
				failPhaseB:      failPhaseB,
				status:          oginit.Status{RuntimeRunning: false},
			}
			a, err := New(Config{
				ForwardAddr: "127.0.0.1:0", ControlAddr: "127.0.0.1:0", RuntimeAddr: "127.0.0.1:1",
				CA: ca.Certificate(), Init: init, Version: "test", Logger: quiet,
				ModelAddr: "127.0.0.1:0", CredentialEndpoint: "127.0.0.1:1", CredentialServerName: "credentials.test",
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := a.Listen(); err != nil {
				t.Fatal(err)
			}
			defer func() {
				_ = a.fwd.Close()
				_ = a.ctl.Close()
				_ = a.mdl.Close()
			}()
			a.SetIdentity(id)

			body, err := json.Marshal(ConfigRequest{
				RunOpID:               "op_repair_2",
				ConfigSeq:             9,
				InPlaceIdentityRepair: true,
				AllowWarm:             true,
				T3SecretStoreKey:      "ephemeral-key-2",
				ModelProviders:        []adapter.ModelProvider{{ID: "mdp_1", Substitute: true, Type: "openai", Models: []adapter.Model{{Slug: "gpt-x"}}}},
				CLIOverrides: []adapter.CLIOverride{{
					Key: "claude", Version: "1.0.0", Bin: "claude",
					Package: adapter.ACPPackage{NPM: "@anthropic-ai/claude-code@1.0.0", Integrity: "sha512-abc"},
				}},
			})
			if err != nil {
				t.Fatal(err)
			}
			rec := httptest.NewRecorder()
			a.putConfig(rec, httptest.NewRequest(http.MethodPut, "/v1/config", bytes.NewReader(body)))
			if failPhaseB {
				if rec.Code != http.StatusUnprocessableEntity {
					t.Fatalf("expected 422 on phase B failure, got %d body=%s", rec.Code, rec.Body.String())
				}
			} else if rec.Code != http.StatusOK {
				t.Fatalf("expected 200 on phase B success, got %d body=%s", rec.Code, rec.Body.String())
			}

			var sawReserveOnly, sawCLIWithRes, sawPhaseBStart, sawRelease bool
			for _, r := range init.reqs {
				switch r.Op {
				case oginit.OpStartRuntime:
					if r.ReserveOnly {
						sawReserveOnly = true
					} else if r.ColdStartReservationID == "res_123" {
						sawPhaseBStart = true
						if r.AllowWarm || r.T3SecretStoreKey != "ephemeral-key-2" || !strings.HasPrefix(r.Env["OPENAI_API_KEY"], PlaceholderPrefix) {
							t.Fatalf("Phase B start request malformed: %+v", r)
						}
					}
				case oginit.OpInstallCLI:
					if r.ColdStartReservationID == "res_123" {
						sawCLIWithRes = true
					}
				case oginit.OpReleaseColdStart:
					if r.ColdStartReservationID == "res_123" {
						sawRelease = true
					}
				}
			}
			if !sawReserveOnly || !sawCLIWithRes || !sawPhaseBStart {
				t.Fatalf("expected ReserveOnly, CLI install with reservation, and Phase B start; got %+v", init.reqs)
			}
			if failPhaseB && !sawRelease {
				t.Fatal("failed Phase B must release cold-start reservation")
			}
			if !failPhaseB && sawRelease {
				t.Fatal("consumed Phase B reservation must not be released")
			}
		})
	}
}

func TestPutConfigInPlaceIdentityRepairRespectsAllowWarmFalse(t *testing.T) {
	t.Parallel()
	init := &repairFakeInit{
		installsMatched: true,
		reservationID:   "res_cold",
		status:          oginit.Status{RuntimeRunning: true},
	}
	a := &Agent{cfg: Config{Init: init, Logger: quiet}}
	body, err := json.Marshal(ConfigRequest{
		RunOpID:               "op_cold_repair",
		ConfigSeq:             1,
		InPlaceIdentityRepair: true,
		AllowWarm:             false,
		T3SecretStoreKey:      "ephemeral-key-cold",
	})
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	a.putConfig(rec, httptest.NewRequest(http.MethodPut, "/v1/config", bytes.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on cold identity repair, got %d body=%s", rec.Code, rec.Body.String())
	}
	var sawReserveOnly, sawPhaseBStart bool
	for _, r := range init.reqs {
		if r.Op != oginit.OpStartRuntime {
			continue
		}
		if r.AllowWarm || r.WarmOrReserveOnly {
			t.Fatalf("AllowWarm=false must never send warm adoption request: %+v", r)
		}
		if r.ReserveOnly {
			sawReserveOnly = true
		} else if r.ColdStartReservationID == "res_cold" {
			sawPhaseBStart = true
		}
	}
	if !sawReserveOnly || !sawPhaseBStart {
		t.Fatalf("expected ReserveOnly followed by cold Phase B start, got %+v", init.reqs)
	}
}
