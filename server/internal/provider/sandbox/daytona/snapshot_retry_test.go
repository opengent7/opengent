package daytona

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/daytona/daytonatest"
)

type retryRegistry struct {
	prior       sandbox.TemplateRegistration
	writes      []sandbox.Template
	lookups     int
	reject      bool
	refused     bool
	lookupError error
}

func (r *retryRegistry) LookupSandboxTemplate(_ context.Context, target sandbox.Target, _ sandbox.Template) (sandbox.TemplateRegistration, error) {
	r.lookups++
	if r.lookupError != nil {
		return sandbox.TemplateRegistration{}, r.lookupError
	}
	if target.ConfigurationRevision != 1 {
		return sandbox.TemplateRegistration{Bound: true, Version: r.prior.Version}, nil
	}
	return r.prior, nil
}

func (r *retryRegistry) ClaimSandboxTemplateBuild(context.Context, sandbox.Target, sandbox.Template) error {
	return sandbox.ErrTemplateIdentity
}

func (r *retryRegistry) RecordSandboxTemplate(_ context.Context, _ sandbox.Target, tpl sandbox.Template) error {
	if r.reject {
		r.refused = true
		return sandbox.ErrTemplateIdentity
	}
	r.writes = append(r.writes, tpl)
	r.prior = sandbox.TemplateRegistration{Version: "v1", Bound: true, ResourceAccount: tpl.ResourceAccount, ResourceID: tpl.ResourceID, BuildID: tpl.BuildID, Status: tpl.Status}
	return nil
}

func TestPrepareInterruptedSnapshot(t *testing.T) {
	const image = "example:v1"
	name, _, _, _ := SnapshotName(image, "", provider.Resources{})
	for _, tc := range []struct {
		name, first, poll, want, buildID string
		rotated, reject                  bool
		activations, deletes             int
	}{
		{name: "active", first: "active", want: "ready", buildID: "build-1"},
		{name: "pending active", first: "pending", poll: "active", want: "ready", buildID: "build-2"},
		{name: "inactive active", first: "inactive", poll: "active", want: "ready", activations: 1},
		{name: "pending inactive", first: "pending", poll: "inactive", want: "ready", activations: 1},
		{name: "error", first: "error", want: "failed", deletes: 1, buildID: "build-3"},
		{name: "build failed", first: "build_failed", want: "failed", deletes: 1},
		{name: "pending error", first: "pending", poll: "error", want: "failed", deletes: 1},
		{name: "inactive build failed", first: "inactive", poll: "build_failed", want: "failed", activations: 1, deletes: 1},
		{name: "replaced failed", first: "other-failed"},
		{name: "replaced inactive", first: "other", poll: "active"},
		{name: "replaced during poll", first: "pending", poll: "other"},
		{name: "rotated active", first: "active", rotated: true},
		{name: "rotated inactive", first: "inactive", poll: "active", rotated: true},
		{name: "rotated pending", first: "pending", poll: "inactive", rotated: true},
		{name: "rotated failed", first: "error", rotated: true},
		{name: "ready refused", first: "active", reject: true},
		{name: "write refused", first: "pending", poll: "error", reject: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reg := &retryRegistry{}
			target := sandbox.Target{Endpoint: "https://local.invalid", ConfigurationRevision: 1}
			interrupted, cancel := context.WithCancel(t.Context())
			defer cancel()
			var creates, activations, deletes int
			state := ""
			dto := func(id, state string) string { return fmt.Sprintf(`{"id":%q,"name":%q,"state":%q}`, id, name, state) }
			d := Driver{Templates: reg, PollInterval: time.Millisecond, HTTP: &http.Client{Transport: responseTransport(func(req *http.Request) (*http.Response, error) {
				switch req.Method + " " + req.URL.Path {
				case "GET /api-keys/current":
					return snapshotResponse(200, `{"organizationId":"org"}`)
				case "GET /snapshots/original":
					return snapshotResponse(404, "")
				case "GET /snapshots/" + name:
					if creates == 0 || deletes > 0 {
						return snapshotResponse(404, "")
					}
					if state == "" {
						cancel()
						return nil, interrupted.Err()
					}
					observed := state
					if state == "pending" || state == "inactive" {
						state = tc.poll
					}
					if observed == "other-failed" {
						return snapshotResponse(200, dto("replacement", "error"))
					}
					if observed == "other" {
						return snapshotResponse(200, dto("replacement", "inactive"))
					}
					return snapshotResponse(200, dto("original", observed))
				case "POST /snapshots":
					creates++
					return snapshotResponse(201, dto("original", "pending"))
				case "POST /snapshots/original/activate":
					activations++
					if state == "inactive" {
						state = "active"
					}
					return snapshotResponse(204, "")
				case "GET /sandbox":
					return snapshotResponse(200, `{"items":[]}`)
				case "DELETE /snapshots/original":
					deletes++
					return snapshotResponse(204, "")
				default:
					t.Fatalf("unexpected request %s %s", req.Method, req.URL.Path)
					return nil, nil
				}
			})}}
			require.ErrorIs(t, d.Prepare(interrupted, target, image, provider.Resources{}), context.Canceled)
			require.Len(t, reg.writes, 1)
			require.Equal(t, "building", reg.prior.Status)
			require.Equal(t, "original", reg.prior.ResourceID)
			reg.prior.BuildID = tc.buildID
			prior := reg.prior
			reg.reject = tc.reject
			if tc.rotated {
				target.ConfigurationRevision++
			}
			state = tc.first
			ctx, stop := context.WithTimeout(t.Context(), time.Second)
			defer stop()
			err := d.Prepare(ctx, target, image, provider.Resources{})
			require.Equal(t, 2, reg.lookups)
			require.Equal(t, tc.reject, reg.refused)
			require.Equal(t, 1, creates)
			require.Equal(t, tc.activations, activations)
			require.Equal(t, tc.deletes, deletes)
			if tc.want == "" {
				require.ErrorIs(t, err, sandbox.ErrTemplateIdentity)
				require.Len(t, reg.writes, 1)
				return
			}
			require.Len(t, reg.writes, 2)
			got := reg.writes[1]
			require.Equal(t, &prior, got.Prior)
			require.Equal(t, prior.ResourceID, got.ResourceID)
			require.Equal(t, prior.BuildID, got.BuildID)
			require.Equal(t, tc.want, got.Status)
			if tc.want == "ready" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, "no reason given")
				require.Contains(t, got.Error, "no reason given")
			}
		})
	}
}

func TestPrepareFailedSnapshotCleanup(t *testing.T) {
	const image = "example:v1"
	name, _, _, _ := SnapshotName(image, "", provider.Resources{})
	for _, mode := range []string{"interrupted", "references unavailable", "delete unavailable", "cancelled", "in use", "rotated", "replaced", "wrong image", "now active", "reactivated before delete", "removing", "missing"} {
		t.Run(mode, func(t *testing.T) {
			reg := &retryRegistry{prior: sandbox.TemplateRegistration{Bound: true, ResourceAccount: snapshotAccountDigest("org"), Status: "failed", ResourceID: "original", Version: "1"}}
			target := sandbox.Target{Endpoint: "https://local.invalid", ConfigurationRevision: 1}
			if mode == "rotated" {
				target.ConfigurationRevision++
			}
			var deletes, creates, reads int
			gone := mode == "missing"
			retry := false
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			dto := func(id, state, img string) string {
				return fmt.Sprintf(`{"id":%q,"name":%q,"state":%q,"imageName":%q}`, id, name, state, img)
			}
			d := Driver{Templates: reg, PollInterval: time.Millisecond, HTTP: &http.Client{Transport: responseTransport(func(req *http.Request) (*http.Response, error) {
				switch req.Method + " " + req.URL.Path {
				case "GET /snapshots/original":
					return snapshotResponse(404, "")
				case "GET /snapshots/" + name:
					reads++
					if creates > 0 {
						return snapshotResponse(200, dto("new", "active", image))
					}
					if gone {
						return snapshotResponse(404, "")
					}
					switch mode {
					case "replaced":
						return snapshotResponse(200, dto("other", "build_failed", image))
					case "wrong image":
						return snapshotResponse(200, dto("original", "build_failed", "other:v2"))
					case "now active":
						return snapshotResponse(200, dto("original", "active", image))
					case "reactivated before delete":
						if reads > 1 {
							return snapshotResponse(200, dto("original", "active", image))
						}
					case "removing":
						gone = true
						return snapshotResponse(200, dto("original", "removing", image))
					}
					return snapshotResponse(200, dto("original", "build_failed", image))
				case "GET /sandbox":
					if mode == "references unavailable" && !retry {
						return snapshotResponse(503, "")
					}
					if mode == "in use" {
						return snapshotResponse(200, `{"items":[{"state":"started"}]}`)
					}
					return snapshotResponse(200, `{"items":[]}`)
				case "DELETE /snapshots/original":
					deletes++
					if mode == "delete unavailable" && !retry {
						return snapshotResponse(503, "")
					}
					if mode == "cancelled" && !retry {
						cancel()
						return nil, ctx.Err()
					}
					gone = true
					return snapshotResponse(204, "")
				case "GET /api-keys/current":
					return snapshotResponse(200, `{"organizationId":"org"}`)
				case "POST /snapshots":
					require.True(t, gone)
					creates++
					return snapshotResponse(201, dto("new", "pending", image))
				default:
					t.Fatalf("unexpected request %s %s", req.Method, req.URL.Path)
					return nil, nil
				}
			})}}
			err := d.Prepare(ctx, target, image, provider.Resources{})
			switch mode {
			case "rotated", "replaced", "wrong image", "now active", "reactivated before delete", "in use":
				if mode == "in use" {
					require.ErrorIs(t, err, sandbox.ErrTemplateInUse)
				} else {
					require.ErrorIs(t, err, sandbox.ErrTemplateIdentity)
				}
				require.Zero(t, deletes)
				require.Zero(t, creates)
				require.Empty(t, reg.writes)
				return
			case "references unavailable", "delete unavailable", "cancelled":
				require.Error(t, err)
				require.Empty(t, reg.writes)
				require.Zero(t, creates)
				retry = true
				err = d.Prepare(t.Context(), target, image, provider.Resources{})
			}
			require.NoError(t, err)
			require.Equal(t, 1, creates)
			switch mode {
			case "missing", "removing":
				require.Zero(t, deletes)
			case "delete unavailable", "cancelled":
				require.Equal(t, 2, deletes)
			default:
				require.Equal(t, 1, deletes)
			}
			require.Len(t, reg.writes, 2)
			require.Equal(t, "new", reg.prior.ResourceID)
			require.Equal(t, "ready", reg.prior.Status)
		})
	}
}

func TestSnapshotBindingBeforeUse(t *testing.T) {
	const image = "example:v1"
	name, _, _, _ := SnapshotName(image, "", provider.Resources{})
	for _, tc := range []struct {
		name, status, first string
		conflict, sameImage bool
	}{
		{name: "building active", status: "building", first: "active"},
		{name: "building same image", status: "building", first: "active", sameImage: true},
		{name: "building pending", status: "building", first: "pending"},
		{name: "building removing", status: "building", first: "removing"},
		{name: "ready active", status: "ready", first: "active"},
		{name: "ready pending", status: "ready", first: "pending"},
		{name: "ready inactive", status: "ready", first: "inactive"},
		{name: "failed active", status: "failed", first: "active"},
		{name: "failed pending", status: "failed", first: "pending"},
		{name: "conflict after 404", status: "building", first: "active", conflict: true},
		{name: "ready conflict after 404", status: "ready", first: "active", conflict: true},
		{name: "failed conflict after 404", status: "failed", first: "active", conflict: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prior := sandbox.TemplateRegistration{Bound: true, ResourceAccount: snapshotAccountDigest("org"), ResourceID: "original", Status: tc.status, Version: "v1"}
			reg := &retryRegistry{prior: prior}
			target := sandbox.Target{Endpoint: "https://local.invalid", TenantID: "tenant", ConfigurationRevision: 1}
			var reads, mutations int
			d := Driver{Templates: reg, PollInterval: time.Millisecond}
			d.HTTP = &http.Client{Transport: responseTransport(func(r *http.Request) (*http.Response, error) {
				switch r.Method + " " + r.URL.Path {
				case "GET /sandbox/og-retry", "GET /snapshots/original":
					return snapshotResponse(404, "")
				case "GET /api-keys/current":
					return snapshotResponse(200, `{"organizationId":"org"}`)
				case "GET /snapshots/" + name:
					reads++
					if tc.conflict && reads == 1 {
						return snapshotResponse(404, "")
					}
					state := tc.first
					if reads > 1 {
						state = "active"
					}
					source := ""
					if tc.sameImage {
						source = image
					}
					return snapshotResponse(200, fmt.Sprintf(`{"id":"replacement","name":%q,"state":%q,"imageName":%q}`, name, state, source))
				case "POST /snapshots":
					require.True(t, tc.conflict)
					return snapshotResponse(409, "")
				default:
					mutations++
					return snapshotResponse(400, "")
				}
			})}
			req := provider.EnsureRequest{Image: image, Instance: provider.Instance{ID: "ins_retry", TenantID: target.TenantID}, AllowCreateData: true}
			ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
			defer cancel()
			err := d.Ensure(ctx, target, req)
			require.Zero(t, mutations, "replacement must never be activated, removed or used to create a sandbox")
			require.ErrorIs(t, err, sandbox.ErrTemplateIdentity)
			require.Empty(t, reg.writes)
			require.Equal(t, prior, reg.prior)
		})
	}
}

func TestSnapshotMissingName(t *testing.T) {
	const image = "example:v1"
	name, _, _, _ := SnapshotName(image, "", provider.Resources{})
	for _, mode := range []string{"ready", "building", "failed", "sweep", "sweep after delete", "sweep unavailable"} {
		t.Run(mode, func(t *testing.T) {
			prior := sandbox.TemplateRegistration{Bound: true, ResourceAccount: snapshotAccountDigest("org"), ResourceID: "original", Status: mode, Version: "v1"}
			reg := &retryRegistry{prior: prior}
			target := sandbox.Target{Endpoint: "https://local.invalid", ConfigurationRevision: 1}
			var creates, deletes, checks int
			remote := fmt.Sprintf(`{"name":%q,"id":"original","state":"active"}`, name)
			d := Driver{Templates: reg, PollInterval: time.Millisecond}
			d.HTTP = &http.Client{Transport: responseTransport(func(r *http.Request) (*http.Response, error) {
				switch r.Method + " " + r.URL.Path {
				case "GET /api-keys/current":
					return snapshotResponse(200, `{"organizationId":"org"}`)
				case "GET /snapshots/" + name:
					if mode == "sweep after delete" && deletes == 0 {
						return snapshotResponse(200, remote)
					}
					return snapshotResponse(404, "")
				case "GET /snapshots/original":
					checks++
					if mode == "sweep unavailable" {
						return snapshotResponse(503, "")
					}
					return snapshotResponse(200, remote)
				case "GET /sandbox":
					return snapshotResponse(200, `{"items":[]}`)
				case "DELETE /snapshots/original":
					deletes++
					return snapshotResponse(204, "")
				case "POST /snapshots":
					creates++
					return snapshotResponse(409, "")
				default:
					t.Fatalf("unexpected %s %s", r.Method, r.URL.Path)
					return nil, nil
				}
			})}
			var err error
			if strings.HasPrefix(mode, "sweep") {
				err = d.RemoveTemplate(t.Context(), target, sandbox.Template{ResourceID: prior.ResourceID, Name: name, Image: image})
			} else {
				err = d.Prepare(t.Context(), target, image, provider.Resources{})
			}
			require.Error(t, err)
			require.Zero(t, creates)
			require.Equal(t, 1, checks)
			if mode == "sweep after delete" {
				require.Equal(t, 1, deletes)
			} else {
				require.Zero(t, deletes)
			}
			require.Empty(t, reg.writes)
			require.Equal(t, prior, reg.prior)
		})
	}
}

func snapshotAccountDigest(org string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(org)))
}

func TestEnsureSnapshotOwnership(t *testing.T) {
	const image = "registry.example/team/runtime:v1"
	for _, mode := range []string{
		"first", "first unknown", "lookup failure", "account unavailable", "old unbound", "unregistered alias", "same organization", "same organization patch", "other organization", "other organization patch",
		"unknown organization", "unchanged key mismatch", "legacy", "legacy rotated", "replacement", "replacement inactive",
		"cleanup original", "cleanup replacement", "cleanup missing", "cleanup rotated", "restart other organization", "restart replacement", "restart unbound", "restart same organization",
	} {
		t.Run(mode, func(t *testing.T) {
			f := daytonatest.New()
			defer f.Close()
			target, auth := registryFixture(f.Endpoint())
			target.APIKey = daytonatest.Key
			req := provider.EnsureRequest{Image: image, Instance: provider.Instance{ID: "ins_test", TenantID: target.TenantID}, AllowCreateData: true, RegistryAuth: &auth}
			name, _, _, _ := SnapshotName(image, "", req.Resources)
			reg := &retryRegistry{prior: sandbox.TemplateRegistration{Version: "v1", Bound: true, ResourceID: "original", ResourceAccount: snapshotAccountDigest(f.OrgID), Status: "ready", CredentialChanged: true}}
			d := Driver{Templates: reg, HTTP: f.Client(), PollInterval: time.Millisecond}
			snap := &daytonatest.Snapshot{ID: "original", Name: name, ImageName: image, RegionID: "us", State: "active"}
			if strings.HasPrefix(mode, "first") {
				reg.prior = sandbox.TemplateRegistration{}
			} else if mode != "cleanup missing" && mode != "old unbound" {
				if strings.Contains(mode, "replacement") {
					snap.ID = "other"
				}
				if mode == "replacement inactive" {
					snap.State = "inactive"
				}
				f.Snapshots[snap.ID] = snap
			}
			if strings.HasPrefix(mode, "restart") {
				f.Sandboxes["sb"] = &daytonatest.Sandbox{ID: "sb", Name: SandboxName(req.Instance.ID), Snapshot: name, State: stateStarted, Labels: map[string]string{LabelTenant: target.TenantID, LabelInstance: req.Instance.ID}, NetworkBlockAll: true}
			}
			if strings.HasSuffix(mode, "patch") {
				f.Registries = []*daytonatest.Registry{{ID: "reg", Name: RegistryName(auth.Scope), URL: auth.Scope}}
			}
			switch mode {
			case "other organization", "other organization patch", "restart other organization", "unchanged key mismatch":
				f.OrgID = "org-2"
				reg.prior.CredentialChanged = mode != "unchanged key mismatch"
			case "old unbound":
				reg.prior = sandbox.TemplateRegistration{Version: "v1"}
			case "unregistered alias", "restart unbound":
				reg.prior = sandbox.TemplateRegistration{}
			case "account unavailable":
				transport := d.HTTP.Transport
				d.HTTP = &http.Client{Transport: responseTransport(func(r *http.Request) (*http.Response, error) {
					if r.URL.Path == "/api/api-keys/current" {
						return snapshotResponse(503, "")
					}
					return transport.RoundTrip(r)
				})}
			case "lookup failure":
				reg.lookupError = sandbox.ErrTemplateIdentity
			case "first unknown", "unknown organization":
				f.OrgID = ""
			case "legacy", "legacy rotated":
				reg.prior.ResourceAccount = ""
				reg.prior.CredentialChanged = mode == "legacy rotated"
			case "cleanup original", "cleanup replacement", "cleanup missing", "cleanup rotated":
				reg.prior = sandbox.TemplateRegistration{Bound: true, Version: "v1", CredentialChanged: mode == "cleanup rotated"}
			}
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			err := d.Ensure(ctx, target, req)
			f.Mu.Lock()
			defer f.Mu.Unlock()
			if mode == "restart same organization" {
				require.NoError(t, err)
				require.Empty(t, f.Creates)
				require.Len(t, f.Execs, 1)
				require.Empty(t, f.Registries)
				return
			}
			if mode == "first" || strings.HasPrefix(mode, "same organization") {
				require.NoError(t, err)
				require.Len(t, f.Creates, 1)
				require.Len(t, f.Execs, 1)
				account := slices.Index(f.Calls, "GET /api/api-keys/current")
				registry := slices.Index(f.Calls, "GET /api/docker-registry")
				require.True(t, account >= 0 && registry > account, "%v", f.Calls)
				if mode == "first" {
					require.Len(t, reg.writes, 2)
					require.Equal(t, snapshotAccountDigest(f.OrgID), reg.writes[1].ResourceAccount)
					require.Contains(t, f.Calls, "POST /api/docker-registry")
				} else if strings.HasSuffix(mode, "patch") {
					require.Contains(t, f.Calls, "PATCH /api/docker-registry/reg")
				}
				return
			}
			for _, call := range f.Calls {
				require.True(t, strings.HasPrefix(call, "GET "), "%v", f.Calls)
			}
			if mode == "account unavailable" {
				require.True(t, statusIs(err, http.StatusServiceUnavailable))
			} else {
				require.ErrorIs(t, err, sandbox.ErrTemplateIdentity)
			}
			require.Empty(t, reg.writes)
			require.Empty(t, f.Execs)
		})
	}
}
