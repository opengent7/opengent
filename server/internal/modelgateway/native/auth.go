// 来源：yetone/magpie internal/provider/test.go 的 AuthHeaders@f8214ec9（opengent7/magpie fork；固定提交 588ad98b8aa48abc55f40be551b080d777732a10
// 之后的上游提交 "a third-party Anthropic API that refuses x-api-key and Authorization together is sent one"，MIT，
// 见 ../LICENSE.magpie 与 ../UPSTREAM.md）。

package native

import (
	"net/http"
	"strings"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

const (
	HeaderXAPIKey       = "x-api-key"
	HeaderXGoogAPIKey   = "x-goog-api-key" //nolint:gosec // G101: HTTP header name, not a credential
	HeaderAuthorization = "authorization"
	HeaderAPIKey        = "api-key"
	HeaderBoth          = "both"
)

// auth_header override applies to third-party Anthropic and Gemini upstreams (official Anthropic always x-api-key;
// Gemini defaults to x-goog-api-key; Chat/Responses default to Bearer except Azure api-key / x-goog-api-key).
func setAuth(h http.Header, up modelgateway.Upstream) error {
	key := up.Credential.Value
	if key == "" {
		return modelgateway.NewError(modelgateway.ErrorAuth, 0, nil)
	}
	choice := strings.ToLower(strings.TrimSpace(up.Credential.Header))
	if up.Protocol == wire.Gemini {
		switch choice {
		case "", HeaderXGoogAPIKey:
			h.Set("x-goog-api-key", key)
		case HeaderAuthorization, "bearer":
			h.Set("Authorization", "Bearer "+key)
		case HeaderXAPIKey:
			h.Set("x-api-key", key)
		case HeaderAPIKey:
			h.Set("api-key", key)
		default:
			return modelgateway.NewError(modelgateway.ErrorUnsupported, 0, nil)
		}
		return nil
	}
	if up.Protocol != wire.Anthropic {
		switch choice {
		case "", HeaderAuthorization, "bearer", HeaderXAPIKey, HeaderBoth:
			h.Set("Authorization", "Bearer "+key)
		case HeaderAPIKey:
			h.Set("api-key", key)
		default:
			return modelgateway.NewError(modelgateway.ErrorUnsupported, 0, nil)
		}
		return nil
	}
	if up.BaseURL != nil && officialAnthropic(up.BaseURL.Hostname()) {
		choice = HeaderXAPIKey
	}
	if choice == "" {
		choice = HeaderXAPIKey
	}
	switch choice {
	case HeaderXAPIKey:
		h.Set("x-api-key", key)
	case HeaderAuthorization, "bearer":
		h.Set("Authorization", "Bearer "+key)
	case HeaderAPIKey:
		h.Set("api-key", key)
	case HeaderBoth:
		h.Set("x-api-key", key)
		h.Set("Authorization", "Bearer "+key)
	default:
		return modelgateway.NewError(modelgateway.ErrorUnsupported, 0, nil)
	}
	return nil
}

func officialAnthropic(host string) bool {
	host = strings.ToLower(host)
	return host == "anthropic.com" || strings.HasSuffix(host, ".anthropic.com")
}
