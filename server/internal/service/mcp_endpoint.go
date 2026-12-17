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

const (
	envMCPEndpoint  = "T3CODE_MCP_ENDPOINT"
	MCPPath         = "/mcp"
	MCPExchangePath = "/api/opengent/mcp-client-session"
	mcpLabelMax     = 64
)

// 取值须与 T3 的 AuthMcpClientAccess 保持一致。
var mcpAccessValues = []string{"read-only", "approval-required", "auto-accept-edits", "auto", "full-access"}

type MCPConnectionInput struct {
	Access string
	Label  string
}

// 断言仅在响应中返回，严禁写入日志与审计。
type MCPConnection struct {
	MCPURL      string
	ExchangeURL string
	Assertion   string
	ExpiresAt   time.Time
	Access      string
	Label       string
}

type MCPEndpointService struct {
	store     Store
	signer    *auth.AssertionSigner
	audit     *audit.Recorder
	instances *InstanceService
}

// 启动配置先于 InstanceService 组装，须经 SetInstances 延后注入。
func NewMCPEndpointService(s Store, signer *auth.AssertionSigner, rec *audit.Recorder) *MCPEndpointService {
	return &MCPEndpointService{store: s, signer: signer, audit: rec}
}

func (s *MCPEndpointService) SetInstances(i *InstanceService) { s.instances = i }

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

func (s *MCPEndpointService) CreateConnection(ctx context.Context, instanceID string, in MCPConnectionInput) (*MCPConnection, error) {
	if err := requireHumanSession(ctx); err != nil {
		return nil, err
	}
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
