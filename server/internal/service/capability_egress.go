package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/capability"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// EgressAllower 查询与放行条目需要的远程域名（*EgressService 满足；M1b S3）。
type EgressAllower interface {
	CapabilityEgress(ctx context.Context, projectID string, targets []domain.EgressTarget) ([]CapabilityEgress, error)
	AllowCapabilityEgress(ctx context.Context, in AllowEgressInput) ([]CapabilityEgress, error)
	AllowCapabilityEgressTx(ctx context.Context, q *sqlc.Queries, tx pgx.Tx, tenantID, userID string, in AllowEgressInput) error
}

// SetEgress 设置出站白名单的查询与放行（应用组装时注入；为 nil 时不计算未放行的域名）。
func (s *CapabilityService) SetEgress(e EgressAllower) { s.egress = e }

// mcpTargets 返回远程 MCP 需要访问的目标（stdio 型的安装来源由包管理器预设覆盖，不在这里）。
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

// manifestTargets 返回插件审查摘要中的远程域名（HTTPS）。
func manifestTargets(m capability.Manifest) []domain.EgressTarget {
	out := make([]domain.EgressTarget, 0, len(m.Domains))
	for _, d := range m.Domains {
		out = append(out, domain.EgressTarget{Domain: d, Port: 443})
	}
	return out
}

// uncovered 返回尚未放行的域名（待审批与被拒绝规则拦截的也算未放行）。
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

// selectTargets 选出要确认的目标：domains 为空表示全部；只能是条目需要的域名。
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

// McpEgress 返回远程 MCP 需要的域名及其状态（能维护该条目的人）。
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

// AllowMcpEgress 确认并放行远程 MCP 需要的域名。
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

// pluginVersionManifest 读取插件某个版本（空为当前发布的版本）的审查摘要。
func pluginVersionManifest(ctx context.Context, q *sqlc.Queries, p sqlc.AgentPlugin, versionID string) (capability.Manifest, error) {
	var m capability.Manifest
	if versionID == "" {
		if !p.CurrentVersionID.Valid {
			return m, nil
		}
		versionID = p.CurrentVersionID.String
	}
	row, err := q.GetAgentPluginVersion(ctx, sqlc.GetAgentPluginVersionParams{TenantID: p.TenantID, PluginID: p.ID, ID: versionID})
	if errors.Is(err, pgx.ErrNoRows) {
		return m, errs.NotFound("agent plugin version")
	}
	if err != nil {
		return m, err
	}
	return m, json.Unmarshal(row.Manifest, &m)
}

// PluginEgress 返回插件（某个版本）需要的域名及其状态（租户管理员）。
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

// AllowPluginEgress 确认并放行插件（某个版本）需要的域名，加入租户级白名单（租户管理员）。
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
