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
	_ sandbox.TokenDeliverer           = (*Driver)(nil)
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
		EnvdRoute:    e2bwire.RouteHost,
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
	return w.StartRuntime(ctx, t, r.Instance, sess, e2bwire.BaseStartScript, env, eg.Pins, token)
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
	name, cpus, memMB = e2bwire.TemplateName(image, res)
	return fmt.Sprintf("%s-d%d", name, writableLayerGiB(res.DiskBytes)), cpus, memMB
}

func writableLayerGiB(bytes int64) int64 {
	return 1 + ((max(bytes, 1) - 1) >> 30)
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
	if err := sandbox.ObserveTemplate(ctx, w.Templates, t, &rec); err != nil {
		return "", err
	}
	type templateDetail struct {
		TemplateID string `json:"templateID"`
		BuildID    string `json:"buildID"`
		JobID      string `json:"jobID"`
		Status     string `json:"status"`
	}
	var tpl templateDetail
	previousID, err := w.LookupTemplateDetail(ctx, t, &rec, &tpl)
	if err != nil {
		return "", err
	}
	if prior := rec.Prior; previousID == "" && prior != nil && prior.Bound && prior.Status == "building" {
		return prior.ResourceID, w.WaitBuild(ctx, t, prior.ResourceID, prior.BuildID, rec, secrets...)
	}
	expectedJob := ""
	if prior := rec.Prior; previousID != "" && prior != nil && prior.Bound && prior.ResourceID == previousID {
		expectedJob = prior.BuildID
		if (prior.Status == "building" || expectedJob != "") && !e2bwire.ValidID(expectedJob) {
			return "", sandbox.ErrTemplateIdentity
		}
	}
	for poll := 0; previousID != ""; poll++ {
		if tpl.TemplateID != "" && tpl.TemplateID != previousID {
			return "", sandbox.ErrTemplateIdentity
		}
		for _, id := range []string{tpl.JobID, tpl.BuildID} {
			if id == "" {
				continue
			}
			if !e2bwire.ValidID(id) || (expectedJob != "" && id != expectedJob) {
				return "", sandbox.ErrTemplateIdentity
			}
			expectedJob = id
		}
		if prior := rec.Prior; prior != nil && prior.Bound && prior.ResourceID == previousID && prior.Status == "building" {
			return previousID, w.WaitBuild(ctx, t, previousID, prior.BuildID, rec, secrets...)
		}
		status := strings.ToLower(tpl.Status)
		if prior := rec.Prior; prior != nil && prior.Status == "failed" && prior.ResourceID == previousID && status != "failed" && status != "error" {
			return "", sandbox.ErrTemplateIdentity
		}
		if status == "ready" {
			return previousID, w.VerifyTemplateAlias(ctx, t, name, previousID)
		}
		if status == "failed" || status == "error" {
			if poll > 0 {
				return "", fmt.Errorf("cubesandbox: template %s is %s", name, status)
			}
			prior := rec.Prior
			if prior != nil && prior.Bound && (prior.Status != "failed" || !e2bwire.ValidID(prior.BuildID) ||
				tpl.JobID == "" && tpl.BuildID == "") {
				return "", sandbox.ErrTemplateIdentity
			}
			break
		}
		select {
		case <-ctx.Done():
			return "", fmt.Errorf("cubesandbox: waiting for template %s: %w", name, ctx.Err())
		case <-time.After(w.Interval()):
		}
		tpl = templateDetail{}
		if err := w.Do(ctx, t, http.MethodGet, "/templates/"+url.PathEscape(previousID), nil, &tpl); err != nil {
			return "", err
		}
	}

	if rec.Prior != nil && rec.Prior.Bound && rec.Prior.CredentialChanged {
		return "", sandbox.ErrTemplateIdentity
	}
	var job struct {
		JobID      string `json:"jobID"`
		TemplateID string `json:"templateID"`
	}
	body := map[string]any{
		"name": rec.Name, "image": cubeImageRef(image), "cpu": rec.CPUCount * 1000, "memory": rec.MemoryMB,
		"writableLayerSize": fmt.Sprintf("%dG", writableLayerGiB(res.DiskBytes)), "command": cubeEnvdCommand,
		"exposedPorts": []int{e2bwire.EnvdPort}, "probePort": e2bwire.EnvdPort, "probePath": "/health",
	}
	if auth.Robot() {
		body["registryUsername"], body["registryPassword"] = auth.Username, auth.Password
	}
	if err := w.Do(ctx, t, http.MethodPost, "/templates", body, &job); err != nil {
		return "", w.RecordFailure(ctx, t, rec, err, secrets...)
	}
	if err := w.RecordBuild(ctx, t, &rec, previousID, job.TemplateID, job.JobID); err != nil {
		return "", err
	}
	return job.TemplateID, w.WaitBuild(ctx, t, job.TemplateID, job.JobID, rec, secrets...)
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
