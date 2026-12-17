//go:build integration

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

	expect(t, post(w.memberA, "transfer", map[string]any{"owner_id": heir}, h), http.StatusForbidden, "PERMISSION_DENIED")

	// AUTHZ-03: 管理员不可将他人实例转给自己，也不可在原所有者仍为项目活跃成员时强行转移。
	adminID := userIDOf(t, c, w.adminA)
	selfResp := post(w.adminA, "transfer", map[string]any{"owner_id": adminID}, h)
	expect(t, selfResp, http.StatusForbidden, "PERMISSION_DENIED")
	if got := errorDetailString(selfResp, "reason"); got != "self_transfer_forbidden" {
		t.Fatalf("self transfer reason = %q, want self_transfer_forbidden (body=%v)", got, selfResp.body)
	}
	activeResp := post(w.adminA, "transfer", map[string]any{"owner_id": heir}, h)
	expect(t, activeResp, http.StatusForbidden, "PERMISSION_DENIED")
	if got := errorDetailString(activeResp, "reason"); got != "active_owner_transfer_forbidden" {
		t.Fatalf("active owner transfer reason = %q, want active_owner_transfer_forbidden (body=%v)", got, activeResp.body)
	}

	// 将原所有者移出项目后再执行离职交接转移。
	expect(t, c.do(http.MethodDelete, "/projects/"+w.p1+"/members/"+oldOwner, nil, bearer(w.adminA), h), http.StatusNoContent, "")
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
	expect(t, post(w.adminA, "transfer", map[string]any{"owner_id": heir}, h), http.StatusConflict, "INVALID_STATE")

	// 重新加入原成员并创建同名实例；移除当前所有者 heir 后再转回原成员应因同名冲突返回 409 CONFLICT。
	expect(t, c.do(http.MethodPost, "/projects/"+w.p1+"/members", map[string]any{"user_id": oldOwner, "role": "project_member"}, bearer(w.adminA), h), http.StatusCreated, "")
	r = c.do(http.MethodPost, "/instances", map[string]any{"name": "leaver", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	other := instOf(r)["id"].(string)
	lp.waitState(t, other, "running")
	expect(t, post(heirToken, "stop", nil, h), http.StatusAccepted, "")
	lp.waitState(t, id, "stopped")
	expect(t, c.do(http.MethodDelete, "/projects/"+w.p1+"/members/"+heir, nil, bearer(w.adminA), h), http.StatusNoContent, "")
	expect(t, post(w.adminA, "transfer", map[string]any{"owner_id": oldOwner}, h), http.StatusConflict, "CONFLICT")
}

func errorDetailString(r response, key string) string {
	errObj, ok := r.body["error"].(map[string]any)
	if !ok {
		return ""
	}
	details, ok := errObj["details"].(map[string]any)
	if !ok {
		return ""
	}
	v, _ := details[key].(string)
	return v
}

func memberIDOf(t *testing.T, c *client, w world) string {
	t.Helper()
	r := c.do(http.MethodGet, "/me", nil, bearer(w.memberA))
	expect(t, r, http.StatusOK, "")
	if u, ok := r.body["user"].(map[string]any); ok {
		return u["id"].(string)
	}
	return r.str("id")
}
