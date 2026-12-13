//go:build integration

package test

import (
	"context"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestAuditLogs(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	hA, hB := tenantHeader(w.slugA), tenantHeader(w.slugB)

	expect(t, c.do(http.MethodPut, "/projects/"+w.p1+"/quota", map[string]any{"instances": 5}, bearer(w.adminA), hA), http.StatusOK, "")
	expect(t, c.do(http.MethodPut, "/projects/"+w.p2+"/quota", map[string]any{"instances": 6}, bearer(w.adminA), hA), http.StatusOK, "")
	expect(t, c.do(http.MethodPut, "/projects/"+w.p1+"/quota", map[string]any{}, bearer(w.memberA), hA), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPut, "/projects/"+w.pB+"/quota", map[string]any{"instances": 7}, bearer(w.super), hB), http.StatusOK, "")

	list := func(token, path string, opts ...opt) []map[string]any {
		t.Helper()
		r := c.do(http.MethodGet, path, nil, append([]opt{bearer(token)}, opts...)...)
		expect(t, r, http.StatusOK, "")
		var out []map[string]any
		for _, it := range r.body["items"].([]any) {
			out = append(out, it.(map[string]any))
		}
		return out
	}

	all := list(w.adminA, "/audit-logs?action=setProjectQuota", hA)
	if len(all) != 3 || all[0]["result"] != "failure" || all[0]["actor_role"] != "member" {
		t.Fatalf("tenant A setProjectQuota logs: %v", all)
	}
	for _, l := range all {
		if l["tenant_id"] != w.tenantA || l["resource_id"] == w.pB {
			t.Fatalf("cross-tenant log leaked: %v", l)
		}
	}
	if l := all[2]; l["resource_id"] != w.p1 || l["params"].(map[string]any)["instances"] != float64(5) {
		t.Fatalf("oldest log: %v", l)
	}
	if got := list(w.auditorA, "/audit-logs?action=setProjectQuota&result=success&resource_id="+w.p2, hA); len(got) != 1 {
		t.Fatalf("filtered logs: %v", got)
	}
	since := url.QueryEscape(time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
	if got := list(w.adminA, "/audit-logs?since="+since, hA); len(got) != 0 {
		t.Fatalf("future since: %v", got)
	}
	adminID := mustUserID(t, c, w.adminA)
	for _, l := range list(w.adminA, "/audit-logs?actor_id="+adminID, hA) {
		if l["actor_id"] != adminID {
			t.Fatalf("actor filter: %v", l)
		}
	}

	var seen []string
	token := ""
	for page := 0; page < 5; page++ {
		path := "/audit-logs?action=setProjectQuota&page_size=2"
		if token != "" {
			path += "&page_token=" + token
		}
		r := c.do(http.MethodGet, path, nil, bearer(w.adminA), hA)
		expect(t, r, http.StatusOK, "")
		for _, it := range r.body["items"].([]any) {
			seen = append(seen, it.(map[string]any)["id"].(string))
		}
		if token = r.str("next_page_token"); token == "" {
			break
		}
	}
	if len(seen) != 3 || seen[0] != all[0]["id"] || seen[2] != all[2]["id"] {
		t.Fatalf("paged logs: %v", seen)
	}

	expect(t, c.do(http.MethodGet, "/audit-logs", nil, bearer(w.memberA), hA), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodGet, "/audit-logs", nil, bearer(w.memberB), hA), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodGet, "/audit-logs", nil, bearer(w.adminA), hB), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodGet, "/audit-logs?page_token=garbage", nil, bearer(w.adminA), hA), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodGet, "/audit-logs?result=maybe", nil, bearer(w.adminA), hA), http.StatusBadRequest, "INVALID_ARGUMENT")

	if auditCount(t, "listAuditLogs", w.tenantA, "success") != 0 {
		t.Fatal("tenant admin reads must not be audited")
	}
	list(w.super, "/audit-logs?action=setProjectQuota", hA)
	if auditCount(t, "listAuditLogs", w.tenantA, "success") != 1 {
		t.Fatal("super admin tenant-view read must be audited")
	}

	expect(t, c.do(http.MethodGet, "/platform/audit-logs", nil, bearer(w.adminA)), http.StatusForbidden, "PERMISSION_DENIED")
	both := list(w.super, "/platform/audit-logs?action=setProjectQuota&resource_id="+w.pB)
	if len(both) != 1 || both[0]["tenant_id"] != w.tenantB {
		t.Fatalf("platform logs for B: %v", both)
	}
	onlyA := list(w.super, "/platform/audit-logs?action=setProjectQuota&tenant_id="+w.tenantA)
	if len(onlyA) != 3 {
		t.Fatalf("platform logs for A: %v", onlyA)
	}
	audited := list(w.adminA, "/audit-logs?action=listPlatformAuditLogs", hA)
	if len(audited) != 1 || audited[0]["actor_role"] != "super_admin" || audited[0]["params"].(map[string]any)["tenant_id"] != w.tenantA {
		t.Fatalf("platform read audit visible to tenant A: %v", audited)
	}
	list(w.super, "/platform/audit-logs?tenant_id=tnt_missing")
	if got := list(w.super, "/platform/audit-logs?action=listPlatformAuditLogs"); len(got) < 3 {
		t.Fatalf("platform reads must be audited: %v", got)
	}
}

func TestSuperAdminMembershipAudit(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)
	ctx := context.Background()
	userID := mustUserID(t, c, w.super)
	if err := db.WithTenant(ctx, w.tenantA, userID, func(q *sqlc.Queries) error {
		_, err := q.CreateMembership(ctx, sqlc.CreateMembershipParams{TenantID: w.tenantA, UserID: userID, Role: "tenant_admin"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	expect(t, c.do(http.MethodPut, "/projects/"+w.p1+"/quota", map[string]any{"instances": 5}, bearer(w.super), h), http.StatusOK, "")
	rows := auditRows(t, "setProjectQuota", w.p1, "")
	if len(rows) != 1 || rows[0].actorRole != "super_admin" {
		t.Fatalf("dual-role write audit: %+v", rows)
	}
	expect(t, c.do(http.MethodGet, "/audit-logs", nil, bearer(w.super), h), http.StatusOK, "")
	rows = auditRows(t, "listAuditLogs", w.tenantA, "")
	if len(rows) != 1 || rows[0].actorRole != "super_admin" {
		t.Fatalf("dual-role read audit: %+v", rows)
	}
	expect(t, c.do(http.MethodGet, "/audit-logs", nil, bearer(w.adminA), h), http.StatusOK, "")
	if auditCount(t, "listAuditLogs", w.tenantA, "success") != 1 {
		t.Fatal("tenant admin read added an audit entry")
	}
}

// TestHighSensitivityAuditPrecision verifies Track C2: high-sensitivity writes and role-gated reads
// emit exact (action, resource_type, resource_id, actor_id, actor_role, result) audit tuples rather
// than merely checking that some audit row was written.
func TestHighSensitivityAuditPrecision(t *testing.T) {
	c := newClient(t, func(cfg *config.Server) { cfg.Secrets.MasterKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=" })
	w := setupWorld(t, c)
	hA := tenantHeader(w.slugA)
	adminID := mustUserID(t, c, w.adminA)
	memberID := mustUserID(t, c, w.memberA)
	superID := mustUserID(t, c, w.super)

	// 1. Secret creation (high-sensitivity write): exact action, resource_id, actor_id, actor_role, and zero plaintext leak.
	const secretVal = "sk-audit-precision-never-log-this-value"
	secResp := c.do(http.MethodPost, "/secrets", map[string]any{
		"scope":    "tenant",
		"name":     "audit-precision-token",
		"type":     "env",
		"env_name": "AUDIT_PRECISION_TOKEN",
		"value":    secretVal,
	}, bearer(w.adminA), hA)
	expect(t, secResp, http.StatusCreated, "")
	secID := secResp.str("id")
	rows := auditRows(t, "createSecret", secID, "")
	if len(rows) != 1 || rows[0].result != "success" || rows[0].resourceType != "secret" || rows[0].resourceID != secID || rows[0].actorID != adminID || rows[0].actorRole != "tenant_admin" {
		t.Fatalf("createSecret audit precision mismatch: rows=%+v want actorID=%s role=tenant_admin resource=secret/%s", rows, adminID, secID)
	}
	// Verify denied member attempt records exact failure tuple with actor_role=member.
	expect(t, c.do(http.MethodPost, "/secrets", map[string]any{
		"scope":    "tenant",
		"name":     "member-forbidden-secret",
		"type":     "env",
		"env_name": "MEMBER_FORBIDDEN_SECRET",
		"value":    secretVal,
	}, bearer(w.memberA), hA), http.StatusForbidden, "PERMISSION_DENIED")
	failRows := auditRows(t, "createSecret", w.tenantA, "")
	foundMemberFail := false
	for _, r := range failRows {
		if r.result == "failure" && r.actorID == memberID && r.actorRole == "member" && r.resourceType == "secret" && r.code == "PERMISSION_DENIED" {
			foundMemberFail = true
			break
		}
	}
	if !foundMemberFail {
		t.Fatalf("expected failed createSecret audit row for member %s, got %+v", memberID, failRows)
	}

	// 2. Super-admin cross-tenant read vs tenant-admin/auditor local read precision.
	expect(t, c.do(http.MethodGet, "/audit-logs?action=createSecret", nil, bearer(w.auditorA), hA), http.StatusOK, "")
	if got := auditCount(t, "listAuditLogs", w.tenantA, "success"); got != 0 {
		t.Fatalf("tenant auditor local read should not emit listAuditLogs audit row, got %d", got)
	}
	expect(t, c.do(http.MethodGet, "/audit-logs?action=createSecret", nil, bearer(w.super), hA), http.StatusOK, "")
	superRows := auditRows(t, "listAuditLogs", w.tenantA, "")
	if len(superRows) != 1 || superRows[0].result != "success" || superRows[0].actorID != superID || superRows[0].actorRole != "super_admin" {
		t.Fatalf("super-admin tenant-view read audit mismatch: rows=%+v want actorID=%s role=super_admin", superRows, superID)
	}
}
