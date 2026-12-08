package pii

import (
	"bytes"
	"encoding/json"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

var reIPv4 = regexp.MustCompile(`\b(?:\d{1,3}\.){3}\d{1,3}\b`)

// Config controls which built-in PII detectors run plus zero-regex literal custom/allowlist terms.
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
		IPs:         false, // Preserves backward-compatible default behavior when tenant has no custom PIIMaskingConfig.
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
	parts := strings.Split(s, ".")
	if len(parts) != 4 {
		return false
	}
	for _, p := range parts {
		if len(p) == 0 || (len(p) > 1 && p[0] == '0') {
			return false
		}
		v, err := strconv.Atoi(p)
		if err != nil || v < 0 || v > 255 {
			return false
		}
	}
	return true
}

// replaceLiteralTerms applies zero-regex literal masking longest-first, skipping allowlisted terms and issued placeholders.
func replaceLiteralTerms(s string, terms []string, cfg Config, sess *Session) (string, int) {
	if s == "" || len(terms) == 0 {
		return s, 0
	}
	sorted := make([]string, 0, len(terms))
	for _, term := range terms {
		t := strings.TrimSpace(term)
		if t == "" || cfg.isAllowlisted(t) {
			continue
		}
		sorted = append(sorted, t)
	}
	if len(sorted) == 0 {
		return s, 0
	}
	sort.SliceStable(sorted, func(i, j int) bool { return len(sorted[i]) > len(sorted[j]) })

	replaced := 0
	for _, term := range sorted {
		if !strings.Contains(s, term) {
			continue
		}
		var b strings.Builder
		b.Grow(len(s) + 32)
		i := 0
		changed := false
		for i < len(s) {
			// Skip over already-issued placeholders intact (bounded O(1) lookahead).
			if strings.HasPrefix(s[i:], placeholderPrefix) {
				start := i + len(placeholderPrefix)
				winEnd := min(len(s), start+maxPlaceholderLen+len(placeholderSuffix))
				if end := strings.Index(s[start:winEnd], placeholderSuffix); end >= 0 && end < maxPlaceholderLen {
					endIdx := start + end + len(placeholderSuffix)
					b.WriteString(s[i:endIdx])
					i = endIdx
					continue
				}
			}
			if strings.HasPrefix(s[i:], term) {
				tok := sess.placeholder("CUSTOM", term)
				b.WriteString(tok)
				i += len(term)
				replaced++
				changed = true
				continue
			}
			b.WriteByte(s[i])
			i++
		}
		if changed {
			s = b.String()
		}
	}
	return s, replaced
}

// MaskTextWithConfig runs in-memory PII masking using tenant-configured category toggles and literal terms.
func MaskTextWithConfig(s string, sess *Session, cfg Config) (string, bool) {
	masked, count, _ := maskTextDetailed(s, sess, cfg)
	return masked, count > 0
}

func maskTextDetailed(s string, sess *Session, cfg Config) (string, int, []string) {
	if sess == nil || s == "" {
		return s, 0, nil
	}
	totalReplaced := 0
	hitSet := map[string]bool{}
	mark := func(cat string, n int) {
		if n > 0 {
			totalReplaced += n
			hitSet[cat] = true
		}
	}

	hints := scanTextPIICandidates(s)
	if cfg.Emails && hints&hintEmail != 0 {
		ns, n := replaceAllMatchesFiltered(s, reEmail, "EMAIL", sess, cfg, nil)
		s = ns
		mark("emails", n)
	}
	if cfg.Secrets && hints&hintSecret != 0 {
		ns, n := replaceAllMatchesFiltered(s, reSecret, "SECRET", sess, cfg, nil)
		s = ns
		mark("secrets", n)
	}
	if cfg.NationalIDs && hints&hintCNID != 0 {
		ns, n := replaceAllMatchesFiltered(s, reCNID, "CN_ID", sess, cfg, validCNID)
		s = ns
		mark("national_ids", n)
	}
	if cfg.NationalIDs && hints&hintSSN != 0 {
		ns, n := replaceAllMatchesFiltered(s, reSSN, "SSN", sess, cfg, validSSN)
		s = ns
		mark("national_ids", n)
	}
	if cfg.CreditCards && hints&hintCard != 0 {
		ns, n := replaceCardMatchesFiltered(s, sess, cfg)
		s = ns
		mark("credit_cards", n)
	}
	if cfg.Phones && hints&hintPhone != 0 {
		ns, n := replaceAllMatchesFiltered(s, reCNPhone, "CN_PHONE", sess, cfg, nil)
		s = ns
		mark("phones", n)
	}
	if cfg.IPs && strings.ContainsRune(s, '.') {
		ns, n := replaceAllMatchesFiltered(s, reIPv4, "IP", sess, cfg, validIPv4)
		s = ns
		mark("ips", n)
	}
	if len(cfg.CustomTerms) > 0 {
		ns, n := replaceLiteralTerms(s, cfg.CustomTerms, cfg, sess)
		s = ns
		mark("custom_terms", n)
	}

	if totalReplaced == 0 {
		return s, 0, nil
	}
	cats := make([]string, 0, len(hitSet))
	for c := range hitSet {
		cats = append(cats, c)
	}
	sort.Strings(cats)
	return s, totalReplaced, cats
}

func replaceAllMatchesFiltered(s string, re *regexp.Regexp, kind string, sess *Session, cfg Config, valid func(string) bool) (string, int) {
	locs := re.FindAllStringIndex(s, -1)
	if len(locs) == 0 {
		return s, 0
	}
	var b strings.Builder
	last := 0
	count := 0
	for _, loc := range locs {
		m := s[loc[0]:loc[1]]
		if containsIssuedPlaceholder(m, sess) || cfg.isAllowlisted(m) {
			continue
		}
		if valid != nil && !valid(m) {
			continue
		}
		tok := sess.placeholder(kind, m)
		if tok == m {
			continue
		}
		if count == 0 {
			b.Grow(len(s) + 32)
		}
		b.WriteString(s[last:loc[0]])
		b.WriteString(tok)
		last = loc[1]
		count++
	}
	if count == 0 {
		return s, 0
	}
	b.WriteString(s[last:])
	return b.String(), count
}

func replaceCardMatchesFiltered(s string, sess *Session, cfg Config) (string, int) {
	locs := reCard.FindAllStringIndex(s, -1)
	if len(locs) == 0 {
		return s, 0
	}
	var b strings.Builder
	last := 0
	count := 0
	for _, loc := range locs {
		m := s[loc[0]:loc[1]]
		if containsIssuedPlaceholder(m, sess) || cfg.isAllowlisted(m) {
			continue
		}
		var rep string
		matched := false
		if validCard(m) {
			if tok := sess.placeholder("CARD", m); tok != m {
				rep = tok
				matched = true
			}
		} else {
			for i := len(m) - 1; i > 0; i-- {
				if m[i] != ' ' && m[i] != '-' {
					continue
				}
				sub := m[:i]
				if !cfg.isAllowlisted(sub) && validCard(sub) {
					if tok := sess.placeholder("CARD", sub); tok != sub {
						rep = tok + m[i:]
						matched = true
					}
					break
				}
			}
		}
		if !matched {
			continue
		}
		if count == 0 {
			b.Grow(len(s) + 32)
		}
		b.WriteString(s[last:loc[0]])
		b.WriteString(rep)
		last = loc[1]
		count++
	}
	if count == 0 {
		return s, 0
	}
	b.WriteString(s[last:])
	return b.String(), count
}

// MaskRequestBodyWithConfig applies tenant-configured PII masking to a request JSON payload.
func MaskRequestBodyWithConfig(proto wire.Protocol, body []byte, sess *Session, cfg Config) ([]byte, bool) {
	if sess == nil || len(body) == 0 {
		return body, false
	}
	// Fast path only when default config (no IPs/custom_terms) and raw prefilter sees no built-in candidates.
	if !cfg.IPs && len(cfg.CustomTerms) == 0 && !scanRawBodyPIICandidates(body) {
		return body, false
	}
	var root map[string]any
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if err := dec.Decode(&root); err != nil || root == nil {
		return body, false
	}
	prev := sess.cfg
	sess.cfg = &cfg
	defer func() { sess.cfg = prev }()
	changed := maskRootByProtocol(proto, root, sess)
	if !changed {
		return body, false
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(root); err != nil {
		return body, false
	}
	out := bytes.TrimRight(buf.Bytes(), "\n")
	return out, true
}

type DryRunResult struct {
	MaskedText       string   `json:"masked_text"`
	ReplacementCount int32    `json:"replacement_count"`
	CategoriesHit    []string `json:"categories_hit"`
}

// DryRun evaluates PII masking purely in memory and wipes ephemeral session key/mappings before returning.
func DryRun(text string, cfg Config) DryRunResult {
	reg := NewRegistry(1)
	sess := reg.NewSession("dry-run")
	defer sess.Clear()
	masked, count, cats := maskTextDetailed(text, sess, cfg)
	if cats == nil {
		cats = []string{}
	}
	return DryRunResult{
		MaskedText:       masked,
		ReplacementCount: int32(count), //nolint:gosec // bounded by MaxPIITestTextBytes
		CategoriesHit:    cats,
	}
}
