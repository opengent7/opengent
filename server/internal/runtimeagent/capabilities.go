package runtimeagent

import (
	"regexp"
	"strings"

	"github.com/opengent7/opengent/server/internal/runtimeagent/capsync"
)

type Capabilities struct {
	ManagedOnly        bool                        `json:"managed_only,omitempty"`
	Revision           int64                       `json:"revision,omitempty"`
	Skills             []capsync.Skill             `json:"skills"`
	ManagedSkillStates []capsync.ManagedSkillState `json:"managed_skill_states,omitempty"`
	MCP                []MCPPayload                `json:"mcp"`
	Plugins            []PluginPayload             `json:"plugins"`
	Instructions       []capsync.Instruction       `json:"instructions,omitempty"`
	Subagents          []capsync.Subagent          `json:"subagents,omitempty"`
	SkippedGatewayMCPs []string                    `json:"-"`
}

type MCPValue struct {
	Name      string `json:"name"`
	Value     string `json:"value"`
	Secret    bool   `json:"secret,omitempty"`
	SecretRef string `json:"-"`
}

const MCPGatewayAuthEnv = "OG_GATEWAY_MCP_AUTH"

const mcpHeaderEnvPrefix = "OG_MCP_"

type MCPPayload struct {
	ID            string     `json:"id"`
	TenantID      string     `json:"tenant_id,omitempty"`
	ProjectID     string     `json:"project_id,omitempty"`
	Name          string     `json:"name"`
	Agents        []string   `json:"agents,omitempty"`
	Kind          string     `json:"kind"`
	Command       string     `json:"command,omitempty"`
	Args          []string   `json:"args,omitempty"`
	Env           []MCPValue `json:"env,omitempty"`
	URL           string     `json:"url,omitempty"`
	Transport     string     `json:"transport,omitempty"`
	GatewayProxy  bool       `json:"gateway_proxy,omitempty"`
	Headers       []MCPValue `json:"headers,omitempty"`
	DisabledTools []string   `json:"disabled_tools,omitempty"`
	Version       int32      `json:"version,omitempty"`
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

type PluginPayload struct {
	capsync.Plugin
	Env map[string]string `json:"env,omitempty"`
}

var nonEnvChar = regexp.MustCompile(`[^A-Z0-9]+`)

func MCPHeaderEnvKey(server, header string) string {
	return headerVar(server, header)
}

func headerVar(server, header string) string {
	return mcpHeaderEnvPrefix + strings.Trim(nonEnvChar.ReplaceAllString(strings.ToUpper(server), "_"), "_") + "_" +
		strings.Trim(nonEnvChar.ReplaceAllString(strings.ToUpper(header), "_"), "_")
}

func capabilityPlan(c *Capabilities, env map[string]string, warn func(format string, args ...any)) (capsync.Plan, map[string]struct{}) {
	plan := capsync.Plan{
		Revision: c.Revision, ManagedOnly: c.ManagedOnly, Skills: c.Skills,
		ManagedSkillStates: c.ManagedSkillStates,
		Instructions:       c.Instructions, Subagents: c.Subagents,
	}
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
			URL: m.URL, Transport: m.Transport, DisabledTools: m.DisabledTools, Version: m.Version,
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
