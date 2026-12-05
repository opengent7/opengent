package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pkg/pagination"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// MCPServerTester 经 Gateway mTLS 内部端点测试远程 MCP Server 连通性（*gateway.ConnectionTestClient 满足）。
type MCPServerTester interface {
	TestMCPServer(ctx context.Context, tenantID, mcpServerID string) (gateway.MCPProbeResult, error)
}

// SetMCPTester 注入远程 MCP 连通性测试客户端（应用组装时调用）。
func (s *CapabilityService) SetMCPTester(t MCPServerTester) { s.mcpTester = t }

// MCPProxyRequestQuery 是查询远程 MCP Gateway 代理元数据审计记录的筛选与分页参数。
type MCPProxyRequestQuery struct {
	MCPServerID string
	ProjectID   string
	Status      string
	PageSize    int
	PageToken   string
}

// MCPProxyRequestView 是一条远程 MCP Gateway 代理请求的元数据审计视图。
type MCPProxyRequestView struct {
	ID            string
	ProjectID     string
	UserID        string
	InstanceID    string
	MCPServerID   string
	MCPServerName string
	Transport     string
	Method        string
	Status        string
	ErrorClass    string
	StatusCode    int32
	LatencyMS     int64
	BytesIn       int64
	BytesOut      int64
	OccurredAt    time.Time
}

// MCPProxyRequestPage 是远程 MCP 代理请求审计记录的分页结果。
type MCPProxyRequestPage struct {
	Items         []MCPProxyRequestView
	NextPageToken string
}

// TestMcpServer 经 Gateway mTLS 内部端点测试远程 MCP Server 的连通性（D-126）：
// 能维护该条目的人可以调用，仅支持 kind=remote；写审计 testMcpServer。
func (s *CapabilityService) TestMcpServer(ctx context.Context, id string) (gateway.MCPProbeResult, error) {
	var tenantID string
	if err := s.withAccess(ctx, func(q *sqlc.Queries, a capAccess) error {
		r, err := loadMcp(ctx, q, a, id, true)
		if err != nil {
			return err
		}
		if r.Kind != "remote" {
			return invalidArgument("kind", errors.New("only remote MCP servers can be tested"))
		}
		tenantID = a.tenantID
		return nil
	}); err != nil {
		return gateway.MCPProbeResult{}, fmt.Errorf("test mcp server: %w", err)
	}
	if s.mcpTester == nil {
		return gateway.MCPProbeResult{}, errs.New(errs.CodeUnavailable, "MCP server tests run on the Gateway, which is not configured for this deployment")
	}
	res, err := s.mcpTester.TestMCPServer(ctx, tenantID, id)
	switch {
	case errors.Is(err, gateway.ErrMCPServerNotFound):
		return gateway.MCPProbeResult{}, errs.NotFound("mcp server")
	case err != nil:
		return gateway.MCPProbeResult{}, errs.Wrap(errs.CodeUnavailable, "the Gateway is not reachable for MCP server tests", err)
	}
	params := map[string]any{
		"ok":         res.OK,
		"transport":  res.Transport,
		"latency_ms": res.LatencyMS,
	}
	if res.StatusCode > 0 {
		params["status_code"] = res.StatusCode
	}
	if res.ErrorClass != "" {
		params["error_class"] = res.ErrorClass
	}
	if err := s.withAccess(ctx, func(q *sqlc.Queries, _ capAccess) error {
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "testMcpServer", ResourceType: "mcp_server", ResourceID: id, Params: params,
		})
	}); err != nil {
		return gateway.MCPProbeResult{}, fmt.Errorf("record mcp server test audit: %w", err)
	}
	return res, nil
}

// ListMcpServerRequests 返回单个 MCP Server 的 Gateway 代理请求元数据审计列表（D-126）：
// 租户管理员与审计员可查看本租户任意 MCP Server 的代理审计；项目管理员可查看所属项目的项目自用 MCP 代理审计。
func (s *CapabilityService) ListMcpServerRequests(ctx context.Context, mcpID string, query MCPProxyRequestQuery) (MCPProxyRequestPage, error) {
	var out MCPProxyRequestPage
	err := s.withAccess(ctx, func(q *sqlc.Queries, a capAccess) error {
		var (
			r             sqlc.McpServer
			projectFilter string
			err           error
		)
		if authz.CanTenant(a.p, authz.AuditRead) == nil || authz.CanTenant(a.p, authz.CapabilityManage) == nil {
			r, err = q.GetMcpServer(ctx, sqlc.GetMcpServerParams{TenantID: a.tenantID, ID: mcpID})
			if errors.Is(err, pgx.ErrNoRows) {
				return errs.NotFound("mcp server")
			}
			if err != nil {
				return err
			}
		} else {
			r, err = loadMcp(ctx, q, a, mcpID, false)
			if err != nil {
				return err
			}
			if r.Scope != "project" || a.roles[r.ProjectID] != authz.ProjectAdmin {
				return errs.New(errs.CodePermissionDenied, "permission denied").WithDetails(map[string]any{"action": "mcp_proxy.read_requests"})
			}
			// 项目管理员只能查看所属项目实例产生的请求，禁止看到其他项目发来的拒绝记录（防止泄露其他项目的实例/用户 ID）。
			projectFilter = r.ProjectID
		}
		out, err = queryMcpProxyRequests(ctx, q, a.tenantID, r.ID, projectFilter, query)
		if err != nil {
			return err
		}
		if a.actorRole == "super_admin" {
			return s.audit.Record(ctx, q, audit.Entry{
				Action: "listMcpServerRequests", ResourceType: "mcp_server", ResourceID: r.ID,
				Params: mcpProxyQueryAuditParams(query, projectFilter),
			})
		}
		return nil
	})
	if err != nil {
		return MCPProxyRequestPage{}, fmt.Errorf("list mcp server requests: %w", err)
	}
	return out, nil
}

// ListMcpProxyRequests 返回租户范围的远程 MCP Gateway 代理请求元数据审计列表（租户管理员与审计员，D-126）。
func (s *CapabilityService) ListMcpProxyRequests(ctx context.Context, query MCPProxyRequestQuery) (MCPProxyRequestPage, error) {
	var out MCPProxyRequestPage
	err := s.withAccess(ctx, func(q *sqlc.Queries, a capAccess) error {
		if authz.CanTenant(a.p, authz.AuditRead) != nil && authz.CanTenant(a.p, authz.CapabilityManage) != nil {
			return errs.New(errs.CodePermissionDenied, "permission denied").WithDetails(map[string]any{"action": "mcp_proxy.read_requests"})
		}
		var err error
		out, err = queryMcpProxyRequests(ctx, q, a.tenantID, query.MCPServerID, query.ProjectID, query)
		if err != nil {
			return err
		}
		if a.actorRole == "super_admin" {
			return s.audit.Record(ctx, q, audit.Entry{
				Action: "listMcpProxyRequests", ResourceType: "tenant", ResourceID: a.tenantID,
				Params: mcpProxyQueryAuditParams(query, query.ProjectID),
			})
		}
		return nil
	})
	if err != nil {
		return MCPProxyRequestPage{}, fmt.Errorf("list mcp proxy requests: %w", err)
	}
	return out, nil
}

func mcpProxyQueryAuditParams(query MCPProxyRequestQuery, projectID string) map[string]any {
	params := map[string]any{}
	if query.MCPServerID != "" {
		// 仅记录通过类型化 ULID 校验的资源 ID；避免把搜索框中任意文本、URL 或误粘贴的令牌写入只追加审计日志（D-126）。
		if ids.Valid(ids.MCPServer, query.MCPServerID) {
			params["mcp_server_id"] = query.MCPServerID
		} else {
			params["mcp_server_id_filtered"] = true
		}
	}
	if projectID != "" {
		if ids.Valid(ids.Project, projectID) {
			params["project_id"] = projectID
		} else {
			params["project_id_filtered"] = true
		}
	}
	if query.Status != "" {
		params["status"] = query.Status
	}
	if query.PageSize > 0 {
		params["page_size"] = query.PageSize
	}
	if query.PageToken != "" {
		params["has_page_token"] = true
	}
	return params
}

func queryMcpProxyRequests(ctx context.Context, q *sqlc.Queries, tenantID, mcpServerID, projectID string, query MCPProxyRequestQuery) (MCPProxyRequestPage, error) {
	if query.Status != "" && !domain.ValidMCPProxyStatus(query.Status) {
		return MCPProxyRequestPage{}, invalidArgument("status", errors.New("must be ok, denied, upstream_error, failed or aborted"))
	}
	limit := pagination.PageSize(query.PageSize)
	arg := sqlc.ListMcpProxyRequestsParams{
		TenantID:  tenantID,
		PageLimit: int32(limit + 1), //nolint:gosec // PageSize 上限 200
	}
	if mcpServerID != "" {
		arg.McpServerID = text(mcpServerID)
	}
	if projectID != "" {
		arg.ProjectID = text(projectID)
	}
	if query.Status != "" {
		arg.Status = text(query.Status)
	}
	if query.PageToken != "" {
		cur, err := pagination.Decode(query.PageToken)
		if err != nil {
			return MCPProxyRequestPage{}, invalidArgument("page_token", err)
		}
		t, err := time.Parse(time.RFC3339Nano, cur.CreatedAt)
		if err != nil {
			return MCPProxyRequestPage{}, invalidArgument("page_token", errors.New("invalid cursor timestamp"))
		}
		arg.BeforeOccurredAt = ts(t)
		arg.BeforeID = text(cur.ID)
	}
	rows, err := q.ListMcpProxyRequests(ctx, arg)
	if err != nil {
		return MCPProxyRequestPage{}, err
	}
	page := MCPProxyRequestPage{Items: make([]MCPProxyRequestView, 0, min(len(rows), limit))}
	hasMore := len(rows) > limit
	if hasMore {
		rows = rows[:limit]
	}
	for _, r := range rows {
		page.Items = append(page.Items, MCPProxyRequestView{
			ID:            r.ID,
			ProjectID:     r.ProjectID,
			UserID:        r.UserID,
			InstanceID:    r.InstanceID,
			MCPServerID:   r.McpServerID,
			MCPServerName: r.McpServerName,
			Transport:     r.Transport,
			Method:        r.Method,
			Status:        r.Status,
			ErrorClass:    r.ErrorClass,
			StatusCode:    r.StatusCode,
			LatencyMS:     r.LatencyMs,
			BytesIn:       r.BytesIn,
			BytesOut:      r.BytesOut,
			OccurredAt:    r.OccurredAt.Time.UTC(),
		})
	}
	if hasMore {
		last := page.Items[len(page.Items)-1]
		page.NextPageToken = pagination.Encode(pagination.Cursor{
			CreatedAt: last.OccurredAt.Format(time.RFC3339Nano),
			ID:        last.ID,
		})
	}
	return page, nil
}
