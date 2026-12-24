package service

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type healthStubDriver struct {
	mu      sync.Mutex
	checked []string
	results map[string]provider.SandboxCheck
}

func (d *healthStubDriver) Capabilities() provider.Capabilities {
	return provider.Capabilities{UserIsolation: true}
}

func (d *healthStubDriver) Check(_ context.Context, t sandbox.Target) provider.SandboxCheck {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.checked = append(d.checked, t.ID)
	if r, ok := d.results[t.ID]; ok {
		return r
	}
	return provider.SandboxCheck{Reachable: true, Authorized: true}
}

type fakeSandboxHealthDB struct {
	mu             sync.Mutex
	driverSettings []byte
	healthRows     []sqlc.ListPlatformTargetHealthRowsRow
	tenants        map[string]sqlc.Tenant
	configs        map[string]sqlc.TargetSandboxConfig
	updatedHealthy map[string]bool
	casMismatch    map[string]bool
}

func (*fakeSandboxHealthDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.NewCommandTag("OK"), nil
}

func (db *fakeSandboxHealthDB) Query(_ context.Context, query string, args ...any) (pgx.Rows, error) {
	db.mu.Lock()
	defer db.mu.Unlock()
	switch {
	case strings.Contains(query, "-- name: ListPlatformTargetHealthRows "):
		rows := slices.Clone(db.healthRows)
		return &sliceStructRows[sqlc.ListPlatformTargetHealthRowsRow]{items: rows}, nil
	case strings.Contains(query, "-- name: ListTenants "):
		var out []sqlc.Tenant
		var wantIDs []string
		for _, a := range args {
			if s, ok := a.([]string); ok {
				wantIDs = s
			}
		}
		for _, id := range wantIDs {
			if tn, ok := db.tenants[id]; ok && tn.Status == domain.TenantActive {
				out = append(out, tn)
			}
		}
		return &sliceStructRows[sqlc.Tenant]{items: out}, nil
	default:
		return &secretEmptyRows{}, nil
	}
}

func (db *fakeSandboxHealthDB) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	db.mu.Lock()
	defer db.mu.Unlock()
	switch {
	case strings.Contains(query, "-- name: GetSandboxDriverSettings "):
		if len(db.driverSettings) == 0 {
			return secretSingleRow{err: pgx.ErrNoRows}
		}
		return secretSingleRow{vals: []any{db.driverSettings}}
	case strings.Contains(query, "-- name: GetTargetSandboxConfig "):
		tenantID := args[0].(string)
		targetID := args[1].(string)
		cfg, ok := db.configs[tenantID+"/"+targetID]
		if !ok {
			return secretSingleRow{err: pgx.ErrNoRows}
		}
		return structSingleRow[sqlc.TargetSandboxConfig]{val: cfg}
	case strings.Contains(query, "-- name: SetTargetSandboxCheckIfCredentialMatches "):
		tenantID := args[0].(string)
		targetID := args[1].(string)
		healthy := args[4].(bool)
		if db.casMismatch[targetID] || args[13].(int64) != db.configs[tenantID+"/"+targetID].ConfigurationRevision {
			return secretSingleRow{err: pgx.ErrNoRows}
		}
		cfg := db.configs[tenantID+"/"+targetID]
		cfg.Healthy = healthy
		cfg.CheckedAt = pgtype.Timestamptz{Time: time.Now().UTC(), Valid: true}
		db.configs[tenantID+"/"+targetID] = cfg
		if db.updatedHealthy == nil {
			db.updatedHealthy = map[string]bool{}
		}
		db.updatedHealthy[targetID] = healthy
		return structSingleRow[sqlc.TargetSandboxConfig]{val: cfg}
	default:
		return secretSingleRow{err: pgx.ErrNoRows}
	}
}

type structSingleRow[T any] struct{ val T }

func (r structSingleRow[T]) Scan(dest ...any) error {
	v := reflect.ValueOf(r.val)
	for i := range dest {
		if i < v.NumField() {
			reflect.ValueOf(dest[i]).Elem().Set(v.Field(i))
		}
	}
	return nil
}

type sliceStructRows[T any] struct {
	pgx.Rows
	items []T
	idx   int
}

func (*sliceStructRows[T]) Close()     {}
func (*sliceStructRows[T]) Err() error { return nil }
func (r *sliceStructRows[T]) Next() bool {
	if r.idx >= len(r.items) {
		return false
	}
	r.idx++
	return true
}

func (r *sliceStructRows[T]) Scan(dest ...any) error {
	v := reflect.ValueOf(r.items[r.idx-1])
	for i := range dest {
		if i < v.NumField() {
			reflect.ValueOf(dest[i]).Elem().Set(v.Field(i))
		}
	}
	return nil
}

type fakeSandboxHealthStore struct{ db *fakeSandboxHealthDB }

func (s *fakeSandboxHealthStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }
func (s *fakeSandboxHealthStore) WithTx(_ context.Context, fn func(*sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *fakeSandboxHealthStore) WithScope(_ context.Context, _ store.Scope, fn func(*sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *fakeSandboxHealthStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	return fn(sqlc.New(s.db), nil)
}

func TestSandboxTargetHealthSweeperProbesActiveOfferedTargets(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	box, err := secret.New(bytes.Repeat([]byte{0x55}, 32))
	if err != nil {
		t.Fatal(err)
	}
	seal := func(tenantID, targetID, key string) []byte {
		enc, serr := box.Seal([]byte(key), sandboxCredentialPurpose(tenantID, targetID))
		if serr != nil {
			t.Fatal(serr)
		}
		return enc
	}

	db := &fakeSandboxHealthDB{
		driverSettings: []byte(`{"hidden_drivers":["vercel"]}`),
		tenants: map[string]sqlc.Tenant{
			"tnt_1":         {ID: "tnt_1", Status: domain.TenantActive},
			"tnt_suspended": {ID: "tnt_suspended", Status: "suspended"},
			ids.PoolTenant:  {ID: ids.PoolTenant, Status: domain.TenantActive},
		},
		healthRows: []sqlc.ListPlatformTargetHealthRowsRow{
			{ID: "tgt_degrade", TenantID: "tnt_1", Type: "sandbox", HasSandboxCfg: true, SandboxKeyLast4: "1111", SandboxHealthy: true},
			{ID: "tgt_recover", TenantID: "tnt_1", Type: "sandbox", HasSandboxCfg: true, SandboxKeyLast4: "2222", SandboxHealthy: false},
			{ID: "tgt_hidden", TenantID: "tnt_1", Type: "sandbox", HasSandboxCfg: true, SandboxKeyLast4: "3333", SandboxHealthy: true},
			{ID: "tgt_nocred", TenantID: "tnt_1", Type: "sandbox", HasSandboxCfg: true, SandboxKeyLast4: "", SandboxHealthy: false},
			{ID: "tgt_susp", TenantID: "tnt_suspended", Type: "sandbox", HasSandboxCfg: true, SandboxKeyLast4: "4444", SandboxHealthy: true},
			{ID: "tgt_pool", TenantID: ids.PoolTenant, Type: "sandbox", HasSandboxCfg: true, SandboxKeyLast4: "5555", SandboxHealthy: true},
		},
		configs: map[string]sqlc.TargetSandboxConfig{
			"tnt_1/tgt_degrade": {
				TargetID: "tgt_degrade", TenantID: "tnt_1", Driver: domain.SandboxDriverE2B, Hosting: domain.SandboxSelfHosted,
				Endpoint: "https://e2b.example", CredentialEnc: seal("tnt_1", "tgt_degrade", "sk-1111"), KeyLast4: "1111", Healthy: true,
			},
			"tnt_1/tgt_recover": {
				TargetID: "tgt_recover", TenantID: "tnt_1", Driver: domain.SandboxDriverE2B, Hosting: domain.SandboxSelfHosted,
				Endpoint: "https://e2b.example", CredentialEnc: seal("tnt_1", "tgt_recover", "sk-2222"), KeyLast4: "2222", Healthy: false, ConfigurationRevision: 7,
			},
			"tnt_1/tgt_hidden": {
				TargetID: "tgt_hidden", TenantID: "tnt_1", Driver: domain.SandboxDriverVercel, Hosting: domain.SandboxSaaS,
				Endpoint: "https://api.vercel.com", CredentialEnc: seal("tnt_1", "tgt_hidden", "sk-3333"), KeyLast4: "3333", Healthy: true,
			},
			"tnt_suspended/tgt_susp": {
				TargetID: "tgt_susp", TenantID: "tnt_suspended", Driver: domain.SandboxDriverE2B, Hosting: domain.SandboxSelfHosted,
				Endpoint: "https://e2b.example", CredentialEnc: seal("tnt_suspended", "tgt_susp", "sk-4444"), KeyLast4: "4444", Healthy: true,
			},
		},
	}

	e2bDrv := &healthStubDriver{
		results: map[string]provider.SandboxCheck{
			"tgt_degrade": {Reachable: false, Authorized: false, Error: "dial timeout"},
			"tgt_recover": {Reachable: true, Authorized: true},
		},
	}
	vercelDrv := &healthStubDriver{}

	st := &fakeSandboxHealthStore{db: db}
	targets := NewTargetService(st, nil, fixedClock(now), InstallInfo{}, nil)
	targets.SetK8sCredentials(box)
	targets.SetSandboxDrivers(map[string]SandboxDriver{
		domain.SandboxDriverE2B:    e2bDrv,
		domain.SandboxDriverVercel: vercelDrv,
	})

	sweeper := NewSandboxTargetHealthSweeper(st, targets, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := sweeper.SweepOnce(context.Background()); err != nil {
		t.Fatalf("SweepOnce() err = %v", err)
	}

	slices.Sort(e2bDrv.checked)
	if !slices.Equal(e2bDrv.checked, []string{"tgt_degrade", "tgt_recover"}) {
		t.Fatalf("e2b checked = %v, want [tgt_degrade tgt_recover]", e2bDrv.checked)
	}
	if len(vercelDrv.checked) != 0 {
		t.Fatalf("hidden vercel driver must not be probed, got %v", vercelDrv.checked)
	}
	if db.updatedHealthy["tgt_degrade"] {
		t.Fatal("tgt_degrade should be recorded unhealthy")
	}
	if !db.updatedHealthy["tgt_recover"] {
		t.Fatal("tgt_recover should be recorded healthy")
	}
	db.casMismatch = map[string]bool{"tgt_recover": true}
	delete(db.updatedHealthy, "tgt_recover")
	e2bDrv.results["tgt_recover"] = provider.SandboxCheck{Error: "stale"}
	var logs bytes.Buffer
	targets.logger = slog.New(slog.NewTextHandler(&logs, nil))
	if err := targets.ProbeSandboxHealth(context.Background(), "tnt_1", "tgt_recover"); err != nil {
		t.Fatal(err)
	}
	if _, written := db.updatedHealthy["tgt_recover"]; written || bytes.Contains(logs.Bytes(), []byte("health changed")) {
		t.Fatal("stale health result was written or reported")
	}
}
