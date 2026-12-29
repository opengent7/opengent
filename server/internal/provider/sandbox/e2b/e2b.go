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
	"strings"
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
	_ sandbox.Driver                    = (*Driver)(nil)
	_ sandbox.TokenDeliverer            = (*Driver)(nil)
	_ sandbox.DescriptorProvider        = (*Driver)(nil)
	_ sandbox.EphemeralAbsenceVerifier  = (*Driver)(nil)
	_ sandbox.StopGenerationFencer      = (*Driver)(nil)
	_ sandbox.RunLimiter                = (*Driver)(nil)
	_ sandbox.Renewer                   = (*Driver)(nil)
	_ sandbox.TemplatePreparer          = (*Driver)(nil)
	_ sandbox.EgressApplier             = (*Driver)(nil)
	_ sandbox.SessionLimiter            = (*Driver)(nil)
	_ sandbox.TemplateRemover           = (*Driver)(nil)
	_ sandbox.StopStateInspector        = (*Driver)(nil)
	_ sandbox.RunInspector              = (*Driver)(nil)
	_ sandbox.MigrationHandleDriver     = (*Driver)(nil)
	_ sandbox.HandleStateInspector      = (*Driver)(nil)
	_ sandbox.PlacementHandleDiscoverer = (*Driver)(nil)
)

func (*Driver) SupportsMigrationHandles() bool { return true }

func (d *Driver) Descriptor() domain.SandboxDriverDescriptor {
	desc, _ := domain.LookupSandboxDriverDescriptor(domain.SandboxDriverE2B)
	return desc
}

func (*Driver) StopGenerationFenced() bool { return false }

func (d *Driver) wire() *e2bwire.Client {
	return &e2bwire.Client{
		EnvdRoute:        e2bwire.RouteHeader,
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
	return d.EnsureWithToken(ctx, t, r, "")
}

func (d *Driver) EnsureWithToken(ctx context.Context, t sandbox.Target, r provider.EnsureRequest, token string) error {
	w := d.wire()
	if expectedHandle := strings.TrimSpace(r.ExpectedProviderHandle); expectedHandle != "" {
		sess, err := w.ActivateByHandle(ctx, t, r, TemplateName)
		if err != nil {
			return err
		}
		var eg e2bwire.PlatformEgress
		env := r.Env
		if r.Egress != nil {
			eg, err = w.PlatformEgress(ctx, d.policyPlatform(r.Egress, r.Env))
			if err != nil {
				return err
			}
			if err := d.updateNetwork(ctx, t, sess.SandboxID, eg.Allow, r.Egress); err != nil {
				return err
			}
		} else if token != "" || len(r.Env) > 0 {
			eg, err = w.PlatformEgress(ctx, d.policyPlatform(nil, r.Env))
			if err != nil {
				env = maps.Clone(r.Env)
				if env == nil {
					env = map[string]string{}
				}
				env[e2bwire.KeepPinsEnv] = "1"
			}
		}
		if token != "" || len(r.Env) > 0 {
			if err := w.StartRuntime(ctx, t, r.Instance, sess, e2bwire.BaseStartScript, env, eg.Pins, token); err != nil {
				return err
			}
		}
		if r.OnCreatedHandle != nil {
			r.OnCreatedHandle(sess.SandboxID)
		}
		return nil
	}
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
	s, err := w.FindInstance(ctx, t, r.Instance)
	if err != nil {
		return err
	}
	var sess e2bwire.Session
	var eg e2bwire.PlatformEgress
	env := r.Env
	if s != nil {
		sess, err = w.ResumeSession(ctx, t, s, r, TemplateName)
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
	if err := w.StartRuntime(ctx, t, r.Instance, sess, e2bwire.BaseStartScript, env, eg.Pins, token); err != nil {
		return err
	}
	if r.OnCreatedHandle != nil && sess.SandboxID != "" {
		r.OnCreatedHandle(sess.SandboxID)
	}
	return nil
}

func (d *Driver) DeliverToken(ctx context.Context, t sandbox.Target, inst provider.Instance, token string) error {
	return d.wire().DeliverToken(ctx, t, inst, token)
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

func (d *Driver) DiscoverHandle(ctx context.Context, t sandbox.Target, inst provider.Instance) (string, bool, error) {
	return d.wire().DiscoverHandle(ctx, t, inst)
}

func (d *Driver) InspectHandleState(ctx context.Context, t sandbox.Target, inst provider.Instance, providerHandle string) (sandbox.HandleState, error) {
	return d.wire().InspectHandleState(ctx, t, inst, providerHandle)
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

func unambiguousBuild(templateID string, latest e2bwire.TemplateBuild, older []e2bwire.TemplateBuild) bool {
	if latest.TemplateID != "" && latest.TemplateID != templateID {
		return false
	}
	for _, other := range older {
		if other.CreatedAt.IsZero() || !latest.CreatedAt.After(other.CreatedAt) ||
			other.BuildID == latest.BuildID || other.TemplateID != "" && other.TemplateID != templateID {
			return false
		}
	}
	return true
}

func (d *Driver) template(ctx context.Context, t sandbox.Target, image string, res provider.Resources, auth *provider.RegistryAuth) (string, error) {
	w := d.wire()
	secrets := []string{}
	if auth != nil {
		secrets = append(secrets, auth.Password, auth.Token)
	}
	name, cpus, memMB := TemplateName(image, res)
	rec := sandbox.Template{Name: name, Image: image, CPUCount: cpus, MemoryMB: memMB}
	if err := sandbox.ObserveTemplate(ctx, w.Templates, t, &rec); err != nil {
		return "", err
	}
	var tpl struct {
		TemplateID string                  `json:"templateID"`
		Builds     []e2bwire.TemplateBuild `json:"builds"`
	}
	previousID, err := w.LookupTemplateDetail(ctx, t, &rec, &tpl)
	if err != nil {
		return "", err
	}
	hiddenBuild := previousID == "" && rec.Prior != nil && rec.Prior.Bound && rec.Prior.Status == "building"
	if hiddenBuild {
		previousID = rec.Prior.ResourceID
		if err := w.Do(ctx, t, http.MethodGet, "/templates/"+url.PathEscape(previousID), nil, &tpl); err != nil {
			return "", err
		}
	}
	if previousID != "" {
		if tpl.TemplateID != "" && tpl.TemplateID != previousID {
			return "", sandbox.ErrTemplateIdentity
		}
		slices.SortFunc(tpl.Builds, func(a, b e2bwire.TemplateBuild) int { return b.CreatedAt.Compare(a.CreatedAt) })
		if len(tpl.Builds) > 0 {
			b := tpl.Builds[0]
			if !unambiguousBuild(previousID, b, tpl.Builds[1:]) {
				return "", sandbox.ErrTemplateIdentity
			}
			owned := rec.Prior != nil && rec.Prior.Bound && rec.Prior.ResourceID == previousID && rec.Prior.BuildID == b.BuildID && e2bwire.ValidID(b.BuildID)
			status := strings.ToLower(b.Status)
			if prior := rec.Prior; prior != nil && prior.ResourceID == previousID && prior.BuildID != "" && !owned {
				return "", fmt.Errorf("e2b: template build changed, reconciliation required: %w", sandbox.ErrTemplateIdentity)
			}
			if hiddenBuild {
				if !owned {
					return "", sandbox.ErrTemplateIdentity
				}
				return previousID, w.ResumeBuild(ctx, t, rec, auth, secrets...)
			}
			if prior := rec.Prior; prior != nil && prior.Bound && prior.Status == "failed" {
				if !owned || status != "error" && status != "failed" {
					return "", sandbox.ErrTemplateIdentity
				}
			}
			switch status {
			case "ready":
				if err := w.VerifyTemplateAlias(ctx, t, name, previousID); err != nil {
					return "", err
				}
				if owned && rec.Prior.Status == "building" {
					rec.ResourceID, rec.BuildID = previousID, b.BuildID
					rec.Status = "ready"
					return previousID, sandbox.RecordTemplate(ctx, w.Templates, t, rec)
				}
				return previousID, nil
			case "waiting":
				if !owned || rec.Prior.Status != "building" {
					return "", fmt.Errorf("e2b: waiting build requires verified registration, reconciliation required: %w", sandbox.ErrTemplateIdentity)
				}
				rec.ResourceID, rec.BuildID = previousID, b.BuildID
				return rec.ResourceID, w.StartBuild(ctx, t, rec, auth, secrets...)
			case "error", "failed":
				if owned && rec.Prior.Status == "building" {
					return previousID, w.WaitBuild(ctx, t, previousID, b.BuildID, rec, secrets...)
				}
				if prior := rec.Prior; prior != nil && prior.Bound && prior.Status != "failed" {
					return "", sandbox.ErrTemplateIdentity
				}
			case "building":
				if !e2bwire.ValidID(b.BuildID) {
					return "", sandbox.ErrTemplateIdentity
				}
				if !owned {
					w.Templates = nil
				}
				return previousID, w.WaitBuild(ctx, t, previousID, b.BuildID, rec, secrets...)
			default:
				return "", sandbox.ErrTemplateIdentity
			}
		} else if rec.Prior == nil || !rec.Prior.Bound || rec.Prior.Status != "building" {
			return "", sandbox.ErrTemplateIdentity
		}
	}
	if prior := rec.Prior; prior != nil && prior.Bound && prior.Status == "building" {
		return prior.ResourceID, w.ResumeBuild(ctx, t, rec, auth, secrets...)
	}
	if rec.Prior != nil && rec.Prior.Bound && rec.Prior.CredentialChanged {
		return "", sandbox.ErrTemplateIdentity
	}
	var created struct {
		TemplateID string `json:"templateID"`
		BuildID    string `json:"buildID"`
	}
	if err := w.Do(ctx, t, http.MethodPost, "/v3/templates", map[string]any{"name": name, "cpuCount": cpus, "memoryMB": memMB}, &created); err != nil {
		return "", w.RecordFailure(ctx, t, rec, err, secrets...)
	}
	if err := w.RecordBuild(ctx, t, &rec, previousID, created.TemplateID, created.BuildID); err != nil {
		return "", err
	}
	return rec.ResourceID, w.StartBuild(ctx, t, rec, auth, secrets...)
}

func (d *Driver) RemoveTemplate(ctx context.Context, t sandbox.Target, tpl sandbox.Template) error {
	return d.wire().RemoveTemplate(ctx, t, tpl)
}
