package pii

import (
	"bytes"
	"encoding/binary"
	"hash/maphash"
	"slices"
	"sort"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
	"unsafe"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

var jsonEscapedSlashBytes = []byte(`\/`)

const (
	maxCompiledConfigCacheEntries = 128
	maxCompiledConfigCacheBytes   = 16 << 20
	maxCompiledConfigEntryBytes   = 4 << 20
	maxFastACMatches              = 256
)

type Config struct {
	Emails         bool
	Phones         bool
	IPs            bool
	Secrets        bool
	CreditCards    bool
	NationalIDs    bool
	CustomTerms    []string
	AllowlistTerms []string
}

func DefaultConfig() Config {
	return Config{
		Emails:      true,
		Phones:      true,
		IPs:         false,
		Secrets:     true,
		CreditCards: true,
		NationalIDs: true,
	}
}

func ConfigFromDomain(c *domain.PIIMaskingConfig) Config {
	if c == nil {
		return DefaultConfig()
	}
	return Config{
		Emails:         c.EmailsEnabled(),
		Phones:         c.PhonesEnabled(),
		IPs:            c.IPsEnabled(),
		Secrets:        c.SecretsEnabled(),
		CreditCards:    c.CreditCardsEnabled(),
		NationalIDs:    c.NationalIDsEnabled(),
		CustomTerms:    slices.Clone(c.CustomTerms),
		AllowlistTerms: slices.Clone(c.AllowlistTerms),
	}
}

func (c Config) isAllowlisted(match string) bool {
	if len(c.AllowlistTerms) == 0 {
		return false
	}
	for _, term := range c.AllowlistTerms {
		if term != "" && strings.EqualFold(match, term) {
			return true
		}
	}
	return false
}

func canonicalFoldRune(r rune) rune {
	if r < utf8.RuneSelf {
		if r >= 'A' && r <= 'Z' {
			return r + ('a' - 'A')
		}
		return r
	}
	best := r
	for next := unicode.SimpleFold(r); next != r; next = unicode.SimpleFold(next) {
		if next < utf8.RuneSelf {
			if next >= 'A' && next <= 'Z' {
				return next + ('a' - 'A')
			}
			return next
		}
		if next < best {
			best = next
		}
	}
	return best
}

func caseFoldKey(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		b.WriteRune(canonicalFoldRune(r))
	}
	return b.String()
}

func validIPv4(s string) bool {
	if len(s) < 7 || len(s) > 15 {
		return false
	}
	dots := 0
	octVal := 0
	octLen := 0
	var octFirst byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '.' {
			if octLen == 0 || (octLen > 1 && octFirst == '0') || octVal > 255 {
				return false
			}
			dots++
			if dots > 3 {
				return false
			}
			octVal = 0
			octLen = 0
			continue
		}
		if c < '0' || c > '9' {
			return false
		}
		if octLen == 0 {
			octFirst = c
		}
		octLen++
		if octLen > 3 {
			return false
		}
		octVal = octVal*10 + int(c-'0')
	}
	return dots == 3 && octLen > 0 && (octLen == 1 || octFirst != '0') && octVal <= 255
}

type compiledCustomTerm struct {
	raw        string
	jsonBytes  []byte
	onlyEscape bool
}

type compiledConfig struct {
	cfg             Config
	customTerms     []compiledCustomTerm
	allowSet        map[string]struct{}
	rawAC           *acMatcher
	jsonAC          *acMatcher
	anySlashTerm    bool
	needBuiltinScan bool
	anyRuleEnabled  bool
	hasAllowlist    bool
	approxBytes     int
}

func (cc *compiledConfig) isAllowlisted(match string) bool {
	if cc == nil || !cc.hasAllowlist || match == "" {
		return false
	}
	if len(match) <= 128 {
		var buf [128]byte
		ascii := true
		for i := range len(match) {
			c := match[i]
			if c >= utf8.RuneSelf {
				ascii = false
				break
			}
			if c >= 'A' && c <= 'Z' {
				c += 'a' - 'A'
			}
			buf[i] = c
		}
		if ascii {
			_, ok := cc.allowSet[string(buf[:len(match)])]
			return ok
		}
	}
	_, ok := cc.allowSet[caseFoldKey(match)]
	return ok
}

func compileCustomTerm(t string) (compiledCustomTerm, bool, bool) {
	hasSpecial := false
	hasSlash := false
	for i := 0; i < len(t); i++ {
		c := t[i]
		if c == '/' {
			hasSlash = true
		} else if c == '"' || c == '\\' || c < 0x20 {
			hasSpecial = true
		}
	}
	if !hasSpecial {
		return compiledCustomTerm{
			raw:       t,
			jsonBytes: []byte(t),
		}, hasSlash, false
	}
	buf := make([]byte, 0, len(t)+8)
	for i := 0; i < len(t); i++ {
		c := t[i]
		switch c {
		case '"':
			buf = append(buf, '\\', '"')
		case '\\':
			buf = append(buf, '\\', '\\')
		case '\b':
			buf = append(buf, '\\', 'b')
		case '\f':
			buf = append(buf, '\\', 'f')
		case '\n':
			buf = append(buf, '\\', 'n')
		case '\r':
			buf = append(buf, '\\', 'r')
		case '\t':
			buf = append(buf, '\\', 't')
		default:
			if c < 0x20 {
				return compiledCustomTerm{
					raw:        t,
					onlyEscape: true,
				}, hasSlash, true
			}
			buf = append(buf, c)
		}
	}
	return compiledCustomTerm{
		raw:       t,
		jsonBytes: buf,
	}, hasSlash, true
}

func compileConfigUncached(cfg Config) *compiledConfig {
	cc := &compiledConfig{
		cfg: cfg,
		needBuiltinScan: cfg.Emails || cfg.Phones || cfg.IPs ||
			cfg.Secrets || cfg.CreditCards || cfg.NationalIDs,
		approxBytes: int(unsafe.Sizeof(compiledConfig{})),
	}
	if len(cfg.AllowlistTerms) > 0 {
		allowSet := make(map[string]struct{}, len(cfg.AllowlistTerms))
		for _, a := range cfg.AllowlistTerms {
			if a == "" {
				continue
			}
			k := caseFoldKey(a)
			if _, exists := allowSet[k]; !exists {
				allowSet[k] = struct{}{}
				cc.approxBytes += len(k) + int(unsafe.Sizeof("")) + 16
			}
		}
		if len(allowSet) > 0 {
			cc.allowSet = allowSet
			cc.hasAllowlist = true
		}
	}
	if len(cfg.CustomTerms) > 0 {
		seen := make(map[string]struct{}, len(cfg.CustomTerms))
		terms := make([]compiledCustomTerm, 0, len(cfg.CustomTerms))
		anySpecial := false
		for _, term := range cfg.CustomTerms {
			t := strings.TrimSpace(term)
			if t == "" || (cc.hasAllowlist && cc.isAllowlisted(t)) {
				continue
			}
			if _, dup := seen[t]; dup {
				continue
			}
			seen[t] = struct{}{}
			ct, hasSlash, hasSpecial := compileCustomTerm(t)
			if hasSlash {
				cc.anySlashTerm = true
			}
			if hasSpecial {
				anySpecial = true
			}
			terms = append(terms, ct)
			cc.approxBytes += len(ct.raw) + cap(ct.jsonBytes)
		}
		if len(terms) > 1 {
			sort.SliceStable(terms, func(i, j int) bool { return len(terms[i].raw) > len(terms[j].raw) })
		}
		cc.customTerms = terms
		cc.approxBytes += cap(terms) * int(unsafe.Sizeof(compiledCustomTerm{}))
		if len(terms) > 0 {
			rawPats := make([]acPattern, len(terms))
			for i := range terms {
				rawPats[i] = acPattern{
					bytes:   []byte(terms[i].raw),
					termIdx: int32(i),
				}
			}
			cc.rawAC = buildACMatcher(rawPats, len(terms))
			if cc.rawAC != nil {
				cc.approxBytes += cc.rawAC.approxBytes
			}
			if !anySpecial {
				cc.jsonAC = cc.rawAC
			} else {
				jsonPats := make([]acPattern, 0, len(terms))
				for i := range terms {
					if terms[i].onlyEscape {
						continue
					}
					jsonPats = append(jsonPats, acPattern{
						bytes:   terms[i].jsonBytes,
						termIdx: int32(i),
					})
				}
				cc.jsonAC = buildACMatcher(jsonPats, len(terms))
				if cc.jsonAC != nil {
					cc.approxBytes += cc.jsonAC.approxBytes
				}
			}
		}
	}
	cc.anyRuleEnabled = cc.needBuiltinScan || len(cc.customTerms) > 0
	return cc
}

func configFlagsMask(cfg Config) uint8 {
	var m uint8
	if cfg.Emails {
		m |= 1 << 0
	}
	if cfg.Phones {
		m |= 1 << 1
	}
	if cfg.IPs {
		m |= 1 << 2
	}
	if cfg.Secrets {
		m |= 1 << 3
	}
	if cfg.CreditCards {
		m |= 1 << 4
	}
	if cfg.NationalIDs {
		m |= 1 << 5
	}
	return m
}

var (
	builtinCompiledConfigs [64]compiledConfig
	compiledConfigHashSeed = maphash.MakeSeed()
	globalConfigCache      = newCompiledConfigCache()
)

func init() {
	for mask := range 64 {
		cfg := Config{
			Emails:      mask&(1<<0) != 0,
			Phones:      mask&(1<<1) != 0,
			IPs:         mask&(1<<2) != 0,
			Secrets:     mask&(1<<3) != 0,
			CreditCards: mask&(1<<4) != 0,
			NationalIDs: mask&(1<<5) != 0,
		}
		builtinCompiledConfigs[mask] = *compileConfigUncached(cfg)
	}
}

type compiledConfigCacheEntry struct {
	hash     uint64
	key      Config
	compiled *compiledConfig
	bytes    int
}

type compiledConfigCache struct {
	mu         sync.RWMutex
	buckets    map[uint64][]*compiledConfigCacheEntry
	order      []*compiledConfigCacheEntry
	totalBytes int
}

func newCompiledConfigCache() *compiledConfigCache {
	return &compiledConfigCache{
		buckets: make(map[uint64][]*compiledConfigCacheEntry, 32),
	}
}

func hashConfig(cfg Config) uint64 {
	var h maphash.Hash
	h.SetSeed(compiledConfigHashSeed)
	var hdr [17]byte
	hdr[0] = configFlagsMask(cfg)
	binary.LittleEndian.PutUint64(hdr[1:9], uint64(len(cfg.CustomTerms)))
	binary.LittleEndian.PutUint64(hdr[9:17], uint64(len(cfg.AllowlistTerms)))
	_, _ = h.Write(hdr[:])
	var lb [8]byte
	for _, t := range cfg.CustomTerms {
		binary.LittleEndian.PutUint64(lb[:], uint64(len(t)))
		_, _ = h.Write(lb[:])
		_, _ = h.WriteString(t)
	}
	for _, a := range cfg.AllowlistTerms {
		binary.LittleEndian.PutUint64(lb[:], uint64(len(a)))
		_, _ = h.Write(lb[:])
		_, _ = h.WriteString(a)
	}
	return h.Sum64()
}

func configEqual(a, b Config) bool {
	return a.Emails == b.Emails &&
		a.Phones == b.Phones &&
		a.IPs == b.IPs &&
		a.Secrets == b.Secrets &&
		a.CreditCards == b.CreditCards &&
		a.NationalIDs == b.NationalIDs &&
		slices.Equal(a.CustomTerms, b.CustomTerms) &&
		slices.Equal(a.AllowlistTerms, b.AllowlistTerms)
}

func cloneConfig(cfg Config) Config {
	return Config{
		Emails:         cfg.Emails,
		Phones:         cfg.Phones,
		IPs:            cfg.IPs,
		Secrets:        cfg.Secrets,
		CreditCards:    cfg.CreditCards,
		NationalIDs:    cfg.NationalIDs,
		CustomTerms:    slices.Clone(cfg.CustomTerms),
		AllowlistTerms: slices.Clone(cfg.AllowlistTerms),
	}
}

func configKeyApproxBytes(cfg Config) int {
	strHeader := int(unsafe.Sizeof(""))
	size := int(unsafe.Sizeof(compiledConfigCacheEntry{}))
	if len(cfg.CustomTerms) > maxCompiledConfigEntryBytes/strHeader {
		return maxCompiledConfigEntryBytes + 1
	}
	size += len(cfg.CustomTerms) * strHeader
	for _, t := range cfg.CustomTerms {
		size += len(t)
		if size > maxCompiledConfigEntryBytes {
			return size
		}
	}
	if len(cfg.AllowlistTerms) > maxCompiledConfigEntryBytes/strHeader {
		return maxCompiledConfigEntryBytes + 1
	}
	size += len(cfg.AllowlistTerms) * strHeader
	for _, a := range cfg.AllowlistTerms {
		size += len(a)
		if size > maxCompiledConfigEntryBytes {
			return size
		}
	}
	return size
}

func (c *compiledConfigCache) getOrCompile(cfg Config) *compiledConfig {
	h := hashConfig(cfg)
	c.mu.RLock()
	for _, e := range c.buckets[h] {
		if configEqual(e.key, cfg) {
			cc := e.compiled
			c.mu.RUnlock()
			return cc
		}
	}
	c.mu.RUnlock()

	rawKeyBytes := configKeyApproxBytes(cfg)
	if rawKeyBytes > maxCompiledConfigEntryBytes || rawKeyBytes > maxCompiledConfigCacheBytes {
		return compileConfigUncached(cfg)
	}

	keyCopy := cloneConfig(cfg)
	compiled := compileConfigUncached(keyCopy)
	entryBytes := rawKeyBytes + compiled.approxBytes
	if entryBytes > maxCompiledConfigEntryBytes || entryBytes > maxCompiledConfigCacheBytes {
		return compiled
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	for _, e := range c.buckets[h] {
		if configEqual(e.key, keyCopy) {
			return e.compiled
		}
	}
	for len(c.order) > 0 && (len(c.order) >= maxCompiledConfigCacheEntries || c.totalBytes+entryBytes > maxCompiledConfigCacheBytes) {
		evict := c.order[0]
		copy(c.order, c.order[1:])
		c.order[len(c.order)-1] = nil
		c.order = c.order[:len(c.order)-1]
		c.totalBytes -= evict.bytes
		bucket := c.buckets[evict.hash]
		for i, cand := range bucket {
			if cand == evict {
				bucket = append(bucket[:i], bucket[i+1:]...)
				break
			}
		}
		if len(bucket) == 0 {
			delete(c.buckets, evict.hash)
		} else {
			c.buckets[evict.hash] = bucket
		}
	}
	entry := &compiledConfigCacheEntry{
		hash:     h,
		key:      keyCopy,
		compiled: compiled,
		bytes:    entryBytes,
	}
	c.buckets[h] = append(c.buckets[h], entry)
	c.order = append(c.order, entry)
	c.totalBytes += entryBytes
	return compiled
}

func getCompiledConfig(cfg Config) *compiledConfig {
	if len(cfg.CustomTerms) == 0 && len(cfg.AllowlistTerms) == 0 {
		return &builtinCompiledConfigs[configFlagsMask(cfg)]
	}
	return globalConfigCache.getOrCompile(cfg)
}

func scanRawBodyForCompiledConfig(b []byte, cc *compiledConfig) bool {
	if !cc.anyRuleEnabled {
		return false
	}
	if cc.needBuiltinScan {
		if scanRawBodyWithFlags(b, cc.cfg) {
			return true
		}
	} else if hasJSONUnicodeEscape(b) {
		return true
	}
	if len(cc.customTerms) > 0 {
		if cc.anySlashTerm && bytes.Contains(b, jsonEscapedSlashBytes) {
			return true
		}
		if cc.jsonAC != nil && cc.jsonAC.containsBytes(b) {
			return true
		}
	}
	return false
}

func replaceSingleLiteralTerm(s, term string, sess *Session) (string, int) {
	if s == "" || term == "" {
		return s, 0
	}
	first := strings.Index(s, term)
	if first < 0 {
		return s, 0
	}
	nextP := -1
	if sess.HasReplacements() {
		nextP = strings.Index(s, placeholderPrefix)
	}
	if nextP < 0 {
		var b strings.Builder
		b.Grow(len(s) + 32)
		written := 0
		replaced := 0
		pos := first
		for {
			b.WriteString(s[written:pos])
			b.WriteString(sess.placeholder("CUSTOM", term))
			replaced++
			written = pos + len(term)
			rel := strings.Index(s[written:], term)
			if rel < 0 {
				break
			}
			pos = written + rel
		}
		b.WriteString(s[written:])
		return b.String(), replaced
	}

	var b strings.Builder
	i := 0
	written := 0
	replaced := 0
	for i < len(s) {
		tRel := strings.Index(s[i:], term)
		if tRel < 0 {
			break
		}
		tPos := i + tRel
		tEnd := tPos + len(term)
		skipped := false
		for nextP >= 0 && nextP < tEnd {
			start := nextP + len(placeholderPrefix)
			winEnd := min(len(s), nextP+maxPlaceholderLen)
			if start < winEnd {
				if end := strings.Index(s[start:winEnd], placeholderSuffix); end >= 0 {
					endIdx := start + end + len(placeholderSuffix)
					if sess.hasPlaceholder(s[nextP:endIdx]) {
						if endIdx > tPos {
							i = endIdx
							if rel := strings.Index(s[i:], placeholderPrefix); rel >= 0 {
								nextP = i + rel
							} else {
								nextP = -1
							}
							skipped = true
							break
						}
						if rel := strings.Index(s[endIdx:], placeholderPrefix); rel >= 0 {
							nextP = endIdx + rel
						} else {
							nextP = -1
						}
						continue
					}
				}
			}
			if rel := strings.Index(s[nextP+1:], placeholderPrefix); rel >= 0 {
				nextP = nextP + 1 + rel
			} else {
				nextP = -1
			}
		}
		if skipped {
			continue
		}
		if replaced == 0 {
			b.Grow(len(s) + 32)
		}
		b.WriteString(s[written:tPos])
		b.WriteString(sess.placeholder("CUSTOM", term))
		i = tEnd
		written = i
		replaced++
		if nextP >= 0 && nextP < i {
			if rel := strings.Index(s[i:], placeholderPrefix); rel >= 0 {
				nextP = i + rel
			} else {
				nextP = -1
			}
		}
	}
	if replaced == 0 {
		return s, 0
	}
	b.WriteString(s[written:])
	return b.String(), replaced
}

type textSpan struct {
	lo int
	hi int
}

func collectIssuedPlaceholderSpans(s string, sess *Session, dst []textSpan) []textSpan {
	if !sess.HasReplacements() {
		return dst
	}
	for pos := 0; pos < len(s); {
		rel := strings.Index(s[pos:], placeholderPrefix)
		if rel < 0 {
			break
		}
		p := pos + rel
		start := p + len(placeholderPrefix)
		winEnd := min(len(s), p+maxPlaceholderLen)
		if start < winEnd {
			if end := strings.Index(s[start:winEnd], placeholderSuffix); end >= 0 {
				endIdx := start + end + len(placeholderSuffix)
				if sess.hasPlaceholder(s[p:endIdx]) {
					dst = append(dst, textSpan{lo: p, hi: endIdx})
					pos = endIdx
					continue
				}
			}
		}
		pos = p + 1
	}
	return dst
}

func overlapsSortedSpans(spans []textSpan, lo, hi int) bool {
	if len(spans) == 0 {
		return false
	}
	idx, _ := sort.Find(len(spans), func(i int) int {
		if spans[i].hi <= lo {
			return 1
		}
		return 0
	})
	return idx < len(spans) && spans[idx].lo < hi
}

func overlapsAnyMatch(accepted []acMatch, lo, hi int) bool {
	for i := range accepted {
		if lo < accepted[i].end && accepted[i].start < hi {
			return true
		}
	}
	return false
}

func replaceLiteralTermsSequential(s string, terms []compiledCustomTerm, sess *Session) (string, int) {
	replaced := 0
	for i := range terms {
		ns, n := replaceSingleLiteralTerm(s, terms[i].raw, sess)
		if n > 0 {
			s = ns
			replaced += n
		}
	}
	return s, replaced
}

func replaceLiteralTermsCompiled(s string, cc *compiledConfig, sess *Session) (string, int) {
	terms := cc.customTerms
	if s == "" || len(terms) == 0 {
		return s, 0
	}
	if len(terms) == 1 {
		return replaceSingleLiteralTerm(s, terms[0].raw, sess)
	}
	if cc.rawAC == nil {
		return replaceLiteralTermsSequential(s, terms, sess)
	}

	var matchBuf [16]acMatch
	fixedLen, extra, overflow := cc.rawAC.findMatches(s, maxFastACMatches, &matchBuf)
	if !overflow && fixedLen == 0 {
		return s, 0
	}

	totalMatches := fixedLen + len(extra)
	if overflow || len(sess.orig)+totalMatches >= maxSessionEntries {
		return replaceLiteralTermsSequential(s, terms, sess)
	}

	var matches []acMatch
	if len(extra) == 0 {
		matches = matchBuf[:fixedLen]
	} else {
		matches = make([]acMatch, 0, totalMatches)
		matches = append(matches, matchBuf[:fixedLen]...)
		matches = append(matches, extra...)
	}

	var issuedBuf [16]textSpan
	var issued []textSpan
	if sess.HasReplacements() && strings.Contains(s, placeholderPrefix) {
		issued = collectIssuedPlaceholderSpans(s, sess, issuedBuf[:0])
	}

	nonOverlapping := len(issued) == 0
	if nonOverlapping {
		for i := 1; i < len(matches); i++ {
			if matches[i].start < matches[i-1].end {
				nonOverlapping = false
				break
			}
		}
	}

	var accBuf [16]acMatch
	var accepted []acMatch
	if nonOverlapping {
		accepted = matches
	} else {
		slices.SortFunc(matches, func(a, b acMatch) int {
			if a.termIdx != b.termIdx {
				return a.termIdx - b.termIdx
			}
			return a.start - b.start
		})
		accepted = accBuf[:0]
		for i := range matches {
			m := matches[i]
			if overlapsSortedSpans(issued, m.start, m.end) {
				continue
			}
			if overlapsAnyMatch(accepted, m.start, m.end) {
				continue
			}
			accepted = append(accepted, m)
		}
		if len(accepted) == 0 {
			return s, 0
		}
		slices.SortFunc(accepted, func(a, b acMatch) int {
			return a.start - b.start
		})
	}

	var b strings.Builder
	b.Grow(len(s) + len(accepted)*32)
	written := 0
	for i := range accepted {
		m := accepted[i]
		b.WriteString(s[written:m.start])
		b.WriteString(sess.placeholder("CUSTOM", terms[m.termIdx].raw))
		written = m.end
	}
	b.WriteString(s[written:])
	return b.String(), len(accepted)
}

func MaskTextWithConfig(s string, sess *Session, cfg Config) (string, bool) {
	cc := getCompiledConfig(cfg)
	masked, count, _ := maskTextDetailedCompiled(s, sess, cc, false)
	return masked, count > 0
}

func maskTextDetailedCompiled(s string, sess *Session, cc *compiledConfig, wantCats bool) (string, int, []string) {
	if sess == nil || s == "" || !cc.anyRuleEnabled {
		return s, 0, nil
	}
	cfg := cc.cfg
	var allowCC *compiledConfig
	if cc.hasAllowlist {
		allowCC = cc
	}

	totalReplaced := 0
	var hitSet map[string]bool
	if wantCats {
		hitSet = make(map[string]bool, 4)
	}
	mark := func(cat string, n int) {
		if n > 0 {
			totalReplaced += n
			if wantCats {
				hitSet[cat] = true
			}
		}
	}

	if cc.needBuiltinScan {
		hints, bounds := scanTextPIICandidates(s)
		if hints != 0 {
			mutated := false
			if cfg.Emails && hints&hintEmail != 0 {
				lo, hi := spanOrFull(bounds.email, s, mutated)
				if ns, n := replaceEmails(s, lo, hi, sess, allowCC); n > 0 {
					s = ns
					mutated = true
					mark("emails", n)
				}
			}
			if cfg.Secrets && hints&hintSecret != 0 {
				lo, hi := spanOrFull(bounds.secret, s, mutated)
				if ns, n := replaceSecrets(s, hints, lo, hi, sess, allowCC); n > 0 {
					s = ns
					mutated = true
					mark("secrets", n)
				}
			}
			if cfg.NationalIDs && hints&hintCNID != 0 {
				lo, hi := spanOrFull(bounds.cnid, s, mutated)
				if ns, n := replaceCNIDs(s, lo, hi, sess, allowCC); n > 0 {
					s = ns
					mutated = true
					mark("national_ids", n)
				}
			}
			if cfg.NationalIDs && hints&hintSSN != 0 {
				lo, hi := spanOrFull(bounds.ssn, s, mutated)
				if ns, n := replaceSSNs(s, lo, hi, sess, allowCC); n > 0 {
					s = ns
					mutated = true
					mark("national_ids", n)
				}
			}
			if cfg.CreditCards && hints&hintCard != 0 {
				lo, hi := spanOrFull(bounds.card, s, mutated)
				if ns, n := replaceCards(s, lo, hi, sess, allowCC); n > 0 {
					s = ns
					mutated = true
					mark("credit_cards", n)
				}
			}
			if cfg.Phones && hints&hintPhone != 0 {
				lo, hi := spanOrFull(bounds.phone, s, mutated)
				if ns, n := replaceCNPhones(s, lo, hi, sess, allowCC); n > 0 {
					s = ns
					mutated = true
					mark("phones", n)
				}
			}
			if cfg.IPs && hints&hintIP != 0 {
				lo, hi := spanOrFull(bounds.ip, s, mutated)
				if ns, n := replaceIPv4s(s, lo, hi, sess, allowCC); n > 0 {
					s = ns
					mark("ips", n)
				}
			}
		}
	}

	if len(cc.customTerms) > 0 {
		ns, n := replaceLiteralTermsCompiled(s, cc, sess)
		s = ns
		mark("custom_terms", n)
	}

	if totalReplaced == 0 || !wantCats {
		return s, totalReplaced, nil
	}
	cats := make([]string, 0, len(hitSet))
	for c := range hitSet {
		cats = append(cats, c)
	}
	sort.Strings(cats)
	return s, totalReplaced, cats
}

func MaskRequestBodyWithConfig(proto wire.Protocol, body []byte, sess *Session, cfg Config) ([]byte, bool) {
	if sess == nil || len(body) == 0 {
		return body, false
	}
	cc := getCompiledConfig(cfg)
	if !cc.anyRuleEnabled {
		return body, false
	}
	prevCfg := sess.cfg
	prevCompiled := sess.compiled
	sess.cfg = nil
	sess.compiled = cc
	defer func() {
		sess.cfg = prevCfg
		sess.compiled = prevCompiled
	}()
	return maskRequestBody(proto, body, sess, true)
}

type DryRunResult struct {
	MaskedText       string   `json:"masked_text"`
	ReplacementCount int32    `json:"replacement_count"`
	CategoriesHit    []string `json:"categories_hit"`
}

func DryRun(text string, cfg Config) DryRunResult {
	reg := NewRegistry(1)
	sess := reg.NewSession("dry-run")
	defer sess.Clear()
	cc := getCompiledConfig(cfg)
	masked, count, cats := maskTextDetailedCompiled(text, sess, cc, true)
	if cats == nil {
		cats = []string{}
	}
	return DryRunResult{
		MaskedText:       masked,
		ReplacementCount: int32(count), //nolint:gosec // bounded by MaxPIITestTextBytes
		CategoriesHit:    cats,
	}
}
