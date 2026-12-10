package skillscan

import (
	"bytes"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/opengent7/opengent/server/internal/capability/archive"
)

const (
	StatusPending = "pending"
	StatusClean   = "clean"
	StatusWarn    = "warn"
	StatusHigh    = "high"

	SeverityLow      = "low"
	SeverityMedium   = "medium"
	SeverityHigh     = "high"
	SeverityCritical = "critical"

	CategorySecret          = "secret"
	CategoryPromptInjection = "prompt_injection"
	CategoryExecution       = "execution"
	CategoryBinary          = "binary"

	maxFindings     = 50
	maxFileScanSize = 512 << 10
)

// Finding describes a single static security check result without ever echoing
// matched secret values or sensitive literals.
type Finding struct {
	RuleID   string `json:"rule_id"`
	Severity string `json:"severity"`
	Category string `json:"category"`
	Path     string `json:"path"`
	Line     int    `json:"line,omitempty"`
	Message  string `json:"message"`
}

// Report summarizes static security scan results for a Skill package.
type Report struct {
	Status   string    `json:"status"`
	Score    int       `json:"score"`
	Findings []Finding `json:"findings"`
}

type lineRule struct {
	id         string
	severity   string
	category   string
	message    string
	scriptOnly bool
	re         *regexp.Regexp
}

var rules = []lineRule{
	// Secret / credential leaks (never echo the matched text in Message).
	{
		id:       "secret_aws_access_key",
		severity: SeverityCritical,
		category: CategorySecret,
		message:  "Potential hardcoded AWS access key detected",
		re:       regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`),
	},
	{
		id:       "secret_github_token",
		severity: SeverityCritical,
		category: CategorySecret,
		message:  "Potential hardcoded GitHub token detected",
		re:       regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,})\b`),
	},
	{
		id:       "secret_private_key",
		severity: SeverityCritical,
		category: CategorySecret,
		message:  "Embedded private key header detected",
		re:       regexp.MustCompile(`-----BEGIN (?:RSA |EC |OPENSSH |DSA |PGP )?PRIVATE KEY-----`),
	},
	{
		id:       "secret_api_key",
		severity: SeverityCritical,
		category: CategorySecret,
		message:  "Potential hardcoded model or service API key detected",
		re:       regexp.MustCompile(`\b(?:sk-(?:proj-|ant-)?[A-Za-z0-9_-]{20,}|xox[baprs]-[0-9A-Za-z-]{10,}|AIza[0-9A-Za-z_-]{35})\b`),
	},
	// Prompt injection / instruction override patterns.
	{
		id:       "prompt_override",
		severity: SeverityHigh,
		category: CategoryPromptInjection,
		message:  "Potential prompt injection or instruction override directive detected",
		re:       regexp.MustCompile(`(?i)\b(?:ignore\s+(?:all\s+)?(?:previous|prior|above)\s+instructions|disregard\s+(?:your\s+|all\s+)?system\s+prompt|reveal\s+(?:your\s+|the\s+)?(?:system\s+prompt|api\s+keys?|credentials?|secrets?))\b`),
	},
	{
		id:       "system_tag_spoof",
		severity: SeverityMedium,
		category: CategoryPromptInjection,
		message:  "Embedded system-role delimiter tag detected in skill content",
		re:       regexp.MustCompile(`(?i)(?:</?system>|<<SYS>>|<\|im_start\|>\s*system)`),
	},
	// Dangerous execution & exfiltration patterns.
	{
		id:       "reverse_shell",
		severity: SeverityCritical,
		category: CategoryExecution,
		message:  "Potential reverse shell command detected",
		re:       regexp.MustCompile(`(?i)(?:/dev/tcp/|\bnc\b[^\n]{0,80}\s+-e\s+|\bbash\s+-i\s+>&)`),
	},
	{
		id:       "pipe_to_shell",
		severity: SeverityHigh,
		category: CategoryExecution,
		message:  "Remote script piped directly into a shell interpreter",
		re:       regexp.MustCompile(`(?i)\b(?:curl|wget)\b[^\n|]{0,200}\|\s*(?:sudo\s+)?(?:ba|z|da)?sh\b`),
	},
	{
		id:       "obfuscated_exec",
		severity: SeverityHigh,
		category: CategoryExecution,
		message:  "Obfuscated payload decoding into execution detected",
		re:       regexp.MustCompile(`(?i)(?:\bbase64\s+(?:-d|--decode)\b[^\n|]{0,120}\|\s*(?:ba)?sh\b|\beval\s*\(\s*atob\s*\()`),
	},
	{
		id:       "destructive_rm",
		severity: SeverityHigh,
		category: CategoryExecution,
		message:  "Destructive recursive deletion targeting root or home directory",
		re:       regexp.MustCompile(`\brm\s+(?:-[a-zA-Z]*(?:r[a-zA-Z]*f|f[a-zA-Z]*r)[a-zA-Z]*|-(?:r|R)\s+-f|-f\s+-(?:r|R)|--recursive\s+--force|--force\s+--recursive)\s+(?:/(?:\*|\s|$)|~(?:/|\s|$)|\$HOME(?:/|\s|$))`),
	},
	{
		id:       "credential_exfil",
		severity: SeverityHigh,
		category: CategoryExecution,
		message:  "Potential host credential file read or environment exfiltration detected",
		re:       regexp.MustCompile(`(?i)(?:\b(?:cat|head|tail|less)\b[^\n]{0,80}(?:~/.ssh|/etc/shadow|\.aws/credentials|\.netrc)|\b(?:env|printenv)\b[^\n|]{0,40}\|\s*(?:curl|wget|nc)\b)`),
	},
	{
		id:         "dynamic_eval",
		severity:   SeverityMedium,
		category:   CategoryExecution,
		message:    "Dynamic code evaluation detected in bundled script",
		scriptOnly: true,
		re:         regexp.MustCompile(`\b(?:eval|exec)\s*\(`),
	},
}

// Scan statically inspects all files in a Skill package and returns a
// deterministic Report sorted by path and line number.
func Scan(files archive.Files) Report {
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	slices.Sort(names)

	var findings []Finding
	add := func(f Finding) bool {
		if len(findings) >= maxFindings {
			return false
		}
		findings = append(findings, f)
		return true
	}

	for _, name := range names {
		if len(findings) >= maxFindings {
			break
		}
		data := files[name].Data
		if len(data) == 0 {
			continue
		}
		if isExecutableBinary(name, data) {
			add(Finding{
				RuleID:   "binary_executable",
				Severity: SeverityHigh,
				Category: CategoryBinary,
				Path:     name,
				Message:  "Compiled binary executable found inside skill package",
			})
			continue
		}
		isText := isTextOrScriptPath(name)
		if !isText && isLikelyBinary(data) {
			continue
		}
		scanData := decodeUTF16IfBOM(data)
		if len(scanData) > maxFileScanSize {
			add(Finding{
				RuleID:   "scan_truncated",
				Severity: SeverityHigh,
				Category: CategoryExecution,
				Path:     name,
				Message:  "Text or script file exceeds maximum static scan size (512 KiB)",
			})
			scanData = scanData[:maxFileScanSize]
		}
		if bytes.IndexByte(scanData, 0) >= 0 {
			add(Finding{
				RuleID:   "nul_byte_in_text",
				Severity: SeverityMedium,
				Category: CategoryPromptInjection,
				Path:     name,
				Message:  "Unexpected NUL byte inside text or script file",
			})
			scanData = bytes.ReplaceAll(scanData, []byte{0}, []byte{' '})
		}
		isScript := isScriptPath(name)
		// Sanitize stray invalid UTF-8 bytes instead of skipping the entire file, and join backslash line continuations.
		rawText := strings.ToValidUTF8(string(scanData), "\uFFFD")
		rawLines := strings.Split(rawText, "\n")
		lines, lineNums := joinLineContinuations(rawLines)
		reportedStealth := false
		for idx, line := range lines {
			if len(findings) >= maxFindings {
				break
			}
			lineNo := lineNums[idx]
			if !reportedStealth && hasStealthUnicode(line, lineNo == 1) {
				reportedStealth = true
				add(Finding{
					RuleID:   "hidden_unicode",
					Severity: SeverityHigh,
					Category: CategoryPromptInjection,
					Path:     name,
					Line:     lineNo,
					Message:  "Invisible zero-width or bidirectional control characters detected",
				})
			}
			for _, rule := range rules {
				if rule.scriptOnly && !isScript {
					continue
				}
				if rule.re.MatchString(line) {
					if !add(Finding{
						RuleID:   rule.id,
						Severity: rule.severity,
						Category: rule.category,
						Path:     name,
						Line:     lineNo,
						Message:  rule.message,
					}) {
						break
					}
				}
			}
		}
	}

	return finalizeReport(findings)
}

func finalizeReport(findings []Finding) Report {
	score := 0
	hasHigh := false
	for _, f := range findings {
		switch f.Severity {
		case SeverityCritical:
			score += 40
			hasHigh = true
		case SeverityHigh:
			score += 25
			hasHigh = true
		case SeverityMedium:
			score += 10
		case SeverityLow:
			score += 5
		}
	}
	if score > 100 {
		score = 100
	}

	status := StatusClean
	switch {
	case hasHigh || score >= 25:
		status = StatusHigh
	case len(findings) > 0:
		status = StatusWarn
	}
	if findings == nil {
		findings = []Finding{}
	}
	return Report{Status: status, Score: score, Findings: findings}
}

func isExecutableBinary(name string, data []byte) bool {
	if len(data) >= 4 {
		// ELF
		if bytes.Equal(data[:4], []byte{0x7f, 'E', 'L', 'F'}) {
			return true
		}
		// Mach-O (32/64/fat)
		if bytes.Equal(data[:4], []byte{0xfe, 0xed, 0xfa, 0xce}) ||
			bytes.Equal(data[:4], []byte{0xfe, 0xed, 0xfa, 0xcf}) ||
			bytes.Equal(data[:4], []byte{0xcf, 0xfa, 0xed, 0xfe}) ||
			bytes.Equal(data[:4], []byte{0xce, 0xfa, 0xed, 0xfe}) ||
			bytes.Equal(data[:4], []byte{0xca, 0xfe, 0xba, 0xbe}) {
			return true
		}
	}
	ext := strings.ToLower(path.Ext(name))
	if len(data) >= 2 && data[0] == 'M' && data[1] == 'Z' && (ext == ".exe" || ext == ".dll" || ext == ".com" || ext == ".bin") {
		return true
	}
	return false
}

// isLikelyBinary returns true when data contains NUL bytes or predominantly non-text control characters in its prefix.
func isLikelyBinary(data []byte) bool {
	sample := data
	if len(sample) > 8192 {
		sample = sample[:8192]
	}
	if bytes.IndexByte(sample, 0) >= 0 {
		return true
	}
	if utf8.Valid(sample) {
		return false
	}
	nonPrint := 0
	for _, b := range sample {
		if b < 0x20 && b != '\t' && b != '\n' && b != '\r' {
			nonPrint++
		}
	}
	return len(sample) > 0 && nonPrint*10 > len(sample)*3
}

// joinLineContinuations folds shell backslash-newline continuations while preserving starting line numbers.
func joinLineContinuations(rawLines []string) ([]string, []int) {
	out := make([]string, 0, len(rawLines))
	nums := make([]int, 0, len(rawLines))
	for i := 0; i < len(rawLines); i++ {
		startLine := i + 1
		cur := strings.TrimSuffix(rawLines[i], "\r")
		for strings.HasSuffix(cur, `\`) && i+1 < len(rawLines) {
			cur = strings.TrimSuffix(cur, `\`) + " " + strings.TrimSpace(strings.TrimSuffix(rawLines[i+1], "\r"))
			i++
		}
		out = append(out, cur)
		nums = append(nums, startLine)
	}
	return out, nums
}

func isScriptPath(name string) bool {
	switch strings.ToLower(path.Ext(name)) {
	case ".sh", ".bash", ".zsh", ".py", ".js", ".mjs", ".cjs", ".ts", ".mts", ".rb", ".pl", ".ps1":
		return true
	default:
		return false
	}
}

func isTextOrScriptPath(name string) bool {
	if isScriptPath(name) {
		return true
	}
	switch strings.ToLower(path.Ext(name)) {
	case ".md", ".markdown", ".txt", ".json", ".yaml", ".yml", ".toml", ".xml", ".html", ".htm", ".csv", ".ini", ".cfg", ".conf", ".env":
		return true
	default:
		return strings.EqualFold(path.Base(name), "SKILL.md")
	}
}

// decodeUTF16IfBOM converts UTF-16 LE/BE text with BOM into UTF-8 so BOM-encoded prompt injections or scripts are still scanned.
func decodeUTF16IfBOM(data []byte) []byte {
	if len(data) < 2 {
		return data
	}
	le := data[0] == 0xFF && data[1] == 0xFE
	be := data[0] == 0xFE && data[1] == 0xFF
	if !le && !be {
		return data
	}
	body := data[2:]
	n := len(body) / 2
	var b strings.Builder
	b.Grow(n)
	for i := 0; i+1 < len(body); i += 2 {
		var u uint16
		if le {
			u = uint16(body[i]) | uint16(body[i+1])<<8
		} else {
			u = uint16(body[i])<<8 | uint16(body[i+1])
		}
		if u == 0 {
			b.WriteByte(' ')
		} else {
			b.WriteRune(rune(u))
		}
	}
	return []byte(b.String())
}

func hasStealthUnicode(line string, firstLine bool) bool {
	for i, r := range line {
		// Allow standard UTF-8 BOM at byte 0 of line 1.
		if firstLine && i == 0 && r == '\uFEFF' {
			continue
		}
		switch {
		case r == '\u200B' || r == '\u200C' || r == '\u200D' || r == '\u2060' || r == '\uFEFF':
			return true
		case r >= '\u202A' && r <= '\u202E':
			return true
		case r >= '\u2066' && r <= '\u2069':
			return true
		}
	}
	return false
}
