// Package policy 实现租户级声明式模型网关策略规则的纯内存有界评估器（D-127）。
//
// 安全与性能红线（D-076 / D-122 / D-127）：
//   - 纯内存、零 I/O、零网络调用、零工具执行、零正则表达式（免疫 ReDoS）；
//   - 规则按 (priority ASC, id ASC) 确定性顺序单趟 O(N) 评估，不记录或持久化提示词与正文；
//   - 结构特征条件（has_tools / has_images / min_message_chars / max_message_chars）仅在
//     Input.ContentAvailable=true（租户开启 model_gateway_content_routing 或干跑模拟器显式提供）时参与匹配；
//   - PreferProviders 严格保持 route.RoomySplit 上下文窗口分区，绝不把明确过小的候选提回首位。
package policy

import (
	"bytes"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway/route"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

// Input 是一次模型网关策略评估的纯内存输入（仅元数据与可选瞬态结构信号，不含提示词明文）。
type Input struct {
	CallerKind       string
	ProjectID        string
	RouteGroupID     string
	ModelSlug        string
	Protocol         string
	Stream           bool
	RequestBytes     int64
	NowUTC           time.Time
	ContentAvailable bool
	HasTools         bool
	HasImages        bool
	MessageChars     int
}

// MatchedPolicy 描述单条命中的策略规则及其模式与动作枚举。
type MatchedPolicy struct {
	PolicyID string
	Name     string
	Priority int
	Mode     string
	Actions  domain.ModelGatewayPolicyActions
}

// Result 是策略评估的确定性合并结果。
type Result struct {
	Matched                []MatchedPolicy
	SkippedContentPolicies int
	Denied                 bool
	DeniedByPolicyID       string
	DeniedByPolicyName     string
	CapMaxTokens           *int
	SetReasoningEffort     string
	PreferProviderIDs      []string
	RequirePIIRedaction    bool
}

// AnyNeedsContent 报告规则集合中是否存在已启用且依赖请求体结构特征的策略。
func AnyNeedsContent(policies []domain.ModelGatewayPolicy) bool {
	for _, p := range policies {
		if p.Enabled && p.Conditions.RequiresContentInspection() {
			return true
		}
	}
	return false
}

// Evaluate 按 (priority ASC, id ASC) 评估已启用策略并返回合并后的生效动作。
//
// 合并语义（全部针对 mode=enforce 的命中规则；mode=audit_only 仅记录在 Matched 中，不修改生效动作）：
//   - deny：按优先级命中即中止后续 enforce 动作合并；
//   - cap_max_tokens：取全部命中规则中的最小上限（更严格的护栏胜出）；
//   - set_reasoning_effort：首条设置该动作的高优先级规则胜出；
//   - prefer_provider_ids：首条设置该动作的高优先级规则胜出；
//   - require_pii_redaction：任一命中规则要求即开启（逻辑或）。
func Evaluate(policies []domain.ModelGatewayPolicy, in Input) Result {
	if len(policies) == 0 {
		return Result{}
	}
	ordered := make([]domain.ModelGatewayPolicy, 0, len(policies))
	for _, p := range policies {
		if p.Enabled {
			ordered = append(ordered, p)
		}
	}
	if len(ordered) == 0 {
		return Result{}
	}
	slices.SortFunc(ordered, func(a, b domain.ModelGatewayPolicy) int {
		if a.Priority != b.Priority {
			return a.Priority - b.Priority
		}
		return strings.Compare(a.ID, b.ID)
	})

	now := in.NowUTC
	if now.IsZero() {
		now = time.Now().UTC()
	}

	var res Result
	enforceStopped := false
	for _, p := range ordered {
		if p.Conditions.RequiresContentInspection() && !in.ContentAvailable {
			res.SkippedContentPolicies++
			continue
		}
		if !matches(p.Conditions, in, now) {
			continue
		}
		res.Matched = append(res.Matched, MatchedPolicy{
			PolicyID: p.ID,
			Name:     p.Name,
			Priority: p.Priority,
			Mode:     p.Mode,
			Actions:  p.Actions,
		})
		if p.Mode != domain.PolicyModeEnforce || enforceStopped {
			continue
		}
		if p.Actions.Deny {
			res.Denied = true
			res.DeniedByPolicyID = p.ID
			res.DeniedByPolicyName = p.Name
			// 拒绝立即短接生效结果，清除先前累加的非拒绝改写，使结果语义清晰唯一。
			res.CapMaxTokens = nil
			res.SetReasoningEffort = ""
			res.PreferProviderIDs = nil
			res.RequirePIIRedaction = false
			enforceStopped = true
			continue
		}
		if p.Actions.CapMaxTokens != nil {
			capVal := *p.Actions.CapMaxTokens
			if res.CapMaxTokens == nil || capVal < *res.CapMaxTokens {
				v := capVal
				res.CapMaxTokens = &v
			}
		}
		if res.SetReasoningEffort == "" && p.Actions.SetReasoningEffort != "" {
			res.SetReasoningEffort = p.Actions.SetReasoningEffort
		}
		if len(res.PreferProviderIDs) == 0 && len(p.Actions.PreferProviderIDs) > 0 {
			res.PreferProviderIDs = slices.Clone(p.Actions.PreferProviderIDs)
		}
		if p.Actions.RequirePIIRedaction {
			res.RequirePIIRedaction = true
		}
	}
	return res
}

func matches(c domain.ModelGatewayPolicyConditions, in Input, now time.Time) bool {
	if len(c.CallerKinds) > 0 && !slices.Contains(c.CallerKinds, in.CallerKind) {
		return false
	}
	if len(c.ProjectIDs) > 0 && !slices.Contains(c.ProjectIDs, in.ProjectID) {
		return false
	}
	if len(c.RouteGroupIDs) > 0 && !slices.Contains(c.RouteGroupIDs, in.RouteGroupID) {
		return false
	}
	if len(c.ModelSlugs) > 0 {
		ok := false
		for _, pat := range c.ModelSlugs {
			if domain.MatchPolicyModelPattern(pat, in.ModelSlug) {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	if len(c.Protocols) > 0 && !slices.Contains(c.Protocols, in.Protocol) {
		return false
	}
	if c.Stream != nil && *c.Stream != in.Stream {
		return false
	}
	if c.RequestBytesGT != nil && in.RequestBytes <= *c.RequestBytesGT {
		return false
	}
	if c.TimeWindowUTC != nil && !c.TimeWindowUTC.ContainsUTC(now) {
		return false
	}
	if c.HasTools != nil && *c.HasTools != in.HasTools {
		return false
	}
	if c.HasImages != nil && *c.HasImages != in.HasImages {
		return false
	}
	if c.MinMessageChars != nil && in.MessageChars < *c.MinMessageChars {
		return false
	}
	if c.MaxMessageChars != nil && in.MessageChars > *c.MaxMessageChars {
		return false
	}
	return true
}

// CapMaxTokens 在纯内存中将请求体的输出 Token 上限封顶为 capTokens（不读取或修改消息正文）。
// 若请求已设置且不超过上限则原样返回 (body, false)；若省略或超过上限则返回改写后的新切片 (out, true)。
func CapMaxTokens(proto wire.Protocol, body []byte, capTokens int) ([]byte, bool) {
	if capTokens <= 0 || len(body) == 0 {
		return body, false
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(body, &obj); err != nil || obj == nil {
		return body, false
	}
	capRaw := json.RawMessage(strconv.Itoa(capTokens))
	changed := false

	capField := func(key string) bool {
		raw, exists := obj[key]
		if !exists {
			return false
		}
		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
			obj[key] = capRaw
			changed = true
			return true
		}
		var current int64
		if err := json.Unmarshal(trimmed, &current); err == nil {
			if current <= 0 || current > int64(capTokens) {
				obj[key] = capRaw
				changed = true
			}
			return true
		}
		return false
	}

	switch proto {
	case wire.Responses:
		if !capField("max_output_tokens") {
			obj["max_output_tokens"] = capRaw
			changed = true
		}
	case wire.Anthropic:
		if !capField("max_tokens") {
			obj["max_tokens"] = capRaw
			changed = true
		}
	default: // wire.Chat
		hasCompletion := capField("max_completion_tokens")
		hasLegacy := capField("max_tokens")
		if !hasCompletion && !hasLegacy {
			obj["max_tokens"] = capRaw
			changed = true
		}
	}

	if !changed {
		return body, false
	}
	out, err := json.Marshal(obj)
	if err != nil {
		return body, false
	}
	return out, true
}

// PreferProviders 按 preferredProviderIDs 声明的优先顺序重排候选列表，同时严格保留 route.RoomySplit 上下文窗口分区，
// 确保已知上下文窗口不足的候选绝不会被提回首位（D-124 / D-127）。
func PreferProviders(cands []route.Candidate, preferredProviderIDs []string, reqTokens int64) []route.Candidate {
	if len(cands) <= 1 || len(preferredProviderIDs) == 0 {
		return cands
	}
	fits, tooSmall := route.RoomySplit(cands, reqTokens)
	reordered := reorderByProviders(fits, preferredProviderIDs)
	if len(tooSmall) == 0 {
		return reordered
	}
	out := make([]route.Candidate, 0, len(cands))
	out = append(out, reordered...)
	out = append(out, tooSmall...)
	return out
}

func reorderByProviders(cands []route.Candidate, preferredProviderIDs []string) []route.Candidate {
	if len(cands) <= 1 {
		return cands
	}
	rank := make(map[string]int, len(preferredProviderIDs))
	for i, id := range preferredProviderIDs {
		if _, exists := rank[id]; !exists {
			rank[id] = i
		}
	}
	matched := false
	for _, c := range cands {
		if _, ok := rank[c.ProviderID]; ok {
			matched = true
			break
		}
	}
	if !matched {
		return cands
	}
	out := slices.Clone(cands)
	unranked := len(preferredProviderIDs)
	slices.SortStableFunc(out, func(a, b route.Candidate) int {
		ra, okA := rank[a.ProviderID]
		if !okA {
			ra = unranked
		}
		rb, okB := rank[b.ProviderID]
		if !okB {
			rb = unranked
		}
		return ra - rb
	})
	return out
}
