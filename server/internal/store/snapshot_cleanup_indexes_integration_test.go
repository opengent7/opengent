//go:build integration

package store

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

const (
	snapshotPendingCleanupIndexName = "snapshots_failed_object_cleanup_pending"
	snapshotDeferredDeleteIndexName = "snapshots_deferred_delete_ready"

	snapshotPendingCleanupSweepSQL = `
SELECT id, tenant_id, project_id, instance_id, owner_id, type, status, object_key, size_bytes, wrapped_key, runtime_version_id, operation_id, error, created_by, created_at, updated_at, completed_at, expires_at, segments, format_version, index_bytes, referenced_bytes, presign_state, max_upload_url_expires_at, object_cleanup_pending, delete_after_cleanup, upload_quiesced_at, capture_runtime_track, source_boot_epoch, source_target_id, source_data_generation, quiesced_capture_verified FROM snapshots
WHERE status = 'failed'
  AND object_cleanup_pending = true
  AND id > $1
ORDER BY id ASC
LIMIT $2`

	snapshotDeferredDeleteSweepSQL = `
SELECT id, tenant_id, project_id, instance_id, owner_id, type, status, object_key, size_bytes, wrapped_key, runtime_version_id, operation_id, error, created_by, created_at, updated_at, completed_at, expires_at, segments, format_version, index_bytes, referenced_bytes, presign_state, max_upload_url_expires_at, object_cleanup_pending, delete_after_cleanup, upload_quiesced_at, capture_runtime_track, source_boot_epoch, source_target_id, source_data_generation, quiesced_capture_verified FROM snapshots
WHERE delete_after_cleanup = true
  AND object_cleanup_pending = false
  AND upload_quiesced_at IS NOT NULL
  AND status IN ('failed', 'deleting')
  AND id > $1
ORDER BY id ASC
LIMIT $2`

	explainJSONPendingCleanupSweepSQL = "EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON)" + snapshotPendingCleanupSweepSQL
	explainTextPendingCleanupSweepSQL = "EXPLAIN (ANALYZE, BUFFERS)" + snapshotPendingCleanupSweepSQL
	explainJSONDeferredDeleteSweepSQL = "EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON)" + snapshotDeferredDeleteSweepSQL
	explainTextDeferredDeleteSweepSQL = "EXPLAIN (ANALYZE, BUFFERS)" + snapshotDeferredDeleteSweepSQL
)

type pgExplainRoot struct {
	Plan          pgExplainNode `json:"Plan"`
	PlanningTime  float64       `json:"Planning Time"`
	ExecutionTime float64       `json:"Execution Time"`
}

type pgExplainNode struct {
	NodeType            string          `json:"Node Type"`
	RelationName        string          `json:"Relation Name"`
	IndexName           string          `json:"Index Name"`
	ActualRows          float64         `json:"Actual Rows"`
	RowsRemovedByFilter float64         `json:"Rows Removed by Filter"`
	SharedHitBlocks     int64           `json:"Shared Hit Blocks"`
	SharedReadBlocks    int64           `json:"Shared Read Blocks"`
	Plans               []pgExplainNode `json:"Plans"`
}

type pgExplainResult struct {
	root         pgExplainRoot
	textPlan     string
	totalBuffers int64
}

func (n pgExplainNode) collectNodes(out *[]pgExplainNode) {
	*out = append(*out, n)
	for _, child := range n.Plans {
		child.collectNodes(out)
	}
}

func runSnapshotSweepExplain(
	t *testing.T,
	s *Store,
	jsonSQL string,
	textSQL string,
	afterID string,
	pageLimit int32,
	forceGeneric bool,
) pgExplainResult {
	t.Helper()
	ctx := t.Context()

	var (
		rawJSON   []byte
		textLines []string
	)
	err := s.WithScopeTx(ctx, Scope{Platform: true, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if forceGeneric {
			if _, err := tx.Exec(ctx, "SET LOCAL plan_cache_mode = 'force_generic_plan'"); err != nil {
				return fmt.Errorf("set force_generic_plan: %w", err)
			}
		}
		if err := tx.QueryRow(ctx, jsonSQL, afterID, pageLimit).Scan(&rawJSON); err != nil {
			return fmt.Errorf("explain json: %w", err)
		}
		rows, err := tx.Query(ctx, textSQL, afterID, pageLimit)
		if err != nil {
			return fmt.Errorf("explain text: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				return err
			}
			textLines = append(textLines, line)
		}
		return rows.Err()
	})
	if err != nil {
		t.Fatalf("run EXPLAIN (ANALYZE, BUFFERS): %v", err)
	}

	var roots []pgExplainRoot
	if err := json.Unmarshal(rawJSON, &roots); err != nil {
		t.Fatalf("unmarshal EXPLAIN JSON: %v\nraw: %s", err, string(rawJSON))
	}
	if len(roots) != 1 {
		t.Fatalf("expected 1 EXPLAIN root, got %d", len(roots))
	}
	root := roots[0]
	return pgExplainResult{
		root:         root,
		textPlan:     strings.Join(textLines, "\n"),
		totalBuffers: root.Plan.SharedHitBlocks + root.Plan.SharedReadBlocks,
	}
}

func assertUsesPartialIndex(t *testing.T, label string, res pgExplainResult, wantIndex string, wantRows int) {
	t.Helper()
	var nodes []pgExplainNode
	res.root.Plan.collectNodes(&nodes)

	foundTargetIndex := false
	for _, n := range nodes {
		if n.NodeType == "Seq Scan" && n.RelationName == "snapshots" {
			t.Fatalf("%s: unexpected Seq Scan on snapshots:\n%s", label, res.textPlan)
		}
		if n.RelationName != "snapshots" {
			continue
		}
		if (n.NodeType == "Index Scan" || n.NodeType == "Index Only Scan") && n.IndexName == wantIndex {
			foundTargetIndex = true
			if int(n.ActualRows) != wantRows {
				t.Fatalf("%s: index scan actual rows = %v, want %d\n%s", label, n.ActualRows, wantRows, res.textPlan)
			}
			if n.RowsRemovedByFilter != 0 {
				t.Fatalf("%s: index scan rows removed by filter = %v, want 0\n%s", label, n.RowsRemovedByFilter, res.textPlan)
			}
		} else if n.IndexName != "" {
			t.Fatalf("%s: scanned wrong index %q (node %s), want %q:\n%s", label, n.IndexName, n.NodeType, wantIndex, res.textPlan)
		}
	}
	if !foundTargetIndex {
		t.Fatalf("%s: expected Index Scan / Index Only Scan using %q, got plan:\n%s", label, wantIndex, res.textPlan)
	}
}

func TestSnapshotCleanupSweeperPartialIndexes(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s, adminURL := startPostgres(t)

	wantIndexes := []string{
		snapshotPendingCleanupIndexName,
		snapshotDeferredDeleteIndexName,
	}
	indexDefs := make(map[string]string, len(wantIndexes))
	rows, err := s.Pool().Query(ctx, `SELECT indexname, indexdef FROM pg_indexes WHERE schemaname = 'public' AND tablename = 'snapshots'`)
	if err != nil {
		t.Fatalf("query pg_indexes: %v", err)
	}
	for rows.Next() {
		var name, def string
		if err := rows.Scan(&name, &def); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		indexDefs[name] = def
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for _, name := range wantIndexes {
		def, ok := indexDefs[name]
		if !ok {
			t.Fatalf("missing partial index %q on snapshots", name)
		}
		if !strings.Contains(def, " WHERE ") {
			t.Fatalf("expected %q to be a partial index, got %q", name, def)
		}
		t.Logf("index %s: %s", name, def)
	}

	tenantA, tenantB, user := seed(t, s)
	rtvID := ids.New(ids.RuntimeVersion)
	projA := ids.New(ids.Project)
	projB := ids.New(ids.Project)
	instA := ids.New(ids.Instance)
	instB := ids.New(ids.Instance)

	const (
		availableCount   = 5000
		matchingPending  = 20
		matchingDeferred = 20
		interleaveStride = 250
	)
	expectedPendingIDs := make([]string, 0, matchingPending)
	expectedDeferredIDs := make([]string, 0, matchingDeferred)

	err = s.WithScopeTx(ctx, Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO runtime_versions (id, version, image_ref, t3_version, status, is_default)
			VALUES ($1, '1.0.0-snap-idx', 'ghcr.io/opengent/rt@sha256:0000000000000000000000000000000000000000000000000000000000000099', '1.0.0', 'published', false)`,
			rtvID); err != nil {
			return fmt.Errorf("insert runtime_version: %w", err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO projects (id, tenant_id, name, slug) VALUES ($1, $2, 'Snap A', 'snap-a'), ($3, $4, 'Snap B', 'snap-b')`,
			projA, tenantA, projB, tenantB); err != nil {
			return fmt.Errorf("insert projects: %w", err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO agent_instances (id, tenant_id, project_id, owner_id, name, state, instance_class, cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image) VALUES
			($1, $3, $5, $7, 'inst-a', 'running', 'standard', 1000, 2048, 10000, $8, 'img'),
			($2, $4, $6, $7, 'inst-b', 'running', 'standard', 1000, 2048, 10000, $8, 'img')`,
			instA, instB, tenantA, tenantB, projA, projB, user, rtvID); err != nil {
			return fmt.Errorf("insert instances: %w", err)
		}

		if _, err := tx.Exec(ctx, `
			INSERT INTO snapshots (
				id, tenant_id, project_id, instance_id, owner_id, type, status, object_key, size_bytes,
				completed_at, object_cleanup_pending, delete_after_cleanup, upload_quiesced_at
			)
			SELECT
				'snap_' || lpad(g::text, 6, '0') || '_avail',
				CASE WHEN g % 2 = 0 THEN $1 ELSE $2 END,
				CASE WHEN g % 2 = 0 THEN $3 ELSE $4 END,
				CASE WHEN g % 2 = 0 THEN $5 ELSE $6 END,
				$7,
				'scheduled',
				'available',
				'tenants/t/instances/i/snapshots/s_' || g::text,
				1024,
				now() - ((5000 - g) * interval '1 minute'),
				false,
				false,
				NULL
			FROM generate_series(1, $8) AS g`,
			tenantA, tenantB, projA, projB, instA, instB, user, availableCount); err != nil {
			return fmt.Errorf("seed available snapshots: %w", err)
		}

		if _, err := tx.Exec(ctx, `
			INSERT INTO snapshots (
				id, tenant_id, project_id, instance_id, owner_id, type, status, object_key, size_bytes,
				completed_at, object_cleanup_pending, delete_after_cleanup, upload_quiesced_at
			)
			SELECT
				'snap_' || lpad((g * 25)::text, 6, '0') || '_decoy_cleaned',
				CASE WHEN g % 2 = 0 THEN $1 ELSE $2 END,
				CASE WHEN g % 2 = 0 THEN $3 ELSE $4 END,
				CASE WHEN g % 2 = 0 THEN $5 ELSE $6 END,
				$7,
				'manual', 'failed', '', 0, NULL::timestamptz, false, false, now()
			FROM generate_series(1, 200) AS g
			UNION ALL
			SELECT
				'snap_' || lpad((g * 50)::text, 6, '0') || '_decoy_unquiesced',
				CASE WHEN g % 2 = 0 THEN $1 ELSE $2 END,
				CASE WHEN g % 2 = 0 THEN $3 ELSE $4 END,
				CASE WHEN g % 2 = 0 THEN $5 ELSE $6 END,
				$7,
				'manual', 'failed', '', 0, NULL::timestamptz, false, true, NULL::timestamptz
			FROM generate_series(1, 100) AS g
			UNION ALL
			SELECT
				'snap_' || lpad((g * 50)::text, 6, '0') || '_decoy_avail_defer',
				CASE WHEN g % 2 = 0 THEN $1 ELSE $2 END,
				CASE WHEN g % 2 = 0 THEN $3 ELSE $4 END,
				CASE WHEN g % 2 = 0 THEN $5 ELSE $6 END,
				$7,
				'manual', 'available', '', 0, now(), false, true, now()
			FROM generate_series(1, 100) AS g
			UNION ALL
			SELECT
				'snap_' || lpad((g * 50)::text, 6, '0') || '_decoy_uploading',
				CASE WHEN g % 2 = 0 THEN $1 ELSE $2 END,
				CASE WHEN g % 2 = 0 THEN $3 ELSE $4 END,
				CASE WHEN g % 2 = 0 THEN $5 ELSE $6 END,
				$7,
				'manual', 'uploading', '', 0, NULL::timestamptz, false, false, NULL::timestamptz
			FROM generate_series(1, 100) AS g`,
			tenantA, tenantB, projA, projB, instA, instB, user); err != nil {
			return fmt.Errorf("seed decoy snapshots: %w", err)
		}

		for i := 1; i <= matchingPending; i++ {
			id := fmt.Sprintf("snap_%06d_pending", i*interleaveStride)
			expectedPendingIDs = append(expectedPendingIDs, id)
			tid, pid, iid := tenantA, projA, instA
			if i%2 == 0 {
				tid, pid, iid = tenantB, projB, instB
			}
			deleteAfter := i%2 == 0
			if _, err := tx.Exec(ctx, `
				INSERT INTO snapshots (
					id, tenant_id, project_id, instance_id, owner_id, type, status, object_key, size_bytes,
					object_cleanup_pending, delete_after_cleanup, upload_quiesced_at
				) VALUES ($1, $2, $3, $4, $5, 'manual', 'failed', 'snapshots/pending/' || $1, 0, true, $6, NULL)`,
				id, tid, pid, iid, user, deleteAfter); err != nil {
				return fmt.Errorf("seed pending cleanup snapshot %s: %w", id, err)
			}
		}

		for i := 1; i <= matchingDeferred; i++ {
			id := fmt.Sprintf("snap_%06d_defer", i*interleaveStride)
			expectedDeferredIDs = append(expectedDeferredIDs, id)
			tid, pid, iid := tenantA, projA, instA
			if i%2 == 0 {
				tid, pid, iid = tenantB, projB, instB
			}
			status := "failed"
			if i%3 == 0 {
				status = "deleting"
			}
			if _, err := tx.Exec(ctx, `
				INSERT INTO snapshots (
					id, tenant_id, project_id, instance_id, owner_id, type, status, object_key, size_bytes,
					object_cleanup_pending, delete_after_cleanup, upload_quiesced_at
				) VALUES ($1, $2, $3, $4, $5, 'manual', $6, 'snapshots/defer/' || $1, 0, false, true, now())`,
				id, tid, pid, iid, user, status); err != nil {
				return fmt.Errorf("seed deferred delete snapshot %s: %w", id, err)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("seed snapshots: %v", err)
	}
	slices.Sort(expectedPendingIDs)
	slices.Sort(expectedDeferredIDs)

	adminConn, err := pgx.Connect(ctx, adminURL)
	if err != nil {
		t.Fatalf("connect admin postgres: %v", err)
	}
	t.Cleanup(func() { _ = adminConn.Close(context.Background()) })

	if _, err := adminConn.Exec(ctx, "VACUUM ANALYZE snapshots"); err != nil {
		t.Fatalf("VACUUM ANALYZE snapshots: %v", err)
	}

	err = s.WithScope(ctx, Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
		pending, err := q.ListPendingFailedSnapshotCleanups(ctx, sqlc.ListPendingFailedSnapshotCleanupsParams{
			AfterID:   "",
			PageLimit: 100,
		})
		if err != nil {
			return fmt.Errorf("ListPendingFailedSnapshotCleanups: %w", err)
		}
		gotPending := make([]string, len(pending))
		for i, row := range pending {
			gotPending[i] = row.ID
		}
		if !slices.Equal(gotPending, expectedPendingIDs) {
			t.Fatalf("ListPendingFailedSnapshotCleanups IDs = %v, want %v", gotPending, expectedPendingIDs)
		}

		var pagedPending []string
		afterID := ""
		for {
			page, err := q.ListPendingFailedSnapshotCleanups(ctx, sqlc.ListPendingFailedSnapshotCleanupsParams{
				AfterID:   afterID,
				PageLimit: 7,
			})
			if err != nil {
				return fmt.Errorf("paged ListPendingFailedSnapshotCleanups: %w", err)
			}
			if len(page) == 0 {
				break
			}
			for _, row := range page {
				pagedPending = append(pagedPending, row.ID)
				afterID = row.ID
			}
			if len(page) < 7 {
				break
			}
		}
		if !slices.Equal(pagedPending, expectedPendingIDs) {
			t.Fatalf("paged ListPendingFailedSnapshotCleanups IDs = %v, want %v", pagedPending, expectedPendingIDs)
		}

		deferred, err := q.ListDeferredDeleteSnapshots(ctx, sqlc.ListDeferredDeleteSnapshotsParams{
			AfterID:   "",
			PageLimit: 100,
		})
		if err != nil {
			return fmt.Errorf("ListDeferredDeleteSnapshots: %w", err)
		}
		gotDeferred := make([]string, len(deferred))
		statusCounts := map[string]int{}
		for i, row := range deferred {
			gotDeferred[i] = row.ID
			statusCounts[row.Status]++
		}
		if !slices.Equal(gotDeferred, expectedDeferredIDs) {
			t.Fatalf("ListDeferredDeleteSnapshots IDs = %v, want %v", gotDeferred, expectedDeferredIDs)
		}
		if statusCounts["failed"] == 0 || statusCounts["deleting"] == 0 {
			t.Fatalf("expected both failed and deleting deferred snapshots, got %v", statusCounts)
		}

		var pagedDeferred []string
		delAfterID := ""
		for {
			page, err := q.ListDeferredDeleteSnapshots(ctx, sqlc.ListDeferredDeleteSnapshotsParams{
				AfterID:   delAfterID,
				PageLimit: 7,
			})
			if err != nil {
				return fmt.Errorf("paged ListDeferredDeleteSnapshots: %w", err)
			}
			if len(page) == 0 {
				break
			}
			for _, row := range page {
				pagedDeferred = append(pagedDeferred, row.ID)
				delAfterID = row.ID
			}
			if len(page) < 7 {
				break
			}
		}
		if !slices.Equal(pagedDeferred, expectedDeferredIDs) {
			t.Fatalf("paged ListDeferredDeleteSnapshots IDs = %v, want %v", pagedDeferred, expectedDeferredIDs)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("verify sweep query results: %v", err)
	}

	pendingWithIdx := runSnapshotSweepExplain(t, s, explainJSONPendingCleanupSweepSQL, explainTextPendingCleanupSweepSQL, "", 100, false)
	assertUsesPartialIndex(t, "ListPendingFailedSnapshotCleanups(first page)", pendingWithIdx, snapshotPendingCleanupIndexName, matchingPending)

	pendingCursorWithIdx := runSnapshotSweepExplain(t, s, explainJSONPendingCleanupSweepSQL, explainTextPendingCleanupSweepSQL, expectedPendingIDs[9], 100, false)
	assertUsesPartialIndex(t, "ListPendingFailedSnapshotCleanups(mid cursor)", pendingCursorWithIdx, snapshotPendingCleanupIndexName, matchingPending-10)

	pendingGenericWithIdx := runSnapshotSweepExplain(t, s, explainJSONPendingCleanupSweepSQL, explainTextPendingCleanupSweepSQL, "", 100, true)
	assertUsesPartialIndex(t, "ListPendingFailedSnapshotCleanups(generic plan)", pendingGenericWithIdx, snapshotPendingCleanupIndexName, matchingPending)

	deferredWithIdx := runSnapshotSweepExplain(t, s, explainJSONDeferredDeleteSweepSQL, explainTextDeferredDeleteSweepSQL, "", 100, false)
	assertUsesPartialIndex(t, "ListDeferredDeleteSnapshots(first page)", deferredWithIdx, snapshotDeferredDeleteIndexName, matchingDeferred)

	deferredCursorWithIdx := runSnapshotSweepExplain(t, s, explainJSONDeferredDeleteSweepSQL, explainTextDeferredDeleteSweepSQL, expectedDeferredIDs[9], 100, false)
	assertUsesPartialIndex(t, "ListDeferredDeleteSnapshots(mid cursor)", deferredCursorWithIdx, snapshotDeferredDeleteIndexName, matchingDeferred-10)

	deferredGenericWithIdx := runSnapshotSweepExplain(t, s, explainJSONDeferredDeleteSweepSQL, explainTextDeferredDeleteSweepSQL, "", 100, true)
	assertUsesPartialIndex(t, "ListDeferredDeleteSnapshots(generic plan)", deferredGenericWithIdx, snapshotDeferredDeleteIndexName, matchingDeferred)

	if _, err := adminConn.Exec(ctx, "DROP INDEX "+snapshotPendingCleanupIndexName+", "+snapshotDeferredDeleteIndexName); err != nil {
		t.Fatalf("drop partial indexes for baseline comparison: %v", err)
	}
	if _, err := adminConn.Exec(ctx, "ANALYZE snapshots"); err != nil {
		t.Fatalf("ANALYZE snapshots after drop: %v", err)
	}

	pendingWithoutIdx := runSnapshotSweepExplain(t, s, explainJSONPendingCleanupSweepSQL, explainTextPendingCleanupSweepSQL, "", 100, false)
	deferredWithoutIdx := runSnapshotSweepExplain(t, s, explainJSONDeferredDeleteSweepSQL, explainTextDeferredDeleteSweepSQL, "", 100, false)

	t.Logf("=== ListPendingFailedSnapshotCleanups BEFORE (no partial index): buffers=%d exec=%.3fms ===\n%s",
		pendingWithoutIdx.totalBuffers, pendingWithoutIdx.root.ExecutionTime, pendingWithoutIdx.textPlan)
	t.Logf("=== ListPendingFailedSnapshotCleanups AFTER (%s): buffers=%d exec=%.3fms ===\n%s",
		snapshotPendingCleanupIndexName, pendingWithIdx.totalBuffers, pendingWithIdx.root.ExecutionTime, pendingWithIdx.textPlan)
	t.Logf("=== ListDeferredDeleteSnapshots BEFORE (no partial index): buffers=%d exec=%.3fms ===\n%s",
		deferredWithoutIdx.totalBuffers, deferredWithoutIdx.root.ExecutionTime, deferredWithoutIdx.textPlan)
	t.Logf("=== ListDeferredDeleteSnapshots AFTER (%s): buffers=%d exec=%.3fms ===\n%s",
		snapshotDeferredDeleteIndexName, deferredWithIdx.totalBuffers, deferredWithIdx.root.ExecutionTime, deferredWithIdx.textPlan)

	if pendingWithIdx.totalBuffers*4 >= pendingWithoutIdx.totalBuffers {
		t.Fatalf("expected %s to cut buffer reads by >4x: with=%d without=%d",
			snapshotPendingCleanupIndexName, pendingWithIdx.totalBuffers, pendingWithoutIdx.totalBuffers)
	}
	if deferredWithIdx.totalBuffers*4 >= deferredWithoutIdx.totalBuffers {
		t.Fatalf("expected %s to cut buffer reads by >4x: with=%d without=%d",
			snapshotDeferredDeleteIndexName, deferredWithIdx.totalBuffers, deferredWithoutIdx.totalBuffers)
	}
}
