package domain

import (
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// 外部 connector 的管理通道（plan-model-gateway-plugins.md §6.1.1）：管理级别、连接的有效能力与管理读取的失败分类。

// 管理级别（与 modelgateway.Tier* 同值）。
const (
	// GatewayTierInference 表示连接仅具备推理访问能力。
	GatewayTierInference = "inference"
	// GatewayTierSelf 表示连接可读取当前账号的管理信息。
	GatewayTierSelf = "self"
	// GatewayTierDedicated 表示连接可管理已确认专用的后端。
	GatewayTierDedicated = "dedicated"
)

// 管理读取的失败分类（经 Gateway 内部端点 /internal/model-gateway/manage），在连接测试的分类（GatewayTest*）之外新增的四项，与
// modelgateway.ErrorClass 同名。只有类别，不含后端正文、地址与凭据。
const (
	// GatewayManagementNotConfigured：能力需要管理凭据，而连接没有配置。
	GatewayManagementNotConfigured = "management_not_configured"
	// GatewayManagementForbidden：后端拒绝了凭据（401 / 403）；Gateway 对该凭据熔断，直到凭据被更新。
	GatewayManagementForbidden = "management_forbidden"
	// GatewayIsolationRequired：能力需要 self / dedicated 级别，而连接不满足对应的隔离条件。
	GatewayIsolationRequired = "isolation_required"
	// GatewayBackendPrecondition：后端的前置条件未满足（如 Sub2API 423 合规确认）。
	GatewayBackendPrecondition = "backend_precondition"
)

// 连接能力不可用的原因（在插件目录的 GatewayPluginReason* 之外）。
const (
	// GatewayCapabilityReasonNotOffered：插件在锁定版本上不提供该能力（不在 manifest 中）。
	GatewayCapabilityReasonNotOffered = "not_offered"
	// GatewayCapabilityReasonTierUnavailable：能力需要的级别（self / dedicated）连接还不具备。
	GatewayCapabilityReasonTierUnavailable = "tier_unavailable"
	// GatewayCapabilityReasonConnectionDisabled：连接已停用。
	GatewayCapabilityReasonConnectionDisabled = "connection_disabled"
)

// 管理读取（内部端点的 op 与审计参数中的 capability）。GatewayManageScopeProbe 不是能力：它是保存管理凭据后的级别探测（PR E.3）。
const (
	// GatewayManageQuotaRead 标记读取外部后端配额的管理操作。
	GatewayManageQuotaRead = "quota.read"
	// GatewayManageUsageRead 标记读取外部后端用量的管理操作。
	GatewayManageUsageRead = "usage.read"
	// GatewayManagePricingRead 标记读取外部后端价格的管理操作。
	GatewayManagePricingRead = "pricing.read"
	// GatewayManageRoutesRead 标记读取外部后端路由的管理操作。
	GatewayManageRoutesRead = "routes.read"
	// GatewayManageAccountsRead 标记读取外部后端账号的管理操作。
	GatewayManageAccountsRead = "accounts.read"
	// GatewayManageScopeProbe 标记探测管理凭据作用域的操作。
	GatewayManageScopeProbe = "scope.probe"
	// GatewayManageUsageReconcile 是对账报告（PR E.6）读取后端请求记录的 op（能力名同名）；usage.read 的请求明细也属于这项能力。
	GatewayManageUsageReconcile = "usage.reconcile"
)

// ValidGatewayManageOp 判定内部端点 op 的取值。
func ValidGatewayManageOp(op string) bool {
	switch op {
	case GatewayManageQuotaRead, GatewayManageUsageRead, GatewayManagePricingRead, GatewayManageRoutesRead, GatewayManageAccountsRead,
		GatewayManageScopeProbe, GatewayManageUsageReconcile, GatewayManageTokensRotate, GatewayManageTokensCleanup:
		return true
	}
	return false
}

// 连接的管理级别（model_gateway_providers.management_scope，plan §6.1.1，PR E.3）：管理凭据申请的级别。none 时外部连接只有
// inference 级别；self / dedicated 只有在最近一次级别探测通过（management_result = ok）后才具备。
const (
	// GatewayManagementScopeNone 表示连接未申请管理级别，仅提供推理能力。
	GatewayManagementScopeNone = "none"
	// GatewayManagementScopeSelf 表示连接申请当前账号的管理级别，须经探测确认。
	GatewayManagementScopeSelf = "self"
	// GatewayManagementScopeDedicated 表示连接申请专用后端管理级别，须经隔离检查确认。
	GatewayManagementScopeDedicated = "dedicated"
)

// 级别探测的结果（management_result）。空串表示连接没有申请级别（none）；探测失败时是管理读取的失败分类（management_forbidden、
// upstream_unreachable、timeout、unsupported…），连接都不具备申请的级别。
const (
	// GatewayManagementProbePending：已申请级别，探测还没有结果（保存后由控制面同步探测；Gateway 不可达时保持）。
	GatewayManagementProbePending = "pending"
	// GatewayManagementProbeOK：凭据属于 external_scope_ref 指定的后端用户，且不是特权用户。
	GatewayManagementProbeOK = "ok"
	// GatewayManagementProbeIdentityMismatch：凭据所属的后端用户与 external_scope_ref 不一致。
	GatewayManagementProbeIdentityMismatch = "identity_mismatch"
	// GatewayManagementProbePrivileged：凭据属于后端的管理员 / root（全局凭据），不能作为 self 级别。
	GatewayManagementProbePrivileged = "privileged_credential"
	// GatewayManagementProbeUnavailable：控制面无法经 Gateway 探测（部署未开启模型网关或 Gateway 不可达）。
	GatewayManagementProbeUnavailable = "unavailable"
	// GatewayManagementProbeNotPrivileged：dedicated 级别的凭据不是后端的全局管理凭据（New API 普通用户的 PAT）。
	GatewayManagementProbeNotPrivileged = "not_privileged"
	// GatewayManagementProbeSharedBackend：dedicated 级别的跨租户唯一性检查发现其他租户的连接指向同一后端（管理 / 推理地址的主机或
	// 后端报告的对外地址相同）。只给出是否冲突，不给出是哪个租户。
	GatewayManagementProbeSharedBackend = "shared_backend"
	// GatewayManagementProbeBundledBackend：连接指向平台自带的 Sub2API（部署配置 model_gateway.bundled_sub2api_urls）：租户连接只到
	// inference 级别（产品决定 165）。
	GatewayManagementProbeBundledBackend = "bundled_backend"
)

// ValidGatewayManagementScope 判定管理级别的取值。
func ValidGatewayManagementScope(scope string) bool {
	return scope == GatewayManagementScopeNone || scope == GatewayManagementScopeSelf || scope == GatewayManagementScopeDedicated
}

// ManagementScopeInput 是校验连接管理级别的输入。
type ManagementScopeInput struct {
	Scope string
	// External 为 false 时是自有供应商（只能为 none）。
	External bool
	// OfferedTiers 是插件 manifest 的 capability_tiers 中出现的级别。
	OfferedTiers []string
	// HasManagement 表示连接有管理连接（管理地址与凭据）；ScopeRef 是 external_scope_ref。
	HasManagement bool
	ScopeRef      string
	// ScopeRefRequired 表示插件的 dedicated 级别需要 external_scope_ref（DedicatedScopeRefRequired）。
	ScopeRefRequired bool
}

// ValidateManagementScope 校验连接的管理级别：none 总是允许；self 要求外部连接、插件提供 self 级别、有管理连接，并给出
// external_scope_ref（后端用户的 ID 或用户名，探测时比对）；dedicated 要求外部连接、插件提供 dedicated 级别与管理连接，Sub2API 另要求
// external_scope_ref 是连接分组的数字 ID（DedicatedScopeRefRequired）。dedicated 的平台开关、租户确认与唯一性检查由调用方另行校验
// （需要数据库与部署配置）。
func ValidateManagementScope(in ManagementScopeInput) error {
	switch in.Scope {
	case GatewayManagementScopeNone:
		return nil
	case GatewayManagementScopeDedicated:
		switch {
		case !in.External || !slices.Contains(in.OfferedTiers, GatewayTierDedicated):
			return gatewayErr("management_scope", "dedicated is not offered by this plugin")
		case !in.HasManagement:
			return gatewayErr("management_scope", "dedicated needs a management connection (management_base_url and management_api_key)")
		case in.ScopeRefRequired && !positiveDecimal(in.ScopeRef):
			return gatewayErr("external_scope_ref", "is required for the dedicated management scope (the ID of the connection's group on the backend)")
		}
		return nil
	case GatewayManagementScopeSelf:
	default:
		return gatewayErr("management_scope", "must be none, self or dedicated")
	}
	switch {
	case !in.External || !slices.Contains(in.OfferedTiers, GatewayTierSelf):
		return gatewayErr("management_scope", "self is not offered by this plugin")
	case !in.HasManagement:
		return gatewayErr("management_scope", "self needs a management connection (management_base_url and management_api_key)")
	case in.ScopeRef == "":
		return gatewayErr("external_scope_ref", "is required for the self management scope (the backend user's ID or username)")
	}
	return nil
}

func positiveDecimal(s string) bool {
	n, err := strconv.ParseInt(s, 10, 64)
	return err == nil && n > 0 && strconv.FormatInt(n, 10) == s
}

// DedicatedScopeRefRequired 判定插件的 dedicated 级别是否需要 external_scope_ref（Sub2API：读取都限定在连接的分组上）。
func DedicatedScopeRefRequired(pluginKey string) bool { return pluginKey == GatewayPluginSub2API }

// ValidDedicatedAttestation 判定租户管理员的确认：输入的连接名与连接名逐字相同（去掉首尾空白）。
func ValidDedicatedAttestation(attestation, name string) bool {
	a := strings.TrimSpace(attestation)
	return a != "" && a == strings.TrimSpace(name)
}

// DedicatedProbeResult 是 dedicated 级别读到后端身份后的探测结果：凭据必须是全局管理凭据（否则 not_privileged）；需要分组的后端
// （scopeRef 不为空）身份须与之相同（identity_mismatch）；连接指向平台自带的 Sub2API 为 bundled_backend；跨租户唯一性检查冲突为
// shared_backend；否则 ok。
func DedicatedProbeResult(privileged bool, id, scopeRef string, bundled, shared bool) string {
	switch {
	case !privileged:
		return GatewayManagementProbeNotPrivileged
	case scopeRef != "" && id != scopeRef:
		return GatewayManagementProbeIdentityMismatch
	case bundled:
		return GatewayManagementProbeBundledBackend
	case shared:
		return GatewayManagementProbeSharedBackend
	}
	return GatewayManagementProbeOK
}

// ManagementScopeState 是计算连接有效管理级别的输入：申请的级别与最近一次探测结果之外，dedicated 还要求平台对该插件打开"允许专属管理"
// （DedicatedAllowed）、租户管理员已确认（Attested）且连接不指向平台自带的 Sub2API（Bundled，只有控制面知道部署配置）。
type ManagementScopeState struct {
	Scope, Result              string
	DedicatedAllowed, Attested bool
	Bundled                    bool
}

// Effective 是连接当前具备的管理级别：self / dedicated 或空（只有 inference）。dedicated 的隔离条件不满足时为空——全局凭据不能降级当作
// self 使用。
func (s ManagementScopeState) Effective() string {
	c := ConfirmedManagementScope(s.Scope, s.Result)
	if c == GatewayManagementScopeDedicated && (!s.DedicatedAllowed || !s.Attested || s.Bundled) {
		return ""
	}
	return c
}

var hostKeyRE = regexp.MustCompile(`^([A-Za-z][A-Za-z0-9+.-]*)://(?:[^@/?#]*@)?(\[[^\]]*\]|[^:/?#]*)(?::([0-9]*))?`)

// BackendHostKey 归一后端地址的主机（跨租户唯一性检查的比较键）：`主机:端口`，主机小写、去掉末尾的点，没有端口时按协议取 443 / 80；
// 不是 `协议://主机` 形式或主机为空时返回空串。与迁移中的 SQL 函数 og_backend_host_key 逐字相同（生成列 inference_host_key /
// management_host_key 用它），集成测试比对两者。DNS 别名、不同端口或 IP 与域名并存时得到不同的键：唯一性检查是尽力而为。
func BackendHostKey(raw string) string {
	m := hostKeyRE.FindStringSubmatch(raw)
	if m == nil {
		return ""
	}
	host := strings.ToLower(strings.TrimRight(m[2], "."))
	if host == "" {
		return ""
	}
	port := m[3]
	if port == "" {
		port = "80"
		if strings.EqualFold(m[1], "https") {
			port = "443"
		}
	}
	return host + ":" + port
}

// BackendIdentityKey 是后端报告的对外地址（New API server_address、Sub2API api_base_url）的比较键：同 BackendHostKey，但回环地址、
// localhost 与未设置的默认值不能标识后端，返回空串。
func BackendIdentityKey(address string) string {
	key := BackendHostKey(address)
	if key == "" {
		return ""
	}
	host := key[:strings.LastIndex(key, ":")]
	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return ""
	}
	if ip := net.ParseIP(host); ip != nil && (ip.IsLoopback() || ip.IsUnspecified()) {
		return ""
	}
	return key
}

// ManagementProbeResult 是一次成功读取到后端身份后的探测结果：特权用户（管理员 / root）的凭据为 privileged_credential；身份的 ID
// 或用户名与 external_scope_ref 逐字相同为 ok；否则为 identity_mismatch。
func ManagementProbeResult(id, name string, privileged bool, scopeRef string) string {
	switch {
	case privileged:
		return GatewayManagementProbePrivileged
	case scopeRef != "" && (scopeRef == id || (name != "" && scopeRef == name)):
		return GatewayManagementProbeOK
	}
	return GatewayManagementProbeIdentityMismatch
}

var probeClassRE = regexp.MustCompile(`^[a-z_]{1,64}$`)

// ManagementProbeFailure 是没有读到后端身份的探测结果：Gateway 给出的失败分类原样保存（management_forbidden、upstream_unreachable…），
// 空或不合法的分类为 internal。
func ManagementProbeFailure(class string) string {
	if class == "" || class == GatewayManagementProbeOK || !probeClassRE.MatchString(class) {
		return GatewayTestInternal
	}
	return class
}

// ConfirmedManagementScope 是连接已确认的管理级别：申请了 self / dedicated 且最近一次探测通过时为该级别，否则为空。
func ConfirmedManagementScope(scope, result string) string {
	if (scope == GatewayManagementScopeSelf || scope == GatewayManagementScopeDedicated) && result == GatewayManagementProbeOK {
		return scope
	}
	return ""
}

// MaxExternalUsageDays 是一次后端用量读取最多覆盖的天数（Sub2API 的每日用量最多回溯 90 天）。
const MaxExternalUsageDays = 90

// 按请求对账的筛选（external-usage 的 request_id / token_name）的长度上限。
const (
	// MaxExternalRequestIDLen 是外部用量查询允许携带的请求 ID 长度上限。
	MaxExternalRequestIDLen = 128
	// MaxExternalTokenNameLen 是外部用量查询允许携带的令牌名称长度上限。
	MaxExternalTokenNameLen = 128
)

// ValidExternalUsageFilter 判定按请求对账的筛选：可打印 ASCII（request_id 不含空格）或可打印文本（token_name），不超过上限；空串表示
// 不筛选。
func ValidExternalUsageFilter(requestID, tokenName string) bool {
	if len(requestID) > MaxExternalRequestIDLen || len(tokenName) > MaxExternalTokenNameLen || !utf8.ValidString(tokenName) {
		return false
	}
	for _, r := range requestID {
		if r < 0x21 || r > 0x7e {
			return false
		}
	}
	for _, r := range tokenName {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// ConnectionCapabilityInput 是计算连接有效能力的输入（plan §6.1.1：有效 = manifest 声明 ∩ 锁定版本已验证 ∩ 租户启用 ∩ 连接具备的
// 级别）。
type ConnectionCapabilityInput struct {
	// External 为 true 时是外部连接（管理能力只对外部连接有意义）。
	External bool
	// Active 为 false 表示连接已停用。
	Active bool
	// Supported 是 manifest 的 capabilities（已实现），Declared 是 capabilities ∪ optional_capabilities。
	Supported, Declared []string
	// Verified 是兼容性记录的已验证能力。
	Verified []string
	// Tiers 是 manifest 的 capability_tiers（管理能力 → 级别）。
	Tiers map[string]string
	// AvailableTiers 是连接具备的级别（ExternalAvailableTiers）。
	AvailableTiers []string
	// HasManagementCredential 表示连接配置了管理凭据（tier_unavailable 时决定失败分类）。
	HasManagementCredential bool
	// NeedsGrant 是另需凭据权限的能力（CapabilityGrantRequired），Grants 是级别探测确认的权限（management_grants）。
	NeedsGrant []string
	Grants     []string
	// Plugin 是插件对租户的状态。
	Plugin GatewayPluginState
}

// ConnectionCapability 是一项能力对一个连接的有效状态。
type ConnectionCapability struct {
	Name string
	// Tier 是能力需要的级别；数据通道能力为 inference，插件不提供的管理能力为空。
	Tier   string
	Status string
	// Reason 在 unsupported 时给出（not_offered / not_verified / tier_unavailable / 插件不可用的原因 / connection_disabled）。
	Reason string
}

// EffectiveConnectionCapabilities 计算连接的有效能力：先列 manifest 声明的数据通道能力，再按词表 management 的顺序列出全部管理能力
// （插件不提供的也列出，原因 not_offered，不以缺项表示不支持）。原因的优先级：not_offered > not_verified（未实现或锁定版本上未验收）
// > tier_unavailable > credential_scope_missing（另需的凭据权限没有确认）> 插件对租户不可用 > connection_disabled。
func EffectiveConnectionCapabilities(in ConnectionCapabilityInput, dataPlane, management []string) []ConnectionCapability {
	available, pluginReason := in.Plugin.Available()
	out := make([]ConnectionCapability, 0, len(dataPlane)+len(management))
	// tiered is false for the data plane: it runs on the inference credential, whatever the connection's management
	// tier (a native connection has none)
	item := func(name, tier string, offered, tiered bool) ConnectionCapability {
		c := ConnectionCapability{Name: name, Tier: tier, Status: GatewayCapabilityUnsupported}
		switch {
		case !offered || !slices.Contains(in.Declared, name):
			c.Reason = GatewayCapabilityReasonNotOffered
		case !slices.Contains(in.Supported, name) || !slices.Contains(in.Verified, name):
			c.Reason = GatewayPluginReasonNotVerified
		case tiered && !slices.Contains(in.AvailableTiers, tier):
			c.Reason = GatewayCapabilityReasonTierUnavailable
		case slices.Contains(in.NeedsGrant, name) && !slices.Contains(in.Grants, name):
			c.Reason = GatewayCapabilityReasonCredentialScopeMissing
		case !available:
			c.Reason = pluginReason
		case !in.Active:
			c.Reason = GatewayCapabilityReasonConnectionDisabled
		default:
			c.Status = GatewayCapabilitySupported
		}
		return c
	}
	for _, name := range dataPlane {
		if slices.Contains(in.Declared, name) {
			out = append(out, item(name, GatewayTierInference, true, false))
		}
	}
	for _, name := range management {
		tier, offered := in.Tiers[name]
		offered = offered && in.External
		if !offered {
			tier = ""
		}
		out = append(out, item(name, tier, offered, true))
	}
	return out
}

// ExternalAvailableTiers 是连接具备的管理级别：外部连接总有推理凭据（inference）；连接当前具备的管理级别（ManagementScopeState.Effective）
// 另加该级别——dedicated 包含 self（全局凭据能读一个用户能读的一切）。自有内核没有外部管理级别。
func ExternalAvailableTiers(external bool, effective string) []string {
	if !external {
		return nil
	}
	tiers := []string{GatewayTierInference}
	switch effective {
	case GatewayManagementScopeSelf:
		tiers = append(tiers, GatewayTierSelf)
	case GatewayManagementScopeDedicated:
		tiers = append(tiers, GatewayTierSelf, GatewayTierDedicated)
	}
	return tiers
}

// UnavailableCapabilityClass 是能力不可用时管理读取返回的失败分类（不调用 Gateway）：插件不提供或未实现为 unsupported；级别不具备时，
// 没有管理凭据为 management_not_configured，否则为 isolation_required；插件对租户不可用或连接停用为 disabled。
func UnavailableCapabilityClass(c ConnectionCapability, hasManagementCredential bool) string {
	switch c.Reason {
	case GatewayCapabilityReasonNotOffered, GatewayPluginReasonNotVerified:
		return GatewayTestUnsupported
	case GatewayCapabilityReasonTierUnavailable:
		if !hasManagementCredential {
			return GatewayManagementNotConfigured
		}
		return GatewayIsolationRequired
	case GatewayCapabilityReasonCredentialScopeMissing:
		return GatewayManagementForbidden
	}
	return GatewayTestDisabled
}

// ExternalUsageRange 校验并补全后端用量读取的日期范围（UTC 日期，含两端）：没有给出时为截至今天的近 30 天；结束不能早于开始、不能
// 晚于今天，开始不能早于今天之前 MaxExternalUsageDays-1 天。返回的错误是带字段的 *GatewayFieldError。
func ExternalUsageRange(from, to *time.Time, now time.Time) (time.Time, time.Time, error) {
	day := func(t time.Time) time.Time { return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC) }
	today := day(now.UTC())
	end := today
	if to != nil {
		end = day(*to)
	}
	start := end.AddDate(0, 0, -29)
	if from != nil {
		start = day(*from)
	}
	oldest := today.AddDate(0, 0, -(MaxExternalUsageDays - 1))
	switch {
	case end.After(today):
		return time.Time{}, time.Time{}, gatewayErr("to", "must not be after today")
	case end.Before(oldest):
		return time.Time{}, time.Time{}, gatewayErr("to", "must be within the last 90 days")
	case start.After(end):
		return time.Time{}, time.Time{}, gatewayErr("from", "must not be after to")
	case start.Before(oldest):
		if from == nil {
			start = oldest
			break
		}
		return time.Time{}, time.Time{}, gatewayErr("from", "must be within the last 90 days")
	}
	return start, end, nil
}
