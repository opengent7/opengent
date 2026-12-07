package notify

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"time"
)

var ErrMailDisabled = errors.New("mail is not configured")

type Notifier struct {
	mailer    Mailer
	tr        translator
	publicURL string
}

type translator interface {
	T(id string, data map[string]any, prefs ...string) (string, bool)
}

func New(mailer Mailer, tr translator, publicURL string) *Notifier {
	return &Notifier{mailer: mailer, tr: tr, publicURL: publicURL}
}

func (n *Notifier) MailEnabled() bool { return n != nil && n.mailer != nil }

type Invitation struct {
	To          string
	Locale      string
	TenantName  string
	InviterName string
	Role        string
	Token       string
	ExpiresAt   time.Time
	Timezone    string
}

// 令牌置于 URL 片段（#）中，避免进入服务端访问日志与 Referer。
func (n *Notifier) SendInvitation(ctx context.Context, inv Invitation) error {
	link := n.link("/admin/invite", url.Values{}) + "#token=" + url.QueryEscape(inv.Token)
	data := map[string]any{
		"TenantName": inv.TenantName, "InviterName": inv.InviterName, "AcceptURL": link,
		"Role": n.role(inv.Role, inv.Locale), "ExpiresAt": formatTime(inv.ExpiresAt, inv.Timezone),
	}
	return n.send(ctx, inv.To, inv.Locale, "mail.invitation", data)
}

type Joined struct {
	To          string
	Locale      string
	TenantName  string
	InviterName string
	Role        string
}

func (n *Notifier) JoinedText(j Joined) (title, body string, err error) {
	data := n.joinedData(j)
	var ok bool
	if title, ok = n.tr.T("notification.joined.title", data, j.Locale); !ok {
		return "", "", fmt.Errorf("render notification.joined.title")
	}
	if body, ok = n.tr.T("notification.joined.body", data, j.Locale); !ok {
		return "", "", fmt.Errorf("render notification.joined.body")
	}
	return title, body, nil
}

func (n *Notifier) SendJoined(ctx context.Context, j Joined) error {
	return n.send(ctx, j.To, j.Locale, "mail.joined", n.joinedData(j))
}

func (n *Notifier) joinedData(j Joined) map[string]any {
	return map[string]any{
		"TenantName": j.TenantName, "InviterName": j.InviterName,
		"Role": n.role(j.Role, j.Locale), "LoginURL": n.link("/admin/login", nil),
	}
}

func (n *Notifier) send(ctx context.Context, to, locale, key string, data map[string]any) error {
	if n.mailer == nil {
		return ErrMailDisabled
	}
	subject, ok := n.tr.T(key+".subject", data, locale)
	if !ok {
		return fmt.Errorf("render %s.subject", key)
	}
	body, ok := n.tr.T(key+".body", data, locale)
	if !ok {
		return fmt.Errorf("render %s.body", key)
	}
	if err := n.mailer.Send(ctx, Message{To: to, Subject: subject, Body: body}); err != nil {
		return fmt.Errorf("send %s: %w", key, err)
	}
	return nil
}

func (n *Notifier) role(role, locale string) string {
	if s, ok := n.tr.T("role."+role, nil, locale); ok {
		return s
	}
	return role
}

func (n *Notifier) link(path string, q url.Values) string {
	u := n.publicURL + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	return u
}

func formatTime(t time.Time, tz string) string {
	loc, err := time.LoadLocation(tz)
	if err != nil || tz == "" {
		loc = time.UTC
	}
	return t.In(loc).Format("2006-01-02 15:04 MST")
}

func (n *Notifier) Render(key, locale string, data map[string]any) (title, body string, err error) {
	var ok bool
	if title, ok = n.tr.T("notification."+key+".title", data, locale); !ok {
		return "", "", fmt.Errorf("render notification.%s.title", key)
	}
	if body, ok = n.tr.T("notification."+key+".body", data, locale); !ok {
		return "", "", fmt.Errorf("render notification.%s.body", key)
	}
	return title, body, nil
}

func (n *Notifier) SendTemplate(ctx context.Context, to, locale, key string, data map[string]any) error {
	return n.send(ctx, to, locale, "mail."+key, data)
}

func (n *Notifier) Link(path string) string { return n.link(path, nil) }

// 验证邮箱所有权，防租户 IdP 抢占他人平台身份。
func (n *Notifier) SendSSOVerification(ctx context.Context, to, locale, tenantName, token string) error {
	return n.send(ctx, to, locale, "mail.sso_verification", map[string]any{
		"TenantName": tenantName, "VerifyURL": n.link("/admin/sso/verify", url.Values{}) + "#token=" + url.QueryEscape(token),
	})
}
