package domain

import (
	"encoding/json"
	"fmt"
	"regexp"
	"regexp/syntax"
	"strings"
	"unicode"
)

type InstanceLogSettings struct {
	RedactSecrets bool `json:"redact_secrets"`
}

func ParseInstanceLogSettings(raw []byte) (InstanceLogSettings, error) {
	var s InstanceLogSettings
	if len(raw) == 0 {
		return s, nil
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		return InstanceLogSettings{}, fmt.Errorf("parse instance log settings: %w", err)
	}
	return s, nil
}

func (s InstanceLogSettings) JSON() []byte {
	raw, _ := json.Marshal(s)
	return raw
}

const RedactedMarker = "[REDACTED]"

// 匹配单词边界或 URL 编码字节（如 %3Dsk- 无 \b），作为第 1 分组保留。
const tokenPrefix = `(\b|%[0-9A-Fa-f]{2})` //nolint:gosec // G101: a regular expression, not a credential

func tok(pattern string) *regexp.Regexp { return regexp.MustCompile(tokenPrefix + `(` + pattern + `)`) }

const secretAssignmentNames = `[A-Za-z0-9_.\-]*(?:password|passwd|passphrase|secret|secret[_\-]?access[_\-]?key|api[_\-]?key|access[_\-]?token|auth[_\-]?token|refresh[_\-]?token|private[_\-]?key)` //nolint:gosec // G101: key names of a regular expression, not a credential

// 仅匹配有前缀/结构/键名的已知密钥（防误伤长 ID）；带分组模式仅替换第 2 分组，保留第 1/3 分组。
var logSecretPatterns = []secretPattern{
	{re: tok(`sk-[A-Za-z0-9][A-Za-z0-9_\-]{19,}`), anchors: []string{"sk-"}, stops: &tokenStops},
	{
		re:      tok(`gh[pousr]_[A-Za-z0-9]{30,}|github_pat_[A-Za-z0-9_]{30,}`),
		anchors: []string{"ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_"}, stops: &tokenStops,
	},
	{re: tok(`glpat-[A-Za-z0-9_\-]{20,}`), anchors: []string{"glpat-"}, stops: &tokenStops},
	{re: regexp.MustCompile(tokenPrefix + `((?:AKIA|ASIA)[0-9A-Z]{16})\b`), anchors: []string{"AKIA", "ASIA"}, stops: &tokenStops},
	{re: tok(`AIza[0-9A-Za-z_\-]{35}`), anchors: []string{"AIza"}, stops: &tokenStops},
	{re: tok(`xox[abposr]-[A-Za-z0-9\-]{10,}`), anchors: []string{"xox"}, stops: &tokenStops},
	{re: tok(`hf_[A-Za-z0-9]{30,}`), anchors: []string{"hf_"}, stops: &tokenStops},
	{re: tok(`eyJ[A-Za-z0-9_\-]{8,}\.eyJ[A-Za-z0-9_\-]{8,}\.[A-Za-z0-9_\-]{8,}`), anchors: []string{"eyJ"}, stops: &tokenStops},
	{re: tok(`ogvk\.[A-Za-z0-9_]+\.[A-Za-z0-9_\-]{20,}`), anchors: []string{"ogvk."}, stops: &tokenStops},
	{
		re:      tok(`og(?:t|r|i|n|s|sa|v)_[A-Za-z0-9_\-]{20,}`),
		anchors: []string{"ogt_", "ogr_", "ogi_", "ogn_", "ogs_", "ogsa_", "ogv_"}, stops: &tokenStops,
	},
	{re: regexp.MustCompile(tokenPrefix + `(npm_[A-Za-z0-9]{36})\b`), anchors: []string{"npm_"}, stops: &tokenStops},
	{re: regexp.MustCompile(`(_authToken\s*=\s*)([^\s"']+)`), anchors: []string{"_authToken"}, requires: "="},
	{
		re:      regexp.MustCompile(`(?i)(\b(?:bearer|basic)\s+)([A-Za-z0-9._~+/\-]{16,}=*)`),
		anchors: []string{"bearer", "basic"}, fold: true, stops: stopsExcept(reSpace + `._~+/-=`),
	},
	// 须排在 Bearer/Basic 之后，且跳过已替换为 [REDACTED] 的值。
	{
		re:      regexp.MustCompile(`(?i)(\bauthorization["']?\s*[:=]\s*["']?(?:[A-Za-z][A-Za-z0-9\-]*\s+)?)([A-Za-z0-9._~+/\-]{16,}=*)`),
		anchors: []string{"authorization"}, fold: true, stops: stopsExcept(reSpace + `"':=._~+/-`),
	},
	{
		re:      regexp.MustCompile(`(?i)((?:aws_?)?secret_?access_?key["']?\s*[:=]\s*["']?)([A-Za-z0-9/+=]{40})`),
		anchors: []string{"secret"}, fold: true, stops: stopsExcept(reSpace + `"':=/+`),
	},
	// 跳过 "[" 开头的值，避免重复匹配 [REDACTED]。
	{
		re:      regexp.MustCompile(`(?i)(\b` + secretAssignmentNames + `\s*=\s*["']?)([^\s"'&,;\[][^\s"'&,;]*)`),
		anchors: secretAssignmentAnchors, fold: true, requires: "=", segment: assignmentSegment,
	},
	{
		re:      regexp.MustCompile(`(?i)("` + secretAssignmentNames + `"\s*:\s*")((?:[^"\\\[]|\\.)(?:[^"\\]|\\.)*)`),
		anchors: secretAssignmentAnchors, fold: true, requires: `"`, segment: jsonAssignmentSegment,
	},
	{re: regexp.MustCompile(`(\b[A-Za-z][A-Za-z0-9+.\-]*://[^/\s:@]+:)([^/\s@]+)(@)`), anchors: []string{"://"}, requires: "@", stops: &spaceStops},
	// 同行替换至结束行，无结束行则替至行尾并由 RedactLines 跨行接续。
	{re: pemPrivateKey, anchors: []string{"PRIVATE KEY-----"}},
}

// secretAssignmentNames 每个键名都须包含以下子串之一，否则快速路径会漏检。
var secretAssignmentAnchors = []string{"pass", "secret", "token", "api", "private"}

// anchors/stops/segment/requires 仅为等价加速，结果须与整行运行 re 完全一致（stops 必为非单词字节以保 \b 语义）。
// fold 模式下遇 Unicode 折叠字符 ſ（U+017F）/ K（U+212A）须退回整行匹配。
type secretPattern struct {
	re       *regexp.Regexp
	anchors  []string
	fold     bool
	requires string
	stops    *byteSet
	segment  func(line string, at int) (from, to int)
	minLen   int
}

const maxAnchors = 8

func init() {
	for i := range logSecretPatterns {
		p := &logSecretPatterns[i]
		if len(p.anchors) == 0 || len(p.anchors) > maxAnchors {
			panic(fmt.Sprintf("log secret pattern %d: %d anchors", i, len(p.anchors)))
		}
		p.minLen = minMatchLen(mustParse(p.re.String()).Simplify())
		if p.stops != nil {
			p.segment = p.stops.segment
		}
		if p.fold {
			for j, a := range p.anchors {
				p.anchors[j] = strings.ToLower(a)
			}
		}
	}
}

var tokenStops = func() (t byteSet) {
	for c := range t {
		t[c] = !isWordByte(byte(c)) && !strings.ContainsRune("-.%", rune(c))
	}
	return t
}()

const reSpace = " \t\n\f\r"

var spaceStops = func() (t byteSet) {
	for _, c := range []byte(reSpace) {
		t[c] = true
	}
	return t
}()

// 仅限 fold 模式无 ſ/K 时使用（此时字符类仅含 ASCII）。
func stopsExcept(allowed string) *byteSet {
	var t byteSet
	for c := range t {
		t[c] = !isWordByte(byte(c)) && !strings.ContainsRune(allowed, rune(c))
	}
	return &t
}

func isWordByte(c byte) bool {
	return c == '_' || '0' <= c && c <= '9' || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z'
}

func isSpaceByte(c byte) bool { return spaceStops[c] }

type byteSet [256]bool

func (t *byteSet) segment(line string, at int) (from, to int) {
	from, to = at, at
	for from > 0 && !t[line[from-1]] {
		from--
	}
	for to < len(line) && !t[line[to]] {
		to++
	}
	return from, to
}

// 按 name=value 语法切段：&/,/; 永不出现，空白仅邻 "="，引号仅在 "=" 后，其余位置视为分隔。
func assignmentSegment(line string, at int) (from, to int) {
	prev := byte(0)
	for to = at; to < len(line); {
		switch c := line[to]; {
		case isSpaceByte(c):
			end := to
			for end < len(line) && isSpaceByte(line[end]) {
				end++
			}
			if prev != '=' && (end == len(line) || line[end] != '=') {
				goto left
			}
			to = end
		case c == '"' || c == '\'':
			if prev != '=' {
				goto left
			}
			prev = c
			to++
		case c == '&' || c == ',' || c == ';':
			goto left
		default:
			prev = c
			to++
		}
	}
left:
	for from = at; from > 0; {
		switch c := line[from-1]; {
		case isSpaceByte(c):
			start := from - 1
			for start > 0 && isSpaceByte(line[start-1]) {
				start--
			}
			if (start == 0 || line[start-1] != '=') && line[from] != '=' {
				return from, to
			}
			from = start
		case c == '"' || c == '\'':
			i := from - 1
			for i > 0 && isSpaceByte(line[i-1]) {
				i--
			}
			if i == 0 || line[i-1] != '=' {
				return from, to
			}
			from--
		case c == '&' || c == ',' || c == ';':
			return from, to
		default:
			from--
		}
	}
	return from, to
}

// JSON 键名命中 secretAssignmentSuffixes 时返回起引号至行尾（模式以引号开头不看左侧上下文，与整行等价）。
func jsonAssignmentSegment(line string, at int) (from, to int) {
	start, end := at, at
	for start > 0 && isNameByte(line[start-1]) {
		start--
	}
	for end < len(line) && isNameByte(line[end]) {
		end++
	}
	if start == 0 || line[start-1] != '"' || end == len(line) || line[end] != '"' {
		return end, end
	}
	name := lowerASCII(line[start:end])
	for _, suffix := range secretAssignmentSuffixes {
		if strings.HasSuffix(name, suffix) {
			return start - 1, len(line)
		}
	}
	return end, end
}

// secretAssignmentNames 每个键名都须以以下后缀之一结尾，否则 JSON 快速路径漏检。
var secretAssignmentSuffixes = []string{"password", "passwd", "passphrase", "secret", "key", "token"}

func isNameByte(c byte) bool { return isWordByte(c) || c == '.' || c == '-' }

var asciiFoldRunes = func() (out []string) {
	for r := 'a'; r <= 'z'; r++ {
		for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
			if f > unicode.MaxASCII {
				out = append(out, string(f))
			}
		}
	}
	return out
}()

func hasASCIIFoldRune(line string) bool {
	for _, r := range asciiFoldRunes {
		if strings.Contains(line, r) {
			return true
		}
	}
	return false
}

// 仅转 ASCII 大写（切勿用 strings.ToLower），保证与原串字节偏移一一对应。
func lowerASCII(line string) string {
	i := strings.IndexFunc(line, func(r rune) bool { return 'A' <= r && r <= 'Z' })
	if i < 0 {
		return line
	}
	var b strings.Builder
	b.Grow(len(line))
	b.WriteString(line[:i])
	for ; i < len(line); i++ {
		c := line[i]
		if 'A' <= c && c <= 'Z' {
			c += 'a' - 'A'
		}
		b.WriteByte(c)
	}
	return b.String()
}

type foldView struct {
	ready    bool
	lower    string
	foldRune bool // line 含 ſ / K
}

func (v *foldView) get(line string) *foldView {
	if !v.ready {
		*v = foldView{ready: true, lower: lowerASCII(line), foldRune: hasASCIIFoldRune(line)}
	}
	return v
}

func (p *secretPattern) redact(line string, fv *foldView, n *int) (_ string, changed bool) {
	if len(line) < p.minLen || p.requires != "" && !strings.Contains(line, p.requires) {
		return line, false
	}
	haystack, whole := line, false
	if p.fold {
		v := fv.get(line)
		haystack, whole = v.lower, v.foldRune
	}
	segment := p.segment
	if whole {
		segment = nil
	}
	var b strings.Builder
	last := 0 // line 中已写入 b 的位置
	var next [maxAnchors]int
	for i := range next {
		next[i] = -2 // 尚未查找
	}
	for pos := 0; pos < len(line); {
		at := -1
		if whole {
			at = 0
		}
		for i, a := range p.anchors {
			if whole {
				break
			}
			if next[i] == -1 {
				continue
			}
			if next[i] < pos {
				j := strings.Index(haystack[pos:], a)
				if j < 0 {
					next[i] = -1
					continue
				}
				next[i] = pos + j
			}
			if at < 0 || next[i] < at {
				at = next[i]
			}
		}
		if at < 0 {
			break
		}
		from, to := 0, len(line)
		if segment != nil {
			from, to = segment(line, at)
		}
		if to-from >= p.minLen {
			for _, loc := range p.re.FindAllStringSubmatchIndex(line[from:to], -1) {
				s, e := loc[0], loc[1]
				if len(loc) >= 6 {
					s, e = loc[4], loc[5]
				}
				if s < 0 || strings.HasPrefix(line[from+s:from+e], placeholderPrefix) {
					continue
				}
				b.WriteString(line[last : from+s])
				b.WriteString(RedactedMarker)
				last = from + e
				*n++
			}
		}
		if segment == nil {
			break
		}
		pos = to
	}
	if b.Len() == 0 {
		return line, false
	}
	b.WriteString(line[last:])
	return b.String(), true
}

func minMatchLen(re *syntax.Regexp) int {
	switch re.Op {
	case syntax.OpLiteral:
		return len(re.Rune)
	case syntax.OpCharClass, syntax.OpAnyChar, syntax.OpAnyCharNotNL:
		return 1
	case syntax.OpCapture, syntax.OpPlus:
		return minMatchLen(re.Sub[0])
	case syntax.OpRepeat:
		return re.Min * minMatchLen(re.Sub[0])
	case syntax.OpConcat:
		n := 0
		for _, sub := range re.Sub {
			n += minMatchLen(sub)
		}
		return n
	case syntax.OpAlternate:
		n := -1
		for _, sub := range re.Sub {
			if m := minMatchLen(sub); n < 0 || m < n {
				n = m
			}
		}
		return max(n, 0)
	default:
		return 0
	}
}

func mustParse(expr string) *syntax.Regexp {
	re, err := syntax.Parse(expr, syntax.Perl)
	if err != nil {
		panic(err)
	}
	return re
}

var pemPrivateKey = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?(?:-----END [A-Z0-9 ]*PRIVATE KEY-----|$)`)

var pemPrivateKeyEnd = regexp.MustCompile(`-----END [A-Z0-9 ]*PRIVATE KEY-----`)

func pemOpen(line string) bool {
	if !strings.Contains(line, "PRIVATE KEY-----") {
		return false
	}
	locs := pemBegin.FindAllStringIndex(line, -1)
	if len(locs) == 0 {
		return false
	}
	return !pemPrivateKeyEnd.MatchString(line[locs[len(locs)-1][1]:])
}

var pemBegin = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----`)

func RedactLines(lines []string) int {
	total := 0
	inPEM := false
	for i, line := range lines {
		if inPEM {
			if loc := pemPrivateKeyEnd.FindStringIndex(line); loc != nil {
				rest, n := RedactSecrets(line[loc[1]:])
				lines[i] = RedactedMarker + rest
				total += n
				inPEM = pemOpen(line[loc[1]:])
				continue
			}
			lines[i] = RedactedMarker
			continue
		}
		open := pemOpen(line)
		var n int
		lines[i], n = RedactSecrets(line)
		total += n
		inPEM = open
	}
	return total
}

func RedactSecrets(line string) (string, int) {
	n := 0
	var fv foldView
	for i := range logSecretPatterns {
		var changed bool
		if line, changed = logSecretPatterns[i].redact(line, &fv, &n); changed {
			fv = foldView{}
		}
	}
	return line, n
}

// 凭据代换占位符非真实密钥，刻意跳过脱敏以便排障。
const placeholderPrefix = "og-ph-"
