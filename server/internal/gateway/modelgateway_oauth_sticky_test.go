package gateway

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway/magpieplugin"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pki"
)

func TestConnectionTestClientOAuthStickyMultiReplica(t *testing.T) {
	ca, _, _, err := pki.GenerateCA("opengent-test-ca", clock.Real{})
	if err != nil {
		t.Fatalf("GenerateCA: %v", err)
	}
	gwCert, err := ca.IssueServer([]string{"gateway.internal"}, time.Hour)
	if err != nil {
		t.Fatalf("IssueServer: %v", err)
	}
	cpCert, err := ca.IssuePlatformClient(ControlPlaneComponent, time.Hour)
	if err != nil {
		t.Fatalf("IssuePlatformClient: %v", err)
	}

	var replicaAFinishHits, replicaBFinishHits atomic.Int32
	newReplica := func(instanceID string, hasSession bool, finishHits *atomic.Int32) *httptest.Server {
		srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case ProviderPluginOAuthStartPath:
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(magpieplugin.OAuthStartResult{
					OK:                true,
					SessionID:         "raw_sess_from_" + instanceID,
					GatewayInstanceID: instanceID,
					URL:               "https://auth.example.com/start",
				})
			case ProviderPluginOAuthFinishPath:
				finishHits.Add(1)
				var req ProviderPluginOAuthFinishRequest
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					http.Error(w, "bad request", http.StatusBadRequest)
					return
				}
				if req.ExpectedGatewayInstanceID != "" && req.ExpectedGatewayInstanceID != instanceID {
					http.Error(w, gatewayInstanceConflictBody, http.StatusConflict)
					return
				}
				if !hasSession {
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(magpieplugin.AuthCallbackResult{OK: false, Error: "session not found"})
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(magpieplugin.AuthCallbackResult{
					OK:        true,
					Auth:      json.RawMessage(`{"type":"oauth","access":"tok_123"}`),
					AccountID: "acct_owner_" + instanceID,
				})
			default:
				http.NotFound(w, r)
			}
		}))
		srv.TLS = &tls.Config{
			MinVersion:   tls.VersionTLS13,
			Certificates: []tls.Certificate{gwCert},
			ClientAuth:   tls.RequireAndVerifyClientCert,
			ClientCAs:    ca.Pool(),
		}
		srv.StartTLS()
		t.Cleanup(srv.Close)
		return srv
	}

	replicaA := newReplica("mgwinst_replica_a", true, &replicaAFinishHits)
	replicaB := newReplica("mgwinst_replica_b", false, &replicaBFinishHits)
	addrA := replicaA.Listener.Addr().String()
	addrB := replicaB.Listener.Addr().String()

	// 1. Same control-plane replica fast path: Start on A caches A, Finish hits A directly.
	client1 := NewConnectionTestClient(addrA, "gateway.internal", cpCert, ca)
	client1.resolvePeersFn = func(context.Context) []string { return []string{addrB, addrA} }

	startRes, err := client1.StartProviderPluginOAuth(context.Background(), ProviderPluginOAuthStartRequest{
		TenantID: "ten_1", Spec: "test-plugin",
	})
	if err != nil || !startRes.OK || startRes.GatewayInstanceID != "mgwinst_replica_a" {
		t.Fatalf("StartOAuth failed: res=%+v err=%v", startRes, err)
	}
	finRes, err := client1.FinishProviderPluginOAuth(context.Background(), ProviderPluginOAuthFinishRequest{
		TenantID:                  "ten_1",
		Spec:                      "test-plugin",
		SessionID:                 startRes.SessionID,
		ExpectedGatewayInstanceID: startRes.GatewayInstanceID,
	})
	if err != nil || !finRes.OK || finRes.AccountID != "acct_owner_mgwinst_replica_a" {
		t.Fatalf("FinishOAuth cached path failed: res=%+v err=%v", finRes, err)
	}
	if replicaAFinishHits.Load() != 1 || replicaBFinishHits.Load() != 0 {
		t.Fatalf("expected 1 hit on A and 0 on B, got A=%d B=%d", replicaAFinishHits.Load(), replicaBFinishHits.Load())
	}

	// 2. Cold control-plane replica (no cache): DNS returns [B, A]; B fails fast with 409, client fails over to A.
	client2 := NewConnectionTestClient(addrB, "gateway.internal", cpCert, ca)
	client2.resolvePeersFn = func(context.Context) []string { return []string{addrB, addrA} }
	finRes2, err := client2.FinishProviderPluginOAuth(context.Background(), ProviderPluginOAuthFinishRequest{
		TenantID:                  "ten_1",
		Spec:                      "test-plugin",
		SessionID:                 startRes.SessionID,
		ExpectedGatewayInstanceID: "mgwinst_replica_a",
	})
	if err != nil || !finRes2.OK || finRes2.AccountID != "acct_owner_mgwinst_replica_a" {
		t.Fatalf("FinishOAuth cold failover failed: res=%+v err=%v", finRes2, err)
	}
	if replicaBFinishHits.Load() != 1 || replicaAFinishHits.Load() != 2 {
		t.Fatalf("expected B=1 (409) and A=2, got A=%d B=%d", replicaAFinishHits.Load(), replicaBFinishHits.Load())
	}

	// 3. Unknown replica returns ErrGatewayInstanceConflict across all peers.
	_, err = client2.FinishProviderPluginOAuth(context.Background(), ProviderPluginOAuthFinishRequest{
		TenantID:                  "ten_1",
		Spec:                      "test-plugin",
		SessionID:                 "raw_gone",
		ExpectedGatewayInstanceID: "mgwinst_gone",
	})
	if !errors.Is(err, ErrGatewayInstanceConflict) {
		t.Fatalf("expected ErrGatewayInstanceConflict, got %v", err)
	}
}
