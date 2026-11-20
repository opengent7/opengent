//go:build integration

// Admin Web 大列表与入口相关接口的集成测试：实例状态计数（getInstanceStats）、租户与租户成员的服务端搜索（q），
// 项目成员的分页与搜索，以及 /me 中的 manages_projects。
package test

import (
	"context"
	"net/http"
	"net/url"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func insertInstanceInState(t *testing.T, tenantID, projectID, ownerID, runtimeVersion, state string) {
	t.Helper()
	id := ids.New(ids.Instance)
	ctx := context.Background()
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if _, err := q.CreateInstance(ctx, sqlc.CreateInstanceParams{
			ID: id, TenantID: tenantID, ProjectID: projectID, OwnerID: ownerID, Name: id, InstanceClass: "standard-2c4g",
			CpuMillis: 1000, MemoryBytes: 2 << 30, DiskBytes: 10 << 30,
			RuntimeVersionID: runtimeVersion, Image: fakeDigestImage(), SandboxLevel: "standard",
		}); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE agent_instances SET state = $2 WHERE id = $1`, id, state)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func userIDOf(t *testing.T, c *client, token string) string {
	t.Helper()
	r := c.do(http.MethodGet, "/me", nil, bearer(token))
	expect(t, r, http.StatusOK, "")
	return r.body["user"].(map[string]any)["id"].(string)
}

func TestInstanceStats(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	rv := useDefaultRuntime(t, c, w.super, fakeDigestImage())
	owner := userIDOf(t, c, w.memberA)
	for _, state := range []string{"running", "running", "stopped", "failed", "purged"} {
		insertInstanceInState(t, w.tenantA, w.p1, owner, rv, state)
	}
	insertInstanceInState(t, w.tenantB, w.pB, userIDOf(t, c, w.memberB), rv, "running")

	stats := func(token, tenant string) response {
		return c.do(http.MethodGet, "/instance-stats", nil, bearer(token), tenantHeader(tenant))
	}
	for _, token := range []string{w.adminA, w.super} {
		r := stats(token, w.slugA)
		expect(t, r, http.StatusOK, "")
		byState := r.body["by_state"].(map[string]any)
		// 已清除的实例不计入；其他租户的实例不计入；没有实例的状态不出现。
		if r.body["total"] != float64(4) || byState["running"] != float64(2) || byState["stopped"] != float64(1) ||
			byState["failed"] != float64(1) || len(byState) != 3 {
			t.Fatalf("instance stats: %v", r.body)
		}
	}
	// 只有能看到全租户实例的角色可以调用；跨租户 404；未认证 401。
	expect(t, stats(w.memberA, w.slugA), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, stats(w.auditorA, w.slugA), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, stats(w.memberB, w.slugA), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodGet, "/instance-stats", nil, tenantHeader(w.slugA)), http.StatusUnauthorized, "UNAUTHENTICATED")

	empty := stats(w.super, w.slugB)
	expect(t, empty, http.StatusOK, "")
	if empty.body["total"] != float64(1) {
		t.Fatalf("tenant B stats: %v", empty.body)
	}
}

func TestTenantSearch(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	search := func(token, q string) response {
		return c.do(http.MethodGet, "/tenants?page_size=200&q="+url.QueryEscape(q), nil, bearer(token))
	}
	listed := func(r response) map[string]bool {
		out := map[string]bool{}
		for _, it := range r.body["items"].([]any) {
			out[it.(map[string]any)["id"].(string)] = true
		}
		return out
	}

	// 按 slug 或名称（不区分大小写）匹配。
	for _, q := range []string{w.slugA, "ACME-"} {
		r := search(w.super, q)
		expect(t, r, http.StatusOK, "")
		got := listed(r)
		if !got[w.tenantA] || got[w.tenantB] {
			t.Fatalf("search %q: %v", q, r.body)
		}
	}
	// LIKE 通配符按字面匹配。
	r := search(w.super, "%")
	expect(t, r, http.StatusOK, "")
	if got := listed(r); got[w.tenantA] || got[w.tenantB] {
		t.Fatalf("wildcard search must match literally: %v", r.body)
	}
	expect(t, search(w.adminA, w.slugA), http.StatusForbidden, "PERMISSION_DENIED")

	// id（可重复）只返回这些租户；status 筛选；include_total 返回符合条件的总数。
	r = c.do(http.MethodGet, "/tenants?id="+w.tenantA+"&id=tnt_missing&include_total=true", nil, bearer(w.super))
	expect(t, r, http.StatusOK, "")
	if got := listed(r); len(got) != 1 || !got[w.tenantA] || r.body["total"] != float64(1) {
		t.Fatalf("tenants by id: %v", r.body)
	}
	r = c.do(http.MethodGet, "/tenants?id="+w.tenantA+"&id="+w.tenantB+"&status=suspended&include_total=true", nil, bearer(w.super))
	expect(t, r, http.StatusOK, "")
	if got := listed(r); len(got) != 0 || r.body["total"] != float64(0) {
		t.Fatalf("status filter: %v", r.body)
	}
	expect(t, c.do(http.MethodGet, "/tenants?status=bogus", nil, bearer(w.super)), http.StatusBadRequest, "INVALID_ARGUMENT")
}

func TestTenantMemberSearch(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	search := func(token, tenant, q string) response {
		return c.do(http.MethodGet, "/tenants/"+tenant+"/members?q="+url.QueryEscape(q), nil, bearer(token))
	}
	emails := func(r response) []string {
		var out []string
		for _, it := range r.body["items"].([]any) {
			out = append(out, it.(map[string]any)["email"].(string))
		}
		return out
	}

	r := search(w.adminA, w.slugA, "AUDITOR-")
	expect(t, r, http.StatusOK, "")
	if got := emails(r); !sameSet(got, "auditor-"+w.slugA+"@example.com") {
		t.Fatalf("member search: %v", got)
	}
	// 其他租户的成员不出现在结果中（memberb 属于租户 B）。
	r = search(w.adminA, w.slugA, "memberb-")
	expect(t, r, http.StatusOK, "")
	if got := emails(r); len(got) != 0 {
		t.Fatalf("cross-tenant member leaked: %v", got)
	}
	r = search(w.adminA, w.slugA, "%")
	expect(t, r, http.StatusOK, "")
	if got := emails(r); len(got) != 0 {
		t.Fatalf("wildcard search must match literally: %v", got)
	}
	expect(t, search(w.super, w.slugA, "admin-"), http.StatusOK, "")
	expect(t, search(w.memberB, w.slugA, "admin-"), http.StatusNotFound, "NOT_FOUND")

	// user_id（可重复）只返回这些成员；其他租户的成员 ID 不返回。
	userID := func(r response) string {
		expect(t, r, http.StatusOK, "")
		return r.body["items"].([]any)[0].(map[string]any)["user_id"].(string)
	}
	auditor := userID(search(w.adminA, w.slugA, "auditor-"))
	member := userID(search(w.adminA, w.slugA, "member-"))
	other := userID(search(w.super, w.slugB, "memberb-"))
	r = c.do(http.MethodGet, "/tenants/"+w.slugA+"/members?user_id="+auditor+"&user_id="+member+"&user_id="+other, nil, bearer(w.memberA))
	expect(t, r, http.StatusOK, "")
	if got := emails(r); !sameSet(got, "auditor-"+w.slugA+"@example.com", "member-"+w.slugA+"@example.com") {
		t.Fatalf("members by id: %v", got)
	}
}

func TestProjectMembersPage(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)
	for _, token := range []string{w.adminA, w.auditorA} {
		expect(t, c.do(http.MethodPost, "/projects/"+w.p1+"/members", map[string]any{"user_id": mustUserID(t, c, token), "role": "project_member"}, bearer(w.adminA), h), http.StatusCreated, "")
	}
	list := func(token, query string) response {
		return c.do(http.MethodGet, "/projects/"+w.p1+"/members?"+query, nil, bearer(token), h)
	}
	ids := func(r response) []string {
		var out []string
		for _, it := range r.body["items"].([]any) {
			out = append(out, it.(map[string]any)["user_id"].(string))
		}
		return out
	}

	// 逐页读取：每页 1 个、按加入时间排序，游标串起全部 3 个成员且不重复。
	var seen []string
	query := "page_size=1"
	for range 5 {
		r := list(w.memberA, query)
		expect(t, r, http.StatusOK, "")
		page := ids(r)
		if len(page) != 1 {
			t.Fatalf("page size 1: %v", page)
		}
		seen = append(seen, page...)
		next, _ := r.body["next_page_token"].(string)
		if next == "" {
			break
		}
		query = "page_size=1&page_token=" + url.QueryEscape(next)
	}
	if len(seen) != 3 || !sameSet(seen, mustUserID(t, c, w.memberA), mustUserID(t, c, w.adminA), mustUserID(t, c, w.auditorA)) {
		t.Fatalf("paged project members: %v", seen)
	}

	r := list(w.memberA, "q="+url.QueryEscape("AUDITOR-"))
	expect(t, r, http.StatusOK, "")
	if got := ids(r); !sameSet(got, mustUserID(t, c, w.auditorA)) {
		t.Fatalf("project member search: %v", got)
	}
	r = list(w.memberA, "q="+url.QueryEscape("%"))
	expect(t, r, http.StatusOK, "")
	if got := ids(r); len(got) != 0 {
		t.Fatalf("wildcard search must match literally: %v", got)
	}
	expect(t, list(w.memberA, "page_token=bogus"), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodGet, "/projects/"+w.p1+"/members", nil, bearer(w.memberB), tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")
}

func TestMeManagesProjects(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)

	// 另一个只是 p1 项目成员的普通成员。
	ctx := context.Background()
	const pw = "authz-password-1"
	email := "plain-" + w.slugA + "@example.com"
	plain := createUser(t, email, pw)
	if err := db.WithPlatformScope(ctx, func(q *sqlc.Queries) error {
		if _, err := q.CreateMembership(ctx, sqlc.CreateMembershipParams{TenantID: w.tenantA, UserID: plain, Role: "member"}); err != nil {
			return err
		}
		_, err := q.AddProjectMember(ctx, sqlc.AddProjectMemberParams{
			ProjectID: w.p1, TenantID: w.tenantA, UserID: plain, Role: "project_member",
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	login := c.login(email, pw)
	expect(t, login, http.StatusOK, "")

	manages := func(token, tenantID string) bool {
		t.Helper()
		r := c.do(http.MethodGet, "/me", nil, bearer(token))
		expect(t, r, http.StatusOK, "")
		for _, it := range r.body["tenants"].([]any) {
			m := it.(map[string]any)
			if m["id"] == tenantID {
				v, ok := m["manages_projects"].(bool)
				if !ok {
					t.Fatalf("manages_projects missing: %v", m)
				}
				return v
			}
		}
		t.Fatalf("tenant %s not in /me", tenantID)
		return false
	}
	for _, tc := range []struct {
		name, token, tenant string
		want                bool
	}{
		{"project admin member", w.memberA, w.tenantA, true},
		{"project admin in other tenant", w.memberB, w.tenantB, true},
		{"plain project member", login.str("access_token"), w.tenantA, false},
		{"tenant admin without projects", w.adminA, w.tenantA, false},
		{"auditor", w.auditorA, w.tenantA, false},
	} {
		if got := manages(tc.token, tc.tenant); got != tc.want {
			t.Errorf("%s: manages_projects = %v, want %v", tc.name, got, tc.want)
		}
	}
}
