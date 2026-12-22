package cubesandbox

import (
	"context"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"net/url"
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

// external: CubeSandbox public API does not inject envd, so templates must run the image-bundled envd until /health is ready.
var cubeEnvdCommand = []string{"/usr/bin/envd"}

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
	_ sandbox.DescriptorProvider       = (*Driver)(nil)
	_ sandbox.EphemeralAbsenceVerifier = (*Driver)(nil)
	_ sandbox.StopGenerationFencer     = (*Driver)(nil)
	_ sandbox.RunLimiter               = (*Driver)(nil)
	_ sandbox.Renewer                  = (*Driver)(nil)
	_ sandbox.TemplatePreparer         = (*Driver)(nil)
	_ sandbox.SessionLimiter           = (*Driver)(nil)
	_ sandbox.TemplateRemover          = (*Driver)(nil)
	_ sandbox.StopStateInspector       = (*Driver)(nil)
	_ sandbox.RunInspector             = (*Driver)(nil)
)

func (d *Driver) Descriptor() domain.SandboxDriverDescriptor {
	desc, _ := domain.LookupSandboxDriverDescriptor(domain.SandboxDriverCubeSandbox)
	return desc
}

func (*Driver) StopGenerationFenced() bool { return false }

func (d *Driver) wire() *e2bwire.Client {
	return &e2bwire.Client{
		Prefix:       "cubesandbox",
		HTTP:         d.HTTP,
		PollInterval: d.PollInterval,
		TTL:          d.TTL,
		Templates:    d.Templates,
		Resolve:      d.Resolve,
	}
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
	return 0
}

func (d *Driver) Check(ctx context.Context, t sandbox.Target) provider.SandboxCheck {
	return d.wire().Check(ctx, t)
}

func (d *Driver) Ensure(ctx context.Context, t sandbox.Target, r provider.EnsureRequest) error {
	w := d.wire()
	s, err := w.Find(ctx, t, r.Instance.ID)
	if err != nil {
		return err
	}
	addrs := sandbox.PlatformAddrs(r.Env, d.Allow)
	var sess e2bwire.Session
	var eg e2bwire.PlatformEgress
	env := r.Env
	if s != nil {
		sess, err = w.Connect(ctx, t, s.SandboxID)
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
			return fmt.Errorf("cubesandbox: %w (%s)", ErrSandboxMissing, r.Instance.ID)
		}
		if eg, err = w.PlatformEgress(ctx, addrs); err != nil {
			return err
		}
		tpl, err := d.template(ctx, t, r.Image, r.Resources, r.RegistryAuth)
		if err != nil {
			return sandbox.ImagePrepareError(err)
		}
		sess, err = w.Create(ctx, t, w.CreateBody(tpl, r, eg.Allow, nil))
		if err != nil {
			return err
		}
	}
	if sess.SandboxID == "" && s != nil {
		sess.SandboxID = s.SandboxID
	}
	return w.RunScript(ctx, t, sess, e2bwire.BaseStartScript, env, eg.Pins, e2bwire.RouteHost)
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
			Status string `json:"status"`
		}
		if err := w.Do(ctx, t, http.MethodGet, "/templates/"+url.PathEscape(alias.TemplateID), nil, &tpl); err != nil {
			return "", err
		}
		switch strings.ToLower(tpl.Status) {
		case "ready":
			return name, nil
		case "failed", "error":
		default:
			return name, d.waitTemplate(ctx, t, alias.TemplateID, rec)
		}
	}
	disk := max((res.DiskBytes+(1<<30)-1)>>30, 1)
	var job struct {
		JobID      string `json:"jobID"`
		TemplateID string `json:"templateID"`
	}
	body := map[string]any{
		"name": rec.Name, "image": cubeImageRef(image), "cpu": rec.CPUCount * 1000, "memory": rec.MemoryMB,
		"writableLayerSize": fmt.Sprintf("%dG", disk), "command": cubeEnvdCommand,
		"exposedPorts": []int{e2bwire.EnvdPort}, "probePort": e2bwire.EnvdPort, "probePath": "/health",
	}
	if auth.Robot() {
		body["registryUsername"], body["registryPassword"] = auth.Username, auth.Password
	}
	if err := w.Do(ctx, t, http.MethodPost, "/templates", body, &job); err != nil {
		return "", w.RecordFailure(ctx, t, rec, err, secrets...)
	}
	rec.Status = "building"
	w.Record(ctx, t, rec)
	return name, w.WaitBuild(ctx, t, job.TemplateID, job.JobID, rec, secrets...)
}

func (d *Driver) waitTemplate(ctx context.Context, t sandbox.Target, templateID string, rec sandbox.Template) error {
	w := d.wire()
	for {
		var tpl struct {
			Status string `json:"status"`
		}
		if err := w.Do(ctx, t, http.MethodGet, "/templates/"+url.PathEscape(templateID), nil, &tpl); err != nil {
			return err
		}
		switch strings.ToLower(tpl.Status) {
		case "ready":
			rec.Status = "ready"
			w.Record(ctx, t, rec)
			return nil
		case "failed", "error":
			return w.RecordFailure(ctx, t, rec, fmt.Errorf("cubesandbox: template %s is %s", rec.Name, tpl.Status))
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("cubesandbox: waiting for template %s: %w", rec.Name, ctx.Err())
		case <-time.After(w.Interval()):
		}
	}
}

// external: CubeSandbox defaults to HTTPS pulls, so local/test loopback registries need an explicit http:// prefix.
func cubeImageRef(image string) string {
	host, _, _ := strings.Cut(image, "/")
	h, _, err := net.SplitHostPort(host)
	if err != nil {
		h = host
	}
	if h == "localhost" || strings.HasPrefix(h, "127.") {
		return "http://" + image
	}
	return image
}

func (d *Driver) RemoveTemplate(ctx context.Context, t sandbox.Target, tpl sandbox.Template) error {
	return d.wire().RemoveTemplate(ctx, t, tpl)
}
