// Package daytona 是 Daytona Cloud 的沙箱驱动（需求文档 §8.8.2；plan-m7-sandbox-drivers.md 第三节 3.3，M7-3）。只接 SaaS
// （开源仓库已归档，不支持自托管）。接口为 Daytona REST API（Bearer API Key，资源归属 Key 所在的组织）与沙箱内守护进程
// 的 Toolbox API（经 toolboxProxyUrl，同一个 Key）。
//
// 映射：Daytona 的 "snapshot" 是镜像模板，CPU / 内存 / 磁盘由 snapshot 决定（从 snapshot 创建沙箱时请求中的资源被忽略），
// 因此按"Runtime 镜像 × 规格"命名 snapshot（TemplatePreparer，与 E2B 的模板同一套展示）。沙箱按名称 og-<实例 ULID> 寻址、
// 以标签 opengent.instance 核对归属；容器类沙箱没有暂停，休眠为停止（文件系统保留在 runner 上，停止 7 天后自动归档到
// 对象存储），唤醒为冷启动：每次 Ensure 经 Toolbox 以 root 启动 og-init（已在运行时不重复），这次启动的引导令牌只在该
// 命令的环境中传入、并经 TokenDeliverer 写入 Runtime Agent 的私有目录，不写进沙箱的创建参数（Daytona 保存并在接口中
// 返回创建时的 env）。snapshot 的入口固定为 sleep infinity：Daytona 的守护进程是容器的 PID 1，并在"entrypoint session"中
// 执行镜像入口；不让它自动启动 og-init，og-init 只由驱动按本次启动的环境拉起，避免两份 og-init 与过期令牌。
//
// 出站：创建时用 networkAllowList 只按 IPv4 /32 放行本次注入实例的平台地址（主机名在控制面解析后写入沙箱 /etc/hosts），
// 不使用 domainAllowList（按域名放行需要在沙箱内解析域名，会给实例留下 DNS 通道，plan 第九节、E2B 第 105 项的教训）。
// Daytona Tier 1 / 2 组织的网络限制优先于沙箱设置、实例连不上平台，Check 据组织的 sandboxLimitedNetworkEgress 判定。
package daytona

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/opengent7/opengent/server/internal/egress"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
)

const (
	// DefaultEndpoint 是 Daytona Cloud 的 API 地址（目标的 Endpoint）。
	DefaultEndpoint = "https://app.daytona.io/api"
	// defaultToolbox 是沙箱 DTO 没有给出 toolboxProxyUrl 时 Daytona Cloud 的 Toolbox 入口。
	defaultToolbox = "https://proxy.app.daytona.io/toolbox"
	// LabelInstance 是标记沙箱所属实例的标签（驱动只操作带本实例标签的沙箱）。
	LabelInstance = "opengent.instance"
	// LabelTenant 是标记沙箱所属租户的标签（Daytona 控制台中区分租户用）。
	LabelTenant = "opengent.tenant"
	// OptionRegion 是目标选项中的 Daytona 区域 ID（为空时使用组织的默认区域）。
	OptionRegion = "region"
	// callTimeout 是单次平台调用的上限（等待状态变化另有总上限：调用方 ctx）。
	callTimeout = 60 * time.Second
	// execTimeout 是 Toolbox 执行命令的上限（秒）：只覆盖启动脚本本身，og-init 以新会话在后台运行，不受它影响。
	execTimeout = 60
	// autoArchiveMinutes 是停止后自动归档的时间（Daytona 默认值 7 天，显式写出）：归档后唤醒需要从对象存储取回，较慢。
	autoArchiveMinutes = 7 * 24 * 60
	// keyExpiryWarning 是 API Key 到期提示的提前量。
	keyExpiryWarning = 30 * 24 * time.Hour
)

// 凭据校验结果中的提示（provider.SandboxCheck.Warnings，Admin Web 按代码显示）。
const (
	// WarningNetworkTierUnknown：读不到组织的网络限制（Key 无权读取组织或接口未返回该字段），无法确认 Tier 3 及以上。
	WarningNetworkTierUnknown = "daytona_network_tier_unknown"
	// WarningAPIKeyExpiring：API Key 将在 30 天内到期。
	WarningAPIKeyExpiring = "daytona_api_key_expiring"
	// WarningRegistryPermission：API Key 没有 write:registries，不能把平台仓库登记到组织中，使用自定义镜像的实例在该目标上
	// 启动失败（IMAGE_PREPARE_FAILED，M7-8）；标准镜像不受影响。
	WarningRegistryPermission = "daytona_registry_permission"
)

// RegistryPermission 是登记 / 更新平台仓库所需的 API Key 权限（只用于自定义镜像，不是接入的必要条件）。
const RegistryPermission = "write:registries"

// 凭据校验失败的原因（写在 SandboxCheck.Error 的开头，目标为 not_ready）。
const (
	// ReasonNetworkTier：组织的沙箱网络受 Tier 1 / 2 限制，沙箱连不上平台（plan 第三节 3.3）。
	ReasonNetworkTier = "daytona_network_tier"
	// ReasonPermissions：API Key 缺少沙箱或 snapshot 的权限。
	ReasonPermissions = "daytona_api_key_permissions"
	// ReasonSuspended：组织已被 Daytona 暂停。
	ReasonSuspended = "daytona_organization_suspended"
	// ReasonRegion：目标选项中的区域不在组织可用的区域中。
	ReasonRegion = "daytona_region"
)

// RequiredPermissions 是驱动使用的 API Key 权限：创建 / 修改 / 删除沙箱与 snapshot（Toolbox 不需要单独授权）。
var RequiredPermissions = []string{"write:sandboxes", "delete:sandboxes", "write:snapshots", "delete:snapshots"}

// snapshotEntrypoint 是 snapshot 的入口：只占住 Daytona 的 entrypoint session，og-init 由驱动经 Toolbox 启动（见包注释）。
var snapshotEntrypoint = []string{"sleep", "infinity"}

// sandboxLimits 是 Daytona 单个沙箱的资源上限（文档"Resources"：4 vCPU / 8 GiB / 10 GiB；组织可能更低，Check 报告）。
var sandboxLimits = provider.ResourceLimits{MaxCPUMillis: 4000, MaxMemoryBytes: 8 << 30, MaxDiskBytes: 10 << 30}

// ErrSandboxMissing 表示实例应当已有沙箱但平台上没有（被删除、TTL 到期等）：数据只在沙箱内，驱动不创建空沙箱冒充原实例，
// 由管理员从快照重建（AllowCreateData 只在首次创建与受保护的恢复阶段为 true）。
var ErrSandboxMissing = errors.New("daytona: the instance's sandbox no longer exists; its data was only in the sandbox, so no empty sandbox is created in its place (rebuild from a snapshot)")

// ErrNetworkNotApplied 表示沙箱没有带上驱动下发的网络限制（例如 Tier 1 / 2 组织的限制覆盖了沙箱设置）：驱动删除这个刚
// 创建的沙箱并报错，不让实例在不受限的网络中运行。
var ErrNetworkNotApplied = errors.New("daytona: the sandbox did not keep the network allow list (Tier 3 or above is required)")

// Driver 实现 sandbox.Driver、sandbox.Limits、sandbox.TokenDeliverer、sandbox.TemplatePreparer 与 sandbox.TemplateRemover。
type Driver struct {
	// Allow 是实例可以访问的平台地址（host:port），只在启动环境中没有平台地址时使用（sandbox.PlatformAddrs）。
	Allow []string
	// HTTP 为空时使用默认客户端。
	HTTP *http.Client
	// PollInterval 是等待状态变化的轮询间隔，默认 2 秒。
	PollInterval time.Duration
	// Templates 记录 snapshot 的构建状态（展示用，可为空）。
	Templates sandbox.TemplateRecorder
	// Resolve 解析平台主机名的 IPv4 地址；为空时使用系统解析器（测试替换）。
	Resolve func(ctx context.Context, host string) ([]netip.Addr, error)
	// Clock 为空时使用系统时钟（API Key 到期提示）。
	Clock clock.Clock

	registries singleflight.Group
	stopGate   sandbox.AttemptGate
}

var (
	_ sandbox.Driver           = (*Driver)(nil)
	_ sandbox.Limits           = (*Driver)(nil)
	_ sandbox.TokenDeliverer   = (*Driver)(nil)
	_ sandbox.TemplatePreparer = (*Driver)(nil)
	_ sandbox.TemplateRemover  = (*Driver)(nil)
	_ sandbox.AccountChecker   = (*Driver)(nil)
)

// AccountWarnings 实现 sandbox.AccountChecker（D-083）：读不到组织的网络分级（第 121 项）与 API Key 缺少 write:registries
// （第 143 项）默认只提示；目标开启严格校验时按校验失败处理，原因代码就是提示代码。
func (d *Driver) AccountWarnings() map[string]string {
	return map[string]string{
		WarningNetworkTierUnknown: "the Daytona organization's network tier could not be read, so Tier 3 or above cannot be confirmed",
		WarningRegistryPermission: "the API key lacks " + RegistryPermission + ", so custom images cannot be used on this target",
	}
}

// Capabilities 实现 sandbox.Driver：停止后文件系统保留（disk），休眠为停止；Daytona 文档写明容器内以 root 运行，驱动以
// root 启动 og-init（UserIsolation，待真实账号核对）；单次运行不限（autoStopInterval=0）。
func (d *Driver) Capabilities() provider.Capabilities {
	return provider.Capabilities{
		Persistence: provider.PersistenceDisk, Hibernate: provider.HibernateStop, Access: provider.AccessInstanceTunnel,
		Egress: provider.EgressTunnel, Isolation: provider.IsolationProviderManaged, Hosting: provider.HostingSaaS,
		// 自定义镜像（M7-8）：平台仓库以按"目标 × 租户"的机器人凭据登记为组织的镜像仓库（registry.go），snapshot 按构建准备。
		UserIsolation: true, CustomImage: true,
	}
}

// Limits 实现 sandbox.Limits。
func (d *Driver) Limits(sandbox.Target) provider.ResourceLimits { return sandboxLimits }

// APIError 是 Daytona 返回的错误（NestJS 格式：statusCode、message（字符串或字符串数组）、error）。
type APIError struct {
	Status  int
	Message string
	Kind    string
}

// Error 返回状态码和平台说明，并标明认证失败或限流原因。
func (e *APIError) Error() string {
	msg := strings.TrimSpace(e.Kind + ": " + e.Message)
	switch e.Status {
	case http.StatusUnauthorized, http.StatusForbidden:
		msg = "the API key was rejected: " + e.Message
	case http.StatusTooManyRequests:
		msg = "rate limited by Daytona: " + e.Message
	}
	return fmt.Sprintf("daytona: HTTP %d %s", e.Status, strings.TrimSpace(strings.TrimSuffix(msg, ":")))
}

// parseAPIError 解码错误应答（无法解码时用应答正文的前 200 字节）。
func parseAPIError(status int, raw []byte) *APIError {
	e := &APIError{Status: status}
	var body struct {
		Message json.RawMessage `json:"message"`
		Error   string          `json:"error"`
	}
	if json.Unmarshal(raw, &body) == nil {
		e.Kind = body.Error
		var s string
		var list []string
		switch {
		case json.Unmarshal(body.Message, &s) == nil:
			e.Message = s
		case json.Unmarshal(body.Message, &list) == nil:
			e.Message = strings.Join(list, "; ")
		}
	}
	if e.Message == "" && e.Kind == "" {
		e.Message = strings.TrimSpace(string(raw[:min(len(raw), 200)]))
	}
	return e
}

func statusIs(err error, codes ...int) bool {
	var e *APIError
	return errors.As(err, &e) && slices.Contains(codes, e.Status)
}

func (d *Driver) client() *http.Client {
	if d.HTTP != nil {
		return d.HTTP
	}
	return http.DefaultClient
}

func (d *Driver) interval() time.Duration {
	if d.PollInterval <= 0 {
		return 2 * time.Second
	}
	return d.PollInterval
}

func (d *Driver) now() time.Time {
	if d.Clock == nil {
		return time.Now().UTC()
	}
	return d.Clock.Now()
}

// do 调用 Daytona REST API。API Key 只放在 Authorization 头中，错误里不出现。
func (d *Driver) do(ctx context.Context, t sandbox.Target, method, p string, body, out any) error {
	return d.call(ctx, t.APIKey, method, strings.TrimRight(t.Endpoint, "/")+p, body, out)
}

func (d *Driver) call(ctx context.Context, apiKey, method, u string, body, out any) error {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := d.client().Do(req)
	if err != nil {
		return fmt.Errorf("daytona: %s %s: %w", method, req.URL.Path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return fmt.Errorf("daytona: read response body: %w", err)
	}
	if resp.StatusCode >= 300 {
		// 错误信息中回显的 API Key 被替换掉（AGENTS.md §3.6）。
		e := parseAPIError(resp.StatusCode, raw)
		e.Message, e.Kind = sandbox.Redact(e.Message, apiKey), sandbox.Redact(e.Kind, apiKey)
		return e
	}
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("daytona: decode %s %s: %w", method, req.URL.Path, err)
		}
	}
	return nil
}

// 凭据校验

// apiKeyInfo 是 GET /api-keys/current 的应答（只取用到的字段）。
type apiKeyInfo struct {
	OrganizationID string     `json:"organizationId"`
	Permissions    []string   `json:"permissions"`
	ExpiresAt      *time.Time `json:"expiresAt"`
}

// organization 是 GET /organizations/{id} 的应答（只取用到的字段）。
type organization struct {
	ID string `json:"id"`
	// SandboxLimitedNetworkEgress 为 true 表示组织级网络限制（Tier 1 / 2）生效，沙箱设置无法覆盖。
	SandboxLimitedNetworkEgress *bool   `json:"sandboxLimitedNetworkEgress"`
	Suspended                   bool    `json:"suspended"`
	SuspensionReason            string  `json:"suspensionReason"`
	MaxCPUPerSandbox            float64 `json:"maxCpuPerSandbox"`
	MaxMemoryPerSandbox         float64 `json:"maxMemoryPerSandbox"`
	MaxDiskPerSandbox           float64 `json:"maxDiskPerSandbox"`
	DefaultRegionID             string  `json:"defaultRegionId"`
}

// region 是 GET /regions 的一项。
type region struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Check 实现 sandbox.Driver：校验 API Key 与其权限、组织的网络分级（Tier 3 及以上；读不到时提示）、组织是否暂停、选项中的
// 区域，并报告组织的单沙箱资源上限。
func (d *Driver) Check(ctx context.Context, t sandbox.Target) provider.SandboxCheck {
	var key apiKeyInfo
	err := d.do(ctx, t, http.MethodGet, "/api-keys/current", nil, &key)
	var ae *APIError
	switch {
	case errors.As(err, &ae) && (ae.Status == http.StatusUnauthorized || ae.Status == http.StatusForbidden):
		return provider.SandboxCheck{Reachable: true, Error: "the API key was rejected"}
	case errors.As(err, &ae):
		return provider.SandboxCheck{Reachable: true, Error: ae.Error()}
	case err != nil:
		return provider.SandboxCheck{Error: err.Error()}
	}
	res := provider.SandboxCheck{Reachable: true, Authorized: true}
	if missing := missingPermissions(key.Permissions); len(missing) > 0 {
		res.Error = ReasonPermissions + ": the API key lacks " + strings.Join(missing, ", ")
		return res
	}
	if key.ExpiresAt != nil && key.ExpiresAt.Sub(d.now()) < keyExpiryWarning {
		res.Warnings = append(res.Warnings, WarningAPIKeyExpiring)
	}
	if !slices.Contains(key.Permissions, RegistryPermission) {
		res.Warnings = append(res.Warnings, WarningRegistryPermission)
	}
	var org organization
	err = errors.New("the API key has no organization")
	if key.OrganizationID != "" {
		err = d.do(ctx, t, http.MethodGet, "/organizations/"+url.PathEscape(key.OrganizationID), nil, &org)
	}
	switch {
	case err != nil && !statusIs(err, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound) && key.OrganizationID != "":
		res.Error = err.Error()
		return res
	case err != nil || org.SandboxLimitedNetworkEgress == nil:
		res.Warnings = append(res.Warnings, WarningNetworkTierUnknown)
	case *org.SandboxLimitedNetworkEgress:
		res.Error = ReasonNetworkTier + ": the Daytona organization's network restrictions (Tier 1 / 2) override sandbox settings, so instances cannot reach the platform; Tier 3 or above is required"
		return res
	}
	if org.Suspended {
		res.Error = strings.TrimSpace(ReasonSuspended + ": the Daytona organization is suspended " + org.SuspensionReason)
		return res
	}
	if l := orgLimits(org); l != (provider.ResourceLimits{}) {
		res.Limits = &l
	}
	if want := t.Options[OptionRegion]; want != "" {
		var regions []region
		if err := d.do(ctx, t, http.MethodGet, "/regions", nil, &regions); err != nil {
			res.Error = err.Error()
			return res
		}
		ids := make([]string, 0, len(regions))
		for _, r := range regions {
			ids = append(ids, r.ID)
		}
		if !slices.Contains(ids, want) {
			sort.Strings(ids)
			res.Error = fmt.Sprintf("%s: region %q is not available to the organization (available: %s)", ReasonRegion, want, strings.Join(ids, ", "))
			return res
		}
	}
	return res
}

func missingPermissions(have []string) []string {
	var missing []string
	for _, p := range RequiredPermissions {
		if !slices.Contains(have, p) {
			missing = append(missing, p)
		}
	}
	return missing
}

// orgLimits 把组织的单沙箱上限（vCPU、GiB）转换为资源上限（0 为未报告）。
func orgLimits(o organization) provider.ResourceLimits {
	return provider.ResourceLimits{
		MaxCPUMillis: int64(o.MaxCPUPerSandbox * 1000), MaxMemoryBytes: int64(o.MaxMemoryPerSandbox * (1 << 30)),
		MaxDiskBytes: int64(o.MaxDiskPerSandbox * (1 << 30)),
	}
}

// sandboxInfo 是 Daytona 的沙箱（只取用到的字段）。
type sandboxInfo struct {
	ID               string            `json:"id"`
	Name             string            `json:"name"`
	Snapshot         string            `json:"snapshot"`
	State            string            `json:"state"`
	ErrorReason      string            `json:"errorReason"`
	Recoverable      bool              `json:"recoverable"`
	Labels           map[string]string `json:"labels"`
	NetworkBlockAll  bool              `json:"networkBlockAll"`
	NetworkAllowList string            `json:"networkAllowList"`
	DomainAllowList  string            `json:"domainAllowList"`
	AutoStopInterval float64           `json:"autoStopInterval"`
	AutoDestroyAt    string            `json:"autoDestroyAt"`
	ToolboxProxyURL  string            `json:"toolboxProxyUrl"`
}

// 沙箱状态（Daytona SandboxState）。
const (
	stateStarted    = "started"
	stateStopped    = "stopped"
	stateArchived   = "archived"
	statePaused     = "paused"
	stateError      = "error"
	stateBuildFail  = "build_failed"
	stateDestroyed  = "destroyed"
	stateDestroying = "destroying"
)

// stable 是不会自行变化的状态：驱动在这些状态上做下一步；其余（creating、starting、stopping、archiving、restoring……）等待。
var stable = []string{stateStarted, stateStopped, stateArchived, statePaused, stateError, stateBuildFail, stateDestroyed}

// SandboxName 是实例的沙箱名（组织内唯一）：og-<实例 ULID 小写>。
func SandboxName(instanceID string) string {
	return "og-" + strings.ToLower(strings.TrimPrefix(instanceID, "ins_"))
}

// get 按名称读取实例的沙箱；没有（404 或已销毁）时返回 nil。标签不属于该实例的同名沙箱视为错误，不做任何改动。
func (d *Driver) get(ctx context.Context, t sandbox.Target, instanceID string) (*sandboxInfo, error) {
	var s sandboxInfo
	err := d.do(ctx, t, http.MethodGet, "/sandbox/"+url.PathEscape(SandboxName(instanceID)), nil, &s)
	if statusIs(err, http.StatusNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if s.State == stateDestroyed {
		return nil, nil
	}
	if s.Labels[LabelInstance] != instanceID {
		return nil, fmt.Errorf("daytona: sandbox %s is not labelled for instance %s; refusing to touch it", SandboxName(instanceID), instanceID)
	}
	return &s, nil
}

// waitStable 轮询直到沙箱进入 want 之一（为空时为任一稳定状态）。沙箱消失时返回 nil、nil（调用方判断）。
func (d *Driver) waitStable(ctx context.Context, t sandbox.Target, instanceID string, want ...string) (*sandboxInfo, error) {
	if len(want) == 0 {
		want = stable
	}
	for {
		s, err := d.get(ctx, t, instanceID)
		if err != nil || s == nil || slices.Contains(want, s.State) {
			return s, err
		}
		if !slices.Contains(want, stateError) && (s.State == stateError || s.State == stateBuildFail) {
			return s, fmt.Errorf("daytona: sandbox %s is %s: %s", s.Name, s.State, s.ErrorReason)
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("daytona: waiting for sandbox %s (%s): %w", SandboxName(instanceID), s.State, ctx.Err())
		case <-time.After(d.interval()):
		}
	}
}

// Ensure 实现 sandbox.Driver：没有沙箱时由 snapshot 创建（只在 AllowCreateData 时），已停止 / 归档时启动，错误状态可恢复时
// 恢复；确认网络限制与自动停止仍是驱动下发的值，再经 Toolbox 以 root 启动 og-init（已在运行时不重复）。
func (d *Driver) Ensure(ctx context.Context, t sandbox.Target, r provider.EnsureRequest) error {
	eg, err := d.platformEgress(ctx, sandbox.PlatformAddrs(r.Env, d.Allow))
	if err != nil {
		return err
	}
	s, err := d.get(ctx, t, r.Instance.ID)
	if err != nil {
		return err
	}
	if s == nil {
		if !r.AllowCreateData {
			return fmt.Errorf("%w: %s", ErrSandboxMissing, SandboxName(r.Instance.ID))
		}
		if s, err = d.create(ctx, t, r, eg); err != nil {
			return err
		}
	} else {
		if s, err = d.start(ctx, t, s); err != nil {
			return err
		}
		if s, err = d.reconcile(ctx, t, s, eg); err != nil {
			return err
		}
	}
	return d.startInit(ctx, t, s, r.Env, eg.pins)
}

// create 创建沙箱并等待运行；平台没有保留网络限制或强制了 TTL 时删除这个刚创建（没有数据）的沙箱并报错。
func (d *Driver) create(ctx context.Context, t sandbox.Target, r provider.EnsureRequest, eg platformEgress) (*sandboxInfo, error) {
	if r.RegistryAuth.Robot() {
		// 自定义镜像（M7-8）：snapshot 从平台仓库拉取租户的构建，先让组织中的仓库条目带上当前的机器人凭据。
		if err := d.ensureRegistry(ctx, t, r.RegistryAuth); err != nil {
			return nil, sandbox.ImagePrepareError(err)
		}
	}
	secrets := []string{}
	if r.RegistryAuth != nil {
		secrets = append(secrets, r.RegistryAuth.Password, r.RegistryAuth.Token)
	}
	snap, err := d.snapshot(ctx, t, r.Image, r.Resources, secrets...)
	if err != nil {
		return nil, sandbox.ImagePrepareError(err)
	}
	var created sandboxInfo
	err = d.do(ctx, t, http.MethodPost, "/sandbox", d.createRequest(t, r, snap, eg), &created)
	if err != nil && !statusIs(err, http.StatusConflict) {
		return nil, err
	}
	// 409：同名沙箱已存在（上一次尝试的创建已被平台接受），按已有沙箱继续。
	s, err := d.waitStable(ctx, t, r.Instance.ID)
	if err != nil {
		return nil, err
	}
	if s == nil {
		return nil, fmt.Errorf("daytona: sandbox %s disappeared while starting", SandboxName(r.Instance.ID))
	}
	if s.State == stateError || s.State == stateBuildFail {
		return nil, d.discard(ctx, t, s, fmt.Errorf("daytona: the new sandbox %s is %s: %s", s.Name, s.State, s.ErrorReason))
	}
	if s.AutoDestroyAt != "" {
		return nil, d.discard(ctx, t, s, errors.New("daytona: the organization enforces a maximum sandbox lifespan (ttl), so Daytona would destroy the instance and its data; remove the lifespan limit for the region"))
	}
	if !networkMatches(s, eg) {
		return nil, d.discard(ctx, t, s, ErrNetworkNotApplied)
	}
	if s.State != stateStarted {
		return d.start(ctx, t, s)
	}
	return s, nil
}

// discard 删除刚创建、尚未使用的沙箱，返回 cause（删除失败时一并报告）。
func (d *Driver) discard(ctx context.Context, t sandbox.Target, s *sandboxInfo, cause error) error {
	if err := d.do(ctx, t, http.MethodDelete, "/sandbox/"+url.PathEscape(s.ID), nil, nil); err != nil && !statusIs(err, http.StatusNotFound) {
		return fmt.Errorf("%w (deleting the new sandbox %s also failed: %v)", cause, s.Name, err)
	}
	return cause
}

// createRequest 组装创建请求：snapshot、实例标签、不自动停止 / 删除（空闲休眠由 OpenGent 负责）、停止 7 天后
// 归档、只放行平台地址（没有平台地址时阻断全部出站：空的放行列表等于不限制）、预览不公开。不带 env：引导变量只在启动
// og-init 的命令中传入（Daytona 保存创建时的 env 并在接口中返回）。
func (d *Driver) createRequest(t sandbox.Target, r provider.EnsureRequest, snapshot string, eg platformEgress) map[string]any {
	body := map[string]any{
		"name":     SandboxName(r.Instance.ID),
		"snapshot": snapshot,
		// 不设置 user：Daytona 的守护进程以镜像的用户（Runtime 镜像为 root）运行，user 只是 Daytona 侧的标注。
		"labels": map[string]string{LabelInstance: r.Instance.ID, LabelTenant: r.Instance.TenantID},
		"public": false,
		// 0 = 不自动停止：Daytona 只把 Toolbox、预览与 SSH 计为活动，后台进程与实例隧道的流量都不算。
		"autoStopInterval":    0,
		"autoArchiveInterval": autoArchiveMinutes,
		"autoDeleteInterval":  -1,
	}
	if len(eg.allow) == 0 {
		body["networkBlockAll"] = true
	} else {
		body["networkAllowList"] = strings.Join(eg.allow, ",")
	}
	if region := t.Options[OptionRegion]; region != "" {
		body["target"] = region
	}
	return body
}

// networkMatches 报告沙箱的网络设置是驱动下发的值（只放行平台地址，或阻断全部）。
func networkMatches(s *sandboxInfo, eg platformEgress) bool {
	if strings.TrimSpace(s.DomainAllowList) != "" {
		return false
	}
	if len(eg.allow) == 0 {
		return s.NetworkBlockAll
	}
	return !s.NetworkBlockAll && slices.Equal(normalizeCIDRs(s.NetworkAllowList), normalizeCIDRs(strings.Join(eg.allow, ",")))
}

func normalizeCIDRs(list string) []string {
	var out []string
	for _, c := range strings.Split(list, ",") {
		if c = strings.TrimSpace(c); c != "" {
			out = append(out, c)
		}
	}
	sort.Strings(out)
	return slices.Compact(out)
}

// start 让已有沙箱进入运行：过渡状态时先等待；停止 / 归档 / 暂停时启动，可恢复的错误状态时恢复，然后等待运行。
func (d *Driver) start(ctx context.Context, t sandbox.Target, s *sandboxInfo) (*sandboxInfo, error) {
	id := s.Labels[LabelInstance]
	if s.State != stateDestroying && !slices.Contains(stable, s.State) {
		next, err := d.waitStable(ctx, t, id)
		if err != nil {
			return nil, err
		}
		if next == nil {
			return nil, fmt.Errorf("daytona: sandbox %s disappeared while starting", s.Name)
		}
		s = next
	}
	switch s.State {
	case stateStarted:
		return s, nil
	case stateDestroying:
		return nil, fmt.Errorf("daytona: sandbox %s is being deleted", s.Name)
	case stateError, stateBuildFail:
		if !s.Recoverable {
			return nil, fmt.Errorf("daytona: sandbox %s is %s and not recoverable: %s", s.Name, s.State, s.ErrorReason)
		}
		if err := d.do(ctx, t, http.MethodPost, "/sandbox/"+url.PathEscape(s.ID)+"/recover", nil, nil); err != nil && !statusIs(err, http.StatusConflict) {
			return nil, err
		}
	default: // stopped、archived（从对象存储取回，较慢）、paused（VM 类沙箱）
		if err := d.do(ctx, t, http.MethodPost, "/sandbox/"+url.PathEscape(s.ID)+"/start", nil, nil); err != nil && !statusIs(err, http.StatusConflict) {
			return nil, err
		}
	}
	next, err := d.waitStable(ctx, t, id, stateStarted, stateError, stateBuildFail)
	if err != nil {
		return nil, err
	}
	if next == nil {
		return nil, fmt.Errorf("daytona: sandbox %s disappeared while starting", s.Name)
	}
	if next.State != stateStarted {
		return nil, fmt.Errorf("daytona: sandbox %s did not start: %s %s", s.Name, next.State, next.ErrorReason)
	}
	return next, nil
}

// reconcile 让运行中沙箱的网络限制与自动停止回到驱动的值：平台地址的 IP 变化（或有人在 Daytona 中改动）时更新放行列表
// （运行时修改只对 Tier 3 / 4 开放），自动停止被打开时关闭。
func (d *Driver) reconcile(ctx context.Context, t sandbox.Target, s *sandboxInfo, eg platformEgress) (*sandboxInfo, error) {
	if !networkMatches(s, eg) {
		body := map[string]any{"networkAllowList": strings.Join(eg.allow, ","), "domainAllowList": ""}
		if len(eg.allow) == 0 {
			body = map[string]any{"networkBlockAll": true, "domainAllowList": ""}
		}
		var updated sandboxInfo
		if err := d.do(ctx, t, http.MethodPost, "/sandbox/"+url.PathEscape(s.ID)+"/network-settings", body, &updated); err != nil {
			return nil, fmt.Errorf("daytona: update the network allow list of %s: %w", s.Name, err)
		}
		if updated.ID == "" {
			updated = *s
			updated.NetworkAllowList, updated.NetworkBlockAll, updated.DomainAllowList = strings.Join(eg.allow, ","), len(eg.allow) == 0, ""
		}
		if !networkMatches(&updated, eg) {
			return nil, ErrNetworkNotApplied
		}
		updated.ToolboxProxyURL = cmpOr(updated.ToolboxProxyURL, s.ToolboxProxyURL)
		s = &updated
	}
	if s.AutoStopInterval != 0 {
		if err := d.do(ctx, t, http.MethodPost, "/sandbox/"+url.PathEscape(s.ID)+"/autostop/0", nil, nil); err != nil {
			return nil, fmt.Errorf("daytona: disable auto-stop of %s: %w", s.Name, err)
		}
		s.AutoStopInterval = 0
	}
	return s, nil
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// Stop 实现 sandbox.Driver：停止沙箱（文件系统保留，进程结束）。没有沙箱、已停止 / 归档、正在删除或处于错误状态（不在
// 运行）时视为已停止；过渡状态时先等待。非空 AttemptID 经 stopGate 在执行边界抑制重复下发（D-126）。
func (d *Driver) Stop(ctx context.Context, t sandbox.Target, r provider.StopRequest) error {
	key := ""
	if r.AttemptID != "" {
		key = t.ID + "\x00" + r.Instance.ID + "\x00" + r.AttemptID
	}
	return d.stopGate.Do(ctx, key, func() error {
		return d.stopOnce(ctx, t, r)
	})
}

func (d *Driver) stopOnce(ctx context.Context, t sandbox.Target, r provider.StopRequest) error {
	s, err := d.get(ctx, t, r.Instance.ID)
	if err != nil {
		return fmt.Errorf("%w: %w", provider.ErrStopNotDispatched, err)
	}
	if s == nil {
		if r.AllowAbsent {
			return nil
		}
		return fmt.Errorf("%w: %w (%s)", provider.ErrStopNotDispatched, ErrSandboxMissing, r.Instance.ID)
	}
	if s.State != stateDestroying && !slices.Contains(stable, s.State) {
		if s, err = d.waitStable(ctx, t, r.Instance.ID); err != nil {
			return fmt.Errorf("%w: %w", provider.ErrStopNotDispatched, err)
		}
		if s == nil {
			if r.AllowAbsent {
				return nil
			}
			return fmt.Errorf("%w: %w (%s)", provider.ErrStopNotDispatched, ErrSandboxMissing, r.Instance.ID)
		}
	}
	if s.State != stateStarted && s.State != statePaused {
		return nil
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
	if err := d.do(ctx, t, http.MethodPost, "/sandbox/"+url.PathEscape(s.ID)+"/stop", nil, nil); err != nil && !statusIs(err, http.StatusConflict) {
		var ae *APIError
		if errors.As(err, &ae) && ae.Status >= 400 && ae.Status < 500 && ae.Status != http.StatusRequestTimeout && ae.Status != http.StatusTooManyRequests {
			return fmt.Errorf("%w: %w", provider.ErrStopNotDispatched, err)
		}
		return err
	}
	s, err = d.waitStable(ctx, t, r.Instance.ID, stateStopped, stateArchived, stateError, stateBuildFail)
	if err != nil {
		return err
	}
	if s == nil {
		if r.AllowAbsent {
			return nil
		}
		// POST /stop 已发出后确认读取返回 404：不可按已停止返回 nil，且不附带 ErrStopNotDispatched（保留已派发不确定语义，D-126）。
		return fmt.Errorf("%w (%s)", ErrSandboxMissing, r.Instance.ID)
	}
	return nil
}

// IsStopped 实现 sandbox.StopStateInspector：仅当明确读到原沙箱已进入 stopped/archived 终态时返回 stopped=true, known=true；
// 未查到（s == nil）或处于过渡/未知状态时返回 known=false，避免误判已停导致重复创建沙箱（D-126）。
func (d *Driver) IsStopped(ctx context.Context, t sandbox.Target, inst provider.Instance) (stopped, known bool, err error) {
	s, err := d.get(ctx, t, inst.ID)
	if err != nil {
		return false, false, err
	}
	if s == nil {
		return false, false, nil
	}
	switch s.State {
	case stateStopped, stateArchived:
		return true, true, nil
	case stateStarted:
		return false, true, nil
	default:
		return false, false, nil
	}
}

// Delete 实现 sandbox.Driver：删除沙箱与其数据（Daytona 没有独立于沙箱保留的数据，KeepData 时拒绝），等待平台确认。没有
// 沙箱时视为已删除。
func (d *Driver) Delete(ctx context.Context, t sandbox.Target, r provider.DeleteRequest) error {
	if r.KeepData {
		return provider.ErrDataNotProtected
	}
	s, err := d.get(ctx, t, r.Instance.ID)
	if err != nil || s == nil {
		return err
	}
	if s.State != stateDestroying && !slices.Contains(stable, s.State) {
		if s, err = d.waitStable(ctx, t, r.Instance.ID, append(slices.Clone(stable), stateDestroying)...); err != nil || s == nil {
			return err
		}
	}
	if s.State != stateDestroying {
		if err := d.do(ctx, t, http.MethodDelete, "/sandbox/"+url.PathEscape(s.ID), nil, nil); err != nil && !statusIs(err, http.StatusNotFound) {
			return err
		}
	}
	for {
		s, err := d.get(ctx, t, r.Instance.ID)
		if err != nil || s == nil {
			return err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("daytona: waiting for sandbox %s to be deleted (%s): %w", s.Name, s.State, ctx.Err())
		case <-time.After(d.interval()):
		}
	}
}

// platformEgress 是放行平台地址的网络规则与实例内的固定解析。
type platformEgress struct {
	// allow 是 IPv4 /32（Daytona 的 networkAllowList 只接受 IPv4 CIDR，最多 10 条）。
	allow []string
	// pins 是 "IP 主机名"：沙箱内没有可用的 DNS（只放行 IP），由启动脚本写入 /etc/hosts。
	pins []string
}

// hostnameRE 是可以写入 /etc/hosts 的主机名。
var hostnameRE = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]{0,252})$`)

// maxAllowList 是 Daytona networkAllowList 的条数上限。
const maxAllowList = 10

// platformEgress 计算平台地址（host:port）的放行规则：IPv4 地址按 /32 放行；主机名在控制面解析，取第一个 IPv4 放行并固定到
// /etc/hosts（只放行实例实际拨号的那一个地址）。不能放行的地址（IPv6、回环、链路本地含云元数据、未指定、组播）与解析不出
// IPv4 的主机名直接报错：宁可启动失败，也不放行域名或更宽的网段。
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
			return platformEgress{}, fmt.Errorf("daytona: invalid platform address %q", a)
		}
		var ip netip.Addr
		if parsed, err := netip.ParseAddr(host); err == nil {
			ip = parsed.Unmap()
		} else {
			if !hostnameRE.MatchString(host) {
				return platformEgress{}, fmt.Errorf("daytona: invalid platform host %q", host)
			}
			ips, err := d.resolve(ctx, host)
			if err != nil || len(ips) == 0 {
				return platformEgress{}, fmt.Errorf("daytona: the platform host %s has no IPv4 address; Daytona sandboxes only allow platform addresses by IPv4: %v", host, err)
			}
			ip = ips[0]
			add(&eg.pins, ip.String()+" "+host)
		}
		if err := allowable(ip); err != nil {
			return platformEgress{}, err
		}
		add(&eg.allow, ip.String()+"/32")
	}
	if len(eg.allow) > maxAllowList {
		return platformEgress{}, fmt.Errorf("daytona: %d platform addresses exceed Daytona's network allow list limit of %d", len(eg.allow), maxAllowList)
	}
	return eg, nil
}

// allowable 拒绝不能出现在放行列表中的地址（AGENTS.md §3.6：云元数据在任何规则下都不放行）。
func allowable(ip netip.Addr) error {
	switch {
	case !ip.Is4():
		return fmt.Errorf("daytona: the platform address %s is not IPv4; Daytona's network allow list only accepts IPv4", ip)
	case ip.IsLoopback(), egress.ForbiddenAddr(ip):
		return fmt.Errorf("daytona: the platform address %s cannot be allowed (loopback, link-local or reserved)", ip)
	}
	return nil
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

// Toolbox：启动 og-init 与投递令牌

// startScript 以 root 启动 og-init：已在运行时不重复（pid 文件对应的进程仍是 og-init；容器的 /run 不是 tmpfs，停止后 pid
// 文件仍在、编号可能被复用，所以核对命令行）。位置参数是平台主机名的固定解析（"IP 主机名"）：每次替换带标记的行（Docker
// 在容器启动时可能重新生成 /etc/hosts；IP 变化时也要更新），以 cat 覆盖写入，保留 bind mount 的同一个文件。og-runtime 的
// 私有目录（实例证书）挂为 tmpfs（Daytona 的沙箱是特权容器）：停止后文件系统保留、7 天后归档到 Daytona 的对象存储，实例
// 证书私钥不随之落盘，每次冷启动用这次投递的引导令牌重新注册（与 Docker 目标的 tmpfs 相同）；挂载失败时仍启动。og-init 脱离
// Toolbox 的会话（setsid），tini（镜像中有时）作为子进程回收者。
const startScript = `if [ "$#" -gt 0 ]; then
  { grep -v ' # opengent-platform$' /etc/hosts 2>/dev/null; for l in "$@"; do printf '%s # opengent-platform\n' "$l"; done; } >/etc/hosts.opengent || exit 1
  cat /etc/hosts.opengent >/etc/hosts || exit 1
  rm -f /etc/hosts.opengent
fi
p=/run/opengent-init.pid
if [ -f "$p" ]; then
  pid=$(cat "$p")
  if [ -n "$pid" ] && kill -0 "$pid" 2>/dev/null && grep -q og-init "/proc/$pid/cmdline" 2>/dev/null; then exit 0; fi
fi
s=/var/lib/opengent-runtime
if ! grep -qs " $s " /proc/mounts; then
  mkdir -p "$s" && mount -t tmpfs -o mode=0700,size=16m,nosuid,nodev,noexec og-runtime "$s" 2>/dev/null || echo "opengent: $s is not a tmpfs" >&2
fi
init=/opt/opengent/runtime/og-init
if command -v tini >/dev/null 2>&1; then set -- tini -s -- "$init"; else set -- "$init"; fi
setsid "$@" </dev/null >>/var/log/opengent-init.log 2>&1 &
echo $! >"$p"`

// tokenEnv 是投递令牌时传入命令环境的变量名（令牌不出现在命令文本中）。
const tokenEnv = "OG_BOOTSTRAP_TOKEN" //nolint:gosec // 环境变量名，不是凭据

// tokenScript 把令牌写入 Runtime Agent 的私有目录（og-runtime 所有，0600，原子替换；目录不存在时按 og-init 的权限创建）。
var tokenScript = fmt.Sprintf(`d=%s
umask 077
[ -d "$d" ] || install -d -m 0700 -o og-runtime -g og-runtime %s "$d" || exit 1
printf %%s "$%s" >"$d/.bootstrap-token.tmp" && chown og-runtime:og-runtime "$d/.bootstrap-token.tmp" && mv -f "$d/.bootstrap-token.tmp" %s`,
	path.Dir(sandbox.TokenFile), path.Dir(path.Dir(sandbox.TokenFile)), tokenEnv, sandbox.TokenFile)

// shellQuote 把参数放进 sh 的单引号。
func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// InitCommand 是启动 og-init 的完整命令（位置参数为平台主机名的固定解析）。
func InitCommand(pins []string) string {
	var b strings.Builder
	b.WriteString("set --")
	for _, p := range pins {
		b.WriteString(" " + shellQuote(p))
	}
	b.WriteString("\n" + startScript)
	return b.String()
}

// startInit 经 Toolbox 以 root 运行 InitCommand；env 是这次启动的引导变量（只在本次命令中传入）。
func (d *Driver) startInit(ctx context.Context, t sandbox.Target, s *sandboxInfo, env map[string]string, pins []string) error {
	if err := d.exec(ctx, t, s, InitCommand(pins), env); err != nil {
		return fmt.Errorf("daytona: start og-init in %s: %w", s.Name, err)
	}
	return nil
}

// DeliverToken 实现 sandbox.TokenDeliverer：把这次启动的引导令牌写入 sandbox.TokenFile（Runtime Agent 没有证书时优先使用）。
func (d *Driver) DeliverToken(ctx context.Context, t sandbox.Target, inst provider.Instance, token string) error {
	s, err := d.get(ctx, t, inst.ID)
	if err != nil {
		return err
	}
	if s == nil || s.State != stateStarted {
		return fmt.Errorf("daytona: the sandbox of %s is not running", inst.ID)
	}
	return d.exec(ctx, t, s, tokenScript, map[string]string{tokenEnv: token})
}

// execResult 是 Toolbox 执行命令的应答。
type execResult struct {
	ExitCode int    `json:"exitCode"`
	Result   string `json:"result"`
}

// exec 经 Toolbox 在沙箱内执行 sh 命令（守护进程的用户：snapshot 中 Runtime 镜像的 root），退出码非 0 时返回错误。守护
// 进程刚随沙箱启动时 Toolbox 可能暂时不可用：传输错误与 404 / 5xx 短暂重试。
func (d *Driver) exec(ctx context.Context, t sandbox.Target, s *sandboxInfo, command string, env map[string]string) error {
	base, err := d.toolboxBase(ctx, t, s)
	if err != nil {
		return err
	}
	body := map[string]any{"command": command, "cwd": "/", "timeout": execTimeout}
	if len(env) > 0 {
		body["envs"] = env
	}
	var last error
	for attempt := range 10 {
		var res execResult
		err := d.call(ctx, t.APIKey, http.MethodPost, base+"/process/execute", body, &res)
		if err == nil {
			if res.ExitCode != 0 {
				return fmt.Errorf("exit code %d: %s", res.ExitCode, strings.TrimSpace(res.Result[:min(len(res.Result), 500)]))
			}
			return nil
		}
		var ae *APIError
		if errors.As(err, &ae) && ae.Status != http.StatusNotFound && ae.Status < 500 {
			return err
		}
		last = err
		if attempt == 9 {
			break
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%w (last error: %v)", ctx.Err(), last)
		case <-time.After(max(d.interval(), 10*time.Millisecond)):
		}
	}
	return last
}

// toolboxBase 返回沙箱的 Toolbox 地址（{toolboxProxyUrl}/{sandboxId}）。API Key 会发往这个地址，所以只接受 https（Endpoint
// 本身是 http 时只接受同一主机，测试用）。
func (d *Driver) toolboxBase(ctx context.Context, t sandbox.Target, s *sandboxInfo) (string, error) {
	raw := s.ToolboxProxyURL
	if raw == "" {
		var u struct {
			URL string `json:"url"`
		}
		if err := d.do(ctx, t, http.MethodGet, "/sandbox/"+url.PathEscape(s.ID)+"/toolbox-proxy-url", nil, &u); err != nil && !statusIs(err, http.StatusNotFound) {
			return "", err
		}
		raw = cmpOr(u.URL, defaultToolbox)
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil {
		return "", fmt.Errorf("daytona: invalid toolbox URL %q", raw)
	}
	if u.Scheme != "https" {
		ep, err := url.Parse(t.Endpoint)
		if err != nil || ep.Scheme != "http" || ep.Host != u.Host {
			return "", fmt.Errorf("daytona: refusing to send the API key to the non-https toolbox URL %s", raw)
		}
	}
	return strings.TrimRight(raw, "/") + "/" + url.PathEscape(s.ID), nil
}

// snapshot（模板）

// snapshotInfo 是 Daytona 的 snapshot（只取用到的字段）。
type snapshotInfo struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	State       string `json:"state"`
	ErrorReason string `json:"errorReason"`
}

// SnapshotName 是镜像与规格对应的 snapshot 名与 Daytona 的资源（vCPU、GiB 内存、GiB 磁盘，均向上取整）：Daytona 的资源由
// snapshot 决定，不同规格需要不同的 snapshot；snapshot 名在组织内唯一而只存在于创建时的区域，区域也计入摘要。磁盘未指定时用单沙箱上限 10 GiB（Runtime 镜像、家目录与 Workspace 共用）。
func SnapshotName(image, region string, res provider.Resources) (name string, cpus, memGiB, diskGiB int64) {
	cpus = max((res.CPUMillis+999)/1000, 1)
	memGiB = max((res.MemoryBytes+(1<<30)-1)>>30, 1)
	diskGiB = (res.DiskBytes + (1 << 30) - 1) >> 30
	if diskGiB <= 0 {
		diskGiB = sandboxLimits.MaxDiskBytes >> 30
	}
	sum := sha256.Sum256([]byte(image + "\x00" + region))
	return fmt.Sprintf("opengent-%s-c%d-m%d-d%d", hex.EncodeToString(sum[:6]), cpus, memGiB, diskGiB), cpus, memGiB, diskGiB
}

// validImage 检查 Daytona 接受的镜像引用：必须带版本标签或摘要，不接受 latest / lts / stable。
func validImage(image string) error {
	if strings.Contains(image, "@sha256:") {
		return nil
	}
	last := image[strings.LastIndex(image, "/")+1:]
	_, tag, ok := strings.Cut(last, ":")
	if !ok || tag == "" {
		return fmt.Errorf("daytona: the image %s needs a version tag or digest", image)
	}
	if tag == "latest" || tag == "lts" || tag == "stable" {
		return fmt.Errorf("daytona: the image tag %q is not accepted by Daytona; use a version tag or digest", tag)
	}
	return nil
}

// Prepare 实现 sandbox.TemplatePreparer：确保目标上存在镜像与规格对应的 snapshot（凭据校验通过或默认 Runtime 版本变更后）。
// 规格超出 Daytona 单沙箱上限时什么也不做：这样的实例不会调度到 Daytona（例如默认规格 standard-2c4g 的磁盘为 20 GiB）。
func (d *Driver) Prepare(ctx context.Context, t sandbox.Target, image string, res provider.Resources) error {
	if exceedsLimits(res) {
		return nil
	}
	_, err := d.snapshot(ctx, t, image, res)
	return err
}

func exceedsLimits(res provider.Resources) bool {
	return res.CPUMillis > sandboxLimits.MaxCPUMillis || res.MemoryBytes > sandboxLimits.MaxMemoryBytes || res.DiskBytes > sandboxLimits.MaxDiskBytes
}

// snapshot 返回可用的 snapshot 名：已激活时直接使用；停用时激活；构建中时等待；没有或上一次失败时（删除失败的那份后）创建。
// 规格超出 Daytona 单沙箱上限时不创建。
func (d *Driver) snapshot(ctx context.Context, t sandbox.Target, image string, res provider.Resources, secrets ...string) (string, error) {
	if exceedsLimits(res) {
		return "", errors.New("daytona: the instance class exceeds Daytona's per-sandbox limits (4 vCPU / 8 GiB / 10 GiB)")
	}
	if err := validImage(image); err != nil {
		return "", err
	}
	name, cpus, memGiB, diskGiB := SnapshotName(image, t.Options[OptionRegion], res)
	rec := sandbox.Template{Name: name, Image: image, CPUCount: cpus, MemoryMB: memGiB << 10}
	s, err := d.getSnapshot(ctx, t, name)
	if err != nil {
		return "", err
	}
	if s != nil {
		switch s.State {
		case "active":
			return name, nil
		case "error", "build_failed":
			if err := d.removeSnapshot(ctx, t, s); err != nil {
				return "", d.recordFailure(ctx, t, rec, err, secrets...)
			}
			s = nil
		case "removing":
			if err := d.waitSnapshotGone(ctx, t, name); err != nil {
				return "", err
			}
			s = nil
		case "inactive":
			if err := d.activate(ctx, t, s); err != nil {
				return "", d.recordFailure(ctx, t, rec, err, secrets...)
			}
		}
	}
	if s == nil {
		body := map[string]any{
			"name": name, "imageName": image, "entrypoint": snapshotEntrypoint, "cpu": cpus, "memory": memGiB, "disk": diskGiB,
		}
		if region := t.Options[OptionRegion]; region != "" {
			body["regionId"] = region
		}
		if err := d.do(ctx, t, http.MethodPost, "/snapshots", body, nil); err != nil && !statusIs(err, http.StatusConflict) {
			return "", d.recordFailure(ctx, t, rec, err, secrets...)
		}
		rec.Status = "building"
		d.record(ctx, t, rec)
	}
	return name, d.waitSnapshot(ctx, t, rec, secrets...)
}

func (d *Driver) getSnapshot(ctx context.Context, t sandbox.Target, name string) (*snapshotInfo, error) {
	var s snapshotInfo
	err := d.do(ctx, t, http.MethodGet, "/snapshots/"+url.PathEscape(name), nil, &s)
	if statusIs(err, http.StatusNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &s, nil
}

func (d *Driver) activate(ctx context.Context, t sandbox.Target, s *snapshotInfo) error {
	err := d.do(ctx, t, http.MethodPost, "/snapshots/"+url.PathEscape(s.ID)+"/activate", nil, nil)
	if statusIs(err, http.StatusBadRequest, http.StatusConflict) {
		return nil // 已在激活（并发的另一次准备）
	}
	return err
}

func (d *Driver) removeSnapshot(ctx context.Context, t sandbox.Target, s *snapshotInfo) error {
	if err := d.do(ctx, t, http.MethodDelete, "/snapshots/"+url.PathEscape(s.ID), nil, nil); err != nil && !statusIs(err, http.StatusNotFound) {
		return err
	}
	return d.waitSnapshotGone(ctx, t, s.Name)
}

func (d *Driver) waitSnapshotGone(ctx context.Context, t sandbox.Target, name string) error {
	for {
		s, err := d.getSnapshot(ctx, t, name)
		if err != nil || s == nil {
			return err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("daytona: waiting for snapshot %s to be removed: %w", name, ctx.Err())
		case <-time.After(d.interval()):
		}
	}
}

// waitSnapshot 轮询直到 snapshot 激活或失败。
func (d *Driver) waitSnapshot(ctx context.Context, t sandbox.Target, rec sandbox.Template, secrets ...string) error {
	for {
		s, err := d.getSnapshot(ctx, t, rec.Name)
		if err != nil {
			return err
		}
		if s == nil {
			return d.recordFailure(ctx, t, rec, fmt.Errorf("daytona: snapshot %s disappeared while building", rec.Name))
		}
		switch s.State {
		case "active":
			rec.Status = "ready"
			d.record(ctx, t, rec)
			return nil
		case "error", "build_failed":
			return d.recordFailure(ctx, t, rec, fmt.Errorf("daytona: snapshot %s is %s: %s", rec.Name, s.State, cmpOr(s.ErrorReason, "no reason given")), secrets...)
		case "inactive":
			if err := d.activate(ctx, t, s); err != nil {
				return d.recordFailure(ctx, t, rec, err, secrets...)
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("daytona: waiting for snapshot %s (%s): %w", rec.Name, s.State, ctx.Err())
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
