package notify

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"time"

	"github.com/opengent7/opengent/server/internal/pkg/tzcache"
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

func (n *Notifier) SendInvitation(ctx context.Context, inv Invitation) error {
	link := n.Link("/admin/invite") + "#token=" + url.QueryEscape(inv.Token)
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
	return n.Render("joined", j.Locale, n.joinedData(j))
}

func (n *Notifier) SendJoined(ctx context.Context, j Joined) error {
	return n.send(ctx, j.To, j.Locale, "mail.joined", n.joinedData(j))
}

func (n *Notifier) joinedData(j Joined) map[string]any {
	return map[string]any{
		"TenantName": j.TenantName, "InviterName": j.InviterName,
		"Role": n.role(j.Role, j.Locale), "LoginURL": n.Link("/admin/login"),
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

func formatTime(t time.Time, tz string) string {
	loc, err := tzcache.Load(tz)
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

type TemplateMessage struct {
	To     string
	Locale string
	Key    string
	Data   map[string]any
}

type templateRenderKey struct {
	key     string
	locale  string
	dataPtr uintptr
}

type templateRenderResult struct {
	subject string
	body    string
	err     error
}

type renderedMailKey struct {
	key     string
	subject string
	body    string
}

type renderedMailGroup struct {
	key        string
	subject    string
	body       string
	recipients []string
}

func mapDataPointer(data map[string]any) uintptr {
	if len(data) == 0 {
		return 0
	}
	return reflect.ValueOf(data).Pointer()
}

func (n *Notifier) SendTemplate(ctx context.Context, to, locale, key string, data map[string]any) error {
	return n.send(ctx, to, locale, "mail."+key, data)
}

func (n *Notifier) SendTemplateMany(ctx context.Context, msgs []TemplateMessage) error {
	if len(msgs) == 0 {
		return nil
	}
	if n == nil || n.mailer == nil {
		return ErrMailDisabled
	}

	capHint := min(len(msgs), 8)
	renderCache := make(map[templateRenderKey]templateRenderResult, capHint)
	groupIdx := make(map[renderedMailKey]int, capHint)
	groups := make([]renderedMailGroup, 0, capHint)
	var errs []error

	for _, m := range msgs {
		fullKey := "mail." + m.Key
		rk := templateRenderKey{
			key:     fullKey,
			locale:  m.Locale,
			dataPtr: mapDataPointer(m.Data),
		}
		res, cached := renderCache[rk]
		if !cached {
			subject, ok := n.tr.T(fullKey+".subject", m.Data, m.Locale)
			if !ok {
				res.err = fmt.Errorf("render %s.subject", fullKey)
			} else {
				body, ok := n.tr.T(fullKey+".body", m.Data, m.Locale)
				if !ok {
					res.err = fmt.Errorf("render %s.body", fullKey)
				} else {
					res.subject = subject
					res.body = body
				}
			}
			renderCache[rk] = res
			if res.err != nil {
				errs = append(errs, res.err)
				continue
			}
		} else if res.err != nil {
			continue
		}

		mk := renderedMailKey{key: fullKey, subject: res.subject, body: res.body}
		idx, ok := groupIdx[mk]
		if !ok {
			idx = len(groups)
			groupIdx[mk] = idx
			groups = append(groups, renderedMailGroup{
				key:        fullKey,
				subject:    res.subject,
				body:       res.body,
				recipients: make([]string, 0, 1),
			})
		}
		groups[idx].recipients = append(groups[idx].recipients, m.To)
	}

	if bm, ok := n.mailer.(BatchMailer); ok {
		for _, grp := range groups {
			if cerr := ctx.Err(); cerr != nil {
				errs = append(errs, cerr)
				break
			}
			if _, _, err := bm.SendMany(ctx, grp.recipients, grp.subject, grp.body); err != nil {
				errs = append(errs, fmt.Errorf("send %s: %w", grp.key, err))
			}
		}
		return errors.Join(errs...)
	}

	for _, grp := range groups {
		if cerr := ctx.Err(); cerr != nil {
			errs = append(errs, cerr)
			break
		}
		for _, to := range grp.recipients {
			if cerr := ctx.Err(); cerr != nil {
				errs = append(errs, cerr)
				return errors.Join(errs...)
			}
			if err := n.mailer.Send(ctx, Message{To: to, Subject: grp.subject, Body: grp.body}); err != nil {
				errs = append(errs, fmt.Errorf("send %s: %w", grp.key, err))
			}
		}
	}
	return errors.Join(errs...)
}

func (n *Notifier) Link(path string) string { return n.publicURL + path }

func (n *Notifier) SendSSOVerification(ctx context.Context, to, locale, tenantName, token string) error {
	return n.send(ctx, to, locale, "mail.sso_verification", map[string]any{
		"TenantName": tenantName, "VerifyURL": n.Link("/admin/sso/verify") + "#token=" + url.QueryEscape(token),
	})
}
