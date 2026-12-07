package domain

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
	"unicode/utf8"

	egress "github.com/opengent7/opengent/server/internal/egress/policy"
)

const (
	ModelProviderAnthropic = "anthropic"
	ModelProviderOpenAI    = "openai"
)

const MaxProviderModels = 50

// 列表第一项为默认模型。
type ProviderModel struct {
	Slug string `json:"slug"`
	Name string `json:"name,omitempty"`
}

var (
	ErrInvalidProviderType  = errors.New("type must be anthropic or openai")
	ErrInvalidBaseURL       = errors.New("base_url must be an absolute http(s) URL without query or fragment")
	ErrInvalidProviderModel = errors.New("invalid model list")
	ErrInvalidAPIKey        = errors.New("api_key must be 1-4096 printable characters")
)

func ValidateModelProviderType(t string) error {
	if t != ModelProviderAnthropic && t != ModelProviderOpenAI {
		return ErrInvalidProviderType
	}
	return nil
}

// 拒绝云元数据/链路本地/保留地址；回环与私有地址刻意放行给内网供应商。
var ErrForbiddenBaseURL = fmt.Errorf("base_url must not point to a cloud metadata, link-local or reserved address: %w", egress.ErrForbiddenDestination)

// 此处仅检查字面量红线地址，域名解析后的 IP 由 Gateway 在建连时复检。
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
