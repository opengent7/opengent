package service

import (
	"context"
	"slices"
	"strings"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func revokeUpdatedCapability(ctx context.Context, q *sqlc.Queries, a capAccess, projectID, kind, id string) error {
	return revokeCapabilityGrants(ctx, q, sqlc.RevokeCapabilityGrantsParams{
		TenantID: a.tenantID, ProjectID: projectID, Keys: []string{capKey(kind, id)},
	})
}

// external: Legacy T3 retains startup MCP permissions after a successful hot update.
func revokeCapabilityGrants(ctx context.Context, q *sqlc.Queries, arg sqlc.RevokeCapabilityGrantsParams) error {
	for _, key := range arg.Keys {
		if strings.HasPrefix(key, domain.CapabilityMCP+":") {
			arg.LegacyKeys = append(arg.LegacyKeys, key)
		}
	}
	_, err := q.RevokeCapabilityGrants(ctx, arg)
	return err
}

func nativeCredentialCleanup(old, next domain.MCPConfig) bool {
	a, b := old.Remote, next.Remote
	if a == nil || b == nil || a.URL != b.URL || a.Transport != b.Transport ||
		a.OAuth != nil || b.OAuth != nil || a.BuiltinWebSearch != nil || b.BuiltinWebSearch != nil ||
		losesCapabilityItems(next.DisabledTools, old.DisabledTools) {
		return false
	}
	before, after := normalizedMCPHeaders(a.Headers), normalizedMCPHeaders(b.Headers)
	if losesCapabilityItems(after, before) {
		return false
	}
	for _, h := range before {
		if h.SecretID == "" && !slices.Contains(after, h) {
			return false
		}
	}
	return a.IsGatewayProxied() != b.IsGatewayProxied() || (!a.IsGatewayProxied() && len(after) < len(before))
}

func losesCapabilityItems[T comparable](old, next []T) bool {
	if len(old) == 0 {
		return false
	}
	kept := make(map[T]struct{}, len(next))
	for _, item := range next {
		kept[item] = struct{}{}
	}
	for _, item := range old {
		if _, ok := kept[item]; !ok {
			return true
		}
	}
	return false
}

func mcpAgentsNarrowed(old, next []string) bool {
	return len(next) > 0 && (len(old) == 0 || losesCapabilityItems(old, next))
}

func mcpConfigRevokes(old, next domain.MCPConfig) bool {
	if losesCapabilityItems(next.DisabledTools, old.DisabledTools) {
		return true
	}
	if a, b := old.Stdio, next.Stdio; a != nil || b != nil {
		if a == nil || b == nil || a.Command != b.Command || !slices.Equal(a.Args, b.Args) {
			return true
		}
		if (a.Install == nil) != (b.Install == nil) || (a.Install != nil && *a.Install != *b.Install) {
			return true
		}
		return losesCapabilityItems(a.Env, b.Env)
	}
	a, b := old.Remote, next.Remote
	if a == nil || b == nil || a.URL != b.URL || a.Transport != b.Transport || a.EffectiveDeliveryMode() != b.EffectiveDeliveryMode() {
		return true
	}
	if losesCapabilityItems(normalizedMCPHeaders(a.Headers), normalizedMCPHeaders(b.Headers)) {
		return true
	}
	if x, y := a.BuiltinWebSearch, b.BuiltinWebSearch; x != nil || y != nil {
		return x == nil || y == nil || x.Provider != y.Provider || x.BaseURL != y.BaseURL ||
			x.SecretID != y.SecretID || x.EffectiveMaxResults() != y.EffectiveMaxResults()
	}
	x, y := a.OAuth, b.OAuth
	if x == nil || y == nil {
		return x != y
	}
	return x.IssuerURL != y.IssuerURL || x.AuthorizationURL != y.AuthorizationURL ||
		x.TokenURL != y.TokenURL || x.ClientID != y.ClientID || x.ClientSecretID != y.ClientSecretID ||
		x.EffectiveTokenScope() != y.EffectiveTokenScope() || losesCapabilityItems(x.Scopes, y.Scopes)
}

func normalizedMCPHeaders(headers []domain.MCPValue) []domain.MCPValue {
	out := slices.Clone(headers)
	for i := range out {
		out[i].Name = strings.ToLower(out[i].Name)
	}
	return out
}
