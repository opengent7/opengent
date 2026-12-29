package policy

import (
	"bytes"
	"cmp"
	"encoding/json"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway/route"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

const (
	maxPromptRegexGenSize  = 4096
	maxCachedPromptRegexes = maxPromptRegexGenSize * 2
	maxRegexScanBytes      = 64 << 10
)

type cachedPromptRegex struct {
	re      *regexp.Regexp
	invalid bool
}

type promptRegexGen struct {
	entries sync.Map
	size    atomic.Int32
}

type promptRegexState struct {
	cur  *promptRegexGen
	prev *promptRegexGen
}

type promptRegexCacheStore struct {
	state   atomic.Pointer[promptRegexState]
	writeMu sync.Mutex
}

func newPromptRegexCacheStore() *promptRegexCacheStore {
	c := &promptRegexCacheStore{}
	c.state.Store(&promptRegexState{cur: &promptRegexGen{}})
	return c
}

func (c *promptRegexCacheStore) getOrCompile(pat string) (*regexp.Regexp, bool) {
	st := c.state.Load()
	if v, ok := st.cur.entries.Load(pat); ok {
		entry := v.(cachedPromptRegex)
		return entry.re, !entry.invalid
	}
	if st.prev != nil {
		if v, ok := st.prev.entries.Load(pat); ok {
			entry := v.(cachedPromptRegex)
			entry = c.promoteOrInsert(pat, entry)
			return entry.re, !entry.invalid
		}
	}

	re, err := regexp.Compile(pat)
	entry := c.promoteOrInsert(pat, cachedPromptRegex{re: re, invalid: err != nil})
	return entry.re, !entry.invalid
}

func (c *promptRegexCacheStore) promoteOrInsert(pat string, entry cachedPromptRegex) cachedPromptRegex {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()

	st := c.state.Load()
	if v, ok := st.cur.entries.Load(pat); ok {
		return v.(cachedPromptRegex)
	}
	if st.prev != nil {
		if v, ok := st.prev.entries.Load(pat); ok {
			entry = v.(cachedPromptRegex)
		}
	}
	if int(st.cur.size.Load()) >= maxPromptRegexGenSize {
		nextCur := &promptRegexGen{}
		nextCur.entries.Store(pat, entry)
		nextCur.size.Store(1)
		c.state.Store(&promptRegexState{
			cur:  nextCur,
			prev: st.cur,
		})
		return entry
	}
	st.cur.entries.Store(pat, entry)
	st.cur.size.Add(1)
	if st.prev != nil {
		if _, loaded := st.prev.entries.LoadAndDelete(pat); loaded {
			st.prev.size.Add(-1)
		}
	}
	return entry
}

func (c *promptRegexCacheStore) size() int {
	st := c.state.Load()
	n := int(st.cur.size.Load())
	if st.prev != nil {
		n += int(st.prev.size.Load())
	}
	return n
}

var globalPromptRegexCache = newPromptRegexCacheStore()

func compilePromptRegex(pat string) (*regexp.Regexp, bool) {
	return globalPromptRegexCache.getOrCompile(pat)
}

func promptRegexCacheSize() int {
	return globalPromptRegexCache.size()
}

type Input struct {
	CallerKind        string
	ProjectID         string
	RouteGroupID      string
	ModelSlug         string
	Protocol          string
	Stream            bool
	RequestBytes      int64
	NowUTC            time.Time
	ContentAvailable  bool
	HasTools          bool
	HasImages         bool
	MessageChars      int
	PromptText        string
	AllowRegex        bool
	AllowSystemPrompt bool
}

type MatchedPolicy struct {
	PolicyID string
	Name     string
	Priority int
	Mode     string
	Actions  domain.ModelGatewayPolicyActions
}

type Result struct {
	Matched                []MatchedPolicy
	Enforced               []MatchedPolicy
	SkippedContentPolicies int
	Denied                 bool
	DeniedByPolicyID       string
	DeniedByPolicyName     string
	CapMaxTokens           *int
	SetReasoningEffort     string
	PreferProviderIDs      []string
	RequirePIIRedaction    bool
	InjectSystemPrompt     *domain.PolicySystemPromptAction
}

func anyPolicyMatchesFor(
	policies []domain.ModelGatewayPolicy,
	enforcedOnly bool,
	needs func(domain.ModelGatewayPolicyConditions) bool,
	callerKind, projectID, routeGroupID, modelSlug, protocol string,
) bool {
	for i := range policies {
		p := &policies[i]
		if !p.Enabled || (enforcedOnly && p.Mode != domain.PolicyModeEnforce) {
			continue
		}
		if needs(p.Conditions) && matchesStaticScope(p.Conditions, callerKind, projectID, routeGroupID, modelSlug, protocol) {
			return true
		}
	}
	return false
}

func AnyNeedsStructuredContentFor(policies []domain.ModelGatewayPolicy, callerKind, projectID, routeGroupID, modelSlug, protocol string) bool {
	return anyPolicyMatchesFor(policies, false, domain.ModelGatewayPolicyConditions.RequiresStructuredContentInspection, callerKind, projectID, routeGroupID, modelSlug, protocol)
}

func AnyEnforcedNeedsStructuredContentFor(policies []domain.ModelGatewayPolicy, callerKind, projectID, routeGroupID, modelSlug, protocol string) bool {
	return anyPolicyMatchesFor(policies, true, domain.ModelGatewayPolicyConditions.RequiresStructuredContentInspection, callerKind, projectID, routeGroupID, modelSlug, protocol)
}

func AnyNeedsRegexFor(policies []domain.ModelGatewayPolicy, callerKind, projectID, routeGroupID, modelSlug, protocol string) bool {
	return anyPolicyMatchesFor(policies, false, domain.ModelGatewayPolicyConditions.RequiresPromptRegexInspection, callerKind, projectID, routeGroupID, modelSlug, protocol)
}

func AnyEnforcedNeedsRegexFor(policies []domain.ModelGatewayPolicy, callerKind, projectID, routeGroupID, modelSlug, protocol string) bool {
	return anyPolicyMatchesFor(policies, true, domain.ModelGatewayPolicyConditions.RequiresPromptRegexInspection, callerKind, projectID, routeGroupID, modelSlug, protocol)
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

func comparePolicyOrder(a, b domain.ModelGatewayPolicy) int {
	if a.Priority != b.Priority {
		return cmp.Compare(a.Priority, b.Priority)
	}
	return strings.Compare(a.ID, b.ID)
}

func Evaluate(policies []domain.ModelGatewayPolicy, in Input) Result {
	if len(policies) == 0 {
		return Result{}
	}
	ordered := policies
	if !slices.IsSortedFunc(policies, comparePolicyOrder) {
		ordered = make([]domain.ModelGatewayPolicy, 0, len(policies))
		for i := range policies {
			if policies[i].Enabled {
				ordered = append(ordered, policies[i])
			}
		}
		if len(ordered) == 0 {
			return Result{}
		}
		slices.SortFunc(ordered, comparePolicyOrder)
	}

	if in.AllowRegex && in.PromptText != "" {
		var regexMemo promptRegexMemo
		return evaluateOrdered(ordered, in, &regexMemo)
	}
	return evaluateOrdered(ordered, in, nil)
}

type promptRegexMemoEntry struct {
	pat     string
	matched bool
}

type promptRegexMemo struct {
	sample       string
	inline       [8]promptRegexMemoEntry
	nInline      int
	rulesSeen    int
	checkedLater bool
	allowMap     bool
	overflow     map[string]bool
}

func (m *promptRegexMemo) match(pat string) bool {
	for i := range m.nInline {
		if m.inline[i].pat == pat {
			return m.inline[i].matched
		}
	}
	if m.overflow != nil {
		if matched, ok := m.overflow[pat]; ok {
			return matched
		}
	}
	re, ok := compilePromptRegex(pat)
	matched := ok && re.MatchString(m.sample)
	if m.nInline < len(m.inline) {
		m.inline[m.nInline] = promptRegexMemoEntry{pat: pat, matched: matched}
		m.nInline++
	} else if m.allowMap {
		if m.overflow == nil {
			m.overflow = make(map[string]bool, 16)
		}
		m.overflow[pat] = matched
	}
	return matched
}

func hasLaterMatchingRegexPolicy(rest []domain.ModelGatewayPolicy, in Input) bool {
	for i := range rest {
		p := &rest[i]
		if p.Enabled && len(p.Conditions.PromptRegexes) > 0 &&
			matchesStaticScope(p.Conditions, in.CallerKind, in.ProjectID, in.RouteGroupID, in.ModelSlug, in.Protocol) {
			return true
		}
	}
	return false
}

func evaluateOrdered(ordered []domain.ModelGatewayPolicy, in Input, regexMemo *promptRegexMemo) Result {
	now := in.NowUTC
	var res Result
	enforceStopped := false
	capWinnerIdx := -1
	for i := range ordered {
		p := &ordered[i]
		if !p.Enabled {
			continue
		}
		if now.IsZero() {
			now = time.Now().UTC()
		}
		if (p.Conditions.RequiresStructuredContentInspection() && !in.ContentAvailable) ||
			(p.Conditions.RequiresPromptRegexInspection() && !in.AllowRegex) {
			res.SkippedContentPolicies++
			continue
		}
		if !matches(p.Conditions, in, now, regexMemo, ordered[i+1:]) {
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
			res.InjectSystemPrompt = nil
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
		if res.InjectSystemPrompt == nil && p.Actions.InjectSystemPrompt != nil && in.AllowSystemPrompt {
			cp := *p.Actions.InjectSystemPrompt
			res.InjectSystemPrompt = &cp
			applied.InjectSystemPrompt = &cp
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

func matches(c domain.ModelGatewayPolicyConditions, in Input, now time.Time, regexMemo *promptRegexMemo, rest []domain.ModelGatewayPolicy) bool {
	if !matchesStaticScope(c, in.CallerKind, in.ProjectID, in.RouteGroupID, in.ModelSlug, in.Protocol) {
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
	if len(c.PromptRegexes) > 0 {
		if !in.AllowRegex || in.PromptText == "" {
			return false
		}
		sample := in.PromptText
		if len(sample) > maxRegexScanBytes {
			sample = sample[:maxRegexScanBytes]
		}
		if regexMemo != nil {
			if regexMemo.sample == "" {
				regexMemo.sample = sample
			}
			regexMemo.rulesSeen++
			if regexMemo.rulesSeen > 1 {
				regexMemo.allowMap = true
			}
		}
		matched := false
		for _, pat := range c.PromptRegexes {
			var hit bool
			if regexMemo != nil {
				if regexMemo.nInline == len(regexMemo.inline) && !regexMemo.allowMap && !regexMemo.checkedLater {
					regexMemo.checkedLater = true
					if hasLaterMatchingRegexPolicy(rest, in) {
						regexMemo.allowMap = true
					}
				}
				hit = regexMemo.match(pat)
			} else {
				re, ok := compilePromptRegex(pat)
				hit = ok && re.MatchString(sample)
			}
			if hit {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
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

type foldedFieldInfo struct {
	count           int
	hasExact        bool
	hasAlias        bool
	exactLastState  tokenFieldState
	exactLastRaw    []byte
	anyExceeds      bool
	anyNonPositive  bool
	anyNull         bool
	anyNonNumber    bool
	anyWithinCap    bool
	lastWithinRaw   []byte
	effectiveState  tokenFieldState
	needsRewriteCap bool
	needsCanonRaw   []byte
}

func analyzeFoldedField(obj wire.TopLevelObject, target string, capTokens int) foldedFieldInfo {
	var info foldedFieldInfo
	info.exactLastState = fieldAbsent
	for i := range obj.Fields {
		f := &obj.Fields[i]
		if !f.KeyEqualFold(obj.Src, target) {
			continue
		}
		info.count++
		raw := f.ValRaw(obj.Src)
		st := classifyTokenField(raw, capTokens)
		if f.KeyEquals(obj.Src, target) {
			info.hasExact = true
			info.exactLastState = st
			info.exactLastRaw = raw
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
			info.lastWithinRaw = raw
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
	case info.anyNonNumber:
		info.effectiveState = fieldNonNumber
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

func scanTopObject(body []byte, backing []wire.TopLevelField) (wire.TopLevelObject, bool) {
	n, overflow, ok := wire.ScanTopLevelFields(body, backing)
	if !ok {
		return wire.TopLevelObject{}, false
	}
	if !overflow {
		return wire.TopLevelObject{Src: body, Fields: backing[:n]}, true
	}
	return wire.ParseTopLevelObject(body)
}

func CapMaxTokens(proto wire.Protocol, body []byte, capTokens int) ([]byte, bool) {
	if capTokens <= 0 || len(body) == 0 {
		return body, false
	}
	var fieldBuf [16]wire.TopLevelField
	obj, ok := scanTopObject(body, fieldBuf[:])
	if !ok {
		return body, false
	}
	var capBuf [24]byte
	capRaw := strconv.AppendInt(capBuf[:0], int64(capTokens), 10)
	var opsBuf [8]wire.SpliceOp
	ops := opsBuf[:0]
	changed := false

	setCanonical := func(target string, val []byte) {
		ops = append(ops, wire.SpliceOp{Kind: wire.SpliceSetFolded, Key: target, RawValue: val})
		changed = true
	}

	switch proto {
	case wire.Gemini:
		return capGeminiMaxOutputTokens(obj, capTokens, capRaw)
	case wire.Responses:
		info := analyzeFoldedField(obj, "max_output_tokens", capTokens)
		switch {
		case info.needsRewriteCap || info.effectiveState == fieldAbsent || info.effectiveState == fieldNull:
			setCanonical("max_output_tokens", capRaw)
		case len(info.needsCanonRaw) > 0:
			setCanonical("max_output_tokens", info.needsCanonRaw)
		}
	case wire.Anthropic:
		info := analyzeFoldedField(obj, "max_tokens", capTokens)
		switch {
		case info.needsRewriteCap || info.effectiveState == fieldAbsent || info.effectiveState == fieldNull:
			setCanonical("max_tokens", capRaw)
		case len(info.needsCanonRaw) > 0:
			setCanonical("max_tokens", info.needsCanonRaw)
		}
		if changed {
			ops = appendAnthropicThinkingOps(obj, capTokens, ops)
		}
	default:
		comp := analyzeFoldedField(obj, "max_completion_tokens", capTokens)
		leg := analyzeFoldedField(obj, "max_tokens", capTokens)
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
				if leg.hasExact && leg.exactLastState == fieldNull {
					setCanonical("max_tokens", []byte("null"))
				} else {
					ops = append(ops, wire.SpliceOp{Kind: wire.SpliceDeleteFolded, Key: "max_tokens"})
					changed = true
				}
			}
		case legPresent:
			if leg.needsRewriteCap {
				setCanonical("max_tokens", capRaw)
			} else if len(leg.needsCanonRaw) > 0 {
				setCanonical("max_tokens", leg.needsCanonRaw)
			}
			if comp.hasAlias || comp.count > 1 {
				if comp.hasExact && comp.exactLastState == fieldNull {
					setCanonical("max_completion_tokens", []byte("null"))
				} else {
					ops = append(ops, wire.SpliceOp{Kind: wire.SpliceDeleteFolded, Key: "max_completion_tokens"})
					changed = true
				}
			}
		default:
			if comp.effectiveState == fieldNull && leg.effectiveState == fieldAbsent {
				setCanonical("max_completion_tokens", capRaw)
			} else {
				if comp.hasAlias || comp.count > 1 {
					ops = append(ops, wire.SpliceOp{Kind: wire.SpliceDeleteFolded, Key: "max_completion_tokens"})
				}
				setCanonical("max_tokens", capRaw)
			}
		}
	}

	if !changed {
		return body, false
	}
	return obj.Splice(ops...), true
}

const anthropicMinThinkingBudget = 1024

// external: Anthropic requires max_tokens > thinking.budget_tokens >= 1024.
func appendAnthropicThinkingOps(obj wire.TopLevelObject, capTokens int, ops []wire.SpliceOp) []wire.SpliceOp {
	var rewrittenRaw []byte
	rewrittenOpIdx := -1
	for idx := range obj.Fields {
		f := &obj.Fields[idx]
		if !f.KeyEqualFold(obj.Src, "thinking") {
			continue
		}
		var tBuf [8]wire.TopLevelField
		tObj, ok := scanTopObject(f.ValRaw(obj.Src), tBuf[:])
		if !ok {
			continue
		}
		var typ string
		for ti := range tObj.Fields {
			tf := &tObj.Fields[ti]
			if !tf.KeyEqualFold(tObj.Src, "type") {
				continue
			}
			rawVal := tf.ValRaw(tObj.Src)
			if unq, hasEsc, valid := wire.DecodeJSONStringValue(rawVal); valid {
				if !hasEsc {
					typ = string(unq)
				} else {
					var s string
					if json.Unmarshal(rawVal, &s) == nil {
						typ = s
					}
				}
			}
		}
		btInfo := analyzeFoldedField(tObj, "budget_tokens", capTokens-1)
		hasBudget := btInfo.effectiveState != fieldAbsent && btInfo.effectiveState != fieldNull
		if !hasBudget && !strings.EqualFold(typ, "enabled") {
			continue
		}
		if capTokens <= anthropicMinThinkingBudget {
			ops = append(ops, wire.SpliceOp{Kind: wire.SpliceDeleteIndex, Index: idx})
			continue
		}
		if !hasBudget {
			continue
		}
		if btInfo.anyExceeds {
			var budgetBuf [24]byte
			encoded := tObj.Splice(wire.SpliceOp{
				Kind:     wire.SpliceSetFolded,
				Key:      "budget_tokens",
				RawValue: strconv.AppendInt(budgetBuf[:0], int64(capTokens-1), 10),
			})
			if rewrittenOpIdx >= 0 {
				ops[rewrittenOpIdx] = wire.SpliceOp{Kind: wire.SpliceDeleteIndex, Index: ops[rewrittenOpIdx].Index}
			}
			rewrittenRaw = encoded
			rewrittenOpIdx = len(ops)
			ops = append(ops, wire.SpliceOp{Kind: wire.SpliceReplaceIndex, Index: idx, Key: "thinking", RawValue: encoded})
		}
	}
	if rewrittenOpIdx >= 0 && rewrittenRaw != nil {
		targetIdx := ops[rewrittenOpIdx].Index
		for idx := range obj.Fields {
			if idx != targetIdx && obj.Fields[idx].KeyEqualFold(obj.Src, "thinking") {
				ops = append(ops, wire.SpliceOp{Kind: wire.SpliceDeleteIndex, Index: idx})
			}
		}
	}
	return ops
}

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

func isGeminiGenerationConfigKey(f *wire.TopLevelField, src []byte) bool {
	return f.KeyEqualFold(src, "generationconfig") || f.KeyEqualFold(src, "generation_config")
}

func isGeminiMaxOutputTokensKey(f *wire.TopLevelField, src []byte) bool {
	return f.KeyEqualFold(src, "maxoutputtokens") || f.KeyEqualFold(src, "max_output_tokens")
}

func capGeminiMaxOutputTokens(obj wire.TopLevelObject, capTokens int, capRaw []byte) ([]byte, bool) {
	var gcIndicesBuf [4]int
	gcIndices := gcIndicesBuf[:0]
	keepIdx := -1
	keepExact := false
	anyBadGC := false
	anyUnsafeToken := false
	totalTokenCount := 0

	var gcBuf [16]wire.TopLevelField
	for idx := range obj.Fields {
		f := &obj.Fields[idx]
		if !isGeminiGenerationConfigKey(f, obj.Src) {
			continue
		}
		gcIndices = append(gcIndices, idx)
		gcObj, ok := scanTopObject(f.ValRaw(obj.Src), gcBuf[:])
		if !ok {
			anyBadGC = true
			continue
		}
		keepIdx = idx
		keepExact = f.KeyEquals(obj.Src, "generationConfig")
		for ti := range gcObj.Fields {
			tf := &gcObj.Fields[ti]
			if !isGeminiMaxOutputTokensKey(tf, gcObj.Src) {
				continue
			}
			totalTokenCount++
			if classifyTokenField(tf.ValRaw(gcObj.Src), capTokens) != fieldWithinCap {
				anyUnsafeToken = true
			}
		}
	}

	if len(gcIndices) == 0 {
		var valBuf [48]byte
		val := append(valBuf[:0], `{"maxOutputTokens":`...)
		val = append(val, capRaw...)
		val = append(val, '}')
		return obj.Splice(wire.SpliceOp{Kind: wire.SpliceSetExact, Key: "generationConfig", RawValue: val}), true
	}

	if keepIdx < 0 {
		var valBuf [48]byte
		val := append(valBuf[:0], `{"maxOutputTokens":`...)
		val = append(val, capRaw...)
		val = append(val, '}')
		ops := make([]wire.SpliceOp, 0, len(gcIndices))
		last := gcIndices[len(gcIndices)-1]
		for _, ri := range gcIndices {
			if ri == last {
				ops = append(ops, wire.SpliceOp{Kind: wire.SpliceReplaceIndex, Index: ri, Key: "generationConfig", RawValue: val})
			} else {
				ops = append(ops, wire.SpliceOp{Kind: wire.SpliceDeleteIndex, Index: ri})
			}
		}
		return obj.Splice(ops...), true
	}

	keepObj, _ := scanTopObject(obj.Fields[keepIdx].ValRaw(obj.Src), gcBuf[:])
	keepTokenCount := 0
	keepHasExact := false
	keepExactWithin := false
	var keepExactRaw []byte
	var keepAliasWithinRaw []byte
	for ti := range keepObj.Fields {
		tf := &keepObj.Fields[ti]
		if !isGeminiMaxOutputTokensKey(tf, keepObj.Src) {
			continue
		}
		keepTokenCount++
		raw := tf.ValRaw(keepObj.Src)
		within := classifyTokenField(raw, capTokens) == fieldWithinCap
		if tf.KeyEquals(keepObj.Src, "maxOutputTokens") {
			keepHasExact = true
			keepExactWithin = within
			keepExactRaw = raw
		} else if within {
			keepAliasWithinRaw = raw
		}
	}

	if len(gcIndices) == 1 && keepExact && totalTokenCount == 1 && keepHasExact && keepExactWithin {
		return obj.Src, false
	}

	targetVal := capRaw
	if !anyBadGC && !anyUnsafeToken {
		if keepHasExact && keepExactWithin {
			targetVal = keepExactRaw
		} else if len(keepAliasWithinRaw) > 0 {
			targetVal = keepAliasWithinRaw
		}
	}

	newGCRaw := keepObj.Src
	if keepTokenCount != 1 || !keepHasExact || !bytes.Equal(keepExactRaw, targetVal) {
		var gcOpsBuf [4]wire.SpliceOp
		gcOps := gcOpsBuf[:0]
		placed := false
		for ti := range keepObj.Fields {
			if !isGeminiMaxOutputTokensKey(&keepObj.Fields[ti], keepObj.Src) {
				continue
			}
			if !placed {
				gcOps = append(gcOps, wire.SpliceOp{Kind: wire.SpliceReplaceIndex, Index: ti, Key: "maxOutputTokens", RawValue: targetVal})
				placed = true
			} else {
				gcOps = append(gcOps, wire.SpliceOp{Kind: wire.SpliceDeleteIndex, Index: ti})
			}
		}
		if !placed {
			gcOps = append(gcOps, wire.SpliceOp{Kind: wire.SpliceSetExact, Key: "maxOutputTokens", RawValue: targetVal})
		}
		newGCRaw = keepObj.Splice(gcOps...)
	}

	var opsBuf [4]wire.SpliceOp
	ops := opsBuf[:0]
	for _, ri := range gcIndices {
		if ri == keepIdx {
			ops = append(ops, wire.SpliceOp{Kind: wire.SpliceReplaceIndex, Index: ri, Key: "generationConfig", RawValue: newGCRaw})
		} else {
			ops = append(ops, wire.SpliceOp{Kind: wire.SpliceDeleteIndex, Index: ri})
		}
	}
	return obj.Splice(ops...), true
}
