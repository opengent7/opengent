package notify

import (
	"context"
	"io"
	"log/slog"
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

func TestInvitationMail(t *testing.T) {
	mc := &capture{}
	n := New(mc, i18n.MustNew(), "https://opengent.example.com", slog.New(slog.NewTextHandler(io.Discard, nil)))
	exp := time.Date(2026, 10, 18, 8, 0, 0, 0, time.UTC)
	// 有序表：每种语言单独断言自己的主题与角色文案（map 遍历顺序随机，不能在循环外依赖"最后一次"的结果）。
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
		if !strings.Contains(m.Body, "https://opengent.example.com/invite#token=ogi_abc%2B%2F") {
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

func TestMailDisabled(t *testing.T) {
	n := New(nil, i18n.MustNew(), "http://x", slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := n.SendJoined(context.Background(), Joined{To: "a@b.c"}); err != ErrMailDisabled {
		t.Fatalf("got %v", err)
	}
	title, body := n.JoinedText(Joined{Locale: "zh-CN", TenantName: "Acme", InviterName: "Alice", Role: "tenant_admin"})
	if title != "你已加入 Acme" || !strings.Contains(body, "租户管理员") {
		t.Fatalf("joined text: %q %q", title, body)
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
