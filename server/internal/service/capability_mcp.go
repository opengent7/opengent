package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func mcpEntry(r sqlc.McpServer) domain.CapabilityEntry {
	return domain.CapabilityEntry{Type: domain.CapabilityMCP, Scope: r.Scope, ProjectID: r.ProjectID, Status: r.Status, Published: true}
}

func mcpViews(ctx context.Context, q *sqlc.Queries, tenantID, projectID string, rows []sqlc.McpServer) ([]McpView, error) {
	modes, err := loadModes(ctx, q, tenantID, projectID)
	if err != nil {
		return nil, err
	}
	return mapRowsErr(rows, func(r sqlc.McpServer) (McpView, error) {
		return newMcpView(r, ownMode(mcpEntry(r), projectID, modes[capKey(domain.CapabilityMCP, r.ID)]))
	})
}

func mcpFieldErr(err error) error {
	if fe, ok := domain.IsMCPFieldError(err); ok {
		return invalidArgument(fe.Field, errors.New(fe.Msg))
	}
	return err
}

func checkMCPSecrets(ctx context.Context, q *sqlc.Queries, tenantID, scope, projectID string, cfg domain.MCPConfig) ([]string, error) {
	secretIDs := cfg.SecretIDs()
	for _, id := range secretIDs {
		if _, err := referencedSecret(ctx, q, tenantID, scope, projectID, id); err != nil {
			return nil, err
		}
	}
	return secretIDs, nil
}

func (s *CapabilityService) ListMcpServers(ctx context.Context, projectID string) ([]McpView, error) {
	return listCapabilities(ctx, s, projectID, "list mcp servers",
		func(q *sqlc.Queries, tid string) ([]sqlc.McpServer, error) { return q.ListMcpServers(ctx, tid) },
		func(a capAccess, r sqlc.McpServer, pm capProjectModes) bool {
			return a.capabilityVisible(mcpEntry(r), r.ID, projectID, pm) && (projectID == "" || r.Scope == "tenant" || r.ProjectID == projectID)
		},
		func(q *sqlc.Queries, tid string, rows []sqlc.McpServer) ([]McpView, error) {
			return mcpViews(ctx, q, tid, projectID, rows)
		},
	)
}

type McpInput struct {
	Scope, ProjectID, Name, Kind, Mode string
	Description                        *string
	Agents                             *[]string
	Status                             *string
	Stdio                              *domain.MCPStdio
	Remote                             *domain.MCPRemote
	ExpectedConfigVersion              *int32
	DeliveryMode                       *string
}

// 仅限 stdio/直连；Gateway 代理型须走 CreateGatewayMcpServer，防旧副本滚动升级期忽略 delivery_mode 误存为直连。
func (s *CapabilityService) CreateMcpServer(ctx context.Context, in McpInput) (McpView, error) {
	if in.Remote != nil && in.Remote.DeliveryMode == domain.MCPDeliveryGateway {
		return McpView{}, invalidArgument("delivery_mode", errors.New("use /api/v1/mcp-proxy/servers to create a gateway-proxied MCP server"))
	}
	if in.DeliveryMode != nil {
		if *in.DeliveryMode == domain.MCPDeliveryGateway {
			return McpView{}, invalidArgument("delivery_mode", errors.New("use /api/v1/mcp-proxy/servers to create a gateway-proxied MCP server"))
		}
		if *in.DeliveryMode != domain.MCPDeliveryDirect {
			return McpView{}, invalidArgument("delivery_mode", errors.New("must be direct"))
		}
		if in.Kind != "remote" {
			return McpView{}, invalidArgument("delivery_mode", errors.New("delivery_mode is only supported for remote MCP servers"))
		}
	}
	return s.createMcpServer(ctx, in, "createMcpServer")
}

// 专用端点确保旧版控制面直接 404，不静默存为直连。
func (s *CapabilityService) CreateGatewayMcpServer(ctx context.Context, in McpInput) (McpView, error) {
	if in.Remote == nil {
		return McpView{}, invalidArgument("remote", errors.New("remote config is required"))
	}
	if in.Remote.DeliveryMode != "" && in.Remote.DeliveryMode != domain.MCPDeliveryGateway {
		return McpView{}, invalidArgument("remote.delivery_mode", errors.New("gateway endpoint requires delivery_mode=gateway"))
	}
	rm := *in.Remote
	rm.DeliveryMode = domain.MCPDeliveryGateway
	in.Kind = "remote"
	in.Stdio = nil
	in.Remote = &rm
	return s.createMcpServer(ctx, in, "createGatewayMcpServer")
}

func (s *CapabilityService) createMcpServer(ctx context.Context, in McpInput, auditAction string) (McpView, error) {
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
		if isMCPGatewayWriteFrozen(err) {
			return errs.New(errs.CodeUnavailable, "gateway-proxied MCP server writes are frozen for rollback")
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
			Action: auditAction, ResourceType: "mcp_server", ResourceID: r.ID,
			Params: map[string]any{"scope": r.Scope, "project_id": r.ProjectID, "name": r.Name, "kind": r.Kind, "secret_ids": secretIDs, "mode": out.Mode},
		})
	})
	if err != nil {
		return McpView{}, fmt.Errorf("create mcp server: %w", err)
	}
	out.UncoveredDomains = s.uncovered(ctx, out.ProjectID, mcpTargets(out.row))
	return out, nil
}

func loadMcp(ctx context.Context, q *sqlc.Queries, a capAccess, id string, manage bool) (sqlc.McpServer, error) {
	return loadScopedCapability(ctx, q, a, "mcp server", manage, func() (sqlc.McpServer, error) {
		if manage {
			return q.GetMcpServerForUpdate(ctx, sqlc.GetMcpServerForUpdateParams{TenantID: a.tenantID, ID: id})
		}
		return q.GetMcpServer(ctx, sqlc.GetMcpServerParams{TenantID: a.tenantID, ID: id})
	}, func(r sqlc.McpServer) (domain.CapabilityEntry, string) { return mcpEntry(r), r.ID })
}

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
	out.UncoveredDomains = s.uncovered(ctx, out.ProjectID, mcpTargets(out.row))
	return out, nil
}

func validateDirectOnlyDeliveryMode(in McpInput) error {
	if in.DeliveryMode != nil {
		switch *in.DeliveryMode {
		case domain.MCPDeliveryDirect:
		case domain.MCPDeliveryGateway:
			return invalidArgument("delivery_mode", errors.New("use /api/v1/mcp-proxy/servers/{mcp_server} to switch to or update a gateway-proxied MCP server"))
		default:
			return invalidArgument("delivery_mode", errors.New("must be direct"))
		}
	}
	if in.Remote != nil && in.Remote.DeliveryMode == domain.MCPDeliveryGateway {
		return invalidArgument("delivery_mode", errors.New("use /api/v1/mcp-proxy/servers/{mcp_server} to switch to or update a gateway-proxied MCP server"))
	}
	return nil
}

func (s *CapabilityService) UpdateMcpServer(ctx context.Context, id string, in McpInput) (McpView, error) {
	if err := validateDirectOnlyDeliveryMode(in); err != nil {
		return McpView{}, err
	}
	return s.updateMcpServer(ctx, id, in, false, "updateMcpServer")
}

// 专用端点带必填乐观锁版本，确保旧版控制面直接 404 而不静默跳过校验。
func (s *CapabilityService) UpdateMcpServerConfig(ctx context.Context, id string, in McpInput) (McpView, error) {
	if in.ExpectedConfigVersion == nil || *in.ExpectedConfigVersion < 1 {
		return McpView{}, invalidArgument("expected_config_version", errors.New("is required and must be at least 1"))
	}
	if err := validateDirectOnlyDeliveryMode(in); err != nil {
		return McpView{}, err
	}
	return s.updateMcpServer(ctx, id, in, false, "updateMcpServerConfig")
}

// 专用端点确保旧版控制面直接 404。
func (s *CapabilityService) UpdateGatewayMcpServer(ctx context.Context, id string, in McpInput) (McpView, error) {
	if in.Remote == nil {
		return McpView{}, invalidArgument("remote", errors.New("remote config is required"))
	}
	if in.Remote.DeliveryMode != "" && in.Remote.DeliveryMode != domain.MCPDeliveryGateway {
		return McpView{}, invalidArgument("remote.delivery_mode", errors.New("gateway endpoint requires delivery_mode=gateway"))
	}
	rm := *in.Remote
	rm.DeliveryMode = domain.MCPDeliveryGateway
	in.Stdio = nil
	in.Remote = &rm
	return s.updateMcpServer(ctx, id, in, true, "updateGatewayMcpServer")
}

func (s *CapabilityService) updateMcpServer(ctx context.Context, id string, in McpInput, requireRemote bool, auditAction string) (McpView, error) {
	if in.Description != nil && utf8.RuneCountInString(*in.Description) > 500 {
		return McpView{}, invalidArgument("description", errors.New("must be at most 500 characters"))
	}
	if in.ExpectedConfigVersion != nil && *in.ExpectedConfigVersion < 1 {
		return McpView{}, invalidArgument("expected_config_version", errors.New("must be at least 1"))
	}
	var out McpView
	err := s.withChange(ctx, "", func(q *sqlc.Queries, a capAccess) error {
		cur, err := loadMcp(ctx, q, a, id, true)
		if err != nil {
			return err
		}
		if in.ExpectedConfigVersion != nil && *in.ExpectedConfigVersion != cur.ConfigVersion {
			return errs.New(errs.CodeConflict, "mcp server configuration was modified concurrently; refresh and retry").
				WithDetails(map[string]any{"expected_config_version": *in.ExpectedConfigVersion, "current_config_version": cur.ConfigVersion})
		}
		if requireRemote && cur.Kind != "remote" {
			return invalidArgument("kind", errors.New("gateway proxy is only supported for remote MCP servers"))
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
		explicitGatewayDowngrade := false
		requestedMode := ""
		if in.DeliveryMode != nil {
			requestedMode = *in.DeliveryMode
		}
		if requestedMode != "" && cur.Kind != "remote" {
			return invalidArgument("delivery_mode", errors.New("delivery_mode is only supported for remote MCP servers"))
		}
		if in.Stdio != nil || in.Remote != nil || requestedMode != "" {
			remoteIn := in.Remote
			if cur.Kind == "remote" && (remoteIn != nil || requestedMode != "") {
				var curCfg domain.MCPConfig
				if err := json.Unmarshal(cur.Config, &curCfg); err != nil {
					return fmt.Errorf("decode existing mcp %s: %w", cur.ID, err)
				}
				if remoteIn == nil && curCfg.Remote != nil {
					rm := *curCfg.Remote
					remoteIn = &rm
				}
				if remoteIn != nil {
					rm := *remoteIn
					if requestedMode != "" {
						rm.DeliveryMode = requestedMode
					}
					switch {
					case rm.DeliveryMode == "" && curCfg.Remote != nil:
						// 保留原有连接方式，避免旧版客户端提交省略 delivery_mode 的完整 remote 对象时把 Gateway 条目静默降级为 direct。
						rm.DeliveryMode = curCfg.Remote.EffectiveDeliveryMode()
					case rm.DeliveryMode == domain.MCPDeliveryDirect && curCfg.Remote.IsGatewayProxied():
						explicitGatewayDowngrade = true
					}
					remoteIn = &rm
				}
			}
			cfg := domain.MCPConfig{Stdio: in.Stdio, Remote: remoteIn}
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
		if explicitGatewayDowngrade {
			// 显式降级为 direct 时在事务内放行数据库触发器（该触发器用于防止旧版副本误覆写 gateway_v1）。
			if err := q.AllowMcpGatewayDowngrade(ctx); err != nil {
				return err
			}
		}
		r, err := q.UpdateMcpServer(ctx, arg)
		if isMCPGatewayWriteFrozen(err) {
			return errs.New(errs.CodeUnavailable, "gateway-proxied MCP server writes are frozen for rollback")
		}
		if err != nil {
			return err
		}
		views, err := mcpViews(ctx, q, a.tenantID, "", []sqlc.McpServer{r})
		if err != nil {
			return err
		}
		out = views[0]
		return s.audit.Record(ctx, q, audit.Entry{Action: auditAction, ResourceType: "mcp_server", ResourceID: id, Params: changed})
	})
	if err != nil {
		return McpView{}, fmt.Errorf("update mcp server: %w", err)
	}
	out.UncoveredDomains = s.uncovered(ctx, out.ProjectID, mcpTargets(out.row))
	return out, nil
}

func (s *CapabilityService) DeleteMcpServer(ctx context.Context, id string) error {
	return deleteCapability(ctx, s, id, domain.CapabilityMCP, "deleteMcpServer", "mcp_server", "delete mcp server",
		func(q *sqlc.Queries, a capAccess) (sqlc.McpServer, error) { return loadMcp(ctx, q, a, id, true) },
		func(q *sqlc.Queries, tid string) error {
			_, err := q.DeleteMcpServer(ctx, sqlc.DeleteMcpServerParams{TenantID: tid, ID: id})
			return err
		},
		func(cur sqlc.McpServer) map[string]any {
			return map[string]any{"scope": cur.Scope, "project_id": cur.ProjectID, "name": cur.Name}
		},
	)
}

func isMCPGatewayWriteFrozen(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23514" && strings.Contains(pgErr.Message, "gateway-proxied mcp_server writes are frozen")
}
