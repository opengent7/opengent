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

func (s *CredentialService) ResolveMCP(ctx context.Context, instanceID, certSerial, mcpID string) (gateway.MCPUpstream, error) {
	return s.resolveMCP(ctx, instanceID, certSerial, mcpID, "", false, false)
}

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
	state, err := s.loadMCPAuthorizationState(ctx, inst, mcpID, "load mcp server")
	if err != nil {
		return up, err
	}
	if !state.serverFound {
		return up, gateway.ErrCredentialDenied
	}
	r := state.server
	up.MCPServerID = r.ID
	up.MCPServerName = r.Name
	up.ConfigVersion = r.ConfigVersion
	var cfg domain.MCPConfig
	if err := json.Unmarshal(r.Config, &cfg); err != nil {
		return up, fmt.Errorf("decode mcp server %s: %w", r.ID, err)
	}
	if r.Kind != "remote" || cfg.Remote == nil {
		return up, gateway.ErrCredentialDenied
	}
	up.Transport = cfg.Remote.Transport
	if !cfg.Remote.IsGatewayProxied() || r.Status != domain.CapabilityActive {
		return up, gateway.ErrCredentialDenied
	}
	if !mcpAuthorized(inst, r, state.assignments, state.memberSetting) {
		return up, gateway.ErrCredentialDenied
	}
	if checkMethod {
		if allowed, allowHdr := domain.MCPProxyMethodAllowed(cfg.Remote.Transport, isSSEEndpoint, method); !allowed {
			return up, &gateway.MCPMethodNotAllowedError{Allow: allowHdr}
		}
	}
	if ws := cfg.Remote.BuiltinWebSearch; ws != nil {
		canonical := domain.BuiltinWebSearchCanonicalURL(ws.Provider, ws.BaseURL)
		base, err := parseRemoteMCPURL(canonical)
		if err != nil {
			return up, gateway.ErrCredentialDenied
		}
		apiKey, err := s.loadOptionalSecretForProject(ctx, inst.TenantID, inst.ProjectID, ws.SecretID)
		if err != nil {
			return up, err
		}
		up.BaseURL = base
		up.DisabledTools = slices.Clone(cfg.DisabledTools)
		up.BuiltinWebSearch = &gateway.MCPBuiltinWebSearchUpstream{
			Provider:   ws.Provider,
			APIKey:     apiKey,
			BaseURL:    base,
			MaxResults: ws.EffectiveMaxResults(),
		}
		return up, nil
	}
	base, err := parseRemoteMCPURL(cfg.Remote.URL)
	if err != nil {
		return up, gateway.ErrCredentialDenied
	}
	oa := cfg.Remote.OAuth
	tokenUserID := ""
	if oa != nil && oa.EffectiveTokenScope() == domain.MCPOAuthTokenScopePerUser {
		if strings.TrimSpace(meta.UserID) == "" {
			return up, gateway.ErrCredentialDenied
		}
		tokenUserID = meta.UserID
	}

	headerSecretIDs := collectMCPSecretIDs(cfg.Remote.Headers)
	var (
		secretsByID map[string]sqlc.Secret
		oauthTok    sqlc.McpOauthToken
		oauthFound  bool
	)
	if len(headerSecretIDs) > 0 || oa != nil {
		steps := make([]func(q *sqlc.Queries) error, 0, 2)
		if len(headerSecretIDs) > 0 {
			steps = append(steps, func(q *sqlc.Queries) error {
				rows, serr := q.ListSecretsByIDs(ctx, sqlc.ListSecretsByIDsParams{
					TenantID: inst.TenantID,
					Ids:      headerSecretIDs,
				})
				if serr != nil {
					return fmt.Errorf("load mcp secrets: %w", serr)
				}
				m := make(map[string]sqlc.Secret, len(rows))
				for _, sec := range rows {
					m[sec.ID] = sec
				}
				secretsByID = m
				return nil
			})
		}
		if oa != nil {
			steps = append(steps, func(q *sqlc.Queries) error {
				tok, terr := q.GetMCPOAuthToken(ctx, sqlc.GetMCPOAuthTokenParams{
					TenantID:    inst.TenantID,
					McpServerID: r.ID,
					UserID:      tokenUserID,
				})
				if errors.Is(terr, pgx.ErrNoRows) {
					oauthFound = false
					return nil
				}
				if terr != nil {
					return fmt.Errorf("load mcp oauth token %s: %w", r.ID, terr)
				}
				oauthTok = tok
				oauthFound = true
				return nil
			})
		}
		if err := withScopeReadBatch(ctx, s.store, store.Scope{TenantID: inst.TenantID, ReadOnly: true}, steps...); err != nil {
			return up, err
		}
	}

	headers, err := s.buildMCPHeaders(cfg.Remote.Headers, secretsByID, func(sec sqlc.Secret) bool {
		return mcpSecretAllowedForProject(sec, inst.ProjectID)
	}, gateway.ErrCredentialDenied)
	if err != nil {
		return up, err
	}

	var oauthRefresh *mcpOAuthRefreshPlan
	if oa != nil {
		if !oauthFound {
			return up, gateway.ErrCredentialDenied
		}
		authHdr, plan, err := s.prepareMCPOAuthHeader(oauthTok, inst.TenantID, r.ID, tokenUserID, cfg.Remote.URL, oa, gateway.ErrCredentialDenied, func(secretID string) (string, error) {
			return s.loadOptionalSecretForProject(ctx, inst.TenantID, inst.ProjectID, secretID)
		})
		if err != nil {
			return up, err
		}
		headers = setAuthMCPHeader(headers, authHdr)
		oauthRefresh = plan
	}
	up.BaseURL = base
	up.Headers = headers
	up.DisabledTools = slices.Clone(cfg.DisabledTools)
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
	state, err := s.loadMCPAuthorizationState(ctx, inst, mcpID, "load mcp server metadata")
	if err != nil {
		return up, err
	}
	if !state.serverFound {
		return up, nil
	}
	r := state.server
	up.MCPServerName = r.Name
	up.ConfigVersion = r.ConfigVersion
	var cfg domain.MCPConfig
	if uerr := json.Unmarshal(r.Config, &cfg); uerr != nil {
		return up, fmt.Errorf("decode mcp server metadata %s: %w", r.ID, uerr)
	}
	if cfg.Remote != nil {
		up.Transport = cfg.Remote.Transport
		if r.Kind == "remote" && cfg.Remote.IsGatewayProxied() && r.Status == domain.CapabilityActive {
			up.Authorized = mcpAuthorized(inst, r, state.assignments, state.memberSetting)
		}
	}
	return up, nil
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
			return nil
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

type mcpAuthState struct {
	server        sqlc.McpServer
	serverFound   bool
	assignments   []sqlc.CapabilityAssignment
	memberSetting *bool
}

func (s *CredentialService) loadMCPAuthorizationState(
	ctx context.Context,
	inst sqlc.GetInstanceCredentialIdentityRow,
	mcpID string,
	serverErrOp string,
) (mcpAuthState, error) {
	var st mcpAuthState
	err := withScopeReadBatch(ctx, s.store, store.Scope{TenantID: inst.TenantID, ReadOnly: true},
		func(q *sqlc.Queries) error {
			r, gerr := q.GetMcpServer(ctx, sqlc.GetMcpServerParams{TenantID: inst.TenantID, ID: mcpID})
			if errors.Is(gerr, pgx.ErrNoRows) {
				st.serverFound = false
				return nil
			}
			if gerr != nil {
				return fmt.Errorf("%s %s: %w", serverErrOp, mcpID, gerr)
			}
			st.server = r
			st.serverFound = true
			return nil
		},
		func(q *sqlc.Queries) error {
			rows, aerr := q.ListCapabilityAssignmentsForCapability(ctx, sqlc.ListCapabilityAssignmentsForCapabilityParams{
				TenantID:       inst.TenantID,
				CapabilityType: domain.CapabilityMCP,
				CapabilityID:   mcpID,
				ProjectID:      inst.ProjectID,
			})
			if aerr != nil {
				return aerr
			}
			st.assignments = rows
			return nil
		},
		func(q *sqlc.Queries) error {
			row, oerr := q.GetInstanceCapabilityOverride(ctx, sqlc.GetInstanceCapabilityOverrideParams{
				TenantID:       inst.TenantID,
				InstanceID:     inst.ID,
				CapabilityType: domain.CapabilityMCP,
				CapabilityID:   mcpID,
			})
			if errors.Is(oerr, pgx.ErrNoRows) {
				st.memberSetting = nil
				return nil
			}
			if oerr != nil {
				return oerr
			}
			v := row.Enabled
			st.memberSetting = &v
			return nil
		},
	)
	if err != nil {
		return mcpAuthState{}, err
	}
	return st, nil
}

func mcpAuthorized(inst sqlc.GetInstanceCredentialIdentityRow, r sqlc.McpServer, assignments []sqlc.CapabilityAssignment, memberSetting *bool) bool {
	var m domain.CapabilityModes
	for _, a := range assignments {
		if a.CapabilityType != domain.CapabilityMCP || a.CapabilityID != r.ID {
			continue
		}
		switch a.ProjectID {
		case "":
			m.Tenant = a.Mode
		case inst.ProjectID:
			m.Project = a.Mode
		}
	}
	entry := mcpEntry(r)
	return domain.InstanceVisible(entry, inst.ProjectID, m) && domain.InstanceEnabled(entry, inst.ProjectID, m, memberSetting)
}

func collectMCPSecretIDs(vals []domain.MCPValue) []string {
	ids := make([]string, 0, len(vals))
	for _, v := range vals {
		if v.SecretID != "" && !slices.Contains(ids, v.SecretID) {
			ids = append(ids, v.SecretID)
		}
	}
	return ids
}

func loadSecretsByIDs(ctx context.Context, q *sqlc.Queries, tenantID string, vals []domain.MCPValue) (map[string]sqlc.Secret, error) {
	ids := collectMCPSecretIDs(vals)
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

func mcpSecretAllowedForProject(sec sqlc.Secret, projectID string) bool {
	return sec.Type != domain.SecretTypeAPIKey &&
		(sec.Scope == domain.SecretScopeTenant && domain.ProjectAllowed(sec.AllowedProjectIds, projectID) ||
			sec.Scope == domain.SecretScopeProject && sec.ProjectID == projectID)
}

func (s *CredentialService) buildMCPHeaders(
	vals []domain.MCPValue,
	secretsByID map[string]sqlc.Secret,
	allowed func(sqlc.Secret) bool,
	deniedErr error,
) ([]gateway.MCPHeader, error) {
	out := make([]gateway.MCPHeader, 0, len(vals))
	for _, v := range vals {
		if v.SecretID == "" {
			out = append(out, gateway.MCPHeader{Name: v.Name, Value: v.Value})
			continue
		}
		sec, ok := secretsByID[v.SecretID]
		if !ok || !allowed(sec) {
			return nil, deniedErr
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

func (s *CredentialService) resolveMCPHeaders(
	ctx context.Context, q *sqlc.Queries, tenantID string, vals []domain.MCPValue,
	allowed func(sqlc.Secret) bool, deniedErr error,
) ([]gateway.MCPHeader, error) {
	secretsByID, err := loadSecretsByIDs(ctx, q, tenantID, vals)
	if err != nil {
		return nil, fmt.Errorf("load mcp secrets: %w", err)
	}
	return s.buildMCPHeaders(vals, secretsByID, allowed, deniedErr)
}

func (s *CredentialService) resolveMCPHeadersForScope(ctx context.Context, q *sqlc.Queries, tenantID, scope, projectID string, vals []domain.MCPValue) ([]gateway.MCPHeader, error) {
	return s.resolveMCPHeaders(ctx, q, tenantID, vals, func(sec sqlc.Secret) bool {
		return referencedSecretAllowed(sec, scope, projectID)
	}, gateway.ErrMCPMissingSecret)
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

func (s *CredentialService) loadOptionalSecretForProject(ctx context.Context, tenantID, projectID, secretID string) (string, error) {
	if secretID == "" {
		return "", nil
	}
	var (
		sec      sqlc.Secret
		secFound bool
	)
	err := withScopeReadBatch(ctx, s.store, store.Scope{TenantID: tenantID, ReadOnly: true},
		func(q *sqlc.Queries) error {
			row, gerr := q.GetSecret(ctx, sqlc.GetSecretParams{TenantID: tenantID, ID: secretID})
			if errors.Is(gerr, pgx.ErrNoRows) {
				secFound = false
				return nil
			}
			if gerr != nil {
				return fmt.Errorf("load mcp secret %s: %w", secretID, gerr)
			}
			sec = row
			secFound = true
			return nil
		},
	)
	if err != nil {
		return "", err
	}
	if !secFound || !mcpSecretAllowedForProject(sec, projectID) {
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
	if !mcpSecretAllowedForProject(sec, projectID) {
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
	missingErr := gateway.ErrCredentialDenied
	if forProbe {
		missingErr = gateway.ErrMCPMissingSecret
	}
	tok, err := q.GetMCPOAuthToken(ctx, sqlc.GetMCPOAuthTokenParams{
		TenantID:    tenantID,
		McpServerID: mcpID,
		UserID:      tokenUserID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil, missingErr
	}
	if err != nil {
		return "", nil, fmt.Errorf("load mcp oauth token %s: %w", mcpID, err)
	}
	return s.prepareMCPOAuthHeader(tok, tenantID, mcpID, tokenUserID, remoteURL, oa, missingErr, func(secretID string) (string, error) {
		if forProbe {
			return s.resolveOptionalSecretForScope(ctx, q, tenantID, scope, serverProjectID, secretID)
		}
		return s.resolveOptionalSecretForProject(ctx, q, tenantID, callerProjectID, secretID)
	})
}

func (s *CredentialService) prepareMCPOAuthHeader(
	tok sqlc.McpOauthToken,
	tenantID, mcpID, tokenUserID, remoteURL string,
	oa *domain.MCPRemoteOAuth,
	missingErr error,
	loadClientSecret func(secretID string) (string, error),
) (string, *mcpOAuthRefreshPlan, error) {
	expectedFP := domain.MCPOAuthConfigFingerprint(remoteURL, oa)
	accessPlain, err := openMCPOAuthAccessToken(s.box, tenantID, mcpID, tokenUserID, tok.AccessTokenEnc, expectedFP)
	if err != nil {
		return "", nil, missingErr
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
				return "", nil, missingErr
			}
			return header, nil, nil
		}
		refreshPlain, rerr := s.box.Open(tok.RefreshTokenEnc, mcpOAuthTokenPurpose(tenantID, mcpID, tokenUserID, "refresh"))
		if rerr != nil || len(refreshPlain) == 0 {
			if expired {
				return "", nil, missingErr
			}
			return header, nil, nil
		}
		var clientSecret string
		if oa.ClientSecretID != "" && loadClientSecret != nil {
			var cerr error
			clientSecret, cerr = loadClientSecret(oa.ClientSecretID)
			if cerr != nil {
				clear(refreshPlain)
				return "", nil, cerr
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
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cancel()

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
