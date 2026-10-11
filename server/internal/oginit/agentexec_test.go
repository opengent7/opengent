package oginit

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestWriteFilesFromStdinMergesSettingsAndDeletesFiles(t *testing.T) {
	home := t.TempDir()
	settingsPath := filepath.Join(home, ".t3", "userdata", "settings.json")
	if err := os.MkdirAll(filepath.Dir(settingsPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settingsPath, []byte(`{"theme":"dark","providerInstances":{"old":{}}}`), 0o600); err != nil {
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
		{Path: ".t3/userdata/settings.json", Content: `{"providerInstances":{}}`, Mode: 0o600, MergeJSON: true},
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
	providers, ok := got["providerInstances"].(map[string]any)
	if !ok || len(providers) != 0 {
		t.Fatalf("provider instances were not replaced: %v", got["providerInstances"])
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("stale config still exists: %v", err)
	}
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
