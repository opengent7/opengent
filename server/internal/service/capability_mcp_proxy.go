package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pkg/pagination"
	"github.com/opengent7/opengent/server/internal/ratelimit"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type MCPServerTester interface {
	TestMCPServer(ctx context.Context, tenantID, mcpServerID string) (gateway.MCPProbeResult, error)
}

func (s *CapabilityService) SetMCPTester(t MCPServerTester) { s.mcpTester = t }

type MCPProxyRequestQuery struct {
	MCPServerID string
	ProjectID   string
	Status      string
	PageSize    int
	PageToken   string
}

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

type MCPProxyRequestPage = Page[MCPProxyRequestView]

func (s *CapabilityService) allowMCPTest(ctx context.Context, tenantID string) error {
	if s.mcpTestLimiter == nil {
		s.mcpTestLimitOnce.Do(func() {
			s.mcpTestLimiter = memoryProbeLimiter{mem: ratelimit.NewMemory(probeRateLimitPerMinute, time.Minute, clock.Real{})}
		})
	}
	ok, retry, err := s.mcpTestLimiter.AllowN(ctx, tenantID, 1)
	if err != nil {
		return fmt.Errorf("mcp server test rate limit: %w", err)
	}
	if !ok {
		return errs.New(errs.CodeRateLimited, "too many MCP server test requests; please retry shortly").
			WithDetails(map[string]any{"retry_after_seconds": int(retry.Seconds()) + 1})
	}
	return nil
}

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
		if r.Status != domain.CapabilityActive {
			return errs.New(errs.CodeInvalidState, "disabled or blocked MCP servers cannot be tested").
				WithDetails(map[string]any{"status": r.Status})
		}
		tenantID = a.tenantID
		return nil
	}); err != nil {
		return gateway.MCPProbeResult{}, fmt.Errorf("test mcp server: %w", err)
	}
	if s.mcpTester == nil {
		return gateway.MCPProbeResult{}, errs.New(errs.CodeUnavailable, "MCP server tests run on the Gateway, which is not configured for this deployment")
	}
	if err := s.allowMCPTest(ctx, tenantID); err != nil {
		return gateway.MCPProbeResult{}, err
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
			if err != nil {
				return notFoundOr(err, "mcp server")
			}
		} else {
			r, err = loadMcp(ctx, q, a, mcpID, false)
			if err != nil {
				return err
			}
			if r.Scope != "project" || a.roles[r.ProjectID] != authz.ProjectAdmin {
				return errs.New(errs.CodePermissionDenied, "permission denied").WithDetails(map[string]any{"action": "mcp_proxy.read_requests"})
			}
			// 项目管理员仅看本项目实例请求，防泄露其他项目的实例/用户 ID。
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
		// 仅记录通过 ULID 校验的资源 ID，避免把搜索框任意文本或误粘贴令牌写入只追加审计日志。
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
		TenantID: tenantID, McpServerID: optText(mcpServerID), ProjectID: optText(projectID), Status: optText(query.Status),
		PageLimit: pageLimit(limit),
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
		arg.BeforeOccurredAt, arg.BeforeID = ts(t), text(cur.ID)
	}
	rows, err := q.ListMcpProxyRequests(ctx, arg)
	if err != nil {
		return MCPProxyRequestPage{}, err
	}
	return buildPage(rows, limit,
		func(r sqlc.McpProxyRequest) (time.Time, string) { return r.OccurredAt.Time, r.ID },
		func(r sqlc.McpProxyRequest) MCPProxyRequestView {
			return MCPProxyRequestView{
				ID: r.ID, ProjectID: r.ProjectID, UserID: r.UserID, InstanceID: r.InstanceID,
				MCPServerID: r.McpServerID, MCPServerName: r.McpServerName, Transport: r.Transport, Method: r.Method,
				Status: r.Status, ErrorClass: r.ErrorClass, StatusCode: r.StatusCode, LatencyMS: r.LatencyMs,
				BytesIn: r.BytesIn, BytesOut: r.BytesOut, OccurredAt: r.OccurredAt.Time.UTC(),
			}
		},
	), nil
}
