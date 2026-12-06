// Package e2b 是 E2B 协议的沙箱驱动（需求文档 §8.8.2；M2 U7）：E2B 云、E2B Embed（官方单机版）与 CubeSandbox 等兼容实现
// 共用，各实现的差异在驱动内处理。实例由 OpenGent Runtime 镜像构建的模板创建（模板按"镜像 × 规格"命名，首次需要时
// 用目标自己的平台凭据构建）；模板的启动命令在构建期执行并随快照保存，看不到创建时的变量，因此沙箱创建或恢复后经 envd
// 以 root 启动 og-init（幂等）。休眠映射为平台暂停（保留文件系统与内存）；单次运行有时长上限，控制面定期续期，到期未续
// 时平台自动暂停而不是销毁。出站只按 IP 放行 Gateway（实例经实例主动隧道访问与出站），不放行任何 DNS 服务器。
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
	// apiKeyHeader 是 E2B API 的认证头。
	apiKeyHeader = "X-API-KEY"
	// envdPort 是沙箱内 envd 的端口；平台的沙箱流量入口按请求头路由到它。
	envdPort = 49983
	// metaInstance 是标记沙箱所属实例的元数据键。
	metaInstance = "opengent.instance"
	// callTimeout 是单次平台调用的上限（模板构建与等待另有总上限：调用方 ctx）。
	callTimeout = 60 * time.Second
)

// startScript 以 root 在沙箱中启动 og-init：已在运行时不重复启动（恢复的内存快照中进程仍在）；冷启动后 /run 为空，重新启动。
// og-init 脱离 envd 的会话，tini（镜像中有时）作为子进程回收者。
//
// 位置参数是平台主机名的固定解析（"IP 主机名"，见 platformEgress）：沙箱的出站规则只放行 IP、不放行任何 DNS 服务器，
// 实例靠 /etc/hosts 解析平台地址。只在还没有带标记的行时追加（创建时写入，恢复时保留，内存与文件系统随暂停保存）。
//
// 账号补齐（accountScript）在启动 og-init 之前执行：Perplexity SPACE 由 OCI 镜像构建模板时用自己的基础系统账号替换
// /etc/passwd 与 /etc/group，镜像中的 agent（10001）与 og-runtime（10002）条目丢失（M7-2 实测）。og-init 按数字 UID
// 切换身份不受影响，但按名称查找用户的程序（envd 的进程用户、ssh、Node.js 的 os.userInfo()）会失败。条目已存在（E2B、
// CubeSandbox）或 UID 已被占用时不改动。
const startScript = pinScript + accountScript + `
p=/run/opengent-init.pid
if [ -f "$p" ] && kill -0 "$(cat "$p")" 2>/dev/null; then exit 0; fi
init=/opt/opengent/runtime/og-init
if command -v tini >/dev/null 2>&1; then set -- tini -s -- "$init"; else set -- "$init"; fi
setsid "$@" </dev/null >>/var/log/opengent-init.log 2>&1 &
echo $! >"$p"`

// accountScript 补齐 Runtime 镜像约定的 agent 与 og-runtime 账号（domain.ImageProtectedUsers）：名称与 UID 都不存在时追加。
const accountScript = `
og_account() {
  getent group "$1" >/dev/null 2>&1 || getent group "$2" >/dev/null 2>&1 || echo "$1:x:$2:" >>/etc/group
  getent passwd "$1" >/dev/null 2>&1 || getent passwd "$2" >/dev/null 2>&1 || echo "$1:x:$2:$2::$3:$4" >>/etc/passwd
}
og_account agent 10001 /home/agent /bin/bash
og_account og-runtime 10002 /nonexistent /usr/sbin/nologin`

// supportedDomains 是 E2B 云的沙箱域名，沙箱流量经统一入口 sandbox.<domain>（与官方 SDK 一致）。
var supportedDomains = []string{"e2b.app", "e2b.dev", "e2b.pro", "e2b-staging.dev"}

// Driver 实现 sandbox.Driver、sandbox.Renewer 与 sandbox.TemplatePreparer。
type Driver struct {
	// Allow 是实例可以访问的平台地址（host:port：注册服务、Tunnel Hub、凭据代换端点）；其余出站一律拒绝。E2B 的出站规则
	// 不区分端口，按主机放行。只在启动环境中没有平台地址时使用：正常情况下放行本次注入实例的地址（按目标的平台入口选择，
	// 直连或公网中继，D-080；sandbox.PlatformAddrs）。
	Allow []string
	// HTTP 为空时使用默认客户端。
	HTTP *http.Client
	// PollInterval 是等待模板构建与状态变化的轮询间隔，默认 2 秒。
	PollInterval time.Duration
	// TTL 是每次创建、恢复与续期设置的剩余运行时长，默认 1 小时；控制面在到期前续期（Renew）。
	TTL time.Duration
	// Templates 记录模板构建状态（展示用，可为空）；模板是否可用以平台为准。
	Templates sandbox.TemplateRecorder
	// Resolve 解析平台主机名的 IPv4 地址；为空时使用系统解析器（测试替换）。
	Resolve func(ctx context.Context, host string) ([]netip.Addr, error)
	// PlatformEgress 开放 egress=platform（M7-6，部署开关 sandbox.e2b_platform_egress）：只在该部署的平台通过 platform 模式的
	// 出站一致性测试后开启。
	PlatformEgress bool
	// SessionCap 是 E2B 云（hosting=saas）目标一次运行（从创建或恢复起）的默认最长时长（M7-5，部署配置
	// sandbox.e2b_session_cap，默认 24 小时 = E2B Pro 的连续运行上限；暂停再恢复即重置）。到上限时平台按 autoPause 暂停
	// 沙箱，控制器在此之前做计划内重启。0 表示没有上限。自托管目标（E2B Embed、CubeSandbox）默认没有上限，不受它影响
	// （用户待确认第 136 项）；目标的 session_cap 选项覆盖两者（MaxRunFor）。
	SessionCap time.Duration

	stopGate sandbox.AttemptGate
}

// OptionSessionCap 是目标的单次运行上限选项（domain.SandboxOptionSessionCap，已按 domain.ParseSandboxSessionCap 校验）。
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

// PlatformEgressEnabled 实现 sandbox.EgressApplier：按部署开关。
func (d *Driver) PlatformEgressEnabled() bool { return d.PlatformEgress }

// EgressSpec 实现 sandbox.EgressApplier（M7-6，egress=platform；plan-m7-sandbox-drivers.md 5.2）：allowOut 可以是 IP、CIDR
// 或域名（`*.` 通配，不含顶级域），域名只在 80（Host）/ 443（SNI）上判定；denyOut 只有 CIDR，且放行优先于拒绝（不能挖洞）；
// 平台固定拒绝私有与链路本地段（D-062，红线由此保证，platform 模式的一致性测试核实）；列出域名时 8.8.8.8 的全部流量
// 自动放行（DNS 外传通道，作为损失展示）。没有已知的条数上限。
func (d *Driver) EgressSpec() provider.EgressSpec {
	return provider.EgressSpec{
		Domains: true, Wildcards: true, DomainPorts: []uint16{80, 443}, PlainHTTP: true, DenyCIDRs: true,
		PrivateDenied: true, OpenResolver: true,
	}
}

// ApplyEgress 实现 sandbox.EgressApplier：经 PUT /sandboxes/{id}/network 整体替换运行中沙箱的出站规则（平台地址仍只按
// IP 放行）。沙箱已暂停或不存在时返回 sandbox.ErrNoRunningSandbox（恢复时由 Ensure 下发）。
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

// policyPlatform 返回放行的平台地址：策略中的平台地址（控制面按实例的平台入口计算）优先，其次是本次启动环境中的地址。
func (d *Driver) policyPlatform(policy *provider.NativeEgress, env map[string]string) []string {
	if policy != nil && len(policy.Platform) > 0 {
		return policy.Platform
	}
	return sandbox.PlatformAddrs(env, d.Allow)
}

// network 组装出站规则：默认拒绝，放行平台地址的 IP；有原生策略时另外放行其中的域名、追加其中的拒绝网段。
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

// updateNetwork 整体替换沙箱的出站规则（E2B 的 PUT /sandboxes/{id}/network；省略的字段被清除，dnsServers 省略即默认
// 8.8.8.8，只在列出域名时放行）。
func (d *Driver) updateNetwork(ctx context.Context, t sandbox.Target, sandboxID string, allow []string, policy *provider.NativeEgress) error {
	if err := d.do(ctx, t, http.MethodPut, "/sandboxes/"+url.PathEscape(sandboxID)+"/network", network(allow, policy), nil); err != nil {
		return fmt.Errorf("e2b: update the network of sandbox %s: %w", sandboxID, err)
	}
	return nil
}

// Capabilities 实现 sandbox.Driver。
func (d *Driver) Capabilities() provider.Capabilities {
	return provider.Capabilities{
		Persistence: provider.PersistencePause, Hibernate: provider.HibernatePause, Access: provider.AccessInstanceTunnel,
		Egress: provider.EgressTunnel, Isolation: provider.IsolationProviderManaged, Hosting: provider.HostingSelfHosted,
		// 自定义镜像（M7-8）：模板构建请求带上平台仓库的机器人凭据（E2B fromImageRegistry、CubeSandbox registryUsername /
		// registryPassword），按"构建 × 规格"一个模板，构建被回收后删除模板（RemoveTemplate）。
		UserIsolation: true, CustomImage: true,
		// 默认托管方式为自托管，没有单次运行上限；目标的上限见 MaxRunFor（sandbox.CapabilitiesFor 据此覆盖）。
		MaxRun: d.MaxRunFor(sandbox.Target{Hosting: provider.HostingSelfHosted}),
	}
}

// MaxRunFor 实现 sandbox.RunLimiter：目标一次运行的上限。目标的 session_cap 选项优先（0 表示不限）；没有时 E2B 云
// （hosting=saas）为 SessionCap，自托管不限（用户待确认第 136 项）。0 表示没有上限，不做计划内重启。
func (d *Driver) MaxRunFor(t sandbox.Target) time.Duration {
	if v := t.Options[OptionSessionCap]; v != "" {
		if c, err := domain.ParseSandboxSessionCap(v); err == nil {
			return c
		}
		// 写入前已校验；读到无法解析的值时按托管方式的默认值处理。
	}
	if t.Hosting == provider.HostingSaaS {
		return max(d.SessionCap, 0)
	}
	return 0
}

// apiError 是平台返回的错误。
type apiError struct {
	Status    int
	Code      int    `json:"code"`
	ErrorCode string `json:"error_code"`
	Message   string `json:"message"`
}

// Error 返回平台状态码及已脱敏的错误说明。
func (e *apiError) Error() string {
	return fmt.Sprintf("e2b: HTTP %d %s", e.Status, strings.TrimSpace(e.ErrorCode+" "+e.Message))
}

func notFound(err error) bool {
	var e *apiError
	return errors.As(err, &e) && e.Status == http.StatusNotFound
}

// notImplemented 是兼容实现没有的接口（Perplexity SPACE 的 ECW 对未实现的 E2B 接口返回 501）。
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

func (d *Driver) client() *http.Client {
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

// doHeader 与 do 相同，另外返回应答头（列表的分页令牌在 x-next-token 中）。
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
	resp, err := d.client().Do(req)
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
		// 错误信息中回显的 API Key 被替换掉（AGENTS.md §3.6）。
		e.Message, e.ErrorCode = sandbox.Redact(e.Message, t.APIKey), sandbox.Redact(e.ErrorCode, t.APIKey)
		return resp.Header, e
	}
	if out != nil && len(raw) > 0 {
		return resp.Header, json.Unmarshal(raw, out)
	}
	return resp.Header, nil
}

// Check 实现 sandbox.Driver：列出沙箱以校验 Endpoint 与 API Key（E2B 没有可读取的账号资源上限）。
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

// listed 是列表中的沙箱（只取用到的字段）。
type listed struct {
	SandboxID string `json:"sandboxID"`
	State     string `json:"state"`
	// StartedAt 是这次运行的开始时间（创建或恢复；ListedSandbox.startedAt）。
	StartedAt time.Time `json:"startedAt"`
}

// session 是创建、恢复返回的沙箱：envd 的访问令牌与沙箱流量的域名。
type session struct {
	SandboxID       string  `json:"sandboxID"`
	EnvdAccessToken string  `json:"envdAccessToken"`
	Domain          *string `json:"domain"`
}

// find 返回实例的沙箱（运行中或暂停中）；没有时返回 nil。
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

// ErrSandboxMissing 表示实例应当已有沙箱但列表未查到（例如暂停过渡期暂不可见或被外部删除）：
// 数据只在沙箱内，非 AllowCreateData 路径绝不新建空沙箱冒充原实例或制造双沙箱（D-126）。
var ErrSandboxMissing = errors.New("e2b: the instance's sandbox does not exist and creating an empty replacement is not allowed")

// ErrPauseSupersededRun 表示 POST /pause 发出后观测到沙箱以更新的 startedAt 进入 paused：
// 绝不使用 ErrStaleStop 或 ErrStopNotDispatched，保留已派发语义交由控制面按停机对账处理（D-126）。
var ErrPauseSupersededRun = errors.New("e2b: pause observed on a newer sandbox run generation")

// Ensure 实现 sandbox.Driver：已有沙箱时恢复（暂停中）或保持，没有时仅在 AllowCreateData 为真时由模板创建；随后确保 og-init 在运行。
func (d *Driver) Ensure(ctx context.Context, t sandbox.Target, r provider.EnsureRequest) error {
	s, err := d.find(ctx, t, r.Instance.ID)
	if err != nil {
		return err
	}
	addrs := d.policyPlatform(r.Egress, r.Env)
	var sess session
	var eg platformEgress
	if s != nil {
		// connect 恢复暂停的沙箱并只延长剩余时长；返回 envd 令牌。tunnel 方式的出站规则在创建时确定，恢复不重新下发；
		// /etc/hosts 中已有平台固定解析时脚本保留原样，只为没有的旧沙箱补写（解析失败时不补写，不阻止恢复）。有原生出站
		// 策略时（M7-6）在启动 og-init 之前整体替换为本次的策略，失败即启动失败。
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

// platformEgress 是放行平台地址的出站规则与实例内的固定解析。
type platformEgress struct {
	// allow 只含 IP 地址。E2B 的 allowOut 只要出现域名，平台就自动放行 8.8.8.8 的全部流量（DNS 与 DoH，denyOut 去不掉），
	// 实例可以经公共解析器把数据编码进查询名外传（plan-m7-sandbox-drivers.md 第九节、M7-1）；因此不放行任何域名。
	allow []string
	// pins 是 "IP 主机名"：平台地址是主机名时，沙箱内没有可用的 DNS，由 startScript 写入 /etc/hosts。
	pins []string
}

// hostnameRE 是可以写入 /etc/hosts 的主机名（字母、数字、点与连字符）。
var hostnameRE = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]{0,252})$`)

// platformEgress 计算平台地址（host:port）的放行规则：IP 地址原样放行；主机名在控制面解析为 IPv4 后按地址放行，并固定到
// 沙箱的 /etc/hosts。主机名没有 IPv4 地址时返回错误（宁可启动失败也不放行域名）。E2B 的出站规则不区分端口；E2B 固定
// 拒绝私有地址段，平台地址必须解析为公网地址（平台不能对公网开放时改用公网中继，D-080）。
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

// createRequest 组装创建请求：模板、元数据、到期自动暂停（保留内存）与出站规则。tunnel 方式只放行 Gateway（只有 IP，见
// platformEgress；不列出域名，因此 E2B 不会自动放行 8.8.8.8，dnsServers 也就无需设置）；platform 方式（M7-6）创建时就带上
// 原生策略，不存在先放开再收紧的窗口。
func (d *Driver) createRequest(tpl string, r provider.EnsureRequest, allow []string, policy *provider.NativeEgress) map[string]any {
	return map[string]any{
		"templateID": tpl,
		"timeout":    d.ttlSeconds(),
		"autoPause":  true,
		"metadata":   map[string]string{metaInstance: r.Instance.ID, "opengent.tenant": r.Instance.TenantID},
		"network":    network(allow, policy),
	}
}

// Stop 实现 sandbox.Driver：暂停沙箱（进程、内存与文件系统保留）。
//  1. 非空 AttemptID 经 stopGate 在执行边界抑制重复下发，防止同一 AttemptID 的迟到重复调用暂停随后已恢复的沙箱；
//  2. 首次列表为空时按 missingPolls 持续复查：若沙箱重新出现则暂停并等待 paused；连续复查仍不存在时，
//     仅当 r.AllowAbsent 为真（停止/休眠/撤回）才按已停止返回 nil，重启与默认调用返回 ErrSandboxMissing，绝不产出虚假停止成功；
//  3. 仅在尚未发送 /pause 或平台以确定性 4xx 拒绝受理时标记 ErrStopNotDispatched；
//     已发 /pause 后在 waitState 遇到的轮询/网络错误保持不确定错误语义（D-126）。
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
			// 无法读取当前运行标识（例如列表响应缺少 startedAt）：拒绝在无法核验代次时发送 /pause，并标记未派发（D-126）。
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
	// Perplexity SPACE 有时在暂停（suspend）已经提交、旧 Pod 还在回收时返回 503（M7-2 实测"sandbox changed before
	// suspended pod retirement"），暂停随后完成：与 409 一样等待进入 paused（由调用方 ctx 限时）；这期间沙箱可能短暂
	// 不在"运行中 / 已暂停"的列表中，最多容忍 missingPolls 次查询。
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

// CurrentRunID 实现 sandbox.RunInspector：返回运行中沙箱的 sandboxID@startedAt 作为运行轮次标识（D-126）。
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

// IsStopped 实现 sandbox.StopStateInspector：只读确认原沙箱是否明确进入 paused 终态（D-126）。
// 暂停过渡期沙箱可能短暂移出 running,paused 列表（s == nil），此时必须返回 known=false 而非已停止，
// 防止控制面提前确认 Stop 并在随后 Ensure 时为同一实例重复创建第二个沙箱。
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

// waitState 轮询实例的沙箱直到进入 want。
// missingPolls 是 pause 返回 503 后等待时容忍沙箱不在列表中的查询次数（按 PollInterval，默认约 1 分钟）。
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
			if s.State == "running" {
				// 目标轮次已完成暂停并由后续 Ensure 恢复进入新轮次（startedAt 推进），直接结束旧 Stop 轮询（D-126）。
				return nil
			}
			// 沙箱虽已 paused，但 startedAt 已晚于本次目标轮次：使用独立错误 ErrPauseSupersededRun（绝非 ErrStaleStop / ErrStopNotDispatched），
			// 保留已派发语义并交由控制面通过停机对账收敛（D-126）。
			return fmt.Errorf("%w (%s: %s)", ErrPauseSupersededRun, instanceID, sandboxRunID(s))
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

// Delete 实现 sandbox.Driver：删除沙箱与其数据。没有沙箱时视为已删除。
func (d *Driver) Delete(ctx context.Context, t sandbox.Target, r provider.DeleteRequest) error {
	if r.KeepData {
		// E2B 的数据只在沙箱内，删除沙箱即删除数据。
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

// Renew 实现 sandbox.Renewer：把运行中沙箱的剩余时长重置为 TTL。没有沙箱时不处理；沙箱已在平台侧暂停时返回
// sandbox.ErrSandboxPaused，由控制面同步为休眠状态以便下次进入时自动唤醒。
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

// SessionDeadline 实现 sandbox.SessionLimiter（M7-5）：运行中沙箱的开始时间（列表接口的 startedAt，恢复后为恢复时间）加
// 目标的上限（MaxRunFor）。目标没有上限（自托管默认）时不访问平台；沙箱不存在、已暂停或平台没有返回开始时间时 ok 为
// false。只读，不唤醒暂停的沙箱。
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

// TemplateName 是镜像与规格对应的模板名：E2B 的 CPU 与内存由模板决定，不同规格需要不同模板。
func TemplateName(image string, res provider.Resources) (name string, cpus, memMB int64) {
	cpus = max((res.CPUMillis+999)/1000, 1)
	memMB = max(res.MemoryBytes>>20, 512)
	memMB += memMB % 2 // 平台要求偶数
	sum := sha256.Sum256([]byte(image))
	return fmt.Sprintf("opengent-%s-c%d-m%d", hex.EncodeToString(sum[:6]), cpus, memMB), cpus, memMB
}

// templateBuild 是模板的一次构建（只取用到的字段）。
type templateBuild struct {
	BuildID   string    `json:"buildID"`
	Status    string    `json:"status"`
	CreatedAt time.Time `json:"createdAt"`
	Reason    *struct {
		Message string `json:"message"`
	} `json:"reason"`
}

// Prepare 确保目标上存在镜像与规格对应的模板（接入目标或 Runtime 版本变更后预先构建）。
func (d *Driver) Prepare(ctx context.Context, t sandbox.Target, image string, res provider.Resources) error {
	_, err := d.template(ctx, t, image, res, nil)
	return err
}

// template 返回可用的模板名：已有就绪的构建时直接使用，构建中时等待，没有或最近一次构建失败时构建。auth 为平台仓库的
// 机器人凭据时（自定义镜像，M7-8）随构建请求交给平台拉取镜像：E2B 为 fromImageRegistry（type registry），CubeSandbox 为
// registryUsername / registryPassword。凭据只能换取该租户仓库的拉取令牌，60 天内有效。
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
			// Status 只有 CubeSandbox 返回（模板详情没有构建列表）。
			Status string `json:"status"`
		}
		if err := d.do(ctx, t, http.MethodGet, "/templates/"+url.PathEscape(alias.TemplateID), nil, &tpl); err != nil {
			if notImplemented(err) {
				// Perplexity SPACE（ECW）没有模板详情接口；它的别名查询只在模板已发布（最近一次构建成功）时返回 200，
				// 构建中或失败时返回 404（随后走下面的重新构建）。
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
		// CubeSandbox：没有 E2B 的模板构建接口，用它自己的 POST /templates。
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

// cubeEnvdCommand 是 CubeSandbox 模板的主进程：镜像中自带的 envd（CubeSandbox 的公开接口不注入 envd）。模板在 envd
// 就绪（49983 /health 返回 2xx）后冻结快照；og-init 与 E2B 上一样在沙箱创建后经 envd 启动。
var cubeEnvdCommand = []string{"/usr/bin/envd"}

// buildCubeTemplate 以 CubeSandbox 的模板接口构建模板（CPU 为毫核，内存为 MiB，可写层按磁盘规格）。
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

// waitCubeTemplate 等待 CubeSandbox 上正在构建的模板（模板详情的 status）就绪。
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

// cubeImageRef 为回环地址上的明文仓库加 http:// 前缀（CubeSandbox 默认按 https 拉取；只用于开发与测试环境）。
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

// waitBuild 轮询构建状态直到就绪或失败。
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
		// 记录仅用于展示；平台构建结果仍是事实来源，记录失败不应改变构建结果。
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

// envdURL 返回沙箱流量入口：目标显式配置的地址（自托管的 client-proxy）优先；E2B 云的域名经统一入口，其余按
// <端口>-<沙箱>.<域名>。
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

// startInit 经 envd 的进程接口（Connect 协议的服务端流）以 root 运行 startScript 并等待其退出。沙箱流量入口按
// E2b-Sandbox-* 请求头路由；入口拒绝请求头路由（CubeProxy 返回 400，Perplexity SPACE 的数据面返回 404）且平台给出了
// 沙箱域名时，改按 Host <端口>-<沙箱>.<域名> 路由重试一次。
func (d *Driver) startInit(ctx context.Context, t sandbox.Target, sess session, env map[string]string, pins []string) error {
	return d.runScript(ctx, t, sess, startScript, env, pins)
}

// runScript 经 envd 的进程接口以 root 运行脚本（位置参数为 args）并等待其退出。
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
	err = d.startProcess(ctx, base, "", sess, msg)
	var re *routeError
	if errors.As(err, &re) && (re.status == http.StatusBadRequest || re.status == http.StatusNotFound) && sess.Domain != nil && *sess.Domain != "" {
		err = d.startProcess(ctx, base, strconv.Itoa(envdPort)+"-"+sess.SandboxID+"."+*sess.Domain, sess, msg)
	}
	return err
}

// routeError 是沙箱流量入口或 envd 返回的非 200 应答。
type routeError struct {
	status int
	body   string
}

// Error 返回沙箱入口的状态码与错误说明，供路由重试失败时诊断。
func (e *routeError) Error() string {
	return fmt.Sprintf("e2b: start og-init: HTTP %d %s", e.status, e.body)
}

// startProcess 发出一次进程启动请求；host 非空时按 Host 路由。
func (d *Driver) startProcess(ctx context.Context, base, host string, sess session, msg []byte) error {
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
	resp, err := d.client().Do(req)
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

// readStartStream 读取进程事件流，直到进程结束；退出码非 0 或流以错误结束时返回错误。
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

// RemoveTemplate 实现 sandbox.TemplateRemover（M7-8）：自定义镜像的构建被回收后删除它的模板（plan-custom-images 5.3）。
// 仍有运行中或暂停的沙箱由该模板创建时不删除（ErrTemplateInUse）：暂停的沙箱恢复时依赖模板的构建产物，由旧构建创建、
// 尚未重建的实例仍会用到它。模板已不存在时视为成功。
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

// templateInUse 报告是否有运行中或暂停的沙箱由该模板创建（按页读取团队的全部沙箱）。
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
