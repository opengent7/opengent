// 来源：yetone/magpie internal/provider/test.go 的 AuthHeaders@f8214ec9（opengent7/magpie fork；固定提交 588ad98b8aa48abc55f40be551b080d777732a10
// 之后的上游提交 "a third-party Anthropic API that refuses x-api-key and Authorization together is sent one"，MIT，
// 见 ../LICENSE.magpie 与 ../UPSTREAM.md）。
// OpenGent 改动：只发一个认证头——由管理员在供应商配置里选择（Credential.Header），不再默认两个都发，也不按 401
// 错误正文自动学习（去掉 RetryOneAuth / LearnAuthHeader / BothAuthRefused 与写回 providers.json）；Anthropic 官方地址
// 无论选择什么都只发 x-api-key；去掉 Vertex、Bedrock、Gemini 与订阅账户分支（首批不开放）。

package native

import (
	"net/http"
	"strings"

	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

// 管理员可选的认证头（Credential.Header，大小写不敏感）。
const (
	// HeaderXAPIKey 写入 x-api-key（Anthropic 与多数 Anthropic 兼容端点）。
	HeaderXAPIKey = "x-api-key"
	// HeaderAuthorization 写入 Authorization: Bearer（OpenAI 兼容端点；也可选 "bearer"）。
	HeaderAuthorization = "authorization"
	// HeaderAPIKey 写入 api-key（Azure OpenAI 的 Key 认证）。
	HeaderAPIKey = "api-key"
	// HeaderBoth 仅对非官方 Anthropic 兼容中转同时写入 x-api-key 与 Authorization: Bearer（D-124）。
	HeaderBoth = "both"
)

// setAuth writes the upstream's credential header(s) on h. Following Magpie's AuthHeaders, the
// admin's auth_header override (x-api-key / bearer / both) applies to Anthropic only; Anthropic's
// own API always takes x-api-key alone. Chat and Responses always send Authorization: Bearer
// (preserving explicit api-key for Azure OpenAI).
func setAuth(h http.Header, up modelgateway.Upstream) error {
	key := up.Credential.Value
	if key == "" {
		return modelgateway.NewError(modelgateway.ErrorAuth, 0, nil)
	}
	choice := strings.ToLower(strings.TrimSpace(up.Credential.Header))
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
