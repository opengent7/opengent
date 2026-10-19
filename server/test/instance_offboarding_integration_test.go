//go:build integration

// 成员离职处理（M4 O1、O2，需求文档 §5.3.5）：管理员归档（立即回收，总是快照）与转移所有权。模拟节点与模拟 Runtime Agent。
package test

import (
	"context"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestInstanceArchiveAndTransfer(t *testing.T) {
	lp := startLifecyclePlatform(t, func(cfg *config.Server) {
		cfg.ObjectStore = config.ObjectStore{
			Endpoint: "objects.example.test", Secure: true, Bucket: "snapshots", AccessKey: "ak", SecretKey: "sk",
			Region: "us-east-1", AddressingStyle: config.AddressingVirtual, PresignTTL: 10 * time.Minute,
		}
	})
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	lp.setupFakeNode(t)

	// 项目 p1 的第二位成员（新所有者）。
	const pw = "offboarding-password-1"
	heir := createUser(t, "heir-"+w.slugA+"@example.com", pw)
	if err := db.WithPlatformScope(context.Background(), func(q *sqlc.Queries) error {
		if _, err := q.CreateMembership(context.Background(), sqlc.CreateMembershipParams{TenantID: w.tenantA, UserID: heir, Role: "member"}); err != nil {
			return err
		}
		_, err := q.AddProjectMember(context.Background(), sqlc.AddProjectMemberParams{ProjectID: w.p1, TenantID: w.tenantA, UserID: heir, Role: "project_member"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	lr := c.login("heir-"+w.slugA+"@example.com", pw)
	expect(t, lr, http.StatusOK, "")
	heirToken := lr.str("access_token")

	r := c.do(http.MethodPost, "/instances", map[string]any{"name": "leaver", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	id := instOf(r)["id"].(string)
	lp.waitState(t, id, "running")
	post := func(token, action string, body any, hdr opt) response {
		return c.do(http.MethodPost, "/instances/"+id+":"+action, body, bearer(token), hdr)
	}

	// 归档：运行中不允许；成员 403；缺少原因 400；其他租户 404。
	expect(t, post(w.adminA, "archive", map[string]any{"reason": "left"}, h), http.StatusConflict, "INVALID_STATE")
	expect(t, post(w.memberA, "stop", nil, h), http.StatusAccepted, "")
	lp.waitState(t, id, "stopped")
	expect(t, post(w.memberA, "archive", map[string]any{"reason": "left"}, h), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, post(w.adminA, "archive", map[string]any{"reason": " "}, h), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, post(w.memberB, "archive", map[string]any{"reason": "left"}, tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")
	r = post(w.adminA, "archive", map[string]any{"reason": "member left"}, h)
	expect(t, r, http.StatusAccepted, "")
	if opOf(r)["type"] != "reclaim" || opOf(r)["snapshot_id"] == nil {
		t.Fatalf("archive response: %v", r.body)
	}
	lp.waitState(t, id, "archived")
	if auditCount(t, "archiveInstance", id, "success") != 1 {
		t.Fatal("archiveInstance must be audited")
	}

	// Two v2 indexes share one pack; an orphan already claimed by GC still counts
	// until its object deletion succeeds. Transfer must move all of this usage.
	ctx := context.Background()
	scope := store.Scope{TenantID: w.tenantA}
	oldOwner := memberIDOf(t, c, w)
	sharedPack, deletingPack := ids.New(ids.Snapshot)+"-pack", ids.New(ids.Snapshot)+"-pack"
	if err := db.WithScopeTx(ctx, scope, func(q *sqlc.Queries, _ pgx.Tx) error {
		for _, pack := range []struct {
			id   string
			size int64
		}{{sharedPack, 100}, {deletingPack, 50}} {
			if err := q.CreateSnapshotPack(ctx, sqlc.CreateSnapshotPackParams{ID: pack.id, TenantID: w.tenantA, ProjectID: w.p1, InstanceID: id, OwnerID: oldOwner, ObjectKey: "packs/" + pack.id, SizeBytes: pack.size}); err != nil {
				return err
			}
		}
		for range 2 {
			snap := ids.New(ids.Snapshot)
			if _, err := q.CreateSnapshot(ctx, sqlc.CreateSnapshotParams{ID: snap, TenantID: w.tenantA, ProjectID: w.p1, InstanceID: id, OwnerID: oldOwner, Type: "manual", ObjectKey: "snapshots/" + snap}); err != nil {
				return err
			}
			if _, err := q.CreateSnapshotPackRef(ctx, sqlc.CreateSnapshotPackRefParams{TenantID: w.tenantA, SnapshotID: snap, PackID: sharedPack}); err != nil {
				return err
			}
			if _, err := q.CompleteSnapshotV2(ctx, sqlc.CompleteSnapshotV2Params{TenantID: w.tenantA, ID: snap, IndexBytes: 10}); err != nil {
				return err
			}
		}
		if _, err := q.LockSnapshotInstance(ctx, sqlc.LockSnapshotInstanceParams{TenantID: w.tenantA, ID: id}); err != nil {
			return err
		}
		packs, err := q.ClaimOrphanSnapshotPacks(ctx, sqlc.ClaimOrphanSnapshotPacksParams{TenantID: w.tenantA, InstanceID: id})
		if err == nil && (len(packs) != 1 || packs[0].ID != deletingPack) {
			t.Fatalf("claimed packs = %+v", packs)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	usage := func(owner string) sqlc.SnapshotUsageRow {
		t.Helper()
		var out sqlc.SnapshotUsageRow
		if err := db.WithScope(ctx, scope, func(q *sqlc.Queries) error {
			var err error
			out, err = q.SnapshotUsage(ctx, sqlc.SnapshotUsageParams{TenantID: w.tenantA, ProjectID: w.p1, OwnerID: owner})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return out
	}
	before := usage(oldOwner)
	if before.MemberBytes < 170 || usage(heir).MemberBytes != 0 {
		t.Fatalf("unexpected initial usage: old=%+v new=%+v", before, usage(heir))
	}

	// 转移：成员 403；新所有者不是项目成员 404；其他租户 404；转给项目成员后原所有者 404、新所有者可以访问与恢复。
	expect(t, post(w.memberA, "transfer", map[string]any{"owner_id": heir}, h), http.StatusForbidden, "PERMISSION_DENIED")
	outsider := createUser(t, "outsider-"+w.slugA+"@example.com", pw)
	expect(t, post(w.adminA, "transfer", map[string]any{"owner_id": outsider}, h), http.StatusNotFound, "NOT_FOUND")
	expect(t, post(w.memberB, "transfer", map[string]any{"owner_id": heir}, tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")
	r = post(w.adminA, "transfer", map[string]any{"owner_id": heir}, h)
	expect(t, r, http.StatusOK, "")
	if r.str("owner_id") != heir {
		t.Fatalf("transfer: %v", r.body)
	}
	if old, moved := usage(oldOwner), usage(heir); old.MemberBytes != 0 || moved.MemberBytes != before.MemberBytes || moved.ProjectBytes != before.ProjectBytes || moved.TenantBytes != before.TenantBytes {
		t.Fatalf("usage after transfer: old=%+v new=%+v before=%+v", old, moved, before)
	}
	t.Run("repair historical pack ownership", func(t *testing.T) {
		migration, err := os.ReadFile("../internal/store/migrations/20261019180000_snapshot_pack_owner.sql")
		if err != nil {
			t.Fatal(err)
		}
		up, _, ok := strings.Cut(string(migration), "-- +goose Down")
		if !ok {
			t.Fatal("migration has no Down boundary")
		}
		if err := db.WithScopeTx(ctx, scope, func(_ *sqlc.Queries, tx pgx.Tx) error {
			// Reproduce the pre-fix state: instance/index ownership moved but packs did not.
			if _, err := tx.Exec(ctx, "UPDATE snapshot_packs SET owner_id = $1 WHERE tenant_id = $2 AND instance_id = $3", oldOwner, w.tenantA, id); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, up)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if old, moved := usage(oldOwner), usage(heir); old.MemberBytes != 0 || moved != before {
			t.Fatalf("usage after migration: old=%+v new=%+v before=%+v", old, moved, before)
		}
	})

	expect(t, c.do(http.MethodGet, "/instances/"+id, nil, bearer(w.memberA), h), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodGet, "/instances/"+id, nil, bearer(heirToken), h), http.StatusOK, "")
	expect(t, c.do(http.MethodGet, "/instances/"+id+"/snapshots", nil, bearer(heirToken), h), http.StatusOK, "")
	if auditCount(t, "transferInstance", id, "success") != 1 {
		t.Fatal("transferInstance must be audited")
	}
	expect(t, post(heirToken, "restore", nil, h), http.StatusAccepted, "")
	lp.waitState(t, id, "running")
	// 运行中的实例不能转移（实例中可能有在线会话）。
	expect(t, post(w.adminA, "transfer", map[string]any{"owner_id": heir}, h), http.StatusConflict, "INVALID_STATE")

	// 同名冲突：原所有者在项目中已有同名实例时 409。
	r = c.do(http.MethodPost, "/instances", map[string]any{"name": "leaver", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	other := instOf(r)["id"].(string)
	lp.waitState(t, other, "running")
	expect(t, post(heirToken, "stop", nil, h), http.StatusAccepted, "")
	lp.waitState(t, id, "stopped")
	expect(t, post(w.adminA, "transfer", map[string]any{"owner_id": memberIDOf(t, c, w)}, h), http.StatusConflict, "CONFLICT")
}

// memberIDOf 返回 memberA 的用户 ID。
func memberIDOf(t *testing.T, c *client, w world) string {
	t.Helper()
	r := c.do(http.MethodGet, "/me", nil, bearer(w.memberA))
	expect(t, r, http.StatusOK, "")
	if u, ok := r.body["user"].(map[string]any); ok {
		return u["id"].(string)
	}
	return r.str("id")
}
