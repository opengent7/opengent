package oginit

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSelfCheck(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(map[bool]string{false: "pass and skip", true: "failure"}[fail], func(t *testing.T) {
			home := t.TempDir()
			checks := selfCheck(context.Background(), home, "t3", func(_ context.Context, bin string) ([]byte, error) {
				if bin == "claude" {
					return nil, exec.ErrNotFound
				}
				if bin == "codex" && fail {
					return nil, errors.New("secret stderr must never be reported")
				}
				return []byte("CLI 1.2.3\nsecret must never be reported"), nil
			})
			require.Equal(t, Check{Name: "t3", Status: "pass", Detail: "1.2.3"}, checks[0])
			require.Equal(t, map[bool]string{false: "pass", true: "fail"}[fail], checks[1].Status)
			require.Equal(t, "skip", checks[2].Status)
			require.Equal(t, "pass", checks[3].Status)
			entries, err := os.ReadDir(home)
			require.NoError(t, err)
			require.Empty(t, entries)
			for _, c := range checks {
				require.NotContains(t, c.Detail, "secret")
			}
		})
	}
	checks := selfCheck(context.Background(), filepath.Join(t.TempDir(), "missing"), "t3", func(context.Context, string) ([]byte, error) { return nil, exec.ErrNotFound })
	require.Equal(t, "fail", checks[0].Status)
	require.Equal(t, "fail", checks[3].Status)
}

func TestSelfCheckReportsRuntimeStatus(t *testing.T) {
	for _, running := range []bool{false, true} {
		s := &Server{Agent: &fakeAgent{}, Runtime: &fakeRuntime{running: running}, Logger: quiet}
		r := s.Handle(context.Background(), Request{Op: OpSelfCheck})
		require.True(t, r.OK)
		require.Equal(t, map[bool]string{false: "fail", true: "pass"}[running], r.Checks[len(r.Checks)-1].Status)
	}
}

func TestSelfCheckModularRuntimeManifestFragments(t *testing.T) {
	// 1. 0-Provider base image: skips codex and claude even when wrapper would exit 127.
	baseDir := t.TempDir()
	manifestPath := filepath.Join(baseDir, "runtime.json")
	require.NoError(t, os.WriteFile(manifestPath, []byte(`{"schema":1,"version":"v0.2.0","t3_version":"0.1.15","features":[],"clis":{}}`), 0o600))
	require.NoError(t, os.MkdirAll(filepath.Join(baseDir, "runtime.d", "cli"), 0o750))

	home := t.TempDir()
	realBinDir := t.TempDir()
	checks := selfCheckWithOptions(context.Background(), home, "t3", manifestPath, realBinDir, func(_ context.Context, bin string) ([]byte, error) {
		if bin == "t3" {
			return []byte("t3 0.1.15"), nil
		}
		return nil, errors.New("exit status 127")
	})
	require.Equal(t, Check{Name: "t3", Status: "pass", Detail: "0.1.15"}, checks[0])
	require.Equal(t, Check{Name: "codex", Status: "skip", Detail: "not included in runtime image"}, checks[1])
	require.Equal(t, Check{Name: "claude", Status: "skip", Detail: "not included in runtime image"}, checks[2])
	require.Equal(t, "pass", checks[3].Status)

	// 2. Variant with runtime.d/cli/codex.json checks codex (and fails if broken) while skipping claude.
	require.NoError(t, os.WriteFile(filepath.Join(baseDir, "runtime.d", "cli", "codex.json"), []byte(`{"key":"codex","version":"0.162.1"}`), 0o600))
	checks = selfCheckWithOptions(context.Background(), home, "t3", manifestPath, realBinDir, func(_ context.Context, bin string) ([]byte, error) {
		if bin == "t3" {
			return []byte("t3 0.1.15"), nil
		}
		if bin == "codex" {
			return []byte("codex-cli 0.162.1"), nil
		}
		return nil, errors.New("exit status 127")
	})
	require.Equal(t, Check{Name: "codex", Status: "pass", Detail: "0.162.1"}, checks[1])
	require.Equal(t, Check{Name: "claude", Status: "skip", Detail: "not included in runtime image"}, checks[2])

	// 3. Channel C override for claude on 0-CLI base forces claude check to run.
	overrideEntry := filepath.Join(home, ".opengent", "cli", "claude-code", "current", "opengent-entry")
	require.NoError(t, os.MkdirAll(filepath.Dir(overrideEntry), 0o750))
	require.NoError(t, os.WriteFile(overrideEntry, []byte("#!/bin/sh\necho 2.1.300\n"), 0o700)) //nolint:gosec // 测试用临时脚本
	checks = selfCheckWithOptions(context.Background(), home, "t3", manifestPath, realBinDir, func(_ context.Context, bin string) ([]byte, error) {
		return []byte(bin + " 2.1.300"), nil
	})
	require.Equal(t, Check{Name: "claude", Status: "pass", Detail: "2.1.300"}, checks[2])
}

func TestSelfCheckCoreCLIsAndCapabilityAdapters(t *testing.T) {
	baseDir := t.TempDir()
	manifestPath := filepath.Join(baseDir, "runtime.json")
	require.NoError(t, os.WriteFile(manifestPath, []byte(`{"schema":1,"version":"v0.2.0","t3_version":"0.1.15","features":[],"clis":{"opencode":"0.5.0","pi":"0.9.1","antigravity":"1.4.2"}}`), 0o600))
	require.NoError(t, os.MkdirAll(filepath.Join(baseDir, "runtime.d", "cli"), 0o750))

	home := t.TempDir()
	realBinDir := t.TempDir()
	checks := selfCheckWithOptions(context.Background(), home, "t3", manifestPath, realBinDir, func(_ context.Context, bin string) ([]byte, error) {
		switch bin {
		case "t3":
			return []byte("t3 0.1.15"), nil
		case "opencode":
			return []byte("opencode 0.5.0"), nil
		case "pi":
			return []byte("pi 0.9.1"), nil
		case "agy":
			return []byte("antigravity 1.4.2"), nil
		default:
			return nil, exec.ErrNotFound
		}
	})
	byName := make(map[string]Check, len(checks))
	for _, c := range checks {
		byName[c.Name] = c
	}
	require.Equal(t, Check{Name: "opencode", Status: "pass", Detail: "0.5.0"}, byName["opencode"])
	require.Equal(t, Check{Name: "pi", Status: "pass", Detail: "0.9.1"}, byName["pi"])
	require.Equal(t, Check{Name: "antigravity", Status: "pass", Detail: "1.4.2"}, byName["antigravity"])
	require.Equal(t, "pass", byName["capability_adapters"].Status)

	// Obstructing an adapter path with a regular file must fail capability_adapters.
	require.NoError(t, os.WriteFile(filepath.Join(home, ".codex"), []byte("not a dir"), 0o600))
	obstructed := selfCheckWithOptions(context.Background(), home, "t3", manifestPath, realBinDir, func(_ context.Context, bin string) ([]byte, error) {
		return []byte(bin + " 1.0.0"), nil
	})
	var capCheck Check
	for _, c := range obstructed {
		if c.Name == "capability_adapters" {
			capCheck = c
		}
	}
	require.Equal(t, "fail", capCheck.Status)
	require.Contains(t, capCheck.Detail, ".codex")

	// A CLI explicitly declared in the runtime manifest that is missing on PATH must fail, not skip.
	missingDeclared := selfCheckWithOptions(context.Background(), t.TempDir(), "t3", manifestPath, realBinDir, func(_ context.Context, bin string) ([]byte, error) {
		if bin == "t3" {
			return []byte("t3 0.1.15"), nil
		}
		return nil, exec.ErrNotFound
	})
	missingByName := make(map[string]Check, len(missingDeclared))
	for _, c := range missingDeclared {
		missingByName[c.Name] = c
	}
	require.Equal(t, Check{Name: "opencode", Status: "fail", Detail: "declared CLI binary not found"}, missingByName["opencode"])
	require.Equal(t, Check{Name: "codex", Status: "skip", Detail: "not included in runtime image"}, missingByName["codex"])
}
