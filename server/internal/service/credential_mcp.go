package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

const MCPProxyRequestRetention = 30 * 24 * time.Hour

var (
	_ gateway.MCPProxyResolver       = (*CredentialService)(nil)
	_ gateway.MCPMethodProxyResolver = (*CredentialService)(nil)
	_ gateway.MCPAttributionResolver = (*CredentialService)(nil)
	_ gateway.MCPProxyUsageSink      = (*CredentialService)(nil)
	_ gateway.MCPProbeResolver       = (*CredentialService)(nil)
)

// 任一引用密钥缺失或范围收窄时 fail-closed 返回 ErrCredentialDenied。
func (s *CredentialService) ResolveMCP(ctx context.Context, instanceID, certSerial, mcpID string) (gateway.MCPUpstream, error) {
	return s.resolveMCP(ctx, instanceID, certSerial, mcpID, "", false, false)
}

// 先按传输方式校验 HTTP 方法，不允许时零解密直接返回 MCPMethodNotAllowedError。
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
	var oauthRefresh *mcpOAuthRefreshPlan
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
		if ws := cfg.Remote.BuiltinWebSearch; ws != nil {
			apiKey, err := s.resolveOptionalSecretForProject(ctx, q, inst.TenantID, inst.ProjectID, ws.SecretID)
			if err != nil {
				return err
			}
			canonical := domain.BuiltinWebSearchCanonicalURL(ws.Provider, ws.BaseURL)
			base, err := parseRemoteMCPURL(canonical)
			if err != nil {
				return gateway.ErrCredentialDenied
			}
			up.BaseURL = base
			up.DisabledTools = slices.Clone(cfg.DisabledTools)
			up.BuiltinWebSearch = &gateway.MCPBuiltinWebSearchUpstream{
				Provider:   ws.Provider,
				APIKey:     apiKey,
				BaseURL:    base,
				MaxResults: ws.EffectiveMaxResults(),
			}
			return nil
		}
		base, err := parseRemoteMCPURL(cfg.Remote.URL)
		if err != nil {
			return gateway.ErrCredentialDenied
		}
		headers, err := s.resolveMCPHeadersForProject(ctx, q, inst.TenantID, inst.ProjectID, cfg.Remote.Headers)
		if err != nil {
			return err
		}
		if oa := cfg.Remote.OAuth; oa != nil {
			tokenUserID := ""
			if oa.EffectiveTokenScope() == domain.MCPOAuthTokenScopePerUser {
				if strings.TrimSpace(meta.UserID) == "" {
					return gateway.ErrCredentialDenied
				}
				tokenUserID = meta.UserID
			}
			authHdr, plan, err := s.loadMCPOAuthHeader(ctx, q, inst.TenantID, r.ID, r.Scope, r.ProjectID, inst.ProjectID, tokenUserID, cfg.Remote.URL, oa, false)
			if err != nil {
				return err
			}
			headers = setAuthMCPHeader(headers, authHdr)
			oauthRefresh = plan
		}
		up.BaseURL = base
		up.Headers = headers
		up.DisabledTools = slices.Clone(cfg.DisabledTools)
		return nil
	})
	if err != nil {
		return up, err
	}
	if oauthRefresh != nil {
		refreshedHdr, rerr := s.tryRefreshMCPOAuthToken(ctx, oauthRefresh)
		if rerr != nil {
			if oauthRefresh.expired || errors.Is(rerr, gateway.ErrCredentialDenied) {
				return up, gateway.ErrCredentialDenied
			}
		} else if refreshedHdr != "" {
			up.Headers = setAuthMCPHeader(up.Headers, refreshedHdr)
		}
	}
	return up, nil
}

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
			// 确认完整访问权限后才置 Authorized=true，防止 405 Allow 响应头向其他项目泄露不可见 SSE 条目的存在与传输方式；不解密密钥。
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

func (s *CredentialService) MCPServerProbe(ctx context.Context, tenantID, mcpID string) (gateway.MCPUpstream, error) {
	var (
		up           gateway.MCPUpstream
		oauthRefresh *mcpOAuthRefreshPlan
	)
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
		if r.Kind != "remote" || cfg.Remote == nil || r.Status != domain.CapabilityActive {
			return gateway.ErrMCPServerNotFound
		}
		up = gateway.MCPUpstream{
			TenantID:      r.TenantID,
			ProjectID:     r.ProjectID,
			MCPServerID:   r.ID,
			MCPServerName: r.Name,
			Transport:     cfg.Remote.Transport,
			DisabledTools: slices.Clone(cfg.DisabledTools),
		}
		if ws := cfg.Remote.BuiltinWebSearch; ws != nil {
			apiKey, err := s.resolveOptionalSecretForScope(ctx, q, r.TenantID, r.Scope, r.ProjectID, ws.SecretID)
			if err != nil {
				return err
			}
			canonical := domain.BuiltinWebSearchCanonicalURL(ws.Provider, ws.BaseURL)
			base, err := parseRemoteMCPURL(canonical)
			if err != nil {
				return nil
			}
			up.BaseURL = base
			up.DisabledTools = slices.Clone(cfg.DisabledTools)
			up.BuiltinWebSearch = &gateway.MCPBuiltinWebSearchUpstream{
				Provider:   ws.Provider,
				APIKey:     apiKey,
				BaseURL:    base,
				MaxResults: ws.EffectiveMaxResults(),
			}
			return nil
		}
		base, err := parseRemoteMCPURL(cfg.Remote.URL)
		if err != nil {
			return nil // BaseURL 保持 nil，Gateway 探测侧返回 forbidden_address
		}
		headers, err := s.resolveMCPHeadersForScope(ctx, q, r.TenantID, r.Scope, r.ProjectID, cfg.Remote.Headers)
		if err != nil {
			return err
		}
		if oa := cfg.Remote.OAuth; oa != nil && oa.EffectiveTokenScope() == domain.MCPOAuthTokenScopeShared {
			authHdr, plan, err := s.loadMCPOAuthHeader(ctx, q, r.TenantID, r.ID, r.Scope, r.ProjectID, r.ProjectID, "", cfg.Remote.URL, oa, true)
			if err != nil {
				return err
			}
			headers = setAuthMCPHeader(headers, authHdr)
			oauthRefresh = plan
		}
		up.BaseURL = base
		up.Headers = headers
		return nil
	})
	if err != nil {
		return up, err
	}
	if oauthRefresh != nil {
		refreshedHdr, rerr := s.tryRefreshMCPOAuthToken(ctx, oauthRefresh)
		if rerr != nil {
			if oauthRefresh.expired || errors.Is(rerr, gateway.ErrCredentialDenied) {
				return up, gateway.ErrMCPMissingSecret
			}
		} else if refreshedHdr != "" {
			up.Headers = setAuthMCPHeader(up.Headers, refreshedHdr)
		}
	}
	return up, nil
}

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

func PruneMCPProxyRequests(ctx context.Context, s Store, now time.Time) (int64, error) {
	n, err := pruneBatched(ctx, s, store.Scope{Platform: true}, func(q *sqlc.Queries) (int64, error) {
		return q.PruneMcpProxyRequests(ctx, ts(now.Add(-MCPProxyRequestRetention)))
	})
	if err != nil {
		return n, fmt.Errorf("prune mcp proxy requests: %w", err)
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

func loadSecretsByIDs(ctx context.Context, q *sqlc.Queries, tenantID string, vals []domain.MCPValue) (map[string]sqlc.Secret, error) {
	ids := make([]string, 0, len(vals))
	for _, v := range vals {
		if v.SecretID != "" && !slices.Contains(ids, v.SecretID) {
			ids = append(ids, v.SecretID)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := q.ListSecretsByIDs(ctx, sqlc.ListSecretsByIDsParams{TenantID: tenantID, Ids: ids})
	if err != nil {
		return nil, err
	}
	out := make(map[string]sqlc.Secret, len(rows))
	for _, s := range rows {
		out[s.ID] = s
	}
	return out, nil
}

func (s *CredentialService) resolveMCPHeadersForProject(ctx context.Context, q *sqlc.Queries, tenantID, projectID string, vals []domain.MCPValue) ([]gateway.MCPHeader, error) {
	secretsByID, err := loadSecretsByIDs(ctx, q, tenantID, vals)
	if err != nil {
		return nil, fmt.Errorf("load mcp secrets: %w", err)
	}
	out := make([]gateway.MCPHeader, 0, len(vals))
	for _, v := range vals {
		if v.SecretID == "" {
			out = append(out, gateway.MCPHeader{Name: v.Name, Value: v.Value})
			continue
		}
		sec, ok := secretsByID[v.SecretID]
		if !ok {
			return nil, gateway.ErrCredentialDenied
		}
		usable := sec.Type != domain.SecretTypeAPIKey &&
			(sec.Scope == domain.SecretScopeTenant && domain.ProjectAllowed(sec.AllowedProjectIds, projectID) ||
				sec.Scope == domain.SecretScopeProject && sec.ProjectID == projectID)
		if !usable {
			return nil, gateway.ErrCredentialDenied
		}
		plain, err := openSecretValue(s.box, sec.TenantID, sec.ID, sec.ValueEnc, sec.BoundDestination, sec.AadVersion)
		if err != nil {
			return nil, fmt.Errorf("decrypt mcp secret %s: %w", sec.ID, err)
		}
		val := v.Prefix + string(plain)
		clear(plain)
		out = append(out, gateway.MCPHeader{Name: v.Name, Value: val})
	}
	return out, nil
}

func (s *CredentialService) resolveMCPHeadersForScope(ctx context.Context, q *sqlc.Queries, tenantID, scope, projectID string, vals []domain.MCPValue) ([]gateway.MCPHeader, error) {
	secretsByID, err := loadSecretsByIDs(ctx, q, tenantID, vals)
	if err != nil {
		return nil, fmt.Errorf("load mcp secrets: %w", err)
	}
	out := make([]gateway.MCPHeader, 0, len(vals))
	for _, v := range vals {
		if v.SecretID == "" {
			out = append(out, gateway.MCPHeader{Name: v.Name, Value: v.Value})
			continue
		}
		sec, ok := secretsByID[v.SecretID]
		if !ok || !referencedSecretAllowed(sec, scope, projectID) {
			return nil, gateway.ErrMCPMissingSecret
		}
		plain, err := openSecretValue(s.box, sec.TenantID, sec.ID, sec.ValueEnc, sec.BoundDestination, sec.AadVersion)
		if err != nil {
			return nil, fmt.Errorf("decrypt mcp secret %s: %w", sec.ID, err)
		}
		val := v.Prefix + string(plain)
		clear(plain)
		out = append(out, gateway.MCPHeader{Name: v.Name, Value: val})
	}
	return out, nil
}

func referencedSecretAllowed(sec sqlc.Secret, scope, projectID string) bool {
	if !domain.SecretSelectable(sec.Purpose) || sec.Type == domain.SecretTypeAPIKey {
		return false
	}
	switch {
	case sec.Scope == domain.SecretScopeTenant && scope == "tenant" && len(sec.AllowedProjectIds) == 0:
		return true
	case sec.Scope == domain.SecretScopeTenant && scope == "project" && domain.ProjectAllowed(sec.AllowedProjectIds, projectID):
		return true
	case sec.Scope == domain.SecretScopeProject && scope == "project" && sec.ProjectID == projectID:
		return true
	default:
		return false
	}
}

type mcpOAuthRefreshPlan struct {
	tenantID          string
	mcpServerID       string
	userID            string
	tokenURL          string
	clientID          string
	clientSecret      string
	refreshToken      string
	configFingerprint string
	loadedUpdatedAt   time.Time
	expired           bool
}

func (s *CredentialService) resolveOptionalSecretForProject(ctx context.Context, q *sqlc.Queries, tenantID, projectID, secretID string) (string, error) {
	if secretID == "" {
		return "", nil
	}
	sec, err := q.GetSecret(ctx, sqlc.GetSecretParams{TenantID: tenantID, ID: secretID})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", gateway.ErrCredentialDenied
	}
	if err != nil {
		return "", fmt.Errorf("load mcp secret %s: %w", secretID, err)
	}
	usable := sec.Type != domain.SecretTypeAPIKey &&
		(sec.Scope == domain.SecretScopeTenant && domain.ProjectAllowed(sec.AllowedProjectIds, projectID) ||
			sec.Scope == domain.SecretScopeProject && sec.ProjectID == projectID)
	if !usable {
		return "", gateway.ErrCredentialDenied
	}
	plain, err := openSecretValue(s.box, sec.TenantID, sec.ID, sec.ValueEnc, sec.BoundDestination, sec.AadVersion)
	if err != nil {
		return "", fmt.Errorf("decrypt mcp secret %s: %w", sec.ID, err)
	}
	val := string(plain)
	clear(plain)
	return val, nil
}

func (s *CredentialService) resolveOptionalSecretForScope(ctx context.Context, q *sqlc.Queries, tenantID, scope, projectID, secretID string) (string, error) {
	if secretID == "" {
		return "", nil
	}
	sec, err := referencedSecret(ctx, q, tenantID, scope, projectID, secretID)
	if err != nil {
		var apiErr *errs.Error
		if errors.As(err, &apiErr) && apiErr.Code == errs.CodeInvalidArgument {
			return "", gateway.ErrMCPMissingSecret
		}
		return "", err
	}
	plain, err := openSecretValue(s.box, sec.TenantID, sec.ID, sec.ValueEnc, sec.BoundDestination, sec.AadVersion)
	if err != nil {
		return "", fmt.Errorf("decrypt mcp secret %s: %w", sec.ID, err)
	}
	val := string(plain)
	clear(plain)
	return val, nil
}

func (s *CredentialService) loadMCPOAuthHeader(
	ctx context.Context, q *sqlc.Queries, tenantID, mcpID, scope, serverProjectID, callerProjectID, tokenUserID, remoteURL string,
	oa *domain.MCPRemoteOAuth, forProbe bool,
) (string, *mcpOAuthRefreshPlan, error) {
	tok, err := q.GetMCPOAuthToken(ctx, sqlc.GetMCPOAuthTokenParams{
		TenantID:    tenantID,
		McpServerID: mcpID,
		UserID:      tokenUserID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		if forProbe {
			return "", nil, gateway.ErrMCPMissingSecret
		}
		return "", nil, gateway.ErrCredentialDenied
	}
	if err != nil {
		return "", nil, fmt.Errorf("load mcp oauth token %s: %w", mcpID, err)
	}
	expectedFP := domain.MCPOAuthConfigFingerprint(remoteURL, oa)
	accessPlain, err := openMCPOAuthAccessToken(s.box, tenantID, mcpID, tokenUserID, tok.AccessTokenEnc, expectedFP)
	if err != nil {
		if forProbe {
			return "", nil, gateway.ErrMCPMissingSecret
		}
		return "", nil, gateway.ErrCredentialDenied
	}
	tokenType := strings.TrimSpace(tok.TokenType)
	if tokenType == "" {
		tokenType = "Bearer"
	}
	header := tokenType + " " + accessPlain

	now := time.Now().UTC()
	expired := tok.ExpiresAt.Valid && !tok.ExpiresAt.Time.After(now)
	needsRefresh := tok.ExpiresAt.Valid && tok.ExpiresAt.Time.Before(now.Add(mcpOAuthRefreshSkew))

	var plan *mcpOAuthRefreshPlan
	if needsRefresh {
		if len(tok.RefreshTokenEnc) == 0 {
			if expired {
				if forProbe {
					return "", nil, gateway.ErrMCPMissingSecret
				}
				return "", nil, gateway.ErrCredentialDenied
			}
			return header, nil, nil
		}
		refreshPlain, rerr := s.box.Open(tok.RefreshTokenEnc, mcpOAuthTokenPurpose(tenantID, mcpID, tokenUserID, "refresh"))
		if rerr != nil || len(refreshPlain) == 0 {
			if expired {
				if forProbe {
					return "", nil, gateway.ErrMCPMissingSecret
				}
				return "", nil, gateway.ErrCredentialDenied
			}
			return header, nil, nil
		}
		var clientSecret string
		if oa.ClientSecretID != "" {
			if forProbe {
				clientSecret, _ = s.resolveOptionalSecretForScope(ctx, q, tenantID, scope, serverProjectID, oa.ClientSecretID)
			} else {
				clientSecret, _ = s.resolveOptionalSecretForProject(ctx, q, tenantID, callerProjectID, oa.ClientSecretID)
			}
		}
		plan = &mcpOAuthRefreshPlan{
			tenantID:          tenantID,
			mcpServerID:       mcpID,
			userID:            tokenUserID,
			tokenURL:          oa.TokenURL,
			clientID:          oa.ClientID,
			clientSecret:      clientSecret,
			refreshToken:      string(refreshPlain),
			configFingerprint: expectedFP,
			loadedUpdatedAt:   tok.UpdatedAt.Time.UTC(),
			expired:           expired,
		}
		clear(refreshPlain)
	}
	return header, plan, nil
}

func (s *CredentialService) tryRefreshMCPOAuthToken(ctx context.Context, p *mcpOAuthRefreshPlan) (string, error) {
	sfKey := p.tenantID + "|" + p.mcpServerID + "|" + p.userID
	v, err, _ := s.oauthRefreshSF.Do(sfKey, func() (any, error) {
		// Decouple from caller cancellation so a client disconnect never discards a rotated refresh token.
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cancel()

		// Re-check persisted row in case another replica or just-finished goroutine already rotated the token.
		var alreadyFresh string
		_ = s.store.WithScope(rctx, store.Scope{TenantID: p.tenantID}, func(q *sqlc.Queries) error {
			cur, gerr := q.GetMCPOAuthToken(rctx, sqlc.GetMCPOAuthTokenParams{
				TenantID: p.tenantID, McpServerID: p.mcpServerID, UserID: p.userID,
			})
			if gerr != nil {
				return gerr
			}
			if cur.UpdatedAt.Time.UTC().After(p.loadedUpdatedAt) &&
				(!cur.ExpiresAt.Valid || cur.ExpiresAt.Time.After(time.Now().UTC().Add(mcpOAuthRefreshSkew))) {
				if tokPlain, oerr := openMCPOAuthAccessToken(s.box, p.tenantID, p.mcpServerID, p.userID, cur.AccessTokenEnc, p.configFingerprint); oerr == nil {
					tt := strings.TrimSpace(cur.TokenType)
					if tt == "" {
						tt = "Bearer"
					}
					alreadyFresh = tt + " " + tokPlain
				}
			}
			return nil
		})
		if alreadyFresh != "" {
			return alreadyFresh, nil
		}

		form := url.Values{
			"grant_type":    {"refresh_token"},
			"refresh_token": {p.refreshToken},
			"client_id":     {p.clientID},
		}
		if p.clientSecret != "" {
			form.Set("client_secret", p.clientSecret)
		}
		tok, err := exchangeOAuthToken(rctx, s.oauthClient(), p.tokenURL, form)
		if err != nil {
			var tokErr *oauthTokenError
			if errors.As(err, &tokErr) && tokErr.IsInvalidGrant() {
				// Revoked or rotated-away refresh token: delete dead row ONLY if no newer re-authorization replaced it.
				_ = s.store.WithScopeTx(rctx, store.Scope{TenantID: p.tenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
					cur, gerr := q.GetMCPOAuthToken(rctx, sqlc.GetMCPOAuthTokenParams{
						TenantID: p.tenantID, McpServerID: p.mcpServerID, UserID: p.userID,
					})
					if gerr == nil && cur.UpdatedAt.Time.UTC().After(p.loadedUpdatedAt) {
						return nil
					}
					_, _ = q.DeleteMCPOAuthToken(rctx, sqlc.DeleteMCPOAuthTokenParams{
						TenantID: p.tenantID, McpServerID: p.mcpServerID, UserID: p.userID,
					})
					if s.audit != nil {
						_ = s.audit.Record(rctx, q, audit.Entry{
							TenantID:     p.tenantID,
							ActorType:    audit.ActorSystem,
							ActorID:      "mcp-oauth-refresh",
							Action:       "refreshMcpOAuthToken",
							ResourceType: "mcp_server",
							ResourceID:   p.mcpServerID,
							Params:       map[string]any{"outcome": "invalid_grant", "per_user": p.userID != ""},
						})
					}
					return nil
				})
				return "", gateway.ErrCredentialDenied
			}
			return "", err
		}
		accessEnc, err := sealMCPOAuthAccessToken(s.box, p.tenantID, p.mcpServerID, p.userID, tok.AccessToken, p.configFingerprint)
		if err != nil {
			return "", err
		}
		var refreshEnc []byte
		if tok.RefreshToken != "" {
			refreshEnc, err = s.box.Seal([]byte(tok.RefreshToken), mcpOAuthTokenPurpose(p.tenantID, p.mcpServerID, p.userID, "refresh"))
			if err != nil {
				return "", err
			}
		}
		var expiresAt pgtype.Timestamptz
		if tok.ExpiresIn > 0 {
			expiresAt = ts(time.Now().UTC().Add(time.Duration(tok.ExpiresIn) * time.Second))
		}
		if serr := s.store.WithScopeTx(rctx, store.Scope{TenantID: p.tenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
			if _, uerr := q.UpsertMCPOAuthToken(rctx, sqlc.UpsertMCPOAuthTokenParams{
				TenantID:        p.tenantID,
				McpServerID:     p.mcpServerID,
				UserID:          p.userID,
				AccessTokenEnc:  accessEnc,
				RefreshTokenEnc: refreshEnc,
				TokenType:       tok.TokenType,
				Scope:           tok.Scope,
				ExpiresAt:       expiresAt,
			}); uerr != nil {
				return uerr
			}
			if s.audit == nil {
				return nil
			}
			return s.audit.Record(rctx, q, audit.Entry{
				TenantID:     p.tenantID,
				ActorType:    audit.ActorSystem,
				ActorID:      "mcp-oauth-refresh",
				Action:       "refreshMcpOAuthToken",
				ResourceType: "mcp_server",
				ResourceID:   p.mcpServerID,
				Params:       map[string]any{"outcome": "ok", "rotated_refresh": len(refreshEnc) > 0, "per_user": p.userID != ""},
			})
		}); serr != nil {
			return "", fmt.Errorf("persist refreshed mcp oauth token: %w", serr)
		}
		return tok.TokenType + " " + tok.AccessToken, nil
	})
	if err != nil {
		return "", err
	}
	hdr, _ := v.(string)
	return hdr, nil
}

func setAuthMCPHeader(headers []gateway.MCPHeader, authVal string) []gateway.MCPHeader {
	for i := range headers {
		if strings.EqualFold(headers[i].Name, "Authorization") {
			headers[i].Value = authVal
			return headers
		}
	}
	return append(headers, gateway.MCPHeader{Name: "Authorization", Value: authVal})
}
