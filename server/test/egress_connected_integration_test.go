//go:build integration

package test

import (
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestEgressConnectedNodeOnly(t *testing.T) {
	lp := startLifecyclePlatform(t)
	lp.built.Lifecycle.Controller.SetEgressSyncer(noopEgressSyncer{})
	node, _, id := lp.setupFakeNode(t)
	ctx := t.Context()
	read := func() sqlc.TargetNode {
		t.Helper()
		var row sqlc.TargetNode
		if err := db.WithScope(ctx, store.Scope{TenantID: lp.w.tenantA}, func(q *sqlc.Queries) error {
			var err error
			row, err = q.GetNodeByID(ctx, id)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return row
	}
	checkListed := func(want bool) {
		t.Helper()
		cutoff := pgtype.Timestamptz{Time: time.Now().Add(-2 * time.Minute), Valid: true}
		if err := db.WithPlatformScope(ctx, func(q *sqlc.Queries) error {
			rows, err := q.ListEgressNodes(ctx, cutoff)
			if err == nil && slices.ContainsFunc(rows, func(row sqlc.ListEgressNodesRow) bool { return row.ID == id }) != want {
				t.Errorf("batch egress selection should include node=%t", want)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	lp.hubSrv.Stop()
	eventually(t, "node disconnect persisted", func() bool { return !lp.hub.Connected(id) && !read().ConnectedAt.Valid })
	stale := read()
	if !stale.LastHeartbeatAt.Valid || time.Since(stale.LastHeartbeatAt.Time) >= 2*time.Minute || stale.EgressPolicyHash != "" {
		t.Fatal("expected a recent heartbeat with an unsent policy")
	}
	checkListed(false)
	if err := lp.built.Egress.SyncNodeEgressNow(ctx, id, time.Now()); err != nil {
		t.Fatalf("sync to disconnected node: %v", err)
	}
	if read().EgressPolicyHash != "" || node.egress.Load() != nil {
		t.Fatal("policy marked delivered while disconnected")
	}

	lp.serveHub(lp.hubAddr)
	eventually(t, "node reconnect", func() bool { return lp.hub.Connected(id) && read().ConnectedAt.Valid })
	checkListed(true)
	if err := lp.built.Egress.SyncNodeEgressNow(ctx, id, time.Now()); err != nil {
		t.Fatal(err)
	}
	eventually(t, "egress delivery after reconnect", func() bool {
		policy := node.egress.Load()
		return policy.GetVersion() != "" && policy.GetVersion() == read().EgressPolicyHash
	})
}
