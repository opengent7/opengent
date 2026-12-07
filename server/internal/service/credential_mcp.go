package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// MCPProxyRequestRetention 是远程 MCP Gateway 代理元数据审计记录的保留期（与出站拦截与模型账本一致）。
const MCPProxyRequestRetention = 30 * 24 * time.Hour

var (
	_ gateway.MCPProxyResolver       = (*CredentialService)(nil)
	_ gateway.MCPMethodProxyResolver = (*CredentialService)(nil)
	_ gateway.MCPAttributionResolver = (*CredentialService)(nil)
	_ gateway.MCPProxyUsageSink      = (*CredentialService)(nil)
	_ gateway.MCPProbeResolver       = (*CredentialService)(nil)
)

// ResolveMCP 按实例证书与远程 MCP Server ID 逐次鉴权并在 Gateway 内存中解密凭据（D-126）：
// 校验实例当前证书、运行态与成员资格（resolveCaller），校验 MCP Server 存在、为 gateway 代理型远程条目、状态 active 且对该实例生效，
// 并逐一校验和解密配置引用的密钥（任一密钥缺失或项目范围已收窄时 fail closed 返回 ErrCredentialDenied）。
func (s *CredentialService) ResolveMCP(ctx context.Context, instanceID, certSerial, mcpID string) (gateway.MCPUpstream, error) {
	return s.resolveMCP(ctx, instanceID, certSerial, mcpID, "", false, false)
}

// ResolveMCPForMethod 在解密任何密钥前按传输方式校验 HTTP 方法；不允许的方法直接返回 MCPMethodNotAllowedError 且零解密（D-126）。
func (s *CredentialService) ResolveMCPForMethod(ctx context.Context, instanceID, certSerial, mcpID, method string, isSSEEndpoint bool) (gateway.MCPUpstream, error) {
	return s.resolveMCP(ctx, instanceID, certSerial, mcpID, method, isSSEEndpoint, true)
}

func (s *CredentialService) resolveMCP(ctx context.Context, instanceID, certSerial, mcpID, method string, isSSEEndpoint, checkMethod bool) (gateway.MCPUpstream, error) {
	if !ids.Valid(ids.MCPServer, mcpID) {
		return gateway.MCPUpstream{}, gateway.ErrCredentialDenied
	}
	meta, inst, err := s.resolveCaller(ctx, instanceID, certSerial)
	up := gateway.MCPUpstream{
		TenantID:    meta.TenantID,
		ProjectID:   meta.ProjectID,
		UserID:      meta.UserID,
		MCPServerID: mcpID,
	}
	if err != nil {
		return up, err
	}
	err = s.store.WithScope(ctx, store.Scope{TenantID: inst.TenantID}, func(q *sqlc.Queries) error {
		r, err := q.GetMcpServer(ctx, sqlc.GetMcpServerParams{TenantID: inst.TenantID, ID: mcpID})
		if errors.Is(err, pgx.ErrNoRows) {
			return gateway.ErrCredentialDenied
		}
		if err != nil {
			return fmt.Errorf("load mcp server %s: %w", mcpID, err)
		}
		up.MCPServerID = r.ID
		up.MCPServerName = r.Name
		up.ConfigVersion = r.ConfigVersion
		var cfg domain.MCPConfig
		if err := json.Unmarshal(r.Config, &cfg); err != nil {
			return fmt.Errorf("decode mcp server %s: %w", r.ID, err)
		}
		if r.Kind != "remote" || cfg.Remote == nil {
			return gateway.ErrCredentialDenied
		}
		up.Transport = cfg.Remote.Transport
		if !cfg.Remote.IsGatewayProxied() || r.Status != domain.CapabilityActive {
			return gateway.ErrCredentialDenied
		}
		modes, err := loadModes(ctx, q, inst.TenantID, inst.ProjectID)
		if err != nil {
			return err
		}
		overrides, err := q.ListInstanceCapabilityOverrides(ctx, sqlc.ListInstanceCapabilityOverridesParams{
			TenantID: inst.TenantID, InstanceID: inst.ID,
		})
		if err != nil {
			return err
		}
		var memberSetting *bool
		for _, o := range overrides {
			if o.CapabilityType == domain.CapabilityMCP && o.CapabilityID == r.ID {
				v := o.Enabled
				memberSetting = &v
				break
			}
		}
		entry := mcpEntry(r)
		m := modes[capKey(domain.CapabilityMCP, r.ID)]
		if !domain.InstanceVisible(entry, inst.ProjectID, m) || !domain.InstanceEnabled(entry, inst.ProjectID, m, memberSetting) {
			return gateway.ErrCredentialDenied
		}
		if checkMethod {
			if allowed, allowHdr := domain.MCPProxyMethodAllowed(cfg.Remote.Transport, isSSEEndpoint, method); !allowed {
				return &gateway.MCPMethodNotAllowedError{Allow: allowHdr}
			}
		}
		base, err := parseRemoteMCPURL(cfg.Remote.URL)
		if err != nil {
			return gateway.ErrCredentialDenied
		}
		headers, err := s.resolveMCPHeadersForProject(ctx, q, inst.TenantID, inst.ProjectID, cfg.Remote.Headers)
		if err != nil {
			return err
		}
		up.BaseURL = base
		up.Headers = headers
		return nil
	})
	if err != nil {
		return up, err
	}
	return up, nil
}

// ResolveMCPAttribution 仅解析本地限流等提前拒绝路径所需的归属与 MCP 元数据，不解密任何密钥，不访问上游（D-126）。
func (s *CredentialService) ResolveMCPAttribution(ctx context.Context, instanceID, certSerial, mcpID string) (gateway.MCPUpstream, error) {
	if !ids.Valid(ids.MCPServer, mcpID) {
		return gateway.MCPUpstream{}, gateway.ErrCredentialDenied
	}
	meta, inst, err := s.resolveCaller(ctx, instanceID, certSerial)
	up := gateway.MCPUpstream{
		TenantID:    meta.TenantID,
		ProjectID:   meta.ProjectID,
		UserID:      meta.UserID,
		MCPServerID: mcpID,
	}
	if err != nil {
		return up, err
	}
	metaErr := s.store.WithScope(ctx, store.Scope{TenantID: inst.TenantID}, func(q *sqlc.Queries) error {
		r, gerr := q.GetMcpServer(ctx, sqlc.GetMcpServerParams{TenantID: inst.TenantID, ID: mcpID})
		if errors.Is(gerr, pgx.ErrNoRows) {
			return nil
		}
		if gerr != nil {
			return fmt.Errorf("load mcp server metadata %s: %w", mcpID, gerr)
		}
		up.MCPServerName = r.Name
		up.ConfigVersion = r.ConfigVersion
		var cfg domain.MCPConfig
		if uerr := json.Unmarshal(r.Config, &cfg); uerr != nil {
			return fmt.Errorf("decode mcp server metadata %s: %w", r.ID, uerr)
		}
		if cfg.Remote != nil {
			up.Transport = cfg.Remote.Transport
			// 仅在确认实例对该远程 Gateway MCP 具备完整访问权限后才置 Authorized=true，
			// 防止 405 Allow 响应头向同租户其他项目实例披露不可见 SSE 条目的存在与传输方式（D-126）；不解密任何密钥。
			if r.Kind == "remote" && cfg.Remote.IsGatewayProxied() && r.Status == domain.CapabilityActive {
				modes, merr := loadModes(ctx, q, inst.TenantID, inst.ProjectID)
				if merr != nil {
					return merr
				}
				overrides, oerr := q.ListInstanceCapabilityOverrides(ctx, sqlc.ListInstanceCapabilityOverridesParams{
					TenantID: inst.TenantID, InstanceID: inst.ID,
				})
				if oerr != nil {
					return oerr
				}
				var memberSetting *bool
				for _, o := range overrides {
					if o.CapabilityType == domain.CapabilityMCP && o.CapabilityID == r.ID {
						v := o.Enabled
						memberSetting = &v
						break
					}
				}
				entry := mcpEntry(r)
				m := modes[capKey(domain.CapabilityMCP, r.ID)]
				up.Authorized = domain.InstanceVisible(entry, inst.ProjectID, m) && domain.InstanceEnabled(entry, inst.ProjectID, m, memberSetting)
			}
		}
		return nil
	})
	return up, metaErr
}

// MCPServerProbe 为控制面发起的连通性探测加载远程 MCP Server 配置并解密凭据（D-126）。
func (s *CredentialService) MCPServerProbe(ctx context.Context, tenantID, mcpID string) (gateway.MCPUpstream, error) {
	var up gateway.MCPUpstream
	err := s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		r, err := q.GetMcpServer(ctx, sqlc.GetMcpServerParams{TenantID: tenantID, ID: mcpID})
		if errors.Is(err, pgx.ErrNoRows) {
			return gateway.ErrMCPServerNotFound
		}
		if err != nil {
			return fmt.Errorf("load mcp server %s: %w", mcpID, err)
		}
		var cfg domain.MCPConfig
		if err := json.Unmarshal(r.Config, &cfg); err != nil {
			return fmt.Errorf("decode mcp server %s: %w", r.ID, err)
		}
		if r.Kind != "remote" || cfg.Remote == nil {
			return gateway.ErrMCPServerNotFound
		}
		up = gateway.MCPUpstream{
			TenantID:      r.TenantID,
			ProjectID:     r.ProjectID,
			MCPServerID:   r.ID,
			MCPServerName: r.Name,
			Transport:     cfg.Remote.Transport,
		}
		base, err := parseRemoteMCPURL(cfg.Remote.URL)
		if err != nil {
			return nil // BaseURL 保持 nil，Gateway 探测侧返回 forbidden_address
		}
		headers, err := s.resolveMCPHeadersForScope(ctx, q, r.TenantID, r.Scope, r.ProjectID, cfg.Remote.Headers)
		if err != nil {
			return err
		}
		up.BaseURL = base
		up.Headers = headers
		return nil
	})
	return up, err
}

// RecordMCPProxyRequest 持久化一条远程 MCP Gateway 代理元数据审计记录（D-126）。
func (s *CredentialService) RecordMCPProxyRequest(ctx context.Context, ev gateway.MCPProxyEvent) error {
	return s.store.WithScope(ctx, store.Scope{TenantID: ev.TenantID}, func(q *sqlc.Queries) error {
		return q.InsertMcpProxyRequest(ctx, sqlc.InsertMcpProxyRequestParams{
			ID:            ev.ID,
			TenantID:      ev.TenantID,
			ProjectID:     ev.ProjectID,
			UserID:        ev.UserID,
			InstanceID:    ev.InstanceID,
			McpServerID:   ev.MCPServerID,
			McpServerName: ev.MCPServerName,
			Transport:     ev.Transport,
			Method:        ev.Method,
			Status:        ev.Status,
			ErrorClass:    ev.ErrorClass,
			StatusCode:    ev.StatusCode,
			LatencyMs:     ev.LatencyMS,
			BytesIn:       ev.BytesIn,
			BytesOut:      ev.BytesOut,
			OccurredAt:    ts(ev.OccurredAt),
		})
	})
}

// PruneMCPProxyRequests 定期清理超出保留期的远程 MCP Gateway 代理元数据审计记录。
func PruneMCPProxyRequests(ctx context.Context, s Store, now time.Time) (int64, error) {
	var n int64
	err := s.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		var err error
		n, err = q.PruneMcpProxyRequests(ctx, ts(now.Add(-MCPProxyRequestRetention)))
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("prune mcp proxy requests: %w", err)
	}
	return n, nil
}

func parseRemoteMCPURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return nil, errors.New("invalid remote mcp URL")
	}
	return u, nil
}

func (s *CredentialService) resolveMCPHeadersForProject(ctx context.Context, q *sqlc.Queries, tenantID, projectID string, vals []domain.MCPValue) ([]gateway.MCPHeader, error) {
	out := make([]gateway.MCPHeader, 0, len(vals))
	for _, v := range vals {
		if v.SecretID == "" {
			out = append(out, gateway.MCPHeader{Name: v.Name, Value: v.Value})
			continue
		}
		sec, err := q.GetSecret(ctx, sqlc.GetSecretParams{TenantID: tenantID, ID: v.SecretID})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, gateway.ErrCredentialDenied
		}
		if err != nil {
			return nil, fmt.Errorf("load mcp secret %s: %w", v.SecretID, err)
		}
		usable := sec.Type != domain.SecretTypeAPIKey &&
			(sec.Scope == domain.SecretScopeTenant && domain.ProjectAllowed(sec.AllowedProjectIds, projectID) ||
				sec.Scope == domain.SecretScopeProject && sec.ProjectID == projectID)
		if !usable {
			return nil, gateway.ErrCredentialDenied
		}
		plain, err := s.box.Open(sec.ValueEnc, secretPurpose(sec.TenantID, sec.ID))
		if err != nil {
			return nil, fmt.Errorf("decrypt mcp secret %s: %w", sec.ID, err)
		}
		out = append(out, gateway.MCPHeader{Name: v.Name, Value: v.Prefix + string(plain)})
	}
	return out, nil
}

func (s *CredentialService) resolveMCPHeadersForScope(ctx context.Context, q *sqlc.Queries, tenantID, scope, projectID string, vals []domain.MCPValue) ([]gateway.MCPHeader, error) {
	out := make([]gateway.MCPHeader, 0, len(vals))
	for _, v := range vals {
		if v.SecretID == "" {
			out = append(out, gateway.MCPHeader{Name: v.Name, Value: v.Value})
			continue
		}
		sec, err := referencedSecret(ctx, q, tenantID, scope, projectID, v.SecretID)
		if err != nil {
			var apiErr *errs.Error
			if errors.As(err, &apiErr) && apiErr.Code == errs.CodeInvalidArgument {
				return nil, gateway.ErrMCPMissingSecret
			}
			return nil, err
		}
		plain, err := s.box.Open(sec.ValueEnc, secretPurpose(sec.TenantID, sec.ID))
		if err != nil {
			return nil, fmt.Errorf("decrypt mcp secret %s: %w", sec.ID, err)
		}
		out = append(out, gateway.MCPHeader{Name: v.Name, Value: v.Prefix + string(plain)})
	}
	return out, nil
}
