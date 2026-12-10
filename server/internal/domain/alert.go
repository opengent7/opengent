package domain

import (
	"errors"
	"fmt"
	"net/mail"
	"net/url"
	"slices"
	"strings"
	"unicode/utf8"

	egress "github.com/opengent7/opengent/server/internal/egress/policy"
)

const (
	AlertChannelWebhook  = "webhook"
	AlertChannelSlack    = "slack"
	AlertChannelFeishu   = "feishu"
	AlertChannelDingTalk = "dingtalk"
	AlertChannelEmail    = "email"
)

const (
	AlertEventBudgetThreshold   = "budget_threshold"
	AlertEventBudgetExceeded    = "budget_exceeded"
	AlertEventProviderCooldown  = "provider_cooldown"
	AlertEventFailoverExhausted = "failover_exhausted"
	AlertEventModelSyncDisabled = "model_sync_disabled"
	AlertEventKeyRotationFailed = "key_rotation_failed"
	AlertEventTest              = "test"
)

var AllAlertEvents = []string{
	AlertEventBudgetThreshold,
	AlertEventBudgetExceeded,
	AlertEventProviderCooldown,
	AlertEventFailoverExhausted,
	AlertEventModelSyncDisabled,
	AlertEventKeyRotationFailed,
}

func ValidAlertChannelType(t string) bool {
	switch t {
	case AlertChannelWebhook, AlertChannelSlack, AlertChannelFeishu, AlertChannelDingTalk, AlertChannelEmail:
		return true
	default:
		return false
	}
}

func NormalizeAlertEvents(events []string) ([]string, error) {
	if len(events) == 0 {
		return []string{}, nil
	}
	out := make([]string, 0, len(events))
	for _, raw := range events {
		ev := strings.TrimSpace(raw)
		if !slices.Contains(AllAlertEvents, ev) {
			return nil, fmt.Errorf("unsupported alert event %q", raw)
		}
		if !slices.Contains(out, ev) {
			out = append(out, ev)
		}
	}
	return out, nil
}

// AlertChannelConfig is envelope-encrypted before database persistence; never logged or echoed.
type AlertChannelConfig struct {
	URL         string            `json:"url,omitempty"`
	Secret      string            `json:"secret,omitempty"`
	ClearSecret bool              `json:"-"`
	Headers     map[string]string `json:"headers,omitempty"`
	Recipients  []string          `json:"recipients,omitempty"`
}

// AlertChannelMeta holds non-secret summary metadata safe to return in list/get APIs.
type AlertChannelMeta struct {
	URLHost     string   `json:"url_host,omitempty"`
	HasSecret   bool     `json:"has_secret"`
	HeaderNames []string `json:"header_names,omitempty"`
	Recipients  []string `json:"recipients,omitempty"`
}

func ValidateAlertChannelName(name string) (string, error) {
	n := strings.TrimSpace(name)
	if n == "" || utf8.RuneCountInString(n) > 80 || strings.ContainsAny(n, "\r\n\x00") {
		return "", errors.New("name must be 1-80 single-line characters")
	}
	return n, nil
}

func ValidateAlertChannelConfig(channelType string, cfg AlertChannelConfig) (AlertChannelConfig, AlertChannelMeta, error) {
	if !ValidAlertChannelType(channelType) {
		return AlertChannelConfig{}, AlertChannelMeta{}, errors.New("unsupported channel_type")
	}
	clean := AlertChannelConfig{
		URL:    strings.TrimSpace(cfg.URL),
		Secret: strings.TrimSpace(cfg.Secret),
	}
	meta := AlertChannelMeta{
		HasSecret: clean.Secret != "",
	}
	if channelType == AlertChannelEmail {
		if len(cfg.Recipients) == 0 || len(cfg.Recipients) > 20 {
			return AlertChannelConfig{}, AlertChannelMeta{}, errors.New("email channel requires 1-20 recipients")
		}
		seen := map[string]bool{}
		for _, r := range cfg.Recipients {
			addr, err := mail.ParseAddress(strings.TrimSpace(r))
			if err != nil || addr.Address == "" {
				return AlertChannelConfig{}, AlertChannelMeta{}, fmt.Errorf("invalid email recipient %q", r)
			}
			low := strings.ToLower(addr.Address)
			if !seen[low] {
				seen[low] = true
				clean.Recipients = append(clean.Recipients, addr.Address)
			}
		}
		meta.Recipients = slices.Clone(clean.Recipients)
		return clean, meta, nil
	}

	// Webhook / Slack / Feishu / DingTalk require a public HTTPS URL.
	u, err := url.Parse(clean.URL)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Fragment != "" || len(clean.URL) > 1024 {
		return AlertChannelConfig{}, AlertChannelMeta{}, errors.New("url must be a valid https URL without embedded credentials")
	}
	if egress.IsPrivateHost(u.Hostname()) || egress.CheckURL(u) != nil {
		return AlertChannelConfig{}, AlertChannelMeta{}, errors.New("url must not point to a private or metadata address")
	}
	meta.URLHost = u.Host

	if len(clean.Secret) > 512 || strings.ContainsAny(clean.Secret, "\r\n\x00") {
		return AlertChannelConfig{}, AlertChannelMeta{}, errors.New("secret must be at most 512 single-line characters")
	}

	if channelType == AlertChannelWebhook && len(cfg.Headers) > 0 {
		if len(cfg.Headers) > 10 {
			return AlertChannelConfig{}, AlertChannelMeta{}, errors.New("at most 10 custom headers allowed")
		}
		clean.Headers = make(map[string]string, len(cfg.Headers))
		for k, v := range cfg.Headers {
			name := strings.TrimSpace(k)
			val := strings.TrimSpace(v)
			if !headerNamePattern.MatchString(name) || IsForbiddenMCPHeader(name) || strings.HasPrefix(strings.ToLower(name), "x-opengent-") {
				return AlertChannelConfig{}, AlertChannelMeta{}, fmt.Errorf("invalid header name %q", k)
			}
			if val == "" || len(val) > 1024 || controlCharPattern.MatchString(val) {
				return AlertChannelConfig{}, AlertChannelMeta{}, fmt.Errorf("invalid header value for %q", name)
			}
			clean.Headers[name] = val
			meta.HeaderNames = append(meta.HeaderNames, name)
		}
		slices.Sort(meta.HeaderNames)
	}
	return clean, meta, nil
}
