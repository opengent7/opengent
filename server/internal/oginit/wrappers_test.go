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
		"v0.2.0", "0.1.15", "0.1.10", "trusted_issuer,ide:code-server,acp:qwen-code,agent-packages",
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
