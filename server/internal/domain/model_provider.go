package domain

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
	"unicode/utf8"

	egress "github.com/opengent7/opengent/server/internal/egress/policy"
)

// 模型供应商类型（需求文档 §6.5）：M1a 支持 Anthropic 兼容接口（Claude Code）与 OpenAI 兼容接口（Codex）。
const (
	// ModelProviderAnthropic 标记使用 Anthropic 协议的模型供应商。
	ModelProviderAnthropic = "anthropic"
	// ModelProviderOpenAI 标记使用 OpenAI 协议的模型供应商。
	ModelProviderOpenAI = "openai"
)

// MaxProviderModels 是一个供应商最多登记的模型数。
const MaxProviderModels = 50

// ProviderModel 是供应商提供的模型；列表中的第一个为默认模型。
type ProviderModel struct {
	Slug string `json:"slug"`
	Name string `json:"name,omitempty"`
}

// 模型供应商规则错误。
var (
	// ErrInvalidProviderType 表示模型供应商协议类型不受支持。
	ErrInvalidProviderType = errors.New("type must be anthropic or openai")
	// ErrInvalidBaseURL 表示供应商基地址不是无查询参数与片段的绝对 HTTP(S) URL。
	ErrInvalidBaseURL = errors.New("base_url must be an absolute http(s) URL without query or fragment")
	// ErrInvalidProviderModel 表示供应商模型列表不合法。
	ErrInvalidProviderModel = errors.New("invalid model list")
	// ErrInvalidAPIKey 表示供应商 API Key 的长度或字符集不合法。
	ErrInvalidAPIKey = errors.New("api_key must be 1-4096 printable characters")
)

// ValidateModelProviderType 校验供应商类型。
func ValidateModelProviderType(t string) error {
	if t != ModelProviderAnthropic && t != ModelProviderOpenAI {
		return ErrInvalidProviderType
	}
	return nil
}

// ErrForbiddenBaseURL 表示 Base URL 指向红线地址（云元数据地址与主机名、链路本地、未指定与组播，含十进制 / 八进制等数字写法与
// IPv4 映射的 IPv6；AGENTS.md §3.6）。它包装 egress.ErrForbiddenDestination。回环与私有地址保留给私有化部署的内网供应商。
var ErrForbiddenBaseURL = fmt.Errorf("base_url must not point to a cloud metadata, link-local or reserved address: %w", egress.ErrForbiddenDestination)

// NormalizeBaseURL 校验并规范化 Base URL（去掉结尾斜杠）；空串表示使用官方地址。主机是红线地址时返回 ErrForbiddenBaseURL；
// 域名解析后的地址由 Gateway 在连接时再检查。
func NormalizeBaseURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.RawQuery != "" || u.Fragment != "" ||
		u.User != nil || len(raw) > 512 {
		return "", ErrInvalidBaseURL
	}
	if egress.CheckURL(u) != nil {
		return "", ErrForbiddenBaseURL
	}
	return strings.TrimRight(raw, "/"), nil
}

// ValidateAPIKey 校验 API Key：非空、不超过 4096 字节、不含空白与控制字符（会进入环境变量与请求头）。
func ValidateAPIKey(k string) error {
	if k == "" || len(k) > 4096 {
		return ErrInvalidAPIKey
	}
	for _, r := range k {
		if r <= ' ' || r == 0x7f {
			return ErrInvalidAPIKey
		}
	}
	return nil
}

// NormalizeProviderModels 校验模型列表：1–50 个，slug 非空、不超过 128 个字符、不含空白且不重复，名称不超过 128 个字符。
func NormalizeProviderModels(models []ProviderModel) ([]ProviderModel, error) {
	if len(models) == 0 || len(models) > MaxProviderModels {
		return nil, fmt.Errorf("%w: between 1 and %d models are required", ErrInvalidProviderModel, MaxProviderModels)
	}
	out := make([]ProviderModel, 0, len(models))
	seen := map[string]bool{}
	for _, m := range models {
		slug, name := strings.TrimSpace(m.Slug), strings.TrimSpace(m.Name)
		if slug == "" || utf8.RuneCountInString(slug) > 128 || strings.ContainsAny(slug, " \t\r\n\"\\") {
			return nil, fmt.Errorf("%w: invalid slug %q", ErrInvalidProviderModel, m.Slug)
		}
		if utf8.RuneCountInString(name) > 128 {
			return nil, fmt.Errorf("%w: name of %q is too long", ErrInvalidProviderModel, slug)
		}
		if seen[slug] {
			return nil, fmt.Errorf("%w: duplicate slug %q", ErrInvalidProviderModel, slug)
		}
		seen[slug] = true
		out = append(out, ProviderModel{Slug: slug, Name: name})
	}
	return out, nil
}
