package space

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/netip"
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

// external: Perplexity SPACE OCI template builds overwrite /etc/passwd and /etc/group, so bootstrap recreates agent/og-runtime users.
const accountScript = `
og_account() {
  getent group "$1" >/dev/null 2>&1 || getent group "$2" >/dev/null 2>&1 || echo "$1:x:$2:" >>/etc/group
  getent passwd "$1" >/dev/null 2>&1 || getent passwd "$2" >/dev/null 2>&1 || echo "$1:x:$2:$2::$3:$4" >>/etc/passwd
}
og_account agent 10001 /home/agent /bin/bash
og_account og-runtime 10002 /nonexistent /usr/sbin/nologin`

const startScript = e2bwire.PinScript + "\n" + accountScript + "\n" + e2bwire.LaunchInitScript

type Driver struct {
	Allow        []string
	HTTP         *http.Client
	PollInterval time.Duration
	TTL          time.Duration
	Templates    sandbox.TemplateRecorder
	Resolve      func(ctx context.Context, host string) ([]netip.Addr, error)

	stopGate sandbox.AttemptGate
}

var (
	_ sandbox.Driver                   = (*Driver)(nil)
	_ sandbox.TokenDeliverer           = (*Driver)(nil)
	_ sandbox.DescriptorProvider       = (*Driver)(nil)
	_ sandbox.EphemeralAbsenceVerifier = (*Driver)(nil)
	_ sandbox.StopGenerationFencer     = (*Driver)(nil)
	_ sandbox.RunLimiter               = (*Driver)(nil)
	_ sandbox.Renewer                  = (*Driver)(nil)
	_ sandbox.TemplatePreparer         = (*Driver)(nil)
	_ sandbox.TemplateRemover          = (*Driver)(nil)
	_ sandbox.SessionLimiter           = (*Driver)(nil)
	_ sandbox.StopStateInspector       = (*Driver)(nil)
	_ sandbox.RunInspector             = (*Driver)(nil)
)

func (d *Driver) Descriptor() domain.SandboxDriverDescriptor {
	desc, _ := domain.LookupSandboxDriverDescriptor(domain.SandboxDriverSpace)
	return desc
}

func (*Driver) StopGenerationFenced() bool { return false }

func (d *Driver) wire() *e2bwire.Client {
	return &e2bwire.Client{
		EnvdRoute:       e2bwire.RouteHost,
		AbsencePolls:    e2bwire.MissingPolls,
		Prefix:          "space",
		BuildOnlyLookup: true,
		HTTP:            d.HTTP,
		PollInterval:    d.PollInterval,
		TTL:             d.TTL,
		Templates:       d.Templates,
		Resolve:         d.Resolve,
	}
}

// external: Perplexity SPACE ECW rejects fromImageRegistry (400) and only allows public Docker Hub or pre-registered AWS ECR.
func (d *Driver) Capabilities() provider.Capabilities {
	return provider.Capabilities{
		Persistence: provider.PersistencePause, Hibernate: provider.HibernatePause, Access: provider.AccessInstanceTunnel,
		Egress: provider.EgressTunnel, Isolation: provider.IsolationProviderManaged, Hosting: provider.HostingSelfHosted,
		UserIsolation: true, CustomImage: false, Ephemeral: true, Fork: true,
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
	s, err := w.FindInstance(ctx, t, r.Instance)
	if err != nil {
		return err
	}
	addrs := sandbox.PlatformAddrs(r.Env, d.Allow)
	var sess e2bwire.Session
	var eg e2bwire.PlatformEgress
	env := r.Env
	if s != nil {
		sess, err = w.ResumeSession(ctx, t, s, r, TemplateName)
		if err != nil {
			return err
		}
		var egErr error
		eg, egErr = w.PlatformEgress(ctx, addrs)
		if egErr != nil {
			env = maps.Clone(r.Env)
			if env == nil {
				env = map[string]string{}
			}
			env[e2bwire.KeepPinsEnv] = "1"
		}
	} else {
		if !r.AllowCreateData {
			return fmt.Errorf("space: %w (%s)", ErrSandboxMissing, r.Instance.ID)
		}
		if r.RegistryAuth.Robot() {
			return sandbox.ImagePrepareError(errors.New("space: private registry credentials are not supported; use a public Docker Hub image or pre-registered AWS ECR repository"))
		}
		if eg, err = w.PlatformEgress(ctx, addrs); err != nil {
			return err
		}
		tpl, err := d.template(ctx, t, r.Image, r.Resources)
		if err != nil {
			return sandbox.ImagePrepareError(err)
		}
		sess, err = w.Create(ctx, t, w.CreateBody(tpl, r, eg.Allow, nil))
		if err != nil {
			return err
		}
	}
	return w.StartRuntime(ctx, t, r.Instance, sess, startScript, env, eg.Pins, token)
}

func (d *Driver) DeliverToken(ctx context.Context, t sandbox.Target, inst provider.Instance, token string) error {
	return d.wire().DeliverToken(ctx, t, inst, token)
}

func (d *Driver) VerifyEphemeralAbsent(ctx context.Context, t sandbox.Target, inst provider.Instance, providerHandle string) (bool, error) {
	return d.wire().VerifyEphemeralAbsent(ctx, t, inst, providerHandle)
}

func (d *Driver) RemoveTemplate(ctx context.Context, t sandbox.Target, tpl sandbox.Template) error {
	return d.wire().RemoveTemplate(ctx, t, tpl)
}

// external: Perplexity SPACE can return 503 and briefly hide a sandbox from listings while recycling the old pod during pause.
func (d *Driver) Stop(ctx context.Context, t sandbox.Target, r provider.StopRequest) error {
	return d.wire().Stop(ctx, t, r, &d.stopGate, true)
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
	_, err := d.template(ctx, t, image, res)
	return err
}

func (d *Driver) template(ctx context.Context, t sandbox.Target, image string, res provider.Resources) (string, error) {
	w := d.wire()
	name, cpus, memMB := TemplateName(image, res)
	rec := sandbox.Template{Name: name, Image: image, CPUCount: cpus, MemoryMB: memMB}
	if err := sandbox.ObserveTemplate(ctx, w.Templates, t, &rec); err != nil {
		return "", err
	}
	// external: Perplexity SPACE has no GET /templates/{id}; alias lookup returns 200 only once published and 404 while building or failed.
	previousID, err := w.LookupTemplateForBuild(ctx, t, rec)
	if err != nil {
		return "", err
	}
	if prior := rec.Prior; prior != nil && prior.Status == "building" && prior.Bound {
		if previousID == "" {
			return prior.ResourceID, w.ResumeBuild(ctx, t, rec, nil)
		}
		return prior.ResourceID, w.WaitBuild(ctx, t, prior.ResourceID, prior.BuildID, rec)
	}
	if previousID != "" {
		if prior := rec.Prior; prior != nil && prior.ResourceID == previousID && prior.Status == "failed" {
			return "", sandbox.ErrTemplateIdentity
		}
		return previousID, nil
	}
	var retryID string
	if prior := rec.Prior; prior != nil && prior.Bound && prior.Status == "ready" {
		rec.ConfirmedAbsentID = prior.ResourceID
	}
	if prior := rec.Prior; prior != nil && prior.Bound && prior.Status == "failed" {
		st, err := w.BuildStatus(ctx, t, prior.ResourceID, prior.BuildID)
		switch {
		case e2bwire.NotFound(err):
			if err := w.ConfirmAliasAbsent(ctx, t, name); err != nil {
				return "", err
			}
			rec.ConfirmedAbsentID = prior.ResourceID
		case err != nil:
			return "", err
		case st.Status == "failed" || st.Status == "error" || st.Status == "waiting":
			// external: SPACE hides failed templates and can leave rejected builds waiting.
			retryID = prior.ResourceID
		default:
			return "", sandbox.ErrTemplateIdentity
		}
	}
	var created struct {
		TemplateID string `json:"templateID"`
		BuildID    string `json:"buildID"`
	}
	if err := w.Do(ctx, t, http.MethodPost, "/v3/templates", map[string]any{"name": name, "cpuCount": cpus, "memoryMB": memMB}, &created); err != nil {
		return "", w.RecordFailure(ctx, t, rec, err)
	}
	if retryID != "" && created.TemplateID != retryID {
		return "", fmt.Errorf("space: retry returned another template, reconciliation required: %w", sandbox.ErrTemplateIdentity)
	}
	if err := w.RecordBuild(ctx, t, &rec, previousID, created.TemplateID, created.BuildID); err != nil {
		return "", err
	}
	return rec.ResourceID, w.StartBuild(ctx, t, rec, nil)
}
