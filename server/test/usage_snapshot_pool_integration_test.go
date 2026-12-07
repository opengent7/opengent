//go:build integration

package test

import (
	"context"
	"log/slog"
	"math"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestSnapshotStorageAndPoolUsage(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)
	ctx := context.Background()
	usage := service.NewUsageService(db, slog.New(slog.DiscardHandler))
	useDefaultRuntime(t, c, w.super, fakeDigestImage())

	r := c.do(http.MethodPost, "/instances", map[string]any{"name": "snapped", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	inst := instOf(r)["id"].(string)
	owner := instOf(r)["owner_id"].(string)

	pool := c.do(http.MethodPost, "/targets", map[string]any{"name": "pool-" + ids.New(ids.Target)[4:12], "type": "docker"}, bearer(w.super), tenantHeader("platform-pool"))
	expect(t, pool, http.StatusCreated, "")
	poolTarget := pool.str("id")

	const gib = 1 << 30
	now := time.Now().UTC()
	hour := now.Truncate(time.Hour)
	pooled := ids.New(ids.Instance)
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		snap := func(format int, status string, size, index int64) error {
			_, err := tx.Exec(ctx, `INSERT INTO snapshots (id, tenant_id, project_id, instance_id, owner_id, type, status, size_bytes,
				format_version, index_bytes, completed_at) VALUES ($1, $2, $3, $4, $5, 'manual', $6, $7, $8, $9,
				CASE WHEN $6 = 'available' THEN now() END)`,
				ids.New(ids.Snapshot), w.tenantA, w.p1, inst, owner, status, size, format, index)
			return err
		}
		pack := func(size int64, deleting bool) error {
			_, err := tx.Exec(ctx, `INSERT INTO snapshot_packs (id, tenant_id, project_id, instance_id, owner_id, object_key, size_bytes, deleting)
				VALUES ($1, $2, $3, $4, $5, 'packs/x', $6, $7)`, ids.New(ids.Snapshot), w.tenantA, w.p1, inst, owner, size, deleting)
			return err
		}
		for _, err := range []error{
			snap(1, "available", 2*gib, 0),
			snap(2, "available", 3*gib, 1<<20),
			snap(1, "pending", 5*gib, 0),
			pack(gib, false), pack(gib, false),
			pack(7*gib, true),
		} {
			if err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `INSERT INTO usage_events (tenant_id, project_id, user_id, instance_id, target_id, instance_class,
			sandbox_level, kind, started_at, ended_at, cpu_millis, memory_bytes)
			VALUES ($1, $2, $3, $4, $5, 'standard-2c4g', 'gvisor', 'running', $6, $7, 2000, 4294967296)`,
			w.tenantA, w.p1, owner, pooled, poolTarget, hour, hour.Add(10*time.Minute))
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// RollupUsage 仅汇总已结束小时，采样后需手动调 RollupPeriod 汇总当前小时。
	if err := usage.RollupUsage(ctx, now); err != nil {
		t.Fatal(err)
	}
	if _, err := usage.RollupPeriod(ctx, hour); err != nil {
		t.Fatal(err)
	}
	want := float64(2*gib+1<<20+2*gib) / gib
	if got := usageRecords(t, w.tenantA, inst, hour)["snapshot_storage_gib_hours"]; math.Abs(got-want) > 1e-9 {
		t.Fatalf("snapshot_storage_gib_hours = %v, want %v", got, want)
	}
	var scope string
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT target_scope FROM usage_records WHERE tenant_id = $1 AND instance_id = $2 AND metric = 'instance_running_seconds'`,
			w.tenantA, pooled).Scan(&scope)
	}); err != nil || scope != "platform" {
		t.Fatalf("pool usage must be recorded with target_scope=platform: %q %v", scope, err)
	}

	day := hour.Format(time.DateOnly)
	rep := c.do(http.MethodGet, "/usage/report?group_by=target_scope&from="+day+"&to="+day, nil, bearer(w.adminA), h)
	expect(t, rep, http.StatusOK, "")
	byKey := map[string]map[string]any{}
	for _, it := range rep.body["items"].([]any) {
		m := it.(map[string]any)
		byKey[m["key"].(string)] = m["metrics"].(map[string]any)
	}
	if byKey["platform"]["instance_running_seconds"] != float64(600) {
		t.Fatalf("pool running time by target_scope: %v", rep.body)
	}
	if v, _ := rep.body["totals"].(map[string]any)["snapshot_storage_gib_hours"].(float64); math.Abs(v-want) > 1e-9 {
		t.Fatalf("report totals: %v", rep.body["totals"])
	}
	csvResp := c.raw(http.MethodGet, "/usage/report/export?group_by=target_scope&from="+day+"&to="+day, bearer(w.adminA), h)
	if want := "target_scope,label,instance_running_seconds,vcpu_seconds,memory_gib_seconds,storage_gib_hours,wake_count,snapshot_storage_gib_hours"; csvResp.status != http.StatusOK || !strings.HasPrefix(csvResp.text, want) {
		t.Fatalf("csv header: %d %q", csvResp.status, csvResp.text)
	}

	other := c.do(http.MethodGet, "/usage/report?group_by=target_scope&from="+day+"&to="+day, nil, bearer(w.memberB), tenantHeader(w.slugB))
	if other.status == http.StatusOK && len(other.body["items"].([]any)) != 0 {
		t.Fatalf("cross-tenant usage leaked: %v", other.body)
	}
	expect(t, c.do(http.MethodGet, "/usage/report?group_by=target_scope", nil, bearer(w.memberB), h), http.StatusNotFound, "NOT_FOUND")
}
