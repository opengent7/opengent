package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/provider"
)

type plainDriver struct{ deletes int }

func (d *plainDriver) Capabilities() provider.Capabilities { return provider.Capabilities{} }
func (d *plainDriver) Check(context.Context, Target) provider.SandboxCheck {
	return provider.SandboxCheck{}
}
func (d *plainDriver) Ensure(context.Context, Target, provider.EnsureRequest) error { return nil }
func (d *plainDriver) Stop(context.Context, Target, provider.StopRequest) error     { return nil }
func (d *plainDriver) Delete(context.Context, Target, provider.DeleteRequest) error {
	d.deletes++
	return nil
}

type keepingDriver struct{ plainDriver }

func (keepingDriver) KeepsData() bool { return true }

// TestRouterKeepData 覆盖 D-079：只有声明能保留卷的驱动才会收到 KeepData 删除，其他驱动的删除被拒绝且不执行。
func TestRouterKeepData(t *testing.T) {
	plain, keeping := &plainDriver{}, &keepingDriver{}
	results := make(chan error, 1)
	r := &Router{
		Drivers: map[string]Driver{"plain": plain, "keeping": keeping},
		Lookup: func(_ context.Context, _, targetID string) (Target, error) {
			return Target{ID: targetID, Driver: targetID}, nil
		},
		Report: func(_ context.Context, _ string, err error) error {
			results <- err
			return nil
		},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	ctx := context.Background()
	wait := func() error {
		select {
		case err := <-results:
			return err
		case <-time.After(5 * time.Second):
			t.Fatal("no result reported")
		}
		return nil
	}
	if r.KeepsData(ctx, provider.Instance{TargetID: "plain"}) || !r.KeepsData(ctx, provider.Instance{TargetID: "keeping"}) ||
		r.KeepsData(ctx, provider.Instance{}) {
		t.Fatal("KeepsData must follow the target's driver")
	}
	if err := r.Delete(ctx, provider.DeleteRequest{AttemptID: "op_1.1", Instance: provider.Instance{ID: "ins_1", TargetID: "plain"}, Rebuild: true, KeepData: true}); err != nil {
		t.Fatal(err)
	}
	if err := wait(); !errors.Is(err, provider.ErrDataNotProtected) || plain.deletes != 0 {
		t.Fatalf("plain driver: %v, deletes %d", err, plain.deletes)
	}
	if err := r.Delete(ctx, provider.DeleteRequest{AttemptID: "op_1.2", Instance: provider.Instance{ID: "ins_1", TargetID: "keeping"}, Rebuild: true, KeepData: true}); err != nil {
		t.Fatal(err)
	}
	if err := wait(); err != nil || keeping.deletes != 1 {
		t.Fatalf("keeping driver: %v, deletes %d", err, keeping.deletes)
	}
}

func TestPlatformAddrs(t *testing.T) {
	fallback := []string{"gw:8443"}
	if got := PlatformAddrs(nil, fallback); len(got) != 1 || got[0] != "gw:8443" {
		t.Fatalf("no injected addresses: %v", got)
	}
	got := PlatformAddrs(map[string]string{EnrollEnv: "r:8443", HubEnv: "r:8444", CredentialEnv: "", "OTHER": "x:1"}, fallback)
	if len(got) != 2 || got[0] != "r:8443" || got[1] != "r:8444" {
		t.Fatalf("injected addresses: %v", got)
	}
}

// stopDriver 声明休眠为停止（M7-1）：Router 每次 Ensure 成功后都要投递引导令牌。
type stopDriver struct {
	plainDriver
	ensureErr error
	delivered []string
	limits    provider.ResourceLimits
}

func (d *stopDriver) Capabilities() provider.Capabilities {
	return provider.Capabilities{
		Persistence: provider.PersistenceSnapshot, Hibernate: provider.HibernateStop, Hosting: provider.HostingSaaS,
		MaxRun: 24 * time.Hour, UserIsolation: true, Access: provider.AccessNodeTunnel, Nodes: true, Egress: provider.EgressPlatform,
	}
}

func (d *stopDriver) Ensure(context.Context, Target, provider.EnsureRequest) error {
	return d.ensureErr
}

func (d *stopDriver) DeliverToken(_ context.Context, _ Target, inst provider.Instance, token string) error {
	d.delivered = append(d.delivered, inst.ID+":"+token)
	return nil
}

func (d *stopDriver) Limits(Target) provider.ResourceLimits { return d.limits }

// stopNoDeliver 声明休眠为停止却不能投递令牌：启动必须失败，而不是让实例带着失效的令牌冷启动。
type stopNoDeliver struct{ plainDriver }

func (stopNoDeliver) Capabilities() provider.Capabilities {
	return provider.Capabilities{Hibernate: provider.HibernateStop}
}

// runLimitDriver 的单次运行上限随目标的托管方式变化（RunLimiter，第 136 项）：只有 SaaS 有上限。
type runLimitDriver struct{ plainDriver }

func (runLimitDriver) Capabilities() provider.Capabilities {
	return provider.Capabilities{Hosting: provider.HostingSelfHosted, MaxRun: time.Hour}
}

func (runLimitDriver) MaxRunFor(t Target) time.Duration {
	if t.Hosting == provider.HostingSaaS {
		return 24 * time.Hour
	}
	return 0
}

func TestCapabilitiesFor(t *testing.T) {
	for _, tc := range []struct {
		name string
		d    Driver
		t    Target
		want provider.Capabilities
	}{
		{
			"empty driver capabilities get family defaults", &plainDriver{},
			Target{},
			provider.Capabilities{
				Persistence: provider.PersistencePause, Hibernate: provider.HibernatePause, Access: provider.AccessInstanceTunnel,
				Egress: provider.EgressTunnel, Isolation: provider.IsolationProviderManaged,
			},
		},
		{
			"family invariants cannot be overridden by a driver; target hosting wins", &stopDriver{},
			Target{Hosting: provider.HostingSelfHosted},
			provider.Capabilities{
				Persistence: provider.PersistenceSnapshot, Hibernate: provider.HibernateStop, Access: provider.AccessInstanceTunnel,
				Egress: provider.EgressTunnel, Isolation: provider.IsolationProviderManaged, Hosting: provider.HostingSelfHosted, MaxRun: 24 * time.Hour,
				UserIsolation: true,
			},
		},
		{
			"driver hosting is kept when the target has none", &stopDriver{},
			Target{},
			provider.Capabilities{
				Persistence: provider.PersistenceSnapshot, Hibernate: provider.HibernateStop, Access: provider.AccessInstanceTunnel,
				Egress: provider.EgressTunnel, Isolation: provider.IsolationProviderManaged, Hosting: provider.HostingSaaS, MaxRun: 24 * time.Hour,
				UserIsolation: true,
			},
		},
		{
			"a run limiter sets the target's cap: saas", &runLimitDriver{},
			Target{Hosting: provider.HostingSaaS},
			provider.Capabilities{
				Persistence: provider.PersistencePause, Hibernate: provider.HibernatePause, Access: provider.AccessInstanceTunnel,
				Egress: provider.EgressTunnel, Isolation: provider.IsolationProviderManaged, Hosting: provider.HostingSaaS, MaxRun: 24 * time.Hour,
			},
		},
		{
			"a run limiter sees the driver's default hosting", &runLimitDriver{},
			Target{},
			provider.Capabilities{
				Persistence: provider.PersistencePause, Hibernate: provider.HibernatePause, Access: provider.AccessInstanceTunnel,
				Egress: provider.EgressTunnel, Isolation: provider.IsolationProviderManaged, Hosting: provider.HostingSelfHosted,
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := CapabilitiesFor(tc.d, tc.t); got != tc.want {
				t.Fatalf("CapabilitiesFor = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestLimitsFor(t *testing.T) {
	declared := &stopDriver{limits: provider.ResourceLimits{MaxCPUMillis: 4000, MaxMemoryBytes: 8 << 30, MaxDiskBytes: 10 << 30}}
	for _, tc := range []struct {
		name    string
		d       Driver
		checked *provider.ResourceLimits
		want    provider.ResourceLimits
	}{
		{"no limits", &plainDriver{}, nil, provider.ResourceLimits{}},
		{"checked only", &plainDriver{}, &provider.ResourceLimits{MaxCPUMillis: 2000}, provider.ResourceLimits{MaxCPUMillis: 2000}},
		{"declared only", declared, nil, declared.limits},
		{
			"tighter of both per field", declared, &provider.ResourceLimits{MaxCPUMillis: 2000, MaxMemoryBytes: 16 << 30},
			provider.ResourceLimits{MaxCPUMillis: 2000, MaxMemoryBytes: 8 << 30, MaxDiskBytes: 10 << 30},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := LimitsFor(tc.d, Target{}, tc.checked); got != tc.want {
				t.Fatalf("LimitsFor = %+v, want %+v", got, tc.want)
			}
		})
	}
	r := &Router{Drivers: map[string]Driver{"d": declared}}
	if got := r.LimitsFor(Target{Driver: "d"}, nil); got != declared.limits {
		t.Fatalf("Router.LimitsFor = %+v", got)
	}
	if got := r.LimitsFor(Target{Driver: "missing"}, nil); got != (provider.ResourceLimits{}) {
		t.Fatalf("unknown driver must not invent limits: %+v", got)
	}
}

// TestRouterRedeliversTokenOnStopHibernate 覆盖 M7-1：休眠为停止的驱动每次 Ensure 成功后都投递这次启动的引导令牌；
// Ensure 失败时不投递；声明 stop 却不能投递的驱动启动失败；休眠为暂停的驱动不受影响。
func TestRouterRedeliversTokenOnStopHibernate(t *testing.T) {
	stop, broken, plain := &stopDriver{}, &stopNoDeliver{}, &plainDriver{}
	results := make(chan error, 1)
	r := &Router{
		Drivers: map[string]Driver{"stop": stop, "broken": broken, "plain": plain},
		Lookup: func(_ context.Context, _, targetID string) (Target, error) {
			return Target{ID: targetID, Driver: targetID}, nil
		},
		Report: func(_ context.Context, _ string, err error) error {
			results <- err
			return nil
		},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	ctx := context.Background()
	ensure := func(target, token string) error {
		t.Helper()
		req := provider.EnsureRequest{AttemptID: "op_1.1", Instance: provider.Instance{ID: "ins_1", TargetID: target}, Env: map[string]string{TokenEnv: token}}
		if err := r.Ensure(ctx, req); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-results:
			return err
		case <-time.After(5 * time.Second):
			t.Fatal("no result reported")
		}
		return nil
	}
	if err := ensure("stop", "ogi_first"); err != nil {
		t.Fatal(err)
	}
	if err := ensure("stop", "ogi_second"); err != nil {
		t.Fatal(err)
	}
	if want := []string{"ins_1:ogi_first", "ins_1:ogi_second"}; !slices.Equal(stop.delivered, want) {
		t.Fatalf("delivered %v, want %v", stop.delivered, want)
	}
	stop.ensureErr = errors.New("platform down")
	if err := ensure("stop", "ogi_third"); err == nil || len(stop.delivered) != 2 {
		t.Fatalf("a failed ensure must not deliver: %v %v", err, stop.delivered)
	}
	if err := ensure("broken", "ogi_x"); err == nil {
		t.Fatal("a stop driver without TokenDeliverer must fail to start")
	}
	if err := ensure("plain", "ogi_y"); err != nil {
		t.Fatalf("pause drivers are unaffected: %v", err)
	}
	caps, err := r.CapabilitiesFor(ctx, provider.Instance{ID: "ins_1", TargetID: "stop"})
	if err != nil || caps.Hibernate != provider.HibernateStop || caps.Access != provider.AccessInstanceTunnel {
		t.Fatalf("Router.CapabilitiesFor = %+v, %v", caps, err)
	}
	if _, err := r.CapabilitiesFor(ctx, provider.Instance{ID: "ins_1"}); err == nil {
		t.Fatal("an unplaced instance has no target capabilities")
	}
}

// egressDriver 支持原生出站策略（M7-6）：记录 Ensure 收到的策略与 ApplyEgress 的调用。
type egressDriver struct {
	plainDriver
	disabled bool
	ensured  []*provider.NativeEgress
	applied  []provider.NativeEgress
}

func (d *egressDriver) Ensure(_ context.Context, _ Target, r provider.EnsureRequest) error {
	d.ensured = append(d.ensured, r.Egress)
	return nil
}

func (d *egressDriver) EgressSpec() provider.EgressSpec {
	return provider.EgressSpec{Domains: true, PrivateDenied: true}
}

func (d *egressDriver) ApplyEgress(_ context.Context, _ Target, _ provider.Instance, p provider.NativeEgress) error {
	d.applied = append(d.applied, p)
	return nil
}

// TestRouterPlatformEgress：platform 目标的 Ensure 带上计算出的策略并在成功后记录；计算失败时不启动；不支持原生策略的驱动
// 不能以 platform 启动；能力按目标的出站方式声明。
func TestRouterPlatformEgress(t *testing.T) {
	ed, plain := &egressDriver{}, &plainDriver{}
	mode := map[string]string{"egress": provider.EgressPlatform, "plain": provider.EgressPlatform}
	results := make(chan error, 1)
	var policyErr error
	var recorded []string
	var gotAddrs []string
	r := &Router{
		Drivers: map[string]Driver{"egress": ed, "plain": plain},
		Lookup: func(_ context.Context, _, targetID string) (Target, error) {
			return Target{ID: targetID, Driver: targetID, EgressMode: mode[targetID]}, nil
		},
		Report: func(_ context.Context, _ string, err error) error {
			results <- err
			return nil
		},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Egress: func(_ context.Context, _ provider.Instance, t Target, spec provider.EgressSpec, addrs []string) (*provider.NativeEgress, error) {
			gotAddrs = addrs
			if policyErr != nil {
				return nil, policyErr
			}
			if t.EgressMode != provider.EgressPlatform || !spec.Domains {
				return nil, nil
			}
			return &provider.NativeEgress{Platform: addrs, AllowDomains: []string{"github.com"}}, nil
		},
		EgressApplied: func(_ context.Context, inst provider.Instance, _ Target, p provider.NativeEgress) error {
			recorded = append(recorded, inst.ID+":"+p.Digest())
			return nil
		},
	}
	ctx := context.Background()
	wait := func() error {
		select {
		case err := <-results:
			return err
		case <-time.After(5 * time.Second):
			t.Fatal("no result reported")
		}
		return nil
	}
	req := provider.EnsureRequest{AttemptID: "op_1.1", Instance: provider.Instance{ID: "ins_1", TargetID: "egress"}, Env: map[string]string{HubEnv: "hub:1"}}
	if err := r.Ensure(ctx, req); err != nil {
		t.Fatal(err)
	}
	if err := wait(); err != nil {
		t.Fatal(err)
	}
	if len(ed.ensured) != 1 || ed.ensured[0] == nil || ed.ensured[0].AllowDomains[0] != "github.com" || len(recorded) != 1 {
		t.Fatalf("ensured %+v, recorded %v", ed.ensured, recorded)
	}
	if !slices.Equal(gotAddrs, []string{"hub:1"}) {
		t.Fatalf("platform addresses %v", gotAddrs)
	}
	// tunnel 目标：策略为 nil，不记录。
	mode["egress"] = provider.EgressTunnel
	if err := r.Ensure(ctx, req); err != nil {
		t.Fatal(err)
	}
	if err := wait(); err != nil || ed.ensured[1] != nil || len(recorded) != 1 {
		t.Fatalf("tunnel: %v %+v %v", err, ed.ensured, recorded)
	}
	// 计算失败：不调用驱动。
	mode["egress"] = provider.EgressPlatform
	policyErr = errors.New("EGRESS_POLICY_TOO_LARGE")
	if err := r.Ensure(ctx, req); err != nil {
		t.Fatal(err)
	}
	if err := wait(); err == nil || len(ed.ensured) != 2 {
		t.Fatalf("policy error: %v, ensured %d", err, len(ed.ensured))
	}
	// 不支持原生策略的驱动不能以 platform 启动。
	if err := r.Ensure(ctx, provider.EnsureRequest{AttemptID: "op_2.1", Instance: provider.Instance{ID: "ins_2", TargetID: "plain"}}); err != nil {
		t.Fatal(err)
	}
	if err := wait(); err == nil {
		t.Fatal("a driver without native egress must not start a platform target")
	}
	if c := CapabilitiesFor(ed, Target{EgressMode: provider.EgressPlatform}); c.Egress != provider.EgressPlatform {
		t.Fatalf("egress capability %s", c.Egress)
	}
	if c := CapabilitiesFor(plain, Target{EgressMode: provider.EgressPlatform}); c.Egress != provider.EgressTunnel {
		t.Fatalf("unsupported driver egress capability %s", c.Egress)
	}
	if !slices.Equal(EgressModes(plain), []string{provider.EgressTunnel}) {
		t.Fatal("plain driver modes")
	}
	if err := r.ApplyEgress(ctx, provider.Instance{ID: "ins_1", TargetID: "egress"}, provider.NativeEgress{Minimal: true}); err != nil || len(ed.applied) != 1 {
		t.Fatalf("apply: %v", err)
	}
	if err := r.ApplyEgress(ctx, provider.Instance{ID: "ins_2", TargetID: "plain"}, provider.NativeEgress{}); err == nil {
		t.Fatal("apply on an unsupported driver must fail")
	}
	ed.disabled = true
	if c := CapabilitiesFor(ed, Target{EgressMode: provider.EgressPlatform}); c.Egress != provider.EgressTunnel || len(EgressModes(ed)) != 1 {
		t.Fatalf("a disabled egress applier must look unsupported: %s", c.Egress)
	}
	if _, ok := r.EgressSpecOf("egress"); ok {
		t.Fatal("a disabled egress applier has no spec")
	}
	ed.disabled = false
	if spec, ok := r.EgressSpecOf("egress"); !ok || !spec.Domains {
		t.Fatalf("spec: %v", ok)
	}
	if _, ok := r.EgressSpecOf("plain"); ok {
		t.Fatal("plain driver has no egress spec")
	}
}

func (d *egressDriver) PlatformEgressEnabled() bool { return !d.disabled }

var _ EgressApplier = (*egressDriver)(nil)

type sessionDriver struct {
	plainDriver
	deadline time.Time
}

func (d *sessionDriver) SessionDeadline(_ context.Context, _ Target, inst provider.Instance) (time.Time, bool, error) {
	if inst.ID == "ins_paused" {
		return time.Time{}, false, nil
	}
	return d.deadline, true, nil
}

// TestRouterSessionDeadline 覆盖 M7-5：只有实现 SessionLimiter 的驱动报告会话上限，其余驱动与没有运行中会话的实例不报告。
func TestRouterSessionDeadline(t *testing.T) {
	deadline := time.Date(2026, 10, 25, 8, 0, 0, 0, time.UTC)
	r := &Router{
		Drivers: map[string]Driver{"plain": &plainDriver{}, "vercel": &sessionDriver{deadline: deadline}, "e2b": &sessionDriver{deadline: deadline}},
		Lookup: func(_ context.Context, _, targetID string) (Target, error) {
			return Target{ID: targetID, Driver: targetID}, nil
		},
	}
	if got := r.SessionDrivers(); !slices.Equal(got, []string{"e2b", "vercel"}) {
		t.Fatalf("session drivers: %v", got)
	}
	ctx := context.Background()
	if d, ok, err := r.SessionDeadline(ctx, provider.Instance{ID: "ins_1", TargetID: "vercel"}); err != nil || !ok || !d.Equal(deadline) {
		t.Fatalf("vercel: %v %v %v", d, ok, err)
	}
	if _, ok, err := r.SessionDeadline(ctx, provider.Instance{ID: "ins_paused", TargetID: "e2b"}); err != nil || ok {
		t.Fatalf("paused: %v %v", ok, err)
	}
	if _, ok, err := r.SessionDeadline(ctx, provider.Instance{ID: "ins_1", TargetID: "plain"}); err != nil || ok {
		t.Fatalf("plain driver: %v %v", ok, err)
	}
	if _, _, err := r.SessionDeadline(ctx, provider.Instance{ID: "ins_1"}); err == nil {
		t.Fatal("an instance without a target must fail")
	}
}

type customImageDriver struct{ plainDriver }

func (customImageDriver) Capabilities() provider.Capabilities {
	return provider.Capabilities{CustomImage: true}
}

// TestCapabilitiesOf（M7-8）：调度按目标的驱动判断能否运行自定义镜像；驱动未注册时不能。
func TestCapabilitiesOf(t *testing.T) {
	r := &Router{Drivers: map[string]Driver{"yes": &customImageDriver{}, "no": &plainDriver{}}}
	if !r.CapabilitiesOf(Target{Driver: "yes"}).CustomImage || r.CapabilitiesOf(Target{Driver: "no"}).CustomImage ||
		r.CapabilitiesOf(Target{Driver: "missing"}).CustomImage {
		t.Fatal("custom image capability per driver")
	}
	if r.Capabilities().CustomImage {
		t.Fatal("the family capability does not claim custom images")
	}
}

func TestImagePrepareError(t *testing.T) {
	if ImagePrepareError(nil) != nil {
		t.Fatal("nil stays nil")
	}
	base := errors.New("pull denied")
	err := ImagePrepareError(base)
	if !errors.Is(err, base) || err.Error() != provider.CodeImagePrepareFailed+": pull denied" {
		t.Fatalf("wrapped: %v", err)
	}
	if !errors.Is(ImagePrepareError(context.Canceled), context.Canceled) || ImagePrepareError(context.Canceled).Error() != context.Canceled.Error() {
		t.Fatal("cancellation is not an image failure")
	}
}

// echoDriver 的 Ensure 失败，错误中回显请求带给平台的全部凭据（模拟在错误应答中回显请求的平台）。
type echoDriver struct{ plainDriver }

var errEcho = errors.New("platform rejected the request")

func (*echoDriver) Ensure(_ context.Context, t Target, r provider.EnsureRequest) error {
	return fmt.Errorf("%w: key %s token %s registry %s/%s", errEcho, t.APIKey, r.Env[TokenEnv], r.RegistryAuth.Token, r.RegistryAuth.Password)
}

// TestRouterRedactsRequestSecrets 覆盖密钥红线（AGENTS.md §3.6）：回报给控制器（写入操作记录）与写入日志的错误中，目标的
// API Key、引导令牌与仓库凭据被替换掉；errors.Is 仍然可用。
func TestRouterRedactsRequestSecrets(t *testing.T) {
	const key, token, regToken, regPassword = "sk-REDLINE-api-key-1", "ogi_REDLINE-token-1", "REDLINE-registry-token", "REDLINE-robot-password" //nolint:gosec // 测试用的假凭据
	results := make(chan error, 1)
	var logs bytes.Buffer
	r := &Router{
		Drivers: map[string]Driver{"echo": &echoDriver{}},
		Lookup: func(_ context.Context, _, targetID string) (Target, error) {
			return Target{ID: targetID, Driver: targetID, APIKey: key}, nil
		},
		Report: func(_ context.Context, _ string, err error) error {
			results <- err
			return nil
		},
		Logger: slog.New(slog.NewTextHandler(&logs, nil)),
	}
	err := r.Ensure(context.Background(), provider.EnsureRequest{
		AttemptID: "op_1.1", Instance: provider.Instance{ID: "ins_1", TargetID: "echo"}, Env: map[string]string{TokenEnv: token},
		RegistryAuth: &provider.RegistryAuth{Token: regToken, Username: "robot", Password: regPassword},
	})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case err = <-results:
	case <-time.After(5 * time.Second):
		t.Fatal("no result reported")
	}
	for _, s := range []string{key, token, regToken, regPassword} {
		if strings.Contains(err.Error(), s) || strings.Contains(logs.String(), s) {
			t.Fatalf("%q leaked: %v\n%s", s, err, logs.String())
		}
	}
	if !errors.Is(err, errEcho) || !strings.Contains(err.Error(), "[redacted]") {
		t.Fatalf("redacted error: %v", err)
	}
}

type inspectableDriver struct {
	plainDriver
	stopped bool
	known   bool
	err     error
}

func (d *inspectableDriver) IsStopped(context.Context, Target, provider.Instance) (bool, bool, error) {
	return d.stopped, d.known, d.err
}

func TestRouterIsStopped(t *testing.T) {
	const secretKey = "sandbox-api-key-super-secret"
	inst := provider.Instance{ID: "ins_1", TenantID: "tnt_1", TargetID: "tgt_1"}

	plainRouter := &Router{
		Drivers: map[string]Driver{"plain": &plainDriver{}},
		Lookup: func(context.Context, string, string) (Target, error) {
			return Target{ID: "tgt_1", Driver: "plain", APIKey: secretKey}, nil
		},
	}
	stopped, known, err := plainRouter.IsStopped(context.Background(), inst)
	if err != nil || known || stopped {
		t.Fatalf("plain driver IsStopped = (%v, %v, %v), want (false, false, nil)", stopped, known, err)
	}

	pausedDriver := &inspectableDriver{stopped: true, known: true}
	inspRouter := &Router{
		Drivers: map[string]Driver{"insp": pausedDriver},
		Lookup: func(context.Context, string, string) (Target, error) {
			return Target{ID: "tgt_1", Driver: "insp", APIKey: secretKey}, nil
		},
	}
	stopped, known, err = inspRouter.IsStopped(context.Background(), inst)
	if err != nil || !known || !stopped {
		t.Fatalf("paused driver IsStopped = (%v, %v, %v), want (true, true, nil)", stopped, known, err)
	}

	pausedDriver.stopped = false
	pausedDriver.known = true
	stopped, known, err = inspRouter.IsStopped(context.Background(), inst)
	if err != nil || !known || stopped {
		t.Fatalf("running driver IsStopped = (%v, %v, %v), want (false, true, nil)", stopped, known, err)
	}

	pausedDriver.stopped = false
	pausedDriver.known = false
	stopped, known, err = inspRouter.IsStopped(context.Background(), inst)
	if err != nil || known || stopped {
		t.Fatalf("transient unknown driver IsStopped = (%v, %v, %v), want (false, false, nil)", stopped, known, err)
	}

	pausedDriver.err = errors.New("upstream failed with key " + secretKey)
	stopped, known, err = inspRouter.IsStopped(context.Background(), inst)
	if err == nil || known || stopped {
		t.Fatalf("error driver IsStopped = (%v, %v, %v), want (false, false, err)", stopped, known, err)
	}
	if strings.Contains(err.Error(), secretKey) || !strings.Contains(err.Error(), "[redacted]") {
		t.Fatalf("expected api key redacted in IsStopped error: %v", err)
	}
}

type countingStopDriver struct {
	plainDriver
	mu    sync.Mutex
	calls int
}

func (d *countingStopDriver) Stop(context.Context, Target, provider.StopRequest) error {
	d.mu.Lock()
	d.calls++
	d.mu.Unlock()
	return nil
}

func (d *countingStopDriver) count() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.calls
}

func TestRouterStopDeduplicatesAttemptID(t *testing.T) {
	drv := &countingStopDriver{}
	results := make(chan error, 4)
	r := &Router{
		Drivers: map[string]Driver{"cnt": drv},
		Lookup: func(context.Context, string, string) (Target, error) {
			return Target{ID: "tgt_1", Driver: "cnt"}, nil
		},
		Report: func(_ context.Context, _ string, err error) error {
			results <- err
			return nil
		},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	req := provider.StopRequest{
		AttemptID: "op_1.1",
		Instance:  provider.Instance{ID: "ins_1", TenantID: "tnt_1", TargetID: "tgt_1"},
	}
	for range 2 {
		if err := r.Stop(context.Background(), req); err != nil {
			t.Fatalf("Router.Stop: %v", err)
		}
		select {
		case err := <-results:
			if err != nil {
				t.Fatalf("Stop reported error: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for Stop report")
		}
	}
	if got := drv.count(); got != 1 {
		t.Fatalf("driver Stop called %d times for identical AttemptID, want 1", got)
	}
	req.AttemptID = "op_1.2"
	if err := r.Stop(context.Background(), req); err != nil {
		t.Fatalf("Router.Stop new attempt: %v", err)
	}
	select {
	case err := <-results:
		if err != nil {
			t.Fatalf("Stop new attempt reported error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for Stop new attempt report")
	}
	if got := drv.count(); got != 2 {
		t.Fatalf("driver Stop called %d times after distinct AttemptID, want 2", got)
	}
}

func TestRouterVerifyStopAttemptBlocksStaleReplica(t *testing.T) {
	drv := &countingStopDriver{}
	var active bool
	makeRouter := func() (*Router, chan error) {
		results := make(chan error, 4)
		return &Router{
			Drivers: map[string]Driver{"cnt": drv},
			Lookup: func(context.Context, string, string) (Target, error) {
				return Target{ID: "tgt_1", Driver: "cnt"}, nil
			},
			Report: func(_ context.Context, _ string, err error) error {
				results <- err
				return nil
			},
			VerifyStopAttempt: func(context.Context, provider.Instance, string) (bool, error) {
				return active, nil
			},
			Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		}, results
	}
	replicaA, resA := makeRouter()
	replicaB, resB := makeRouter()
	req := provider.StopRequest{
		AttemptID: "op_cross.1",
		Instance:  provider.Instance{ID: "ins_1", TenantID: "tnt_1", TargetID: "tgt_1"},
	}
	active = true
	if err := replicaA.Stop(context.Background(), req); err != nil {
		t.Fatalf("replicaA.Stop: %v", err)
	}
	if err := <-resA; err != nil {
		t.Fatalf("replicaA result: %v", err)
	}
	if got := drv.count(); got != 1 {
		t.Fatalf("replicaA Stop count = %d, want 1", got)
	}
	// Replica A completed Stop + Ensure -> operation is no longer in await_stop attempt 1.
	active = false
	if err := replicaB.Stop(context.Background(), req); err != nil {
		t.Fatalf("replicaB.Stop: %v", err)
	}
	if err := <-resB; !errors.Is(err, provider.ErrStaleStop) {
		t.Fatalf("replicaB stale Stop result = %v, want ErrStaleStop", err)
	}
	if got := drv.count(); got != 1 {
		t.Fatalf("stale replicaB must NOT invoke driver Stop: calls = %d, want 1", got)
	}
}

type blockingStopDriver struct {
	plainDriver
	errCh chan error
}

func (d *blockingStopDriver) Stop(ctx context.Context, _ Target, _ provider.StopRequest) error {
	<-ctx.Done()
	d.errCh <- ctx.Err()
	return ctx.Err()
}

func TestRouterStopHonorsTimeoutBudget(t *testing.T) {
	drv := &blockingStopDriver{errCh: make(chan error, 1)}
	results := make(chan error, 1)
	r := &Router{
		Drivers: map[string]Driver{"blk": drv},
		Lookup: func(context.Context, string, string) (Target, error) {
			return Target{ID: "tgt_1", Driver: "blk"}, nil
		},
		Report: func(_ context.Context, _ string, err error) error {
			results <- err
			return nil
		},
		Timeout: 10 * time.Minute,
		Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	start := time.Now()
	if err := r.Stop(context.Background(), provider.StopRequest{
		AttemptID: "op_budget.1",
		Instance:  provider.Instance{ID: "ins_1", TenantID: "tnt_1", TargetID: "tgt_1"},
		Timeout:   40 * time.Millisecond,
	}); err != nil {
		t.Fatalf("Router.Stop: %v", err)
	}
	select {
	case err := <-results:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Stop result = %v, want context.DeadlineExceeded", err)
		}
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Fatalf("Stop did not honor 40ms timeout budget: took %s", elapsed)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for Stop timeout budget enforcement")
	}
}

type fencedStopDriver struct{ plainDriver }

func (*fencedStopDriver) StopGenerationFenced() bool { return true }

// TestRouterStopGenerationFenced 覆盖 v31 P1-3：
// 仅声明服务端按不可变运行代次隔离 Stop 的驱动（如 Vercel）返回 true；
// E2B / Daytona / OpenSandbox 等按复用 sandboxID 暂停的驱动及查找失败场景一律返回 false。
func TestRouterStopGenerationFenced(t *testing.T) {
	r := &Router{
		Drivers: map[string]Driver{
			"fenced":   &fencedStopDriver{},
			"unfenced": &plainDriver{},
		},
		Lookup: func(_ context.Context, _, targetID string) (Target, error) {
			if targetID == "tgt_err" {
				return Target{}, errors.New("lookup failed")
			}
			return Target{ID: targetID, Driver: targetID}, nil
		},
	}
	if !r.StopGenerationFenced(context.Background(), provider.Instance{ID: "ins_1", TenantID: "tnt_1", TargetID: "fenced"}) {
		t.Fatal("fenced driver must report StopGenerationFenced=true")
	}
	if r.StopGenerationFenced(context.Background(), provider.Instance{ID: "ins_1", TenantID: "tnt_1", TargetID: "unfenced"}) {
		t.Fatal("unfenced driver must report StopGenerationFenced=false")
	}
	if r.StopGenerationFenced(context.Background(), provider.Instance{ID: "ins_1", TenantID: "tnt_1", TargetID: "tgt_err"}) {
		t.Fatal("lookup error must fail closed to StopGenerationFenced=false")
	}
	if r.StopGenerationFenced(context.Background(), provider.Instance{ID: "ins_1", TenantID: "tnt_1"}) {
		t.Fatal("empty targetID must return StopGenerationFenced=false")
	}
}
