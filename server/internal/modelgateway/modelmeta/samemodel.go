package modelmeta

import (
	"regexp"
	"strings"
	"unicode"
)

var modelGapsRE = regexp.MustCompile(`[\s\p{Zs}_-]+`)

// SameModel normalizes a model ID across vendor naming conventions (aligned with Magpie catalog.SameModel):
//   - lowercase & trimmed
//   - strips vendor/path prefix ("anthropic/claude-sonnet-5", "accounts/fireworks/models/...")
//   - collapses whitespace, underscores, and consecutive hyphens into "-"
//   - normalizes version dots and Fireworks "p" separators between digits ("claude-opus-5.5" -> "claude-opus-5-5", "deepseek-v4p1" -> "deepseek-v4-1")
//   - strips trailing YYYYMMDD or Ark YYMMDD snapshot dates after "-" or "@"
//   - preserves variants after ":" (e.g. ":free", ":batch"), 4-digit model releases ("-2507"), and dashed OpenAI dates ("gpt-4o-2024-08-06").
func SameModel(id string) string {
	k := strings.ToLower(strings.TrimSpace(id))
	if i := strings.LastIndex(k, "/"); i >= 0 {
		k = k[i+1:]
	}
	if !hasOnlySingleDashes(k) {
		k = modelGapsRE.ReplaceAllString(k, "-")
	}
	k = strings.Trim(k, "-")
	if i := firstVersionDot(k, 1); i > 0 {
		b := []byte(k)
		for ; i+1 < len(b); i++ {
			if (b[i] == '.' || b[i] == 'p') && isASCII(b[i-1]) && isASCII(b[i+1]) {
				b[i] = '-'
			}
		}
		k = string(b)
	}
	if i := strings.LastIndexAny(k, "-@"); i > 0 && isSnapshotDate(k[i+1:]) {
		k = k[:i]
	}
	return k
}

func hasOnlySingleDashes(k string) bool {
	for i, r := range k {
		switch {
		case r == '_' || r == '\t' || r == '\n' || r == '\f' || r == '\r' || unicode.Is(unicode.Zs, r):
			return false
		case r == '-' && i+1 < len(k) && k[i+1] == '-':
			return false
		}
	}
	return true
}

func firstVersionDot(k string, start int) int {
	for i := start; i+1 < len(k); i++ {
		if (k[i] == '.' || k[i] == 'p') && isASCII(k[i-1]) && isASCII(k[i+1]) {
			return i
		}
	}
	return 0
}

func isASCII(b byte) bool {
	return b >= '0' && b <= '9'
}

func atoi2(s string) int {
	return int(s[0]-'0')*10 + int(s[1]-'0')
}

func isSnapshotDate(s string) bool {
	if strings.Trim(s, "0123456789") != "" {
		return false
	}
	switch {
	case len(s) == 8 && strings.HasPrefix(s, "20"):
		mm, dd := atoi2(s[4:6]), atoi2(s[6:8])
		return mm >= 1 && mm <= 12 && dd >= 1 && dd <= 31
	case len(s) == 6:
		yy, mm, dd := atoi2(s[0:2]), atoi2(s[2:4]), atoi2(s[4:6])
		return yy >= 23 && yy <= 39 && mm >= 1 && mm <= 12 && dd >= 1 && dd <= 31
	default:
		return false
	}
}
