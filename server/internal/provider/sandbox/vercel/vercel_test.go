package vercel

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/egress"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/vercel/verceltest"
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

func (r *recorder) statuses() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, t := range r.recs {
		out = append(out, t.Status)
	}
	return out
}

// pushSource 把一个随机镜像推送到源仓库（模拟平台发布的 Runtime 镜像），返回按 digest 的引用与 digest。
func pushSource(t *testing.T, f *verceltest.Server) (ref, digest string) {
	t.Helper()
	img, err := random.Image(512, 2)
	require.NoError(t, err)
	tag, err := name.ParseReference(verceltest.Host(f.Source)+"/opengent/runtime:v1", name.Insecure)
	require.NoError(t, err)
	require.NoError(t, remote.Write(tag, img))
	dg, err := img.Digest()
	require.NoError(t, err)
	return verceltest.Host(f.Source) + "/opengent/runtime@" + dg.String(), dg.String()
}

type fixture struct {
	f      *verceltest.Server
	d      *Driver
	target sandbox.Target
	rec    *recorder
	image  string
	digest string
}

func setup(t *testing.T) *fixture {
	t.Helper()
	f := verceltest.New(t.TempDir())
	t.Cleanup(f.Close)
	image, digest := pushSource(t, f)
	rec := &recorder{}
	d := &Driver{
		Allow: []string{"enroll.example.net:7445", "hub.example.net:7446"}, ServerName: "gw.example.net",
		HTTP: &http.Client{}, Registry: verceltest.Host(f.VCR), RegistryInsecure: true, PollInterval: 5 * time.Millisecond,
		PurgeWait: 300 * time.Millisecond, Templates: rec,
	}
	target := sandbox.Target{
		ID: "tgt_1", TenantID: "tnt_1", Driver: "vercel", Hosting: "saas", Endpoint: f.API.URL, APIKey: f.Token,
		Options: map[string]string{OptionTeamID: f.TeamID, OptionProjectID: f.ProjectID},
	}
	return &fixture{f: f, d: d, target: target, rec: rec, image: image, digest: digest}
}

func (x *fixture) req(id, token string) provider.EnsureRequest {
	return provider.EnsureRequest{
		Instance: provider.Instance{ID: id, TenantID: "tnt_1", TargetID: "tgt_1"}, Image: x.image, AllowCreateData: true,
		Resources: provider.Resources{CPUMillis: 2000, MemoryBytes: 4 << 30, DiskBytes: 20 << 30},
		Env: map[string]string{
			sandbox.TokenEnv: token, sandbox.EnrollEnv: "enroll.example.net:7445", sandbox.HubEnv: "hub.example.net:7446",
			serverNameEnv: "gw.example.net", "OPENGENT_INSTANCE_ID": id,
		},
	}
}

func policyOf(t *testing.T, raw any) networkPolicy {
	t.Helper()
	b, err := json.Marshal(raw)
	require.NoError(t, err)
	var p networkPolicy
	require.NoError(t, json.Unmarshal(b, &p))
	var generic map[string]any
	require.NoError(t, json.Unmarshal(b, &generic))
	if sn, ok := generic["subnets"].(map[string]any); ok {
		_, hasAllow := sn["allow"]
		require.False(t, hasAllow, "subnets.allow leaves DNS open and must never be sent")
	}
	_, hasMode := generic["mode"]
	require.False(t, hasMode, "the policy must be a custom allow list: %s", b)
	return p
}

func TestEnsureSyncsImageCreatesPersistentSandboxAndStartsInit(t *testing.T) {
	x := setup(t)
	x.target.Options[OptionRegion] = "fra1"
	ctx := context.Background()
	require.NoError(t, x.d.Ensure(ctx, x.target, x.req("ins_01ABC", "ogi_1")))

	assert.True(t, x.f.Pushed("acme/opengent/"+RuntimeRepository+"@"+x.digest), "the runtime image is copied to the team's VCR by digest")
	assert.Equal(t, []string{"building", "ready"}, x.rec.statuses())
	sb := x.f.Get("og-01ABC")
	require.NotNil(t, sb)
	body := sb.CreateBody
	assert.Equal(t, "acme/opengent/"+RuntimeRepository+"@"+x.digest, body["image"])
	assert.Equal(t, true, body["persistent"])
	assert.InDelta(t, 0, body["snapshotExpiration"], 0, "snapshots never expire")
	assert.Equal(t, map[string]any{"count": float64(1), "deleteEvicted": true}, body["keepLastSnapshots"])
	assert.Equal(t, map[string]any{"vcpus": float64(2), "memory": float64(4096)}, body["resources"])
	assert.InDelta(t, time.Hour.Milliseconds(), body["timeout"], 0)
	assert.Equal(t, "fra1", body["region"])
	assert.NotContains(t, body, "env", "creation parameters are replayed on resume; no bootstrap variables there")
	assert.Equal(t, map[string]any{tagInstance: "ins_01ABC", tagTenant: "tnt_1"}, body["tags"])
	pol := policyOf(t, body["networkPolicy"])
	assert.ElementsMatch(t, []string{"enroll.example.net", "hub.example.net", "gw.example.net"}, pol.Allow)
	require.NotNil(t, pol.Subnets)
	for _, red := range []string{"169.254.0.0/16", "10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "100.64.0.0/10", "127.0.0.0/8"} {
		assert.Contains(t, pol.Subnets.Deny, red)
	}
	for _, c := range pol.Subnets.Deny {
		assert.NotContains(t, c, ":", "Vercel rejects IPv6 CIDRs (and sandboxes have no IPv6 route)")
	}

	st, ok := x.f.Session("og-01ABC")
	require.True(t, ok)
	assert.True(t, st.Mounted, "the identity directory is mounted as tmpfs before og-init starts")
	assert.True(t, st.InitRunning)
	assert.Equal(t, "ogi_1", st.InitEnv[sandbox.TokenEnv], "the bootstrap token is passed in og-init's command environment")
}

func TestEnsureIsIdempotentAndNeverResumesARunningSandbox(t *testing.T) {
	x := setup(t)
	ctx := context.Background()
	require.NoError(t, x.d.Ensure(ctx, x.target, x.req("ins_01ABC", "ogi_1")))
	first, _ := x.f.Session("og-01ABC")
	require.NoError(t, x.d.Ensure(ctx, x.target, x.req("ins_01ABC", "ogi_2")))
	second, _ := x.f.Session("og-01ABC")
	assert.Equal(t, first.ID, second.ID)
	assert.Equal(t, "ogi_1", second.InitEnv[sandbox.TokenEnv], "og-init is not started twice in one session")
	assert.Equal(t, 0, x.f.Resumes())
	assert.Equal(t, 1, countCalls(x.f, "POST /v3/sandboxes"))
}

func countCalls(f *verceltest.Server, prefix string) int {
	n := 0
	for _, c := range f.Calls() {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

// router 返回经 sandbox.Router 调用驱动的 Provider（覆盖 Hibernate=stop 的令牌重投）与回报通道。
func (x *fixture) router() (*sandbox.Router, chan error) {
	results := make(chan error, 8)
	return &sandbox.Router{
		Drivers: map[string]sandbox.Driver{"vercel": x.d},
		Lookup:  func(context.Context, string, string) (sandbox.Target, error) { return x.target, nil },
		Report: func(_ context.Context, _ string, err error) error {
			results <- err
			return nil
		},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}, results
}

func TestStopAndStartIsAColdStartWithTokenRedelivery(t *testing.T) {
	x := setup(t)
	x.f.StoppingPolls = 2
	ctx := context.Background()
	r, results := x.router()
	req := x.req("ins_01ABC", "ogi_1")
	require.NoError(t, r.Ensure(ctx, req))
	require.NoError(t, <-results)
	first, _ := x.f.Session("og-01ABC")
	assert.Equal(t, []string{"ogi_1"}, first.Tokens, "the router delivers the token to the tmpfs identity directory")

	// 以 agent 写入文件（rootfs，随快照保留）。
	writeAsAgent(t, x, first.ID, "/home/agent/notes", "kept")

	require.NoError(t, r.Stop(ctx, provider.StopRequest{Instance: req.Instance}))
	require.NoError(t, <-results)
	sb := x.f.Get("og-01ABC")
	assert.Equal(t, "stopped", sb.Status)
	assert.Len(t, x.f.Snapshots("og-01ABC"), 1, "stopping a persistent sandbox snapshots its filesystem")
	assert.NoDirExists(t, first.StateDir, "tmpfs content is lost when the session stops")

	req.Env[sandbox.TokenEnv] = "ogi_2"
	require.NoError(t, r.Ensure(ctx, req))
	require.NoError(t, <-results)
	second, ok := x.f.Session("og-01ABC")
	require.True(t, ok)
	assert.NotEqual(t, first.ID, second.ID, "resuming starts a new session")
	assert.True(t, second.Mounted)
	assert.True(t, second.InitRunning, "og-init is started again after the cold start")
	assert.Equal(t, "ogi_2", second.InitEnv[sandbox.TokenEnv])
	assert.Equal(t, []string{"ogi_2"}, second.Tokens)
	assert.Equal(t, 1, x.f.Resumes())
	assert.Equal(t, "kept", x.f.Get("og-01ABC").Files["/home/agent/notes"])

	// 再停一次：只保留最近 1 份快照。
	require.NoError(t, r.Stop(ctx, provider.StopRequest{Instance: req.Instance}))
	require.NoError(t, <-results)
	assert.Len(t, x.f.Snapshots("og-01ABC"), 1)
}

func writeAsAgent(t *testing.T, x *fixture, sessionID, path, content string) {
	t.Helper()
	res, err := x.d.runWait(context.Background(), x.target, sessionID,
		verceltest.AgentCommand(verceltest.AgentWriteScript, map[string]string{"OG_PATH": path, "OG_CONTENT": content}))
	require.NoError(t, err)
	require.Equal(t, 0, res.ExitCode)
}

func TestObservationAndMaintenanceNeverResume(t *testing.T) {
	x := setup(t)
	ctx := context.Background()
	req := x.req("ins_01ABC", "ogi_1")
	require.NoError(t, x.d.Ensure(ctx, x.target, req))
	require.NoError(t, x.d.Stop(ctx, x.target, provider.StopRequest{Instance: req.Instance}))

	require.NoError(t, x.d.Stop(ctx, x.target, provider.StopRequest{Instance: req.Instance}))
	require.ErrorIs(t, x.d.Renew(ctx, x.target, req.Instance), sandbox.ErrSandboxPaused)
	_, ok, err := x.d.SessionDeadline(ctx, x.target, req.Instance)
	require.NoError(t, err)
	assert.False(t, ok)
	require.ErrorIs(t, x.d.DeliverToken(ctx, x.target, req.Instance, "ogi_x"), sandbox.ErrNoRunningSandbox)
	require.ErrorIs(t, x.d.ApplyEgress(ctx, x.target, req.Instance, domain.MinimalPlatformEgress(x.d.Allow, x.d.EgressSpec())), sandbox.ErrNoRunningSandbox)
	require.True(t, x.d.Check(ctx, x.target).OK())

	assert.Equal(t, 0, x.f.Resumes())
	for _, c := range x.f.Calls() {
		assert.NotContains(t, c, "resume=true", "only Ensure may resume a stopped sandbox: %s", c)
	}
	assert.Equal(t, "stopped", x.f.Get("og-01ABC").Status)
}

func TestEnsureRefusesToCreateAnEmptySandboxForExistingData(t *testing.T) {
	x := setup(t)
	req := x.req("ins_01ABC", "ogi_1")
	req.AllowCreateData = false
	require.ErrorIs(t, x.d.Ensure(context.Background(), x.target, req), ErrSandboxMissing)
	assert.Equal(t, 0, countCalls(x.f, "POST /v3/sandboxes"))
}

func TestResumeFailsWhenTheSnapshotIsLost(t *testing.T) {
	x := setup(t)
	ctx := context.Background()
	req := x.req("ins_01ABC", "ogi_1")
	require.NoError(t, x.d.Ensure(ctx, x.target, req))
	require.NoError(t, x.d.Stop(ctx, x.target, provider.StopRequest{Instance: req.Instance}))
	x.f.DeleteSnapshotsOutOfBand("og-01ABC")
	require.ErrorIs(t, x.d.Ensure(ctx, x.target, req), ErrSnapshotLost)
	assert.Equal(t, 1, countCalls(x.f, "POST /v3/sandboxes"), "a lost snapshot is never replaced with an empty sandbox")
}

func TestEnsureRestoresTheSnapshotRetention(t *testing.T) {
	x := setup(t)
	ctx := context.Background()
	req := x.req("ins_01ABC", "ogi_1")
	require.NoError(t, x.d.Ensure(ctx, x.target, req))
	// 有人在 Vercel 控制台把快照改为 30 天过期、保留 5 份。
	patch, _ := json.Marshal(map[string]any{"snapshotExpiration": 30 * 24 * 3600 * 1000, "keepLastSnapshots": map[string]any{"count": 5}})
	hreq, _ := http.NewRequest(http.MethodPatch, x.f.API.URL+"/v2/sandboxes/og-01ABC?teamId="+x.f.TeamID+"&projectId="+x.f.ProjectID, bytes.NewReader(patch))
	hreq.Header.Set("Authorization", "Bearer "+x.f.Token)
	resp, err := http.DefaultClient.Do(hreq)
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.Equal(t, int64(30*24*3600*1000), x.f.Get("og-01ABC").SnapshotExpiration)

	require.NoError(t, x.d.Ensure(ctx, x.target, req))
	sb := x.f.Get("og-01ABC")
	assert.Equal(t, int64(0), sb.SnapshotExpiration)
	assert.Equal(t, 1, sb.KeepLast)
}

func TestDeletePurgesSandboxAndSnapshots(t *testing.T) {
	x := setup(t)
	ctx := context.Background()
	req := x.req("ins_01ABC", "ogi_1")
	require.NoError(t, x.d.Ensure(ctx, x.target, req))
	require.NoError(t, x.d.Stop(ctx, x.target, provider.StopRequest{Instance: req.Instance}))
	require.Len(t, x.f.Snapshots("og-01ABC"), 1)

	require.ErrorIs(t, x.d.Delete(ctx, x.target, provider.DeleteRequest{Instance: req.Instance, KeepData: true}), provider.ErrDataNotProtected)
	require.NotNil(t, x.f.Get("og-01ABC"), "KeepData changes nothing")

	require.NoError(t, x.d.Delete(ctx, x.target, provider.DeleteRequest{Instance: req.Instance}))
	assert.Nil(t, x.f.Get("og-01ABC"))
	assert.Empty(t, x.f.Snapshots("og-01ABC"), "the purge is confirmed only after the snapshots are gone")
	assert.Contains(t, strings.Join(x.f.Calls(), "\n"), "deleteOrphanSnapshots=true")
	require.NoError(t, x.d.Delete(ctx, x.target, provider.DeleteRequest{Instance: req.Instance}), "delete is idempotent")
}

func TestDeleteReportsCleanupRequiredWhenSnapshotsRemain(t *testing.T) {
	x := setup(t)
	ctx := context.Background()
	req := x.req("ins_01ABC", "ogi_1")
	require.NoError(t, x.d.Ensure(ctx, x.target, req))
	require.NoError(t, x.d.Stop(ctx, x.target, provider.StopRequest{Instance: req.Instance}))
	// 删除沙箱时快照不级联删除，且快照删除接口一直失败。
	x.f.KeepOrphans = true
	x.f.Fail(http.MethodDelete, "/v2/sandboxes/snapshots/", http.StatusInternalServerError, "internal_error", 100)
	err := x.d.Delete(ctx, x.target, provider.DeleteRequest{Instance: req.Instance})
	require.ErrorIs(t, err, ErrDataCleanupRequired)
	assert.Contains(t, err.Error(), "DATA_CLEANUP_REQUIRED")
	assert.Nil(t, x.f.Get("og-01ABC"))
	assert.Len(t, x.f.Snapshots("og-01ABC"), 1, "the snapshot still holds data and the purge is not reported as done")

	// 控制器重试：快照删除恢复后清除完成。
	x.f.ClearFailures()
	require.NoError(t, x.d.Delete(ctx, x.target, provider.DeleteRequest{Instance: req.Instance}))
	assert.Empty(t, x.f.Snapshots("og-01ABC"))
}

func TestRenewExtendsUpToTheSessionCap(t *testing.T) {
	x := setup(t)
	ctx := context.Background()
	t0 := time.Date(2026, 10, 24, 0, 0, 0, 0, time.UTC)
	now := t0
	x.f.SetClock(func() time.Time { return now })
	x.d.Now = func() time.Time { return now }
	req := x.req("ins_01ABC", "ogi_1")
	require.NoError(t, x.d.Ensure(ctx, x.target, req))

	now = t0.Add(30 * time.Minute)
	require.NoError(t, x.d.Renew(ctx, x.target, req.Instance))
	st, _ := x.f.Session("og-01ABC")
	assert.Equal(t, (90 * time.Minute).Milliseconds(), st.Timeout, "the remaining time is reset to the TTL")

	now = t0.Add(23*time.Hour + 30*time.Minute)
	require.NoError(t, x.d.Renew(ctx, x.target, req.Instance))
	st, _ = x.f.Session("og-01ABC")
	assert.Equal(t, SessionCap.Milliseconds(), st.Timeout, "never beyond 24 hours after the session started")

	now = t0.Add(23*time.Hour + 50*time.Minute)
	require.NoError(t, x.d.Renew(ctx, x.target, req.Instance))
	st, _ = x.f.Session("og-01ABC")
	assert.Equal(t, SessionCap.Milliseconds(), st.Timeout)

	deadline, ok, err := x.d.SessionDeadline(ctx, x.target, req.Instance)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, t0.Add(SessionCap), deadline)

	// 到达上限后平台停止沙箱；下一次 Ensure 冷启动恢复，数据保留。
	x.f.Expire("og-01ABC")
	require.NoError(t, x.d.Ensure(ctx, x.target, req))
	assert.Equal(t, 1, x.f.Resumes())
}

func TestCheck(t *testing.T) {
	x := setup(t)
	ctx := context.Background()
	exp := time.Now().Add(30 * 24 * time.Hour).UnixMilli()
	x.f.TokenExpiresAt = &exp

	c := x.d.Check(ctx, x.target)
	require.True(t, c.OK(), "%+v", c)
	assert.Empty(t, c.Warnings)
	assert.Equal(t, &limitsPro, c.Limits)

	x.f.Plan = "enterprise"
	assert.Equal(t, &limitsEnterprise, x.d.Check(ctx, x.target).Limits)

	x.f.Plan = ""
	x.f.TokenExpiresAt = nil
	c = x.d.Check(ctx, x.target)
	require.True(t, c.OK())
	assert.Equal(t, []string{WarningPlanUnknown, WarningTokenNoExpiry}, c.Warnings)
	assert.Equal(t, &limitsPro, c.Limits, "an unknown plan is treated as Pro")

	x.f.Plan = "hobby"
	c = x.d.Check(ctx, x.target)
	assert.False(t, c.OK())
	assert.Contains(t, c.Error, "Hobby")
	x.f.Plan = "pro"

	wrong := x.target
	wrong.APIKey = "wrong"
	c = x.d.Check(ctx, wrong)
	assert.True(t, c.Reachable)
	assert.False(t, c.Authorized)
	assert.NotContains(t, c.Error, "wrong", "the token never appears in check results")

	other := x.target
	other.Options = map[string]string{OptionTeamID: "team_other", OptionProjectID: x.f.ProjectID}
	assert.False(t, x.d.Check(ctx, other).OK())
	other.Options = map[string]string{OptionTeamID: x.f.TeamID, OptionProjectID: "prj_other"}
	c = x.d.Check(ctx, other)
	assert.True(t, c.Authorized)
	assert.Contains(t, c.Error, "prj_other")

	ip := &Driver{HTTP: x.d.HTTP, Allow: []string{"203.0.113.10:7445"}}
	assert.Contains(t, ip.Check(ctx, x.target).Warnings, WarningPlatformIP)

	offline := x.target
	offline.Endpoint = "http://127.0.0.1:1"
	c = x.d.Check(ctx, offline)
	assert.False(t, c.Reachable)
}

func TestRetriesRateLimitsAndWaitsForImagePreparation(t *testing.T) {
	x := setup(t)
	x.f.PreparePolls = 3
	x.f.Fail(http.MethodGet, "/v2/sandboxes/og-", http.StatusTooManyRequests, "rate_limited", 2)
	x.f.Fail(http.MethodPost, "/v3/sandboxes", http.StatusBadRequest, codeImageNotReady, 2)
	require.NoError(t, x.d.Ensure(context.Background(), x.target, x.req("ins_01ABC", "ogi_1")))
	assert.Equal(t, 3, countCalls(x.f, "POST /v3/sandboxes"), "image_not_ready is retried")
	assert.Equal(t, 3, countCalls(x.f, "GET /v2/sandboxes/og-01ABC?"), "429 is retried with Retry-After")
}

func TestImageSyncIsIdempotentByDigest(t *testing.T) {
	x := setup(t)
	ctx := context.Background()
	require.NoError(t, x.d.Prepare(ctx, x.target, x.image, provider.Resources{}))
	require.NoError(t, x.d.Prepare(ctx, x.target, x.image, provider.Resources{}))
	assert.Equal(t, []string{"building", "ready", "ready"}, x.rec.statuses(), "an image already in the VCR is not pushed again")
	tag := "rt-" + strings.TrimPrefix(x.digest, "sha256:")[:12]
	assert.True(t, x.f.Pushed("acme/opengent/"+RuntimeRepository+":"+tag))
	x.rec.mu.Lock()
	assert.Equal(t, RuntimeRepository+":"+tag, x.rec.recs[0].Name)
	assert.Equal(t, x.image, x.rec.recs[0].Image)
	x.rec.mu.Unlock()

	bad := x.target
	bad.APIKey = "wrong"
	require.Error(t, x.d.Prepare(ctx, bad, x.image, provider.Resources{}))
}

func TestPlatformEgressIsAppliedOnCreateResumeAndAtRuntime(t *testing.T) {
	x := setup(t)
	x.d.PlatformEgress = true
	ctx := context.Background()
	native, losses, err := domain.TranslatePlatformEgress([]egress.Rule{
		{Domain: "github.com", Action: egress.ActionAllow},
		{Domain: "*.npmjs.org", Action: egress.ActionAllow},
	}, []string{"enroll.example.net:7445", "hub.example.net:7446"}, x.d.EgressSpec())
	require.NoError(t, err)
	for _, l := range losses {
		// 默认端口 80 / 443：Vercel 只按 SNI 匹配（任意端口），明文 HTTP 不可用；规则仍下发。
		assert.False(t, l.Dropped, "%+v", l)
	}
	req := x.req("ins_01ABC", "ogi_1")
	req.Egress = &native
	require.NoError(t, x.d.Ensure(ctx, x.target, req))
	pol := policyOf(t, x.f.Get("og-01ABC").CreateBody["networkPolicy"])
	assert.ElementsMatch(t, []string{"enroll.example.net", "hub.example.net", "gw.example.net", "github.com", "*.npmjs.org"}, pol.Allow)

	// 运行时收紧：会话与保存的配置都更新。
	minimal := domain.MinimalPlatformEgress([]string{"enroll.example.net:7445", "hub.example.net:7446"}, x.d.EgressSpec())
	require.NoError(t, x.d.ApplyEgress(ctx, x.target, req.Instance, minimal))
	st, _ := x.f.Session("og-01ABC")
	assert.Equal(t, 1, st.PolicyUpdates)
	assert.ElementsMatch(t, []string{"enroll.example.net", "hub.example.net", "gw.example.net"}, policyOf(t, st.Policy).Allow)
	assert.ElementsMatch(t, []string{"enroll.example.net", "hub.example.net", "gw.example.net"}, policyOf(t, x.f.Get("og-01ABC").Policy).Allow)
	require.NoError(t, x.d.ApplyEgress(ctx, x.target, req.Instance, minimal))
	st, _ = x.f.Session("og-01ABC")
	assert.Equal(t, 1, st.PolicyUpdates, "an unchanged policy is not sent again")

	// 停止后以放宽的策略恢复：先保存到沙箱，再恢复（新会话直接带上，不存在先放开的窗口）。
	require.NoError(t, x.d.Stop(ctx, x.target, provider.StopRequest{Instance: req.Instance}))
	req.Env[sandbox.TokenEnv] = "ogi_2"
	require.NoError(t, x.d.Ensure(ctx, x.target, req))
	calls := x.f.Calls()
	patch := slices.IndexFunc(calls, func(c string) bool { return strings.HasPrefix(c, "PATCH /v2/sandboxes/og-01ABC") && c != "" })
	var lastPatch, resume int
	for i, c := range calls {
		if strings.HasPrefix(c, "PATCH /v2/sandboxes/og-01ABC") {
			lastPatch = i
		}
		if strings.Contains(c, "resume=true") {
			resume = i
		}
	}
	require.GreaterOrEqual(t, patch, 0)
	assert.Less(t, lastPatch, resume, "the policy is saved before the sandbox resumes")
	st, _ = x.f.Session("og-01ABC")
	assert.Contains(t, policyOf(t, st.Policy).Allow, "github.com")
}

func TestEgressSpecTranslationKeepsRedLines(t *testing.T) {
	d := &Driver{}
	spec := d.EgressSpec()
	addrs := []string{"hub.example.net:7446"}
	native, losses, err := domain.TranslatePlatformEgress([]egress.Rule{
		{Domain: "github.com", Action: egress.ActionAllow},
		{Domain: "deb.example.org", Ports: []uint16{80}, Action: egress.ActionAllow},
		{Domain: "*.internal", Action: egress.ActionAllow},
		{Domain: "*.github.com", Action: egress.ActionAllow},
		{Domain: "gist.github.com", Action: egress.ActionDeny},
		{CIDR: netip.MustParsePrefix("198.51.100.0/24"), Action: egress.ActionDeny},
		{CIDR: netip.MustParsePrefix("203.0.113.0/24"), Ports: []uint16{443}, Action: egress.ActionAllow},
	}, addrs, spec)
	require.NoError(t, err)
	codes := map[string]bool{}
	for _, l := range losses {
		codes[l.Code] = true
	}
	assert.True(t, codes[domain.LossPlainHTTPUnsupported], "plain HTTP cannot be allowed by SNI")
	assert.True(t, codes[domain.LossMetadataHost], "wildcards that may match metadata hosts are dropped")
	assert.True(t, codes[domain.LossDenyNotExpressible], "domain denies inside a wildcard drop the wildcard")
	assert.True(t, codes[domain.LossCIDRPorts], "CIDR allows are never sent")
	assert.Equal(t, []string{"github.com"}, native.AllowDomains)
	assert.Contains(t, native.DenyCIDRs, "198.51.100.0/24", "public CIDR denies win over domain allows on Vercel")
	assert.Contains(t, native.DenyCIDRs, "169.254.0.0/16")
	assert.NotContains(t, native.DenyCIDRs, "fc00::/7", "Vercel subnets only take IPv4")

	pol, err := d.toPolicy(native, "gw.example.net")
	require.NoError(t, err)
	assert.Equal(t, []string{"hub.example.net", "gw.example.net", "github.com"}, pol.Allow)
	assert.Equal(t, slices.Sorted(slices.Values(native.DenyCIDRs)), pol.Subnets.Deny)

	_, err = d.toPolicy(provider.NativeEgress{Platform: []string{"203.0.113.10:7446"}}, "gw.example.net")
	require.Error(t, err, "IP platform addresses would need subnets.allow, which leaves DNS open")
	_, err = d.toPolicy(provider.NativeEgress{}, "")
	require.Error(t, err)
}

func TestCapabilitiesAndLimits(t *testing.T) {
	d := &Driver{}
	c := sandbox.CapabilitiesFor(d, sandbox.Target{Driver: "vercel", Hosting: "saas"})
	assert.Equal(t, provider.HibernateStop, c.Hibernate)
	assert.Equal(t, provider.PersistenceSnapshot, c.Persistence)
	assert.Equal(t, SessionCap, c.MaxRun)
	assert.Equal(t, provider.EgressTunnel, sandbox.CapabilitiesFor(d, sandbox.Target{EgressMode: provider.EgressPlatform}).Egress,
		"platform egress stays off until the deployment flag is set")
	d.PlatformEgress = true
	assert.Equal(t, provider.EgressPlatform, sandbox.CapabilitiesFor(d, sandbox.Target{EgressMode: provider.EgressPlatform}).Egress)
	assert.Equal(t, limitsPro, sandbox.LimitsFor(d, sandbox.Target{}, &limitsPro))
}

func TestVCPUs(t *testing.T) {
	for _, tc := range []struct {
		cpu, mem  int64
		cpus, mib int64
	}{
		{500, 512 << 20, 1, 2048},
		{1000, 2 << 30, 1, 2048},
		{1500, 2 << 30, 2, 4096},
		{3000, 4 << 30, 4, 8192},
		{1000, 6 << 30, 4, 8192},
		{8000, 16 << 30, 8, 16384},
	} {
		c, m := vcpus(provider.Resources{CPUMillis: tc.cpu, MemoryBytes: tc.mem})
		assert.Equal(t, [2]int64{tc.cpus, tc.mib}, [2]int64{c, m}, "%d m / %d B", tc.cpu, tc.mem)
	}
}

func TestErrorMapping(t *testing.T) {
	e := func(status int, code, msg string) error { return &apiError{Status: status, Code: code, Message: msg} }
	assert.True(t, isNotFound(e(404, "", "")))
	assert.True(t, isNotFound(e(400, codeNotFound, "")))
	assert.True(t, isBusy(e(422, codeSandboxStopping, "")))
	assert.True(t, isBusy(e(422, codeSnapshotting, "")))
	assert.True(t, isGone(e(410, "sandbox_stopped", "")))
	assert.False(t, isGone(e(410, codeSnapshotNotFound, "")), "a lost snapshot is not a stopped session")
	assert.True(t, isSnapshotLost(e(410, codeSnapshotNotFound, "")))
	assert.True(t, isImageNotReady(e(400, codeImageNotReady, "")))
	assert.True(t, isNameTaken(e(409, "conflict", "")))
	assert.True(t, isNameTaken(e(400, "bad_request", "A sandbox with the name 'x' already exists for this project.")))
	assert.False(t, isNameTaken(e(400, "bad_request", "invalid resources")))
	assert.True(t, isAuth(e(401, "", "")))
	assert.True(t, isAuth(e(403, "forbidden", "")))
	assert.False(t, isAuth(errors.New("network")))
	assert.Equal(t, "vercel: HTTP 429 rate_limited slow down", e(429, "rate_limited", "slow down").Error())

	resp := &http.Response{StatusCode: 429, Header: http.Header{"Retry-After": {"7"}}}
	got := decodeError(resp, []byte(`{"error":{"code":"rate_limited","message":"slow"}}`), "")
	assert.Equal(t, apiError{Status: 429, Code: "rate_limited", Message: "slow", RetryAfter: 7 * time.Second}, *got)
}

func TestSandboxName(t *testing.T) {
	assert.Equal(t, "og-01JABCDEF", SandboxName("ins_01JABCDEF"))
}

// TestSnapshotRetentionFollowsTargetSettings 覆盖第 99 项的开关：保留份数与过期时间按目标设置创建；设置修改后，下一次 Ensure
// 把已有沙箱改为新设置；改回默认（永不过期、1 份）同样生效。
func TestSnapshotRetentionFollowsTargetSettings(t *testing.T) {
	x := setup(t)
	ctx := context.Background()
	req := x.req("ins_01ABC", "ogi_1")
	x.target.Settings = sandbox.Settings{SnapshotRetention: 3, SnapshotExpiration: 7 * 24 * time.Hour}
	require.NoError(t, x.d.Ensure(ctx, x.target, req))
	week := float64((7 * 24 * time.Hour).Milliseconds())
	body := x.f.Get("og-01ABC").CreateBody
	assert.InDelta(t, week, body["snapshotExpiration"], 0)
	assert.Equal(t, map[string]any{"count": float64(3), "deleteEvicted": true, "expiration": week}, body["keepLastSnapshots"])
	sb := x.f.Get("og-01ABC")
	assert.Equal(t, 3, sb.KeepLast)
	assert.Equal(t, int64(week), sb.SnapshotExpiration)

	// 管理员改回默认：下一次启动时核对并改回。
	x.target.Settings = sandbox.Settings{}
	require.NoError(t, x.d.Ensure(ctx, x.target, req))
	sb = x.f.Get("og-01ABC")
	assert.Equal(t, int64(0), sb.SnapshotExpiration)
	assert.Equal(t, 1, sb.KeepLast)

	// 默认值下再次启动不再 PATCH。
	before := countCalls(x.f, "PATCH /v2/sandboxes/og-01ABC")
	require.NoError(t, x.d.Ensure(ctx, x.target, req))
	assert.Equal(t, before, countCalls(x.f, "PATCH /v2/sandboxes/og-01ABC"))
}

// TestShapeMismatch 覆盖第 129 项：默认 round_up 时不排除任何规格；reject 时只接受整数 vCPU（1 或偶数）且每 vCPU 2 GB 的规格。
func TestShapeMismatch(t *testing.T) {
	d := &Driver{}
	reject := sandbox.Target{Settings: sandbox.Settings{RejectResourceShape: true}}
	odd := provider.Resources{CPUMillis: 1000, MemoryBytes: 6 << 30}
	if _, bad := d.ShapeMismatch(sandbox.Target{}, odd); bad {
		t.Fatal("round_up accepts every class")
	}
	reason, bad := d.ShapeMismatch(reject, odd)
	require.True(t, bad)
	assert.Contains(t, reason, "4 vCPU / 8 GB")
	for _, ok := range []provider.Resources{
		{CPUMillis: 1000, MemoryBytes: 2 << 30}, {CPUMillis: 2000, MemoryBytes: 4 << 30}, {CPUMillis: 8000, MemoryBytes: 16 << 30},
	} {
		_, bad := d.ShapeMismatch(reject, ok)
		assert.False(t, bad, "%+v matches the shape", ok)
	}
	for _, no := range []provider.Resources{
		{CPUMillis: 3000, MemoryBytes: 6 << 30}, {CPUMillis: 1500, MemoryBytes: 3 << 30}, {CPUMillis: 2000, MemoryBytes: 2 << 30},
	} {
		_, bad := d.ShapeMismatch(reject, no)
		assert.True(t, bad, "%+v does not match the shape", no)
	}
}

// TestStrictPlanCheck 覆盖第 130 项：读不到套餐默认只提示；严格账号校验时为校验失败，原因代码 vercel_plan_unknown。
func TestStrictPlanCheck(t *testing.T) {
	x := setup(t)
	x.f.Plan = ""
	ctx := context.Background()
	res := x.d.Check(ctx, x.target)
	require.True(t, res.OK(), "%+v", res)
	assert.Contains(t, res.Warnings, WarningPlanUnknown)
	strict := sandbox.StrictCheck(x.d, sandbox.Settings{StrictAccountChecks: true}, res)
	assert.False(t, strict.OK())
	assert.True(t, strings.HasPrefix(strict.Error, WarningPlanUnknown+": "), strict.Error)
	assert.NotContains(t, strict.Warnings, WarningPlanUnknown)
	x.f.Plan = "pro"
	res = x.d.Check(ctx, x.target)
	assert.True(t, sandbox.StrictCheck(x.d, sandbox.Settings{StrictAccountChecks: true}, res).OK(), "a known plan passes strict checks")
}

// TestStopPinsSessionAndRespectsAllowAbsent 覆盖 v29 P1-5 与 P1-6：
//  1. 首次定位后固定要停止的 session ID，若轮询期间原会话已停且 Ensure 启动了新会话，绝不向新会话发送第二次 /stop；
//  2. AllowAbsent=false 遇到 404 时返回 ErrSandboxMissing + ErrStopNotDispatched（绝不误报 nil）；AllowAbsent=true 才返回 nil；
//  3. ExpectedRunID 与当前会话不一致时拒绝停止并返回 ErrStaleStop。
func TestStopPinsSessionAndRespectsAllowAbsent(t *testing.T) {
	var (
		mu             sync.Mutex
		status         = "running"
		currentSession = "sess_1"
		missing        = false
		stoppedSess    []string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v2/sandboxes/"):
			if missing {
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, `{"error":{"code":"not_found","message":"sandbox not found"}}`)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"sandbox": map[string]any{
					"name":             "og-01ABC",
					"status":           status,
					"currentSessionId": currentSession,
				},
			})
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/v2/sandboxes/sessions/") && strings.HasSuffix(r.URL.Path, "/stop"):
			sess := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v2/sandboxes/sessions/"), "/stop")
			stoppedSess = append(stoppedSess, sess)
			// 模拟 sess_1 停机后控制面通过 IsStopped 确认并立刻 Ensure 启动了新会话 sess_2。
			status = "running"
			currentSession = "sess_2"
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	d := &Driver{HTTP: srv.Client(), PollInterval: 2 * time.Millisecond}
	tgt := sandbox.Target{
		ID: "tgt_v", Driver: "vercel", Endpoint: srv.URL, APIKey: "tok",
		Options: map[string]string{OptionTeamID: "team_1", OptionProjectID: "prj_1"},
	}
	inst := provider.Instance{ID: "ins_01ABC", TenantID: "tnt_1", TargetID: "tgt_v"}

	// 1) 单次 Stop 在 sess_1 停机并切到 sess_2（running）后绝不对 sess_2 发第二次 /stop，且绝不返回 nil 把运行中沙箱误标为 stopped，
	//    必须返回 ErrStopSupersededSession（非 ErrStaleStop / ErrStopNotDispatched）。
	err := d.Stop(context.Background(), tgt, provider.StopRequest{AttemptID: "op_pin.1", Instance: inst})
	require.ErrorIs(t, err, ErrStopSupersededSession, "running newer session after stop dispatch must return ErrStopSupersededSession")
	require.False(t, errors.Is(err, provider.ErrStaleStop))
	require.False(t, errors.Is(err, provider.ErrStopNotDispatched))
	mu.Lock()
	assert.Equal(t, []string{"sess_1"}, stoppedSess, "Stop must never stop a replacement session")
	assert.Equal(t, "sess_2", currentSession)
	assert.Equal(t, "running", status)
	mu.Unlock()

	// 2) 携带旧会话 ExpectedRunID=sess_1 的迟到 Stop 必须被拒绝，且仍不向 sess_2 发 /stop。
	err = d.Stop(context.Background(), tgt, provider.StopRequest{AttemptID: "op_stale.1", Instance: inst, ExpectedRunID: "sess_1"})
	require.ErrorIs(t, err, provider.ErrStaleStop)
	mu.Lock()
	assert.Equal(t, []string{"sess_1"}, stoppedSess)
	mu.Unlock()

	// 2b) 线程 2 B2：POST /sessions/sess_old/stop 返回 404/410（原会话已被 sess_new 替代）时绝不能标记 stopDispatched=true，
	//     下一次 GET 看到 sess_new running 时必须按未派发返回 ErrStaleStop（绝不返回 nil）。
	var (
		mu404   sync.Mutex
		cur404  = "sess_old"
		stop404 []string
	)
	srv404 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu404.Lock()
		defer mu404.Unlock()
		switch {
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/v2/sandboxes/"):
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"sandbox": map[string]any{"name": "og-01ABC", "status": "running", "currentSessionId": cur404},
			})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/stop"):
			parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
			sid := parts[len(parts)-2]
			stop404 = append(stop404, sid)
			cur404 = "sess_new"
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"code":"not_found"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv404.Close()
	d404 := &Driver{HTTP: srv404.Client(), PollInterval: 2 * time.Millisecond}
	tgt404 := sandbox.Target{
		ID: "tgt_v404", Driver: "vercel", Endpoint: srv404.URL, APIKey: "tok",
		Options: map[string]string{OptionTeamID: "team_1", OptionProjectID: "prj_1"},
	}
	err = d404.Stop(context.Background(), tgt404, provider.StopRequest{AttemptID: "op_404.1", Instance: inst, ExpectedRunID: "sess_old"})
	require.ErrorIs(t, err, provider.ErrStaleStop, "404 on /stop followed by newer running session must return ErrStaleStop")
	mu404.Lock()
	assert.Equal(t, []string{"sess_old"}, stop404)
	mu404.Unlock()

	// 2c) 第二轮 T2-P1-4 & T2-P2-5：
	//     a) POST /stop 返回 422 sandbox_snapshotting 时绝不能将 stopDispatched 设为 true：若随后切到新会话须返回 ErrStaleStop，若上下文取消须返回 ErrStopNotDispatched；
	//     b) POST /stop 持续返回 404 时按 PollInterval 退避，绝不零延迟空转打爆 Vercel API 限流。
	var (
		muBusy   sync.Mutex
		busyMode = "switch"
		curBusy  = "sess_snap"
		hits404  int
	)
	srvBusy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		muBusy.Lock()
		defer muBusy.Unlock()
		switch {
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/v2/sandboxes/"):
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"sandbox": map[string]any{"name": "og-01ABC", "status": "running", "currentSessionId": curBusy},
			})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/stop"):
			switch busyMode {
			case "switch":
				curBusy = "sess_replaced"
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = w.Write([]byte(`{"error":{"code":"sandbox_snapshotting","message":"snapshot in progress"}}`))
			case "cancel":
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = w.Write([]byte(`{"error":{"code":"sandbox_snapshotting","message":"snapshot in progress"}}`))
			case "spin404":
				hits404++
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":{"code":"not_found"}}`))
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srvBusy.Close()
	dBusy := &Driver{HTTP: srvBusy.Client(), PollInterval: 25 * time.Millisecond}
	tgtBusy := sandbox.Target{
		ID: "tgt_vbusy", Driver: "vercel", Endpoint: srvBusy.URL, APIKey: "tok",
		Options: map[string]string{OptionTeamID: "team_1", OptionProjectID: "prj_1"},
	}
	err = dBusy.Stop(context.Background(), tgtBusy, provider.StopRequest{AttemptID: "op_busy_switch.1", Instance: inst, ExpectedRunID: "sess_snap"})
	require.ErrorIs(t, err, provider.ErrStaleStop, "422 sandbox_snapshotting must not set stopDispatched=true before newer session")

	muBusy.Lock()
	busyMode = "cancel"
	curBusy = "sess_snap"
	muBusy.Unlock()
	cctx, ccancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	err = dBusy.Stop(cctx, tgtBusy, provider.StopRequest{AttemptID: "op_busy_cancel.1", Instance: inst, ExpectedRunID: "sess_snap"})
	ccancel()
	require.ErrorIs(t, err, provider.ErrStopNotDispatched, "422 sandbox_snapshotting followed by timeout must report ErrStopNotDispatched")

	muBusy.Lock()
	busyMode = "spin404"
	curBusy = "sess_snap"
	hits404 = 0
	muBusy.Unlock()
	sctx, scancel := context.WithTimeout(context.Background(), 70*time.Millisecond)
	err = dBusy.Stop(sctx, tgtBusy, provider.StopRequest{AttemptID: "op_spin404.1", Instance: inst, ExpectedRunID: "sess_snap"})
	scancel()
	require.ErrorIs(t, err, provider.ErrStopNotDispatched)
	muBusy.Lock()
	gotHits := hits404
	muBusy.Unlock()
	assert.LessOrEqual(t, gotHits, 5, "404 on /stop must sleep PollInterval instead of zero-delay spin-looping (got %d hits in 70ms)", gotHits)

	// 3) 404 缺失在 AllowAbsent=false 时绝不返回 nil，且携带 ErrStopNotDispatched；AllowAbsent=true 返回 nil。
	mu.Lock()
	missing = true
	mu.Unlock()
	err = d.Stop(context.Background(), tgt, provider.StopRequest{AttemptID: "op_missing.1", Instance: inst})
	require.ErrorIs(t, err, ErrSandboxMissing)
	require.ErrorIs(t, err, provider.ErrStopNotDispatched)
	require.NoError(t, d.Stop(context.Background(), tgt, provider.StopRequest{AttemptID: "op_missing_ok.1", Instance: inst, AllowAbsent: true}))
}
