package skillscan

import (
	"fmt"
	"path"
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

	effCmd, effArgs := unwrapStdioCommand(cmdTrim, args)
	base := strings.ToLower(path.Base(strings.ReplaceAll(effCmd, `\`, "/")))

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

	// 5. Literal environment variables (skip platform secret references).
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

func unwrapStdioCommand(command string, args []string) (string, []string) {
	base := strings.ToLower(path.Base(strings.ReplaceAll(command, `\`, "/")))
	if base != "env" {
		return command, args
	}
	i := 0
	for i < len(args) {
		a := strings.TrimSpace(args[i])
		if a == "" {
			i++
			continue
		}
		if a == "--" {
			i++
			break
		}
		if a == "-u" || a == "--unset" || a == "-C" || a == "--chdir" {
			i += 2
			continue
		}
		if strings.HasPrefix(a, "-") {
			i++
			continue
		}
		if strings.Contains(a, "=") && !strings.HasPrefix(a, "=") {
			i++
			continue
		}
		break
	}
	if i < len(args) {
		return strings.TrimSpace(args[i]), args[i+1:]
	}
	return command, args
}

func isShellBinary(base string) bool {
	switch base {
	case "sh", "bash", "zsh", "dash", "ksh", "ash", "csh", "tcsh", "fish", "cmd", "cmd.exe", "powershell", "powershell.exe", "pwsh", "pwsh.exe":
		return true
	default:
		return false
	}
}

func hasShellInlineFlag(base string, args []string) bool {
	isWinShell := base == "cmd" || base == "cmd.exe" || base == "powershell" || base == "powershell.exe" || base == "pwsh" || base == "pwsh.exe"
	for _, a := range args {
		low := strings.ToLower(strings.TrimSpace(a))
		if low == "--" {
			return false
		}
		if isWinShell {
			if low == "/c" || low == "/k" || low == "-c" || low == "-command" || low == "-enc" || low == "-encodedcommand" || low == "-e" {
				return true
			}
			continue
		}
		if low == "-c" || low == "--command" {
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
	case "node", "nodejs", "bun":
		for _, a := range args {
			low := strings.ToLower(strings.TrimSpace(a))
			if low == "--" {
				return false
			}
			if low == "-e" || low == "--eval" || low == "-p" || low == "--print" {
				return true
			}
		}
	case "deno":
		if len(args) > 0 && strings.EqualFold(strings.TrimSpace(args[0]), "eval") {
			return true
		}
	case "python", "python3", "python2":
		for _, a := range args {
			low := strings.ToLower(strings.TrimSpace(a))
			if low == "--" {
				return false
			}
			if low == "-c" {
				return true
			}
		}
	case "ruby", "perl", "php":
		for _, a := range args {
			low := strings.ToLower(strings.TrimSpace(a))
			if low == "--" {
				return false
			}
			if low == "-e" || low == "-r" {
				return true
			}
		}
	}
	return false
}

func checkPackageRunner(base string, args []string, add func(Finding)) {
	switch base {
	case "npx", "bunx", "pnpx", "dlx":
		specs, firstPos := extractNPXPackageSpecs(args)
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
	case "uvx", "pipx":
		specs, firstPos := extractUVXPackageSpecs(args)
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
	case "deno":
		if len(args) > 0 && strings.EqualFold(strings.TrimSpace(args[0]), "run") {
			for i := 1; i < len(args); i++ {
				a := strings.TrimSpace(args[i])
				if strings.HasPrefix(a, "-") {
					continue
				}
				if isRemotePackageSpec(a) {
					add(Finding{
						RuleID:   "mcp_stdio_remote_package",
						Severity: SeverityHigh,
						Category: CategoryExecution,
						Path:     fmt.Sprintf("stdio.args[%d]", i),
						Message:  "Deno runtime executes a remote URL directly",
					})
				}
				break
			}
		}
	}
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
