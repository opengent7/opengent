//go:build integration

package store

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestRuntimeRolloutProgressByIDsSQLParity(t *testing.T) {
	t.Parallel()
	s, _ := startPostgres(t)
	ctx := context.Background()

	tenantA, tenantB, userA := seed(t, s)
	projA := ids.New(ids.Project)
	projB := ids.New(ids.Project)
	rtvV1 := ids.New(ids.RuntimeVersion)

	execSQL := func(stmt string, args ...any) {
		t.Helper()
		if err := s.WithScopeTx(ctx, Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, stmt, args...)
			return err
		}); err != nil {
			t.Fatalf("exec %q: %v", stmt, err)
		}
	}

	execSQL(`INSERT INTO projects (id, tenant_id, name, slug) VALUES ($1, $2, 'RolloutPA', 'rollout-pa')`, projA, tenantA)
	execSQL(`INSERT INTO projects (id, tenant_id, name, slug) VALUES ($1, $2, 'RolloutPB', 'rollout-pb')`, projB, tenantB)
	execSQL(`INSERT INTO runtime_versions (id, version, image_ref, t3_version, status, is_default, metadata_revision)
		VALUES ($1, '1.0.0', 'ghcr.io/opengent/rt@sha256:0000000000000000000000000000000000000000000000000000000000000021', '1.0.0', 'published', true, 1)`,
		rtvV1)

	rroZero := ids.New(ids.RuntimeRollout)
	rroSupersededOnly := ids.New(ids.RuntimeRollout)
	rroActiveMixed := ids.New(ids.RuntimeRollout)
	rroCancelled := ids.New(ids.RuntimeRollout)
	rroRollingBack := ids.New(ids.RuntimeRollout)
	rroUnrequested := ids.New(ids.RuntimeRollout)

	insertRollout := func(id, status, rollbackStatus string) {
		t.Helper()
		execSQL(`INSERT INTO runtime_rollouts (id, runtime_version_id, strategy, canary_percent, failure_threshold_percent, status, rollback_status, created_by, metadata_revision)
			VALUES ($1, $2, 'when_idle', 100, 20, $3, $4, $5, 1)`,
			id, rtvV1, status, rollbackStatus, userA)
	}

	insertRollout(rroZero, "completed", "")
	insertRollout(rroSupersededOnly, "completed", "")
	insertRollout(rroActiveMixed, "active", "")
	insertRollout(rroCancelled, "cancelled", "")
	insertRollout(rroRollingBack, "cancelled", "rolling_back")
	insertRollout(rroUnrequested, "completed", "")

	instSeq := 0
	addTracked := func(tenantID, projectID, rolloutID, status, rollbackState string) {
		t.Helper()
		instSeq++
		instID := ids.New(ids.Instance)
		execSQL(`INSERT INTO agent_instances
			(id, tenant_id, project_id, owner_id, name, state, instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image)
			VALUES ($1, $2, $3, $4, $5, 'running', 'standard', 1000, 1024, 10000, $6, 'img')`,
			instID, tenantID, projectID, userA, fmt.Sprintf("rro-inst-%03d", instSeq), rtvV1)
		execSQL(`INSERT INTO runtime_rollout_instances (tenant_id, rollout_id, instance_id, status, rollback_state)
			VALUES ($1, $2, $3, $4, $5)`,
			tenantID, rolloutID, instID, status, rollbackState)
	}

	addTracked(tenantA, projA, rroSupersededOnly, "superseded", "skipped_overridden")
	addTracked(tenantB, projB, rroSupersededOnly, "superseded", "skipped_not_applied")

	for _, st := range []string{"pending", "pending", "waiting_image", "upgrading", "upgrading", "applied", "applied", "applied", "failed", "superseded"} {
		addTracked(tenantA, projA, rroActiveMixed, st, "")
	}
	for _, st := range []string{"pending", "waiting_image", "waiting_image", "upgrading", "applied", "applied", "failed", "failed", "superseded"} {
		addTracked(tenantB, projB, rroActiveMixed, st, "")
	}

	addTracked(tenantA, projA, rroCancelled, "pending", "")
	addTracked(tenantA, projA, rroCancelled, "failed", "")
	addTracked(tenantA, projA, rroCancelled, "superseded", "")
	addTracked(tenantB, projB, rroCancelled, "upgrading", "")
	addTracked(tenantB, projB, rroCancelled, "applied", "")
	addTracked(tenantB, projB, rroCancelled, "applied", "")

	addTracked(tenantA, projA, rroRollingBack, "applied", "rolled_back")
	addTracked(tenantA, projA, rroRollingBack, "failed", "skipped_not_applied")
	addTracked(tenantB, projB, rroRollingBack, "superseded", "skipped_overridden")

	addTracked(tenantA, projA, rroUnrequested, "applied", "")
	addTracked(tenantA, projA, rroUnrequested, "applied", "")
	addTracked(tenantA, projA, rroUnrequested, "failed", "")

	requestedIDs := []string{rroZero, rroSupersededOnly, rroActiveMixed, rroCancelled, rroRollingBack}

	assertParity := func(label string, scope Scope, paramTenantID string, rolloutIDs []string, want map[string]sqlc.GetRuntimeRolloutProgressRow) []sqlc.ListRuntimeRolloutProgressByIDsRow {
		t.Helper()
		var rawRows []sqlc.ListRuntimeRolloutProgressByIDsRow
		singleByID := make(map[string]sqlc.GetRuntimeRolloutProgressRow, len(rolloutIDs))
		err := s.WithScope(ctx, scope, func(q *sqlc.Queries) error {
			var err error
			rawRows, err = q.ListRuntimeRolloutProgressByIDs(ctx, sqlc.ListRuntimeRolloutProgressByIDsParams{
				TenantID:   paramTenantID,
				RolloutIds: rolloutIDs,
			})
			if err != nil {
				return err
			}
			for _, id := range rolloutIDs {
				if _, done := singleByID[id]; done {
					continue
				}
				p, err := q.GetRuntimeRolloutProgress(ctx, sqlc.GetRuntimeRolloutProgressParams{
					TenantID:  paramTenantID,
					RolloutID: id,
				})
				if err != nil {
					return err
				}
				singleByID[id] = p
			}
			return nil
		})
		if err != nil {
			t.Fatalf("%s: query failed: %v", label, err)
		}

		gotByID := make(map[string]sqlc.GetRuntimeRolloutProgressRow, len(rawRows))
		for _, row := range rawRows {
			if row.RolloutID == rroUnrequested {
				t.Fatalf("%s: unrequested rollout %s leaked into batch result", label, row.RolloutID)
			}
			if !slices.Contains(rolloutIDs, row.RolloutID) {
				t.Fatalf("%s: unexpected rollout %s in batch result", label, row.RolloutID)
			}
			if _, dup := gotByID[row.RolloutID]; dup {
				t.Fatalf("%s: duplicate rollout %s in GROUP BY result", label, row.RolloutID)
			}
			gotByID[row.RolloutID] = sqlc.GetRuntimeRolloutProgressRow{
				Pending:      row.Pending,
				WaitingImage: row.WaitingImage,
				Upgrading:    row.Upgrading,
				Applied:      row.Applied,
				Failed:       row.Failed,
			}
		}

		for id, single := range singleByID {
			got := gotByID[id]
			if got != single {
				t.Fatalf("%s: rollout %s batch=%+v diverged from single=%+v", label, id, got, single)
			}
			if want != nil {
				if w := want[id]; got != w {
					t.Fatalf("%s: rollout %s got=%+v, want=%+v", label, id, got, w)
				}
			}
		}
		return rawRows
	}

	platformWant := map[string]sqlc.GetRuntimeRolloutProgressRow{
		rroZero:           {},
		rroSupersededOnly: {},
		rroActiveMixed:    {Pending: 3, WaitingImage: 3, Upgrading: 3, Applied: 5, Failed: 3},
		rroCancelled:      {Pending: 1, WaitingImage: 0, Upgrading: 1, Applied: 2, Failed: 1},
		rroRollingBack:    {Pending: 0, WaitingImage: 0, Upgrading: 0, Applied: 1, Failed: 1},
	}
	tenantAWant := map[string]sqlc.GetRuntimeRolloutProgressRow{
		rroZero:           {},
		rroSupersededOnly: {},
		rroActiveMixed:    {Pending: 2, WaitingImage: 1, Upgrading: 2, Applied: 3, Failed: 1},
		rroCancelled:      {Pending: 1, WaitingImage: 0, Upgrading: 0, Applied: 0, Failed: 1},
		rroRollingBack:    {Pending: 0, WaitingImage: 0, Upgrading: 0, Applied: 1, Failed: 1},
	}
	tenantBWant := map[string]sqlc.GetRuntimeRolloutProgressRow{
		rroZero:           {},
		rroSupersededOnly: {},
		rroActiveMixed:    {Pending: 1, WaitingImage: 2, Upgrading: 1, Applied: 2, Failed: 2},
		rroCancelled:      {Pending: 0, WaitingImage: 0, Upgrading: 1, Applied: 2, Failed: 0},
		rroRollingBack:    {},
	}
	allZeroWant := map[string]sqlc.GetRuntimeRolloutProgressRow{
		rroZero:           {},
		rroSupersededOnly: {},
		rroActiveMixed:    {},
		rroCancelled:      {},
		rroRollingBack:    {},
	}

	rawPlatform := assertParity("platform-empty-tenant-param", Scope{Platform: true, ReadOnly: true}, "", requestedIDs, platformWant)
	if len(rawPlatform) != 4 {
		t.Fatalf("platform-empty-tenant-param raw GROUP BY row count = %d, want 4 (rroZero absent)", len(rawPlatform))
	}

	assertParity("platform-with-tenantA-param", Scope{Platform: true, ReadOnly: true}, tenantA, requestedIDs, platformWant)

	rawDup := assertParity("platform-duplicate-ids", Scope{Platform: true, ReadOnly: true}, "", []string{rroActiveMixed, rroActiveMixed, rroZero, rroZero}, platformWant)
	if len(rawDup) != 1 {
		t.Fatalf("platform-duplicate-ids raw row count = %d, want 1", len(rawDup))
	}

	rawEmpty := assertParity("platform-empty-ids", Scope{Platform: true, ReadOnly: true}, "", []string{}, nil)
	if len(rawEmpty) != 0 {
		t.Fatalf("platform-empty-ids raw row count = %d, want 0", len(rawEmpty))
	}

	assertParity("tenantA-matching-param", Scope{TenantID: tenantA, UserID: userA, ReadOnly: true}, tenantA, requestedIDs, tenantAWant)

	rawWrongTenant := assertParity("tenantA-wrong-tenantB-param", Scope{TenantID: tenantA, UserID: userA, ReadOnly: true}, tenantB, requestedIDs, allZeroWant)
	if len(rawWrongTenant) != 0 {
		t.Fatalf("tenantA-wrong-tenantB-param raw row count = %d, want 0", len(rawWrongTenant))
	}

	rawEmptyParam := assertParity("tenantA-empty-tenant-param", Scope{TenantID: tenantA, UserID: userA, ReadOnly: true}, "", requestedIDs, allZeroWant)
	if len(rawEmptyParam) != 0 {
		t.Fatalf("tenantA-empty-tenant-param raw row count = %d, want 0", len(rawEmptyParam))
	}

	assertParity("tenantB-matching-param", Scope{TenantID: tenantB, ReadOnly: true}, tenantB, requestedIDs, tenantBWant)

	rawEmptyScope1 := assertParity("empty-scope-empty-param", Scope{ReadOnly: true}, "", requestedIDs, allZeroWant)
	if len(rawEmptyScope1) != 0 {
		t.Fatalf("empty-scope-empty-param raw row count = %d, want 0", len(rawEmptyScope1))
	}

	rawEmptyScope2 := assertParity("empty-scope-tenantA-param", Scope{ReadOnly: true}, tenantA, requestedIDs, allZeroWant)
	if len(rawEmptyScope2) != 0 {
		t.Fatalf("empty-scope-tenantA-param raw row count = %d, want 0", len(rawEmptyScope2))
	}
}
