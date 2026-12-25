package runtimeagent

import (
	"errors"
	"fmt"
	"slices"
	"sort"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/oginit"
)

func addProjectedProvider(p *domain.ManagedProjection, id, driver string, models []domain.ProjectedModel, env map[string]string) {
	provider := domain.ProjectedProvider{ProviderBinding: domain.ProviderBinding{InstanceID: id, Driver: driver}, Models: models, Environment: make([]domain.ManagedProviderEnvVar, 0, len(env))}
	for name, value := range env {
		if value != "" {
			provider.Environment = append(provider.Environment, domain.ManagedProviderEnvVar{Name: name, Value: value})
		}
	}
	sort.Slice(provider.Environment, func(i, j int) bool { return provider.Environment[i].Name < provider.Environment[j].Name })
	p.Providers = append(p.Providers, provider)
}

func finalizeManagedProjection(req ConfigRequest, p *domain.ManagedProjection) error {
	sort.Slice(p.Providers, func(i, j int) bool { return p.Providers[i].InstanceID < p.Providers[j].InstanceID })
	if req.Capabilities != nil {
		p.MCP.ManagedOnly = req.Capabilities.ManagedOnly
		if err := projectMCPRules(req.Capabilities, req.ModelBaseURL, p); err != nil {
			return err
		}
	}
	digest, err := domain.ManagedProjectionDigest(p)
	if err != nil {
		return err
	}
	p.NormalizedDigest = digest
	return nil
}

func authorizedCapabilities(caps *Capabilities, projection *domain.ManagedProjection) *Capabilities {
	if caps == nil {
		return nil
	}
	legacyUnsupported := make(map[string]bool, len(caps.LegacyUnsupportedMCPs))
	for _, name := range caps.LegacyUnsupportedMCPs {
		legacyUnsupported[name] = true
	}
	var active map[string]domain.ProjectedMCPRule
	if projection != nil {
		active = make(map[string]domain.ProjectedMCPRule, len(projection.MCP.Rules))
		for _, rule := range projection.MCP.Rules {
			active[rule.Name] = rule
		}
	}
	out := *caps
	out.MCP = make([]MCPPayload, 0, len(caps.MCP))
	for _, item := range caps.MCP {
		if legacyUnsupported[item.Name] {
			continue
		}
		if projection == nil {
			out.MCP = append(out.MCP, item)
			continue
		}
		rule, ok := active[item.Name]
		if !ok || rule.Source == "blocked" {
			continue
		}
		if rule.Source == "native" {
			item.Agents = make([]string, 0, len(rule.Targets))
			for _, target := range rule.Targets {
				item.Agents = append(item.Agents, domain.AgentKeyForProvider(target.Driver, target.InstanceID))
			}
		}
		out.MCP = append(out.MCP, item)
	}
	if len(caps.PolicyMCPs) > 0 && len(legacyUnsupported) > 0 {
		out.PolicyMCPs = slices.DeleteFunc(slices.Clone(caps.PolicyMCPs), func(item domain.ManagedPolicyMCP) bool {
			return legacyUnsupported[item.Name]
		})
	}
	return &out
}

func capabilityRevision(caps *Capabilities) int64 {
	if caps == nil {
		return 0
	}
	return caps.Revision
}

func projectMCPRules(caps *Capabilities, modelBaseURL string, projection *domain.ManagedProjection) error {
	managed := managedPolicyMCPsFromCapabilities(caps, modelBaseURL, false)
	sort.Slice(managed, func(i, j int) bool { return managed[i].Name < managed[j].Name })
	byName := make(map[string]MCPPayload, len(caps.MCP))
	for _, item := range caps.MCP {
		if _, exists := byName[item.Name]; exists {
			return errors.New("duplicate managed MCP payload")
		}
		byName[item.Name] = item
	}
	available := make(map[domain.ProviderBinding]bool, len(projection.Providers))
	for _, provider := range projection.Providers {
		available[provider.ProviderBinding] = true
	}
	projection.MCP.Rules = make([]domain.ProjectedMCPRule, 0, len(managed))
	projection.MCPLimitations = nil
	for _, item := range managed {
		if !domain.ValidT3MCPServerName(item.Name) {
			projection.MCPLimitations = append(projection.MCPLimitations, domain.MCPLimitation{Name: item.Name, Reason: "name_unsupported"})
			continue
		}
		payload, present := byName[item.Name]
		rule := domain.ProjectedMCPRule{Name: item.Name, Source: "blocked"}
		transport, ok := domain.BuildT3MCPTransport(item)
		var reason string
		switch {
		case !item.Enabled:
			reason = "policy_disabled"
		case !ok:
			reason = "transport_unsupported"
		case !present:
			reason = "policy_disabled"
			if item.Kind == "remote" && slices.Contains(item.Headers, domain.ManagedPolicyMCPVar{Name: "Authorization", Value: "${" + domain.MCPGatewayAuthEnv + "}"}) {
				reason = "gateway_unsupported"
			}
		case len(payload.Agents) == 0 && len(payload.DisabledTools) == 0:
			rule.Source = "t3"
		default:
			targets, limits := projectNativeMCPTargets(payload, projection.Providers, available)
			projection.MCPLimitations = append(projection.MCPLimitations, limits...)
			if len(targets) > 0 {
				disabled := sortedUnique(append([]string{}, payload.DisabledTools...))
				rule.Source, rule.Targets = "native", targets
				rule.Transport, rule.DisabledTools = transport, &disabled
			}
		}
		if reason != "" {
			projection.MCPLimitations = append(projection.MCPLimitations, domain.MCPLimitation{Name: item.Name, Reason: reason})
		}
		projection.MCP.Rules = append(projection.MCP.Rules, rule)
	}
	return nil
}

func projectNativeMCPTargets(payload MCPPayload, providers []domain.ProjectedProvider, available map[domain.ProviderBinding]bool) ([]domain.ProviderBinding, []domain.MCPLimitation) {
	requested := projectedTargets(payload)
	if len(payload.Agents) == 0 {
		for _, provider := range providers {
			requested = append(requested, provider.ProviderBinding)
		}
	}
	if len(requested) == 0 {
		reason := "agent_unavailable"
		if len(payload.Agents) > 0 {
			reason = "agent_unsupported"
		}
		return nil, []domain.MCPLimitation{{Name: payload.Name, Reason: reason}}
	}
	var targets []domain.ProviderBinding
	var limits []domain.MCPLimitation
	for _, target := range requested {
		var reason string
		switch {
		case !available[target]:
			reason = "agent_unavailable"
		case target.Driver != domain.ProviderDriverCodex && target.Driver != domain.ProviderDriverClaudeAgent:
			reason = "agent_unsupported"
		case target.Driver == domain.ProviderDriverClaudeAgent && len(payload.DisabledTools) > 0:
			reason = "tool_filter_unsupported"
		default:
			targets = append(targets, target)
			continue
		}
		limits = append(limits, domain.MCPLimitation{Name: payload.Name, Driver: target.Driver, Reason: reason})
	}
	if len(targets) == 0 && !slices.ContainsFunc(limits, func(l domain.MCPLimitation) bool { return l.Reason != limits[0].Reason }) {
		limits = limits[:1]
		limits[0].Driver = ""
	}
	return targets, limits
}

func projectedTargets(payload MCPPayload) []domain.ProviderBinding {
	seen := map[domain.ProviderBinding]struct{}{}
	out := make([]domain.ProviderBinding, 0, len(payload.Agents))
	for _, agent := range payload.Agents {
		driver, acpKey, ok := domain.ProviderDriverForAgentKey(agent)
		if !ok {
			if _, known := domain.LookupProviderDefinition(agent); known {
				driver = agent
			} else {
				continue
			}
		}
		instanceID := driver
		if driver == domain.ProviderDriverACPRegistry {
			instanceID = acpKey
		}
		binding := domain.ProviderBinding{InstanceID: instanceID, Driver: driver}
		if _, ok := seen[binding]; ok {
			continue
		}
		seen[binding] = struct{}{}
		out = append(out, binding)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].InstanceID == out[j].InstanceID {
			return out[i].Driver < out[j].Driver
		}
		return out[i].InstanceID < out[j].InstanceID
	})
	return out
}

func sortedUnique(values []string) []string {
	out := slices.Clone(values)
	slices.Sort(out)
	return slices.Compact(out)
}

var errProjectionReceiptUnavailable = errors.New("managed projection receipt is unavailable")

func validateReceiptGeneration(receipt *domain.PolicyReceipt, projection *domain.ManagedProjection) error {
	if receipt == nil || projection == nil || receipt.BootEpoch == "" {
		return errProjectionReceiptUnavailable
	}
	if receipt.ProjectionVersion != projection.Version || receipt.RunOpID != projection.RunOpID ||
		receipt.ConfigSeq != projection.ConfigSeq || receipt.PolicyGeneration != projection.PolicyGeneration ||
		receipt.CapabilityRevision != projection.CapabilityRevision || receipt.NormalizedDigest != projection.NormalizedDigest ||
		!slices.Equal(receipt.MCPLimitations, projection.MCPLimitations) {
		return fmt.Errorf("managed projection receipt does not match the requested generation")
	}
	return nil
}

func validateProjectionReceipt(receipt *domain.PolicyReceipt, projection *domain.ManagedProjection) error {
	if err := validateReceiptGeneration(receipt, projection); err != nil {
		return err
	}
	if !receipt.Loaded || len(receipt.Failures) != 0 || receipt.Retryable {
		return fmt.Errorf("managed projection was not loaded")
	}
	return nil
}

func verifyProjectionResponse(resp *oginit.Response, p *domain.ManagedProjection) error {
	if resp == nil || !resp.OK || resp.Stale {
		return errors.New("runtime did not confirm configuration")
	}
	if p == nil {
		if resp.PolicyReceipt != nil {
			return errProjectionReceiptUnavailable
		}
		return nil
	}
	if err := validateProjectionReceipt(resp.PolicyReceipt, p); err != nil {
		return err
	}
	if resp.OgInitBootEpoch != resp.PolicyReceipt.BootEpoch || resp.ObservedConfigSeq != p.ConfigSeq || resp.EffectiveRunOpID != p.RunOpID || resp.AppliedPolicyRunOpID != p.RunOpID {
		return errProjectionReceiptUnavailable
	}
	return nil
}
