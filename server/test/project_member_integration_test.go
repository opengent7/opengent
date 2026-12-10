//go:build integration

package test

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
)

func TestProjectLifecycle(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	create := func(token string, body map[string]any) response {
		return c.do(http.MethodPost, "/projects", body, bearer(token), tenantHeader(w.slugA))
	}
	action := func(token, project, op string) response {
		return c.do(http.MethodPost, "/projects/"+project+":"+op, nil, bearer(token), tenantHeader(w.slugA))
	}

	r := create(w.adminA, map[string]any{"name": "Web", "slug": "web", "description": "frontend"})
	expect(t, r, http.StatusCreated, "")
	web := r.str("id")
	if r.str("status") != "active" || r.str("description") != "frontend" {
		t.Fatalf("created project: %v", r.body)
	}
	expect(t, create(w.memberA, map[string]any{"name": "X", "slug": "x"}), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, create(w.memberB, map[string]any{"name": "X", "slug": "x"}), http.StatusNotFound, "NOT_FOUND")
	expect(t, create(w.super, map[string]any{"name": "Web 2", "slug": "web"}), http.StatusConflict, "CONFLICT")
	expect(t, create(w.adminA, map[string]any{"name": "Bad", "slug": "Bad Slug"}), http.StatusBadRequest, "INVALID_ARGUMENT")

	// Super admin operating via Tenant View has no membership row in tenant A; creation must succeed without FK failure.
	superProj := create(w.super, map[string]any{"name": "Super Created", "slug": "super-created"})
	expect(t, superProj, http.StatusCreated, "")
	superProjID := superProj.str("id")
	superMembers := c.do(http.MethodGet, "/projects/"+superProjID+"/members", nil, bearer(w.super), tenantHeader(w.slugA))
	expect(t, superMembers, http.StatusOK, "")
	if items, _ := superMembers.body["items"].([]any); len(items) != 0 {
		t.Fatalf("super-admin created project without membership should have 0 members, got %d", len(items))
	}
	expect(t, c.do(http.MethodDelete, "/projects/"+superProjID, nil, bearer(w.super), tenantHeader(w.slugA)), http.StatusNoContent, "")

	ctx := context.Background()
	planID := ids.New(ids.Plan)
	if _, err := db.DB().ExecContext(ctx, `INSERT INTO plans (id, key, name, max_projects) VALUES ($1, $1, 'Small', 5)`, planID); err != nil {
		t.Fatal(err)
	}
	expect(t, c.do(http.MethodPut, "/tenants/"+w.slugA+"/plan", map[string]any{"plan_id": planID, "quota_overrides": map[string]any{}}, bearer(w.super)),
		http.StatusOK, "")
	created := make(chan response, 2)
	go func() { created <- create(w.adminA, map[string]any{"name": "Fifth", "slug": "fifth"}) }()
	go func() { created <- create(w.adminA, map[string]any{"name": "Sixth", "slug": "sixth"}) }()
	a, b := <-created, <-created
	over := a
	if a.status == http.StatusCreated {
		over = b
	} else if b.status != http.StatusCreated {
		t.Fatalf("one concurrent project create must succeed: %v / %v", a.body, b.body)
	}
	expect(t, over, http.StatusUnprocessableEntity, "QUOTA_EXCEEDED")
	if d := over.body["error"].(map[string]any)["details"].(map[string]any); d["limit"] != float64(5) {
		t.Fatalf("quota details: %v", d)
	}

	expect(t, action(w.memberA, w.p2, "archive"), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, action(w.memberB, web, "archive"), http.StatusNotFound, "NOT_FOUND")
	r = action(w.adminA, web, "archive")
	expect(t, r, http.StatusOK, "")
	if r.str("status") != "archived" {
		t.Fatalf("archive: %v", r.body)
	}
	expect(t, action(w.adminA, web, "archive"), http.StatusConflict, "INVALID_STATE")
	expect(t, action(w.super, web, "unarchive"), http.StatusOK, "")
	expect(t, action(w.adminA, web, "unarchive"), http.StatusConflict, "INVALID_STATE")

	expect(t, c.do(http.MethodDelete, "/projects/"+w.p2, nil, bearer(w.memberA), tenantHeader(w.slugA)), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodDelete, "/projects/"+w.p3, nil, bearer(w.memberB), tenantHeader(w.slugA)), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodDelete, "/projects/"+w.p3, nil, bearer(w.adminA), tenantHeader(w.slugA)), http.StatusNoContent, "")
	expect(t, c.do(http.MethodGet, "/projects/"+w.p3, nil, bearer(w.adminA), tenantHeader(w.slugA)), http.StatusNotFound, "NOT_FOUND")

	for action, id := range map[string]string{"createProject": web, "archiveProject": web, "unarchiveProject": web, "deleteProject": w.p3} {
		if n := auditCount(t, action, id, "success"); n != 1 {
			t.Errorf("%s success audits: %d", action, n)
		}
	}
}

func TestProjectMembers(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	auditorID := mustUserID(t, c, w.auditorA)
	memberBID := mustUserID(t, c, w.memberB)
	path := func(project string) string { return "/projects/" + project + "/members" }
	h := tenantHeader(w.slugA)

	projects := c.do(http.MethodGet, "/projects", nil, bearer(w.memberA), h)
	expect(t, projects, http.StatusOK, "")
	for _, item := range projects.body["items"].([]any) {
		p := item.(map[string]any)
		if p["id"] == w.p2 && (p["member_count"] != float64(1) || p["instance_count"] != float64(0)) {
			t.Fatalf("p2 counts: %v", p)
		}
	}
	list := c.do(http.MethodGet, path(w.p2), nil, bearer(w.memberA), h)
	expect(t, list, http.StatusOK, "")
	if items := list.body["items"].([]any); len(items) != 1 || items[0].(map[string]any)["role"] != "project_admin" {
		t.Fatalf("p2 members: %v", items)
	}
	expect(t, c.do(http.MethodGet, path(w.p2), nil, bearer(w.memberB), h), http.StatusNotFound, "NOT_FOUND")

	add := func(token, project, user, role string) response {
		return c.do(http.MethodPost, path(project), map[string]any{"user_id": user, "role": role}, bearer(token), h)
	}
	r := add(w.memberA, w.p2, auditorID, "project_member")
	expect(t, r, http.StatusCreated, "")
	if r.str("user_id") != auditorID || r.str("email") == "" {
		t.Fatalf("added member: %v", r.body)
	}
	expect(t, add(w.memberA, w.p2, auditorID, "project_member"), http.StatusConflict, "CONFLICT")
	expect(t, add(w.memberA, w.p2, memberBID, "project_member"), http.StatusNotFound, "NOT_FOUND")
	expect(t, add(w.memberA, w.p2, auditorID, "owner"), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, add(w.memberA, w.p1, auditorID, "project_member"), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, add(w.memberB, w.p2, auditorID, "project_member"), http.StatusNotFound, "NOT_FOUND")

	expect(t, c.do(http.MethodPatch, path(w.p2)+"/"+auditorID, map[string]any{"role": "project_admin"}, bearer(w.memberA), h), http.StatusNoContent, "")
	expect(t, c.do(http.MethodPatch, "/projects/"+w.p2, map[string]any{"description": "by auditor"}, bearer(w.auditorA), h), http.StatusOK, "")
	expect(t, c.do(http.MethodPatch, path(w.p2)+"/"+ids.New(ids.User), map[string]any{"role": "project_admin"}, bearer(w.memberA), h),
		http.StatusNotFound, "NOT_FOUND")

	expect(t, c.do(http.MethodDelete, path(w.p2)+"/"+auditorID, nil, bearer(w.adminA), h), http.StatusNoContent, "")
	expect(t, c.do(http.MethodGet, "/projects/"+w.p2, nil, bearer(w.auditorA), h), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodDelete, path(w.p2)+"/"+auditorID, nil, bearer(w.adminA), h), http.StatusNotFound, "NOT_FOUND")

	for _, action := range []string{"addProjectMember", "updateProjectMember", "removeProjectMember"} {
		if n := auditCount(t, action, w.p2, "success"); n != 1 {
			t.Errorf("%s success audits: %d", action, n)
		}
	}
}

func TestTenantMembersAndInvitations(t *testing.T) {
	mp := startMailpit(t)
	c := newClient(t, func(cfg *config.Server) {
		cfg.Mail = config.Mail{SMTPAddr: mp.smtpAddr, From: "OpenGent <noreply@opengent.test>", Timeout: 10 * time.Second}
		cfg.HTTP.PublicURL = "https://opengent.test"
	})
	w := setupWorld(t, c)
	members := "/tenants/" + w.slugA + "/members"
	invite := func(token string, body map[string]any) response {
		return c.do(http.MethodPost, members, body, bearer(token))
	}

	list := c.do(http.MethodGet, members, nil, bearer(w.memberA))
	expect(t, list, http.StatusOK, "")
	if n := len(list.body["items"].([]any)); n != 3 {
		t.Fatalf("tenant A members: %d", n)
	}
	expect(t, c.do(http.MethodGet, members, nil, bearer(w.memberB)), http.StatusNotFound, "NOT_FOUND")

	emailB := "memberb-" + w.slugA + "@example.com"
	r := invite(w.adminA, map[string]any{"email": emailB, "role": "member", "project_ids": []string{w.p1}})
	expect(t, r, http.StatusCreated, "")
	if r.str("status") != "joined" || r.body["invitation_token"] != nil {
		t.Fatalf("existing user must join directly: %v", r.body)
	}
	if got := c.do(http.MethodGet, "/projects/"+w.p1, nil, bearer(w.memberB), tenantHeader(w.slugA)); got.status != http.StatusOK {
		t.Fatalf("joined user must see the project: %v", got.body)
	}
	expect(t, invite(w.adminA, map[string]any{"email": emailB, "role": "member"}), http.StatusConflict, "CONFLICT")

	newEmail := "carol-" + w.slugA + "@example.com"
	expect(t, invite(w.memberA, map[string]any{"email": newEmail, "role": "member"}), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPost, "/tenants/"+w.slugB+"/members", map[string]any{"email": newEmail, "role": "member"}, bearer(w.adminA)),
		http.StatusNotFound, "NOT_FOUND")
	expect(t, invite(w.adminA, map[string]any{"email": newEmail, "role": "member", "project_ids": []string{w.pB}}), http.StatusNotFound, "NOT_FOUND")
	expect(t, invite(w.adminA, map[string]any{"email": "nope", "role": "member"}), http.StatusBadRequest, "INVALID_ARGUMENT")

	r = invite(w.adminA, map[string]any{"email": newEmail, "role": "member", "project_ids": []string{w.p1}})
	expect(t, r, http.StatusCreated, "")
	inv := r.body["invitation"].(map[string]any)
	if r.str("status") != "invited" || r.body["email_sent"] != true || r.body["invitation_token"] != nil || inv["email"] != newEmail {
		t.Fatalf("invitation: %v", r.body)
	}
	token := mp.invitationToken(t, newEmail)
	pending := c.do(http.MethodGet, "/tenants/"+w.slugA+"/invitations", nil, bearer(w.adminA))
	if items := pending.body["items"].([]any); len(items) != 1 {
		t.Fatalf("pending invitations: %v", items)
	}
	expect(t, c.do(http.MethodGet, "/tenants/"+w.slugA+"/invitations", nil, bearer(w.memberA)), http.StatusForbidden, "PERMISSION_DENIED")

	p := c.do(http.MethodPost, "/invitations:preview", map[string]any{"token": token})
	expect(t, p, http.StatusOK, "")
	if p.str("tenant_slug") != w.slugA || p.str("email") != newEmail {
		t.Fatalf("preview: %v", p.body)
	}
	expect(t, c.do(http.MethodPost, "/invitations:accept", map[string]any{"token": token, "name": "Carol", "password": "short"}),
		http.StatusBadRequest, "WEAK_PASSWORD")
	acc := c.do(http.MethodPost, "/invitations:accept", map[string]any{"token": token, "name": "Carol", "password": "carol-password-12"})
	expect(t, acc, http.StatusCreated, "")
	if acc.body["account_created"] != true || acc.str("tenant_slug") != w.slugA {
		t.Fatalf("accept: %v", acc.body)
	}
	carol := c.login(newEmail, "carol-password-12")
	expect(t, carol, http.StatusOK, "")
	if got := c.do(http.MethodGet, "/projects", nil, bearer(carol.str("access_token")), tenantHeader(w.slugA)); len(got.body["items"].([]any)) != 1 {
		t.Fatalf("carol projects: %v", got.body)
	}
	used := c.do(http.MethodPost, "/invitations:accept", map[string]any{"token": token, "name": "Carol", "password": "carol-password-12"})
	expect(t, used, http.StatusGone, "INVITATION_INVALID")
	if used.body["error"].(map[string]any)["details"].(map[string]any)["reason"] != "used" {
		t.Fatalf("reason: %v", used.body)
	}
	expect(t, c.do(http.MethodPost, "/invitations:preview", map[string]any{"token": "ogi_nonsense"}), http.StatusGone, "INVITATION_INVALID")

	dave := "dave-" + w.slugA + "@example.com"
	firstResponse := invite(w.adminA, map[string]any{"email": dave, "role": "auditor"})
	expect(t, firstResponse, http.StatusCreated, "")
	if firstResponse.body["invitation_token"] != nil {
		t.Fatalf("first invitation exposed its token: %v", firstResponse.body)
	}
	first := mp.invitationToken(t, dave)
	second := invite(w.adminA, map[string]any{"email": dave, "role": "member"})
	expect(t, second, http.StatusCreated, "")
	if second.body["invitation_token"] != nil {
		t.Fatalf("resent invitation exposed its token: %v", second.body)
	}
	secondToken := mp.invitationToken(t, dave, first)
	expect(t, c.do(http.MethodPost, "/invitations:preview", map[string]any{"token": first}), http.StatusGone, "INVITATION_INVALID")
	expect(t, c.do(http.MethodPost, "/invitations:preview", map[string]any{"token": secondToken}), http.StatusOK, "")
	invID := second.body["invitation"].(map[string]any)["id"].(string)
	expect(t, c.do(http.MethodDelete, "/tenants/"+w.slugA+"/invitations/"+invID, nil, bearer(w.adminA)), http.StatusNoContent, "")
	expect(t, c.do(http.MethodPost, "/invitations:preview", map[string]any{"token": secondToken}), http.StatusGone, "INVITATION_INVALID")
	expect(t, c.do(http.MethodDelete, "/tenants/"+w.slugA+"/invitations/"+invID, nil, bearer(w.adminA)), http.StatusNotFound, "NOT_FOUND")

	eve := "eve-" + w.slugA + "@example.com"
	er := invite(w.adminA, map[string]any{"email": eve, "role": "member"})
	if er.body["invitation_token"] != nil {
		t.Fatalf("expiring invitation exposed its token: %v", er.body)
	}
	eveToken := mp.invitationToken(t, eve)
	execPlatform(t, `UPDATE tenant_invitations SET expires_at = now() - interval '1 minute' WHERE id = $1`,
		er.body["invitation"].(map[string]any)["id"])
	exp := c.do(http.MethodPost, "/invitations:accept", map[string]any{"token": eveToken, "name": "Eve", "password": "eve-password-1234"})
	expect(t, exp, http.StatusGone, "INVITATION_INVALID")
	if exp.body["error"].(map[string]any)["details"].(map[string]any)["reason"] != "expired" {
		t.Fatalf("reason: %v", exp.body)
	}

	if n := auditCount(t, "acceptInvitation", acc.str("user_id"), "success"); n != 0 {
		t.Fatalf("acceptInvitation audit is keyed by invitation, got %d by user", n)
	}
	if n := auditCount(t, "acceptInvitation", inv["id"].(string), "success"); n != 1 {
		t.Fatalf("acceptInvitation success audits: %d", n)
	}
}

func TestUpdateAndDisableTenantMembers(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	adminID, memberID, auditorID := mustUserID(t, c, w.adminA), mustUserID(t, c, w.memberA), mustUserID(t, c, w.auditorA)
	m := func(user string) string { return "/tenants/" + w.slugA + "/members/" + user }

	expect(t, c.do(http.MethodPatch, m(adminID), map[string]any{"role": "member"}, bearer(w.adminA)), http.StatusConflict, "INVALID_STATE")
	expect(t, c.do(http.MethodDelete, m(adminID), nil, bearer(w.adminA)), http.StatusConflict, "INVALID_STATE")

	expect(t, c.do(http.MethodPatch, m(auditorID), map[string]any{"role": "member"}, bearer(w.memberA)), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPatch, m(auditorID), map[string]any{"role": "member"}, bearer(w.memberB)), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodPatch, m(auditorID), map[string]any{"role": "owner"}, bearer(w.adminA)), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPatch, m(ids.New(ids.User)), map[string]any{"role": "member"}, bearer(w.adminA)), http.StatusNotFound, "NOT_FOUND")

	r := c.do(http.MethodPatch, m(memberID), map[string]any{"role": "tenant_admin"}, bearer(w.adminA))
	expect(t, r, http.StatusOK, "")
	if r.str("role") != "tenant_admin" {
		t.Fatalf("promote: %v", r.body)
	}
	expect(t, c.do(http.MethodPatch, m(adminID), map[string]any{"role": "member"}, bearer(w.adminA)), http.StatusOK, "")
	expect(t, c.do(http.MethodPatch, "/tenants/"+w.slugA, map[string]any{"name": "x"}, bearer(w.adminA)), http.StatusForbidden, "PERMISSION_DENIED")

	expect(t, c.do(http.MethodDelete, m(auditorID), nil, bearer(w.memberA)), http.StatusNoContent, "")
	expect(t, c.do(http.MethodGet, "/tenants/"+w.slugA, nil, bearer(w.auditorA)), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodPatch, m(auditorID), map[string]any{"status": "active"}, bearer(w.memberA)), http.StatusOK, "")
	expect(t, c.do(http.MethodGet, "/tenants/"+w.slugA, nil, bearer(w.auditorA)), http.StatusOK, "")

	if n := auditCount(t, "disableTenantMember", auditorID, "success"); n != 1 {
		t.Fatalf("disable audits: %d", n)
	}
	if n := auditCount(t, "updateTenantMember", adminID, "failure"); n != 1 {
		t.Fatalf("last-admin failure audits: %d", n)
	}
}

// 须在平台作用域执行：无作用域时 RLS 会使 UPDATE 静默影响 0 行。
func execPlatform(t *testing.T, stmt string, args ...any) {
	t.Helper()
	ctx := context.Background()
	tx, err := db.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SELECT set_config('app.platform_scope', 'on', true)`); err != nil {
		t.Fatal(err)
	}
	res, err := tx.ExecContext(ctx, stmt, args...)
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		t.Fatalf("%s: affected %d rows, want 1", stmt, n)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func TestConcurrentAdminDemotionKeepsAnAdmin(t *testing.T) {
	c := newClient(t, nil)
	for round := range 5 {
		w := setupWorld(t, c)
		adminID, memberID := mustUserID(t, c, w.adminA), mustUserID(t, c, w.memberA)
		path := func(u string) string { return "/tenants/" + w.slugA + "/members/" + u }
		expect(t, c.do(http.MethodPatch, path(memberID), map[string]any{"role": "tenant_admin"}, bearer(w.adminA)), http.StatusOK, "")

		var wg sync.WaitGroup
		results := make([]response, 2)
		for i, pair := range [][2]string{{w.adminA, memberID}, {w.memberA, adminID}} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				results[i] = c.do(http.MethodPatch, path(pair[1]), map[string]any{"role": "member"}, bearer(pair[0]))
			}()
		}
		wg.Wait()
		ok := 0
		for _, r := range results {
			switch r.status {
			case http.StatusOK:
				ok++
			case http.StatusConflict, http.StatusForbidden:
			default:
				t.Fatalf("round %d: unexpected response %d %v", round, r.status, r.body)
			}
		}
		var admins int
		tx, _ := db.DB().Begin()
		_, _ = tx.Exec(`SELECT set_config('app.platform_scope', 'on', true)`)
		_ = tx.QueryRow(`SELECT count(*) FROM memberships WHERE tenant_id = $1 AND role = 'tenant_admin' AND status = 'active'`, w.tenantA).Scan(&admins)
		_ = tx.Rollback()
		if ok != 1 || admins != 1 {
			t.Fatalf("round %d: %d demotions succeeded, %d admins left (want 1 and 1)", round, ok, admins)
		}
	}
}

func TestAcceptInvitationRateLimitPerIP(t *testing.T) {
	c := newClient(t, func(cfg *config.Server) { cfg.Auth.LoginRateLimit = 3 })
	body := map[string]any{"token": "ogi_does-not-exist", "name": "Mallory", "password": "mallory-password-1"}
	for range 3 {
		expect(t, c.do(http.MethodPost, "/invitations:accept", body, fromIP("198.51.100.31")), http.StatusGone, "INVITATION_INVALID")
	}
	r := c.do(http.MethodPost, "/invitations:accept", body, fromIP("198.51.100.31"))
	expect(t, r, http.StatusTooManyRequests, "RATE_LIMITED")
	if r.header.Get("Retry-After") == "" {
		t.Fatal("rate limited response must carry Retry-After")
	}
	expect(t, c.do(http.MethodPost, "/invitations:accept", body, fromIP("198.51.100.32")), http.StatusGone, "INVITATION_INVALID")
}
