package sandbox_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/computesdk"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/cubesandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/daytona"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/e2b"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/e2bwire"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/nativesandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/opensandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/space"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/vercel"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/vercel/verceltest"
)

type unsupportedHandleDriver struct{}

func (unsupportedHandleDriver) Capabilities() provider.Capabilities {
	return provider.Capabilities{
		Persistence: provider.PersistencePause,
		Hibernate:   provider.HibernatePause,
		Access:      provider.AccessInstanceTunnel,
		Egress:      provider.EgressTunnel,
		Hosting:     provider.HostingSelfHosted,
	}
}

func (unsupportedHandleDriver) Check(context.Context, sandbox.Target) provider.SandboxCheck {
	return provider.SandboxCheck{Reachable: true, Authorized: true}
}

func (unsupportedHandleDriver) Ensure(context.Context, sandbox.Target, provider.EnsureRequest) error {
	return nil
}

func (unsupportedHandleDriver) Stop(context.Context, sandbox.Target, provider.StopRequest) error {
	return nil
}

func (unsupportedHandleDriver) Delete(context.Context, sandbox.Target, provider.DeleteRequest) error {
	return nil
}

func TestRouterMigrationHandleGateAndTargetBinding(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	var createHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/sandboxes":
			createHits.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]string{"id": "modal_new", "state": "running"})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sandboxes/sbx_A":
			_ = json.NewEncoder(w).Encode(map[string]string{"id": "sbx_A", "state": "running"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	modalProfile, ok := nativesandbox.LookupProfile(domain.SandboxDriverModal)
	if !ok {
		t.Fatal("missing modal profile")
	}
	r := &sandbox.Router{
		Drivers: map[string]sandbox.Driver{
			"legacy_no_handles":       unsupportedHandleDriver{},
			domain.SandboxDriverModal: nativesandbox.NewDriver(modalProfile, srv.Client(), srv.Client()),
		},
		Lookup: func(_ context.Context, tenantID, targetID string) (sandbox.Target, error) {
			if targetID == "tgt_legacy" {
				return sandbox.Target{ID: targetID, TenantID: tenantID, Driver: "legacy_no_handles"}, nil
			}
			return sandbox.Target{
				ID:                    targetID,
				TenantID:              tenantID,
				Driver:                domain.SandboxDriverModal,
				Hosting:               domain.SandboxSaaS,
				Endpoint:              srv.URL,
				APIKey:                "sk-test",
				ConfigurationRevision: 7,
				CredentialVersionID:   "cred_v7",
			}, nil
		},
	}

	if r.DriverSupportsMigrationHandles("legacy_no_handles") {
		t.Fatal("unsupported driver must return false for DriverSupportsMigrationHandles")
	}
	ok, err := r.SupportsMigrationHandles(ctx, "tnt_1", "tgt_legacy")
	if err != nil || ok {
		t.Fatalf("SupportsMigrationHandles(tgt_legacy) = (%v, %v), want (false, nil)", ok, err)
	}
	ok, err = r.SupportsMigrationHandles(ctx, "tnt_1", "tgt_modal")
	if err != nil || !ok {
		t.Fatalf("SupportsMigrationHandles(tgt_modal) = (%v, %v), want (true, nil)", ok, err)
	}

	err = r.ExecutePlacementAction(ctx, sandbox.PlacementDispatch{
		Action:                 sandbox.PlacementActionActivateOrWake,
		TenantID:               "tnt_1",
		TargetID:               "tgt_modal",
		InstanceID:             "ins_1",
		AttemptID:              "op.1",
		FenceSeq:               1,
		ExpectedDriver:         domain.SandboxDriverModal,
		ExpectedConfigRevision: 7,
		CredentialVersionID:    "cred_stale",
	}, sandbox.PlacementActionRequest{
		Ensure: &provider.EnsureRequest{
			Instance:               provider.Instance{ID: "ins_1", TenantID: "tnt_1", TargetID: "tgt_modal"},
			ExpectedProviderHandle: "sbx_A",
			AllowCreateData:        true,
		},
	}, func(_ context.Context, _ sandbox.PlacementDispatch) error {
		t.Fatal("verify must not be called on credential version mismatch")
		return nil
	})
	if !errors.Is(err, sandbox.ErrPlacementDispatchUnauthorized) {
		t.Fatalf("expected ErrPlacementDispatchUnauthorized on credential mismatch, got %v", err)
	}

	var verifiedDisp sandbox.PlacementDispatch
	var observedHandle string
	err = r.ExecutePlacementAction(ctx, sandbox.PlacementDispatch{
		Action:                 sandbox.PlacementActionActivateOrWake,
		TenantID:               "tnt_1",
		TargetID:               "tgt_modal",
		InstanceID:             "ins_1",
		AttemptID:              "op.2",
		FenceSeq:               2,
		ExpectedDriver:         domain.SandboxDriverModal,
		ExpectedConfigRevision: 7,
		CredentialVersionID:    "cred_v7",
	}, sandbox.PlacementActionRequest{
		Ensure: &provider.EnsureRequest{
			Instance:               provider.Instance{ID: "ins_1", TenantID: "tnt_1", TargetID: "tgt_modal"},
			ExpectedProviderHandle: "sbx_A",
			AllowCreateData:        true,
			OnCreatedHandle:        func(h string) { observedHandle = h },
		},
	}, func(_ context.Context, disp sandbox.PlacementDispatch) error {
		verifiedDisp = disp
		return nil
	})
	if err != nil {
		t.Fatalf("ExecutePlacementAction activate: %v", err)
	}
	if verifiedDisp.ResolvedCredentialVersionID != "cred_v7" || verifiedDisp.ResolvedConfigRevision != 7 || verifiedDisp.ResolvedDriver != domain.SandboxDriverModal {
		t.Fatalf("unexpected resolved dispatch fields: %+v", verifiedDisp)
	}
	if observedHandle != "sbx_A" || createHits.Load() != 0 {
		t.Fatalf("observedHandle=%q createHits=%d, want sbx_A and 0", observedHandle, createHits.Load())
	}

	_, err = r.VerifyPlacementActionAbsent(ctx, sandbox.PlacementDispatch{
		Action:     sandbox.PlacementActionDeleteOrPurge,
		TenantID:   "tnt_1",
		TargetID:   "tgt_legacy",
		InstanceID: "ins_1",
		FenceSeq:   1,
	}, provider.Instance{ID: "ins_1", TenantID: "tnt_1", TargetID: "tgt_legacy"}, "sbx_A", func(context.Context, sandbox.PlacementDispatch) error {
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "does not implement positive ephemeral absence verification") {
		t.Fatalf("expected fail-closed EphemeralAbsenceVerifier error, got %v", err)
	}
}

func TestAllBuiltInAndExtensionDriversMigrationHandleContracts(t *testing.T) {
	t.Parallel()

	t.Run("opensandbox", func(t *testing.T) {
		ctx := context.Background()
		var mu sync.Mutex
		var postCreates int
		var deleteTargets []string
		sbxID := "osbx_A"
		state := "Running"
		exists := true
		returnWrongID := false
		meta := map[string]string{
			"opengent.instance": "ins_os1",
			"opengent.tenant":   "tnt_1",
			"opengent.project":  "prj_1",
			"opengent.target":   "tgt_os1",
			"opengent.storage":  "retained-v1",
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/v1/sandboxes":
				items := []map[string]any{}
				if exists {
					items = append(items, map[string]any{"id": sbxID, "metadata": meta, "status": map[string]string{"state": state}})
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"items": items, "pagination": map[string]any{"totalPages": 1, "hasNextPage": false}})
			case r.Method == http.MethodPost && r.URL.Path == "/v1/sandboxes":
				postCreates++
				exists = true
				state = "Running"
				_ = json.NewEncoder(w).Encode(map[string]any{"id": sbxID, "metadata": meta, "status": map[string]string{"state": state}})
			case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/sandboxes/"):
				id := strings.TrimPrefix(r.URL.Path, "/v1/sandboxes/")
				if !exists || id != sbxID {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				respID := sbxID
				if returnWrongID {
					respID = "osbx_B"
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"id": respID, "metadata": meta, "status": map[string]string{"state": state}})
			case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/resume"):
				state = "Running"
				w.WriteHeader(http.StatusOK)
			case r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/proxy/") && strings.HasSuffix(r.URL.Path, "/command"):
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = w.Write([]byte("data: {\"type\":\"execution_complete\",\"exit_code\":0}\n\n"))
			case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/v1/sandboxes/"):
				id := strings.TrimPrefix(r.URL.Path, "/v1/sandboxes/")
				deleteTargets = append(deleteTargets, id)
				if id != sbxID {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				state = "Deleting"
				w.WriteHeader(http.StatusAccepted)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		drv := &opensandbox.Driver{HTTP: srv.Client(), PollInterval: time.Millisecond}
		if !drv.SupportsMigrationHandles() {
			t.Fatal("opensandbox must support migration handles")
		}
		tgt := sandbox.Target{ID: "tgt_os1", TenantID: "tnt_1", Driver: domain.SandboxDriverOpenSandbox, Endpoint: srv.URL, APIKey: "k"}
		inst := provider.Instance{ID: "ins_os1", TenantID: "tnt_1", ProjectID: "prj_1", TargetID: "tgt_os1"}

		mu.Lock()
		exists = false
		mu.Unlock()
		var gotHandle string
		if err := drv.Ensure(ctx, tgt, provider.EnsureRequest{
			Instance: inst, Image: "img:v1", AllowCreateData: true, OnCreatedHandle: func(h string) { gotHandle = h },
		}); err != nil {
			t.Fatalf("Ensure create: %v", err)
		}
		if gotHandle != "osbx_A" || postCreates != 1 {
			t.Fatalf("create handle=%q postCreates=%d", gotHandle, postCreates)
		}

		mu.Lock()
		state = "Paused"
		mu.Unlock()
		var actHandle string
		if err := drv.Ensure(ctx, tgt, provider.EnsureRequest{
			Instance: inst, ExpectedProviderHandle: "osbx_A", AllowCreateData: false, OnCreatedHandle: func(h string) { actHandle = h },
		}); err != nil {
			t.Fatalf("handle-bound activation from Paused: %v", err)
		}
		if actHandle != "osbx_A" || postCreates != 1 {
			t.Fatalf("activate handle=%q postCreates=%d", actHandle, postCreates)
		}

		mu.Lock()
		returnWrongID = true
		mu.Unlock()
		if err := drv.Ensure(ctx, tgt, provider.EnsureRequest{Instance: inst, ExpectedProviderHandle: "osbx_A"}); err == nil {
			t.Fatal("expected error when upstream returns wrong ID")
		}
		mu.Lock()
		returnWrongID = false
		state = "Pending"
		mu.Unlock()
		if err := drv.Ensure(ctx, tgt, provider.EnsureRequest{Instance: inst, ExpectedProviderHandle: "osbx_A"}); err == nil {
			t.Fatal("expected error when sandbox is Pending")
		}
		mu.Lock()
		state = "Failed"
		mu.Unlock()
		if err := drv.Ensure(ctx, tgt, provider.EnsureRequest{Instance: inst, ExpectedProviderHandle: "osbx_A"}); err == nil {
			t.Fatal("expected error when sandbox is Failed")
		}
		if err := drv.Ensure(ctx, tgt, provider.EnsureRequest{Instance: inst, ExpectedProviderHandle: "osbx_missing"}); err == nil {
			t.Fatal("expected error when expected handle is missing")
		}
		if postCreates != 1 {
			t.Fatalf("handle-bound activation must never create replacement, postCreates=%d", postCreates)
		}

		mu.Lock()
		state = "Running"
		mu.Unlock()
		if err := drv.Delete(ctx, tgt, provider.DeleteRequest{Instance: inst, ProviderHandle: "osbx_A", Rebuild: true}); err != nil {
			t.Fatalf("Delete by handle: %v", err)
		}
		if len(deleteTargets) != 1 || deleteTargets[0] != "osbx_A" {
			t.Fatalf("deleteTargets=%v, want [osbx_A]", deleteTargets)
		}
		absent, err := drv.VerifyEphemeralAbsent(ctx, tgt, inst, "osbx_A")
		if err != nil || absent {
			t.Fatalf("VerifyEphemeralAbsent while Deleting = (%v, %v), want (false, nil)", absent, err)
		}
		mu.Lock()
		exists = false
		mu.Unlock()
		absent, err = drv.VerifyEphemeralAbsent(ctx, tgt, inst, "osbx_A")
		if err != nil || !absent {
			t.Fatalf("VerifyEphemeralAbsent after 404 = (%v, %v), want (true, nil)", absent, err)
		}
	})

	for _, name := range []string{domain.SandboxDriverE2B, domain.SandboxDriverCubeSandbox, domain.SandboxDriverSpace} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			var mu sync.Mutex
			var postCreates int
			var deleteTargets []string
			sbxID := "e2b_sbx_A"
			state := "running"
			exists := true
			returnWrongID := false
			inst := provider.Instance{ID: "ins_e1", TenantID: "tnt_1", TargetID: "tgt_e1"}
			meta := map[string]string{
				e2bwire.MetaInstance: inst.ID,
				e2bwire.MetaTenant:   inst.TenantID,
				e2bwire.MetaTemplate: "tpl_1",
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				switch {
				case r.Method == http.MethodPost && r.URL.Path == "/sandboxes":
					postCreates++
					exists = true
					state = "running"
					_ = json.NewEncoder(w).Encode(e2bwire.Session{SandboxID: sbxID, TemplateID: "tpl_1", EnvdAccessToken: "tok"})
				case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v2/sandboxes"):
					items := []e2bwire.Listed{}
					if exists {
						items = append(items, e2bwire.Listed{SandboxID: sbxID, TemplateID: "tpl_1", State: state, Metadata: meta, StartedAt: time.Now().UTC()})
					}
					_ = json.NewEncoder(w).Encode(items)
				case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/sandboxes/"):
					id := strings.TrimPrefix(r.URL.Path, "/sandboxes/")
					if !exists || id != sbxID {
						w.WriteHeader(http.StatusNotFound)
						return
					}
					respID := sbxID
					if returnWrongID {
						respID = "e2b_sbx_B"
					}
					_ = json.NewEncoder(w).Encode(e2bwire.Listed{SandboxID: respID, TemplateID: "tpl_1", State: state, Metadata: meta, StartedAt: time.Now().UTC()})
				case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/connect"):
					id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/sandboxes/"), "/connect")
					if state == "paused" {
						state = "running"
					}
					_ = json.NewEncoder(w).Encode(e2bwire.Session{SandboxID: id, TemplateID: "tpl_1", EnvdAccessToken: "tok"})
				case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/sandboxes/"):
					id := strings.TrimPrefix(r.URL.Path, "/sandboxes/")
					deleteTargets = append(deleteTargets, id)
					state = "deleting"
					w.WriteHeader(http.StatusAccepted)
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()

			var drv sandbox.Driver
			switch name {
			case domain.SandboxDriverE2B:
				d := &e2b.Driver{HTTP: srv.Client(), SaaSHTTP: srv.Client(), PollInterval: time.Millisecond}
				if !d.SupportsMigrationHandles() {
					t.Fatal("e2b must support migration handles")
				}
				drv = d
			case domain.SandboxDriverCubeSandbox:
				d := &cubesandbox.Driver{HTTP: srv.Client(), PollInterval: time.Millisecond}
				if !d.SupportsMigrationHandles() {
					t.Fatal("cubesandbox must support migration handles")
				}
				drv = d
			case domain.SandboxDriverSpace:
				d := &space.Driver{HTTP: srv.Client(), PollInterval: time.Millisecond}
				if !d.SupportsMigrationHandles() {
					t.Fatal("space must support migration handles")
				}
				drv = d
			}

			tgt := sandbox.Target{ID: "tgt_e1", TenantID: "tnt_1", Driver: name, Hosting: domain.SandboxSelfHosted, Endpoint: srv.URL, APIKey: "k"}

			mu.Lock()
			state = "paused"
			mu.Unlock()
			var gotHandle string
			if err := drv.Ensure(ctx, tgt, provider.EnsureRequest{
				Instance: inst, ExpectedProviderHandle: sbxID, OnCreatedHandle: func(h string) { gotHandle = h },
			}); err != nil {
				t.Fatalf("%s activate paused handle: %v", name, err)
			}
			if gotHandle != sbxID || postCreates != 0 {
				t.Fatalf("%s handle=%q postCreates=%d", name, gotHandle, postCreates)
			}

			mu.Lock()
			returnWrongID = true
			mu.Unlock()
			if err := drv.Ensure(ctx, tgt, provider.EnsureRequest{Instance: inst, ExpectedProviderHandle: sbxID}); err == nil {
				t.Fatalf("%s expected error on wrong ID", name)
			}
			mu.Lock()
			returnWrongID = false
			state = "provisioning"
			mu.Unlock()
			if err := drv.Ensure(ctx, tgt, provider.EnsureRequest{Instance: inst, ExpectedProviderHandle: sbxID}); err == nil {
				t.Fatalf("%s expected error on provisioning state", name)
			}
			mu.Lock()
			state = "failed"
			mu.Unlock()
			if err := drv.Ensure(ctx, tgt, provider.EnsureRequest{Instance: inst, ExpectedProviderHandle: sbxID}); err == nil {
				t.Fatalf("%s expected error on failed state", name)
			}
			if err := drv.Ensure(ctx, tgt, provider.EnsureRequest{Instance: inst, ExpectedProviderHandle: "e2b_missing"}); err == nil {
				t.Fatalf("%s expected error on missing handle", name)
			}

			mu.Lock()
			state = "running"
			mu.Unlock()
			if err := drv.Delete(ctx, tgt, provider.DeleteRequest{Instance: inst, ProviderHandle: sbxID}); err != nil {
				t.Fatalf("%s Delete by handle: %v", name, err)
			}
			if len(deleteTargets) != 1 || deleteTargets[0] != sbxID {
				t.Fatalf("%s deleteTargets=%v, want [%s]", name, deleteTargets, sbxID)
			}
			verifier := drv.(sandbox.EphemeralAbsenceVerifier)
			absent, err := verifier.VerifyEphemeralAbsent(ctx, tgt, inst, sbxID)
			if err != nil || absent {
				t.Fatalf("%s VerifyEphemeralAbsent while deleting = (%v, %v), want (false, nil)", name, absent, err)
			}
			mu.Lock()
			exists = false
			mu.Unlock()
			absent, err = verifier.VerifyEphemeralAbsent(ctx, tgt, inst, sbxID)
			if err != nil || !absent {
				t.Fatalf("%s VerifyEphemeralAbsent after 404 = (%v, %v), want (true, nil)", name, absent, err)
			}
		})
	}

	t.Run("daytona", func(t *testing.T) {
		ctx := context.Background()
		var mu sync.Mutex
		var postCreates int
		var deleteTargets []string
		sbxID := "dtn_sbx_A"
		state := "stopped"
		exists := true
		returnWrongID := false
		inst := provider.Instance{ID: "ins_d1", TenantID: "tnt_1", TargetID: "tgt_d1"}
		sbxName := daytona.SandboxName(inst.ID)
		labels := map[string]string{daytona.LabelInstance: inst.ID, daytona.LabelTenant: inst.TenantID}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			switch {
			case r.Method == http.MethodPost && r.URL.Path == "/sandbox":
				postCreates++
				w.WriteHeader(http.StatusInternalServerError)
			case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/sandbox/"):
				key := strings.TrimPrefix(r.URL.Path, "/sandbox/")
				if !exists || (key != sbxID && key != sbxName) {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				respID := sbxID
				if returnWrongID {
					respID = "dtn_sbx_B"
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"id": respID, "name": sbxName, "state": state, "labels": labels,
				})
			case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/start"):
				state = "started"
				w.WriteHeader(http.StatusOK)
			case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/sandbox/"):
				id := strings.TrimPrefix(r.URL.Path, "/sandbox/")
				deleteTargets = append(deleteTargets, id)
				state = "destroying"
				w.WriteHeader(http.StatusAccepted)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		drv := &daytona.Driver{
			HTTP:         srv.Client(),
			PollInterval: time.Millisecond,
			Resolve: func(context.Context, string) ([]netip.Addr, error) {
				return []netip.Addr{netip.MustParseAddr("198.51.100.10")}, nil
			},
		}
		if !drv.SupportsMigrationHandles() {
			t.Fatal("daytona must support migration handles")
		}
		tgt := sandbox.Target{ID: "tgt_d1", TenantID: "tnt_1", Driver: domain.SandboxDriverDaytona, Endpoint: srv.URL, APIKey: "k"}

		var gotHandle string
		if err := drv.Ensure(ctx, tgt, provider.EnsureRequest{
			Instance: inst, ExpectedProviderHandle: sbxID, OnCreatedHandle: func(h string) { gotHandle = h },
		}); err != nil {
			t.Fatalf("daytona activate stopped handle: %v", err)
		}
		if gotHandle != sbxID || postCreates != 0 {
			t.Fatalf("daytona handle=%q postCreates=%d", gotHandle, postCreates)
		}

		mu.Lock()
		returnWrongID = true
		mu.Unlock()
		if err := drv.Ensure(ctx, tgt, provider.EnsureRequest{Instance: inst, ExpectedProviderHandle: sbxID}); err == nil {
			t.Fatal("daytona expected error on wrong ID")
		}
		mu.Lock()
		returnWrongID = false
		state = "creating"
		mu.Unlock()
		if err := drv.Ensure(ctx, tgt, provider.EnsureRequest{Instance: inst, ExpectedProviderHandle: sbxID}); err == nil {
			t.Fatal("daytona expected error on creating state")
		}
		mu.Lock()
		state = "error"
		mu.Unlock()
		if err := drv.Ensure(ctx, tgt, provider.EnsureRequest{Instance: inst, ExpectedProviderHandle: sbxID}); err == nil {
			t.Fatal("daytona expected error on error state")
		}
		if err := drv.Ensure(ctx, tgt, provider.EnsureRequest{Instance: inst, ExpectedProviderHandle: "dtn_missing"}); err == nil {
			t.Fatal("daytona expected error on missing handle")
		}

		mu.Lock()
		state = "started"
		mu.Unlock()
		if err := drv.Delete(ctx, tgt, provider.DeleteRequest{Instance: inst, ProviderHandle: sbxID}); err != nil {
			t.Fatalf("daytona Delete by handle: %v", err)
		}
		if len(deleteTargets) != 1 || deleteTargets[0] != sbxID {
			t.Fatalf("daytona deleteTargets=%v, want [%s]", deleteTargets, sbxID)
		}
		absent, err := drv.VerifyEphemeralAbsent(ctx, tgt, inst, sbxID)
		if err != nil || absent {
			t.Fatalf("daytona VerifyEphemeralAbsent while destroying = (%v, %v), want (false, nil)", absent, err)
		}
		mu.Lock()
		exists = false
		mu.Unlock()
		absent, err = drv.VerifyEphemeralAbsent(ctx, tgt, inst, sbxID)
		if err != nil || !absent {
			t.Fatalf("daytona VerifyEphemeralAbsent after 404 = (%v, %v), want (true, nil)", absent, err)
		}
	})

	t.Run("vercel", func(t *testing.T) {
		ctx := context.Background()
		vs := verceltest.New(t.TempDir())
		defer vs.Close()
		drv := &vercel.Driver{
			HTTP:             vs.API.Client(),
			Registry:         verceltest.Host(vs.VCR),
			RegistryInsecure: true,
			Allow:            []string{"platform.example.com:443"},
			PollInterval:     time.Millisecond,
			PurgeWait:        5 * time.Second,
		}
		if !drv.SupportsMigrationHandles() {
			t.Fatal("vercel must support migration handles")
		}
		tgt := sandbox.Target{
			ID:       "tgt_v1",
			TenantID: "tnt_1",
			Driver:   domain.SandboxDriverVercel,
			Hosting:  domain.SandboxSaaS,
			Endpoint: vs.API.URL,
			APIKey:   vs.Token,
			Options:  map[string]string{vercel.OptionTeamID: vs.TeamID, vercel.OptionProjectID: vs.ProjectID},
		}
		inst := provider.Instance{ID: "ins_v1", TenantID: "tnt_1", TargetID: "tgt_v1"}
		img, err := random.Image(512, 2)
		if err != nil {
			t.Fatalf("random.Image: %v", err)
		}
		ref, err := name.ParseReference(verceltest.Host(vs.Source)+"/opengent/runtime:v1", name.Insecure)
		if err != nil {
			t.Fatalf("ParseReference: %v", err)
		}
		if err := remote.Write(ref, img); err != nil {
			t.Fatalf("remote.Write: %v", err)
		}
		dg, err := img.Digest()
		if err != nil {
			t.Fatalf("Digest: %v", err)
		}
		image := verceltest.Host(vs.Source) + "/opengent/runtime@" + dg.String()

		var createdHandle string
		if err := drv.Ensure(ctx, tgt, provider.EnsureRequest{
			Instance:        inst,
			Image:           image,
			Resources:       provider.Resources{CPUMillis: 1000, MemoryBytes: 2 << 30},
			AllowCreateData: true,
			OnCreatedHandle: func(h string) { createdHandle = h },
		}); err != nil {
			t.Fatalf("vercel Ensure create: %v", err)
		}
		wantHandle := vercel.SandboxName(inst.ID)
		if createdHandle != wantHandle {
			t.Fatalf("vercel createdHandle = %q, want %q", createdHandle, wantHandle)
		}

		var actHandle string
		if err := drv.Ensure(ctx, tgt, provider.EnsureRequest{
			Instance:               inst,
			ExpectedProviderHandle: wantHandle,
			OnCreatedHandle:        func(h string) { actHandle = h },
		}); err != nil {
			t.Fatalf("vercel handle-bound activate: %v", err)
		}
		if actHandle != wantHandle {
			t.Fatalf("vercel actHandle = %q, want %q", actHandle, wantHandle)
		}
		if err := drv.Ensure(ctx, tgt, provider.EnsureRequest{
			Instance:               inst,
			ExpectedProviderHandle: "og_wrong_handle",
		}); err == nil {
			t.Fatal("vercel expected error on mismatched ExpectedProviderHandle")
		}

		if err := drv.Delete(ctx, tgt, provider.DeleteRequest{Instance: inst, ProviderHandle: "og_wrong_handle"}); err == nil {
			t.Fatal("vercel Delete must reject mismatched ProviderHandle")
		}
		if err := drv.Delete(ctx, tgt, provider.DeleteRequest{Instance: inst, ProviderHandle: wantHandle}); err != nil {
			t.Fatalf("vercel Delete by handle: %v", err)
		}
		absent, err := drv.VerifyEphemeralAbsent(ctx, tgt, inst, wantHandle)
		if err != nil || !absent {
			t.Fatalf("vercel VerifyEphemeralAbsent = (%v, %v), want (true, nil)", absent, err)
		}
	})

	for _, kind := range []string{"computesdk", "nativesandbox"} {
		t.Run(kind, func(t *testing.T) {
			ctx := context.Background()
			var mu sync.Mutex
			var postCreates int
			var deleteTargets []string
			sbxID := "sbx_A"
			state := "stopped"
			exists := true
			returnWrongID := false
			inst := provider.Instance{ID: "ins_ext1", TenantID: "tnt_1", TargetID: "tgt_ext1"}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				switch {
				case r.Method == http.MethodPost && r.URL.Path == "/v1/sandboxes":
					postCreates++
					w.WriteHeader(http.StatusInternalServerError)
				case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/sandboxes/"):
					id := strings.TrimPrefix(r.URL.Path, "/v1/sandboxes/")
					if !exists || id != sbxID {
						w.WriteHeader(http.StatusNotFound)
						return
					}
					respID := sbxID
					if returnWrongID {
						respID = "sbx_B"
					}
					_ = json.NewEncoder(w).Encode(map[string]string{"id": respID, "state": state})
				case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/start"):
					id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/sandboxes/"), "/start")
					if id != sbxID {
						w.WriteHeader(http.StatusNotFound)
						return
					}
					state = "running"
					w.WriteHeader(http.StatusOK)
				case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/v1/sandboxes/"):
					id := strings.TrimPrefix(r.URL.Path, "/v1/sandboxes/")
					deleteTargets = append(deleteTargets, id)
					if id != sbxID {
						w.WriteHeader(http.StatusNotFound)
						return
					}
					state = "deleting"
					w.WriteHeader(http.StatusAccepted)
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()

			var drv sandbox.Driver
			var tgt sandbox.Target
			if kind == "computesdk" {
				d := &computesdk.Driver{HTTP: srv.Client()}
				if !d.SupportsMigrationHandles() {
					t.Fatal("computesdk must support migration handles")
				}
				drv = d
				tgt = sandbox.Target{
					ID: "tgt_ext1", TenantID: "tnt_1", Driver: domain.SandboxDriverComputeSDK, Hosting: domain.SandboxSaaS,
					Endpoint: srv.URL, APIKey: "sk-1", ExtraOptions: map[string]string{computesdk.OptionSubProvider: "beam"},
				}
			} else {
				p, _ := nativesandbox.LookupProfile(domain.SandboxDriverModal)
				d := nativesandbox.NewDriver(p, srv.Client(), srv.Client())
				if !d.(sandbox.MigrationHandleDriver).SupportsMigrationHandles() {
					t.Fatal("nativesandbox must support migration handles")
				}
				drv = d
				tgt = sandbox.Target{
					ID: "tgt_ext1", TenantID: "tnt_1", Driver: domain.SandboxDriverModal, Hosting: domain.SandboxSaaS,
					Endpoint: srv.URL, APIKey: "sk-1",
				}
			}

			var gotHandle string
			if err := drv.Ensure(ctx, tgt, provider.EnsureRequest{
				Instance: inst, ExpectedProviderHandle: sbxID, OnCreatedHandle: func(h string) { gotHandle = h },
			}); err != nil {
				t.Fatalf("%s activate handle: %v", kind, err)
			}
			if gotHandle != sbxID || postCreates != 0 {
				t.Fatalf("%s handle=%q postCreates=%d", kind, gotHandle, postCreates)
			}

			mu.Lock()
			returnWrongID = true
			mu.Unlock()
			if err := drv.Ensure(ctx, tgt, provider.EnsureRequest{Instance: inst, ExpectedProviderHandle: sbxID}); err == nil {
				t.Fatalf("%s expected error on wrong ID", kind)
			}
			mu.Lock()
			returnWrongID = false
			state = "provisioning"
			mu.Unlock()
			if err := drv.Ensure(ctx, tgt, provider.EnsureRequest{Instance: inst, ExpectedProviderHandle: sbxID}); err == nil {
				t.Fatalf("%s expected error on provisioning state", kind)
			}
			mu.Lock()
			state = "failed"
			mu.Unlock()
			if err := drv.Ensure(ctx, tgt, provider.EnsureRequest{Instance: inst, ExpectedProviderHandle: sbxID}); err == nil {
				t.Fatalf("%s expected error on failed state", kind)
			}
			if err := drv.Ensure(ctx, tgt, provider.EnsureRequest{Instance: inst, ExpectedProviderHandle: "sbx_missing"}); err == nil {
				t.Fatalf("%s expected error on missing handle", kind)
			}

			mu.Lock()
			state = "running"
			mu.Unlock()
			if err := drv.Delete(ctx, tgt, provider.DeleteRequest{Instance: inst, ProviderHandle: sbxID}); err == nil || !strings.Contains(err.Error(), sbxID) {
				t.Fatalf("%s Delete by handle getting 202 while deleting must fail referencing %q, got %v", kind, sbxID, err)
			}
			if len(deleteTargets) != 1 || deleteTargets[0] != sbxID {
				t.Fatalf("%s deleteTargets=%v, want [%s]", kind, deleteTargets, sbxID)
			}
			ver := drv.(sandbox.EphemeralAbsenceVerifier)
			absent, err := ver.VerifyEphemeralAbsent(ctx, tgt, inst, sbxID)
			if err != nil || absent {
				t.Fatalf("%s VerifyEphemeralAbsent while deleting = (%v, %v), want (false, nil)", kind, absent, err)
			}
			mu.Lock()
			exists = false
			mu.Unlock()
			if err := drv.Delete(ctx, tgt, provider.DeleteRequest{Instance: inst, ProviderHandle: sbxID}); err != nil {
				t.Fatalf("%s Delete by handle after absence: %v", kind, err)
			}
			absent, err = ver.VerifyEphemeralAbsent(ctx, tgt, inst, sbxID)
			if err != nil || !absent {
				t.Fatalf("%s VerifyEphemeralAbsent after 404 = (%v, %v), want (true, nil)", kind, absent, err)
			}
		})
	}
}

type handleRecordingDriver struct {
	ensureCalls atomic.Int32
	block       chan struct{}
	started     chan struct{}
	failFirst   atomic.Bool
	handle      string
}

func (d *handleRecordingDriver) Capabilities() provider.Capabilities {
	return provider.Capabilities{Hosting: domain.SandboxSelfHosted}
}

func (d *handleRecordingDriver) Check(context.Context, sandbox.Target) provider.SandboxCheck {
	return provider.SandboxCheck{Reachable: true, Authorized: true}
}

func (d *handleRecordingDriver) Ensure(_ context.Context, _ sandbox.Target, r provider.EnsureRequest) error {
	n := d.ensureCalls.Add(1)
	if d.started != nil && n == 1 {
		close(d.started)
	}
	if d.block != nil && n == 1 {
		<-d.block
	}
	if d.failFirst.Swap(false) {
		return errors.New("transient ensure failure")
	}
	if r.OnCreatedHandle != nil {
		r.OnCreatedHandle(d.handle)
	}
	return nil
}

func (d *handleRecordingDriver) Stop(context.Context, sandbox.Target, provider.StopRequest) error {
	return nil
}

func (d *handleRecordingDriver) Delete(context.Context, sandbox.Target, provider.DeleteRequest) error {
	return nil
}

func (d *handleRecordingDriver) SupportsMigrationHandles() bool { return true }

func TestAttemptGateHandleReplayRetryAndConcurrentCoalescing(t *testing.T) {
	ctx := context.Background()
	drv := &handleRecordingDriver{handle: "sbx_cached_1", block: make(chan struct{}), started: make(chan struct{})}
	router := &sandbox.Router{
		Drivers: map[string]sandbox.Driver{domain.SandboxDriverOpenSandbox: drv},
		Lookup: func(_ context.Context, tenantID, targetID string) (sandbox.Target, error) {
			return sandbox.Target{ID: targetID, TenantID: tenantID, Driver: domain.SandboxDriverOpenSandbox, ConfigurationRevision: 1}, nil
		},
	}
	disp := sandbox.PlacementDispatch{
		Action:                 sandbox.PlacementActionActivateOrWake,
		TenantID:               "tnt_1",
		TargetID:               "tgt_1",
		InstanceID:             "ins_1",
		PlacementID:            "plm_1",
		OperationID:            "opr_1",
		AttemptID:              "opr_1.act.1",
		FenceSeq:               1,
		ExpectedDriver:         domain.SandboxDriverOpenSandbox,
		ExpectedConfigRevision: 1,
	}
	inst := provider.Instance{ID: "ins_1", TenantID: "tnt_1", TargetID: "tgt_1"}
	verifyOK := func(context.Context, sandbox.PlacementDispatch) error { return nil }

	var wg sync.WaitGroup
	got := make([]string, 3)
	errs := make([]error, 3)
	for i := range 3 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			var obs string
			errs[idx] = router.ExecutePlacementAction(ctx, disp, sandbox.PlacementActionRequest{
				Ensure: &provider.EnsureRequest{
					Instance:               inst,
					ExpectedProviderHandle: "sbx_cached_1",
					AttemptID:              disp.AttemptID,
					FenceSeq:               1,
					OnCreatedHandle:        func(h string) { obs = h },
				},
			}, verifyOK)
			got[idx] = obs
		}(i)
	}
	<-drv.started
	time.Sleep(20 * time.Millisecond)
	close(drv.block)
	wg.Wait()
	for i := range 3 {
		if errs[i] != nil || got[i] != "sbx_cached_1" {
			t.Fatalf("coalesced caller %d: err=%v got=%q, want sbx_cached_1", i, errs[i], got[i])
		}
	}
	if drv.ensureCalls.Load() != 1 {
		t.Fatalf("expected coalesced concurrent calls to run Ensure once, got %d", drv.ensureCalls.Load())
	}

	var retryObs string
	if err := router.ExecutePlacementAction(ctx, disp, sandbox.PlacementActionRequest{
		Ensure: &provider.EnsureRequest{
			Instance:               inst,
			ExpectedProviderHandle: "sbx_cached_1",
			AttemptID:              disp.AttemptID,
			FenceSeq:               1,
			OnCreatedHandle:        func(h string) { retryObs = h },
		},
	}, verifyOK); err != nil {
		t.Fatalf("sequential cached retry failed: %v", err)
	}
	if retryObs != "sbx_cached_1" || drv.ensureCalls.Load() != 1 {
		t.Fatalf("cached retry must replay handle without re-invoking Ensure: obs=%q calls=%d", retryObs, drv.ensureCalls.Load())
	}

	drv2 := &handleRecordingDriver{handle: "sbx_retry_ok"}
	drv2.failFirst.Store(true)
	router2 := &sandbox.Router{
		Drivers: map[string]sandbox.Driver{domain.SandboxDriverOpenSandbox: drv2},
		Lookup:  router.Lookup,
	}
	disp2 := disp
	disp2.AttemptID = "opr_2.act.1"
	if err := router2.ExecutePlacementAction(ctx, disp2, sandbox.PlacementActionRequest{
		Ensure: &provider.EnsureRequest{Instance: inst, ExpectedProviderHandle: "sbx_retry_ok", AttemptID: disp2.AttemptID, FenceSeq: 1},
	}, verifyOK); err == nil {
		t.Fatal("expected first attempt to fail")
	}
	var afterErrObs string
	if err := router2.ExecutePlacementAction(ctx, disp2, sandbox.PlacementActionRequest{
		Ensure: &provider.EnsureRequest{
			Instance:               inst,
			ExpectedProviderHandle: "sbx_retry_ok",
			AttemptID:              disp2.AttemptID,
			FenceSeq:               1,
			OnCreatedHandle:        func(h string) { afterErrObs = h },
		},
	}, verifyOK); err != nil || afterErrObs != "sbx_retry_ok" {
		t.Fatalf("retry after error: err=%v obs=%q", err, afterErrObs)
	}
}

func TestComputeSDKAndNativeSandboxCodexR1Boundaries(t *testing.T) {
	ctx := context.Background()
	for _, kind := range []string{"computesdk", "nativesandbox"} {
		t.Run(kind, func(t *testing.T) {
			var mu sync.Mutex
			aliasBound := true
			handleExists := true
			handleID := "sbx_real_B"
			handleState := "running"
			respIDOverride := ""
			getStatusOverride := 0
			var deletePaths []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				switch {
				case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/sandboxes/"):
					if getStatusOverride != 0 {
						w.WriteHeader(getStatusOverride)
						return
					}
					id := strings.TrimPrefix(r.URL.Path, "/v1/sandboxes/")
					switch id {
					case "ins_alias":
						if !aliasBound || !handleExists {
							w.WriteHeader(http.StatusNotFound)
							return
						}
					case handleID:
						if !handleExists {
							w.WriteHeader(http.StatusNotFound)
							return
						}
					default:
						w.WriteHeader(http.StatusNotFound)
						return
					}
					outID := handleID
					if respIDOverride != "" {
						if respIDOverride == "<empty>" {
							outID = ""
						} else {
							outID = respIDOverride
						}
					}
					_ = json.NewEncoder(w).Encode(map[string]string{"id": outID, "state": handleState})
				case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/start"):
					handleState = "running"
					w.WriteHeader(http.StatusOK)
				case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/stop"):
					id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/sandboxes/"), "/stop")
					if !handleExists || id != handleID {
						w.WriteHeader(http.StatusNotFound)
						return
					}
					handleState = "stopped"
					w.WriteHeader(http.StatusOK)
				case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/v1/sandboxes/"):
					id := strings.TrimPrefix(r.URL.Path, "/v1/sandboxes/")
					deletePaths = append(deletePaths, id)
					if id == handleID {
						aliasBound = false
						handleState = "deleting"
						w.WriteHeader(http.StatusAccepted)
						return
					}
					w.WriteHeader(http.StatusNotFound)
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()

			var drv sandbox.Driver
			var tgt sandbox.Target
			if kind == "computesdk" {
				drv = &computesdk.Driver{HTTP: srv.Client()}
				tgt = sandbox.Target{
					ID: "tgt_r1", TenantID: "tnt_1", Driver: domain.SandboxDriverComputeSDK, Hosting: domain.SandboxSaaS,
					Endpoint: srv.URL, APIKey: "sk-1", ExtraOptions: map[string]string{computesdk.OptionSubProvider: "beam"},
				}
			} else {
				p, _ := nativesandbox.LookupProfile(domain.SandboxDriverModal)
				drv = nativesandbox.NewDriver(p, srv.Client(), srv.Client())
				tgt = sandbox.Target{
					ID: "tgt_r1", TenantID: "tnt_1", Driver: domain.SandboxDriverModal, Hosting: domain.SandboxSaaS,
					Endpoint: srv.URL, APIKey: "sk-1",
				}
			}
			inst := provider.Instance{ID: "ins_alias", TenantID: "tnt_1", TargetID: "tgt_r1"}

			mu.Lock()
			respIDOverride = "<empty>"
			handleState = "running"
			mu.Unlock()
			var gotHandle string
			if err := drv.Ensure(ctx, tgt, provider.EnsureRequest{
				Instance: inst, AllowCreateData: true, OnCreatedHandle: func(h string) { gotHandle = h },
			}); err == nil || gotHandle != "" {
				t.Fatalf("%s rediscovery with empty ID must fail closed, err=%v got=%q", kind, err, gotHandle)
			}

			mu.Lock()
			respIDOverride = ""
			handleState = "starting"
			mu.Unlock()
			if err := drv.Ensure(ctx, tgt, provider.EnsureRequest{
				Instance: inst, AllowCreateData: true, OnCreatedHandle: func(h string) { gotHandle = h },
			}); err == nil {
				t.Fatalf("%s rediscovery in starting state must fail closed", kind)
			}

			mu.Lock()
			handleState = "stopped"
			mu.Unlock()
			if err := drv.Ensure(ctx, tgt, provider.EnsureRequest{
				Instance: inst, AllowCreateData: true, OnCreatedHandle: func(h string) { gotHandle = h },
			}); err != nil || gotHandle != handleID {
				t.Fatalf("%s rediscovery from stopped: err=%v got=%q want %q", kind, err, gotHandle, handleID)
			}

			inspector := drv.(sandbox.StopStateInspector)
			mu.Lock()
			handleState = "starting"
			mu.Unlock()
			if stopped, known, err := inspector.IsStopped(ctx, tgt, inst); err != nil || stopped || known {
				t.Fatalf("%s IsStopped(starting) = (%v,%v,%v), want (false,false,nil)", kind, stopped, known, err)
			}

			hInspector := drv.(sandbox.HandleStateInspector)
			stateMatrix := []struct {
				raw  string
				want sandbox.HandleState
			}{
				{"running", sandbox.HandleStateRunning},
				{"stopped", sandbox.HandleStateStopped},
				{"paused", sandbox.HandleStateStopped},
				{"starting", sandbox.HandleStateTransitioning},
				{"stopping", sandbox.HandleStateTransitioning},
				{"deleting", sandbox.HandleStateTransitioning},
				{"failed", sandbox.HandleStateFailed},
				{"terminated", sandbox.HandleStateAbsent},
				{"mystery", sandbox.HandleStateUnknown},
			}
			for _, tc := range stateMatrix {
				mu.Lock()
				handleState = tc.raw
				mu.Unlock()
				gotSt, err := hInspector.InspectHandleState(ctx, tgt, inst, handleID)
				if err != nil || gotSt != tc.want {
					t.Fatalf("%s InspectHandleState(%q) = (%q, %v), want %q", kind, tc.raw, gotSt, err, tc.want)
				}
			}
			mu.Lock()
			respIDOverride = "sbx_other"
			handleState = "running"
			mu.Unlock()
			if _, err := hInspector.InspectHandleState(ctx, tgt, inst, handleID); err == nil {
				t.Fatalf("%s InspectHandleState must fail on mismatched ID", kind)
			}
			mu.Lock()
			respIDOverride = ""
			mu.Unlock()

			if err := drv.Stop(ctx, tgt, provider.StopRequest{
				Instance: inst, ProviderHandle: "sbx_missing_404", AllowAbsent: false,
			}); err == nil {
				t.Fatalf("%s Stop with ProviderHandle and AllowAbsent=false must fail on 404", kind)
			}

			disc := drv.(sandbox.PlacementHandleDiscoverer)
			mu.Lock()
			aliasBound = true
			handleExists = true
			handleState = "running"
			deletePaths = nil
			mu.Unlock()
			foundID, found, err := disc.DiscoverHandle(ctx, tgt, inst)
			if err != nil || !found || foundID != handleID {
				t.Fatalf("%s DiscoverHandle = (%q,%v,%v), want (%q,true,nil)", kind, foundID, found, err, handleID)
			}

			var cbHandle string
			err = drv.Delete(ctx, tgt, provider.DeleteRequest{
				Instance:           inst,
				Rebuild:            true,
				OnDiscoveredHandle: func(h string) { cbHandle = h },
			})
			if !errors.Is(err, provider.ErrDiscoveredHandleRequiresPersist) {
				t.Fatalf("%s Delete with OnDiscoveredHandle must return ErrDiscoveredHandleRequiresPersist before deleting, got %v", kind, err)
			}
			if cbHandle != handleID {
				t.Fatalf("%s OnDiscoveredHandle = %q, want %q", kind, cbHandle, handleID)
			}
			mu.Lock()
			pathsBefore := append([]string(nil), deletePaths...)
			mu.Unlock()
			if len(pathsBefore) != 0 {
				t.Fatalf("%s Delete must NOT send remote DELETE before discovered handle is persisted, got %v", kind, pathsBefore)
			}

			if err := drv.Delete(ctx, tgt, provider.DeleteRequest{
				Instance:       inst,
				Rebuild:        true,
				ProviderHandle: cbHandle,
			}); err == nil || !strings.Contains(err.Error(), handleID) {
				t.Fatalf("%s bound Delete(%q) getting 202 while deleting must fail referencing %q, got %v", kind, cbHandle, handleID, err)
			}
			mu.Lock()
			paths := append([]string(nil), deletePaths...)
			mu.Unlock()
			if len(paths) != 1 || paths[0] != handleID {
				t.Fatalf("%s bound Delete must delete ONLY handle %q, got %v", kind, handleID, paths)
			}
			ver := drv.(sandbox.EphemeralAbsenceVerifier)
			if absent, err := ver.VerifyEphemeralAbsent(ctx, tgt, inst, handleID); err != nil || absent {
				t.Fatalf("%s VerifyEphemeralAbsent(%q) while deleting = (%v,%v), want (false,nil)", kind, handleID, absent, err)
			}

			mu.Lock()
			aliasBound = true
			handleExists = true
			handleState = "running"
			deletePaths = nil
			mu.Unlock()
			if err := drv.Delete(ctx, tgt, provider.DeleteRequest{Instance: inst}); err == nil || !strings.Contains(err.Error(), handleID) {
				t.Fatalf("%s normal Delete getting 202 while %q remains deleting must fail referencing %q, got %v", kind, handleID, handleID, err)
			}
			mu.Lock()
			normalPaths := append([]string(nil), deletePaths...)
			mu.Unlock()
			if len(normalPaths) != 1 || normalPaths[0] != handleID {
				t.Fatalf("%s normal Delete must NEVER fall back to DELETE /v1/sandboxes/%s, got %v", kind, inst.ID, normalPaths)
			}

			mu.Lock()
			aliasBound = true
			handleExists = true
			handleState = "running"
			respIDOverride = "<empty>"
			deletePaths = nil
			mu.Unlock()
			var emptyCbHandle string
			err = drv.Delete(ctx, tgt, provider.DeleteRequest{
				Instance:           inst,
				Rebuild:            true,
				OnDiscoveredHandle: func(h string) { emptyCbHandle = h },
			})
			if err == nil || !strings.Contains(err.Error(), "refusing alias delete") || emptyCbHandle != "" {
				t.Fatalf("%s Delete with OnDiscoveredHandle and empty discovered ID must fail closed without alias delete, err=%v cb=%q", kind, err, emptyCbHandle)
			}
			mu.Lock()
			emptyPaths := append([]string(nil), deletePaths...)
			respIDOverride = ""
			getStatusOverride = http.StatusInternalServerError
			mu.Unlock()
			if len(emptyPaths) != 0 {
				t.Fatalf("%s Delete with empty discovered ID must send 0 DELETEs, got %v", kind, emptyPaths)
			}
			err = drv.Delete(ctx, tgt, provider.DeleteRequest{
				Instance:           inst,
				Rebuild:            true,
				OnDiscoveredHandle: func(h string) { emptyCbHandle = h },
			})
			if err == nil || emptyCbHandle != "" {
				t.Fatalf("%s Delete with OnDiscoveredHandle and GET 500 must fail closed, err=%v cb=%q", kind, err, emptyCbHandle)
			}
			mu.Lock()
			errPaths := append([]string(nil), deletePaths...)
			getStatusOverride = 0
			mu.Unlock()
			if len(errPaths) != 0 {
				t.Fatalf("%s Delete with GET 500 must send 0 DELETEs, got %v", kind, errPaths)
			}

			mu.Lock()
			handleExists = false
			mu.Unlock()
			if absent, err := ver.VerifyEphemeralAbsent(ctx, tgt, inst, handleID); err != nil || !absent {
				t.Fatalf("%s VerifyEphemeralAbsent(%q) after 404 = (%v,%v), want (true,nil)", kind, handleID, absent, err)
			}
		})
	}
}
