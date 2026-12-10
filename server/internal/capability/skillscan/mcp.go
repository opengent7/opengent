package skillscan

import (
	"fmt"
	"path"
	"regexp"
	"strings"
)

// MCPStdioEnv represents one environment entry on a stdio MCP Server.
// Secret-referenced entries (SecretID != "") are never inspected as literals.
type MCPStdioEnv struct {
	Name     string
	Value    string
	SecretID string
}

var dangerousStdioEnvNames = map[string]bool{
	"LD_PRELOAD":            true,
	"LD_LIBRARY_PATH":       true,
	"DYLD_INSERT_LIBRARIES": true,
	"DYLD_LIBRARY_PATH":     true,
	"NODE_OPTIONS":          true,
	"PYTHONPATH":            true,
	"PYTHONSTARTUP":         true,
	"BASH_ENV":              true,
	"ENV":                   true,
	"PROMPT_COMMAND":        true,
	"ZDOTDIR":               true,
}

var (
	versionedPythonRE = regexp.MustCompile(`^python(?:\d+(?:\.\d+)*)?$`)
	versionedNodeRE   = regexp.MustCompile(`^node(?:js)?(?:\d+(?:\.\d+)*)?$`)
	versionedRubyRE   = regexp.MustCompile(`^ruby(?:\d+(?:\.\d+)*)?$`)
	versionedPerlRE   = regexp.MustCompile(`^perl(?:\d+(?:\.\d+)*)?$`)
	versionedPHPRE    = regexp.MustCompile(`^php(?:\d+(?:\.\d+)*)?$`)
	versionedBunRE    = regexp.MustCompile(`^bun(?:\d+(?:\.\d+)*)?$`)
	versionedDenoRE   = regexp.MustCompile(`^deno(?:\d+(?:\.\d+)*)?$`)
	versionedPwshRE   = regexp.MustCompile(`^pwsh(?:\d+(?:\.\d+)*)?$`)
)

// ScanMCPStdio statically inspects a stdio MCP Server command, args, and literal
// environment values. Findings never echo argument or environment literal values.
func ScanMCPStdio(command string, args []string, env []MCPStdioEnv) Report {
	var findings []Finding
	seen := map[string]bool{}
	add := func(f Finding) {
		if len(findings) >= maxFindings {
			return
		}
		key := f.RuleID + "\x00" + f.Path
		if seen[key] {
			return
		}
		seen[key] = true
		findings = append(findings, f)
	}

	cmdTrim := strings.TrimSpace(command)
	checkStealthAndNUL := func(p, s string) {
		if strings.IndexByte(s, 0) >= 0 {
			add(Finding{
				RuleID:   "nul_byte_in_text",
				Severity: SeverityMedium,
				Category: CategoryPromptInjection,
				Path:     p,
				Message:  "Unexpected NUL byte inside stdio MCP configuration",
			})
		}
		if hasStealthUnicode(s, false) {
			add(Finding{
				RuleID:   "hidden_unicode",
				Severity: SeverityHigh,
				Category: CategoryPromptInjection,
				Path:     p,
				Message:  "Invisible zero-width or bidirectional control characters detected",
			})
		}
	}
	checkStealthAndNUL("stdio.command", cmdTrim)
	for i, a := range args {
		checkStealthAndNUL(fmt.Sprintf("stdio.args[%d]", i), a)
	}

	effCmd, effArgs, inlineEnvs := unwrapStdioCommand(cmdTrim, args)
	base := normalizeBinaryName(effCmd)

	// 1. Inline shell execution (sh/bash/zsh/powershell/cmd -c / -enc).
	if isShellBinary(base) && hasShellInlineFlag(base, effArgs) {
		add(Finding{
			RuleID:   "mcp_stdio_shell_inline",
			Severity: SeverityHigh,
			Category: CategoryExecution,
			Path:     "stdio.command",
			Message:  "Shell interpreter configured for inline command execution",
		})
	}

	// 2. Scripting interpreter inline code evaluation (node -e, python -c, etc.).
	if isInterpreterEval(base, effArgs) {
		add(Finding{
			RuleID:   "mcp_stdio_interpreter_eval",
			Severity: SeverityHigh,
			Category: CategoryExecution,
			Path:     "stdio.command",
			Message:  "Scripting runtime configured for inline code evaluation",
		})
	}

	// 3. Package runner remote URL / git / archive execution and unpinned runner warning.
	checkPackageRunner(base, effArgs, add)

	// 4. Dangerous execution patterns and hardcoded secrets in command/args.
	joined := strings.TrimSpace(cmdTrim + " " + strings.Join(args, " "))
	for _, r := range rules {
		if r.category != CategoryExecution && r.category != CategorySecret {
			continue
		}
		if r.scriptOnly {
			continue
		}
		matched := false
		for i, a := range args {
			if r.re.MatchString(a) {
				add(Finding{
					RuleID:   r.id,
					Severity: r.severity,
					Category: r.category,
					Path:     fmt.Sprintf("stdio.args[%d]", i),
					Message:  r.message,
				})
				matched = true
			}
		}
		if !matched && r.re.MatchString(joined) {
			add(Finding{
				RuleID:   r.id,
				Severity: r.severity,
				Category: r.category,
				Path:     "stdio.command",
				Message:  r.message,
			})
		}
	}

	// 5. Inline wrapper environment assignments (e.g. `env LD_PRELOAD=... node ...`).
	for _, assign := range inlineEnvs {
		k, v, ok := strings.Cut(assign, "=")
		if !ok {
			continue
		}
		upper := strings.ToUpper(strings.TrimSpace(k))
		if dangerousStdioEnvNames[upper] && strings.TrimSpace(v) != "" {
			add(Finding{
				RuleID:   "mcp_stdio_dangerous_env",
				Severity: SeverityHigh,
				Category: CategoryExecution,
				Path:     "stdio.command",
				Message:  "Process loader or runtime injection environment variable configured on stdio MCP server",
			})
		}
	}

	// 6. Literal environment variables (skip platform secret references).
	for _, e := range env {
		name := strings.TrimSpace(e.Name)
		upper := strings.ToUpper(name)
		envPath := "stdio.env." + name
		if dangerousStdioEnvNames[upper] && (e.SecretID != "" || strings.TrimSpace(e.Value) != "") {
			add(Finding{
				RuleID:   "mcp_stdio_dangerous_env",
				Severity: SeverityHigh,
				Category: CategoryExecution,
				Path:     envPath,
				Message:  "Process loader or runtime injection environment variable configured on stdio MCP server",
			})
		}
		if e.SecretID != "" || e.Value == "" {
			continue
		}
		checkStealthAndNUL(envPath, e.Value)
		for _, r := range rules {
			if r.category != CategorySecret {
				continue
			}
			if r.re.MatchString(e.Value) {
				add(Finding{
					RuleID:   r.id,
					Severity: r.severity,
					Category: r.category,
					Path:     envPath,
					Message:  "Potential hardcoded credential in literal stdio environment variable; use a platform secret reference instead",
				})
			}
		}
	}

	return finalizeReport(findings)
}

func normalizeBinaryName(cmd string) string {
	base := strings.ToLower(path.Base(strings.ReplaceAll(strings.TrimSpace(cmd), `\`, "/")))
	for _, suf := range []string{".exe", ".cmd", ".bat", ".com"} {
		if strings.HasSuffix(base, suf) {
			base = strings.TrimSuffix(base, suf)
			break
		}
	}
	switch {
	case versionedPythonRE.MatchString(base):
		return "python"
	case versionedNodeRE.MatchString(base):
		return "node"
	case versionedRubyRE.MatchString(base):
		return "ruby"
	case versionedPerlRE.MatchString(base):
		return "perl"
	case versionedPHPRE.MatchString(base):
		return "php"
	case versionedBunRE.MatchString(base):
		return "bun"
	case versionedDenoRE.MatchString(base):
		return "deno"
	case versionedPwshRE.MatchString(base):
		return "pwsh"
	default:
		return base
	}
}

func unwrapStdioCommand(command string, args []string) (string, []string, []string) {
	curCmd := strings.TrimSpace(command)
	curArgs := args
	var envAssigns []string

	for range 8 {
		base := normalizeBinaryName(curCmd)
		var nextCmd string
		var nextArgs []string
		var ok bool

		switch base {
		case "env":
			nextCmd, nextArgs, envAssigns, ok = unwrapEnv(curArgs, envAssigns)
		case "busybox":
			if len(curArgs) > 0 {
				cand := strings.TrimSpace(curArgs[0])
				if cand != "" && !strings.HasPrefix(cand, "-") {
					nextCmd, nextArgs, ok = cand, curArgs[1:], true
				}
			}
		case "nohup", "setsid", "exec", "command", "time":
			nextCmd, nextArgs, ok = unwrapFlagOnly(curArgs, nil)
		case "nice":
			nextCmd, nextArgs, ok = unwrapFlagOnly(curArgs, map[string]bool{"-n": true, "--adjustment": true})
		case "timeout":
			nextCmd, nextArgs, ok = unwrapTimeout(curArgs)
		case "sudo", "doas":
			nextCmd, nextArgs, envAssigns, ok = unwrapSudo(curArgs, envAssigns)
		case "stdbuf", "ionice", "chrt":
			nextCmd, nextArgs, ok = unwrapFlagOnly(curArgs, map[string]bool{"-i": true, "-o": true, "-e": true, "-c": true, "-n": true, "-p": true})
		}
		if !ok || nextCmd == "" {
			break
		}
		curCmd, curArgs = nextCmd, nextArgs
	}
	return curCmd, curArgs, envAssigns
}

func unwrapEnv(args []string, envAssigns []string) (string, []string, []string, bool) {
	work := append([]string(nil), args...)
	endOfOpts := false
	splits := 0
	for i := 0; i < len(work); {
		a := strings.TrimSpace(work[i])
		if a == "" {
			i++
			continue
		}
		if !endOfOpts {
			if a == "--" {
				endOfOpts = true
				i++
				continue
			}
			if a == "-S" || a == "--split-string" {
				if i+1 < len(work) && splits < 8 {
					splits++
					toks := splitShellLikeTokens(work[i+1])
					work = append(toks, work[i+2:]...)
					i = 0
					continue
				}
				return "", nil, envAssigns, false
			}
			if strings.HasPrefix(a, "--split-string=") {
				if splits >= 8 {
					return "", nil, envAssigns, false
				}
				splits++
				toks := splitShellLikeTokens(strings.TrimPrefix(a, "--split-string="))
				work = append(toks, work[i+1:]...)
				i = 0
				continue
			}
			if strings.HasPrefix(a, "-S") && len(a) > 2 {
				if splits >= 8 {
					return "", nil, envAssigns, false
				}
				splits++
				toks := splitShellLikeTokens(a[2:])
				work = append(toks, work[i+1:]...)
				i = 0
				continue
			}
			if a == "-u" || a == "--unset" || a == "-C" || a == "--chdir" || a == "--default-signal" || a == "--ignore-signal" || a == "--block-signal" {
				i += 2
				continue
			}
			if strings.HasPrefix(a, "-") {
				i++
				continue
			}
		}
		if strings.Contains(a, "=") && !strings.HasPrefix(a, "=") {
			envAssigns = append(envAssigns, a)
			i++
			continue
		}
		return a, work[i+1:], envAssigns, true
	}
	return "", nil, envAssigns, false
}

func unwrapSudo(args []string, envAssigns []string) (string, []string, []string, bool) {
	takesVal := map[string]bool{
		"-u": true, "--user": true, "-g": true, "--group": true,
		"-C": true, "-h": true, "-p": true, "-r": true, "-t": true, "-T": true, "-D": true, "-R": true, "-U": true,
	}
	endOfOpts := false
	for i := 0; i < len(args); {
		a := strings.TrimSpace(args[i])
		if a == "" {
			i++
			continue
		}
		if !endOfOpts {
			if a == "--" {
				endOfOpts = true
				i++
				continue
			}
			if takesVal[a] {
				i += 2
				continue
			}
			if strings.HasPrefix(a, "-") {
				i++
				continue
			}
		}
		if strings.Contains(a, "=") && !strings.HasPrefix(a, "=") {
			envAssigns = append(envAssigns, a)
			i++
			continue
		}
		return a, args[i+1:], envAssigns, true
	}
	return "", nil, envAssigns, false
}

func unwrapTimeout(args []string) (string, []string, bool) {
	takesVal := map[string]bool{"-k": true, "--kill-after": true, "-s": true, "--signal": true}
	seenDuration := false
	for i := 0; i < len(args); {
		a := strings.TrimSpace(args[i])
		if a == "" {
			i++
			continue
		}
		if a == "--" {
			i++
			if !seenDuration && i < len(args) {
				i++ // skip duration
			}
			if i < len(args) {
				return strings.TrimSpace(args[i]), args[i+1:], true
			}
			return "", nil, false
		}
		if !seenDuration {
			if takesVal[a] {
				i += 2
				continue
			}
			if strings.HasPrefix(a, "-") {
				i++
				continue
			}
			seenDuration = true
			i++
			continue
		}
		return a, args[i+1:], true
	}
	return "", nil, false
}

func unwrapFlagOnly(args []string, takesVal map[string]bool) (string, []string, bool) {
	for i := 0; i < len(args); {
		a := strings.TrimSpace(args[i])
		if a == "" {
			i++
			continue
		}
		if a == "--" {
			i++
			if i < len(args) {
				return strings.TrimSpace(args[i]), args[i+1:], true
			}
			return "", nil, false
		}
		if takesVal != nil && takesVal[a] {
			i += 2
			continue
		}
		if strings.HasPrefix(a, "-") {
			i++
			continue
		}
		return a, args[i+1:], true
	}
	return "", nil, false
}

// splitShellLikeTokens splits an `env -S` string respecting single/double quotes and backslash escapes.
func splitShellLikeTokens(s string) []string {
	var out []string
	var cur strings.Builder
	inSingle := false
	inDouble := false
	escaped := false
	hasTok := false

	flush := func() {
		if hasTok {
			out = append(out, cur.String())
			cur.Reset()
			hasTok = false
		}
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if escaped {
			cur.WriteByte(c)
			hasTok = true
			escaped = false
			continue
		}
		if !inSingle && c == '\\' {
			escaped = true
			hasTok = true
			continue
		}
		if !inDouble && c == '\'' {
			inSingle = !inSingle
			hasTok = true
			continue
		}
		if !inSingle && c == '"' {
			inDouble = !inDouble
			hasTok = true
			continue
		}
		if !inSingle && !inDouble && (c == ' ' || c == '\t' || c == '\n' || c == '\r') {
			flush()
			continue
		}
		cur.WriteByte(c)
		hasTok = true
	}
	flush()
	return out
}

func isShellBinary(base string) bool {
	switch base {
	case "sh", "bash", "zsh", "dash", "ksh", "ash", "csh", "tcsh", "fish", "cmd", "powershell", "pwsh":
		return true
	default:
		return false
	}
}

func hasShellInlineFlag(base string, args []string) bool {
	isWinShell := base == "cmd" || base == "powershell" || base == "pwsh"
	for _, a := range args {
		low := strings.ToLower(strings.TrimSpace(a))
		if low == "--" {
			return false
		}
		if isWinShell {
			if low == "/c" || low == "/k" || strings.HasPrefix(low, "/c:") || strings.HasPrefix(low, "/k:") ||
				low == "-c" || strings.HasPrefix(low, "-c=") ||
				low == "-command" || strings.HasPrefix(low, "-command=") ||
				low == "-enc" || strings.HasPrefix(low, "-enc=") ||
				low == "-encodedcommand" || strings.HasPrefix(low, "-encodedcommand=") ||
				low == "-e" || strings.HasPrefix(low, "-e=") {
				return true
			}
			continue
		}
		if low == "-c" || strings.HasPrefix(low, "-c=") || low == "--command" || strings.HasPrefix(low, "--command=") {
			return true
		}
		if strings.HasPrefix(low, "-") && !strings.HasPrefix(low, "--") && len(low) > 1 && strings.ContainsRune(low[1:], 'c') {
			return true
		}
	}
	return false
}

func isInterpreterEval(base string, args []string) bool {
	switch base {
	case "node", "bun":
		takesVal := map[string]bool{
			"-r": true, "--require": true, "--import": true, "--loader": true,
			"--experimental-loader": true, "-c": true, "--conditions": true,
			"--env-file": true, "--env-file-if-exists": true, "--input-type": true,
		}
		for i := 0; i < len(args); i++ {
			low := strings.ToLower(strings.TrimSpace(args[i]))
			if low == "" {
				continue
			}
			if low == "--" || !strings.HasPrefix(low, "-") {
				return false
			}
			if takesVal[low] {
				i++
				continue
			}
			if low == "-e" || strings.HasPrefix(low, "-e=") ||
				low == "--eval" || strings.HasPrefix(low, "--eval=") ||
				low == "-p" || strings.HasPrefix(low, "-p=") ||
				low == "--print" || strings.HasPrefix(low, "--print=") {
				return true
			}
			if !strings.HasPrefix(low, "--") && len(low) > 1 && (strings.ContainsRune(low[1:], 'e') || strings.ContainsRune(low[1:], 'p')) {
				return true
			}
		}
	case "deno":
		for _, a := range args {
			low := strings.ToLower(strings.TrimSpace(a))
			if low == "" || strings.HasPrefix(low, "-") {
				continue
			}
			return low == "eval"
		}
	case "python":
		for i := 0; i < len(args); i++ {
			low := strings.ToLower(strings.TrimSpace(args[i]))
			if low == "" {
				continue
			}
			if low == "--" || low == "-m" || !strings.HasPrefix(low, "-") {
				return false
			}
			if low == "-w" || low == "-x" {
				i++
				continue
			}
			if low == "-c" || strings.HasPrefix(low, "-c") {
				return true
			}
			if !strings.HasPrefix(low, "--") && len(low) > 1 {
				for _, ch := range low[1:] {
					if ch == 'c' {
						return true
					}
					if ch == 'm' {
						return false
					}
				}
			}
		}
	case "ruby", "perl", "php":
		takesVal := map[string]bool{"-i": true, "-c": true, "-d": true, "-z": true}
		for i := 0; i < len(args); i++ {
			low := strings.ToLower(strings.TrimSpace(args[i]))
			if low == "" {
				continue
			}
			if low == "--" || !strings.HasPrefix(low, "-") {
				return false
			}
			if low == "-e" || strings.HasPrefix(low, "-e=") ||
				low == "-r" || strings.HasPrefix(low, "-r=") ||
				low == "--eval" || strings.HasPrefix(low, "--eval=") {
				return true
			}
			if takesVal[low] {
				i++
				continue
			}
			if !strings.HasPrefix(low, "--") && len(low) > 1 && (strings.ContainsRune(low[1:], 'e') || (base == "php" && strings.ContainsRune(low[1:], 'r'))) {
				return true
			}
		}
	}
	return false
}

func checkPackageRunner(base string, args []string, add func(Finding)) {
	kind, subArgs := normalizePackageRunner(base, args)
	switch kind {
	case "npm_exec":
		specs, firstPos := extractNPXPackageSpecs(subArgs)
		for _, s := range specs {
			if isRemotePackageSpec(s.val) {
				add(Finding{
					RuleID:   "mcp_stdio_remote_package",
					Severity: SeverityHigh,
					Category: CategoryExecution,
					Path:     s.path,
					Message:  "Package runner fetches an unverified remote URL, git repository, or archive",
				})
				return
			}
		}
		if firstPos.val != "" && !hasNPMVersionPin(firstPos.val) {
			add(Finding{
				RuleID:   "mcp_stdio_unpinned_runner",
				Severity: SeverityLow,
				Category: CategoryExecution,
				Path:     firstPos.path,
				Message:  "Package runner invokes a package without an explicit version pin",
			})
		}
	case "py_exec":
		specs, firstPos := extractUVXPackageSpecs(subArgs)
		for _, s := range specs {
			if isRemotePackageSpec(s.val) {
				add(Finding{
					RuleID:   "mcp_stdio_remote_package",
					Severity: SeverityHigh,
					Category: CategoryExecution,
					Path:     s.path,
					Message:  "Package runner fetches an unverified remote URL, git repository, or archive",
				})
				return
			}
		}
		if firstPos.val != "" && !hasPyVersionPin(firstPos.val) {
			add(Finding{
				RuleID:   "mcp_stdio_unpinned_runner",
				Severity: SeverityLow,
				Category: CategoryExecution,
				Path:     firstPos.path,
				Message:  "Package runner invokes a package without an explicit version pin",
			})
		}
	case "deno_run":
		for i, raw := range subArgs {
			a := strings.TrimSpace(raw)
			if a == "" || strings.HasPrefix(a, "-") {
				continue
			}
			if isRemotePackageSpec(a) {
				add(Finding{
					RuleID:   "mcp_stdio_remote_package",
					Severity: SeverityHigh,
					Category: CategoryExecution,
					Path:     fmt.Sprintf("stdio.args[%d]", i+1),
					Message:  "Deno runtime executes a remote URL directly",
				})
			}
			break
		}
	}
}

func normalizePackageRunner(base string, args []string) (string, []string) {
	switch base {
	case "npx", "bunx", "pnpx", "dlx":
		return "npm_exec", args
	case "uvx", "pipx":
		return "py_exec", args
	case "npm":
		if sub, rest, ok := firstSubcommand(args); ok && (sub == "exec" || sub == "x") {
			return "npm_exec", rest
		}
	case "pnpm":
		if sub, rest, ok := firstSubcommand(args); ok && (sub == "dlx" || sub == "exec") {
			return "npm_exec", rest
		}
	case "yarn":
		if sub, rest, ok := firstSubcommand(args); ok && sub == "dlx" {
			return "npm_exec", rest
		}
	case "bun":
		if sub, rest, ok := firstSubcommand(args); ok && sub == "x" {
			return "npm_exec", rest
		}
	case "uv":
		if sub, rest, ok := firstSubcommand(args); ok && sub == "tool" {
			if sub2, rest2, ok2 := firstSubcommand(rest); ok2 && sub2 == "run" {
				return "py_exec", rest2
			}
		}
	case "deno":
		if sub, rest, ok := firstSubcommand(args); ok && sub == "run" {
			return "deno_run", rest
		}
	}
	return "", nil
}

func firstSubcommand(args []string) (string, []string, bool) {
	for i, raw := range args {
		a := strings.TrimSpace(raw)
		if a == "" || strings.HasPrefix(a, "-") {
			continue
		}
		return strings.ToLower(a), args[i+1:], true
	}
	return "", nil, false
}

type argRef struct {
	val  string
	path string
}

func extractNPXPackageSpecs(args []string) (all []argRef, firstPos argRef) {
	for i := 0; i < len(args); i++ {
		a := strings.TrimSpace(args[i])
		if a == "" {
			continue
		}
		if a == "--" {
			if i+1 < len(args) {
				ref := argRef{val: strings.TrimSpace(args[i+1]), path: fmt.Sprintf("stdio.args[%d]", i+1)}
				all = append(all, ref)
				firstPos = ref
			}
			break
		}
		if a == "-p" || a == "--package" {
			if i+1 < len(args) {
				all = append(all, argRef{val: strings.TrimSpace(args[i+1]), path: fmt.Sprintf("stdio.args[%d]", i+1)})
				i++
			}
			continue
		}
		if strings.HasPrefix(a, "--package=") {
			all = append(all, argRef{val: strings.TrimPrefix(a, "--package="), path: fmt.Sprintf("stdio.args[%d]", i)})
			continue
		}
		if strings.HasPrefix(a, "-p=") {
			all = append(all, argRef{val: strings.TrimPrefix(a, "-p="), path: fmt.Sprintf("stdio.args[%d]", i)})
			continue
		}
		if strings.HasPrefix(a, "-") {
			continue
		}
		ref := argRef{val: a, path: fmt.Sprintf("stdio.args[%d]", i)}
		all = append(all, ref)
		firstPos = ref
		break
	}
	return all, firstPos
}

func extractUVXPackageSpecs(args []string) (all []argRef, firstPos argRef) {
	for i := 0; i < len(args); i++ {
		a := strings.TrimSpace(args[i])
		if a == "" {
			continue
		}
		if a == "--" {
			if i+1 < len(args) {
				ref := argRef{val: strings.TrimSpace(args[i+1]), path: fmt.Sprintf("stdio.args[%d]", i+1)}
				all = append(all, ref)
				firstPos = ref
			}
			break
		}
		if a == "--from" || a == "--with" || a == "--with-requirements" {
			if i+1 < len(args) {
				all = append(all, argRef{val: strings.TrimSpace(args[i+1]), path: fmt.Sprintf("stdio.args[%d]", i+1)})
				i++
			}
			continue
		}
		if strings.HasPrefix(a, "--from=") || strings.HasPrefix(a, "--with=") {
			_, val, _ := strings.Cut(a, "=")
			all = append(all, argRef{val: val, path: fmt.Sprintf("stdio.args[%d]", i)})
			continue
		}
		if strings.HasPrefix(a, "-") {
			continue
		}
		ref := argRef{val: a, path: fmt.Sprintf("stdio.args[%d]", i)}
		all = append(all, ref)
		firstPos = ref
		break
	}
	return all, firstPos
}

func isRemotePackageSpec(spec string) bool {
	low := strings.ToLower(strings.TrimSpace(spec))
	if low == "" {
		return false
	}
	if strings.HasPrefix(low, "http://") || strings.HasPrefix(low, "https://") ||
		strings.HasPrefix(low, "git+") || strings.HasPrefix(low, "github:") ||
		strings.HasPrefix(low, "gitlab:") || strings.HasPrefix(low, "bitbucket:") ||
		strings.HasPrefix(low, "ftp://") || strings.Contains(low, "://") {
		return true
	}
	return strings.HasSuffix(low, ".tgz") || strings.HasSuffix(low, ".tar.gz") || strings.HasSuffix(low, ".whl")
}

func hasNPMVersionPin(spec string) bool {
	s := strings.TrimSpace(spec)
	if s == "" {
		return false
	}
	if strings.HasPrefix(s, "@") {
		slash := strings.IndexByte(s, '/')
		if slash < 0 {
			return false
		}
		rest := s[slash+1:]
		at := strings.IndexByte(rest, '@')
		return at > 0 && at < len(rest)-1 && !strings.EqualFold(rest[at+1:], "latest")
	}
	at := strings.IndexByte(s, '@')
	return at > 0 && at < len(s)-1 && !strings.EqualFold(s[at+1:], "latest")
}

func hasPyVersionPin(spec string) bool {
	s := strings.TrimSpace(spec)
	if strings.Contains(s, "==") {
		return true
	}
	if at := strings.IndexByte(s, '@'); at > 0 && at < len(s)-1 {
		return !strings.EqualFold(s[at+1:], "latest")
	}
	return false
}
