package egressapp

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/egress"
)

func TestEgressKubernetesServiceIPAndWatchPolicy(t *testing.T) {
	tokFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokFile, []byte("sa-tok-123\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	watchHit := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer sa-tok-123" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch {
		case r.URL.Path == "/api/v1/namespaces/opengent-system/services/opengent-egress":
			_, _ = w.Write([]byte(`{"spec":{"clusterIP":"10.96.0.42"}}`))
		case r.URL.Path == "/api/v1/namespaces/opengent-system/configmaps" && r.URL.Query().Get("watch") == "true":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			policyJSON, _ := json.Marshal(egress.PolicyFile{
				Instances: []egress.Client{{IP: netip.MustParseAddr("10.0.0.2"), InstanceID: "ins_1", Policy: "p1"}},
				Policies:  map[string]egress.Policy{"p1": {Rules: []egress.Rule{{Domain: "api.github.com", Action: egress.ActionAllow}}}},
			})
			ev, _ := json.Marshal(map[string]any{
				"type": "MODIFIED",
				"object": map[string]any{
					"metadata": map[string]string{"name": "opengent-egress-policy", "resourceVersion": "2"},
					"data":     map[string]string{EgressPolicyKey: string(policyJSON)},
				},
			})
			_, _ = w.Write(append(ev, '\n'))
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			select {
			case watchHit <- struct{}{}:
			default:
			}
			<-r.Context().Done()
		case r.URL.Path == "/api/v1/namespaces/opengent-system/configmaps":
			policyJSON, _ := json.Marshal(egress.PolicyFile{
				Instances: []egress.Client{{IP: netip.MustParseAddr("10.0.0.1"), InstanceID: "ins_0", Policy: "p0"}},
				Policies:  map[string]egress.Policy{"p0": {Rules: []egress.Rule{{Domain: "example.com", Action: egress.ActionAllow}}}},
			})
			list, _ := json.Marshal(map[string]any{
				"metadata": map[string]string{"resourceVersion": "1"},
				"items": []map[string]any{{
					"metadata": map[string]string{"name": "opengent-egress-policy", "resourceVersion": "1"},
					"data":     map[string]string{EgressPolicyKey: string(policyJSON)},
				}},
			})
			_, _ = w.Write(list)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	k := &egressKubernetes{baseURL: srv.URL, tokenFile: tokFile, client: srv.Client()}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	ip, err := k.serviceIP(t.Context(), "opengent-system/opengent-egress", logger)
	if err != nil {
		t.Fatalf("serviceIP: %v", err)
	}
	if ip != netip.MustParseAddr("10.96.0.42") {
		t.Fatalf("ip = %s, want 10.96.0.42", ip)
	}

	tables := &egress.Tables{}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- k.watchPolicy(ctx, "opengent-system/opengent-egress-policy", tables, logger)
	}()

	select {
	case <-watchHit:
	case <-time.After(3 * time.Second):
		t.Fatal("watch was not reached")
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if tbl := tables.Current(); tbl != nil {
			if _, _, ok := tbl.Lookup(netip.MustParseAddr("10.0.0.2")); ok {
				break
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	tbl := tables.Current()
	if tbl == nil {
		t.Fatal("policy table not loaded")
	}
	if _, _, ok := tbl.Lookup(netip.MustParseAddr("10.0.0.2")); !ok {
		t.Fatal("expected watch MODIFIED policy update to apply")
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("watchPolicy exited with error: %v", err)
	}
}
