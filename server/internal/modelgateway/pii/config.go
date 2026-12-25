package pii

import (
	"bytes"
	"slices"
	"sort"
	"strings"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

var jsonEscapedSlashBytes = []byte(`\/`)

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
	anySlashTerm    bool
	needBuiltinScan bool
	anyRuleEnabled  bool
	hasAllowlist    bool
}

func compileCustomTerm(t string) (compiledCustomTerm, bool) {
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
		}, hasSlash
	}
	var buf []byte
	buf = make([]byte, 0, len(t)+8)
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
				}, hasSlash
			}
			buf = append(buf, c)
		}
	}
	return compiledCustomTerm{
		raw:       t,
		jsonBytes: buf,
	}, hasSlash
}

func compileConfig(cfg Config) compiledConfig {
	cc := compiledConfig{
		cfg: cfg,
		needBuiltinScan: cfg.Emails || cfg.Phones || cfg.IPs ||
			cfg.Secrets || cfg.CreditCards || cfg.NationalIDs,
	}
	for _, a := range cfg.AllowlistTerms {
		if a != "" {
			cc.hasAllowlist = true
			break
		}
	}
	if len(cfg.CustomTerms) > 0 {
		terms := make([]compiledCustomTerm, 0, len(cfg.CustomTerms))
		for _, term := range cfg.CustomTerms {
			t := strings.TrimSpace(term)
			if t == "" || (cc.hasAllowlist && cfg.isAllowlisted(t)) {
				continue
			}
			dup := false
			for j := range terms {
				if terms[j].raw == t {
					dup = true
					break
				}
			}
			if dup {
				continue
			}
			ct, hasSlash := compileCustomTerm(t)
			if hasSlash {
				cc.anySlashTerm = true
			}
			terms = append(terms, ct)
		}
		if len(terms) > 1 {
			sort.SliceStable(terms, func(i, j int) bool { return len(terms[i].raw) > len(terms[j].raw) })
		}
		cc.customTerms = terms
	}
	cc.anyRuleEnabled = cc.needBuiltinScan || len(cc.customTerms) > 0
	return cc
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
		for i := range cc.customTerms {
			ct := &cc.customTerms[i]
			if ct.onlyEscape {
				continue
			}
			if bytes.Contains(b, ct.jsonBytes) {
				return true
			}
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

func replaceLiteralTermsCompiled(s string, terms []compiledCustomTerm, sess *Session) (string, int) {
	if s == "" || len(terms) == 0 {
		return s, 0
	}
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

func MaskTextWithConfig(s string, sess *Session, cfg Config) (string, bool) {
	cc := compileConfig(cfg)
	masked, count, _ := maskTextDetailedCompiled(s, sess, &cc, false)
	return masked, count > 0
}

func maskTextDetailedCompiled(s string, sess *Session, cc *compiledConfig, wantCats bool) (string, int, []string) {
	if sess == nil || s == "" || !cc.anyRuleEnabled {
		return s, 0, nil
	}
	cfg := cc.cfg
	var allowCfg *Config
	if cc.hasAllowlist {
		allowCfg = &cc.cfg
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
				if ns, n := replaceEmails(s, lo, hi, sess, allowCfg); n > 0 {
					s = ns
					mutated = true
					mark("emails", n)
				}
			}
			if cfg.Secrets && hints&hintSecret != 0 {
				lo, hi := spanOrFull(bounds.secret, s, mutated)
				if ns, n := replaceSecrets(s, hints, lo, hi, sess, allowCfg); n > 0 {
					s = ns
					mutated = true
					mark("secrets", n)
				}
			}
			if cfg.NationalIDs && hints&hintCNID != 0 {
				lo, hi := spanOrFull(bounds.cnid, s, mutated)
				if ns, n := replaceCNIDs(s, lo, hi, sess, allowCfg); n > 0 {
					s = ns
					mutated = true
					mark("national_ids", n)
				}
			}
			if cfg.NationalIDs && hints&hintSSN != 0 {
				lo, hi := spanOrFull(bounds.ssn, s, mutated)
				if ns, n := replaceSSNs(s, lo, hi, sess, allowCfg); n > 0 {
					s = ns
					mutated = true
					mark("national_ids", n)
				}
			}
			if cfg.CreditCards && hints&hintCard != 0 {
				lo, hi := spanOrFull(bounds.card, s, mutated)
				if ns, n := replaceCards(s, lo, hi, sess, allowCfg); n > 0 {
					s = ns
					mutated = true
					mark("credit_cards", n)
				}
			}
			if cfg.Phones && hints&hintPhone != 0 {
				lo, hi := spanOrFull(bounds.phone, s, mutated)
				if ns, n := replaceCNPhones(s, lo, hi, sess, allowCfg); n > 0 {
					s = ns
					mutated = true
					mark("phones", n)
				}
			}
			if cfg.IPs && hints&hintIP != 0 {
				lo, hi := spanOrFull(bounds.ip, s, mutated)
				if ns, n := replaceIPv4s(s, lo, hi, sess, allowCfg); n > 0 {
					s = ns
					mark("ips", n)
				}
			}
		}
	}

	if len(cc.customTerms) > 0 {
		ns, n := replaceLiteralTermsCompiled(s, cc.customTerms, sess)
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
	cc := compileConfig(cfg)
	if !cc.anyRuleEnabled {
		return body, false
	}
	prevCfg := sess.cfg
	prevCompiled := sess.compiled
	sess.cfg = nil
	sess.compiled = &cc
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
	cc := compileConfig(cfg)
	masked, count, cats := maskTextDetailedCompiled(text, sess, &cc, true)
	if cats == nil {
		cats = []string{}
	}
	return DryRunResult{
		MaskedText:       masked,
		ReplacementCount: int32(count), //nolint:gosec // bounded by MaxPIITestTextBytes
		CategoriesHit:    cats,
	}
}
