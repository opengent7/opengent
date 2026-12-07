//go:build integration

package test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
)

func TestUsageReport(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)
	memberID := mustUserID(t, c, w.memberA)
	adminID := mustUserID(t, c, w.adminA)
	day := time.Date(2026, 10, 18, 0, 0, 0, 0, time.UTC)
	insA, insB := ids.New(ids.Instance), ids.New(ids.Instance)
	seed := func(project, user, instance, metric string, value float64, at time.Time) {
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
		if _, err := tx.ExecContext(ctx, `INSERT INTO usage_records (id, tenant_id, project_id, user_id, instance_id, target_id,
			instance_class, sandbox_level, metric, value, period_start, period_end)
			VALUES ($1, $2, $3, $4, $5, '', 'standard-2c4g', 'standard', $6, $7, $8, $9)`,
			ids.New(ids.UsageRecord), w.tenantA, project, user, instance, metric, value, at, at.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	seed(w.p1, memberID, insA, "instance_running_seconds", 7200, day.Add(9*time.Hour))
	seed(w.p1, memberID, insA, "vcpu_seconds", 14400, day.Add(9*time.Hour))
	seed(w.p2, adminID, insB, "instance_running_seconds", 3600, day.Add(10*time.Hour))
	seed(w.p2, adminID, insB, "wake_count", 1, day.Add(10*time.Hour))
	seed(w.p2, adminID, insB, "instance_running_seconds", 3600, day.Add(-4*time.Hour))
	report := func(token, query string) response {
		return c.do(http.MethodGet, "/usage/report?"+query, nil, bearer(token), h)
	}
	items := func(r response) map[string]map[string]any {
		out := map[string]map[string]any{}
		for _, it := range r.body["items"].([]any) {
			m := it.(map[string]any)
			out[m["key"].(string)] = m
		}
		return out
	}
	metric := func(row map[string]any, name string) float64 { return row["metrics"].(map[string]any)[name].(float64) }

	r := report(w.adminA, "group_by=project&from=2026-10-18&to=2026-10-18")
	expect(t, r, http.StatusOK, "")
	rows := items(r)
	if len(rows) != 2 || metric(rows[w.p1], "instance_running_seconds") != 7200 || metric(rows[w.p2], "wake_count") != 1 ||
		r.body["items"].([]any)[0].(map[string]any)["key"] != w.p1 || rows[w.p1]["label"] != "p1" {
		t.Fatalf("by project: %v", r.body)
	}
	if tot := r.body["totals"].(map[string]any); tot["instance_running_seconds"].(float64) != 10800 || tot["vcpu_seconds"].(float64) != 14400 {
		t.Fatalf("totals: %v", r.body)
	}
	page := report(w.adminA, "group_by=project&page_size=1&from=2026-10-18&to=2026-10-18")
	expect(t, page, http.StatusOK, "")
	if len(page.body["items"].([]any)) != 1 || page.body["next_page_token"] == nil ||
		page.body["totals"].(map[string]any)["instance_running_seconds"].(float64) != 10800 {
		t.Fatalf("resource pagination: %v", page.body)
	}
	page2 := report(w.adminA, "group_by=project&page_size=1&page_token="+page.body["next_page_token"].(string)+"&from=2026-10-18&to=2026-10-18")
	expect(t, page2, http.StatusOK, "")
	if len(page2.body["items"].([]any)) != 1 || page2.body["next_page_token"] != nil {
		t.Fatalf("resource second page: %v", page2.body)
	}
	if rows := items(report(w.adminA, "group_by=project&from=2026-10-18&to=2026-10-18&tz=Asia/Shanghai")); metric(rows[w.p2], "instance_running_seconds") != 7200 {
		t.Fatalf("time zone: %v", rows)
	}
	if rows := items(report(w.adminA, "group_by=member&from=2026-10-18&to=2026-10-18")); !strings.Contains(rows[memberID]["label"].(string), "@") {
		t.Fatalf("by member: %v", rows)
	}
	if rows := items(report(w.adminA, "group_by=instance&from=2026-10-18&to=2026-10-18")); rows[insA]["label"] != insA {
		t.Fatalf("by instance: %v", rows)
	}
	if rows := items(report(w.adminA, "group_by=instance_class&from=2026-10-18&to=2026-10-18")); len(rows) != 1 || rows["standard-2c4g"] == nil {
		t.Fatalf("by class: %v", rows)
	}

	if rows := items(report(w.memberA, "group_by=project&from=2026-10-18&to=2026-10-18")); len(rows) != 1 || rows[w.p2] == nil {
		t.Fatalf("project admin view: %v", rows)
	}
	expect(t, report(w.memberA, "group_by=project&project_id="+w.p1), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, report(w.auditorA, "group_by=project"), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodGet, "/usage/report?group_by=project", nil, bearer(w.memberB), h), http.StatusNotFound, "NOT_FOUND")

	expect(t, report(w.adminA, "group_by=tenant"), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, report(w.adminA, "group_by=project&from=2026-10-19&to=2026-10-18"), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, report(w.adminA, "group_by=project&from=2025-01-01&to=2026-10-18"), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, report(w.adminA, "group_by=project&tz=Mars/Base"), http.StatusBadRequest, "INVALID_ARGUMENT")

	raw := c.raw(http.MethodGet, "/usage/report/export?group_by=project&from=2026-10-18&to=2026-10-18", bearer(w.adminA), h)
	if raw.status != http.StatusOK || !strings.HasPrefix(raw.header.Get("Content-Type"), "text/csv") ||
		!strings.Contains(raw.header.Get("Content-Disposition"), "usage-project-2026-10-18-2026-10-18.csv") {
		t.Fatalf("export: %d %v", raw.status, raw.header)
	}
	lines := strings.Split(strings.TrimSpace(raw.text), "\n")
	if len(lines) != 3 || !strings.HasPrefix(lines[0], "project,label,instance_running_seconds") || !strings.HasPrefix(lines[1], w.p1+",p1,7200,14400") {
		t.Fatalf("csv: %q", raw.text)
	}
	if auditCount(t, "exportUsageReport", w.tenantA, "success") != 1 {
		t.Fatal("exports must be audited")
	}
}

type rawResponse struct {
	status int
	header http.Header
	text   string
}

func (c *client) raw(method, path string, opts ...opt) rawResponse {
	c.t.Helper()
	req := httptest.NewRequest(method, "/api/v1"+path, nil)
	req.Header.Set("User-Agent", "integration-test")
	for _, o := range opts {
		o(req)
	}
	rec := httptest.NewRecorder()
	c.h.ServeHTTP(rec, req)
	return rawResponse{status: rec.Code, header: rec.Header(), text: rec.Body.String()}
}
