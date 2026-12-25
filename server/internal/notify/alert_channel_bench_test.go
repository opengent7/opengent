package notify

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/egress"
)

func BenchmarkDefaultAlertHTTPClient(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		c := defaultAlertHTTPClient()
		if c == nil {
			b.Fatal("nil client")
		}
	}
}

func BenchmarkSendAlertChannel_DefaultClient_SSRFReject(b *testing.B) {
	cfg := domain.AlertChannelConfig{
		URL:    "http://127.0.0.1:1/webhook",
		Secret: "bench-secret",
	}
	payload := AlertPayload{
		ID:         "ald_bench",
		TenantID:   "tnt_bench",
		EventType:  domain.AlertEventBudgetExceeded,
		Severity:   "critical",
		Title:      "Budget exceeded",
		Summary:    "Monthly budget reached 100%",
		OccurredAt: time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC),
	}
	ctx := b.Context()
	b.ReportAllocs()
	for b.Loop() {
		_, _, _ = SendAlertChannel(ctx, nil, nil, domain.AlertChannelWebhook, cfg, payload)
	}
}

func BenchmarkSendAlertChannel_HTTPS_TransportReuse(b *testing.B) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
	}))
	defer srv.Close()

	baseTransport := srv.Client().Transport.(*http.Transport)
	cfg := domain.AlertChannelConfig{
		URL:    srv.URL + "/webhook",
		Secret: "bench-secret",
	}
	payload := AlertPayload{
		ID:         "ald_bench",
		TenantID:   "tnt_bench",
		EventType:  domain.AlertEventBudgetExceeded,
		Severity:   "critical",
		Title:      "Budget exceeded",
		Summary:    "Monthly budget reached 100%",
		OccurredAt: time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC),
	}

	b.Run("per_call_transport", func(b *testing.B) {
		ctx := b.Context()
		b.ReportAllocs()
		for b.Loop() {
			tr := baseTransport.Clone()
			client := &http.Client{
				Transport: egress.GuardTransport(tr, nil),
				Timeout:   alertHTTPTimeout,
				CheckRedirect: func(*http.Request, []*http.Request) error {
					return http.ErrUseLastResponse
				},
			}
			code, _, err := SendAlertChannel(ctx, client, nil, domain.AlertChannelWebhook, cfg, payload)
			if err != nil || code != http.StatusAccepted {
				b.Fatalf("send failed: code=%d err=%v", code, err)
			}
			client.CloseIdleConnections()
		}
	})

	b.Run("shared_transport", func(b *testing.B) {
		tr := baseTransport.Clone()
		tr.MaxIdleConns = 256
		tr.MaxIdleConnsPerHost = 64
		tr.IdleConnTimeout = 90 * time.Second
		client := &http.Client{
			Transport: egress.GuardTransport(tr, nil),
			Timeout:   alertHTTPTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
		defer client.CloseIdleConnections()

		ctx := b.Context()
		b.ReportAllocs()
		for b.Loop() {
			code, _, err := SendAlertChannel(ctx, client, nil, domain.AlertChannelWebhook, cfg, payload)
			if err != nil || code != http.StatusAccepted {
				b.Fatalf("send failed: code=%d err=%v", code, err)
			}
		}
	})
}
