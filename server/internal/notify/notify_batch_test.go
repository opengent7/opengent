package notify

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/i18n"
)

type countingTranslator struct {
	inner translator
	calls atomic.Int64
}

func (c *countingTranslator) T(id string, data map[string]any, prefs ...string) (string, bool) {
	c.calls.Add(1)
	return c.inner.T(id, data, prefs...)
}

type batchCall struct {
	recipients []string
	subject    string
	body       string
}

type recordingBatchMailer struct {
	mu           sync.Mutex
	sendCalls    []Message
	batchCalls   []batchCall
	failGroupIdx map[int]error
	groupCounter int
}

func (m *recordingBatchMailer) Send(_ context.Context, msg Message) error {
	m.mu.Lock()
	m.sendCalls = append(m.sendCalls, msg)
	m.mu.Unlock()
	return nil
}

func (m *recordingBatchMailer) SendMany(_ context.Context, recipients []string, subject, body string) (int, int, error) {
	m.mu.Lock()
	idx := m.groupCounter
	m.groupCounter++
	m.batchCalls = append(m.batchCalls, batchCall{
		recipients: slices.Clone(recipients),
		subject:    subject,
		body:       body,
	})
	err := m.failGroupIdx[idx]
	m.mu.Unlock()
	if err != nil {
		return 0, len(recipients), err
	}
	return len(recipients), 0, nil
}

type partialFailSingleMailer struct {
	mu     sync.Mutex
	sent   []Message
	failTo map[string]error
}

func (m *partialFailSingleMailer) Send(_ context.Context, msg Message) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.failTo[msg.To]; err != nil {
		return err
	}
	m.sent = append(m.sent, msg)
	return nil
}

func TestSendTemplateManyBoundaryMatrix(t *testing.T) {
	t.Parallel()
	tr := i18n.MustNew()

	t.Run("EmptyListIsNoopEvenWhenMailDisabled", func(t *testing.T) {
		t.Parallel()
		ct := &countingTranslator{inner: tr}
		n := New(nil, ct, "https://console.example.test")
		if err := n.SendTemplateMany(t.Context(), nil); err != nil {
			t.Fatalf("SendTemplateMany(nil): %v", err)
		}
		if err := n.SendTemplateMany(t.Context(), []TemplateMessage{}); err != nil {
			t.Fatalf("SendTemplateMany(empty): %v", err)
		}
		if ct.calls.Load() != 0 {
			t.Fatalf("translator calls = %d, want 0", ct.calls.Load())
		}
	})

	t.Run("NilMailerReturnsErrMailDisabled", func(t *testing.T) {
		t.Parallel()
		n := New(nil, tr, "https://console.example.test")
		err := n.SendTemplateMany(t.Context(), []TemplateMessage{{
			To: "a@example.test", Locale: "en-US", Key: "joined",
		}})
		if !errors.Is(err, ErrMailDisabled) {
			t.Fatalf("err = %v, want ErrMailDisabled", err)
		}
	})

	t.Run("MultiLocaleGroupingRendersOncePerLocaleAndMergesIdenticalFallback", func(t *testing.T) {
		t.Parallel()
		ct := &countingTranslator{inner: tr}
		bm := &recordingBatchMailer{}
		n := New(bm, ct, "https://console.example.test")

		shared := map[string]any{"Tenant": "Acme", "URL": "https://console.example.test/", "OwnerApproval": true}
		msgs := make([]TemplateMessage, 0, 120)
		for i := range 120 {
			loc := "en-US"
			switch i % 3 {
			case 1:
				loc = "zh-CN"
			case 2:
				loc = ""
			}
			msgs = append(msgs, TemplateMessage{
				To:     fmt.Sprintf("u%03d@example.test", i),
				Locale: loc,
				Key:    "break_glass_policy_changed",
				Data:   shared,
			})
		}

		if err := n.SendTemplateMany(t.Context(), msgs); err != nil {
			t.Fatalf("SendTemplateMany: %v", err)
		}
		if got := ct.calls.Load(); got != 6 {
			t.Fatalf("translator calls = %d, want 6 (3 raw locales x subject+body)", got)
		}
		if len(bm.sendCalls) != 0 {
			t.Fatalf("unexpected single Send calls = %d", len(bm.sendCalls))
		}
		if len(bm.batchCalls) != 2 {
			t.Fatalf("batch calls = %d, want 2 (en-US + zh-CN/default merged)", len(bm.batchCalls))
		}
		if len(bm.batchCalls[0].recipients) != 40 || len(bm.batchCalls[1].recipients) != 80 {
			t.Fatalf("group recipient counts = [%d, %d], want [40, 80]", len(bm.batchCalls[0].recipients), len(bm.batchCalls[1].recipients))
		}
	})

	t.Run("DistinctDataPerMessageNeverLeaksAcrossRecipients", func(t *testing.T) {
		t.Parallel()
		bm := &recordingBatchMailer{}
		n := New(bm, tr, "https://console.example.test")

		msgs := []TemplateMessage{
			{
				To: "a@example.test", Locale: "en-US", Key: "break_glass_expired",
				Data: map[string]any{"Instance": "inst-alpha", "URL": "https://console.example.test/admin/break-glass/bkg_1"},
			},
			{
				To: "b@example.test", Locale: "en-US", Key: "break_glass_expired",
				Data: map[string]any{"Instance": "inst-beta", "URL": "https://console.example.test/admin/break-glass/bkg_2"},
			},
		}
		if err := n.SendTemplateMany(t.Context(), msgs); err != nil {
			t.Fatalf("SendTemplateMany: %v", err)
		}
		if len(bm.batchCalls) != 2 {
			t.Fatalf("batch calls = %d, want 2", len(bm.batchCalls))
		}
		if !strings.Contains(bm.batchCalls[0].body, "inst-alpha") || strings.Contains(bm.batchCalls[0].body, "inst-beta") {
			t.Fatalf("group 0 body leaked wrong instance: %q", bm.batchCalls[0].body)
		}
		if !strings.Contains(bm.batchCalls[1].body, "inst-beta") || strings.Contains(bm.batchCalls[1].body, "inst-alpha") {
			t.Fatalf("group 1 body leaked wrong instance: %q", bm.batchCalls[1].body)
		}
	})

	t.Run("DistinctMapsWithIdenticalRenderedContentMergeIntoOneBatch", func(t *testing.T) {
		t.Parallel()
		bm := &recordingBatchMailer{}
		n := New(bm, tr, "https://console.example.test")

		msgs := []TemplateMessage{
			{To: "a@example.test", Locale: "en-US", Key: "mcp_endpoint_policy_changed", Data: map[string]any{"Tenant": "Acme", "URL": "https://x", "Enabled": true}},
			{To: "b@example.test", Locale: "en-US", Key: "mcp_endpoint_policy_changed", Data: map[string]any{"Tenant": "Acme", "URL": "https://x", "Enabled": true}},
		}
		if err := n.SendTemplateMany(t.Context(), msgs); err != nil {
			t.Fatalf("SendTemplateMany: %v", err)
		}
		if len(bm.batchCalls) != 1 || !slices.Equal(bm.batchCalls[0].recipients, []string{"a@example.test", "b@example.test"}) {
			t.Fatalf("batch calls = %+v, want 1 merged group", bm.batchCalls)
		}
	})

	t.Run("FallbackSingleMailerPreservesOrderAndPartialFailure", func(t *testing.T) {
		t.Parallel()
		boom := errors.New("mailbox full")
		ct := &countingTranslator{inner: tr}
		sm := &partialFailSingleMailer{failTo: map[string]error{"u2@example.test": boom}}
		n := New(sm, ct, "https://console.example.test")

		shared := map[string]any{"Tenant": "Acme", "URL": "https://console.example.test/", "Enabled": false}
		msgs := []TemplateMessage{
			{To: "u1@example.test", Locale: "en-US", Key: "mcp_endpoint_policy_changed", Data: shared},
			{To: "u2@example.test", Locale: "en-US", Key: "mcp_endpoint_policy_changed", Data: shared},
			{To: "u3@example.test", Locale: "en-US", Key: "mcp_endpoint_policy_changed", Data: shared},
		}
		err := n.SendTemplateMany(t.Context(), msgs)
		if !errors.Is(err, boom) {
			t.Fatalf("err = %v, want %v", err, boom)
		}
		if got := ct.calls.Load(); got != 2 {
			t.Fatalf("translator calls = %d, want 2", got)
		}
		if len(sm.sent) != 2 || sm.sent[0].To != "u1@example.test" || sm.sent[1].To != "u3@example.test" {
			t.Fatalf("delivered = %+v, want u1 and u3", sm.sent)
		}
	})

	t.Run("PartialRenderAndGroupFailureDeliversValidGroupsWithoutLogging", func(t *testing.T) {
		var logs bytes.Buffer
		prev := slog.Default()
		slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
		t.Cleanup(func() { slog.SetDefault(prev) })

		groupBoom := errors.New("smtp 451")
		bm := &recordingBatchMailer{failGroupIdx: map[int]error{0: groupBoom}}
		n := New(bm, tr, "https://console.example.test")

		shared := map[string]any{"Tenant": "Acme", "URL": "https://console.example.test/", "OwnerApproval": true}
		msgs := []TemplateMessage{
			{To: "bad1@example.test", Locale: "en-US", Key: "nonexistent_tpl"},
			{To: "bad2@example.test", Locale: "en-US", Key: "nonexistent_tpl"},
			{To: "en@example.test", Locale: "en-US", Key: "break_glass_policy_changed", Data: shared},
			{To: "zh@example.test", Locale: "zh-CN", Key: "break_glass_policy_changed", Data: shared},
		}
		err := n.SendTemplateMany(t.Context(), msgs)
		if err == nil || !errors.Is(err, groupBoom) || !strings.Contains(err.Error(), "render mail.nonexistent_tpl.subject") {
			t.Fatalf("err = %v, want render + group failure", err)
		}
		if len(bm.batchCalls) != 2 {
			t.Fatalf("batch calls = %d, want 2 (second group still attempted)", len(bm.batchCalls))
		}
		if logs.Len() != 0 {
			t.Fatalf("Notifier must not log directly: %s", logs.String())
		}
	})

	t.Run("PreCanceledContextStopsBeforeMailer", func(t *testing.T) {
		t.Parallel()
		bm := &recordingBatchMailer{}
		n := New(bm, tr, "https://console.example.test")
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		err := n.SendTemplateMany(ctx, []TemplateMessage{{
			To: "a@example.test", Locale: "en-US", Key: "joined",
		}})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if len(bm.batchCalls) != 0 {
			t.Fatalf("batchCalls = %d, want 0", len(bm.batchCalls))
		}
	})

	t.Run("SMTPMailerReusesOneStartTLSConnPerLocale", func(t *testing.T) {
		t.Parallel()
		serverTLS, clientTLS := mustSelfSignedLocalTLS(t)
		srv := startMockStartTLSSMTPServer(t, mockStartTLSOpts{serverTLS: serverTLS, advertiseTLS: true})
		mailer, err := NewSMTPMailer(SMTPConfig{
			Addr:       srv.ln.Addr().String(),
			From:       "OpenGent <noreply@example.test>",
			RequireTLS: true,
			Timeout:    5 * time.Second,
		})
		if err != nil {
			t.Fatal(err)
		}
		mailer.tlsConfig = clientTLS
		n := New(mailer, tr, "https://console.example.test")

		shared := map[string]any{"Tenant": "Acme", "URL": "https://console.example.test/", "OwnerApproval": true}
		msgs := make([]TemplateMessage, 50)
		for i := range msgs {
			loc := "en-US"
			if i%2 == 1 {
				loc = "zh-CN"
			}
			msgs[i] = TemplateMessage{
				To:     fmt.Sprintf("user-%02d@example.test", i),
				Locale: loc,
				Key:    "break_glass_policy_changed",
				Data:   shared,
			}
		}
		if err := n.SendTemplateMany(t.Context(), msgs); err != nil {
			t.Fatalf("SendTemplateMany over STARTTLS: %v", err)
		}
		if got := srv.tcpConns.Load(); got != 2 {
			t.Fatalf("tcpConns = %d, want 2 (1 per locale)", got)
		}
		if got := srv.tlsHandshakes.Load(); got != 2 {
			t.Fatalf("tlsHandshakes = %d, want 2", got)
		}
		if got := srv.totalMsgs.Load(); got != 50 {
			t.Fatalf("totalMsgs = %d, want 50", got)
		}
	})
}

func BenchmarkSendTemplateManySMTP20msDial(b *testing.B) {
	tr := i18n.MustNew()
	shared := map[string]any{"Tenant": "Perf Corp", "URL": "https://console.example.test/", "OwnerApproval": true}
	const recipients = 100
	msgs := make([]TemplateMessage, recipients)
	for i := range recipients {
		loc := "en-US"
		if i%2 == 1 {
			loc = "zh-CN"
		}
		msgs[i] = TemplateMessage{
			To:     fmt.Sprintf("m-%04d@example.test", i),
			Locale: loc,
			Key:    "break_glass_policy_changed",
			Data:   shared,
		}
	}

	b.Run("Before_SendTemplateLoop", func(b *testing.B) {
		srv := startMockDelaySMTPServer(b, 20*time.Millisecond, 0)
		mailer, err := NewSMTPMailer(SMTPConfig{Addr: srv.addr(), From: "noreply@example.test", Timeout: 10 * time.Second})
		if err != nil {
			b.Fatal(err)
		}
		n := New(mailer, tr, "https://console.example.test")
		ctx := b.Context()
		b.ResetTimer()
		for range b.N {
			for _, m := range msgs {
				if err := n.SendTemplate(ctx, m.To, m.Locale, m.Key, m.Data); err != nil {
					b.Fatal(err)
				}
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(srv.handshakes.Load())/float64(b.N), "smtp_conns/op")
	})

	b.Run("After_SendTemplateMany", func(b *testing.B) {
		srv := startMockDelaySMTPServer(b, 20*time.Millisecond, 0)
		mailer, err := NewSMTPMailer(SMTPConfig{Addr: srv.addr(), From: "noreply@example.test", Timeout: 10 * time.Second})
		if err != nil {
			b.Fatal(err)
		}
		n := New(mailer, tr, "https://console.example.test")
		ctx := b.Context()
		b.ResetTimer()
		for range b.N {
			if err := n.SendTemplateMany(ctx, msgs); err != nil {
				b.Fatal(err)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(srv.handshakes.Load())/float64(b.N), "smtp_conns/op")
	})
}
