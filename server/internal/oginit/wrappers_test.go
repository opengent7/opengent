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
		{"claude", []string{"--model", "sonnet", "login"}},
		{"claude", []string{"--model", "sonnet", "setup-token"}},
		{"claude", []string{"--model", "sonnet", "auth", "login"}},
		{"claude", []string{"--", "auth", "login"}},
		{"claude", []string{"--", "setup-token"}},
		{"claude", []string{"-p", "auth", "login"}},
		{"claude", []string{"--print", "auth", "login"}},
		{"claude", []string{"--add-dir", "/a", "/b", "auth", "login"}},
		{"codex", []string{"login"}},
		{"codex", []string{"--model", "o3", "login"}},
		{"codex", []string{"-p", "prof", "login"}},
		{"codex", []string{"-m", "exec", "login"}},
		{"codex", []string{"-m", "--", "login"}},
		{"codex", []string{"-p", "login", "login"}},
		{"qwen", []string{"auth"}},
		{"qwen", []string{"login"}},
		{"qwen", []string{"--model", "qwen3", "login"}},
		{"qwen", []string{"--model", "qwen3", "auth"}},
		{"qwen", []string{"--model", "acp", "auth"}},
		{"qwen", []string{"--model", "exec", "login"}},
		{"qwen", []string{"-p", "foo", "auth"}},
		{"qwen", []string{"--", "auth"}},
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

			blocked := exec.CommandContext(t.Context(), "sh", filepath.Join(binDir, tc.wrapper), "login")
			blocked.Env = append(os.Environ(), "HOME="+home)
			bout, berr := blocked.CombinedOutput()
			if berr == nil || !strings.Contains(string(bout), "OpenGent:") {
				t.Fatalf("expected R8 block with active override for %s, err=%v out=%s", tc.wrapper, berr, bout)
			}
		})
	}

	t.Run("allowed non-login invocations pass through", func(t *testing.T) {
		home := t.TempDir()
		for _, pathParts := range [][]string{
			{".opengent", "cli", "claude-code", "current", "opengent-entry"},
			{".opengent", "cli", "codex", "current", "opengent-entry"},
			{".opengent", "acp", "qwen-code", "current", "opengent-entry"},
		} {
			entry := filepath.Join(append([]string{home}, pathParts...)...)
			if err := os.MkdirAll(filepath.Dir(entry), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(entry, []byte("#!/bin/sh\necho \"PASS:$*\"\n"), 0o700); err != nil { //nolint:gosec // test mock executable
				t.Fatal(err)
			}
		}
		allowedCases := []struct {
			wrapper string
			args    []string
		}{
			{"claude", []string{"auth", "status"}},
			{"claude", []string{"-p", "fix the login page"}},
			{"codex", []string{"exec", "fix the login page"}},
			{"codex", []string{"-p", "login", "--version"}},
			{"codex", []string{"--", "login"}},
			{"qwen", []string{"acp"}},
			{"qwen", []string{"-p", "explain auth flow"}},
		}
		for _, tc := range allowedCases {
			cmd := exec.CommandContext(t.Context(), "sh", append([]string{filepath.Join(binDir, tc.wrapper)}, tc.args...)...)
			cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + home}
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("expected %s %v to pass through, err=%v out=%s", tc.wrapper, tc.args, err, out)
			}
			want := "PASS:" + strings.Join(tc.args, " ")
			if strings.TrimSpace(string(out)) != want {
				t.Fatalf("%s %v output = %q, want %q", tc.wrapper, tc.args, string(out), want)
			}
		}
	})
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

	baseOut := filepath.Join(dir, "runtime-base.json")
	baseCmd := exec.CommandContext(t.Context(), "python3", script,
		"v0.2.0", "0.1.15", "", "trusted_issuer,ide:code-server,managed_policy",
	)
	baseCmd.Env = append(os.Environ(),
		"OPENGENT_T3_SOURCE_PATH="+srcPath,
		"OPENGENT_MANIFEST_OUTPUT_PATH="+baseOut,
	)
	if out, err := baseCmd.CombinedOutput(); err != nil {
		t.Fatalf("write-runtime-manifest.py (base) failed: %v\n%s", err, out)
	}
	baseRaw, err := os.ReadFile(baseOut)
	if err != nil {
		t.Fatal(err)
	}
	baseManifest, err := domain.ParseRuntimeManifestJSON(baseRaw)
	if err != nil {
		t.Fatalf("ParseRuntimeManifestJSON(base): %v\n%s", err, baseRaw)
	}
	if len(baseManifest.CLIs) != 0 {
		t.Fatalf("expected empty CLIs for base manifest, got %+v", baseManifest.CLIs)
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
		if out, err := runWrapper(tc.script, "", tc.args...); err == nil {
			t.Fatalf("%s %v: expected default R8 block, got success: %s", tc.script, tc.args, out)
		}
		if out, err := runWrapper(tc.script, tc.otherDrv, tc.args...); err == nil {
			t.Fatalf("%s %v: expected block when only %s allowed, got success: %s", tc.script, tc.args, tc.otherDrv, out)
		}
		out, err := runWrapper(tc.script, tc.otherDrv+","+tc.driver, tc.args...)
		if err != nil {
			t.Fatalf("%s %v: expected pass-through when %s allowed, got err=%v out=%s", tc.script, tc.args, tc.driver, err, out)
		}
		want := "EXEC:" + strings.Join(tc.args, " ")
		if !strings.Contains(out, want) {
			t.Fatalf("%s %v: output %q does not contain %q", tc.script, tc.args, out, want)
		}
	}

	if out, err := runWrapper("qwen", "acpRegistry,qwen-code,claudeAgent,antigravity", "login"); err == nil {
		t.Fatalf("qwen login must never be allowed under D-129, got success: %s", out)
	}
}

func TestRuntimeWrappersMissingBinaryExits127WithNotice(t *testing.T) {
	binDir := filepath.Join(repoRootFromOGInit(t), "runtime", "bin")
	home := t.TempDir()
	cases := []struct {
		wrapper  string
		realPath string
	}{
		{"claude", "/usr/local/bin/claude"},
		{"codex", "/usr/local/bin/codex"},
		{"opencode", "/usr/local/bin/opencode"},
		{"pi", "/usr/local/bin/pi"},
		{"agy", "/usr/local/bin/agy"},
	}
	for _, tc := range cases {
		t.Run(tc.wrapper, func(t *testing.T) {
			if _, err := os.Stat(tc.realPath); err == nil {
				t.Skipf("host has %s installed; skipping missing-binary test", tc.realPath)
			}
			cmd := exec.CommandContext(t.Context(), "sh", filepath.Join(binDir, tc.wrapper), "--version")
			cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + home}
			out, err := cmd.CombinedOutput()
			var exitErr *exec.ExitError
			if err == nil || !strings.Contains(string(out), "not installed in this runtime image") {
				t.Fatalf("%s --version: want exit 127 + clear notice, got err=%v out=%s", tc.wrapper, err, out)
			}
			if !strings.Contains(string(out), "OpenGent:") {
				t.Fatalf("%s --version missing OpenGent prefix: %s", tc.wrapper, out)
			}
			if ok := execErrorExitCode(err, &exitErr); !ok || exitErr.ExitCode() != 127 {
				t.Fatalf("%s --version exit code = %v, want 127", err, 127)
			}
		})
	}
}

func execErrorExitCode(err error, target **exec.ExitError) bool {
	if ee, ok := err.(*exec.ExitError); ok {
		*target = ee
		return true
	}
	return false
}

func TestRuntimeDockerfileModularCLIContract(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(repoRootFromOGInit(t), "runtime", "Dockerfile"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	_, fullStage, ok := strings.Cut(text, "FROM base AS full")
	if !ok {
		t.Fatal("runtime/Dockerfile missing 'FROM base AS full' stage")
	}
	var copyKeys []string
	var cliOrderLabel string
	for _, line := range strings.Split(fullStage, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "COPY --link --from=cli-") {
			rest := strings.TrimPrefix(trimmed, "COPY --link --from=cli-")
			key, _, found := strings.Cut(rest, " ")
			wantSuffix := "/out-" + key + "/ /"
			if !found || !strings.HasSuffix(trimmed, wantSuffix) {
				t.Fatalf("malformed modular CLI COPY line: %q (must end with %q so BuildKit History encodes CLI key)", trimmed, wantSuffix)
			}
			copyKeys = append(copyKeys, key)
		}
		if strings.Contains(trimmed, `io.opengent.runtime.cli_order="`) {
			_, after, _ := strings.Cut(trimmed, `io.opengent.runtime.cli_order="`)
			cliOrderLabel, _, _ = strings.Cut(after, `"`)
		}
	}
	wantOrder := strings.Join(copyKeys, ",")
	if cliOrderLabel == "" || cliOrderLabel != wantOrder {
		t.Fatalf("io.opengent.runtime.cli_order = %q, want %q matching COPY --link order", cliOrderLabel, wantOrder)
	}
	norm, err := domain.NormalizeSelectedRuntimeCLIs(copyKeys)
	if err != nil {
		t.Fatalf("COPY --link keys %v failed domain.NormalizeSelectedRuntimeCLIs: %v", copyKeys, err)
	}
	if len(norm) != len(domain.SelectableRuntimeCLIs()) {
		t.Fatalf("COPY --link keys %v do not cover all selectable CLIs %v", copyKeys, domain.SelectableRuntimeCLIs())
	}
}

func TestRuntimeDockerfileIncludesGitSSHAndGH(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(repoRootFromOGInit(t), "runtime", "Dockerfile"))
	if err != nil {
		t.Fatal(err)
	}
	osDepsStage, _, ok := strings.Cut(string(raw), "FROM ${NODE_BASE_IMAGE} AS cli-")
	if !ok {
		t.Fatal("runtime/Dockerfile missing os-deps stage boundary")
	}
	for _, pkg := range []string{"git", "openssh-client", "gh"} {
		if !strings.Contains(osDepsStage, pkg) {
			t.Fatalf("runtime/Dockerfile os-deps stage missing required package %q", pkg)
		}
	}
}
