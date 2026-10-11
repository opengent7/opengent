package notify

import (
	"context"
	"errors"
	"log/slog"
	"net/url"
	"time"

	"github.com/opengent7/opengent/server/internal/i18n"
)

// ErrMailDisabled 表示未配置 SMTP。
var ErrMailDisabled = errors.New("mail is not configured")

// Notifier 渲染本地化文案并发送邮件。未配置 SMTP 时邮件不发送，调用方据此告知用户（例如 email_sent=false）。
type Notifier struct {
	mailer    Mailer
	tr        *i18n.Translator
	publicURL string
	logger    *slog.Logger
}

// New 创建 Notifier。mailer 为 nil 表示未配置邮件；publicURL 是用户访问平台的地址，用于生成链接。
func New(mailer Mailer, tr *i18n.Translator, publicURL string, logger *slog.Logger) *Notifier {
	return &Notifier{mailer: mailer, tr: tr, publicURL: publicURL, logger: logger}
}

// Invitation 是邀请邮件的内容。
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

// SendInvitation 发送邀请邮件。链接指向 Web 端的接受页面，令牌放在 URL 片段（#）中：
// 片段不会发送给服务器，也就不会出现在访问日志与 Referer 中；页面读取后经请求体调用接受接口。
func (n *Notifier) SendInvitation(ctx context.Context, inv Invitation) error {
	link := n.link("/invite", url.Values{}) + "#token=" + url.QueryEscape(inv.Token)
	data := map[string]any{
		"TenantName": inv.TenantName, "InviterName": inv.InviterName, "AcceptURL": link,
		"Role": n.role(inv.Role, inv.Locale), "ExpiresAt": formatTime(inv.ExpiresAt, inv.Timezone),
	}
	return n.send(ctx, inv.To, inv.Locale, "mail.invitation", data)
}

// Joined 是"已加入租户"通知的内容。
type Joined struct {
	To          string
	Locale      string
	TenantName  string
	InviterName string
	Role        string
}

// JoinedText 返回站内通知的标题与正文（按接收人语言渲染）。
func (n *Notifier) JoinedText(j Joined) (title, body string) {
	data := n.joinedData(j)
	title, _ = n.tr.T("notification.joined.title", data, j.Locale)
	body, _ = n.tr.T("notification.joined.body", data, j.Locale)
	return title, body
}

// SendJoined 发送"已加入租户"邮件。
func (n *Notifier) SendJoined(ctx context.Context, j Joined) error {
	return n.send(ctx, j.To, j.Locale, "mail.joined", n.joinedData(j))
}

func (n *Notifier) joinedData(j Joined) map[string]any {
	return map[string]any{
		"TenantName": j.TenantName, "InviterName": j.InviterName,
		"Role": n.role(j.Role, j.Locale), "LoginURL": n.link("/login", nil),
	}
}

func (n *Notifier) send(ctx context.Context, to, locale, key string, data map[string]any) error {
	if n.mailer == nil {
		return ErrMailDisabled
	}
	subject, _ := n.tr.T(key+".subject", data, locale)
	body, _ := n.tr.T(key+".body", data, locale)
	if err := n.mailer.Send(ctx, Message{To: to, Subject: subject, Body: body}); err != nil {
		// 只记录模板键与错误，不记录正文（可能含一次性令牌）。
		n.logger.WarnContext(ctx, "send mail failed", "template", key, "error", err)
		return err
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
