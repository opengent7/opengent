package e2b

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
)

const (
	apiKeyHeader = "X-API-KEY"
	envdPort     = 49983
	metaInstance = "opengent.instance"
	callTimeout  = 60 * time.Second
)

// 幂等以 root 启 og-init（内存快照恢复时进程仍在）并固定 /etc/hosts；
// accountScript 补齐 agent/og-runtime：Perplexity SPACE 构建 OCI 模板会覆盖 /etc/passwd 与 /etc/group。
const startScript = pinScript + accountScript + `
p=/run/opengent-init.pid
if [ -f "$p" ] && kill -0 "$(cat "$p")" 2>/dev/null; then exit 0; fi
init=/opt/opengent/runtime/og-init
if command -v tini >/dev/null 2>&1; then set -- tini -s -- "$init"; else set -- "$init"; fi
setsid "$@" </dev/null >>/var/log/opengent-init.log 2>&1 &
echo $! >"$p"`

const accountScript = `
og_account() {
  getent group "$1" >/dev/null 2>&1 || getent group "$2" >/dev/null 2>&1 || echo "$1:x:$2:" >>/etc/group
  getent passwd "$1" >/dev/null 2>&1 || getent passwd "$2" >/dev/null 2>&1 || echo "$1:x:$2:$2::$3:$4" >>/etc/passwd
}
og_account agent 10001 /home/agent /bin/bash
og_account og-runtime 10002 /nonexistent /usr/sbin/nologin`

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

const OptionSessionCap = domain.SandboxOptionSessionCap

var (
	_ sandbox.Driver             = (*Driver)(nil)
	_ sandbox.RunLimiter         = (*Driver)(nil)
	_ sandbox.Renewer            = (*Driver)(nil)
	_ sandbox.TemplatePreparer   = (*Driver)(nil)
	_ sandbox.EgressApplier      = (*Driver)(nil)
	_ sandbox.SessionLimiter     = (*Driver)(nil)
	_ sandbox.TemplateRemover    = (*Driver)(nil)
	_ sandbox.StopStateInspector = (*Driver)(nil)
	_ sandbox.RunInspector       = (*Driver)(nil)
)

func (d *Driver) PlatformEgressEnabled() bool { return d.PlatformEgress }

func (d *Driver) EgressSpec() provider.EgressSpec {
	return provider.EgressSpec{
		Domains: true, Wildcards: true, DomainPorts: []uint16{80, 443}, PlainHTTP: true, DenyCIDRs: true,
		PrivateDenied: true, OpenResolver: true,
	}
}

func (d *Driver) ApplyEgress(ctx context.Context, t sandbox.Target, inst provider.Instance, policy provider.NativeEgress) error {
	s, err := d.find(ctx, t, inst.ID)
	if err != nil {
		return err
	}
	if s == nil || s.State != "running" {
		return sandbox.ErrNoRunningSandbox
	}
	eg, err := d.platformEgress(ctx, d.policyPlatform(&policy, nil))
	if err != nil {
		return err
	}
	return d.updateNetwork(ctx, t, s.SandboxID, eg.allow, &policy)
}

func (d *Driver) policyPlatform(policy *provider.NativeEgress, env map[string]string) []string {
	if policy != nil && len(policy.Platform) > 0 {
		return policy.Platform
	}
	return sandbox.PlatformAddrs(env, d.Allow)
}

func network(allow []string, policy *provider.NativeEgress) map[string]any {
	allowOut := slices.Clone(allow)
	denyOut := []string{"0.0.0.0/0"}
	if policy != nil {
		allowOut = append(allowOut, policy.AllowDomains...)
		denyOut = append(denyOut, policy.DenyCIDRs...)
	}
	if allowOut == nil {
		allowOut = []string{}
	}
	return map[string]any{"denyOut": denyOut, "allowOut": allowOut}
}

// E2B PUT 整体替换网络策略，省略字段会被清除（仅列域名时默认放行 8.8.8.8）。
func (d *Driver) updateNetwork(ctx context.Context, t sandbox.Target, sandboxID string, allow []string, policy *provider.NativeEgress) error {
	if err := d.do(ctx, t, http.MethodPut, "/sandboxes/"+url.PathEscape(sandboxID)+"/network", network(allow, policy), nil); err != nil {
		return fmt.Errorf("e2b: update the network of sandbox %s: %w", sandboxID, err)
	}
	return nil
}

func (d *Driver) Capabilities() provider.Capabilities {
	return provider.Capabilities{
		Persistence: provider.PersistencePause, Hibernate: provider.HibernatePause, Access: provider.AccessInstanceTunnel,
		Egress: provider.EgressTunnel, Isolation: provider.IsolationProviderManaged, Hosting: provider.HostingSelfHosted,
		UserIsolation: true, CustomImage: true,
		MaxRun: d.MaxRunFor(sandbox.Target{Hosting: provider.HostingSelfHosted}),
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

type apiError struct {
	Status    int
	Code      int    `json:"code"`
	ErrorCode string `json:"error_code"`
	Message   string `json:"message"`
}

func (e *apiError) Error() string {
	return fmt.Sprintf("e2b: HTTP %d %s", e.Status, strings.TrimSpace(e.ErrorCode+" "+e.Message))
}

func notFound(err error) bool {
	var e *apiError
	return errors.As(err, &e) && e.Status == http.StatusNotFound
}

// Perplexity SPACE ECW 对未实现的 E2B 接口返回 501。
func notImplemented(err error) bool {
	var e *apiError
	return errors.As(err, &e) && e.Status == http.StatusNotImplemented
}

func unavailable(err error) bool {
	var e *apiError
	return errors.As(err, &e) && e.Status == http.StatusServiceUnavailable
}

func conflict(err error) bool {
	var e *apiError
	return errors.As(err, &e) && e.Status == http.StatusConflict
}

func (d *Driver) clientFor(t sandbox.Target) *http.Client {
	if t.Hosting == domain.SandboxSaaS && d.SaaSHTTP != nil {
		return d.SaaSHTTP
	}
	if d.HTTP != nil {
		return d.HTTP
	}
	return http.DefaultClient
}

func (d *Driver) ttlSeconds() int {
	if d.TTL <= 0 {
		return 3600
	}
	return int(d.TTL / time.Second)
}

func (d *Driver) interval() time.Duration {
	if d.PollInterval <= 0 {
		return 2 * time.Second
	}
	return d.PollInterval
}

func (d *Driver) do(ctx context.Context, t sandbox.Target, method, path string, body, out any) error {
	_, err := d.doHeader(ctx, t, method, path, body, out)
	return err
}

func (d *Driver) doHeader(ctx context.Context, t sandbox.Target, method, path string, body, out any) (http.Header, error) {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(t.Endpoint, "/")+path, rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set(apiKeyHeader, t.APIKey)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := d.clientFor(t).Do(req)
	if err != nil {
		return nil, fmt.Errorf("e2b: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return resp.Header, fmt.Errorf("e2b: read response body: %w", err)
	}
	if resp.StatusCode >= 300 {
		e := &apiError{Status: resp.StatusCode}
		_ = json.Unmarshal(raw, e)
		e.Message, e.ErrorCode = sandbox.Redact(e.Message, t.APIKey), sandbox.Redact(e.ErrorCode, t.APIKey)
		return resp.Header, e
	}
	if out != nil && len(raw) > 0 {
		return resp.Header, json.Unmarshal(raw, out)
	}
	return resp.Header, nil
}

func (d *Driver) Check(ctx context.Context, t sandbox.Target) provider.SandboxCheck {
	err := d.do(ctx, t, http.MethodGet, "/v2/sandboxes?limit=1", nil, nil)
	var e *apiError
	switch {
	case err == nil:
		return provider.SandboxCheck{Reachable: true, Authorized: true}
	case errors.As(err, &e) && (e.Status == http.StatusUnauthorized || e.Status == http.StatusForbidden):
		return provider.SandboxCheck{Reachable: true, Error: "the API key was rejected"}
	case errors.As(err, &e):
		return provider.SandboxCheck{Reachable: true, Error: e.Error()}
	}
	return provider.SandboxCheck{Error: err.Error()}
}

type listed struct {
	SandboxID string    `json:"sandboxID"`
	State     string    `json:"state"`
	StartedAt time.Time `json:"startedAt"`
}

type session struct {
	SandboxID       string  `json:"sandboxID"`
	EnvdAccessToken string  `json:"envdAccessToken"`
	Domain          *string `json:"domain"`
}

func (d *Driver) find(ctx context.Context, t sandbox.Target, instanceID string) (*listed, error) {
	q := url.Values{"metadata": {url.QueryEscape(metaInstance) + "=" + url.QueryEscape(instanceID)}, "state": {"running,paused"}} // 非 explode 的数组参数
	var items []listed
	if err := d.do(ctx, t, http.MethodGet, "/v2/sandboxes?"+q.Encode(), nil, &items); err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, nil
	}
	return &items[0], nil
}

// 数据只在沙箱内：非 AllowCreateData 时列表未查到绝不新建空沙箱，防丢数据或双沙箱。
var ErrSandboxMissing = errors.New("e2b: the instance's sandbox does not exist and creating an empty replacement is not allowed")

// 已发 /pause 后观测到更新 startedAt：绝不用 ErrStaleStop/ErrStopNotDispatched，保留已派发语义。
var ErrPauseSupersededRun = errors.New("e2b: pause observed on a newer sandbox run generation")

func (d *Driver) Ensure(ctx context.Context, t sandbox.Target, r provider.EnsureRequest) error {
	s, err := d.find(ctx, t, r.Instance.ID)
	if err != nil {
		return err
	}
	addrs := d.policyPlatform(r.Egress, r.Env)
	var sess session
	var eg platformEgress
	if s != nil {
		// tunnel 恢复不重发规则（/etc/hosts 补写失败不阻断）；platform 须先于 og-init 替换策略且失败即中止。
		if err := d.do(ctx, t, http.MethodPost, "/sandboxes/"+url.PathEscape(s.SandboxID)+"/connect", map[string]any{"timeout": d.ttlSeconds()}, &sess); err != nil {
			return err
		}
		if r.Egress != nil {
			if eg, err = d.platformEgress(ctx, addrs); err != nil {
				return err
			}
			id := cmp.Or(sess.SandboxID, s.SandboxID)
			if err := d.updateNetwork(ctx, t, id, eg.allow, r.Egress); err != nil {
				return err
			}
		} else {
			eg, _ = d.platformEgress(ctx, addrs)
		}
	} else {
		if !r.AllowCreateData {
			return fmt.Errorf("%w (%s)", ErrSandboxMissing, r.Instance.ID)
		}
		if eg, err = d.platformEgress(ctx, addrs); err != nil {
			return err
		}
		tpl, err := d.template(ctx, t, r.Image, r.Resources, r.RegistryAuth)
		if err != nil {
			return sandbox.ImagePrepareError(err)
		}
		if err := d.do(ctx, t, http.MethodPost, "/sandboxes", d.createRequest(tpl, r, eg.allow, r.Egress), &sess); err != nil {
			return err
		}
	}
	if sess.SandboxID == "" && s != nil {
		sess.SandboxID = s.SandboxID
	}
	return d.startInit(ctx, t, sess, r.Env, eg.pins)
}

type platformEgress struct {
	// 仅含 IP：E2B 的 allowOut 一旦包含域名就会自动放行 8.8.8.8（DNS/DoH 且 denyOut 无法屏蔽），留下 DNS 外传通道。
	allow []string
	pins  []string
}

var hostnameRE = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]{0,252})$`)

// 主机名在控制面解 IPv4 放行并固定 /etc/hosts，无 IPv4 即失败（不放域名）；E2B 固定拒私网，平台入口须为公网。
func (d *Driver) platformEgress(ctx context.Context, addrs []string) (platformEgress, error) {
	var eg platformEgress
	add := func(list *[]string, v string) {
		if !slices.Contains(*list, v) {
			*list = append(*list, v)
		}
	}
	for _, a := range addrs {
		host, _, err := net.SplitHostPort(a)
		if err != nil {
			continue
		}
		if ip, err := netip.ParseAddr(host); err == nil {
			add(&eg.allow, ip.Unmap().String())
			continue
		}
		if !hostnameRE.MatchString(host) {
			return platformEgress{}, fmt.Errorf("e2b: invalid platform host %q", host)
		}
		ips, err := d.resolve(ctx, host)
		if err != nil || len(ips) == 0 {
			return platformEgress{}, fmt.Errorf("e2b: the platform host %s has no IPv4 address; E2B sandboxes only allow platform addresses by IP: %v", host, err)
		}
		for _, ip := range ips {
			add(&eg.allow, ip.String())
		}
		add(&eg.pins, ips[0].String()+" "+host)
	}
	return eg, nil
}

func (d *Driver) resolve(ctx context.Context, host string) ([]netip.Addr, error) {
	rctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var ips []netip.Addr
	var err error
	if d.Resolve != nil {
		ips, err = d.Resolve(rctx, host)
	} else {
		ips, err = net.DefaultResolver.LookupNetIP(rctx, "ip4", host)
	}
	out := ips[:0:0]
	for _, ip := range ips {
		if ip = ip.Unmap(); ip.Is4() {
			out = append(out, ip)
		}
	}
	return out, err
}

func (d *Driver) createRequest(tpl string, r provider.EnsureRequest, allow []string, policy *provider.NativeEgress) map[string]any {
	return map[string]any{
		"templateID": tpl,
		"timeout":    d.ttlSeconds(),
		"autoPause":  true,
		"metadata":   map[string]string{metaInstance: r.Instance.ID, "opengent.tenant": r.Instance.TenantID},
		"network":    network(allow, policy),
	}
}

// 首次列表为空时按 missingPolls 复查，仅 AllowAbsent=true 才按已停返 nil（重启路径返 ErrSandboxMissing）；
// 仅未发 /pause 或确定性 4xx 拒绝时标 ErrStopNotDispatched，已发 /pause 后的等待错误保持不确定语义。
func (d *Driver) Stop(ctx context.Context, t sandbox.Target, r provider.StopRequest) error {
	key := ""
	if r.AttemptID != "" {
		key = t.ID + "\x00" + r.Instance.ID + "\x00" + r.AttemptID
	}
	return d.stopGate.Do(ctx, key, func() error {
		return d.stopOnce(ctx, t, r)
	})
}

func sandboxRunID(s *listed) string {
	if s == nil || s.SandboxID == "" || s.StartedAt.IsZero() {
		return ""
	}
	return s.SandboxID + "@" + s.StartedAt.UTC().Format(time.RFC3339Nano)
}

func (d *Driver) stopOnce(ctx context.Context, t sandbox.Target, r provider.StopRequest) error {
	s, err := d.find(ctx, t, r.Instance.ID)
	if err != nil {
		return fmt.Errorf("%w: %w", provider.ErrStopNotDispatched, err)
	}
	if s == nil {
		for range missingPolls {
			select {
			case <-ctx.Done():
				return fmt.Errorf("%w: e2b: confirm sandbox %s absent before stop: %w", provider.ErrStopNotDispatched, r.Instance.ID, ctx.Err())
			case <-time.After(d.interval()):
			}
			s, err = d.find(ctx, t, r.Instance.ID)
			if err != nil {
				return fmt.Errorf("%w: %w", provider.ErrStopNotDispatched, err)
			}
			if s != nil {
				break
			}
		}
		if s == nil {
			if r.AllowAbsent {
				return nil
			}
			return fmt.Errorf("%w: %w (%s)", provider.ErrStopNotDispatched, ErrSandboxMissing, r.Instance.ID)
		}
	}
	if s.State == "paused" {
		return nil
	}
	if r.ExpectedRunID != "" {
		cur := sandboxRunID(s)
		if cur == "" {
			return fmt.Errorf("%w: e2b sandbox %s has no startedAt to verify expected run %s", provider.ErrStopNotDispatched, r.Instance.ID, r.ExpectedRunID)
		}
		if cur != r.ExpectedRunID {
			return fmt.Errorf("%w: e2b sandbox %s moved to run %s (expected %s)", provider.ErrStaleStop, r.Instance.ID, cur, r.ExpectedRunID)
		}
	}
	if r.AllowStop != nil {
		allow, ferr := r.AllowStop(ctx)
		if ferr != nil {
			return fmt.Errorf("%w: %w", provider.ErrStopNotDispatched, ferr)
		}
		if !allow {
			return provider.ErrStaleStop
		}
	}
	targetStartedAt := s.StartedAt
	err = d.do(ctx, t, http.MethodPost, "/sandboxes/"+url.PathEscape(s.SandboxID)+"/pause", nil, nil)
	// Perplexity SPACE 暂停提交后旧 Pod 回收期可能返 503，同 409 轮询等待 paused（容忍短暂不可见）。
	if err != nil && !conflict(err) && !unavailable(err) {
		var ae *apiError
		if errors.As(err, &ae) && ae.Status >= 400 && ae.Status < 500 && ae.Status != http.StatusRequestTimeout && ae.Status != http.StatusTooManyRequests {
			return fmt.Errorf("%w: %w", provider.ErrStopNotDispatched, err)
		}
		return err
	}
	missing := 0
	if unavailable(err) {
		missing = missingPolls
	}
	return d.waitStateSince(ctx, t, r.Instance.ID, "paused", missing, targetStartedAt)
}

func (d *Driver) CurrentRunID(ctx context.Context, t sandbox.Target, inst provider.Instance) (runID string, ok bool, err error) {
	s, err := d.find(ctx, t, inst.ID)
	if err != nil {
		return "", false, err
	}
	if s == nil || s.State != "running" {
		return "", false, nil
	}
	id := sandboxRunID(s)
	return id, id != "", nil
}

func (d *Driver) IsStopped(ctx context.Context, t sandbox.Target, inst provider.Instance) (stopped, known bool, err error) {
	s, err := d.find(ctx, t, inst.ID)
	if err != nil {
		return false, false, err
	}
	if s == nil {
		return false, false, nil
	}
	switch s.State {
	case "paused":
		return true, true, nil
	case "running":
		return false, true, nil
	default:
		return false, false, nil
	}
}

// pause 返 503 后等待 paused 时容忍沙箱暂离列表的轮询次数。
const missingPolls = 30

func (d *Driver) waitState(ctx context.Context, t sandbox.Target, instanceID, want string, missing int) error {
	return d.waitStateSince(ctx, t, instanceID, want, missing, time.Time{})
}

func (d *Driver) waitStateSince(ctx context.Context, t sandbox.Target, instanceID, want string, missing int, stopStartedAt time.Time) error {
	for {
		s, err := d.find(ctx, t, instanceID)
		if err != nil {
			return err
		}
		if s == nil && missing <= 0 {
			return fmt.Errorf("e2b: the sandbox of %s disappeared while waiting for %s", instanceID, want)
		}
		if s == nil {
			missing--
		} else if want == "paused" && !stopStartedAt.IsZero() && s.StartedAt.After(stopStartedAt) {
			// startedAt 已晚于目标轮次（无论 running/paused）绝不返 nil 伪报停机，交由 ErrPauseSupersededRun 保留已派发语义。
			return fmt.Errorf("%w (%s: state=%s run=%s)", ErrPauseSupersededRun, instanceID, s.State, sandboxRunID(s))
		} else if s.State == want {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("e2b: waiting for the sandbox of %s to become %s: %w", instanceID, want, ctx.Err())
		case <-time.After(d.interval()):
		}
	}
}

func (d *Driver) Delete(ctx context.Context, t sandbox.Target, r provider.DeleteRequest) error {
	if r.KeepData {
		return provider.ErrDataNotProtected
	}
	s, err := d.find(ctx, t, r.Instance.ID)
	if err != nil || s == nil {
		return err
	}
	if err := d.do(ctx, t, http.MethodDelete, "/sandboxes/"+url.PathEscape(s.SandboxID), nil, nil); err != nil && !notFound(err) {
		return err
	}
	return nil
}

func (d *Driver) Renew(ctx context.Context, t sandbox.Target, inst provider.Instance) error {
	s, err := d.find(ctx, t, inst.ID)
	if err != nil || s == nil {
		return err
	}
	if s.State != "running" {
		return sandbox.ErrSandboxPaused
	}
	return d.do(ctx, t, http.MethodPost, "/sandboxes/"+url.PathEscape(s.SandboxID)+"/timeout", map[string]any{"timeout": d.ttlSeconds()}, nil)
}

func (d *Driver) SessionDeadline(ctx context.Context, t sandbox.Target, inst provider.Instance) (time.Time, bool, error) {
	limit := d.MaxRunFor(t)
	if limit <= 0 {
		return time.Time{}, false, nil
	}
	s, err := d.find(ctx, t, inst.ID)
	if err != nil || s == nil || s.State != "running" || s.StartedAt.IsZero() {
		return time.Time{}, false, err
	}
	return s.StartedAt.Add(limit).UTC(), true, nil
}

func TemplateName(image string, res provider.Resources) (name string, cpus, memMB int64) {
	cpus = max((res.CPUMillis+999)/1000, 1)
	memMB = max(res.MemoryBytes>>20, 512)
	memMB += memMB % 2 // 平台要求偶数
	sum := sha256.Sum256([]byte(image))
	return fmt.Sprintf("opengent-%s-c%d-m%d", hex.EncodeToString(sum[:6]), cpus, memMB), cpus, memMB
}

type templateBuild struct {
	BuildID   string    `json:"buildID"`
	Status    string    `json:"status"`
	CreatedAt time.Time `json:"createdAt"`
	Reason    *struct {
		Message string `json:"message"`
	} `json:"reason"`
}

func (d *Driver) Prepare(ctx context.Context, t sandbox.Target, image string, res provider.Resources) error {
	_, err := d.template(ctx, t, image, res, nil)
	return err
}

func (d *Driver) template(ctx context.Context, t sandbox.Target, image string, res provider.Resources, auth *provider.RegistryAuth) (string, error) {
	secrets := []string{}
	if auth != nil {
		secrets = append(secrets, auth.Password, auth.Token)
	}
	name, cpus, memMB := TemplateName(image, res)
	rec := sandbox.Template{Name: name, Image: image, CPUCount: cpus, MemoryMB: memMB}
	var alias struct {
		TemplateID string `json:"templateID"`
	}
	err := d.do(ctx, t, http.MethodGet, "/templates/aliases/"+url.PathEscape(name), nil, &alias)
	if err != nil && !notFound(err) {
		return "", err
	}
	if err == nil {
		var tpl struct {
			Builds []templateBuild `json:"builds"`
			// 仅 CubeSandbox 返回（无构建列表）。
			Status string `json:"status"`
		}
		if err := d.do(ctx, t, http.MethodGet, "/templates/"+url.PathEscape(alias.TemplateID), nil, &tpl); err != nil {
			if notImplemented(err) {
				// Perplexity SPACE 无模板详情接口，别名查询仅在已发布时返 200，构建中或失败返 404。
				return name, nil
			}
			return "", err
		}
		if len(tpl.Builds) == 0 && tpl.Status != "" {
			switch strings.ToLower(tpl.Status) {
			case "ready":
				return name, nil
			case "failed", "error":
			default:
				return name, d.waitCubeTemplate(ctx, t, alias.TemplateID, rec)
			}
		}
		slices.SortFunc(tpl.Builds, func(a, b templateBuild) int { return b.CreatedAt.Compare(a.CreatedAt) })
		if len(tpl.Builds) > 0 {
			switch b := tpl.Builds[0]; b.Status {
			case "ready":
				return name, nil
			case "building", "waiting":
				return name, d.waitBuild(ctx, t, alias.TemplateID, b.BuildID, rec, secrets...)
			}
		}
	}
	var created struct {
		TemplateID string `json:"templateID"`
		BuildID    string `json:"buildID"`
	}
	err = d.do(ctx, t, http.MethodPost, "/v3/templates", map[string]any{"name": name, "cpuCount": cpus, "memoryMB": memMB}, &created)
	if notFound(err) || methodNotAllowed(err) {
		return name, d.buildCubeTemplate(ctx, t, image, res, rec, auth)
	}
	if err != nil {
		return "", d.recordFailure(ctx, t, rec, err, secrets...)
	}
	rec.Status = "building"
	d.record(ctx, t, rec)
	start := map[string]any{"fromImage": image}
	if auth.Robot() {
		start["fromImageRegistry"] = map[string]any{"type": "registry", "username": auth.Username, "password": auth.Password}
	}
	if err := d.do(ctx, t, http.MethodPost, "/v2/templates/"+url.PathEscape(created.TemplateID)+"/builds/"+url.PathEscape(created.BuildID), start, nil); err != nil {
		return "", d.recordFailure(ctx, t, rec, err, secrets...)
	}
	return name, d.waitBuild(ctx, t, created.TemplateID, created.BuildID, rec, secrets...)
}

// CubeSandbox 不注入 envd，模板须以镜像自带 envd 为主进程待 /health 就绪后冻结。
var cubeEnvdCommand = []string{"/usr/bin/envd"}

func (d *Driver) buildCubeTemplate(ctx context.Context, t sandbox.Target, image string, res provider.Resources, rec sandbox.Template, auth *provider.RegistryAuth) error {
	secrets := []string{}
	if auth != nil {
		secrets = append(secrets, auth.Password, auth.Token)
	}
	disk := max((res.DiskBytes+(1<<30)-1)>>30, 1)
	var job struct {
		JobID      string `json:"jobID"`
		TemplateID string `json:"templateID"`
	}
	body := map[string]any{
		"name": rec.Name, "image": cubeImageRef(image), "cpu": rec.CPUCount * 1000, "memory": rec.MemoryMB,
		"writableLayerSize": fmt.Sprintf("%dG", disk), "command": cubeEnvdCommand,
		"exposedPorts": []int{envdPort}, "probePort": envdPort, "probePath": "/health",
	}
	if auth.Robot() {
		body["registryUsername"], body["registryPassword"] = auth.Username, auth.Password
	}
	if err := d.do(ctx, t, http.MethodPost, "/templates", body, &job); err != nil {
		return d.recordFailure(ctx, t, rec, err, secrets...)
	}
	rec.Status = "building"
	d.record(ctx, t, rec)
	return d.waitBuild(ctx, t, job.TemplateID, job.JobID, rec, secrets...)
}

func (d *Driver) waitCubeTemplate(ctx context.Context, t sandbox.Target, templateID string, rec sandbox.Template) error {
	for {
		var tpl struct {
			Status string `json:"status"`
		}
		if err := d.do(ctx, t, http.MethodGet, "/templates/"+url.PathEscape(templateID), nil, &tpl); err != nil {
			return err
		}
		switch strings.ToLower(tpl.Status) {
		case "ready":
			rec.Status = "ready"
			d.record(ctx, t, rec)
			return nil
		case "failed", "error":
			return d.recordFailure(ctx, t, rec, fmt.Errorf("e2b: template %s is %s", rec.Name, tpl.Status))
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("e2b: waiting for template %s: %w", rec.Name, ctx.Err())
		case <-time.After(d.interval()):
		}
	}
}

// CubeSandbox 默认按 https 拉取，开发/测试回环仓库须补 http:// 前缀。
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

func methodNotAllowed(err error) bool {
	var e *apiError
	return errors.As(err, &e) && e.Status == http.StatusMethodNotAllowed
}

func (d *Driver) waitBuild(ctx context.Context, t sandbox.Target, templateID, buildID string, rec sandbox.Template, secrets ...string) error {
	for {
		var st templateBuild
		path := "/templates/" + url.PathEscape(templateID) + "/builds/" + url.PathEscape(buildID) + "/status?limit=0"
		if err := d.do(ctx, t, http.MethodGet, path, nil, &st); err != nil {
			return err
		}
		switch st.Status {
		case "ready":
			rec.Status = "ready"
			d.record(ctx, t, rec)
			return nil
		case "error", "failed":
			msg := "template build failed"
			if st.Reason != nil && st.Reason.Message != "" {
				msg = st.Reason.Message
			}
			return d.recordFailure(ctx, t, rec, fmt.Errorf("e2b: build of template %s: %s", rec.Name, msg), secrets...)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("e2b: waiting for template %s: %w", rec.Name, ctx.Err())
		case <-time.After(d.interval()):
		}
	}
}

func (d *Driver) record(ctx context.Context, t sandbox.Target, rec sandbox.Template) {
	if d.Templates != nil {
		_ = d.Templates.RecordSandboxTemplate(ctx, t, rec)
	}
}

func (d *Driver) recordFailure(ctx context.Context, t sandbox.Target, rec sandbox.Template, err error, secrets ...string) error {
	// 此记录先于 Router 的错误脱敏写入数据库，必须在这里清除平台回显的凭据。
	err = sandbox.RedactError(err, append([]string{t.APIKey}, secrets...)...)
	rec.Status, rec.Error = "failed", err.Error()
	d.record(ctx, t, rec)
	return err
}

func envdURL(t sandbox.Target, sess session) (string, error) {
	if t.SandboxURL != "" {
		return strings.TrimRight(t.SandboxURL, "/"), nil
	}
	domain := ""
	if sess.Domain != nil {
		domain = *sess.Domain
	}
	if domain == "" {
		u, err := url.Parse(t.Endpoint)
		if err != nil {
			return "", err
		}
		domain = strings.TrimPrefix(u.Hostname(), "api.")
	}
	if slices.Contains(supportedDomains, domain) {
		return "https://sandbox." + domain, nil
	}
	return "https://" + strconv.Itoa(envdPort) + "-" + sess.SandboxID + "." + domain, nil
}

// 经 envd Connect 流启动 startScript；入口拒绝 E2b-Sandbox-* 头路由（CubeProxy 400 / SPACE 404）时改按 Host 路由重试。
func (d *Driver) startInit(ctx context.Context, t sandbox.Target, sess session, env map[string]string, pins []string) error {
	return d.runScript(ctx, t, sess, startScript, env, pins)
}

func (d *Driver) runScript(ctx context.Context, t sandbox.Target, sess session, script string, env map[string]string, args []string) error {
	base, err := envdURL(t, sess)
	if err != nil {
		return err
	}
	args = append([]string{"-c", script, "og-start"}, args...)
	msg, err := json.Marshal(map[string]any{
		"process": map[string]any{"cmd": "/bin/sh", "args": args, "envs": maps.Clone(env), "cwd": "/"},
	})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	err = d.startProcess(ctx, t, base, "", sess, msg)
	var re *routeError
	if errors.As(err, &re) && (re.status == http.StatusBadRequest || re.status == http.StatusNotFound) && sess.Domain != nil && *sess.Domain != "" {
		err = d.startProcess(ctx, t, base, strconv.Itoa(envdPort)+"-"+sess.SandboxID+"."+*sess.Domain, sess, msg)
	}
	return err
}

type routeError struct {
	status int
	body   string
}

func (e *routeError) Error() string {
	return fmt.Sprintf("e2b: start og-init: HTTP %d %s", e.status, e.body)
}

func (d *Driver) startProcess(ctx context.Context, t sandbox.Target, base, host string, sess session, msg []byte) error {
	var body bytes.Buffer
	body.WriteByte(0)
	_ = binary.Write(&body, binary.BigEndian, uint32(len(msg))) //nolint:gosec // 请求只有几 KB
	body.Write(msg)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/process.Process/Start", &body)
	if err != nil {
		return err
	}
	if host != "" {
		req.Host = host
	}
	req.Header.Set("Content-Type", "application/connect+json")
	req.Header.Set("Connect-Protocol-Version", "1")
	req.Header.Set("E2b-Sandbox-Id", sess.SandboxID)
	req.Header.Set("E2b-Sandbox-Port", strconv.Itoa(envdPort))
	req.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte("root:")))
	if sess.EnvdAccessToken != "" {
		req.Header.Set("X-Access-Token", sess.EnvdAccessToken)
	}
	resp, err := d.clientFor(t).Do(req)
	if err != nil {
		return fmt.Errorf("e2b: start og-init: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		return &routeError{status: resp.StatusCode, body: sandbox.Redact(strings.TrimSpace(string(raw)), sess.EnvdAccessToken)}
	}
	return sandbox.RedactError(readStartStream(resp.Body), sess.EnvdAccessToken)
}

func readStartStream(r io.Reader) error {
	for {
		var head [5]byte
		if _, err := io.ReadFull(r, head[:]); err != nil {
			return fmt.Errorf("e2b: start og-init: the stream ended before the process exited: %w", err)
		}
		n := binary.BigEndian.Uint32(head[1:])
		if n > 1<<20 {
			return errors.New("e2b: start og-init: oversized stream message")
		}
		raw := make([]byte, n)
		if _, err := io.ReadFull(r, raw); err != nil {
			return fmt.Errorf("e2b: start og-init: %w", err)
		}
		if head[0]&0x02 != 0 { // 流结束消息：成功时没有 error
			var end struct {
				Error *struct {
					Code    string `json:"code"`
					Message string `json:"message"`
				} `json:"error"`
			}
			_ = json.Unmarshal(raw, &end)
			if end.Error != nil {
				return fmt.Errorf("e2b: start og-init: %s %s", end.Error.Code, end.Error.Message)
			}
			return errors.New("e2b: start og-init: the stream ended before the process exited")
		}
		var ev struct {
			Event struct {
				End *struct {
					ExitCode int    `json:"exitCode"`
					Status   string `json:"status"`
					Error    string `json:"error"`
				} `json:"end"`
			} `json:"event"`
		}
		if err := json.Unmarshal(raw, &ev); err != nil {
			return fmt.Errorf("e2b: start og-init: %w", err)
		}
		if e := ev.Event.End; e != nil {
			if e.ExitCode != 0 || e.Error != "" {
				return fmt.Errorf("e2b: start og-init: %s %s", e.Status, e.Error)
			}
			return nil
		}
	}
}

func (d *Driver) RemoveTemplate(ctx context.Context, t sandbox.Target, tpl sandbox.Template) error {
	var alias struct {
		TemplateID string `json:"templateID"`
	}
	err := d.do(ctx, t, http.MethodGet, "/templates/aliases/"+url.PathEscape(tpl.Name), nil, &alias)
	if notFound(err) || (err == nil && alias.TemplateID == "") {
		return nil
	}
	if err != nil {
		return err
	}
	inUse, err := d.templateInUse(ctx, t, alias.TemplateID, tpl.Name)
	if err != nil {
		return err
	}
	if inUse {
		return sandbox.ErrTemplateInUse
	}
	if err := d.do(ctx, t, http.MethodDelete, "/templates/"+url.PathEscape(alias.TemplateID), nil, nil); err != nil && !notFound(err) {
		return err
	}
	return nil
}

func (d *Driver) templateInUse(ctx context.Context, t sandbox.Target, templateID, name string) (bool, error) {
	token := ""
	for range 1000 {
		q := url.Values{"state": {"running,paused"}, "limit": {"100"}}
		if token != "" {
			q.Set("nextToken", token)
		}
		var items []struct {
			TemplateID string `json:"templateID"`
			Alias      string `json:"alias"`
		}
		h, err := d.doHeader(ctx, t, http.MethodGet, "/v2/sandboxes?"+q.Encode(), nil, &items)
		if err != nil {
			return false, err
		}
		for _, it := range items {
			if it.TemplateID == templateID || it.Alias == name {
				return true, nil
			}
		}
		next := h.Get("X-Next-Token")
		if next == "" || next == token || len(items) == 0 {
			return false, nil
		}
		token = next
	}
	return true, nil
}
