package oginit

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestScrubSubscriptions(t *testing.T) {
	write := func(t *testing.T, home, rel, content string) {
		t.Helper()
		p := filepath.Join(home, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	exists := func(home, rel string) bool {
		_, err := os.Stat(filepath.Join(home, rel))
		return err == nil
	}

	tests := []struct {
		name        string
		files       map[string]string
		wantRemoved []string
		wantKept    []string
	}{
		{name: "nothing to remove", files: map[string]string{".claude/settings.json": "{}"}, wantKept: []string{".claude/settings.json"}},
		{
			name:        "subscription logins",
			files:       map[string]string{".claude/.credentials.json": `{"claudeAiOauth":{}}`, ".codex/auth.json": `{"auth_mode":"chatgpt","tokens":{"id_token":"x"}}`}, //nolint:gosec // 测试用的假凭据路径与内容
			wantRemoved: []string{".claude/.credentials.json", ".codex/auth.json"},
		},
		{
			name:        "qwen oauth credentials",
			files:       map[string]string{".qwen/oauth_creds.json": `{"access_token":"x"}`, ".qwen/settings.json": "{}"}, //nolint:gosec // 测试用的假凭据
			wantRemoved: []string{".qwen/oauth_creds.json"},
			wantKept:    []string{".qwen/settings.json"},
		},
		{
			name:        "codex tokens without auth_mode",
			files:       map[string]string{".codex/auth.json": `{"OPENAI_API_KEY":null,"tokens":{"access_token":"x"}}`},
			wantRemoved: []string{".codex/auth.json"},
		},
		{
			name:     "codex API key only is kept",
			files:    map[string]string{".codex/auth.json": `{"OPENAI_API_KEY":"sk-test","tokens":null}`},
			wantKept: []string{".codex/auth.json"},
		},
		{
			name:     "unreadable JSON is kept",
			files:    map[string]string{".codex/auth.json": `not json`},
			wantKept: []string{".codex/auth.json"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			home := t.TempDir()
			for rel, content := range tt.files {
				write(t, home, rel, content)
			}
			removed, err := ScrubSubscriptions(home)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(removed, tt.wantRemoved) {
				t.Fatalf("removed %v, want %v", removed, tt.wantRemoved)
			}
			for _, rel := range tt.wantRemoved {
				if exists(home, rel) {
					t.Errorf("%s still exists", rel)
				}
			}
			for _, rel := range tt.wantKept {
				if !exists(home, rel) {
					t.Errorf("%s was removed", rel)
				}
			}
		})
	}
}
