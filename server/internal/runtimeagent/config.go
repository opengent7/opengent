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

// T3EnvironmentIDPath 是 T3 环境 ID 文件相对 agent 家目录的路径：T3 启动时读取 $T3CODE_HOME/userdata/environment-id，
// 非空就作为环境 ID（plan-client-instance-environment §6.2）。
const T3EnvironmentIDPath = oginit.EnvironmentIDFilePath

// EnvironmentIDFile 返回写入平台分配的环境 ID 的文件（每次启动覆盖，成员的修改不保留）。
func EnvironmentIDFile(environmentID string) oginit.File {
	return oginit.File{Path: T3EnvironmentIDPath, Content: environmentID + "\n", Mode: 0o600}
}

// Expanded 是展开后的配置：T3 进程环境、写入家目录的文件、Skill / MCP / 插件与 Codex 供应商的同步计划（不含密钥的值）
// 以及展开中的警告。
type Expanded struct {
	Env      map[string]string
	Files    []oginit.File
	Plan     capsync.Plan
	Warnings []string
	// ACPAgents 是写入 T3 设置的 ACP Agent（key）。
	ACPAgents []string
	// BaseEnv 记录展开能力配置之前的非能力环境变量（模型配置、实例绑定密钥等），供热同步按与启动相同的优先级计算能力环境变量。
	BaseEnv map[string]string
	// CapEnvKeys 记录由能力配置（MCP / 插件密钥）写入 Env 的变量名，供运行中热同步识别被移除的旧凭据。
	CapEnvKeys map[string]struct{}
}

// modelSources 是按客户端协议（adapter.Gateway*）选出的模型来源。T3 的每个 Provider 实例按它的 Agent 所用的协议取一个来源：
// Claude Code 用 anthropic，Codex 用 responses（config.toml 的 wire_api），Qwen Code 等 OpenAI 兼容的 ACP Agent 用 chat。
type modelSources map[string]adapter.ModelProvider

// resolveModelSources 把下发的条目按协议展开（M6 L）：模型供应商按类型覆盖协议（anthropic → anthropic；openai →
// responses 与 chat，同一个 OpenAI 兼容地址两种接口都有），模型网关条目只覆盖自己的协议并优先于同协议的模型供应商。
// gatewayOnly（租户策略"只走模型网关"）时忽略模型供应商条目，没有网关条目的协议没有来源。
// 同类型的模型供应商或同协议的网关条目重复时返回错误（控制面只下发一条，重复说明配置有误）。
func resolveModelSources(providers []adapter.ModelProvider, gatewayOnly bool) (modelSources, error) {
	legacy, gateway := modelSources{}, modelSources{}
	types := map[string]bool{}
	for _, p := range providers {
		if gatewayOnly && p.Gateway == "" {
			continue
		}
		if p.Gateway != "" {
			if t := adapter.GatewayType(p.Gateway); t == "" || t != p.Type {
				return nil, fmt.Errorf("unsupported model gateway entry %q of type %q", p.Gateway, p.Type)
			}
			if _, dup := gateway[p.Gateway]; dup {
				return nil, fmt.Errorf("duplicate model gateway entry %q", p.Gateway)
			}
			gateway[p.Gateway] = p
			continue
		}
		if types[p.Type] {
			return nil, fmt.Errorf("duplicate model provider type %q", p.Type)
		}
		types[p.Type] = true
		switch p.Type {
		case "anthropic":
			legacy[adapter.GatewayAnthropic] = p
		case "openai":
			legacy[adapter.GatewayResponses], legacy[adapter.GatewayChat] = p, p
		default:
			return nil, fmt.Errorf("unsupported model provider type %q", p.Type)
		}
	}
	maps.Copy(legacy, gateway)
	return legacy, nil
}

// acpProtocol 是 ACP Agent 所需的供应商类型对应的协议：OpenAI 兼容的 ACP Agent 使用 Chat Completions。
func acpProtocol(providerType string) string {
	if providerType == "anthropic" {
		return adapter.GatewayAnthropic
	}
	return adapter.GatewayChat
}

// protectModelEnv 记录托管的来源写入的模型变量（env 加上 Agent 的全部模型变量名）：之后绑定的 env 密钥不能覆盖它们。
func protectModelEnv(protected map[string]bool, p adapter.ModelProvider, env map[string]string, names []string) {
	if !p.Managed() {
		return
	}
	for k := range env {
		protected[k] = true
	}
	for _, k := range names {
		protected[k] = true
	}
}

// expandACPAgents 为每个已安装的 ACP Agent 在 providerInstances 中写一项（M6 A2，D-074）：凭据来自所需协议的来源
// （模型供应商或模型网关条目，已经过代换处理）。没有对应来源或没有适配器时跳过并给出警告，不影响其他 Agent。停用的条目不在
// req 中，因为 providerInstances 每次整体替换，下次启动时自然移除。
func expandACPAgents(req ConfigRequest, sources modelSources, instances map[string]any, modelLists map[string][]string, protected map[string]bool, out *Expanded) {
	for _, a := range req.ACPAgents {
		p, ok := sources[acpProtocol(a.ModelProviderType)]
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
		protectModelEnv(protected, p, o.Env, nil)
		out.Files = append(out.Files, o.Files...)
		instances[o.InstanceID] = o.Instance
		modelLists[o.InstanceID] = o.Models
		out.ACPAgents = append(out.ACPAgents, a.Key)
	}
}

// Expand 把下发的配置展开为 T3 进程的环境变量、要写入家目录的文件与同步计划：按 T3 Provider 实例（Claude Code、Codex 与
// 已安装的 ACP Agent）取所用协议的模型来源（resolveModelSources），经对应 Agent 的适配器生成环境变量（Codex 的 config.toml
// 改由同步计划合并托管键，保留成员的设置），并把来源提供的模型写入 T3 设置（providerInstances.<id>.config.customModels），
// 使模型选择器列出这些模型（需求文档 §6.5、R7）。写入时同时携带按 provider instance 归属的模型列表，供 og-init
// 在合并 settings 后仅把不再可用的默认 / 辅助模型选择改为列表首项；列表内的成员选择保持不变。模型网关条目的模型是已发布路由组的模型名（M6 L）。
//
// 已安装的 ACP Agent（M6 A2）以 acpRegistry 驱动、source=local 写入 providerInstances，见 expandACPAgents。
//
// 平台只管理 providerInstances 顶层字段，每次启动合并更新该字段；成员在 T3 中对 Provider 的修改不保留
// （平台模式下这些设置项在客户端只读，见需求文档 C7）。
//
// 绑定的 env 密钥最后注入：托管来源（代换或模型网关）写入的模型变量不能被覆盖（跳过并警告，密钥文件照常写入），直接注入的
// 来源保留成员自带 Key 的语义（plan-model-gateway-plugins §3.2）。
//
// Codex（plan-model-gateway-plugins §7.1）：平台写入的 providerInstances.codex 固定 setupMode=existing（T3 走非 managed 分支），
// 平台下发的 ACCESS_TOKEN 与 T3CODE_CODEX_LAUNCH_ARGS（T3 managed 分支使用）从 T3 进程环境中移除；成员 / 项目绑定的同名 env
// 密钥照常注入，保留兼容（产品负责人 2026-10-23 决定）。残留的 ChatGPT 凭据由 og-init 在启动 T3 前删除
// （oginit.ScrubSubscriptions）。
func Expand(req ConfigRequest) (Expanded, error) {
	out := Expanded{Env: maps.Clone(req.Env)}
	if out.Env == nil {
		out.Env = map[string]string{}
	}
	out.Files = append([]oginit.File(nil), req.Files...)
	sources, err := resolveModelSources(req.ModelProviders, req.ModelGatewayOnly)
	if err != nil {
		return Expanded{}, err
	}
	instances := map[string]any{}
	modelLists := map[string][]string{}
	protected := map[string]bool{}
	builtin := func(p adapter.ModelProvider, o adapter.Output, names []string) {
		for _, k := range o.DropEnv {
			if _, ok := out.Env[k]; ok {
				delete(out.Env, k)
				out.Warnings = append(out.Warnings, fmt.Sprintf("environment variable %s dropped: it is reserved by the platform %s configuration", k, o.T3Driver))
			}
		}
		maps.Copy(out.Env, o.Env)
		protectModelEnv(protected, p, o.Env, names)
		out.Files = append(out.Files, o.Files...)
		config := map[string]any{"customModels": o.CustomModels}
		maps.Copy(config, o.T3Config)
		instances[o.T3Driver] = map[string]any{"driver": o.T3Driver, "config": config}
		modelLists[o.T3Driver] = adapter.ModelSlugs(p.Models)
	}
	if p, ok := sources[adapter.GatewayAnthropic]; ok {
		builtin(p, claudecode.Configure(p), claudecode.EnvNames)
	}
	if p, ok := sources[adapter.GatewayResponses]; ok {
		builtin(p, codex.Configure(p), codex.EnvNames)
		out.Plan.CodexProvider = codex.Provider(p)
	}
	expandACPAgents(req, sources, instances, modelLists, protected, &out)
	settings, err := json.MarshalIndent(map[string]any{"providerInstances": instances}, "", "  ")
	if err != nil {
		return Expanded{}, err
	}
	file := oginit.File{Path: T3SettingsPath, Content: string(settings) + "\n", Mode: 0o600, MergeJSON: true}
	if len(modelLists) > 0 {
		file.ModelLists = modelLists
	}
	out.Files = append(out.Files, file)
	if hasGatewayProxyMCP(req.Capabilities) {
		protected[MCPGatewayAuthEnv] = true
	}
	for _, s := range req.Secrets {
		switch {
		case s.EnvName == "":
		case protected[s.EnvName]:
			out.Warnings = append(out.Warnings, fmt.Sprintf("secret %s not injected as %s: the variable is managed by the platform model configuration", s.FileName, s.EnvName))
		case s.EnvName == codex.LaunchArgsEnv && codex.TokenSharingLaunchArgs(s.Value):
			// 平台放行了 T3CODE_CODEX_LAUNCH_ARGS（待确认第 46 项），但不能借它启用个人订阅（R8）。
			out.Warnings = append(out.Warnings, fmt.Sprintf("secret %s not injected as %s: personal subscription launch arguments are not allowed", s.FileName, s.EnvName))
		default:
			out.Env[s.EnvName] = s.Value
		}
	}
	if len(req.Secrets) > 0 {
		out.Env["OPENGENT_SECRETS_DIR"] = oginit.SecretsDir
	}
	out.BaseEnv = maps.Clone(out.Env)
	if req.Capabilities != nil {
		plan, capKeys := capabilityPlan(req.Capabilities, out.Env, func(format string, args ...any) {
			out.Warnings = append(out.Warnings, fmt.Sprintf(format, args...))
		})
		plan.CodexProvider = out.Plan.CodexProvider
		out.Plan = plan
		out.CapEnvKeys = capKeys
	}
	return out, nil
}
