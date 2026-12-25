package sandbox

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/provider"
)

func TestFlightKeyIsolation(t *testing.T) {
	parts := []string{"tenant", "registry"}
	options := map[string]string{"region": "one", "project": "two"}
	key := FlightKey("registry", 1, parts, options)
	if key != FlightKey("registry", 1, parts, map[string]string{"project": "two", "region": "one"}) {
		t.Fatal("equivalent requests must share a flight")
	}
	if key == FlightKey("image", 1, parts, options) {
		t.Fatal("different operations shared a flight")
	}

	original := flightKeySecret
	t.Cleanup(func() { flightKeySecret = original })
	flightKeySecret = []byte(rand.Text())
	if key == FlightKey("registry", 1, parts, options) {
		t.Fatal("flight key was independent of the process secret")
	}
}

type plainDriver struct{ deletes int }

type templateWriteProbe struct {
	calls  int
	cancel context.CancelFunc
}

func (p *templateWriteProbe) RecordSandboxTemplate(_ context.Context, target Target, _ Template) error {
	p.calls++
	if p.cancel != nil {
		p.cancel()
	}
	return fmt.Errorf("%w: %s", io.ErrUnexpectedEOF, target.APIKey)
}

func TestTemplateRegistrationLimit(t *testing.T) {
	target := Target{ID: "target", APIKey: "test-private-value"}
	tpl := Template{Name: "template", ResourceID: "created"}
	for _, tc := range []struct {
		name      string
		wantCalls int
		wantErr   error
	}{
		{"already canceled", 0, context.Canceled},
		{"canceled during registration", 1, context.Canceled},
		{"store unavailable", 3, io.ErrUnexpectedEOF},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			probe := &templateWriteProbe{}
			switch tc.wantCalls {
			case 0:
				cancel()
			case 1:
				probe.cancel = cancel
			}
			err := RecordTemplate(ctx, probe, target, tpl)
			if !errors.Is(err, tc.wantErr) || probe.calls != tc.wantCalls {
				t.Fatalf("unexpected registration result after %d calls", probe.calls)
			}
			if strings.Contains(err.Error(), target.APIKey) {
				t.Fatal("registration error exposed private data")
			}
		})
	}
}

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

type stopDriver struct {
	plainDriver
	ensureErr  error
	ensureEnvs []map[string]string
	delivered  []string
	limits     provider.ResourceLimits
}

func (d *stopDriver) Capabilities() provider.Capabilities {
	return provider.Capabilities{
		Persistence: provider.PersistenceSnapshot, Hibernate: provider.HibernateStop, Hosting: provider.HostingSaaS,
		MaxRun: 24 * time.Hour, UserIsolation: true, Access: provider.AccessNodeTunnel, Nodes: true, Egress: provider.EgressPlatform,
	}
}

func (d *stopDriver) Ensure(_ context.Context, _ Target, req provider.EnsureRequest) error {
	envCopy := map[string]string{}
	for k, v := range req.Env {
		envCopy[k] = v
	}
	d.ensureEnvs = append(d.ensureEnvs, envCopy)
	return d.ensureErr
}

func (d *stopDriver) DeliverToken(_ context.Context, _ Target, inst provider.Instance, token string) error {
	d.delivered = append(d.delivered, inst.ID+":"+token)
	return nil
}

func (d *stopDriver) Limits(Target) provider.ResourceLimits { return d.limits }

type stopNoDeliver struct{ plainDriver }

func (stopNoDeliver) Capabilities() provider.Capabilities {
	return provider.Capabilities{Hibernate: provider.HibernateStop}
}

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
			if got := CapabilitiesFor(tc.d, tc.t); !reflect.DeepEqual(got, tc.want) {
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
	for i, env := range stop.ensureEnvs {
		if _, leaked := env[TokenEnv]; leaked {
			t.Fatalf("Ensure call %d received stripped %s: %v", i, TokenEnv, env)
		}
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
	mode["egress"] = provider.EgressTunnel
	if err := r.Ensure(ctx, req); err != nil {
		t.Fatal(err)
	}
	if err := wait(); err != nil || ed.ensured[1] != nil || len(recorded) != 1 {
		t.Fatalf("tunnel: %v %+v %v", err, ed.ensured, recorded)
	}
	mode["egress"] = provider.EgressPlatform
	policyErr = errors.New("EGRESS_POLICY_TOO_LARGE")
	if err := r.Ensure(ctx, req); err != nil {
		t.Fatal(err)
	}
	if err := wait(); err == nil || len(ed.ensured) != 2 {
		t.Fatalf("policy error: %v, ensured %d", err, len(ed.ensured))
	}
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
	errKey   bool
}

func (d *sessionDriver) SessionDeadline(_ context.Context, t Target, inst provider.Instance) (time.Time, bool, error) {
	if d.errKey {
		return time.Time{}, false, errors.New("session error with secret=" + t.APIKey)
	}
	if inst.ID == "ins_paused" {
		return time.Time{}, false, nil
	}
	return d.deadline, true, nil
}

func TestRouterSessionDeadline(t *testing.T) {
	deadline := time.Date(2026, 10, 25, 8, 0, 0, 0, time.UTC)
	r := &Router{
		Drivers: map[string]Driver{"plain": &plainDriver{}, "vercel": &sessionDriver{deadline: deadline}, "e2b": &sessionDriver{deadline: deadline}, "err": &sessionDriver{errKey: true}},
		Lookup: func(_ context.Context, _, targetID string) (Target, error) {
			return Target{ID: targetID, Driver: targetID, APIKey: "sk-session-secret-9999"}, nil
		},
	}
	if got := r.SessionDrivers(); !slices.Equal(got, []string{"e2b", "err", "vercel"}) {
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
	if _, _, err := r.SessionDeadline(ctx, provider.Instance{ID: "ins_1", TargetID: "err"}); err == nil ||
		strings.Contains(err.Error(), "sk-session-secret-9999") || !strings.Contains(err.Error(), "[redacted]") {
		t.Fatalf("SessionDeadline error must redact API key, got %v", err)
	}
}

type egressErrDriver struct{ plainDriver }

func (egressErrDriver) EgressSpec() provider.EgressSpec { return provider.EgressSpec{} }
func (egressErrDriver) ApplyEgress(context.Context, Target, provider.Instance, provider.NativeEgress) error {
	return nil
}

func TestRouterNilLoggerDoesNotPanic(t *testing.T) {
	reported := make(chan error, 2)
	r := &Router{
		Drivers: map[string]Driver{"plain": &egressErrDriver{}},
		Lookup: func(_ context.Context, _, targetID string) (Target, error) {
			if targetID == "tgt_err" {
				return Target{}, errors.New("lookup failed")
			}
			return Target{ID: targetID, Driver: "plain"}, nil
		},
		Egress: func(context.Context, provider.Instance, Target, provider.EgressSpec, []string) (*provider.NativeEgress, error) {
			return &provider.NativeEgress{}, nil
		},
		EgressApplied: func(context.Context, provider.Instance, Target, provider.NativeEgress) error {
			return errors.New("egress record failed")
		},
		Report: func(_ context.Context, _ string, err error) error {
			reported <- err
			return errors.New("report failed")
		},
	}
	ctx := context.Background()
	if r.KeepsData(ctx, provider.Instance{ID: "ins_1", TargetID: "tgt_err"}) {
		t.Fatal("KeepsData lookup error must return false")
	}
	if err := r.Ensure(ctx, provider.EnsureRequest{Instance: provider.Instance{ID: "ins_1", TargetID: "tgt_ok"}, AttemptID: "op_1.1"}); err != nil {
		t.Fatalf("Ensure dispatch failed: %v", err)
	}
	select {
	case err := <-reported:
		if err != nil {
			t.Fatalf("expected nil driver error, got %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for Report")
	}
	if err := r.dispatchWithTimeout(ctx, provider.Instance{ID: "ins_1", TargetID: "tgt_ok"}, "op_2.1", "ensure", 0, func(context.Context, Driver, Target) error {
		return errors.New("driver failed")
	}); err != nil {
		t.Fatalf("dispatchWithTimeout failed: %v", err)
	}
	select {
	case err := <-reported:
		if err == nil || err.Error() != "driver failed" {
			t.Fatalf("expected driver failed, got %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for second Report")
	}
}

type customImageDriver struct{ plainDriver }

func (customImageDriver) Capabilities() provider.Capabilities {
	return provider.Capabilities{CustomImage: true}
}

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

type echoDriver struct{ plainDriver }

var errEcho = errors.New("platform rejected the request")

func (*echoDriver) Ensure(_ context.Context, t Target, r provider.EnsureRequest) error {
	return fmt.Errorf("%w: key %s token %s registry %s/%s", errEcho, t.APIKey, r.Env[TokenEnv], r.RegistryAuth.Token, r.RegistryAuth.Password)
}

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

type deleteGateDriver struct {
	plainDriver
	mu           sync.Mutex
	calls        int
	seenDeadline time.Duration
	block        bool
	started      chan struct{}
	release      chan struct{}
}

func (d *deleteGateDriver) Delete(ctx context.Context, _ Target, _ provider.DeleteRequest) error {
	dl, ok := ctx.Deadline()
	d.mu.Lock()
	d.calls++
	if ok {
		d.seenDeadline = time.Until(dl)
	}
	block := d.block
	started := d.started
	release := d.release
	d.mu.Unlock()
	if started != nil {
		select {
		case started <- struct{}{}:
		default:
		}
	}
	if block {
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

func TestRouterDeleteDeduplicatesAttemptIDAndCapsTimeout(t *testing.T) {
	drv := &deleteGateDriver{
		block:   true,
		started: make(chan struct{}, 2),
		release: make(chan struct{}),
	}
	results := make(chan error, 4)
	r := &Router{
		Drivers: map[string]Driver{"del": drv},
		Lookup: func(context.Context, string, string) (Target, error) {
			return Target{ID: "tgt_1", Driver: "del"}, nil
		},
		Report: func(_ context.Context, _ string, err error) error {
			results <- err
			return nil
		},
		Timeout: 10 * time.Minute,
		Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	req := provider.DeleteRequest{
		AttemptID: "op_del.1",
		Instance:  provider.Instance{ID: "ins_1", TenantID: "tnt_1", TargetID: "tgt_1"},
	}
	if err := r.Delete(context.Background(), req); err != nil {
		t.Fatalf("first Router.Delete: %v", err)
	}
	<-drv.started
	if err := r.Delete(context.Background(), req); err != nil {
		t.Fatalf("second Router.Delete: %v", err)
	}
	close(drv.release)
	for range 2 {
		select {
		case err := <-results:
			if err != nil {
				t.Fatalf("Delete reported error: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for Delete report")
		}
	}
	drv.mu.Lock()
	calls := drv.calls
	seen := drv.seenDeadline
	drv.mu.Unlock()
	if calls != 1 {
		t.Fatalf("driver Delete called %d times for identical AttemptID, want 1", calls)
	}
	if seen <= 0 || seen > defaultDeleteDispatchTimeout+time.Second {
		t.Fatalf("Delete deadline = %s, want bounded <= %s (strictly below 3m StopTimeout)", seen, defaultDeleteDispatchTimeout)
	}

	drvBlock := &deleteGateDriver{block: true, release: make(chan struct{})}
	resBlock := make(chan error, 1)
	rShort := &Router{
		Drivers: map[string]Driver{"del": drvBlock},
		Lookup: func(context.Context, string, string) (Target, error) {
			return Target{ID: "tgt_1", Driver: "del"}, nil
		},
		Report: func(_ context.Context, _ string, err error) error {
			resBlock <- err
			return nil
		},
		Timeout: 40 * time.Millisecond,
		Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	if err := rShort.Delete(context.Background(), provider.DeleteRequest{
		AttemptID: "op_del_to.1",
		Instance:  provider.Instance{ID: "ins_1", TenantID: "tnt_1", TargetID: "tgt_1"},
	}); err != nil {
		t.Fatalf("short Router.Delete: %v", err)
	}
	select {
	case err := <-resBlock:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("short Delete result = %v, want context.DeadlineExceeded", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for short Delete timeout")
	}
}

type ephemeralVerifyDriver struct {
	plainDriver
	absent bool
	err    error
	block  bool
	calls  int
}

func (d *ephemeralVerifyDriver) Capabilities() provider.Capabilities {
	return provider.Capabilities{Ephemeral: true}
}

func (d *ephemeralVerifyDriver) VerifyEphemeralAbsent(ctx context.Context, _ Target, _ provider.Instance, _ string) (bool, error) {
	d.calls++
	if d.block {
		<-ctx.Done()
		return false, ctx.Err()
	}
	return d.absent, d.err
}

func TestRouterDeleteVerifiesEphemeralAbsenceBounded(t *testing.T) {
	ctx := context.Background()
	wait := func(ch <-chan error) error {
		t.Helper()
		select {
		case err := <-ch:
			return err
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for delete report")
			return nil
		}
	}
	ephemeralInst := provider.Instance{ID: "ins_eph", TenantID: "tnt_1", TargetID: "tgt_1", DataClass: "ephemeral"}

	t.Run("passes when verified absent", func(t *testing.T) {
		drv := &ephemeralVerifyDriver{absent: true}
		results := make(chan error, 1)
		r := &Router{
			Drivers: map[string]Driver{"eph": drv},
			Lookup:  func(context.Context, string, string) (Target, error) { return Target{ID: "tgt_1", Driver: "eph"}, nil },
			Report:  func(_ context.Context, _ string, err error) error { results <- err; return nil },
			Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
		}
		if err := r.Delete(ctx, provider.DeleteRequest{AttemptID: "op_1.1", Instance: ephemeralInst}); err != nil {
			t.Fatal(err)
		}
		if err := wait(results); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if drv.calls != 1 {
			t.Fatalf("VerifyEphemeralAbsent calls = %d, want 1", drv.calls)
		}
	})

	t.Run("fails closed when still present", func(t *testing.T) {
		drv := &ephemeralVerifyDriver{absent: false}
		results := make(chan error, 1)
		r := &Router{
			Drivers: map[string]Driver{"eph": drv},
			Lookup:  func(context.Context, string, string) (Target, error) { return Target{ID: "tgt_1", Driver: "eph"}, nil },
			Report:  func(_ context.Context, _ string, err error) error { results <- err; return nil },
			Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
		}
		if err := r.Delete(ctx, provider.DeleteRequest{AttemptID: "op_2.1", Instance: ephemeralInst}); err != nil {
			t.Fatal(err)
		}
		if err := wait(results); err == nil || !strings.Contains(err.Error(), "still present") {
			t.Fatalf("expected still-present error, got %v", err)
		}
	})

	t.Run("fails closed when driver lacks verifier", func(t *testing.T) {
		drv := &plainDriver{}
		results := make(chan error, 1)
		r := &Router{
			Drivers: map[string]Driver{"plain": drv},
			Lookup: func(context.Context, string, string) (Target, error) {
				return Target{ID: "tgt_1", Driver: "plain"}, nil
			},
			Report: func(_ context.Context, _ string, err error) error { results <- err; return nil },
			Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		}
		if err := r.Delete(ctx, provider.DeleteRequest{AttemptID: "op_3.1", Instance: ephemeralInst}); err != nil {
			t.Fatal(err)
		}
		if err := wait(results); err == nil || !strings.Contains(err.Error(), "positive ephemeral absence verification") {
			t.Fatalf("expected missing verifier error, got %v", err)
		}
	})

	t.Run("bounds verification timeout", func(t *testing.T) {
		drv := &ephemeralVerifyDriver{block: true}
		results := make(chan error, 1)
		r := &Router{
			Drivers:                map[string]Driver{"eph": drv},
			Lookup:                 func(context.Context, string, string) (Target, error) { return Target{ID: "tgt_1", Driver: "eph"}, nil },
			Report:                 func(_ context.Context, _ string, err error) error { results <- err; return nil },
			EphemeralVerifyTimeout: 40 * time.Millisecond,
			Logger:                 slog.New(slog.NewTextHandler(io.Discard, nil)),
		}
		if err := r.Delete(ctx, provider.DeleteRequest{AttemptID: "op_4.1", Instance: ephemeralInst}); err != nil {
			t.Fatal(err)
		}
		if err := wait(results); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected DeadlineExceeded, got %v", err)
		}
	})
}

func TestRouterRegisterValidatesDriverInvariants(t *testing.T) {
	r := &Router{}
	if err := r.Register("bad_stop", &stopNoDeliver{}); err == nil {
		t.Fatal("expected Hibernate=stop without TokenDeliverer to be rejected")
	}
	if err := r.Register("bad_ephemeral", &syncDeleteTestDriver{}); err == nil {
		t.Fatal("expected Ephemeral=true without EphemeralAbsenceVerifier to be rejected")
	}
	if err := r.Register("ok_stop", &stopDriver{}); err != nil {
		t.Fatalf("valid stop driver rejected: %v", err)
	}
	if err := r.Register("ok_ephemeral", &ephemeralVerifyDriver{}); err != nil {
		t.Fatalf("valid ephemeral driver rejected: %v", err)
	}
	if err := r.ValidateDrivers(); err != nil {
		t.Fatalf("ValidateDrivers: %v", err)
	}
}
