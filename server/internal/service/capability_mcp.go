package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// McpView 是 MCP Server 与其配置、下发方式。
type McpView struct {
	sqlc.McpServer
	Config domain.MCPConfig
	Mode   string
	// UncoveredDomains 是远程 MCP 需要但尚未放行的域名（新建、修改与详情中计算，界面据此提示确认；S3）。
	UncoveredDomains []string
}

func mcpEntry(r sqlc.McpServer) domain.CapabilityEntry {
	return domain.CapabilityEntry{Type: domain.CapabilityMCP, Scope: r.Scope, ProjectID: r.ProjectID, Status: r.Status, Published: true}
}

func mcpViews(ctx context.Context, q *sqlc.Queries, tenantID, projectID string, rows []sqlc.McpServer) ([]McpView, error) {
	modes, err := loadModes(ctx, q, tenantID, projectID)
	if err != nil {
		return nil, err
	}
	out := make([]McpView, 0, len(rows))
	for _, r := range rows {
		var cfg domain.MCPConfig
		if err := json.Unmarshal(r.Config, &cfg); err != nil {
			return nil, fmt.Errorf("decode config of %s: %w", r.ID, err)
		}
		out = append(out, McpView{McpServer: r, Config: cfg, Mode: ownMode(mcpEntry(r), projectID, modes[capKey(domain.CapabilityMCP, r.ID)])})
	}
	return out, nil
}

func mcpFieldErr(err error) error {
	if fe, ok := domain.IsMCPFieldError(err); ok {
		return invalidArgument(fe.Field, errors.New(fe.Msg))
	}
	return err
}

// checkMCPSecrets 校验配置引用的密钥对该层级可用（见 referencedSecret）。
func checkMCPSecrets(ctx context.Context, q *sqlc.Queries, tenantID, scope, projectID string, cfg domain.MCPConfig) ([]string, error) {
	secretIDs := cfg.SecretIDs()
	for _, id := range secretIDs {
		if _, err := referencedSecret(ctx, q, tenantID, scope, projectID, id); err != nil {
			return nil, err
		}
	}
	return secretIDs, nil
}

// ListMcpServers 返回调用者可见的 MCP Server（规则同 Skill）。
func (s *CapabilityService) ListMcpServers(ctx context.Context, projectID string) ([]McpView, error) {
	var out []McpView
	err := s.withAccess(ctx, func(q *sqlc.Queries, a capAccess) error {
		if projectID != "" {
			if err := projectVisible(ctx, q, a.tenantID, projectID, a.p); err != nil {
				return err
			}
		}
		rows, err := q.ListMcpServers(ctx, a.tenantID)
		if err != nil {
			return err
		}
		projectModes, err := loadMemberProjectModes(ctx, q, a, projectID)
		if err != nil {
			return err
		}
		var keep []sqlc.McpServer
		for _, r := range rows {
			if a.capabilityVisible(mcpEntry(r), r.ID, projectID, projectModes) && (projectID == "" || r.Scope == "tenant" || r.ProjectID == projectID) {
				keep = append(keep, r)
			}
		}
		out, err = mcpViews(ctx, q, a.tenantID, projectID, keep)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("list mcp servers: %w", err)
	}
	return out, nil
}

// McpInput 是新建或修改 MCP Server 的参数。
type McpInput struct {
	Scope, ProjectID, Name, Kind, Mode string
	Description                        *string
	Agents                             *[]string
	Status                             *string
	Stdio                              *domain.MCPStdio
	Remote                             *domain.MCPRemote
}

// CreateMcpServer 新建 MCP Server。
func (s *CapabilityService) CreateMcpServer(ctx context.Context, in McpInput) (McpView, error) {
	mode, err := validMode(in.Mode)
	if err != nil {
		return McpView{}, err
	}
	agents, err := normalizeAgents(in.Agents)
	if err != nil {
		return McpView{}, err
	}
	cfg := domain.MCPConfig{Stdio: in.Stdio, Remote: in.Remote}
	if err := cfg.Validate(in.Kind); err != nil {
		return McpView{}, mcpFieldErr(err)
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		return McpView{}, err
	}
	var out McpView
	err = s.withChange(ctx, "", func(q *sqlc.Queries, a capAccess) error {
		if err := newEntryChecks(ctx, q, a, in.Scope, in.ProjectID, in.Name, deref(in.Description)); err != nil {
			return err
		}
		secretIDs, err := checkMCPSecrets(ctx, q, a.tenantID, in.Scope, in.ProjectID, cfg)
		if err != nil {
			return err
		}
		r, err := q.CreateMcpServer(ctx, sqlc.CreateMcpServerParams{
			ID: ids.New(ids.MCPServer), TenantID: a.tenantID, Scope: in.Scope, ProjectID: in.ProjectID, Name: in.Name,
			Description: deref(in.Description), Kind: in.Kind, Config: raw, SecretIds: secretIDs, ApplicableAgents: agents,
			CreatedBy: text(a.p.UserID),
		})
		if isUniqueViolation(err) {
			return errs.New(errs.CodeConflict, "an MCP server with this name already exists").WithDetails(map[string]any{"field": "name"})
		}
		if err != nil {
			return err
		}
		if err := setOwnMode(ctx, q, a.tenantID, domain.CapabilityMCP, r.ID, r.ProjectID, mode); err != nil {
			return err
		}
		views, err := mcpViews(ctx, q, a.tenantID, "", []sqlc.McpServer{r})
		if err != nil {
			return err
		}
		out = views[0]
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "createMcpServer", ResourceType: "mcp_server", ResourceID: r.ID,
			Params: map[string]any{"scope": r.Scope, "project_id": r.ProjectID, "name": r.Name, "kind": r.Kind, "secret_ids": secretIDs, "mode": out.Mode},
		})
	})
	if err != nil {
		return McpView{}, fmt.Errorf("create mcp server: %w", err)
	}
	out.UncoveredDomains = s.uncovered(ctx, out.ProjectID, mcpTargets(out.McpServer))
	return out, nil
}

func loadMcp(ctx context.Context, q *sqlc.Queries, a capAccess, id string, manage bool) (sqlc.McpServer, error) {
	var r sqlc.McpServer
	var err error
	if manage {
		r, err = q.GetMcpServerForUpdate(ctx, sqlc.GetMcpServerForUpdateParams{TenantID: a.tenantID, ID: id})
	} else {
		r, err = q.GetMcpServer(ctx, sqlc.GetMcpServerParams{TenantID: a.tenantID, ID: id})
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return r, errs.NotFound("mcp server")
	}
	if err != nil {
		return r, err
	}
	if !a.visible(r.Scope, r.ProjectID, r.Status) {
		return r, errs.NotFound("mcp server")
	}
	var denied error
	if manage {
		if denied = a.canManage(r.Scope, r.ProjectID); denied == nil {
			return r, nil
		}
	}
	// 不能维护时按读取的可见范围判断：看不到条目的调用者得到 404 而不是 403，与 GET 一致，不泄露条目是否存在。
	projectModes, err := loadMemberProjectModes(ctx, q, a, "")
	if err != nil {
		return r, err
	}
	if !a.capabilityVisible(mcpEntry(r), r.ID, "", projectModes) {
		return r, errs.NotFound("mcp server")
	}
	return r, denied
}

// GetMcpServer 返回 MCP Server。
func (s *CapabilityService) GetMcpServer(ctx context.Context, id string) (McpView, error) {
	var out McpView
	err := s.withAccess(ctx, func(q *sqlc.Queries, a capAccess) error {
		r, err := loadMcp(ctx, q, a, id, false)
		if err != nil {
			return err
		}
		views, err := mcpViews(ctx, q, a.tenantID, "", []sqlc.McpServer{r})
		if err == nil {
			out = views[0]
		}
		return err
	})
	if err != nil {
		return McpView{}, fmt.Errorf("get mcp server: %w", err)
	}
	out.UncoveredDomains = s.uncovered(ctx, out.ProjectID, mcpTargets(out.McpServer))
	return out, nil
}

// UpdateMcpServer 修改 MCP Server：提供 stdio / remote 时整体替换配置并递增配置版本。
func (s *CapabilityService) UpdateMcpServer(ctx context.Context, id string, in McpInput) (McpView, error) {
	if in.Description != nil && utf8.RuneCountInString(*in.Description) > 500 {
		return McpView{}, invalidArgument("description", errors.New("must be at most 500 characters"))
	}
	var out McpView
	err := s.withChange(ctx, "", func(q *sqlc.Queries, a capAccess) error {
		cur, err := loadMcp(ctx, q, a, id, true)
		if err != nil {
			return err
		}
		if err := statusChange(a, cur.Status, in.Status); err != nil {
			return err
		}
		arg := sqlc.UpdateMcpServerParams{TenantID: a.tenantID, ID: id}
		changed := map[string]any{}
		if in.Description != nil {
			arg.Description, changed["description"] = text(*in.Description), true
		}
		if in.Agents != nil {
			agents, err := normalizeAgents(in.Agents)
			if err != nil {
				return err
			}
			arg.ApplicableAgents, changed["applicable_agents"] = agents, agents
		}
		if in.Status != nil {
			arg.Status, changed["status"] = text(*in.Status), *in.Status
		}
		if in.Stdio != nil || in.Remote != nil {
			cfg := domain.MCPConfig{Stdio: in.Stdio, Remote: in.Remote}
			if err := cfg.Validate(cur.Kind); err != nil {
				return mcpFieldErr(err)
			}
			secretIDs, err := checkMCPSecrets(ctx, q, a.tenantID, cur.Scope, cur.ProjectID, cfg)
			if err != nil {
				return err
			}
			if arg.Config, err = json.Marshal(cfg); err != nil {
				return err
			}
			arg.SecretIds, changed["config"], changed["secret_ids"] = secretIDs, true, secretIDs
		}
		r, err := q.UpdateMcpServer(ctx, arg)
		if err != nil {
			return err
		}
		views, err := mcpViews(ctx, q, a.tenantID, "", []sqlc.McpServer{r})
		if err != nil {
			return err
		}
		out = views[0]
		return s.audit.Record(ctx, q, audit.Entry{Action: "updateMcpServer", ResourceType: "mcp_server", ResourceID: id, Params: changed})
	})
	if err != nil {
		return McpView{}, fmt.Errorf("update mcp server: %w", err)
	}
	out.UncoveredDomains = s.uncovered(ctx, out.ProjectID, mcpTargets(out.McpServer))
	return out, nil
}

// DeleteMcpServer 删除 MCP Server 及其下发方式与实例开关。
func (s *CapabilityService) DeleteMcpServer(ctx context.Context, id string) error {
	err := s.withChange(ctx, "", func(q *sqlc.Queries, a capAccess) error {
		cur, err := loadMcp(ctx, q, a, id, true)
		if err != nil {
			return err
		}
		if err := q.DeleteCapabilityReferences(ctx, sqlc.DeleteCapabilityReferencesParams{TenantID: a.tenantID, CapabilityType: domain.CapabilityMCP, CapabilityID: id}); err != nil {
			return err
		}
		if _, err := q.DeleteMcpServer(ctx, sqlc.DeleteMcpServerParams{TenantID: a.tenantID, ID: id}); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "deleteMcpServer", ResourceType: "mcp_server", ResourceID: id,
			Params: map[string]any{"scope": cur.Scope, "project_id": cur.ProjectID, "name": cur.Name},
		})
	})
	if err != nil {
		return fmt.Errorf("delete mcp server: %w", err)
	}
	return nil
}
