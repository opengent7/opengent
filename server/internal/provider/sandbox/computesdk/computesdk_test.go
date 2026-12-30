package computesdk

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/restclient"
)

type sandboxResponse = restclient.Resource

func TestComputeSDKRegistryAndLifecycle(t *testing.T) {
	var (
		mu              sync.Mutex
		sandboxes       = map[string]string{}
		lastPayload     createSandboxRequest
		deliveredTokens = map[string]string{}
		createCount     int
		startCount      int
		forceRedirect   bool
		forceEmptyID    bool
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sk-computesdk-secret" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte("unauthorized key sk-computesdk-secret echoed-body-secret"))
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if forceRedirect {
			w.Header().Set("Location", "/redirected")
			w.WriteHeader(http.StatusFound)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/health":
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/sandboxes":
			if err := json.NewDecoder(r.Body).Decode(&lastPayload); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			createCount++
			if forceEmptyID {
				_ = json.NewEncoder(w).Encode(sandboxResponse{ID: "", State: "running"})
				return
			}
			sandboxes[lastPayload.Name] = "running"
			_ = json.NewEncoder(w).Encode(sandboxResponse{ID: "csdk_" + lastPayload.Name, State: "running"})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/start"):
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/sandboxes/"), "/start")
			if _, ok := sandboxes[id]; !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			startCount++
			sandboxes[id] = "running"
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/bootstrap-token"):
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/sandboxes/"), "/bootstrap-token")
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			deliveredTokens[id] = body["content"]
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/stop"):
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/sandboxes/"), "/stop")
			sandboxes[id] = "stopped"
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/sandboxes/"):
			id := strings.TrimPrefix(r.URL.Path, "/v1/sandboxes/")
			st, ok := sandboxes[id]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(sandboxResponse{ID: id, State: st})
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
	reg := Registration(noRedirectClient, false, nil)
	if _, err := sandbox.NewRegistry([]sandbox.Registration{reg}); err != nil {
		t.Fatalf("NewRegistry(computesdk): %v", err)
	}

	drv := reg.Driver.(*Driver)
	if _, ok := any(drv).(sandbox.EnsureTokenDriver); ok {
		t.Fatal("computesdk must not implement EnsureTokenDriver that places bootstrap tokens into env")
	}

	tgt := sandbox.Target{
		ID:           "tgt_1",
		TenantID:     "tnt_1",
		Driver:       domain.SandboxDriverComputeSDK,
		Hosting:      domain.SandboxSaaS,
		Endpoint:     srv.URL,
		APIKey:       "sk-computesdk-secret",
		ExtraOptions: map[string]string{OptionSubProvider: "beam"},
	}
	if chk := drv.Check(context.Background(), tgt); !chk.OK() {
		t.Fatalf("Check failed: %+v", chk)
	}

	var gotHandle string
	inst := provider.Instance{ID: "ins_1", TenantID: "tnt_1", TargetID: "tgt_1"}
	if err := drv.Ensure(context.Background(), tgt, provider.EnsureRequest{
		Instance:              inst,
		AllowCreateData:       false,
		InPlaceIdentityRepair: true,
	}); !errors.Is(err, ErrSandboxMissing) {
		t.Fatalf("expected ErrSandboxMissing when AllowCreateData=false on missing sandbox, got %v", err)
	}
	err := drv.Ensure(context.Background(), tgt, provider.EnsureRequest{
		Instance:        inst,
		Image:           "ghcr.io/opengent/rt:v1",
		AllowCreateData: true,
		Env:             map[string]string{sandbox.TokenEnv: "ogi_tok_must_be_stripped", "FOO": "bar"},
		OnCreatedHandle: func(h string) { gotHandle = h },
	})
	if err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	if err := drv.Ensure(context.Background(), tgt, provider.EnsureRequest{
		Instance:        inst,
		AllowCreateData: false,
	}); err != nil {
		t.Fatalf("idempotent Ensure on running sandbox failed: %v", err)
	}
	mu.Lock()
	createsAfterIdempotent := createCount
	mu.Unlock()
	if createsAfterIdempotent != 1 {
		t.Fatalf("idempotent Ensure created duplicate sandbox: createCount=%d", createsAfterIdempotent)
	}
	if gotHandle != "csdk_ins_1" {
		t.Fatalf("handle = %q, want csdk_ins_1", gotHandle)
	}
	if len(lastPayload.Only) != 1 || lastPayload.Only[0] != "beam" || lastPayload.BYOK != "off" {
		t.Fatalf("expected locked only=[beam] byok=off, got %+v", lastPayload)
	}
	if _, leaked := lastPayload.Env[sandbox.TokenEnv]; leaked {
		t.Fatalf("bootstrap token must never be sent in Ensure env")
	}
	if err := drv.DeliverToken(context.Background(), tgt, inst, "ogi_tok_123"); err != nil {
		t.Fatalf("DeliverToken: %v", err)
	}
	if deliveredTokens["ins_1"] != "ogi_tok_123" {
		t.Fatalf("delivered token = %q, want ogi_tok_123", deliveredTokens["ins_1"])
	}

	stopped, known, err := drv.IsStopped(context.Background(), tgt, inst)
	if err != nil || !known || stopped {
		t.Fatalf("IsStopped before Stop: stopped=%v known=%v err=%v", stopped, known, err)
	}
	if err := drv.Stop(context.Background(), tgt, provider.StopRequest{Instance: inst, AttemptID: "op.1", FenceSeq: 1}); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	stopped, known, err = drv.IsStopped(context.Background(), tgt, inst)
	if err != nil || !known || !stopped {
		t.Fatalf("IsStopped after Stop: stopped=%v known=%v err=%v", stopped, known, err)
	}
	if err := drv.Ensure(context.Background(), tgt, provider.EnsureRequest{
		Instance:        inst,
		AllowCreateData: false,
	}); err != nil {
		t.Fatalf("wake Ensure after Stop with AllowCreateData=false failed: %v", err)
	}
	mu.Lock()
	gotStarts, gotCreates := startCount, createCount
	mu.Unlock()
	if gotStarts != 1 || gotCreates != 1 {
		t.Fatalf("wake after Stop must call /start without recreating: starts=%d creates=%d", gotStarts, gotCreates)
	}
	if err := drv.Delete(context.Background(), tgt, provider.DeleteRequest{Instance: inst}); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	absent, err := drv.VerifyEphemeralAbsent(context.Background(), tgt, inst, "")
	if err != nil || !absent {
		t.Fatalf("VerifyEphemeralAbsent: absent=%v err=%v", absent, err)
	}

	prodDrv := &Driver{HTTP: noRedirectClient, Production: true}
	stage3SubTgt := tgt
	stage3SubTgt.ExtraOptions = map[string]string{OptionSubProvider: "e2b"}
	if err := prodDrv.Ensure(context.Background(), stage3SubTgt, provider.EnsureRequest{Instance: inst}); !errors.Is(err, domain.ErrDriverStageNotProductionReady) {
		t.Fatalf("production mode must reject Stage 1 computesdk parent even for Stage 3 sub-provider, got %v", err)
	}

	troubledTgt := tgt
	troubledTgt.ExtraOptions = map[string]string{OptionSubProvider: "blaxel"}
	if err := drv.Ensure(context.Background(), troubledTgt, provider.EnsureRequest{Instance: inst}); !errors.Is(err, domain.ErrComputeSDKSubProviderTroubled) {
		t.Fatalf("expected troubled sub-provider rejection, got %v", err)
	}

	badKeyTgt := tgt
	badKeyTgt.APIKey = "sk-wrong-secret"
	err = drv.Ensure(context.Background(), badKeyTgt, provider.EnsureRequest{Instance: inst})
	if err == nil || strings.Contains(err.Error(), "sk-wrong-secret") || strings.Contains(err.Error(), "echoed-body-secret") {
		t.Fatalf("expected metadata-only redacted auth error, got %v", err)
	}

	mu.Lock()
	forceRedirect = true
	mu.Unlock()
	if err := drv.Ensure(context.Background(), tgt, provider.EnsureRequest{Instance: inst, AllowCreateData: true}); err == nil {
		t.Fatal("expected 302 redirect response to fail Ensure")
	}
	mu.Lock()
	forceRedirect = false
	forceEmptyID = true
	mu.Unlock()
	if err := drv.Ensure(context.Background(), tgt, provider.EnsureRequest{Instance: inst, AllowCreateData: true}); err == nil {
		t.Fatal("expected empty handle create response to fail Ensure")
	}
	mu.Lock()
	forceEmptyID = false
	mu.Unlock()

	quarantinedDrv := &Driver{
		HTTP: noRedirectClient,
		Quarantine: func(context.Context) ([]string, error) {
			return []string{"beam"}, nil
		},
	}
	if err := quarantinedDrv.Ensure(context.Background(), tgt, provider.EnsureRequest{Instance: inst}); !errors.Is(err, domain.ErrDriverQuarantined) {
		t.Fatalf("expected quarantined sub-provider to block Ensure, got %v", err)
	}
	if chk := quarantinedDrv.Check(context.Background(), tgt); chk.OK() || !strings.Contains(chk.Error, "DRIVER_QUARANTINED") {
		t.Fatalf("expected quarantined sub-provider to block Check, got %+v", chk)
	}
	if err := quarantinedDrv.Stop(context.Background(), tgt, provider.StopRequest{Instance: inst}); err != nil {
		t.Fatalf("Stop must remain allowed for teardown of quarantined sub-provider, got %v", err)
	}
	if err := quarantinedDrv.Delete(context.Background(), tgt, provider.DeleteRequest{Instance: inst}); err != nil {
		t.Fatalf("Delete must remain allowed for teardown of quarantined sub-provider, got %v", err)
	}

	errDrv := &Driver{
		HTTP: noRedirectClient,
		Quarantine: func(context.Context) ([]string, error) {
			return nil, errors.New("db unavailable")
		},
	}
	if err := errDrv.Ensure(context.Background(), tgt, provider.EnsureRequest{Instance: inst}); err == nil {
		t.Fatal("expected Ensure to fail closed when quarantine lookup fails")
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
		_ = json.NewEncoder(w).Encode(sandboxResponse{ID: "csdk_redirected", State: "running"})
	}))
	defer redirSrv.Close()
	defaultClientDrv := &Driver{}
	redirTgt := tgt
	redirTgt.Endpoint = redirSrv.URL
	if err := defaultClientDrv.Ensure(context.Background(), redirTgt, provider.EnsureRequest{Instance: inst, AllowCreateData: true}); err == nil {
		t.Fatal("expected default nil HTTP client to reject 302->200 redirect")
	}
}

func TestComputeSDKDelete202AbsenceHandleVerifyIsStoppedAndSecretHygiene(t *testing.T) {
	t.Parallel()

	var (
		mu             sync.Mutex
		state          = "running"
		exists         = true
		respID         = "csdk_h1"
		authHeaders    []string
		hasAuthHeaders []bool
		forceBadJSON   bool
		forceTokenFail bool
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		_, hasAuth := r.Header["Authorization"]
		hasAuthHeaders = append(hasAuthHeaders, hasAuth)
		authHeaders = append(authHeaders, r.Header.Get("Authorization"))
		switch {
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/sandboxes/csdk_h1":
			if state != "deleted" {
				state = "deleting"
			}
			w.WriteHeader(http.StatusAccepted)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/bootstrap-token"):
			if forceTokenFail {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte("echoed ogi_csdk_secret_999"))
				return
			}
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/sandboxes/"):
			if forceBadJSON {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte("{bad-json-sk-computesdk-secret"))
				return
			}
			if !exists {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(sandboxResponse{ID: respID, State: state})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	drv := &Driver{HTTP: srv.Client()}
	tgt := sandbox.Target{
		ID:           "tgt_csdk_reg",
		TenantID:     "tnt_1",
		Driver:       domain.SandboxDriverComputeSDK,
		Hosting:      domain.SandboxSaaS,
		Endpoint:     srv.URL,
		APIKey:       "sk-computesdk-secret",
		ExtraOptions: map[string]string{OptionSubProvider: "beam"},
	}
	inst := provider.Instance{ID: "ins_csdk_reg", TenantID: "tnt_1", TargetID: tgt.ID}

	if err := drv.Delete(context.Background(), tgt, provider.DeleteRequest{
		Instance:       inst,
		ProviderHandle: "csdk_h1",
	}); err == nil || !strings.Contains(err.Error(), "csdk_h1") {
		t.Fatalf("handle-based Delete with 202 while still deleting must fail referencing handle, got %v", err)
	}

	mu.Lock()
	state = "deleted"
	mu.Unlock()
	if err := drv.Delete(context.Background(), tgt, provider.DeleteRequest{
		Instance:       inst,
		ProviderHandle: "csdk_h1",
	}); err != nil {
		t.Fatalf("handle-based Delete with 202 when state is deleted must succeed, got %v", err)
	}

	for _, tc := range []struct {
		name string
		id   string
	}{
		{"mismatched id", "csdk_other"},
		{"empty id", ""},
	} {
		t.Run("VerifyEphemeralAbsent/"+tc.name, func(t *testing.T) {
			mu.Lock()
			exists = true
			respID = tc.id
			state = "deleted"
			mu.Unlock()
			absent, err := drv.VerifyEphemeralAbsent(context.Background(), tgt, inst, "csdk_h1")
			if err == nil || absent {
				t.Fatalf("VerifyEphemeralAbsent(%s) = (%v, %v), want (false, mismatch error)", tc.name, absent, err)
			}
		})
	}

	mu.Lock()
	exists = true
	respID = "csdk_h1"
	mu.Unlock()
	for _, st := range []string{"stopped", "paused", "suspended", "terminated", "exited", "deleted", "destroyed"} {
		mu.Lock()
		state = st
		mu.Unlock()
		stopped, known, err := drv.IsStopped(context.Background(), tgt, inst)
		if err != nil || !stopped || !known {
			t.Fatalf("IsStopped(%q) = (%v, %v, %v), want (true, true, nil)", st, stopped, known, err)
		}
	}

	noKeyTgt := tgt
	noKeyTgt.APIKey = ""
	mu.Lock()
	authHeaders = nil
	hasAuthHeaders = nil
	mu.Unlock()
	if _, _, err := drv.IsStopped(context.Background(), noKeyTgt, inst); err != nil {
		t.Fatalf("IsStopped with empty APIKey: %v", err)
	}
	mu.Lock()
	gotHasAuth := append([]bool(nil), hasAuthHeaders...)
	gotAuth := append([]string(nil), authHeaders...)
	mu.Unlock()
	if len(gotHasAuth) != 1 || gotHasAuth[0] || gotAuth[0] != "" {
		t.Fatalf("empty APIKey must not send Authorization header, got present=%v val=%q", gotHasAuth, gotAuth)
	}

	mu.Lock()
	forceTokenFail = true
	mu.Unlock()
	const secretTok = "ogi_csdk_secret_999"
	if err := drv.DeliverToken(context.Background(), tgt, inst, secretTok); err == nil || strings.Contains(err.Error(), secretTok) || strings.Contains(err.Error(), tgt.APIKey) {
		t.Fatalf("DeliverToken error must redact secrets and omit body, got %v", err)
	}

	mu.Lock()
	forceTokenFail = false
	forceBadJSON = true
	mu.Unlock()
	if _, _, err := drv.IsStopped(context.Background(), tgt, inst); err == nil || strings.Contains(err.Error(), tgt.APIKey) {
		t.Fatalf("invalid JSON error must redact APIKey, got %v", err)
	}
}
