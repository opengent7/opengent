package space

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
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

// Perplexity SPACE 构建 OCI 模板会覆盖 /etc/passwd 与 /etc/group，启动脚本需补齐 agent/og-runtime 账号。
const accountScript = `
og_account() {
  getent group "$1" >/dev/null 2>&1 || getent group "$2" >/dev/null 2>&1 || echo "$1:x:$2:" >>/etc/group
  getent passwd "$1" >/dev/null 2>&1 || getent passwd "$2" >/dev/null 2>&1 || echo "$1:x:$2:$2::$3:$4" >>/etc/passwd
}
og_account agent 10001 /home/agent /bin/bash
og_account og-runtime 10002 /nonexistent /usr/sbin/nologin`

const startScript = e2bwire.PinScript + accountScript + `
p=/run/opengent-init.pid
if [ -f "$p" ] && kill -0 "$(cat "$p")" 2>/dev/null; then exit 0; fi
init=/opt/opengent/runtime/og-init
if command -v tini >/dev/null 2>&1; then set -- tini -s -- "$init"; else set -- "$init"; fi
setsid "$@" </dev/null >>/var/log/opengent-init.log 2>&1 &
echo $! >"$p"`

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
	_ sandbox.Driver             = (*Driver)(nil)
	_ sandbox.RunLimiter         = (*Driver)(nil)
	_ sandbox.Renewer            = (*Driver)(nil)
	_ sandbox.TemplatePreparer   = (*Driver)(nil)
	_ sandbox.SessionLimiter     = (*Driver)(nil)
	_ sandbox.StopStateInspector = (*Driver)(nil)
	_ sandbox.RunInspector       = (*Driver)(nil)
)

func (d *Driver) wire() *e2bwire.Client {
	return &e2bwire.Client{
		Prefix:       "space",
		HTTP:         d.HTTP,
		PollInterval: d.PollInterval,
		TTL:          d.TTL,
		Templates:    d.Templates,
		Resolve:      d.Resolve,
	}
}

// Perplexity SPACE ECW 拒绝 fromImageRegistry（400），模板镜像仅支持公开 Docker Hub 或预登记 AWS ECR，不支持自定义镜像。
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
	w := d.wire()
	s, err := w.Find(ctx, t, r.Instance.ID)
	if err != nil {
		return err
	}
	addrs := sandbox.PlatformAddrs(r.Env, d.Allow)
	var sess e2bwire.Session
	var eg e2bwire.PlatformEgress
	if s != nil {
		sess, err = w.Connect(ctx, t, s.SandboxID)
		if err != nil {
			return err
		}
		eg, _ = w.PlatformEgress(ctx, addrs)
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
	if sess.SandboxID == "" && s != nil {
		sess.SandboxID = s.SandboxID
	}
	return w.RunScript(ctx, t, sess, startScript, r.Env, eg.Pins, e2bwire.RouteHost)
}

// Perplexity SPACE 暂停提交后旧 Pod 回收期可能返 503 并短暂从列表消失，容忍轮询等待 paused。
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
	// SPACE 无 GET /templates/{id} 接口；别名查询仅在模板已发布时返 200，构建中或失败返 404。
	var alias struct {
		TemplateID string `json:"templateID"`
	}
	err := w.Do(ctx, t, http.MethodGet, "/templates/aliases/"+url.PathEscape(name), nil, &alias)
	if err == nil {
		return name, nil
	}
	if !e2bwire.NotFound(err) {
		return "", err
	}
	var created struct {
		TemplateID string `json:"templateID"`
		BuildID    string `json:"buildID"`
	}
	if err := w.Do(ctx, t, http.MethodPost, "/v3/templates", map[string]any{"name": name, "cpuCount": cpus, "memoryMB": memMB}, &created); err != nil {
		return "", w.RecordFailure(ctx, t, rec, err)
	}
	rec.Status = "building"
	w.Record(ctx, t, rec)
	if err := w.Do(ctx, t, http.MethodPost, "/v2/templates/"+url.PathEscape(created.TemplateID)+"/builds/"+url.PathEscape(created.BuildID), map[string]any{"fromImage": image}, nil); err != nil {
		return "", w.RecordFailure(ctx, t, rec, err)
	}
	return name, w.WaitBuild(ctx, t, created.TemplateID, created.BuildID, rec)
}
