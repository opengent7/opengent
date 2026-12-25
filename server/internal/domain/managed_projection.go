package domain

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const ManagedProjectionPath = "/run/opengent/t3code-projection.json"

const ManagedProjectionVersion = 1

const ManagedProjectionEnv = "OPENGENT_MANAGED_PROJECTION"

type ManagedProjection struct {
	Version            int                 `json:"version"`
	RunOpID            string              `json:"run_op_id"`
	ConfigSeq          int64               `json:"config_seq"`
	PolicyGeneration   int64               `json:"policy_generation"`
	CapabilityRevision int64               `json:"capability_revision"`
	NormalizedDigest   string              `json:"normalized_digest"`
	Providers          []ProjectedProvider `json:"providers"`
	MCP                ProjectedMCP        `json:"mcp"`
	MCPLimitations     []MCPLimitation     `json:"mcp_limitations,omitempty"`
}

type ProviderBinding struct {
	InstanceID string `json:"instance_id"`
	Driver     string `json:"driver"`
}

type ProjectedProvider struct {
	ProviderBinding
	Models      []ProjectedModel        `json:"models"`
	Environment []ManagedProviderEnvVar `json:"environment"`
}

type ProjectedModel struct {
	Slug string `json:"slug"`
	Name string `json:"name,omitempty"`
}

type ProjectedMCP struct {
	ManagedOnly bool               `json:"managed_only"`
	Rules       []ProjectedMCPRule `json:"rules"`
}

type ProjectedMCPRule struct {
	Transport     map[string]any    `json:"transport,omitempty"`
	Name          string            `json:"name"`
	Source        string            `json:"source"`
	Targets       []ProviderBinding `json:"targets,omitempty"`
	DisabledTools *[]string         `json:"disabled_tools,omitempty"`
}

type MCPLimitation struct {
	Name   string `json:"name"`
	Driver string `json:"driver,omitempty"`
	Reason string `json:"reason"`
}

func (m MCPLimitation) Valid() bool {
	if m.Reason == "name_unsupported" {
		return m.Driver == "" && ValidCapabilityName(m.Name) && !ValidT3MCPServerName(m.Name)
	}
	if !ValidT3MCPServerName(m.Name) {
		return false
	}
	if m.Driver != "" {
		if _, known := LookupProviderDefinition(m.Driver); !known {
			return false
		}
	}
	switch m.Reason {
	case "policy_disabled", "transport_unsupported", "gateway_unsupported", "runtime_upgrade_required":
		return m.Driver == ""
	case "agent_unavailable":
		return true
	case "agent_unsupported":
		return m.Driver == "" || (m.Driver != ProviderDriverCodex && m.Driver != ProviderDriverClaudeAgent)
	case "tool_filter_unsupported":
		return m.Driver == "" || m.Driver == ProviderDriverClaudeAgent
	}
	return false
}

type PolicyReceipt struct {
	ProjectionVersion  int             `json:"projection_version"`
	RunOpID            string          `json:"run_op_id"`
	BootEpoch          string          `json:"boot_epoch,omitempty"`
	ConfigSeq          int64           `json:"config_seq"`
	PolicyGeneration   int64           `json:"policy_generation"`
	CapabilityRevision int64           `json:"capability_revision"`
	NormalizedDigest   string          `json:"normalized_digest"`
	Loaded             bool            `json:"loaded"`
	Failures           []string        `json:"failures,omitempty"`
	Retryable          bool            `json:"retryable,omitempty"`
	MCPLimitations     []MCPLimitation `json:"mcp_limitations,omitempty"`
}

var (
	projectionPlaceholder = regexp.MustCompile("^og-ph-[A-Za-z0-9_-]{8,}$")
	projectionProxy       = regexp.MustCompile("^http://127[.]0[.]0[.]1:([1-9][0-9]{0,4})(/m/(anthropic|responses(/v1)?|chat(/v1)?)|/(mcp|p)/[A-Za-z0-9_-]+)$")
)

func normalizedProxyURL(raw, prefix string) (string, bool) {
	parts := projectionProxy.FindStringSubmatch(raw)
	if parts == nil || !strings.HasPrefix(parts[2], prefix) {
		return raw, false
	}
	if _, err := strconv.ParseUint(parts[1], 10, 16); err != nil {
		return raw, false
	}
	return DefaultModelProxyBaseURL + parts[2], true
}

func CanonicalPolicyInput(input ManagedPolicyInput, proxyBase string) ManagedPolicyInput {
	if proxyBase == "" || proxyBase == DefaultModelProxyBaseURL {
		return input
	}
	input.DriverEnv = maps.Clone(input.DriverEnv)
	for driver, vars := range input.DriverEnv {
		cloned := slices.Clone(vars)
		for i, v := range cloned {
			if v.Name != "ANTHROPIC_BASE_URL" && v.Name != "OPENAI_BASE_URL" && v.Name != QwenCodeBaseURLEnv {
				continue
			}
			if !strings.HasPrefix(v.Value, proxyBase+"/") {
				continue
			}
			if u, ok := normalizedProxyURL(v.Value, "/m/"); ok {
				cloned[i].Value = u
			} else if u, ok := normalizedProxyURL(v.Value, "/p/"); ok {
				cloned[i].Value = u
			}
		}
		input.DriverEnv[driver] = cloned
	}
	return input
}

func normalizedProjectionEnv(env ManagedProviderEnvVar, models []ProjectedModel) (string, bool) {
	if len(env.Value) > 4096 || strings.ContainsAny(env.Value, "\x00\r\n") {
		return "", false
	}
	switch env.Name {
	case "ANTHROPIC_AUTH_TOKEN", "OPENAI_API_KEY", QwenCodeAPIKeyEnv, OpenCodeAPIKeyEnv, PiAPIKeyEnv:
		return "og-ph-placeholder", projectionPlaceholder.MatchString(env.Value)
	case "ANTHROPIC_BASE_URL", "OPENAI_BASE_URL", QwenCodeBaseURLEnv:
		return normalizedProxyURL(env.Value, "/m/")
	case "ANTHROPIC_MODEL", "OPENAI_MODEL", QwenCodeModelEnv:
		slug := env.Value
		if env.Name == QwenCodeModelEnv {
			slug = QwenCodeACPModelID(env.Value, QwenCodeAuthMethodID)
		}
		return env.Value, slices.ContainsFunc(models, func(m ProjectedModel) bool { return m.Slug == slug })
	default:
		return "", false
	}
}

func ValidateManagedProjection(p *ManagedProjection) error {
	if p == nil {
		return errors.New("managed projection is nil")
	}
	if p.Version != ManagedProjectionVersion {
		return fmt.Errorf("managed projection version %d is unsupported", p.Version)
	}
	if strings.TrimSpace(p.RunOpID) == "" || strings.TrimSpace(p.RunOpID) != p.RunOpID {
		return errors.New("managed projection run_op_id is required")
	}
	if p.ConfigSeq <= 0 || p.PolicyGeneration <= 0 || p.CapabilityRevision < 0 {
		return errors.New("invalid managed projection revisions")
	}
	seenProviders := map[string]string{}
	for _, provider := range p.Providers {
		if _, known := LookupProviderDefinition(provider.Driver); !known || strings.TrimSpace(provider.InstanceID) == "" || strings.TrimSpace(provider.InstanceID) != provider.InstanceID {
			return errors.New("invalid managed projection provider binding")
		}
		if _, ok := seenProviders[provider.InstanceID]; ok {
			return errors.New("duplicate managed projection provider")
		}
		seenProviders[provider.InstanceID] = provider.Driver
		seenModels := make(map[string]bool, len(provider.Models))
		for _, model := range provider.Models {
			if strings.TrimSpace(model.Slug) == "" || seenModels[model.Slug] ||
				len([]rune(model.Slug)) > 256 || len([]rune(model.Name)) > 256 || strings.ContainsAny(model.Slug+model.Name, "\x00\r\n") {
				return errors.New("invalid or duplicate projected model")
			}
			seenModels[model.Slug] = true
		}
		seenEnv := make(map[string]bool, len(provider.Environment))
		for _, env := range provider.Environment {
			if _, ok := normalizedProjectionEnv(env, provider.Models); !ok || seenEnv[env.Name] {
				return errors.New("invalid or duplicate managed projection environment entry")
			}
			seenEnv[env.Name] = true
		}
	}
	seenRules := map[string]ProjectedMCPRule{}
	for _, rule := range p.MCP.Rules {
		if !ValidT3MCPServerName(rule.Name) {
			return errors.New("invalid managed projection MCP name")
		}
		if _, ok := seenRules[rule.Name]; ok {
			return errors.New("duplicate managed projection MCP rule")
		}
		seenRules[rule.Name] = rule
		switch rule.Source {
		case "blocked", "t3":
			if rule.Transport != nil || rule.DisabledTools != nil || len(rule.Targets) != 0 {
				return errors.New("unexpected managed MCP restrictions")
			}
		case "native":
			if !validNativeRule(rule, seenProviders) {
				return errors.New("invalid native MCP rule")
			}
		default:
			return errors.New("unsupported managed MCP rule source")
		}
	}
	seenLimits := make(map[[2]string]bool, len(p.MCPLimitations))
	for _, limit := range p.MCPLimitations {
		rule, ok := seenRules[limit.Name]
		key := [2]string{limit.Name, limit.Driver}
		if !limit.Valid() || seenLimits[key] || (!ok && limit.Reason != "name_unsupported") || rule.Source == "t3" ||
			(rule.Source == "native" && (limit.Driver == "" || slices.ContainsFunc(rule.Targets, func(t ProviderBinding) bool {
				return t.Driver == limit.Driver
			}))) {
			return errors.New("invalid or conflicting managed MCP limitation")
		}
		seenLimits[key] = true
	}
	if p.MCPLimitations != nil {
		for _, rule := range p.MCP.Rules {
			if rule.Source == "blocked" && !slices.ContainsFunc(p.MCPLimitations, func(limit MCPLimitation) bool {
				return limit.Name == rule.Name
			}) {
				return errors.New("blocked managed MCP has no limitation reason")
			}
		}
	}
	return nil
}

func validNativeRule(rule ProjectedMCPRule, providers map[string]string) bool {
	if len(rule.Targets) == 0 || rule.DisabledTools == nil || *rule.DisabledTools == nil {
		return false
	}
	tools, err := NormalizeMCPDisabledTools(*rule.DisabledTools)
	if err != nil || !slices.Equal(tools, *rule.DisabledTools) {
		return false
	}
	seen := map[string]bool{}
	for _, target := range rule.Targets {
		if seen[target.InstanceID] || providers[target.InstanceID] != target.Driver {
			return false
		}
		if target.Driver != ProviderDriverCodex && (target.Driver != ProviderDriverClaudeAgent || len(tools) != 0) {
			return false
		}
		seen[target.InstanceID] = true
	}
	return validProjectionTransport(rule)
}

func validProjectionTransport(rule ProjectedMCPRule) bool {
	type variable struct {
		Name      string
		Value     string
		Sensitive bool
	}
	var transport struct {
		Type, Command, URL string
		Args               []string
		Env, Headers       []variable
	}
	raw, err := json.Marshal(rule.Transport)
	if err != nil {
		return false
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&transport) != nil {
		return false
	}
	switch transport.Type {
	case "stdio":
		if len(rule.Transport) != 4 || transport.Args == nil || transport.Env == nil || strings.TrimSpace(transport.Command) == "" {
			return false
		}
		for _, v := range transport.Env {
			if v.Sensitive || ValidEnvName(v.Name) != nil || (IsCredentialMCPEnv(v.Name, v.Value) && v.Value != "${"+v.Name+"}") {
				return false
			}
		}
	case "http":
		if len(rule.Transport) != 3 || transport.Headers == nil {
			return false
		}
		if _, gateway := normalizedProxyURL(transport.URL, "/mcp/"); gateway {
			return len(transport.Headers) == 1 && transport.Headers[0] == (variable{Name: "Authorization", Value: "${" + MCPGatewayAuthEnv + "}"})
		}
		if validRemoteURL(transport.URL) != nil {
			return false
		}
		for _, h := range transport.Headers {
			if h.Sensitive || !validMCPHeaderName(h.Name) || IsForbiddenMCPHeader(h.Name) {
				return false
			}
			if (IsCredentialMCPHeader(h.Name) || IsCredentialMCPEnv("", h.Value)) && h.Value != "${"+MCPHeaderEnvKey(rule.Name, h.Name)+"}" {
				return false
			}
		}
	default:
		return false
	}
	return true
}

func ManagedProjectionDigest(p *ManagedProjection) (string, error) {
	if err := ValidateManagedProjection(p); err != nil {
		return "", err
	}
	canonical := canonicalManagedProjection(p)
	raw, err := json.Marshal(canonical)
	if err != nil {
		return "", fmt.Errorf("marshal managed projection: %w", err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

func canonicalManagedProjection(p *ManagedProjection) ManagedProjection {
	cp := *p
	cp.NormalizedDigest = ""
	cp.Providers = slices.Clone(p.Providers)
	for i := range cp.Providers {
		cp.Providers[i].Models = slices.Clone(p.Providers[i].Models)
		cp.Providers[i].Environment = slices.Clone(p.Providers[i].Environment)
		for n, env := range cp.Providers[i].Environment {
			cp.Providers[i].Environment[n].Value, _ = normalizedProjectionEnv(env, cp.Providers[i].Models)
		}
		slices.SortFunc(cp.Providers[i].Models, func(a, b ProjectedModel) int { return strings.Compare(a.Slug, b.Slug) })
		slices.SortFunc(cp.Providers[i].Environment, func(a, b ManagedProviderEnvVar) int { return strings.Compare(a.Name, b.Name) })
	}
	slices.SortFunc(cp.Providers, func(a, b ProjectedProvider) int {
		if n := strings.Compare(a.InstanceID, b.InstanceID); n != 0 {
			return n
		}
		return strings.Compare(a.Driver, b.Driver)
	})
	cp.MCP.Rules = slices.Clone(p.MCP.Rules)
	for i := range cp.MCP.Rules {
		rule := &cp.MCP.Rules[i]
		if rule.Source == "native" && rule.Transport["type"] == "http" {
			raw, _ := rule.Transport["url"].(string)
			if normalized, ok := normalizedProxyURL(raw, "/mcp/"); ok {
				rule.Transport = maps.Clone(rule.Transport)
				rule.Transport["url"] = normalized
			}
		}
		cp.MCP.Rules[i].Targets = slices.Clone(p.MCP.Rules[i].Targets)
		if p.MCP.Rules[i].DisabledTools != nil {
			disabled := slices.Clone(*p.MCP.Rules[i].DisabledTools)
			cp.MCP.Rules[i].DisabledTools = &disabled
			slices.Sort(disabled)
			*cp.MCP.Rules[i].DisabledTools = slices.Compact(disabled)
		}
		slices.SortFunc(cp.MCP.Rules[i].Targets, func(a, b ProviderBinding) int {
			if n := strings.Compare(a.InstanceID, b.InstanceID); n != 0 {
				return n
			}
			return strings.Compare(a.Driver, b.Driver)
		})
	}
	slices.SortFunc(cp.MCP.Rules, func(a, b ProjectedMCPRule) int { return strings.Compare(a.Name, b.Name) })
	cp.MCPLimitations = slices.Clone(p.MCPLimitations)
	slices.SortFunc(cp.MCPLimitations, func(a, b MCPLimitation) int {
		if a.Name != b.Name {
			return strings.Compare(a.Name, b.Name)
		}
		return strings.Compare(a.Driver, b.Driver)
	})
	return cp
}
