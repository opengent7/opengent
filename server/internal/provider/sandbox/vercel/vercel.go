// Package vercel 是 Vercel Sandbox 的沙箱驱动（需求文档 §8.8；M7-4，plan-m7-sandbox-drivers.md 3.2）。只接 Pro / Enterprise
// team（Hobby 每次会话最长 45 分钟，不满足常驻实例），凭据为 Vercel Access Token，目标选项 team_id、project_id 必填、
// region 可选。
//
// 映射：每个实例一个持久沙箱（名称 og-<实例 ULID>，项目内唯一），创建时设 persistent，快照的过期时间与保留份数按目标设置
// （默认永不过期 snapshotExpiration=0、只保留最近 1 份，D-083 第 99 项）；休眠为停止（平台自动快照文件系统，进程与内存丢失），唤醒为恢复（GET …?resume=true，冷启动）。镜像
// 只能来自租户自己的 VCR（见 image.go），平台不执行 ENTRYPOINT，因此每次创建或恢复后经命令接口：先以 root 把
// /var/lib/opengent-runtime 挂为 tmpfs（实例证书私钥不进入 Vercel 的快照，冷启动后重新注册），再以 root 分离启动 og-init，
// 引导令牌只在该命令的环境中传入（恢复时平台重放创建参数，创建时的令牌早已失效）；Router 随后另把令牌写入 TokenFile。
// 出站只按 SNI 放行平台的域名（注册服务、Tunnel Hub、凭据代换端点与它们的证书名），并以优先于放行的 subnets.deny 拒绝
// 元数据与私有地址段；不使用 subnets.allow（会放开全部 DNS 解析）。没有独立的数据卷（DataKeeper=false）。
package vercel

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/google/go-containerregistry/pkg/authn"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
)

// 目标选项（domain.ValidateSandboxOptions 已校验字符集）。
const (
	// OptionTeamID 是目标所属 Vercel team 的选项键。
	OptionTeamID = "team_id"
	// OptionProjectID 是保存沙箱与镜像的 Vercel project 的选项键。
	OptionProjectID = "project_id"
	// OptionRegion 是沙箱运行区域的可选配置键。
	OptionRegion = "region"
)

const (
	// SessionCap 是 Pro / Enterprise 每次会话的最长运行时间（Hobby 45 分钟，不支持）。停止再恢复即重置。
	SessionCap = 24 * time.Hour
	// serverNameEnv 是实例 TLS 连接平台时的 SNI（service.EnvTunnelServerName；注册、隧道与凭据代换共用）。
	serverNameEnv = "OPENGENT_TUNNEL_SERVER_NAME"
	// tagInstance / tagTenant 是沙箱的标签（展示与排障用；寻址只按名称）。
	tagInstance = "opengent-instance"
	tagTenant   = "opengent-tenant"
	// runtimeStateDir 是 og-runtime 的私有目录（含 identity/），在 Vercel 上必须是 tmpfs。
	runtimeStateDir = "/var/lib/opengent-runtime"
)

// 单个沙箱的资源上限（https://vercel.com/docs/sandbox/pricing，2026-10-24）：每 vCPU 2 GB 内存，磁盘 64 GB。Check 按 team
// 的套餐报告实际上限（Pro 8 vCPU / 16 GB，Enterprise 32 vCPU / 64 GB），驱动声明 Enterprise 的上限。
var (
	limitsPro        = provider.ResourceLimits{MaxCPUMillis: 8000, MaxMemoryBytes: 16 << 30, MaxDiskBytes: 64 << 30}
	limitsEnterprise = provider.ResourceLimits{MaxCPUMillis: 32000, MaxMemoryBytes: 64 << 30, MaxDiskBytes: 64 << 30}
)

// 校验结果中的提示（openapi.yaml SandboxCheck.warnings）。
const (
	// WarningPlanUnknown：读不到 team 的套餐（billing 为空或无权限），按 Pro 的上限处理。
	WarningPlanUnknown = "vercel_plan_unknown"
	// WarningTokenNoExpiry：Access Token 没有设置过期时间（Token 覆盖整个 team，接入指南要求设置）。
	WarningTokenNoExpiry = "vercel_token_no_expiry" //nolint:gosec // 提示代码，不是凭据
	// WarningPlatformIP：部署公布的平台地址是 IP：Vercel 只能按域名（SNI）放行而不放开 DNS，直连入口的实例无法启动。
	WarningPlatformIP = "vercel_platform_ip"
)

// 校验失败的原因代码（写在 SandboxCheck.Error 开头，Admin Web 按代码显示说明；与 Daytona 的约定相同）。
const (
	// CheckPlanHobby 表示 team 的 Hobby 套餐不满足常驻实例要求。
	CheckPlanHobby = "vercel_plan_hobby"
	// CheckProjectNotFound 表示指定的项目不存在或当前凭据无权访问。
	CheckProjectNotFound = "vercel_project_not_found"
)

// ErrDataCleanupRequired 表示删除沙箱后不能确认它的快照都已删除（D-068）：不能把沙箱消失当作清除完成，控制器之后重试。
var ErrDataCleanupRequired = errors.New("vercel: DATA_CLEANUP_REQUIRED: snapshots of the sandbox may still hold user data")

// ErrSandboxMissing 表示实例已有数据却找不到沙箱（例如在 Vercel 控制台被删除）：不创建空沙箱，避免成员看到空的家目录。
var ErrSandboxMissing = errors.New("vercel: the instance's sandbox does not exist and creating an empty one is not allowed")

// ErrSnapshotLost 表示停止的沙箱无法恢复（快照已过期或被删除）：数据只能从 OpenGent 快照恢复（重建）。
var ErrSnapshotLost = errors.New("vercel: the sandbox's snapshot is gone; restore the instance from an OpenGent snapshot")

// Driver 实现 sandbox.Driver、TokenDeliverer、TemplatePreparer、Renewer、Limits 与 EgressApplier。
type Driver struct {
	// Allow 是实例可以访问的平台地址（host:port），只在启动环境与策略中都没有平台地址时使用（测试）。
	Allow []string
	// ServerName 是实例 TLS 连接平台时的 SNI（tunnel.server_name）；启动环境中的值优先。ApplyEgress 没有启动环境，用它。
	ServerName string
	// HTTP 为空时使用默认客户端（REST 与 VCR 共用其 Transport）。
	HTTP *http.Client
	// Registry 是 VCR 的地址，默认 vcr.vercel.com；RegistryInsecure 只用于测试（明文 HTTP 的仓库）。
	Registry         string
	RegistryInsecure bool
	// SourceAuth 是拉取源 Runtime 镜像的凭据（为空时匿名：平台发布的 Runtime 镜像是公开的）。
	SourceAuth authn.Authenticator
	// PollInterval 是等待状态变化的轮询间隔，默认 2 秒。
	PollInterval time.Duration
	// TTL 是每次创建、恢复与续期后的剩余运行时长，默认 1 小时（不超过 SessionCap）；控制面定期续期（Renew）。控制面停止
	// 工作时平台在 TTL 后停止沙箱（数据随快照保留），不会一直计费。
	TTL time.Duration
	// PurgeWait 是删除后确认快照已删除的最长等待，默认 1 分钟。
	PurgeWait time.Duration
	// Templates 记录镜像同步状态（展示用，可为空）。
	Templates sandbox.TemplateRecorder
	// PlatformEgress 开放 egress=platform（部署开关 sandbox.vercel_platform_egress）：只在该部署通过 platform 模式的出站一致性
	// 测试（红线）后开启。
	PlatformEgress bool
	// Now 为空时使用系统时钟（测试替换）。
	Now func() time.Time

	syncs    singleflight.Group
	stopGate sandbox.AttemptGate
}

var (
	_ sandbox.Driver           = (*Driver)(nil)
	_ sandbox.TokenDeliverer   = (*Driver)(nil)
	_ sandbox.TemplatePreparer = (*Driver)(nil)
	_ sandbox.Renewer          = (*Driver)(nil)
	_ sandbox.Limits           = (*Driver)(nil)
	_ sandbox.EgressApplier    = (*Driver)(nil)
	_ sandbox.SessionLimiter   = (*Driver)(nil)
	_ sandbox.TemplateRemover  = (*Driver)(nil)
	_ sandbox.AccountChecker   = (*Driver)(nil)
	_ sandbox.ShapeFitter      = (*Driver)(nil)
)

// Capabilities 实现 sandbox.Driver：持久化为平台快照、休眠为停止（唤醒为冷启动）、每次会话最长 24 小时。
func (d *Driver) Capabilities() provider.Capabilities {
	return provider.Capabilities{
		Persistence: provider.PersistenceSnapshot, Hibernate: provider.HibernateStop, Access: provider.AccessInstanceTunnel,
		Egress: provider.EgressTunnel, Isolation: provider.IsolationProviderManaged, Hosting: provider.HostingSaaS,
		// 命令以镜像的用户运行：Runtime 镜像没有 USER，即 root（全部能力，2026-10-26 实测），og-init 再切换到 og-runtime / agent。
		UserIsolation: true, MaxRun: SessionCap,
		// 自定义镜像（M7-8）：控制面以平台仓库的机器人凭据拉取构建，再用目标的 Token 推送到租户的 VCR（image.go）。
		CustomImage: true,
	}
}

// Limits 实现 sandbox.Limits：Enterprise 的上限；Pro 的上限由 Check 按套餐报告（取较严者）。
func (d *Driver) Limits(sandbox.Target) provider.ResourceLimits { return limitsEnterprise }

// PlatformEgressEnabled 实现 sandbox.EgressApplier：按部署开关。
func (d *Driver) PlatformEgressEnabled() bool { return d.PlatformEgress }

// EgressSpec 实现 sandbox.EgressApplier（plan-m7-sandbox-drivers.md 5.2；https://vercel.com/docs/sandbox/concepts/firewall，
// 2026-10-24）：域名按 TLS SNI 匹配（任意端口，明文 HTTP 只能按 CIDR，因此不支持），`*.x.com` 匹配任意深度的子域、不含
// x.com；subnets.deny 优先于所有放行（红线由此显式下发）；没有域名拒绝；未写明条数上限、也未写明是否默认拒绝元数据与
// 私有段（不依赖）。subnets 只接受 IPv4（IPv6 网段返回 400 Invalid CIDR），沙箱也只有链路本地 IPv6、没有 IPv6 路由
// （2026-10-26 实测），因此 IPv6 规则不下发（红线中的 IPv6 网段不需要也无法表达）。
func (d *Driver) EgressSpec() provider.EgressSpec {
	return provider.EgressSpec{Domains: true, Wildcards: true, DenyCIDRs: true, DenyOverridesAllow: true}
}

func (d *Driver) interval() time.Duration {
	if d.PollInterval <= 0 {
		return 2 * time.Second
	}
	return d.PollInterval
}

func (d *Driver) ttl() time.Duration {
	if d.TTL <= 0 {
		return time.Hour
	}
	return min(d.TTL, SessionCap)
}

func (d *Driver) now() time.Time {
	if d.Now != nil {
		return d.Now()
	}
	return time.Now()
}

func (d *Driver) sleep(ctx context.Context, what string) error {
	select {
	case <-ctx.Done():
		return fmt.Errorf("vercel: %s: %w", what, ctx.Err())
	case <-time.After(d.interval()):
		return nil
	}
}

// SandboxName 是实例的沙箱名（项目内唯一，字符集 [a-zA-Z0-9_-]）。
func SandboxName(instanceID string) string {
	return "og-" + strings.TrimPrefix(instanceID, "ins_")
}

// Check 实现 sandbox.Driver：读取 team（授权与套餐）、project 与沙箱列表（Sandbox 接口的权限），以及 Token 的过期时间。
// Hobby 不支持；读不到套餐时按 Pro 的上限并提示。
func (d *Driver) Check(ctx context.Context, t sandbox.Target) provider.SandboxCheck {
	if t.Options[OptionTeamID] == "" || t.Options[OptionProjectID] == "" {
		return provider.SandboxCheck{Error: "vercel targets require the team_id and project_id options"}
	}
	var team struct {
		Billing *struct {
			Plan string `json:"plan"`
		} `json:"billing"`
	}
	err := d.do(ctx, t, http.MethodGet, "/v2/teams/"+url.PathEscape(t.Options[OptionTeamID]), nil, nil, &team)
	switch {
	case isAuth(err):
		return provider.SandboxCheck{Reachable: true, Error: "the access token was rejected or cannot access the team"}
	case isNotFound(err):
		return provider.SandboxCheck{Reachable: true, Error: "the team was not found or the access token cannot access it"}
	case err != nil:
		if _, ok := asAPI(err); ok {
			return provider.SandboxCheck{Reachable: true, Error: err.Error()}
		}
		return provider.SandboxCheck{Error: err.Error()}
	}
	res := provider.SandboxCheck{Reachable: true, Authorized: true}
	limits := limitsPro
	plan := ""
	if team.Billing != nil {
		plan = strings.ToLower(team.Billing.Plan)
	}
	switch plan {
	case "hobby":
		res.Error = CheckPlanHobby + ": Vercel Hobby teams are not supported (sessions are limited to 45 minutes); use a Pro or Enterprise team"
		return res
	case "enterprise":
		limits = limitsEnterprise
	case "pro":
	default:
		res.Warnings = append(res.Warnings, WarningPlanUnknown)
	}
	res.Limits = &limits
	if err := d.do(ctx, t, http.MethodGet, "/v9/projects/"+url.PathEscape(t.Options[OptionProjectID]), nil, nil, nil); err != nil {
		res.Error = "read project " + t.Options[OptionProjectID] + ": " + err.Error()
		if isNotFound(err) {
			res.Error = CheckProjectNotFound + ": " + res.Error
		}
		return res
	}
	q := url.Values{"project": {t.Options[OptionProjectID]}, "limit": {"1"}}
	if err := d.do(ctx, t, http.MethodGet, "/v2/sandboxes", q, nil, nil); err != nil {
		res.Error = "list sandboxes: " + err.Error()
		return res
	}
	var tok struct {
		Token *struct {
			ExpiresAt *int64 `json:"expiresAt"`
		} `json:"token"`
	}
	if err := d.do(ctx, t, http.MethodGet, "/v5/user/tokens/current", nil, nil, &tok); err == nil && tok.Token != nil && tok.Token.ExpiresAt == nil {
		res.Warnings = append(res.Warnings, WarningTokenNoExpiry)
	}
	for _, a := range d.Allow {
		if host, _, err := net.SplitHostPort(a); err == nil {
			if _, err := netip.ParseAddr(host); err == nil {
				res.Warnings = append(res.Warnings, WarningPlatformIP)
				break
			}
		}
	}
	return res
}

// get 读取实例的沙箱（不恢复）；没有时返回 nil。
func (d *Driver) get(ctx context.Context, t sandbox.Target, name string) (*sandboxResponse, error) {
	var res sandboxResponse
	err := d.do(ctx, t, http.MethodGet, "/v2/sandboxes/"+url.PathEscape(name), url.Values{"projectId": {t.Options[OptionProjectID]}}, nil, &res)
	if isNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &res, nil
}

// Ensure 实现 sandbox.Driver：没有沙箱时（只在允许创建数据时）同步镜像并创建；已停止时先保存本次的网络策略再恢复；正在
// 停止时等待停止后恢复；运行中时保持。随后核对快照保留策略与网络策略，在会话中挂载 identity tmpfs 并启动 og-init（已在
// 运行时不重复）。
func (d *Driver) Ensure(ctx context.Context, t sandbox.Target, r provider.EnsureRequest) error {
	name := SandboxName(r.Instance.ID)
	pol, err := d.policy(r.Egress, r.Env)
	if err != nil {
		return err
	}
	s, err := d.get(ctx, t, name)
	if err != nil {
		return err
	}
	if s == nil {
		if !r.AllowCreateData {
			return fmt.Errorf("%w (%s)", ErrSandboxMissing, name)
		}
		if s, err = d.create(ctx, t, name, r, pol); err != nil {
			return err
		}
	} else if s, err = d.resume(ctx, t, name, s, pol); err != nil {
		return err
	}
	if err := d.keepRetention(ctx, t, name, s); err != nil {
		return err
	}
	if s.Session == nil || s.Session.ID == "" {
		return fmt.Errorf("vercel: sandbox %s has no current session", name)
	}
	if err := d.applySessionPolicy(ctx, t, s.Session, pol); err != nil {
		return err
	}
	return d.startInit(ctx, t, s.Session.ID, r.Env)
}

// vcpus 把实例规格换算为 Vercel 的资源：vCPU 为 1 或偶数，内存固定为每 vCPU 2048 MB，取能同时满足 CPU 与内存的最小值。
func vcpus(res provider.Resources) (cpus, memMB int64) {
	cpus = max((res.CPUMillis+999)/1000, (res.MemoryBytes+(2<<30)-1)/(2<<30), 1)
	if cpus > 1 && cpus%2 == 1 {
		cpus++
	}
	return cpus, cpus * 2048
}

// create 同步镜像后创建持久沙箱：快照永不过期、只保留最近 1 份；创建时就带网络策略（不存在先放开再收紧的窗口）；不带
// 环境变量（恢复时会重放，令牌只经 og-init 的启动命令传入）。名称已存在时读取已有的沙箱（并发或上次回报丢失）；镜像
// 尚未就绪（image_not_ready）时等待后重试。
func (d *Driver) create(ctx context.Context, t sandbox.Target, name string, r provider.EnsureRequest, pol networkPolicy) (*sandboxResponse, error) {
	image, err := d.syncImage(ctx, t, r.Image, r.RegistryAuth)
	if err != nil {
		return nil, sandbox.ImagePrepareError(err)
	}
	cpus, mem := vcpus(r.Resources)
	body := map[string]any{
		"name": name, "projectId": t.Options[OptionProjectID], "image": image,
		"resources": map[string]any{"vcpus": cpus, "memory": mem},
		"timeout":   d.ttl().Milliseconds(), "persistent": true, "snapshotExpiration": t.Settings.SnapshotExpiration.Milliseconds(),
		"keepLastSnapshots": keepLastBody(t.Settings),
		"networkPolicy":     pol,
		"tags":              map[string]string{tagInstance: r.Instance.ID, tagTenant: r.Instance.TenantID},
	}
	if region := t.Options[OptionRegion]; region != "" {
		body["region"] = region
	}
	for {
		var res sandboxResponse
		err := d.do(ctx, t, http.MethodPost, "/v3/sandboxes", nil, body, &res)
		switch {
		case err == nil:
			return &res, nil
		case isNameTaken(err):
			s, gerr := d.get(ctx, t, name)
			if gerr != nil || s == nil {
				return nil, errors.Join(err, gerr)
			}
			return d.resume(ctx, t, name, s, pol)
		case isImageNotReady(err):
			if err := d.sleep(ctx, "waiting for the image to be prepared"); err != nil {
				return nil, err
			}
		default:
			return nil, fmt.Errorf("vercel: create sandbox %s: %w", name, err)
		}
	}
}

// resume 让已有的沙箱运行：正在停止 / 快照时等待；已停止时先把本次的网络策略保存到沙箱（恢复时平台按保存的配置创建新
// 会话，不存在先放开再收紧的窗口），再恢复。快照丢失时返回 ErrSnapshotLost（不创建空沙箱）。
func (d *Driver) resume(ctx context.Context, t sandbox.Target, name string, s *sandboxResponse, pol networkPolicy) (*sandboxResponse, error) {
	for {
		switch {
		case s.Sandbox.Status == "running" && s.Session != nil && s.Session.Status == "running":
			return s, d.savePolicy(ctx, t, name, s, pol)
		case s.Sandbox.Status == "stopped":
			if err := d.savePolicy(ctx, t, name, s, pol); err != nil {
				return nil, err
			}
			var res sandboxResponse
			q := url.Values{"projectId": {t.Options[OptionProjectID]}, "resume": {"true"}}
			err := d.do(ctx, t, http.MethodGet, "/v2/sandboxes/"+url.PathEscape(name), q, nil, &res)
			switch {
			case isSnapshotLost(err):
				return nil, fmt.Errorf("%w (%s): %w", ErrSnapshotLost, name, err)
			case isBusy(err):
			case err != nil:
				return nil, fmt.Errorf("vercel: resume sandbox %s: %w", name, err)
			default:
				s = &res
				continue
			}
		}
		// 正在启动、停止或快照：等待后重新读取。
		if err := d.sleep(ctx, "waiting for sandbox "+name); err != nil {
			return nil, err
		}
		next, err := d.get(ctx, t, name)
		if err != nil {
			return nil, err
		}
		if next == nil {
			return nil, fmt.Errorf("vercel: sandbox %s disappeared", name)
		}
		s = next
	}
}

// keepRetention 核对沙箱的快照保留策略（持久；过期时间与保留份数按目标设置，默认永不过期、只保留最近 1 份，第 99 项），
// 不一致时改回（例如在 Vercel 控制台被修改，或管理员修改了目标设置），改不回时启动失败：与设置不符的过期时间会让长期休眠的
// 实例丢数据。应答中没有这些字段时无法核对，不阻止启动。
func (d *Driver) keepRetention(ctx context.Context, t sandbox.Target, name string, s *sandboxResponse) error {
	sb := s.Sandbox
	exp := t.Settings.SnapshotExpiration.Milliseconds()
	drift := (sb.Persistent != nil && !*sb.Persistent) || (sb.SnapshotExpiration != nil && *sb.SnapshotExpiration != exp) ||
		(sb.KeepLastSnapshots != nil && (sb.KeepLastSnapshots.Count != t.Settings.Retention() ||
			(sb.KeepLastSnapshots.Expiration != nil && *sb.KeepLastSnapshots.Expiration != exp)))
	if !drift {
		return nil
	}
	body := map[string]any{"persistent": true, "snapshotExpiration": exp, "keepLastSnapshots": keepLastBody(t.Settings)}
	if err := d.do(ctx, t, http.MethodPatch, "/v2/sandboxes/"+url.PathEscape(name), url.Values{"projectId": {t.Options[OptionProjectID]}}, body, nil); err != nil {
		return fmt.Errorf("vercel: restore the snapshot retention of sandbox %s: %w", name, err)
	}
	return nil
}

// keepLastBody 返回 keepLastSnapshots：保留份数按目标设置（默认 1），淘汰的快照立即删除；设置了过期时间时保留的快照同样按它过期
// （省略时 Vercel 使用 snapshotExpiration，显式写出便于核对）。
func keepLastBody(s sandbox.Settings) map[string]any {
	out := map[string]any{"count": s.Retention(), "deleteEvicted": true}
	if s.SnapshotExpiration > 0 {
		out["expiration"] = s.SnapshotExpiration.Milliseconds()
	}
	return out
}

// AccountWarnings 实现 sandbox.AccountChecker：读不到 team 的套餐时无法确认不是 Hobby（第 130 项）。
func (d *Driver) AccountWarnings() map[string]string {
	return map[string]string{
		WarningPlanUnknown: "the Vercel team's plan could not be read, so it cannot be confirmed to be Pro or Enterprise",
	}
}

// ShapeMismatch 实现 sandbox.ShapeFitter（第 129 项）：目标设置为拒绝时，CPU 不是整数个 vCPU（1 或偶数）或内存不等于每
// vCPU 2 GB 的规格不调度到该目标；默认向上取整（vcpus）。
func (d *Driver) ShapeMismatch(t sandbox.Target, res provider.Resources) (string, bool) {
	if !t.Settings.RejectResourceShape {
		return "", false
	}
	cpus, mem := vcpus(res)
	if cpus*1000 == res.CPUMillis && mem<<20 == res.MemoryBytes {
		return "", false
	}
	return fmt.Sprintf("vercel requires 1 or an even number of vCPUs with 2 GB per vCPU; this class would round up to %d vCPU / %d GB", cpus, mem/1024), true
}

// Stop 实现 sandbox.Driver：停止当前会话（持久沙箱自动快照文件系统）并等待沙箱进入 stopped。没有沙箱或已停止时视为
// 已停止。只用不恢复的读取。非空 AttemptID 经 stopGate 在执行边界抑制重复下发（D-126）。
func (d *Driver) Stop(ctx context.Context, t sandbox.Target, r provider.StopRequest) error {
	key := ""
	if r.AttemptID != "" {
		key = t.ID + "\x00" + r.Instance.ID + "\x00" + r.AttemptID
	}
	return d.stopGate.Do(ctx, key, func() error {
		return d.stopOnce(ctx, t, r)
	})
}

var (
	_ sandbox.RunInspector         = (*Driver)(nil)
	_ sandbox.StopGenerationFencer = (*Driver)(nil)
)

// ErrStopSupersededSession 表示已派发 /stop 后轮询观察到沙箱正以更新的 session 运行：
// 绝不向新会话发送 /stop，也绝不返回 nil 误报停机成功（防止 OpStop / OpHibernate / RequestStop 将仍在运行的沙箱标为 stopped，D-126）。
var ErrStopSupersededSession = errors.New("vercel: sandbox moved to newer running session after stop dispatch")

// StopGenerationFenced 实现 sandbox.StopGenerationFencer：Vercel 停机端点 POST /v2/sandboxes/sessions/{sessionID}/stop
// 由服务端按不可变 sessionID 隔离，迟到的旧会话停机请求在服务端无法停掉随后 Ensure 创建的新会话（D-126）。
func (*Driver) StopGenerationFenced() bool { return true }

func (d *Driver) stopOnce(ctx context.Context, t sandbox.Target, r provider.StopRequest) error {
	name := SandboxName(r.Instance.ID)
	targetSession := r.ExpectedRunID
	stopDispatched := false
	for {
		s, err := d.get(ctx, t, name)
		if err != nil {
			if !stopDispatched {
				return fmt.Errorf("%w: %w", provider.ErrStopNotDispatched, err)
			}
			return err
		}
		if s == nil {
			if r.AllowAbsent {
				return nil
			}
			if !stopDispatched {
				return fmt.Errorf("%w: %w (%s)", provider.ErrStopNotDispatched, ErrSandboxMissing, r.Instance.ID)
			}
			return fmt.Errorf("%w (%s)", ErrSandboxMissing, r.Instance.ID)
		}
		if s.Sandbox.Status == "stopped" {
			return nil
		}
		if s.Sandbox.Status == "running" && s.Sandbox.CurrentSessionID != "" {
			if targetSession == "" {
				targetSession = s.Sandbox.CurrentSessionID
			} else if s.Sandbox.CurrentSessionID != targetSession {
				// 原会话已被新会话替代：绝不向新会话发送 /stop，也绝不返回 nil 把运行中沙箱误标为已停机（D-126）。
				if !stopDispatched {
					return fmt.Errorf("%w: vercel sandbox %s moved to session %s (expected %s)", provider.ErrStaleStop, name, s.Sandbox.CurrentSessionID, targetSession)
				}
				return fmt.Errorf("%w (%s: session %s replaced %s)", ErrStopSupersededSession, name, s.Sandbox.CurrentSessionID, targetSession)
			}
			if !stopDispatched && r.AllowStop != nil {
				allow, ferr := r.AllowStop(ctx)
				if ferr != nil {
					return fmt.Errorf("%w: %w", provider.ErrStopNotDispatched, ferr)
				}
				if !allow {
					return provider.ErrStaleStop
				}
			}
			err := d.do(ctx, t, http.MethodPost, "/v2/sandboxes/sessions/"+url.PathEscape(targetSession)+"/stop", nil, map[string]any{}, nil) // 不带 JSON 正文时 415
			switch {
			case err == nil:
				stopDispatched = true
			case isGone(err) || isNotFound(err) || isBusy(err):
				// 原 session 已不存在或正在快照/停机中（422 sandbox_snapshotting / sandbox_stopping）：
				// 服务端并未受理本次 /stop，绝不把 stopDispatched 置为 true，按 pollInterval 退避后复查状态（防止 404/410 零延迟空转，D-126）。
			default:
				if !stopDispatched {
					if ae, ok := asAPI(err); ok && ae.Status >= 400 && ae.Status < 500 && ae.Status != http.StatusRequestTimeout && ae.Status != http.StatusTooManyRequests {
						return fmt.Errorf("%w: vercel: stop sandbox %s: %w", provider.ErrStopNotDispatched, name, err)
					}
				}
				return fmt.Errorf("vercel: stop sandbox %s: %w", name, err)
			}
		}
		if err := d.sleep(ctx, "waiting for sandbox "+name+" to stop"); err != nil {
			if !stopDispatched {
				return fmt.Errorf("%w: %w", provider.ErrStopNotDispatched, err)
			}
			return err
		}
	}
}

// CurrentRunID 实现 sandbox.RunInspector：返回运行中沙箱的 CurrentSessionID 作为运行轮次标识（D-126）。
func (d *Driver) CurrentRunID(ctx context.Context, t sandbox.Target, inst provider.Instance) (runID string, ok bool, err error) {
	s, err := d.get(ctx, t, SandboxName(inst.ID))
	if err != nil {
		return "", false, err
	}
	if s == nil || s.Sandbox.Status != "running" || s.Sandbox.CurrentSessionID == "" {
		return "", false, nil
	}
	return s.Sandbox.CurrentSessionID, true, nil
}

// IsStopped 实现 sandbox.StopStateInspector：仅当只读查到原沙箱处于 stopped 终态时返回 stopped=true, known=true（不触发恢复）；
// 未查到（s == nil）或处于过渡态时返回 known=false（D-126）。
func (d *Driver) IsStopped(ctx context.Context, t sandbox.Target, inst provider.Instance) (stopped, known bool, err error) {
	s, err := d.get(ctx, t, SandboxName(inst.ID))
	if err != nil {
		return false, false, err
	}
	if s == nil {
		return false, false, nil
	}
	switch s.Sandbox.Status {
	case "stopped":
		return true, true, nil
	case "running":
		return false, true, nil
	default:
		return false, false, nil
	}
}

// Delete 实现 sandbox.Driver：删除沙箱（deleteOrphanSnapshots=true），再按沙箱名列出快照逐个删除，直到确认沙箱与快照
// 都不存在（最终清除与重建共用：重建的数据由 OpenGent 快照保护）。确认不了时返回 ErrDataCleanupRequired，控制器重试。
// KeepData 时返回 provider.ErrDataNotProtected：数据只在沙箱的快照中，删除沙箱即删除数据。
func (d *Driver) Delete(ctx context.Context, t sandbox.Target, r provider.DeleteRequest) error {
	if r.KeepData {
		return provider.ErrDataNotProtected
	}
	name := SandboxName(r.Instance.ID)
	q := url.Values{"projectId": {t.Options[OptionProjectID]}, "deleteOrphanSnapshots": {"true"}}
	wait := d.PurgeWait
	if wait <= 0 {
		wait = time.Minute
	}
	deadline := time.Now().Add(wait)
	sandboxDeleted, snapshotDeleted := false, map[string]bool{}
	for {
		s, err := d.get(ctx, t, name)
		if err != nil {
			return err
		}
		if s != nil && !sandboxDeleted {
			if err := d.do(ctx, t, http.MethodDelete, "/v2/sandboxes/"+url.PathEscape(name), q, nil, nil); err != nil && !isNotFound(err) && !isBusy(err) && !isConflict(err) {
				return fmt.Errorf("vercel: delete sandbox %s: %w", name, err)
			}
			sandboxDeleted = true
		}
		snaps, err := d.snapshots(ctx, t, name)
		if err != nil {
			return err
		}
		if s == nil && len(snaps) == 0 {
			return nil
		}
		for _, id := range snaps {
			if snapshotDeleted[id] {
				continue
			}
			if err := d.do(ctx, t, http.MethodDelete, "/v2/sandboxes/snapshots/"+url.PathEscape(id), nil, nil, nil); err != nil && !isNotFound(err) && !isBusy(err) && !isConflict(err) {
				return fmt.Errorf("%w (%s: delete snapshot %s: %w)", ErrDataCleanupRequired, name, id, err)
			}
			snapshotDeleted[id] = true
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%w (%s: sandbox present %t, %d snapshots)", ErrDataCleanupRequired, name, s != nil, len(snaps))
		}
		if err := d.sleep(ctx, "waiting for sandbox "+name+" to be deleted"); err != nil {
			return err
		}
	}
}

// snapshots 返回沙箱名下未删除的快照 ID（按页读取全部）。
func (d *Driver) snapshots(ctx context.Context, t sandbox.Target, name string) ([]string, error) {
	var ids []string
	cursor := ""
	for range 100 {
		q := url.Values{"project": {t.Options[OptionProjectID]}, "name": {name}, "limit": {"50"}}
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		var res struct {
			Snapshots []struct {
				ID     string `json:"id"`
				Status string `json:"status"`
			} `json:"snapshots"`
			Pagination struct {
				Next any `json:"next"`
			} `json:"pagination"`
		}
		if err := d.do(ctx, t, http.MethodGet, "/v2/sandboxes/snapshots", q, nil, &res); err != nil {
			return nil, fmt.Errorf("vercel: list snapshots of sandbox %s: %w", name, err)
		}
		for _, s := range res.Snapshots {
			if s.Status != "deleted" && s.ID != "" {
				ids = append(ids, s.ID)
			}
		}
		next := ""
		switch v := res.Pagination.Next.(type) {
		case string:
			next = v
		case float64:
			next = fmt.Sprintf("%.0f", v)
		}
		if next == "" || next == cursor {
			return ids, nil
		}
		cursor = next
	}
	return ids, nil
}

// Renew 实现 sandbox.Renewer：把运行中会话的剩余时长延长到 TTL，但不超过会话上限（开始后 24 小时）；到达上限时平台停止
// 沙箱（数据随快照保留，下一次进入时冷启动）。到期前的计划内重启由控制器负责（M7-5，见 SessionDeadline）。没有沙箱时
// 不处理；沙箱已停止或无运行中会话时返回 sandbox.ErrSandboxPaused，由控制面同步为休眠状态。
func (d *Driver) Renew(ctx context.Context, t sandbox.Target, inst provider.Instance) error {
	s, err := d.get(ctx, t, SandboxName(inst.ID))
	if err != nil || s == nil {
		return err
	}
	if s.Sandbox.Status != "running" || s.Session == nil || s.Session.Status != "running" {
		return sandbox.ErrSandboxPaused
	}
	start := sessionStart(s.Session)
	end := start.Add(time.Duration(s.Session.Timeout) * time.Millisecond)
	want := d.now().Add(d.ttl())
	if limit := start.Add(SessionCap); want.After(limit) {
		want = limit
	}
	extend := want.Sub(end).Truncate(time.Second)
	if extend < time.Minute {
		return nil
	}
	err = d.do(ctx, t, http.MethodPost, "/v2/sandboxes/sessions/"+url.PathEscape(s.Session.ID)+"/extend-timeout", nil,
		map[string]any{"duration": extend.Milliseconds()}, nil)
	if e, ok := asAPI(err); ok && e.Code == codeTimeoutInvalid {
		return nil // 已到会话上限（套餐上限低于 24 小时时也在此结束）
	}
	return err
}

func sessionStart(s *apiSession) time.Time {
	if s.StartedAt != nil && *s.StartedAt > 0 {
		return time.UnixMilli(*s.StartedAt)
	}
	return time.UnixMilli(s.RequestedAt)
}

// SessionDeadline 实现 sandbox.SessionLimiter：实例运行中会话的硬上限（开始后 24 小时，平台到时停止沙箱）；没有运行中的
// 会话时 ok 为 false。只用不恢复的读取。控制器据此在上限前、实例空闲时做一次计划内的停止 + 启动（M7-5）。
func (d *Driver) SessionDeadline(ctx context.Context, t sandbox.Target, inst provider.Instance) (deadline time.Time, ok bool, err error) {
	s, err := d.get(ctx, t, SandboxName(inst.ID))
	if err != nil || s == nil || s.Sandbox.Status != "running" || s.Session == nil {
		return time.Time{}, false, err
	}
	return sessionStart(s.Session).Add(SessionCap).UTC(), true, nil
}

// prepareScript 以 root 在会话中执行（等待结束）：把 og-runtime 的私有目录挂为 tmpfs（实例证书私钥与引导令牌不进入
// Vercel 的文件系统快照；冷启动后为空，Runtime Agent 用本次的令牌重新注册），挂载失败即失败（不让私钥落到 rootfs）。
// og-init 已在运行时输出 og-init-running（同一会话内重复 Ensure）。第一行是标记（测试替身据此识别）。
// 不用命令接口的 sudo：它在镜像中执行 sudo，Runtime 镜像没有 sudo（400 executable_not_found）；镜像没有 USER 时命令本来
// 就以 root 运行，带 USER 的镜像在这里失败（exit 4）。
const prepareScript = `# opengent:vercel-prepare
[ "$(id -u)" = 0 ] || { echo "commands run as uid $(id -u); the image must not set USER" >&2; exit 4; }
d=` + runtimeStateDir + `
u=$(id -u og-runtime) && g=$(id -g og-runtime) || exit 2
mkdir -p "$d" || exit 2
if ! grep -qs " $d tmpfs " /proc/mounts; then
  mount -t tmpfs -o "mode=0700,uid=$u,gid=$g,size=16m,nosuid,nodev,noexec" tmpfs "$d" || exit 3
fi
if pgrep -x og-init >/dev/null 2>&1; then echo og-init-running; fi
exit 0`

// initScript 以 root 分离运行 og-init（命令一直运行到会话结束；不设命令超时：单条命令最长 5 小时会杀掉守护进程）。
// tini（镜像中有时）作为子进程回收者。
const initScript = `# opengent:vercel-init
if command -v tini >/dev/null 2>&1; then exec tini -s -- /opt/opengent/runtime/og-init; fi
exec /opt/opengent/runtime/og-init`

// tokenScript 以 root 把引导令牌写入 og-runtime 的私有目录（sandbox.TokenFile）：只写入 tmpfs，原子替换。
const tokenScript = `# opengent:vercel-token
d=` + runtimeStateDir + `
grep -qs " $d tmpfs " /proc/mounts || exit 3
f="$d/identity/bootstrap-token"
mkdir -p "$d/identity" && chown og-runtime:og-runtime "$d/identity" && chmod 0700 "$d/identity" || exit 2
umask 077
printf %s "$OG_TOKEN" >"$f.tmp" && chown og-runtime:og-runtime "$f.tmp" && mv -f "$f.tmp" "$f"`

// startInit 挂载 identity tmpfs 并（未运行时）分离启动 og-init，随后确认它没有立即退出。
func (d *Driver) startInit(ctx context.Context, t sandbox.Target, sessionID string, env map[string]string) error {
	res, err := d.runWait(ctx, t, sessionID, map[string]any{"command": "/bin/sh", "args": []string{"-c", prepareScript}})
	if err != nil {
		return fmt.Errorf("vercel: prepare og-init: %w", err)
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("vercel: prepare og-init: exit code %d: %s", res.ExitCode, strings.TrimSpace(res.Stderr))
	}
	if strings.Contains(res.Stdout, "og-init-running") {
		return nil
	}
	var started struct {
		Command commandRecord `json:"command"`
	}
	cmd := map[string]any{"command": "/bin/sh", "args": []string{"-c", initScript}, "env": maps.Clone(env)}
	if err := d.do(ctx, t, http.MethodPost, "/v2/sandboxes/sessions/"+url.PathEscape(sessionID)+"/cmd", nil, cmd, &started); err != nil {
		return fmt.Errorf("vercel: start og-init: %w", err)
	}
	if started.Command.ID == "" {
		return nil
	}
	// 启动后观察一个轮询间隔：og-init 立即退出（镜像不对、权限不足）时报告退出码。
	if err := d.sleep(ctx, "starting og-init"); err != nil {
		return err
	}
	var st struct {
		Command commandRecord `json:"command"`
	}
	path := "/v2/sandboxes/sessions/" + url.PathEscape(sessionID) + "/cmd/" + url.PathEscape(started.Command.ID)
	if err := d.do(ctx, t, http.MethodGet, path, nil, nil, &st); err != nil {
		return fmt.Errorf("vercel: read the og-init command: %w", err)
	}
	if st.Command.ExitCode != nil {
		return fmt.Errorf("vercel: og-init exited with code %d", *st.Command.ExitCode)
	}
	return nil
}

// DeliverToken 实现 sandbox.TokenDeliverer：把这次启动签发的引导令牌写入 TokenFile（tmpfs）。og-init 的启动命令已带同一个
// 令牌；文件让 Runtime Agent 在没有证书时优先使用它（与 OpenSandbox Kubernetes 后端的语义相同）。
func (d *Driver) DeliverToken(ctx context.Context, t sandbox.Target, inst provider.Instance, token string) error {
	s, err := d.get(ctx, t, SandboxName(inst.ID))
	if err != nil {
		return err
	}
	if s == nil || s.Sandbox.Status != "running" || s.Sandbox.CurrentSessionID == "" {
		return sandbox.ErrNoRunningSandbox
	}
	res, err := d.runWait(ctx, t, s.Sandbox.CurrentSessionID, map[string]any{
		"command": "/bin/sh", "args": []string{"-c", tokenScript}, "env": map[string]string{"OG_TOKEN": token},
	})
	if err != nil {
		return fmt.Errorf("vercel: deliver the bootstrap token: %w", err)
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("vercel: deliver the bootstrap token: exit code %d", res.ExitCode)
	}
	return nil
}

// policy 计算本次的网络策略：有原生策略（egress=platform 或收回时的最小策略）时用它，否则按 tunnel 方式只放行平台地址
// （即最小策略）。平台地址与 SNI 只能按域名表达。
func (d *Driver) policy(native *provider.NativeEgress, env map[string]string) (networkPolicy, error) {
	if native == nil {
		m := domain.MinimalPlatformEgress(sandbox.PlatformAddrs(env, d.Allow), d.EgressSpec())
		native = &m
	}
	return d.toPolicy(*native, cmp.Or(env[serverNameEnv], d.ServerName))
}

// toPolicy 把原生策略转换为 Vercel 的网络策略：平台地址的主机名与实例连接平台时的 SNI（证书名）放进按 SNI 的域名放行，
// 再加上翻译出的域名；拒绝网段（含红线）放进 subnets.deny。平台地址是 IP 时返回错误：按 CIDR 放行（subnets.allow）会
// 放开全部 DNS 解析（DNS 外传通道），也绕过 SNI 判定，平台应以域名公布（或使用以域名公布的公网中继，D-080）。
func (d *Driver) toPolicy(native provider.NativeEgress, serverName string) (networkPolicy, error) {
	platform := native.Platform
	if len(platform) == 0 {
		platform = d.Allow
	}
	var allow []string
	add := func(v string) {
		v = strings.ToLower(strings.TrimSuffix(v, "."))
		if v != "" && !slices.Contains(allow, v) {
			allow = append(allow, v)
		}
	}
	for _, a := range platform {
		host, _, err := net.SplitHostPort(a)
		if err != nil {
			return networkPolicy{}, fmt.Errorf("vercel: invalid platform address %q", a)
		}
		if _, err := netip.ParseAddr(host); err == nil {
			return networkPolicy{}, fmt.Errorf("vercel: the platform address %s is an IP address; Vercel sandboxes can only allow platform addresses by domain name (a CIDR rule would leave DNS open)", a)
		}
		add(host)
	}
	if len(allow) == 0 {
		return networkPolicy{}, errors.New("vercel: no platform address to allow")
	}
	if serverName != "" {
		if _, err := netip.ParseAddr(serverName); err != nil {
			add(serverName)
		}
	}
	for _, dm := range native.AllowDomains {
		add(dm)
	}
	deny := slices.Clone(native.DenyCIDRs)
	if len(deny) == 0 {
		for _, p := range domain.RedLineDenyPrefixes() {
			if p.Addr().Is4() {
				deny = append(deny, p.String())
			}
		}
	}
	slices.Sort(deny)
	return networkPolicy{Allow: allow, Subnets: &subnets{Deny: slices.Compact(deny)}}, nil
}

// savePolicy 把网络策略保存到沙箱（PATCH，用于之后的会话）；已一致时不调用。
func (d *Driver) savePolicy(ctx context.Context, t sandbox.Target, name string, s *sandboxResponse, pol networkPolicy) error {
	if pol.matches(s.Sandbox.NetworkPolicy) {
		return nil
	}
	if err := d.do(ctx, t, http.MethodPatch, "/v2/sandboxes/"+url.PathEscape(name), url.Values{"projectId": {t.Options[OptionProjectID]}},
		map[string]any{"networkPolicy": pol}, nil); err != nil {
		return fmt.Errorf("vercel: save the network policy of sandbox %s: %w", name, err)
	}
	s.Sandbox.NetworkPolicy = pol.view()
	return nil
}

// applySessionPolicy 把网络策略整体替换到运行中的会话（运行时更新，不重启）；已一致时不调用。
func (d *Driver) applySessionPolicy(ctx context.Context, t sandbox.Target, sess *apiSession, pol networkPolicy) error {
	if pol.matches(sess.NetworkPolicy) {
		return nil
	}
	if err := d.do(ctx, t, http.MethodPost, "/v2/sandboxes/sessions/"+url.PathEscape(sess.ID)+"/network-policy", nil, pol, nil); err != nil {
		return fmt.Errorf("vercel: update the network policy of session %s: %w", sess.ID, err)
	}
	sess.NetworkPolicy = pol.view()
	return nil
}

func (p networkPolicy) view() *policyView {
	v := &policyView{Mode: "custom", AllowedDomains: slices.Clone(p.Allow)}
	if p.Subnets != nil {
		v.DeniedCIDRs = slices.Clone(p.Subnets.Deny)
	}
	return v
}

// ApplyEgress 实现 sandbox.EgressApplier：把策略同时下发到运行中的会话与沙箱的保存配置（之后的会话沿用）。沙箱未运行时
// 返回 sandbox.ErrNoRunningSandbox（恢复时由 Ensure 先保存再恢复）。
func (d *Driver) ApplyEgress(ctx context.Context, t sandbox.Target, inst provider.Instance, policy provider.NativeEgress) error {
	name := SandboxName(inst.ID)
	pol, err := d.toPolicy(policy, d.ServerName)
	if err != nil {
		return err
	}
	s, err := d.get(ctx, t, name)
	if err != nil {
		return err
	}
	if s == nil || s.Sandbox.Status != "running" || s.Session == nil || s.Session.Status != "running" {
		return sandbox.ErrNoRunningSandbox
	}
	if err := d.applySessionPolicy(ctx, t, s.Session, pol); err != nil {
		if isGone(err) {
			return sandbox.ErrNoRunningSandbox
		}
		return err
	}
	return d.savePolicy(ctx, t, name, s, pol)
}
