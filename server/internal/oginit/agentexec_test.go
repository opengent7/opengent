package oginit

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestWriteSecretsDoesNotFollowTemporarySymlink(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "persistent-file")
	require.NoError(t, os.WriteFile(outside, []byte("unchanged"), 0o600))
	require.NoError(t, os.Symlink(outside, filepath.Join(dir, ".og-tmp-token")))
	require.NoError(t, writeSecrets(strings.NewReader(`[{"name":"token","content":"secret"}]`), dir))
	data, err := os.ReadFile(outside) //nolint:gosec // Isolated test fixture.
	require.NoError(t, err)
	require.Equal(t, "unchanged", string(data))
	info, err := os.Lstat(filepath.Join(dir, "token"))
	require.NoError(t, err)
	require.True(t, info.Mode().IsRegular())
	require.Equal(t, os.FileMode(0o400), info.Mode().Perm())
}

func TestWriteSecretsDoesNotReuseTemporaryPermissions(t *testing.T) {
	dir := t.TempDir()
	stale := filepath.Join(dir, ".og-tmp-token")
	require.NoError(t, os.WriteFile(stale, []byte("stale"), 0o600))
	require.NoError(t, writeSecrets(strings.NewReader(`[{"name":"token","content":"secret"}]`), dir))
	info, err := os.Stat(filepath.Join(dir, "token"))
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o400), info.Mode().Perm())
}

func TestWriteAtomicFileCleansUpAfterRenameFailure(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "directory")
	require.NoError(t, os.Mkdir(dst, 0o700))
	require.Error(t, writeAtomicFile(dst, []byte("secret"), 0o400))
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.Equal(t, "directory", entries[0].Name())
}

func TestDecodeCapabilityReportReturnsFailures(t *testing.T) {
	report, err := decodeCapabilityReport([]byte("diagnostic\n" + `{"warnings":["member conflict"],"removed":["codex mcp personal"],"failures":["plugin install failed"]}`))
	if len(report.Warnings) != 1 || report.Warnings[0] != "member conflict" || !slices.Equal(report.Removed, []string{"codex mcp personal"}) {
		t.Fatalf("report: %+v", report)
	}
	if err == nil || !strings.Contains(err.Error(), "plugin install failed") {
		t.Fatalf("failure was not returned: %v", err)
	}
	var applyErr *CapabilityApplyError
	if !errors.As(err, &applyErr) || len(applyErr.Failures) != 1 {
		t.Fatalf("adapter failures must remain distinguishable: %#v", err)
	}
}

func TestWriteFilesFromStdinMergesSettingsAndDeletesFiles(t *testing.T) {
	home := t.TempDir()
	settingsPath := filepath.Join(home, ".t3", "userdata", "settings.json")
	if err := os.MkdirAll(filepath.Dir(settingsPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settingsPath, []byte(`{"theme":"dark","textGenerationModelSelection":{"instanceId":"codex","model":"gpt-6-luna"},"providerInstances":{"old":{}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(home, ".codex", "config.toml")
	if err := os.MkdirAll(filepath.Dir(stale), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stale, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}

	oldStdin := os.Stdin
	defer func() { os.Stdin = oldStdin }()
	input, err := os.CreateTemp(t.TempDir(), "files-*.json")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = input.Close() }()
	files := []File{
		{Path: ".t3/userdata/settings.json", Content: `{"providerInstances":{}}`, Mode: 0o600, MergeJSON: true, ModelLists: map[string][]string{"codex": {"route-a"}}},
		{Path: ".codex/config.toml", Delete: true},
	}
	if err := json.NewEncoder(input).Encode(files); err != nil {
		t.Fatal(err)
	}
	if _, err := input.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	os.Stdin = input
	if err := WriteFilesFromStdin(home, filepath.Join(home, ".t3")); err != nil {
		t.Fatal(err)
	}

	var got map[string]any
	b, err := os.ReadFile(settingsPath) //nolint:gosec // 测试临时目录中的文件
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if got["theme"] != "dark" {
		t.Fatalf("merge dropped unrelated setting: %v", got)
	}
	if got["enableProviderUpdateChecks"] != false {
		t.Fatalf("platform default enableProviderUpdateChecks=false was not applied: %v", got["enableProviderUpdateChecks"])
	}
	selection, ok := got["textGenerationModelSelection"].(map[string]any)
	if !ok || selection["model"] != "route-a" {
		t.Fatalf("invalid model selection was not repaired: %v", got["textGenerationModelSelection"])
	}
	providers, ok := got["providerInstances"].(map[string]any)
	if !ok || len(providers) != 0 {
		t.Fatalf("provider instances were not replaced: %v", got["providerInstances"])
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("stale config still exists: %v", err)
	}
}

func TestWriteFilesFromStdinPreservesExplicitProviderUpdateChecks(t *testing.T) {
	home := t.TempDir()
	settingsPath := filepath.Join(home, ".t3", "userdata", "settings.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(settingsPath), 0o700))
	require.NoError(t, os.WriteFile(settingsPath, []byte(`{"enableProviderUpdateChecks":true}`), 0o600))

	oldStdin := os.Stdin
	defer func() { os.Stdin = oldStdin }()
	input, err := os.CreateTemp(t.TempDir(), "files-*.json")
	require.NoError(t, err)
	defer func() { _ = input.Close() }()
	require.NoError(t, json.NewEncoder(input).Encode([]File{
		{Path: ".t3/userdata/settings.json", Content: `{"providerInstances":{}}`, Mode: 0o600, MergeJSON: true},
	}))
	_, err = input.Seek(0, 0)
	require.NoError(t, err)
	os.Stdin = input
	require.NoError(t, WriteFilesFromStdin(home, filepath.Join(home, ".t3")))

	b, err := os.ReadFile(settingsPath) //nolint:gosec // 测试临时目录中的文件
	require.NoError(t, err)
	var got map[string]any
	require.NoError(t, json.Unmarshal(b, &got))
	require.Equal(t, true, got["enableProviderUpdateChecks"])
}

func TestSeedT3CompileCacheCopiesMissingEntriesWithoutOverwriting(t *testing.T) {
	home := t.TempDir()
	seed := t.TempDir()
	engineDir := filepath.Join(seed, "v24.0.0-linux-x64-10001")
	require.NoError(t, os.MkdirAll(engineDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(engineDir, "a1b2c3d4"), []byte("seed-a"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(engineDir, "e5f60718"), []byte("seed-b"), 0o600))

	dstEngine := filepath.Join(home, ".cache", "t3code", "compile-cache", "v24.0.0-linux-x64-10001")
	require.NoError(t, os.MkdirAll(dstEngine, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dstEngine, "a1b2c3d4"), []byte("existing-a"), 0o600))

	seedT3CompileCache(home, seed)

	gotA, err := os.ReadFile(filepath.Join(dstEngine, "a1b2c3d4")) //nolint:gosec // 测试临时目录中的文件
	require.NoError(t, err)
	require.Equal(t, "existing-a", string(gotA))

	gotB, err := os.ReadFile(filepath.Join(dstEngine, "e5f60718")) //nolint:gosec // 测试临时目录中的文件
	require.NoError(t, err)
	require.Equal(t, "seed-b", string(gotB))
}

func TestWriteFilesFromStdinRejectsInvalidMergedJSON(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, ".t3", "userdata", "settings.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	oldStdin := os.Stdin
	defer func() { os.Stdin = oldStdin }()
	input, err := os.CreateTemp(t.TempDir(), "files-*.json")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = input.Close() }()
	if err := json.NewEncoder(input).Encode([]File{{Path: ".t3/userdata/settings.json", Content: `{}`, MergeJSON: true}}); err != nil {
		t.Fatal(err)
	}
	if _, err := input.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	os.Stdin = input
	if err := WriteFilesFromStdin(home, filepath.Join(home, ".t3")); err == nil {
		t.Fatal("invalid existing JSON must fail")
	}
}

func TestWriteFilesFromStdinRejectsJSONNull(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, ".t3", "userdata", "settings.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("null"), 0o600); err != nil {
		t.Fatal(err)
	}
	oldStdin := os.Stdin
	defer func() { os.Stdin = oldStdin }()
	input, err := os.CreateTemp(t.TempDir(), "files-*.json")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = input.Close() }()
	if err := json.NewEncoder(input).Encode([]File{{Path: ".t3/userdata/settings.json", Content: `null`, MergeJSON: true}}); err != nil {
		t.Fatal(err)
	}
	if _, err := input.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	os.Stdin = input
	if err := WriteFilesFromStdin(home, filepath.Join(home, ".t3")); err == nil {
		t.Fatal("JSON null must not be treated as an object")
	}
}

func TestRuntimeSpecPlatformMode(t *testing.T) {
	a := &AgentExec{T3Bin: "/usr/local/bin/t3", Home: "/home/agent", T3Home: "/home/agent/.t3"}
	spec := a.RuntimeSpec(map[string]string{"T3CODE_OPENGENT_PLATFORM": "0", "FOO": "bar"})
	if !slices.Contains(spec.Env, "T3CODE_SERVER_BROWSER_SANDBOX=0") {
		t.Fatalf("browser sandbox must be disabled inside the container: %v", spec.Env)
	}
	if last := spec.Env[len(spec.Env)-1]; last != "T3CODE_OPENGENT_PLATFORM=1" {
		t.Fatalf("platform mode must be the last (winning) variable, got %q", last)
	}
	if !slices.Contains(spec.Args, "127.0.0.1") {
		t.Fatalf("args: %v", spec.Args)
	}
}

func TestRuntimeSpecMirrorsProxyEnvToLowercase(t *testing.T) {
	a := &AgentExec{T3Bin: "/usr/local/bin/t3", Home: "/home/agent", T3Home: "/home/agent/.t3"}
	spec := a.RuntimeSpec(map[string]string{
		"HTTP_PROXY":  "http://127.0.0.1:3128",
		"HTTPS_PROXY": "http://127.0.0.1:3128",
		"NO_PROXY":    "127.0.0.1,localhost",
	})
	for _, want := range []string{
		"HTTP_PROXY=http://127.0.0.1:3128",
		"http_proxy=http://127.0.0.1:3128",
		"HTTPS_PROXY=http://127.0.0.1:3128",
		"https_proxy=http://127.0.0.1:3128",
		"NO_PROXY=127.0.0.1,localhost",
		"no_proxy=127.0.0.1,localhost",
	} {
		require.True(t, slices.Contains(spec.Env, want), "expected %q in %v", want, spec.Env)
	}
}

func TestProviderReloadFileStaysInT3Home(t *testing.T) {
	at := time.Date(2026, 10, 16, 8, 0, 0, 0, time.UTC)
	f, err := providerReloadFile("/home/agent", "/home/agent/.t3", 7, at)
	if err != nil {
		t.Fatal(err)
	}
	if f.Path != ".t3/opengent/provider-config-reload" || f.Content != `{"at":"2026-10-16T08:00:00Z","revision":7}` {
		t.Fatalf("unexpected reload file: %+v", f)
	}
	if err := ValidateFiles([]File{f}); err != nil {
		t.Fatalf("reload file must pass write-files validation: %v", err)
	}
	later, err := providerReloadFile("/home/agent", "/home/agent/.t3", 7, at.Add(time.Millisecond))
	if err != nil || later.Content == f.Content {
		t.Fatalf("a retried revision must still change the signal: %+v %v", later, err)
	}
	for _, t3Home := range []string{"/var/t3", "/home/agent", "/home"} {
		if _, err := providerReloadFile("/home/agent", t3Home, 1, at); err == nil {
			t.Errorf("t3 home %s outside the agent home must be rejected", t3Home)
		}
	}
}
