//go:build integration

// 通知的端到端集成测试（M1a 任务 A8）：邀请邮件经 SMTP 投递到 Mailpit，按租户语言渲染，
// 收件人凭邮件中的链接接受邀请；已注册用户收到加入邮件与站内通知。
package test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/opengent7/opengent/server/internal/config"
)

// mailpit 是测试用的 SMTP 服务器与收件箱 API。
type mailpit struct {
	smtpAddr string
	apiURL   string
}

func startMailpit(t *testing.T) *mailpit {
	t.Helper()
	ctx := context.Background()
	ctr, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image:        "axllent/mailpit:v1.27",
			ExposedPorts: []string{"1025/tcp", "8025/tcp"},
			WaitingFor:   wait.ForHTTP("/livez").WithPort("8025/tcp").WithStartupTimeout(60 * time.Second),
		},
		Started: true,
	})
	if err != nil {
		t.Fatalf("start mailpit: %v", err)
	}
	t.Cleanup(func() { _ = testcontainers.TerminateContainer(ctr) })
	host, _ := ctr.Host(ctx)
	smtpPort, _ := ctr.MappedPort(ctx, "1025/tcp")
	apiPort, _ := ctr.MappedPort(ctx, "8025/tcp")
	return &mailpit{smtpAddr: fmt.Sprintf("%s:%s", host, smtpPort.Port()), apiURL: fmt.Sprintf("http://%s:%s", host, apiPort.Port())}
}

type mailpitMessage struct {
	Subject string
	Text    string
}

// waitForMail 等待发给 to 的邮件并返回其主题与正文。
func (m *mailpit) waitForMail(t *testing.T, to string) mailpitMessage {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		var list struct {
			Messages []struct {
				ID string
				To []struct{ Address string }
			}
		}
		if getJSON(t, m.apiURL+"/api/v1/messages", &list) {
			for _, msg := range list.Messages {
				for _, r := range msg.To {
					if strings.EqualFold(r.Address, to) {
						var full mailpitMessage
						getJSON(t, m.apiURL+"/api/v1/message/"+msg.ID, &full)
						return full
					}
				}
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("no mail delivered to %s", to)
	return mailpitMessage{}
}

// token waits for a token delivered to the mailbox. previous tokens are ignored so a resend
// must prove that the newly issued token, rather than a stale message, was delivered.
func (m *mailpit) token(t *testing.T, to, path string, previous ...string) string {
	t.Helper()
	skip := make(map[string]bool, len(previous))
	for _, token := range previous {
		skip[token] = true
	}
	pattern := regexp.MustCompile(regexp.QuoteMeta(path) + `#token=([^\s<]+)`)
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		var list struct {
			Messages []struct {
				ID string
				To []struct{ Address string }
			}
		}
		if getJSON(t, m.apiURL+"/api/v1/messages", &list) {
			for _, msg := range list.Messages {
				addressed := false
				for _, recipient := range msg.To {
					addressed = addressed || strings.EqualFold(recipient.Address, to)
				}
				if !addressed {
					continue
				}
				var full mailpitMessage
				if !getJSON(t, m.apiURL+"/api/v1/message/"+msg.ID, &full) {
					continue
				}
				match := pattern.FindStringSubmatch(full.Text)
				if match == nil {
					continue
				}
				token, err := url.QueryUnescape(match[1])
				if err != nil {
					t.Fatalf("decode token from mail: %v", err)
				}
				if !skip[token] {
					return token
				}
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("no new %s token delivered to %s", path, to)
	return ""
}

func (m *mailpit) invitationToken(t *testing.T, to string, previous ...string) string {
	t.Helper()
	return m.token(t, to, "/admin/invite", previous...)
}

func (m *mailpit) ssoToken(t *testing.T, to string, previous ...string) string {
	t.Helper()
	return m.token(t, to, "/admin/sso/verify", previous...)
}

func getJSON(t *testing.T, u string, v any) bool {
	t.Helper()
	resp, err := http.Get(u) //nolint:gosec,noctx // 测试中访问本地容器
	if err != nil {
		return false
	}
	defer func() { _ = resp.Body.Close() }()
	return resp.StatusCode == http.StatusOK && json.NewDecoder(resp.Body).Decode(v) == nil
}

func TestInvitationEmailEndToEnd(t *testing.T) {
	mp := startMailpit(t)
	c := newClient(t, func(cfg *config.Server) {
		cfg.Mail = config.Mail{SMTPAddr: mp.smtpAddr, From: "OpenGent <noreply@opengent.test>", Timeout: 10 * time.Second}
		cfg.HTTP.PublicURL = "https://opengent.test"
	})
	w := setupWorld(t, c)
	// 租户默认语言改为英文：邀请邮件按租户语言渲染。
	expect(t, c.do(http.MethodPatch, "/tenants/"+w.slugA, map[string]any{"name": "Acme Labs", "default_locale": "en-US"}, bearer(w.adminA)),
		http.StatusOK, "")

	email := "frank-" + w.slugA + "@example.com"
	r := c.do(http.MethodPost, "/tenants/"+w.slugA+"/members",
		map[string]any{"email": email, "role": "member", "project_ids": []string{w.p1}}, bearer(w.adminA))
	expect(t, r, http.StatusCreated, "")
	if r.body["email_sent"] != true || r.body["invitation_token"] != nil {
		t.Fatalf("email must be sent without exposing its token: %v", r.body)
	}
	mail := mp.waitForMail(t, email)
	if mail.Subject != "Acme Labs invited you to OpenGent" {
		t.Fatalf("subject: %q", mail.Subject)
	}
	token := mp.invitationToken(t, email)
	if !strings.Contains(mail.Text, "as member") {
		t.Fatalf("role must be rendered in English:\n%s", mail.Text)
	}

	// 收件人凭邮件中的链接接受邀请，然后登录。
	expect(t, c.do(http.MethodPost, "/invitations:accept", map[string]any{"token": token, "name": "Frank", "password": "frank-password-12"}),
		http.StatusCreated, "")
	expect(t, c.login(email, "frank-password-12"), http.StatusOK, "")
}

func TestJoinedEmailAndInAppNotification(t *testing.T) {
	mp := startMailpit(t)
	c := newClient(t, func(cfg *config.Server) {
		cfg.Mail = config.Mail{SMTPAddr: mp.smtpAddr, From: "OpenGent <noreply@opengent.test>", Timeout: 10 * time.Second}
	})
	w := setupWorld(t, c)
	emailB := "memberb-" + w.slugA + "@example.com"
	r := c.do(http.MethodPost, "/tenants/"+w.slugA+"/members", map[string]any{"email": emailB, "role": "member"}, bearer(w.adminA))
	expect(t, r, http.StatusCreated, "")
	if r.str("status") != "joined" || r.body["email_sent"] != true {
		t.Fatalf("joined: %v", r.body)
	}
	// 租户默认语言是 zh-CN，用户未设置语言：中文。
	if mail := mp.waitForMail(t, emailB); mail.Subject != "你已加入 "+w.slugA {
		t.Fatalf("joined subject: %q", mail.Subject)
	}

	list := c.do(http.MethodGet, "/me/notifications", nil, bearer(w.memberB))
	expect(t, list, http.StatusOK, "")
	items := list.body["items"].([]any)
	if len(items) != 1 || list.body["unread_count"] != float64(1) {
		t.Fatalf("notifications: %v", list.body)
	}
	n := items[0].(map[string]any)
	if n["type"] != "member.joined" || n["title"] != "你已加入 "+w.slugA || n["tenant_id"] != w.tenantA {
		t.Fatalf("notification: %v", n)
	}
	id := n["id"].(string)
	// 他人的通知：404。
	expect(t, c.do(http.MethodPost, "/me/notifications/"+id+":read", nil, bearer(w.memberA)), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodPost, "/me/notifications/"+id+":read", nil, bearer(w.memberB)), http.StatusNoContent, "")
	unread := c.do(http.MethodGet, "/me/notifications?unread_only=true", nil, bearer(w.memberB))
	if len(unread.body["items"].([]any)) != 0 || unread.body["unread_count"] != float64(0) {
		t.Fatalf("after read: %v", unread.body)
	}
	expect(t, c.do(http.MethodPost, "/me/notifications:read-all", nil, bearer(w.memberB)), http.StatusNoContent, "")
	// memberA 看不到 memberB 的通知。
	if got := c.do(http.MethodGet, "/me/notifications", nil, bearer(w.memberA)); len(got.body["items"].([]any)) != 0 {
		t.Fatalf("notifications leaked to another user: %v", got.body)
	}
}

func TestInviteWithoutMailConfigured(t *testing.T) {
	c := newClient(t, nil) // 测试默认配置不含 SMTP
	w := setupWorld(t, c)
	r := c.do(http.MethodPost, "/tenants/"+w.slugA+"/members", map[string]any{"email": "nomail-" + w.slugA + "@example.com", "role": "member"}, bearer(w.adminA))
	expect(t, r, http.StatusCreated, "")
	if r.body["email_sent"] != false || r.body["invitation_token"] != nil {
		t.Fatalf("without SMTP the invitation is created but its token stays private: %v", r.body)
	}
}
