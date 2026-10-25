package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// MCP 端点（M6 M，D-073）：租户策略开启、Runtime 声明 mcp_assertion 时，实例启动时注入 envMCPEndpoint，T3 注册 /mcp
// 与断言兑换端点；所有者经 :mcp-connection 拿到 MCP 连接断言，在 Gateway 后兑换为 T3 的 mcp-client 会话。
const (
	envMCPEndpoint = "T3CODE_MCP_ENDPOINT"
	// MCPPath 是 T3 的 MCP 端点。
	MCPPath = "/mcp"
	// MCPExchangePath 是 T3 平台模式下兑换 MCP 连接断言的端点。
	MCPExchangePath = "/api/opengent/mcp-client-session"
	// mcpLabelMax 是会话显示名的最大长度（字符）。
	mcpLabelMax = 64
)

// mcpAccessValues 是 MCP 客户端会话的权限，取值与 T3 的 AuthMcpClientAccess 一致。
var mcpAccessValues = []string{"read-only", "approval-required", "auto-accept-edits", "auto", "full-access"}

// MCPConnectionInput 是 :mcp-connection 的参数。
type MCPConnectionInput struct {
	Access string
	Label  string
}

// MCPConnection 是 :mcp-connection 的结果：断言只在响应中出现，不写日志与审计。
type MCPConnection struct {
	MCPURL      string
	ExchangeURL string
	Assertion   string
	ExpiresAt   time.Time
	Access      string
	Label       string
}

// MCPEndpointService 管理实例的 MCP 端点。
type MCPEndpointService struct {
	store     Store
	signer    *auth.AssertionSigner
	audit     *audit.Recorder
	instances *InstanceService
}

// NewMCPEndpointService 创建 MCPEndpointService。signer 为 nil 时 MCP 端点不可用。实例启动配置先于 InstanceService
// 组装，所以 InstanceService（用于实例地址）由 SetInstances 稍后注入。
func NewMCPEndpointService(s Store, signer *auth.AssertionSigner, rec *audit.Recorder) *MCPEndpointService {
	return &MCPEndpointService{store: s, signer: signer, audit: rec}
}

// SetInstances 注入 InstanceService（实例地址）。
func (s *MCPEndpointService) SetInstances(i *InstanceService) { s.instances = i }

// tenantAllowsMCP 读取租户安全策略中的 allow_mcp_endpoint。
func tenantAllowsMCP(ctx context.Context, q *sqlc.Queries, tenantID string) (bool, error) {
	raw, err := q.GetTenantSecurityPolicy(ctx, tenantID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	p, err := domain.ParseSecurityPolicy(raw)
	if err != nil {
		return false, err
	}
	return p.AllowMCPEndpoint, nil
}

// runtimeSupportsMCP 判断实例当前的 Runtime 版本是否声明了 mcp_assertion。
func runtimeSupportsMCP(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance) (bool, error) {
	if inst.RuntimeVersionID == "" {
		return false, nil
	}
	features, err := q.GetRuntimeVersionFeatures(ctx, inst.RuntimeVersionID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return slices.Contains(features, domain.RuntimeFeatureMCPAssertion) &&
		slices.Contains(features, domain.RuntimeFeatureTrustedIssuer), nil
}

// Env 返回实例启动时注入 T3 的 MCP 端点开关：租户策略开启且 Runtime 支持断言兑换时才注册 /mcp。
func (s *MCPEndpointService) Env(ctx context.Context, inst sqlc.AgentInstance) (map[string]string, error) {
	if s.signer == nil {
		return nil, nil
	}
	var on bool
	err := s.store.WithScope(ctx, store.Scope{TenantID: inst.TenantID}, func(q *sqlc.Queries) error {
		allowed, err := tenantAllowsMCP(ctx, q, inst.TenantID)
		if err != nil || !allowed {
			return err
		}
		on, err = runtimeSupportsMCP(ctx, q, inst)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("mcp endpoint env of %s: %w", inst.ID, err)
	}
	if !on {
		return nil, nil
	}
	return map[string]string{envMCPEndpoint: "1"}, nil
}

// TenantAllowsMCP 报告租户是否开启了 MCP 端点（Gateway 调用，在指定租户作用域内查询）。
func (s *MCPEndpointService) TenantAllowsMCP(ctx context.Context, tenantID string) (bool, error) {
	var on bool
	err := s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		var err error
		on, err = tenantAllowsMCP(ctx, q, tenantID)
		return err
	})
	if err != nil {
		return false, fmt.Errorf("mcp endpoint policy of %s: %w", tenantID, err)
	}
	return on, nil
}

// CreateConnection 为实例所有者签发 MCP 连接断言（2 分钟，一次性），并返回 MCP 地址与兑换地址。
func (s *MCPEndpointService) CreateConnection(ctx context.Context, instanceID string, in MCPConnectionInput) (*MCPConnection, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	if in.Access == "" {
		in.Access = "approval-required"
	}
	if !slices.Contains(mcpAccessValues, in.Access) {
		return nil, invalidArgument("access", fmt.Errorf("access must be one of %s", strings.Join(mcpAccessValues, ", ")))
	}
	in.Label = strings.TrimSpace(in.Label)
	if in.Label == "" {
		in.Label = "OpenGent MCP"
	}
	if utf8.RuneCountInString(in.Label) > mcpLabelMax || strings.ContainsAny(in.Label, "\r\n") {
		return nil, invalidArgument("label", fmt.Errorf("label must be at most %d characters on one line", mcpLabelMax))
	}
	if s.signer == nil {
		return nil, errs.New(errs.CodeUnavailable, "the MCP endpoint is not configured")
	}
	var inst sqlc.AgentInstance
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		if inst, err = ownedInstance(ctx, q, sc.TenantID, instanceID, p); err != nil {
			return err
		}
		allowed, err := tenantAllowsMCP(ctx, q, sc.TenantID)
		if err != nil {
			return err
		}
		if !allowed {
			return errs.New(errs.CodePermissionDenied, "the tenant does not allow MCP endpoints").
				WithDetails(map[string]any{"reason": "mcp_endpoint_disabled"})
		}
		ok, err := runtimeSupportsMCP(ctx, q, inst)
		if err != nil {
			return err
		}
		if !ok {
			return errs.New(errs.CodeInvalidState, "the instance runtime does not support MCP connections").
				WithDetails(map[string]any{"reason": "runtime_unsupported", "instance_id": inst.ID})
		}
		return connectStateErr(inst)
	})
	if err != nil {
		return nil, fmt.Errorf("mcp connection %s: %w", instanceID, err)
	}
	a, err := s.signer.SignMCP(inst.ID, "opengent:"+inst.OwnerID, in.Access, in.Label)
	if err != nil {
		return nil, fmt.Errorf("sign mcp assertion for %s: %w", inst.ID, err)
	}
	if err := s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "createMcpConnection", ResourceType: "instance", ResourceID: inst.ID,
			Params: map[string]any{"assertion_id": a.ID, "access": in.Access, "label": in.Label},
		})
	}); err != nil {
		return nil, fmt.Errorf("audit mcp connection %s: %w", instanceID, err)
	}
	env := s.instances.environmentURL(inst.ID)
	return &MCPConnection{
		MCPURL: env + MCPPath, ExchangeURL: env + MCPExchangePath, Assertion: a.Token,
		ExpiresAt: a.ExpiresAt.UTC(), Access: in.Access, Label: in.Label,
	}, nil
}
