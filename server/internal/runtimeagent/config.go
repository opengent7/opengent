package runtimeagent

import (
	"encoding/json"
	"fmt"
	"maps"

	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter/claudecode"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter/codex"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter/qwencode"
	"github.com/opengent7/opengent/server/internal/runtimeagent/capsync"
)

// T3SettingsPath 是 T3 服务端设置文件相对 agent 家目录的路径（T3CODE_HOME=~/.t3）。
const T3SettingsPath = ".t3/userdata/settings.json"

// Expanded 是展开后的配置：T3 进程环境、写入家目录的文件、Skill / MCP / 插件与 Codex 供应商的同步计划（不含密钥的值）
// 以及展开中的警告。
type Expanded struct {
	Env      map[string]string
	Files    []oginit.File
	Plan     capsync.Plan
	Warnings []string
	// ACPAgents 是写入 T3 设置的 ACP Agent（key）。
	ACPAgents []string
}

// expandACPAgents 为每个已安装的 ACP Agent 在 providerInstances 中写一项（M6 A2，D-074）：凭据来自同类型的模型供应商
// （已经过代换处理）。没有对应供应商或没有适配器时跳过并给出警告，不影响其他 Agent。停用的条目不在 req 中，
// 因为 providerInstances 每次整体替换，下次启动时自然移除。
func expandACPAgents(req ConfigRequest, instances map[string]any, out *Expanded) {
	byType := map[string]adapter.ModelProvider{}
	for _, p := range req.ModelProviders {
		byType[p.Type] = p
	}
	for _, a := range req.ACPAgents {
		p, ok := byType[a.ModelProviderType]
		if !ok {
			out.Warnings = append(out.Warnings, fmt.Sprintf("acp agent %s skipped: no %s model provider", a.Key, a.ModelProviderType))
			continue
		}
		var o adapter.ACPOutput
		switch a.Key {
		case qwencode.Key:
			o = qwencode.Configure(a, p)
		default:
			out.Warnings = append(out.Warnings, fmt.Sprintf("acp agent %s skipped: this runtime has no adapter for it", a.Key))
			continue
		}
		if _, dup := instances[o.InstanceID]; dup {
			out.Warnings = append(out.Warnings, fmt.Sprintf("acp agent %s skipped: duplicate provider instance %s", a.Key, o.InstanceID))
			continue
		}
		maps.Copy(out.Env, o.Env)
		out.Files = append(out.Files, o.Files...)
		instances[o.InstanceID] = o.Instance
		out.ACPAgents = append(out.ACPAgents, a.Key)
	}
}

// Expand 把下发的配置展开为 T3 进程的环境变量、要写入家目录的文件与同步计划：每个模型供应商经对应 Agent 的适配器
// 生成环境变量（Codex 的 config.toml 改由同步计划合并托管键，保留成员的设置），并把供应商提供的模型写入 T3 设置
// （providerInstances.<driver>.config.customModels），使模型选择器列出这些模型（需求文档 §6.5、R7）。
//
// 已安装的 ACP Agent（M6 A2）以 acpRegistry 驱动、source=local 写入 providerInstances，见 expandACPAgents。
//
// 平台只管理 providerInstances 顶层字段，每次启动合并更新该字段；成员在 T3 中对 Provider 的修改不保留
// （平台模式下这些设置项在客户端只读，见需求文档 C7）。
func Expand(req ConfigRequest) (Expanded, error) {
	out := Expanded{Env: maps.Clone(req.Env)}
	if out.Env == nil {
		out.Env = map[string]string{}
	}
	out.Files = append([]oginit.File(nil), req.Files...)
	instances := map[string]any{}
	seen := map[string]bool{}
	for _, p := range req.ModelProviders {
		if seen[p.Type] {
			return Expanded{}, fmt.Errorf("duplicate model provider type %q", p.Type)
		}
		seen[p.Type] = true
		var o adapter.Output
		switch p.Type {
		case "anthropic":
			o = claudecode.Configure(p)
		case "openai":
			o = codex.Configure(p)
			out.Plan.CodexProvider = codex.Provider(p)
		default:
			return Expanded{}, fmt.Errorf("unsupported model provider type %q", p.Type)
		}
		maps.Copy(out.Env, o.Env)
		out.Files = append(out.Files, o.Files...)
		instances[o.T3Driver] = map[string]any{
			"driver": o.T3Driver,
			"config": map[string]any{"customModels": o.CustomModels},
		}
	}
	expandACPAgents(req, instances, &out)
	settings, err := json.MarshalIndent(map[string]any{"providerInstances": instances}, "", "  ")
	if err != nil {
		return Expanded{}, err
	}
	out.Files = append(out.Files, oginit.File{Path: T3SettingsPath, Content: string(settings) + "\n", Mode: 0o600, MergeJSON: true})
	// 绑定的密钥在模型供应商之后注入：成员或项目可以用自己的 env 密钥覆盖同名变量（例如自带的 API Key）。
	for _, s := range req.Secrets {
		if s.EnvName != "" {
			out.Env[s.EnvName] = s.Value
		}
	}
	if len(req.Secrets) > 0 {
		out.Env["OPENGENT_SECRETS_DIR"] = oginit.SecretsDir
	}
	if req.Capabilities != nil {
		plan := capabilityPlan(req.Capabilities, out.Env, func(format string, args ...any) {
			out.Warnings = append(out.Warnings, fmt.Sprintf(format, args...))
		})
		plan.CodexProvider = out.Plan.CodexProvider
		out.Plan = plan
	}
	return out, nil
}
