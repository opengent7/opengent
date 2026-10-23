package sandbox

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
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
