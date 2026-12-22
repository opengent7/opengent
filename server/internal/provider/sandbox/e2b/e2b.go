package e2b

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/e2bwire"
)

const OptionSessionCap = domain.SandboxOptionSessionCap

var (
	ErrSandboxMissing     = e2bwire.ErrSandboxMissing
	ErrPauseSupersededRun = e2bwire.ErrPauseSupersededRun
)

var supportedDomains = []string{"e2b.app", "e2b.dev", "e2b.pro", "e2b-staging.dev"}

type Driver struct {
	Allow          []string
	HTTP           *http.Client
	SaaSHTTP       *http.Client
	PollInterval   time.Duration
	TTL            time.Duration
	Templates      sandbox.TemplateRecorder
	Resolve        func(ctx context.Context, host string) ([]netip.Addr, error)
	PlatformEgress bool
	SessionCap     time.Duration

	stopGate sandbox.AttemptGate
}

var (
	_ sandbox.Driver                   = (*Driver)(nil)
	_ sandbox.DescriptorProvider       = (*Driver)(nil)
	_ sandbox.EphemeralAbsenceVerifier = (*Driver)(nil)
	_ sandbox.StopGenerationFencer     = (*Driver)(nil)
	_ sandbox.RunLimiter               = (*Driver)(nil)
	_ sandbox.Renewer                  = (*Driver)(nil)
	_ sandbox.TemplatePreparer         = (*Driver)(nil)
	_ sandbox.EgressApplier            = (*Driver)(nil)
	_ sandbox.SessionLimiter           = (*Driver)(nil)
	_ sandbox.TemplateRemover          = (*Driver)(nil)
	_ sandbox.StopStateInspector       = (*Driver)(nil)
	_ sandbox.RunInspector             = (*Driver)(nil)
)

func (d *Driver) Descriptor() domain.SandboxDriverDescriptor {
	desc, _ := domain.LookupSandboxDriverDescriptor(domain.SandboxDriverE2B)
	return desc
}

func (*Driver) StopGenerationFenced() bool { return false }

func (d *Driver) wire() *e2bwire.Client {
	return &e2bwire.Client{
		Prefix:           "e2b",
		HTTP:             d.HTTP,
		SaaSHTTP:         d.SaaSHTTP,
		PollInterval:     d.PollInterval,
		TTL:              d.TTL,
		Templates:        d.Templates,
		Resolve:          d.Resolve,
		SupportedDomains: supportedDomains,
	}
}

func (d *Driver) PlatformEgressEnabled() bool { return d.PlatformEgress }

func (d *Driver) EgressSpec() provider.EgressSpec {
	return provider.EgressSpec{
		Domains: true, Wildcards: true, DomainPorts: []uint16{80, 443}, PlainHTTP: true, DenyCIDRs: true,
		PrivateDenied: true, OpenResolver: true,
	}
}

func (d *Driver) ApplyEgress(ctx context.Context, t sandbox.Target, inst provider.Instance, policy provider.NativeEgress) error {
	w := d.wire()
	s, err := w.Find(ctx, t, inst.ID)
	if err != nil {
		return err
	}
	if s == nil || s.State != "running" {
		return sandbox.ErrNoRunningSandbox
	}
	eg, err := w.PlatformEgress(ctx, d.policyPlatform(&policy, nil))
	if err != nil {
		return err
	}
	return d.updateNetwork(ctx, t, s.SandboxID, eg.Allow, &policy)
}

func (d *Driver) policyPlatform(policy *provider.NativeEgress, env map[string]string) []string {
	if policy != nil && len(policy.Platform) > 0 {
		return policy.Platform
	}
	return sandbox.PlatformAddrs(env, d.Allow)
}

// external: E2B PUT replaces the entire network policy and auto-allows 8.8.8.8 whenever domains are listed.
func (d *Driver) updateNetwork(ctx context.Context, t sandbox.Target, sandboxID string, allow []string, policy *provider.NativeEgress) error {
	if err := d.wire().Do(ctx, t, http.MethodPut, "/sandboxes/"+url.PathEscape(sandboxID)+"/network", e2bwire.Network(allow, policy), nil); err != nil {
		return fmt.Errorf("e2b: update the network of sandbox %s: %w", sandboxID, err)
	}
	return nil
}

func (d *Driver) Capabilities() provider.Capabilities {
	return provider.Capabilities{
		Persistence: provider.PersistencePause, Hibernate: provider.HibernatePause, Access: provider.AccessInstanceTunnel,
		Egress: provider.EgressTunnel, Isolation: provider.IsolationProviderManaged, Hosting: provider.HostingSelfHosted,
		UserIsolation: true, CustomImage: true, Ephemeral: true, Fork: true,
		EgressProfiles: []string{"default", "hermetic"},
		MaxRun:         d.MaxRunFor(sandbox.Target{Hosting: provider.HostingSelfHosted}),
	}
}

func (d *Driver) MaxRunFor(t sandbox.Target) time.Duration {
	if v := t.Options[OptionSessionCap]; v != "" {
		if c, err := domain.ParseSandboxSessionCap(v); err == nil {
			return c
		}
	}
	if t.Hosting == provider.HostingSaaS {
		return max(d.SessionCap, 0)
	}
	return 0
}

func (d *Driver) Check(ctx context.Context, t sandbox.Target) provider.SandboxCheck {
	return d.wire().Check(ctx, t)
}

func (d *Driver) Ensure(ctx context.Context, t sandbox.Target, r provider.EnsureRequest) error {
	w := d.wire()
	addrs := d.policyPlatform(r.Egress, r.Env)
	type egressRes struct {
		eg  e2bwire.PlatformEgress
		err error
	}
	egCh := make(chan egressRes, 1)
	go func() {
		eg, err := w.PlatformEgress(ctx, addrs)
		egCh <- egressRes{eg: eg, err: err}
	}()
	s, err := w.Find(ctx, t, r.Instance.ID)
	if err != nil {
		return err
	}
	var sess e2bwire.Session
	var eg e2bwire.PlatformEgress
	env := r.Env
	if s != nil {
		sess, err = w.Connect(ctx, t, s.SandboxID)
		if err != nil {
			return err
		}
		egRes := <-egCh
		if r.Egress != nil {
			if egRes.err != nil {
				return egRes.err
			}
			eg = egRes.eg
			id := cmp.Or(sess.SandboxID, s.SandboxID)
			if err := d.updateNetwork(ctx, t, id, eg.Allow, r.Egress); err != nil {
				return err
			}
		} else {
			if egRes.err != nil {
				env = maps.Clone(r.Env)
				if env == nil {
					env = map[string]string{}
				}
				env[e2bwire.KeepPinsEnv] = "1"
			} else {
				eg = egRes.eg
			}
		}
	} else {
		if !r.AllowCreateData {
			return fmt.Errorf("e2b: %w (%s)", ErrSandboxMissing, r.Instance.ID)
		}
		egRes := <-egCh
		if egRes.err != nil {
			return egRes.err
		}
		eg = egRes.eg
		tpl, err := d.template(ctx, t, r.Image, r.Resources, r.RegistryAuth)
		if err != nil {
			return sandbox.ImagePrepareError(err)
		}
		sess, err = w.Create(ctx, t, w.CreateBody(tpl, r, eg.Allow, r.Egress))
		if err != nil {
			return err
		}
	}
	if sess.SandboxID == "" && s != nil {
		sess.SandboxID = s.SandboxID
	}
	return w.RunScript(ctx, t, sess, e2bwire.BaseStartScript, env, eg.Pins, e2bwire.RouteHeader)
}

func (d *Driver) VerifyEphemeralAbsent(ctx context.Context, t sandbox.Target, inst provider.Instance, providerHandle string) (bool, error) {
	return d.wire().VerifyEphemeralAbsent(ctx, t, inst, providerHandle)
}

func (d *Driver) Stop(ctx context.Context, t sandbox.Target, r provider.StopRequest) error {
	return d.wire().Stop(ctx, t, r, &d.stopGate, false)
}

func (d *Driver) CurrentRunID(ctx context.Context, t sandbox.Target, inst provider.Instance) (string, bool, error) {
	return d.wire().CurrentRunID(ctx, t, inst)
}

func (d *Driver) IsStopped(ctx context.Context, t sandbox.Target, inst provider.Instance) (bool, bool, error) {
	return d.wire().IsStopped(ctx, t, inst)
}

func (d *Driver) Delete(ctx context.Context, t sandbox.Target, r provider.DeleteRequest) error {
	return d.wire().Delete(ctx, t, r)
}

func (d *Driver) Renew(ctx context.Context, t sandbox.Target, inst provider.Instance) error {
	return d.wire().Renew(ctx, t, inst)
}

func (d *Driver) SessionDeadline(ctx context.Context, t sandbox.Target, inst provider.Instance) (time.Time, bool, error) {
	return d.wire().SessionDeadline(ctx, t, inst, d.MaxRunFor(t))
}

func TemplateName(image string, res provider.Resources) (name string, cpus, memMB int64) {
	return e2bwire.TemplateName(image, res)
}

func (d *Driver) Prepare(ctx context.Context, t sandbox.Target, image string, res provider.Resources) error {
	_, err := d.template(ctx, t, image, res, nil)
	return err
}

func (d *Driver) template(ctx context.Context, t sandbox.Target, image string, res provider.Resources, auth *provider.RegistryAuth) (string, error) {
	w := d.wire()
	secrets := []string{}
	if auth != nil {
		secrets = append(secrets, auth.Password, auth.Token)
	}
	name, cpus, memMB := TemplateName(image, res)
	rec := sandbox.Template{Name: name, Image: image, CPUCount: cpus, MemoryMB: memMB}
	var alias struct {
		TemplateID string `json:"templateID"`
	}
	err := w.Do(ctx, t, http.MethodGet, "/templates/aliases/"+url.PathEscape(name), nil, &alias)
	if err != nil && !e2bwire.NotFound(err) {
		return "", err
	}
	if err == nil {
		var tpl struct {
			Builds []e2bwire.TemplateBuild `json:"builds"`
		}
		if err := w.Do(ctx, t, http.MethodGet, "/templates/"+url.PathEscape(alias.TemplateID), nil, &tpl); err != nil {
			return "", err
		}
		slices.SortFunc(tpl.Builds, func(a, b e2bwire.TemplateBuild) int { return b.CreatedAt.Compare(a.CreatedAt) })
		if len(tpl.Builds) > 0 {
			switch b := tpl.Builds[0]; b.Status {
			case "ready":
				return name, nil
			case "building", "waiting":
				return name, w.WaitBuild(ctx, t, alias.TemplateID, b.BuildID, rec, secrets...)
			}
		}
	}
	var created struct {
		TemplateID string `json:"templateID"`
		BuildID    string `json:"buildID"`
	}
	if err := w.Do(ctx, t, http.MethodPost, "/v3/templates", map[string]any{"name": name, "cpuCount": cpus, "memoryMB": memMB}, &created); err != nil {
		return "", w.RecordFailure(ctx, t, rec, err, secrets...)
	}
	rec.Status = "building"
	w.Record(ctx, t, rec)
	start := map[string]any{"fromImage": image}
	if auth.Robot() {
		start["fromImageRegistry"] = map[string]any{"type": "registry", "username": auth.Username, "password": auth.Password}
	}
	if err := w.Do(ctx, t, http.MethodPost, "/v2/templates/"+url.PathEscape(created.TemplateID)+"/builds/"+url.PathEscape(created.BuildID), start, nil); err != nil {
		return "", w.RecordFailure(ctx, t, rec, err, secrets...)
	}
	return name, w.WaitBuild(ctx, t, created.TemplateID, created.BuildID, rec, secrets...)
}

func (d *Driver) RemoveTemplate(ctx context.Context, t sandbox.Target, tpl sandbox.Template) error {
	return d.wire().RemoveTemplate(ctx, t, tpl)
}
