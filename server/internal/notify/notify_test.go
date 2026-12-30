package notify

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/i18n"
)

type capture struct{ msgs []Message }

func (c *capture) Send(_ context.Context, m Message) error {
	c.msgs = append(c.msgs, m)
	return nil
}

type missingTranslation struct{}

func (missingTranslation) T(string, map[string]any, ...string) (string, bool) { return "", false }

type failingMailer struct{ err error }

func (m failingMailer) Send(context.Context, Message) error { return m.err }

func TestNotifierReturnsMailFailureWithoutLogging(t *testing.T) {
	wantErr := errors.New("smtp unavailable")
	for _, tc := range []struct {
		name string
		send func(*Notifier) error
	}{
		{"invitation", func(n *Notifier) error { return n.SendInvitation(t.Context(), Invitation{}) }},
		{"joined", func(n *Notifier) error { return n.SendJoined(t.Context(), Joined{}) }},
		{"template", func(n *Notifier) error {
			return n.SendTemplate(t.Context(), "member@example.com", "en-US", "joined", nil)
		}},
		{"sso verification", func(n *Notifier) error {
			return n.SendSSOVerification(t.Context(), "member@example.com", "en-US", "Tenant", "token")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			logger := slog.Default()
			slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
			t.Cleanup(func() { slog.SetDefault(logger) })
			n := New(failingMailer{err: wantErr}, i18n.MustNew(), "https://opengent.test")
			if err := tc.send(n); !errors.Is(err, wantErr) {
				t.Fatalf("send error = %v, want %v", err, wantErr)
			}
			if logs.Len() != 0 {
				t.Fatalf("returned mail error must be logged only by its caller: %s", logs.String())
			}
		})
	}
}

func TestInvitationMail(t *testing.T) {
	mc := &capture{}
	n := New(mc, i18n.MustNew(), "https://opengent.example.com")
	exp := time.Date(2026, 10, 18, 8, 0, 0, 0, time.UTC)
	cases := []struct{ locale, wantSubject, wantRole string }{
		{"zh-CN", "Acme 邀请你加入 OpenGent", "「成员」"},
		{"en-US", "Acme invited you to OpenGent", "as member"},
	}
	for _, tc := range cases {
		locale, wantSubject := tc.locale, tc.wantSubject
		mc.msgs = nil
		err := n.SendInvitation(context.Background(), Invitation{
			To: "carol@acme.com", Locale: locale, TenantName: "Acme", InviterName: "Alice", Role: "member",
			Token: "ogi_abc+/", ExpiresAt: exp, Timezone: "Asia/Shanghai",
		})
		if err != nil {
			t.Fatal(err)
		}
		m := mc.msgs[0]
		if m.Subject != wantSubject || m.To != "carol@acme.com" {
			t.Fatalf("%s: %+v", locale, m)
		}
		if !strings.Contains(m.Body, "https://opengent.example.com/admin/invite#token=ogi_abc%2B%2F") {
			t.Fatalf("%s: link missing or not escaped:\n%s", locale, m.Body)
		}
		if !strings.Contains(m.Body, "2026-10-18 16:00 CST") {
			t.Fatalf("%s: expiry must be shown in the tenant timezone:\n%s", locale, m.Body)
		}
		if !strings.Contains(m.Body, tc.wantRole) {
			t.Fatalf("%s: role must be rendered in the recipient's language (%q):\n%s", locale, tc.wantRole, m.Body)
		}
	}
}

func TestSendInvitationTimezoneParity(t *testing.T) {
	exp := time.Date(2026, 7, 18, 22, 30, 0, 0, time.UTC)
	cases := []struct {
		name string
		tz   string
	}{
		{name: "empty_defaults_utc", tz: ""},
		{name: "utc", tz: "UTC"},
		{name: "local", tz: "Local"},
		{name: "los_angeles", tz: "America/Los_Angeles"},
		{name: "shanghai", tz: "Asia/Shanghai"},
		{name: "london", tz: "Europe/London"},
		{name: "etc_gmt_plus_5", tz: "Etc/GMT+5"},
		{name: "invalid_mars_falls_back_utc", tz: "Mars/Olympus"},
		{name: "path_traversal_falls_back_utc", tz: "../etc/passwd"},
		{name: "nul_byte_falls_back_utc", tz: "\x00"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			wantLoc, err := time.LoadLocation(tc.tz)
			if err != nil || tc.tz == "" {
				wantLoc = time.UTC
			}
			wantExpiry := exp.In(wantLoc).Format("2006-01-02 15:04 MST")

			mc := &capture{}
			n := New(mc, i18n.MustNew(), "https://opengent.example.com")
			for attempt := range 2 {
				mc.msgs = nil
				if err := n.SendInvitation(t.Context(), Invitation{
					To: "carol@acme.com", Locale: "en-US", TenantName: "Acme", InviterName: "Alice",
					Role: "member", Token: "ogi_tok", ExpiresAt: exp, Timezone: tc.tz,
				}); err != nil {
					t.Fatalf("attempt %d: SendInvitation(%q): %v", attempt, tc.tz, err)
				}
				if len(mc.msgs) != 1 || !strings.Contains(mc.msgs[0].Body, wantExpiry) {
					t.Fatalf("attempt %d: SendInvitation(%q) body missing %q:\n%s", attempt, tc.tz, wantExpiry, mc.msgs[0].Body)
				}
			}
		})
	}
}

func TestMailDisabled(t *testing.T) {
	n := New(nil, i18n.MustNew(), "http://x")
	if err := n.SendJoined(context.Background(), Joined{To: "a@b.c"}); err != ErrMailDisabled {
		t.Fatalf("got %v", err)
	}
	title, body, err := n.JoinedText(Joined{Locale: "zh-CN", TenantName: "Acme", InviterName: "Alice", Role: "tenant_admin"})
	if err != nil {
		t.Fatal(err)
	}
	if title != "你已加入 Acme" || !strings.Contains(body, "租户管理员") {
		t.Fatalf("joined text: %q %q", title, body)
	}
}

func TestSSOVerificationMail(t *testing.T) {
	mc := &capture{}
	n := New(mc, i18n.MustNew(), "https://opengent.example.com")
	if err := n.SendSSOVerification(context.Background(), "alice@acme.com", "en-US", "Acme", "ogv_abc+/"); err != nil {
		t.Fatal(err)
	}
	if len(mc.msgs) != 1 || mc.msgs[0].To != "alice@acme.com" ||
		!strings.Contains(mc.msgs[0].Body, "https://opengent.example.com/admin/sso/verify#token=ogv_abc%2B%2F") {
		t.Fatalf("verification mail: %+v", mc.msgs)
	}
}

func TestNotifierRejectsMissingTemplate(t *testing.T) {
	n := New(&capture{}, missingTranslation{}, "http://x")
	if err := n.SendJoined(context.Background(), Joined{To: "a@b.c", Locale: "en-US"}); err == nil {
		t.Fatal("missing subject template must fail")
	}
	if _, _, err := n.JoinedText(Joined{Locale: "en-US"}); err == nil {
		t.Fatal("missing notification template must fail")
	}
}

func TestComposeRejectsHeaderInjection(t *testing.T) {
	m, err := NewSMTPMailer(SMTPConfig{Addr: "127.0.0.1:1", From: "OpenGent <noreply@example.com>"})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Send(context.Background(), Message{To: "a@b.c", Subject: "x\r\nBcc: evil@x.y"}); err != errHeaderInjection {
		t.Fatalf("got %v", err)
	}
	if err := m.Send(context.Background(), Message{To: "a@b.c\r\nBcc: evil@x.y", Subject: "x"}); err == nil {
		t.Fatal("recipient with a line break must be rejected")
	}
}

func TestSMTPCancelClosesBlockedHandshake(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	accepted := make(chan net.Conn, 1)
	go func() {
		conn, err := ln.Accept()
		if err == nil {
			accepted <- conn
		}
	}()
	m, err := NewSMTPMailer(SMTPConfig{Addr: ln.Addr().String(), From: "OpenGent <noreply@example.com>", Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- m.Send(ctx, Message{To: "a@b.c", Subject: "hello", Body: "body"}) }()
	var conn net.Conn
	select {
	case conn = <-accepted:
		defer func() { _ = conn.Close() }()
	case <-time.After(time.Second):
		t.Fatal("SMTP client did not connect")
	}
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("canceled SMTP send unexpectedly succeeded")
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("canceled SMTP send remained blocked in handshake")
	}
}
