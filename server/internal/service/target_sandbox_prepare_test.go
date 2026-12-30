package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

type stubNonPreparerSandboxDriver struct{}

func (stubNonPreparerSandboxDriver) Capabilities() provider.Capabilities {
	return provider.Capabilities{}
}

func (stubNonPreparerSandboxDriver) Check(_ context.Context, _ sandbox.Target) provider.SandboxCheck {
	return provider.SandboxCheck{Reachable: true, Authorized: true}
}

type prepareCall struct {
	targetID string
	tenantID string
	driver   string
	apiKey   string
	image    string
	res      provider.Resources
}

type stubTemplatePreparerDriver struct {
	stubNonPreparerSandboxDriver
	mu        sync.Mutex
	calls     []prepareCall
	onPrepare func(ctx context.Context, t sandbox.Target, image string, res provider.Resources) error
}

func (d *stubTemplatePreparerDriver) Prepare(ctx context.Context, t sandbox.Target, image string, res provider.Resources) error {
	d.mu.Lock()
	d.calls = append(d.calls, prepareCall{
		targetID: t.ID,
		tenantID: t.TenantID,
		driver:   t.Driver,
		apiKey:   t.APIKey,
		image:    image,
		res:      res,
	})
	fn := d.onPrepare
	d.mu.Unlock()
	if fn != nil {
		return fn(ctx, t, image, res)
	}
	return nil
}

func (d *stubTemplatePreparerDriver) snapshotCalls() []prepareCall {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]prepareCall, len(d.calls))
	copy(out, d.calls)
	return out
}

type recordedPrewarmAudit struct {
	tenantID   string
	action     string
	resourceID string
	result     string
}

type fakeSandboxPrepareDB struct {
	mu               sync.Mutex
	driverSettings   []byte
	healthRows       []sqlc.ListPlatformTargetHealthRowsRow
	tenants          map[string]sqlc.Tenant
	configs          map[string]sqlc.TargetSandboxConfig
	defaultClasses   map[string]sqlc.InstanceClass
	classErrByTenant map[string]error
	defaultRuntime   sqlc.RuntimeVersion
	auditRecords     []recordedPrewarmAudit
	queryCount       atomic.Int64
}

func (db *fakeSandboxPrepareDB) Exec(_ context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	if strings.Contains(query, "-- name: InsertAuditLog ") {
		db.mu.Lock()
		if len(args) >= 12 {
			var tenantID string
			if t, ok := args[1].(pgtype.Text); ok {
				tenantID = t.String
			}
			action, _ := args[7].(string)
			resourceID, _ := args[9].(string)
			result, _ := args[11].(string)
			db.auditRecords = append(db.auditRecords, recordedPrewarmAudit{
				tenantID:   tenantID,
				action:     action,
				resourceID: resourceID,
				result:     result,
			})
		}
		db.mu.Unlock()
		return pgconn.NewCommandTag("INSERT 0 1"), nil
	}
	return pgconn.CommandTag{}, errors.New("unexpected exec: " + query)
}

func (db *fakeSandboxPrepareDB) Query(_ context.Context, query string, args ...any) (pgx.Rows, error) {
	db.queryCount.Add(1)
	db.mu.Lock()
	defer db.mu.Unlock()

	switch {
	case strings.Contains(query, "-- name: ListPlatformTargetHealthRows "):
		rows := slices.Clone(db.healthRows)
		return &fakeHealthRows{rows: rows, idx: -1}, nil
	case strings.Contains(query, "-- name: ListTenants "):
		statusArg := args[1].(pgtype.Text)
		idsArg := args[3].([]string)
		limit := int(args[6].(int32))
		var out []sqlc.Tenant
		for _, id := range idsArg {
			tn, ok := db.tenants[id]
			if !ok || tn.System {
				continue
			}
			if statusArg.Valid && tn.Status != statusArg.String {
				continue
			}
			out = append(out, tn)
			if len(out) >= limit {
				break
			}
		}
		return &fakeTenantRows{rows: out, idx: -1}, nil
	case strings.Contains(query, "-- name: ListTargetSandboxConfigsByTargets "):
		tenantID := args[0].(string)
		targetIDs := args[1].([]string)
		var out []sqlc.ListTargetSandboxConfigsByTargetsRow
		for _, targetID := range targetIDs {
			if cfg, ok := db.configs[tenantID+"/"+targetID]; ok {
				out = append(out, sandboxConfigListRow(cfg))
			}
		}
		return &fakeSandboxConfigRows{rows: out, idx: -1}, nil
	default:
		return nil, errors.New("unexpected query: " + query)
	}
}

func (db *fakeSandboxPrepareDB) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	db.queryCount.Add(1)
	db.mu.Lock()
	defer db.mu.Unlock()

	switch {
	case strings.Contains(query, "-- name: GetSandboxDriverSettings "):
		raw := db.driverSettings
		if raw == nil {
			raw = []byte(`{}`)
		}
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*[]byte) = slices.Clone(raw)
			return nil
		}}
	case strings.Contains(query, "-- name: GetTargetSandboxConfig "):
		tenantID := args[0].(string)
		targetID := args[1].(string)
		cfg, ok := db.configs[tenantID+"/"+targetID]
		if !ok {
			return errRow{err: pgx.ErrNoRows}
		}
		return funcRow{scan: func(dest ...any) error {
			scanSandboxConfig(cfg, dest)
			return nil
		}}
	case strings.Contains(query, "-- name: CountInstanceClasses "):
		tenantID := args[0].(string)
		if err := db.classErrByTenant[tenantID]; err != nil {
			return errRow{err: err}
		}
		var n int64
		if _, ok := db.defaultClasses[tenantID]; ok {
			n = 1
		}
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*int64) = n
			return nil
		}}
	case strings.Contains(query, "-- name: GetDefaultInstanceClass "):
		tenantID := args[0].(string)
		if err := db.classErrByTenant[tenantID]; err != nil {
			return errRow{err: err}
		}
		cls, ok := db.defaultClasses[tenantID]
		if !ok {
			return errRow{err: pgx.ErrNoRows}
		}
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*string) = cls.ID
			*dest[1].(*string) = cls.TenantID
			*dest[2].(*string) = cls.Key
			*dest[3].(*string) = cls.Name
			*dest[4].(*int64) = cls.CpuMillis
			*dest[5].(*int64) = cls.MemoryBytes
			*dest[6].(*int64) = cls.DiskBytes
			*dest[7].(*string) = cls.SandboxLevel
			*dest[8].(*[]string) = cls.AllowedTargetTypes
			*dest[9].(*[]string) = cls.AllowedProjectIds
			*dest[10].(*bool) = cls.IsDefault
			*dest[11].(*pgtype.Timestamptz) = cls.CreatedAt
			*dest[12].(*pgtype.Timestamptz) = cls.UpdatedAt
			*dest[13].(*bool) = cls.AllowMemberSshTargets
			return nil
		}}
	case strings.Contains(query, "-- name: GetDefaultRuntimeVersion "):
		rv := db.defaultRuntime
		if rv.ID == "" {
			return errRow{err: pgx.ErrNoRows}
		}
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*string) = rv.ID
			*dest[1].(*string) = rv.Version
			*dest[2].(*string) = rv.ImageRef
			*dest[7].(*string) = rv.Status
			*dest[8].(*bool) = rv.IsDefault
			return nil
		}}
	default:
		return errRow{err: errors.New("unexpected queryrow: " + query)}
	}
}

func scanSandboxConfig(cfg sqlc.TargetSandboxConfig, dest []any) {
	*dest[0].(*string) = cfg.TargetID
	*dest[1].(*string) = cfg.TenantID
	*dest[2].(*string) = cfg.Driver
	*dest[3].(*string) = cfg.Hosting
	*dest[4].(*string) = cfg.Endpoint
	*dest[5].(*string) = cfg.Region
	*dest[6].(*string) = cfg.DataProcessor
	*dest[7].(*int32) = cfg.MaxConcurrency
	*dest[8].(*[]byte) = slices.Clone(cfg.CredentialEnc)
	*dest[9].(*string) = cfg.KeyLast4
	*dest[10].(*[]byte) = slices.Clone(cfg.CheckResult)
	*dest[11].(*pgtype.Timestamptz) = cfg.CheckedAt
	*dest[12].(*bool) = cfg.Healthy
	*dest[13].(*pgtype.Text) = cfg.CreatedBy
	*dest[14].(*pgtype.Timestamptz) = cfg.CreatedAt
	*dest[15].(*pgtype.Timestamptz) = cfg.UpdatedAt
	*dest[16].(*string) = cfg.SandboxUrl
	*dest[17].(*string) = cfg.EgressPolicy
	*dest[18].(*string) = cfg.PlatformEntry
	*dest[19].(*[]byte) = slices.Clone(cfg.Options)
	*dest[20].(*string) = cfg.EgressMode
	*dest[21].(*string) = cfg.PlatformEntryMigration
	*dest[22].(*[]byte) = slices.Clone(cfg.Settings)
}

type fakeHealthRows struct {
	pgx.Rows
	rows []sqlc.ListPlatformTargetHealthRowsRow
	idx  int
}

func (*fakeHealthRows) Close()     {}
func (*fakeHealthRows) Err() error { return nil }
func (r *fakeHealthRows) Next() bool {
	r.idx++
	return r.idx < len(r.rows)
}

func (r *fakeHealthRows) Scan(dest ...any) error {
	row := r.rows[r.idx]
	*dest[0].(*string) = row.ID
	*dest[1].(*string) = row.TenantID
	*dest[2].(*string) = row.Type
	*dest[3].(*string) = row.AccessMode
	*dest[4].(*bool) = row.K8sHealthy
	*dest[5].(*bool) = row.HasSandboxCfg
	*dest[6].(*string) = row.SandboxKeyLast4
	*dest[7].(*bool) = row.SandboxHealthy
	*dest[8].(*string) = row.SandboxDriver
	return nil
}

type fakeTenantRows struct {
	pgx.Rows
	rows []sqlc.Tenant
	idx  int
}

func (*fakeTenantRows) Close()     {}
func (*fakeTenantRows) Err() error { return nil }
func (r *fakeTenantRows) Next() bool {
	r.idx++
	return r.idx < len(r.rows)
}

func (r *fakeTenantRows) Scan(dest ...any) error {
	row := r.rows[r.idx]
	*dest[0].(*string) = row.ID
	*dest[1].(*string) = row.Name
	*dest[2].(*string) = row.Slug
	*dest[3].(*string) = row.Status
	*dest[17].(*bool) = row.System
	return nil
}

type fakeSandboxConfigRows struct {
	pgx.Rows
	rows []sqlc.ListTargetSandboxConfigsByTargetsRow
	idx  int
}

func (*fakeSandboxConfigRows) Close()     {}
func (*fakeSandboxConfigRows) Err() error { return nil }
func (r *fakeSandboxConfigRows) Next() bool {
	r.idx++
	return r.idx < len(r.rows)
}

func (r *fakeSandboxConfigRows) Scan(dest ...any) error {
	return scanStructFields(r.rows[r.idx], dest...)
}

type fakeSandboxPrepareStore struct{ db *fakeSandboxPrepareDB }

func (s *fakeSandboxPrepareStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }
func (s *fakeSandboxPrepareStore) WithTx(_ context.Context, fn func(q *sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *fakeSandboxPrepareStore) WithScope(_ context.Context, _ store.Scope, fn func(q *sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *fakeSandboxPrepareStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	return fn(sqlc.New(s.db), nil)
}

func newTestSecretBox(t *testing.T) *secret.Box {
	t.Helper()
	box, err := secret.New([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	return box
}

func sealSandboxKey(t *testing.T, box *secret.Box, tenantID, targetID, apiKey string) []byte {
	t.Helper()
	enc, err := box.Seal([]byte(apiKey), sandboxCredentialPurpose(tenantID, targetID))
	if err != nil {
		t.Fatal(err)
	}
	return enc
}

func addFakeSandboxTarget(t *testing.T, db *fakeSandboxPrepareDB, box *secret.Box, tenantID, targetID, driver, apiKey string, healthy bool) {
	t.Helper()
	var enc []byte
	last4 := ""
	if apiKey != "" {
		enc = sealSandboxKey(t, box, tenantID, targetID, apiKey)
		last4 = secret.Last4(apiKey)
	}
	db.healthRows = append(db.healthRows, sqlc.ListPlatformTargetHealthRowsRow{
		ID:              targetID,
		TenantID:        tenantID,
		Type:            "sandbox",
		HasSandboxCfg:   true,
		SandboxKeyLast4: last4,
		SandboxHealthy:  healthy,
		SandboxDriver:   driver,
	})
	db.configs[tenantID+"/"+targetID] = sqlc.TargetSandboxConfig{
		TargetID:      targetID,
		TenantID:      tenantID,
		Driver:        driver,
		Hosting:       domain.SandboxSaaS,
		CredentialEnc: enc,
		KeyLast4:      last4,
		Healthy:       healthy,
		Options:       []byte(`{}`),
		Settings:      []byte(`{}`),
	}
}

func TestPrepareDefaultRuntimeTemplatesPreparesReadyTargetsAndAudits(t *testing.T) {
	box := newTestSecretBox(t)
	rv := sqlc.RuntimeVersion{
		ID:        "rtv_20261218",
		Version:   "1.9.0",
		ImageRef:  "ghcr.io/opengent/runtime:1.9.0@sha256:abc",
		Status:    domain.RuntimePublished,
		IsDefault: true,
	}
	db := &fakeSandboxPrepareDB{
		driverSettings: []byte(`{"hidden_drivers":["vercel"]}`),
		defaultRuntime: rv,
		tenants: map[string]sqlc.Tenant{
			"tnt_1":         {ID: "tnt_1", Status: domain.TenantActive},
			"tnt_2":         {ID: "tnt_2", Status: domain.TenantActive},
			"tnt_suspended": {ID: "tnt_suspended", Status: domain.TenantSuspended},
			ids.PoolTenant:  {ID: ids.PoolTenant, Status: domain.TenantActive, System: true},
		},
		configs: map[string]sqlc.TargetSandboxConfig{},
		defaultClasses: map[string]sqlc.InstanceClass{
			"tnt_1": {ID: "cls_1", TenantID: "tnt_1", Key: "standard", CpuMillis: 2000, MemoryBytes: 4 << 30, DiskBytes: 20 << 30, IsDefault: true},
			"tnt_2": {ID: "cls_2", TenantID: "tnt_2", Key: "large", CpuMillis: 4000, MemoryBytes: 8 << 30, DiskBytes: 40 << 30, IsDefault: true},
		},
	}

	addFakeSandboxTarget(t, db, box, "tnt_1", "tgt_e2b_ready", domain.SandboxDriverE2B, "sk-e2b-secret-1111", true)
	addFakeSandboxTarget(t, db, box, "tnt_2", "tgt_daytona_ready", domain.SandboxDriverDaytona, "sk-daytona-secret-2222", true)

	addFakeSandboxTarget(t, db, box, "tnt_1", "tgt_e2b_unhealthy", domain.SandboxDriverE2B, "sk-unhealthy-3333", false)
	addFakeSandboxTarget(t, db, box, "tnt_1", "tgt_e2b_nocred", domain.SandboxDriverE2B, "", true)
	addFakeSandboxTarget(t, db, box, "tnt_1", "tgt_opensandbox_ready", domain.SandboxDriverOpenSandbox, "sk-open-4444", true)
	addFakeSandboxTarget(t, db, box, "tnt_1", "tgt_vercel_hidden", domain.SandboxDriverVercel, "sk-vercel-5555", true)
	addFakeSandboxTarget(t, db, box, "tnt_1", "tgt_unregistered", domain.SandboxDriverSpace, "sk-space-6666", true)
	addFakeSandboxTarget(t, db, box, "tnt_suspended", "tgt_suspended_e2b", domain.SandboxDriverE2B, "sk-susp-7777", true)
	addFakeSandboxTarget(t, db, box, ids.PoolTenant, "tgt_pool_e2b", domain.SandboxDriverE2B, "sk-pool-8888", true)
	db.healthRows = append(db.healthRows, sqlc.ListPlatformTargetHealthRowsRow{
		ID: "tgt_docker_1", TenantID: "tnt_1", Type: "docker",
	})

	e2bDriver := &stubTemplatePreparerDriver{}
	daytonaDriver := &stubTemplatePreparerDriver{}
	vercelDriver := &stubTemplatePreparerDriver{}

	svc := &TargetService{
		store:  &fakeSandboxPrepareStore{db: db},
		audit:  audit.NewRecorder(clock.Real{}),
		box:    box,
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		sandboxDrivers: map[string]SandboxDriver{
			domain.SandboxDriverE2B:         e2bDriver,
			domain.SandboxDriverDaytona:     daytonaDriver,
			domain.SandboxDriverVercel:      vercelDriver,
			domain.SandboxDriverOpenSandbox: stubNonPreparerSandboxDriver{},
		},
	}

	got := svc.prepareDefaultRuntimeTemplates(context.Background(), rv)
	if got != 2 {
		t.Fatalf("prepareDefaultRuntimeTemplates() = %d, want 2", got)
	}

	e2bCalls := e2bDriver.snapshotCalls()
	if len(e2bCalls) != 1 {
		t.Fatalf("e2b Prepare calls = %d, want 1 (%+v)", len(e2bCalls), e2bCalls)
	}
	if e2bCalls[0].targetID != "tgt_e2b_ready" || e2bCalls[0].tenantID != "tnt_1" ||
		e2bCalls[0].image != rv.ImageRef || e2bCalls[0].apiKey != "sk-e2b-secret-1111" ||
		e2bCalls[0].res != (provider.Resources{CPUMillis: 2000, MemoryBytes: 4 << 30, DiskBytes: 20 << 30}) {
		t.Fatalf("unexpected e2b Prepare call: %+v", e2bCalls[0])
	}

	daytonaCalls := daytonaDriver.snapshotCalls()
	if len(daytonaCalls) != 1 {
		t.Fatalf("daytona Prepare calls = %d, want 1 (%+v)", len(daytonaCalls), daytonaCalls)
	}
	if daytonaCalls[0].targetID != "tgt_daytona_ready" || daytonaCalls[0].tenantID != "tnt_2" ||
		daytonaCalls[0].image != rv.ImageRef || daytonaCalls[0].apiKey != "sk-daytona-secret-2222" ||
		daytonaCalls[0].res != (provider.Resources{CPUMillis: 4000, MemoryBytes: 8 << 30, DiskBytes: 40 << 30}) {
		t.Fatalf("unexpected daytona Prepare call: %+v", daytonaCalls[0])
	}

	if len(vercelDriver.snapshotCalls()) != 0 {
		t.Fatalf("hidden vercel driver must not be prepared, got %+v", vercelDriver.snapshotCalls())
	}
	db.mu.Lock()
	gotAudits := slices.Clone(db.auditRecords)
	db.mu.Unlock()
	if len(gotAudits) != 2 {
		t.Fatalf("expected 2 prewarmSandboxTemplate audit entries, got %d (%+v)", len(gotAudits), gotAudits)
	}
	byTarget := map[string]recordedPrewarmAudit{}
	for _, rec := range gotAudits {
		byTarget[rec.resourceID] = rec
	}
	if rec := byTarget["tgt_e2b_ready"]; rec.tenantID != "tnt_1" || rec.action != "prewarmSandboxTemplate" || rec.result != audit.ResultSuccess {
		t.Fatalf("unexpected e2b audit record: %+v", rec)
	}
	if rec := byTarget["tgt_daytona_ready"]; rec.tenantID != "tnt_2" || rec.action != "prewarmSandboxTemplate" || rec.result != audit.ResultSuccess {
		t.Fatalf("unexpected daytona audit record: %+v", rec)
	}
}

func TestPrepareDefaultRuntimeTemplatesSkipsInvalidOrNonDefaultRuntime(t *testing.T) {
	box := newTestSecretBox(t)
	db := &fakeSandboxPrepareDB{
		tenants:        map[string]sqlc.Tenant{"tnt_1": {ID: "tnt_1", Status: domain.TenantActive}},
		configs:        map[string]sqlc.TargetSandboxConfig{},
		defaultClasses: map[string]sqlc.InstanceClass{"tnt_1": {ID: "cls_1", TenantID: "tnt_1", CpuMillis: 2000, MemoryBytes: 4 << 30, DiskBytes: 20 << 30, IsDefault: true}},
	}
	addFakeSandboxTarget(t, db, box, "tnt_1", "tgt_1", domain.SandboxDriverE2B, "sk-key-1111", true)
	drv := &stubTemplatePreparerDriver{}
	svc := &TargetService{
		store:          &fakeSandboxPrepareStore{db: db},
		box:            box,
		logger:         slog.New(slog.NewTextHandler(io.Discard, nil)),
		sandboxDrivers: map[string]SandboxDriver{domain.SandboxDriverE2B: drv},
	}

	cases := []sqlc.RuntimeVersion{
		{ID: "rtv_1", ImageRef: "ghcr.io/opengent/runtime:1", Status: domain.RuntimeTesting, IsDefault: true},
		{ID: "rtv_2", ImageRef: "ghcr.io/opengent/runtime:1", Status: domain.RuntimeDeprecated, IsDefault: true},
		{ID: "rtv_3", ImageRef: "ghcr.io/opengent/runtime:1", Status: domain.RuntimeBlocked, IsDefault: true},
		{ID: "rtv_4", ImageRef: "", Status: domain.RuntimePublished, IsDefault: true},
		{ID: "rtv_5", ImageRef: "   ", Status: domain.RuntimePublished, IsDefault: true},
		{ID: "rtv_6", ImageRef: "ghcr.io/opengent/runtime:1", Status: domain.RuntimePublished, IsDefault: false},
	}
	for _, rv := range cases {
		if got := svc.prepareDefaultRuntimeTemplates(context.Background(), rv); got != 0 {
			t.Fatalf("prepareDefaultRuntimeTemplates(%+v) = %d, want 0", rv, got)
		}
	}
	if db.queryCount.Load() != 0 {
		t.Fatalf("expected zero DB queries for invalid/non-default runtimes, got %d", db.queryCount.Load())
	}
	if len(drv.snapshotCalls()) != 0 {
		t.Fatalf("expected zero Prepare calls, got %d", len(drv.snapshotCalls()))
	}
}

func TestPrepareDefaultRuntimeTemplatesAbortsWhenRuntimeNoLongerDefault(t *testing.T) {
	box := newTestSecretBox(t)
	rv := sqlc.RuntimeVersion{ID: "rtv_old", ImageRef: "ghcr.io/opengent/runtime:old", Status: domain.RuntimePublished, IsDefault: true}
	db := &fakeSandboxPrepareDB{
		defaultRuntime: sqlc.RuntimeVersion{ID: "rtv_new", ImageRef: "ghcr.io/opengent/runtime:new", Status: domain.RuntimePublished, IsDefault: true},
		tenants:        map[string]sqlc.Tenant{"tnt_1": {ID: "tnt_1", Status: domain.TenantActive}},
		configs:        map[string]sqlc.TargetSandboxConfig{},
		defaultClasses: map[string]sqlc.InstanceClass{"tnt_1": {ID: "cls_1", TenantID: "tnt_1", CpuMillis: 2000, MemoryBytes: 4 << 30, DiskBytes: 20 << 30, IsDefault: true}},
	}
	addFakeSandboxTarget(t, db, box, "tnt_1", "tgt_1", domain.SandboxDriverE2B, "sk-key-1111", true)
	drv := &stubTemplatePreparerDriver{}
	svc := &TargetService{
		store:          &fakeSandboxPrepareStore{db: db},
		box:            box,
		logger:         slog.New(slog.NewTextHandler(io.Discard, nil)),
		sandboxDrivers: map[string]SandboxDriver{domain.SandboxDriverE2B: drv},
	}
	if got := svc.prepareDefaultRuntimeTemplates(context.Background(), rv); got != 0 {
		t.Fatalf("superseded runtime prepared = %d, want 0", got)
	}
	if len(drv.snapshotCalls()) != 0 {
		t.Fatalf("superseded runtime must not call Prepare, got %d calls", len(drv.snapshotCalls()))
	}
}

func TestPrepareDefaultRuntimeTemplatesConcurrencyLimit(t *testing.T) {
	box := newTestSecretBox(t)
	rv := sqlc.RuntimeVersion{ID: "rtv_conc", ImageRef: "ghcr.io/opengent/runtime:conc", Status: domain.RuntimePublished, IsDefault: true}
	db := &fakeSandboxPrepareDB{
		defaultRuntime: rv,
		tenants:        map[string]sqlc.Tenant{"tnt_1": {ID: "tnt_1", Status: domain.TenantActive}},
		configs:        map[string]sqlc.TargetSandboxConfig{},
		defaultClasses: map[string]sqlc.InstanceClass{
			"tnt_1": {ID: "cls_1", TenantID: "tnt_1", CpuMillis: 2000, MemoryBytes: 4 << 30, DiskBytes: 20 << 30, IsDefault: true},
		},
	}
	const totalTargets = 10
	for i := range totalTargets {
		addFakeSandboxTarget(t, db, box, "tnt_1", fmt.Sprintf("tgt_%02d", i), domain.SandboxDriverE2B, fmt.Sprintf("sk-conc-%04d", i), true)
	}

	entered := make(chan string, totalTargets)
	release := make(chan struct{})
	var inFlight atomic.Int64
	var maxInFlight atomic.Int64

	drv := &stubTemplatePreparerDriver{
		onPrepare: func(ctx context.Context, target sandbox.Target, _ string, _ provider.Resources) error {
			cur := inFlight.Add(1)
			for {
				prev := maxInFlight.Load()
				if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
					break
				}
			}
			entered <- target.ID
			select {
			case <-release:
			case <-ctx.Done():
				inFlight.Add(-1)
				return ctx.Err()
			}
			inFlight.Add(-1)
			return nil
		},
	}

	svc := &TargetService{
		store:          &fakeSandboxPrepareStore{db: db},
		box:            box,
		logger:         slog.New(slog.NewTextHandler(io.Discard, nil)),
		sandboxDrivers: map[string]SandboxDriver{domain.SandboxDriverE2B: drv},
	}

	done := make(chan int, 1)
	go func() {
		done <- svc.prepareDefaultRuntimeTemplates(context.Background(), rv)
	}()

	for range sandboxPublishPrepareConcurrency {
		select {
		case <-entered:
		case <-time.After(2 * time.Second):
			close(release)
			t.Fatal("timed out waiting for initial concurrent prepares")
		}
	}

	select {
	case extra := <-entered:
		close(release)
		t.Fatalf("concurrency limit %d exceeded: target %q entered while %d workers were blocked",
			sandboxPublishPrepareConcurrency, extra, sandboxPublishPrepareConcurrency)
	case <-time.After(30 * time.Millisecond):
	}

	close(release)
	select {
	case got := <-done:
		if got != totalTargets {
			t.Fatalf("prepared = %d, want %d", got, totalTargets)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for prepareDefaultRuntimeTemplates to finish")
	}

	if gotMax := maxInFlight.Load(); gotMax != sandboxPublishPrepareConcurrency {
		t.Fatalf("max concurrent prepares = %d, want %d", gotMax, sandboxPublishPrepareConcurrency)
	}
}

func TestPrepareDefaultRuntimeTemplatesTargetCap(t *testing.T) {
	box := newTestSecretBox(t)
	rv := sqlc.RuntimeVersion{ID: "rtv_cap", ImageRef: "ghcr.io/opengent/runtime:cap", Status: domain.RuntimePublished, IsDefault: true}
	db := &fakeSandboxPrepareDB{
		defaultRuntime: rv,
		tenants: map[string]sqlc.Tenant{
			"tnt_1": {ID: "tnt_1", Status: domain.TenantActive},
			"tnt_2": {ID: "tnt_2", Status: domain.TenantActive},
		},
		configs: map[string]sqlc.TargetSandboxConfig{},
		defaultClasses: map[string]sqlc.InstanceClass{
			"tnt_1": {ID: "cls_1", TenantID: "tnt_1", CpuMillis: 2000, MemoryBytes: 4 << 30, DiskBytes: 20 << 30, IsDefault: true},
			"tnt_2": {ID: "cls_2", TenantID: "tnt_2", CpuMillis: 2000, MemoryBytes: 4 << 30, DiskBytes: 20 << 30, IsDefault: true},
		},
	}
	for i := range 5 {
		addFakeSandboxTarget(t, db, box, "tnt_1", fmt.Sprintf("tgt_00_open_%02d", i), domain.SandboxDriverOpenSandbox, fmt.Sprintf("sk-open-%04d", i), true)
	}
	for i := range 40 {
		addFakeSandboxTarget(t, db, box, "tnt_1", fmt.Sprintf("tgt_e2b_a_%02d", i), domain.SandboxDriverE2B, fmt.Sprintf("sk-a-%04d", i), true)
	}
	for i := range 30 {
		addFakeSandboxTarget(t, db, box, "tnt_2", fmt.Sprintf("tgt_e2b_b_%02d", i), domain.SandboxDriverE2B, fmt.Sprintf("sk-b-%04d", i), true)
	}

	drv := &stubTemplatePreparerDriver{}
	svc := &TargetService{
		store:  &fakeSandboxPrepareStore{db: db},
		box:    box,
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		sandboxDrivers: map[string]SandboxDriver{
			domain.SandboxDriverE2B:         drv,
			domain.SandboxDriverOpenSandbox: stubNonPreparerSandboxDriver{},
		},
	}

	got := svc.prepareDefaultRuntimeTemplates(context.Background(), rv)
	if got != sandboxPublishPrepareMaxTargets {
		t.Fatalf("prepared = %d, want cap %d", got, sandboxPublishPrepareMaxTargets)
	}
	if calls := len(drv.snapshotCalls()); calls != sandboxPublishPrepareMaxTargets {
		t.Fatalf("Prepare calls = %d, want cap %d", calls, sandboxPublishPrepareMaxTargets)
	}
}

func TestPrepareSandboxTemplateInFlightDeduplication(t *testing.T) {
	box := newTestSecretBox(t)
	imageA := "ghcr.io/opengent/runtime:dedup-a"
	imageB := "ghcr.io/opengent/runtime:dedup-b"

	rvA := sqlc.RuntimeVersion{ID: "rtv_a", Version: "1.0.0", ImageRef: imageA, Status: domain.RuntimePublished, IsDefault: true}
	rvB := sqlc.RuntimeVersion{ID: "rtv_b", Version: "2.0.0", ImageRef: imageB, Status: domain.RuntimePublished, IsDefault: true}

	db := &fakeSandboxPrepareDB{
		tenants: map[string]sqlc.Tenant{"tnt_1": {ID: "tnt_1", Status: domain.TenantActive}},
		configs: map[string]sqlc.TargetSandboxConfig{},
		defaultClasses: map[string]sqlc.InstanceClass{
			"tnt_1": {ID: "cls_1", TenantID: "tnt_1", CpuMillis: 2000, MemoryBytes: 4 << 30, DiskBytes: 20 << 30, IsDefault: true},
		},
		defaultRuntime: rvA,
	}
	addFakeSandboxTarget(t, db, box, "tnt_1", "tgt_1", domain.SandboxDriverE2B, "sk-dedup-1111", true)

	started := make(chan string, 4)
	releaseA := make(chan struct{})
	var failNext atomic.Bool

	drv := &stubTemplatePreparerDriver{
		onPrepare: func(_ context.Context, _ sandbox.Target, image string, res provider.Resources) error {
			started <- image
			if image == imageA && res.CPUMillis == 2000 {
				<-releaseA
			}
			if failNext.Swap(false) {
				return errors.New("transient build error")
			}
			return nil
		},
	}

	svc := &TargetService{
		store:          &fakeSandboxPrepareStore{db: db},
		box:            box,
		logger:         slog.New(slog.NewTextHandler(io.Discard, nil)),
		sandboxDrivers: map[string]SandboxDriver{domain.SandboxDriverE2B: drv},
	}

	firstDone := make(chan int, 1)
	go func() {
		firstDone <- svc.prepareDefaultRuntimeTemplates(context.Background(), rvA)
	}()

	select {
	case img := <-started:
		if img != imageA {
			t.Fatalf("first started image = %q, want %q", img, imageA)
		}
	case <-time.After(2 * time.Second):
		close(releaseA)
		t.Fatal("timed out waiting for first Prepare to enter")
	}

	if got := svc.prepareDefaultRuntimeTemplates(context.Background(), rvA); got != 0 {
		close(releaseA)
		t.Fatalf("overlapping prewarm prepared = %d, want 0 (deduplicated)", got)
	}

	if err := svc.PrepareSandboxTemplate(context.Background(), "tnt_1", "tgt_1"); err != nil {
		close(releaseA)
		t.Fatalf("overlapping PrepareSandboxTemplate returned error: %v", err)
	}

	db.mu.Lock()
	db.defaultRuntime = rvB
	db.mu.Unlock()
	if got := svc.prepareDefaultRuntimeTemplates(context.Background(), rvB); got != 1 {
		close(releaseA)
		t.Fatalf("different image prepared = %d, want 1", got)
	}
	<-started

	db.mu.Lock()
	db.defaultRuntime = rvA
	db.defaultClasses["tnt_1"] = sqlc.InstanceClass{
		ID: "cls_1", TenantID: "tnt_1", CpuMillis: 4000, MemoryBytes: 8 << 30, DiskBytes: 40 << 30, IsDefault: true,
	}
	db.mu.Unlock()
	if err := svc.PrepareSandboxTemplate(context.Background(), "tnt_1", "tgt_1"); err != nil {
		close(releaseA)
		t.Fatalf("different shape PrepareSandboxTemplate returned error: %v", err)
	}
	<-started

	failNext.Store(true)
	close(releaseA)
	if got := <-firstDone; got != 0 {
		t.Fatalf("failed first prepare = %d, want 0", got)
	}

	db.mu.Lock()
	db.defaultClasses["tnt_1"] = sqlc.InstanceClass{
		ID: "cls_1", TenantID: "tnt_1", CpuMillis: 2000, MemoryBytes: 4 << 30, DiskBytes: 20 << 30, IsDefault: true,
	}
	db.mu.Unlock()
	if got := svc.prepareDefaultRuntimeTemplates(context.Background(), rvA); got != 1 {
		t.Fatalf("retry after previous flight completed = %d, want 1", got)
	}

	if calls := len(drv.snapshotCalls()); calls != 4 {
		t.Fatalf("total Prepare calls = %d, want 4 (initial A, different image B, different shape A, retry A)", calls)
	}
}

func TestPrepareDefaultRuntimeTemplatesErrorIsolationAndRedactsSecretLogs(t *testing.T) {
	box := newTestSecretBox(t)
	secretFailKey := "sk-live-SUPER-SECRET-FAIL-9999"
	secretOKKey1 := "sk-live-SUPER-SECRET-OK1-1111"
	secretOKKey2 := "sk-live-SUPER-SECRET-OK2-2222"
	rv := sqlc.RuntimeVersion{ID: "rtv_err", ImageRef: "ghcr.io/opengent/runtime:err", Status: domain.RuntimePublished, IsDefault: true}

	db := &fakeSandboxPrepareDB{
		defaultRuntime: rv,
		tenants: map[string]sqlc.Tenant{
			"tnt_1": {ID: "tnt_1", Status: domain.TenantActive},
			"tnt_2": {ID: "tnt_2", Status: domain.TenantActive},
			"tnt_3": {ID: "tnt_3", Status: domain.TenantActive},
		},
		configs: map[string]sqlc.TargetSandboxConfig{},
		defaultClasses: map[string]sqlc.InstanceClass{
			"tnt_1": {ID: "cls_1", TenantID: "tnt_1", CpuMillis: 2000, MemoryBytes: 4 << 30, DiskBytes: 20 << 30, IsDefault: true},
			"tnt_3": {ID: "cls_3", TenantID: "tnt_3", CpuMillis: 2000, MemoryBytes: 4 << 30, DiskBytes: 20 << 30, IsDefault: true},
		},
		classErrByTenant: map[string]error{
			"tnt_2": errors.New("tenant class lookup failed"),
		},
	}

	addFakeSandboxTarget(t, db, box, "tnt_1", "tgt_fail", domain.SandboxDriverE2B, secretFailKey, true)
	addFakeSandboxTarget(t, db, box, "tnt_1", "tgt_ok_1", domain.SandboxDriverE2B, secretOKKey1, true)
	addFakeSandboxTarget(t, db, box, "tnt_2", "tgt_tenant_err", domain.SandboxDriverE2B, "sk-tenant-err-3333", true)
	addFakeSandboxTarget(t, db, box, "tnt_3", "tgt_ok_2", domain.SandboxDriverE2B, secretOKKey2, true)

	drv := &stubTemplatePreparerDriver{
		onPrepare: func(_ context.Context, target sandbox.Target, _ string, _ provider.Resources) error {
			if target.ID == "tgt_fail" {
				return fmt.Errorf("upstream builder returned 503 for token %s", target.APIKey)
			}
			return nil
		},
	}

	var logBuf bytes.Buffer
	svc := &TargetService{
		store:          &fakeSandboxPrepareStore{db: db},
		audit:          audit.NewRecorder(clock.Real{}),
		box:            box,
		logger:         slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug})),
		sandboxDrivers: map[string]SandboxDriver{domain.SandboxDriverE2B: drv},
	}

	got := svc.prepareDefaultRuntimeTemplates(context.Background(), rv)
	if got != 2 {
		t.Fatalf("prepared = %d, want 2 (tgt_ok_1 and tgt_ok_2)", got)
	}

	db.mu.Lock()
	errAudits := slices.Clone(db.auditRecords)
	db.mu.Unlock()
	auditByTarget := map[string]recordedPrewarmAudit{}
	for _, rec := range errAudits {
		auditByTarget[rec.resourceID] = rec
	}
	if rec := auditByTarget["tgt_fail"]; rec.tenantID != "tnt_1" || rec.action != "prewarmSandboxTemplate" || rec.result != audit.ResultFailure {
		t.Fatalf("failed prewarm must record ResultFailure audit, got: %+v (all=%+v)", rec, errAudits)
	}
	if rec := auditByTarget["tgt_ok_1"]; rec.tenantID != "tnt_1" || rec.action != "prewarmSandboxTemplate" || rec.result != audit.ResultSuccess {
		t.Fatalf("succeeded prewarm tgt_ok_1 audit = %+v", rec)
	}
	if rec := auditByTarget["tgt_ok_2"]; rec.tenantID != "tnt_3" || rec.action != "prewarmSandboxTemplate" || rec.result != audit.ResultSuccess {
		t.Fatalf("succeeded prewarm tgt_ok_2 audit = %+v", rec)
	}

	logs := logBuf.String()
	for _, secretVal := range []string{secretFailKey, secretOKKey1, secretOKKey2} {
		if strings.Contains(logs, secretVal) {
			t.Fatalf("plaintext sandbox credential leaked into logs: %q", logs)
		}
	}
	if !strings.Contains(logs, "tgt_fail") {
		t.Fatalf("expected metadata warning mentioning failed target tgt_fail, got logs: %q", logs)
	}
}

func TestPrepareDefaultRuntimeTemplatesAsyncIgnoresCallerCancel(t *testing.T) {
	t.Run("runtime publication", func(t *testing.T) {
		testDetachedTemplatePreparation(t, (*TargetService).PrepareDefaultRuntimeTemplates)
	})
	t.Run("target update", func(t *testing.T) {
		testDetachedTemplatePreparation(t, func(s *TargetService, ctx context.Context, _ sqlc.RuntimeVersion) {
			s.prepareSandboxTemplate(ctx, "tgt_async")
		})
	})
}

func testDetachedTemplatePreparation(t *testing.T, start func(*TargetService, context.Context, sqlc.RuntimeVersion)) {
	t.Helper()
	box := newTestSecretBox(t)
	rv := sqlc.RuntimeVersion{ID: "rtv_async", ImageRef: "ghcr.io/opengent/runtime:async", Status: domain.RuntimePublished, IsDefault: true}
	db := &fakeSandboxPrepareDB{
		defaultRuntime: rv,
		tenants:        map[string]sqlc.Tenant{"tnt_1": {ID: "tnt_1", Status: domain.TenantActive}},
		configs:        map[string]sqlc.TargetSandboxConfig{},
		defaultClasses: map[string]sqlc.InstanceClass{
			"tnt_1": {ID: "cls_1", TenantID: "tnt_1", CpuMillis: 2000, MemoryBytes: 4 << 30, DiskBytes: 20 << 30, IsDefault: true},
		},
	}
	addFakeSandboxTarget(t, db, box, "tnt_1", "tgt_async", domain.SandboxDriverE2B, "sk-async-1111", true)

	preparedCh := make(chan error, 1)
	type requestContextKey struct{}
	drv := &stubTemplatePreparerDriver{
		onPrepare: func(ctx context.Context, target sandbox.Target, _ string, _ provider.Resources) error {
			deadline, bounded := ctx.Deadline()
			switch {
			case ctx.Err() != nil:
				preparedCh <- ctx.Err()
			case !bounded || time.Until(deadline) > sandboxPrepareTimeout:
				preparedCh <- errors.New("template preparation exceeded its timeout budget")
			case ctx.Value(requestContextKey{}) != nil:
				preparedCh <- errors.New("request context value leaked into background template preparation")
			case target.TenantID != "tnt_1" || target.ID != "tgt_async":
				preparedCh <- fmt.Errorf("unexpected template target %s/%s", target.TenantID, target.ID)
			default:
				preparedCh <- nil
			}
			return nil
		},
	}

	svc := &TargetService{
		store:          &fakeSandboxPrepareStore{db: db},
		box:            box,
		logger:         slog.New(slog.NewTextHandler(io.Discard, nil)),
		sandboxDrivers: map[string]SandboxDriver{domain.SandboxDriverE2B: drv},
	}

	reqCtx, cancel := context.WithCancel(context.WithValue(context.Background(), requestContextKey{}, "gin-context"))
	cancel()
	start(svc, tenant.With(reqCtx, tenant.Scope{TenantID: "tnt_1"}), rv)

	select {
	case err := <-preparedCh:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for async template preparation")
	}
}
