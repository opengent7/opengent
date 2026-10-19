//go:build integration

package test

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// TestSnapshotV2Accounting 覆盖格式 v2 的存储计量与隔离（M2 S6，D-058）：多份快照共享的 pack 只计一次，加上各自的索引；
// v1 快照照常计密文大小；不再被引用的 pack 才能删除；pack 与引用表受 RLS 保护。
func TestSnapshotV2Accounting(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	ctx := context.Background()
	rv := useDefaultRuntime(t, c, w.super, fakeDigestImage())
	memberID := mustUserID(t, c, w.memberA)
	inst := ids.New(ids.Instance)
	snaps := []string{ids.New(ids.Snapshot), ids.New(ids.Snapshot), ids.New(ids.Snapshot)}
	tenant := store.Scope{TenantID: w.tenantA}
	err := db.WithScopeTx(ctx, tenant, func(q *sqlc.Queries, _ pgx.Tx) error {
		if _, err := q.CreateInstance(ctx, sqlc.CreateInstanceParams{
			ID: inst, TenantID: w.tenantA, ProjectID: w.p1, OwnerID: memberID, Name: "v2", InstanceClass: "standard-2c4g",
			CpuMillis: 1000, MemoryBytes: 2 << 30, DiskBytes: 10 << 30, RuntimeVersionID: rv, Image: fakeDigestImage(), SandboxLevel: "standard",
		}); err != nil {
			return err
		}
		for i, id := range snaps {
			if _, err := q.CreateSnapshot(ctx, sqlc.CreateSnapshotParams{
				ID: id, TenantID: w.tenantA, ProjectID: w.p1, InstanceID: inst, OwnerID: memberID, Type: "manual", ObjectKey: "k/" + id,
			}); err != nil {
				return err
			}
			if i == 2 { // v1 快照：1000 字节密文
				if _, err := q.CompleteSnapshot(ctx, sqlc.CompleteSnapshotParams{TenantID: w.tenantA, ID: id, SizeBytes: 1000, Segments: 1}); err != nil {
					return err
				}
			}
		}
		// 两份 v2 快照：第一份写入 pack a（100）与 b（200），第二份新写 c（50）并引用 b、c；索引各 10 字节。
		for _, p := range []struct {
			name string
			size int64
		}{{snaps[0] + "-a", 100}, {snaps[0] + "-b", 200}, {snaps[1] + "-c", 50}} {
			if err := q.CreateSnapshotPack(ctx, sqlc.CreateSnapshotPackParams{
				ID: p.name, TenantID: w.tenantA, ProjectID: w.p1, InstanceID: inst, OwnerID: memberID, ObjectKey: "packs/" + p.name, SizeBytes: p.size,
			}); err != nil {
				return err
			}
		}
		for snap, packs := range map[string][]string{snaps[0]: {snaps[0] + "-a", snaps[0] + "-b"}, snaps[1]: {snaps[0] + "-b", snaps[1] + "-c"}} {
			for _, p := range packs {
				if _, err := q.CreateSnapshotPackRef(ctx, sqlc.CreateSnapshotPackRefParams{TenantID: w.tenantA, SnapshotID: snap, PackID: p}); err != nil {
					return err
				}
			}
			if _, err := q.CompleteSnapshotV2(ctx, sqlc.CompleteSnapshotV2Params{TenantID: w.tenantA, ID: snap, IndexBytes: 10}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	usage := func() sqlc.SnapshotUsageRow {
		t.Helper()
		var u sqlc.SnapshotUsageRow
		if err := db.WithScope(ctx, tenant, func(q *sqlc.Queries) error {
			var err error
			u, err = q.SnapshotUsage(ctx, sqlc.SnapshotUsageParams{TenantID: w.tenantA, ProjectID: w.p1, OwnerID: memberID})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return u
	}
	// 去重后：pack 100+200+50，两份索引 10+10，v1 1000。
	if u := usage(); u.TenantBytes != 1370 || u.ProjectBytes != 1370 || u.MemberBytes != 1370 {
		t.Fatalf("usage = %+v, want 1370 at every level", u)
	}

	// 删除第一份快照：pack a 不再被引用，b 仍被第二份引用。
	if err := db.WithScope(ctx, tenant, func(q *sqlc.Queries) error {
		if err := q.DeleteSnapshot(ctx, sqlc.DeleteSnapshotParams{TenantID: w.tenantA, ID: snaps[0]}); err != nil {
			return err
		}
		orphans, err := q.ListOrphanSnapshotPacks(ctx, sqlc.ListOrphanSnapshotPacksParams{TenantID: w.tenantA, InstanceID: inst})
		if err != nil {
			return err
		}
		if len(orphans) != 1 || orphans[0].ID != snaps[0]+"-a" {
			t.Fatalf("orphans = %+v", orphans)
		}
		if _, err := q.LockSnapshotInstance(ctx, sqlc.LockSnapshotInstanceParams{TenantID: w.tenantA, ID: inst}); err != nil {
			return err
		}
		if _, err := q.ClaimOrphanSnapshotPacks(ctx, sqlc.ClaimOrphanSnapshotPacksParams{TenantID: w.tenantA, InstanceID: inst}); err != nil {
			return err
		}
		// 仍被引用的 pack 不会被删除。
		if err := q.DeleteSnapshotPack(ctx, sqlc.DeleteSnapshotPackParams{TenantID: w.tenantA, ID: snaps[0] + "-b"}); err != nil {
			return err
		}
		return q.DeleteSnapshotPack(ctx, sqlc.DeleteSnapshotPackParams{TenantID: w.tenantA, ID: snaps[0] + "-a"})
	}); err != nil {
		t.Fatal(err)
	}
	if u := usage(); u.TenantBytes != 200+50+10+1000 {
		t.Fatalf("usage after deleting the first snapshot = %+v", u)
	}

	// RLS：其他租户与无作用域读不到 pack 与引用，也不能写入。
	count := func(scope store.Scope, table string) int {
		var n int
		if err := db.WithScopeTx(ctx, scope, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, "SELECT count(*) FROM "+table+" WHERE tenant_id = $1", w.tenantA).Scan(&n)
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for _, table := range []string{"snapshot_packs", "snapshot_pack_refs"} {
		if own, other, none := count(tenant, table), count(store.Scope{TenantID: w.tenantB}, table), count(store.Scope{}, table); own == 0 || other != 0 || none != 0 {
			t.Fatalf("%s visible rows: own %d, other tenant %d, no scope %d", table, own, other, none)
		}
	}
	err = db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantB}, func(q *sqlc.Queries, _ pgx.Tx) error {
		return q.CreateSnapshotPack(ctx, sqlc.CreateSnapshotPackParams{
			ID: "x-" + ids.New(ids.Snapshot), TenantID: w.tenantA, ProjectID: w.p1, InstanceID: inst, OwnerID: memberID, ObjectKey: "x", SizeBytes: 1,
		})
	})
	if err == nil || !strings.Contains(err.Error(), "row-level security") {
		t.Fatalf("cross-tenant pack insert must be rejected by RLS, got %v", err)
	}
}
