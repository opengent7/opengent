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
)

const ScrubDryRunFlag = "--dry-run"

// 平台模式禁止个人订阅登录：清理绕过包装脚本产生的订阅凭据，不动 API Key 配置。
var subscriptionFiles = []subscriptionFile{
	{path: ".claude/.credentials.json"},
	// Codex 的 auth.json：ChatGPT 登录写入 tokens；只含 API Key 的文件保留。
	{path: ".codex/auth.json", isSubscription: codexChatGPTAuth},
	{path: ".qwen/oauth_creds.json"},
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
)

// 与 T3 ProviderCredentialStore 一致：文件名取 sha256("<len>:<driver><instanceId>") 十六进制。
func t3CodexCredentialFile(instanceID string) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%d:%s%s", len(t3CodexChatGPTDriver), t3CodexChatGPTDriver, instanceID)))
	return path.Join(t3StateDir, "secrets", "provider-auth-"+hex.EncodeToString(sum[:])+".bin")
}

// 除默认 codex 外还扫描迁移前成员自建的 codex 实例；设置不可读时回退仅检查 codex。
func codexInstanceIDs(home string) []string {
	ids := []string{"codex"}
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
		if inst.Driver == "codex" && id != "codex" {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids[1:])
	return ids
}

type subscriptionFile struct {
	path           string
	isSubscription func([]byte) bool
}

func subscriptionCandidates(home string) []subscriptionFile {
	out := append([]subscriptionFile(nil), subscriptionFiles...)
	for _, id := range codexInstanceIDs(home) {
		out = append(out, subscriptionFile{path: t3CodexCredentialFile(id)})
	}
	shadows, _ := filepath.Glob(filepath.Join(home, t3StateDir, "providers", "codex", "*", "shadow", "auth.json"))
	slices.Sort(shadows)
	for _, p := range shadows {
		if rel, err := filepath.Rel(home, p); err == nil {
			out = append(out, subscriptionFile{path: filepath.ToSlash(rel), isSubscription: codexChatGPTAuth})
		}
	}
	return out
}

func ScrubSubscriptions(home string) ([]string, error) { return scrubSubscriptions(home, false) }

func FindSubscriptions(home string) ([]string, error) { return scrubSubscriptions(home, true) }

func scrubSubscriptions(home string, dryRun bool) ([]string, error) {
	var found []string
	for _, f := range subscriptionCandidates(home) {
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

func ScrubSubscriptionsCommand(home string, dryRun bool) error {
	found, err := scrubSubscriptions(home, dryRun)
	if err != nil {
		return err
	}
	if found == nil {
		found = []string{}
	}
	return json.NewEncoder(os.Stdout).Encode(found)
}

func (a *AgentExec) ScrubSubscriptions(ctx context.Context, dryRun bool) ([]string, error) {
	args := []string{"scrub-subscriptions"}
	if dryRun {
		args = append(args, ScrubDryRunFlag)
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
