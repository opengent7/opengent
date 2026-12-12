package imagebuild

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestSmokeScriptOptionalCLIs(t *testing.T) {
	t.Parallel()

	writeExec := func(t *testing.T, path, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil { //nolint:gosec // 测试可执行脚本
			t.Fatal(err)
		}
	}

	setupBase := func(t *testing.T, modular bool) (root, optDir, localBin string) {
		t.Helper()
		root = t.TempDir()
		optDir = filepath.Join(root, "opt", "opengent")
		localBin = filepath.Join(root, "usr", "local", "bin")
		if err := os.MkdirAll(localBin, 0o750); err != nil {
			t.Fatal(err)
		}
		if modular {
			if err := os.MkdirAll(filepath.Join(optDir, "runtime.d", "cli"), 0o750); err != nil {
				t.Fatal(err)
			}
		}
		writeExec(t, filepath.Join(optDir, "runtime", "og-init"), `printf '{"name":"t3","status":"pass"}\n'`)
		writeExec(t, filepath.Join(optDir, "runtime", "runtime-agent"), `exit 0`)
		writeExec(t, filepath.Join(localBin, "t3"), `echo "t3 v0.1.15"`)
		writeExec(t, filepath.Join(localBin, "node"), `echo "v24.22.0"`)
		// Stub bash so login-shell-path check stays isolated inside the temp root.
		writeExec(t, filepath.Join(localBin, "bash"), `echo "`+filepath.Join(localBin, "t3")+`"`)
		// R8 wrapper stubs always exist in /opt/opengent/bin and exit 127 when real binary is missing.
		writeExec(t, filepath.Join(optDir, "bin", "codex"), `exit 127`)
		writeExec(t, filepath.Join(optDir, "bin", "claude"), `exit 127`)
		return root, optDir, localBin
	}

	runSmoke := func(t *testing.T, optDir, localBin string, includeWrapperOnPath bool) (string, error) {
		t.Helper()
		script := SmokeScript(nil)
		script = strings.ReplaceAll(script, "/opt/opengent", optDir)
		script = strings.ReplaceAll(script, "/usr/local/bin", localBin)
		pathVal := localBin + ":/usr/bin:/bin"
		if includeWrapperOnPath {
			pathVal = filepath.Join(optDir, "bin") + ":" + pathVal
		}
		cmd := exec.Command("/bin/sh", "-c", script) //nolint:gosec // 测试执行受控 SmokeScript
		cmd.Env = []string{"PATH=" + pathVal, "TMPDIR=" + t.TempDir()}
		out, err := cmd.CombinedOutput()
		return string(out), err
	}

	t.Run("modular codex-only skips missing claude and passes", func(t *testing.T) {
		t.Parallel()
		_, optDir, localBin := setupBase(t, true)
		if err := os.WriteFile(filepath.Join(optDir, "runtime.d", "cli", "codex.json"), []byte(`{"key":"codex","version":"0.162.1"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		writeExec(t, filepath.Join(localBin, "codex"), `echo "codex-cli 0.162.1"`)

		out, err := runSmoke(t, optDir, localBin, false)
		if err != nil {
			t.Fatalf("expected smoke pass, got %v:\n%s", err, out)
		}
		if !strings.Contains(out, "[smoke] ok   codex: codex-cli 0.162.1") || !strings.Contains(out, "[smoke] skip claude: not installed") {
			t.Fatalf("unexpected smoke output:\n%s", out)
		}
	})

	t.Run("modular base skips both even when wrappers are on PATH", func(t *testing.T) {
		t.Parallel()
		_, optDir, localBin := setupBase(t, true)

		out, err := runSmoke(t, optDir, localBin, true)
		if err != nil {
			t.Fatalf("expected smoke pass, got %v:\n%s", err, out)
		}
		if !strings.Contains(out, "[smoke] skip codex: not installed") || !strings.Contains(out, "[smoke] skip claude: not installed") {
			t.Fatalf("unexpected smoke output:\n%s", out)
		}
	})

	t.Run("modular codex-only fails when selected codex binary is broken", func(t *testing.T) {
		t.Parallel()
		_, optDir, localBin := setupBase(t, true)
		if err := os.WriteFile(filepath.Join(optDir, "runtime.d", "cli", "codex.json"), []byte(`{"key":"codex","version":"0.162.1"}`), 0o600); err != nil {
			t.Fatal(err)
		}

		out, err := runSmoke(t, optDir, localBin, false)
		if err == nil {
			t.Fatalf("expected smoke failure when declared codex is missing:\n%s", out)
		}
		if !strings.Contains(out, "[smoke] FAIL codex:") {
			t.Fatalf("expected codex failure in output:\n%s", out)
		}
	})

	t.Run("modular base runs tenant-installed claude binary", func(t *testing.T) {
		t.Parallel()
		_, optDir, localBin := setupBase(t, true)
		writeExec(t, filepath.Join(localBin, "claude"), `echo "2.1.300 (Claude Code)"`)

		out, err := runSmoke(t, optDir, localBin, false)
		if err != nil {
			t.Fatalf("expected smoke pass, got %v:\n%s", err, out)
		}
		if !strings.Contains(out, "[smoke] skip codex: not installed") || !strings.Contains(out, "[smoke] ok   claude: 2.1.300") {
			t.Fatalf("unexpected smoke output:\n%s", out)
		}
	})

	t.Run("legacy monolithic runtime requires both codex and claude", func(t *testing.T) {
		t.Parallel()
		_, optDir, localBin := setupBase(t, false)
		writeExec(t, filepath.Join(localBin, "codex"), `echo "codex-cli 0.162.1"`)

		out, err := runSmoke(t, optDir, localBin, false)
		if err == nil {
			t.Fatalf("expected legacy runtime without claude to fail:\n%s", out)
		}
		if !strings.Contains(out, "[smoke] FAIL claude:") {
			t.Fatalf("expected claude failure in output:\n%s", out)
		}
	})
}
