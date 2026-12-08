package oginit

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/opengent7/opengent/server/internal/domain"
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
		{
			name: "opencode, pi, and antigravity oauth credentials scrubbed while api keys kept",
			files: map[string]string{
				".local/share/opencode/auth.json":                            `{"anthropic":{"type":"oauth","refresh":"rt_1"}}`, //nolint:gosec // 测试用假凭据
				".pi/agent/auth.json":                                        `{"openai":{"type":"api_key","key":"sk-test"}}`,   //nolint:gosec // 测试用假凭据
				".gemini/oauth_creds.json":                                   `{"access_token":"x"}`,                            //nolint:gosec // 测试用假凭据
				".gemini/antigravity-acp/oauth_creds.json":                   `{"access_token":"x"}`,                            //nolint:gosec // 测试用假凭据
				".t3/userdata/providers/antigravity/abc123/oauth_creds.json": `{"access_token":"x"}`,                            //nolint:gosec // 测试用假凭据
				".t3/userdata/providers/antigravity/abc123/settings.json":    `{"auth":{"type":"gemini-api-key"}}`,
			},
			wantRemoved: []string{
				".local/share/opencode/auth.json",
				".gemini/oauth_creds.json",
				".gemini/antigravity-acp/oauth_creds.json",
				".t3/userdata/providers/antigravity/abc123/oauth_creds.json",
			},
			wantKept: []string{
				".pi/agent/auth.json",
				".t3/userdata/providers/antigravity/abc123/settings.json",
			},
		},
		{
			name:        "pi oauth credentials scrubbed",
			files:       map[string]string{".pi/agent/auth.json": `{"anthropic":{"type":"oauth","access":"at","refresh":"rt"}}`}, //nolint:gosec // 测试用假凭据
			wantRemoved: []string{".pi/agent/auth.json"},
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

//nolint:gosec // 测试用的假凭据路径与内容
func TestScrubCodexManagedState(t *testing.T) {
	home := t.TempDir()
	write := func(rel, content string) {
		t.Helper()
		p := filepath.Join(home, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	const defaultCred = ".t3/userdata/secrets/provider-auth-1ae133fe3c42cd53ea78c5b72c17fdb6d15d8592a0da0e9c358abfc11ebf5da7.bin"
	if got := t3CodexCredentialFile("codex"); got != defaultCred {
		t.Fatalf("credential file %s", got)
	}
	personalCred := t3CodexCredentialFile("codex_personal")
	files := map[string]string{
		defaultCred:  `{"activeClientId":"c","sessions":[{"clientId":"c","accessToken":"FAKE"}]}`,
		personalCred: `{"clientId":"c","accessToken":"FAKE"}`,
		".t3/userdata/settings.json": `{"providerInstances":{"codex":{"driver":"codex","config":{"setupMode":"managed"}},` +
			`"codex_personal":{"driver":"codex","config":{"setupMode":"managed","shadowHomePath":"x"}},"claudeAgent":{"driver":"claudeAgent"}}}`,
		".t3/userdata/providers/codex/codex_personal/shadow/auth.json": `{"auth_mode":"chatgpt","tokens":{"access_token":"FAKE"}}`,
		".t3/userdata/providers/codex/codex_apikey/shadow/auth.json":   `{"OPENAI_API_KEY":"sk-test","tokens":null}`,
		".codex/auth.json": `{"auth_mode":"chatgpt","tokens":{"access_token":"FAKE"}}`,
		".t3/userdata/secrets/provider-auth-0000.bin": "other driver",
		".t3/userdata/secrets/server-signing-key.bin": "signing",
		".t3/userdata/statev2.sqlite":                 "threads",
		".codex/sessions/2026/10/22/rollout.jsonl":    "session",
		".codex/config.toml":                          `model_provider = "opengent"`,
		".codex/sqlite/state.db":                      "db",
		".t3/worktrees/w1/README.md":                  "worktree",
	}
	for rel, content := range files {
		write(rel, content)
	}
	want := []string{
		".codex/auth.json", defaultCred, personalCred,
		".t3/userdata/providers/codex/codex_personal/shadow/auth.json",
	}
	found, err := FindSubscriptions(home)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(found, want) {
		t.Fatalf("found %v, want %v", found, want)
	}
	for _, rel := range want {
		if _, err := os.Stat(filepath.Join(home, rel)); err != nil {
			t.Fatalf("dry run removed %s", rel)
		}
	}
	removed, err := ScrubSubscriptions(home)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(removed, want) {
		t.Fatalf("removed %v, want %v", removed, want)
	}
	for rel := range files {
		_, err := os.Stat(filepath.Join(home, rel))
		gone := err != nil
		if gone != slices.Contains(want, rel) {
			t.Errorf("%s: removed=%v", rel, gone)
		}
	}
	for range 2 {
		if again, err := ScrubSubscriptions(home); err != nil || len(again) != 0 {
			t.Fatalf("repeated scrub: %v %v", again, err)
		}
	}
}

func TestScrubSubscriptionsWithAllowlistD129(t *testing.T) {
	home := t.TempDir()
	write := func(rel, content string) {
		p := filepath.Join(home, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(".claude/.credentials.json", `{"token":"a"}`)
	write(".codex/auth.json", `{"auth_mode":"chatgpt","tokens":{"access_token":"b"}}`)
	write(".qwen/oauth_creds.json", `{"access_token":"q"}`)
	write(".local/share/opencode/auth.json", `{"anthropic":{"type":"oauth","refresh":"r"}}`)
	write(".pi/agent/auth.json", `{"anthropic":{"type":"oauth","refreshToken":"r"}}`)
	write(".gemini/oauth_creds.json", `{"access_token":"g"}`)
	write(".t3/userdata/providers/antigravity/default/oauth_creds.json", `{"access_token":"g2"}`)
	write(".config/cursor/auth.json", `{"token":"c"}`)
	cursorCred := t3CursorCredentialFile("cursor")
	write(cursorCred, "cursor-secret")
	write(".kiro/auth.json", `{"token":"k"}`)
	write(".local/share/kiro-cli/data.sqlite3", "sqlite-kiro")

	// Allowing antigravity (and attempting to pass acpRegistry) must preserve ONLY antigravity creds and scrub everything else (including qwen, cursor, kiro!).
	removed, err := ScrubSubscriptionsWithAllowlist(home, []string{domain.ProviderDriverAntigravity, domain.ProviderDriverACPRegistry})
	if err != nil {
		t.Fatal(err)
	}
	wantRemoved := []string{
		".claude/.credentials.json",
		".codex/auth.json",
		".qwen/oauth_creds.json",
		".local/share/opencode/auth.json",
		".pi/agent/auth.json",
		".config/cursor/auth.json",
		".kiro/auth.json",
		".local/share/kiro-cli/data.sqlite3",
		cursorCred,
	}
	if !reflect.DeepEqual(removed, wantRemoved) {
		t.Fatalf("removed = %v, want %v", removed, wantRemoved)
	}
	for _, kept := range []string{".gemini/oauth_creds.json", ".t3/userdata/providers/antigravity/default/oauth_creds.json"} {
		if _, err := os.Stat(filepath.Join(home, kept)); err != nil {
			t.Fatalf("allowed antigravity credential %s was unexpectedly scrubbed: %v", kept, err)
		}
	}

	// Verify allowing cursor preserves cursor creds while scrubbing kiro creds (H3).
	write(".config/cursor/auth.json", `{"token":"c"}`)
	write(cursorCred, "cursor-secret")
	write(".kiro/auth.json", `{"token":"k"}`)
	removed2, err := ScrubSubscriptionsWithAllowlist(home, []string{domain.ProviderDriverCursor})
	if err != nil {
		t.Fatal(err)
	}
	wantRemoved2 := []string{
		".gemini/oauth_creds.json",
		".kiro/auth.json",
		".t3/userdata/providers/antigravity/default/oauth_creds.json",
	}
	if !reflect.DeepEqual(removed2, wantRemoved2) {
		t.Fatalf("removed2 = %v, want %v", removed2, wantRemoved2)
	}
	for _, kept := range []string{".config/cursor/auth.json", cursorCred} {
		if _, err := os.Stat(filepath.Join(home, kept)); err != nil {
			t.Fatalf("allowed cursor credential %s was unexpectedly scrubbed: %v", kept, err)
		}
	}
}
