// 零 I/O、零正则（防 ReDoS），按 (priority ASC, id ASC) 单趟纯内存评估，绝不记录或持久化正文。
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

type MatchedPolicy struct {
	PolicyID string
	Name     string
	Priority int
	Mode     string
	Actions  domain.ModelGatewayPolicyActions
}

type Result struct {
	// 全部命中策略（含 audit_only 及被 deny 短路的规则），供模拟器展示。
	Matched []MatchedPolicy
	// 仅含实际生效的 enforce 策略与贡献动作（被 deny 清除的不计入），供指标与日志使用。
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

func AnyNeedsContent(policies []domain.ModelGatewayPolicy) bool {
	for _, p := range policies {
		if p.Enabled && p.Conditions.RequiresContentInspection() {
			return true
		}
	}
	return false
}

func AnyNeedsContentFor(policies []domain.ModelGatewayPolicy, callerKind, projectID, routeGroupID, modelSlug, protocol string) bool {
	for _, p := range policies {
		if p.Enabled && p.Conditions.RequiresContentInspection() && matchesStaticScope(p.Conditions, callerKind, projectID, routeGroupID, modelSlug, protocol) {
			return true
		}
	}
	return false
}

func AnyEnforcedNeedsContent(policies []domain.ModelGatewayPolicy) bool {
	for _, p := range policies {
		if p.Enabled && p.Mode == domain.PolicyModeEnforce && p.Conditions.RequiresContentInspection() {
			return true
		}
	}
	return false
}

// 按静态范围收敛，避免无关内容策略误伤 Responses continuation。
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

// 合并语义（仅 mode=enforce）：deny 立即短路；cap_max_tokens 取最小；set_reasoning_effort / prefer_provider_ids 首条胜出；require_pii_redaction 逻辑或。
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

// 单趟 O(n) 零大数分配解析 RFC 8259 数值，免疫 big.Rat O(n^2) CPU 放大；非法/非数字返回 fieldNonNumber 原样保留。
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

	intStart := i
	switch {
	case trimmed[i] == '0':
		i++
		if i < n && trimmed[i] >= '0' && trimmed[i] <= '9' {
			return fieldNonNumber
		}
	case trimmed[i] >= '1' && trimmed[i] <= '9':
		for i < n && trimmed[i] >= '0' && trimmed[i] <= '9' {
			i++
		}
	default:
		return fieldNonNumber
	}
	intEnd := i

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

	var exp int64
	if i < n && (trimmed[i] == 'e' || trimmed[i] == 'E') {
		i++
		expNeg := false
		if i < n && (trimmed[i] == '+' || trimmed[i] == '-') {
			expNeg = trimmed[i] == '-'
			i++
		}
		expStart := i
		// 远超 128 MiB 请求体且乘 10 远小于 MaxInt64，防止 int64 指数溢出回绕。
		const maxAbsExp int64 = 1_000_000_000_000
		for i < n && trimmed[i] >= '0' && trimmed[i] <= '9' {
			d := int64(trimmed[i] - '0')
			if exp <= (maxAbsExp-d)/10 {
				exp = exp*10 + d
			} else {
				exp = maxAbsExp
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

type foldedFieldInfo struct {
	count           int
	hasExact        bool
	hasAlias        bool
	exactLastState  tokenFieldState
	exactLastRaw    json.RawMessage
	anyExceeds      bool
	anyNonPositive  bool
	anyNull         bool
	anyNonNumber    bool
	anyWithinCap    bool
	lastWithinRaw   json.RawMessage
	effectiveState  tokenFieldState
	needsRewriteCap bool
	needsCanonRaw   json.RawMessage
}

// 汇总全部 EqualFold 别名与重复键，防止后置 null 覆盖或解析器差异绕过封顶。
func analyzeFoldedField(entries []rawKeyVal, target string, capTokens int) foldedFieldInfo {
	var info foldedFieldInfo
	info.exactLastState = fieldAbsent
	for _, e := range entries {
		if !strings.EqualFold(e.key, target) {
			continue
		}
		info.count++
		st := classifyTokenField(e.val, capTokens)
		if e.key == target {
			info.hasExact = true
			info.exactLastState = st
			info.exactLastRaw = e.val
		} else {
			info.hasAlias = true
		}
		switch st {
		case fieldExceedsCap:
			info.anyExceeds = true
		case fieldNonPositive:
			info.anyNonPositive = true
		case fieldNull:
			info.anyNull = true
		case fieldNonNumber:
			info.anyNonNumber = true
		case fieldWithinCap:
			info.anyWithinCap = true
			info.lastWithinRaw = e.val
		}
	}
	switch {
	case info.count == 0:
		info.effectiveState = fieldAbsent
	case info.anyExceeds:
		info.effectiveState = fieldExceedsCap
		info.needsRewriteCap = true
	case info.anyNonPositive:
		info.effectiveState = fieldNonPositive
		info.needsRewriteCap = true
	case info.hasExact && info.exactLastState == fieldNull:
		info.effectiveState = fieldNull
	case !info.hasExact && info.hasAlias:
		if info.anyWithinCap && !info.anyNull && !info.anyNonNumber {
			info.effectiveState = fieldWithinCap
			info.needsCanonRaw = info.lastWithinRaw
		} else {
			info.effectiveState = fieldNull
			info.needsRewriteCap = true
		}
	case info.count > 1:
		if info.exactLastState == fieldWithinCap && !info.anyNull && !info.anyNonNumber {
			info.effectiveState = fieldWithinCap
			info.needsCanonRaw = info.exactLastRaw
		} else {
			info.effectiveState = fieldNull
			info.needsRewriteCap = true
		}
	default:
		info.effectiveState = info.exactLastState
	}
	return info
}

func deleteFoldedKeys(obj map[string]json.RawMessage, target string) {
	for k := range obj {
		if strings.EqualFold(k, target) {
			delete(obj, k)
		}
	}
}

// 绝不抬高已有合法上限，单一非法非数字原样返回；Chat 保留显式 null 兄弟不双设；Anthropic 联动调整 thinking.budget_tokens。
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

	setCanonical := func(target string, val json.RawMessage) {
		deleteFoldedKeys(obj, target)
		obj[target] = val
		changed = true
	}

	switch proto {
	case wire.Responses:
		info := analyzeFoldedField(entries, "max_output_tokens", capTokens)
		switch {
		case info.needsRewriteCap || info.effectiveState == fieldAbsent || info.effectiveState == fieldNull:
			setCanonical("max_output_tokens", capRaw)
		case len(info.needsCanonRaw) > 0:
			setCanonical("max_output_tokens", info.needsCanonRaw)
		}
	case wire.Anthropic:
		info := analyzeFoldedField(entries, "max_tokens", capTokens)
		switch {
		case info.needsRewriteCap || info.effectiveState == fieldAbsent || info.effectiveState == fieldNull:
			setCanonical("max_tokens", capRaw)
		case len(info.needsCanonRaw) > 0:
			setCanonical("max_tokens", info.needsCanonRaw)
		}
		if changed {
			adjustAnthropicThinking(obj, capTokens)
		}
	default:
		comp := analyzeFoldedField(entries, "max_completion_tokens", capTokens)
		leg := analyzeFoldedField(entries, "max_tokens", capTokens)
		compPresent := comp.effectiveState != fieldAbsent && comp.effectiveState != fieldNull
		legPresent := leg.effectiveState != fieldAbsent && leg.effectiveState != fieldNull
		switch {
		case compPresent:
			if comp.needsRewriteCap {
				setCanonical("max_completion_tokens", capRaw)
			} else if len(comp.needsCanonRaw) > 0 {
				setCanonical("max_completion_tokens", comp.needsCanonRaw)
			}
			if legPresent {
				if leg.needsRewriteCap {
					setCanonical("max_tokens", capRaw)
				} else if len(leg.needsCanonRaw) > 0 {
					setCanonical("max_tokens", leg.needsCanonRaw)
				}
			} else if leg.hasAlias || leg.count > 1 {
				deleteFoldedKeys(obj, "max_tokens")
				if leg.hasExact && leg.exactLastState == fieldNull {
					obj["max_tokens"] = json.RawMessage("null")
				}
				changed = true
			}
		case legPresent:
			if leg.needsRewriteCap {
				setCanonical("max_tokens", capRaw)
			} else if len(leg.needsCanonRaw) > 0 {
				setCanonical("max_tokens", leg.needsCanonRaw)
			}
			if comp.hasAlias || comp.count > 1 {
				deleteFoldedKeys(obj, "max_completion_tokens")
				if comp.hasExact && comp.exactLastState == fieldNull {
					obj["max_completion_tokens"] = json.RawMessage("null")
				}
				changed = true
			}
		default:
			if comp.effectiveState == fieldNull && leg.effectiveState == fieldAbsent {
				setCanonical("max_completion_tokens", capRaw)
			} else {
				if comp.hasAlias || comp.count > 1 {
					deleteFoldedKeys(obj, "max_completion_tokens")
				}
				setCanonical("max_tokens", capRaw)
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

// Anthropic 要求 max_tokens > thinking.budget_tokens >= 1024，不满足则移除 thinking。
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
		btInfo := analyzeFoldedField(tEntries, "budget_tokens", capTokens-1)
		hasBudget := btInfo.effectiveState != fieldAbsent && btInfo.effectiveState != fieldNull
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
		if btInfo.anyExceeds {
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

// 重排时严格保留 RoomySplit 上下文窗口分区与健康/冷却分区（不把过小或冷却候选提至前面）。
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
