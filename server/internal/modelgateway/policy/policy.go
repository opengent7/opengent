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
	"errors"
	"io"
	"math"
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
	// Matched 记录全部命中条件的策略（含 audit_only 以及被更高优先级 deny 短路或覆盖的 enforce 规则），供干跑模拟器展示。
	Matched []MatchedPolicy
	// Enforced 仅记录实际生效的 enforce 策略及其真正贡献的动作（被 deny 清除或短路的规则不计入），供 Prometheus 指标与日志使用。
	Enforced               []MatchedPolicy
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

// AnyNeedsContentFor 报告在当前请求的静态范围（调用方、项目、路由组、模型 slug、协议）下，是否存在已启用且依赖请求体结构特征的策略。
func AnyNeedsContentFor(policies []domain.ModelGatewayPolicy, callerKind, projectID, routeGroupID, modelSlug, protocol string) bool {
	for _, p := range policies {
		if p.Enabled && p.Conditions.RequiresContentInspection() && matchesStaticScope(p.Conditions, callerKind, projectID, routeGroupID, modelSlug, protocol) {
			return true
		}
	}
	return false
}

// AnyEnforcedNeedsContent 报告规则集合中是否存在已启用、处于 enforce 模式且依赖请求体结构特征的策略。
func AnyEnforcedNeedsContent(policies []domain.ModelGatewayPolicy) bool {
	for _, p := range policies {
		if p.Enabled && p.Mode == domain.PolicyModeEnforce && p.Conditions.RequiresContentInspection() {
			return true
		}
	}
	return false
}

// AnyEnforcedNeedsContentFor 报告在当前请求的静态范围下，是否存在已启用、处于 enforce 模式且依赖请求体结构特征的策略。
// 按静态范围精确收敛，确保仅针对 Anthropic/Chat 或其他项目的 enforce 内容策略不会误伤无关的 D-085 Responses continuation。
func AnyEnforcedNeedsContentFor(policies []domain.ModelGatewayPolicy, callerKind, projectID, routeGroupID, modelSlug, protocol string) bool {
	for _, p := range policies {
		if p.Enabled && p.Mode == domain.PolicyModeEnforce && p.Conditions.RequiresContentInspection() &&
			matchesStaticScope(p.Conditions, callerKind, projectID, routeGroupID, modelSlug, protocol) {
			return true
		}
	}
	return false
}

func matchesStaticScope(c domain.ModelGatewayPolicyConditions, callerKind, projectID, routeGroupID, modelSlug, protocol string) bool {
	if len(c.CallerKinds) > 0 && !slices.Contains(c.CallerKinds, callerKind) {
		return false
	}
	if len(c.ProjectIDs) > 0 && !slices.Contains(c.ProjectIDs, projectID) {
		return false
	}
	if len(c.RouteGroupIDs) > 0 && !slices.Contains(c.RouteGroupIDs, routeGroupID) {
		return false
	}
	if len(c.ModelSlugs) > 0 {
		ok := false
		for _, pat := range c.ModelSlugs {
			if domain.MatchPolicyModelPattern(pat, modelSlug) {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	if len(c.Protocols) > 0 && !slices.Contains(c.Protocols, protocol) {
		return false
	}
	return true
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
	capWinnerIdx := -1
	for _, p := range ordered {
		if p.Conditions.RequiresContentInspection() && !in.ContentAvailable {
			res.SkippedContentPolicies++
			continue
		}
		if !matches(p.Conditions, in, now) {
			continue
		}
		mp := MatchedPolicy{
			PolicyID: p.ID,
			Name:     p.Name,
			Priority: p.Priority,
			Mode:     p.Mode,
			Actions:  p.Actions,
		}
		res.Matched = append(res.Matched, mp)
		if p.Mode != domain.PolicyModeEnforce || enforceStopped {
			continue
		}
		if p.Actions.Deny {
			res.Denied = true
			res.DeniedByPolicyID = p.ID
			res.DeniedByPolicyName = p.Name
			// 拒绝立即短接生效结果，清除先前累加的非拒绝改写与生效记录，使结果、指标与日志语义清晰唯一。
			res.CapMaxTokens = nil
			res.SetReasoningEffort = ""
			res.PreferProviderIDs = nil
			res.RequirePIIRedaction = false
			res.Enforced = []MatchedPolicy{mp}
			capWinnerIdx = -1
			enforceStopped = true
			continue
		}
		var applied domain.ModelGatewayPolicyActions
		updatedCap := false
		if p.Actions.CapMaxTokens != nil {
			capVal := *p.Actions.CapMaxTokens
			if res.CapMaxTokens == nil || capVal < *res.CapMaxTokens {
				v := capVal
				res.CapMaxTokens = &v
				applied.CapMaxTokens = &v
				updatedCap = true
			}
		}
		if res.SetReasoningEffort == "" && p.Actions.SetReasoningEffort != "" {
			res.SetReasoningEffort = p.Actions.SetReasoningEffort
			applied.SetReasoningEffort = p.Actions.SetReasoningEffort
		}
		if len(res.PreferProviderIDs) == 0 && len(p.Actions.PreferProviderIDs) > 0 {
			res.PreferProviderIDs = slices.Clone(p.Actions.PreferProviderIDs)
			applied.PreferProviderIDs = slices.Clone(p.Actions.PreferProviderIDs)
		}
		if !res.RequirePIIRedaction && p.Actions.RequirePIIRedaction {
			res.RequirePIIRedaction = true
			applied.RequirePIIRedaction = true
		}
		if updatedCap && capWinnerIdx >= 0 {
			res.Enforced[capWinnerIdx].Actions.CapMaxTokens = nil
			if len(res.Enforced[capWinnerIdx].Actions.ActionNames()) == 0 {
				res.Enforced = slices.Delete(res.Enforced, capWinnerIdx, capWinnerIdx+1)
			}
			capWinnerIdx = -1
		}
		if len(applied.ActionNames()) > 0 {
			res.Enforced = append(res.Enforced, MatchedPolicy{
				PolicyID: p.ID,
				Name:     p.Name,
				Priority: p.Priority,
				Mode:     p.Mode,
				Actions:  applied,
			})
			if updatedCap {
				capWinnerIdx = len(res.Enforced) - 1
			}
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

type tokenFieldState int

const (
	fieldAbsent tokenFieldState = iota
	fieldNull
	fieldNonNumber
	fieldWithinCap
	fieldNonPositive
	fieldExceedsCap
)

// classifyTokenField 以严格单趟 O(len(raw))、零大数分配的方式校验 RFC 8259 JSON 数值并与正整数 capTokens 比较：
//   - 完整支持任意长度整数、小数与科学计数法（如 100000000000000000000000e-19 = 10000、0.0000000000000000001e20 = 10），
//     免疫 big.Rat O(n^2) CPU 放大与小数零位溢出；
//   - 非数字类型（字符串、布尔、对象、数组、非法数字字面量）返回 fieldNonNumber，调用方原样保留。
func classifyTokenField(raw []byte, capTokens int) tokenFieldState {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return fieldNull
	}
	n := len(trimmed)
	i := 0
	neg := false
	if trimmed[i] == '-' {
		neg = true
		i++
		if i >= n {
			return fieldNonNumber
		}
	}

	// RFC 8259 integer part: "0" or [1-9][0-9]*
	intStart := i
	switch {
	case trimmed[i] == '0':
		i++
		if i < n && trimmed[i] >= '0' && trimmed[i] <= '9' {
			return fieldNonNumber // leading zero invalid in RFC 8259
		}
	case trimmed[i] >= '1' && trimmed[i] <= '9':
		for i < n && trimmed[i] >= '0' && trimmed[i] <= '9' {
			i++
		}
	default:
		return fieldNonNumber
	}
	intEnd := i

	// Optional fraction part: "." [0-9]+
	fracStart, fracEnd := i, i
	if i < n && trimmed[i] == '.' {
		i++
		fracStart = i
		for i < n && trimmed[i] >= '0' && trimmed[i] <= '9' {
			i++
		}
		if i == fracStart {
			return fieldNonNumber
		}
		fracEnd = i
	}

	// Optional exponent part: ("e"|"E") ("+"|"-")? [0-9]+
	var exp int64
	if i < n && (trimmed[i] == 'e' || trimmed[i] == 'E') {
		i++
		expNeg := false
		if i < n && (trimmed[i] == '+' || trimmed[i] == '-') {
			expNeg = trimmed[i] == '-'
			i++
		}
		expStart := i
		const maxAbsExp int64 = math.MaxInt64 / 4
		for i < n && trimmed[i] >= '0' && trimmed[i] <= '9' {
			if exp < maxAbsExp {
				exp = exp*10 + int64(trimmed[i]-'0')
			}
			i++
		}
		if i == expStart {
			return fieldNonNumber
		}
		if expNeg {
			exp = -exp
		}
	}
	if i != n {
		return fieldNonNumber
	}

	// Extract up to 20 significant digits and base-10 exponent of the leading non-zero digit.
	var sigBuf [20]byte
	sigLen := 0
	foundNonZero := false
	hasMoreNonZero := false
	var sigExp int64

	intLen := int64(intEnd - intStart)
	for pos := intStart; pos < intEnd; pos++ {
		d := trimmed[pos]
		if !foundNonZero {
			if d == '0' {
				continue
			}
			foundNonZero = true
			sigExp = intLen - 1 - int64(pos-intStart)
		}
		if sigLen < len(sigBuf) {
			sigBuf[sigLen] = d
			sigLen++
		} else if d != '0' {
			hasMoreNonZero = true
		}
	}
	for pos := fracStart; pos < fracEnd; pos++ {
		d := trimmed[pos]
		if !foundNonZero {
			if d == '0' {
				continue
			}
			foundNonZero = true
			sigExp = -int64(pos - fracStart + 1)
		}
		if sigLen < len(sigBuf) {
			sigBuf[sigLen] = d
			sigLen++
		} else if d != '0' {
			hasMoreNonZero = true
		}
	}

	if !foundNonZero || neg {
		return fieldNonPositive
	}

	// Compute effective exponent = sigExp + exp safely without int64 overflow.
	effExp := saturatingAddInt64(sigExp, exp)
	capStr := strconv.Itoa(capTokens)
	capExp := int64(len(capStr) - 1)
	if effExp < capExp {
		return fieldWithinCap
	}
	if effExp > capExp {
		return fieldExceedsCap
	}
	for k := range len(capStr) {
		dg := byte('0')
		if k < sigLen {
			dg = sigBuf[k]
		}
		if dg < capStr[k] {
			return fieldWithinCap
		}
		if dg > capStr[k] {
			return fieldExceedsCap
		}
	}
	for k := len(capStr); k < sigLen; k++ {
		if sigBuf[k] != '0' {
			return fieldExceedsCap
		}
	}
	if hasMoreNonZero {
		return fieldExceedsCap
	}
	return fieldWithinCap
}

func saturatingAddInt64(a, b int64) int64 {
	if b > 0 && a > math.MaxInt64-b {
		return math.MaxInt64
	}
	if b < 0 && a < math.MinInt64-b {
		return math.MinInt64
	}
	return a + b
}

type rawKeyVal struct {
	key string
	val json.RawMessage
}

func decodeTopLevelEntries(body []byte) (map[string]json.RawMessage, []rawKeyVal, bool) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	tok, err := dec.Token()
	if err != nil {
		return nil, nil, false
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return nil, nil, false
	}
	obj := map[string]json.RawMessage{}
	var entries []rawKeyVal
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return nil, nil, false
		}
		key, ok := keyTok.(string)
		if !ok {
			return nil, nil, false
		}
		var val json.RawMessage
		if err := dec.Decode(&val); err != nil {
			return nil, nil, false
		}
		obj[key] = val
		entries = append(entries, rawKeyVal{key: key, val: val})
	}
	endTok, err := dec.Token()
	if err != nil {
		return nil, nil, false
	}
	if delim, ok := endTok.(json.Delim); !ok || delim != '}' {
		return nil, nil, false
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, nil, false
	}
	return obj, entries, true
}

func stateForFoldedField(entries []rawKeyVal, target string, capTokens int) (state tokenFieldState, hasAlias bool) {
	state = fieldAbsent
	for _, e := range entries {
		if !strings.EqualFold(e.key, target) {
			continue
		}
		if e.key != target {
			hasAlias = true
		}
		st := classifyTokenField(e.val, capTokens)
		// Escalate priority: ExceedsCap > NonPositive > NonNumber > WithinCap > Null > Absent.
		if tokenStateRank(st) > tokenStateRank(state) {
			state = st
		}
	}
	return state, hasAlias
}

func tokenStateRank(s tokenFieldState) int {
	switch s {
	case fieldExceedsCap:
		return 5
	case fieldNonPositive:
		return 4
	case fieldNonNumber:
		return 3
	case fieldWithinCap:
		return 2
	case fieldNull:
		return 1
	default:
		return 0
	}
}

func deleteFoldedKeys(obj map[string]json.RawMessage, target string) {
	for k := range obj {
		if strings.EqualFold(k, target) {
			delete(obj, k)
		}
	}
}

// CapMaxTokens 在纯内存中将请求体的输出 Token 上限封顶为 capTokens（不读取或修改消息正文，且不转义 HTML 字符）。
//   - 若请求已设置合法数值且不超过上限（含 100.0 / 1e2 等形式），原样返回 (body, false)，绝不抬高客户端上限；
//   - 识别全部 strings.EqualFold 大小写/Unicode 折叠别名与重复键，改写时删除别名并写入规范小写键，防止跨协议解析绕过；
//   - 若为非数字非法类型，原样返回以避免静默掩盖畸形输入；
//   - wire.Chat 保留显式 null 的兄弟字段，绝不把 max_tokens:null 与 max_completion_tokens 同时置为非空；
//   - wire.Anthropic 在封顶 max_tokens 时联动校验 thinking.budget_tokens（确保 budget_tokens < max_tokens 且 >= 1024，否则移除 thinking）。
func CapMaxTokens(proto wire.Protocol, body []byte, capTokens int) ([]byte, bool) {
	if capTokens <= 0 || len(body) == 0 {
		return body, false
	}
	obj, entries, ok := decodeTopLevelEntries(body)
	if !ok {
		return body, false
	}
	capRaw := json.RawMessage(strconv.Itoa(capTokens))
	changed := false

	setCanonical := func(target string) {
		deleteFoldedKeys(obj, target)
		obj[target] = capRaw
		changed = true
	}

	switch proto {
	case wire.Responses:
		st, _ := stateForFoldedField(entries, "max_output_tokens", capTokens)
		switch st {
		case fieldAbsent, fieldNull, fieldNonPositive, fieldExceedsCap:
			setCanonical("max_output_tokens")
		}
	case wire.Anthropic:
		st, _ := stateForFoldedField(entries, "max_tokens", capTokens)
		switch st {
		case fieldAbsent, fieldNull, fieldNonPositive, fieldExceedsCap:
			setCanonical("max_tokens")
		}
		if changed {
			adjustAnthropicThinking(obj, capTokens)
		}
	default: // wire.Chat
		compState, _ := stateForFoldedField(entries, "max_completion_tokens", capTokens)
		legState, _ := stateForFoldedField(entries, "max_tokens", capTokens)
		compPresent := compState != fieldAbsent && compState != fieldNull
		legPresent := legState != fieldAbsent && legState != fieldNull
		switch {
		case compPresent:
			if compState == fieldNonPositive || compState == fieldExceedsCap {
				setCanonical("max_completion_tokens")
			}
			if legPresent && (legState == fieldNonPositive || legState == fieldExceedsCap) {
				setCanonical("max_tokens")
			}
		case legPresent:
			if legState == fieldNonPositive || legState == fieldExceedsCap {
				setCanonical("max_tokens")
			}
		default:
			if compState == fieldNull && legState == fieldAbsent {
				setCanonical("max_completion_tokens")
			} else {
				setCanonical("max_tokens")
			}
		}
	}

	if !changed {
		return body, false
	}
	out := marshalNoEscape(obj)
	if out == nil {
		return body, false
	}
	return out, true
}

const anthropicMinThinkingBudget = 1024

// adjustAnthropicThinking 在 CapMaxTokens 改写 Anthropic max_tokens 后保持扩展思考约束：
// Anthropic 要求 max_tokens > thinking.budget_tokens 且 budget_tokens >= 1024。
func adjustAnthropicThinking(obj map[string]json.RawMessage, capTokens int) {
	var thinkingKeys []string
	for k := range obj {
		if strings.EqualFold(k, "thinking") {
			thinkingKeys = append(thinkingKeys, k)
		}
	}
	if len(thinkingKeys) == 0 {
		return
	}
	for _, tk := range thinkingKeys {
		thinking, tEntries, ok := decodeTopLevelEntries(obj[tk])
		if !ok {
			continue
		}
		var typ string
		for _, e := range tEntries {
			if strings.EqualFold(e.key, "type") {
				var s string
				if json.Unmarshal(e.val, &s) == nil {
					typ = s
				}
			}
		}
		btState, _ := stateForFoldedField(tEntries, "budget_tokens", capTokens-1)
		hasBudget := btState != fieldAbsent && btState != fieldNull
		if !hasBudget && !strings.EqualFold(typ, "enabled") {
			continue
		}
		if capTokens <= anthropicMinThinkingBudget {
			delete(obj, tk)
			continue
		}
		if !hasBudget {
			continue
		}
		if btState == fieldExceedsCap {
			deleteFoldedKeys(thinking, "budget_tokens")
			thinking["budget_tokens"] = json.RawMessage(strconv.Itoa(capTokens - 1))
			if encoded := marshalNoEscape(thinking); encoded != nil {
				delete(obj, tk)
				obj["thinking"] = encoded
			}
		}
	}
}

func marshalNoEscape(v any) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if enc.Encode(v) != nil {
		return nil
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
}

// PreferProviders 按 preferredProviderIDs 声明的优先顺序重排候选列表，同时严格保留两层安全分区：
//  1. route.RoomySplit 上下文窗口分区（绝不把明确过小的候选提回首位）；
//  2. 健康与冷却分区（isResting 返回 true 的 401/429/5xx 冷却候选绝不被提回健康候选之前，避免打满重试预算或穿透冷却）。
func PreferProviders(cands []route.Candidate, preferredProviderIDs []string, reqTokens int64, isResting func(route.Candidate) bool) []route.Candidate {
	if len(cands) <= 1 || len(preferredProviderIDs) == 0 {
		return cands
	}
	fits, tooSmall := route.RoomySplit(cands, reqTokens)
	var reordered []route.Candidate
	if isResting == nil {
		reordered = reorderByProviders(fits, preferredProviderIDs)
	} else {
		ready := make([]route.Candidate, 0, len(fits))
		resting := make([]route.Candidate, 0)
		for _, c := range fits {
			if isResting(c) {
				resting = append(resting, c)
			} else {
				ready = append(ready, c)
			}
		}
		reordered = make([]route.Candidate, 0, len(fits))
		reordered = append(reordered, reorderByProviders(ready, preferredProviderIDs)...)
		reordered = append(reordered, reorderByProviders(resting, preferredProviderIDs)...)
	}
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
