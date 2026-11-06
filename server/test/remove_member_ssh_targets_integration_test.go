//go:build integration

// D-098 取消成员自助 SSH 机器：迁移清除现有成员机器，其上的实例标为已清除、进行中的操作失败；管理员的机器与实例不受影响。
package test

import (
	"context"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestRemoveMemberSSHTargetsMigration(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	ctx := context.Background()
	useDefaultRuntime(t, c, w.super, fakeDigestImage())

	_, kept, _ := lp.setupFakeNode(t)
	r := c.do(http.MethodPost, "/targets", map[string]any{"name": "member-ssh", "type": "docker"}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	owned := r.str("id")
	lp.setupFakeNodeForTarget(t, owned)
	create := func(name, target string) string {
		t.Helper()
		r := c.do(http.MethodPost, "/instances", map[string]any{"name": name, "project_id": w.p1, "target_id": target}, bearer(w.memberA), h)
		expect(t, r, http.StatusAccepted, "")
		id := instOf(r)["id"].(string)
		lp.waitState(t, id, "running")
		return id
	}
	keptInst := create("kept", kept)
	ownedInst := create("owned", owned)
	// 停止进行中：迁移要让这个操作失败，否则实例的唯一进行中操作会永远占着。
	expect(t, c.do(http.MethodPost, "/instances/"+ownedInst+":stop", nil, bearer(w.memberA), h), http.StatusAccepted, "")

	migration, err := os.ReadFile("../internal/store/migrations/20261106120000_remove_member_ssh_targets.sql")
	if err != nil {
		t.Fatal(err)
	}
	up, _, ok := strings.Cut(string(migration), "-- +goose Down")
	if !ok {
		t.Fatal("migration has no Down boundary")
	}
	var memberID string
	if err := db.DB().QueryRowContext(ctx, `SELECT id FROM users WHERE email = $1`, "member-"+w.slugA+"@example.com").Scan(&memberID); err != nil {
		t.Fatal(err)
	}
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		// 还原上一版本的成员机器：所有者可见范围。
		if _, err := tx.Exec(ctx, `UPDATE execution_targets SET owner_id = $1, visibility = 'owner' WHERE id = $2`, memberID, owned); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, up)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	expect(t, c.do(http.MethodGet, "/targets/"+owned, nil, bearer(w.adminA), h), http.StatusNotFound, "NOT_FOUND")
	expect(t, lp.instance(w.adminA, ownedInst), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodGet, "/targets/"+kept, nil, bearer(w.adminA), h), http.StatusOK, "")
	if got := lp.instance(w.memberA, keptInst).str("state"); got != "running" {
		t.Fatalf("admin machine instance state = %s", got)
	}
	var state string
	var active int
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT state FROM agent_instances WHERE id = $1`, ownedInst).Scan(&state); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT count(*) FROM operations WHERE instance_id = $1 AND status IN ('pending', 'running')`, ownedInst).Scan(&active)
	}); err != nil {
		t.Fatal(err)
	}
	if state != "purged" || active != 0 {
		t.Fatalf("owned instance after migration: state=%s active operations=%d", state, active)
	}
}
