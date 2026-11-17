//go:build integration

package test

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
)

// 租户自助注册与自助套餐（M5 T4，需求文档 §6.8.2、§6.8.4）。

var signupSeq int

func signupBody(slug, email string) map[string]any {
	return map[string]any{
		"email": email, "name": "Signup User", "password": "signup-password-1", "tenant_name": "Signup " + slug, "tenant_slug": slug,
	}
}

func nextSignupSlug() string {
	signupSeq++
	return fmt.Sprintf("signup-%d-%d", time.Now().UnixNano()%100000, signupSeq)
}

func TestSignupDisabledByDefault(t *testing.T) {
	c := newClient(t, nil)
	r := c.do(http.MethodGet, "/auth/signup-options", nil)
	expect(t, r, http.StatusOK, "")
	if r.str("mode") != "disabled" {
		t.Fatalf("mode: %v", r.body)
	}
	slug := nextSignupSlug()
	expect(t, c.do(http.MethodPost, "/auth/signup", signupBody(slug, slug+"@example.com")), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPost, "/auth/signup:verify", map[string]any{"token": "ogs_x"}), http.StatusForbidden, "PERMISSION_DENIED")
}

func TestSignupOpenEndToEnd(t *testing.T) {
	mp := startMailpit(t)
	c := newClient(t, func(cfg *config.Server) {
		cfg.Mail = config.Mail{SMTPAddr: mp.smtpAddr, From: "OpenGent <noreply@opengent.test>", Timeout: 10 * time.Second}
		cfg.HTTP.PublicURL = "https://opengent.test"
		cfg.Signup.Mode = config.SignupOpen
	})
	w := setupWorld(t, c)
	if r := c.do(http.MethodGet, "/auth/signup-options", nil); r.str("mode") != "open" {
		t.Fatalf("mode: %v", r.body)
	}
	slug := nextSignupSlug()
	email := slug + "@example.com"
	// 校验：弱密码、已被占用的 slug。
	weak := signupBody(slug, email)
	weak["password"] = "short"
	expect(t, c.do(http.MethodPost, "/auth/signup", weak), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPost, "/auth/signup", signupBody(w.slugA, email)), http.StatusConflict, "CONFLICT")

	expect(t, c.do(http.MethodPost, "/auth/signup", signupBody(slug, email)), http.StatusAccepted, "")
	token := mp.token(t, email, "/admin/signup/verify")
	r := c.do(http.MethodPost, "/auth/signup:verify", map[string]any{"token": token})
	expect(t, r, http.StatusOK, "")
	// 与登录相同，Web 端默认以 HttpOnly Cookie 下发 Refresh Token，不出现在响应体中。
	if r.str("status") != "approved" || r.str("tenant_slug") != slug || r.str("access_token") == "" ||
		r.body["refresh_token"] != nil || r.refreshCookie() == "" {
		t.Fatalf("verify: %v", r.body)
	}
	// 新用户是新租户的租户管理员，默认项目已创建。
	access := r.str("access_token")
	tr := c.do(http.MethodGet, "/tenants/"+slug, nil, bearer(access))
	expect(t, tr, http.StatusOK, "")
	projects := c.do(http.MethodGet, "/projects", nil, bearer(access), tenantHeader(slug))
	expect(t, projects, http.StatusOK, "")
	if items, _ := projects.body["items"].([]any); len(items) != 1 {
		t.Fatalf("default project: %v", projects.body)
	}
	expect(t, c.login(email, "signup-password-1"), http.StatusOK, "")
	// 令牌只能使用一次；租户之间互不可见。
	expect(t, c.do(http.MethodPost, "/auth/signup:verify", map[string]any{"token": token}), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodGet, "/tenants/"+w.slugA, nil, bearer(access)), http.StatusNotFound, "NOT_FOUND")
	if n := auditCount(t, "signupTenant", tr.str("id"), "success"); n == 0 {
		t.Fatal("signupTenant must be audited")
	}

	// 已注册的邮箱：同样返回 202，只收到"已有账号"的邮件。
	existing := "admin-" + w.slugA + "@example.com"
	expect(t, c.do(http.MethodPost, "/auth/signup", signupBody(nextSignupSlug(), existing)), http.StatusAccepted, "")
	if mail := mp.waitForMail(t, existing); mail.Subject != "你已经有账号了" {
		t.Fatalf("exists subject: %q", mail.Subject)
	}
}

func TestSignupApprovalFlow(t *testing.T) {
	mp := startMailpit(t)
	c := newClient(t, func(cfg *config.Server) {
		cfg.Mail = config.Mail{SMTPAddr: mp.smtpAddr, From: "OpenGent <noreply@opengent.test>", Timeout: 10 * time.Second}
		cfg.Signup.Mode = config.SignupApproval
	})
	w := setupWorld(t, c)
	submit := func(slug string) (string, string) {
		email := slug + "@example.com"
		expect(t, c.do(http.MethodPost, "/auth/signup", signupBody(slug, email)), http.StatusAccepted, "")
		r := c.do(http.MethodPost, "/auth/signup:verify", map[string]any{"token": mp.token(t, email, "/admin/signup/verify")})
		expect(t, r, http.StatusOK, "")
		if r.str("status") != "pending_approval" || r.body["access_token"] != nil {
			t.Fatalf("verify in approval mode: %v", r.body)
		}
		return email, slug
	}
	okEmail, okSlug := submit(nextSignupSlug())
	badEmail, badSlug := submit(nextSignupSlug())
	// 待审批前不能登录。
	expect(t, c.login(okEmail, "signup-password-1"), http.StatusUnauthorized, "INVALID_CREDENTIALS")

	list := c.do(http.MethodGet, "/signup-requests?status=pending_approval&page_size=100", nil, bearer(w.super))
	expect(t, list, http.StatusOK, "")
	idOf := map[string]string{}
	for _, it := range list.body["items"].([]any) {
		m := it.(map[string]any)
		idOf[m["tenant_slug"].(string)] = m["id"].(string)
	}
	okID, badID := idOf[okSlug], idOf[badSlug]
	if okID == "" || badID == "" {
		t.Fatalf("pending requests: %v", list.body)
	}
	// 超级管理员收到站内通知。
	notes := c.do(http.MethodGet, "/me/notifications", nil, bearer(w.super))
	expect(t, notes, http.StatusOK, "")
	found := false
	for _, it := range notes.body["items"].([]any) {
		if it.(map[string]any)["type"] == "signup.pending" {
			found = true
		}
	}
	if !found {
		t.Fatalf("super admin must be notified: %v", notes.body)
	}
	// 非超级管理员不能列出或审批。
	expect(t, c.do(http.MethodGet, "/signup-requests", nil, bearer(w.adminA)), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPost, "/signup-requests/"+okID+":approve", nil, bearer(w.adminA)), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPost, "/signup-requests/sgr_missing:approve", nil, bearer(w.super)), http.StatusNotFound, "NOT_FOUND")

	r := c.do(http.MethodPost, "/signup-requests/"+okID+":approve", nil, bearer(w.super))
	expect(t, r, http.StatusOK, "")
	if r.str("status") != "approved" || r.str("tenant_id") == "" || r.str("decided_by") == "" {
		t.Fatalf("approve: %v", r.body)
	}
	if n := auditCount(t, "approveSignupRequest", okID, "success"); n != 1 {
		t.Fatalf("approveSignupRequest success audits = %d, want 1", n)
	}
	if mail := mp.waitForMail(t, okEmail); mail.Subject != "租户「Signup "+okSlug+"」的注册已通过" {
		t.Fatalf("approved subject: %q", mail.Subject)
	}
	expect(t, c.login(okEmail, "signup-password-1"), http.StatusOK, "")
	expect(t, c.do(http.MethodPost, "/signup-requests/"+okID+":approve", nil, bearer(w.super)), http.StatusConflict, "INVALID_STATE")

	r = c.do(http.MethodPost, "/signup-requests/"+badID+":reject", map[string]any{"reason": "duplicate company"}, bearer(w.super))
	expect(t, r, http.StatusOK, "")
	if r.str("status") != "rejected" || r.str("reject_reason") != "duplicate company" {
		t.Fatalf("reject: %v", r.body)
	}
	if mail := mp.waitForMail(t, badEmail); mail.Subject != "租户「Signup "+badSlug+"」的注册未通过" {
		t.Fatalf("rejected subject: %q", mail.Subject)
	}
	expect(t, c.login(badEmail, "signup-password-1"), http.StatusUnauthorized, "INVALID_CREDENTIALS")
	expect(t, c.do(http.MethodGet, "/tenants/"+badSlug, nil, bearer(w.super)), http.StatusNotFound, "NOT_FOUND")
}

func TestSignupRateLimit(t *testing.T) {
	c := newClient(t, func(cfg *config.Server) {
		cfg.Signup.Mode = config.SignupOpen
		cfg.Signup.RateLimit = 2
	})
	for i := 0; i < 2; i++ {
		slug := nextSignupSlug()
		expect(t, c.do(http.MethodPost, "/auth/signup", signupBody(slug, slug+"@example.com"), fromIP("203.0.113.7")), http.StatusAccepted, "")
	}
	slug := nextSignupSlug()
	expect(t, c.do(http.MethodPost, "/auth/signup", signupBody(slug, slug+"@example.com"), fromIP("203.0.113.7")),
		http.StatusTooManyRequests, "RATE_LIMITED")
	expect(t, c.do(http.MethodPost, "/auth/signup", signupBody(slug, slug+"@example.com"), fromIP("203.0.113.8")), http.StatusAccepted, "")
}

func TestSelfServicePlanChange(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	ctx := context.Background()
	selfPlan, closedPlan := ids.New(ids.Plan), ids.New(ids.Plan)
	for _, id := range []string{selfPlan, closedPlan} {
		if _, err := db.DB().ExecContext(ctx, `INSERT INTO plans (id, key, name, default_quotas) VALUES ($1, $1, 'Plan', '{}')`, id); err != nil {
			t.Fatal(err)
		}
	}
	r := c.do(http.MethodPatch, "/plans/"+selfPlan, map[string]any{"self_service": true}, bearer(w.super))
	expect(t, r, http.StatusOK, "")
	if r.body["self_service"] != true {
		t.Fatalf("self_service: %v", r.body)
	}

	avail := c.do(http.MethodGet, "/tenants/"+w.slugA+"/available-plans", nil, bearer(w.adminA))
	expect(t, avail, http.StatusOK, "")
	seen := map[string]bool{}
	for _, it := range avail.body["items"].([]any) {
		seen[it.(map[string]any)["id"].(string)] = true
	}
	if !seen[selfPlan] || seen[closedPlan] {
		t.Fatalf("available plans: %v", avail.body)
	}
	expect(t, c.do(http.MethodGet, "/tenants/"+w.slugA+"/available-plans", nil, bearer(w.memberA)), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodGet, "/tenants/"+w.slugB+"/available-plans", nil, bearer(w.adminA)), http.StatusNotFound, "NOT_FOUND")

	expect(t, c.do(http.MethodPost, "/tenants/"+w.slugA+":change-plan", map[string]any{"plan_id": closedPlan}, bearer(w.adminA)),
		http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodPost, "/tenants/"+w.slugA+":change-plan", map[string]any{"plan_id": selfPlan}, bearer(w.memberA)),
		http.StatusForbidden, "PERMISSION_DENIED")
	r = c.do(http.MethodPost, "/tenants/"+w.slugA+":change-plan", map[string]any{"plan_id": selfPlan}, bearer(w.adminA))
	expect(t, r, http.StatusOK, "")
	if r.str("plan_id") != selfPlan {
		t.Fatalf("change plan: %v", r.body)
	}
	expect(t, c.do(http.MethodPost, "/tenants/"+w.slugA+":change-plan", map[string]any{"plan_id": selfPlan}, bearer(w.adminA)),
		http.StatusConflict, "INVALID_STATE")
	if latestAudit(t, "changeTenantPlan", w.tenantA, "success").actorID == "" {
		t.Fatal("changeTenantPlan must be audited")
	}
}
