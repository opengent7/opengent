package space

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/e2bwire"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/e2bwire/e2bwiretest"
)

type recorder struct {
	mu   sync.Mutex
	recs []sandbox.Template
}

func (r *recorder) RecordSandboxTemplate(_ context.Context, _ sandbox.Target, tpl sandbox.Template) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.recs = append(r.recs, tpl)
	return nil
}

func setup(t *testing.T) (*e2bwiretest.Server, *Driver, sandbox.Target, *recorder) {
	t.Helper()
	f := e2bwiretest.New(e2bwiretest.DialectSpace)
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	rec := &recorder{}
	d := &Driver{
		Allow: []string{"198.18.0.1:8443", "198.18.0.1:8444"}, PollInterval: time.Millisecond, TTL: 30 * time.Minute, Templates: rec,
		Resolve: func(context.Context, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("198.18.0.1")}, nil
		},
	}
	return f, d, sandbox.Target{TenantID: "tnt_1", Driver: "space", Hosting: "self-hosted", Endpoint: srv.URL, SandboxURL: srv.URL, APIKey: "key"}, rec
}

func ensureReq(id string) provider.EnsureRequest {
	return provider.EnsureRequest{
		Instance: provider.Instance{ID: id, TenantID: "tnt_1"}, Image: "docker.io/opengent/runtime:1.2.3",
		Resources: provider.Resources{CPUMillis: 1500, MemoryBytes: 2 << 30},
		Env:       map[string]string{"OPENGENT_INSTANCE_ID": id}, AllowCreateData: true,
	}
}

func TestSpaceLifecycleHostRoutingAndPause503(t *testing.T) {
	f, d, tgt, rec := setup(t)
	ctx := context.Background()

	assert.True(t, d.Check(ctx, tgt).OK())

	require.NoError(t, d.Ensure(ctx, tgt, ensureReq("ins_a")))
	require.Len(t, f.Starts, 1)
	assert.Equal(t, "49983-sb2.local.e2b.test", f.Starts[0].Host)
	assert.Contains(t, f.Starts[0].Args[1], "og_account agent 10001")
	assert.Equal(t, "ready", rec.recs[len(rec.recs)-1].Status)

	builds := len(f.BuildStarts)
	require.NoError(t, d.Ensure(ctx, tgt, ensureReq("ins_b")))
	assert.False(t, f.TemplateDetailHit, "space driver must not call unsupported GET /templates/{id}")
	assert.Len(t, f.BuildStarts, builds)
	assert.Len(t, f.Starts, 2)

	f.PauseBusy = true
	require.NoError(t, d.Stop(ctx, tgt, provider.StopRequest{Instance: provider.Instance{ID: "ins_a"}}))
	assert.Zero(t, f.HiddenLists)
	require.NoError(t, d.Ensure(ctx, tgt, ensureReq("ins_a")))
	assert.Len(t, f.Created, 2, "paused sandbox is resumed rather than recreated")

	f.HiddenLists = e2bwire.MissingPolls + 5
	require.ErrorContains(t, d.wire().WaitState(ctx, tgt, "ins_a", "paused", e2bwire.MissingPolls), "disappeared")
	f.HiddenLists = 1
	require.ErrorContains(t, d.wire().WaitState(ctx, tgt, "ins_a", "paused", 0), "disappeared")
	f.PauseBusy, f.HiddenLists = false, 0

	require.NoError(t, d.Renew(ctx, tgt, provider.Instance{ID: "ins_a"}))
	assert.Equal(t, []string{"sb2"}, f.Renewed)
	require.NoError(t, d.Delete(ctx, tgt, provider.DeleteRequest{Instance: provider.Instance{ID: "ins_a"}}))
}

func TestSpaceRejectsPrivateRegistryAuthAndCapabilities(t *testing.T) {
	_, d, tgt, _ := setup(t)
	caps := sandbox.CapabilitiesFor(d, tgt)
	assert.False(t, caps.CustomImage, "SPACE does not support private custom images")
	assert.Equal(t, provider.EgressTunnel, caps.Egress)
	assert.Equal(t, []string{provider.EgressTunnel}, sandbox.EgressModes(d))
	assert.Zero(t, caps.MaxRun)

	capped := sandbox.CapabilitiesFor(d, sandbox.Target{Driver: "space", Hosting: "self-hosted", Options: map[string]string{"session_cap": "4h"}})
	assert.Equal(t, 4*time.Hour, capped.MaxRun)

	_, isApplier := any(d).(sandbox.EgressApplier)
	assert.False(t, isApplier)
	_, isReapplier := any(d).(sandbox.TunnelEgressReapplier)
	assert.False(t, isReapplier)
	_, isRemover := any(d).(sandbox.TemplateRemover)
	assert.True(t, isRemover)
	assert.False(t, d.StopGenerationFenced())
	assert.Equal(t, "space", d.Descriptor().Driver)
	assert.Contains(t, startScript, "kill -HUP")
	for _, dir := range []string{"/var/lib/opengent-runtime", "/run/opengent/secrets", "/run/opengent/t3-ephemeral"} {
		assert.Contains(t, startScript, dir)
	}

	req := ensureReq("ins_priv")
	req.RegistryAuth = &provider.RegistryAuth{Username: "tnt_1.rrc_a", Password: "ogr_secret_password"}
	err := d.Ensure(context.Background(), tgt, req)
	require.Error(t, err)
	assert.True(t, strings.HasPrefix(err.Error(), provider.CodeImagePrepareFailed+":"))
}

func TestAccountScript(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	dir := t.TempDir()
	stub := `getent() { f="` + dir + `/$1"; grep -q "^$2:" "$f" || cut -d: -f3 "$f" | grep -qx "$2"; }
`
	script := stub + strings.ReplaceAll(accountScript, "/etc/", dir+"/")
	run := func(passwd, group string) (string, string) {
		require.NoError(t, os.WriteFile(filepath.Join(dir, "passwd"), []byte(passwd), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "group"), []byte(group), 0o600))
		for range 2 {
			out, err := exec.Command(sh, "-c", script).CombinedOutput() //nolint:gosec // 测试自己组装的脚本
			require.NoError(t, err, string(out))
		}
		p, _ := os.ReadFile(filepath.Join(dir, "passwd")) //nolint:gosec // 测试的临时目录
		g, _ := os.ReadFile(filepath.Join(dir, "group"))  //nolint:gosec // 测试的临时目录
		return string(p), string(g)
	}

	p, g := run("root:x:0:0:root:/root:/bin/bash\nuser:x:2000:2000::/home/user:/bin/bash\n", "root:x:0:\nuser:x:2000:\n")
	assert.Equal(t, "root:x:0:0:root:/root:/bin/bash\nuser:x:2000:2000::/home/user:/bin/bash\n"+
		"agent:x:10001:10001::/home/agent:/bin/bash\nog-runtime:x:10002:10002::/nonexistent:/usr/sbin/nologin\n", p)
	assert.Equal(t, "root:x:0:\nuser:x:2000:\nagent:x:10001:\nog-runtime:x:10002:\n", g)

	full := "root:x:0:0:root:/root:/bin/bash\nagent:x:10001:10001::/home/agent:/bin/bash\nog-runtime:x:10002:10002::/nonexistent:/usr/sbin/nologin\n"
	p, g = run(full, "root:x:0:\nagent:x:10001:\nog-runtime:x:10002:\n")
	assert.Equal(t, full, p)
	assert.Equal(t, "root:x:0:\nagent:x:10001:\nog-runtime:x:10002:\n", g)

	p, _ = run("root:x:0:0:root:/root:/bin/bash\nother:x:10001:10001::/home/other:/bin/sh\n", "root:x:0:\nother:x:10001:\n")
	assert.NotContains(t, p, "agent:")
	assert.Contains(t, p, "og-runtime:x:10002:")
}

func TestSpaceTemplateRemoverAndEphemeral(t *testing.T) {
	f, d, tgt, rec := setup(t)
	ctx := context.Background()
	req := ensureReq("ins_eph")
	req.Instance.DataClass = "ephemeral"
	require.NoError(t, d.Ensure(ctx, tgt, req))
	require.Len(t, f.Created, 1)
	assert.Equal(t, false, f.Created[0]["autoPause"])

	tpl := rec.recs[len(rec.recs)-1]
	require.ErrorIs(t, d.RemoveTemplate(ctx, tgt, tpl), sandbox.ErrTemplateInUse)

	absent, err := d.VerifyEphemeralAbsent(ctx, tgt, req.Instance, "sb2")
	require.NoError(t, err)
	assert.False(t, absent)

	require.NoError(t, d.Delete(ctx, tgt, provider.DeleteRequest{Instance: req.Instance}))
	absent, err = d.VerifyEphemeralAbsent(ctx, tgt, req.Instance, "sb2")
	require.NoError(t, err)
	assert.True(t, absent)

	require.NoError(t, d.RemoveTemplate(ctx, tgt, tpl))
	assert.Len(t, f.Deleted, 1)
}

func TestSpaceDeleteDuringPause(t *testing.T) {
	t.Parallel()
	for _, hidden := range []int{3, 4, e2bwire.MissingPolls} {
		t.Run(fmt.Sprintf("hidden_for_%d", hidden), func(t *testing.T) {
			t.Parallel()
			f, d, target, _ := setup(t)
			ctx := t.Context()
			req := ensureReq("ins_hidden")
			require.NoError(t, d.Ensure(ctx, target, req))
			require.NoError(t, d.Stop(ctx, target, provider.StopRequest{Instance: req.Instance}))

			for _, handle := range []string{"sb2", "", "previous"} {
				f.HiddenLists = hidden
				absent, err := d.VerifyEphemeralAbsent(ctx, target, req.Instance, handle)
				require.NoError(t, err)
				assert.False(t, absent, "hidden sandbox reported absent with handle %q", handle)
			}
			f.HiddenLists = hidden
			require.NoError(t, d.Delete(ctx, target, provider.DeleteRequest{Instance: req.Instance}))
			require.Empty(t, f.Sandboxes)
			require.NoError(t, d.Delete(ctx, target, provider.DeleteRequest{Instance: req.Instance}))
			absent, err := d.VerifyEphemeralAbsent(ctx, target, req.Instance, "sb2")
			require.NoError(t, err)
			require.True(t, absent)
		})
	}

	t.Run("interrupted verification", func(t *testing.T) {
		t.Parallel()
		f, d, target, _ := setup(t)
		req := ensureReq("ins_interrupt")
		require.NoError(t, d.Ensure(t.Context(), target, req))
		f.HiddenLists = e2bwire.MissingPolls
		d.PollInterval = 10 * time.Millisecond
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		defer cancel()
		require.ErrorIs(t, d.Delete(ctx, target, provider.DeleteRequest{Instance: req.Instance}), context.DeadlineExceeded)
		require.Len(t, f.Sandboxes, 1)
	})
}

type spaceRegistry struct {
	recorder
	claims int
}

func (r *spaceRegistry) LookupSandboxTemplate(context.Context, sandbox.Target, sandbox.Template) (sandbox.TemplateRegistration, error) {
	if len(r.recs) == 0 {
		return sandbox.TemplateRegistration{}, nil
	}
	last := r.recs[len(r.recs)-1]
	return sandbox.TemplateRegistration{Version: "observed", Bound: true, ResourceID: last.ResourceID, BuildID: last.BuildID, Status: last.Status}, nil
}

func (r *spaceRegistry) ClaimSandboxTemplateBuild(context.Context, sandbox.Target, sandbox.Template) error {
	r.claims++
	return nil
}

func TestSpaceRecoverRegisteredBuild(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"ready", "waiting", "building", "failed", "replaced", "different build", "unavailable"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			f, d, target, _ := setup(t)
			registry := &spaceRegistry{}
			d.Templates = registry
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			req := ensureReq("ins_recover")
			name, cpu, mem := TemplateName(req.Image, req.Resources)
			registry.recs = []sandbox.Template{{
				Name: name, Image: req.Image, CPUCount: cpu, MemoryMB: mem,
				ResourceID: "registered", BuildID: "original", Status: "building",
			}}
			build := &e2bwiretest.Template{ID: "registered", Build: "original", Status: mode}
			f.Templates[name] = build
			switch mode {
			case "replaced":
				build.ID, build.Status = "external", "ready"
			case "different build":
				build.Build, build.Status = "other", "building"
			case "unavailable":
				delete(f.Templates, name)
			}
			err := d.Prepare(ctx, target, req.Image, req.Resources)
			require.Zero(t, f.Seq)
			require.False(t, f.TemplateDetailHit)
			if mode == "waiting" {
				require.Len(t, f.BuildStarts, 1)
				require.Equal(t, 1, registry.claims)
			} else {
				require.Empty(t, f.BuildStarts)
			}
			switch mode {
			case "replaced", "different build", "unavailable":
				require.Error(t, err)
				require.Len(t, registry.recs, 1)
				return
			case "failed":
				require.Error(t, err)
				require.Len(t, registry.recs, 2)
				require.Equal(t, "failed", registry.recs[1].Status)
			default:
				require.NoError(t, err)
				require.Len(t, registry.recs, 2)
				require.Equal(t, "ready", registry.recs[1].Status)
			}
			rec := registry.recs[1]
			require.Equal(t, "registered", rec.ResourceID)
			require.Equal(t, "original", rec.BuildID)
			require.NotNil(t, rec.Prior)
			require.Equal(t, "observed", rec.Prior.Version)
		})
	}
}

func TestSpaceFailedBuildRetry(t *testing.T) {
	t.Parallel()
	for _, old := range []string{"failed", "error", "waiting", "building", "ready", "unknown", "mismatch", "unavailable", "missing", "legacy", "republished", "replaced", "alias unavailable"} {
		for _, next := range []string{"same", "different", "replay"} {
			t.Run(old+"/"+next, func(t *testing.T) {
				t.Parallel()
				req := ensureReq("ins_retry")
				name, _, _ := TemplateName(req.Image, req.Resources)
				original := sandbox.Template{Name: name, ResourceID: "a", BuildID: "j", Status: "failed"}
				if old == "legacy" {
					original.BuildID = ""
				}
				registry := &spaceRegistry{}
				registry.recs = []sandbox.Template{original}
				id, job := "a", "k"
				if next == "different" {
					id = "b"
				}
				if next == "replay" {
					job = "j"
				}
				var creates, starts, checks atomic.Int32
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch r.Method + " " + r.URL.Path {
					case "GET /templates/aliases/" + name:
						switch {
						case starts.Load() > 0:
							_, _ = fmt.Fprintf(w, `{"templateID":%q}`, id)
						case checks.Load() == 0:
							w.WriteHeader(404)
						case old == "republished":
							_, _ = io.WriteString(w, `{"templateID":"a"}`)
						case old == "replaced":
							_, _ = io.WriteString(w, `{"templateID":"b"}`)
						case old == "alias unavailable":
							w.WriteHeader(503)
						default:
							w.WriteHeader(404)
						}
					case "GET /templates/a/builds/j/status":
						if starts.Load() > 0 {
							_, _ = io.WriteString(w, `{"status":"ready"}`)
							return
						}
						checks.Add(1)
						switch old {
						case "unavailable":
							w.WriteHeader(503)
						case "missing", "republished", "replaced", "alias unavailable":
							w.WriteHeader(404)
						case "mismatch":
							_, _ = io.WriteString(w, `{"buildID":"other","status":"failed"}`)
						default:
							_, _ = fmt.Fprintf(w, `{"status":%q}`, old)
						}
					case "POST /v3/templates":
						creates.Add(1)
						_, _ = fmt.Fprintf(w, `{"templateID":%q,"buildID":%q}`, id, job)
					case "POST /v2/templates/" + id + "/builds/" + job:
						starts.Add(1)
						w.WriteHeader(204)
					case "GET /templates/" + id + "/builds/k/status":
						_, _ = io.WriteString(w, `{"status":"ready"}`)
					default:
						t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
					}
				}))
				defer srv.Close()
				d := Driver{HTTP: srv.Client(), Templates: registry}
				ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
				defer cancel()
				err := d.Prepare(ctx, sandbox.Target{Endpoint: srv.URL}, req.Image, req.Resources)
				retryable := old == "failed" || old == "error" || old == "waiting" || old == "missing"
				if retryable {
					assert.EqualValues(t, 1, creates.Load())
				} else {
					assert.Zero(t, creates.Load())
				}
				if retryable && (next == "same" || next == "different" && old == "missing") {
					require.NoError(t, err)
					require.EqualValues(t, 1, starts.Load())
					require.Equal(t, 1, registry.claims)
					require.Len(t, registry.recs, 3)
					for i, status := range []string{"building", "ready"} {
						rec := registry.recs[i+1]
						require.Equal(t, status, rec.Status)
						require.Equal(t, id, rec.ResourceID)
						require.Equal(t, "k", rec.BuildID)
					}
				} else {
					require.Error(t, err)
					require.Zero(t, starts.Load())
					require.Zero(t, registry.claims)
					require.Equal(t, []sandbox.Template{original}, registry.recs)
				}
			})
		}
	}
}
