package oginit

import (
	"bytes"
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
	"regexp"
	"slices"
	"strings"

	"github.com/opengent7/opengent/server/internal/domain"
)

var (
	knownFixedSubscriptionPaths = func() map[string]struct{} {
		m := make(map[string]struct{}, len(subscriptionFiles))
		for _, f := range subscriptionFiles {
			m[f.path] = struct{}{}
		}
		return m
	}()
	t3ProviderAuthPathPattern = regexp.MustCompile(`^\.t3/userdata/secrets/provider-auth-[0-9a-f]{64}\.bin$`)
	codexShadowPathPattern    = regexp.MustCompile(`^\.t3/userdata/providers/codex/[^/]+/shadow/auth\.json$`)
	agyProfilePathPattern     = regexp.MustCompile(`^\.t3/userdata/providers/antigravity/[^/]+/(oauth_creds\.json|google_accounts\.json|antigravity-acp/oauth_creds\.json)$`)
)

// SanitizeScrubbedSubscriptionPaths 将清理上报路径收敛为受控的固定相对路径或脱敏模板，
// 防止任意用户自建目录名、路径遍历或不可信字符串进入日志、审计或通知（PRD §6.5 / §18.1）。
func SanitizeScrubbedSubscriptionPaths(paths []string) []string {
	if len(paths) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(paths))
	out := make([]string, 0, len(paths))
	for _, raw := range paths {
		clean := sanitizeScrubbedSubscriptionPath(raw)
		if clean == "" {
			continue
		}
		if _, dup := seen[clean]; dup {
			continue
		}
		seen[clean] = struct{}{}
		out = append(out, clean)
	}
	slices.Sort(out)
	return out
}

func sanitizeScrubbedSubscriptionPath(raw string) string {
	p := strings.TrimSpace(raw)
	if p == "" || strings.HasPrefix(p, "/") || strings.ContainsAny(p, "\x00\r\n") {
		return ""
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return ""
		}
	}
	if _, ok := knownFixedSubscriptionPaths[p]; ok {
		return p
	}
	if t3ProviderAuthPathPattern.MatchString(p) {
		return p
	}
	if codexShadowPathPattern.MatchString(p) {
		return ".t3/userdata/providers/codex/*/shadow/auth.json"
	}
	if m := agyProfilePathPattern.FindStringSubmatch(p); len(m) == 2 {
		return ".t3/userdata/providers/antigravity/*/" + m[1]
	}
	return ""
}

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
	auditPath      string
	isSubscription func([]byte) bool
}

func (f subscriptionFile) canonicalAuditPath() string {
	if f.auditPath != "" {
		return f.auditPath
	}
	return f.path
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
			out = append(out, subscriptionFile{
				driver:         domain.ProviderDriverCodex,
				path:           filepath.ToSlash(rel),
				auditPath:      ".t3/userdata/providers/codex/*/shadow/auth.json",
				isSubscription: codexChatGPTAuth,
			})
		}
	}
	type agyEntry struct {
		rel       string
		auditPath string
	}
	var agyEntries []agyEntry
	for _, spec := range []struct {
		pattern   string
		auditPath string
	}{
		{filepath.Join(home, t3StateDir, "providers", "antigravity", "*", "oauth_creds.json"), ".t3/userdata/providers/antigravity/*/oauth_creds.json"},
		{filepath.Join(home, t3StateDir, "providers", "antigravity", "*", "google_accounts.json"), ".t3/userdata/providers/antigravity/*/google_accounts.json"},
		{filepath.Join(home, t3StateDir, "providers", "antigravity", "*", "antigravity-acp", "oauth_creds.json"), ".t3/userdata/providers/antigravity/*/antigravity-acp/oauth_creds.json"},
	} {
		matches, _ := filepath.Glob(spec.pattern)
		for _, p := range matches {
			if rel, err := filepath.Rel(home, p); err == nil {
				agyEntries = append(agyEntries, agyEntry{rel: filepath.ToSlash(rel), auditPath: spec.auditPath})
			}
		}
	}
	slices.SortFunc(agyEntries, func(a, b agyEntry) int { return strings.Compare(a.rel, b.rel) })
	for _, e := range agyEntries {
		out = append(out, subscriptionFile{
			driver:    domain.ProviderDriverAntigravity,
			path:      e.rel,
			auditPath: e.auditPath,
		})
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
	raw, _, err := scrubSubscriptionsDetailed(home, dryRun, allowDrivers)
	return raw, err
}

func scrubSubscriptionsDetailed(home string, dryRun bool, allowDrivers []string) (rawFound, auditFound []string, err error) {
	allowed := allowedSubscriptionDriverSet(allowDrivers)
	var errs []error
	for _, f := range subscriptionCandidates(home) {
		if f.driver != "" && allowed[f.driver] {
			continue
		}
		p := filepath.Join(home, f.path)
		if f.isSubscription != nil {
			content, rerr := os.ReadFile(p) //nolint:gosec // 固定路径
			if errors.Is(rerr, fs.ErrNotExist) {
				continue
			}
			if rerr != nil {
				errs = append(errs, rerr)
				continue
			}
			if !f.isSubscription(content) {
				continue
			}
		}
		if dryRun {
			if _, lerr := os.Lstat(p); errors.Is(lerr, fs.ErrNotExist) {
				continue
			} else if lerr != nil {
				errs = append(errs, lerr)
				continue
			}
			rawFound = append(rawFound, f.path)
			auditFound = append(auditFound, f.canonicalAuditPath())
			continue
		}
		rmErr := os.Remove(p)
		if errors.Is(rmErr, fs.ErrNotExist) {
			continue
		}
		if rmErr != nil {
			errs = append(errs, rmErr)
			continue
		}
		rawFound = append(rawFound, f.path)
		auditFound = append(auditFound, f.canonicalAuditPath())
	}
	return rawFound, auditFound, errors.Join(errs...)
}

type scrubCommandResult struct {
	Removed []string `json:"removed"`
	Matched int      `json:"matched,omitempty"`
	Error   string   `json:"error,omitempty"`
}

// ScrubSubscriptionsCommand 始终输出结构化 JSON（含部分已删除的规范化脱敏路径、命中数与错误摘要）：
// 本地候选扫描已将动态 profile 直接映射为标准通配模板，避免合法目录名（如 team..dev）在 dry-run 时被脱敏误过滤而跳过清理。
func ScrubSubscriptionsCommand(home string, dryRun bool, allowDrivers []string) error {
	rawFound, auditFound, err := scrubSubscriptionsDetailed(home, dryRun, allowDrivers)
	sanitized := SanitizeScrubbedSubscriptionPaths(auditFound)
	if sanitized == nil {
		sanitized = []string{}
	}
	res := scrubCommandResult{Removed: sanitized, Matched: len(rawFound)}
	if err != nil {
		res.Error = "failed to scrub one or more personal subscription credential files"
	}
	return json.NewEncoder(os.Stdout).Encode(res)
}

func decodeScrubSubscriptionsOutput(out []byte) ([]string, error) {
	raw := bytes.TrimSpace(lastJSON(out))
	if len(raw) == 0 {
		return nil, errors.New("scrub-subscriptions output: empty")
	}
	if raw[0] == '[' {
		var removed []string
		if err := json.Unmarshal(raw, &removed); err != nil {
			return nil, fmt.Errorf("scrub-subscriptions output: %w", err)
		}
		return SanitizeScrubbedSubscriptionPaths(removed), nil
	}
	var res scrubCommandResult
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, fmt.Errorf("scrub-subscriptions output: %w", err)
	}
	removed := SanitizeScrubbedSubscriptionPaths(res.Removed)
	if res.Error != "" {
		return removed, errors.New(res.Error)
	}
	return removed, nil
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
	return decodeScrubSubscriptionsOutput(out)
}
