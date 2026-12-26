package service

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/capability"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type EgressAllower interface {
	CapabilityEgress(ctx context.Context, projectID string, targets []domain.EgressTarget) ([]CapabilityEgress, error)
	AllowCapabilityEgress(ctx context.Context, in AllowEgressInput) ([]CapabilityEgress, error)
	AllowCapabilityEgressTx(ctx context.Context, q *sqlc.Queries, tx pgx.Tx, tenantID, userID string, in AllowEgressInput) error
}

func (s *CapabilityService) SetEgress(e EgressAllower) { s.egress = e }

func mcpTargets(r sqlc.McpServer) []domain.EgressTarget {
	if r.Kind != "remote" {
		return nil
	}
	var cfg domain.MCPConfig
	if json.Unmarshal(r.Config, &cfg) != nil || cfg.Remote == nil || cfg.Remote.IsGatewayProxied() {
		return nil
	}
	if t, ok := domain.RemoteTarget(cfg.Remote.URL); ok {
		return []domain.EgressTarget{t}
	}
	return nil
}

func manifestTargets(m capability.Manifest) []domain.EgressTarget {
	out := make([]domain.EgressTarget, 0, len(m.Domains))
	for _, d := range m.Domains {
		out = append(out, domain.EgressTarget{Domain: d, Port: 443})
	}
	return out
}

func (s *CapabilityService) uncovered(ctx context.Context, projectID string, targets []domain.EgressTarget) []string {
	out := []string{}
	if s.egress == nil || len(targets) == 0 {
		return out
	}
	statuses, err := s.egress.CapabilityEgress(ctx, projectID, targets)
	if err != nil {
		if s.logger != nil {
			s.logger.WarnContext(ctx, "capability egress status", "error", err)
		}
		return out
	}
	for _, st := range statuses {
		if st.Status != domain.EgressAllowed && !slices.Contains(out, st.Domain) {
			out = append(out, st.Domain)
		}
	}
	return out
}

func (s *CapabilityService) uncoveredBatch(ctx context.Context, projectID string, perItem [][]domain.EgressTarget) [][]string {
	res := make([][]string, len(perItem))
	for i := range res {
		res[i] = []string{}
	}
	if s.egress == nil || len(perItem) == 0 {
		return res
	}
	seenUnion := map[domain.EgressTarget]struct{}{}
	var union []domain.EgressTarget
	for _, targets := range perItem {
		for _, t := range targets {
			if _, ok := seenUnion[t]; ok {
				continue
			}
			seenUnion[t] = struct{}{}
			union = append(union, t)
		}
	}
	if len(union) == 0 {
		return res
	}
	statuses, err := s.egress.CapabilityEgress(ctx, projectID, union)
	if err != nil {
		if s.logger != nil {
			s.logger.WarnContext(ctx, "capability egress status", "error", err)
		}
		return res
	}
	uncoveredDomains := make(map[string]struct{}, len(statuses))
	for _, st := range statuses {
		if st.Status != domain.EgressAllowed {
			uncoveredDomains[st.Domain] = struct{}{}
		}
	}
	if len(uncoveredDomains) == 0 {
		return res
	}
	for i, targets := range perItem {
		if len(targets) == 0 {
			continue
		}
		var item []string
		seenItem := map[string]struct{}{}
		for _, t := range targets {
			if _, bad := uncoveredDomains[t.Domain]; !bad {
				continue
			}
			if _, dup := seenItem[t.Domain]; dup {
				continue
			}
			seenItem[t.Domain] = struct{}{}
			item = append(item, t.Domain)
		}
		if item != nil {
			res[i] = item
		}
	}
	return res
}

func selectTargets(targets []domain.EgressTarget, domains []string) ([]domain.EgressTarget, error) {
	if len(domains) == 0 {
		return targets, nil
	}
	var out []domain.EgressTarget
	for _, d := range domains {
		i := slices.IndexFunc(targets, func(t domain.EgressTarget) bool { return t.Domain == d })
		if i < 0 {
			return nil, invalidArgument("domains", fmt.Errorf("%s is not needed by this capability", d))
		}
		out = append(out, targets[i])
	}
	return out, nil
}

func (s *CapabilityService) egressReady() error {
	if s.egress == nil {
		return errs.New(errs.CodeUnavailable, "egress management is not configured")
	}
	return nil
}

func (s *CapabilityService) McpEgress(ctx context.Context, id string) ([]CapabilityEgress, error) {
	if err := s.egressReady(); err != nil {
		return nil, err
	}
	var r sqlc.McpServer
	if err := s.withAccess(ctx, func(q *sqlc.Queries, a capAccess) error {
		var err error
		r, err = loadMcp(ctx, q, a, id, true)
		return err
	}); err != nil {
		return nil, fmt.Errorf("mcp egress: %w", err)
	}
	return s.egress.CapabilityEgress(ctx, r.ProjectID, mcpTargets(r))
}

func (s *CapabilityService) AllowMcpEgress(ctx context.Context, id string, domains []string) ([]CapabilityEgress, error) {
	if err := s.egressReady(); err != nil {
		return nil, err
	}
	var r sqlc.McpServer
	if err := s.withAccess(ctx, func(q *sqlc.Queries, a capAccess) error {
		var err error
		r, err = loadMcp(ctx, q, a, id, true)
		return err
	}); err != nil {
		return nil, fmt.Errorf("allow mcp egress: %w", err)
	}
	targets, err := selectTargets(mcpTargets(r), domains)
	if err != nil {
		return nil, err
	}
	return s.egress.AllowCapabilityEgress(ctx, AllowEgressInput{
		ProjectID: r.ProjectID, Targets: targets, Description: "MCP Server " + r.Name,
		Action: "allowMcpServerEgress", ResourceType: "mcp_server", ResourceID: r.ID,
	})
}

func pluginVersionManifest(ctx context.Context, q *sqlc.Queries, p sqlc.AgentPlugin, versionID string) (capability.Manifest, error) {
	var m capability.Manifest
	if versionID == "" {
		if !p.CurrentVersionID.Valid {
			return m, nil
		}
		versionID = p.CurrentVersionID.String
	}
	row, err := q.GetAgentPluginVersion(ctx, sqlc.GetAgentPluginVersionParams{TenantID: p.TenantID, PluginID: p.ID, ID: versionID})
	if err != nil {
		return m, notFoundOr(err, "agent plugin version")
	}
	return m, json.Unmarshal(row.Manifest, &m)
}

func (s *CapabilityService) PluginEgress(ctx context.Context, id, versionID string) ([]CapabilityEgress, error) {
	if err := s.egressReady(); err != nil {
		return nil, err
	}
	var m capability.Manifest
	if err := s.withAccess(ctx, func(q *sqlc.Queries, a capAccess) error {
		p, err := loadPlugin(ctx, q, a, id, true)
		if err != nil {
			return err
		}
		m, err = pluginVersionManifest(ctx, q, p, versionID)
		return err
	}); err != nil {
		return nil, fmt.Errorf("plugin egress: %w", err)
	}
	return s.egress.CapabilityEgress(ctx, "", manifestTargets(m))
}

func (s *CapabilityService) AllowPluginEgress(ctx context.Context, id, versionID string, domains []string) ([]CapabilityEgress, error) {
	if err := s.egressReady(); err != nil {
		return nil, err
	}
	var m capability.Manifest
	var p sqlc.AgentPlugin
	if err := s.withAccess(ctx, func(q *sqlc.Queries, a capAccess) error {
		var err error
		if p, err = loadPlugin(ctx, q, a, id, true); err != nil {
			return err
		}
		m, err = pluginVersionManifest(ctx, q, p, versionID)
		return err
	}); err != nil {
		return nil, fmt.Errorf("allow plugin egress: %w", err)
	}
	targets, err := selectTargets(manifestTargets(m), domains)
	if err != nil {
		return nil, err
	}
	return s.egress.AllowCapabilityEgress(ctx, AllowEgressInput{
		Targets: targets, Description: "Agent plugin " + p.Name,
		Action: "allowAgentPluginEgress", ResourceType: "agent_plugin", ResourceID: p.ID,
	})
}
