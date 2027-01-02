package service

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

type r26bFakeTx struct {
	pgx.Tx
	db sqlc.DBTX
}

func (t *r26bFakeTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return t.db.Query(ctx, sql, args...)
}

func (t *r26bFakeTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return t.db.QueryRow(ctx, sql, args...)
}

func (t *r26bFakeTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return t.db.Exec(ctx, sql, args...)
}

type r26bVerifBenchDB struct {
	mu      sync.Mutex
	verifs  map[string]sqlc.RuntimeVerification
	order   []string
	insts   map[string]sqlc.AgentInstance
	rv      sqlc.RuntimeVersion
	dbDelay time.Duration
}

func (d *r26bVerifBenchDB) sleep() {
	if d.dbDelay > 0 {
		time.Sleep(d.dbDelay)
	}
}

func (d *r26bVerifBenchDB) Exec(_ context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	d.sleep()
	return pgconn.NewCommandTag("INSERT 1"), nil
}

func (d *r26bVerifBenchDB) Query(_ context.Context, query string, args ...any) (pgx.Rows, error) {
	d.sleep()
	if strings.Contains(query, "ListUnfinishedRuntimeVerifications") {
		afterID, _ := args[0].(string)
		d.mu.Lock()
		var out []sqlc.RuntimeVerification
		for _, id := range d.order {
			if afterID != "" && id <= afterID {
				continue
			}
			out = append(out, d.verifs[id])
		}
		d.mu.Unlock()
		return &structRows[sqlc.RuntimeVerification]{rows: out, idx: -1}, nil
	}
	return nil, fmt.Errorf("unexpected verif Query: %s", query)
}

func (d *r26bVerifBenchDB) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	d.sleep()
	switch {
	case strings.Contains(query, "LockRuntimeVerification"):
		id, _ := args[0].(string)
		d.mu.Lock()
		v, ok := d.verifs[id]
		d.mu.Unlock()
		if !ok {
			return errRow{err: pgx.ErrNoRows}
		}
		return funcRow{scan: func(dest ...any) error { return scanStructFields(v, dest...) }}
	case strings.Contains(query, "LockInstance"):
		id, _ := args[1].(string)
		d.mu.Lock()
		inst, ok := d.insts[id]
		d.mu.Unlock()
		if !ok {
			return errRow{err: pgx.ErrNoRows}
		}
		return funcRow{scan: func(dest ...any) error { return scanStructFields(inst, dest...) }}
	case strings.Contains(query, "GetRuntimeVersionByID"):
		return funcRow{scan: func(dest ...any) error { return scanStructFields(d.rv, dest...) }}
	case strings.Contains(query, "LockVerificationRuntime"):
		row := sqlc.LockVerificationRuntimeRow{MetadataRevision: d.rv.MetadataRevision, Status: d.rv.Status}
		return funcRow{scan: func(dest ...any) error { return scanStructFields(row, dest...) }}
	case strings.Contains(query, "LockPlatformDefaultRuntimeRevision"):
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*int64) = 1
			return nil
		}}
	case strings.Contains(query, "GetRuntimeRegistrationSettings"):
		return periodicSweeperBytesRow{raw: []byte(`{}`)}
	case strings.Contains(query, "UpdateRuntimeVerification"):
		id, _ := args[0].(string)
		status, _ := args[1].(string)
		d.mu.Lock()
		v := d.verifs[id]
		v.Status = status
		d.verifs[id] = v
		if inst, ok := d.insts[v.InstanceID.String]; ok {
			inst.State = string(domain.StatePurged)
			d.insts[v.InstanceID.String] = inst
		}
		d.mu.Unlock()
		return funcRow{scan: func(dest ...any) error { return scanStructFields(v, dest...) }}
	default:
		return errRow{err: fmt.Errorf("unexpected verif QueryRow: %s", query)}
	}
}

type r26bVerifBenchStore struct {
	db          *r26bVerifBenchDB
	maxTxHoldNS atomic.Int64
}

func (s *r26bVerifBenchStore) recordHold(d time.Duration) {
	ns := d.Nanoseconds()
	for {
		cur := s.maxTxHoldNS.Load()
		if ns <= cur || s.maxTxHoldNS.CompareAndSwap(cur, ns) {
			return
		}
	}
}

func (s *r26bVerifBenchStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }
func (s *r26bVerifBenchStore) WithTx(_ context.Context, fn func(*sqlc.Queries) error) error {
	start := time.Now()
	err := fn(sqlc.New(s.db))
	s.recordHold(time.Since(start))
	return err
}

func (s *r26bVerifBenchStore) WithScope(_ context.Context, _ store.Scope, fn func(*sqlc.Queries) error) error {
	start := time.Now()
	err := fn(sqlc.New(s.db))
	s.recordHold(time.Since(start))
	return err
}

func (s *r26bVerifBenchStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	start := time.Now()
	err := fn(sqlc.New(s.db), &r26bFakeTx{db: s.db})
	s.recordHold(time.Since(start))
	return err
}

type r26bDelaySelfChecker struct {
	delay time.Duration
}

func (c *r26bDelaySelfChecker) SelfCheck(ctx context.Context, _ sqlc.AgentInstance) ([]runtimeagent.Check, error) {
	t := time.NewTimer(c.delay)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-t.C:
	}
	return []runtimeagent.Check{
		{Name: "t3", Status: "pass"},
		{Name: "codex", Status: "pass"},
		{Name: "claude", Status: "pass"},
		{Name: "home_writable", Status: "pass"},
		{Name: "runtime_running", Status: "pass"},
	}, nil
}

type r26bDelayGateB struct {
	delay time.Duration
}

func (g *r26bDelayGateB) RunGateB(ctx context.Context, _ sqlc.RuntimeVerification, _ sqlc.RuntimeVersion, _ sqlc.AgentInstance) (GateBEvidence, string, error) {
	t := time.NewTimer(g.delay)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return GateBEvidence{}, domain.GateCoverageBlocked, ctx.Err()
	case <-t.C:
	}
	return GateBEvidence{ExpectedSteps: 1, ConsumedSteps: 1}, domain.GateCoveragePassed, nil
}

func BenchmarkR26B_RuntimeVerificationSweep(b *testing.B) {
	const count = 32
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	reportRaw, _ := json.Marshal(RuntimeVerificationReport{Checks: []runtimeagent.Check{}})
	rv := sqlc.RuntimeVersion{ID: "rt_1", Version: "1.0.0", Status: domain.RuntimeTesting, MetadataRevision: 1}

	db := &r26bVerifBenchDB{
		verifs:  make(map[string]sqlc.RuntimeVerification, count),
		order:   make([]string, count),
		insts:   make(map[string]sqlc.AgentInstance, count),
		rv:      rv,
		dbDelay: 200 * time.Microsecond,
	}
	reset := func() {
		db.mu.Lock()
		for i := range count {
			vid := fmt.Sprintf("rv_%02d", i)
			iid := fmt.Sprintf("ins_%02d", i)
			db.order[i] = vid
			db.verifs[vid] = sqlc.RuntimeVerification{
				ID:               vid,
				RuntimeVersionID: rv.ID,
				Status:           "running",
				InstanceID:       text(iid),
				TenantID:         "tnt_1",
				Report:           reportRaw,
				CreatedAt:        ts(now.Add(-time.Minute)),
				MetadataRevision: 1,
			}
			db.insts[iid] = sqlc.AgentInstance{
				ID:               iid,
				TenantID:         "tnt_1",
				State:            string(domain.StateRunning),
				RuntimeVersionID: rv.ID,
			}
		}
		db.mu.Unlock()
	}

	st := &r26bVerifBenchStore{db: db}
	svc := NewRuntimeVerificationService(st, audit.NewRecorder(clocktest.New(now)), nil, &r26bDelaySelfChecker{delay: 5 * time.Millisecond})
	svc.SetGateBRunner(&r26bDelayGateB{delay: 5 * time.Millisecond})

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		reset()
		st.maxTxHoldNS.Store(0)
		b.StartTimer()
		if err := svc.SweepVerifications(b.Context(), now); err != nil {
			b.Fatal(err)
		}
	}
	b.StopTimer()
	b.ReportMetric(float64(st.maxTxHoldNS.Load())/float64(time.Millisecond), "max_tx_hold_ms/op")
}

type r26bSandboxBenchDB struct {
	insts   []sqlc.AgentInstance
	dbDelay time.Duration
}

func (d *r26bSandboxBenchDB) sleep() {
	if d.dbDelay > 0 {
		time.Sleep(d.dbDelay)
	}
}

func (d *r26bSandboxBenchDB) Exec(_ context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	d.sleep()
	return pgconn.NewCommandTag("UPDATE 0"), nil
}

func (d *r26bSandboxBenchDB) Query(_ context.Context, query string, _ ...any) (pgx.Rows, error) {
	d.sleep()
	switch {
	case strings.Contains(query, "ListSessionCappedInstances"):
		return &structRows[sqlc.AgentInstance]{rows: append([]sqlc.AgentInstance(nil), d.insts...), idx: -1}, nil
	case strings.Contains(query, "CountRestartingInstancesByTarget"):
		return &structRows[sqlc.CountRestartingInstancesByTargetRow]{idx: -1}, nil
	default:
		return nil, fmt.Errorf("unexpected sandbox Query: %s", query)
	}
}

func (d *r26bSandboxBenchDB) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	d.sleep()
	switch {
	case strings.Contains(query, "GetPlatformSettings"):
		return sandboxSessionRow{val: sqlc.PlatformSetting{
			ID:              "default",
			SandboxInstance: []byte(`{"session_restart_warning_minutes":120}`),
		}}
	case strings.Contains(query, "LockInstance"):
		id, _ := args[1].(string)
		return sandboxSessionRow{val: sqlc.AgentInstance{
			ID:             id,
			State:          string(domain.StateRunning),
			DesiredState:   "running",
			StateChangedAt: ts(time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)),
		}}
	default:
		return sandboxSessionRow{err: fmt.Errorf("unexpected sandbox QueryRow: %s", query)}
	}
}

type r26bSandboxBenchStore struct {
	db *r26bSandboxBenchDB
}

func (s *r26bSandboxBenchStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }
func (s *r26bSandboxBenchStore) WithTx(_ context.Context, fn func(*sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *r26bSandboxBenchStore) WithScope(_ context.Context, _ store.Scope, fn func(*sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *r26bSandboxBenchStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	return fn(sqlc.New(s.db), &r26bFakeTx{db: s.db})
}

func BenchmarkR26B_SandboxSessionSweep(b *testing.B) {
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	var insts []sqlc.AgentInstance
	for i := range 16 {
		insts = append(insts, makeFreshSessionInstance(fmt.Sprintf("ins_w_%02d", i), "tnt_1", fmt.Sprintf("tgt_%02d", i), now, now.Add(90*time.Minute)))
	}
	for i := range 16 {
		insts = append(insts, makeFreshSessionInstance(fmt.Sprintf("ins_f_%02d", i), "tnt_1", fmt.Sprintf("tgt_%02d", i), now, now.Add(2*time.Minute)))
	}
	for i := range 32 {
		insts = append(insts, makeFreshSessionInstance(fmt.Sprintf("ins_i_%02d", i), "tnt_1", fmt.Sprintf("tgt_%02d", i%16), now, now.Add(20*time.Minute)))
	}
	db := &r26bSandboxBenchDB{insts: insts, dbDelay: 500 * time.Microsecond}
	activity := &fakeActivityReader{
		fn: func(ctx context.Context, _ sqlc.AgentInstance) (runtimeagent.Activity, error) {
			t := time.NewTimer(3 * time.Millisecond)
			defer t.Stop()
			select {
			case <-ctx.Done():
				return runtimeagent.Activity{}, ctx.Err()
			case <-t.C:
			}
			return runtimeagent.Activity{Known: true}, nil
		},
	}
	svc := newTestSandboxSessionService(&r26bSandboxBenchStore{db: db}, &fakeSessionDeadlines{drivers: []string{"e2b"}}, activity, SandboxSessionOptions{MaxRestarts: 5})

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := svc.SweepSessions(b.Context(), now); err != nil {
			b.Fatal(err)
		}
	}
}

type r26bRebuildCandidateRow struct {
	TenantID      string
	ProjectID     pgtype.Text
	CustomImageID string
	Revision      int32
	Platform      string
}

type r26bRebuildInsertedRow struct {
	ID            string
	TenantID      string
	CustomImageID string
	Revision      int32
	Platform      string
}

type r26bRebuildBenchDB struct {
	imgs      []sqlc.CustomImage
	platforms []string
	rtt       time.Duration
	sqlRTTs   atomic.Int64
}

func (d *r26bRebuildBenchDB) tick() {
	d.sqlRTTs.Add(1)
	if d.rtt > 0 {
		time.Sleep(d.rtt)
	}
}

func (d *r26bRebuildBenchDB) Exec(_ context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	d.tick()
	return pgconn.NewCommandTag("INSERT 1"), nil
}

func (d *r26bRebuildBenchDB) Query(_ context.Context, query string, args ...any) (pgx.Rows, error) {
	d.tick()
	switch {
	case strings.Contains(query, "ListAutoRebuildImages"):
		return &structRows[sqlc.CustomImage]{rows: d.imgs, idx: -1}, nil
	case strings.Contains(query, "ListResolvableImageBuilds"):
		return &structRows[sqlc.ListResolvableImageBuildsRow]{idx: -1}, nil
	case strings.Contains(query, "FROM custom_images") && strings.Contains(query, "CROSS JOIN unnest"):
		plats, _ := args[0].([]string)
		rows := make([]r26bRebuildCandidateRow, 0, len(d.imgs)*len(plats))
		for _, img := range d.imgs {
			for _, p := range plats {
				rows = append(rows, r26bRebuildCandidateRow{
					TenantID:      img.TenantID,
					ProjectID:     img.ProjectID,
					CustomImageID: img.ID,
					Revision:      img.PublishedRevision.Int32,
					Platform:      p,
				})
			}
		}
		return &structRows[r26bRebuildCandidateRow]{rows: rows, idx: -1}, nil
	case strings.Contains(query, "INSERT INTO custom_image_builds") && strings.Contains(query, "FROM unnest"):
		idsArg, _ := args[0].([]string)
		tenantsArg, _ := args[1].([]string)
		imgIDsArg, _ := args[3].([]string)
		revsArg, _ := args[4].([]int32)
		platsArg, _ := args[8].([]string)
		out := make([]r26bRebuildInsertedRow, len(idsArg))
		for i := range idsArg {
			out[i] = r26bRebuildInsertedRow{
				ID:            idsArg[i],
				TenantID:      tenantsArg[i],
				CustomImageID: imgIDsArg[i],
				Revision:      revsArg[i],
				Platform:      platsArg[i],
			}
		}
		return &structRows[r26bRebuildInsertedRow]{rows: out, idx: -1}, nil
	default:
		return nil, fmt.Errorf("unexpected rebuild Query: %s", query)
	}
}

func (d *r26bRebuildBenchDB) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	d.tick()
	switch {
	case strings.Contains(query, "GetPlatformSettings"):
		raw, _ := json.Marshal(map[string]any{"platforms": d.platforms})
		return sandboxSessionRow{val: sqlc.PlatformSetting{ID: "default", ImageBuild: raw}}
	case strings.Contains(query, "QueueImageBuild"):
		b := sqlc.CustomImageBuild{
			ID:               args[0].(string),
			TenantID:         args[1].(string),
			ProjectID:        args[2].(pgtype.Text),
			CustomImageID:    args[3].(string),
			Revision:         args[4].(int32),
			RuntimeVersionID: args[5].(string),
			BaseImageRef:     args[6].(string),
			Platform:         args[7].(string),
			Trigger:          args[8].(string),
			Status:           domain.BuildQueued,
		}
		return funcRow{scan: func(dest ...any) error { return scanStructFields(b, dest...) }}
	default:
		return errRow{err: fmt.Errorf("unexpected rebuild QueryRow: %s", query)}
	}
}

type r26bRebuildBenchStore struct {
	db *r26bRebuildBenchDB
}

func (s *r26bRebuildBenchStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }
func (s *r26bRebuildBenchStore) WithTx(_ context.Context, fn func(*sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *r26bRebuildBenchStore) WithScope(_ context.Context, _ store.Scope, fn func(*sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *r26bRebuildBenchStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	return fn(sqlc.New(s.db), &r26bFakeTx{db: s.db})
}

func BenchmarkR26B_QueueRuntimeRebuilds(b *testing.B) {
	const numImages = 500
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	imgs := make([]sqlc.CustomImage, numImages)
	for i := range numImages {
		imgs[i] = sqlc.CustomImage{
			ID:                fmt.Sprintf("cim_%04d", i),
			TenantID:          fmt.Sprintf("tnt_%03d", i%50),
			PublishedRevision: pgtype.Int4{Int32: 1, Valid: true},
			AutoRebuild:       true,
			Status:            domain.CustomImageActive,
		}
	}
	db := &r26bRebuildBenchDB{
		imgs:      imgs,
		platforms: []string{domain.PlatformAMD64, domain.PlatformARM64},
		rtt:       200 * time.Microsecond,
	}
	svc := &RuntimeRolloutService{
		store:        &r26bRebuildBenchStore{db: db},
		audit:        audit.NewRecorder(clocktest.New(now)),
		logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
		buildEnabled: true,
	}
	rv := sqlc.RuntimeVersion{
		ID:       "rt_pub_1",
		Status:   domain.RuntimePublished,
		ImageRef: "registry.example.com/opengent/runtime@sha256:" + strings.Repeat("a", 64),
	}

	b.ResetTimer()
	db.sqlRTTs.Store(0)
	for i := 0; i < b.N; i++ {
		queued, err := svc.QueueRuntimeRebuilds(b.Context(), rv)
		if err != nil {
			b.Fatal(err)
		}
		if queued != numImages*2 {
			b.Fatalf("queued = %d, want %d", queued, numImages*2)
		}
	}
	b.StopTimer()
	b.ReportMetric(float64(db.sqlRTTs.Load())/float64(b.N), "sql_rtts/op")
}

type r26bBatchSyncer struct {
	rtt      time.Duration
	single   atomic.Int64
	batch    atomic.Int64
	enqueued atomic.Int64
}

func (s *r26bBatchSyncer) EnqueueCapabilitySync(_ context.Context, _ pgx.Tx, _, _ string) error {
	s.single.Add(1)
	s.enqueued.Add(1)
	if s.rtt > 0 {
		time.Sleep(s.rtt)
	}
	return nil
}

func (s *r26bBatchSyncer) EnqueueCapabilitySyncManyTx(_ context.Context, _ pgx.Tx, items []lifecycle.CapabilitySyncArgs) error {
	s.batch.Add(1)
	s.enqueued.Add(int64(len(items)))
	if s.rtt > 0 {
		time.Sleep(s.rtt)
	}
	return nil
}

type r26bProviderPolicyBenchDB struct {
	policy    []byte
	tenantIDs []string
	rtt       time.Duration
	sqlRTTs   atomic.Int64
}

func (d *r26bProviderPolicyBenchDB) tick() {
	d.sqlRTTs.Add(1)
	if d.rtt > 0 {
		time.Sleep(d.rtt)
	}
}

func (d *r26bProviderPolicyBenchDB) Exec(_ context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	d.tick()
	return pgconn.NewCommandTag("INSERT 1"), nil
}

func (d *r26bProviderPolicyBenchDB) Query(_ context.Context, query string, _ ...any) (pgx.Rows, error) {
	d.tick()
	if strings.Contains(query, "ListActiveTenantIDs") {
		return &t3StringRows{vals: d.tenantIDs}, nil
	}
	return nil, fmt.Errorf("unexpected provider policy Query: %s", query)
}

func (d *r26bProviderPolicyBenchDB) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	d.tick()
	switch {
	case strings.Contains(query, "LockPlatformProviderPolicy"):
		return t3BytesRow{b: d.policy}
	case strings.Contains(query, "UpdatePlatformProviderPolicy"):
		if len(args) > 0 {
			if raw, ok := args[0].([]byte); ok {
				d.policy = append([]byte(nil), raw...)
			}
		}
		return t3BytesRow{b: d.policy}
	default:
		return errRow{err: fmt.Errorf("unexpected provider policy QueryRow: %s", query)}
	}
}

type r26bProviderPolicyBenchStore struct {
	db *r26bProviderPolicyBenchDB
}

func (s *r26bProviderPolicyBenchStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }
func (s *r26bProviderPolicyBenchStore) WithTx(_ context.Context, fn func(*sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *r26bProviderPolicyBenchStore) WithScope(_ context.Context, _ store.Scope, fn func(*sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *r26bProviderPolicyBenchStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	return fn(sqlc.New(s.db), &r26bFakeTx{db: s.db})
}

type r26bTenantT3Row struct {
	ID       string
	T3Policy []byte
}

type r26bT3PolicyRTTDB struct {
	*t3PolicyBenchDB
	rtt     time.Duration
	sqlRTTs atomic.Int64
}

func (d *r26bT3PolicyRTTDB) tick() {
	d.sqlRTTs.Add(1)
	if d.rtt > 0 {
		time.Sleep(d.rtt)
	}
}

func (d *r26bT3PolicyRTTDB) Exec(ctx context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	d.tick()
	if strings.Contains(query, "UPDATE agent_instances") && strings.Contains(query, "policy_generation = policy_generation + 1") {
		d.advanceGenCalls.Add(1)
		return pgconn.NewCommandTag("UPDATE 1"), nil
	}
	return d.t3PolicyBenchDB.Exec(ctx, query, args...)
}

func (d *r26bT3PolicyRTTDB) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	d.tick()
	switch {
	case strings.Contains(query, "SELECT id, t3_policy") && strings.Contains(query, "FROM tenants"):
		rows := make([]r26bTenantT3Row, 0, len(d.policyTenants))
		for _, tid := range d.policyTenants {
			rows = append(rows, r26bTenantT3Row{ID: tid, T3Policy: d.tenantPolicies[tid]})
		}
		return &structRows[r26bTenantT3Row]{rows: rows, idx: -1}, nil
	case strings.Contains(query, "SELECT DISTINCT tenant_id") && strings.Contains(query, "FROM agent_instances"):
		tids, _ := args[0].([]string)
		var active []string
		for _, tid := range tids {
			if len(d.instancesByTenant[tid]) > 0 {
				active = append(active, tid)
			}
		}
		return &t3StringRows{vals: active}, nil
	default:
		return d.t3PolicyBenchDB.Query(ctx, query, args...)
	}
}

func (d *r26bT3PolicyRTTDB) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	d.tick()
	return d.t3PolicyBenchDB.QueryRow(ctx, query, args...)
}

type r26bT3PolicyRTTStore struct {
	db *r26bT3PolicyRTTDB
}

func (s *r26bT3PolicyRTTStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }
func (s *r26bT3PolicyRTTStore) WithTx(_ context.Context, fn func(*sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *r26bT3PolicyRTTStore) WithScope(_ context.Context, _ store.Scope, fn func(*sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *r26bT3PolicyRTTStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	return fn(sqlc.New(s.db), &r26bFakeTx{db: s.db})
}

func BenchmarkR26B_PlatformPolicyBroadcast(b *testing.B) {
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	superCtx := t3HumanCtx("usr_super", true, "", "")

	b.Run("ProviderPolicy_Tighten_N500", func(b *testing.B) {
		tids := make([]string, 500)
		for i := range tids {
			tids[i] = fmt.Sprintf("tnt_%04d", i)
		}
		db := &r26bProviderPolicyBenchDB{
			tenantIDs: tids,
			rtt:       200 * time.Microsecond,
		}
		syncer := &r26bBatchSyncer{rtt: 200 * time.Microsecond}
		svc := NewProviderPolicyService(&r26bProviderPolicyBenchStore{db: db}, audit.NewRecorder(clocktest.New(now)), true, "https://gw.example.com")
		svc.SetInstanceSyncer(syncer)
		off := false

		b.ResetTimer()
		syncer.single.Store(0)
		syncer.batch.Store(0)
		for i := 0; i < b.N; i++ {
			b.StopTimer()
			db.policy = []byte(`{"allow_personal_provider_login":true,"allowed_personal_login_drivers":["codex"]}`)
			b.StartTimer()
			if _, err := svc.UpdatePlatformProviderPolicy(superCtx, UpdatePlatformProviderPolicyInput{
				AllowPersonalProviderLogin: &off,
			}); err != nil {
				b.Fatal(err)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(syncer.single.Load()+syncer.batch.Load())/float64(b.N), "enqueue_rtts/op")
	})

	for _, tc := range []struct {
		name          string
		numTenants    int
		activeTenants int
	}{
		{name: "T3Policy_N500_Idle100pct", numTenants: 500, activeTenants: 0},
		{name: "T3Policy_N500_Active5pct", numTenants: 500, activeTenants: 25},
	} {
		b.Run(tc.name, func(b *testing.B) {
			baseDB, _, _, _ := buildT3PolicyBenchFixture(b, t3PolicyBenchOpts{
				numTenants:   1,
				numInstances: 2,
				numProjects:  1,
				numMCPs:      2,
			})
			baseDB.policyTenants = make([]string, tc.numTenants)
			baseDB.tenantPolicies = make(map[string][]byte, tc.numTenants)
			sampleInsts := baseDB.instancesByTenant["tnt_1"]
			baseDB.instancesByTenant = make(map[string][]sqlc.AgentInstance, tc.activeTenants)
			for i := range tc.numTenants {
				tid := fmt.Sprintf("tnt_%04d", i)
				baseDB.policyTenants[i] = tid
				baseDB.tenantPolicies[tid] = []byte(`{}`)
				baseDB.tenantSecPolicies[tid] = []byte(`{"instance_model_gateway":true}`)
				if i < tc.activeTenants {
					rows := make([]sqlc.AgentInstance, len(sampleInsts))
					for j, inst := range sampleInsts {
						inst.ID = fmt.Sprintf("ins_%04d_%d", i, j)
						inst.TenantID = tid
						rows[j] = inst
					}
					baseDB.instancesByTenant[tid] = rows
				}
			}
			rttDB := &r26bT3PolicyRTTDB{t3PolicyBenchDB: baseDB, rtt: 200 * time.Microsecond}
			syncer := &r26bBatchSyncer{rtt: 200 * time.Microsecond}
			svc := NewT3PolicyService(&r26bT3PolicyRTTStore{db: rttDB}, audit.NewRecorder(clocktest.New(now)))
			svc.SetInstanceSyncer(syncer)
			svc.SetPolicyRuntime(nil, true)
			org := "Broadcast Corp"

			b.ResetTimer()
			rttDB.sqlRTTs.Store(0)
			syncer.single.Store(0)
			syncer.batch.Store(0)
			for i := 0; i < b.N; i++ {
				b.StopTimer()
				baseDB.platformPolicy = []byte(`{}`)
				b.StartTimer()
				if _, err := svc.UpdatePlatformPolicy(superCtx, UpdatePlatformT3PolicyInput{Organization: &org}); err != nil {
					b.Fatal(err)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(rttDB.sqlRTTs.Load())/float64(b.N), "sql_rtts/op")
			b.ReportMetric(float64(syncer.single.Load()+syncer.batch.Load())/float64(b.N), "enqueue_rtts/op")
		})
	}
}

type r26bAccountRows struct {
	pgx.Rows
	rows []sqlc.ListModelGatewayAccountsRow
	idx  int
}

func (*r26bAccountRows) Close()                                       {}
func (*r26bAccountRows) Err() error                                   { return nil }
func (*r26bAccountRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (*r26bAccountRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (*r26bAccountRows) RawValues() [][]byte                          { return nil }
func (*r26bAccountRows) Conn() *pgx.Conn                              { return nil }
func (*r26bAccountRows) Values() ([]any, error)                       { return nil, nil }
func (r *r26bAccountRows) Next() bool                                 { r.idx++; return r.idx < len(r.rows) }

func (r *r26bAccountRows) Scan(dest ...any) error {
	row := r.rows[r.idx]
	if err := scanStructFields(row.ModelGatewayAccount, dest[:len(dest)-1]...); err != nil {
		return err
	}
	*dest[len(dest)-1].(*string) = row.CredentialLast4
	return nil
}

type r26bDeleteProvBenchDB struct {
	provider sqlc.ModelGatewayProvider
	accounts []sqlc.ListModelGatewayAccountsRow
	secrets  map[string]sqlc.Secret
}

func (d *r26bDeleteProvBenchDB) Exec(_ context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	return pgconn.NewCommandTag("DELETE 1"), nil
}

func (d *r26bDeleteProvBenchDB) Query(_ context.Context, query string, _ ...any) (pgx.Rows, error) {
	switch {
	case strings.Contains(query, "ListModelGatewayAccounts"):
		return &r26bAccountRows{rows: d.accounts, idx: -1}, nil
	case strings.Contains(query, "ListModelGatewayAccountSecretIDs"):
		return &t3StringRows{}, nil
	default:
		return &secretEmptyRows{}, nil
	}
}

func (d *r26bDeleteProvBenchDB) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	switch {
	case strings.Contains(query, "GetModelGatewayProvider"):
		return funcRow{scan: func(dest ...any) error { return scanStructFields(d.provider, dest...) }}
	case strings.Contains(query, "GetSecret"):
		id, _ := args[1].(string)
		sec, ok := d.secrets[id]
		if !ok {
			return errRow{err: pgx.ErrNoRows}
		}
		return funcRow{scan: func(dest ...any) error { return scanStructFields(sec, dest...) }}
	default:
		return errRow{err: pgx.ErrNoRows}
	}
}

type r26bDeleteProvBenchStore struct {
	db *r26bDeleteProvBenchDB
}

func (s *r26bDeleteProvBenchStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }
func (s *r26bDeleteProvBenchStore) WithTx(_ context.Context, fn func(*sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *r26bDeleteProvBenchStore) WithScope(_ context.Context, _ store.Scope, fn func(*sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *r26bDeleteProvBenchStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	return fn(sqlc.New(s.db), &r26bFakeTx{db: s.db})
}

type r26bRevokeSubTransport struct {
	periodicSweeperStubSubTransport
	delay       time.Duration
	calls       atomic.Int64
	inFlight    atomic.Int64
	maxInFlight atomic.Int64
}

func (t *r26bRevokeSubTransport) RevokeSubscriptionToken(ctx context.Context, _ gateway.SubscriptionRevokeTokenRequest) (gateway.SubscriptionRevokeTokenResponse, error) {
	cur := t.inFlight.Add(1)
	for {
		m := t.maxInFlight.Load()
		if cur <= m || t.maxInFlight.CompareAndSwap(m, cur) {
			break
		}
	}
	defer t.inFlight.Add(-1)
	t.calls.Add(1)
	timer := time.NewTimer(t.delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return gateway.SubscriptionRevokeTokenResponse{}, ctx.Err()
	case <-timer.C:
		return gateway.SubscriptionRevokeTokenResponse{}, nil
	}
}

func BenchmarkR26B_DeleteProviderRevoke(b *testing.B) {
	const numAccounts = 100
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	box, err := secret.New(make([]byte, 32))
	if err != nil {
		b.Fatal(err)
	}
	accounts := make([]sqlc.ListModelGatewayAccountsRow, numAccounts)
	secrets := make(map[string]sqlc.Secret, numAccounts)
	for i := range numAccounts {
		aid := fmt.Sprintf("mga_%03d", i)
		sid := fmt.Sprintf("sec_%03d", i)
		enc, err := sealSecret(box, "tnt_1", sid, `{"refresh_token":"tok"}`)
		if err != nil {
			b.Fatal(err)
		}
		accounts[i] = sqlc.ListModelGatewayAccountsRow{
			ModelGatewayAccount: sqlc.ModelGatewayAccount{
				ID:           aid,
				TenantID:     "tnt_1",
				ProviderID:   "mgp_1",
				SecretID:     text(sid),
				TokenVersion: 1,
			},
		}
		secrets[sid] = sqlc.Secret{
			ID:         sid,
			TenantID:   "tnt_1",
			ValueEnc:   enc,
			AadVersion: 0,
		}
	}
	db := &r26bDeleteProvBenchDB{
		provider: sqlc.ModelGatewayProvider{
			ID:               "mgp_1",
			TenantID:         "tnt_1",
			PluginKey:        "opengent",
			Name:             "ChatGPT Sub",
			UpstreamProvider: domain.UpstreamChatGPT,
			Status:           domain.GatewayStatusActive,
		},
		accounts: accounts,
		secrets:  secrets,
	}
	tr := &r26bRevokeSubTransport{delay: 3 * time.Millisecond}
	svc := NewModelGatewayService(&r26bDeleteProvBenchStore{db: db}, audit.NewRecorder(clocktest.New(now)), box)
	svc.clock = clocktest.New(now)
	svc.logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	svc.subscriptions = tr

	adminCtx := tenant.With(
		auth.WithIdentity(b.Context(), auth.Identity{UserID: "usr_admin"}),
		tenant.Scope{TenantID: "tnt_1", Role: authz.TenantAdmin},
	)

	b.ResetTimer()
	tr.calls.Store(0)
	tr.maxInFlight.Store(0)
	for i := 0; i < b.N; i++ {
		if _, err := svc.DeleteProvider(adminCtx, "mgp_1", false); err != nil {
			b.Fatal(err)
		}
	}
	b.StopTimer()
	if got := tr.calls.Load(); got != int64(numAccounts*b.N) {
		b.Fatalf("RevokeSubscriptionToken calls = %d, want %d", got, numAccounts*b.N)
	}
	b.ReportMetric(float64(tr.maxInFlight.Load()), "max_in_flight")
}
