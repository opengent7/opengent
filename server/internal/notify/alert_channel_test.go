package notify

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/domain"
)

type stubMailer struct {
	sent []Message
}

func (m *stubMailer) Send(_ context.Context, msg Message) error {
	m.sent = append(m.sent, msg)
	return nil
}

func TestSendAlertChannelWebhookHMAC(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	var gotSig, gotEvent, gotCustom string
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotSig = r.Header.Get("X-OpenGent-Signature")
		gotEvent = r.Header.Get("X-OpenGent-Event")
		gotCustom = r.Header.Get("X-Team")
		gotBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusAccepted)
	}))
	defer srv.Close()

	code, errClass, err := SendAlertChannel(t.Context(), srv.Client(), nil, domain.AlertChannelWebhook, domain.AlertChannelConfig{
		URL:     srv.URL,
		Secret:  "topsecret",
		Headers: map[string]string{"X-Team": "infra"},
	}, AlertPayload{
		ID:         "ald_1",
		TenantID:   "tnt_1",
		EventType:  domain.AlertEventBudgetExceeded,
		Severity:   "critical",
		Title:      "Monthly budget exceeded",
		Summary:    "Project prj_1 reached 100% budget",
		OccurredAt: now,
	})
	require.NoError(t, err)
	require.Equal(t, http.StatusAccepted, code)
	require.Empty(t, errClass)
	require.Equal(t, domain.AlertEventBudgetExceeded, gotEvent)
	require.Equal(t, "infra", gotCustom)
	require.Equal(t, "sha256="+webhookHMAC("topsecret", "1796817600", gotBody), gotSig)
}

func TestSendAlertChannelFeishuAndDingTalk(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)

	t.Run("feishu", func(t *testing.T) {
		var body map[string]any
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewDecoder(r.Body).Decode(&body)
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()
		code, _, err := SendAlertChannel(t.Context(), srv.Client(), nil, domain.AlertChannelFeishu, domain.AlertChannelConfig{
			URL:    srv.URL,
			Secret: "feishu-sec",
		}, AlertPayload{EventType: domain.AlertEventTest, Title: "Test", OccurredAt: now})
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, code)
		require.Equal(t, "text", body["msg_type"])
		require.Equal(t, feishuSign("feishu-sec", "1796817600"), body["sign"])
	})

	t.Run("dingtalk", func(t *testing.T) {
		var gotTS, gotSign string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotTS = r.URL.Query().Get("timestamp")
			gotSign = r.URL.Query().Get("sign")
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()
		code, _, err := SendAlertChannel(t.Context(), srv.Client(), nil, domain.AlertChannelDingTalk, domain.AlertChannelConfig{
			URL:    srv.URL + "?access_token=abc",
			Secret: "ding-sec",
		}, AlertPayload{EventType: domain.AlertEventTest, Title: "Test", OccurredAt: now})
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, code)
		require.Equal(t, "1796817600000", gotTS)
		require.Equal(t, dingTalkSign("ding-sec", "1796817600000"), gotSign)
	})
}

func TestSendAlertChannelEmail(t *testing.T) {
	t.Parallel()
	m := &stubMailer{}
	code, _, err := SendAlertChannel(t.Context(), nil, m, domain.AlertChannelEmail, domain.AlertChannelConfig{
		Recipients: []string{"ops@example.com", "sec@example.com"},
	}, AlertPayload{
		EventType: domain.AlertEventFailoverExhausted,
		Severity:  "critical",
		Title:     "Failover exhausted",
		Summary:   "All candidates returned 503",
	})
	require.NoError(t, err)
	require.Equal(t, 200, code)
	require.Len(t, m.sent, 2)
	require.Equal(t, "ops@example.com", m.sent[0].To)
	require.Contains(t, m.sent[0].Subject, "Failover exhausted")
}

func TestSendAlertChannelNeverLeaksURLSecretsOnError(t *testing.T) {
	t.Parallel()
	// Start and immediately close a listener to get a guaranteed refused port.
	closedSrv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	closedURL := closedSrv.URL
	closedSrv.Close()

	cases := []struct {
		name      string
		chType    string
		url       string
		secret    string
		forbidden []string
	}{
		{
			name:      "slack path token",
			chType:    domain.AlertChannelSlack,
			url:       closedURL + "/services/T00000000/B00000000/SLACK_SUPER_SECRET_TOKEN",
			forbidden: []string{"SLACK_SUPER_SECRET_TOKEN", "/services/T00000000"},
		},
		{
			name:      "feishu hook token",
			chType:    domain.AlertChannelFeishu,
			url:       closedURL + "/open-apis/bot/v2/hook/FEISHU_SECRET_999",
			forbidden: []string{"FEISHU_SECRET_999", "/open-apis/bot/v2/hook"},
		},
		{
			name:      "dingtalk query access_token and sign",
			chType:    domain.AlertChannelDingTalk,
			url:       closedURL + "/robot/send?access_token=DING_SECRET_777",
			secret:    "ding-hmac-secret",
			forbidden: []string{"DING_SECRET_777", "access_token", "ding-hmac-secret", "sign="},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, errClass, err := SendAlertChannel(t.Context(), closedSrv.Client(), nil, tc.chType, domain.AlertChannelConfig{
				URL:    tc.url,
				Secret: tc.secret,
			}, AlertPayload{
				EventType:  domain.AlertEventBudgetExceeded,
				Severity:   "critical",
				Title:      "Budget exceeded",
				OccurredAt: time.Now().UTC(),
			})
			require.Error(t, err)
			require.Equal(t, "network_error", errClass)
			msg := err.Error()
			for _, secretStr := range tc.forbidden {
				require.NotContains(t, msg, secretStr, "error message must never leak webhook URL credentials/paths/queries")
			}
		})
	}
}

func TestSendAlertChannelHardeningEscapingHeadersAndPermanentError(t *testing.T) {
	t.Parallel()
	eventTime := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	signTime := time.Date(2026, 12, 9, 10, 5, 0, 0, time.UTC)

	t.Run("slack mrkdwn escaping", func(t *testing.T) {
		var body map[string]any
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewDecoder(r.Body).Decode(&body)
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		_, _, err := SendAlertChannel(t.Context(), srv.Client(), nil, domain.AlertChannelSlack, domain.AlertChannelConfig{
			URL: srv.URL,
		}, AlertPayload{
			EventType:  domain.AlertEventBudgetExceeded,
			Severity:   "critical",
			Title:      "Model <!channel> & <https://evil.example|click>",
			Summary:    "Triggered by <@U12345>",
			OccurredAt: eventTime,
		})
		require.NoError(t, err)
		text, _ := body["text"].(string)
		require.NotContains(t, text, "<!channel>")
		require.NotContains(t, text, "<https://evil.example|click>")
		require.Contains(t, text, "&lt;!channel&gt;")
		require.Contains(t, text, "&amp;")
	})

	t.Run("signing headers cannot be overridden and separate SignedAt vs OccurredAt", func(t *testing.T) {
		var gotSig, gotTS string
		var gotBody []byte
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotSig = r.Header.Get("X-OpenGent-Signature")
			gotTS = r.Header.Get("X-OpenGent-Timestamp")
			gotBody, _ = io.ReadAll(r.Body)
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		_, _, err := SendAlertChannel(t.Context(), srv.Client(), nil, domain.AlertChannelWebhook, domain.AlertChannelConfig{
			URL:    srv.URL,
			Secret: "real-secret",
			Headers: map[string]string{
				"X-OpenGent-Signature": "sha256=forged",
				"X-OpenGent-Timestamp": "0",
			},
		}, AlertPayload{
			ID:         "ald_2",
			TenantID:   "tnt_1",
			EventType:  domain.AlertEventProviderCooldown,
			Severity:   "warning",
			Title:      "Cooldown",
			OccurredAt: eventTime,
			SignedAt:   signTime,
		})
		require.NoError(t, err)
		require.Equal(t, "1796810700", gotTS)
		require.Equal(t, "sha256="+webhookHMAC("real-secret", gotTS, gotBody), gotSig)
		var decoded AlertPayload
		require.NoError(t, json.Unmarshal(gotBody, &decoded))
		require.True(t, decoded.OccurredAt.Equal(eventTime))
	})

	t.Run("HTTP 401 returns permanent error", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
		}))
		defer srv.Close()
		code, errClass, err := SendAlertChannel(t.Context(), srv.Client(), nil, domain.AlertChannelWebhook, domain.AlertChannelConfig{
			URL: srv.URL,
		}, AlertPayload{EventType: domain.AlertEventTest, Title: "Test", OccurredAt: eventTime})
		require.Equal(t, http.StatusUnauthorized, code)
		require.Equal(t, "auth", errClass)
		require.True(t, errors.Is(err, ErrAlertPermanent))
	})

	t.Run("partial email failure returns permanent error to avoid duplicate spam on retries", func(t *testing.T) {
		pm := &partialFailMailer{failTo: "bad@example.com"}
		code, errClass, err := SendAlertChannel(t.Context(), nil, pm, domain.AlertChannelEmail, domain.AlertChannelConfig{
			Recipients: []string{"good@example.com", "bad@example.com"},
		}, AlertPayload{EventType: domain.AlertEventBudgetExceeded, Title: "Budget", OccurredAt: eventTime})
		require.Equal(t, http.StatusOK, code)
		require.Equal(t, "partial_mail_delivery_failed", errClass)
		require.True(t, errors.Is(err, ErrAlertPermanent))

		// Total failure stays retryable.
		code, errClass, err = SendAlertChannel(t.Context(), nil, pm, domain.AlertChannelEmail, domain.AlertChannelConfig{
			Recipients: []string{"bad@example.com"},
		}, AlertPayload{EventType: domain.AlertEventBudgetExceeded, Title: "Budget", OccurredAt: eventTime})
		require.Equal(t, 0, code)
		require.Equal(t, "mail_delivery_failed", errClass)
		require.Error(t, err)
		require.False(t, errors.Is(err, ErrAlertPermanent))
	})
}

type partialFailMailer struct {
	failTo string
}

func (m *partialFailMailer) Send(_ context.Context, msg Message) error {
	if msg.To == m.failTo {
		return errors.New("smtp error")
	}
	return nil
}
