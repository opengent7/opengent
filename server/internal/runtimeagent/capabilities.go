package runtimeagent

import (
	"regexp"
	"strings"

	"github.com/opengent7/opengent/server/internal/runtimeagent/capsync"
)

// Capabilities 是控制面下发的 Skill、MCP 与 Agent 插件（需求文档 §9.8；M1b S2）。MCP 与插件需要的密钥以明文出现在这里，
// 只在内存中经过：Runtime Agent 把它们放进 T3 进程环境，交给 og-init 的同步计划中只有环境变量名。
type Capabilities struct {
	ManagedOnly bool            `json:"managed_only,omitempty"`
	Revision    int64           `json:"revision,omitempty"`
	Skills      []capsync.Skill `json:"skills"`
	MCP         []MCPPayload    `json:"mcp"`
	Plugins     []PluginPayload `json:"plugins"`
	// SkippedGatewayMCPs 仅供控制面内部使用（不序列化下发）：当实例运行旧版 Runtime（未声明 mcp_gateway 能力）时被跳过的 Gateway 代理型 MCP 名称。
	SkippedGatewayMCPs []string `json:"-"`
}

// MCPValue 是 MCP 的环境变量或请求头：Secret 为真时值来自平台密钥（已拼上前缀）。
type MCPValue struct {
	Name   string `json:"name"`
	Value  string `json:"value"`
	Secret bool   `json:"secret,omitempty"`
	// SecretRef 仅供控制面内部跟踪已下发直连密钥头的元数据版本引用（secret_id@updated_at，不含任何密钥明文，不序列化下发）。
	SecretRef string `json:"-"`
}

// MCPGatewayAuthEnv 是 Gateway 代理型远程 MCP Server 在实例进程环境中使用的占位认证变量名（D-126）。
// 所有经 Gateway 代理的远程 MCP 共用这一固定变量名（值为 "Bearer og-ph-..."），使运行中新增代理型 MCP 时无需新增环境变量；
// 前缀 OG_GATEWAY_ 与直连远程 MCP 请求头生成的 OG_MCP_<SERVER>_<HEADER> 命名空间完全互斥。
const MCPGatewayAuthEnv = "OG_GATEWAY_MCP_AUTH"

const mcpHeaderEnvPrefix = "OG_MCP_"

// MCPPayload 是一个 MCP Server。
type MCPPayload struct {
	ID        string     `json:"id"`
	TenantID  string     `json:"tenant_id,omitempty"`
	ProjectID string     `json:"project_id,omitempty"`
	Name      string     `json:"name"`
	Agents    []string   `json:"agents,omitempty"`
	Kind      string     `json:"kind"`
	Command   string     `json:"command,omitempty"`
	Args      []string   `json:"args,omitempty"`
	Env       []MCPValue `json:"env,omitempty"`
	URL       string     `json:"url,omitempty"`
	Transport string     `json:"transport,omitempty"`
	// GatewayProxy 为 true 时，远程 MCP 流量经实例本地回环端点与 mTLS 转发至 Gateway 代理，
	// 控制面不下发任何真实上游地址或密钥；Runtime Agent 将其改写为本地回环地址 + 占位凭据（D-126）。
	GatewayProxy bool       `json:"gateway_proxy,omitempty"`
	Headers      []MCPValue `json:"headers,omitempty"`
	// Version 是配置版本（只用于诊断）。
	Version int32 `json:"version,omitempty"`
}

func hasGatewayProxyMCP(c *Capabilities) bool {
	if c == nil {
		return false
	}
	for _, m := range c.MCP {
		if m.Kind == "remote" && m.GatewayProxy {
			return true
		}
	}
	return false
}

// PluginPayload 是一个 Agent 插件与其需要的环境变量（名称 → 密钥值）。
type PluginPayload struct {
	capsync.Plugin
	Env map[string]string `json:"env,omitempty"`
}

var nonEnvChar = regexp.MustCompile(`[^A-Z0-9]+`)

// MCPHeaderEnvKey 返回直连远程 MCP 请求头在实例进程环境中使用的平台生成变量名（OG_MCP_<SERVER>_<HEADER>）。
func MCPHeaderEnvKey(server, header string) string {
	return headerVar(server, header)
}

// headerVar 是远程 MCP 请求头使用的环境变量名（平台生成，不会与成员的变量及 OG_GATEWAY_MCP_AUTH 冲突）。
func headerVar(server, header string) string {
	return mcpHeaderEnvPrefix + strings.Trim(nonEnvChar.ReplaceAllString(strings.ToUpper(server), "_"), "_") + "_" +
		strings.Trim(nonEnvChar.ReplaceAllString(strings.ToUpper(header), "_"), "_")
}

// capabilityPlan 把下发的条目转换为同步计划：密钥写入 env（stdio MCP 与插件按原名透传，远程 MCP 请求头用平台生成的名称），
// 计划中只引用变量名，同时返回所有由能力配置写入的密钥环境变量名集合（用于热同步时检测被移除的旧凭据）。
// 同一个变量名需要不同的值时，后出现的条目跳过该值并警告。
func capabilityPlan(c *Capabilities, env map[string]string, warn func(format string, args ...any)) (capsync.Plan, map[string]struct{}) {
	plan := capsync.Plan{Revision: c.Revision, ManagedOnly: c.ManagedOnly, Skills: c.Skills}
	managed := map[string]struct{}{}
	set := func(name, value, owner string) bool {
		if cur, ok := env[name]; ok {
			if cur != value {
				warn("%s: environment variable %s is already set to a different value; skipped", owner, name)
				return false
			}
			return true
		}
		env[name] = value
		managed[name] = struct{}{}
		return true
	}
	for _, m := range c.MCP {
		s := capsync.MCP{
			ID: m.ID, TenantID: m.TenantID, ProjectID: m.ProjectID,
			Name: m.Name, Agents: m.Agents, Kind: m.Kind, Command: m.Command, Args: m.Args,
			URL: m.URL, Transport: m.Transport, Version: m.Version,
		}
		if len(m.Env) > 0 {
			s.Env = map[string]capsync.Value{}
			for _, v := range m.Env {
				if !v.Secret {
					s.Env[v.Name] = capsync.Value{Literal: v.Value}
				} else if set(v.Name, v.Value, "mcp "+m.Name) {
					s.Env[v.Name] = capsync.Value{Var: v.Name}
				}
			}
		}
		if len(m.Headers) > 0 {
			s.Headers = map[string]capsync.Value{}
			for _, h := range m.Headers {
				if !h.Secret {
					s.Headers[h.Name] = capsync.Value{Literal: h.Value}
					continue
				}
				name := headerVar(m.Name, h.Name)
				if m.GatewayProxy && strings.EqualFold(h.Name, "Authorization") {
					name = MCPGatewayAuthEnv
				}
				if set(name, h.Value, "mcp "+m.Name) {
					s.Headers[h.Name] = capsync.Value{Var: name}
				}
			}
		}
		plan.MCP = append(plan.MCP, s)
	}
	for _, p := range c.Plugins {
		for name, value := range p.Env {
			set(name, value, "plugin "+p.Name)
		}
		plan.Plugins = append(plan.Plugins, p.Plugin)
	}
	return plan, managed
}
