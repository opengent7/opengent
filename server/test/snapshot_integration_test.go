//go:build integration

package test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// TestSnapshots 覆盖快照记录接口（M2 S2）：所有者与管理员可以查看和删除，其他人（同项目成员、审计员、其他租户）
// NOT_FOUND；分页；快照大小计入存储配额；正在创建的快照不能删除；带对象的快照在对象存储不可用时保持 deleting 以便重试。
func TestSnapshots(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)
	ctx := context.Background()
	rv := useDefaultRuntime(t, c, w.super, fakeDigestImage())
	memberID := mustUserID(t, c, w.memberA)

	// 同一项目中的另一名成员。
	otherEmail := "other-" + w.slugA + "@example.com"
	otherID := createUser(t, otherEmail, "authz-password-1")
	const gib = int64(1) << 30
	instA, instB := ids.New(ids.Instance), ids.New(ids.Instance)
	snaps := map[string]string{}
	err := db.WithPlatformScope(ctx, func(q *sqlc.Queries) error {
		if _, err := q.CreateMembership(ctx, sqlc.CreateMembershipParams{TenantID: w.tenantA, UserID: otherID, Role: "member"}); err != nil {
			return err
		}
		if _, err := q.AddProjectMember(ctx, sqlc.AddProjectMemberParams{ProjectID: w.p1, TenantID: w.tenantA, UserID: otherID, Role: "project_member"}); err != nil {
			return err
		}
		for _, in := range []struct{ id, tenant, project, owner string }{
			{instA, w.tenantA, w.p1, memberID}, {instB, w.tenantB, w.pB, mustUserID(t, c, w.memberB)},
		} {
			if _, err := q.CreateInstance(ctx, sqlc.CreateInstanceParams{
				ID: in.id, TenantID: in.tenant, ProjectID: in.project, OwnerID: in.owner, Name: "snap", InstanceClass: "standard-2c4g",
				CpuMillis: 1000, MemoryBytes: 2 * gib, DiskBytes: 10 * gib, RuntimeVersionID: rv, Image: fakeDigestImage(), SandboxLevel: "standard",
			}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
	// 每份快照在各自的事务中创建（与生产一致，created_at 各不相同），创建顺序即时间顺序：available（3 GiB，带对象）、failed（无对象）、pending、available（无对象，1 GiB），以及租户 B 的一份。
	for _, s := range []struct {
		name, tenant, project, instance, owner, key, status string
		size                                                int64
	}{
		{"withObject", w.tenantA, w.p1, instA, memberID, "snapshots/" + instA + "/a.tar.zst.enc", "available", 3 * gib},
		{"failed", w.tenantA, w.p1, instA, memberID, "", "failed", 0},
		{"pending", w.tenantA, w.p1, instA, memberID, "", "pending", 0},
		{"plain", w.tenantA, w.p1, instA, memberID, "", "available", gib},
		{"otherTenant", w.tenantB, w.pB, instB, mustUserID(t, c, w.memberB), "", "available", gib},
	} {
		if err := db.WithPlatformScope(ctx, func(q *sqlc.Queries) error {
			r, err := q.CreateSnapshot(ctx, sqlc.CreateSnapshotParams{
				ID: ids.New(ids.Snapshot), TenantID: s.tenant, ProjectID: s.project, InstanceID: s.instance, OwnerID: s.owner,
				Type: "manual", ObjectKey: s.key, RuntimeVersionID: pgtype.Text{String: rv, Valid: true},
				CreatedBy: pgtype.Text{String: s.owner, Valid: true},
			})
			if err != nil {
				return err
			}
			switch s.status {
			case "available":
				_, err = q.CompleteSnapshot(ctx, sqlc.CompleteSnapshotParams{TenantID: s.tenant, ID: r.ID, SizeBytes: s.size})
			case "failed":
				_, err = q.SetSnapshotStatus(ctx, sqlc.SetSnapshotStatusParams{TenantID: s.tenant, ID: r.ID, Status: "failed", Error: "upload interrupted"})
			}
			if err != nil {
				return err
			}
			snaps[s.name] = r.ID
			return nil
		}); err != nil {
			t.Fatalf("seed snapshot %s: %v", s.name, err)
		}
	}
	list := func(token string, query string, opts ...opt) response {
		return c.do(http.MethodGet, "/instances/"+instA+"/snapshots"+query, nil, append([]opt{bearer(token)}, opts...)...)
	}

	t.Run("owner and administrators list the snapshots, newest first", func(t *testing.T) {
		for _, token := range []string{w.memberA, w.adminA} {
			r := list(token, "", h)
			expect(t, r, http.StatusOK, "")
			items, _ := r.body["items"].([]any)
			if len(items) != 4 || items[0].(map[string]any)["id"] != snaps["plain"] || items[3].(map[string]any)["id"] != snaps["withObject"] {
				t.Fatalf("items: %v", r.body)
			}
		}
		r := list(w.memberA, "?page_size=3", h)
		expect(t, r, http.StatusOK, "")
		next := r.str("next_page_token")
		if len(r.body["items"].([]any)) != 3 || next == "" {
			t.Fatalf("first page: %v", r.body)
		}
		r = list(w.memberA, "?page_size=3&page_token="+next, h)
		if items := r.body["items"].([]any); len(items) != 1 || items[0].(map[string]any)["id"] != snaps["withObject"] || r.str("next_page_token") != "" {
			t.Fatalf("second page: %v", r.body)
		}
	})

	t.Run("details never expose the object key or the wrapped data key", func(t *testing.T) {
		r := c.do(http.MethodGet, "/instances/"+instA+"/snapshots/"+snaps["withObject"], nil, bearer(w.memberA), h)
		expect(t, r, http.StatusOK, "")
		if r.str("status") != "available" || r.body["size_bytes"] != float64(3*gib) || r.str("owner_id") != memberID ||
			r.str("runtime_version_id") != rv || r.body["completed_at"] == nil {
			t.Fatalf("snapshot: %v", r.body)
		}
		if raw := r.raw(); strings.Contains(raw, "object_key") || strings.Contains(raw, "a.tar.zst.enc") || strings.Contains(raw, "wrapped") {
			t.Fatalf("internal fields leaked: %s", raw)
		}
		r = c.do(http.MethodGet, "/instances/"+instA+"/snapshots/"+snaps["failed"], nil, bearer(w.memberA), h)
		if r.str("status") != "failed" || r.str("error") != "upload interrupted" {
			t.Fatalf("failed snapshot: %v", r.body)
		}
	})

	t.Run("anyone else gets NOT_FOUND", func(t *testing.T) {
		other := c.login(otherEmail, "authz-password-1")
		expect(t, other, http.StatusOK, "")
		for name, token := range map[string]string{"another project member": other.str("access_token"), "auditor": w.auditorA} {
			if r := list(token, "", h); r.status != http.StatusNotFound {
				t.Errorf("%s: got %d", name, r.status)
			}
			if r := c.do(http.MethodDelete, "/instances/"+instA+"/snapshots/"+snaps["plain"], nil, bearer(token), h); r.status != http.StatusNotFound {
				t.Errorf("%s delete: got %d", name, r.status)
			}
		}
		// 其他租户：以自己的租户访问租户 A 的实例，或用租户 A 的实例路径读取租户 B 的快照。
		expect(t, list(w.memberB, "", tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")
		expect(t, c.do(http.MethodGet, "/instances/"+instA+"/snapshots/"+snaps["otherTenant"], nil, bearer(w.adminA), h), http.StatusNotFound, "NOT_FOUND")
		expect(t, c.do(http.MethodDelete, "/instances/"+instB+"/snapshots/"+snaps["otherTenant"], nil, bearer(w.adminA), h), http.StatusNotFound, "NOT_FOUND")
	})

	storage := func() float64 {
		r := c.do(http.MethodGet, "/tenants/"+w.slugA+"/members/"+memberID+"/quota", nil, bearer(w.adminA))
		expect(t, r, http.StatusOK, "")
		return r.body["usage"].(map[string]any)["disk_bytes"].(float64)
	}
	t.Run("snapshot sizes count toward the storage quota", func(t *testing.T) {
		if got, want := storage(), float64(10*gib+3*gib+gib); got != want {
			t.Fatalf("member storage usage = %v, want %v (instance volume + snapshots)", got, want)
		}
	})

	t.Run("delete", func(t *testing.T) {
		expect(t, c.do(http.MethodDelete, "/instances/"+instA+"/snapshots/"+snaps["pending"], nil, bearer(w.memberA), h), http.StatusConflict, "INVALID_STATE")
		expect(t, c.do(http.MethodDelete, "/instances/"+instA+"/snapshots/"+snaps["plain"], nil, bearer(w.memberA), h), http.StatusNoContent, "")
		expect(t, c.do(http.MethodDelete, "/instances/"+instA+"/snapshots/"+snaps["failed"], nil, bearer(w.adminA), h), http.StatusNoContent, "")
		expect(t, c.do(http.MethodGet, "/instances/"+instA+"/snapshots/"+snaps["plain"], nil, bearer(w.memberA), h), http.StatusNotFound, "NOT_FOUND")
		if got, want := storage(), float64(10*gib+3*gib); got != want {
			t.Fatalf("storage after delete = %v, want %v", got, want)
		}
		for _, id := range []string{snaps["plain"], snaps["failed"]} {
			if n := auditCount(t, "deleteInstanceSnapshot", id, "success"); n != 1 {
				t.Errorf("deleteInstanceSnapshot audits for %s: %d", id, n)
			}
		}
		// 带对象的快照：本测试未配置对象存储，删除对象失败时返回 UNAVAILABLE，记录保持 deleting，可以重试。
		for range 2 {
			expect(t, c.do(http.MethodDelete, "/instances/"+instA+"/snapshots/"+snaps["withObject"], nil, bearer(w.memberA), h), http.StatusServiceUnavailable, "UNAVAILABLE")
		}
		r := c.do(http.MethodGet, "/instances/"+instA+"/snapshots/"+snaps["withObject"], nil, bearer(w.memberA), h)
		if r.str("status") != "deleting" {
			t.Fatalf("status after a failed delete: %v", r.body)
		}
	})

	t.Run("row-level security keeps snapshots inside their tenant", func(t *testing.T) {
		count := func(scope store.Scope) int {
			var n int
			if err := db.WithScopeTx(ctx, scope, func(_ *sqlc.Queries, tx pgx.Tx) error {
				return tx.QueryRow(ctx, `SELECT count(*) FROM snapshots WHERE instance_id = ANY($1)`, []string{instA, instB}).Scan(&n)
			}); err != nil {
				t.Fatal(err)
			}
			return n
		}
		if a, b, none := count(store.Scope{TenantID: w.tenantA}), count(store.Scope{TenantID: w.tenantB}), count(store.Scope{}); a != 2 || b != 1 || none != 0 {
			t.Fatalf("visible snapshots: tenant A %d (want 2), tenant B %d (want 1), no scope %d (want 0)", a, b, none)
		}
		err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries, _ pgx.Tx) error {
			_, err := q.CreateSnapshot(ctx, sqlc.CreateSnapshotParams{
				ID: ids.New(ids.Snapshot), TenantID: w.tenantB, ProjectID: w.pB, InstanceID: instB, OwnerID: memberID, Type: "manual",
			})
			return err
		})
		if err == nil || !strings.Contains(err.Error(), "row-level security") {
			t.Fatalf("cross-tenant insert must be rejected by RLS, got %v", err)
		}
	})
}
