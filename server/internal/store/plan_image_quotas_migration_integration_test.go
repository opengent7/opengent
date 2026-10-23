//go:build integration

package store

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/opengent7/opengent/server/internal/domain"
)

// preImageQuotas 是早于 20261023150000_custom_images 的 server 解析套餐配额的方式（domain.Quotas 当时的字段，拒绝未知键）。
type preImageQuotas struct {
	Instances              *int64 `json:"instances,omitempty"`
	RunningInstances       *int64 `json:"running_instances,omitempty"`
	CPUCores               *int64 `json:"cpu_cores,omitempty"`
	MemoryGiB              *int64 `json:"memory_gib,omitempty"`
	StorageGiB             *int64 `json:"storage_gib,omitempty"`
	MemberInstances        *int64 `json:"member_instances,omitempty"`
	MemberRunningInstances *int64 `json:"member_running_instances,omitempty"`
}

// 20261024020000_plan_image_quotas 把套餐的三项镜像配额原样移到 image_quotas：default_quotas 恢复为早于自定义镜像的版本
// 能严格解析的形态，两列合并后的生效配额与迁移前相同（含超级管理员修改过的值）；down 合并回 default_quotas（待确认第 94 项）。
func TestPlanImageQuotasMigrationDownUp(t *testing.T) {
	const previousVersion, version = int64(20261024010000), int64(20261024020000)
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
	if _, err := migrator.UpTo(ctx, previousVersion); err != nil {
		t.Fatal(err)
	}
	// 默认套餐的镜像数被超级管理员改为 25（其余两项仍是迁移写入的默认值）；另有不限镜像的套餐与只设构建分钟的套餐。
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec(`UPDATE plans SET default_quotas = default_quotas || '{"custom_images": 25}' WHERE id = 'pln_default'`)
	exec(`INSERT INTO plans (id, key, name, default_quotas) VALUES ('pln_open', 'open', 'Open', '{"instances": 5}')`)
	exec(`INSERT INTO plans (id, key, name, default_quotas) VALUES ('pln_builds', 'builds', 'Builds', '{"instances": 2, "image_build_minutes": 30}')`)
	plans := []string{"pln_default", "pln_open", "pln_builds"}
	column := func(col, id string) []byte {
		t.Helper()
		var raw []byte
		if err := db.QueryRowContext(ctx, `SELECT `+col+`::text FROM plans WHERE id = $1`, id).Scan(&raw); err != nil {
			t.Fatalf("%s of %s: %v", col, id, err)
		}
		return raw
	}
	before := map[string][]byte{}
	effective := map[string]string{}
	for _, id := range plans {
		before[id] = column("default_quotas", id)
		q, err := domain.ParseQuotas(before[id])
		if err != nil {
			t.Fatal(err)
		}
		effective[id] = string(q.JSON())
	}
	if effective["pln_default"] != `{"member_instances":3,"member_running_instances":2,"custom_images":25,"image_storage_gib":20,"image_build_minutes":600}` {
		t.Fatalf("default plan before the migration: %s", effective["pln_default"])
	}

	if _, err := migrator.UpTo(ctx, version); err != nil {
		t.Fatal(err)
	}
	wantImages := map[string]string{
		"pln_default": `{"custom_images":25,"image_storage_gib":20,"image_build_minutes":600}`,
		"pln_open":    `{}`,
		"pln_builds":  `{"image_build_minutes":30}`,
	}
	for _, id := range plans {
		defaults, images := column("default_quotas", id), column("image_quotas", id)
		// 早于自定义镜像的 server 能严格解析 default_quotas。
		dec := json.NewDecoder(bytes.NewReader(defaults))
		dec.DisallowUnknownFields()
		var old preImageQuotas
		if err := dec.Decode(&old); err != nil {
			t.Fatalf("%s: a pre-custom-image server cannot parse default_quotas %s: %v", id, defaults, err)
		}
		got, err := domain.ParsePlanQuotas(defaults, images)
		if err != nil {
			t.Fatal(err)
		}
		if string(got.JSON()) != effective[id] {
			t.Fatalf("%s: effective quotas after the migration %s, want %s", id, got.JSON(), effective[id])
		}
		img, err := domain.ParseQuotas(images)
		if err != nil || string(img.JSON()) != wantImages[id] {
			t.Fatalf("%s: image_quotas %s (%v), want %s", id, images, err, wantImages[id])
		}
	}

	if _, err := migrator.DownTo(ctx, previousVersion); err != nil {
		t.Fatal(err)
	}
	for _, id := range plans {
		var same bool
		if err := db.QueryRowContext(ctx, `SELECT default_quotas = $2::jsonb FROM plans WHERE id = $1`, id, string(before[id])).Scan(&same); err != nil {
			t.Fatal(err)
		}
		if !same {
			t.Fatalf("%s: default_quotas after down %s, want %s", id, column("default_quotas", id), before[id])
		}
	}
	var exists bool
	if err := db.QueryRowContext(ctx, `SELECT count(*) = 1 FROM information_schema.columns WHERE table_name = 'plans' AND column_name = 'image_quotas'`).Scan(&exists); err != nil {
		t.Fatal(err)
	}
	if exists {
		t.Fatal("plans.image_quotas survived the down migration")
	}
	if _, err := migrator.UpTo(ctx, version); err != nil {
		t.Fatal(err)
	}
	if got := string(column("image_quotas", "pln_default")); got != `{"custom_images": 25, "image_storage_gib": 20, "image_build_minutes": 600}` {
		t.Fatalf("image_quotas after the second up: %s", got)
	}
}
