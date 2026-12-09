package domain

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
)

// 声明式策略红线：禁任意代码执行、禁正则（防 ReDoS）、禁外部 I/O。
const (
	PolicyModeEnforce   = "enforce"
	PolicyModeAuditOnly = "audit_only"

	MaxModelGatewayPoliciesPerTenant = 100
	// 数值越小越先匹配。
	DefaultModelGatewayPolicyPriority = 100
	MaxModelGatewayPolicyPriority     = 10000

	MaxPolicyNameLen         = 80
	MaxPolicyDescriptionLen  = 256
	MaxPolicyListItems       = 32
	MaxPolicyModelSlugLen    = 128
	MaxPolicyCapTokens       = 1_000_000
	MaxPolicyRequestBytes    = 100 << 20
	MaxPolicyMessageChars    = 10_000_000
	MaxPolicyPromptRegexes   = 8
	MaxPolicyPromptRegexLen  = 256
	MaxPolicySystemPromptLen = 8192

	PolicySystemPromptPrepend = "prepend"
	PolicySystemPromptAppend  = "append"
	PolicySystemPromptReplace = "replace"
)

var ErrInvalidModelGatewayPolicy = errors.New("invalid model gateway policy")

type PolicyFieldError struct {
	Field string
	Msg   string
}

func (e *PolicyFieldError) Error() string { return e.Field + " " + e.Msg }

func (e *PolicyFieldError) Unwrap() error { return ErrInvalidModelGatewayPolicy }

func policyErr(field, msg string) error { return &PolicyFieldError{Field: field, Msg: msg} }

// UTC 整点半开区间 [StartHour, EndHour)；StartHour > EndHour 表示跨零点。
type PolicyTimeWindowUTC struct {
	StartHour int `json:"start_hour"`
	EndHour   int `json:"end_hour"`
}

func (w PolicyTimeWindowUTC) ContainsUTC(t time.Time) bool {
	h := t.UTC().Hour()
	if w.StartHour < w.EndHour {
		return h >= w.StartHour && h < w.EndHour
	}
	return h >= w.StartHour || h < w.EndHour
}

// 跨字段 AND、数组内 OR；结构特征条件仅纯内存评估，严禁记录或落盘。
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
	PromptRegexes   []string             `json:"prompt_regexes,omitempty"`
}

// RequiresStructuredContentInspection reports whether the policy inspects structured message features
// gated by model_gateway_content_routing (tools, images, message character counts).
func (c ModelGatewayPolicyConditions) RequiresStructuredContentInspection() bool {
	return c.HasTools != nil || c.HasImages != nil || c.MinMessageChars != nil || c.MaxMessageChars != nil
}

// RequiresPromptRegexInspection reports whether the policy inspects prompt text via D-129 prompt_regexes.
func (c ModelGatewayPolicyConditions) RequiresPromptRegexInspection() bool {
	return len(c.PromptRegexes) > 0
}

func (c ModelGatewayPolicyConditions) RequiresContentInspection() bool {
	return c.RequiresStructuredContentInspection() || c.RequiresPromptRegexInspection()
}

type PolicySystemPromptAction struct {
	Mode    string `json:"mode"`
	Content string `json:"content"`
}

type ModelGatewayPolicyActions struct {
	Deny                bool                      `json:"deny,omitempty"`
	CapMaxTokens        *int                      `json:"cap_max_tokens,omitempty"`
	SetReasoningEffort  string                    `json:"set_reasoning_effort,omitempty"`
	PreferProviderIDs   []string                  `json:"prefer_provider_ids,omitempty"`
	RequirePIIRedaction bool                      `json:"require_pii_redaction,omitempty"`
	InjectSystemPrompt  *PolicySystemPromptAction `json:"inject_system_prompt,omitempty"`
}

// 仅返回固定枚举名供指标与审计使用，严禁包含用户输入。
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
	if a.InjectSystemPrompt != nil {
		out = append(out, "inject_system_prompt")
	}
	return out
}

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

type ModelGatewayPolicySpec struct {
	Name        string
	Description string
	Enabled     bool
	Priority    int
	Mode        string
	Conditions  ModelGatewayPolicyConditions
	Actions     ModelGatewayPolicyActions
}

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
	if len(in.PromptRegexes) > 0 {
		if len(in.PromptRegexes) > MaxPolicyPromptRegexes {
			return ModelGatewayPolicyConditions{}, policyErr("conditions.prompt_regexes", fmt.Sprintf("must have at most %d entries", MaxPolicyPromptRegexes))
		}
		out.PromptRegexes = make([]string, 0, len(in.PromptRegexes))
		for _, raw := range in.PromptRegexes {
			pat := strings.TrimSpace(raw)
			if pat == "" || utf8.RuneCountInString(pat) > MaxPolicyPromptRegexLen || hasControlChars(pat) {
				return ModelGatewayPolicyConditions{}, policyErr("conditions.prompt_regexes", fmt.Sprintf("must be 1-%d printable characters", MaxPolicyPromptRegexLen))
			}
			if _, err := regexp.Compile(pat); err != nil {
				return ModelGatewayPolicyConditions{}, policyErr("conditions.prompt_regexes", "contains invalid RE2 regular expression")
			}
			if !slices.Contains(out.PromptRegexes, pat) {
				out.PromptRegexes = append(out.PromptRegexes, pat)
			}
		}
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
	if in.InjectSystemPrompt != nil {
		mode := strings.ToLower(strings.TrimSpace(in.InjectSystemPrompt.Mode))
		content := strings.TrimSpace(in.InjectSystemPrompt.Content)
		switch mode {
		case PolicySystemPromptPrepend, PolicySystemPromptAppend, PolicySystemPromptReplace:
		default:
			return ModelGatewayPolicyActions{}, policyErr("actions.inject_system_prompt.mode", "must be prepend, append or replace")
		}
		if content == "" || utf8.RuneCountInString(content) > MaxPolicySystemPromptLen {
			return ModelGatewayPolicyActions{}, policyErr("actions.inject_system_prompt.content", fmt.Sprintf("must be 1-%d characters", MaxPolicySystemPromptLen))
		}
		out.InjectSystemPrompt = &PolicySystemPromptAction{Mode: mode, Content: content}
	}
	hasMutation := out.CapMaxTokens != nil || out.SetReasoningEffort != "" || len(out.PreferProviderIDs) > 0 || out.RequirePIIRedaction || out.InjectSystemPrompt != nil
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
