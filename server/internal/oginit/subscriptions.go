package oginit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// 平台模式禁止在实例内登录个人订阅（需求文档 §6.5、R8）：模型凭据由平台下发。Agent 包装脚本拒绝登录子命令，
// 这里再删除仍然出现的订阅凭据文件（例如用户直接调用了原始命令行）。只删除订阅登录产生的文件，
// 不动平台写入的 API Key 配置。
var subscriptionFiles = []struct {
	path string
	// isSubscription 判断文件是否是订阅登录的凭据；nil 表示该文件只会由订阅登录产生。
	isSubscription func([]byte) bool
}{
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

// ScrubSubscriptions 删除 home 下的订阅凭据文件，返回删除的相对路径。以 agent 身份执行（家目录 0700）。
func ScrubSubscriptions(home string) ([]string, error) {
	var removed []string
	for _, f := range subscriptionFiles {
		p := filepath.Join(home, f.path)
		if f.isSubscription != nil {
			content, err := os.ReadFile(p) //nolint:gosec // 固定路径
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				return removed, err
			}
			if !f.isSubscription(content) {
				continue
			}
		}
		err := os.Remove(p)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return removed, err
		}
		removed = append(removed, f.path)
	}
	return removed, nil
}

// ScrubSubscriptionsCommand 是 scrub-subscriptions 子命令：输出删除的文件（JSON 数组）。
func ScrubSubscriptionsCommand(home string) error {
	removed, err := ScrubSubscriptions(home)
	if err != nil {
		return err
	}
	if removed == nil {
		removed = []string{}
	}
	return json.NewEncoder(os.Stdout).Encode(removed)
}

// ScrubSubscriptions 以 agent 身份执行 scrub-subscriptions 子命令，返回删除的文件。
func (a *AgentExec) ScrubSubscriptions(ctx context.Context) ([]string, error) {
	out, err := a.run(ctx, nil, a.Self, "scrub-subscriptions")
	if err != nil {
		return nil, err
	}
	var removed []string
	if err := json.Unmarshal(lastJSON(out), &removed); err != nil {
		return nil, fmt.Errorf("scrub-subscriptions output: %w", err)
	}
	return removed, nil
}
