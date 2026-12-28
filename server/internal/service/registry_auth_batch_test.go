package service

import (
	"context"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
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
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clientinfo"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/registry"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

const (
	regTestTenantID    = "tnt_01arz3ndektsv4rrffq69g5fav"
	regTestOtherTenant = "tnt_01arz3ndektsv4rrffq69g5fb0"
	regTestRobotID     = "rrc_01arz3ndektsv4rrffq69g5faw"
	regTestTargetID    = "tgt_01arz3ndektsv4rrffq69g5fax"
	regTestInstanceID  = "ins_01arz3ndektsv4rrffq69g5fay"
	regTestHost        = "registry.example.test"
	regTestNamespace   = "opengent"
	regTestSecret      = "ogr_test_robot_secret_material_01"
	regTestWrongSecret = "ogr_test_robot_secret_material_wrong"
	regTestIP          = "203.0.113.10"
)

var errRegistryAuthBatchQueued = errors.New("test: sqlc query queued into registry auth read batch")

type registryAuthCapturedQuery struct {
	sql  string
	args []any
}

type registryAuthCaptureDBTX struct {
	queries []registryAuthCapturedQuery
}

func (c *registryAuthCaptureDBTX) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.queries = append(c.queries, registryAuthCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return pgconn.CommandTag{}, errRegistryAuthBatchQueued
}

func (c *registryAuthCaptureDBTX) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.queries = append(c.queries, registryAuthCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return nil, errRegistryAuthBatchQueued
}

func (c *registryAuthCaptureDBTX) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	c.queries = append(c.queries, registryAuthCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return registryAuthCaptureRow{}
}

type registryAuthCaptureRow struct{}

func (registryAuthCaptureRow) Scan(_ ...any) error { return errRegistryAuthBatchQueued }

type registryAuthReplayDBTX struct {
	db       *registryAuthBatchFakeDB
	captured []registryAuthCapturedQuery
	used     int
}

func (r *registryAuthReplayDBTX) nextCaptured() (registryAuthCapturedQuery, error) {
	if r.used >= len(r.captured) {
		return registryAuthCapturedQuery{}, fmt.Errorf("replay issued more queries than captured (%d)", len(r.captured))
	}
	q := r.captured[r.used]
	r.used++
	return q, nil
}

func (r *registryAuthReplayDBTX) Exec(ctx context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return r.db.Exec(ctx, q.sql, q.args...)
}

func (r *registryAuthReplayDBTX) Query(ctx context.Context, _ string, _ ...any) (pgx.Rows, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return nil, err
	}
	return r.db.Query(ctx, q.sql, q.args...)
}

func (r *registryAuthReplayDBTX) QueryRow(ctx context.Context, _ string, _ ...any) pgx.Row {
	q, err := r.nextCaptured()
	if err != nil {
		return errRow{err: err}
	}
	return r.db.QueryRow(ctx, q.sql, q.args...)
}

type registryAuthCountingDBTX struct {
	db     *registryAuthBatchFakeDB
	onCall func()
}

func (c *registryAuthCountingDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.onCall()
	return c.db.Exec(ctx, sql, args...)
}

func (c *registryAuthCountingDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.onCall()
	return c.db.Query(ctx, sql, args...)
}

func (c *registryAuthCountingDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.onCall()
	return c.db.QueryRow(ctx, sql, args...)
}

type registryTargetTypeRow struct {
	val string
}

func (r registryTargetTypeRow) Scan(dest ...any) error {
	if len(dest) != 1 {
		return fmt.Errorf("GetRegistryTargetType scan dest len = %d, want 1", len(dest))
	}
	*dest[0].(*string) = r.val
	return nil
}

type registryRobotRow struct {
	row sqlc.RegistryRobotCredential
}

func (r registryRobotRow) Scan(dest ...any) error {
	if len(dest) != 10 {
		return fmt.Errorf("RegistryRobotCredential scan dest len = %d, want 10", len(dest))
	}
	*dest[0].(*string) = r.row.ID
	*dest[1].(*string) = r.row.TenantID
	*dest[2].(*string) = r.row.TargetID
	*dest[3].(*string) = r.row.Username
	*dest[4].(*string) = r.row.SecretHash
	*dest[5].(*pgtype.Timestamptz) = r.row.ExpiresAt
	*dest[6].(*pgtype.Timestamptz) = r.row.RevokedAt
	*dest[7].(*pgtype.Timestamptz) = r.row.CreatedAt
	*dest[8].(*pgtype.Timestamptz) = r.row.UpdatedAt
	*dest[9].(*[]byte) = r.row.SecretEnc
	return nil
}

type registryTenantRow struct {
	row sqlc.Tenant
}

func (r registryTenantRow) Scan(dest ...any) error {
	if len(dest) != 23 {
		return fmt.Errorf("Tenant scan dest len = %d, want 23", len(dest))
	}
	*dest[0].(*string) = r.row.ID
	*dest[1].(*string) = r.row.Name
	*dest[2].(*string) = r.row.Slug
	*dest[3].(*string) = r.row.Status
	*dest[4].(*string) = r.row.PlanID
	*dest[5].(*[]byte) = r.row.QuotaOverrides
	*dest[6].(*[]byte) = r.row.Branding
	*dest[7].(*string) = r.row.DefaultLocale
	*dest[8].(*string) = r.row.DefaultTimezone
	*dest[9].(*[]byte) = r.row.SecurityPolicy
	*dest[10].(*[]byte) = r.row.Settings
	*dest[11].(*pgtype.Timestamptz) = r.row.DeleteAfter
	*dest[12].(*pgtype.Timestamptz) = r.row.CreatedAt
	*dest[13].(*pgtype.Timestamptz) = r.row.UpdatedAt
	*dest[14].(*[]byte) = r.row.MemberQuotaDefaults
	*dest[15].(*pgtype.Text) = r.row.StatusBeforeDelete
	*dest[16].(*[]byte) = r.row.MaintenanceWindow
	*dest[17].(*bool) = r.row.System
	*dest[18].(*pgtype.Text) = r.row.DefaultCustomImageID
	*dest[19].(*[]byte) = r.row.ImagePolicy
	*dest[20].(*bool) = r.row.ModelProviderAutoTest
	*dest[21].(*[]byte) = r.row.AgentPackagePolicy
	*dest[22].(*[]byte) = r.row.T3Policy
	return nil
}

type registryPlatformSettingsRow struct {
	row sqlc.PlatformSetting
}

func (r registryPlatformSettingsRow) Scan(dest ...any) error {
	if len(dest) != 27 {
		return fmt.Errorf("PlatformSetting scan dest len = %d, want 27", len(dest))
	}
	*dest[0].(*string) = r.row.ID
	*dest[1].(*[]byte) = r.row.Branding
	*dest[2].(*string) = r.row.DefaultLocale
	*dest[3].(*string) = r.row.DefaultTimezone
	*dest[4].(*pgtype.Timestamptz) = r.row.CreatedAt
	*dest[5].(*pgtype.Timestamptz) = r.row.UpdatedAt
	*dest[6].(*[]byte) = r.row.Verification
	*dest[7].(*[]byte) = r.row.ImageBuild
	*dest[8].(*[]byte) = r.row.Relay
	*dest[9].(*[]byte) = r.row.SecretEnv
	*dest[10].(*bool) = r.row.ImageBuildServiceOn
	*dest[11].(*[]byte) = r.row.SandboxDrivers
	*dest[12].(*[]byte) = r.row.SandboxInstance
	*dest[13].(*[]byte) = r.row.ModelGateway
	*dest[14].(*[]byte) = r.row.AgentPackages
	*dest[15].(*[]byte) = r.row.InstanceLogs
	*dest[16].(*string) = r.row.EnvironmentIDRollout
	*dest[17].(*int64) = r.row.EnvironmentIDResyncSeq
	*dest[18].(*bool) = r.row.McpGatewayWritesFrozen
	*dest[19].(*[]byte) = r.row.RuntimeRegistration
	*dest[20].(*[]byte) = r.row.ProviderPolicy
	*dest[21].(*[]byte) = r.row.T3Policy
	*dest[22].(*int64) = r.row.DefaultRuntimeRevision
	*dest[23].(*int64) = r.row.SandboxDriversRevision
	*dest[24].(*string) = r.row.MultiCloudV1Rollout
	*dest[25].(*[]byte) = r.row.QuarantinedDrivers
	*dest[26].(*pgtype.Timestamptz) = r.row.TransitionLedgerInstalledAt
	return nil
}

type registryTargetFixture struct {
	id         string
	tenantID   string
	targetType string
}

type registryRecordedAudit struct {
	TenantID     string
	ActorType    string
	ActorID      string
	Action       string
	ResourceType string
	ResourceID   string
}

type registryAuthBatchFakeDB struct {
	mu          sync.Mutex
	skipHistory bool

	targets          map[string]registryTargetFixture
	robots           map[string]sqlc.RegistryRobotCredential // keyed by tenantID + ":" + robotID
	tenants          map[string]sqlc.Tenant
	platformSettings *sqlc.PlatformSetting

	getTargetTypeErr       error
	getRobotErr            error
	getTenantErr           error
	getPlatformSettingsErr error
	insertAuditErr         error

	queryOrder         []string
	lastTargetTypeArgs []string
	auditLogs          []registryRecordedAudit

	queries                atomic.Int64
	getTargetTypeCount     atomic.Int64
	getRobotCount          atomic.Int64
	getTenantCount         atomic.Int64
	getPlatformSettingsCnt atomic.Int64
	getActiveRobotCount    atomic.Int64
	createRobotCount       atomic.Int64
	lockRobotsCount        atomic.Int64
	insertAuditLogCount    atomic.Int64
}

func (d *registryAuthBatchFakeDB) recordQuery(name string) {
	d.queries.Add(1)
	if d.skipHistory {
		return
	}
	d.mu.Lock()
	d.queryOrder = append(d.queryOrder, name)
	d.mu.Unlock()
}

func (d *registryAuthBatchFakeDB) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	switch {
	case strings.Contains(sql, "name: LockRegistryRobots :exec"):
		d.recordQuery("LockRegistryRobots")
		d.lockRobotsCount.Add(1)
		return pgconn.CommandTag{}, nil

	case strings.Contains(sql, "name: InsertAuditLog :exec"):
		d.recordQuery("InsertAuditLog")
		d.insertAuditLogCount.Add(1)
		d.mu.Lock()
		err := d.insertAuditErr
		if err == nil && !d.skipHistory && len(args) >= 10 {
			tenantTxt, _ := args[1].(pgtype.Text)
			actorType, _ := args[2].(string)
			actorID, _ := args[3].(string)
			action, _ := args[7].(string)
			resourceType, _ := args[8].(string)
			resourceID, _ := args[9].(string)
			d.auditLogs = append(d.auditLogs, registryRecordedAudit{
				TenantID:     tenantTxt.String,
				ActorType:    actorType,
				ActorID:      actorID,
				Action:       action,
				ResourceType: resourceType,
				ResourceID:   resourceID,
			})
		}
		d.mu.Unlock()
		return pgconn.CommandTag{}, err

	default:
		d.queries.Add(1)
		return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec: %s", sql)
	}
}

func (d *registryAuthBatchFakeDB) Query(_ context.Context, sql string, _ ...any) (pgx.Rows, error) {
	d.queries.Add(1)
	return nil, fmt.Errorf("unexpected Query: %s", sql)
}

func (d *registryAuthBatchFakeDB) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	switch {
	case strings.Contains(sql, "name: GetRegistryTargetType :one"):
		d.recordQuery("GetRegistryTargetType")
		d.getTargetTypeCount.Add(1)
		if len(args) != 3 {
			return errRow{err: fmt.Errorf("GetRegistryTargetType args=%d want 3", len(args))}
		}
		id, _ := args[0].(string)
		tenantID, _ := args[1].(string)
		poolTenantID, _ := args[2].(string)
		d.mu.Lock()
		if !d.skipHistory {
			d.lastTargetTypeArgs = []string{id, tenantID, poolTenantID}
		}
		qErr := d.getTargetTypeErr
		t, ok := d.targets[id]
		d.mu.Unlock()
		if qErr != nil {
			return errRow{err: qErr}
		}
		if !ok || (t.tenantID != tenantID && t.tenantID != poolTenantID) {
			return errRow{err: pgx.ErrNoRows}
		}
		return registryTargetTypeRow{val: t.targetType}

	case strings.Contains(sql, "name: GetRegistryRobot :one"):
		d.recordQuery("GetRegistryRobot")
		d.getRobotCount.Add(1)
		if len(args) != 2 {
			return errRow{err: fmt.Errorf("GetRegistryRobot args=%d want 2", len(args))}
		}
		tenantID, _ := args[0].(string)
		id, _ := args[1].(string)
		d.mu.Lock()
		qErr := d.getRobotErr
		robot, ok := d.robots[tenantID+":"+id]
		d.mu.Unlock()
		if qErr != nil {
			return errRow{err: qErr}
		}
		if !ok {
			return errRow{err: pgx.ErrNoRows}
		}
		return registryRobotRow{row: robot}

	case strings.Contains(sql, "name: GetTenant :one"):
		d.recordQuery("GetTenant")
		d.getTenantCount.Add(1)
		if len(args) != 1 {
			return errRow{err: fmt.Errorf("GetTenant args=%d want 1", len(args))}
		}
		id, _ := args[0].(string)
		d.mu.Lock()
		qErr := d.getTenantErr
		t, ok := d.tenants[id]
		d.mu.Unlock()
		if qErr != nil {
			return errRow{err: qErr}
		}
		if !ok {
			return errRow{err: pgx.ErrNoRows}
		}
		return registryTenantRow{row: t}

	case strings.Contains(sql, "name: GetPlatformSettings :one"):
		d.recordQuery("GetPlatformSettings")
		d.getPlatformSettingsCnt.Add(1)
		d.mu.Lock()
		qErr := d.getPlatformSettingsErr
		ps := d.platformSettings
		d.mu.Unlock()
		if qErr != nil {
			return errRow{err: qErr}
		}
		if ps == nil {
			return errRow{err: pgx.ErrNoRows}
		}
		return registryPlatformSettingsRow{row: *ps}

	case strings.Contains(sql, "name: GetActiveRegistryRobot :one"):
		d.recordQuery("GetActiveRegistryRobot")
		d.getActiveRobotCount.Add(1)
		if len(args) != 2 {
			return errRow{err: fmt.Errorf("GetActiveRegistryRobot args=%d want 2", len(args))}
		}
		tenantID, _ := args[0].(string)
		targetID, _ := args[1].(string)
		d.mu.Lock()
		var best *sqlc.RegistryRobotCredential
		for _, r := range d.robots {
			if r.TenantID != tenantID || r.TargetID != targetID || r.RevokedAt.Valid {
				continue
			}
			if best == nil || r.ExpiresAt.Time.After(best.ExpiresAt.Time) ||
				(r.ExpiresAt.Time.Equal(best.ExpiresAt.Time) && r.ID > best.ID) {
				cp := r
				best = &cp
			}
		}
		d.mu.Unlock()
		if best == nil {
			return errRow{err: pgx.ErrNoRows}
		}
		return registryRobotRow{row: *best}

	case strings.Contains(sql, "name: CreateRegistryRobot :one"):
		d.recordQuery("CreateRegistryRobot")
		d.createRobotCount.Add(1)
		if len(args) != 7 {
			return errRow{err: fmt.Errorf("CreateRegistryRobot args=%d want 7", len(args))}
		}
		r := sqlc.RegistryRobotCredential{
			ID:         args[0].(string),
			TenantID:   args[1].(string),
			TargetID:   args[2].(string),
			Username:   args[3].(string),
			SecretHash: args[4].(string),
			SecretEnc:  append([]byte(nil), args[5].([]byte)...),
			ExpiresAt:  args[6].(pgtype.Timestamptz),
		}
		d.mu.Lock()
		if d.robots == nil {
			d.robots = make(map[string]sqlc.RegistryRobotCredential)
		}
		d.robots[r.TenantID+":"+r.ID] = r
		d.mu.Unlock()
		return registryRobotRow{row: r}

	default:
		d.queries.Add(1)
		return errRow{err: fmt.Errorf("unexpected QueryRow: %s", sql)}
	}
}

type registryAuthBatchBaseStore struct {
	db          *registryAuthBatchFakeDB
	rttDelay    time.Duration
	skipHistory bool

	mu              sync.Mutex
	withScopeScopes []store.Scope
	batchScopes     []store.Scope
	batchStepCounts []int

	withScopeCalls atomic.Int64
	batchCalls     atomic.Int64
	txs            atomic.Int64
	rtts           atomic.Int64
}

func (s *registryAuthBatchBaseStore) addRTT(n int64) {
	s.rtts.Add(n)
	if s.rttDelay > 0 {
		time.Sleep(time.Duration(n) * s.rttDelay)
	}
}

func (s *registryAuthBatchBaseStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *registryAuthBatchBaseStore) WithTx(_ context.Context, fn func(q *sqlc.Queries) error) error {
	s.txs.Add(1)
	s.addRTT(1)
	err := fn(sqlc.New(&registryAuthCountingDBTX{db: s.db, onCall: func() { s.addRTT(1) }}))
	s.addRTT(1)
	return err
}

func (s *registryAuthBatchBaseStore) WithScope(_ context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	s.withScopeCalls.Add(1)
	s.txs.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeScopes = append(s.withScopeScopes, scope)
		s.mu.Unlock()
	}
	s.addRTT(1) // BEGIN + set_scope
	err := fn(sqlc.New(&registryAuthCountingDBTX{db: s.db, onCall: func() { s.addRTT(1) }}))
	s.addRTT(1) // COMMIT / ROLLBACK
	return err
}

func (s *registryAuthBatchBaseStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	return s.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		return fn(q, nil)
	})
}

type registryAuthBatchFallbackStore struct {
	registryAuthBatchBaseStore
}

type registryAuthBatchStore struct {
	registryAuthBatchBaseStore
}

func (s *registryAuthBatchStore) WithScopeReadBatch(_ context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
	if len(steps) == 0 {
		return nil
	}
	scope.ReadOnly = true
	s.batchCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.batchScopes = append(s.batchScopes, scope)
		s.batchStepCounts = append(s.batchStepCounts, len(steps))
		s.mu.Unlock()
	}

	capDB := &registryAuthCaptureDBTX{}
	capQ := sqlc.New(capDB)
	capturedCounts := make([]int, len(steps))
	totalQueued := 0
	for i, step := range steps {
		if step == nil {
			return fmt.Errorf("store.WithScopeReadBatch: step %d is nil", i)
		}
		before := len(capDB.queries)
		err := step(capQ)
		if err != nil && !errors.Is(err, errRegistryAuthBatchQueued) {
			return err
		}
		delta := len(capDB.queries) - before
		if delta > 1 {
			return fmt.Errorf("store.WithScopeReadBatch: step %d queued %d queries (max 1)", i, delta)
		}
		capturedCounts[i] = delta
		totalQueued += delta
	}
	if totalQueued == 0 {
		return nil
	}

	s.txs.Add(1)
	s.addRTT(1) // Single pipelined BEGIN + set_scope + query(s) + COMMIT

	repDB := &registryAuthReplayDBTX{db: s.db, captured: capDB.queries}
	repQ := sqlc.New(repDB)
	for i, step := range steps {
		usedBefore := repDB.used
		if err := step(repQ); err != nil {
			return err
		}
		if consumed := repDB.used - usedBefore; consumed != capturedCounts[i] {
			return fmt.Errorf("store.WithScopeReadBatch: step %d consumed %d queries on replay, want %d", i, consumed, capturedCounts[i])
		}
	}
	if repDB.used != totalQueued {
		return fmt.Errorf("store.WithScopeReadBatch: consumed %d queries on replay, want %d", repDB.used, totalQueued)
	}
	return nil
}

type registryAuthStoreMode struct {
	name  string
	batch bool
	make  func(db *registryAuthBatchFakeDB) (Store, *registryAuthBatchBaseStore)
}

func registryAuthStoreModes() []registryAuthStoreMode {
	return []registryAuthStoreMode{
		{
			name:  "WithScopeReadBatch",
			batch: true,
			make: func(db *registryAuthBatchFakeDB) (Store, *registryAuthBatchBaseStore) {
				st := &registryAuthBatchStore{registryAuthBatchBaseStore: registryAuthBatchBaseStore{db: db}}
				return st, &st.registryAuthBatchBaseStore
			},
		},
		{
			name:  "FallbackWithScope",
			batch: false,
			make: func(db *registryAuthBatchFakeDB) (Store, *registryAuthBatchBaseStore) {
				st := &registryAuthBatchFallbackStore{registryAuthBatchBaseStore: registryAuthBatchBaseStore{db: db}}
				return st, &st.registryAuthBatchBaseStore
			},
		},
	}
}

type registryRecordingFailLimiter struct {
	mu          sync.Mutex
	allowKeys   []string
	blockedKeys []string
}

func (l *registryRecordingFailLimiter) Allow(key string) (bool, time.Duration) {
	l.mu.Lock()
	l.allowKeys = append(l.allowKeys, key)
	l.mu.Unlock()
	return true, 0
}

func (l *registryRecordingFailLimiter) Blocked(key string) (bool, time.Duration) {
	l.mu.Lock()
	l.blockedKeys = append(l.blockedKeys, key)
	l.mu.Unlock()
	return false, 0
}

func (l *registryRecordingFailLimiter) Reset(string) {}

func (l *registryRecordingFailLimiter) countAllow(key string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, k := range l.allowKeys {
		if k == key {
			n++
		}
	}
	return n
}

func (l *registryRecordingFailLimiter) totalAllows() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.allowKeys)
}

type registryBenchNoopLimiter struct{}

func (registryBenchNoopLimiter) Allow(string) (bool, time.Duration)   { return true, 0 }
func (registryBenchNoopLimiter) Blocked(string) (bool, time.Duration) { return false, 0 }
func (registryBenchNoopLimiter) Reset(string)                         {}

func newRegistryAuthTestSigner(tb testing.TB, now time.Time) *registry.Signer {
	tb.Helper()
	keyPEM, certPEM, err := registry.GenerateKeyPair("opengent-test", 24*time.Hour, now)
	if err != nil {
		tb.Fatalf("GenerateKeyPair: %v", err)
	}
	signer, err := registry.NewSigner(keyPEM, certPEM, "opengent", "opengent-registry", clocktest.New(now))
	if err != nil {
		tb.Fatalf("NewSigner: %v", err)
	}
	return signer
}

func newRegistryAuthTestBox(tb testing.TB) *secret.Box {
	tb.Helper()
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i + 1)
	}
	box, err := secret.New(key)
	if err != nil {
		tb.Fatalf("secret.New: %v", err)
	}
	return box
}

func registryAuthBasicHeader(user, pass string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+pass))
}

func registryAuthTestImage(tb testing.TB, tenantID string) string {
	tb.Helper()
	repo, err := domain.RegistryTenantRepository(regTestNamespace, tenantID, "dev-env")
	if err != nil {
		tb.Fatalf("RegistryTenantRepository: %v", err)
	}
	return regTestHost + "/" + repo + "@sha256:" + strings.Repeat("a", 64)
}

func newRegistryAuthFixtureDB(tb testing.TB, box *secret.Box, now time.Time, auditRegistryTokens bool) *registryAuthBatchFakeDB {
	tb.Helper()
	enc, err := box.Seal([]byte(regTestSecret), registryRobotPurpose(regTestTenantID, regTestTargetID, regTestRobotID))
	if err != nil {
		tb.Fatalf("box.Seal: %v", err)
	}
	ib := domain.DefaultImageBuildSettings()
	ib.AuditRegistryTokens = auditRegistryTokens
	ibJSON, err := json.Marshal(ib)
	if err != nil {
		tb.Fatalf("marshal ImageBuildSettings: %v", err)
	}
	username := regTestTenantID + "." + regTestRobotID
	return &registryAuthBatchFakeDB{
		targets: map[string]registryTargetFixture{
			regTestTargetID: {id: regTestTargetID, tenantID: regTestTenantID, targetType: "docker"},
		},
		robots: map[string]sqlc.RegistryRobotCredential{
			regTestTenantID + ":" + regTestRobotID: {
				ID:         regTestRobotID,
				TenantID:   regTestTenantID,
				TargetID:   regTestTargetID,
				Username:   username,
				SecretHash: auth.HashToken(regTestSecret),
				SecretEnc:  enc,
				ExpiresAt:  pgtype.Timestamptz{Time: now.Add(30 * 24 * time.Hour), Valid: true},
			},
		},
		tenants: map[string]sqlc.Tenant{
			regTestTenantID: {
				ID:     regTestTenantID,
				Name:   "Test Tenant",
				Slug:   "test-tenant",
				Status: domain.TenantActive,
			},
		},
		platformSettings: &sqlc.PlatformSetting{
			ID:         "default",
			ImageBuild: ibJSON,
		},
	}
}

func newRegistryAuthTestService(st Store, box *secret.Box, signer *registry.Signer, now time.Time, failLim FailureLimiter) *RegistryService {
	clk := clocktest.New(now)
	cfg := RegistryConfig{
		Enabled:           true,
		Host:              regTestHost,
		Namespace:         regTestNamespace,
		PullTokenTTL:      15 * time.Minute,
		RobotTokenTTL:     10 * time.Minute,
		RobotTTL:          30 * 24 * time.Hour,
		RobotRotateBefore: 7 * 24 * time.Hour,
	}
	svc := NewRegistryService(st, box, audit.NewRecorder(clk), clk, cfg, signer, nil, slog.New(slog.DiscardHandler))
	if failLim != nil {
		svc.SetLimiters(registryBenchNoopLimiter{}, failLim)
	}
	return svc
}

func TestRegistryPullAuthForInstanceReadBatch(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	signer := newRegistryAuthTestSigner(t, now)
	box := newRegistryAuthTestBox(t)
	imageRef := registryAuthTestImage(t, regTestTenantID)
	inst := sqlc.AgentInstance{
		ID:       regTestInstanceID,
		TenantID: regTestTenantID,
		Image:    imageRef,
		TargetID: pgtype.Text{String: regTestTargetID, Valid: true},
	}

	t.Run("DockerAndSSHShortLivedToken", func(t *testing.T) {
		for _, tc := range []struct {
			name          string
			targetType    string
			targetOwnerID string
		}{
			{name: "docker_tenant_target", targetType: "docker", targetOwnerID: regTestTenantID},
			{name: "ssh_pool_target", targetType: "ssh", targetOwnerID: ids.PoolTenant},
		} {
			t.Run(tc.name, func(t *testing.T) {
				type modeResult struct {
					server    string
					hasToken  bool
					hasUser   bool
					hasPass   bool
					scope     string
					subject   string
					access    []domain.RegistryAccess
					expiresAt time.Time
				}
				results := make(map[string]modeResult, 2)

				for _, mode := range registryAuthStoreModes() {
					t.Run(mode.name, func(t *testing.T) {
						db := newRegistryAuthFixtureDB(t, box, now, false)
						db.targets[regTestTargetID] = registryTargetFixture{
							id: regTestTargetID, tenantID: tc.targetOwnerID, targetType: tc.targetType,
						}
						st, base := mode.make(db)
						svc := newRegistryAuthTestService(st, box, signer, now, nil)

						got, err := svc.PullAuthForInstance(t.Context(), inst)
						if err != nil {
							t.Fatalf("PullAuthForInstance: %v", err)
						}
						if got == nil {
							t.Fatal("PullAuthForInstance returned nil auth")
						}
						if got.Server != regTestHost {
							t.Fatalf("Server = %q, want %q", got.Server, regTestHost)
						}
						if got.Token == "" || got.Username != "" || got.Password != "" || got.Scope != "" {
							t.Fatalf("unexpected short-lived auth shape: hasToken=%v hasUser=%v hasPass=%v scope=%q",
								got.Token != "", got.Username != "", got.Password != "", got.Scope)
						}
						claims, err := signer.Verify(got.Token)
						if err != nil {
							t.Fatalf("verify signed pull token (len=%d): %v", len(got.Token), err)
						}
						if claims.Subject != "instance:"+inst.ID {
							t.Fatalf("token subject = %q, want %q", claims.Subject, "instance:"+inst.ID)
						}
						wantTargetArgs := []string{regTestTargetID, regTestTenantID, ids.PoolTenant}
						if !slices.Equal(db.lastTargetTypeArgs, wantTargetArgs) {
							t.Fatalf("GetRegistryTargetType args = %v, want %v", db.lastTargetTypeArgs, wantTargetArgs)
						}
						wantScope := store.Scope{TenantID: regTestTenantID, ReadOnly: true}
						if mode.batch {
							if base.rtts.Load() != 1 || base.batchCalls.Load() != 1 || base.withScopeCalls.Load() != 0 {
								t.Fatalf("rtts=%d batchCalls=%d withScopeCalls=%d, want 1/1/0",
									base.rtts.Load(), base.batchCalls.Load(), base.withScopeCalls.Load())
							}
							if !slices.Equal(base.batchScopes, []store.Scope{wantScope}) {
								t.Fatalf("batchScopes = %+v, want [%+v]", base.batchScopes, wantScope)
							}
							if !slices.Equal(base.batchStepCounts, []int{1}) {
								t.Fatalf("batchStepCounts = %v, want [1]", base.batchStepCounts)
							}
						} else {
							if base.rtts.Load() != 3 || base.withScopeCalls.Load() != 1 {
								t.Fatalf("fallback rtts=%d withScopeCalls=%d, want 3/1",
									base.rtts.Load(), base.withScopeCalls.Load())
							}
							if !slices.Equal(base.withScopeScopes, []store.Scope{wantScope}) {
								t.Fatalf("fallback withScopeScopes = %+v, want [%+v]", base.withScopeScopes, wantScope)
							}
						}
						results[mode.name] = modeResult{
							server:    got.Server,
							hasToken:  got.Token != "",
							hasUser:   got.Username != "",
							hasPass:   got.Password != "",
							scope:     got.Scope,
							subject:   claims.Subject,
							access:    claims.Access,
							expiresAt: claims.ExpiresAt.Time,
						}
					})
				}

				if len(results) == 2 {
					if !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
						t.Fatalf("mode mismatch:\nbatch:    %+v\nfallback: %+v",
							results["WithScopeReadBatch"], results["FallbackWithScope"])
					}
				}
			})
		}
	})

	t.Run("NonDockerSSHTargetRobotCredential", func(t *testing.T) {
		type modeResult struct {
			server       string
			hasToken     bool
			username     string
			passwordHash string
			scope        string
		}
		results := make(map[string]modeResult, 2)

		for _, mode := range registryAuthStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := newRegistryAuthFixtureDB(t, box, now, false)
				db.targets[regTestTargetID] = registryTargetFixture{
					id: regTestTargetID, tenantID: regTestTenantID, targetType: "kubernetes",
				}
				st, base := mode.make(db)
				svc := newRegistryAuthTestService(st, box, signer, now, nil)

				got, err := svc.PullAuthForInstance(t.Context(), inst)
				if err != nil {
					t.Fatalf("PullAuthForInstance: %v", err)
				}
				if got == nil {
					t.Fatal("PullAuthForInstance returned nil auth")
				}
				wantPrefix, err := domain.RegistryTenantPrefix(regTestNamespace, regTestTenantID)
				if err != nil {
					t.Fatalf("RegistryTenantPrefix: %v", err)
				}
				wantScopeStr := regTestHost + "/" + strings.TrimSuffix(wantPrefix, "/")
				passMatch := subtle.ConstantTimeCompare([]byte(got.Password), []byte(regTestSecret)) == 1
				if got.Server != regTestHost || got.Token != "" || got.Username != regTestTenantID+"."+regTestRobotID || !passMatch || got.Scope != wantScopeStr {
					t.Fatalf("robot auth mismatch: server=%q hasToken=%v user=%q passMatch=%v passLen=%d scope=%q wantScope=%q",
						got.Server, got.Token != "", got.Username, passMatch, len(got.Password), got.Scope, wantScopeStr)
				}
				if mode.batch {
					if base.batchCalls.Load() != 1 || base.withScopeCalls.Load() != 1 {
						t.Fatalf("batchCalls=%d withScopeCalls=%d, want 1/1 (read batch + robot write tx)",
							base.batchCalls.Load(), base.withScopeCalls.Load())
					}
					if !slices.Equal(base.batchScopes, []store.Scope{{TenantID: regTestTenantID, ReadOnly: true}}) {
						t.Fatalf("batchScopes = %+v", base.batchScopes)
					}
					if !slices.Equal(base.withScopeScopes, []store.Scope{{TenantID: regTestTenantID}}) {
						t.Fatalf("robot write withScopeScopes = %+v", base.withScopeScopes)
					}
				}
				results[mode.name] = modeResult{
					server:       got.Server,
					hasToken:     got.Token != "",
					username:     got.Username,
					passwordHash: auth.HashToken(got.Password),
					scope:        got.Scope,
				}
			})
		}

		if len(results) == 2 {
			if !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
				t.Fatalf("mode mismatch:\nbatch:    %+v\nfallback: %+v",
					results["WithScopeReadBatch"], results["FallbackWithScope"])
			}
		}
	})

	t.Run("TargetLookupErrors", func(t *testing.T) {
		sentinelDBErr := errors.New("db: target lookup connection reset")
		for _, tc := range []struct {
			name    string
			setup   func(db *registryAuthBatchFakeDB)
			wantErr error
		}{
			{
				name: "missing_target_no_rows",
				setup: func(db *registryAuthBatchFakeDB) {
					delete(db.targets, regTestTargetID)
				},
				wantErr: pgx.ErrNoRows,
			},
			{
				name: "db_error_wrapped",
				setup: func(db *registryAuthBatchFakeDB) {
					db.getTargetTypeErr = sentinelDBErr
				},
				wantErr: sentinelDBErr,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				results := make(map[string]string, 2)
				for _, mode := range registryAuthStoreModes() {
					t.Run(mode.name, func(t *testing.T) {
						db := newRegistryAuthFixtureDB(t, box, now, false)
						tc.setup(db)
						st, base := mode.make(db)
						svc := newRegistryAuthTestService(st, box, signer, now, nil)

						got, err := svc.PullAuthForInstance(t.Context(), inst)
						if got != nil {
							t.Fatalf("expected nil auth on error, got non-nil (hasToken=%v hasPass=%v)",
								got.Token != "", got.Password != "")
						}
						if !errors.Is(err, tc.wantErr) {
							t.Fatalf("err = %v, want errors.Is(_, %v)", err, tc.wantErr)
						}
						wantPrefix := "load target of " + inst.ID + ":"
						if !strings.Contains(err.Error(), wantPrefix) {
							t.Fatalf("err = %q, want prefix %q", err.Error(), wantPrefix)
						}
						if db.getActiveRobotCount.Load() != 0 || db.createRobotCount.Load() != 0 {
							t.Fatalf("unexpected robot queries on target error: active=%d create=%d",
								db.getActiveRobotCount.Load(), db.createRobotCount.Load())
						}
						if mode.batch && base.rtts.Load() != 1 {
							t.Fatalf("batch rtts = %d, want 1", base.rtts.Load())
						}
						results[mode.name] = err.Error()
					})
				}

				if len(results) == 2 {
					if results["WithScopeReadBatch"] != results["FallbackWithScope"] {
						t.Fatalf("mode error mismatch: batch=%q fallback=%q",
							results["WithScopeReadBatch"], results["FallbackWithScope"])
					}
				}
			})
		}
	})
}

func TestRegistryIssueTokenValidReadBatch(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	signer := newRegistryAuthTestSigner(t, now)
	box := newRegistryAuthTestBox(t)
	ctx := clientinfo.With(t.Context(), clientinfo.Info{IP: regTestIP})

	ownRepo, err := domain.RegistryTenantRepository(regTestNamespace, regTestTenantID, "app")
	if err != nil {
		t.Fatalf("RegistryTenantRepository(own): %v", err)
	}
	otherRepo, err := domain.RegistryTenantRepository(regTestNamespace, regTestOtherTenant, "secret-app")
	if err != nil {
		t.Fatalf("RegistryTenantRepository(other): %v", err)
	}
	req := RegistryTokenRequest{
		Authorization: registryAuthBasicHeader(regTestTenantID+"."+regTestRobotID, regTestSecret),
		Service:       "opengent-registry",
		Scopes: []string{
			"repository:" + ownRepo + ":pull,push",
			"repository:" + otherRepo + ":pull",
		},
	}

	for _, tc := range []struct {
		name                string
		auditRegistryTokens bool
		wantBatchCalls      int64
		wantWithScopeCalls  int64
		wantBatchRTTs       int64
		wantAuditCount      int64
	}{
		{
			name:                "without_audit_3_rtts",
			auditRegistryTokens: false,
			wantBatchCalls:      3,
			wantWithScopeCalls:  0,
			wantBatchRTTs:       3,
			wantAuditCount:      0,
		},
		{
			name:                "with_audit_independent_write_tx",
			auditRegistryTokens: true,
			wantBatchCalls:      3,
			wantWithScopeCalls:  1,
			wantBatchRTTs:       6, // 3 read batch RTTs + 3 audit write WithScope RTTs (BEGIN, INSERT, COMMIT)
			wantAuditCount:      1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			type modeResult struct {
				expiresIn int
				issuedAt  time.Time
				access    []domain.RegistryAccess
				subject   string
				claimExp  time.Time
				claimAcc  []domain.RegistryAccess
				audits    []registryRecordedAudit
			}
			results := make(map[string]modeResult, 2)

			for _, mode := range registryAuthStoreModes() {
				t.Run(mode.name, func(t *testing.T) {
					db := newRegistryAuthFixtureDB(t, box, now, tc.auditRegistryTokens)
					st, base := mode.make(db)
					failLim := &registryRecordingFailLimiter{}
					svc := newRegistryAuthTestService(st, box, signer, now, failLim)

					tok, err := svc.IssueToken(ctx, req)
					if err != nil {
						t.Fatalf("IssueToken: %v", err)
					}
					if tok == nil || tok.Token == "" {
						t.Fatalf("IssueToken returned empty token (nil=%v)", tok == nil)
					}
					claims, err := signer.Verify(tok.Token)
					if err != nil {
						t.Fatalf("verify signed registry token (len=%d): %v", len(tok.Token), err)
					}
					wantAccess := []domain.RegistryAccess{{
						Type:    domain.RegistryResourceRepository,
						Name:    ownRepo,
						Actions: []string{domain.RegistryActionPull},
					}}
					if !reflect.DeepEqual(tok.Access, wantAccess) || !reflect.DeepEqual(claims.Access, wantAccess) {
						t.Fatalf("access mismatch: resp=%+v claims=%+v want=%+v", tok.Access, claims.Access, wantAccess)
					}
					if tok.ExpiresIn != int((10*time.Minute).Seconds()) || !tok.IssuedAt.Equal(now) {
						t.Fatalf("expiry/issuedAt = %d/%v, want %d/%v",
							tok.ExpiresIn, tok.IssuedAt, int((10 * time.Minute).Seconds()), now)
					}
					if failLim.totalAllows() != 0 {
						t.Fatalf("failLimiter recorded %d failures on valid auth, want 0", failLim.totalAllows())
					}
					if db.insertAuditLogCount.Load() != tc.wantAuditCount {
						t.Fatalf("InsertAuditLog count = %d, want %d", db.insertAuditLogCount.Load(), tc.wantAuditCount)
					}
					wantOrder := []string{"GetRegistryRobot", "GetTenant", "GetPlatformSettings"}
					if tc.auditRegistryTokens {
						wantOrder = append(wantOrder, "InsertAuditLog")
					}
					if !slices.Equal(db.queryOrder, wantOrder) {
						t.Fatalf("queryOrder = %v, want %v", db.queryOrder, wantOrder)
					}
					wantReadScope := store.Scope{TenantID: regTestTenantID, ReadOnly: true}
					if mode.batch {
						if base.batchCalls.Load() != tc.wantBatchCalls || base.withScopeCalls.Load() != tc.wantWithScopeCalls || base.rtts.Load() != tc.wantBatchRTTs {
							t.Fatalf("batchCalls=%d withScopeCalls=%d rtts=%d, want %d/%d/%d",
								base.batchCalls.Load(), base.withScopeCalls.Load(), base.rtts.Load(),
								tc.wantBatchCalls, tc.wantWithScopeCalls, tc.wantBatchRTTs)
						}
						if !slices.Equal(base.batchScopes, []store.Scope{wantReadScope, wantReadScope, wantReadScope}) {
							t.Fatalf("batchScopes = %+v, want 3x %+v", base.batchScopes, wantReadScope)
						}
						if !slices.Equal(base.batchStepCounts, []int{1, 1, 1}) {
							t.Fatalf("batchStepCounts = %v, want [1 1 1]", base.batchStepCounts)
						}
						if tc.auditRegistryTokens {
							if !slices.Equal(base.withScopeScopes, []store.Scope{{TenantID: regTestTenantID}}) {
								t.Fatalf("audit write scope = %+v, want [{TenantID:%s ReadOnly:false}]", base.withScopeScopes, regTestTenantID)
							}
						}
					}
					results[mode.name] = modeResult{
						expiresIn: tok.ExpiresIn,
						issuedAt:  tok.IssuedAt,
						access:    tok.Access,
						subject:   claims.Subject,
						claimExp:  claims.ExpiresAt.Time,
						claimAcc:  claims.Access,
						audits:    slices.Clone(db.auditLogs),
					}
				})
			}

			if len(results) == 2 {
				if !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
					t.Fatalf("mode mismatch:\nbatch:    %+v\nfallback: %+v",
						results["WithScopeReadBatch"], results["FallbackWithScope"])
				}
			}
		})
	}
}

func TestRegistryIssueTokenAuthBeforeReadBoundary(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	signer := newRegistryAuthTestSigner(t, now)
	box := newRegistryAuthTestBox(t)
	ctx := clientinfo.With(t.Context(), clientinfo.Info{IP: regTestIP})

	ipFailKey := "registry:fail:ip:" + regTestIP
	credFailKey := "registry:fail:cred:" + auth.HashToken(regTestTenantID+"."+regTestRobotID)
	robotDBErr := errors.New("db: robot lookup timeout")

	cases := []struct {
		name           string
		pass           string
		mutateDB       func(db *registryAuthBatchFakeDB)
		wantErr        error
		wantFailRecord bool
	}{
		{
			name: "missing_robot_err_no_rows",
			pass: regTestSecret,
			mutateDB: func(db *registryAuthBatchFakeDB) {
				delete(db.robots, regTestTenantID+":"+regTestRobotID)
			},
			wantErr:        errRegistryAuth,
			wantFailRecord: true,
		},
		{
			name:           "bad_secret",
			pass:           regTestWrongSecret,
			mutateDB:       func(*registryAuthBatchFakeDB) {},
			wantErr:        errRegistryAuth,
			wantFailRecord: true,
		},
		{
			name: "wrong_username",
			pass: regTestSecret,
			mutateDB: func(db *registryAuthBatchFakeDB) {
				r := db.robots[regTestTenantID+":"+regTestRobotID]
				r.Username = regTestTenantID + ".rrc_other"
				db.robots[regTestTenantID+":"+regTestRobotID] = r
			},
			wantErr:        errRegistryAuth,
			wantFailRecord: true,
		},
		{
			name: "revoked_robot",
			pass: regTestSecret,
			mutateDB: func(db *registryAuthBatchFakeDB) {
				r := db.robots[regTestTenantID+":"+regTestRobotID]
				r.RevokedAt = pgtype.Timestamptz{Time: now.Add(-time.Minute), Valid: true}
				db.robots[regTestTenantID+":"+regTestRobotID] = r
			},
			wantErr:        errRegistryAuth,
			wantFailRecord: true,
		},
		{
			name: "expired_robot_past",
			pass: regTestSecret,
			mutateDB: func(db *registryAuthBatchFakeDB) {
				r := db.robots[regTestTenantID+":"+regTestRobotID]
				r.ExpiresAt = pgtype.Timestamptz{Time: now.Add(-time.Second), Valid: true}
				db.robots[regTestTenantID+":"+regTestRobotID] = r
			},
			wantErr:        errRegistryAuth,
			wantFailRecord: true,
		},
		{
			name: "expired_robot_exact_now_boundary",
			pass: regTestSecret,
			mutateDB: func(db *registryAuthBatchFakeDB) {
				r := db.robots[regTestTenantID+":"+regTestRobotID]
				r.ExpiresAt = pgtype.Timestamptz{Time: now, Valid: true}
				db.robots[regTestTenantID+":"+regTestRobotID] = r
			},
			wantErr:        errRegistryAuth,
			wantFailRecord: true,
		},
		{
			name: "robot_db_error_propagated_verbatim",
			pass: regTestSecret,
			mutateDB: func(db *registryAuthBatchFakeDB) {
				db.getRobotErr = robotDBErr
			},
			wantErr:        robotDBErr,
			wantFailRecord: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			type modeResult struct {
				errMsg    string
				ipFails   int
				credFails int
				queries   []string
			}
			results := make(map[string]modeResult, 2)

			req := RegistryTokenRequest{
				Authorization: registryAuthBasicHeader(regTestTenantID+"."+regTestRobotID, tc.pass),
				Service:       "opengent-registry",
			}

			for _, mode := range registryAuthStoreModes() {
				t.Run(mode.name, func(t *testing.T) {
					db := newRegistryAuthFixtureDB(t, box, now, true)
					tc.mutateDB(db)
					st, base := mode.make(db)
					failLim := &registryRecordingFailLimiter{}
					svc := newRegistryAuthTestService(st, box, signer, now, failLim)

					tok, err := svc.IssueToken(ctx, req)
					if tok != nil {
						t.Fatalf("expected nil token on auth failure (tokenLen=%d)", len(tok.Token))
					}
					if !errors.Is(err, tc.wantErr) {
						t.Fatalf("err = %v, want errors.Is(_, %v)", err, tc.wantErr)
					}
					if db.getRobotCount.Load() != 1 || db.getTenantCount.Load() != 0 || db.getPlatformSettingsCnt.Load() != 0 || db.insertAuditLogCount.Load() != 0 {
						t.Fatalf("auth-before-read violation: robot=%d tenant=%d settings=%d audit=%d, want 1/0/0/0",
							db.getRobotCount.Load(), db.getTenantCount.Load(), db.getPlatformSettingsCnt.Load(), db.insertAuditLogCount.Load())
					}
					wantFailCount := 0
					if tc.wantFailRecord {
						wantFailCount = 1
					}
					if failLim.countAllow(ipFailKey) != wantFailCount || failLim.countAllow(credFailKey) != wantFailCount {
						t.Fatalf("failLimiter ip=%d cred=%d, want %d/%d",
							failLim.countAllow(ipFailKey), failLim.countAllow(credFailKey), wantFailCount, wantFailCount)
					}
					if mode.batch {
						if base.rtts.Load() != 1 || base.batchCalls.Load() != 1 || base.withScopeCalls.Load() != 0 {
							t.Fatalf("rtts=%d batchCalls=%d withScopeCalls=%d, want 1/1/0",
								base.rtts.Load(), base.batchCalls.Load(), base.withScopeCalls.Load())
						}
					}
					results[mode.name] = modeResult{
						errMsg:    err.Error(),
						ipFails:   failLim.countAllow(ipFailKey),
						credFails: failLim.countAllow(credFailKey),
						queries:   slices.Clone(db.queryOrder),
					}
				})
			}

			if len(results) == 2 {
				if !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
					t.Fatalf("mode mismatch:\nbatch:    %+v\nfallback: %+v",
						results["WithScopeReadBatch"], results["FallbackWithScope"])
				}
			}
		})
	}
}

func TestRegistryIssueTokenTenantAndSettingsErrors(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	signer := newRegistryAuthTestSigner(t, now)
	box := newRegistryAuthTestBox(t)
	ctx := clientinfo.With(t.Context(), clientinfo.Info{IP: regTestIP})

	ipFailKey := "registry:fail:ip:" + regTestIP
	credFailKey := "registry:fail:cred:" + auth.HashToken(regTestTenantID+"."+regTestRobotID)
	tenantDBErr := errors.New("db: tenant query failed")
	settingsDBErr := errors.New("db: platform settings query failed")
	req := RegistryTokenRequest{
		Authorization: registryAuthBasicHeader(regTestTenantID+"."+regTestRobotID, regTestSecret),
		Service:       "opengent-registry",
	}

	cases := []struct {
		name               string
		mutateDB           func(db *registryAuthBatchFakeDB)
		wantErr            error
		wantErrContains    string
		wantNotRegistryErr bool
		wantFailRecord     bool
		wantTenantCalls    int64
		wantSettingsCalls  int64
		wantBatchRTTs      int64
	}{
		{
			name: "inactive_tenant_suspended",
			mutateDB: func(db *registryAuthBatchFakeDB) {
				ten := db.tenants[regTestTenantID]
				ten.Status = domain.TenantSuspended
				db.tenants[regTestTenantID] = ten
			},
			wantErr:           errRegistryAuth,
			wantFailRecord:    true,
			wantTenantCalls:   1,
			wantSettingsCalls: 0,
			wantBatchRTTs:     2,
		},
		{
			name: "inactive_tenant_deleting",
			mutateDB: func(db *registryAuthBatchFakeDB) {
				ten := db.tenants[regTestTenantID]
				ten.Status = domain.TenantDeleting
				db.tenants[regTestTenantID] = ten
			},
			wantErr:           errRegistryAuth,
			wantFailRecord:    true,
			wantTenantCalls:   1,
			wantSettingsCalls: 0,
			wantBatchRTTs:     2,
		},
		{
			name: "get_tenant_db_error_propagated_verbatim",
			mutateDB: func(db *registryAuthBatchFakeDB) {
				db.getTenantErr = tenantDBErr
			},
			wantErr:            tenantDBErr,
			wantNotRegistryErr: true,
			wantFailRecord:     false,
			wantTenantCalls:    1,
			wantSettingsCalls:  0,
			wantBatchRTTs:      2,
		},
		{
			name: "get_tenant_no_rows_propagated_verbatim",
			mutateDB: func(db *registryAuthBatchFakeDB) {
				delete(db.tenants, regTestTenantID)
			},
			wantErr:            pgx.ErrNoRows,
			wantNotRegistryErr: true,
			wantFailRecord:     false,
			wantTenantCalls:    1,
			wantSettingsCalls:  0,
			wantBatchRTTs:      2,
		},
		{
			name: "missing_platform_settings_no_rows_wrapped",
			mutateDB: func(db *registryAuthBatchFakeDB) {
				db.platformSettings = nil
			},
			wantErr:            pgx.ErrNoRows,
			wantErrContains:    "get platform image build settings",
			wantNotRegistryErr: true,
			wantFailRecord:     false,
			wantTenantCalls:    1,
			wantSettingsCalls:  1,
			wantBatchRTTs:      3,
		},
		{
			name: "platform_settings_db_error_wrapped",
			mutateDB: func(db *registryAuthBatchFakeDB) {
				db.getPlatformSettingsErr = settingsDBErr
			},
			wantErr:            settingsDBErr,
			wantErrContains:    "get platform image build settings",
			wantNotRegistryErr: true,
			wantFailRecord:     false,
			wantTenantCalls:    1,
			wantSettingsCalls:  1,
			wantBatchRTTs:      3,
		},
		{
			name: "platform_settings_invalid_json_wrapped",
			mutateDB: func(db *registryAuthBatchFakeDB) {
				db.platformSettings.ImageBuild = []byte("{invalid-json")
			},
			wantErrContains:    "decode platform image build settings",
			wantNotRegistryErr: true,
			wantFailRecord:     false,
			wantTenantCalls:    1,
			wantSettingsCalls:  1,
			wantBatchRTTs:      3,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			type modeResult struct {
				errMsg    string
				ipFails   int
				credFails int
				queries   []string
			}
			results := make(map[string]modeResult, 2)

			for _, mode := range registryAuthStoreModes() {
				t.Run(mode.name, func(t *testing.T) {
					db := newRegistryAuthFixtureDB(t, box, now, true)
					tc.mutateDB(db)
					st, base := mode.make(db)
					failLim := &registryRecordingFailLimiter{}
					svc := newRegistryAuthTestService(st, box, signer, now, failLim)

					tok, err := svc.IssueToken(ctx, req)
					if tok != nil {
						t.Fatalf("expected nil token on error (tokenLen=%d)", len(tok.Token))
					}
					if err == nil {
						t.Fatal("expected error, got nil")
					}
					if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
						t.Fatalf("err = %v, want errors.Is(_, %v)", err, tc.wantErr)
					}
					if tc.wantErrContains != "" && !strings.Contains(err.Error(), tc.wantErrContains) {
						t.Fatalf("err = %q, want substring %q", err.Error(), tc.wantErrContains)
					}
					if tc.wantNotRegistryErr && errors.Is(err, errRegistryAuth) {
						t.Fatalf("error must not be mapped to errRegistryAuth: %v", err)
					}
					if db.getRobotCount.Load() != 1 || db.getTenantCount.Load() != tc.wantTenantCalls ||
						db.getPlatformSettingsCnt.Load() != tc.wantSettingsCalls || db.insertAuditLogCount.Load() != 0 {
						t.Fatalf("counts robot=%d tenant=%d settings=%d audit=%d, want 1/%d/%d/0",
							db.getRobotCount.Load(), db.getTenantCount.Load(),
							db.getPlatformSettingsCnt.Load(), db.insertAuditLogCount.Load(),
							tc.wantTenantCalls, tc.wantSettingsCalls)
					}
					wantFailCount := 0
					if tc.wantFailRecord {
						wantFailCount = 1
					}
					if failLim.countAllow(ipFailKey) != wantFailCount || failLim.countAllow(credFailKey) != wantFailCount {
						t.Fatalf("failLimiter ip=%d cred=%d, want %d/%d",
							failLim.countAllow(ipFailKey), failLim.countAllow(credFailKey), wantFailCount, wantFailCount)
					}
					if mode.batch {
						if base.rtts.Load() != tc.wantBatchRTTs || base.batchCalls.Load() != tc.wantBatchRTTs || base.withScopeCalls.Load() != 0 {
							t.Fatalf("rtts=%d batchCalls=%d withScopeCalls=%d, want %d/%d/0",
								base.rtts.Load(), base.batchCalls.Load(), base.withScopeCalls.Load(),
								tc.wantBatchRTTs, tc.wantBatchRTTs)
						}
					}
					results[mode.name] = modeResult{
						errMsg:    err.Error(),
						ipFails:   failLim.countAllow(ipFailKey),
						credFails: failLim.countAllow(credFailKey),
						queries:   slices.Clone(db.queryOrder),
					}
				})
			}

			if len(results) == 2 {
				if !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
					t.Fatalf("mode mismatch:\nbatch:    %+v\nfallback: %+v",
						results["WithScopeReadBatch"], results["FallbackWithScope"])
				}
			}
		})
	}
}

// legacySequentialPullAuthForInstance mirrors the pre-change single WithScope read path
// with strictly symmetric pre- and post-processing for reproducible Before/After benchmarks.
func legacySequentialPullAuthForInstance(ctx context.Context, s *RegistryService, inst sqlc.AgentInstance) (*provider.RegistryAuth, error) {
	if !s.Enabled() {
		return nil, nil
	}
	img, err := domain.ParsePlatformRegistryImage(inst.Image, s.cfg.Host, s.cfg.Namespace)
	if errors.Is(err, domain.ErrNotPlatformRegistryImage) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	access, err := domain.RegistryPullAccessFor(s.cfg.Namespace, inst.TenantID, img)
	if err != nil {
		return nil, err
	}
	if !inst.TargetID.Valid {
		return nil, fmt.Errorf("instance %s has no target", inst.ID)
	}
	var targetType string
	if err := s.store.WithScope(ctx, store.Scope{TenantID: inst.TenantID}, func(q *sqlc.Queries) error {
		var err error
		targetType, err = q.GetRegistryTargetType(ctx, sqlc.GetRegistryTargetTypeParams{
			ID: inst.TargetID.String, TenantID: inst.TenantID, PoolTenantID: ids.PoolTenant,
		})
		return err
	}); err != nil {
		return nil, fmt.Errorf("load target of %s: %w", inst.ID, err)
	}
	switch targetType {
	case "docker", "ssh":
		tok, _, err := s.signer.Issue("instance:"+inst.ID, []domain.RegistryAccess{access}, s.cfg.PullTokenTTL)
		if err != nil {
			return nil, err
		}
		return &provider.RegistryAuth{Server: s.cfg.Host, Token: tok}, nil
	default:
		user, pass, err := s.RobotCredential(ctx, inst.TenantID, inst.TargetID.String)
		if err != nil {
			return nil, err
		}
		prefix, err := domain.RegistryTenantPrefix(s.cfg.Namespace, inst.TenantID)
		if err != nil {
			return nil, err
		}
		return &provider.RegistryAuth{
			Server: s.cfg.Host, Username: user, Password: pass, Scope: s.cfg.Host + "/" + strings.TrimSuffix(prefix, "/"),
		}, nil
	}
}

// legacySequentialIssueToken mirrors the pre-change single WithScope read path
// with strictly symmetric pre- and post-processing for reproducible Before/After benchmarks.
func legacySequentialIssueToken(ctx context.Context, s *RegistryService, in RegistryTokenRequest) (*RegistryToken, error) {
	ip := clientinfo.From(ctx).IP
	if s.ipLimiter != nil {
		if ok, retry := s.ipLimiter.Allow("registry:ip:" + ip); !ok {
			return nil, rateLimited(retry)
		}
	}
	ipFailKey := "registry:fail:ip:" + ip
	if s.failLimiter != nil {
		if blocked, retry := s.failLimiter.Blocked(ipFailKey); blocked {
			return nil, rateLimited(retry)
		}
	}
	if !s.Enabled() {
		return nil, errs.New(errs.CodeUnavailable, "the platform registry is not enabled")
	}
	if in.Service != "" && in.Service != s.signer.Service() {
		return nil, errs.New(errs.CodeInvalidArgument, "unknown registry service").WithDetails(map[string]any{"field": "service"})
	}
	requested, err := domain.ParseRegistryScopes(in.Scopes)
	if err != nil {
		return nil, errs.New(errs.CodeInvalidArgument, err.Error()).WithDetails(map[string]any{"field": "scope"})
	}
	user, pass, ok := parseBasic(in.Authorization)
	if !ok {
		if s.failLimiter != nil {
			s.failLimiter.Allow(ipFailKey)
		}
		return nil, errs.New(errs.CodeUnauthenticated, "registry credentials required")
	}
	tenantID, robotID, ok := strings.Cut(user, ".")
	if !ok || !ids.Valid(ids.Tenant, tenantID) || !ids.Valid(ids.RegistryRobotCredential, robotID) {
		if s.failLimiter != nil {
			s.failLimiter.Allow(ipFailKey)
		}
		return nil, errRegistryAuth
	}
	credFailKey := "registry:fail:cred:" + auth.HashToken(tenantID+"."+robotID)
	if s.failLimiter != nil {
		if blocked, retry := s.failLimiter.Blocked(credFailKey); blocked {
			return nil, rateLimited(retry)
		}
	}
	now := s.clk.Now()
	var (
		auditIssue bool
		targetID   string
	)
	err = s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		robot, err := q.GetRegistryRobot(ctx, sqlc.GetRegistryRobotParams{TenantID: tenantID, ID: robotID})
		if errors.Is(err, pgx.ErrNoRows) {
			return errRegistryAuth
		}
		if err != nil {
			return err
		}
		if robot.Username != user || robot.RevokedAt.Valid || !robot.ExpiresAt.Time.After(now) ||
			subtle.ConstantTimeCompare([]byte(robot.SecretHash), []byte(auth.HashToken(pass))) != 1 {
			return errRegistryAuth
		}
		t, err := q.GetTenant(ctx, tenantID)
		if err != nil {
			return err
		}
		if t.Status != domain.TenantActive {
			return errRegistryAuth
		}
		settings, err := imageBuildSettings(ctx, q)
		if err != nil {
			return err
		}
		auditIssue = settings.AuditRegistryTokens
		targetID = robot.TargetID
		return nil
	})
	if err != nil {
		if errors.Is(err, errRegistryAuth) && s.failLimiter != nil {
			s.failLimiter.Allow(ipFailKey)
			s.failLimiter.Allow(credFailKey)
		}
		return nil, err
	}
	granted := domain.GrantRegistryPull(s.cfg.Namespace, tenantID, requested)
	tok, exp, err := s.signer.Issue(user, granted, s.cfg.RobotTokenTTL)
	if err != nil {
		return nil, err
	}
	if auditIssue {
		if err := s.auditTokenIssue(ctx, tenantID, robotID, targetID, granted); err != nil {
			return nil, err
		}
	}
	s.logger.DebugContext(ctx, "registry token issued", "tenant_id", tenantID, "robot_id", robotID,
		"requested", len(requested), "granted", len(granted))
	ttl := s.cfg.RobotTokenTTL
	return &RegistryToken{Token: tok, ExpiresIn: int(ttl.Seconds()), IssuedAt: exp.Add(-ttl), Access: granted}, nil
}

func BenchmarkRegistryAuthReadBatch(b *testing.B) {
	const rttDelay = 5 * time.Millisecond
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	signer := newRegistryAuthTestSigner(b, now)
	box := newRegistryAuthTestBox(b)
	ctx := clientinfo.With(b.Context(), clientinfo.Info{IP: regTestIP})

	imageRef := registryAuthTestImage(b, regTestTenantID)
	inst := sqlc.AgentInstance{
		ID:       regTestInstanceID,
		TenantID: regTestTenantID,
		Image:    imageRef,
		TargetID: pgtype.Text{String: regTestTargetID, Valid: true},
	}
	ownRepo, err := domain.RegistryTenantRepository(regTestNamespace, regTestTenantID, "app")
	if err != nil {
		b.Fatalf("RegistryTenantRepository: %v", err)
	}
	validReq := RegistryTokenRequest{
		Authorization: registryAuthBasicHeader(regTestTenantID+"."+regTestRobotID, regTestSecret),
		Service:       "opengent-registry",
		Scopes:        []string{"repository:" + ownRepo + ":pull"},
	}
	invalidReq := RegistryTokenRequest{
		Authorization: registryAuthBasicHeader(regTestTenantID+"."+regTestRobotID, regTestWrongSecret),
		Service:       "opengent-registry",
		Scopes:        []string{"repository:" + ownRepo + ":pull"},
	}

	newBenchDB := func() *registryAuthBatchFakeDB {
		db := newRegistryAuthFixtureDB(b, box, now, false)
		db.skipHistory = true
		return db
	}

	b.Run("PullAuthForInstance/Before_WithScope_3RTTs", func(b *testing.B) {
		db := newBenchDB()
		st := &registryAuthBatchFallbackStore{
			registryAuthBatchBaseStore: registryAuthBatchBaseStore{db: db, rttDelay: rttDelay, skipHistory: true},
		}
		svc := newRegistryAuthTestService(st, box, signer, now, registryBenchNoopLimiter{})

		b.ResetTimer()
		for range b.N {
			if _, err := legacySequentialPullAuthForInstance(ctx, svc, inst); err != nil {
				b.Fatalf("legacySequentialPullAuthForInstance: %v", err)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
		b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		b.ReportMetric(float64(st.txs.Load())/float64(b.N), "txs/op")
	})

	b.Run("PullAuthForInstance/After_WithScopeReadBatch_1RTT", func(b *testing.B) {
		db := newBenchDB()
		st := &registryAuthBatchStore{
			registryAuthBatchBaseStore: registryAuthBatchBaseStore{db: db, rttDelay: rttDelay, skipHistory: true},
		}
		svc := newRegistryAuthTestService(st, box, signer, now, registryBenchNoopLimiter{})

		b.ResetTimer()
		for range b.N {
			if _, err := svc.PullAuthForInstance(ctx, inst); err != nil {
				b.Fatalf("PullAuthForInstance: %v", err)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
		b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		b.ReportMetric(float64(st.txs.Load())/float64(b.N), "txs/op")
	})

	b.Run("IssueTokenValid/Before_WithScope_5RTTs", func(b *testing.B) {
		db := newBenchDB()
		st := &registryAuthBatchFallbackStore{
			registryAuthBatchBaseStore: registryAuthBatchBaseStore{db: db, rttDelay: rttDelay, skipHistory: true},
		}
		svc := newRegistryAuthTestService(st, box, signer, now, registryBenchNoopLimiter{})

		b.ResetTimer()
		for range b.N {
			if _, err := legacySequentialIssueToken(ctx, svc, validReq); err != nil {
				b.Fatalf("legacySequentialIssueToken(valid): %v", err)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
		b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		b.ReportMetric(float64(st.txs.Load())/float64(b.N), "txs/op")
	})

	b.Run("IssueTokenValid/After_WithScopeReadBatch_3RTTs", func(b *testing.B) {
		db := newBenchDB()
		st := &registryAuthBatchStore{
			registryAuthBatchBaseStore: registryAuthBatchBaseStore{db: db, rttDelay: rttDelay, skipHistory: true},
		}
		svc := newRegistryAuthTestService(st, box, signer, now, registryBenchNoopLimiter{})

		b.ResetTimer()
		for range b.N {
			if _, err := svc.IssueToken(ctx, validReq); err != nil {
				b.Fatalf("IssueToken(valid): %v", err)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
		b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		b.ReportMetric(float64(st.txs.Load())/float64(b.N), "txs/op")
	})

	b.Run("IssueTokenInvalid/Before_WithScope_3RTTs", func(b *testing.B) {
		db := newBenchDB()
		st := &registryAuthBatchFallbackStore{
			registryAuthBatchBaseStore: registryAuthBatchBaseStore{db: db, rttDelay: rttDelay, skipHistory: true},
		}
		svc := newRegistryAuthTestService(st, box, signer, now, registryBenchNoopLimiter{})

		b.ResetTimer()
		for range b.N {
			if _, err := legacySequentialIssueToken(ctx, svc, invalidReq); !errors.Is(err, errRegistryAuth) {
				b.Fatalf("legacySequentialIssueToken(invalid): %v", err)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
		b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		b.ReportMetric(float64(st.txs.Load())/float64(b.N), "txs/op")
	})

	b.Run("IssueTokenInvalid/After_WithScopeReadBatch_1RTT", func(b *testing.B) {
		db := newBenchDB()
		st := &registryAuthBatchStore{
			registryAuthBatchBaseStore: registryAuthBatchBaseStore{db: db, rttDelay: rttDelay, skipHistory: true},
		}
		svc := newRegistryAuthTestService(st, box, signer, now, registryBenchNoopLimiter{})

		b.ResetTimer()
		for range b.N {
			if _, err := svc.IssueToken(ctx, invalidReq); !errors.Is(err, errRegistryAuth) {
				b.Fatalf("IssueToken(invalid): %v", err)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
		b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		b.ReportMetric(float64(st.txs.Load())/float64(b.N), "txs/op")
	})
}
