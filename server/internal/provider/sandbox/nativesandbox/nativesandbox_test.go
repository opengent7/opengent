package nativesandbox

import (
	"context"
	"encoding/json"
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
)

func TestAllElevenNativeSandboxDriversRegistryAndLifecycle(t *testing.T) {
	var (
		mu        sync.Mutex
		sandboxes = map[string]string{}
		actions   = map[string][]string{}
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sk-native-secret" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte("invalid key sk-native-secret"))
			return
		}
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/health":
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/sandboxes":
			var req ensurePayload
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			sandboxes[req.Name] = "running"
			_ = json.NewEncoder(w).Encode(sandboxWire{ID: req.Driver + "_" + req.Name, State: "running"})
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

	regs := Registrations(srv.Client(), srv.Client())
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
			if chk := looked.Driver.Check(context.Background(), tgt); !chk.OK() {
				t.Fatalf("Check(%s): %+v", name, chk)
			}
			inst := provider.Instance{ID: "ins_" + name, TenantID: "tnt_1", TargetID: tgt.ID}
			var gotHandle string
			etd := looked.Driver.(sandbox.EnsureTokenDriver)
			if err := etd.EnsureWithToken(context.Background(), tgt, provider.EnsureRequest{
				Instance:        inst,
				Image:           "ghcr.io/opengent/rt:v1",
				OnCreatedHandle: func(h string) { gotHandle = h },
			}, "ogi_tok"); err != nil {
				t.Fatalf("EnsureWithToken(%s): %v", name, err)
			}
			if gotHandle != name+"_ins_"+name {
				t.Fatalf("handle = %q, want %s_ins_%s", gotHandle, name, name)
			}
			if err := looked.Driver.Stop(context.Background(), tgt, provider.StopRequest{Instance: inst, AttemptID: "op.1", FenceSeq: 1}); err != nil {
				t.Fatalf("Stop(%s): %v", name, err)
			}
			inspector := looked.Driver.(sandbox.StopStateInspector)
			stopped, known, err := inspector.IsStopped(context.Background(), tgt, inst)
			if err != nil || !known || !stopped {
				t.Fatalf("IsStopped(%s): stopped=%v known=%v err=%v", name, stopped, known, err)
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

	cfReg, _ := registry.Lookup(domain.SandboxDriverCloudflare)
	if chk := cfReg.Driver.Check(context.Background(), sandbox.Target{Driver: domain.SandboxDriverCloudflare, Hosting: domain.SandboxSaaS, Endpoint: srv.URL, APIKey: "sk-native-secret"}); chk.OK() {
		t.Fatalf("cloudflare Check without required account_id must fail")
	}
}
