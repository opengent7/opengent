package nativesandbox

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/restclient"
)

type sandboxWire = restclient.Resource

func TestAllElevenNativeSandboxDriversRegistryAndLifecycle(t *testing.T) {
	var (
		mu              sync.Mutex
		sandboxes       = map[string]string{}
		actions         = map[string][]string{}
		lastPayloads    = map[string]ensurePayload{}
		deliveredTokens = map[string]string{}
		createCounts    = map[string]int{}
		startCounts     = map[string]int{}
		forceRedirect   bool
		forceEmptyID    bool
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sk-native-secret" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte("invalid key sk-native-secret leaked-upstream-body"))
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if forceRedirect {
			w.Header().Set("Location", "/other")
			w.WriteHeader(http.StatusFound)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/health":
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/sandboxes":
			var req ensurePayload
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			lastPayloads[req.Driver] = req
			createCounts[req.Name]++
			if forceEmptyID {
				_ = json.NewEncoder(w).Encode(sandboxWire{ID: "", State: "running"})
				return
			}
			sandboxes[req.Name] = "running"
			_ = json.NewEncoder(w).Encode(sandboxWire{ID: req.Driver + "_" + req.Name, State: "running"})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/start"):
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/sandboxes/"), "/start")
			if _, ok := sandboxes[id]; !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			startCounts[id]++
			sandboxes[id] = "running"
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/bootstrap-token"):
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/sandboxes/"), "/bootstrap-token")
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			deliveredTokens[id] = body["content"]
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/drain"):
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/sandboxes/"), "/drain")
			actions[id] = append(actions[id], "drain")
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/suspend"):
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/sandboxes/"), "/suspend")
			actions[id] = append(actions[id], "suspend")
			sandboxes[id] = "suspended"
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/stop"):
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/sandboxes/"), "/stop")
			actions[id] = append(actions[id], "stop")
			sandboxes[id] = "stopped"
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/sandboxes/"):
			id := strings.TrimPrefix(r.URL.Path, "/v1/sandboxes/")
			st, ok := sandboxes[id]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(sandboxWire{ID: id, State: st})
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/v1/sandboxes/"):
			id := strings.TrimPrefix(r.URL.Path, "/v1/sandboxes/")
			delete(sandboxes, id)
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	noRedirectClient := &http.Client{
		Transport:     srv.Client().Transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	regs := Registrations(noRedirectClient, noRedirectClient)
	if len(regs) != 11 {
		t.Fatalf("native sandbox registration count = %d, want 11", len(regs))
	}
	registry, err := sandbox.NewRegistry(regs)
	if err != nil {
		t.Fatalf("NewRegistry(native 11): %v", err)
	}

	for _, reg := range regs {
		name := reg.Descriptor.Driver
		t.Run(name, func(t *testing.T) {
			looked, ok := registry.Lookup(name)
			if !ok {
				t.Fatalf("driver %q not in registry", name)
			}
			if _, ok := any(looked.Driver).(sandbox.EnsureTokenDriver); ok {
				t.Fatalf("driver %q must not implement EnsureTokenDriver", name)
			}
			tgt := sandbox.Target{
				ID:       "tgt_" + name,
				TenantID: "tnt_1",
				Driver:   name,
				Hosting:  reg.Descriptor.Hostings[0],
				Endpoint: srv.URL,
				APIKey:   "sk-native-secret",
			}
			if name == domain.SandboxDriverCloudflare {
				tgt.ExtraOptions = map[string]string{OptionAccountID: "cf_acct_1"}
			}
			if name == domain.SandboxDriverRailway {
				tgt.Options = map[string]string{"project_id": "rw_proj_1"}
			}
			if name == domain.SandboxDriverModal {
				tgt.Options = map[string]string{domain.SandboxOptionSessionCap: "2h"}
			}
			if chk := looked.Driver.Check(context.Background(), tgt); !chk.OK() {
				t.Fatalf("Check(%s): %+v", name, chk)
			}
			inst := provider.Instance{ID: "ins_" + name, TenantID: "tnt_1", TargetID: tgt.ID}
			if err := looked.Driver.Ensure(context.Background(), tgt, provider.EnsureRequest{
				Instance:              inst,
				AllowCreateData:       false,
				InPlaceIdentityRepair: true,
			}); !errors.Is(err, ErrSandboxMissing) {
				t.Fatalf("Ensure(%s) with AllowCreateData=false on missing sandbox = %v, want ErrSandboxMissing", name, err)
			}
			var gotHandle string
			if err := looked.Driver.Ensure(context.Background(), tgt, provider.EnsureRequest{
				Instance:        inst,
				Image:           "ghcr.io/opengent/rt:v1",
				AllowCreateData: true,
				Env:             map[string]string{sandbox.TokenEnv: "ogi_must_strip"},
				OnCreatedHandle: func(h string) { gotHandle = h },
			}); err != nil {
				t.Fatalf("Ensure(%s): %v", name, err)
			}
			if err := looked.Driver.Ensure(context.Background(), tgt, provider.EnsureRequest{
				Instance:        inst,
				AllowCreateData: false,
			}); err != nil {
				t.Fatalf("idempotent Ensure(%s) failed: %v", name, err)
			}
			if gotHandle != name+"_ins_"+name {
				t.Fatalf("handle = %q, want %s_ins_%s", gotHandle, name, name)
			}
			mu.Lock()
			sent := lastPayloads[name]
			mu.Unlock()
			if _, leaked := sent.Env[sandbox.TokenEnv]; leaked {
				t.Fatalf("driver %s leaked bootstrap token into Ensure env", name)
			}
			if name == domain.SandboxDriverModal && sent.MaxRunSecs != 7200 {
				t.Fatalf("modal max_run_seconds = %d, want 7200 for session_cap=2h", sent.MaxRunSecs)
			}
			td := looked.Driver.(sandbox.TokenDeliverer)
			if err := td.DeliverToken(context.Background(), tgt, inst, "ogi_tok_"+name); err != nil {
				t.Fatalf("DeliverToken(%s): %v", name, err)
			}
			if err := looked.Driver.Stop(context.Background(), tgt, provider.StopRequest{Instance: inst, AttemptID: "op.1", FenceSeq: 1}); err != nil {
				t.Fatalf("Stop(%s): %v", name, err)
			}
			inspector := looked.Driver.(sandbox.StopStateInspector)
			stopped, known, err := inspector.IsStopped(context.Background(), tgt, inst)
			if err != nil || !known || !stopped {
				t.Fatalf("IsStopped(%s): stopped=%v known=%v err=%v", name, stopped, known, err)
			}
			if err := looked.Driver.Ensure(context.Background(), tgt, provider.EnsureRequest{
				Instance:        inst,
				AllowCreateData: false,
			}); err != nil {
				t.Fatalf("wake Ensure(%s) after Stop failed: %v", name, err)
			}
			mu.Lock()
			gotCreates, gotStarts := createCounts[inst.ID], startCounts[inst.ID]
			mu.Unlock()
			if gotCreates != 1 || gotStarts != 1 {
				t.Fatalf("%s wake after Stop must reuse existing sandbox: creates=%d starts=%d", name, gotCreates, gotStarts)
			}
			if err := looked.Driver.Delete(context.Background(), tgt, provider.DeleteRequest{Instance: inst}); err != nil {
				t.Fatalf("Delete(%s): %v", name, err)
			}
			ver := looked.Driver.(sandbox.EphemeralAbsenceVerifier)
			absent, err := ver.VerifyEphemeralAbsent(context.Background(), tgt, inst, "")
			if err != nil || !absent {
				t.Fatalf("VerifyEphemeralAbsent(%s): absent=%v err=%v", name, absent, err)
			}
		})
	}

	mu.Lock()
	spritesSeq := slices.Clone(actions["ins_sprites"])
	mu.Unlock()
	if !slices.Equal(spritesSeq, []string{"drain", "suspend"}) {
		t.Fatalf("sprites Stop sequence = %v, want [drain suspend]", spritesSeq)
	}

	modalReg, _ := registry.Lookup(domain.SandboxDriverModal)
	rl := modalReg.Driver.(sandbox.RunLimiter)
	if got := rl.MaxRunFor(sandbox.Target{}); got != 24*time.Hour {
		t.Fatalf("modal default MaxRunFor = %v, want 24h", got)
	}
	if got := rl.MaxRunFor(sandbox.Target{Options: map[string]string{domain.SandboxOptionSessionCap: "2h"}}); got != 2*time.Hour {
		t.Fatalf("modal 2h session_cap = %v, want 2h", got)
	}
	if got := rl.MaxRunFor(sandbox.Target{Options: map[string]string{domain.SandboxOptionSessionCap: "48h"}}); got != 24*time.Hour {
		t.Fatalf("modal 48h session_cap must clamp to 24h, got %v", got)
	}

	modalTgt := sandbox.Target{ID: "tgt_modal", TenantID: "tnt_1", Driver: domain.SandboxDriverModal, Hosting: domain.SandboxSaaS, Endpoint: srv.URL, APIKey: "sk-native-secret"}
	inst := provider.Instance{ID: "ins_err", TenantID: "tnt_1", TargetID: "tgt_modal"}
	badKeyTgt := modalTgt
	badKeyTgt.APIKey = "sk-bad"
	if err := modalReg.Driver.Ensure(context.Background(), badKeyTgt, provider.EnsureRequest{Instance: inst}); err == nil || strings.Contains(err.Error(), "leaked-upstream-body") {
		t.Fatalf("expected metadata-only error without upstream body, got %v", err)
	}

	mu.Lock()
	forceRedirect = true
	mu.Unlock()
	if err := modalReg.Driver.Ensure(context.Background(), modalTgt, provider.EnsureRequest{Instance: inst, AllowCreateData: true}); err == nil {
		t.Fatal("expected 302 redirect response to fail Ensure")
	}
	mu.Lock()
	forceRedirect = false
	forceEmptyID = true
	mu.Unlock()
	if err := modalReg.Driver.Ensure(context.Background(), modalTgt, provider.EnsureRequest{Instance: inst, AllowCreateData: true}); err == nil {
		t.Fatal("expected empty handle create response to fail Ensure")
	}
	mu.Lock()
	forceEmptyID = false
	mu.Unlock()

	cfReg, _ := registry.Lookup(domain.SandboxDriverCloudflare)
	if chk := cfReg.Driver.Check(context.Background(), sandbox.Target{Driver: domain.SandboxDriverCloudflare, Hosting: domain.SandboxSaaS, Endpoint: srv.URL, APIKey: "sk-native-secret"}); chk.OK() {
		t.Fatalf("cloudflare Check without required account_id must fail")
	}

	redirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/sandboxes/") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.URL.Path == "/v1/sandboxes" {
			http.Redirect(w, r, "/v1/redirected", http.StatusFound)
			return
		}
		_ = json.NewEncoder(w).Encode(sandboxWire{ID: "modal_redirected", State: "running"})
	}))
	defer redirSrv.Close()
	defaultModal := NewDriver(nativeProfiles[0], nil, nil)
	redirTgt := modalTgt
	redirTgt.Endpoint = redirSrv.URL
	if err := defaultModal.Ensure(context.Background(), redirTgt, provider.EnsureRequest{Instance: inst, AllowCreateData: true}); err == nil {
		t.Fatal("expected default nil HTTP client to reject 302->200 redirect")
	}

	prodModal := NewDriverWithPolicy(nativeProfiles[0], noRedirectClient, noRedirectClient, true, nil)
	if err := prodModal.Ensure(context.Background(), modalTgt, provider.EnsureRequest{Instance: inst}); !errors.Is(err, domain.ErrDriverStageNotProductionReady) {
		t.Fatalf("expected production Stage 1 modal rejected, got %v", err)
	}

	quarantinedModal := NewDriverWithPolicy(nativeProfiles[0], noRedirectClient, noRedirectClient, false, func(context.Context) ([]string, error) {
		return []string{domain.SandboxDriverModal}, nil
	})
	if err := quarantinedModal.Ensure(context.Background(), modalTgt, provider.EnsureRequest{Instance: inst}); !errors.Is(err, domain.ErrDriverQuarantined) {
		t.Fatalf("expected quarantined modal Ensure rejected, got %v", err)
	}
	if chk := quarantinedModal.Check(context.Background(), modalTgt); chk.OK() || !strings.Contains(chk.Error, "DRIVER_QUARANTINED") {
		t.Fatalf("expected quarantined modal Check rejected, got %+v", chk)
	}
	if err := quarantinedModal.Stop(context.Background(), modalTgt, provider.StopRequest{Instance: inst}); err != nil {
		t.Fatalf("Stop must remain allowed for quarantined native driver teardown, got %v", err)
	}
	if err := quarantinedModal.Delete(context.Background(), modalTgt, provider.DeleteRequest{Instance: inst}); err != nil {
		t.Fatalf("Delete must remain allowed for quarantined native driver teardown, got %v", err)
	}

	errModal := NewDriverWithPolicy(nativeProfiles[0], noRedirectClient, noRedirectClient, false, func(context.Context) ([]string, error) {
		return nil, errors.New("policy db unavailable")
	})
	if err := errModal.Ensure(context.Background(), modalTgt, provider.EnsureRequest{Instance: inst}); err == nil {
		t.Fatal("expected Ensure to fail closed when quarantine lookup fails")
	}
}

func TestNativeSandboxDelete202AbsenceHandleVerifyIsStoppedAndSecretHygiene(t *testing.T) {
	t.Parallel()

	var (
		mu             sync.Mutex
		state          = "running"
		exists         = true
		respID         = "modal_h1"
		deleteStatus   = http.StatusAccepted
		authHeaders    []string
		forceBadJSON   bool
		forceTokenFail bool
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		authHeaders = append(authHeaders, r.Header.Get("Authorization"))
		switch {
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/sandboxes/modal_h1":
			if deleteStatus == http.StatusAccepted {
				if state != "deleted" {
					state = "deleting"
				}
			} else {
				exists = false
			}
			w.WriteHeader(deleteStatus)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/bootstrap-token"):
			if forceTokenFail {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte("echoed ogi_bootstrap_secret_999"))
				return
			}
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/sandboxes/"):
			if forceBadJSON {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte("{bad-json-sk-native-secret"))
				return
			}
			if !exists {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(sandboxWire{ID: respID, State: state})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	prof, _ := LookupProfile(domain.SandboxDriverModal)
	drv := NewDriver(prof, srv.Client(), srv.Client())
	tgt := sandbox.Target{
		ID:       "tgt_modal_reg",
		TenantID: "tnt_1",
		Driver:   domain.SandboxDriverModal,
		Hosting:  domain.SandboxSaaS,
		Endpoint: srv.URL,
		APIKey:   "sk-native-secret",
	}
	inst := provider.Instance{ID: "ins_modal_reg", TenantID: "tnt_1", TargetID: tgt.ID}

	if err := drv.Delete(context.Background(), tgt, provider.DeleteRequest{
		Instance:       inst,
		ProviderHandle: "modal_h1",
	}); err == nil || !strings.Contains(err.Error(), "modal_h1") {
		t.Fatalf("handle-based Delete with 202 while still deleting must fail referencing handle, got %v", err)
	}

	mu.Lock()
	state = "deleted"
	mu.Unlock()
	if err := drv.Delete(context.Background(), tgt, provider.DeleteRequest{
		Instance:       inst,
		ProviderHandle: "modal_h1",
	}); err != nil {
		t.Fatalf("handle-based Delete with 202 when state is deleted must succeed, got %v", err)
	}

	ver := drv.(sandbox.EphemeralAbsenceVerifier)
	for _, tc := range []struct {
		name string
		id   string
	}{
		{"mismatched id", "modal_other"},
		{"empty id", ""},
	} {
		t.Run("VerifyEphemeralAbsent/"+tc.name, func(t *testing.T) {
			mu.Lock()
			exists = true
			respID = tc.id
			state = "deleted"
			mu.Unlock()
			absent, err := ver.VerifyEphemeralAbsent(context.Background(), tgt, inst, "modal_h1")
			if err == nil || absent {
				t.Fatalf("VerifyEphemeralAbsent(%s) = (%v, %v), want (false, mismatch error)", tc.name, absent, err)
			}
		})
	}

	insp := drv.(sandbox.StopStateInspector)
	mu.Lock()
	exists = true
	respID = "modal_h1"
	mu.Unlock()
	for _, st := range []string{"stopped", "paused", "suspended", "terminated", "exited", "deleted", "destroyed"} {
		mu.Lock()
		state = st
		mu.Unlock()
		stopped, known, err := insp.IsStopped(context.Background(), tgt, inst)
		if err != nil || !stopped || !known {
			t.Fatalf("IsStopped(%q) = (%v, %v, %v), want (true, true, nil)", st, stopped, known, err)
		}
	}

	noKeyTgt := tgt
	noKeyTgt.APIKey = ""
	mu.Lock()
	authHeaders = nil
	mu.Unlock()
	if _, _, err := insp.IsStopped(context.Background(), noKeyTgt, inst); err != nil {
		t.Fatalf("IsStopped with empty APIKey: %v", err)
	}
	mu.Lock()
	gotAuth := slices.Clone(authHeaders)
	mu.Unlock()
	if len(gotAuth) != 1 || gotAuth[0] != "" {
		t.Fatalf("empty APIKey must omit Authorization header, got %q", gotAuth)
	}

	mu.Lock()
	forceTokenFail = true
	mu.Unlock()
	td := drv.(sandbox.TokenDeliverer)
	const secretTok = "ogi_bootstrap_secret_999"
	if err := td.DeliverToken(context.Background(), tgt, inst, secretTok); err == nil || strings.Contains(err.Error(), secretTok) || strings.Contains(err.Error(), tgt.APIKey) {
		t.Fatalf("DeliverToken error must redact secrets and omit body, got %v", err)
	}

	mu.Lock()
	forceTokenFail = false
	forceBadJSON = true
	mu.Unlock()
	if _, _, err := insp.IsStopped(context.Background(), tgt, inst); err == nil || strings.Contains(err.Error(), tgt.APIKey) {
		t.Fatalf("invalid JSON error must redact APIKey, got %v", err)
	}
}
