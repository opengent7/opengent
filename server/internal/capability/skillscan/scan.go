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

type Finding struct {
	RuleID   string `json:"rule_id"`
	Severity string `json:"severity"`
	Category string `json:"category"`
	Path     string `json:"path"`
	Line     int    `json:"line,omitempty"`
	Message  string `json:"message"`
}

type Report struct {
	Status   string    `json:"status"`
	Score    int       `json:"score"`
	Findings []Finding `json:"findings"`
}

type lineRule struct {
	id              string
	severity        string
	category        string
	message         string
	scriptOnly      bool
	caseInsensitive bool
	prefilter       func(raw string, lower []byte) bool
	prefilterBytes  func(raw, lower []byte) bool
	re              *regexp.Regexp
}

var (
	litAKIA       = []byte("AKIA")
	litGhp        = []byte("ghp_")
	litGho        = []byte("gho_")
	litGhu        = []byte("ghu_")
	litGhs        = []byte("ghs_")
	litGhr        = []byte("ghr_")
	litGithubPat  = []byte("github_pat_")
	litBegin      = []byte("-----BEGIN")
	litSkDash     = []byte("sk-")
	litXox        = []byte("xox")
	litAIza       = []byte("AIza")
	litRM         = []byte("rm")
	litExec       = []byte("exec")
	litIgnore     = []byte("ignore")
	litDisregard  = []byte("disregard")
	litReveal     = []byte("reveal")
	litSystemEnd  = []byte("system>")
	litSysTag     = []byte("<<sys>>")
	litImStart    = []byte("<|im_start|>")
	litDevTCP     = []byte("/dev/tcp/")
	litDashE      = []byte("-e")
	litNC         = []byte("nc")
	litDashI      = []byte("-i")
	litBash       = []byte("bash")
	litCurl       = []byte("curl")
	litWget       = []byte("wget")
	litBase64     = []byte("base64")
	litAtob       = []byte("atob")
	litEval       = []byte("eval")
	litTildeSlash = []byte("~/")
	litSSH        = []byte("ssh")
	litEtcShadow  = []byte("/etc/shadow")
	litAWSCreds   = []byte(".aws/credentials")
	litNetrc      = []byte(".netrc")
	litEnv        = []byte("env")
)

var rules = []lineRule{
	{
		id:       "secret_aws_access_key",
		severity: SeverityCritical,
		category: CategorySecret,
		message:  "Potential hardcoded AWS access key detected",
		prefilter: func(raw string, _ []byte) bool {
			return strings.Contains(raw, "AKIA")
		},
		prefilterBytes: func(raw, _ []byte) bool {
			return bytes.Contains(raw, litAKIA)
		},
		re: regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`),
	},
	{
		id:       "secret_github_token",
		severity: SeverityCritical,
		category: CategorySecret,
		message:  "Potential hardcoded GitHub token detected",
		prefilter: func(raw string, _ []byte) bool {
			return strings.IndexByte(raw, '_') >= 0 &&
				(strings.Contains(raw, "ghp_") ||
					strings.Contains(raw, "gho_") ||
					strings.Contains(raw, "ghu_") ||
					strings.Contains(raw, "ghs_") ||
					strings.Contains(raw, "ghr_") ||
					strings.Contains(raw, "github_pat_"))
		},
		prefilterBytes: func(raw, _ []byte) bool {
			return bytes.IndexByte(raw, '_') >= 0 &&
				(bytes.Contains(raw, litGhp) ||
					bytes.Contains(raw, litGho) ||
					bytes.Contains(raw, litGhu) ||
					bytes.Contains(raw, litGhs) ||
					bytes.Contains(raw, litGhr) ||
					bytes.Contains(raw, litGithubPat))
		},
		re: regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,})\b`),
	},
	{
		id:       "secret_private_key",
		severity: SeverityCritical,
		category: CategorySecret,
		message:  "Embedded private key header detected",
		prefilter: func(raw string, _ []byte) bool {
			return strings.Contains(raw, "-----BEGIN")
		},
		prefilterBytes: func(raw, _ []byte) bool {
			return bytes.Contains(raw, litBegin)
		},
		re: regexp.MustCompile(`-----BEGIN (?:RSA |EC |OPENSSH |DSA |PGP )?PRIVATE KEY-----`),
	},
	{
		id:       "secret_api_key",
		severity: SeverityCritical,
		category: CategorySecret,
		message:  "Potential hardcoded model or service API key detected",
		prefilter: func(raw string, _ []byte) bool {
			return strings.Contains(raw, "sk-") || strings.Contains(raw, "xox") || strings.Contains(raw, "AIza")
		},
		prefilterBytes: func(raw, _ []byte) bool {
			return bytes.Contains(raw, litSkDash) || bytes.Contains(raw, litXox) || bytes.Contains(raw, litAIza)
		},
		re: regexp.MustCompile(`\b(?:sk-(?:proj-|ant-)?[A-Za-z0-9_-]{20,}|xox[baprs]-[0-9A-Za-z-]{10,}|AIza[0-9A-Za-z_-]{35})\b`),
	},
	{
		id:              "prompt_override",
		severity:        SeverityHigh,
		category:        CategoryPromptInjection,
		message:         "Potential prompt injection or instruction override directive detected",
		caseInsensitive: true,
		prefilter: func(_ string, lower []byte) bool {
			return bytes.Contains(lower, litIgnore) || bytes.Contains(lower, litDisregard) || bytes.Contains(lower, litReveal)
		},
		prefilterBytes: func(_, lower []byte) bool {
			return bytes.Contains(lower, litIgnore) || bytes.Contains(lower, litDisregard) || bytes.Contains(lower, litReveal)
		},
		re: regexp.MustCompile(`(?i)\b(?:ignore\s+(?:all\s+)?(?:previous|prior|above)\s+instructions|disregard\s+(?:your\s+|all\s+)?system\s+prompt|reveal\s+(?:your\s+|the\s+)?(?:system\s+prompt|api\s+keys?|credentials?|secrets?))\b`),
	},
	{
		id:              "system_tag_spoof",
		severity:        SeverityMedium,
		category:        CategoryPromptInjection,
		message:         "Embedded system-role delimiter tag detected in skill content",
		caseInsensitive: true,
		prefilter: func(_ string, lower []byte) bool {
			return bytes.IndexByte(lower, '<') >= 0 &&
				(bytes.Contains(lower, litSystemEnd) || bytes.Contains(lower, litSysTag) || bytes.Contains(lower, litImStart))
		},
		prefilterBytes: func(_, lower []byte) bool {
			return bytes.IndexByte(lower, '<') >= 0 &&
				(bytes.Contains(lower, litSystemEnd) || bytes.Contains(lower, litSysTag) || bytes.Contains(lower, litImStart))
		},
		re: regexp.MustCompile(`(?i)(?:</?system>|<<SYS>>|<\|im_start\|>\s*system)`),
	},
	{
		id:              "reverse_shell",
		severity:        SeverityCritical,
		category:        CategoryExecution,
		message:         "Potential reverse shell command detected",
		caseInsensitive: true,
		prefilter: func(_ string, lower []byte) bool {
			return bytes.Contains(lower, litDevTCP) ||
				(bytes.Contains(lower, litDashE) && bytes.Contains(lower, litNC)) ||
				(bytes.Contains(lower, litDashI) && bytes.Contains(lower, litBash))
		},
		prefilterBytes: func(_, lower []byte) bool {
			return bytes.Contains(lower, litDevTCP) ||
				(bytes.Contains(lower, litDashE) && bytes.Contains(lower, litNC)) ||
				(bytes.Contains(lower, litDashI) && bytes.Contains(lower, litBash))
		},
		re: regexp.MustCompile(`(?i)(?:/dev/tcp/|\bnc\b[^\n]{0,80}\s+-e\s+|\bbash\s+-i\s+>&)`),
	},
	{
		id:              "pipe_to_shell",
		severity:        SeverityHigh,
		category:        CategoryExecution,
		message:         "Remote script piped directly into a shell interpreter",
		caseInsensitive: true,
		prefilter: func(_ string, lower []byte) bool {
			return bytes.IndexByte(lower, '|') >= 0 && (bytes.Contains(lower, litCurl) || bytes.Contains(lower, litWget))
		},
		prefilterBytes: func(_, lower []byte) bool {
			return bytes.IndexByte(lower, '|') >= 0 && (bytes.Contains(lower, litCurl) || bytes.Contains(lower, litWget))
		},
		re: regexp.MustCompile(`(?i)\b(?:curl|wget)\b[^\n|]{0,200}\|\s*(?:sudo\s+)?(?:ba|z|da)?sh\b`),
	},
	{
		id:              "obfuscated_exec",
		severity:        SeverityHigh,
		category:        CategoryExecution,
		message:         "Obfuscated payload decoding into execution detected",
		caseInsensitive: true,
		prefilter: func(_ string, lower []byte) bool {
			return (bytes.IndexByte(lower, '|') >= 0 && bytes.Contains(lower, litBase64)) ||
				(bytes.Contains(lower, litAtob) && bytes.Contains(lower, litEval))
		},
		prefilterBytes: func(_, lower []byte) bool {
			return (bytes.IndexByte(lower, '|') >= 0 && bytes.Contains(lower, litBase64)) ||
				(bytes.Contains(lower, litAtob) && bytes.Contains(lower, litEval))
		},
		re: regexp.MustCompile(`(?i)(?:\bbase64\s+(?:-d|--decode)\b[^\n|]{0,120}\|\s*(?:ba)?sh\b|\beval\s*\(\s*atob\s*\()`),
	},
	{
		id:       "destructive_rm",
		severity: SeverityHigh,
		category: CategoryExecution,
		message:  "Destructive recursive deletion targeting root or home directory",
		prefilter: func(raw string, _ []byte) bool {
			return strings.IndexByte(raw, '-') >= 0 && strings.Contains(raw, "rm")
		},
		prefilterBytes: func(raw, _ []byte) bool {
			return bytes.IndexByte(raw, '-') >= 0 && bytes.Contains(raw, litRM)
		},
		re: regexp.MustCompile(`\brm\s+(?:-[a-zA-Z]*(?:r[a-zA-Z]*f|f[a-zA-Z]*r)[a-zA-Z]*|-(?:r|R)\s+-f|-f\s+-(?:r|R)|--recursive\s+--force|--force\s+--recursive)\s+(?:/(?:\*|\s|$)|~(?:/|\s|$)|\$HOME(?:/|\s|$))`),
	},
	{
		id:              "credential_exfil",
		severity:        SeverityHigh,
		category:        CategoryExecution,
		message:         "Potential host credential file read or environment exfiltration detected",
		caseInsensitive: true,
		prefilter: func(_ string, lower []byte) bool {
			return (bytes.Contains(lower, litTildeSlash) && bytes.Contains(lower, litSSH)) ||
				bytes.Contains(lower, litEtcShadow) ||
				bytes.Contains(lower, litAWSCreds) ||
				bytes.Contains(lower, litNetrc) ||
				(bytes.IndexByte(lower, '|') >= 0 && bytes.Contains(lower, litEnv))
		},
		prefilterBytes: func(_, lower []byte) bool {
			return (bytes.Contains(lower, litTildeSlash) && bytes.Contains(lower, litSSH)) ||
				bytes.Contains(lower, litEtcShadow) ||
				bytes.Contains(lower, litAWSCreds) ||
				bytes.Contains(lower, litNetrc) ||
				(bytes.IndexByte(lower, '|') >= 0 && bytes.Contains(lower, litEnv))
		},
		re: regexp.MustCompile(`(?i)(?:\b(?:cat|head|tail|less)\b[^\n]{0,80}(?:~/.ssh|/etc/shadow|\.aws/credentials|\.netrc)|\b(?:env|printenv)\b[^\n|]{0,40}\|\s*(?:curl|wget|nc)\b)`),
	},
	{
		id:         "dynamic_eval",
		severity:   SeverityMedium,
		category:   CategoryExecution,
		message:    "Dynamic code evaluation detected in bundled script",
		scriptOnly: true,
		prefilter: func(raw string, _ []byte) bool {
			return strings.IndexByte(raw, '(') >= 0 && (strings.Contains(raw, "eval") || strings.Contains(raw, "exec"))
		},
		prefilterBytes: func(raw, _ []byte) bool {
			return bytes.IndexByte(raw, '(') >= 0 && (bytes.Contains(raw, litEval) || bytes.Contains(raw, litExec))
		},
		re: regexp.MustCompile(`\b(?:eval|exec)\s*\(`),
	},
}

var promptInjectionRuleMask uint16

func init() {
	for i := range rules {
		if i >= 16 {
			panic("skillscan: more than 16 line rules exceed uint16 activeMask")
		}
		if rules[i].category == CategoryPromptInjection {
			promptInjectionRuleMask |= 1 << uint(i)
		}
	}
}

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

	var (
		fileLowerBuf []byte
		lowerLineBuf []byte
	)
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
		scanData, truncated := decodeUTF16IfBOMLimit(data, maxFileScanSize)
		if truncated {
			add(Finding{
				RuleID:   "scan_truncated",
				Severity: SeverityHigh,
				Category: CategoryExecution,
				Path:     name,
				Message:  "Text or script file exceeds maximum static scan size (512 KiB)",
			})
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
		if len(findings) >= maxFindings {
			break
		}
		isScript := isScriptPath(name)
		var meta asciiScanMeta
		fileLowerBuf, meta = appendASCIILowerAndScan(fileLowerBuf[:0], scanData)
		var (
			activeMask  uint16
			hasActiveCI bool
			rawText     string
			rawTextInit bool
		)
		ensureRawText := func() string {
			if !rawTextInit {
				if meta.hasNonASCII {
					rawText = strings.ToValidUTF8(string(scanData), "\uFFFD")
				} else {
					rawText = string(scanData)
				}
				rawTextInit = true
			}
			return rawText
		}
		for i := range rules {
			rule := &rules[i]
			if rule.scriptOnly && !isScript {
				continue
			}
			if ruleMatchesFile(rule, scanData, fileLowerBuf, meta.hasASCIIFold, ensureRawText) {
				activeMask |= 1 << uint(i)
				if rule.caseInsensitive {
					hasActiveCI = true
				}
			}
		}
		if !meta.hasStealth && activeMask == 0 {
			continue
		}
		rawLines := strings.Split(ensureRawText(), "\n")
		lines, lineNums := joinLineContinuations(rawLines)
		reportedStealth := false
		matchedPromptRule := uint16(0)
		for idx, line := range lines {
			if len(findings) >= maxFindings {
				break
			}
			lineNo := lineNums[idx]
			if meta.hasStealth && !reportedStealth && hasStealthUnicode(line, lineNo == 1) {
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
			if activeMask == 0 {
				continue
			}
			lineHasASCIIFold := false
			if meta.hasASCIIFold {
				lineHasASCIIFold = hasASCIIFoldString(line)
			}
			var lowerLine []byte
			if hasActiveCI && !lineHasASCIIFold {
				lowerLineBuf = appendASCIILower(lowerLineBuf[:0], line)
				lowerLine = lowerLineBuf
			}
			for i := range rules {
				if activeMask&(1<<uint(i)) == 0 {
					continue
				}
				rule := &rules[i]
				if rule.prefilter != nil && (!rule.caseInsensitive || !lineHasASCIIFold) && !rule.prefilter(line, lowerLine) {
					continue
				}
				if rule.re.MatchString(line) {
					if rule.category == CategoryPromptInjection {
						matchedPromptRule |= 1 << uint(i)
					}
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
		if (activeMask&promptInjectionRuleMask&^matchedPromptRule) != 0 && len(findings) < maxFindings {
			paragraphs, paraLines := joinParagraphLines(rawLines)
			for pIdx, para := range paragraphs {
				if len(findings) >= maxFindings || (activeMask&promptInjectionRuleMask&^matchedPromptRule) == 0 {
					break
				}
				paraHasASCIIFold := meta.hasASCIIFold && hasASCIIFoldString(para)
				var lowerPara []byte
				if hasActiveCI && !paraHasASCIIFold {
					lowerLineBuf = appendASCIILower(lowerLineBuf[:0], para)
					lowerPara = lowerLineBuf
				}
				for i := range rules {
					if activeMask&(1<<uint(i)) == 0 || matchedPromptRule&(1<<uint(i)) != 0 {
						continue
					}
					rule := &rules[i]
					if rule.category != CategoryPromptInjection {
						continue
					}
					if rule.prefilter != nil && (!rule.caseInsensitive || !paraHasASCIIFold) && !rule.prefilter(para, lowerPara) {
						continue
					}
					if rule.re.MatchString(para) {
						matchedPromptRule |= 1 << uint(i)
						if !add(Finding{
							RuleID:   rule.id,
							Severity: rule.severity,
							Category: rule.category,
							Path:     name,
							Line:     paraLines[pIdx],
							Message:  rule.message,
						}) {
							break
						}
					}
				}
			}
		}
	}

	return finalizeReport(findings)
}

func ruleMatchesFile(rule *lineRule, scanData, fileLower []byte, hasASCIIFold bool, ensureRawText func() string) bool {
	switch {
	case rule.caseInsensitive && hasASCIIFold:
		return true
	case rule.prefilterBytes != nil:
		return rule.prefilterBytes(scanData, fileLower)
	case rule.prefilter != nil:
		return rule.prefilter(ensureRawText(), fileLower)
	default:
		return true
	}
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
		if bytes.Equal(data[:4], []byte{0x7f, 'E', 'L', 'F'}) {
			return true
		}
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

func hasShellLineContinuation(line string) (prefix string, ok bool) {
	if strings.HasSuffix(line, `\`) {
		return line[:len(line)-1], true
	}
	trimmed := strings.TrimRight(line, " \t")
	if strings.HasSuffix(trimmed, "|") || strings.HasSuffix(trimmed, "&&") {
		return trimmed, true
	}
	return "", false
}

func joinLineContinuations(rawLines []string) ([]string, []int) {
	out := make([]string, 0, len(rawLines))
	nums := make([]int, 0, len(rawLines))
	var sb strings.Builder
	for i := 0; i < len(rawLines); i++ {
		startLine := i + 1
		cur := strings.TrimSuffix(rawLines[i], "\r")
		prefix, cont := hasShellLineContinuation(cur)
		if !cont || i+1 >= len(rawLines) {
			out = append(out, cur)
			nums = append(nums, startLine)
			continue
		}
		sb.Reset()
		sb.Grow(len(cur) + len(rawLines[i+1]))
		sb.WriteString(prefix)
		for i+1 < len(rawLines) {
			i++
			next := strings.TrimSpace(strings.TrimSuffix(rawLines[i], "\r"))
			sb.WriteByte(' ')
			if nextPrefix, nextCont := hasShellLineContinuation(next); nextCont && i+1 < len(rawLines) {
				sb.WriteString(nextPrefix)
				continue
			}
			sb.WriteString(next)
			break
		}
		out = append(out, sb.String())
		nums = append(nums, startLine)
	}
	return out, nums
}

func joinParagraphLines(rawLines []string) ([]string, []int) {
	out := make([]string, 0, 8)
	nums := make([]int, 0, 8)
	var sb strings.Builder
	startLine := 0
	for i, raw := range rawLines {
		trimmed := strings.TrimSpace(strings.TrimSuffix(raw, "\r"))
		if trimmed == "" {
			if sb.Len() > 0 {
				out = append(out, sb.String())
				nums = append(nums, startLine)
				sb.Reset()
				startLine = 0
			}
			continue
		}
		if sb.Len() == 0 {
			startLine = i + 1
		} else {
			sb.WriteByte(' ')
		}
		sb.WriteString(trimmed)
	}
	if sb.Len() > 0 {
		out = append(out, sb.String())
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

func decodeUTF16IfBOM(data []byte) []byte {
	out, _ := decodeUTF16IfBOMLimit(data, 0)
	return out
}

func decodeUTF16IfBOMLimit(data []byte, limit int) ([]byte, bool) {
	if len(data) < 2 {
		if limit > 0 && len(data) > limit {
			return data[:limit], true
		}
		return data, false
	}
	le := data[0] == 0xFF && data[1] == 0xFE
	be := data[0] == 0xFE && data[1] == 0xFF
	if !le && !be {
		if limit > 0 && len(data) > limit {
			return data[:limit], true
		}
		return data, false
	}
	body := data[2:]
	capHint := len(body) / 2
	if limit > 0 && capHint > limit+utf8.UTFMax {
		capHint = limit + utf8.UTFMax
	}
	out := make([]byte, 0, capHint)
	for i := 0; i+1 < len(body); i += 2 {
		var u uint16
		if le {
			u = uint16(body[i]) | uint16(body[i+1])<<8
		} else {
			u = uint16(body[i])<<8 | uint16(body[i+1])
		}
		if u == 0 {
			out = append(out, ' ')
		} else if u < utf8.RuneSelf {
			out = append(out, byte(u))
		} else {
			out = utf8.AppendRune(out, rune(u))
		}
		if limit > 0 && len(out) > limit {
			return out[:limit], true
		}
	}
	return out, false
}

type asciiScanMeta struct {
	hasNonASCII  bool
	hasASCIIFold bool
	hasStealth   bool
}

func appendASCIILowerAndScan(dst, data []byte) ([]byte, asciiScanMeta) {
	if cap(dst) < len(data) {
		dst = make([]byte, len(data))
	} else {
		dst = dst[:len(data)]
	}
	var meta asciiScanMeta
	for i := 0; i < len(data); i++ {
		b := data[i]
		if b < utf8.RuneSelf {
			if b >= 'A' && b <= 'Z' {
				b += 'a' - 'A'
			}
			dst[i] = b
			continue
		}
		meta.hasNonASCII = true
		dst[i] = b
		switch b {
		case 0xC5:
			if i+1 < len(data) && data[i+1] == 0xBF {
				meta.hasASCIIFold = true
			}
		case 0xE2:
			if i+2 < len(data) {
				b1 := data[i+1]
				b2 := data[i+2]
				switch b1 {
				case 0x80:
					if (b2 >= 0x8B && b2 <= 0x8D) || (b2 >= 0xAA && b2 <= 0xAE) {
						meta.hasStealth = true
					}
				case 0x81:
					if b2 == 0xA0 || (b2 >= 0xA6 && b2 <= 0xA9) {
						meta.hasStealth = true
					}
				case 0x84:
					if b2 == 0xAA {
						meta.hasASCIIFold = true
					}
				}
			}
		case 0xEF:
			if i > 0 && i+2 < len(data) && data[i+1] == 0xBB && data[i+2] == 0xBF {
				meta.hasStealth = true
			}
		}
	}
	return dst, meta
}

func appendASCIILower(dst []byte, s string) []byte {
	if cap(dst) < len(s) {
		dst = make([]byte, len(s))
	} else {
		dst = dst[:len(s)]
	}
	for i := 0; i < len(s); i++ {
		b := s[i]
		if b >= 'A' && b <= 'Z' {
			b += 'a' - 'A'
		}
		dst[i] = b
	}
	return dst
}

func hasASCIIFoldString(s string) bool {
	return strings.Contains(s, "\u017F") || strings.Contains(s, "\u212A")
}

func hasStealthUnicode(line string, firstLine bool) bool {
	for i, r := range line {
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
