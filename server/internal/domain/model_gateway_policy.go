package domain

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
)

// 租户级声明式模型网关策略规则（D-127）：纯声明式静态校验模型，无任意代码执行、无正则表达式（免疫 ReDoS）、无外部 I/O。
const (
	// PolicyModeEnforce 表示命中规则后实际执行拒绝或纯内存改写动作。
	PolicyModeEnforce = "enforce"
	// PolicyModeAuditOnly 表示仅记录固定枚举元数据指标与日志，不拦截也不改写请求。
	PolicyModeAuditOnly = "audit_only"

	// MaxModelGatewayPoliciesPerTenant 是单个租户最多可创建的策略规则数量，保证派发前评估时间 O(N) 有界。
	MaxModelGatewayPoliciesPerTenant = 100
	// DefaultModelGatewayPolicyPriority 是未指定优先级时的默认优先级（数值越小越先匹配）。
	DefaultModelGatewayPolicyPriority = 100
	// MaxModelGatewayPolicyPriority 是策略优先级的上限。
	MaxModelGatewayPolicyPriority = 10000

	// MaxPolicyNameLen / MaxPolicyDescriptionLen 限制策略名称与说明的长度（按字符数）。
	MaxPolicyNameLen        = 80
	MaxPolicyDescriptionLen = 256
	// MaxPolicyListItems 是单个列表条件或目标列表（项目、路由组、模型模式、偏好连接）的元素上限。
	MaxPolicyListItems = 32
	// MaxPolicyModelSlugLen 是单个模型名或前缀模式的最大字节长度。
	MaxPolicyModelSlugLen = 128
	// MaxPolicyCapTokens 是 cap_max_tokens 动作允许设置的最大输出 Token 上限。
	MaxPolicyCapTokens = 1_000_000
	// MaxPolicyRequestBytes 是 request_bytes_gt 条件允许设置的请求体字节数阈值上限（100 MiB）。
	MaxPolicyRequestBytes = 100 << 20
	// MaxPolicyMessageChars 是 min_message_chars / max_message_chars 条件允许设置的字符数阈值上限。
	MaxPolicyMessageChars = 10_000_000
)

// ErrInvalidModelGatewayPolicy 表示策略规则未通过静态校验。
var ErrInvalidModelGatewayPolicy = errors.New("invalid model gateway policy")

// PolicyFieldError 带出未通过校验的具体字段名与原因。
type PolicyFieldError struct {
	Field string
	Msg   string
}

// Error 返回字段名与原因。
func (e *PolicyFieldError) Error() string { return e.Field + " " + e.Msg }

// Unwrap 使 errors.Is(err, ErrInvalidModelGatewayPolicy) 成立。
func (e *PolicyFieldError) Unwrap() error { return ErrInvalidModelGatewayPolicy }

func policyErr(field, msg string) error { return &PolicyFieldError{Field: field, Msg: msg} }

// PolicyTimeWindowUTC 是按 UTC 整点小时表示的时间窗 [StartHour, EndHour)。
// 当 StartHour > EndHour 时表示跨零点区间（例如 22..6 匹配 22:00-24:00 与 00:00-06:00）。
type PolicyTimeWindowUTC struct {
	StartHour int `json:"start_hour"`
	EndHour   int `json:"end_hour"`
}

// ContainsUTC 判断 t 的 UTC 小时是否落在该时间窗内。
func (w PolicyTimeWindowUTC) ContainsUTC(t time.Time) bool {
	h := t.UTC().Hour()
	if w.StartHour < w.EndHour {
		return h >= w.StartHour && h < w.EndHour
	}
	return h >= w.StartHour || h < w.EndHour
}

// ModelGatewayPolicyConditions 是策略规则的声明式匹配条件（跨字段取逻辑与，单数组内取逻辑或）。
// 元数据条件始终可评估；结构特征条件仅在租户开启 model_gateway_content_routing 时于纯内存中评估，从不记录或落盘（D-122 / D-127）。
type ModelGatewayPolicyConditions struct {
	CallerKinds     []string             `json:"caller_kinds,omitempty"`
	ProjectIDs      []string             `json:"project_ids,omitempty"`
	RouteGroupIDs   []string             `json:"route_group_ids,omitempty"`
	ModelSlugs      []string             `json:"model_slugs,omitempty"`
	Protocols       []string             `json:"protocols,omitempty"`
	Stream          *bool                `json:"stream,omitempty"`
	RequestBytesGT  *int64               `json:"request_bytes_gt,omitempty"`
	TimeWindowUTC   *PolicyTimeWindowUTC `json:"time_window_utc,omitempty"`
	HasTools        *bool                `json:"has_tools,omitempty"`
	HasImages       *bool                `json:"has_images,omitempty"`
	MinMessageChars *int                 `json:"min_message_chars,omitempty"`
	MaxMessageChars *int                 `json:"max_message_chars,omitempty"`
}

// RequiresContentInspection 报告条件是否依赖请求体结构特征（须租户显式开启 model_gateway_content_routing）。
func (c ModelGatewayPolicyConditions) RequiresContentInspection() bool {
	return c.HasTools != nil || c.HasImages != nil || c.MinMessageChars != nil || c.MaxMessageChars != nil
}

// ModelGatewayPolicyActions 是策略规则命中后执行的受控动作（均严格位于 Gateway D-076/D-122 边界内）。
type ModelGatewayPolicyActions struct {
	Deny                bool     `json:"deny,omitempty"`
	CapMaxTokens        *int     `json:"cap_max_tokens,omitempty"`
	SetReasoningEffort  string   `json:"set_reasoning_effort,omitempty"`
	PreferProviderIDs   []string `json:"prefer_provider_ids,omitempty"`
	RequirePIIRedaction bool     `json:"require_pii_redaction,omitempty"`
}

// ActionNames 返回动作的固定枚举名列表（供 Prometheus 指标与审计元数据使用，绝不含用户输入）。
func (a ModelGatewayPolicyActions) ActionNames() []string {
	var out []string
	if a.Deny {
		out = append(out, "deny")
	}
	if a.CapMaxTokens != nil {
		out = append(out, "cap_max_tokens")
	}
	if a.SetReasoningEffort != "" {
		out = append(out, "set_reasoning_effort")
	}
	if len(a.PreferProviderIDs) > 0 {
		out = append(out, "prefer_provider")
	}
	if a.RequirePIIRedaction {
		out = append(out, "require_pii_redaction")
	}
	return out
}

// ModelGatewayPolicy 是一条租户级模型网关声明式策略规则。
type ModelGatewayPolicy struct {
	ID          string                       `json:"id"`
	TenantID    string                       `json:"tenant_id"`
	Name        string                       `json:"name"`
	Description string                       `json:"description"`
	Enabled     bool                         `json:"enabled"`
	Priority    int                          `json:"priority"`
	Mode        string                       `json:"mode"`
	Conditions  ModelGatewayPolicyConditions `json:"conditions"`
	Actions     ModelGatewayPolicyActions    `json:"actions"`
	CreatedBy   string                       `json:"created_by,omitempty"`
	CreatedAt   time.Time                    `json:"created_at"`
	UpdatedAt   time.Time                    `json:"updated_at"`
}

// ModelGatewayPolicySpec 是创建或修改策略规则时合并后的完整规范，用于领域层静态校验与归一化。
type ModelGatewayPolicySpec struct {
	Name        string
	Description string
	Enabled     bool
	Priority    int
	Mode        string
	Conditions  ModelGatewayPolicyConditions
	Actions     ModelGatewayPolicyActions
}

// NormalizeAndValidate 校验并归一化策略规则规范（去重列表、去除首尾空白、拒绝控制字符与越界参数）。
func (s ModelGatewayPolicySpec) NormalizeAndValidate() (ModelGatewayPolicySpec, error) {
	out := s
	out.Name = strings.TrimSpace(s.Name)
	if out.Name == "" || utf8.RuneCountInString(out.Name) > MaxPolicyNameLen || hasControlChars(out.Name) {
		return ModelGatewayPolicySpec{}, policyErr("name", fmt.Sprintf("must be 1-%d printable characters", MaxPolicyNameLen))
	}
	out.Description = strings.TrimSpace(s.Description)
	if utf8.RuneCountInString(out.Description) > MaxPolicyDescriptionLen || hasControlChars(out.Description) {
		return ModelGatewayPolicySpec{}, policyErr("description", fmt.Sprintf("must be at most %d printable characters", MaxPolicyDescriptionLen))
	}
	if out.Priority < 0 || out.Priority > MaxModelGatewayPolicyPriority {
		return ModelGatewayPolicySpec{}, policyErr("priority", fmt.Sprintf("must be between 0 and %d", MaxModelGatewayPolicyPriority))
	}
	if out.Mode == "" {
		out.Mode = PolicyModeEnforce
	}
	if out.Mode != PolicyModeEnforce && out.Mode != PolicyModeAuditOnly {
		return ModelGatewayPolicySpec{}, policyErr("mode", "must be enforce or audit_only")
	}

	cond, err := normalizePolicyConditions(s.Conditions)
	if err != nil {
		return ModelGatewayPolicySpec{}, err
	}
	out.Conditions = cond

	acts, err := normalizePolicyActions(s.Actions)
	if err != nil {
		return ModelGatewayPolicySpec{}, err
	}
	out.Actions = acts
	return out, nil
}

func normalizePolicyConditions(in ModelGatewayPolicyConditions) (ModelGatewayPolicyConditions, error) {
	out := ModelGatewayPolicyConditions{
		Stream:          in.Stream,
		RequestBytesGT:  in.RequestBytesGT,
		HasTools:        in.HasTools,
		HasImages:       in.HasImages,
		MinMessageChars: in.MinMessageChars,
		MaxMessageChars: in.MaxMessageChars,
	}
	if len(in.CallerKinds) > 0 {
		if len(in.CallerKinds) > 2 {
			return ModelGatewayPolicyConditions{}, policyErr("conditions.caller_kinds", "must have at most 2 entries")
		}
		out.CallerKinds = make([]string, 0, len(in.CallerKinds))
		for _, ck := range in.CallerKinds {
			ck = strings.TrimSpace(ck)
			if ck != LLMCallerInstance && ck != LLMCallerVirtualKey {
				return ModelGatewayPolicyConditions{}, policyErr("conditions.caller_kinds", "must contain only instance or virtual_key")
			}
			if !slices.Contains(out.CallerKinds, ck) {
				out.CallerKinds = append(out.CallerKinds, ck)
			}
		}
	}
	if len(in.ProjectIDs) > 0 {
		list, err := normalizeTypedIDs("conditions.project_ids", ids.Project, in.ProjectIDs)
		if err != nil {
			return ModelGatewayPolicyConditions{}, err
		}
		out.ProjectIDs = list
	}
	if len(in.RouteGroupIDs) > 0 {
		list, err := normalizeTypedIDs("conditions.route_group_ids", ids.ModelRouteGroup, in.RouteGroupIDs)
		if err != nil {
			return ModelGatewayPolicyConditions{}, err
		}
		out.RouteGroupIDs = list
	}
	if len(in.ModelSlugs) > 0 {
		if len(in.ModelSlugs) > MaxPolicyListItems {
			return ModelGatewayPolicyConditions{}, policyErr("conditions.model_slugs", fmt.Sprintf("must have at most %d entries", MaxPolicyListItems))
		}
		out.ModelSlugs = make([]string, 0, len(in.ModelSlugs))
		for _, raw := range in.ModelSlugs {
			pat := strings.TrimSpace(raw)
			if !validPolicyModelPattern(pat) {
				return ModelGatewayPolicyConditions{}, policyErr("conditions.model_slugs", "must be non-empty ASCII model slugs or prefix* patterns (no regex)")
			}
			if !slices.Contains(out.ModelSlugs, pat) {
				out.ModelSlugs = append(out.ModelSlugs, pat)
			}
		}
	}
	if len(in.Protocols) > 0 {
		if len(in.Protocols) > 3 {
			return ModelGatewayPolicyConditions{}, policyErr("conditions.protocols", "must have at most 3 entries")
		}
		out.Protocols = make([]string, 0, len(in.Protocols))
		for _, pr := range in.Protocols {
			pr = strings.TrimSpace(pr)
			if pr != GatewayProtocolAnthropic && pr != GatewayProtocolChat && pr != GatewayProtocolResponses {
				return ModelGatewayPolicyConditions{}, policyErr("conditions.protocols", "must contain only anthropic, chat or responses")
			}
			if !slices.Contains(out.Protocols, pr) {
				out.Protocols = append(out.Protocols, pr)
			}
		}
	}
	if in.RequestBytesGT != nil {
		if *in.RequestBytesGT < 0 || *in.RequestBytesGT > MaxPolicyRequestBytes {
			return ModelGatewayPolicyConditions{}, policyErr("conditions.request_bytes_gt", fmt.Sprintf("must be between 0 and %d", MaxPolicyRequestBytes))
		}
	}
	if in.TimeWindowUTC != nil {
		w := *in.TimeWindowUTC
		if w.StartHour < 0 || w.StartHour > 23 || w.EndHour < 0 || w.EndHour > 23 || w.StartHour == w.EndHour {
			return ModelGatewayPolicyConditions{}, policyErr("conditions.time_window_utc", "start_hour and end_hour must be distinct integers in 0..23")
		}
		out.TimeWindowUTC = &w
	}
	if in.MinMessageChars != nil {
		if *in.MinMessageChars < 0 || *in.MinMessageChars > MaxPolicyMessageChars {
			return ModelGatewayPolicyConditions{}, policyErr("conditions.min_message_chars", fmt.Sprintf("must be between 0 and %d", MaxPolicyMessageChars))
		}
	}
	if in.MaxMessageChars != nil {
		if *in.MaxMessageChars < 0 || *in.MaxMessageChars > MaxPolicyMessageChars {
			return ModelGatewayPolicyConditions{}, policyErr("conditions.max_message_chars", fmt.Sprintf("must be between 0 and %d", MaxPolicyMessageChars))
		}
	}
	if in.MinMessageChars != nil && in.MaxMessageChars != nil && *in.MinMessageChars > *in.MaxMessageChars {
		return ModelGatewayPolicyConditions{}, policyErr("conditions.min_message_chars", "must not exceed max_message_chars")
	}
	return out, nil
}

func normalizePolicyActions(in ModelGatewayPolicyActions) (ModelGatewayPolicyActions, error) {
	out := ModelGatewayPolicyActions{
		Deny:                in.Deny,
		CapMaxTokens:        in.CapMaxTokens,
		SetReasoningEffort:  strings.ToLower(strings.TrimSpace(in.SetReasoningEffort)),
		RequirePIIRedaction: in.RequirePIIRedaction,
	}
	if len(in.PreferProviderIDs) > 0 {
		list, err := normalizeTypedIDs("actions.prefer_provider_ids", ids.ModelGatewayProvider, in.PreferProviderIDs)
		if err != nil {
			return ModelGatewayPolicyActions{}, err
		}
		out.PreferProviderIDs = list
	}
	if out.CapMaxTokens != nil {
		if *out.CapMaxTokens < 1 || *out.CapMaxTokens > MaxPolicyCapTokens {
			return ModelGatewayPolicyActions{}, policyErr("actions.cap_max_tokens", fmt.Sprintf("must be between 1 and %d", MaxPolicyCapTokens))
		}
	}
	if out.SetReasoningEffort != "" {
		switch out.SetReasoningEffort {
		case "none", "low", "medium", "high", "xhigh", "max":
		default:
			return ModelGatewayPolicyActions{}, policyErr("actions.set_reasoning_effort", "must be none, low, medium, high, xhigh or max")
		}
	}
	hasMutation := out.CapMaxTokens != nil || out.SetReasoningEffort != "" || len(out.PreferProviderIDs) > 0 || out.RequirePIIRedaction
	if !out.Deny && !hasMutation {
		return ModelGatewayPolicyActions{}, policyErr("actions", "must configure at least one action")
	}
	if out.Deny && hasMutation {
		return ModelGatewayPolicyActions{}, policyErr("actions.deny", "cannot be combined with non-deny actions")
	}
	return out, nil
}

func normalizeTypedIDs(field string, kind ids.Kind, raw []string) ([]string, error) {
	if len(raw) > MaxPolicyListItems {
		return nil, policyErr(field, fmt.Sprintf("must have at most %d entries", MaxPolicyListItems))
	}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		id := strings.TrimSpace(item)
		if !ids.Valid(kind, id) {
			return nil, policyErr(field, fmt.Sprintf("contains invalid %s ID", kind))
		}
		if !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out, nil
}

// validPolicyModelPattern 仅允许精确模型名或带单个尾部 '*' 的前缀模式（无正则、无内部通配符、无空白），匹配复杂度恒为 O(len)。
func validPolicyModelPattern(p string) bool {
	if p == "" || len(p) > MaxPolicyModelSlugLen || p == "*" {
		return false
	}
	prefix := p
	if strings.HasSuffix(p, "*") {
		prefix = p[:len(p)-1]
	}
	if prefix == "" || strings.Contains(prefix, "*") {
		return false
	}
	for _, r := range prefix {
		if r < 0x21 || r > 0x7e {
			return false
		}
	}
	return true
}

// MatchPolicyModelPattern 按精确名或尾部 '*' 前缀匹配模型 slug。
func MatchPolicyModelPattern(pattern, modelSlug string) bool {
	if strings.HasSuffix(pattern, "*") {
		return strings.HasPrefix(modelSlug, pattern[:len(pattern)-1])
	}
	return pattern == modelSlug
}

func hasControlChars(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}
