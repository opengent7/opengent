package notify

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/egress"
)

const (
	alertHTTPTimeout  = 10 * time.Second
	alertMaxRespBytes = 16 << 10
	alertMaxTitleLen  = 160
	alertMaxSummLen   = 500
)

// ErrAlertPermanent marks alert delivery failures that will never succeed on retry
// (e.g. HTTP 401/403 auth errors, invalid configuration, or unconfigured SMTP mailer).
var ErrAlertPermanent = errors.New("permanent alert delivery failure")

// AlertPayload carries strictly metadata-only alert fields (never prompts, bodies, or credentials).
type AlertPayload struct {
	ID         string         `json:"id"`
	TenantID   string         `json:"tenant_id"`
	EventType  string         `json:"event_type"`
	Severity   string         `json:"severity"`
	Title      string         `json:"title"`
	Summary    string         `json:"summary"`
	Metadata   map[string]any `json:"metadata,omitempty"`
	OccurredAt time.Time      `json:"occurred_at"`
	// SignedAt overrides the delivery signature timestamp when retrying so original OccurredAt stays intact.
	SignedAt time.Time `json:"-"`
}

func defaultAlertHTTPClient() *http.Client {
	return &http.Client{
		Transport: egress.GuardPublicTransport(nil, nil),
		Timeout:   alertHTTPTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func truncateRunes(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	var b strings.Builder
	n := 0
	for _, r := range s {
		if n >= maxRunes {
			break
		}
		b.WriteRune(r)
		n++
	}
	b.WriteString("…")
	return b.String()
}

func escapeSlackMrkdwn(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")
	return r.Replace(s)
}

func sanitizeAlertPayload(p AlertPayload) AlertPayload {
	if p.OccurredAt.IsZero() {
		p.OccurredAt = time.Now().UTC()
	}
	if p.Severity == "" {
		p.Severity = "warning"
	}
	p.Title = truncateRunes(p.Title, alertMaxTitleLen)
	p.Summary = truncateRunes(p.Summary, alertMaxSummLen)
	return p
}

// SendAlertChannel dispatches an alert to Webhook, Slack, Feishu, DingTalk, or Email.
// Webhook/bot requests use SSRF-safe public transport with no redirect following.
// Security invariant: returned errors NEVER contain or wrap *url.Error or target URL path/query credentials.
func SendAlertChannel(
	ctx context.Context,
	client *http.Client,
	mailer Mailer,
	channelType string,
	cfg domain.AlertChannelConfig,
	payload AlertPayload,
) (statusCode int, errClass string, err error) {
	payload = sanitizeAlertPayload(payload)
	signAt := payload.SignedAt
	if signAt.IsZero() {
		signAt = payload.OccurredAt
	}

	if channelType == domain.AlertChannelEmail {
		if mailer == nil {
			return 0, "mailer_unconfigured", fmt.Errorf("%w: mailer_unconfigured", ErrAlertPermanent)
		}
		if len(cfg.Recipients) == 0 {
			return 0, "invalid_config", fmt.Errorf("%w: invalid_config", ErrAlertPermanent)
		}
		body := formatPlainTextAlert(payload)
		subject := fmt.Sprintf("[OpenGent][%s] %s", strings.ToUpper(payload.Severity), payload.Title)
		sent := 0
		failed := 0
		for _, to := range cfg.Recipients {
			if serr := mailer.Send(ctx, Message{To: to, Subject: subject, Body: body}); serr != nil {
				failed++
			} else {
				sent++
			}
		}
		if failed > 0 {
			if sent > 0 {
				// Avoid re-emailing recipients who already received the alert across River retries.
				return 200, "partial_mail_delivery_failed", fmt.Errorf("%w: partial_mail_delivery_failed", ErrAlertPermanent)
			}
			return 0, "mail_delivery_failed", errors.New("alert delivery failed: mail_delivery_failed")
		}
		return 200, "", nil
	}

	if client == nil {
		client = defaultAlertHTTPClient()
	}

	targetURL := cfg.URL
	var rawBody []byte
	extraHeaders := map[string]string{
		"Content-Type": "application/json",
		"User-Agent":   "OpenGent-Alerts/1.0",
	}

	switch channelType {
	case domain.AlertChannelWebhook:
		rawBody, err = json.Marshal(payload)
		if err != nil {
			return 0, "internal", errors.New("alert delivery failed: internal")
		}
		// Apply custom headers first (ignoring reserved X-OpenGent-* prefix), then enforce signing headers.
		for k, v := range cfg.Headers {
			if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(k)), "x-opengent-") {
				extraHeaders[k] = v
			}
		}
		tsStr := strconv.FormatInt(signAt.UTC().Unix(), 10)
		extraHeaders["X-OpenGent-Event"] = payload.EventType
		extraHeaders["X-OpenGent-Timestamp"] = tsStr
		if cfg.Secret != "" {
			extraHeaders["X-OpenGent-Signature"] = "sha256=" + webhookHMAC(cfg.Secret, tsStr, rawBody)
		}

	case domain.AlertChannelSlack:
		escapedTitle := escapeSlackMrkdwn(payload.Title)
		escapedSummary := escapeSlackMrkdwn(payload.Summary)
		text := escapeSlackMrkdwn(formatPlainTextAlert(payload))
		rawBody, err = json.Marshal(map[string]any{
			"text": fmt.Sprintf("*[%s]* %s\n%s", strings.ToUpper(payload.Severity), escapedTitle, escapedSummary),
			"blocks": []map[string]any{
				{
					"type": "section",
					"text": map[string]string{
						"type": "mrkdwn",
						"text": text,
					},
				},
			},
		})
		if err != nil {
			return 0, "internal", errors.New("alert delivery failed: internal")
		}

	case domain.AlertChannelFeishu:
		bodyMap := map[string]any{
			"msg_type": "text",
			"content": map[string]string{
				"text": formatPlainTextAlert(payload),
			},
		}
		if cfg.Secret != "" {
			tsStr := strconv.FormatInt(signAt.UTC().Unix(), 10)
			bodyMap["timestamp"] = tsStr
			bodyMap["sign"] = feishuSign(cfg.Secret, tsStr)
		}
		rawBody, err = json.Marshal(bodyMap)
		if err != nil {
			return 0, "internal", errors.New("alert delivery failed: internal")
		}

	case domain.AlertChannelDingTalk:
		if cfg.Secret != "" {
			u, uerr := url.Parse(targetURL)
			if uerr != nil {
				return 0, "invalid_config", fmt.Errorf("%w: invalid_config", ErrAlertPermanent)
			}
			tsMs := strconv.FormatInt(signAt.UTC().UnixMilli(), 10)
			q := u.Query()
			q.Set("timestamp", tsMs)
			q.Set("sign", dingTalkSign(cfg.Secret, tsMs))
			u.RawQuery = q.Encode()
			targetURL = u.String()
		}
		rawBody, err = json.Marshal(map[string]any{
			"msgtype": "text",
			"text": map[string]string{
				"content": formatPlainTextAlert(payload),
			},
		})
		if err != nil {
			return 0, "internal", errors.New("alert delivery failed: internal")
		}

	default:
		return 0, "invalid_config", fmt.Errorf("%w: invalid_config", ErrAlertPermanent)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(rawBody))
	if err != nil {
		// Never return *url.Error containing webhook/bot tokens in path or query.
		return 0, "invalid_config", fmt.Errorf("%w: invalid_config", ErrAlertPermanent)
	}
	for k, v := range extraHeaders {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req) //nolint:gosec // Uses egress.GuardPublicTransport with redirects disabled
	if err != nil {
		// Security invariant: never return or wrap client.Do's *url.Error (it includes the full URL path & query secrets).
		if errors.Is(err, context.DeadlineExceeded) {
			return 0, "timeout", errors.New("alert delivery failed: timeout")
		}
		return 0, "network_error", errors.New("alert delivery failed: network_error")
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, alertMaxRespBytes))

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return resp.StatusCode, "", nil
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return resp.StatusCode, "auth", fmt.Errorf("%w: auth (HTTP %d)", ErrAlertPermanent, resp.StatusCode)
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		return resp.StatusCode, "rate_limited", fmt.Errorf("alert delivery failed: rate_limited (HTTP %d)", resp.StatusCode)
	}
	return resp.StatusCode, "upstream_http", fmt.Errorf("alert delivery failed: upstream_http (HTTP %d)", resp.StatusCode)
}

func webhookHMAC(secret, timestamp string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(timestamp))
	mac.Write([]byte("."))
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

// Feishu Custom Bot signature: base64(HMAC-SHA256(key = timestamp + "\n" + secret, msg = ""))
func feishuSign(secret, timestamp string) string {
	key := timestamp + "\n" + secret
	mac := hmac.New(sha256.New, []byte(key))
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

// DingTalk Custom Robot signature: base64(HMAC-SHA256(key = secret, msg = timestampMs + "\n" + secret))
func dingTalkSign(secret, timestampMs string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(timestampMs + "\n" + secret))
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

func formatPlainTextAlert(p AlertPayload) string {
	var b strings.Builder
	fmt.Fprintf(&b, "[OpenGent %s] %s\n", strings.ToUpper(p.Severity), p.Title)
	if p.Summary != "" {
		b.WriteString(p.Summary)
		b.WriteString("\n")
	}
	fmt.Fprintf(&b, "Event: %s | Time: %s", p.EventType, p.OccurredAt.UTC().Format(time.RFC3339))
	if len(p.Metadata) > 0 {
		if raw, err := json.Marshal(p.Metadata); err == nil {
			b.WriteString("\nDetails: ")
			b.Write(raw)
		}
	}
	return b.String()
}
