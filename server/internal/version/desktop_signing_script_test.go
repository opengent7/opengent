package version_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestDesktopDevSigningPowerShellContract(t *testing.T) {
	t.Parallel()

	scriptPath := filepath.Join("..", "..", "..", "scripts", "desktop-dev-signing.ps1")
	raw, err := os.ReadFile(scriptPath)
	if err != nil {
		t.Fatalf("read %s: %v", scriptPath, err)
	}
	src := string(raw)

	// Strip comment lines before checking forbidden cmdlets/APIs so explanatory comments do not false-positive.
	var codeLines []string
	for line := range strings.SplitSeq(src, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "#") {
			continue
		}
		codeLines = append(codeLines, trimmed)
	}
	codeOnly := strings.Join(codeLines, "\n")

	// 1. Guard against Set-Acl and SetOwner in non-elevated Windows OpenSSH sessions
	// (PowerShell 5.1 Set-Acl / ObjectSecurity.SetOwner touch Owner/SACL and fail with SeSecurityPrivilege).
	if matched, _ := regexp.MatchString(`(?i)\bSet-Acl\b`, codeOnly); matched {
		t.Fatal("desktop-dev-signing.ps1 must not call Set-Acl (fails with SeSecurityPrivilege in non-elevated SSH); use GetAccessControl('Access') / SetAccessControl")
	}
	if strings.Contains(codeOnly, ".SetOwner(") {
		t.Fatal("desktop-dev-signing.ps1 must not call .SetOwner( (requires privilege / fails in non-elevated SSH)")
	}
	for _, requiredDACL := range []string{
		"GetAccessControl('Access')",
		"SetAccessControl(",
		"AreAccessRulesProtected",
	} {
		if !strings.Contains(codeOnly, requiredDACL) {
			t.Fatalf("desktop-dev-signing.ps1 missing DACL-only idempotent guard %q", requiredDACL)
		}
	}

	// 2. Guard Python 3 discovery for node-gyp in non-interactive SSH (NuGet tools\Python*\tools\python.exe,
	// skipping Microsoft\WindowsApps stub, and restoring PYTHON + PATH in finally).
	for _, requiredPython := range []string{
		"WindowsApps",
		`tools\Python*\tools\python.exe`,
		"PYTHON = $resolvedPython",
		"PATH = $augmentedPath",
	} {
		if !strings.Contains(codeOnly, requiredPython) {
			t.Fatalf("desktop-dev-signing.ps1 missing non-interactive SSH Python discovery contract %q", requiredPython)
		}
	}

	// 3. Guard optional -CopyToDir artifact staging with byte-length verification.
	for _, requiredStaging := range []string{
		"[string]$CopyToDir",
		"Artifact size mismatch after copying",
	} {
		if !strings.Contains(codeOnly, requiredStaging) {
			t.Fatalf("desktop-dev-signing.ps1 missing -CopyToDir artifact staging contract %q", requiredStaging)
		}
	}

	// 4. Brace balance sanity check across non-comment lines.
	openBraces := strings.Count(codeOnly, "{")
	closeBraces := strings.Count(codeOnly, "}")
	if openBraces != closeBraces || openBraces == 0 {
		t.Fatalf("unbalanced braces in desktop-dev-signing.ps1: open=%d close=%d", openBraces, closeBraces)
	}
}
