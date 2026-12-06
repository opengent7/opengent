// Package sandbox 是沙箱平台目标的 API 型 Provider（需求文档 §8.8；M2 U5）：控制面调用平台 API 创建、暂停、恢复、删除
// 沙箱，实例经实例主动隧道访问。平台差异只在驱动内处理（opensandbox、e2b 等，按协议而不是按厂商实现）；本包把
// lifecycle 的 Provider 调用路由到目标配置的驱动，异步执行并回报结果。
package sandbox

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"slices"
	"strings"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/provider"
)

// Target 是沙箱目标的连接配置（API Key 只在本次调用中使用）。
type Target struct {
	ID       string
	TenantID string
	Driver   string
	// Hosting 是目标的托管方式（self-hosted / saas）；能力声明以它覆盖驱动的默认值（CapabilitiesFor）。
	Hosting  string
	Endpoint string
	APIKey   string
	// Options 是按驱动校验的非机密选项（M7-1：Vercel 的 team_id / project_id、Daytona 的 region、E2B 的 session_cap；
	// opensandbox 没有）。
	Options map[string]string
	// SandboxURL 是沙箱流量入口（E2B 协议自托管时的 client-proxy；为空时由驱动按平台约定推导）。
	SandboxURL string
	// ClusterEgress 表示出站的网络层限制由集群执行（管理员配置的 NetworkPolicy），驱动不下发网络策略。
	ClusterEgress bool
	// EgressMode 是目标的出站方式（M7-6：tunnel 默认 / platform）；只有实现 EgressApplier 的驱动能使用 platform。
	EgressMode string
	// Settings 是目标创建后可以修改的设置（D-083；零值即默认值）。
	Settings Settings
}

// Settings 是目标的可修改设置在驱动侧的形态（domain.SandboxTargetSettings，SettingsFrom 转换）。零值就是确认时的默认行为，
// 只构造 Target 而不读取设置的调用方（测试、驱动列表）因此得到默认值。
type Settings struct {
	// StrictAccountChecks：驱动声明的账号提示（AccountChecker）按校验失败处理（第 121 / 130 / 143 项）。
	StrictAccountChecks bool
	// CustomImagesOff：目标不运行自定义镜像（第 140 项；CapabilitiesFor 把 CustomImage 置为 false）。
	CustomImagesOff bool
	// SnapshotRetention 是保留的最近快照份数，0 表示 1（第 99 项，Vercel）。
	SnapshotRetention int
	// SnapshotExpiration 是快照过期时间，0 表示永不过期（第 99 项，Vercel）。
	SnapshotExpiration time.Duration
	// RejectResourceShape：规格不符合平台固定配比时不调度到该目标（第 129 项，ShapeFitter），默认向上取整。
	RejectResourceShape bool
}

// SettingsFrom 把目标设置转换为驱动侧的形态。
func SettingsFrom(s domain.SandboxTargetSettings) Settings {
	return Settings{
		StrictAccountChecks: s.StrictAccountChecks, CustomImagesOff: !s.CustomImages, SnapshotRetention: s.SnapshotRetention,
		SnapshotExpiration:  time.Duration(s.SnapshotExpirationDays) * 24 * time.Hour,
		RejectResourceShape: s.ResourceShape == domain.SandboxResourceShapeReject,
	}
}

// Retention 返回保留的最近快照份数（至少 1）。
func (s Settings) Retention() int { return max(s.SnapshotRetention, 1) }

// AccountChecker 由校验时可能"无法确认账号条件"的驱动实现（D-083；第 121、130、143 项）：AccountWarnings 返回这类提示代码
// 与说明。目标开启严格校验（Settings.StrictAccountChecks）时，这些提示按校验失败处理（StrictCheck），原因代码不变。
type AccountChecker interface {
	AccountWarnings() map[string]string
}

// StrictCheck 按目标设置处理校验结果：开启严格校验且驱动实现 AccountChecker 时，把第一个出现的账号提示（按代码排序）改为
// 校验失败（Error 以提示代码开头），并从提示中移除；校验已经失败时不变。结果只用于判断与展示，保存的仍是驱动的原始结果，
// 设置可以随时改回。
func StrictCheck(d any, s Settings, c provider.SandboxCheck) provider.SandboxCheck {
	ac, ok := d.(AccountChecker)
	if !ok || !s.StrictAccountChecks || c.Error != "" {
		return c
	}
	msgs := ac.AccountWarnings()
	codes := make([]string, 0, len(msgs))
	for code := range msgs {
		if slices.Contains(c.Warnings, code) {
			codes = append(codes, code)
		}
	}
	if len(codes) == 0 {
		return c
	}
	slices.Sort(codes)
	c.Error = codes[0] + ": strict account checks are on: " + msgs[codes[0]]
	warnings := make([]string, 0, len(c.Warnings))
	for _, w := range c.Warnings {
		if w != codes[0] {
			warnings = append(warnings, w)
		}
	}
	c.Warnings = warnings
	return c
}

// ShapeFitter 由资源只能取固定配比的驱动实现（第 129 项，Vercel：每 vCPU 2 GB、vCPU 为 1 或偶数）：目标设置为拒绝
// （Settings.RejectResourceShape）且规格不符合配比时，ShapeMismatch 返回说明（例如会取整成的资源），调度器不选择该目标。
type ShapeFitter interface {
	ShapeMismatch(t Target, res provider.Resources) (reason string, mismatch bool)
}

// 恢复沙箱时补发的引导令牌（M2 U6）。有的平台恢复时重新创建容器（OpenSandbox 的 Kubernetes 后端：暂停把容器提交为镜像
// 后删除 Pod），实例证书与创建时环境变量中的一次性令牌都不可用；驱动把这次启动签发的新令牌写入 og-runtime 的私有目录，
// Runtime Agent 没有证书时优先使用它（runtimeagent.BootstrapTokenFile）。
const (
	// TokenEnv 是创建沙箱时传递一次性引导令牌的环境变量名。
	TokenEnv = "OPENGENT_TUNNEL_TOKEN" //nolint:gosec // 环境变量名，不是凭据
	// TokenFile 是恢复沙箱时补发引导令牌的私有文件路径。
	TokenFile = "/var/lib/opengent-runtime/identity/bootstrap-token" //nolint:gosec // 文件路径，不是凭据
)

// 实例访问平台三个服务的地址（控制面每次启动注入，service.BootstrapEnv）。
const (
	// EnrollEnv 是实例注册服务地址的环境变量名。
	EnrollEnv = "OPENGENT_TUNNEL_ENROLL"
	// HubEnv 是实例主动隧道入口地址的环境变量名。
	HubEnv = "OPENGENT_TUNNEL_HUB"
	// CredentialEnv 是凭据代换服务地址的环境变量名。
	CredentialEnv = "OPENGENT_CREDENTIAL_ENDPOINT" //nolint:gosec // 环境变量名，不是凭据
)

// PlatformAddrs 返回创建沙箱时放行的平台地址（host:port）：本次启动注入实例的注册服务、Tunnel Hub 与凭据代换地址。地址按
// 目标的平台入口选择（直连或公网中继，D-080），出站放行与实例实际拨号的地址因此总是一致。环境中没有这些地址时（测试）
// 用 fallback。
func PlatformAddrs(env map[string]string, fallback []string) []string {
	var out []string
	for _, k := range []string{EnrollEnv, HubEnv, CredentialEnv} {
		if a := env[k]; a != "" && !slices.Contains(out, a) {
			out = append(out, a)
		}
	}
	if len(out) == 0 {
		return fallback
	}
	return out
}

// Driver 是一种沙箱平台协议的实现。Capabilities 是驱动的默认能力（目标的能力见 CapabilitiesFor）；Check 用目标的 Endpoint、
// 选项与 API Key 校验连通性、授权与账号条件（M7-1：例如 Vercel 的 team / project、Daytona 的网络分级与资源上限）；Ensure
// 创建或恢复沙箱直到平台确认运行（幂等：同一实例已有沙箱时恢复或保持）；Stop 休眠（保留数据）；Delete 删除沙箱与数据。
// 方法同步执行到平台给出结果。
type Driver interface {
	Capabilities() provider.Capabilities
	Check(ctx context.Context, t Target) provider.SandboxCheck
	Ensure(ctx context.Context, t Target, r provider.EnsureRequest) error
	Stop(ctx context.Context, t Target, r provider.StopRequest) error
	Delete(ctx context.Context, t Target, r provider.DeleteRequest) error
}

// StopStateInspector 可选由沙箱驱动实现，用于以只读方式查询实例在外部平台当前是否已暂停/停止（D-126）：
// 仅当驱动能明确读取到原沙箱处于已暂停/已停止终态时返回 stopped=true, known=true；
// 列表短暂缺席（如 E2B / SPACE 暂停过渡期暂不在 running,paused 列表中）或状态不明时必须返回 known=false，
// 绝不把暂态缺席当作已停止确认，防止重发 Stop 误判成功并触发 Ensure 重复创建第二个沙箱。
type StopStateInspector interface {
	IsStopped(ctx context.Context, t Target, inst provider.Instance) (stopped, known bool, err error)
}

// RunInspector 可选由沙箱驱动实现，用于只读读取实例当前运行轮次的平台原生标识（D-126）：
// 例如 E2B 返回 sandboxID@startedAt、Vercel 返回 CurrentSessionID。
// 控制器在派发重启 Stop 前记录该标识并随 StopRequest.ExpectedRunID 传入，防止迟到的 Stop 跨副本误停随后已恢复的新运行。
type RunInspector interface {
	CurrentRunID(ctx context.Context, t Target, inst provider.Instance) (runID string, ok bool, err error)
}

// StopGenerationFencer 由服务端按不可变运行代次/会话隔离 Stop 变更的驱动实现（例如 Vercel 按 sessionID 停机，D-126）：
// 未实现该接口的平台（E2B、Daytona、OpenSandbox）的停机端点按复用的 sandboxID 生效，不具备服务端代次条件，
// 控制面在首笔 Stop 结果未决时绝不叠加第二笔 Stop 与 Ensure，必须等待首笔变更到达终态。
type StopGenerationFencer interface {
	StopGenerationFenced() bool
}

// Limits 由单个沙箱有资源上限的驱动实现（M7-1，例如 Daytona 4 vCPU / 8 GiB / 10 GiB）：调度器不把超出上限的规格放到该
// 驱动的目标（domain.PickSandboxTarget）。0 表示该项不限。
type Limits interface {
	Limits(t Target) provider.ResourceLimits
}

// RunLimiter 由单次运行上限随目标配置变化的驱动实现（用户待确认第 136 项：E2B 云有上限，自托管的 E2B Embed / CubeSandbox
// 默认没有，目标可以用选项覆盖）：CapabilitiesFor 以 MaxRunFor 覆盖驱动默认能力中的 MaxRun；t.Hosting 已按驱动默认值补齐。
// 同时实现 SessionLimiter 的驱动在 SessionDeadline 中使用同一个值，机器详情显示的上限与计划内重启因此一致。
type RunLimiter interface {
	MaxRunFor(t Target) time.Duration
}

// TokenDeliverer 由休眠为停止（Hibernate=stop）的驱动实现（M7-1）：这类平台恢复时重放创建参数或冷启动，创建时环境中的
// 一次性引导令牌已失效、实例证书也可能随进程丢失；Router 在每次 Ensure 成功后把这次启动签发的令牌投递到实例
// （TokenFile，与 OpenSandbox Kubernetes 后端恢复时的语义相同）。声明 stop 而未实现它的驱动启动失败。
type TokenDeliverer interface {
	DeliverToken(ctx context.Context, t Target, inst provider.Instance, token string) error
}

// EgressApplier 由能把出站规则翻译为平台原生策略的驱动实现（M7-6，egress=platform）：EgressSpec 声明平台能表达什么
// （domain.TranslatePlatformEgress 据此翻译），ApplyEgress 把策略整体替换到实例运行中的沙箱（没有运行中的沙箱时返回
// ErrNoRunningSandbox）。驱动还必须在 Ensure 中使用 EnsureRequest.Egress：创建时就带上策略、恢复后先下发再启动 og-init。
// 只有出站红线一致性测试（providertest 的 platform 模式）通过的平台才开放：PlatformEgressEnabled 为 false 时视同不支持
// （例如部署开关未打开）。
type EgressApplier interface {
	PlatformEgressEnabled() bool
	EgressSpec() provider.EgressSpec
	ApplyEgress(ctx context.Context, t Target, inst provider.Instance, policy provider.NativeEgress) error
}

// ErrNoRunningSandbox 表示实例当前没有运行中的沙箱（已暂停或不存在）：策略在下次 Ensure 时随创建 / 恢复下发。
var ErrNoRunningSandbox = errors.New("the instance has no running sandbox")

// AsEgressApplier 返回驱动的原生出站策略能力：驱动实现 EgressApplier 且已开放时 ok 为 true。
func AsEgressApplier(d any) (EgressApplier, bool) {
	ea, ok := d.(EgressApplier)
	if !ok || !ea.PlatformEgressEnabled() {
		return nil, false
	}
	return ea, true
}

// EgressModes 返回驱动支持的出站方式：所有沙箱驱动支持 tunnel，开放了 EgressApplier 的另外支持 platform。
func EgressModes(d Driver) []string {
	if _, ok := AsEgressApplier(d); ok {
		return []string{provider.EgressTunnel, provider.EgressPlatform}
	}
	return []string{provider.EgressTunnel}
}

// CapabilitiesFor 返回目标的能力（M7-1）：驱动的默认能力，按目标配置覆盖托管方式与单次运行上限（RunLimiter）；沙箱家族的
// 共同项（没有节点、经实例主动隧道访问、隔离由平台提供）固定，驱动不能改变控制器依赖的这几项。出站方式为 tunnel，目标
// 选择 platform 且驱动支持时为 platform（M7-6）。
func CapabilitiesFor(d Driver, t Target) provider.Capabilities {
	c := d.Capabilities()
	c.Access, c.Nodes, c.Isolation, c.Egress = provider.AccessInstanceTunnel, false, provider.IsolationProviderManaged, provider.EgressTunnel
	if _, ok := AsEgressApplier(d); ok && t.EgressMode == provider.EgressPlatform {
		c.Egress = provider.EgressPlatform
	}
	if t.Hosting != "" {
		c.Hosting = t.Hosting
	}
	if rl, ok := d.(RunLimiter); ok {
		t.Hosting = c.Hosting
		c.MaxRun = max(rl.MaxRunFor(t), 0)
	}
	if c.Persistence == "" {
		c.Persistence = provider.PersistencePause
	}
	if c.Hibernate == "" {
		c.Hibernate = provider.HibernatePause
	}
	if t.Settings.CustomImagesOff {
		// 管理员关闭了该目标的自定义镜像（第 140 项，例如私有仓库拉取尚未在该平台上验证）。
		c.CustomImage = false
	}
	return c
}

// LimitsFor 返回目标上单个实例的资源上限：驱动声明的上限（Limits）与最近一次校验从平台账号读到的上限（checked，可为
// nil）中逐项较严的一组。
func LimitsFor(d Driver, t Target, checked *provider.ResourceLimits) provider.ResourceLimits {
	var l provider.ResourceLimits
	if dl, ok := d.(Limits); ok {
		l = dl.Limits(t)
	}
	if checked != nil {
		l = l.Tighter(*checked)
	}
	return l
}

// Template 是目标上由 Runtime 镜像构建的模板（需要模板的平台，如 E2B：CPU 与内存由模板决定，按"镜像 × 规格"命名）。
type Template struct {
	Name     string
	Image    string
	CPUCount int64
	MemoryMB int64
	// Status 取 building / ready / failed。
	Status string
	Error  string
}

// TemplateRecorder 记录目标上模板的构建状态（展示用；模板是否可用以平台为准）。
type TemplateRecorder interface {
	RecordSandboxTemplate(ctx context.Context, t Target, tpl Template) error
}

// TemplatePreparer 由需要模板的驱动实现：接入目标或默认 Runtime 版本变更后预先构建，首次启动不必等待构建。
type TemplatePreparer interface {
	Prepare(ctx context.Context, t Target, image string, res provider.Resources) error
}

// TemplateRemover 由为镜像在平台上留下模板 / snapshot / 镜像副本的驱动实现（M7-8）：自定义镜像的构建被回收（pruned）后，
// 控制面删除它在各沙箱目标上的模板（plan-custom-images 5.3"E2B 模板随构建回收删除"）。仍有沙箱依赖该模板时返回
// ErrTemplateInUse（不删除，之后重试）；模板已不存在时视为成功。
type TemplateRemover interface {
	RemoveTemplate(ctx context.Context, t Target, tpl Template) error
}

// ErrTemplateInUse 表示模板仍被平台上的沙箱使用（例如由旧构建创建、尚未重建的暂停沙箱），暂不删除。
var ErrTemplateInUse = errors.New("the template is still used by sandboxes on the platform")

// ImageArch 是沙箱平台运行的镜像架构（M7-8）：Vercel、Daytona、E2B 只运行 linux/amd64，OpenSandbox 与 CubeSandbox 的
// 部署也按 amd64 处理。使用按单一架构构建的自定义镜像的实例只调度到架构相同的沙箱目标（与节点的架构过滤相同）。
const ImageArch = domain.SandboxImageArch

// ImagePrepareError 把驱动准备镜像（VCR 同步、镜像仓库登记、snapshot / 模板构建）的失败标记为
// provider.CodeImagePrepareFailed：控制器按次数重试，用完后以该原因使实例失败，消息带平台给出的原因。
func ImagePrepareError(err error) error {
	if err == nil || errors.Is(err, context.Canceled) {
		return err
	}
	return fmt.Errorf("%s: %w", provider.CodeImagePrepareFailed, err)
}

// Renewer 由单次运行时长有上限的平台实现（E2B）：控制面在到期前定期续期运行中的沙箱。
// 沙箱已在平台侧暂停或停止（数据仍保留，可由下一次唤醒恢复）时返回 ErrSandboxPaused。
type Renewer interface {
	Renew(ctx context.Context, t Target, inst provider.Instance) error
}

// ErrSandboxPaused 表示平台上的沙箱已不再运行（例如到达平台单次运行上限后自动暂停），数据仍保留，控制面应将其同步为休眠状态。
var ErrSandboxPaused = errors.New("sandbox is paused on the platform")

// SessionLimiter 由单次运行（会话）有硬上限的平台实现（M7-5：E2B Pro 与 Vercel 的 24 小时）：SessionDeadline 返回实例当前
// 运行中会话的上限时刻（平台到时暂停或停止沙箱）；没有运行中的会话或平台不报告时 ok 为 false。只能用不唤醒沙箱的读取。
// 控制器据此在上限前做计划内重启（service.SandboxSessionService，domain.DecideSessionRestart）。
type SessionLimiter interface {
	SessionDeadline(ctx context.Context, t Target, inst provider.Instance) (deadline time.Time, ok bool, err error)
}

// DataKeeper 由持久卷独立于计算资源保留的驱动实现（OpenSandbox）：Delete 带 KeepData 时只删除计算资源、保留卷
// （做不到时返回 provider.ErrDataNotProtected 且不做任何改动），Ensure 按 DataGeneration 选择卷。
type DataKeeper interface {
	KeepsData() bool
}

// Router 把 lifecycle 的 Provider 调用路由到目标的驱动。
type Router struct {
	Drivers map[string]Driver
	// Lookup 读取目标的驱动、Endpoint 与解密后的 API Key。
	Lookup func(ctx context.Context, tenantID, targetID string) (Target, error)
	// Report 回报一次指令的结果（lifecycle.Controller.RecordProviderResult）。
	Report func(ctx context.Context, attemptID string, err error) error
	// Dialer 经实例主动隧道打开到实例端口的连接。
	Dialer interface {
		Dial(ctx context.Context, inst provider.Instance, port uint32) (net.Conn, error)
	}
	// Timeout 是一次平台调用的上限，默认 10 分钟（首次拉取 Runtime 镜像较慢）。
	Timeout time.Duration
	Logger  *slog.Logger
	// Egress 计算实例本次启动的原生出站策略（M7-6；service.EgressService.PlatformEgressFor）：目标为 platform 时为翻译结果，
	// 目标为 tunnel 而实例此前下发过 platform 策略时为只放行平台地址的最小策略，其余为 nil。返回错误时不启动（例如
	// 策略超过平台上限）。为空时不计算（驱动按 tunnel 方式只放行平台地址）。
	Egress func(ctx context.Context, inst provider.Instance, t Target, spec provider.EgressSpec, platformAddrs []string) (*provider.NativeEgress, error)
	// EgressApplied 记录随 Ensure 成功下发的策略（M7-6；同步任务据此判断是否需要更新）。
	EgressApplied func(ctx context.Context, inst provider.Instance, t Target, policy provider.NativeEgress) error
	// VerifyStopAttempt 是跨副本 Stop 围栏回调（D-126）：在后台协程真正向外部沙箱平台发送 /pause 或 /stop 前，
	// 查询持久化操作状态确认该 attemptID 仍处于活跃 await_stop 且未回报结果；返回 false 时拒绝执行并返 ErrStaleStop。
	VerifyStopAttempt func(ctx context.Context, inst provider.Instance, attemptID string) (bool, error)

	stopGate AttemptGate
}

// Capabilities 是沙箱目标家族的共同能力：没有节点、经实例主动隧道访问与出站、隔离由平台提供。控制器只用其中的 Access 与
// Nodes；按目标不同的项（休眠方式、持久化、单次运行上限、托管方式、用户隔离）见 CapabilitiesFor。
func (r *Router) Capabilities() provider.Capabilities {
	return provider.Capabilities{
		Persistence: provider.PersistencePause, Hibernate: provider.HibernatePause, Access: provider.AccessInstanceTunnel,
		Egress: provider.EgressTunnel, Isolation: provider.IsolationProviderManaged, UserIsolation: true, Nodes: false,
		// 能否运行自定义镜像因驱动而异（M7-8），按目标判断（CapabilitiesOf / CapabilitiesFor）。
		CustomImage: false,
	}
}

// CapabilitiesOf 返回目标的能力（调度过滤用；t 不需要 API Key）。驱动未注册时为零值（不支持自定义镜像等）。
func (r *Router) CapabilitiesOf(t Target) provider.Capabilities {
	d, ok := r.Drivers[t.Driver]
	if !ok {
		return provider.Capabilities{}
	}
	return CapabilitiesFor(d, t)
}

// CapabilitiesFor 返回实例所在目标的能力（M7-1；lifecycle.TargetCapabilities）：读取目标后按驱动与目标配置计算。
func (r *Router) CapabilitiesFor(ctx context.Context, inst provider.Instance) (provider.Capabilities, error) {
	if inst.TargetID == "" {
		return provider.Capabilities{}, fmt.Errorf("instance %s is not placed on a sandbox target", inst.ID)
	}
	t, err := r.Lookup(ctx, inst.TenantID, inst.TargetID)
	if err != nil {
		return provider.Capabilities{}, fmt.Errorf("load sandbox target %s: %w", inst.TargetID, err)
	}
	d, ok := r.Drivers[t.Driver]
	if !ok {
		return provider.Capabilities{}, fmt.Errorf("sandbox driver %s is not available", t.Driver)
	}
	return CapabilitiesFor(d, t), nil
}

// ShapeMismatch 返回规格是否不符合目标要求的资源配比（调度过滤用，第 129 项；t 不需要 API Key）。驱动未注册或不实现
// ShapeFitter 时总是符合。
func (r *Router) ShapeMismatch(t Target, res provider.Resources) (string, bool) {
	sf, ok := r.Drivers[t.Driver].(ShapeFitter)
	if !ok {
		return "", false
	}
	return sf.ShapeMismatch(t, res)
}

// LimitsFor 返回目标上单个实例的资源上限（调度过滤用；t 不需要 API Key）。驱动未注册时不限（这样的目标也不会被调度：
// 没有驱动就不能通过凭据校验）。
func (r *Router) LimitsFor(t Target, checked *provider.ResourceLimits) provider.ResourceLimits {
	d, ok := r.Drivers[t.Driver]
	if !ok {
		return provider.ResourceLimits{}
	}
	return LimitsFor(d, t, checked)
}

// Ensure 实现 lifecycle.Provider：异步创建或恢复沙箱，完成后回报结果。休眠为停止的驱动在每次成功后重新投递这次启动的
// 引导令牌（TokenDeliverer）。驱动支持原生出站策略时先计算本次的策略（M7-6），随创建 / 恢复一起下发，成功后记录。
func (r *Router) Ensure(ctx context.Context, req provider.EnsureRequest) error {
	return r.dispatch(ctx, req.Instance, req.AttemptID, "ensure", func(ctx context.Context, d Driver, t Target) error {
		ea, ok := AsEgressApplier(d)
		if !ok || r.Egress == nil {
			if t.EgressMode == provider.EgressPlatform {
				return fmt.Errorf("sandbox driver %s cannot apply a platform egress policy", t.Driver)
			}
			return ensureAndDeliver(ctx, d, t, req)
		}
		pol, err := r.Egress(ctx, req.Instance, t, ea.EgressSpec(), PlatformAddrs(req.Env, nil))
		if err != nil {
			return fmt.Errorf("egress policy for %s: %w", req.Instance.ID, err)
		}
		req.Egress = pol
		if err := ensureAndDeliver(ctx, d, t, req); err != nil {
			return err
		}
		if pol != nil && r.EgressApplied != nil {
			if err := r.EgressApplied(ctx, req.Instance, t, *pol); err != nil {
				// 记录失败只让同步任务多下发一次（摘要不同即重新下发），不影响启动。
				r.Logger.WarnContext(ctx, "record the applied egress policy", "instance_id", req.Instance.ID, "error", err)
			}
		}
		return nil
	}, requestSecrets(req)...)
}

// EgressSpecOf 返回驱动能表达的出站策略（M7-6）；驱动未注册或不支持原生策略时 ok 为 false。
func (r *Router) EgressSpecOf(driver string) (provider.EgressSpec, bool) {
	ea, ok := AsEgressApplier(r.Drivers[driver])
	if !ok {
		return provider.EgressSpec{}, false
	}
	return ea.EgressSpec(), true
}

// ApplyEgress 把原生出站策略同步替换到实例运行中的沙箱（M7-6，同步任务调用）。驱动不支持时返回错误。
func (r *Router) ApplyEgress(ctx context.Context, inst provider.Instance, policy provider.NativeEgress) error {
	if inst.TargetID == "" {
		return fmt.Errorf("instance %s is not placed on a sandbox target", inst.ID)
	}
	t, err := r.Lookup(ctx, inst.TenantID, inst.TargetID)
	if err != nil {
		return fmt.Errorf("load sandbox target %s: %w", inst.TargetID, err)
	}
	ea, ok := AsEgressApplier(r.Drivers[t.Driver])
	if !ok {
		return fmt.Errorf("sandbox driver %s cannot apply a platform egress policy", t.Driver)
	}
	return RedactError(ea.ApplyEgress(ctx, t, inst, policy), t.APIKey)
}

// ensureAndDeliver 执行驱动的 Ensure；目标的休眠方式为 stop 时随后投递引导令牌。
func ensureAndDeliver(ctx context.Context, d Driver, t Target, req provider.EnsureRequest) error {
	if CapabilitiesFor(d, t).Hibernate != provider.HibernateStop {
		return d.Ensure(ctx, t, req)
	}
	td, ok := d.(TokenDeliverer)
	if !ok {
		return fmt.Errorf("sandbox driver %s hibernates by stopping but cannot deliver bootstrap tokens", t.Driver)
	}
	if err := d.Ensure(ctx, t, req); err != nil {
		return err
	}
	token := req.Env[TokenEnv]
	if token == "" {
		return nil
	}
	if err := td.DeliverToken(ctx, t, req.Instance, token); err != nil {
		return fmt.Errorf("deliver the bootstrap token to %s: %w", req.Instance.ID, err)
	}
	return nil
}

// Stop 实现 lifecycle.Provider：异步暂停沙箱。dispatch 在启动后台协程前返回的同步错误可确定未向平台发单，标记 ErrStopNotDispatched（D-126）。
func (r *Router) Stop(ctx context.Context, req provider.StopRequest) error {
	if req.AllowStop == nil && r.VerifyStopAttempt != nil && req.AttemptID != "" {
		verify := r.VerifyStopAttempt
		inst, attemptID := req.Instance, req.AttemptID
		req.AllowStop = func(fctx context.Context) (bool, error) {
			return verify(fctx, inst, attemptID)
		}
	}
	if err := r.dispatchWithTimeout(ctx, req.Instance, req.AttemptID, "stop", req.Timeout, func(ctx context.Context, d Driver, t Target) error {
		if req.AllowStop != nil {
			allow, ferr := req.AllowStop(ctx)
			if ferr != nil {
				return fmt.Errorf("%w: %w", provider.ErrStopNotDispatched, ferr)
			}
			if !allow {
				return provider.ErrStaleStop
			}
		}
		return d.Stop(ctx, t, req)
	}); err != nil {
		return fmt.Errorf("%w: %w", provider.ErrStopNotDispatched, err)
	}
	return nil
}

// Delete 实现 lifecycle.Provider：异步删除沙箱。
func (r *Router) Delete(ctx context.Context, req provider.DeleteRequest) error {
	return r.dispatch(ctx, req.Instance, req.AttemptID, "delete", func(ctx context.Context, d Driver, t Target) error {
		if k, ok := d.(DataKeeper); req.KeepData && (!ok || !k.KeepsData()) {
			return provider.ErrDataNotProtected
		}
		return d.Delete(ctx, t, req)
	})
}

// Renew 为运行中的实例续期（驱动不需要续期时什么也不做）。同步执行。
func (r *Router) Renew(ctx context.Context, inst provider.Instance) error {
	t, err := r.Lookup(ctx, inst.TenantID, inst.TargetID)
	if err != nil {
		return fmt.Errorf("load sandbox target %s: %w", inst.TargetID, err)
	}
	rn, ok := r.Drivers[t.Driver].(Renewer)
	if !ok {
		return nil
	}
	return RedactError(rn.Renew(ctx, t, inst), t.APIKey)
}

// SessionDrivers 返回实现 SessionLimiter 的已注册驱动名（按名称排序）。
func (r *Router) SessionDrivers() []string {
	var out []string
	for name, d := range r.Drivers {
		if _, ok := d.(SessionLimiter); ok {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// SessionDeadline 返回实例当前会话的上限（M7-5，同步执行）；驱动没有会话上限、实例没有运行中的会话时 ok 为 false。
func (r *Router) SessionDeadline(ctx context.Context, inst provider.Instance) (time.Time, bool, error) {
	if inst.TargetID == "" {
		return time.Time{}, false, fmt.Errorf("instance %s is not placed on a sandbox target", inst.ID)
	}
	t, err := r.Lookup(ctx, inst.TenantID, inst.TargetID)
	if err != nil {
		return time.Time{}, false, fmt.Errorf("load sandbox target %s: %w", inst.TargetID, err)
	}
	sl, ok := r.Drivers[t.Driver].(SessionLimiter)
	if !ok {
		return time.Time{}, false, nil
	}
	return sl.SessionDeadline(ctx, t, inst)
}

// KeepsData 报告实例所在目标的驱动能否在删除计算资源时保留持久卷（sandbox.DataKeeper）。读取目标失败时为 false。
func (r *Router) KeepsData(ctx context.Context, inst provider.Instance) bool {
	if inst.TargetID == "" {
		return false
	}
	t, err := r.Lookup(ctx, inst.TenantID, inst.TargetID)
	if err != nil {
		r.Logger.WarnContext(ctx, "load sandbox target", "target_id", inst.TargetID, "error", err)
		return false
	}
	k, ok := r.Drivers[t.Driver].(DataKeeper)
	return ok && k.KeepsData()
}

// Dial 实现 lifecycle.Provider：经实例主动隧道。
func (r *Router) Dial(ctx context.Context, inst provider.Instance, port uint32) (net.Conn, error) {
	return r.Dialer.Dial(ctx, inst, port)
}

// IsStopped 实现 lifecycle.StopStateInspector：只读查询驱动确认实例沙箱当前是否已暂停/停止（D-126）。
// 驱动未实现 StopStateInspector 或返回暂态缺席时 known 为 false；查询出错时返回 known=false 及脱敏后的错误。
func (r *Router) IsStopped(ctx context.Context, inst provider.Instance) (stopped, known bool, err error) {
	if inst.TargetID == "" {
		return false, false, fmt.Errorf("instance %s is not placed on a sandbox target", inst.ID)
	}
	t, err := r.Lookup(ctx, inst.TenantID, inst.TargetID)
	if err != nil {
		return false, false, fmt.Errorf("load sandbox target %s: %w", inst.TargetID, err)
	}
	ins, ok := r.Drivers[t.Driver].(StopStateInspector)
	if !ok {
		return false, false, nil
	}
	stopped, known, err = ins.IsStopped(ctx, t, inst)
	if err != nil {
		return false, false, RedactError(err, t.APIKey)
	}
	return stopped, known, nil
}

// CurrentRunID 实现 lifecycle.RunInspector：只读查询驱动当前运行轮次的平台原生标识（D-126）。
// supported 表示该目标的驱动是否支持运行轮次标识（如 E2B、Vercel）；不支持的驱动（Daytona、OpenSandbox）返回 supported=false。
func (r *Router) CurrentRunID(ctx context.Context, inst provider.Instance) (runID string, supported, ok bool, err error) {
	if inst.TargetID == "" {
		return "", false, false, fmt.Errorf("instance %s is not placed on a sandbox target", inst.ID)
	}
	t, err := r.Lookup(ctx, inst.TenantID, inst.TargetID)
	if err != nil {
		return "", false, false, fmt.Errorf("load sandbox target %s: %w", inst.TargetID, err)
	}
	ri, has := r.Drivers[t.Driver].(RunInspector)
	if !has {
		return "", false, false, nil
	}
	runID, ok, err = ri.CurrentRunID(ctx, t, inst)
	if err != nil {
		return "", true, false, RedactError(err, t.APIKey)
	}
	return runID, true, ok, nil
}

// StopGenerationFenced 实现 lifecycle.StopFenceCapability：仅当目标驱动声明服务端按代次隔离 Stop 时返回 true（D-126）。
func (r *Router) StopGenerationFenced(ctx context.Context, inst provider.Instance) bool {
	if inst.TargetID == "" {
		return false
	}
	t, err := r.Lookup(ctx, inst.TenantID, inst.TargetID)
	if err != nil {
		return false
	}
	sf, ok := r.Drivers[t.Driver].(StopGenerationFencer)
	return ok && sf.StopGenerationFenced()
}

// Redact 把 s 中出现的凭据替换为 [redacted]。沙箱平台可能在错误应答中回显请求里的 API Key、引导令牌或仓库凭据，这些文本
// 会进入日志、操作记录与校验结果（AGENTS.md §3.6）。不足 8 个字符的值不替换，避免误伤普通文本。
func Redact(s string, secrets ...string) string {
	for _, sec := range secrets {
		if len(sec) >= 8 {
			s = strings.ReplaceAll(s, sec, "[redacted]")
		}
	}
	return s
}

// redactedError 是文本经过 Redact 的错误；Unwrap 保留原错误，errors.Is / As 照常可用。
type redactedError struct {
	msg   string
	cause error
}

// Error 返回脱敏后的文本，用于日志和操作记录。
func (e *redactedError) Error() string { return e.msg }

// Unwrap 保留原始错误供 errors.Is / As 判断；直接输出它仍可能泄露凭据。
func (e *redactedError) Unwrap() error { return e.cause }

// RedactError 返回文本中不含 secrets 的错误；没有需要替换的内容时原样返回。
func RedactError(err error, secrets ...string) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	if red := Redact(msg, secrets...); red != msg {
		return &redactedError{msg: red, cause: err}
	}
	return err
}

// requestSecrets 是一次 Ensure 请求带给平台的凭据：引导令牌与平台仓库的拉取凭据。
func requestSecrets(req provider.EnsureRequest) []string {
	out := []string{req.Env[TokenEnv]}
	if a := req.RegistryAuth; a != nil {
		out = append(out, a.Token, a.Password)
	}
	return out
}

// defaultStopDispatchTimeout 是 Stop 请求未显式指定预算时的上下文上限（严格短于控制面默认的 StopTimeout，
// 防止迟到的 /pause 或 /stop 存活至控制面超时恢复并执行 Ensure 之后，D-126）。
const defaultStopDispatchTimeout = 50 * time.Second

// dispatch 读取目标配置后在后台执行驱动调用。读取失败时同步返回错误（控制器按下发失败重试）。secrets 是这次调用带给平台的
// 其他凭据；它们与目标的 API Key 一起从错误文本中去掉后才记录日志与回报结果。
func (r *Router) dispatch(ctx context.Context, inst provider.Instance, attemptID, action string, call func(context.Context, Driver, Target) error, secrets ...string) error {
	return r.dispatchWithTimeout(ctx, inst, attemptID, action, 0, call, secrets...)
}

func (r *Router) dispatchWithTimeout(ctx context.Context, inst provider.Instance, attemptID, action string, callTimeout time.Duration, call func(context.Context, Driver, Target) error, secrets ...string) error {
	if inst.TargetID == "" {
		return fmt.Errorf("instance %s is not placed on a sandbox target", inst.ID)
	}
	t, err := r.Lookup(ctx, inst.TenantID, inst.TargetID)
	if err != nil {
		return fmt.Errorf("load sandbox target %s: %w", inst.TargetID, err)
	}
	d, ok := r.Drivers[t.Driver]
	if !ok {
		return fmt.Errorf("sandbox driver %s is not available", t.Driver)
	}
	timeout := r.Timeout
	if timeout <= 0 {
		timeout = 10 * time.Minute
	}
	if action == "stop" {
		if callTimeout > 0 {
			timeout = min(timeout, callTimeout)
		} else {
			timeout = min(timeout, defaultStopDispatchTimeout)
		}
	}
	go func() {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
		defer cancel()
		key := ""
		if action == "stop" && attemptID != "" {
			key = t.ID + "\x00" + inst.ID + "\x00" + attemptID
		}
		err := r.stopGate.Do(cctx, key, func() error {
			return RedactError(call(cctx, d, t), append(secrets, t.APIKey)...)
		})
		if err != nil {
			r.Logger.WarnContext(cctx, "sandbox platform call failed", "action", action, "instance_id", inst.ID, "target_id", t.ID, "driver", t.Driver, "error", err)
		}
		rctx, rcancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer rcancel()
		if rerr := r.Report(rctx, attemptID, err); rerr != nil {
			r.Logger.WarnContext(rctx, "record sandbox result", "attempt_id", attemptID, "error", rerr)
		}
	}()
	return nil
}
