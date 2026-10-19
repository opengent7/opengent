//go:build integration

// 租户数据导出（M5 T2，需求文档 §6.8.2）：租户管理员导出 ZIP（成员、项目、实例元数据、审计日志与清单），成员 403，其他租户
// 404；导出写审计。
package test

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestTenantExport(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	// 产生一条审计：租户管理员修改品牌显示名。
	expect(t, c.do(http.MethodPut, "/tenants/"+w.slugA+"/branding", map[string]any{"display_name": "=Acme"}, bearer(w.adminA)), http.StatusOK, "")

	expect(t, c.do(http.MethodGet, "/tenants/"+w.slugA+"/export", nil, bearer(w.memberA)), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodGet, "/tenants/"+w.slugA+"/export", nil, bearer(w.memberB)), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodGet, "/tenants/"+w.slugA+"/export?from=2025-01-01T00:00:00Z&to=2026-10-19T00:00:00Z", nil, bearer(w.adminA)), http.StatusBadRequest, "INVALID_ARGUMENT")

	raw := c.raw(http.MethodGet, "/tenants/"+w.slugA+"/export", bearer(w.adminA))
	if raw.status != http.StatusOK || raw.header.Get("Content-Type") != "application/zip" ||
		!strings.Contains(raw.header.Get("Content-Disposition"), "opengent-"+w.slugA+"-") {
		t.Fatalf("export: %d %v %s", raw.status, raw.header, raw.text)
	}
	zr, err := zip.NewReader(bytes.NewReader([]byte(raw.text)), int64(len(raw.text)))
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(rc)
		_ = rc.Close()
		files[f.Name] = string(b)
	}
	for _, name := range []string{"members.csv", "projects.csv", "instances.csv", "audit_logs.csv", "manifest.json"} {
		if _, ok := files[name]; !ok {
			t.Fatalf("missing %s in %v", name, files)
		}
	}
	var m struct {
		Slug   string `json:"slug"`
		Counts struct {
			Members   int `json:"members"`
			Projects  int `json:"projects"`
			AuditLogs int `json:"audit_logs"`
		} `json:"counts"`
	}
	if err := json.Unmarshal([]byte(files["manifest.json"]), &m); err != nil || m.Slug != w.slugA || m.Counts.Members < 3 || m.Counts.Projects != 3 || m.Counts.AuditLogs == 0 {
		t.Fatalf("manifest: %+v %v %s", m, err, files["manifest.json"])
	}
	if !strings.HasPrefix(files["members.csv"], "user_id,email,name,role") || !strings.Contains(files["audit_logs.csv"], "setTenantBranding") {
		t.Fatalf("csv contents: %s\n%s", files["members.csv"], files["audit_logs.csv"])
	}
	if auditCountAction(t, "exportTenantData") == 0 {
		t.Fatal("exports must be audited")
	}
}
