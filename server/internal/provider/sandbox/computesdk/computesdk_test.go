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
)

func TestComputeSDKRegistryAndLifecycle(t *testing.T) {
	var (
		mu          sync.Mutex
		sandboxes   = map[string]string{}
		lastPayload createSandboxRequest
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sk-computesdk-secret" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte("unauthorized key sk-computesdk-secret"))
			return
		}
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/health":
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/sandboxes":
			if err := json.NewDecoder(r.Body).Decode(&lastPayload); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			sandboxes[lastPayload.Name] = "running"
			_ = json.NewEncoder(w).Encode(sandboxResponse{ID: "csdk_" + lastPayload.Name, State: "running"})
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

	reg := Registration(srv.Client(), false, nil)
	if _, err := sandbox.NewRegistry([]sandbox.Registration{reg}); err != nil {
		t.Fatalf("NewRegistry(computesdk): %v", err)
	}

	drv := reg.Driver.(*Driver)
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
	err := drv.EnsureWithToken(context.Background(), tgt, provider.EnsureRequest{
		Instance:        inst,
		Image:           "ghcr.io/opengent/rt:v1",
		OnCreatedHandle: func(h string) { gotHandle = h },
	}, "ogi_tok_123")
	if err != nil {
		t.Fatalf("EnsureWithToken: %v", err)
	}
	if gotHandle != "csdk_ins_1" {
		t.Fatalf("handle = %q, want csdk_ins_1", gotHandle)
	}
	if len(lastPayload.Only) != 1 || lastPayload.Only[0] != "beam" || lastPayload.BYOK != "off" {
		t.Fatalf("expected locked only=[beam] byok=off, got %+v", lastPayload)
	}
	if lastPayload.Env[sandbox.TokenEnv] != "ogi_tok_123" {
		t.Fatalf("token not injected into env")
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
	if err := drv.Delete(context.Background(), tgt, provider.DeleteRequest{Instance: inst}); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	absent, err := drv.VerifyEphemeralAbsent(context.Background(), tgt, inst, "")
	if err != nil || !absent {
		t.Fatalf("VerifyEphemeralAbsent: absent=%v err=%v", absent, err)
	}

	troubledTgt := tgt
	troubledTgt.ExtraOptions = map[string]string{OptionSubProvider: "blaxel"}
	if err := drv.Ensure(context.Background(), troubledTgt, provider.EnsureRequest{Instance: inst}); !errors.Is(err, domain.ErrComputeSDKSubProviderTroubled) {
		t.Fatalf("expected troubled sub-provider rejection, got %v", err)
	}

	badKeyTgt := tgt
	badKeyTgt.APIKey = "sk-wrong-secret"
	if err := drv.Ensure(context.Background(), badKeyTgt, provider.EnsureRequest{Instance: inst}); err == nil || strings.Contains(err.Error(), "sk-wrong-secret") {
		t.Fatalf("expected redacted auth error, got %v", err)
	}

	quarantinedDrv := &Driver{
		HTTP: srv.Client(),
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
		HTTP: srv.Client(),
		Quarantine: func(context.Context) ([]string, error) {
			return nil, errors.New("db unavailable")
		},
	}
	if err := errDrv.Ensure(context.Background(), tgt, provider.EnsureRequest{Instance: inst}); err == nil {
		t.Fatal("expected Ensure to fail closed when quarantine lookup fails")
	}
}
