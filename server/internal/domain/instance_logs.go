package domain

import (
	"encoding/json"
	"fmt"
	"math/bits"
	"regexp"
	"strings"
	"unicode/utf8"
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
// 保留完整正则表供含 Unicode 折叠字符（ſ/K）时的精确回退及测试基准校验。
var logSecretPatterns = []secretPattern{
	{re: tok(`sk-[A-Za-z0-9][A-Za-z0-9_\-]{19,}`)},
	{re: tok(`gh[pousr]_[A-Za-z0-9]{30,}|github_pat_[A-Za-z0-9_]{30,}`)},
	{re: tok(`glpat-[A-Za-z0-9_\-]{20,}`)},
	{re: regexp.MustCompile(tokenPrefix + `((?:AKIA|ASIA)[0-9A-Z]{16})\b`)},
	{re: tok(`AIza[0-9A-Za-z_\-]{35}`)},
	{re: tok(`xox[abposr]-[A-Za-z0-9\-]{10,}`)},
	{re: tok(`hf_[A-Za-z0-9]{30,}`)},
	{re: tok(`eyJ[A-Za-z0-9_\-]{8,}\.eyJ[A-Za-z0-9_\-]{8,}\.[A-Za-z0-9_\-]{8,}`)},
	{re: tok(`ogvk\.[A-Za-z0-9_]+\.[A-Za-z0-9_\-]{20,}`)},
	{re: tok(`og(?:t|r|i|n|s|sa|v)_[A-Za-z0-9_\-]{20,}`)},
	{re: regexp.MustCompile(tokenPrefix + `(npm_[A-Za-z0-9]{36})\b`)},
	{re: regexp.MustCompile(`(_authToken\s*=\s*)([^\s"']+)`)},
	{re: regexp.MustCompile(`(?i)(\b(?:bearer|basic)\s+)([A-Za-z0-9._~+/\-]{16,}=*)`), fold: true},
	// 须排在 Bearer/Basic 之后，且跳过已替换为 [REDACTED] 的值。
	{re: regexp.MustCompile(`(?i)(\bauthorization["']?\s*[:=]\s*["']?(?:[A-Za-z][A-Za-z0-9\-]*\s+)?)([A-Za-z0-9._~+/\-]{16,}=*)`), fold: true},
	{re: regexp.MustCompile(`(?i)((?:aws_?)?secret_?access_?key["']?\s*[:=]\s*["']?)([A-Za-z0-9/+=]{40})`), fold: true},
	// 跳过 "[" 开头的值，避免重复匹配 [REDACTED]。
	{re: regexp.MustCompile(`(?i)(\b` + secretAssignmentNames + `\s*=\s*["']?)([^\s"'&,;\[][^\s"'&,;]*)`), fold: true},
	{re: regexp.MustCompile(`(?i)("` + secretAssignmentNames + `"\s*:\s*")((?:[^"\\\[]|\\.)(?:[^"\\]|\\.)*)`), fold: true},
	{re: regexp.MustCompile(`(\b[A-Za-z][A-Za-z0-9+.\-]*://[^/\s:@]+:)([^/\s@]+)(@)`)},
	// 同行替换至结束行，无结束行则替至行尾并由 RedactLines 跨行接续。
	{re: pemPrivateKey},
}

type secretPattern struct {
	re   *regexp.Regexp
	fold bool
}

var pemPrivateKey = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?(?:-----END [A-Z0-9 ]*PRIVATE KEY-----|$)`)

// 凭据代换占位符非真实密钥，刻意跳过脱敏以便排障。
const placeholderPrefix = "og-ph-"

// 字节分类位掩码，避免每字节多次范围比较。
const (
	clsWord       uint16 = 1 << iota // [A-Za-z0-9_]
	clsAlnum                         // [A-Za-z0-9]
	clsAlpha                         // [A-Za-z]
	clsUpperAlnum                    // [0-9A-Z]
	clsHex                           // [0-9A-Fa-f]
	clsSpace                         // [ \t\n\f\r]
	clsTokenDash                     // [A-Za-z0-9_\-]
	clsXoxVal                        // [A-Za-z0-9\-]
	clsBearerVal                     // [A-Za-z0-9._~+/\-]
	clsAWSSecret                     // [A-Za-z0-9/+=]
	clsName                          // [A-Za-z0-9_.\-]
	clsURLScheme                     // [A-Za-z0-9+.\-]
	clsAssignStop                    // [\s"'&,;]
	clsPEMLabel                      // [A-Z0-9 ]
)

// 单遍触发字节分类，仅 12 个字节非零（1..11）。
const (
	trigDash uint8 = iota + 1
	trigUnderscore
	trigUpperI
	trigUpperJ
	trigDot
	trigEqual
	trigColon
	trigAt
	trigB
	trigFoldC5
	trigFoldE2
)

var (
	charClass   [256]uint16
	triggerByte [256]uint8
)

func init() {
	for c := range 256 {
		b := byte(c)
		var m uint16
		isDigit := '0' <= b && b <= '9'
		isLower := 'a' <= b && b <= 'z'
		isUpper := 'A' <= b && b <= 'Z'
		if isLower || isUpper {
			m |= clsAlpha
		}
		if isDigit || isLower || isUpper {
			m |= clsAlnum | clsWord | clsTokenDash | clsXoxVal | clsBearerVal | clsAWSSecret | clsName | clsURLScheme
		}
		if isDigit || isUpper {
			m |= clsUpperAlnum | clsPEMLabel
		}
		if b == '_' {
			m |= clsWord | clsTokenDash | clsBearerVal | clsName
		}
		if b == '-' {
			m |= clsTokenDash | clsXoxVal | clsBearerVal | clsName | clsURLScheme
		}
		if b == '.' {
			m |= clsBearerVal | clsName | clsURLScheme
		}
		if b == '+' {
			m |= clsBearerVal | clsAWSSecret | clsURLScheme
		}
		if b == '/' {
			m |= clsBearerVal | clsAWSSecret
		}
		if b == '~' {
			m |= clsBearerVal
		}
		if b == '=' {
			m |= clsAWSSecret
		}
		if isDigit || ('a' <= b && b <= 'f') || ('A' <= b && b <= 'F') {
			m |= clsHex
		}
		if b == ' ' || b == '\t' || b == '\n' || b == '\f' || b == '\r' {
			m |= clsSpace | clsAssignStop
		}
		if b == '"' || b == '\'' || b == '&' || b == ',' || b == ';' {
			m |= clsAssignStop
		}
		if b == ' ' {
			m |= clsPEMLabel
		}
		charClass[c] = m
	}

	triggerByte['-'] = trigDash
	triggerByte['_'] = trigUnderscore
	triggerByte['I'] = trigUpperI
	triggerByte['J'] = trigUpperJ
	triggerByte['.'] = trigDot
	triggerByte['='] = trigEqual
	triggerByte[':'] = trigColon
	triggerByte['@'] = trigAt
	triggerByte['b'] = trigB
	triggerByte['B'] = trigB
	triggerByte[0xC5] = trigFoldC5
	triggerByte[0xE2] = trigFoldE2
}

func isWordByte(c byte) bool      { return charClass[c]&clsWord != 0 }
func isAlnumByte(c byte) bool     { return charClass[c]&clsAlnum != 0 }
func isAlphaByte(c byte) bool     { return charClass[c]&clsAlpha != 0 }
func isUpperAlnum(c byte) bool    { return charClass[c]&clsUpperAlnum != 0 }
func isHexByte(c byte) bool       { return charClass[c]&clsHex != 0 }
func isSpaceByte(c byte) bool     { return charClass[c]&clsSpace != 0 }
func isTokenDashByte(c byte) bool { return charClass[c]&clsTokenDash != 0 }
func isXoxValByte(c byte) bool    { return charClass[c]&clsXoxVal != 0 }
func isBearerValByte(c byte) bool { return charClass[c]&clsBearerVal != 0 }
func isAWSSecretByte(c byte) bool { return charClass[c]&clsAWSSecret != 0 }
func isNameByte(c byte) bool      { return charClass[c]&clsName != 0 }
func isURLSchemeByte(c byte) bool { return charClass[c]&clsURLScheme != 0 }
func isAssignStop(c byte) bool    { return charClass[c]&clsAssignStop != 0 }
func isPEMLabelByte(c byte) bool  { return charClass[c]&clsPEMLabel != 0 }

func isGHPousr(c byte) bool {
	return c == 'p' || c == 'o' || c == 'u' || c == 's' || c == 'r'
}

func isXoxByte(c byte) bool {
	return c == 'a' || c == 'b' || c == 'p' || c == 'o' || c == 's' || c == 'r'
}

func isOgSingle(c byte) bool {
	return c == 't' || c == 'r' || c == 'i' || c == 'n' || c == 's' || c == 'v'
}

// equalFoldASCII compares s against an all-lowercase ASCII literal of equal length.
func equalFoldASCII(s, lower string) bool {
	if len(s) != len(lower) {
		return false
	}
	for i := range len(lower) {
		c := s[i]
		if 'A' <= c && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != lower[i] {
			return false
		}
	}
	return true
}

// hasTokenPrefix checks (\b|%[0-9A-Fa-f]{2}) immediately before token start pos (with match start >= minPos).
// All token patterns begin with an ASCII word byte.
func hasTokenPrefix(line string, pos, minPos int) bool {
	if pos < minPos {
		return false
	}
	if pos == 0 || !isWordByte(line[pos-1]) {
		return true
	}
	return pos >= minPos+3 && line[pos-3] == '%' && isHexByte(line[pos-2]) && isHexByte(line[pos-1])
}

// hasWordBoundaryPrefix checks whether \b[A-Za-z0-9_.\-]* can precede sufStart without crossing before minPos.
// line[sufStart] is guaranteed to be an ASCII word byte.
func hasWordBoundaryPrefix(line string, minPos, sufStart int) bool {
	k := sufStart
	for k > minPos && isWordByte(line[k-1]) {
		k--
	}
	return k == 0 || !isWordByte(line[k-1])
}

// matchSecretKeySuffix matches any suffix in secretAssignmentNames ending at j with start >= minPos.
func matchSecretKeySuffix(line string, minPos, j int) (int, bool) {
	if j <= minPos {
		return 0, false
	}
	switch line[j-1] | 0x20 {
	case 'd':
		if j-8 >= minPos && equalFoldASCII(line[j-8:j], "password") {
			return j - 8, true
		}
		if j-6 >= minPos && equalFoldASCII(line[j-6:j], "passwd") {
			return j - 6, true
		}
	case 'e':
		if j-10 >= minPos && equalFoldASCII(line[j-10:j], "passphrase") {
			return j - 10, true
		}
	case 't':
		if j-6 >= minPos && equalFoldASCII(line[j-6:j], "secret") {
			return j - 6, true
		}
	case 'y':
		if j-3 < minPos || !equalFoldASCII(line[j-3:j], "key") {
			return 0, false
		}
		k := j - 3
		if k > minPos && (line[k-1] == '_' || line[k-1] == '-') {
			k--
		}
		if k-3 >= minPos && equalFoldASCII(line[k-3:k], "api") {
			return k - 3, true
		}
		if k-7 >= minPos && equalFoldASCII(line[k-7:k], "private") {
			return k - 7, true
		}
		if k-6 >= minPos && equalFoldASCII(line[k-6:k], "access") {
			m := k - 6
			if m > minPos && (line[m-1] == '_' || line[m-1] == '-') {
				m--
			}
			if m-6 >= minPos && equalFoldASCII(line[m-6:m], "secret") {
				return m - 6, true
			}
		}
	case 'n':
		if j-5 < minPos || !equalFoldASCII(line[j-5:j], "token") {
			return 0, false
		}
		k := j - 5
		if k > minPos && (line[k-1] == '_' || line[k-1] == '-') {
			k--
		}
		if k-6 >= minPos && equalFoldASCII(line[k-6:k], "access") {
			return k - 6, true
		}
		if k-4 >= minPos && equalFoldASCII(line[k-4:k], "auth") {
			return k - 4, true
		}
		if k-7 >= minPos && equalFoldASCII(line[k-7:k], "refresh") {
			return k - 7, true
		}
	}
	return 0, false
}

// matchAWSSecretKey matches secret_?access_?key ending at j with start >= minPos.
func matchAWSSecretKey(line string, minPos, j int) bool {
	if j-3 < minPos || !equalFoldASCII(line[j-3:j], "key") {
		return false
	}
	k := j - 3
	if k > minPos && line[k-1] == '_' {
		k--
	}
	if k-6 < minPos || !equalFoldASCII(line[k-6:k], "access") {
		return false
	}
	k -= 6
	if k > minPos && line[k-1] == '_' {
		k--
	}
	return k-6 >= minPos && equalFoldASCII(line[k-6:k], "secret")
}

// scanTriggers scans line in a single pass with zero allocations and returns a bitmask
// of candidate patterns (bits 0..18) plus whether line contains ſ (U+017F) or K (U+212A).
func scanTriggers(line string) (mask uint32, foldRune bool) {
	n := len(line)
	i := 0
	for i+8 <= n {
		if triggerByte[line[i]]|triggerByte[line[i+1]]|triggerByte[line[i+2]]|triggerByte[line[i+3]]|
			triggerByte[line[i+4]]|triggerByte[line[i+5]]|triggerByte[line[i+6]]|triggerByte[line[i+7]] == 0 {
			i += 8
			continue
		}
		end := i + 8
		for ; i < end; i++ {
			if t := triggerByte[line[i]]; t != 0 {
				mask, foldRune = checkTriggerAt(line, i, t, mask, foldRune)
			}
		}
	}
	for ; i < n; i++ {
		if t := triggerByte[line[i]]; t != 0 {
			mask, foldRune = checkTriggerAt(line, i, t, mask, foldRune)
		}
	}
	return mask, foldRune
}

func checkTriggerAt(line string, i int, t uint8, mask uint32, foldRune bool) (uint32, bool) {
	n := len(line)
	switch t {
	case trigDash:
		if mask&(1<<0) == 0 && i >= 2 && i+20 < n && line[i-2] == 's' && line[i-1] == 'k' && isAlnumByte(line[i+1]) && isTokenDashByte(line[i+2]) {
			mask |= 1 << 0
		}
		if mask&(1<<2) == 0 && i >= 5 && i+20 < n && line[i-5:i] == "glpat" && isTokenDashByte(line[i+1]) {
			mask |= 1 << 2
		}
		if mask&(1<<5) == 0 && i >= 4 && i+10 < n && line[i-4] == 'x' && line[i-3] == 'o' && line[i-2] == 'x' && isXoxByte(line[i-1]) && isXoxValByte(line[i+1]) {
			mask |= 1 << 5
		}
		if mask&(1<<18) == 0 && i >= 4 && i+22 < n && line[i-1] == '-' && line[i-2] == '-' && line[i-3] == '-' && line[i-4] == '-' && line[i+1:i+7] == "BEGIN " {
			mask |= 1 << 18
		}
	case trigUnderscore:
		if mask&(1<<1) == 0 && i+30 < n {
			if i >= 3 && line[i-3] == 'g' && line[i-2] == 'h' && isGHPousr(line[i-1]) && isAlnumByte(line[i+1]) {
				mask |= 1 << 1
			} else if i >= 10 && line[i-10:i] == "github_pat" && isWordByte(line[i+1]) {
				mask |= 1 << 1
			}
		}
		if mask&(1<<6) == 0 && i >= 2 && i+30 < n && line[i-2] == 'h' && line[i-1] == 'f' && isAlnumByte(line[i+1]) {
			mask |= 1 << 6
		}
		if mask&(1<<9) == 0 && i+20 < n && isTokenDashByte(line[i+1]) {
			if (i >= 3 && line[i-3] == 'o' && line[i-2] == 'g' && isOgSingle(line[i-1])) || (i >= 4 && line[i-4:i] == "ogsa") {
				mask |= 1 << 9
			}
		}
		if mask&(1<<10) == 0 && i >= 3 && i+36 < n && line[i-3:i] == "npm" && isAlnumByte(line[i+1]) {
			mask |= 1 << 10
		}
	case trigUpperI:
		if mask&(1<<3) == 0 && i >= 2 && i+17 < n && line[i-2] == 'A' && (line[i-1] == 'K' || line[i-1] == 'S') && line[i+1] == 'A' && isUpperAlnum(line[i+2]) {
			mask |= 1 << 3
		}
		if mask&(1<<4) == 0 && i >= 1 && i+37 < n && line[i-1] == 'A' && line[i+1] == 'z' && line[i+2] == 'a' && isTokenDashByte(line[i+3]) {
			mask |= 1 << 4
		}
	case trigUpperJ:
		if mask&(1<<7) == 0 && i >= 2 && i+29 < n && line[i-2] == 'e' && line[i-1] == 'y' && isTokenDashByte(line[i+1]) && isTokenDashByte(line[i+2]) {
			mask |= 1 << 7
		}
	case trigDot:
		if mask&(1<<8) == 0 && i >= 4 && i+22 < n && line[i-4:i] == "ogvk" && isWordByte(line[i+1]) {
			mask |= 1 << 8
		}
	case trigB:
		if mask&(1<<12) == 0 && i+22 <= n {
			next := line[i+1] | 0x20
			if next == 'a' && equalFoldASCII(line[i:i+5], "basic") && isSpaceByte(line[i+5]) {
				mask |= 1 << 12
			} else if next == 'e' && i+23 <= n && equalFoldASCII(line[i:i+6], "bearer") && isSpaceByte(line[i+6]) {
				mask |= 1 << 12
			}
		}
	case trigEqual:
		if i+1 >= n {
			break
		}
		j := i
		for j > 0 && isSpaceByte(line[j-1]) {
			j--
		}
		if j == 0 {
			break
		}
		last := line[j-1]
		if last == '"' || last == '\'' {
			if j >= 2 {
				l := line[j-2] | 0x20
				if mask&(1<<13) == 0 && l == 'n' && j-1 >= 13 && i+16 < n && equalFoldASCII(line[j-14:j-1], "authorization") {
					mask |= 1 << 13
				}
				if mask&(1<<14) == 0 && l == 'y' && j-1 >= 15 && i+40 < n && matchAWSSecretKey(line, 0, j-1) {
					mask |= 1 << 14
				}
			}
			break
		}
		l := last | 0x20
		switch l {
		case 'n':
			if mask&(1<<11) == 0 && j >= 10 && line[j-10:j] == "_authToken" {
				mask |= 1 << 11
			}
			if mask&(1<<13) == 0 && j >= 13 && i+16 < n && equalFoldASCII(line[j-13:j], "authorization") {
				mask |= 1 << 13
			}
			if mask&(1<<15) == 0 {
				if _, ok := matchSecretKeySuffix(line, 0, j); ok {
					mask |= 1 << 15
				}
			}
		case 'y':
			if mask&(1<<14) == 0 && j >= 15 && i+40 < n && matchAWSSecretKey(line, 0, j) {
				mask |= 1 << 14
			}
			if mask&(1<<15) == 0 {
				if _, ok := matchSecretKeySuffix(line, 0, j); ok {
					mask |= 1 << 15
				}
			}
		case 'd', 'e', 't':
			if mask&(1<<15) == 0 {
				if _, ok := matchSecretKeySuffix(line, 0, j); ok {
					mask |= 1 << 15
				}
			}
		}
	case trigColon:
		if i+1 >= n {
			break
		}
		j := i
		for j > 0 && isSpaceByte(line[j-1]) {
			j--
		}
		if j == 0 {
			break
		}
		last := line[j-1]
		switch last {
		case '"':
			if j >= 2 {
				l := line[j-2] | 0x20
				if mask&(1<<13) == 0 && l == 'n' && j-1 >= 13 && i+16 < n && equalFoldASCII(line[j-14:j-1], "authorization") {
					mask |= 1 << 13
				}
				if mask&(1<<14) == 0 && l == 'y' && j-1 >= 15 && i+40 < n && matchAWSSecretKey(line, 0, j-1) {
					mask |= 1 << 14
				}
				if mask&(1<<16) == 0 && (l == 'd' || l == 'e' || l == 't' || l == 'y' || l == 'n') {
					if _, ok := matchSecretKeySuffix(line, 0, j-1); ok {
						mask |= 1 << 16
					}
				}
			}
		case '\'':
			if j >= 2 {
				l := line[j-2] | 0x20
				if mask&(1<<13) == 0 && l == 'n' && j-1 >= 13 && i+16 < n && equalFoldASCII(line[j-14:j-1], "authorization") {
					mask |= 1 << 13
				}
				if mask&(1<<14) == 0 && l == 'y' && j-1 >= 15 && i+40 < n && matchAWSSecretKey(line, 0, j-1) {
					mask |= 1 << 14
				}
			}
		default:
			l := last | 0x20
			if mask&(1<<13) == 0 && l == 'n' && j >= 13 && i+16 < n && equalFoldASCII(line[j-13:j], "authorization") {
				mask |= 1 << 13
			}
			if mask&(1<<14) == 0 && l == 'y' && j >= 15 && i+40 < n && matchAWSSecretKey(line, 0, j) {
				mask |= 1 << 14
			}
		}
	case trigAt:
		if i >= 7 {
			mask |= 1 << 17
		}
	case trigFoldC5:
		if i+1 < n && line[i+1] == 0xBF {
			foldRune = true
		}
	case trigFoldE2:
		if i+2 < n && line[i+1] == 0x84 && line[i+2] == 0xAA {
			foldRune = true
		}
	}
	return mask, foldRune
}

// appendRedaction appends line[last:from] + RedactedMarker into b, sizing b cleanly on first write.
func appendRedaction(b *strings.Builder, line string, last, from, end int) {
	if b.Cap() == 0 {
		est := len(line) - (end - from) + len(RedactedMarker)
		if end < len(line) {
			// Leave modest headroom when matches expand short values (e.g. x -> [REDACTED]).
			est += max(32, len(line)/2)
		}
		b.Grow(est)
	}
	b.WriteString(line[last:from])
	b.WriteString(RedactedMarker)
}

func finishRedaction(b *strings.Builder, line string, last int) string {
	if b.Len() == 0 {
		return line
	}
	b.WriteString(line[last:])
	return b.String()
}

// Pat 0: sk-[A-Za-z0-9][A-Za-z0-9_\-]{19,}
func redactPat0(line string, count *int) string {
	var b strings.Builder
	last, minPos, pos := 0, 0, 0
	for pos+23 <= len(line) {
		idx := strings.Index(line[pos:], "sk-")
		if idx < 0 {
			break
		}
		s := pos + idx
		if s+23 > len(line) {
			break
		}
		if hasTokenPrefix(line, s, minPos) && isAlnumByte(line[s+3]) {
			end := s + 4
			for end < len(line) && isTokenDashByte(line[end]) {
				end++
			}
			if end-(s+4) >= 19 {
				appendRedaction(&b, line, last, s, end)
				last, minPos, pos = end, end, end
				*count++
				continue
			}
		}
		pos = s + 3
	}
	return finishRedaction(&b, line, last)
}

// Pat 1: gh[pousr]_[A-Za-z0-9]{30,}|github_pat_[A-Za-z0-9_]{30,}
func redactPat1(line string, count *int) string {
	var b strings.Builder
	last, minPos, pos := 0, 0, 0
	for pos < len(line) {
		idx := strings.IndexByte(line[pos:], '_')
		if idx < 0 {
			break
		}
		u := pos + idx
		if u+31 <= len(line) {
			if u >= 3 && line[u-3] == 'g' && line[u-2] == 'h' && isGHPousr(line[u-1]) && hasTokenPrefix(line, u-3, minPos) {
				end := u + 1
				for end < len(line) && isAlnumByte(line[end]) {
					end++
				}
				if end-(u+1) >= 30 {
					appendRedaction(&b, line, last, u-3, end)
					last, minPos, pos = end, end, end
					*count++
					continue
				}
			} else if u >= 10 && line[u-10:u] == "github_pat" && hasTokenPrefix(line, u-10, minPos) {
				end := u + 1
				for end < len(line) && isWordByte(line[end]) {
					end++
				}
				if end-(u+1) >= 30 {
					appendRedaction(&b, line, last, u-10, end)
					last, minPos, pos = end, end, end
					*count++
					continue
				}
			}
		}
		pos = u + 1
	}
	return finishRedaction(&b, line, last)
}

// Pat 2: glpat-[A-Za-z0-9_\-]{20,}
func redactPat2(line string, count *int) string {
	var b strings.Builder
	last, minPos, pos := 0, 0, 0
	for pos+26 <= len(line) {
		idx := strings.Index(line[pos:], "glpat-")
		if idx < 0 {
			break
		}
		s := pos + idx
		if s+26 > len(line) {
			break
		}
		if hasTokenPrefix(line, s, minPos) {
			end := s + 6
			for end < len(line) && isTokenDashByte(line[end]) {
				end++
			}
			if end-(s+6) >= 20 {
				appendRedaction(&b, line, last, s, end)
				last, minPos, pos = end, end, end
				*count++
				continue
			}
		}
		pos = s + 6
	}
	return finishRedaction(&b, line, last)
}

// Pat 3: ((?:AKIA|ASIA)[0-9A-Z]{16})\b
func redactPat3(line string, count *int) string {
	var b strings.Builder
	last, minPos, pos := 0, 0, 0
	for pos < len(line) {
		idx := strings.IndexByte(line[pos:], 'I')
		if idx < 0 {
			break
		}
		i := pos + idx
		if i >= 2 && i+18 <= len(line) && line[i-2] == 'A' && (line[i-1] == 'K' || line[i-1] == 'S') && line[i+1] == 'A' {
			s := i - 2
			end := s + 20
			if hasTokenPrefix(line, s, minPos) && (end == len(line) || !isWordByte(line[end])) {
				ok := true
				for k := s + 4; k < end; k++ {
					if !isUpperAlnum(line[k]) {
						ok = false
						break
					}
				}
				if ok {
					appendRedaction(&b, line, last, s, end)
					last, minPos, pos = end, end, end
					*count++
					continue
				}
			}
		}
		pos = i + 1
	}
	return finishRedaction(&b, line, last)
}

// Pat 4: AIza[0-9A-Za-z_\-]{35}
func redactPat4(line string, count *int) string {
	var b strings.Builder
	last, minPos, pos := 0, 0, 0
	for pos+39 <= len(line) {
		idx := strings.Index(line[pos:], "AIza")
		if idx < 0 {
			break
		}
		s := pos + idx
		end := s + 39
		if end > len(line) {
			break
		}
		if hasTokenPrefix(line, s, minPos) {
			ok := true
			for k := s + 4; k < end; k++ {
				if !isTokenDashByte(line[k]) {
					ok = false
					break
				}
			}
			if ok {
				appendRedaction(&b, line, last, s, end)
				last, minPos, pos = end, end, end
				*count++
				continue
			}
		}
		pos = s + 4
	}
	return finishRedaction(&b, line, last)
}

// Pat 5: xox[abposr]-[A-Za-z0-9\-]{10,}
func redactPat5(line string, count *int) string {
	var b strings.Builder
	last, minPos, pos := 0, 0, 0
	for pos+15 <= len(line) {
		idx := strings.Index(line[pos:], "xox")
		if idx < 0 {
			break
		}
		s := pos + idx
		if s+15 > len(line) {
			break
		}
		if isXoxByte(line[s+3]) && line[s+4] == '-' && hasTokenPrefix(line, s, minPos) {
			end := s + 5
			for end < len(line) && isXoxValByte(line[end]) {
				end++
			}
			if end-(s+5) >= 10 {
				appendRedaction(&b, line, last, s, end)
				last, minPos, pos = end, end, end
				*count++
				continue
			}
		}
		pos = s + 3
	}
	return finishRedaction(&b, line, last)
}

// Pat 6: hf_[A-Za-z0-9]{30,}
func redactPat6(line string, count *int) string {
	var b strings.Builder
	last, minPos, pos := 0, 0, 0
	for pos+33 <= len(line) {
		idx := strings.Index(line[pos:], "hf_")
		if idx < 0 {
			break
		}
		s := pos + idx
		if s+33 > len(line) {
			break
		}
		if hasTokenPrefix(line, s, minPos) {
			end := s + 3
			for end < len(line) && isAlnumByte(line[end]) {
				end++
			}
			if end-(s+3) >= 30 {
				appendRedaction(&b, line, last, s, end)
				last, minPos, pos = end, end, end
				*count++
				continue
			}
		}
		pos = s + 3
	}
	return finishRedaction(&b, line, last)
}

// Pat 7: eyJ[A-Za-z0-9_\-]{8,}\.eyJ[A-Za-z0-9_\-]{8,}\.[A-Za-z0-9_\-]{8,}
func redactPat7(line string, count *int) string {
	var b strings.Builder
	last, minPos, pos := 0, 0, 0
	for pos+32 <= len(line) {
		idx := strings.Index(line[pos:], "eyJ")
		if idx < 0 {
			break
		}
		s := pos + idx
		if s+32 > len(line) {
			break
		}
		if hasTokenPrefix(line, s, minPos) {
			p1 := s + 3
			for p1 < len(line) && isTokenDashByte(line[p1]) {
				p1++
			}
			if p1-(s+3) >= 8 && p1+4 <= len(line) && line[p1] == '.' && line[p1+1] == 'e' && line[p1+2] == 'y' && line[p1+3] == 'J' {
				p2 := p1 + 4
				for p2 < len(line) && isTokenDashByte(line[p2]) {
					p2++
				}
				if p2-(p1+4) >= 8 && p2 < len(line) && line[p2] == '.' {
					end := p2 + 1
					for end < len(line) && isTokenDashByte(line[end]) {
						end++
					}
					if end-(p2+1) >= 8 {
						appendRedaction(&b, line, last, s, end)
						last, minPos, pos = end, end, end
						*count++
						continue
					}
				}
			}
		}
		pos = s + 3
	}
	return finishRedaction(&b, line, last)
}

// Pat 8: ogvk\.[A-Za-z0-9_]+\.[A-Za-z0-9_\-]{20,}
func redactPat8(line string, count *int) string {
	var b strings.Builder
	last, minPos, pos := 0, 0, 0
	for pos+27 <= len(line) {
		idx := strings.Index(line[pos:], "ogvk.")
		if idx < 0 {
			break
		}
		s := pos + idx
		if s+27 > len(line) {
			break
		}
		if hasTokenPrefix(line, s, minPos) {
			p1 := s + 5
			for p1 < len(line) && isWordByte(line[p1]) {
				p1++
			}
			if p1 > s+5 && p1 < len(line) && line[p1] == '.' {
				end := p1 + 1
				for end < len(line) && isTokenDashByte(line[end]) {
					end++
				}
				if end-(p1+1) >= 20 {
					appendRedaction(&b, line, last, s, end)
					last, minPos, pos = end, end, end
					*count++
					continue
				}
			}
		}
		pos = s + 5
	}
	return finishRedaction(&b, line, last)
}

// Pat 9: og(?:t|r|i|n|s|sa|v)_[A-Za-z0-9_\-]{20,}
func redactPat9(line string, count *int) string {
	var b strings.Builder
	last, minPos, pos := 0, 0, 0
	for pos < len(line) {
		idx := strings.IndexByte(line[pos:], '_')
		if idx < 0 {
			break
		}
		u := pos + idx
		s := -1
		if u+21 <= len(line) {
			if u >= 3 && line[u-3] == 'o' && line[u-2] == 'g' && isOgSingle(line[u-1]) {
				s = u - 3
			} else if u >= 4 && line[u-4:u] == "ogsa" {
				s = u - 4
			}
		}
		if s >= 0 && hasTokenPrefix(line, s, minPos) {
			end := u + 1
			for end < len(line) && isTokenDashByte(line[end]) {
				end++
			}
			if end-(u+1) >= 20 {
				appendRedaction(&b, line, last, s, end)
				last, minPos, pos = end, end, end
				*count++
				continue
			}
		}
		pos = u + 1
	}
	return finishRedaction(&b, line, last)
}

// Pat 10: (npm_[A-Za-z0-9]{36})\b
func redactPat10(line string, count *int) string {
	var b strings.Builder
	last, minPos, pos := 0, 0, 0
	for pos+40 <= len(line) {
		idx := strings.Index(line[pos:], "npm_")
		if idx < 0 {
			break
		}
		s := pos + idx
		end := s + 40
		if end > len(line) {
			break
		}
		if hasTokenPrefix(line, s, minPos) && (end == len(line) || !isWordByte(line[end])) {
			ok := true
			for k := s + 4; k < end; k++ {
				if !isAlnumByte(line[k]) {
					ok = false
					break
				}
			}
			if ok {
				appendRedaction(&b, line, last, s, end)
				last, minPos, pos = end, end, end
				*count++
				continue
			}
		}
		pos = s + 4
	}
	return finishRedaction(&b, line, last)
}

// Pat 11: (_authToken\s*=\s*)([^\s"']+)
func redactPat11(line string, count *int) string {
	var b strings.Builder
	last, pos := 0, 0
	for pos+12 <= len(line) {
		idx := strings.Index(line[pos:], "_authToken")
		if idx < 0 {
			break
		}
		s := pos + idx
		p := s + 10
		for p < len(line) && isSpaceByte(line[p]) {
			p++
		}
		if p < len(line) && line[p] == '=' {
			v := p + 1
			for v < len(line) && isSpaceByte(line[v]) {
				v++
			}
			end := v
			for end < len(line) && !isSpaceByte(line[end]) && line[end] != '"' && line[end] != '\'' {
				end++
			}
			if end > v {
				if !strings.HasPrefix(line[v:end], placeholderPrefix) {
					appendRedaction(&b, line, last, v, end)
					last = end
					*count++
				}
				pos = end
				continue
			}
		}
		pos = s + 10
	}
	return finishRedaction(&b, line, last)
}

// Pat 12: (?i)(\b(?:bearer|basic)\s+)([A-Za-z0-9._~+/\-]{16,}=*)
func redactPat12(line string, count *int) string {
	var b strings.Builder
	last, n := 0, len(line)
	for pos := 0; pos+22 <= n; pos++ {
		if line[pos]|0x20 != 'b' {
			continue
		}
		if pos > 0 && isWordByte(line[pos-1]) {
			continue
		}
		var after int
		if pos+6 < n && equalFoldASCII(line[pos:pos+6], "bearer") {
			after = pos + 6
		} else if equalFoldASCII(line[pos:pos+5], "basic") {
			after = pos + 5
		} else {
			continue
		}
		if after >= n || !isSpaceByte(line[after]) {
			continue
		}
		v := after + 1
		for v < n && isSpaceByte(line[v]) {
			v++
		}
		end := v
		for end < n && isBearerValByte(line[end]) {
			end++
		}
		if end-v >= 16 {
			for end < n && line[end] == '=' {
				end++
			}
			if !strings.HasPrefix(line[v:end], placeholderPrefix) {
				appendRedaction(&b, line, last, v, end)
				last = end
				*count++
			}
			pos = end - 1
		}
	}
	return finishRedaction(&b, line, last)
}

func scanBearerVal(line string, v int) (int, bool) {
	end := v
	for end < len(line) && isBearerValByte(line[end]) {
		end++
	}
	if end-v < 16 {
		return 0, false
	}
	for end < len(line) && line[end] == '=' {
		end++
	}
	return end, true
}

// Pat 13: (?i)(\bauthorization["']?\s*[:=]\s*["']?(?:[A-Za-z][A-Za-z0-9\-]*\s+)?)([A-Za-z0-9._~+/\-]{16,}=*)
func redactPat13(line string, count *int) string {
	var b strings.Builder
	last, minPos, n := 0, 0, len(line)
	for i := 13; i+16 < n; i++ {
		if line[i] != ':' && line[i] != '=' {
			continue
		}
		j := i
		for j > minPos && isSpaceByte(line[j-1]) {
			j--
		}
		if j > minPos && (line[j-1] == '"' || line[j-1] == '\'') {
			j--
		}
		s := j - 13
		if s < minPos || !equalFoldASCII(line[s:j], "authorization") {
			continue
		}
		if s > 0 && isWordByte(line[s-1]) {
			continue
		}
		v0 := i + 1
		for v0 < n && isSpaceByte(line[v0]) {
			v0++
		}
		if v0 < n && (line[v0] == '"' || line[v0] == '\'') {
			v0++
		}
		v, end, matched := 0, 0, false
		// Greedy optional scheme: try with [A-Za-z][A-Za-z0-9\-]*\s+ first.
		if v0 < n && isAlphaByte(line[v0]) {
			q := v0 + 1
			for q < n && isXoxValByte(line[q]) {
				q++
			}
			if q < n && isSpaceByte(line[q]) {
				v1 := q + 1
				for v1 < n && isSpaceByte(line[v1]) {
					v1++
				}
				if e1, ok := scanBearerVal(line, v1); ok {
					v, end, matched = v1, e1, true
				}
			}
		}
		if !matched {
			if e0, ok := scanBearerVal(line, v0); ok {
				v, end, matched = v0, e0, true
			}
		}
		if matched {
			if !strings.HasPrefix(line[v:end], placeholderPrefix) {
				appendRedaction(&b, line, last, v, end)
				last = end
				*count++
			}
			minPos = end
			if end-1 > i {
				i = end - 1
			}
		}
	}
	return finishRedaction(&b, line, last)
}

// Pat 14: (?i)((?:aws_?)?secret_?access_?key["']?\s*[:=]\s*["']?)([A-Za-z0-9/+=]{40})
func redactPat14(line string, count *int) string {
	var b strings.Builder
	last, minPos, n := 0, 0, len(line)
	for i := 15; i+40 < n; i++ {
		if line[i] != ':' && line[i] != '=' {
			continue
		}
		j := i
		for j > minPos && isSpaceByte(line[j-1]) {
			j--
		}
		if j > minPos && (line[j-1] == '"' || line[j-1] == '\'') {
			j--
		}
		if !matchAWSSecretKey(line, minPos, j) {
			continue
		}
		v := i + 1
		for v < n && isSpaceByte(line[v]) {
			v++
		}
		if v < n && (line[v] == '"' || line[v] == '\'') {
			v++
		}
		end := v + 40
		if end > n {
			continue
		}
		ok := true
		for k := v; k < end; k++ {
			if !isAWSSecretByte(line[k]) {
				ok = false
				break
			}
		}
		if ok {
			if !strings.HasPrefix(line[v:end], placeholderPrefix) {
				appendRedaction(&b, line, last, v, end)
				last = end
				*count++
			}
			minPos = end
			if end-1 > i {
				i = end - 1
			}
		}
	}
	return finishRedaction(&b, line, last)
}

// Pat 15: (?i)(\b` + secretAssignmentNames + `\s*=\s*["']?)([^\s"'&,;\[][^\s"'&,;]*)
func redactPat15(line string, count *int) string {
	var b strings.Builder
	last, minPos, pos, n := 0, 0, 0, len(line)
	for pos < n {
		idx := strings.IndexByte(line[pos:], '=')
		if idx < 0 {
			break
		}
		eq := pos + idx
		j := eq
		for j > minPos && isSpaceByte(line[j-1]) {
			j--
		}
		if sufStart, ok := matchSecretKeySuffix(line, minPos, j); ok && hasWordBoundaryPrefix(line, minPos, sufStart) {
			v := eq + 1
			for v < n && isSpaceByte(line[v]) {
				v++
			}
			if v < n && (line[v] == '"' || line[v] == '\'') {
				v++
			}
			if v < n && !isAssignStop(line[v]) && line[v] != '[' {
				end := v + 1
				for end < n && !isAssignStop(line[end]) {
					end++
				}
				if !strings.HasPrefix(line[v:end], placeholderPrefix) {
					appendRedaction(&b, line, last, v, end)
					last = end
					*count++
				}
				minPos = end
				pos = end
				continue
			}
		}
		pos = eq + 1
	}
	return finishRedaction(&b, line, last)
}

// Pat 16: (?i)("` + secretAssignmentNames + `"\s*:\s*")((?:[^"\\\[]|\\.)(?:[^"\\]|\\.)*)
func redactPat16(line string, count *int) string {
	var b strings.Builder
	last, minPos, pos, n := 0, 0, 0, len(line)
	for pos < n {
		idx := strings.IndexByte(line[pos:], ':')
		if idx < 0 {
			break
		}
		col := pos + idx
		j := col
		for j > minPos && isSpaceByte(line[j-1]) {
			j--
		}
		if j > minPos && line[j-1] == '"' {
			j--
			if sufStart, ok := matchSecretKeySuffix(line, minPos, j); ok {
				k := sufStart
				for k > minPos && isNameByte(line[k-1]) {
					k--
				}
				if k > minPos && line[k-1] == '"' {
					v := col + 1
					for v < n && isSpaceByte(line[v]) {
						v++
					}
					if v < n && line[v] == '"' {
						v++
						p := v
						if p < n {
							matchedFirst := false
							switch line[p] {
							case '\\':
								if p+1 < n && line[p+1] != '\n' {
									if line[p+1] < 0x80 {
										p += 2
									} else {
										_, sz := utf8.DecodeRuneInString(line[p+1:])
										p += 1 + sz
									}
									matchedFirst = true
								}
							case '"', '[':
							default:
								p++
								matchedFirst = true
							}
							if matchedFirst {
								for p < n {
									c := line[p]
									if c == '"' {
										break
									}
									if c == '\\' {
										if p+1 >= n || line[p+1] == '\n' {
											break
										}
										if line[p+1] < 0x80 {
											p += 2
										} else {
											_, sz := utf8.DecodeRuneInString(line[p+1:])
											p += 1 + sz
										}
										continue
									}
									p++
								}
								if !strings.HasPrefix(line[v:p], placeholderPrefix) {
									appendRedaction(&b, line, last, v, p)
									last = p
									*count++
								}
								minPos = p
								pos = p
								continue
							}
						}
					}
				}
			}
		}
		pos = col + 1
	}
	return finishRedaction(&b, line, last)
}

// Pat 17: (\b[A-Za-z][A-Za-z0-9+.\-]*://[^/\s:@]+:)([^/\s@]+)(@)
func redactPat17(line string, count *int) string {
	var b strings.Builder
	last, minPos, pos, n := 0, 0, 0, len(line)
	for pos < n {
		idx := strings.IndexByte(line[pos:], '@')
		if idx < 0 {
			break
		}
		at := pos + idx
		// Walk backward across user:pass (no /, \s, @).
		k := at
		for k > minPos && line[k-1] != '/' && line[k-1] != '@' && !isSpaceByte(line[k-1]) {
			k--
		}
		if k >= minPos+3 && line[k-1] == '/' && line[k-2] == '/' && line[k-3] == ':' {
			colon := strings.IndexByte(line[k:at], ':')
			if colon > 0 && k+colon+1 < at {
				schemeEnd := k - 3
				validScheme := false
				for q := schemeEnd; q > minPos && isURLSchemeByte(line[q-1]); q-- {
					if isAlphaByte(line[q-1]) && (q-1 == 0 || !isWordByte(line[q-2])) {
						validScheme = true
						break
					}
				}
				if validScheme {
					v := k + colon + 1
					if !strings.HasPrefix(line[v:at], placeholderPrefix) {
						appendRedaction(&b, line, last, v, at)
						last = at
						*count++
					}
					minPos = at + 1
					pos = at + 1
					continue
				}
			}
		}
		pos = at + 1
	}
	return finishRedaction(&b, line, last)
}

const (
	pemBeginPrefix = "-----BEGIN "
	pemEndPrefix   = "-----END "
	pemKeySuffix   = "PRIVATE KEY"
	pemDashes      = "-----"
)

func matchPEMHeader(line string, at int, prefix string) (int, bool) {
	if !strings.HasPrefix(line[at:], prefix) {
		return 0, false
	}
	q := at + len(prefix)
	for q < len(line) && isPEMLabelByte(line[q]) {
		q++
	}
	if q-len(pemKeySuffix) < at+len(prefix) || line[q-len(pemKeySuffix):q] != pemKeySuffix {
		return 0, false
	}
	if !strings.HasPrefix(line[q:], pemDashes) {
		return 0, false
	}
	return q + len(pemDashes), true
}

func findPEMEnd(line string, from int) int {
	pos := from
	for pos < len(line) {
		idx := strings.Index(line[pos:], pemEndPrefix)
		if idx < 0 {
			return -1
		}
		if end, ok := matchPEMHeader(line, pos+idx, pemEndPrefix); ok {
			return end
		}
		pos += idx + len(pemEndPrefix)
	}
	return -1
}

// Pat 18: (?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?(?:-----END [A-Z0-9 ]*PRIVATE KEY-----|$)
func redactPat18(line string, count *int) string {
	var b strings.Builder
	last, pos := 0, 0
	for pos < len(line) {
		idx := strings.Index(line[pos:], pemBeginPrefix)
		if idx < 0 {
			break
		}
		start := pos + idx
		afterBegin, ok := matchPEMHeader(line, start, pemBeginPrefix)
		if !ok {
			pos = start + len(pemBeginPrefix)
			continue
		}
		end := findPEMEnd(line, afterBegin)
		if end < 0 {
			end = len(line)
		}
		appendRedaction(&b, line, last, start, end)
		last, pos = end, end
		*count++
	}
	return finishRedaction(&b, line, last)
}

func pemOpen(line string) bool {
	lastEnd := -1
	pos := 0
	for pos < len(line) {
		idx := strings.Index(line[pos:], pemBeginPrefix)
		if idx < 0 {
			break
		}
		if end, ok := matchPEMHeader(line, pos+idx, pemBeginPrefix); ok {
			lastEnd = end
			pos = end
			continue
		}
		pos += idx + len(pemBeginPrefix)
	}
	if lastEnd < 0 {
		return false
	}
	return findPEMEnd(line, lastEnd) < 0
}

func redactWithRegex(line string, re *regexp.Regexp, count *int) string {
	locs := re.FindAllStringSubmatchIndex(line, -1)
	if locs == nil {
		return line
	}
	var b strings.Builder
	last := 0
	for _, loc := range locs {
		from, to := loc[0], loc[1]
		if len(loc) >= 6 {
			from, to = loc[4], loc[5]
		}
		if from < 0 || strings.HasPrefix(line[from:to], placeholderPrefix) {
			continue
		}
		appendRedaction(&b, line, last, from, to)
		last = to
		*count++
	}
	return finishRedaction(&b, line, last)
}

func redactSecretsCore(line string, checkPEMOpen bool) (out string, n int, openPEM bool) {
	mask, foldRune := scanTriggers(line)
	if checkPEMOpen && mask&(1<<18) != 0 {
		openPEM = pemOpen(line)
	}
	if foldRune {
		mask |= (1 << 12) | (1 << 13) | (1 << 14) | (1 << 15) | (1 << 16)
	}
	if mask == 0 {
		return line, 0, openPEM
	}
	for mask != 0 {
		p := bits.TrailingZeros32(mask)
		mask &= mask - 1
		switch p {
		case 0:
			line = redactPat0(line, &n)
		case 1:
			line = redactPat1(line, &n)
		case 2:
			line = redactPat2(line, &n)
		case 3:
			line = redactPat3(line, &n)
		case 4:
			line = redactPat4(line, &n)
		case 5:
			line = redactPat5(line, &n)
		case 6:
			line = redactPat6(line, &n)
		case 7:
			line = redactPat7(line, &n)
		case 8:
			line = redactPat8(line, &n)
		case 9:
			line = redactPat9(line, &n)
		case 10:
			line = redactPat10(line, &n)
		case 11:
			line = redactPat11(line, &n)
		case 12:
			if foldRune {
				line = redactWithRegex(line, logSecretPatterns[12].re, &n)
			} else {
				line = redactPat12(line, &n)
			}
		case 13:
			if foldRune {
				line = redactWithRegex(line, logSecretPatterns[13].re, &n)
			} else {
				line = redactPat13(line, &n)
			}
		case 14:
			if foldRune {
				line = redactWithRegex(line, logSecretPatterns[14].re, &n)
			} else {
				line = redactPat14(line, &n)
			}
		case 15:
			if foldRune {
				line = redactWithRegex(line, logSecretPatterns[15].re, &n)
			} else {
				line = redactPat15(line, &n)
			}
		case 16:
			if foldRune {
				line = redactWithRegex(line, logSecretPatterns[16].re, &n)
			} else {
				line = redactPat16(line, &n)
			}
		case 17:
			line = redactPat17(line, &n)
		case 18:
			line = redactPat18(line, &n)
		}
	}
	return line, n, openPEM
}

func RedactLines(lines []string) int {
	total := 0
	inPEM := false
	for i, line := range lines {
		if inPEM {
			if end := findPEMEnd(line, 0); end >= 0 {
				var n int
				var open bool
				lines[i], n, open = redactSecretsCore(line[end:], true)
				lines[i] = RedactedMarker + lines[i]
				total += n
				inPEM = open
				continue
			}
			lines[i] = RedactedMarker
			continue
		}
		var n int
		lines[i], n, inPEM = redactSecretsCore(line, true)
		total += n
	}
	return total
}

func RedactSecrets(line string) (string, int) {
	out, n, _ := redactSecretsCore(line, false)
	return out, n
}
