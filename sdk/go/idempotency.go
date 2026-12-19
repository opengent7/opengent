package opengent

import (
	"net/http"
	"strings"
)

var publicAuthOperations = [][2]string{
	{http.MethodPost, "/auth/login"},
	{http.MethodPost, "/auth/logout"},
	{http.MethodPost, "/auth/native/token"},
	{http.MethodPost, "/auth/oidc:complete"},
	{http.MethodPost, "/auth/oidc:verification-info"},
	{http.MethodPost, "/auth/oidc:verify"},
	{http.MethodGet, "/auth/oidc/{tenant_slug}/authorize"},
	{http.MethodGet, "/auth/oidc/{tenant_slug}/callback"},
	{http.MethodPost, "/auth/refresh"},
	{http.MethodPost, "/auth/signup"},
	{http.MethodGet, "/auth/signup-options"},
	{http.MethodPost, "/auth/signup:verify"},
	{http.MethodGet, "/auth/sso-route"},
	{http.MethodGet, "/brand-assets/{asset}"},
	{http.MethodGet, "/branding"},
	{http.MethodGet, "/desktop-releases/policy"},
	{http.MethodGet, "/healthz"},
	{http.MethodPost, "/invitations:accept"},
	{http.MethodPost, "/invitations:preview"},
	{http.MethodGet, "/mcp-oauth/callback"},
	{http.MethodGet, "/registry/token"},
}

func (c *Client) isPublicOperation(req *http.Request) bool {
	if req.URL.Path == c.refreshPath {
		return true
	}
	prefix := strings.TrimSuffix(c.refreshPath, "/auth/refresh")
	path, ok := strings.CutPrefix(req.URL.Path, prefix+"/")
	if !ok {
		return false
	}
	for _, op := range publicAuthOperations {
		if op[0] == req.Method && matchesOperationPath("/"+path, op[1]) {
			return true
		}
	}
	return false
}

func (c *Client) supportsIdempotency(req *http.Request) bool {
	if req.Method == http.MethodGet || req.Method == http.MethodHead {
		return false
	}
	prefix := strings.TrimSuffix(c.refreshPath, "/auth/refresh")
	path, ok := strings.CutPrefix(req.URL.Path, prefix+"/")
	if !ok {
		return false
	}
	for _, op := range operationTable {
		if op.Method == req.Method && matchesOperationPath("/"+path, op.Path) {
			return op.Idempotent
		}
	}
	return false
}

func matchesOperationPath(path, template string) bool {
	parts, pattern := strings.Split(path, "/"), strings.Split(template, "/")
	if len(parts) != len(pattern) {
		return false
	}
	for i, segment := range pattern {
		start := strings.IndexByte(segment, '{')
		if start < 0 {
			if parts[i] != segment {
				return false
			}
			continue
		}
		end := strings.IndexByte(segment, '}')
		if end <= start || !strings.HasPrefix(parts[i], segment[:start]) ||
			!strings.HasSuffix(parts[i], segment[end+1:]) || len(parts[i]) <= start+len(segment)-end-1 {
			return false
		}
	}
	return true
}
