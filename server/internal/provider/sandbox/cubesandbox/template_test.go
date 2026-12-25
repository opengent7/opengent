package cubesandbox

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/e2bwire"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/e2bwire/e2bwiretest"
)

type cubeTransport struct{ http.Handler }

func (c cubeTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := req.Context().Err(); err != nil {
		return nil, err
	}
	response := httptest.NewRecorder()
	c.ServeHTTP(response, req)
	return response.Result(), nil
}

func templateDriver() (*e2bwiretest.Server, *Driver, sandbox.Target) {
	f := e2bwiretest.New(e2bwiretest.DialectCubeSandbox)
	d := &Driver{
		HTTP:  &http.Client{Transport: cubeTransport{f}},
		Allow: []string{"10.0.0.5:8443"}, PollInterval: time.Millisecond,
		Resolve: func(context.Context, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("10.0.0.5")}, nil
		},
	}
	return f, d, sandbox.Target{TenantID: "tnt_1", Driver: "cubesandbox", Hosting: "self-hosted", Endpoint: "https://cube.test", SandboxURL: "https://cube.test", APIKey: "key"}
}

type cubeRegistry struct {
	prior     sandbox.TemplateRegistration
	interrupt context.CancelFunc
	terminal  []sandbox.Template
	recordErr error
}

func (r *cubeRegistry) LookupSandboxTemplate(context.Context, sandbox.Target, sandbox.Template) (sandbox.TemplateRegistration, error) {
	return r.prior, nil
}

func (*cubeRegistry) ClaimSandboxTemplateBuild(context.Context, sandbox.Target, sandbox.Template) error {
	panic("POST /templates already starts the build")
}

func (r *cubeRegistry) RecordSandboxTemplate(_ context.Context, _ sandbox.Target, tpl sandbox.Template) error {
	if tpl.Status == "building" {
		r.prior = sandbox.TemplateRegistration{Version: "committed", Bound: true, ResourceID: tpl.ResourceID, BuildID: tpl.BuildID, Status: tpl.Status}
		r.interrupt()
		return nil
	}
	r.terminal = append(r.terminal, tpl)
	return r.recordErr
}

func TestCubeTemplateRecovery(t *testing.T) {
	for _, tc := range []struct {
		name, status                  string
		ensure, failBuild, failRecord bool
	}{
		{"ready", "ready", false, false, false},
		{"waiting", "building", true, false, false},
		{"failed", "failed", true, true, false},
		{"waiting_failed", "building", false, true, false},
		{"ready_registration_error", "ready", true, false, true},
		{"failed_registration_error", "failed", false, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, d, target := templateDriver()
			req := ensureReq("ins_retry")
			first, cancel := context.WithCancel(t.Context())
			defer cancel()
			reg := &cubeRegistry{interrupt: cancel}
			d.Templates = reg
			require.ErrorIs(t, d.Prepare(first, target, req.Image, req.Resources), context.Canceled)
			prior := reg.prior
			require.Equal(t, "building", prior.Status)
			remote := f.ByID(prior.ResourceID)
			require.NotNil(t, remote)
			remote.Status = tc.status
			f.BuildFails = tc.failBuild
			f.BuildBody = nil
			if tc.failRecord {
				reg.recordErr = sandbox.ErrTemplateIdentity
			}
			ctx, stop := context.WithTimeout(t.Context(), 500*time.Millisecond)
			defer stop()
			var err error
			if tc.ensure {
				err = d.Ensure(ctx, target, req)
			} else {
				err = d.Prepare(ctx, target, req.Image, req.Resources)
			}
			if tc.failRecord {
				require.ErrorIs(t, err, reg.recordErr)
			} else if tc.failBuild {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			require.Nil(t, f.BuildBody)
			require.Len(t, reg.terminal, 1)
			got := reg.terminal[0]
			require.Equal(t, &prior, got.Prior)
			require.Equal(t, prior.ResourceID, got.ResourceID)
			require.Equal(t, prior.BuildID, got.BuildID)
			if tc.failBuild {
				require.Equal(t, "failed", got.Status)
				require.NotEmpty(t, got.Error)
			} else {
				require.Equal(t, "ready", got.Status)
			}
			if tc.ensure && err == nil {
				require.Len(t, f.Created, 1)
			} else {
				require.Empty(t, f.Created)
			}
		})
	}
}

func TestCubeTemplateOwnership(t *testing.T) {
	for _, tc := range []struct {
		name, id, job   string
		bound, mismatch bool
	}{
		{"external", "", "", false, false},
		{"changed_config", "tpl", "job", true, false},
		{"bound_missing_id", "", "", true, true},
		{"replacement", "old", "job", true, true},
		{"different_build", "tpl", "old", true, true},
		{"invalid_build", "tpl", "../bad", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, d, target := templateDriver()
			req := ensureReq("ins_owner")
			name, _, _ := TemplateName(req.Image, req.Resources)
			f.Templates[name] = &e2bwiretest.Template{ID: "tpl", Build: "job", Status: "ready"}
			reg := &cubeRegistry{prior: sandbox.TemplateRegistration{Bound: tc.bound, ResourceID: tc.id, BuildID: tc.job}}
			if tc.name == "changed_config" {
				reg.prior.Status = "ready"
			} else if tc.id != "" {
				reg.prior.Status = "building"
			}
			d.Templates = reg
			err := d.Prepare(t.Context(), target, req.Image, req.Resources)
			if tc.mismatch {
				require.ErrorIs(t, err, sandbox.ErrTemplateIdentity)
			} else {
				require.NoError(t, err)
			}
			require.Empty(t, reg.terminal)
			require.Nil(t, f.BuildBody)
			if tc.name == "replacement" {
				require.ErrorIs(t, d.RemoveTemplate(t.Context(), target, sandbox.Template{Name: name, ResourceID: tc.id}), sandbox.ErrTemplateIdentity)
				require.Empty(t, f.Deleted)
			}
		})
	}
}

func TestCubeTemplateDetailMismatch(t *testing.T) {
	for _, field := range []string{"templateID", "jobID", "buildID"} {
		t.Run(field, func(t *testing.T) {
			f, d, target := templateDriver()
			req := ensureReq("ins_detail")
			name, _, _ := TemplateName(req.Image, req.Resources)
			f.Templates[name] = &e2bwiretest.Template{ID: "tpl", Build: "job", Status: "ready"}
			reg := &cubeRegistry{prior: sandbox.TemplateRegistration{
				Bound: true, ResourceID: "tpl", BuildID: "job", Status: "building",
			}}
			d.Templates = reg
			d.HTTP.Transport = cubeTransport{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/templates/tpl" {
					_, _ = fmt.Fprintf(w, `{"status":"ready","%s":"other"}`, field)
					return
				}
				f.ServeHTTP(w, r)
			})}
			require.ErrorIs(t, d.Prepare(t.Context(), target, req.Image, req.Resources), sandbox.ErrTemplateIdentity)
			require.Empty(t, reg.terminal)
			require.Nil(t, f.BuildBody)
		})
	}
}

func TestCubeTemplateDisk(t *testing.T) {
	for _, tc := range []struct {
		first, second int64
		prewarm       bool
	}{{10, 20, false}, {20, 10, false}, {20, 10, true}} {
		t.Run(fmt.Sprintf("%d_to_%d_prewarm_%t", tc.first, tc.second, tc.prewarm), func(t *testing.T) {
			f, d, target := templateDriver()
			req := ensureReq("ins_first")
			req.Resources.DiskBytes = tc.first << 30
			if tc.prewarm {
				require.NoError(t, d.Prepare(t.Context(), target, req.Image, req.Resources))
			} else {
				require.NoError(t, d.Ensure(t.Context(), target, req))
			}
			require.Equal(t, fmt.Sprintf("%dG", tc.first), f.BuildBody["writableLayerSize"])
			first := f.BuildBody["name"]
			f.BuildBody = nil
			req = ensureReq("ins_second")
			req.Resources.DiskBytes = tc.second << 30
			require.NoError(t, d.Ensure(t.Context(), target, req))
			require.Equal(t, fmt.Sprintf("%dG", tc.second), f.BuildBody["writableLayerSize"])
			second := f.BuildBody["name"]
			require.NotEqual(t, first, second)
			require.Equal(t, f.Templates[second.(string)].ID, f.Created[len(f.Created)-1]["templateID"])
			f.BuildBody = nil
			req.Resources.DiskBytes--
			require.NoError(t, d.Prepare(t.Context(), target, req.Image, req.Resources))
			require.Nil(t, f.BuildBody)
			require.Len(t, f.Templates, 2)
		})
	}
}

func TestCubeTemplateDiskBoundariesAndLegacyCleanup(t *testing.T) {
	f, d, target := templateDriver()
	req := ensureReq("ins_disk")
	legacy, _, _ := e2bwire.TemplateName(req.Image, req.Resources)
	f.Templates[legacy] = &e2bwiretest.Template{ID: "legacy", Status: "ready"}
	for _, tc := range []struct {
		bytes int64
		size  string
	}{
		{math.MinInt64, "1G"}, {0, "1G"}, {1, "1G"}, {1 << 30, "1G"}, {1<<30 + 1, "2G"}, {math.MaxInt64, "8589934592G"},
	} {
		req.Resources.DiskBytes = tc.bytes
		require.NoError(t, d.Prepare(t.Context(), target, req.Image, req.Resources))
		require.Equal(t, tc.size, f.BuildBody["writableLayerSize"])
	}
	require.Len(t, f.Templates, 4)
	tpl := sandbox.Template{Name: legacy, ResourceID: "legacy"}
	f.Sandboxes["busy"] = &e2bwiretest.Sandbox{ID: "busy", Template: "legacy", State: "running"}
	require.ErrorIs(t, d.RemoveTemplate(t.Context(), target, tpl), sandbox.ErrTemplateInUse)
	delete(f.Sandboxes, "busy")
	require.NoError(t, d.RemoveTemplate(t.Context(), target, tpl))
	require.Equal(t, []string{"legacy"}, f.Deleted)
	require.Len(t, f.Templates, 3)
}

func TestCubeBuildStatusCase(t *testing.T) {
	for _, status := range []string{"READY", "FAILED", "ERROR"} {
		t.Run(status, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			f, d, target := templateDriver()
			req := ensureReq("ins_case")
			name, _, _ := TemplateName(req.Image, req.Resources)
			f.Templates[name] = &e2bwiretest.Template{ID: "tpl", Build: "job", Status: "building"}
			reg := &cubeRegistry{prior: sandbox.TemplateRegistration{
				Bound: true, ResourceID: "tpl", BuildID: "job", Status: "building",
			}}
			d.Templates = reg
			d.HTTP.Transport = cubeTransport{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/templates/tpl/builds/job/status" {
					_, _ = fmt.Fprintf(w, `{"status":%q}`, status)
					return
				}
				f.ServeHTTP(w, r)
			})}
			err := d.Prepare(ctx, target, req.Image, req.Resources)
			require.NoError(t, ctx.Err())
			require.Len(t, reg.terminal, 1)
			if status == "READY" {
				require.NoError(t, err)
				require.Equal(t, "ready", reg.terminal[0].Status)
			} else {
				require.Error(t, err)
				require.Equal(t, "failed", reg.terminal[0].Status)
			}
		})
	}
}

func TestCubeTemplatePollIdentity(t *testing.T) {
	for _, field := range []string{"templateID", "jobID", "buildID"} {
		t.Run(field, func(t *testing.T) {
			f, d, target := templateDriver()
			req := ensureReq("ins_poll")
			name, _, _ := TemplateName(req.Image, req.Resources)
			f.Templates[name] = &e2bwiretest.Template{ID: "tpl", Build: "job", Status: "ready"}
			reg := &cubeRegistry{prior: sandbox.TemplateRegistration{Bound: true, ResourceID: "tpl", BuildID: "job", Status: "ready"}}
			d.Templates = reg
			var reads int
			d.HTTP.Transport = cubeTransport{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/templates/tpl" {
					reads++
					if reads == 1 {
						_, _ = fmt.Fprint(w, `{"status":"pending","templateID":"tpl","jobID":"job"}`)
					} else {
						_, _ = fmt.Fprintf(w, `{"status":"ready","%s":"other"}`, field)
					}
					return
				}
				f.ServeHTTP(w, r)
			})}
			err := d.Ensure(t.Context(), target, req)
			require.ErrorIs(t, err, sandbox.ErrTemplateIdentity)
			require.Empty(t, f.Created)
			require.Empty(t, reg.terminal)
			require.Nil(t, f.BuildBody)
		})
	}
}
