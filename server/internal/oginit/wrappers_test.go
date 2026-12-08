package oginit

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/domain"
)

func repoRootFromOGInit(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func TestRuntimeWrapperScriptsR8Guards(t *testing.T) {
	binDir := filepath.Join(repoRootFromOGInit(t), "runtime", "bin")
	entries, err := os.ReadDir(binDir)
	if err != nil {
		t.Fatalf("read runtime/bin: %v", err)
	}
	if len(entries) < 7 {
		t.Fatalf("expected >=7 wrapper scripts in runtime/bin, got %d", len(entries))
	}

	for _, e := range entries {
		p := filepath.Join(binDir, e.Name())
		info, err := e.Info()
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode()&0o111 == 0 {
			t.Errorf("wrapper %s must be executable (mode=%o)", e.Name(), info.Mode())
		}
		cmd := exec.CommandContext(t.Context(), "sh", "-n", p)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("sh -n %s failed: %v\n%s", e.Name(), err, out)
		}
	}

	blockedCases := []struct {
		wrapper string
		args    []string
	}{
		{"claude", []string{"login"}},
		{"claude", []string{"setup-token"}},
		{"claude", []string{"auth", "login"}},
		{"codex", []string{"login"}},
		{"qwen", []string{"auth"}},
		{"qwen", []string{"login"}},
		{"opencode", []string{"login"}},
		{"opencode", []string{"auth", "login"}},
		{"opencode", []string{"--log-level", "DEBUG", "auth", "login"}},
		{"opencode", []string{"--cwd", "/tmp", "login"}},
		{"pi", []string{"login"}},
		{"pi", []string{"auth", "login"}},
		{"pi", []string{"--provider", "anthropic", "auth", "login"}},
		{"pi", []string{"--model", "gpt-5", "login"}},
		{"agy", []string{"login"}},
		{"agy", []string{"auth", "login"}},
		{"agy", []string{"--profile", "work", "login"}},
		{"agy", []string{"--config", "/tmp/c", "auth", "login"}},
		{"agy", []string{"acp", "--login"}},
		{"agy", []string{"--login=oauth"}},
	}
	for _, tc := range blockedCases {
		t.Run(tc.wrapper+" "+strings.Join(tc.args, " "), func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), "sh", append([]string{filepath.Join(binDir, tc.wrapper)}, tc.args...)...)
			out, err := cmd.CombinedOutput()
			if err == nil {
				t.Fatalf("expected %s %v to be blocked by R8, got exit 0:\n%s", tc.wrapper, tc.args, out)
			}
			if !strings.Contains(string(out), "OpenGent:") {
				t.Fatalf("expected OpenGent R8 notice on stderr, got:\n%s", out)
			}
		})
	}

	// Channel C override resolution: ~/.opengent/cli/<key>/current/opengent-entry takes precedence,
	// while R8 login guard still blocks sign-in subcommands.
	overrideCases := []struct {
		wrapper string
		key     string
	}{
		{"claude", "claude-code"},
		{"codex", "codex"},
		{"opencode", "opencode"},
		{"pi", "pi"},
		{"agy", "antigravity"},
	}
	for _, tc := range overrideCases {
		t.Run("override/"+tc.wrapper, func(t *testing.T) {
			home := t.TempDir()
			curDir := filepath.Join(home, ".opengent", "cli", tc.key, "current")
			if err := os.MkdirAll(curDir, 0o700); err != nil {
				t.Fatal(err)
			}
			entry := filepath.Join(curDir, "opengent-entry")
			if err := os.WriteFile(entry, []byte("#!/bin/sh\necho \"OVERRIDE_"+tc.key+" $*\"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(entry, 0o700); err != nil { //nolint:gosec // 测试用临时可执行脚本
				t.Fatal(err)
			}
			cmd := exec.CommandContext(t.Context(), "sh", filepath.Join(binDir, tc.wrapper), "--version")
			cmd.Env = append(os.Environ(), "HOME="+home)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("%s --version via override failed: %v\n%s", tc.wrapper, err, out)
			}
			if strings.TrimSpace(string(out)) != "OVERRIDE_"+tc.key+" --version" {
				t.Fatalf("unexpected override output for %s: %q", tc.wrapper, string(out))
			}

			// R8 must still block login even when override is active.
			blocked := exec.CommandContext(t.Context(), "sh", filepath.Join(binDir, tc.wrapper), "login")
			blocked.Env = append(os.Environ(), "HOME="+home)
			bout, berr := blocked.CombinedOutput()
			if berr == nil || !strings.Contains(string(bout), "OpenGent:") {
				t.Fatalf("expected R8 block with active override for %s, err=%v out=%s", tc.wrapper, berr, bout)
			}
		})
	}
}

func TestWriteRuntimeManifestScriptRoundTrip(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not installed")
	}
	script := filepath.Join(repoRootFromOGInit(t), "runtime", "scripts", "write-runtime-manifest.py")
	dir := t.TempDir()
	srcPath := filepath.Join(dir, "SOURCE")
	outPath := filepath.Join(dir, "runtime.json")
	if err := os.WriteFile(srcPath, []byte("archive t3-0.1.15-linux-x64.tar.gz\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	cmd := exec.CommandContext(t.Context(), "python3", script,
		"v0.2.0", "0.1.15", "0.1.10", "trusted_issuer,ide:code-server,acp:qwen-code,agent-packages,managed_policy",
		"--cli", "claude-code=2.1.300",
		"--cli", "codex=0.162.1",
		"--cli", "opencode=2.4.6",
		"--cli", "pi=1.8.0",
		"--cli", "antigravity=1.5.26",
	)
	cmd.Env = append(os.Environ(),
		"OPENGENT_T3_SOURCE_PATH="+srcPath,
		"OPENGENT_MANIFEST_OUTPUT_PATH="+outPath,
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("write-runtime-manifest.py failed: %v\n%s", err, out)
	}

	raw, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	m, err := domain.ParseRuntimeManifestJSON(raw)
	if err != nil {
		t.Fatalf("ParseRuntimeManifestJSON: %v\n%s", err, raw)
	}
	if m.Version != "v0.2.0" || m.T3Version != "0.1.15" || m.MinClientVersion != "0.1.10" {
		t.Fatalf("unexpected manifest header: %+v", m)
	}
	wantCLIs := map[string]string{
		"antigravity": "1.5.26",
		"claude-code": "2.1.300",
		"codex":       "0.162.1",
		"opencode":    "2.4.6",
		"pi":          "1.8.0",
	}
	for k, want := range wantCLIs {
		if m.CLIs[k] != want {
			t.Fatalf("m.CLIs[%q] = %q, want %q", k, m.CLIs[k], want)
		}
	}
}

func TestRuntimeWrappersD129PersonalLoginSwitch(t *testing.T) {
	binDir := filepath.Join(repoRootFromOGInit(t), "runtime", "bin")
	home := t.TempDir()
	for _, key := range []string{"claude-code", "codex", "opencode", "pi", "antigravity"} {
		entry := filepath.Join(home, ".opengent", "cli", key, "current", "opengent-entry")
		if err := os.MkdirAll(filepath.Dir(entry), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(entry, []byte("#!/bin/sh\necho \"EXEC:$*\"\n"), 0o700); err != nil { //nolint:gosec // 测试可执行桩脚本
			t.Fatal(err)
		}
	}

	runWrapper := func(script, allowEnv string, args ...string) (string, error) {
		cmd := exec.CommandContext(t.Context(), filepath.Join(binDir, script), args...) //nolint:gosec // 仓库固定脚本路径
		cmd.Env = []string{
			"PATH=/usr/bin:/bin",
			"HOME=" + home,
		}
		if allowEnv != "" {
			cmd.Env = append(cmd.Env, domain.EnvPersonalLoginDrivers+"="+allowEnv)
		}
		out, err := cmd.CombinedOutput()
		return string(out), err
	}

	cases := []struct {
		script   string
		driver   string
		otherDrv string
		args     []string
	}{
		{script: "claude", driver: domain.ProviderDriverClaudeAgent, otherDrv: domain.ProviderDriverAntigravity, args: []string{"auth", "login"}},
		{script: "claude", driver: domain.ProviderDriverClaudeAgent, otherDrv: domain.ProviderDriverCodex, args: []string{"setup-token"}},
		{script: "codex", driver: domain.ProviderDriverCodex, otherDrv: domain.ProviderDriverClaudeAgent, args: []string{"login"}},
		{script: "opencode", driver: domain.ProviderDriverOpenCode, otherDrv: domain.ProviderDriverPi, args: []string{"auth", "login"}},
		{script: "pi", driver: domain.ProviderDriverPi, otherDrv: domain.ProviderDriverOpenCode, args: []string{"auth", "login"}},
		{script: "agy", driver: domain.ProviderDriverAntigravity, otherDrv: domain.ProviderDriverClaudeAgent, args: []string{"acp", "--login"}},
		{script: "agy", driver: domain.ProviderDriverAntigravity, otherDrv: domain.ProviderDriverCodex, args: []string{"login"}},
	}

	for _, tc := range cases {
		// 1. Default R8 baseline (unset): must block login.
		if out, err := runWrapper(tc.script, "", tc.args...); err == nil {
			t.Fatalf("%s %v: expected default R8 block, got success: %s", tc.script, tc.args, out)
		}
		// 2. Different driver allowed: must STILL block login (strict per-driver isolation).
		if out, err := runWrapper(tc.script, tc.otherDrv, tc.args...); err == nil {
			t.Fatalf("%s %v: expected block when only %s allowed, got success: %s", tc.script, tc.args, tc.otherDrv, out)
		}
		// 3. Matching driver allowed (in CSV list): must pass through to entry binary.
		out, err := runWrapper(tc.script, tc.otherDrv+","+tc.driver, tc.args...)
		if err != nil {
			t.Fatalf("%s %v: expected pass-through when %s allowed, got err=%v out=%s", tc.script, tc.args, tc.driver, err, out)
		}
		want := "EXEC:" + strings.Join(tc.args, " ")
		if !strings.Contains(out, want) {
			t.Fatalf("%s %v: output %q does not contain %q", tc.script, tc.args, out, want)
		}
	}

	// qwen (acpRegistry) NEVER allows personal login regardless of OPENGENT_PERSONAL_LOGIN_DRIVERS.
	if out, err := runWrapper("qwen", "acpRegistry,qwen-code,claudeAgent,antigravity", "login"); err == nil {
		t.Fatalf("qwen login must never be allowed under D-129, got success: %s", out)
	}
}
