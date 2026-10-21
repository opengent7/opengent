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

// ScrubDryRunFlag 让 scrub-subscriptions 子命令只列出订阅凭据文件、不删除。
const ScrubDryRunFlag = "--dry-run"

// 平台模式禁止在实例内登录个人订阅（需求文档 §6.5、R8）：模型凭据由平台下发。Agent 包装脚本拒绝登录子命令，
// 这里再删除仍然出现的订阅凭据文件（例如用户直接调用了原始命令行）。只删除订阅登录产生的文件，
// 不动平台写入的 API Key 配置。
var subscriptionFiles = []subscriptionFile{
	// Claude Code 的 OAuth（Pro / Max 订阅）凭据。
	{path: ".claude/.credentials.json"},
	// Codex 的 auth.json：ChatGPT 登录写入 tokens；只含 API Key 的文件保留。
	{path: ".codex/auth.json", isSubscription: codexChatGPTAuth},
	// Qwen Code 的 Qwen OAuth 凭据（M6 A2；平台只允许 openai 方式的 API Key，D-074）。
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

// T3 的状态目录与 ChatGPT 托管登录（Codex setupMode=managed）留下的文件（plan-model-gateway-plugins §7.1）。平台模式只用
// setupMode=existing（Runtime Agent 写入，T3 平台策略也把 managed 改写为 existing），这些文件只会是迁移前或本地模式留下的
// 个人订阅凭据：T3 自有的凭据存储与 Codex 的 shadow home 中的 auth.json。只删除凭据文件，不动 CODEX_HOME、会话、SQLite、
// worktree、Skill 与插件状态。
const (
	t3StateDir = ".t3/userdata"
	// t3CodexChatGPTDriver 是 T3 ProviderCredentialStore 中 Codex ChatGPT 托管登录的命名空间。
	t3CodexChatGPTDriver = "codex-chatgpt"
)

// t3CodexCredentialFile 返回 T3 为 Codex Provider 实例保存 ChatGPT 托管登录凭据的文件（相对 home）：与 T3 的
// ProviderCredentialStore 相同，文件名是 sha256("<len>:<driver><instanceId>") 的十六进制，位于状态目录的 secrets 下。
func t3CodexCredentialFile(instanceID string) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%d:%s%s", len(t3CodexChatGPTDriver), t3CodexChatGPTDriver, instanceID)))
	return path.Join(t3StateDir, "secrets", "provider-auth-"+hex.EncodeToString(sum[:])+".bin")
}

// codexInstanceIDs 返回要检查的 Codex Provider 实例：平台写入的 codex，加上 T3 设置中仍在的 codex 驱动实例（迁移前成员
// 自建的实例；平台整体替换 providerInstances 之后只剩 codex）。设置文件不存在或不能解析时只返回 codex。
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
	path string
	// isSubscription 判断文件是否是订阅登录的凭据；nil 表示该文件只会由订阅登录产生。
	isSubscription func([]byte) bool
}

// subscriptionCandidates 返回 home 下可能存在的订阅凭据文件：固定列表、T3 自有的 Codex ChatGPT 凭据与 Codex shadow home 中
// 的 auth.json（非默认实例的 CODEX_HOME 覆盖层，§7.1）。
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

// ScrubSubscriptions 删除 home 下的订阅凭据文件，返回删除的相对路径。以 agent 身份执行（家目录 0700）。
func ScrubSubscriptions(home string) ([]string, error) { return scrubSubscriptions(home, false) }

// FindSubscriptions 只返回 home 下现存的订阅凭据文件，不删除（start_runtime 据此决定是否先停止 T3 再迁移）。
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

// ScrubSubscriptionsCommand 是 scrub-subscriptions 子命令：输出删除的文件（JSON 数组）；dryRun 时只列出不删除。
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

// ScrubSubscriptions 以 agent 身份执行 scrub-subscriptions 子命令，返回删除的文件；dryRun 时只列出不删除。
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
