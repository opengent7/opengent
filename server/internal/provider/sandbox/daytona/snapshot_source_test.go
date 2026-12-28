package daytona

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/daytona/daytonatest"
)

func TestEnsureSnapshotSource(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"create", "conflict", "lost", "lost unregistered", "lost recorderless", "restart", "unregistered", "recorderless"} {
		for _, change := range []string{"valid", "other", "missing", "replaced", "gone", "failed", "removing", "org", "unbound", "version", "before init", "after init", "retry init", "retry token"} {
			if (strings.HasSuffix(path, "unregistered") || strings.HasSuffix(path, "recorderless")) && (change == "version" || change == "unbound") {
				continue
			}
			t.Run(path+"/"+change, func(t *testing.T) {
				t.Parallel()
				f := daytonatest.New()
				defer f.Close()
				target, _ := registryFixture(f.Endpoint())
				target.APIKey = daytonatest.Key
				req := provider.EnsureRequest{Instance: provider.Instance{ID: "ins_source", TenantID: target.TenantID}, Image: "example:v1", AllowCreateData: true}
				name, _, _, _ := SnapshotName(req.Image, "", req.Resources)
				snap := &daytonatest.Snapshot{ID: "original", Name: name, ImageName: req.Image, RegionID: "us", State: "active"}
				f.Snapshots[snap.ID] = snap
				reg := &retryRegistry{prior: sandbox.TemplateRegistration{Version: "v1", Bound: true, ResourceID: snap.ID, ResourceAccount: snapshotAccountDigest(f.OrgID), Status: "ready"}}
				d := Driver{HTTP: f.Client(), Templates: reg, PollInterval: time.Millisecond}
				if strings.HasSuffix(path, "unregistered") {
					reg.prior = sandbox.TemplateRegistration{}
				}
				if strings.HasSuffix(path, "recorderless") {
					d.Templates = nil
				}
				f.CreateConflictOnce = path == "conflict"
				if path == "restart" {
					req.AllowCreateData = false
					f.Sandboxes["sb"] = &daytonatest.Sandbox{ID: "sb", Name: SandboxName(req.Instance.ID), State: stateStopped, Snapshot: name, NetworkBlockAll: true, Labels: map[string]string{LabelInstance: req.Instance.ID, LabelTenant: target.TenantID}}
				}
				mutate := func() {
					f.Mu.Lock()
					defer f.Mu.Unlock()
					switch change {
					case "other", "missing":
						for _, sb := range f.Sandboxes {
							sb.Snapshot = "other"
							if change == "missing" {
								sb.Snapshot = ""
							}
						}
					case "replaced":
						snap.ID = "other"
					case "failed":
						snap.State = "build_failed"
					case "removing":
						snap.State = "removing"
					case "gone":
						delete(f.Snapshots, "original")
					case "org":
						f.OrgID = "other"
					case "unbound":
						reg.prior = sandbox.TemplateRegistration{}
					case "version":
						reg.prior.Version = "v2"
					}
				}
				if path == "restart" && change != "version" && change != "unbound" {
					mutate()
				}
				transport := d.HTTP.Transport
				attempts := 0
				lost := errors.New("lost create reply")
				d.HTTP = &http.Client{Transport: responseTransport(func(r *http.Request) (*http.Response, error) {
					if strings.HasSuffix(r.URL.Path, "/process/execute") {
						attempts++
						if change == "retry init" && attempts == 1 || change == "retry token" && attempts == 2 {
							f.Mu.Lock()
							snap.ID = "other"
							f.Mu.Unlock()
							return snapshotResponse(503, "")
						}
					}
					resp, err := transport.RoundTrip(r)
					if err != nil {
						return resp, err
					}
					if r.Method == "POST" && r.URL.Path == "/api/sandbox" {
						mutate()
						if strings.HasPrefix(path, "lost") {
							_ = resp.Body.Close()
							return nil, lost
						}
					}
					if path == "restart" && strings.HasPrefix(r.URL.Path, "/api/snapshots/") && (change == "version" || change == "unbound") {
						mutate()
					}
					f.Mu.Lock()
					defer f.Mu.Unlock()
					started := func() bool {
						for _, sb := range f.Sandboxes {
							if sb.State == stateStarted {
								return true
							}
						}
						return false
					}
					beforeInit := change == "before init" && r.Method == "GET" && r.URL.Path == "/api/sandbox/"+SandboxName(req.Instance.ID) && started()
					if beforeInit || change == "after init" && len(f.Execs) == 1 {
						snap.ID = "other"
					}
					return resp, err
				})}
				if strings.HasPrefix(path, "lost") {
					require.ErrorIs(t, d.EnsureWithToken(t.Context(), target, req, "fixture"), lost)
					require.Empty(t, f.Execs)
				}
				err := d.EnsureWithToken(t.Context(), target, req, "fixture")
				f.Mu.Lock()
				defer f.Mu.Unlock()
				if change == "valid" || strings.HasPrefix(path, "lost") && change == "version" {
					require.NoError(t, err)
					require.Len(t, f.Execs, 2)
					return
				}
				require.ErrorIs(t, err, sandbox.ErrTemplateIdentity)
				switch change {
				case "retry init", "after init":
					require.Equal(t, 1, attempts)
				case "retry token":
					require.Equal(t, 2, attempts)
				default:
					require.Zero(t, attempts)
				}
				if change == "after init" || change == "retry token" {
					require.Len(t, f.Execs, 1)
				} else {
					require.Empty(t, f.Execs)
				}
				for _, sb := range f.Sandboxes {
					require.Empty(t, sb.Token)
				}
				if path == "restart" && !strings.Contains(change, "init") && change != "retry token" {
					require.NotContains(t, f.Calls, "POST /api/sandbox/sb/start")
				}
			})
		}
	}
}

func TestSnapshotSourceBeforeCreate(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"id", "organization", "registration", "version", "missing", "inactive"} {
		t.Run(change, func(t *testing.T) {
			t.Parallel()
			f := daytonatest.New()
			defer f.Close()
			target, auth := registryFixture(f.Endpoint())
			target.APIKey = daytonatest.Key
			req := provider.EnsureRequest{Instance: provider.Instance{ID: "ins_source", TenantID: target.TenantID}, Image: "registry.example/team/runtime:v1", AllowCreateData: true, RegistryAuth: &auth}
			name, _, _, _ := SnapshotName(req.Image, "", req.Resources)
			snap := &daytonatest.Snapshot{ID: "original", Name: name, ImageName: req.Image, RegionID: "us", State: "active"}
			f.Snapshots[snap.ID] = snap
			reg := &retryRegistry{prior: sandbox.TemplateRegistration{Version: "v1", Bound: true, ResourceID: snap.ID, ResourceAccount: snapshotAccountDigest(f.OrgID), Status: "ready"}}
			transport := f.Client().Transport
			changed := false
			d := Driver{Templates: reg, PollInterval: time.Millisecond, HTTP: &http.Client{Transport: responseTransport(func(r *http.Request) (*http.Response, error) {
				resp, err := transport.RoundTrip(r)
				if r.Method == "POST" && r.URL.Path == "/api/docker-registry" {
					f.Mu.Lock()
					defer f.Mu.Unlock()
					changed = true
					switch change {
					case "id":
						snap.ID = "other"
					case "organization":
						f.OrgID = "other"
					case "registration":
						reg.prior = sandbox.TemplateRegistration{}
					case "version":
						reg.prior.Version = "v2"
					case "missing":
						delete(f.Snapshots, "original")
					case "inactive":
						snap.State = "inactive"
					}
				}
				return resp, err
			})}}
			err := d.EnsureWithToken(t.Context(), target, req, "fixture")
			f.Mu.Lock()
			defer f.Mu.Unlock()
			require.True(t, changed)
			require.ErrorIs(t, err, sandbox.ErrTemplateIdentity)
			require.NotContains(t, f.Calls, "POST /api/sandbox")
			require.Empty(t, f.Execs)
		})
	}
}

func TestStandaloneSnapshotSource(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"valid", "missing", "replaced", "removed", "organization", "registration", "label"} {
		t.Run(change, func(t *testing.T) {
			t.Parallel()
			f := daytonatest.New()
			defer f.Close()
			target, _ := registryFixture(f.Endpoint())
			target.APIKey = daytonatest.Key
			reg := &retryRegistry{}
			d := Driver{HTTP: f.Client(), Templates: reg, PollInterval: time.Millisecond}
			req := provider.EnsureRequest{
				Instance: provider.Instance{ID: "ins_source", TenantID: target.TenantID},
				Image:    "example:v1", AllowCreateData: true,
				Resources: provider.Resources{CPUMillis: 1800, MemoryBytes: 3 << 30, DiskBytes: 5 << 30},
			}
			require.NoError(t, d.Ensure(t.Context(), target, req))
			sb := f.ByName(SandboxName(req.Instance.ID))
			require.NotNil(t, sb)
			f.Mu.Lock()
			switch change {
			case "missing":
				sb.Snapshot = ""
			case "replaced":
				f.Snapshots[reg.prior.ResourceID].ID = "replaced"
			case "removed":
				delete(f.Snapshots, reg.prior.ResourceID)
			case "organization":
				f.OrgID = "other"
			case "registration":
				reg.prior = sandbox.TemplateRegistration{}
			case "label":
				sb.Labels["opengent.snapshot"] = "other"
			}
			f.Mu.Unlock()
			err := d.DeliverToken(t.Context(), target, req.Instance, "fixture")
			f.Mu.Lock()
			defer f.Mu.Unlock()
			if change == "valid" {
				require.NoError(t, err)
				require.Len(t, f.Execs, 2)
				require.Equal(t, "fixture", sb.Token)
			} else {
				require.ErrorIs(t, err, sandbox.ErrTemplateIdentity)
				require.Len(t, f.Execs, 1)
				require.Empty(t, sb.Token)
			}
		})
	}
}

func TestLegacyUnregisteredSnapshotRestart(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"active", "inactive", "missing source", "wrong source", "missing resource", "robot"} {
		t.Run(change, func(t *testing.T) {
			t.Parallel()
			f := daytonatest.New()
			defer f.Close()
			target, auth := registryFixture(f.Endpoint())
			target.APIKey = daytonatest.Key
			req := provider.EnsureRequest{Instance: provider.Instance{ID: "ins_legacy", TenantID: target.TenantID}, Image: "example:v1"}
			name, _, _, _ := SnapshotName(req.Image, "", req.Resources)
			snap := &daytonatest.Snapshot{ID: "legacy", Name: name, ImageName: req.Image, RegionID: "us", State: "active"}
			f.Snapshots[snap.ID] = snap
			sb := &daytonatest.Sandbox{
				ID: "sb", Name: SandboxName(req.Instance.ID), State: stateStopped, Snapshot: name, NetworkBlockAll: true,
				Labels: map[string]string{LabelInstance: req.Instance.ID, LabelTenant: target.TenantID},
			}
			f.Sandboxes[sb.ID] = sb
			switch change {
			case "inactive":
				snap.State = "inactive"
			case "missing source":
				sb.Snapshot = ""
			case "wrong source":
				sb.Snapshot = "other"
			case "missing resource":
				delete(f.Snapshots, snap.ID)
			case "robot":
				req.RegistryAuth = &auth
			}
			reg := &retryRegistry{}
			d := Driver{HTTP: f.Client(), Templates: reg, PollInterval: time.Millisecond}
			err := d.EnsureWithToken(t.Context(), target, req, "fixture")
			f.Mu.Lock()
			defer f.Mu.Unlock()
			require.Empty(t, reg.writes)
			require.Empty(t, f.Creates)
			if change == "active" || change == "inactive" {
				require.NoError(t, err)
				require.Len(t, f.Execs, 2)
				require.Equal(t, "fixture", sb.Token)
			} else {
				require.ErrorIs(t, err, sandbox.ErrTemplateIdentity)
				require.Empty(t, f.Execs)
				require.NotContains(t, f.Calls, "POST /api/sandbox/sb/start")
			}
		})
	}
}

func TestStartChecksSourceIdentityOnRefreshedSandbox(t *testing.T) {
	t.Parallel()
	f := daytonatest.New()
	defer f.Close()
	target, _ := registryFixture(f.Endpoint())
	target.APIKey = daytonatest.Key
	instID := "ins_refresh_source"
	name, _, _, _ := SnapshotName("example:v1", "", provider.Resources{})
	source := &sandbox.Template{Name: name, ResourceID: "snap-orig", ResourceAccount: snapshotAccountDigest(f.OrgID)}
	stale := &sandboxInfo{
		ID: "sb-1", Name: SandboxName(instID), State: stateStopped, Snapshot: name,
		Labels: map[string]string{LabelInstance: instID, LabelTenant: target.TenantID},
	}
	f.Sandboxes[stale.ID] = &daytonatest.Sandbox{
		ID: stale.ID, Name: stale.Name, State: "archived", Snapshot: "tampered-snapshot",
		NetworkBlockAll: true, Labels: map[string]string{LabelInstance: instID, LabelTenant: target.TenantID},
	}
	d := Driver{HTTP: f.Client(), PollInterval: time.Millisecond}
	_, err := d.start(t.Context(), target, stale, source)
	require.ErrorIs(t, err, sandbox.ErrTemplateIdentity)
	require.Contains(t, err.Error(), provider.CodeImagePrepareFailed)
}
