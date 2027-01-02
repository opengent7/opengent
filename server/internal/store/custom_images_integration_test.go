//go:build integration

package store

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestRLSCustomImages(t *testing.T) {
	t.Parallel()
	s, _ := startPostgres(t)
	ctx := context.Background()
	tenantA, tenantB, user := seed(t, s)
	tables := []string{"custom_images", "custom_image_revisions", "custom_image_builds", "custom_image_build_logs", "registry_robot_credentials"}
	if err := s.WithScopeTx(ctx, Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		for _, table := range tables {
			var enabled, forced bool
			if err := tx.QueryRow(ctx, `SELECT relrowsecurity, relforcerowsecurity FROM pg_class WHERE relname = $1`, table).Scan(&enabled, &forced); err != nil {
				return err
			}
			if !enabled || !forced {
				t.Errorf("%s rls enabled=%v forced=%v", table, enabled, forced)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var runtimeID string
	if err := s.WithScopeTx(ctx, Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		runtimeID = ids.New(ids.RuntimeVersion)
		_, err := tx.Exec(ctx, `INSERT INTO runtime_versions (id, version, image_ref, t3_version) VALUES ($1, $1, 'r.test/rt@sha256:'||repeat('a', 64), 't')`, runtimeID)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	imageB := ids.New(ids.CustomImage)
	buildB := ids.New(ids.CustomImageBuild)
	if err := s.WithScope(ctx, Scope{TenantID: tenantB}, func(q *sqlc.Queries) error {
		if _, err := q.CreateCustomImage(ctx, sqlc.CreateCustomImageParams{
			ID: imageB, TenantID: tenantB, Key: "java", Name: "Java", AllowedProjectIds: []string{}, CreatedBy: pgtype.Text{String: user, Valid: true},
		}); err != nil {
			return err
		}
		if _, err := q.CreateCustomImageRevision(ctx, sqlc.CreateCustomImageRevisionParams{
			TenantID: tenantB, CustomImageID: imageB, Revision: 1, Spec: []byte(`{"version":1}`),
			SpecHash: strings.Repeat("0", 64), Dockerfile: "FROM base\n", ApprovalStatus: "not_required",
		}); err != nil {
			return err
		}
		if _, err := q.CreateCustomImageBuild(ctx, sqlc.CreateCustomImageBuildParams{
			ID: buildB, TenantID: tenantB, CustomImageID: imageB, Revision: 1, RuntimeVersionID: runtimeID,
			BaseImageRef: "r.test/rt@sha256:" + strings.Repeat("a", 64), Platform: "linux/amd64", Trigger: "manual",
		}); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatalf("own tenant writes: %v", err)
	}
	if err := s.WithScopeTx(ctx, Scope{TenantID: tenantB}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO custom_image_build_logs (tenant_id, build_id, seq, chunk) VALUES ($1, $2, 0, 'hello')`, tenantB, buildB)
		return err
	}); err != nil {
		t.Fatalf("own tenant log write: %v", err)
	}

	if err := s.WithScopeTx(ctx, Scope{TenantID: tenantA}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if _, err := q.GetCustomImage(ctx, sqlc.GetCustomImageParams{TenantID: tenantB, ID: imageB}); !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("cross-tenant image read: %v", err)
		}
		for _, table := range tables {
			var n int
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM `+table).Scan(&n); err != nil || n != 0 {
				t.Errorf("%s visible across tenants: %d %v", table, n, err)
			}
		}
		tag, err := tx.Exec(ctx, `UPDATE custom_images SET name = 'x' WHERE id = $1`, imageB)
		if err != nil || tag.RowsAffected() != 0 {
			t.Errorf("cross-tenant update: %v %v", tag, err)
		}
		tag, err = tx.Exec(ctx, `DELETE FROM custom_image_builds WHERE id = $1`, buildB)
		if err != nil || tag.RowsAffected() != 0 {
			t.Errorf("cross-tenant delete: %v %v", tag, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for name, write := range map[string]func(q *sqlc.Queries) error{
		"image": func(q *sqlc.Queries) error {
			_, err := q.CreateCustomImage(ctx, sqlc.CreateCustomImageParams{
				ID: ids.New(ids.CustomImage), TenantID: tenantB, Key: "evil", Name: "Evil", AllowedProjectIds: []string{},
			})
			return err
		},
		"revision": func(q *sqlc.Queries) error {
			_, err := q.CreateCustomImageRevision(ctx, sqlc.CreateCustomImageRevisionParams{
				TenantID: tenantB, CustomImageID: imageB, Revision: 2, Spec: []byte(`{"version":1}`),
				SpecHash: strings.Repeat("1", 64), Dockerfile: "x", ApprovalStatus: "not_required",
			})
			return err
		},
	} {
		err := s.WithScope(ctx, Scope{TenantID: tenantA}, write)
		if err == nil || !strings.Contains(err.Error(), "row-level security") {
			t.Errorf("cross-tenant %s insert must be rejected by RLS, got %v", name, err)
		}
		if err := s.WithScope(ctx, Scope{}, write); err == nil {
			t.Errorf("%s insert without scope must be rejected", name)
		}
	}

	err := s.WithScopeTx(ctx, Scope{TenantID: tenantB}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE custom_image_build_logs SET chunk = 'x' WHERE build_id = $1`, buildB)
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Fatalf("build log update must be denied, got %v", err)
	}

	err = s.WithScopeTx(ctx, Scope{TenantID: tenantB}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE custom_image_revisions SET approval_status = 'rejected', reviewed_at = now() WHERE custom_image_id = $1`, imageB)
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "check constraint") {
		t.Fatalf("rejected revision without a reason must be rejected, got %v", err)
	}

	if err := s.WithScopeTx(ctx, Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE tenants SET default_custom_image_id = $1 WHERE id = $2`, imageB, tenantB); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `DELETE FROM tenants WHERE id = $1`, tenantB)
		return err
	}); err != nil {
		t.Fatalf("delete tenant with a default custom image: %v", err)
	}
}

func TestCustomImagesMigrationDownUp(t *testing.T) {
	t.Parallel()
	const previousVersion, version = int64(20261023140000), int64(20261023150000)
	ctx := context.Background()
	_, db, migrator := startMigratedPostgresAt(t, version)
	quotas := func() string {
		var raw string
		if err := db.QueryRowContext(ctx, `SELECT default_quotas::text FROM plans WHERE id = 'pln_default'`).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		return raw
	}
	if q := quotas(); !strings.Contains(q, `"custom_images": 10`) || !strings.Contains(q, `"member_instances": 3`) {
		t.Fatalf("default plan quotas after up: %s", q)
	}
	if _, err := migrator.DownTo(ctx, previousVersion); err != nil {
		t.Fatal(err)
	}
	if q := quotas(); strings.Contains(q, "custom_images") || !strings.Contains(q, `"member_instances": 3`) {
		t.Fatalf("default plan quotas after down: %s", q)
	}
	if _, err := migrator.UpTo(ctx, version); err != nil {
		t.Fatal(err)
	}
}

func TestGetCustomImageRevisionSummaryParityAndRLS(t *testing.T) {
	t.Parallel()
	s, _ := startPostgres(t)
	ctx := context.Background()
	tenantA, tenantB, user := seed(t, s)

	imgZero := ids.New(ids.CustomImage)
	imgMulti := ids.New(ids.CustomImage)
	imgOther := ids.New(ids.CustomImage)
	reviewer := pgtype.Text{String: user, Valid: true}

	if err := s.WithScope(ctx, Scope{TenantID: tenantB}, func(q *sqlc.Queries) error {
		for _, spec := range []struct {
			id  string
			key string
		}{
			{imgZero, "zero-rev"},
			{imgMulti, "multi-rev"},
			{imgOther, "other-rev"},
		} {
			if _, err := q.CreateCustomImage(ctx, sqlc.CreateCustomImageParams{
				ID: spec.id, TenantID: tenantB, Key: spec.key, Name: spec.key, AllowedProjectIds: []string{}, CreatedBy: reviewer,
			}); err != nil {
				return err
			}
		}

		for _, r := range []struct {
			imageID string
			rev     int32
			status  string
			reject  bool
		}{
			{imgMulti, 1, "not_required", false},
			{imgMulti, 2, "pending", true},
			{imgMulti, 3, "pending", false},
			{imgMulti, 4, "pending", false},
			{imgOther, 1, "pending", false},
			{imgOther, 2, "pending", false},
		} {
			if _, err := q.CreateCustomImageRevision(ctx, sqlc.CreateCustomImageRevisionParams{
				TenantID: tenantB, CustomImageID: r.imageID, Revision: r.rev,
				Spec: []byte(`{"version":1}`), SpecHash: strings.Repeat("a", 64),
				Dockerfile: "FROM base\n", ApprovalStatus: r.status, CreatedBy: reviewer,
			}); err != nil {
				return err
			}
			if r.reject {
				if _, err := q.ReviewCustomImageRevision(ctx, sqlc.ReviewCustomImageRevisionParams{
					ApprovalStatus: "rejected", ReviewedBy: reviewer, RejectReason: "blocked",
					TenantID: tenantB, CustomImageID: r.imageID, Revision: r.rev,
				}); err != nil {
					return err
				}
			}
		}
		if _, err := q.ReviewCustomImageRevision(ctx, sqlc.ReviewCustomImageRevisionParams{
			ApprovalStatus: "approved", ReviewedBy: reviewer, RejectReason: "",
			TenantID: tenantB, CustomImageID: imgOther, Revision: 1,
		}); err != nil {
			return err
		}

		sums, err := q.CustomImageRevisionSummaries(ctx, tenantB)
		if err != nil {
			return err
		}
		byID := make(map[string]sqlc.CustomImageRevisionSummariesRow, len(sums))
		for _, row := range sums {
			byID[row.CustomImageID] = row
		}

		for _, tc := range []struct {
			id      string
			latest  int32
			pending int32
		}{
			{imgZero, 0, 0},
			{imgMulti, 4, 2},
			{imgOther, 2, 1},
		} {
			got, err := q.GetCustomImageRevisionSummary(ctx, sqlc.GetCustomImageRevisionSummaryParams{
				TenantID: tenantB, CustomImageID: tc.id,
			})
			if err != nil {
				return err
			}
			if got.LatestRevision != tc.latest || got.PendingRevisions != tc.pending {
				t.Errorf("GetCustomImageRevisionSummary(%s) = (%d, %d), want (%d, %d)",
					tc.id, got.LatestRevision, got.PendingRevisions, tc.latest, tc.pending)
			}
			batchRow := byID[tc.id]
			if got.LatestRevision != batchRow.LatestRevision || got.PendingRevisions != batchRow.PendingRevisions {
				t.Errorf("GetCustomImageRevisionSummary(%s) = %+v, CustomImageRevisionSummaries = %+v", tc.id, got, batchRow)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("own tenant summary check: %v", err)
	}

	if err := s.WithScope(ctx, Scope{TenantID: tenantA}, func(q *sqlc.Queries) error {
		got, err := q.GetCustomImageRevisionSummary(ctx, sqlc.GetCustomImageRevisionSummaryParams{
			TenantID: tenantB, CustomImageID: imgMulti,
		})
		if err != nil {
			return err
		}
		if got.LatestRevision != 0 || got.PendingRevisions != 0 {
			t.Errorf("cross-tenant summary leaked: %+v", got)
		}
		return nil
	}); err != nil {
		t.Fatalf("cross-tenant RLS summary check: %v", err)
	}
}
