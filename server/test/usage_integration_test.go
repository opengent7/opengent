//go:build integration

// 用量计量（M1b 任务 G7，需求文档 §6.9）：运行区间与唤醒由触发器记录、卷用量由节点上报，按小时汇总；
// 与实例运行时长对账误差 < 1 分钟。
package test

import (
	"context"
	"log/slog"
	"math"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

func TestUsageMetering(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	ctx := context.Background()
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	_, _, nodeID := lp.setupFakeNode(t)
	usage := service.NewUsageService(db, slog.New(slog.DiscardHandler))

	r := c.do(http.MethodPost, "/instances", map[string]any{"name": "metered", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	id := instOf(r)["id"].(string)
	owner, _ := instOf(r)["owner_id"].(string)
	lp.waitState(t, id, "running")
	time.Sleep(1500 * time.Millisecond)
	expect(t, c.do(http.MethodPost, "/instances/"+id+":hibernate", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	lp.waitState(t, id, "hibernated")
	expect(t, c.do(http.MethodPost, "/instances/"+id+":wake", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	lp.waitState(t, id, "running")

	// 原始事件：一段已结束的运行区间、一段进行中的运行区间、一次唤醒。
	type segment struct {
		kind             string
		started, ended   time.Time
		open             bool
		cpu, memory      int64
		user, class, tgt string
	}
	var segs []segment
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT kind, started_at, coalesce(ended_at, 'epoch'), ended_at IS NULL, cpu_millis, memory_bytes,
			user_id, instance_class, target_id FROM usage_events WHERE instance_id = $1 ORDER BY id`, id)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var s segment
			if err := rows.Scan(&s.kind, &s.started, &s.ended, &s.open, &s.cpu, &s.memory, &s.user, &s.class, &s.tgt); err != nil {
				return err
			}
			segs = append(segs, s)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	if len(segs) != 3 || segs[0].kind != "running" || segs[0].open || segs[1].kind != "running" || !segs[1].open || segs[2].kind != "wake" {
		t.Fatalf("usage events: %+v", segs)
	}
	if owner == "" || segs[0].user != owner || segs[0].class == "" || segs[0].tgt == "" || segs[0].cpu <= 0 || segs[0].memory <= 0 {
		t.Fatalf("running segment dimensions: %+v", segs[0])
	}
	ran := segs[0].ended.Sub(segs[0].started)
	if ran < time.Second {
		t.Fatalf("first running segment too short: %s", ran)
	}

	// 卷用量：只接受上报节点上的实例。
	report := func(node string, bytes int64) {
		t.Helper()
		if err := lp.built.Nodes.NodeMessage(ctx, node, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_VolumeUsage{
			VolumeUsage: &tunnelv1.VolumeUsage{Instances: []*tunnelv1.InstanceVolumeUsage{{InstanceId: id, TenantId: w.tenantA, Bytes: bytes}}},
		}}); err != nil {
			t.Fatal(err)
		}
	}
	report(nodeID, 2<<30)
	report(nodeID, 4<<30)
	report("nod_01aaaaaaaaaaaaaaaaaaaaaaaa", 100<<30) // 其他节点伪造的用量被忽略

	// 汇总当前小时（含仍在运行的区间，计到小时结束）。
	hour := time.Now().UTC().Truncate(time.Hour)
	if segs[0].started.Before(hour) {
		hour = segs[0].started.UTC().Truncate(time.Hour) // 测试跨整点时汇总区间开始的小时
	}
	if _, err := usage.RollupPeriod(ctx, hour); err != nil {
		t.Fatal(err)
	}
	got := usageRecords(t, w.tenantA, id, hour)

	// 每日用量接口：租户管理员按天合计；其他角色 403；参数校验。
	daily := c.do(http.MethodGet, "/usage/daily?days=2&tz=Asia/Shanghai", nil, bearer(w.adminA), h)
	expect(t, daily, http.StatusOK, "")
	items := daily.body["items"].([]any)
	var wakes, running, duration, samples float64
	for _, it := range items {
		m := it.(map[string]any)
		wakes += m["wake_count"].(float64)
		duration += m["wake_duration_ms"].(float64)
		samples += m["wake_duration_count"].(float64)
		running += m["instance_running_seconds"].(float64)
	}
	if len(items) != 2 || samples != 1 || duration <= 0 || wakes != 1 || math.Abs(running-got["instance_running_seconds"]) > 1 {
		t.Fatalf("daily usage: %v (records %v)", items, got)
	}
	expect(t, c.do(http.MethodGet, "/usage/daily", nil, bearer(w.memberA), h), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodGet, "/usage/daily?tz=Mars/Base", nil, bearer(w.adminA), h), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodGet, "/usage/daily?days=91", nil, bearer(w.adminA), h), http.StatusBadRequest, "INVALID_ARGUMENT")
	other := c.do(http.MethodGet, "/usage/daily?days=2", nil, bearer(w.memberB), tenantHeader(w.slugB))
	if other.status == http.StatusOK {
		for _, it := range other.body["items"].([]any) {
			if it.(map[string]any)["wake_count"].(float64) != 0 {
				t.Fatalf("tenant B sees tenant A's usage: %v", other.body)
			}
		}
	}

	end := hour.Add(time.Hour)
	wantRunning := ran.Seconds() + end.Sub(segs[1].started).Seconds()
	if segs[1].started.Before(hour) || segs[1].started.After(end) {
		t.Skip("the test crossed an hour boundary; the cross-hour case is covered below")
	}
	// 对账：误差 < 1 分钟（这里是同一组时间戳，应几乎相等）。
	if d := math.Abs(got["instance_running_seconds"] - wantRunning); d > 1 {
		t.Fatalf("running seconds %v, want %v", got["instance_running_seconds"], wantRunning)
	}
	if d := math.Abs(got["vcpu_seconds"] - wantRunning*float64(segs[0].cpu)/1000); d > 1 {
		t.Fatalf("vcpu seconds %v", got["vcpu_seconds"])
	}
	if d := math.Abs(got["memory_gib_seconds"] - wantRunning*float64(segs[0].memory)/(1<<30)); d > 1 {
		t.Fatalf("memory GiB seconds %v", got["memory_gib_seconds"])
	}
	if got["wake_count"] != 1 || got["storage_gib_hours"] != 3 {
		t.Fatalf("wake count / storage: %v", got)
	}
	// 重复汇总是幂等的。
	if _, err := usage.RollupPeriod(ctx, hour); err != nil {
		t.Fatal(err)
	}
	if again := usageRecords(t, w.tenantA, id, hour); len(again) != len(got) || again["instance_running_seconds"] != got["instance_running_seconds"] {
		t.Fatalf("re-rollup changed the records: %v vs %v", again, got)
	}

	// 跨租户：租户 B 的作用域读不到。
	if err := db.WithScope(ctx, store.Scope{TenantID: w.tenantB}, func(q *sqlc.Queries) error {
		recs, err := q.ListInstanceUsage(ctx, sqlc.ListInstanceUsageParams{TenantID: w.tenantA, InstanceID: id, Since: pgts(hour)})
		if err == nil && len(recs) > 0 {
			t.Fatalf("tenant B read tenant A's usage: %d records", len(recs))
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// TestUsageRollupAcrossHours 用构造的运行区间验证跨小时拆分与补算进度。
func TestUsageRollupAcrossHours(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	ctx := context.Background()
	usage := service.NewUsageService(db, slog.New(slog.DiscardHandler))
	base := time.Date(2026, 1, 5, 10, 0, 0, 0, time.UTC)
	instance := "ins_01usageacrosshours00000000"
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO usage_events (tenant_id, project_id, user_id, instance_id, target_id, instance_class,
			sandbox_level, kind, started_at, ended_at, cpu_millis, memory_bytes)
			VALUES ($1, $2, $3, $4, 'tgt_x', 'standard-2c4g', 'standard', 'running', $5, $6, 2000, 4294967296)`,
			w.tenantA, w.p1, "usr_01usageacrosshours00000000", instance, base.Add(30*time.Minute), base.Add(75*time.Minute))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// 进度停在区间开始前：一次汇总补齐 10:00、11:00 两个小时（其余小时没有用量）。
	if err := db.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		return q.SetUsageRollupState(ctx, pgts(base.Add(-time.Hour)))
	}); err != nil {
		t.Fatal(err)
	}
	if err := usage.RollupUsage(ctx, base.Add(2*time.Hour+5*time.Minute)); err != nil {
		t.Fatal(err)
	}
	first := usageRecords(t, w.tenantA, instance, base)
	second := usageRecords(t, w.tenantA, instance, base.Add(time.Hour))
	if first["instance_running_seconds"] != 1800 || second["instance_running_seconds"] != 900 {
		t.Fatalf("split across hours: %v / %v", first, second)
	}
	if first["vcpu_seconds"] != 3600 || second["memory_gib_seconds"] != 3600 {
		t.Fatalf("resource seconds: %v / %v", first, second)
	}
	var last time.Time
	if err := db.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		v, err := q.GetUsageRollupState(ctx)
		last = v.Time
		return err
	}); err != nil || !last.Equal(base.Add(time.Hour)) {
		t.Fatalf("rollup state %v %v", last, err)
	}
}

func pgts(t time.Time) pgtype.Timestamptz { return pgtype.Timestamptz{Time: t, Valid: true} }

// usageRecords 返回实例在某个小时的各项用量（租户作用域读取）。
func usageRecords(t *testing.T, tenantID, instanceID string, hour time.Time) map[string]float64 {
	t.Helper()
	out := map[string]float64{}
	if err := db.WithScope(context.Background(), store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		recs, err := q.ListInstanceUsage(context.Background(), sqlc.ListInstanceUsageParams{TenantID: tenantID, InstanceID: instanceID, Since: pgts(hour)})
		for _, r := range recs {
			if r.PeriodStart.Time.Equal(hour) {
				out[r.Metric] = r.Value
			}
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return out
}
