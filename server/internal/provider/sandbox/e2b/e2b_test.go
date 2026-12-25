package e2b

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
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
	f := e2bwiretest.New(e2bwiretest.DialectE2B)
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	rec := &recorder{}
	d := &Driver{
		Allow: []string{"localhost:7443", "localhost:7444", "10.0.0.5:7445"}, PollInterval: time.Millisecond, TTL: 30 * time.Minute, Templates: rec,
		Resolve: fakeResolve,
	}
	return f, d, sandbox.Target{TenantID: "tnt_1", Driver: "e2b", Endpoint: srv.URL, APIKey: "key", SandboxURL: srv.URL}, rec
}

func ensureReq(id string) provider.EnsureRequest {
	return provider.EnsureRequest{
		Instance: provider.Instance{ID: id, TenantID: "tnt_1"}, Image: "registry.example.com/opengent/runtime:1.2.3",
		Resources: provider.Resources{CPUMillis: 1500, MemoryBytes: 2 << 30}, Env: map[string]string{"OPENGENT_INSTANCE_ID": id, "OPENGENT_BOOTSTRAP": "b"},
		AllowCreateData: true,
	}
}

func TestEnsureBuildsTemplateCreatesSandboxAndStartsInit(t *testing.T) {
	f, d, tgt, rec := setup(t)
	ctx := context.Background()
	require.NoError(t, d.Ensure(ctx, tgt, ensureReq("ins_a")))

	name, cpus, mem := TemplateName("registry.example.com/opengent/runtime:1.2.3", provider.Resources{CPUMillis: 1500, MemoryBytes: 2 << 30})
	assert.Equal(t, int64(2), cpus)
	assert.Equal(t, int64(2048), mem)
	require.Contains(t, f.Templates, name)
	require.Len(t, f.Created, 1)
	c := f.Created[0]
	assert.Equal(t, f.Templates[name].ID, c["templateID"])
	assert.Equal(t, true, c["autoPause"])
	assert.EqualValues(t, 1800, c["timeout"])
	assert.Equal(t, map[string]any{"denyOut": []any{"0.0.0.0/0"}, "allowOut": []any{"127.0.0.1", "10.0.0.5"}}, c["network"],
		"host names are allowed by their addresses only")
	assert.Equal(t, "ins_a", c["metadata"].(map[string]any)[e2bwire.MetaInstance])
	assert.NotContains(t, c, "envVars", "bootstrap variables go to og-init only")

	require.Len(t, f.Starts, 1)
	s := f.Starts[0]
	assert.Equal(t, "Basic cm9vdDo=", s.Auth, "og-init starts as root")
	assert.Equal(t, "tok-sb2", s.Token)
	assert.Empty(t, s.Env[sandbox.TokenEnv], "bootstrap token must stay out of the long-running envd process")
	assert.Equal(t, "file", s.Env["OPENGENT_TUNNEL_TOKEN_DELIVERY"])
	assert.Contains(t, s.Script, "og-init")
	assert.Equal(t, []string{"-c", e2bwire.BaseStartScript, "og-start", "127.0.0.1 localhost"}, s.Args, "the platform host name is pinned in /etc/hosts")
	assert.Equal(t, "b", s.Env["OPENGENT_BOOTSTRAP"])

	require.NotEmpty(t, rec.recs)
	assert.Equal(t, "building", rec.recs[0].Status)
	assert.Equal(t, "ready", rec.recs[len(rec.recs)-1].Status)

	builds := len(f.Templates)
	require.NoError(t, d.Ensure(ctx, tgt, ensureReq("ins_b")))
	assert.Len(t, f.Templates, builds)
	assert.Len(t, f.Created, 2)
}

func TestEnsureIsIdempotentAndResumesPaused(t *testing.T) {
	f, d, tgt, _ := setup(t)
	ctx := context.Background()
	require.NoError(t, d.Ensure(ctx, tgt, ensureReq("ins_a")))
	require.NoError(t, d.Ensure(ctx, tgt, ensureReq("ins_a")))
	assert.Len(t, f.Created, 1, "a running sandbox is kept")
	assert.Len(t, f.Starts, 2, "og-init is ensured again (the script skips a running one)")

	require.NoError(t, d.Stop(ctx, tgt, provider.StopRequest{Instance: provider.Instance{ID: "ins_a"}}))
	require.NoError(t, d.Stop(ctx, tgt, provider.StopRequest{Instance: provider.Instance{ID: "ins_a"}}), "stopping a paused sandbox is a no-op")
	for _, s := range f.Sandboxes {
		assert.Equal(t, "paused", s.State)
	}
	require.NoError(t, d.Ensure(ctx, tgt, ensureReq("ins_a")))
	assert.Len(t, f.Created, 1)
	for _, s := range f.Sandboxes {
		assert.Equal(t, "running", s.State)
	}
}

func TestRenewOnlyRunning(t *testing.T) {
	f, d, tgt, _ := setup(t)
	ctx := context.Background()
	inst := provider.Instance{ID: "ins_a"}
	require.NoError(t, d.Renew(ctx, tgt, inst), "no sandbox: nothing to renew")
	require.NoError(t, d.Ensure(ctx, tgt, ensureReq("ins_a")))
	require.NoError(t, d.Renew(ctx, tgt, inst))
	assert.Len(t, f.Renewed, 1)
	require.NoError(t, d.Stop(ctx, tgt, provider.StopRequest{Instance: inst}))
	require.ErrorIs(t, d.Renew(ctx, tgt, inst), sandbox.ErrSandboxPaused)
	assert.Len(t, f.Renewed, 1, "a paused sandbox is not renewed")
}

func TestSessionDeadline(t *testing.T) {
	f, d, tgt, _ := setup(t)
	ctx := context.Background()
	now := time.Date(2026, 10, 24, 8, 0, 0, 0, time.UTC)
	f.Now = func() time.Time { return now }
	inst := provider.Instance{ID: "ins_a"}
	tgt.Hosting = provider.HostingSaaS
	_, ok, err := d.SessionDeadline(ctx, tgt, inst)
	require.NoError(t, err)
	assert.False(t, ok, "no cap configured")
	assert.Zero(t, sandbox.CapabilitiesFor(d, tgt).MaxRun)

	d.SessionCap = 24 * time.Hour
	assert.Equal(t, 24*time.Hour, sandbox.CapabilitiesFor(d, tgt).MaxRun)
	_, ok, err = d.SessionDeadline(ctx, tgt, inst)
	require.NoError(t, err)
	assert.False(t, ok, "no sandbox")
	require.NoError(t, d.Ensure(ctx, tgt, ensureReq("ins_a")))
	deadline, ok, err := d.SessionDeadline(ctx, tgt, inst)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, now.Add(24*time.Hour), deadline)

	require.NoError(t, d.Stop(ctx, tgt, provider.StopRequest{Instance: inst}))
	_, ok, err = d.SessionDeadline(ctx, tgt, inst)
	require.NoError(t, err)
	assert.False(t, ok, "a paused sandbox has no running session")
	now = now.Add(3 * time.Hour)
	require.NoError(t, d.Ensure(ctx, tgt, ensureReq("ins_a")))
	deadline, ok, err = d.SessionDeadline(ctx, tgt, inst)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, now.Add(24*time.Hour), deadline, "resuming starts a new session")
	assert.Len(t, f.Created, 1, "reading the deadline never creates or resumes a sandbox")

	tgt.Options = map[string]string{OptionSessionCap: "1h"}
	deadline, ok, err = d.SessionDeadline(ctx, tgt, inst)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, now.Add(time.Hour), deadline, "the target's session_cap overrides the deployment default")
	tgt.Options = nil
	tgt.Hosting = provider.HostingSelfHosted
	f.Mu.Lock()
	lists := f.Lists
	f.Mu.Unlock()
	_, ok, err = d.SessionDeadline(ctx, tgt, inst)
	require.NoError(t, err)
	assert.False(t, ok, "self-hosted E2B has no session cap by default")
	f.Mu.Lock()
	assert.Equal(t, lists, f.Lists, "an uncapped target is not read from the platform")
	f.Mu.Unlock()
	tgt.Options = map[string]string{OptionSessionCap: "6h"}
	deadline, ok, err = d.SessionDeadline(ctx, tgt, inst)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, now.Add(6*time.Hour), deadline, "a self-hosted target can set its own cap")
}

func TestMaxRunFor(t *testing.T) {
	d := &Driver{SessionCap: 24 * time.Hour}
	for _, tc := range []struct {
		name    string
		hosting string
		opts    map[string]string
		want    time.Duration
	}{
		{"saas uses the deployment default", provider.HostingSaaS, nil, 24 * time.Hour},
		{"self-hosted has no cap by default", provider.HostingSelfHosted, nil, 0},
		{"no hosting is the driver default (self-hosted)", "", nil, 0},
		{"saas override", provider.HostingSaaS, map[string]string{OptionSessionCap: "1h"}, time.Hour},
		{"saas override to no cap", provider.HostingSaaS, map[string]string{OptionSessionCap: "0"}, 0},
		{"self-hosted override", provider.HostingSelfHosted, map[string]string{OptionSessionCap: "90m"}, 90 * time.Minute},
		{"invalid stored value falls back to the hosting default", provider.HostingSaaS, map[string]string{OptionSessionCap: "x"}, 24 * time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tgt := sandbox.Target{Driver: "e2b", Hosting: tc.hosting, Options: tc.opts}
			assert.Equal(t, tc.want, sandbox.CapabilitiesFor(d, tgt).MaxRun)
		})
	}
	assert.Zero(t, d.Capabilities().MaxRun, "the driver default hosting is self-hosted")
	assert.Zero(t, sandbox.CapabilitiesFor(&Driver{}, sandbox.Target{Hosting: provider.HostingSaaS}).MaxRun, "e2b_session_cap=0 disables the saas default")
}

func TestDelete(t *testing.T) {
	f, d, tgt, _ := setup(t)
	ctx := context.Background()
	require.NoError(t, d.Ensure(ctx, tgt, ensureReq("ins_a")))
	require.NoError(t, d.Delete(ctx, tgt, provider.DeleteRequest{Instance: provider.Instance{ID: "ins_a"}}))
	assert.Empty(t, f.Sandboxes)
	require.NoError(t, d.Delete(ctx, tgt, provider.DeleteRequest{Instance: provider.Instance{ID: "ins_a"}}))
}

func TestTemplateBuildFailure(t *testing.T) {
	f, d, tgt, rec := setup(t)
	f.BuildFails = true
	err := d.Ensure(context.Background(), tgt, ensureReq("ins_a"))
	require.ErrorContains(t, err, "image pull failed")
	assert.Empty(t, f.Created)
	assert.Equal(t, "failed", rec.recs[len(rec.recs)-1].Status)

	f.BuildFails = false
	require.NoError(t, d.Ensure(context.Background(), tgt, ensureReq("ins_a")))
	assert.Len(t, f.Created, 1)
}

func TestStartInitFailure(t *testing.T) {
	f, d, tgt, _ := setup(t)
	f.ExitCode = 1
	require.ErrorContains(t, d.Ensure(context.Background(), tgt, ensureReq("ins_a")), "exit status 1")
}

func TestCheck(t *testing.T) {
	_, d, tgt, _ := setup(t)
	ok := d.Check(context.Background(), tgt)
	assert.True(t, ok.Reachable && ok.Authorized)
	assert.Nil(t, ok.Limits, "E2B reports no account limits")
	wrong := tgt
	wrong.APIKey = "wrong"
	bad := d.Check(context.Background(), wrong)
	assert.True(t, bad.Reachable)
	assert.False(t, bad.Authorized)
	down := d.Check(context.Background(), sandbox.Target{Endpoint: "http://127.0.0.1:1", APIKey: "key"})
	assert.False(t, down.Reachable)
}

func TestEnvdURL(t *testing.T) {
	dom := func(s string) *string { return &s }
	w := (&Driver{}).wire()
	for _, tc := range []struct {
		name string
		tgt  sandbox.Target
		sess e2bwire.Session
		want string
	}{
		{"configured", sandbox.Target{Endpoint: "http://10.0.0.5:3000", SandboxURL: "http://10.0.0.5:3002/"}, e2bwire.Session{SandboxID: "s1"}, "http://10.0.0.5:3002"},
		{"cloud domain", sandbox.Target{Endpoint: "https://api.e2b.app"}, e2bwire.Session{SandboxID: "s1", Domain: dom("e2b.app")}, "https://sandbox.e2b.app"},
		{"cloud from endpoint", sandbox.Target{Endpoint: "https://api.e2b.app"}, e2bwire.Session{SandboxID: "s1"}, "https://sandbox.e2b.app"},
		{"other domain", sandbox.Target{Endpoint: "https://api.self.example.com"}, e2bwire.Session{SandboxID: "s1", Domain: dom("self.example.com")}, "https://49983-s1.self.example.com"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := w.EnvdURL(tc.tgt, tc.sess)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestE2BDoesNotFallBackToOtherPlatformDialects(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/v2/sandboxes"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[]`))
		case strings.HasPrefix(r.URL.Path, "/templates/aliases/"):
			w.WriteHeader(http.StatusNotFound)
		case r.URL.Path == "/v3/templates":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":404,"message":"not found"}`))
		case r.URL.Path == "/templates":
			t.Errorf("e2b must not fall back to CubeSandbox POST /templates")
			w.WriteHeader(http.StatusInternalServerError)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	d := &Driver{HTTP: srv.Client(), Allow: []string{"198.51.100.1:8444"}, PollInterval: time.Millisecond}
	err := d.Ensure(context.Background(), sandbox.Target{Driver: "e2b", Endpoint: srv.URL, APIKey: "key"}, ensureReq("ins_no_dialect"))
	require.ErrorContains(t, err, "404")
}

func TestEnsureAllowsInjectedPlatformAddrs(t *testing.T) {
	f, d, tgt, _ := setup(t)
	ctx := context.Background()
	req := ensureReq("ins_relay")
	req.Env[sandbox.EnrollEnv], req.Env[sandbox.HubEnv], req.Env[sandbox.CredentialEnv] = "203.0.113.7:8443", "203.0.113.7:8444", "203.0.113.7:8446"
	require.NoError(t, d.Ensure(ctx, tgt, req))
	require.Len(t, f.Created, 1)
	assert.Equal(t, map[string]any{"denyOut": []any{"0.0.0.0/0"}, "allowOut": []any{"203.0.113.7"}}, f.Created[0]["network"],
		"only the relay addresses are allowed")
	require.NoError(t, d.Ensure(ctx, tgt, req))
	assert.Len(t, f.Created, 1, "resuming keeps the sandbox and its egress rules")
}

func fakeResolve(_ context.Context, host string) ([]netip.Addr, error) {
	switch host {
	case "localhost":
		return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
	case "relay.example.com":
		return []netip.Addr{netip.MustParseAddr("203.0.113.7"), netip.MustParseAddr("::ffff:203.0.113.8"), netip.MustParseAddr("2001:db8::1")}, nil
	case "v6only.example.com":
		return []netip.Addr{netip.MustParseAddr("2001:db8::2")}, nil
	}
	return nil, fmt.Errorf("lookup %s: no such host", host)
}

func TestPlatformEgressNeverListsDomains(t *testing.T) {
	for _, tc := range []struct {
		name      string
		addrs     []string
		wantAllow []string
		wantPins  []string
		wantErr   string
	}{
		{"ip literals", []string{"203.0.113.7:8443", "203.0.113.7:8444", "[2001:db8::9]:8446"}, []string{"203.0.113.7", "2001:db8::9"}, nil, ""},
		{
			"host names become addresses and pins",
			[]string{"relay.example.com:8443", "relay.example.com:8444", "198.51.100.4:8446"},
			[]string{"203.0.113.7", "203.0.113.8", "198.51.100.4"},
			[]string{"203.0.113.7 relay.example.com"},
			"",
		},
		{"unresolvable host fails closed", []string{"missing.example.com:8443"}, nil, nil, "has no IPv4 address"},
		{"ipv6-only host fails closed", []string{"v6only.example.com:8443"}, nil, nil, "has no IPv4 address"},
		{"invalid host", []string{"bad host:8443"}, nil, nil, "invalid platform host"},
		{"no addresses", nil, nil, nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := &Driver{Resolve: fakeResolve}
			w := d.wire()
			eg, err := w.PlatformEgress(context.Background(), tc.addrs)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.wantAllow, eg.Allow)
			assert.Equal(t, tc.wantPins, eg.Pins)
			for _, a := range eg.Allow {
				_, perr := netip.ParseAddr(a)
				assert.NoError(t, perr, "allowOut must only contain addresses, got %q", a)
			}
			net := w.CreateBody("tpl", ensureReq("ins_x"), eg.Allow, nil)["network"].(map[string]any)
			assert.Equal(t, []string{"0.0.0.0/0"}, net["denyOut"])
			assert.NotContains(t, net, "dnsServers", "no domain is listed, so E2B opens no DNS server")
			assert.NotContains(t, net["allowOut"], "8.8.8.8")
		})
	}
}

func TestEnsureFailsWithoutPlatformAddress(t *testing.T) {
	f, d, tgt, _ := setup(t)
	req := ensureReq("ins_nodns")
	req.Env[sandbox.EnrollEnv], req.Env[sandbox.HubEnv] = "missing.example.com:8443", "missing.example.com:8444"
	require.ErrorContains(t, d.Ensure(context.Background(), tgt, req), "has no IPv4 address")
	assert.Empty(t, f.Created)
}

func TestResumeKeepsPinsBestEffort(t *testing.T) {
	f, d, tgt, _ := setup(t)
	ctx := context.Background()
	require.NoError(t, d.Ensure(ctx, tgt, ensureReq("ins_a")))
	d.Resolve = func(context.Context, string) ([]netip.Addr, error) { return nil, fmt.Errorf("resolver down") }
	require.NoError(t, d.Ensure(ctx, tgt, ensureReq("ins_a")))
	require.Len(t, f.Starts, 2)
	assert.Equal(t, []string{"-c", e2bwire.BaseStartScript, "og-start"}, f.Starts[1].Args)
}

func TestEgressSpecGuaranteesRedLine(t *testing.T) {
	spec := (&Driver{}).EgressSpec()
	assert.True(t, spec.PrivateDenied)
	assert.False(t, spec.DenyOverridesAllow)
	assert.True(t, spec.OpenResolver)
	assert.Equal(t, []uint16{80, 443}, spec.DomainPorts)
	assert.Equal(t, []string{provider.EgressTunnel}, sandbox.EgressModes(&Driver{}), "off unless the deployment enables it")
	assert.Equal(t, []string{provider.EgressTunnel, provider.EgressPlatform}, sandbox.EgressModes(&Driver{PlatformEgress: true}))
}

func platformPolicy() *provider.NativeEgress {
	return &provider.NativeEgress{Platform: []string{"relay.example.com:8443", "198.51.100.4:8446"}, AllowDomains: []string{"*.github.com", "registry.npmjs.org"}}
}

func TestEnsureCreatesWithPlatformPolicy(t *testing.T) {
	f, d, tgt, _ := setup(t)
	req := ensureReq("ins_p")
	req.Egress = platformPolicy()
	require.NoError(t, d.Ensure(context.Background(), tgt, req))
	require.Len(t, f.Created, 1)
	net := f.Created[0]["network"].(map[string]any)
	assert.Equal(t, []any{"0.0.0.0/0"}, net["denyOut"])
	assert.Equal(t, []any{"203.0.113.7", "203.0.113.8", "198.51.100.4", "*.github.com", "registry.npmjs.org"}, net["allowOut"])
	assert.Empty(t, f.Networks, "a new sandbox gets the policy at creation")
	require.Len(t, f.Starts, 1)
	assert.Equal(t, []string{"-c", e2bwire.BaseStartScript, "og-start", "203.0.113.7 relay.example.com"}, f.Starts[0].Args)
}

func TestResumeAppliesPolicyBeforeInit(t *testing.T) {
	f, d, tgt, _ := setup(t)
	ctx := context.Background()
	require.NoError(t, d.Ensure(ctx, tgt, ensureReq("ins_r")))
	require.NoError(t, d.Stop(ctx, tgt, provider.StopRequest{Instance: provider.Instance{ID: "ins_r"}}))
	f.Events = nil
	req := ensureReq("ins_r")
	req.Egress = platformPolicy()
	require.NoError(t, d.Ensure(ctx, tgt, req))
	require.Len(t, f.Networks, 1)
	sid := f.Starts[0].Sandbox
	assert.Equal(t, []string{"network:" + sid, "start:" + sid}, f.Events)
	assert.Equal(t, []any{"203.0.113.7", "203.0.113.8", "198.51.100.4", "*.github.com", "registry.npmjs.org"}, f.Networks[0].Body["allowOut"])
	assert.NotContains(t, f.Networks[0].Body, "dnsServers")

	require.NoError(t, d.Stop(ctx, tgt, provider.StopRequest{Instance: provider.Instance{ID: "ins_r"}}))
	f.NetworkFails = true
	starts := len(f.Starts)
	require.ErrorContains(t, d.Ensure(ctx, tgt, req), "update the network")
	assert.Len(t, f.Starts, starts, "og-init must not start with a stale policy")

	f.NetworkFails = false
	f.Networks = nil
	require.NoError(t, d.Ensure(ctx, tgt, ensureReq("ins_r")))
	assert.Empty(t, f.Networks)
}

func TestApplyEgress(t *testing.T) {
	f, d, tgt, _ := setup(t)
	ctx := context.Background()
	inst := provider.Instance{ID: "ins_s"}
	require.ErrorIs(t, d.ApplyEgress(ctx, tgt, inst, *platformPolicy()), sandbox.ErrNoRunningSandbox)
	require.NoError(t, d.Ensure(ctx, tgt, ensureReq("ins_s")))
	require.NoError(t, d.ApplyEgress(ctx, tgt, inst, *platformPolicy()))
	require.Len(t, f.Networks, 1)
	assert.Equal(t, f.Starts[0].Sandbox, f.Networks[0].Sandbox)
	assert.Equal(t, []any{"0.0.0.0/0"}, f.Networks[0].Body["denyOut"])

	minimal := provider.NativeEgress{Platform: []string{"198.51.100.4:8446"}, Minimal: true}
	require.NoError(t, d.ApplyEgress(ctx, tgt, inst, minimal))
	assert.Equal(t, []any{"198.51.100.4"}, f.Networks[1].Body["allowOut"])

	bad := provider.NativeEgress{Platform: []string{"missing.example.com:8443"}}
	require.ErrorContains(t, d.ApplyEgress(ctx, tgt, inst, bad), "has no IPv4 address")
	assert.Len(t, f.Networks, 2)

	f.NetworkFails = true
	require.Error(t, d.ApplyEgress(ctx, tgt, inst, *platformPolicy()))

	require.NoError(t, d.Stop(ctx, tgt, provider.StopRequest{Instance: inst}))
	require.ErrorIs(t, d.ApplyEgress(ctx, tgt, inst, *platformPolicy()), sandbox.ErrNoRunningSandbox)
}

func TestIsStoppedTransientEmptyListingIsUnknown(t *testing.T) {
	ctx := context.Background()
	f := e2bwiretest.New(e2bwiretest.DialectE2B)
	srv := httptest.NewServer(f)
	defer srv.Close()

	d := &Driver{HTTP: srv.Client(), PollInterval: time.Millisecond, Allow: []string{"198.51.100.1:8444"}}
	tgt := sandbox.Target{TenantID: "tnt_1", ID: "tgt_1", Driver: "e2b", Endpoint: srv.URL, SandboxURL: srv.URL, APIKey: "key"}
	inst := provider.Instance{ID: "ins_transient", TenantID: "tnt_1", TargetID: "tgt_1"}

	require.NoError(t, d.Ensure(ctx, tgt, ensureReq(inst.ID)))
	require.Len(t, f.Sandboxes, 1)

	stopped, known, err := d.IsStopped(ctx, tgt, inst)
	require.NoError(t, err)
	assert.False(t, stopped)
	assert.True(t, known)

	f.Mu.Lock()
	f.HiddenLists = 3
	f.Mu.Unlock()
	for i := range 3 {
		stopped, known, err = d.IsStopped(ctx, tgt, inst)
		require.NoError(t, err)
		assert.False(t, stopped, "empty listing %d must not confirm stopped", i+1)
		assert.False(t, known, "empty listing %d must report unknown", i+1)
	}

	require.NoError(t, d.Stop(ctx, tgt, provider.StopRequest{Instance: inst}))
	stopped, known, err = d.IsStopped(ctx, tgt, inst)
	require.NoError(t, err)
	assert.True(t, stopped)
	assert.True(t, known)
	assert.Len(t, f.Sandboxes, 1, "must not duplicate sandbox")

	resumeReq := ensureReq(inst.ID)
	resumeReq.AllowCreateData = false
	require.NoError(t, d.Ensure(ctx, tgt, resumeReq))
	require.Len(t, f.Sandboxes, 1)

	f.Mu.Lock()
	f.HiddenLists = 2
	f.Mu.Unlock()
	require.NoError(t, d.Stop(ctx, tgt, provider.StopRequest{Instance: inst}))
	for _, s := range f.Sandboxes {
		assert.Equal(t, "paused", s.State, "Stop must wait out transient empty listings and actually pause the sandbox")
	}

	f.Mu.Lock()
	f.HiddenLists = 1
	f.Mu.Unlock()
	err = d.Ensure(ctx, tgt, resumeReq)
	require.ErrorIs(t, err, ErrSandboxMissing)
	assert.Len(t, f.Sandboxes, 1, "Ensure with AllowCreateData=false must never create a duplicate sandbox")

	require.NoError(t, d.Ensure(ctx, tgt, resumeReq))
	assert.Len(t, f.Sandboxes, 1)

	require.NoError(t, d.Stop(ctx, tgt, provider.StopRequest{AttemptID: "op_dedup.1", Instance: inst}))
	for _, s := range f.Sandboxes {
		assert.Equal(t, "paused", s.State)
	}
	require.NoError(t, d.Ensure(ctx, tgt, resumeReq))
	for _, s := range f.Sandboxes {
		assert.Equal(t, "running", s.State)
	}
	require.NoError(t, d.Stop(ctx, tgt, provider.StopRequest{AttemptID: "op_dedup.1", Instance: inst}))
	for _, s := range f.Sandboxes {
		assert.Equal(t, "running", s.State, "delayed duplicate Stop with same AttemptID must NOT pause resumed sandbox")
	}

	f.Mu.Lock()
	f.HiddenLists = 4
	f.Mu.Unlock()
	require.NoError(t, d.Stop(ctx, tgt, provider.StopRequest{AttemptID: "op_hidden4.1", Instance: inst}))
	for _, s := range f.Sandboxes {
		assert.Equal(t, "paused", s.State, "Stop must wait out 4 empty listings and actually pause the running sandbox")
	}
	require.NoError(t, d.Ensure(ctx, tgt, resumeReq))
	f.Mu.Lock()
	f.HiddenLists = e2bwire.MissingPolls + 5
	f.Mu.Unlock()
	err = d.Stop(ctx, tgt, provider.StopRequest{AttemptID: "op_hidden_many.1", Instance: inst})
	require.ErrorIs(t, err, ErrSandboxMissing, "persistent empty listing with AllowAbsent=false must NOT return false nil success")
	require.ErrorIs(t, err, provider.ErrStopNotDispatched, "pre-pause missing sandbox error must carry ErrStopNotDispatched (v29 P2)")
	f.Mu.Lock()
	f.HiddenLists = 0
	f.Mu.Unlock()
	for _, s := range f.Sandboxes {
		assert.Equal(t, "running", s.State)
	}

	f.Mu.Lock()
	f.HiddenLists = e2bwire.MissingPolls + 5
	f.Mu.Unlock()
	cctx, ccancel := context.WithTimeout(ctx, 2*d.wire().Interval())
	err = d.Stop(cctx, tgt, provider.StopRequest{AttemptID: "op_hidden_cancel.1", Instance: inst})
	ccancel()
	require.ErrorIs(t, err, provider.ErrStopNotDispatched, "ctx cancellation during pre-pause re-poll must carry ErrStopNotDispatched")
	require.ErrorIs(t, err, context.DeadlineExceeded)
	f.Mu.Lock()
	f.HiddenLists = 0
	f.Mu.Unlock()

	f.Mu.Lock()
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	f.Now = func() time.Time { return now }
	for _, s := range f.Sandboxes {
		s.Started = now
	}
	f.Mu.Unlock()
	runBeforeStop, ok, err := d.CurrentRunID(ctx, tgt, inst)
	require.NoError(t, err)
	require.True(t, ok)
	require.NoError(t, d.Stop(ctx, tgt, provider.StopRequest{AttemptID: "op_cross.1", Instance: inst, ExpectedRunID: runBeforeStop}))
	f.Mu.Lock()
	now = now.Add(5 * time.Second)
	f.Mu.Unlock()
	require.NoError(t, d.Ensure(ctx, tgt, resumeReq))
	drvB := &Driver{HTTP: d.HTTP, PollInterval: d.PollInterval, Resolve: d.Resolve}
	err = drvB.Stop(ctx, tgt, provider.StopRequest{AttemptID: "op_cross.1", Instance: inst, ExpectedRunID: runBeforeStop})
	require.ErrorIs(t, err, provider.ErrStaleStop, "second driver carrying prior ExpectedRunID must reject late Stop")
	for _, s := range f.Sandboxes {
		assert.Equal(t, "running", s.State, "resumed sandbox must remain running after stale second-driver Stop")
	}
	err = drvB.Stop(ctx, tgt, provider.StopRequest{
		AttemptID: "op_cross_fence.1",
		Instance:  inst,
		AllowStop: func(context.Context) (bool, error) { return false, nil },
	})
	require.ErrorIs(t, err, provider.ErrStaleStop)
	for _, s := range f.Sandboxes {
		assert.Equal(t, "running", s.State, "AllowStop=false must prevent pausing resumed sandbox")
	}

	f.Mu.Lock()
	tOld := now.Add(10 * time.Second)
	for _, s := range f.Sandboxes {
		s.Started = tOld
		s.State = "paused"
	}
	f.Mu.Unlock()
	err = d.wire().WaitStateSince(ctx, tgt, inst.ID, "paused", 0, now)
	require.ErrorIs(t, err, ErrPauseSupersededRun, "pausing a newer run generation must return ErrPauseSupersededRun")
	require.False(t, errors.Is(err, provider.ErrStaleStop), "post-pause supersession must NOT return pre-mutation ErrStaleStop")
	require.False(t, errors.Is(err, provider.ErrStopNotDispatched), "post-pause supersession must NOT return ErrStopNotDispatched")

	f.Mu.Lock()
	for _, s := range f.Sandboxes {
		s.Started = tOld
		s.State = "running"
	}
	f.Mu.Unlock()
	err = d.wire().WaitStateSince(ctx, tgt, inst.ID, "paused", 0, now)
	require.ErrorIs(t, err, ErrPauseSupersededRun, "running newer generation must NOT be reported as nil Stop success")
	require.False(t, errors.Is(err, provider.ErrStaleStop))
	require.False(t, errors.Is(err, provider.ErrStopNotDispatched))

	f.Mu.Lock()
	for _, s := range f.Sandboxes {
		s.Started = time.Time{}
		s.State = "running"
	}
	f.Mu.Unlock()
	drvMissing := &Driver{HTTP: d.HTTP, PollInterval: d.PollInterval, Resolve: d.Resolve}
	err = drvMissing.Stop(ctx, tgt, provider.StopRequest{
		AttemptID:     "op_missing_started.1",
		Instance:      inst,
		ExpectedRunID: runBeforeStop,
	})
	require.ErrorIs(t, err, provider.ErrStopNotDispatched, "missing startedAt must refuse pause with ErrStopNotDispatched")
	f.Mu.Lock()
	for _, s := range f.Sandboxes {
		assert.Equal(t, "running", s.State, "missing startedAt must not pause sandbox")
	}
	f.Mu.Unlock()
}

func TestE2BEphemeralDescriptorAndUnfencedStop(t *testing.T) {
	f, d, tgt, _ := setup(t)
	ctx := context.Background()
	assert.Equal(t, "e2b", d.Descriptor().Driver)
	assert.True(t, d.Descriptor().SupportsEphemeral)
	assert.False(t, d.StopGenerationFenced())

	req := ensureReq("ins_eph")
	req.Instance.DataClass = "ephemeral"
	req.Env[sandbox.TokenEnv] = "ogi_e2b_tok"
	require.NoError(t, d.Ensure(ctx, tgt, req))
	require.Len(t, f.Created, 1)
	assert.Equal(t, false, f.Created[0]["autoPause"])
	rawCreate, _ := json.Marshal(f.Created[0])
	assert.NotContains(t, string(rawCreate), "ogi_e2b_tok")
	assert.Empty(t, f.Starts[0].Env[sandbox.TokenEnv])
	require.NoError(t, d.DeliverToken(ctx, tgt, req.Instance, "ogi_e2b_tok"))

	absent, err := d.VerifyEphemeralAbsent(ctx, tgt, req.Instance, f.Starts[0].Sandbox)
	require.NoError(t, err)
	assert.False(t, absent)

	require.NoError(t, d.Delete(ctx, tgt, provider.DeleteRequest{Instance: req.Instance}))
	absent, err = d.VerifyEphemeralAbsent(ctx, tgt, req.Instance, f.Starts[0].Sandbox)
	require.NoError(t, err)
	assert.True(t, absent)
}

type recoveryRegistry struct {
	prior     sandbox.TemplateRegistration
	records   []sandbox.Template
	failWrite bool
}

func (r *recoveryRegistry) LookupSandboxTemplate(context.Context, sandbox.Target, sandbox.Template) (sandbox.TemplateRegistration, error) {
	return r.prior, nil
}

func (r *recoveryRegistry) ClaimSandboxTemplateBuild(context.Context, sandbox.Target, sandbox.Template) error {
	return nil
}

func (r *recoveryRegistry) RecordSandboxTemplate(_ context.Context, _ sandbox.Target, tpl sandbox.Template) error {
	r.records = append(r.records, tpl)
	if r.failWrite {
		return sandbox.ErrTemplateIdentity
	}
	return nil
}

func TestTemplateInterruptedFailure(t *testing.T) {
	for _, tc := range []struct {
		name, status, local, newJob string
		rejectWrite                 bool
	}{
		{"error", "error", "building", "", false},
		{"failed", "failed", "building", "", false},
		{"write rejected", "failed", "building", "", true},
		{"retry on owned template", "failed", "failed", "retry", false},
		{"replayed build", "failed", "failed", "job", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reg := &recoveryRegistry{prior: sandbox.TemplateRegistration{
				ResourceID: "tpl", BuildID: "job", Bound: true, Status: tc.local,
			}, failWrite: tc.rejectWrite}
			var creates, starts int
			d := &Driver{Templates: reg, HTTP: &http.Client{Transport: responseTransport(func(r *http.Request) (*http.Response, error) {
				var raw string
				switch {
				case strings.HasPrefix(r.URL.Path, "/templates/aliases/"):
					raw = `{"templateID":"tpl"}`
				case r.URL.Path == "/templates/tpl":
					raw = fmt.Sprintf(`{"builds":[{"buildID":"job","status":%q}]}`, tc.status)
				case r.URL.Path == "/templates/tpl/builds/job/status":
					raw = fmt.Sprintf(`{"buildID":"job","status":%q,"reason":{"message":"pull failed"}}`, tc.status)
				case r.URL.Path == "/v3/templates":
					creates++
					raw = fmt.Sprintf(`{"templateID":"tpl","buildID":%q}`, tc.newJob)
				case r.URL.Path == "/v2/templates/tpl/builds/retry":
					starts++
				case r.URL.Path == "/templates/tpl/builds/retry/status":
					raw = `{"buildID":"retry","status":"ready"}`
				default:
					t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
				}
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(raw))}, nil
			})}}
			err := d.Prepare(t.Context(), sandbox.Target{Endpoint: "https://e2b.test"}, "image", provider.Resources{})
			if tc.local == "building" {
				require.Zero(t, creates)
				require.Zero(t, starts)
				require.ErrorContains(t, err, "pull failed")
				if tc.rejectWrite {
					require.ErrorIs(t, err, sandbox.ErrTemplateIdentity)
				}
				require.Len(t, reg.records, 1)
				require.Equal(t, "failed", reg.records[0].Status)
				require.Equal(t, "tpl", reg.records[0].ResourceID)
				require.Equal(t, "job", reg.records[0].BuildID)
				return
			}
			require.Equal(t, 1, creates)
			if tc.newJob == "job" {
				require.ErrorIs(t, err, sandbox.ErrTemplateIdentity)
				require.Empty(t, reg.records)
				require.Zero(t, starts)
				return
			}
			require.NoError(t, err)
			require.Equal(t, 1, starts)
			require.Len(t, reg.records, 2)
			require.Equal(t, "retry", reg.records[0].BuildID)
			require.Equal(t, "ready", reg.records[1].Status)
		})
	}
}
