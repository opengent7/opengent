package daytona_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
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
	"github.com/opengent7/opengent/server/internal/provider/sandbox/daytona"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/daytona/daytonatest"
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

func (r *recorder) last() sandbox.Template {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.recs[len(r.recs)-1]
}

func fakeResolve(_ context.Context, host string) ([]netip.Addr, error) {
	switch host {
	case "platform.example.com":
		return []netip.Addr{netip.MustParseAddr("2001:db8::7"), netip.MustParseAddr("203.0.113.7"), netip.MustParseAddr("203.0.113.8")}, nil
	case "moved.example.com":
		return []netip.Addr{netip.MustParseAddr("198.51.100.9")}, nil
	case "meta.example.com":
		return []netip.Addr{netip.MustParseAddr("169.254.169.254")}, nil
	}
	return nil, fmt.Errorf("lookup %s: no such host", host)
}

func setup(t *testing.T) (*daytonatest.Server, *daytona.Driver, sandbox.Target, *recorder) {
	t.Helper()
	f := daytonatest.New()
	t.Cleanup(f.Close)
	rec := &recorder{}
	d := &daytona.Driver{
		Allow: []string{"203.0.113.10:8443"}, HTTP: f.Client(), PollInterval: time.Millisecond, Templates: rec, Resolve: fakeResolve,
	}
	tgt := sandbox.Target{
		ID: "tgt_1", TenantID: "tnt_1", Driver: "daytona", Hosting: "saas", Endpoint: f.Endpoint(), APIKey: daytonatest.Key,
		Options: map[string]string{"region": "eu"},
	}
	return f, d, tgt, rec
}

const image = "registry.cn-hangzhou.aliyuncs.com/opengent/runtime:1.4.0"

func ensureReq(id string) provider.EnsureRequest {
	return provider.EnsureRequest{
		AttemptID: "op_1.1",
		Instance:  provider.Instance{ID: id, TenantID: "tnt_1", TargetID: "tgt_1"}, Image: image,
		Resources: provider.Resources{CPUMillis: 2000, MemoryBytes: 4 << 30, DiskBytes: 8 << 30},
		Env: map[string]string{
			"OPENGENT_INSTANCE_ID": id, sandbox.TokenEnv: "ogi_first",
			sandbox.EnrollEnv: "platform.example.com:8443", sandbox.HubEnv: "platform.example.com:8444", sandbox.CredentialEnv: "203.0.113.20:8446",
		},
		AllowCreateData: true,
	}
}

func TestEnsureCreatesSnapshotAndSandboxAndStartsInit(t *testing.T) {
	f, d, tgt, rec := setup(t)
	ctx := context.Background()
	require.NoError(t, d.Ensure(ctx, tgt, ensureReq("ins_01ABC")))

	name, cpus, mem, disk := daytona.SnapshotName(image, "eu", provider.Resources{CPUMillis: 2000, MemoryBytes: 4 << 30, DiskBytes: 8 << 30})
	assert.Equal(t, []int64{2, 4, 8}, []int64{cpus, mem, disk})
	require.Len(t, f.SnapshotCreates, 1)
	sc := f.SnapshotCreates[0]
	assert.Equal(t, name, sc["name"])
	assert.Equal(t, image, sc["imageName"])
	assert.Equal(t, []any{"sleep", "infinity"}, sc["entrypoint"], "og-init is started by the driver, not by Daytona's entrypoint session")
	assert.EqualValues(t, 2, sc["cpu"])
	assert.EqualValues(t, 4, sc["memory"])
	assert.EqualValues(t, 8, sc["disk"])
	assert.Equal(t, "eu", sc["regionId"])
	assert.Equal(t, "building", rec.recs[0].Status)
	assert.Equal(t, "ready", rec.last().Status)
	assert.EqualValues(t, 4096, rec.last().MemoryMB)

	require.Len(t, f.Creates, 1)
	c := f.Creates[0]
	assert.Equal(t, "og-01abc", c["name"])
	assert.Equal(t, name, c["snapshot"])
	assert.EqualValues(t, 0, c["autoStopInterval"], "OpenGent's idle policy decides hibernation")
	assert.EqualValues(t, -1, c["autoDeleteInterval"])
	assert.EqualValues(t, 10080, c["autoArchiveInterval"])
	assert.Equal(t, false, c["public"])
	assert.Equal(t, "eu", c["target"])
	account := sha256.Sum256([]byte(f.OrgID))
	source := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%s\x00%x\x00false", name, rec.last().ResourceID, account)))
	assert.Equal(t, map[string]any{"opengent.instance": "ins_01ABC", "opengent.tenant": "tnt_1", "opengent.snapshot": fmt.Sprintf("%x", source)}, c["labels"])
	assert.Equal(t, "203.0.113.7/32,203.0.113.20/32", c["networkAllowList"], "platform addresses only, by IPv4")
	assert.NotContains(t, c, "domainAllowList", "no domain rules: they would need DNS inside the sandbox")
	assert.NotContains(t, c, "networkBlockAll")
	assert.NotContains(t, c, "env", "bootstrap variables are not stored on the sandbox")
	assert.NotContains(t, c, "ttlMinutes")

	sb := f.ByName("og-01abc")
	require.NotNil(t, sb)
	assert.Equal(t, "started", sb.State)
	assert.True(t, sb.InitRunning)
	assert.Equal(t, 1, sb.InitStarts)
	assert.Equal(t, []string{"203.0.113.7 platform.example.com"}, sb.Hosts, "the platform host name is pinned to the allowed address")
	init := f.Execs[len(f.Execs)-1]
	assert.Empty(t, init.Env[sandbox.TokenEnv], "bootstrap tokens never reach the long-running og-init process")
	assert.Equal(t, "file", init.Env["OPENGENT_TUNNEL_TOKEN_DELIVERY"])
	assert.Contains(t, init.Command, "setsid")
	assert.Contains(t, init.Command, "mount -t tmpfs", "the instance identity stays off the archived filesystem")

	require.NoError(t, d.Ensure(ctx, tgt, ensureReq("ins_02DEF")))
	assert.Len(t, f.SnapshotCreates, 1)
	assert.Len(t, f.Creates, 2)
}

func TestEnsureIsIdempotent(t *testing.T) {
	f, d, tgt, _ := setup(t)
	ctx := context.Background()
	req := ensureReq("ins_01ABC")
	require.NoError(t, d.Ensure(ctx, tgt, req))
	require.NoError(t, d.Ensure(ctx, tgt, req))
	assert.Len(t, f.Creates, 1)
	sb := f.ByName("og-01abc")
	assert.Equal(t, 1, sb.InitStarts, "a running og-init is not started twice")
}

func TestHibernateStopRedeliversTokenThroughRouter(t *testing.T) {
	f, d, tgt, _ := setup(t)
	results := make(chan error, 4)
	r := &sandbox.Router{
		Drivers: map[string]sandbox.Driver{"daytona": d},
		Lookup:  func(context.Context, string, string) (sandbox.Target, error) { return tgt, nil },
		Report:  func(_ context.Context, _ string, err error) error { results <- err; return nil },
		Timeout: 30 * time.Second, Logger: discard(),
	}
	caps := sandbox.CapabilitiesFor(d, tgt)
	assert.Equal(t, provider.HibernateStop, caps.Hibernate)
	assert.Equal(t, provider.PersistenceDisk, caps.Persistence)
	assert.Equal(t, provider.HostingSaaS, caps.Hosting)
	wait := func() error {
		select {
		case err := <-results:
			return err
		case <-time.After(20 * time.Second):
			return errors.New("timed out")
		}
	}
	req := ensureReq("ins_01ABC")
	require.NoError(t, r.Ensure(context.Background(), req))
	require.NoError(t, wait())
	sb := f.ByName("og-01abc")
	f.Mu.Lock()
	assert.Equal(t, "ogi_first", sb.Token)
	f.Mu.Unlock()

	require.NoError(t, r.Stop(context.Background(), provider.StopRequest{AttemptID: "op_2.1", Instance: req.Instance}))
	require.NoError(t, wait())
	f.Mu.Lock()
	assert.Equal(t, "stopped", sb.State)
	assert.False(t, sb.InitRunning)
	assert.Empty(t, sb.Token, "the token was on tmpfs")
	f.Mu.Unlock()

	req.AttemptID, req.AllowCreateData = "op_3.1", false
	req.Env[sandbox.TokenEnv] = "ogi_second"
	require.NoError(t, r.Ensure(context.Background(), req))
	require.NoError(t, wait())
	f.Mu.Lock()
	defer f.Mu.Unlock()
	assert.Equal(t, "started", sb.State)
	assert.Equal(t, 2, sb.InitStarts, "og-init starts again after the cold start")
	assert.Equal(t, "ogi_second", sb.Token, "the token of this start is delivered")
	assert.Len(t, f.Creates, 1, "waking starts the same sandbox")
	var initEnvs []string
	for _, e := range f.Execs {
		if strings.Contains(e.Command, "og-init") {
			initEnvs = append(initEnvs, e.Env[sandbox.TokenEnv])
		}
	}
	assert.Equal(t, []string{"", ""}, initEnvs, "Router strips OPENGENT_TUNNEL_TOKEN before Ensure and delivers via TokenDeliverer")
}

func TestEnsureRefusesToRecreateMissingSandbox(t *testing.T) {
	f, d, tgt, _ := setup(t)
	req := ensureReq("ins_01ABC")
	req.AllowCreateData = false
	err := d.Ensure(context.Background(), tgt, req)
	require.ErrorIs(t, err, daytona.ErrSandboxMissing)
	assert.Empty(t, f.Creates)
	assert.Empty(t, f.SnapshotCreates)
}

func TestEnsureStartsArchivedAndRecoversErrors(t *testing.T) {
	f, d, tgt, _ := setup(t)
	ctx := context.Background()
	req := ensureReq("ins_01ABC")
	require.NoError(t, d.Ensure(ctx, tgt, req))
	sb := f.ByName("og-01abc")
	req.AllowCreateData = false

	f.Mu.Lock()
	sb.State, sb.InitRunning = "archived", false
	f.Mu.Unlock()
	require.NoError(t, d.Ensure(ctx, tgt, req))
	assert.Equal(t, "started", f.ByName("og-01abc").State)

	f.Mu.Lock()
	sb.State, sb.Recoverable, sb.ErrorReason, sb.InitRunning = "error", true, "runner lost", false
	f.Mu.Unlock()
	require.NoError(t, d.Ensure(ctx, tgt, req))
	assert.Contains(t, f.Calls, "POST /api/sandbox/"+sb.ID+"/recover")
	assert.Equal(t, "started", f.ByName("og-01abc").State)

	f.Mu.Lock()
	sb.State, sb.Recoverable, sb.ErrorReason = "error", false, "disk corrupted"
	f.Mu.Unlock()
	require.ErrorContains(t, d.Ensure(ctx, tgt, req), "not recoverable: disk corrupted")
	assert.Len(t, f.Creates, 1, "an errored sandbox is never replaced by an empty one")
}

func TestEnsureReconcilesNetworkAndAutoStop(t *testing.T) {
	f, d, tgt, _ := setup(t)
	ctx := context.Background()
	req := ensureReq("ins_01ABC")
	require.NoError(t, d.Ensure(ctx, tgt, req))
	sb := f.ByName("og-01abc")
	f.Mu.Lock()
	sb.AutoStopInterval = 15
	f.Mu.Unlock()
	req.Env[sandbox.EnrollEnv], req.Env[sandbox.HubEnv] = "moved.example.com:8443", "moved.example.com:8444"
	require.NoError(t, d.Ensure(ctx, tgt, req))
	f.Mu.Lock()
	defer f.Mu.Unlock()
	assert.Equal(t, "198.51.100.9/32,203.0.113.20/32", sb.NetworkAllowList, "a changed platform address is applied in place")
	assert.Equal(t, 0, sb.AutoStopInterval)
	assert.Equal(t, []string{"198.51.100.9 moved.example.com"}, sb.Hosts)
	assert.Len(t, f.Creates, 1)
}

func TestCreateDiscardsSandboxWithoutNetworkLimits(t *testing.T) {
	f, d, tgt, _ := setup(t)
	f.IgnoreNetwork = true
	err := d.Ensure(context.Background(), tgt, ensureReq("ins_01ABC"))
	require.ErrorIs(t, err, daytona.ErrNetworkNotApplied)
	assert.True(t, deleted(f, "og-01abc"), "the unrestricted sandbox is deleted before og-init starts")
	for _, e := range f.Execs {
		assert.NotContains(t, e.Command, "og-init")
	}
}

func TestCreateRefusesEnforcedLifespan(t *testing.T) {
	f, d, tgt, _ := setup(t)
	f.ForceTTLMinutes = 60 * 24
	require.ErrorContains(t, d.Ensure(context.Background(), tgt, ensureReq("ins_01ABC")), "maximum sandbox lifespan")
	assert.True(t, deleted(f, "og-01abc"))
}

func TestCreateConflictContinuesWithExistingSandbox(t *testing.T) {
	f, d, tgt, _ := setup(t)
	f.CreateConflictOnce = true
	require.NoError(t, d.Ensure(context.Background(), tgt, ensureReq("ins_01ABC")))
	assert.Len(t, f.Creates, 1)
	assert.True(t, f.ByName("og-01abc").InitRunning)
}

func TestForeignSandboxWithSameNameIsNotTouched(t *testing.T) {
	f, d, tgt, _ := setup(t)
	ctx := context.Background()
	require.NoError(t, d.Ensure(ctx, tgt, ensureReq("ins_01ABC")))
	sb := f.ByName("og-01abc")
	f.Mu.Lock()
	sb.Labels["opengent.instance"] = "ins_other"
	f.Mu.Unlock()
	require.ErrorContains(t, d.Stop(ctx, tgt, provider.StopRequest{Instance: provider.Instance{ID: "ins_01ABC"}}), "refusing to touch it")
	require.ErrorContains(t, d.Delete(ctx, tgt, provider.DeleteRequest{Instance: provider.Instance{ID: "ins_01ABC"}}), "refusing to touch it")
	assert.Equal(t, "started", f.ByName("og-01abc").State)
}

func TestStopIsIdempotent(t *testing.T) {
	f, d, tgt, _ := setup(t)
	ctx := context.Background()
	inst := provider.Instance{ID: "ins_01ABC"}
	err := d.Stop(ctx, tgt, provider.StopRequest{Instance: inst})
	require.ErrorIs(t, err, daytona.ErrSandboxMissing, "restart Stop (AllowAbsent=false) must not treat missing sandbox as stopped")
	require.ErrorIs(t, err, provider.ErrStopNotDispatched)
	require.NoError(t, d.Stop(ctx, tgt, provider.StopRequest{Instance: inst, AllowAbsent: true}), "no sandbox with AllowAbsent=true: already stopped")
	require.NoError(t, d.Ensure(ctx, tgt, ensureReq("ins_01ABC")))
	err = d.Stop(ctx, tgt, provider.StopRequest{
		AttemptID: "op_stale.1",
		Instance:  inst,
		AllowStop: func(context.Context) (bool, error) { return false, nil },
	})
	require.ErrorIs(t, err, provider.ErrStaleStop)
	assert.Equal(t, "started", f.ByName("og-01abc").State, "stale AllowStop fence must not stop running sandbox")
	require.NoError(t, d.Stop(ctx, tgt, provider.StopRequest{Instance: inst}))
	require.NoError(t, d.Stop(ctx, tgt, provider.StopRequest{Instance: inst}))
	assert.Equal(t, "stopped", f.ByName("og-01abc").State)
	n := 0
	for _, c := range f.Calls {
		if strings.HasSuffix(c, "/stop") {
			n++
		}
	}
	assert.Equal(t, 1, n)
}

func TestDelete(t *testing.T) {
	f, d, tgt, _ := setup(t)
	ctx := context.Background()
	inst := provider.Instance{ID: "ins_01ABC"}
	require.NoError(t, d.Ensure(ctx, tgt, ensureReq("ins_01ABC")))
	require.ErrorIs(t, d.Delete(ctx, tgt, provider.DeleteRequest{Instance: inst, KeepData: true}), provider.ErrDataNotProtected)
	assert.NotNil(t, f.ByName("og-01abc"))
	require.NoError(t, d.Delete(ctx, tgt, provider.DeleteRequest{Instance: inst}))
	assert.Nil(t, f.ByName("og-01abc"), "delete waits until Daytona has destroyed the sandbox")
	require.NoError(t, d.Delete(ctx, tgt, provider.DeleteRequest{Instance: inst}))
}

func TestSnapshotFailureIsRecordedAndRetried(t *testing.T) {
	f, d, tgt, rec := setup(t)
	f.SnapshotFails = "failed to pull image: manifest unknown"
	err := d.Ensure(context.Background(), tgt, ensureReq("ins_01ABC"))
	require.ErrorContains(t, err, "manifest unknown")
	assert.Equal(t, "failed", rec.last().Status)
	assert.Empty(t, f.Creates)
	require.NoError(t, d.Ensure(context.Background(), tgt, ensureReq("ins_01ABC")))
	assert.Len(t, f.SnapshotCreates, 2, "the failed snapshot is removed and created again")
	assert.Equal(t, "ready", rec.last().Status)
}

func TestInactiveSnapshotIsActivated(t *testing.T) {
	f, d, tgt, _ := setup(t)
	res := provider.Resources{CPUMillis: 1000, MemoryBytes: 1 << 30}
	require.NoError(t, d.Prepare(context.Background(), tgt, image, res))
	f.Mu.Lock()
	for _, s := range f.Snapshots {
		s.State = "inactive"
	}
	f.Mu.Unlock()
	require.NoError(t, d.Prepare(context.Background(), tgt, image, res))
	assert.Len(t, f.SnapshotCreates, 1)
	assert.Contains(t, strings.Join(f.Calls, "\n"), "/activate")
}

func TestPrepareRejectsUnsupportedImagesAndSizes(t *testing.T) {
	f, d, tgt, _ := setup(t)
	ctx := context.Background()
	for _, img := range []string{"registry.example.com/opengent/runtime", "registry.example.com/opengent/runtime:latest", "registry.example.com:5000/runtime:stable"} {
		assert.Error(t, d.Prepare(ctx, tgt, img, provider.Resources{CPUMillis: 1000}), img)
	}
	require.NoError(t, d.Prepare(ctx, tgt, "registry.example.com:5000/opengent/runtime@sha256:"+strings.Repeat("a", 64), provider.Resources{CPUMillis: 1000}))
	n := len(f.SnapshotCreates)
	require.NoError(t, d.Prepare(ctx, tgt, image, provider.Resources{CPUMillis: 2000, MemoryBytes: 4 << 30, DiskBytes: 20 << 30}))
	assert.Len(t, f.SnapshotCreates, n)
	req := ensureReq("ins_01ABC")
	req.Resources.CPUMillis = 8000
	require.ErrorContains(t, d.Ensure(ctx, tgt, req), "per-sandbox limits")
}

func TestStartInitFailure(t *testing.T) {
	f, d, tgt, _ := setup(t)
	f.ExecExitCode = 1
	require.ErrorContains(t, d.Ensure(context.Background(), tgt, ensureReq("ins_01ABC")), "exit code 1")
}

func TestToolboxTransientErrorsAreRetried(t *testing.T) {
	f, d, tgt, _ := setup(t)
	f.ToolboxUnavailable = 3
	require.NoError(t, d.Ensure(context.Background(), tgt, ensureReq("ins_01ABC")))
	assert.True(t, f.ByName("og-01abc").InitRunning)
}

func TestDeliverTokenNeedsRunningSandbox(t *testing.T) {
	_, d, tgt, _ := setup(t)
	require.ErrorContains(t, d.DeliverToken(context.Background(), tgt, provider.Instance{ID: "ins_01ABC"}, "ogi_x"), "not running")
}

func TestCheck(t *testing.T) {
	ctx := context.Background()
	t.Run("ok reports the organization's limits", func(t *testing.T) {
		f, d, tgt, _ := setup(t)
		f.MaxCPU, f.MaxMem, f.MaxDisk = 2, 4, 10
		c := d.Check(ctx, tgt)
		require.True(t, c.OK(), "%+v", c)
		require.NotNil(t, c.Limits)
		assert.Equal(t, provider.ResourceLimits{MaxCPUMillis: 2000, MaxMemoryBytes: 4 << 30, MaxDiskBytes: 10 << 30}, *c.Limits)
		assert.Empty(t, c.Warnings)
	})
	t.Run("wrong key", func(t *testing.T) {
		_, d, tgt, _ := setup(t)
		tgt.APIKey = "dtn_wrong_secret_value"
		c := d.Check(ctx, tgt)
		assert.True(t, c.Reachable)
		assert.False(t, c.Authorized)
		assert.NotContains(t, c.Error, "dtn_wrong_secret_value")
	})
	t.Run("unreachable", func(t *testing.T) {
		_, d, tgt, _ := setup(t)
		tgt.Endpoint = "https://127.0.0.1:1/api"
		assert.False(t, d.Check(ctx, tgt).Reachable)
	})
	for _, tc := range []struct {
		name, want string
		mutate     func(*daytonatest.Server, *sandbox.Target)
	}{
		{"missing permissions", daytona.ReasonPermissions, func(f *daytonatest.Server, _ *sandbox.Target) { f.Permissions = []string{"write:sandboxes"} }},
		{"tier 1 or 2", daytona.ReasonNetworkTier, func(f *daytonatest.Server, _ *sandbox.Target) { v := true; f.LimitedEgress = &v }},
		{"suspended", daytona.ReasonSuspended, func(f *daytonatest.Server, _ *sandbox.Target) { f.Suspended = true }},
		{"unknown region", daytona.ReasonRegion, func(_ *daytonatest.Server, t *sandbox.Target) { t.Options = map[string]string{"region": "ap"} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, d, tgt, _ := setup(t)
			tc.mutate(f, &tgt)
			c := d.Check(ctx, tgt)
			assert.True(t, c.Reachable && c.Authorized)
			assert.False(t, c.OK())
			assert.True(t, strings.HasPrefix(c.Error, tc.want), c.Error)
			if tc.want == daytona.ReasonSuspended {
				assert.NotContains(t, c.Error, "payment required")
			}
		})
	}
	t.Run("tier unknown is a warning", func(t *testing.T) {
		f, d, tgt, _ := setup(t)
		f.OrgForbidden = true
		c := d.Check(ctx, tgt)
		assert.True(t, c.OK())
		assert.Equal(t, []string{daytona.WarningNetworkTierUnknown}, c.Warnings)
		assert.Nil(t, c.Limits)
	})
	t.Run("field absent is a warning", func(t *testing.T) {
		f, d, tgt, _ := setup(t)
		f.LimitedEgress = nil
		c := d.Check(ctx, tgt)
		assert.True(t, c.OK())
		assert.Equal(t, []string{daytona.WarningNetworkTierUnknown}, c.Warnings)
	})
	t.Run("expiring key", func(t *testing.T) {
		f, d, tgt, _ := setup(t)
		soon := time.Now().Add(7 * 24 * time.Hour)
		f.KeyExpiresAt = &soon
		c := d.Check(ctx, tgt)
		assert.True(t, c.OK())
		assert.Equal(t, []string{daytona.WarningAPIKeyExpiring}, c.Warnings)
	})
}

func TestPlatformEgressOnlyAllowsPublicIPv4(t *testing.T) {
	f, d, tgt, _ := setup(t)
	ctx := context.Background()
	for _, tc := range []struct {
		name  string
		addrs map[string]string
		want  string
	}{
		{"metadata literal", map[string]string{sandbox.EnrollEnv: "169.254.169.254:80"}, "cannot be allowed"},
		{"host resolving to metadata", map[string]string{sandbox.EnrollEnv: "meta.example.com:8443"}, "cannot be allowed"},
		{"loopback", map[string]string{sandbox.EnrollEnv: "127.0.0.1:8443"}, "cannot be allowed"},
		{"ipv6", map[string]string{sandbox.EnrollEnv: "[2001:db8::1]:8443"}, "not IPv4"},
		{"unresolvable", map[string]string{sandbox.EnrollEnv: "missing.example.com:8443"}, "has no IPv4 address"},
		{"invalid host", map[string]string{sandbox.EnrollEnv: "bad host:8443"}, "invalid platform host"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := ensureReq("ins_01ABC")
			req.Env = tc.addrs
			require.ErrorContains(t, d.Ensure(ctx, tgt, req), tc.want)
		})
	}
	assert.Empty(t, f.Creates, "no sandbox is created with a wider rule")
}

func TestNoPlatformAddressBlocksAllEgress(t *testing.T) {
	f, d, tgt, _ := setup(t)
	d.Allow = nil
	req := ensureReq("ins_01ABC")
	req.Env = map[string]string{sandbox.TokenEnv: "ogi_first"}
	require.NoError(t, d.Ensure(context.Background(), tgt, req))
	assert.Equal(t, true, f.Creates[0]["networkBlockAll"], "an empty allow list would mean unrestricted")
	assert.NotContains(t, f.Creates[0], "networkAllowList")
}

func TestToolboxURLMustBeHTTPS(t *testing.T) {
	f, d, tgt, _ := setup(t)
	ctx := context.Background()
	require.NoError(t, d.Ensure(ctx, tgt, ensureReq("ins_01ABC")))
	f.Mu.Lock()
	f.ByNameLocked("og-01abc").ToolboxOverride = "http://toolbox.evil.example"
	f.Mu.Unlock()
	require.ErrorContains(t, d.DeliverToken(ctx, tgt, provider.Instance{ID: "ins_01ABC"}, "ogi_x"), "non-https toolbox URL")
}

func TestAPIErrorFormatting(t *testing.T) {
	_, d, tgt, _ := setup(t)
	tgt.Options = map[string]string{"region": "ap"}
	err := d.Prepare(context.Background(), tgt, image, provider.Resources{CPUMillis: 1000})
	var ae *daytona.APIError
	require.ErrorAs(t, err, &ae)
	assert.Equal(t, http.StatusBadRequest, ae.Status)
	assert.Equal(t, "Region not found", ae.Message)
	assert.NotContains(t, err.Error(), daytonatest.Key)
}

func TestSandboxAndSnapshotNames(t *testing.T) {
	assert.Equal(t, "og-01jabcdef", daytona.SandboxName("ins_01JABCDEF"))
	a, _, _, _ := daytona.SnapshotName(image, "us", provider.Resources{CPUMillis: 1500, MemoryBytes: 3<<30 + 1})
	b, _, _, _ := daytona.SnapshotName(image, "eu", provider.Resources{CPUMillis: 1500, MemoryBytes: 3<<30 + 1})
	assert.NotEqual(t, a, b, "snapshots exist per region")
	_, cpus, mem, disk := daytona.SnapshotName(image, "", provider.Resources{CPUMillis: 1500, MemoryBytes: 3<<30 + 1})
	assert.Equal(t, []int64{2, 4, 10}, []int64{cpus, mem, disk}, "rounded up; disk defaults to the 10 GiB limit")
	assert.Equal(t, provider.ResourceLimits{MaxCPUMillis: 4000, MaxMemoryBytes: 8 << 30, MaxDiskBytes: 10 << 30}, (&daytona.Driver{}).Limits(sandbox.Target{}))
}

func TestInitCommandQuotesPins(t *testing.T) {
	cmd := daytona.InitCommand([]string{"203.0.113.7 platform.example.com"})
	assert.True(t, strings.HasPrefix(cmd, "set -- '203.0.113.7 platform.example.com'\n"))
	assert.Contains(t, cmd, "# opengent-platform")
}

func discard() *slog.Logger { return slog.New(slog.DiscardHandler) }

func deleted(f *daytonatest.Server, name string) bool {
	sb := f.ByName(name)
	return sb == nil || sb.State == "destroying"
}

func TestStrictAccountChecks(t *testing.T) {
	ctx := context.Background()
	strict := sandbox.Settings{StrictAccountChecks: true}
	t.Run("tier unknown", func(t *testing.T) {
		f, d, tgt, _ := setup(t)
		f.OrgForbidden = true
		c := d.Check(ctx, tgt)
		require.True(t, sandbox.StrictCheck(d, sandbox.Settings{}, c).OK())
		s := sandbox.StrictCheck(d, strict, c)
		assert.False(t, s.OK())
		assert.True(t, strings.HasPrefix(s.Error, daytona.WarningNetworkTierUnknown+": "), s.Error)
	})
	t.Run("registry permission", func(t *testing.T) {
		f, d, tgt, _ := setup(t)
		f.Permissions = []string{"write:sandboxes", "delete:sandboxes", "write:snapshots", "delete:snapshots"}
		c := d.Check(ctx, tgt)
		require.True(t, c.OK())
		require.Contains(t, c.Warnings, daytona.WarningRegistryPermission)
		s := sandbox.StrictCheck(d, strict, c)
		assert.False(t, s.OK())
		assert.True(t, strings.HasPrefix(s.Error, daytona.WarningRegistryPermission+": "), s.Error)
	})
	t.Run("expiring key is never strict", func(t *testing.T) {
		f, d, tgt, _ := setup(t)
		soon := time.Now().Add(7 * 24 * time.Hour)
		f.KeyExpiresAt = &soon
		assert.True(t, sandbox.StrictCheck(d, strict, d.Check(ctx, tgt)).OK())
	})
	t.Run("fully confirmed account", func(t *testing.T) {
		_, d, tgt, _ := setup(t)
		assert.True(t, sandbox.StrictCheck(d, strict, d.Check(ctx, tgt)).OK())
	})
}

func TestStopPostAcceptedThenGet404RespectsAllowAbsent(t *testing.T) {
	var (
		mu       sync.Mutex
		postSeen bool
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/sandbox/"):
			if postSeen {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":     "sb_d1",
				"name":   "og-01abc",
				"state":  "started",
				"labels": map[string]string{daytona.LabelInstance: "ins_01ABC", daytona.LabelTenant: "tnt_1"},
			})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/stop"):
			postSeen = true
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	d := &daytona.Driver{HTTP: srv.Client(), PollInterval: 2 * time.Millisecond}
	tgt := sandbox.Target{ID: "tgt_d", TenantID: "tnt_1", Driver: "daytona", Endpoint: srv.URL, APIKey: "tok"}
	inst := provider.Instance{ID: "ins_01ABC", TenantID: "tnt_1", TargetID: "tgt_d"}

	err := d.Stop(context.Background(), tgt, provider.StopRequest{AttemptID: "op_post404.1", Instance: inst})
	require.ErrorIs(t, err, daytona.ErrSandboxMissing, "post-stop confirmation 404 with AllowAbsent=false must not return nil")
	require.False(t, errors.Is(err, provider.ErrStopNotDispatched), "post-stop confirmation 404 must retain dispatched ambiguity (no ErrStopNotDispatched): %v", err)

	mu.Lock()
	postSeen = false
	mu.Unlock()
	require.NoError(t, d.Stop(context.Background(), tgt, provider.StopRequest{AttemptID: "op_post404_ok.1", Instance: inst, AllowAbsent: true}))
}

func TestDaytonaEphemeralDescriptorAndFailClosedTmpfs(t *testing.T) {
	f, d, tgt, _ := setup(t)
	ctx := context.Background()
	assert.Equal(t, "daytona", d.Descriptor().Driver)
	assert.True(t, d.Descriptor().SupportsEphemeral)

	req := ensureReq("ins_eph1")
	req.Instance.DataClass = "ephemeral"
	require.NoError(t, d.Ensure(ctx, tgt, req))
	require.Len(t, f.Creates, 1)
	assert.EqualValues(t, 0, f.Creates[0]["autoDeleteInterval"])

	initCmd := f.Execs[0].Command
	for _, dir := range []string{"/var/lib/opengent-runtime", "/run/opengent/secrets", "/run/opengent/t3-ephemeral"} {
		assert.Contains(t, initCmd, dir)
	}
	assert.NotContains(t, initCmd, "is not a tmpfs", "mount failure must exit 1 rather than warning-only")

	sb := f.ByName("og-eph1")
	require.NotNil(t, sb)
	absent, err := d.VerifyEphemeralAbsent(ctx, tgt, req.Instance, sb.ID)
	require.NoError(t, err)
	assert.False(t, absent)

	require.NoError(t, d.Delete(ctx, tgt, provider.DeleteRequest{Instance: req.Instance}))
	absent, err = d.VerifyEphemeralAbsent(ctx, tgt, req.Instance, sb.ID)
	require.NoError(t, err)
	assert.True(t, absent)
}
