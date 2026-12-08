package oginit

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/opengent7/opengent/server/internal/domain"
)

const (
	ScrubDryRunFlag       = "--dry-run"
	ScrubAllowDriversFlag = "--allow-drivers="
)

// 平台模式禁止个人订阅登录：清理绕过包装脚本产生的订阅凭据，不动 API Key 配置。
// 开启 D-129 双层开关时仅跳过命中的 driver（acpRegistry / qwen 永不放行）。
var subscriptionFiles = []subscriptionFile{
	{driver: domain.ProviderDriverClaudeAgent, path: ".claude/.credentials.json"},
	// Codex 的 auth.json：ChatGPT 登录写入 tokens；只含 API Key 的文件保留。
	{driver: domain.ProviderDriverCodex, path: ".codex/auth.json", isSubscription: codexChatGPTAuth},
	{driver: domain.ProviderDriverACPRegistry, path: ".qwen/oauth_creds.json"},
	// OpenCode 与 Pi 的 auth.json 同时可存 OAuth 与 API Key：仅清理含 OAuth / refresh 令牌的文件。
	{driver: domain.ProviderDriverOpenCode, path: ".local/share/opencode/auth.json", isSubscription: hasOAuthCredentials},
	{driver: domain.ProviderDriverPi, path: ".pi/agent/auth.json", isSubscription: hasOAuthCredentials},
	// Antigravity（agy）默认 OAuth 凭据。
	{driver: domain.ProviderDriverAntigravity, path: ".gemini/oauth_creds.json"},
	{driver: domain.ProviderDriverAntigravity, path: ".gemini/google_accounts.json"},
	{driver: domain.ProviderDriverAntigravity, path: ".gemini/antigravity-acp/oauth_creds.json"},
	// Cursor CLI 与 Kiro CLI 个人订阅凭据（D-131 H3）。
	{driver: domain.ProviderDriverCursor, path: ".config/cursor/auth.json"},
	{driver: domain.ProviderDriverKiro, path: ".kiro/auth.json"},
	{driver: domain.ProviderDriverKiro, path: ".local/share/kiro-cli/data.sqlite3"},
	{driver: domain.ProviderDriverKiro, path: ".local/share/kiro-cli/data.sqlite3-wal"},
	{driver: domain.ProviderDriverKiro, path: ".local/share/kiro-cli/data.sqlite3-shm"},
}

func hasOAuthCredentials(content []byte) bool {
	var raw map[string]any
	if err := json.Unmarshal(content, &raw); err != nil {
		return false
	}
	return containsOAuthEntry(raw)
}

func containsOAuthEntry(v any) bool {
	switch m := v.(type) {
	case map[string]any:
		if t, ok := m["type"].(string); ok && strings.EqualFold(strings.TrimSpace(t), "oauth") {
			return true
		}
		for _, k := range []string{"refresh", "refresh_token", "refreshToken"} {
			if s, ok := m[k].(string); ok && strings.TrimSpace(s) != "" {
				return true
			}
		}
		for _, child := range m {
			if containsOAuthEntry(child) {
				return true
			}
		}
	case []any:
		for _, child := range m {
			if containsOAuthEntry(child) {
				return true
			}
		}
	}
	return false
}

func codexChatGPTAuth(content []byte) bool {
	var auth struct {
		AuthMode string          `json:"auth_mode"`
		Tokens   json.RawMessage `json:"tokens"`
	}
	if err := json.Unmarshal(content, &auth); err != nil {
		return false
	}
	tokens := strings.TrimSpace(string(auth.Tokens))
	return strings.EqualFold(auth.AuthMode, "chatgpt") || (tokens != "" && tokens != "null")
}

// 仅删迁移前 Codex managed 残留凭据，保留 CODEX_HOME、会话与 SQLite 状态。
const (
	t3StateDir           = ".t3/userdata"
	t3CodexChatGPTDriver = "codex-chatgpt"
	t3CursorDriver       = "cursor"
)

// 与 T3 ProviderCredentialStore 一致：文件名取 sha256("<len>:<driver><instanceId>") 十六进制。
func t3ProviderCredentialFile(credDriver, instanceID string) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%d:%s%s", len(credDriver), credDriver, instanceID)))
	return path.Join(t3StateDir, "secrets", "provider-auth-"+hex.EncodeToString(sum[:])+".bin")
}

func t3CodexCredentialFile(instanceID string) string {
	return t3ProviderCredentialFile(t3CodexChatGPTDriver, instanceID)
}

func t3CursorCredentialFile(instanceID string) string {
	return t3ProviderCredentialFile(t3CursorDriver, instanceID)
}

// 除默认实例 ID 外还扫描成员自建的同驱动实例；设置不可读时回退仅检查默认 ID。
func providerInstanceIDsForDriver(home, driver, defaultID string) []string {
	ids := []string{defaultID}
	raw, err := os.ReadFile(filepath.Join(home, t3StateDir, "settings.json")) //nolint:gosec // 固定路径
	if err != nil {
		return ids
	}
	var settings struct {
		ProviderInstances map[string]struct {
			Driver string `json:"driver"`
		} `json:"providerInstances"`
	}
	if json.Unmarshal(raw, &settings) != nil {
		return ids
	}
	for id, inst := range settings.ProviderInstances {
		if inst.Driver == driver && id != defaultID {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids[1:])
	return ids
}

func codexInstanceIDs(home string) []string {
	return providerInstanceIDsForDriver(home, domain.ProviderDriverCodex, "codex")
}

func cursorInstanceIDs(home string) []string {
	return providerInstanceIDsForDriver(home, domain.ProviderDriverCursor, "cursor")
}

type subscriptionFile struct {
	driver         string
	path           string
	isSubscription func([]byte) bool
}

func subscriptionCandidates(home string) []subscriptionFile {
	out := append([]subscriptionFile(nil), subscriptionFiles...)
	for _, id := range codexInstanceIDs(home) {
		out = append(out, subscriptionFile{driver: domain.ProviderDriverCodex, path: t3CodexCredentialFile(id)})
	}
	for _, id := range cursorInstanceIDs(home) {
		out = append(out, subscriptionFile{driver: domain.ProviderDriverCursor, path: t3CursorCredentialFile(id)})
	}
	shadows, _ := filepath.Glob(filepath.Join(home, t3StateDir, "providers", "codex", "*", "shadow", "auth.json"))
	slices.Sort(shadows)
	for _, p := range shadows {
		if rel, err := filepath.Rel(home, p); err == nil {
			out = append(out, subscriptionFile{driver: domain.ProviderDriverCodex, path: filepath.ToSlash(rel), isSubscription: codexChatGPTAuth})
		}
	}
	var agyPaths []string
	for _, pattern := range []string{
		filepath.Join(home, t3StateDir, "providers", "antigravity", "*", "oauth_creds.json"),
		filepath.Join(home, t3StateDir, "providers", "antigravity", "*", "google_accounts.json"),
		filepath.Join(home, t3StateDir, "providers", "antigravity", "*", "antigravity-acp", "oauth_creds.json"),
	} {
		matches, _ := filepath.Glob(pattern)
		agyPaths = append(agyPaths, matches...)
	}
	slices.Sort(agyPaths)
	for _, p := range agyPaths {
		if rel, err := filepath.Rel(home, p); err == nil {
			out = append(out, subscriptionFile{driver: domain.ProviderDriverAntigravity, path: filepath.ToSlash(rel)})
		}
	}
	return out
}

func ScrubSubscriptions(home string) ([]string, error) {
	return scrubSubscriptions(home, false, nil)
}

func FindSubscriptions(home string) ([]string, error) {
	return scrubSubscriptions(home, true, nil)
}

func ScrubSubscriptionsWithAllowlist(home string, allowDrivers []string) ([]string, error) {
	return scrubSubscriptions(home, false, allowDrivers)
}

func FindSubscriptionsWithAllowlist(home string, allowDrivers []string) ([]string, error) {
	return scrubSubscriptions(home, true, allowDrivers)
}

func allowedSubscriptionDriverSet(allowDrivers []string) map[string]bool {
	if len(allowDrivers) == 0 {
		return nil
	}
	allowed := make(map[string]bool, len(allowDrivers))
	for _, raw := range allowDrivers {
		d := strings.TrimSpace(raw)
		if def, ok := domain.LookupProviderDefinition(d); ok && def.SupportsPersonalLogin && def.Driver != domain.ProviderDriverACPRegistry {
			allowed[def.Driver] = true
		}
	}
	return allowed
}

func scrubSubscriptions(home string, dryRun bool, allowDrivers []string) ([]string, error) {
	allowed := allowedSubscriptionDriverSet(allowDrivers)
	var found []string
	for _, f := range subscriptionCandidates(home) {
		if f.driver != "" && allowed[f.driver] {
			continue
		}
		p := filepath.Join(home, f.path)
		if f.isSubscription != nil {
			content, err := os.ReadFile(p) //nolint:gosec // 固定路径
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				return found, err
			}
			if !f.isSubscription(content) {
				continue
			}
		}
		if dryRun {
			if _, err := os.Lstat(p); errors.Is(err, fs.ErrNotExist) {
				continue
			} else if err != nil {
				return found, err
			}
			found = append(found, f.path)
			continue
		}
		err := os.Remove(p)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return found, err
		}
		found = append(found, f.path)
	}
	return found, nil
}

func ScrubSubscriptionsCommand(home string, dryRun bool, allowDrivers []string) error {
	found, err := scrubSubscriptions(home, dryRun, allowDrivers)
	if err != nil {
		return err
	}
	if found == nil {
		found = []string{}
	}
	return json.NewEncoder(os.Stdout).Encode(found)
}

func (a *AgentExec) ScrubSubscriptions(ctx context.Context, dryRun bool, allowDrivers []string) ([]string, error) {
	args := []string{"scrub-subscriptions"}
	if dryRun {
		args = append(args, ScrubDryRunFlag)
	}
	if csv := domain.FormatPersonalLoginDriversEnv(allowDrivers); csv != "" {
		args = append(args, ScrubAllowDriversFlag+csv)
	}
	out, err := a.run(ctx, nil, a.Self, args...)
	if err != nil {
		return nil, err
	}
	var removed []string
	if err := json.Unmarshal(lastJSON(out), &removed); err != nil {
		return nil, fmt.Errorf("scrub-subscriptions output: %w", err)
	}
	return removed, nil
}
