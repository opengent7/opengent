//go:build integration

package store

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// 自定义镜像（PRD §9.6，plan-custom-images.md CI1）：五张租户表 ENABLE + FORCE RLS；跨租户读写与无作用域访问被拒绝；
// 构建日志只追加；删除租户时与 tenants.default_custom_image_id 的循环引用不阻止级联删除。
func TestRLSCustomImages(t *testing.T) {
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

	// 租户 B 中建一个镜像、修订、构建与日志。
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

	// 租户 A 的作用域看不到、改不了、也不能以租户 B 的身份写入。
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

	// 构建日志只追加：应用账号不能修改已写入的分块。
	err := s.WithScopeTx(ctx, Scope{TenantID: tenantB}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE custom_image_build_logs SET chunk = 'x' WHERE build_id = $1`, buildB)
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Fatalf("build log update must be denied, got %v", err)
	}

	// 审批状态的约束：已批准必须有审批时间，驳回必须有原因。
	err = s.WithScopeTx(ctx, Scope{TenantID: tenantB}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE custom_image_revisions SET approval_status = 'rejected', reviewed_at = now() WHERE custom_image_id = $1`, imageB)
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "check constraint") {
		t.Fatalf("rejected revision without a reason must be rejected, got %v", err)
	}

	// 租户默认镜像与镜像之间的循环引用不阻止删除租户。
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

// 自定义镜像迁移可以回退并再次前进；回退去掉默认套餐中新增的配额键。
func TestCustomImagesMigrationDownUp(t *testing.T) {
	const previousVersion, version = int64(20261023140000), int64(20261023150000)
	ctx := context.Background()
	url := startEmptyPostgres(t)
	cfg, err := pgx.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	db := stdlib.OpenDB(*cfg)
	defer func() { _ = db.Close() }()
	migrator, err := goose.NewProvider(goose.DialectPostgres, db, mustSub(migrations, "migrations"))
	if err != nil {
		t.Fatal(err)
	}
	quotas := func() string {
		var raw string
		if err := db.QueryRowContext(ctx, `SELECT default_quotas::text FROM plans WHERE id = 'pln_default'`).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		return raw
	}
	if _, err := migrator.UpTo(ctx, version); err != nil {
		t.Fatal(err)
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
