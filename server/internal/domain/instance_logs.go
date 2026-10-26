package domain

import (
	"encoding/json"
	"fmt"
	"regexp"
	"regexp/syntax"
	"strings"
	"unicode"
)

// InstanceLogSettings 是平台的实例日志设置（platform_settings.instance_logs，第 228 项）。零值即默认值：日志按 R12 原样返回。
type InstanceLogSettings struct {
	// RedactSecrets 在返回实例日志前替换格式已知的 Key 与令牌（RedactSecrets），只是尽力而为的额外一层。
	RedactSecrets bool `json:"redact_secrets"`
}

// ParseInstanceLogSettings 解析存储的设置，缺少的键取默认值。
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

// JSON 返回存储用的 JSON。
func (s InstanceLogSettings) JSON() []byte {
	raw, _ := json.Marshal(s) // 只含基本类型字段，不会失败
	return raw
}

// RedactedMarker 替换日志中识别出的密钥。
const RedactedMarker = "[REDACTED]"

// tokenPrefix 是固定前缀格式之前允许的位置：单词边界，或紧跟在 URL 编码的字符（如 key%3Dsk-…）之后（第 333 项）——%3D 的
// "D" 与前缀之间没有单词边界。作为第一个分组保留在输出中。
const tokenPrefix = `(\b|%[0-9A-Fa-f]{2})` //nolint:gosec // G101: a regular expression, not a credential

// tok 编译带固定前缀的格式：第一个分组是 tokenPrefix（保留），第二个分组是密钥。
func tok(pattern string) *regexp.Regexp { return regexp.MustCompile(tokenPrefix + `(` + pattern + `)`) }

// secretAssignmentNames 是通用赋值规则识别的键名结尾（db_password=、"client_secret":、AWS_SECRET_ACCESS_KEY= 等）。
const secretAssignmentNames = `[A-Za-z0-9_.\-]*(?:password|passwd|passphrase|secret|secret[_\-]?access[_\-]?key|api[_\-]?key|access[_\-]?token|auth[_\-]?token|refresh[_\-]?token|private[_\-]?key)` //nolint:gosec // G101: key names of a regular expression, not a credential

// logSecretPatterns 是格式已知的 Key 与令牌（第 228、333 项）。只认带固定前缀、固定结构或明确键名的格式，避免把普通的长 ID、摘要误判为
// 密钥；格式未知的密钥挡不住。带分组的模式只替换第二个分组（保留 "Bearer " 之类的前缀与 URL 的 "@" 之后部分，便于排障）。全部是 RE2
// （线性时间，没有回溯）。
//
// 每条模式另带只用于加速、不改变结果的信息（见 secretPattern）：一个匹配必然包含的字面量锚点，以及匹配中不可能出现的分隔字符——
// 正则只在含锚点的分段上运行，日志行通常一条正则都不用跑。
var logSecretPatterns = []secretPattern{
	// Anthropic、OpenAI（含 sk-proj- / sk-svcacct- / sk-admin-）以及沿用 sk- 前缀的兼容供应商。
	{re: tok(`sk-[A-Za-z0-9][A-Za-z0-9_\-]{19,}`), anchors: []string{"sk-"}, stops: &tokenStops},
	// GitHub 令牌。
	{
		re:      tok(`gh[pousr]_[A-Za-z0-9]{30,}|github_pat_[A-Za-z0-9_]{30,}`),
		anchors: []string{"ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_"}, stops: &tokenStops,
	},
	// GitLab 个人令牌。
	{re: tok(`glpat-[A-Za-z0-9_\-]{20,}`), anchors: []string{"glpat-"}, stops: &tokenStops},
	// AWS 访问密钥 ID。
	{re: regexp.MustCompile(tokenPrefix + `((?:AKIA|ASIA)[0-9A-Z]{16})\b`), anchors: []string{"AKIA", "ASIA"}, stops: &tokenStops},
	// Google API Key。
	{re: tok(`AIza[0-9A-Za-z_\-]{35}`), anchors: []string{"AIza"}, stops: &tokenStops},
	// Slack 令牌。
	{re: tok(`xox[abposr]-[A-Za-z0-9\-]{10,}`), anchors: []string{"xox"}, stops: &tokenStops},
	// Hugging Face 令牌。
	{re: tok(`hf_[A-Za-z0-9]{30,}`), anchors: []string{"hf_"}, stops: &tokenStops},
	// JWT（三段 base64url，前两段以 eyJ 开头）。
	{re: tok(`eyJ[A-Za-z0-9_\-]{8,}\.eyJ[A-Za-z0-9_\-]{8,}\.[A-Za-z0-9_\-]{8,}`), anchors: []string{"eyJ"}, stops: &tokenStops},
	// OpenGent 的模型 API Key（ogvk.<key_id>.<secret>）与不透明令牌（ogt_、ogr_、ogi_、ogn_、ogs_、ogsa_、ogv_）。
	{re: tok(`ogvk\.[A-Za-z0-9_]+\.[A-Za-z0-9_\-]{20,}`), anchors: []string{"ogvk."}, stops: &tokenStops},
	{
		re:      tok(`og(?:t|r|i|n|s|sa|v)_[A-Za-z0-9_\-]{20,}`),
		anchors: []string{"ogt_", "ogr_", "ogi_", "ogn_", "ogs_", "ogsa_", "ogv_"}, stops: &tokenStops,
	},
	// npm 令牌与 .npmrc 的 _authToken。
	{re: regexp.MustCompile(tokenPrefix + `(npm_[A-Za-z0-9]{36})\b`), anchors: []string{"npm_"}, stops: &tokenStops},
	{re: regexp.MustCompile(`(_authToken\s*=\s*)([^\s"']+)`), anchors: []string{"_authToken"}, requires: "="},
	// Authorization 头里的 Bearer / Basic 凭据（任意格式）。
	{
		re:      regexp.MustCompile(`(?i)(\b(?:bearer|basic)\s+)([A-Za-z0-9._~+/\-]{16,}=*)`),
		anchors: []string{"bearer", "basic"}, fold: true, stops: stopsExcept(reSpace + `._~+/-=`),
	},
	// Authorization 头的其他写法：Token / Digest / ApiKey 等方案或没有方案（第 333 项）；已替换的 Bearer / Basic 不再匹配。
	{
		re:      regexp.MustCompile(`(?i)(\bauthorization["']?\s*[:=]\s*["']?(?:[A-Za-z][A-Za-z0-9\-]*\s+)?)([A-Za-z0-9._~+/\-]{16,}=*)`),
		anchors: []string{"authorization"}, fold: true, stops: stopsExcept(reSpace + `"':=._~+/-`),
	},
	// AWS Secret Access Key（环境变量、凭据文件与 JSON 中的 aws_secret_access_key / SecretAccessKey 后的 40 个字符，第 333 项）。
	{
		re:      regexp.MustCompile(`(?i)((?:aws_?)?secret_?access_?key["']?\s*[:=]\s*["']?)([A-Za-z0-9/+=]{40})`),
		anchors: []string{"secret"}, fold: true, stops: stopsExcept(reSpace + `"':=/+`),
	},
	// 通用的密码 / 密钥赋值（第 333 项）：name=value（值到空白、引号、&、逗号或分号为止）与 JSON 的 "name": "value"。
	// 值以 "[" 开头时不匹配（已被前面的规则替换为标记）。
	{
		re:      regexp.MustCompile(`(?i)(\b` + secretAssignmentNames + `\s*=\s*["']?)([^\s"'&,;\[][^\s"'&,;]*)`),
		anchors: secretAssignmentAnchors, fold: true, requires: "=", segment: assignmentSegment,
	},
	{
		re:      regexp.MustCompile(`(?i)("` + secretAssignmentNames + `"\s*:\s*")((?:[^"\\\[]|\\.)(?:[^"\\]|\\.)*)`),
		anchors: secretAssignmentAnchors, fold: true, requires: `"`, segment: jsonAssignmentSegment,
	},
	// URL 中的密码（scheme://user:password@host）。
	{re: regexp.MustCompile(`(\b[A-Za-z][A-Za-z0-9+.\-]*://[^/\s:@]+:)([^/\s@]+)(@)`), anchors: []string{"://"}, requires: "@", stops: &spaceStops},
	// PEM 私钥块：同一行内（JSON 中以 \n 转义的整块）替换到结束行为止；没有结束行时替换到行尾，后续行由 RedactLines 继续替换。
	{re: pemPrivateKey, anchors: []string{"PRIVATE KEY-----"}},
}

// secretAssignmentAnchors 是 secretAssignmentNames 中每个键名都包含的字面量之一（忽略大小写）。
var secretAssignmentAnchors = []string{"pass", "secret", "token", "api", "private"}

// secretPattern 是一条脱敏模式。anchors、stops、segment 只用于跳过不可能匹配的部分，结果与在整行上运行 re 完全相同：
//   - 任何匹配都包含 anchors 之一（fold 时按 ASCII 忽略大小写比较）；没有锚点的行或分段不跑正则。
//   - stops 标记的字节不会出现在任何匹配中，且都不是单词字符（\b 只看 ASCII 单词字符），所以匹配不会跨过它们，
//     在两个 stop 之间的分段上运行正则与在整行上运行结果一致（分段两端的 \b 判断不变）。
//   - segment(line, at) 返回锚点 at 所在的分段（由 stops 生成，或是依赖上下文的同类规则）；分段之外、下一个分段之前没有匹配，
//     空分段表示此处没有匹配。
//   - 任何匹配都包含 requires（不为空时）；行中没有它时整条模式跳过。
//   - 都没有设置时在整行上运行。
//
// fold 模式在 Unicode 下忽略大小写：ASCII 字母还会匹配 ſ（U+017F）与 K（U+212A），这类行退回在整行上运行。
type secretPattern struct {
	re       *regexp.Regexp
	anchors  []string
	fold     bool
	requires string
	stops    *byteSet
	segment  func(line string, at int) (from, to int)
	minLen   int // 匹配的最短字节数，由 re 计算
}

// maxAnchors 是一条模式最多的锚点数（redact 用定长数组记录每个锚点的下一个位置）。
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

// tokenStops 是固定前缀格式（tokenPrefix + 令牌字符）的分隔字节：[A-Za-z0-9_.%-] 以外的所有字节（含非 ASCII）。
var tokenStops = func() (t byteSet) {
	for c := range t {
		t[c] = !isWordByte(byte(c)) && !strings.ContainsRune("-.%", rune(c))
	}
	return t
}()

// reSpace 是 RE2 的 \s。
const reSpace = " \t\n\f\r"

// spaceStops 是 reSpace 中的字节。
var spaceStops = func() (t byteSet) {
	for _, c := range []byte(reSpace) {
		t[c] = true
	}
	return t
}()

// stopsExcept 返回把 ASCII 单词字符与 allowed 以外的所有字节都当作分隔的表（只用于 fold 模式：没有 ſ / K 时，这些模式的
// 字符类只含 ASCII）。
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

// byteSet 是按字节值索引的集合。
type byteSet [256]bool

// segment 返回 at 所在、两侧以 t 中的字节（或行首、行尾）为界的分段。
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

// assignmentSegment 是通用 name=value 赋值模式的分段：匹配里不会出现 &、逗号、分号；空白只出现在 "=" 两侧（紧挨 "=" 的空白串）；
// 引号只出现在 "=" 与可选空白之后。其他位置的这些字节（都不是单词字符）是分隔。
func assignmentSegment(line string, at int) (from, to int) {
	// 向右：prev 是最近的非空白字节。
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

// jsonAssignmentSegment 是 JSON "name": "value" 赋值模式的分段：匹配从键名前的引号开始，键名是两个引号之间的整段
// [A-Za-z0-9_.-]，以某个键名（secretAssignmentNames）结尾。锚点所在的键名不满足时返回空分段（此处没有匹配，从键名之后继续）；
// 满足时返回从该引号到行尾——更早的位置不会有匹配（匹配的键名包含锚点），模式以字面量引号开头、不看左侧上下文，在行尾部分上
// 运行与在整行上运行结果一致。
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

// secretAssignmentSuffixes 是 secretAssignmentNames 中每个键名的结尾之一（小写）。
var secretAssignmentSuffixes = []string{"password", "passwd", "passphrase", "secret", "key", "token"}

// isNameByte 报告 c 是否属于 secretAssignmentNames 的键名字符 [A-Za-z0-9_.-]。
func isNameByte(c byte) bool { return isWordByte(c) || c == '.' || c == '-' }

// asciiFoldRunes 是在 Unicode 忽略大小写时与 ASCII 字母等价的非 ASCII 字符（ſ、K），按 regexp 使用的 unicode.SimpleFold 计算。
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

// lowerASCII 把 ASCII 大写字母转为小写，其他字节不变（与 line 的字节位置一一对应）。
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

// foldView 是 fold 模式共用的、按需计算的行信息；行被替换后重置。
type foldView struct {
	ready    bool
	lower    string // lowerASCII(line)
	foldRune bool   // line 含 ſ / K
}

func (v *foldView) get(line string) *foldView {
	if !v.ready {
		*v = foldView{ready: true, lower: lowerASCII(line), foldRune: hasASCIIFoldRune(line)}
	}
	return v
}

// redact 在 line 上应用本模式，n 累加替换次数；changed 报告 line 是否被替换过。
func (p *secretPattern) redact(line string, fv *foldView, n *int) (_ string, changed bool) {
	if len(line) < p.minLen || p.requires != "" && !strings.Contains(line, p.requires) {
		return line, false
	}
	// 锚点在 haystack 中查找：fold 模式用按 ASCII 转小写的行（字节位置不变）；遇到 ſ / K 时退回整行运行，ASCII 锚点与分隔表都不再可靠。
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
				// 没有分组时替换整个匹配；有分组时只替换第二个分组（第一个、第三个分组保留）。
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

// minMatchLen 返回 re 的匹配至少包含的字节数（每个字符按 1 字节计，是下界）。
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
	default: // 空匹配、锚点、\b、*、?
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

// pemPrivateKey 匹配 PEM 私钥的起始行到结束行（同一行内）或行尾。
var pemPrivateKey = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?(?:-----END [A-Z0-9 ]*PRIVATE KEY-----|$)`)

// pemPrivateKeyEnd 匹配 PEM 私钥的结束行。
var pemPrivateKeyEnd = regexp.MustCompile(`-----END [A-Z0-9 ]*PRIVATE KEY-----`)

// pemOpen 报告 line（替换前）是否以未结束的 PEM 私钥块结尾：最后一个起始行之后没有结束行。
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

// RedactLines 按顺序替换多行日志（第 228、333 项）：每行按 RedactSecrets 处理；PEM 私钥块跨行时，起始行之后直到结束行的各行整行
// 替换为 RedactedMarker（整块计一次）。返回替换总次数。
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

// RedactSecrets 把 line 中格式已知的 Key 与令牌替换为 RedactedMarker，返回替换后的行与替换次数（第 228 项）。模式按顺序应用，
// 后面的模式作用在前面替换后的结果上。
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

// placeholderPrefix 是实例内的占位凭据（og-ph-…，凭据代换，D-057）：不是密钥，保留便于排障。
const placeholderPrefix = "og-ph-"
