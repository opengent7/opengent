package daytona

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
)

func TestStopRequiresConfirmedState(t *testing.T) {
	for _, tc := range []struct {
		name, before, after              string
		allowAbsent, success, dispatched bool
	}{
		{"initial error", stateError, "", true, false, false},
		{"initial failed build", stateBuildFail, "", false, false, false},
		{"destroying", stateDestroying, "", true, false, false},
		{"busy then stopped", stateStarted, stateStopped, false, true, true},
		{"paused then archived", statePaused, stateArchived, false, true, true},
		{"busy then error", stateStarted, stateError, true, false, true},
		{"busy then failed build", stateStarted, stateBuildFail, true, false, true},
		{"destroying after dispatch", stateStarted, stateDestroying, true, false, true},
		{"destroyed", stateStarted, stateDestroyed, false, false, true},
		{"allowed destruction", stateStarted, stateDestroyed, true, true, true},
		{"already archived", stateArchived, "", false, true, false},
		{"transition timeout", "stopping", "", false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var posts atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "POST" {
					posts.Add(1)
					w.WriteHeader(http.StatusConflict)
					return
				}
				state := tc.before
				if posts.Load() > 0 {
					state = tc.after
				}
				_ = json.NewEncoder(w).Encode(sandboxInfo{ID: "sandbox", Name: "og-test", State: state, Labels: map[string]string{LabelInstance: "ins_test", LabelTenant: "tenant"}})
			}))
			defer srv.Close()
			d := Driver{HTTP: srv.Client(), PollInterval: time.Millisecond}
			tgt := sandbox.Target{Endpoint: srv.URL, TenantID: "tenant"}
			inst := provider.Instance{ID: "ins_test", TenantID: "tenant"}
			ctx, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
			defer cancel()
			err := d.Stop(ctx, tgt, provider.StopRequest{Instance: inst, AllowAbsent: tc.allowAbsent})
			if tc.success {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
				require.Equal(t, !tc.dispatched, errors.Is(err, provider.ErrStopNotDispatched))
			}
			require.Equal(t, tc.dispatched, posts.Load() == 1)
			stopped, known, err := d.IsStopped(t.Context(), tgt, inst)
			require.NoError(t, err)
			require.Equal(t, tc.success && tc.after != stateDestroyed, stopped && known)
		})
	}
}

func TestSandboxIdentityWhileStoppingAndDeleting(t *testing.T) {
	type observation struct{ id, state string }
	starting := observation{"old", "starting"}
	active := observation{"old", stateStarted}
	stopped := observation{"old", stateStopped}
	another := observation{"new", stateStarted}
	gone := observation{}
	for _, tc := range []struct {
		name                string
		delete              bool
		byName              []observation
		byID                observation
		allowAbsent         bool
		dispatched, success bool
	}{
		{"stop before dispatch", false, []observation{starting, another, {"new", stateStopped}}, gone, true, false, false},
		{"stop replacement stopped", false, []observation{active, {"new", stateStopped}}, gone, false, true, false},
		{"stop replacement archived", false, []observation{active, {"new", stateArchived}}, gone, false, true, false},
		{"stop replacement destroyed", false, []observation{active, {"new", stateDestroyed}}, gone, true, true, false},
		{"stop hidden before dispatch", false, []observation{starting, gone}, active, true, false, false},
		{"stop hidden after dispatch", false, []observation{active, gone}, active, true, true, false},
		{"stop wrong ID lookup", false, []observation{active, gone}, observation{"new", stateDestroyed}, true, true, false},
		{"stop confirmed absent", false, []observation{active, gone}, gone, true, true, true},
		{"stop requires state", false, []observation{active, gone}, gone, false, true, false},
		{"stop same", false, []observation{starting, active, stopped}, gone, false, true, true},
		{"delete before dispatch", true, []observation{starting, another, gone}, gone, false, false, false},
		{"delete replaced while waiting", true, []observation{active, another, gone}, gone, false, true, false},
		{"delete replaced with destroyed", true, []observation{active, {"new", stateDestroyed}}, gone, false, true, false},
		{"delete hidden before dispatch", true, []observation{starting, gone}, active, false, false, false},
		{"delete hidden after dispatch", true, []observation{active, gone}, active, false, true, false},
		{"delete already in progress", true, []observation{{"old", stateDestroying}, gone}, active, false, false, false},
		{"delete same", true, []observation{starting, active, gone}, gone, false, true, true},
		{"delete confirmed destroyed", true, []observation{active, gone}, observation{"old", stateDestroyed}, false, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var gets, sent, foreign atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					if r.URL.Path != "/sandbox/old" && r.URL.Path != "/sandbox/old/stop" {
						foreign.Add(1)
					}
					sent.Add(1)
					if r.Method == http.MethodPost {
						w.WriteHeader(http.StatusConflict)
					} else {
						w.WriteHeader(http.StatusAccepted)
					}
					return
				}
				item := tc.byID
				switch r.URL.Path {
				case "/sandbox/og-test":
					item = tc.byName[min(int(gets.Add(1))-1, len(tc.byName)-1)]
				case "/sandbox/old":
				default:
					t.Errorf("unexpected path %s", r.URL.Path)
				}
				if item == gone {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				_ = json.NewEncoder(w).Encode(sandboxInfo{ID: item.id, Name: "og-test", State: item.state, Labels: map[string]string{LabelInstance: "ins_test", LabelTenant: "tenant"}})
			}))
			defer srv.Close()
			d := Driver{HTTP: srv.Client(), PollInterval: time.Millisecond}
			target := sandbox.Target{Endpoint: srv.URL, TenantID: "tenant"}
			inst := provider.Instance{ID: "ins_test", TenantID: "tenant"}
			ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
			defer cancel()
			var err error
			if tc.delete {
				err = d.Delete(ctx, target, provider.DeleteRequest{Instance: inst})
			} else {
				err = d.Stop(ctx, target, provider.StopRequest{Instance: inst, AllowAbsent: tc.allowAbsent})
			}
			require.Zero(t, foreign.Load())
			if tc.dispatched {
				require.EqualValues(t, 1, sent.Load())
			} else {
				require.Zero(t, sent.Load())
			}
			if tc.success {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
				require.NotErrorIs(t, err, context.DeadlineExceeded)
				if !tc.delete {
					require.Equal(t, !tc.dispatched, errors.Is(err, provider.ErrStopNotDispatched))
				}
			}
		})
	}
}

func TestSandboxInvalidResourceID(t *testing.T) {
	for _, id := range []string{"", ".", "..", "a/b", "%2f", " padded", "x?query"} {
		t.Run(id, func(t *testing.T) {
			var writes atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					writes.Add(1)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				_ = json.NewEncoder(w).Encode(sandboxInfo{ID: id, Name: "og-test", State: stateStarted, Labels: map[string]string{LabelInstance: "ins_test", LabelTenant: "tenant"}})
			}))
			defer srv.Close()
			d := Driver{HTTP: srv.Client()}
			target := sandbox.Target{Endpoint: srv.URL, TenantID: "tenant"}
			inst := provider.Instance{ID: "ins_test", TenantID: "tenant"}
			require.ErrorIs(t, d.Stop(t.Context(), target, provider.StopRequest{Instance: inst}), provider.ErrStopNotDispatched)
			require.Error(t, d.Delete(t.Context(), target, provider.DeleteRequest{Instance: inst}))
			_, known, err := d.IsStopped(t.Context(), target, inst)
			require.Error(t, err)
			require.False(t, known)
			require.Zero(t, writes.Load())
		})
	}
}

func TestSandboxEphemeralIdentity(t *testing.T) {
	t.Run("tenant mismatch before lookup", func(t *testing.T) {
		driver := Driver{HTTP: &http.Client{Transport: responseTransport(func(*http.Request) (*http.Response, error) {
			t.Fatal("cross-tenant lookup")
			return nil, nil
		})}}
		inst := provider.Instance{ID: "ins_test", TenantID: "other"}
		for _, handle := range []string{"", SandboxName(inst.ID), "old"} {
			absent, err := driver.VerifyEphemeralAbsent(t.Context(), sandbox.Target{TenantID: "tenant"}, inst, handle)
			require.Error(t, err)
			require.False(t, absent)
		}
	})
	for _, tc := range []struct {
		name, handle, id, tenant string
		absent                   bool
	}{
		{"old resource gone", "old", "old", "tenant", true},
		{"same name replacement", "old", "other", "tenant", false},
		{"tenant changed", "old", "old", "other", false},
		{"invalid handle", "..", "", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/sandbox/old":
					_ = json.NewEncoder(w).Encode(sandboxInfo{
						ID: tc.id, Name: "og-test", State: stateDestroyed,
						Labels: map[string]string{LabelTenant: tc.tenant, LabelInstance: "ins_test"},
					})
				case "/sandbox/og-test":
					w.WriteHeader(http.StatusNotFound)
				default:
					t.Errorf("unexpected path %s", r.URL.Path)
					w.WriteHeader(http.StatusBadRequest)
				}
			}))
			defer srv.Close()
			d := Driver{HTTP: srv.Client()}
			target := sandbox.Target{Endpoint: srv.URL, TenantID: "tenant"}
			inst := provider.Instance{ID: "ins_test", TenantID: "tenant"}
			absent, err := d.VerifyEphemeralAbsent(t.Context(), target, inst, tc.handle)
			require.Equal(t, tc.absent, absent)
			if tc.absent {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
		})
	}
}

func TestSandboxIdentityWhileStarting(t *testing.T) {
	const image = "registry.example/runtime:v1"
	for _, mode := range []string{"create", "create invalid ID", "conflict", "conflict error", "starting", "start", "recover", "network", "network owner", "same", "concurrent start", "changed before start"} {
		t.Run(mode, func(t *testing.T) {
			snapshot, _, _, _ := SnapshotName(image, "", provider.Resources{})
			var reads, executions, starts int
			var unexpected []string
			d := Driver{PollInterval: time.Millisecond}
			d.HTTP = &http.Client{Transport: responseTransport(func(r *http.Request) (*http.Response, error) {
				sandboxResponse := func(id, state string) (*http.Response, error) {
					tenant := "tenant"
					networkUpdate := r.Method == http.MethodPost && mode == "network owner"
					if networkUpdate {
						tenant = "other"
					}
					body, err := json.Marshal(sandboxInfo{
						ID: id, State: state, Name: "og-test", Recoverable: true, Snapshot: snapshot, OrganizationID: "org",
						NetworkBlockAll: networkUpdate || (mode != "network" && mode != "network owner") || id != "old",
						ToolboxProxyURL: "https://local.invalid/toolbox",
						Labels:          map[string]string{LabelTenant: tenant, LabelInstance: "ins_test"},
					})
					require.NoError(t, err)
					return snapshotResponse(http.StatusOK, string(body))
				}
				switch r.Method + " " + r.URL.Path {
				case "GET /sandbox/og-test":
					reads++
					if reads > 1 && starts == 0 {
						switch mode {
						case "same", "start":
							return sandboxResponse("old", stateStopped)
						case "recover":
							return sandboxResponse("old", stateError)
						case "changed before start":
							snapshot = "other"
							return sandboxResponse("old", stateStopped)
						}
					}
					if reads == 1 {
						switch mode {
						case "create", "create invalid ID", "conflict", "conflict error":
							return snapshotResponse(404, "")
						case "start", "same", "concurrent start", "changed before start":
							return sandboxResponse("old", stateStopped)
						case "recover":
							return sandboxResponse("old", stateError)
						case "network", "network owner":
							return sandboxResponse("old", stateStarted)
						default:
							return sandboxResponse("old", "starting")
						}
					}
					if mode == "conflict" && reads == 2 {
						return sandboxResponse("old", "starting")
					}
					if mode == "conflict error" {
						return sandboxResponse("other", stateError)
					}
					if mode == "same" || mode == "concurrent start" {
						return sandboxResponse("old", stateStarted)
					}
					return sandboxResponse("other", stateStarted)
				case "GET /api-keys/current":
					return snapshotResponse(200, `{"organizationId":"org"}`)
				case "GET /snapshots/" + snapshot:
					return snapshotResponse(200, `{"id":"snap","state":"active","name":"`+snapshot+`"}`)
				case "POST /sandbox":
					switch mode {
					case "create invalid ID":
						return sandboxResponse("", "starting")
					case "conflict", "conflict error":
						return snapshotResponse(409, "")
					default:
						return sandboxResponse("old", "starting")
					}
				case "POST /sandbox/old/start", "POST /sandbox/old/recover":
					starts++
					return snapshotResponse(409, "")
				case "POST /sandbox/old/network-settings":
					if mode == "network owner" {
						return sandboxResponse("old", stateStarted)
					}
					return sandboxResponse("other", stateStarted)
				case "POST /toolbox/old/process/execute":
					executions++
					return snapshotResponse(200, `{"exitCode":0}`)
				}
				unexpected = append(unexpected, r.Method+" "+r.URL.Path)
				return snapshotResponse(400, "")
			})}
			ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
			defer cancel()
			target := sandbox.Target{Endpoint: "https://local.invalid", TenantID: "tenant"}
			req := provider.EnsureRequest{Image: image, Instance: provider.Instance{ID: "ins_test", TenantID: "tenant"}, AllowCreateData: true}
			err := d.Ensure(ctx, target, req)
			require.Empty(t, unexpected)
			switch mode {
			case "same", "start", "recover":
				require.Equal(t, 1, starts)
			case "concurrent start", "changed before start":
				require.Zero(t, starts)
			}
			if mode == "same" || mode == "concurrent start" {
				require.NoError(t, err)
				require.Equal(t, 1, executions)
			} else {
				require.Error(t, err)
				require.NotErrorIs(t, err, context.DeadlineExceeded)
				require.Zero(t, executions)
			}
		})
	}
}

func TestSandboxNetworkUpdateConfirmation(t *testing.T) {
	for _, tc := range []struct {
		name    string
		after   string
		success bool
	}{
		{"missing", "", false},
		{"replaced", "new", false},
		{"unchanged", "unrestricted", false},
		{"stopped", "stopped", false},
		{"confirmed", "old", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := sandboxInfo{
				ID: "old", Name: "og-test", State: stateStarted,
				Labels: map[string]string{LabelTenant: "tenant", LabelInstance: "ins_test"},
			}
			var updates, reads int
			d := Driver{HTTP: &http.Client{Transport: responseTransport(func(r *http.Request) (*http.Response, error) {
				switch r.Method + " " + r.URL.Path {
				case "POST /sandbox/old/network-settings":
					updates++
					return snapshotResponse(http.StatusNoContent, "")
				case "GET /sandbox/og-test":
					reads++
					if tc.after == "" {
						return snapshotResponse(http.StatusNotFound, "")
					}
					latest := before
					latest.NetworkBlockAll = tc.after != "unrestricted"
					if tc.after == "new" {
						latest.ID = "new"
					}
					if tc.after == "stopped" {
						latest.State = stateStopped
					}
					body, err := json.Marshal(latest)
					require.NoError(t, err)
					return snapshotResponse(http.StatusOK, string(body))
				case "GET /sandbox/old":
					return snapshotResponse(http.StatusNotFound, "")
				default:
					t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
					return nil, nil
				}
			})}}
			next, err := d.reconcile(t.Context(), sandbox.Target{Endpoint: "https://local.invalid", TenantID: "tenant"}, &before, platformEgress{})
			if tc.success {
				require.NoError(t, err)
				require.True(t, next.NetworkBlockAll)
				require.Equal(t, before.ID, next.ID)
			} else {
				require.Error(t, err)
				require.Nil(t, next)
			}
			require.Equal(t, 1, updates)
			require.Equal(t, 1, reads)
		})
	}
}

func TestRouterConfirmsDaytonaBootstrap(t *testing.T) {
	const image = "registry.example/runtime:v1"
	snapshot, _, _, _ := SnapshotName(image, "", provider.Resources{})
	for _, tc := range []struct {
		name                          string
		conflict, drift, rejectUpdate bool
		change                        string
		wantInit, wantDeliveries      int
		success                       bool
	}{
		{name: "conflict wrong snapshot", conflict: true, change: "source"},
		{name: "resume missing snapshot", change: "missing-source"},
		{name: "replaced snapshot before delivery", change: "delivery-source", wantInit: 1},
		{name: "resume", wantInit: 1, wantDeliveries: 1, success: true},
		{name: "conflict", conflict: true, wantInit: 1, wantDeliveries: 1, success: true},
		{name: "reconcile after conflict", conflict: true, drift: true, wantInit: 1, wantDeliveries: 1, success: true},
		{name: "policy rejected", conflict: true, drift: true, rejectUpdate: true},
		{name: "auto-stop ignored", conflict: true, drift: true, change: "ignored"},
		{name: "replaced after auto-stop", conflict: true, drift: true, change: "after-stop"},
		{name: "replaced on init retry", change: "init-retry", wantInit: 1},
		{name: "retry same sandbox", change: "same-retry", wantInit: 1, wantDeliveries: 2, success: true},
		{name: "expiry on resume", change: "resume-ttl"},
		{name: "new ID", change: "replaced", wantInit: 1},
		{name: "disappeared", change: "gone", wantInit: 1},
		{name: "stopped", change: "stopped", wantInit: 1},
		{name: "other tenant", change: "tenant", wantInit: 1},
		{name: "other instance", change: "instance", wantInit: 1},
		{name: "network drift", change: "network", wantInit: 1},
		{name: "expiry imposed", change: "ttl", wantInit: 1},
		{name: "automatic stop enabled", change: "autostop", wantInit: 1},
		{name: "replaced on retry", change: "retry", wantInit: 1, wantDeliveries: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target := sandbox.Target{ID: "target", TenantID: "tenant", Driver: "daytona", Hosting: "saas", Endpoint: "https://local.invalid"}
			inst := provider.Instance{ID: "ins_test", TenantID: target.TenantID, TargetID: target.ID}
			current := sandboxInfo{
				ID: "original", Name: SandboxName(inst.ID), State: stateStopped, Snapshot: snapshot, OrganizationID: "org",
				Labels:          map[string]string{LabelInstance: inst.ID, LabelTenant: target.TenantID},
				NetworkBlockAll: true, ToolboxProxyURL: target.Endpoint + "/toolbox",
			}
			switch tc.change {
			case "source":
				current.Snapshot = "other"
			case "missing-source":
				current.Snapshot = ""
			}
			var reads, inits, deliveries, other, networkWrites, stopWrites int
			respond := func() (*http.Response, error) {
				data, err := json.Marshal(current)
				if err != nil {
					return nil, err
				}
				return snapshotResponse(http.StatusOK, string(data))
			}
			driver := &Driver{PollInterval: time.Millisecond}
			driver.HTTP = &http.Client{Transport: responseTransport(func(r *http.Request) (*http.Response, error) {
				switch r.Method + " " + r.URL.Path {
				case "GET /sandbox/og-test":
					reads++
					if tc.conflict && reads == 1 {
						return snapshotResponse(http.StatusNotFound, "")
					}
					if inits > 0 {
						switch tc.change {
						case "delivery-source":
							current.Snapshot = "other"
						case "gone":
							return snapshotResponse(http.StatusNotFound, "")
						case "replaced":
							current.ID = "replacement"
						case "stopped":
							current.State = stateStopped
						case "tenant":
							current.Labels[LabelTenant] = "other"
						case "instance":
							current.Labels[LabelInstance] = "ins_other"
						case "network":
							current.NetworkBlockAll = false
						case "autostop":
							current.AutoStopInterval = 15
						case "ttl":
							current.AutoDestroyAt = "2030-01-01T00:00:00Z"
						}
					}
					return respond()
				case "GET /sandbox/original":
					return snapshotResponse(http.StatusNotFound, "")
				case "GET /api-keys/current":
					return snapshotResponse(200, `{"organizationId":"org"}`)
				case "GET /snapshots/" + snapshot:
					return snapshotResponse(200, `{"id":"snap","state":"active","name":"`+snapshot+`"}`)
				case "POST /sandbox":
					return snapshotResponse(http.StatusConflict, "")
				case "POST /sandbox/original/start":
					current.State = stateStarted
					if tc.change == "resume-ttl" {
						current.AutoDestroyAt = "2030-01-01T00:00:00Z"
					}
					if tc.drift {
						current.NetworkBlockAll = false
						current.AutoStopInterval = 15
					}
					return respond()
				case "POST /sandbox/original/network-settings":
					networkWrites++
					if tc.rejectUpdate {
						return snapshotResponse(http.StatusForbidden, "")
					}
					current.NetworkBlockAll = true
					return respond()
				case "POST /sandbox/original/autostop/0":
					stopWrites++
					if tc.change != "ignored" {
						current.AutoStopInterval = 0
					}
					if tc.change == "after-stop" {
						current.ID = "replacement"
					}
					return respond()
				case "POST /toolbox/original/process/execute":
					var body struct {
						Envs map[string]string `json:"envs"`
					}
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						return nil, err
					}
					if body.Envs[sandbox.TokenEnv] != "" {
						t.Error("token in bootstrap environment")
					}
					if body.Envs[tokenEnv] == "" {
						inits++
						if tc.change == "init-retry" {
							current.ID = "replacement"
							return snapshotResponse(http.StatusServiceUnavailable, "")
						}
					} else {
						deliveries++
						if tc.change == "same-retry" && deliveries == 1 {
							return snapshotResponse(http.StatusServiceUnavailable, "")
						}
						if tc.change == "retry" && deliveries == 1 {
							current.ID = "replacement"
							return snapshotResponse(http.StatusServiceUnavailable, "")
						}
					}
					return snapshotResponse(http.StatusOK, `{"exitCode":0}`)
				case "POST /toolbox/replacement/process/execute":
					other++
					return snapshotResponse(http.StatusOK, `{"exitCode":0}`)
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					return snapshotResponse(http.StatusBadRequest, "")
				}
			})}
			result := make(chan error, 1)
			router := sandbox.Router{
				Drivers: map[string]sandbox.Driver{"daytona": driver}, Logger: slog.New(slog.DiscardHandler), Timeout: time.Second,
				Lookup: func(context.Context, string, string) (sandbox.Target, error) { return target, nil },
				Report: func(_ context.Context, _ string, err error) error { result <- err; return nil },
			}
			req := provider.EnsureRequest{Instance: inst, Image: image, AllowCreateData: true, Env: map[string]string{sandbox.TokenEnv: "test-value"}}
			require.NoError(t, router.Ensure(t.Context(), req))
			select {
			case err := <-result:
				if tc.success {
					require.NoError(t, err)
				} else {
					require.Error(t, err)
					require.NotErrorIs(t, err, context.DeadlineExceeded)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("missing router report")
			}
			require.Zero(t, other)
			require.Equal(t, tc.wantInit, inits)
			require.Equal(t, tc.wantDeliveries, deliveries)
			if tc.drift {
				require.Equal(t, 1, networkWrites)
				if !tc.rejectUpdate {
					require.Equal(t, 1, stopWrites)
				}
			}
		})
	}
}
