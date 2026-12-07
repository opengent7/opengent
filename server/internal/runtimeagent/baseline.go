package runtimeagent

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/opengent7/opengent/server/internal/runtimeagent/capsync"
)

// capabilityBaseline 记录最近一次启动 T3 时的非敏感能力比对基线（所有环境变量值——包括可能由密钥支持的 NO_PROXY——
// 仅保存带随机盐的 SHA-256 摘要与布尔回环覆盖标记，绝不包含任何明文密钥，也不落盘），随 OpStartRuntime / OpSyncModels
// 存入 og-init 进程内存；即使 runtime-agent 单独重启而 T3 继续运行，新 runtime-agent 仍能经 OpCapabilityBaseline
// 恢复完整热同步与重启判定能力（D-126）。
type capabilityBaseline struct {
	Nonce                 string                 `json:"nonce"`
	RunEnvHash            map[string]string      `json:"run_env_hash"`
	BaseEnvHash           map[string]string      `json:"base_env_hash,omitempty"`
	RunHasLoopbackNoProxy bool                   `json:"run_has_loopback_no_proxy,omitempty"`
	PkgEnv                map[string]string      `json:"pkg_env,omitempty"`
	ModelSubstituted      bool                   `json:"model_substituted,omitempty"`
	CapEnvKeys            []string               `json:"cap_env_keys,omitempty"`
	CodexProvider         *capsync.CodexProvider `json:"codex_provider,omitempty"`
	ApplyFinalize         bool                   `json:"apply_finalize,omitempty"`
}

var baselineRandReader = rand.Reader

func newBaselineNonce() (string, error) {
	var b [32]byte
	if _, err := io.ReadFull(baselineRandReader, b[:]); err != nil {
		return "", fmt.Errorf("generate capability baseline nonce: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}

func hashBaselineValue(nonce, key, value string) string {
	h := sha256.New()
	_, _ = h.Write([]byte(nonce))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(key))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(value))
	return hex.EncodeToString(h.Sum(nil))
}

func buildCapabilityBaseline(
	runEnv, baseEnv, pkgEnv map[string]string,
	modelSubstituted bool,
	capEnvKeys map[string]struct{},
	provider *capsync.CodexProvider,
	applyFinalize bool,
) (capabilityBaseline, error) {
	nonce, err := newBaselineNonce()
	if err != nil {
		return capabilityBaseline{}, err
	}
	return buildCapabilityBaselineWithNonce(nonce, runEnv, baseEnv, pkgEnv, modelSubstituted, capEnvKeys, provider, applyFinalize), nil
}

func buildCapabilityBaselineWithNonce(
	nonce string,
	runEnv, baseEnv, pkgEnv map[string]string,
	modelSubstituted bool,
	capEnvKeys map[string]struct{},
	provider *capsync.CodexProvider,
	applyFinalize bool,
) capabilityBaseline {
	b := capabilityBaseline{
		Nonce:                 nonce,
		RunEnvHash:            make(map[string]string, len(runEnv)),
		RunHasLoopbackNoProxy: hasNoProxyEntry(runEnv["NO_PROXY"], "127.0.0.1") && hasNoProxyEntry(runEnv["NO_PROXY"], "localhost"),
		ModelSubstituted:      modelSubstituted,
		ApplyFinalize:         applyFinalize,
	}
	for k, v := range runEnv {
		b.RunEnvHash[k] = hashBaselineValue(nonce, k, v)
	}
	if len(baseEnv) > 0 {
		b.BaseEnvHash = make(map[string]string, len(baseEnv))
		for k, v := range baseEnv {
			b.BaseEnvHash[k] = hashBaselineValue(nonce, k, v)
		}
	}
	if len(pkgEnv) > 0 {
		b.PkgEnv = maps.Clone(pkgEnv)
	}
	if len(capEnvKeys) > 0 {
		b.CapEnvKeys = make([]string, 0, len(capEnvKeys))
		for k := range capEnvKeys {
			b.CapEnvKeys = append(b.CapEnvKeys, k)
		}
		slices.Sort(b.CapEnvKeys)
	}
	if provider != nil {
		cp := *provider
		b.CodexProvider = &cp
	}
	return b
}

func (b capabilityBaseline) withCodexProvider(provider *capsync.CodexProvider) capabilityBaseline {
	out := b
	if provider != nil {
		cp := *provider
		out.CodexProvider = &cp
	} else {
		out.CodexProvider = nil
	}
	return out
}

// capabilityPlanAgainstBaseline 按与启动展开完全一致的优先级基于哈希基线生成热同步计划与所需环境变量值，
// 避免在 runtime-agent 重启恢复路径中暴露任何明文基线密钥（D-126）。
func capabilityPlanAgainstBaseline(
	c *Capabilities,
	b *capabilityBaseline,
	mcpProxied bool,
	warn func(format string, args ...any),
) (capsync.Plan, map[string]string, map[string]struct{}) {
	plan := capsync.Plan{Revision: c.Revision, ManagedOnly: c.ManagedOnly, Skills: c.Skills}
	need := map[string]string{}
	managed := map[string]struct{}{}
	set := func(name, value, owner string) bool {
		if mcpProxied && name == MCPGatewayAuthEnv {
			// 启动时 hasGatewayProxyMCP 会保护 OG_GATEWAY_MCP_AUTH（覆盖同名实例密钥），热同步保持一致优先级。
			if cur, ok := need[name]; ok {
				if cur != value {
					warn("%s: environment variable %s is already set to a different value; skipped", owner, name)
					return false
				}
				return true
			}
			need[name] = value
			managed[name] = struct{}{}
			return true
		}
		if baseHash, inBase := b.BaseEnvHash[name]; inBase {
			if hashBaselineValue(b.Nonce, name, value) != baseHash {
				warn("%s: environment variable %s is already set to a different value; skipped", owner, name)
				return false
			}
			return true
		}
		if cur, ok := need[name]; ok {
			if cur != value {
				warn("%s: environment variable %s is already set to a different value; skipped", owner, name)
				return false
			}
			return true
		}
		need[name] = value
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
	if b.CodexProvider != nil {
		cp := *b.CodexProvider
		plan.CodexProvider = &cp
	}
	return plan, need, managed
}

func baselineNeedsRestart(b *capabilityBaseline, need map[string]string, newCapKeys map[string]struct{}, mcpProxied bool) bool {
	for k := range newCapKeys {
		curHash, ok := b.RunEnvHash[k]
		if !ok || curHash != hashBaselineValue(b.Nonce, k, need[k]) {
			return true
		}
	}
	capKeys := make(map[string]struct{}, len(b.CapEnvKeys))
	for _, k := range b.CapEnvKeys {
		capKeys[k] = struct{}{}
	}
	for k := range b.RunEnvHash {
		_, managed := capKeys[k]
		if _, inBase := b.BaseEnvHash[k]; inBase && !managed {
			continue
		}
		if !managed && !strings.HasPrefix(k, mcpHeaderEnvPrefix) && k != MCPGatewayAuthEnv {
			continue
		}
		if _, stillNeeded := newCapKeys[k]; !stillNeeded {
			return true
		}
	}
	if mcpProxied && !b.RunHasLoopbackNoProxy {
		return true
	}
	return false
}
