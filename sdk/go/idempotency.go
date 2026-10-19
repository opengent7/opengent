package opengent

import (
	"net/http"
	"strings"
)

// supportsIdempotency mirrors the server's public-operation and credential-response
// exclusions. Unknown paths fail closed: a supplied key cannot add a guarantee
// that the server does not provide. Both generic and instance-managed writes are
// covered; operationTable supplies the generated API methods and route templates.
func (c *Client) supportsIdempotency(req *http.Request) bool {
	if req.Method == http.MethodGet || req.Method == http.MethodHead {
		return false
	}
	prefix := strings.TrimSuffix(c.refreshPath, "/auth/refresh")
	path, ok := strings.CutPrefix(req.URL.Path, prefix+"/")
	if !ok {
		return false
	}
	for id, op := range operationTable {
		if op.Method != req.Method || !matchesOperationPath("/"+path, op.Path) {
			continue
		}
		switch id {
		// Public writes bypass authenticated idempotency middleware.
		case "login", "logout", "refreshToken", "getOIDCVerificationInfo", "verifyOIDCEmail",
			"previewInvitation", "acceptInvitation", "exchangeNativeAuthorization":
			return false
		// Credential responses must never be cached or replayed by the server.
		case "createTenant", "connectInstance", "createGatewayTicket", "createRegistrationToken",
			"createNativeAuthorization", "createMyAPIToken", "createServiceAccountKey":
			return false
		default:
			return true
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
