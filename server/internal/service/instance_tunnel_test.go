package service

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"log/slog"
	"math/big"
	"net/url"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/cache"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/egress"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pki"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tunnel"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

type fakeInstanceTunnelDB struct {
	mu               sync.Mutex
	rollout          string
	tokens           map[string]*sqlc.InstanceTunnelToken
	instances        map[string]*sqlc.GetInstanceTunnelIdentityRow
	activePlacements map[string]*sqlc.GetActiveSandboxPlacementForInstanceRow
	placementErr     error
	ops              map[string][]sqlc.Operation
	opQueryCount     int
	opQueried        chan struct{}
	identityErr      error
	identityHits     int
}

func (db *fakeInstanceTunnelDB) Exec(_ context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	db.mu.Lock()
	defer db.mu.Unlock()
	switch {
	case strings.Contains(query, "-- name: ClearInstanceTunnelRenewal "):
		return pgconn.NewCommandTag("DELETE 0"), nil
	case strings.Contains(query, "-- name: InsertAuditLog "):
		if args[7] != "redeemInstanceTunnelToken" || args[8] != "instance" || string(args[10].([]byte)) != "{}" {
			return pgconn.CommandTag{}, errors.New("unexpected instance enrollment audit")
		}
		return pgconn.NewCommandTag("INSERT 0 1"), nil
	case strings.Contains(query, "-- name: SetInstanceTunnelCertSerialV1 "):
		tenantID := args[0].(string)
		instID := args[1].(string)
		serial := args[2].(string)
		inst, ok := db.instances[instID]
		if !ok || inst.TenantID != tenantID {
			return pgconn.NewCommandTag("UPDATE 0"), nil
		}
		inst.TunnelCertSerial = serial
		inst.TunnelCertV1Serial = serial
		return pgconn.NewCommandTag("UPDATE 1"), nil
	case strings.Contains(query, "-- name: SetInstanceTunnelCertSerial "):
		tenantID := args[0].(string)
		instID := args[1].(string)
		serial := args[2].(string)
		inst, ok := db.instances[instID]
		if !ok || inst.TenantID != tenantID {
			return pgconn.NewCommandTag("UPDATE 0"), nil
		}
		inst.TunnelCertSerial = serial
		return pgconn.NewCommandTag("UPDATE 1"), nil
	case strings.Contains(query, "-- name: MarkInstanceTunnelTokenUsed "):
		tokenID := args[0].(string)
		usedAt := args[1].(pgtype.Timestamptz)
		for _, tok := range db.tokens {
			if tok.ID == tokenID {
				tok.UsedAt = usedAt
				return pgconn.NewCommandTag("UPDATE 1"), nil
			}
		}
		return pgconn.NewCommandTag("UPDATE 0"), nil
	default:
		return pgconn.CommandTag{}, errors.New("unexpected exec: " + query)
	}
}

func (db *fakeInstanceTunnelDB) Query(_ context.Context, query string, args ...any) (pgx.Rows, error) {
	if strings.Contains(query, "-- name: LockInstanceUnconsumedTunnelTokensForUpdate ") {
		tenantID := args[0].(string)
		instID := args[1].(string)
		db.mu.Lock()
		var out []sqlc.InstanceTunnelToken
		for _, tok := range db.tokens {
			if tok.TenantID == tenantID && tok.InstanceID == instID && !tok.UsedAt.Valid {
				out = append(out, *tok)
			}
		}
		db.mu.Unlock()
		sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
		return &fakeTunnelTokenRows{tokens: out, idx: -1}, nil
	}
	if strings.Contains(query, "-- name: ListInstanceOperationsPage ") {
		tenantID := args[0].(string)
		instanceID := args[1].(string)
		limit := int(args[4].(int32))
		db.mu.Lock()
		db.opQueryCount++
		src := db.ops[tenantID+"/"+instanceID]
		var out []sqlc.Operation
		if len(src) > 0 && limit > 0 {
			out = append(out, src[:min(len(src), limit)]...)
		}
		ch := db.opQueried
		db.mu.Unlock()
		if ch != nil {
			select {
			case ch <- struct{}{}:
			default:
			}
		}
		return &fakeTunnelOpRows{ops: out, idx: -1}, nil
	}
	return nil, errors.New("unexpected query: " + query)
}

func (db *fakeInstanceTunnelDB) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	db.mu.Lock()
	defer db.mu.Unlock()
	switch {
	case strings.Contains(query, "-- name: LockPlatformSettingsForShare "):
		rollout := db.rollout
		if rollout == "" {
			rollout = string(domain.MultiCloudRolloutDisabled)
		}
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*string) = rollout
			*dest[1].(*[]byte) = []byte("[]")
			*dest[2].(*pgtype.Timestamptz) = pgtype.Timestamptz{}
			return nil
		}}
	case strings.Contains(query, "-- name: GetActiveSandboxPlacementForInstance "):
		if db.placementErr != nil {
			return errRow{err: db.placementErr}
		}
		instID := args[0].(string)
		plm, ok := db.activePlacements[instID]
		if !ok {
			return errRow{err: pgx.ErrNoRows}
		}
		cp := *plm
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*string) = cp.ID
			*dest[1].(*string) = cp.TenantID
			*dest[2].(*string) = cp.InstanceID
			*dest[3].(*string) = cp.TargetID
			*dest[4].(*int32) = cp.DataGeneration
			*dest[5].(*string) = cp.ProviderHandle
			*dest[6].(*bool) = cp.LegacyUntagged
			*dest[7].(*bool) = cp.PeerPlacementIssued
			*dest[8].(*pgtype.Timestamptz) = cp.CandidateIdentityPurgedAt
			*dest[9].(*pgtype.Timestamptz) = cp.CreatedAt
			*dest[10].(*pgtype.Timestamptz) = cp.UpdatedAt
			return nil
		}}
	case strings.Contains(query, "-- name: LookupInstanceTunnelTokenMetaByHash "):
		hash := args[0].(string)
		tok, ok := db.tokens[hash]
		if !ok {
			return errRow{err: pgx.ErrNoRows}
		}
		cp := *tok
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*string) = cp.ID
			*dest[1].(*string) = cp.TenantID
			*dest[2].(*string) = cp.InstanceID
			*dest[3].(*string) = cp.TokenRole
			*dest[4].(*pgtype.Text) = cp.IntentID
			*dest[5].(*pgtype.Text) = cp.PlacementID
			return nil
		}}
	case strings.Contains(query, "-- name: LockInstanceTunnelTokenByHash "):
		hash := args[0].(string)
		tok, ok := db.tokens[hash]
		if !ok {
			return errRow{err: pgx.ErrNoRows}
		}
		cp := *tok
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*string) = cp.ID
			*dest[1].(*string) = cp.TenantID
			*dest[2].(*string) = cp.InstanceID
			*dest[3].(*string) = cp.TokenHash
			*dest[4].(*pgtype.Timestamptz) = cp.ExpiresAt
			*dest[5].(*pgtype.Timestamptz) = cp.UsedAt
			*dest[6].(*pgtype.Timestamptz) = cp.CreatedAt
			*dest[7].(*pgtype.Timestamptz) = cp.UpdatedAt
			*dest[8].(*string) = cp.TokenRole
			*dest[9].(*pgtype.Text) = cp.TargetID
			*dest[10].(*pgtype.Int4) = cp.DataGeneration
			*dest[11].(*pgtype.Int4) = cp.CreateAttemptSeq
			*dest[12].(*pgtype.Text) = cp.IntentID
			*dest[13].(*pgtype.Text) = cp.PlacementID
			*dest[14].(*pgtype.Timestamptz) = cp.RevokedAt
			return nil
		}}
	case strings.Contains(query, "-- name: GetInstanceTunnelIdentity "):
		db.identityHits++
		if db.identityErr != nil {
			return errRow{err: db.identityErr}
		}
		instID := args[0].(string)
		inst, ok := db.instances[instID]
		if !ok {
			return errRow{err: pgx.ErrNoRows}
		}
		cp := *inst
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*string) = cp.ID
			*dest[1].(*string) = cp.TenantID
			*dest[2].(*pgtype.Text) = cp.TargetID
			*dest[3].(*pgtype.Text) = cp.NodeID
			*dest[4].(*string) = cp.State
			*dest[5].(*int32) = cp.DataGeneration
			*dest[6].(*string) = cp.TunnelCertSerial
			*dest[7].(*string) = cp.TunnelCertV1Serial
			*dest[8].(*pgtype.Text) = cp.ActiveMigrationID
			return nil
		}}
	case strings.Contains(query, "-- name: LockInstanceTunnelIdentity "):
		db.identityHits++
		if db.identityErr != nil {
			return errRow{err: db.identityErr}
		}
		instID := args[0].(string)
		inst, ok := db.instances[instID]
		if !ok {
			return errRow{err: pgx.ErrNoRows}
		}
		cp := *inst
		return funcRow{scan: func(dest ...any) error {
			*dest[0].(*string) = cp.ID
			*dest[1].(*string) = cp.TenantID
			*dest[2].(*pgtype.Text) = cp.TargetID
			*dest[3].(*pgtype.Text) = cp.NodeID
			*dest[4].(*string) = cp.State
			*dest[5].(*int32) = cp.DataGeneration
			*dest[6].(*string) = ""
			*dest[7].(*bool) = false
			*dest[8].(*bool) = false
			*dest[9].(*string) = cp.TunnelCertSerial
			*dest[10].(*string) = cp.TunnelCertV1Serial
			*dest[11].(*pgtype.Text) = cp.ActiveMigrationID
			*dest[12].(*pgtype.Int4) = pgtype.Int4{}
			*dest[13].(*bool) = false
			*dest[14].(*pgtype.Timestamptz) = pgtype.Timestamptz{}
			return nil
		}}
	default:
		return errRow{err: errors.New("unexpected queryrow: " + query)}
	}
}

type fakeTunnelTokenRows struct {
	pgx.Rows
	tokens []sqlc.InstanceTunnelToken
	idx    int
}

func (*fakeTunnelTokenRows) Close()     {}
func (*fakeTunnelTokenRows) Err() error { return nil }
func (r *fakeTunnelTokenRows) Next() bool {
	r.idx++
	return r.idx < len(r.tokens)
}

func (r *fakeTunnelTokenRows) Scan(dest ...any) error {
	cp := r.tokens[r.idx]
	*dest[0].(*string) = cp.ID
	*dest[1].(*string) = cp.TenantID
	*dest[2].(*string) = cp.InstanceID
	*dest[3].(*string) = cp.TokenHash
	*dest[4].(*pgtype.Timestamptz) = cp.ExpiresAt
	*dest[5].(*pgtype.Timestamptz) = cp.UsedAt
	*dest[6].(*pgtype.Timestamptz) = cp.CreatedAt
	*dest[7].(*pgtype.Timestamptz) = cp.UpdatedAt
	*dest[8].(*string) = cp.TokenRole
	*dest[9].(*pgtype.Text) = cp.TargetID
	*dest[10].(*pgtype.Int4) = cp.DataGeneration
	*dest[11].(*pgtype.Int4) = cp.CreateAttemptSeq
	*dest[12].(*pgtype.Text) = cp.IntentID
	*dest[13].(*pgtype.Text) = cp.PlacementID
	*dest[14].(*pgtype.Timestamptz) = cp.RevokedAt
	return nil
}

type fakeTunnelOpRows struct {
	pgx.Rows
	ops []sqlc.Operation
	idx int
}

func (*fakeTunnelOpRows) Close()     {}
func (*fakeTunnelOpRows) Err() error { return nil }
func (r *fakeTunnelOpRows) Next() bool {
	r.idx++
	return r.idx < len(r.ops)
}

func (r *fakeTunnelOpRows) Scan(dest ...any) error {
	op := r.ops[r.idx]
	*dest[0].(*string) = op.ID
	*dest[1].(*string) = op.TenantID
	*dest[2].(*string) = op.ProjectID
	*dest[3].(*string) = op.InstanceID
	*dest[4].(*string) = op.Type
	*dest[5].(*string) = op.Status
	return nil
}

type fakeInstanceTunnelStore struct {
	db             *fakeInstanceTunnelDB
	mu             sync.Mutex
	scopes         []store.Scope
	withScopeCount int
	readBatchCount int
}

func (s *fakeInstanceTunnelStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }
func (s *fakeInstanceTunnelStore) WithTx(_ context.Context, fn func(q *sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *fakeInstanceTunnelStore) WithScope(_ context.Context, sc store.Scope, fn func(q *sqlc.Queries) error) error {
	s.mu.Lock()
	s.withScopeCount++
	s.scopes = append(s.scopes, sc)
	s.mu.Unlock()
	return fn(sqlc.New(s.db))
}

func (s *fakeInstanceTunnelStore) WithScopeTx(_ context.Context, sc store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	s.mu.Lock()
	s.scopes = append(s.scopes, sc)
	s.mu.Unlock()
	return fn(sqlc.New(s.db), nil)
}

func (s *fakeInstanceTunnelStore) WithScopeReadBatch(_ context.Context, sc store.Scope, steps ...func(q *sqlc.Queries) error) error {
	capDB := &fakeCaptureDBTX{}
	capQ := sqlc.New(capDB)
	for _, step := range steps {
		if step == nil {
			return errors.New("nil read batch step")
		}
		before := capDB.queued
		err := step(capQ)
		if err != nil && !errors.Is(err, errFakeReadBatchQueued) {
			return err
		}
		if capDB.queued-before > 1 {
			return errors.New("read batch step queued more than one query")
		}
	}
	s.mu.Lock()
	s.readBatchCount++
	s.scopes = append(s.scopes, sc)
	s.mu.Unlock()
	repQ := sqlc.New(s.db)
	for _, step := range steps {
		if err := step(repQ); err != nil {
			return err
		}
	}
	return nil
}

func (s *fakeInstanceTunnelStore) callCounts() (readBatch, withScope int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.readBatchCount, s.withScopeCount
}

func (s *fakeInstanceTunnelStore) recordedScopes() []store.Scope {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]store.Scope, len(s.scopes))
	copy(out, s.scopes)
	return out
}

func newTestTunnelSetup(now time.Time, rawToken string, tok sqlc.InstanceTunnelToken, inst sqlc.GetInstanceTunnelIdentityRow, ops []sqlc.Operation) (*InstanceTunnelService, *fakeInstanceTunnelStore, *fakeInstanceTunnelDB) {
	hash := auth.HashToken(rawToken)
	tok.TokenHash = hash
	db := &fakeInstanceTunnelDB{
		tokens:    map[string]*sqlc.InstanceTunnelToken{hash: &tok},
		instances: map[string]*sqlc.GetInstanceTunnelIdentityRow{inst.ID: &inst},
		ops:       map[string][]sqlc.Operation{inst.TenantID + "/" + inst.ID: ops},
		opQueried: make(chan struct{}, 4),
	}
	st := &fakeInstanceTunnelStore{db: db}
	svc := NewInstanceTunnelService(st, fixedClock(now), InstallInfo{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	svc.operationWakeDelay = time.Millisecond
	return svc, st, db
}

func testCertSigner(serial int64) func(string) (*x509.Certificate, error) {
	return func(_ string) (*x509.Certificate, error) {
		return &x509.Certificate{SerialNumber: big.NewInt(serial)}, nil
	}
}

func TestRedeemInstanceWakesActiveOperation(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)

	for _, status := range []string{lifecycle.OpStatusPending, lifecycle.OpStatusRunning} {
		t.Run("status_"+status, func(t *testing.T) {
			rawToken := tunnel.InstanceTokenPrefix + "validtoken_" + status
			svc, st, _ := newTestTunnelSetup(
				now,
				rawToken,
				sqlc.InstanceTunnelToken{
					ID: "itt_1", TenantID: "tnt_1", InstanceID: "ins_1",
					ExpiresAt: pgtype.Timestamptz{Time: now.Add(10 * time.Minute), Valid: true},
				},
				sqlc.GetInstanceTunnelIdentityRow{
					ID: "ins_1", TenantID: "tnt_1", TargetID: pgtype.Text{String: "tgt_docker_1", Valid: true},
					State: string(domain.StateProvisioning),
				},
				[]sqlc.Operation{{ID: "op_active_1", TenantID: "tnt_1", InstanceID: "ins_1", Status: status}},
			)

			woken := make(chan string, 1)
			svc.SetOperationWake(func(ctx context.Context, opID string) {
				if _, hasDeadline := ctx.Deadline(); !hasDeadline {
					t.Errorf("operationWake context must have a bounded deadline")
				}
				woken <- opID
			})

			instID, targetID, cert, err := svc.RedeemInstance(context.Background(), rawToken, testCertSigner(0x1a2b))
			if err != nil {
				t.Fatalf("RedeemInstance: %v", err)
			}
			if instID != "ins_1" || targetID != "tgt_docker_1" || cert == nil {
				t.Fatalf("unexpected RedeemInstance result: inst=%q target=%q has_cert=%t", instID, targetID, cert != nil)
			}

			select {
			case gotOpID := <-woken:
				if gotOpID != "op_active_1" {
					t.Fatalf("woken operation = %q, want op_active_1", gotOpID)
				}
			case <-time.After(time.Second):
				t.Fatal("timed out waiting for operationWake after RedeemInstance")
			}

			scopes := st.recordedScopes()
			var sawReadOnlyTenantScope bool
			for _, sc := range scopes {
				if sc.TenantID == "tnt_1" && sc.ReadOnly {
					sawReadOnlyTenantScope = true
				}
			}
			if !sawReadOnlyTenantScope {
				t.Fatalf("expected read-only tenant scope for wake lookup, got scopes: %+v", scopes)
			}
		})
	}
}

func TestRedeemInstanceNoActiveOpOrNilWake(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)

	t.Run("no_operations", func(t *testing.T) {
		rawToken := tunnel.InstanceTokenPrefix + "noops"
		svc, _, db := newTestTunnelSetup(
			now,
			rawToken,
			sqlc.InstanceTunnelToken{
				ID: "itt_1", TenantID: "tnt_1", InstanceID: "ins_1",
				ExpiresAt: pgtype.Timestamptz{Time: now.Add(10 * time.Minute), Valid: true},
			},
			sqlc.GetInstanceTunnelIdentityRow{
				ID: "ins_1", TenantID: "tnt_1", State: string(domain.StateRunning),
			},
			nil,
		)
		woken := make(chan string, 1)
		svc.SetOperationWake(func(_ context.Context, opID string) { woken <- opID })

		if _, _, _, err := svc.RedeemInstance(context.Background(), rawToken, testCertSigner(0x11)); err != nil {
			t.Fatalf("RedeemInstance: %v", err)
		}
		select {
		case <-db.opQueried:
		case <-time.After(time.Second):
			t.Fatal("expected wake helper to query operations")
		}
		select {
		case opID := <-woken:
			t.Fatalf("unexpected operationWake(%q) when no operations exist", opID)
		case <-time.After(25 * time.Millisecond):
		}
	})

	t.Run("latest_operation_terminal", func(t *testing.T) {
		rawToken := tunnel.InstanceTokenPrefix + "terminalop"
		svc, _, db := newTestTunnelSetup(
			now,
			rawToken,
			sqlc.InstanceTunnelToken{
				ID: "itt_1", TenantID: "tnt_1", InstanceID: "ins_1",
				ExpiresAt: pgtype.Timestamptz{Time: now.Add(10 * time.Minute), Valid: true},
			},
			sqlc.GetInstanceTunnelIdentityRow{
				ID: "ins_1", TenantID: "tnt_1", State: string(domain.StateRunning),
			},
			[]sqlc.Operation{{ID: "op_done", TenantID: "tnt_1", InstanceID: "ins_1", Status: lifecycle.OpStatusSucceeded}},
		)
		woken := make(chan string, 1)
		svc.SetOperationWake(func(_ context.Context, opID string) { woken <- opID })

		if _, _, _, err := svc.RedeemInstance(context.Background(), rawToken, testCertSigner(0x12)); err != nil {
			t.Fatalf("RedeemInstance: %v", err)
		}
		select {
		case <-db.opQueried:
		case <-time.After(time.Second):
			t.Fatal("expected wake helper to query operations")
		}
		select {
		case opID := <-woken:
			t.Fatalf("unexpected operationWake(%q) for terminal operation", opID)
		case <-time.After(25 * time.Millisecond):
		}
	})

	t.Run("nil_operation_wake", func(t *testing.T) {
		rawToken := tunnel.InstanceTokenPrefix + "nilwake"
		svc, _, db := newTestTunnelSetup(
			now,
			rawToken,
			sqlc.InstanceTunnelToken{
				ID: "itt_1", TenantID: "tnt_1", InstanceID: "ins_1",
				ExpiresAt: pgtype.Timestamptz{Time: now.Add(10 * time.Minute), Valid: true},
			},
			sqlc.GetInstanceTunnelIdentityRow{
				ID: "ins_1", TenantID: "tnt_1", State: string(domain.StateProvisioning),
			},
			[]sqlc.Operation{{ID: "op_1", TenantID: "tnt_1", InstanceID: "ins_1", Status: lifecycle.OpStatusRunning}},
		)
		if _, _, _, err := svc.RedeemInstance(context.Background(), rawToken, testCertSigner(0x13)); err != nil {
			t.Fatalf("RedeemInstance with nil operationWake: %v", err)
		}
		select {
		case <-db.opQueried:
			t.Fatal("must not query operations when operationWake is nil")
		case <-time.After(25 * time.Millisecond):
		}
	})
}

func TestRedeemInstanceFailureDoesNotWake(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)

	cases := []struct {
		name      string
		callToken string
		storedTok sqlc.InstanceTunnelToken
		instState string
		signErr   error
	}{
		{
			name:      "invalid_prefix",
			callToken: "badprefix_token",
			storedTok: sqlc.InstanceTunnelToken{
				ID: "itt_1", TenantID: "tnt_1", InstanceID: "ins_1",
				ExpiresAt: pgtype.Timestamptz{Time: now.Add(10 * time.Minute), Valid: true},
			},
			instState: string(domain.StateProvisioning),
		},
		{
			name:      "unknown_token",
			callToken: tunnel.InstanceTokenPrefix + "does_not_exist",
			storedTok: sqlc.InstanceTunnelToken{
				ID: "itt_1", TenantID: "tnt_1", InstanceID: "ins_1",
				ExpiresAt: pgtype.Timestamptz{Time: now.Add(10 * time.Minute), Valid: true},
			},
			instState: string(domain.StateProvisioning),
		},
		{
			name:      "already_used_token",
			callToken: tunnel.InstanceTokenPrefix + "stored_token",
			storedTok: sqlc.InstanceTunnelToken{
				ID: "itt_1", TenantID: "tnt_1", InstanceID: "ins_1",
				ExpiresAt: pgtype.Timestamptz{Time: now.Add(10 * time.Minute), Valid: true},
				UsedAt:    pgtype.Timestamptz{Time: now.Add(-time.Minute), Valid: true},
			},
			instState: string(domain.StateProvisioning),
		},
		{
			name:      "expired_token",
			callToken: tunnel.InstanceTokenPrefix + "stored_token",
			storedTok: sqlc.InstanceTunnelToken{
				ID: "itt_1", TenantID: "tnt_1", InstanceID: "ins_1",
				ExpiresAt: pgtype.Timestamptz{Time: now.Add(-time.Second), Valid: true},
			},
			instState: string(domain.StateProvisioning),
		},
		{
			name:      "different_tenant",
			callToken: tunnel.InstanceTokenPrefix + "stored_token",
			storedTok: sqlc.InstanceTunnelToken{
				ID: "itt_1", TenantID: "tnt_2", InstanceID: "ins_1",
				ExpiresAt: pgtype.Timestamptz{Time: now.Add(10 * time.Minute), Valid: true},
			},
			instState: string(domain.StateProvisioning),
		},
		{
			name:      "closed_instance",
			callToken: tunnel.InstanceTokenPrefix + "stored_token",
			storedTok: sqlc.InstanceTunnelToken{
				ID: "itt_1", TenantID: "tnt_1", InstanceID: "ins_1",
				ExpiresAt: pgtype.Timestamptz{Time: now.Add(10 * time.Minute), Valid: true},
			},
			instState: string(domain.StateDeleting),
		},
		{
			name:      "signer_error",
			callToken: tunnel.InstanceTokenPrefix + "stored_token",
			storedTok: sqlc.InstanceTunnelToken{
				ID: "itt_1", TenantID: "tnt_1", InstanceID: "ins_1",
				ExpiresAt: pgtype.Timestamptz{Time: now.Add(10 * time.Minute), Valid: true},
			},
			instState: string(domain.StateProvisioning),
			signErr:   errors.New("ca unavailable"),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			storedRaw := tunnel.InstanceTokenPrefix + "stored_token"
			svc, _, db := newTestTunnelSetup(
				now,
				storedRaw,
				tc.storedTok,
				sqlc.GetInstanceTunnelIdentityRow{ID: "ins_1", TenantID: "tnt_1", State: tc.instState},
				[]sqlc.Operation{{ID: "op_1", TenantID: "tnt_1", InstanceID: "ins_1", Status: lifecycle.OpStatusRunning}},
			)
			woken := make(chan string, 1)
			svc.SetOperationWake(func(_ context.Context, opID string) { woken <- opID })

			signer := testCertSigner(0x22)
			if tc.signErr != nil {
				signer = func(string) (*x509.Certificate, error) { return nil, tc.signErr }
			}
			_, _, _, err := svc.RedeemInstance(context.Background(), tc.callToken, signer)
			if err == nil {
				t.Fatal("expected RedeemInstance to fail")
			}
			select {
			case opID := <-woken:
				t.Fatalf("failed RedeemInstance must not wake operation %q", opID)
			case <-db.opQueried:
				t.Fatal("failed RedeemInstance must not query active operations")
			case <-time.After(25 * time.Millisecond):
			}
		})
	}
}

func TestInstanceConnectedWakesActiveOperation(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	rawToken := tunnel.InstanceTokenPrefix + "connected"
	svc, _, _ := newTestTunnelSetup(
		now,
		rawToken,
		sqlc.InstanceTunnelToken{ID: "itt_1", TenantID: "tnt_1", InstanceID: "ins_1"},
		sqlc.GetInstanceTunnelIdentityRow{
			ID: "ins_1", TenantID: "tnt_1", State: string(domain.StateProvisioning), TunnelCertSerial: "deadbeef",
		},
		[]sqlc.Operation{{ID: "op_sandbox_1", TenantID: "tnt_1", InstanceID: "ins_1", Status: lifecycle.OpStatusRunning}},
	)
	woken := make(chan string, 1)
	svc.SetOperationWake(func(_ context.Context, opID string) { woken <- opID })

	if err := svc.InstanceConnected(context.Background(), "ins_1", "deadbeef"); err != nil {
		t.Fatalf("InstanceConnected: %v", err)
	}
	select {
	case got := <-woken:
		if got != "op_sandbox_1" {
			t.Fatalf("woken operation = %q, want op_sandbox_1", got)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for operationWake after InstanceConnected")
	}
}

type instanceHelloStream struct {
	grpc.ServerStream
	ctx   context.Context
	hello bool
	ack   func() error
}

func (s *instanceHelloStream) Context() context.Context { return s.ctx }

func (s *instanceHelloStream) Recv() (*tunnelv1.AgentMessage, error) {
	if s.hello {
		return nil, io.EOF
	}
	s.hello = true
	return &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Hello{Hello: &tunnelv1.Hello{}}}, nil
}

func (s *instanceHelloStream) Send(m *tunnelv1.ControlMessage) error {
	if m.GetHelloAck() == nil {
		return errors.New("unexpected control message")
	}
	return s.ack()
}

func TestInstanceTunnelEgressSyncOnReady(t *testing.T) {
	for _, tc := range []struct {
		name string
		want int
	}{
		{"ready", 1},
		{"ack failed", 0},
		{"disconnected", 0},
		{"serial replaced", 0},
		{"instance deleting", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := ids.New(ids.Instance)
			svc, _, db := newTestTunnelSetup(time.Now(), "", sqlc.InstanceTunnelToken{}, sqlc.GetInstanceTunnelIdentityRow{
				ID: id, TenantID: "tnt_1", State: string(domain.StateRunning), TunnelCertSerial: "1",
			}, nil)
			hub := tunnel.NewHub(tunnel.HubConfig{
				Logger: svc.logger, Instances: svc, Owners: cache.NewMemory(), Self: "first",
				Egress: egress.NewTunnelEgress(egress.TunnelEgressConfig{Logger: svc.logger}),
			})
			leaf := &x509.Certificate{SerialNumber: big.NewInt(1), NotAfter: time.Now().Add(time.Hour), URIs: []*url.URL{pki.InstanceURI(id)}}
			leaf.Subject.CommonName = id
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			ctx = peer.NewContext(ctx, &peer.Peer{AuthInfo: credentials.TLSInfo{State: tls.ConnectionState{
				VerifiedChains: [][]*x509.Certificate{{leaf}},
			}}})
			var acked bool
			var calls int
			svc.SetEgressSync(func(ctx context.Context) error {
				calls++
				if !acked {
					t.Error("egress sync ran before HelloAck")
				}
				if owner, ok, err := hub.Owner(ctx, id); err != nil || !ok || owner != "first" {
					t.Errorf("egress sync ran without ownership: %q, %v", owner, err)
				}
				policy := &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_EgressPolicy{EgressPolicy: &tunnelv1.EgressPolicy{}}}
				if err := hub.Send(ctx, id, policy); err != nil {
					t.Errorf("synchronous policy delivery: %v", err)
				}
				return nil
			})
			stream := &instanceHelloStream{ctx: ctx, ack: func() error {
				acked = true
				switch tc.name {
				case "ack failed":
					return io.ErrClosedPipe
				case "disconnected":
					cancel()
				case "serial replaced":
					db.mu.Lock()
					db.instances[id].TunnelCertSerial = "2"
					db.mu.Unlock()
				case "instance deleting":
					db.mu.Lock()
					db.instances[id].State = string(domain.StateDeleting)
					db.mu.Unlock()
				}
				return nil
			}}
			err := hub.Connect(stream)
			if !acked || hub.Connected(id) || calls != tc.want {
				t.Fatalf("ack=%v connected=%v sync calls=%d, want %d (Connect: %v)", acked, hub.Connected(id), calls, tc.want, err)
			}
			switch tc.name {
			case "ready":
				if !errors.Is(err, io.EOF) {
					t.Fatalf("expected normal stream end, got %v", err)
				}
			case "ack failed":
				if !errors.Is(err, io.ErrClosedPipe) {
					t.Fatalf("expected HelloAck error, got %v", err)
				}
			default:
				if status.Code(err) != codes.Aborted {
					t.Fatalf("stale session was not aborted: %v", err)
				}
			}
		})
	}
}

func TestRedeemPlacementStrictBindingAndRenewalTopologyGuards(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

	t.Run("create_hop_rejects_null_binding_columns", func(t *testing.T) {
		rawToken := tunnel.InstanceTokenPrefix + "hop_missing_intent"
		svc, _, db := newTestTunnelSetup(
			now,
			rawToken,
			sqlc.InstanceTunnelToken{
				ID: "itt_hop", TenantID: "tnt_1", InstanceID: "ins_1",
				TokenRole: "instance_create_hop",
				ExpiresAt: pgtype.Timestamptz{Time: now.Add(10 * time.Minute), Valid: true},
			},
			sqlc.GetInstanceTunnelIdentityRow{
				ID: "ins_1", TenantID: "tnt_1", TargetID: pgtype.Text{String: "tgt_1", Valid: true},
				State: string(domain.StateProvisioning), DataGeneration: 1,
			},
			nil,
		)
		db.rollout = string(domain.MultiCloudRolloutEnabled)
		_, _, _, err := svc.RedeemPlacement(context.Background(), rawToken, func(_ string, _ string, _ bool) (*x509.Certificate, error) {
			return &x509.Certificate{SerialNumber: big.NewInt(1)}, nil
		})
		if !errors.Is(err, tunnel.ErrInvalidToken) {
			t.Fatalf("expected ErrInvalidToken for create_hop with NULL binding columns, got %v", err)
		}
	})

	t.Run("active_token_under_v1_enabled_rejects_unbound_and_missing_placement", func(t *testing.T) {
		rawUnbound := tunnel.InstanceTokenPrefix + "v1_unbound"
		svc, _, db := newTestTunnelSetup(
			now,
			rawUnbound,
			sqlc.InstanceTunnelToken{
				ID: "itt_unb", TenantID: "tnt_1", InstanceID: "ins_1",
				TokenRole: "instance_active",
				ExpiresAt: pgtype.Timestamptz{Time: now.Add(10 * time.Minute), Valid: true},
			},
			sqlc.GetInstanceTunnelIdentityRow{
				ID: "ins_1", TenantID: "tnt_1", TargetID: pgtype.Text{String: "tgt_1", Valid: true},
				NodeID: pgtype.Text{String: "nod_1", Valid: true}, State: string(domain.StateRunning), DataGeneration: 1,
			},
			nil,
		)
		db.rollout = string(domain.MultiCloudRolloutEnabled)
		_, _, _, err := svc.RedeemPlacement(context.Background(), rawUnbound, func(_ string, _ string, _ bool) (*x509.Certificate, error) {
			return &x509.Certificate{SerialNumber: big.NewInt(2)}, nil
		})
		if !errors.Is(err, tunnel.ErrInvalidToken) {
			t.Fatalf("expected ErrInvalidToken for unbound active token when V1 enabled, got %v", err)
		}

		rawMissingPlm := tunnel.InstanceTokenPrefix + "v1_missing_plm"
		svc2, _, db2 := newTestTunnelSetup(
			now,
			rawMissingPlm,
			sqlc.InstanceTunnelToken{
				ID: "itt_noplm", TenantID: "tnt_1", InstanceID: "ins_1",
				TokenRole:      "instance_active",
				TargetID:       pgtype.Text{String: "tgt_1", Valid: true},
				DataGeneration: pgtype.Int4{Int32: 1, Valid: true},
				ExpiresAt:      pgtype.Timestamptz{Time: now.Add(10 * time.Minute), Valid: true},
			},
			sqlc.GetInstanceTunnelIdentityRow{
				ID: "ins_1", TenantID: "tnt_1", TargetID: pgtype.Text{String: "tgt_1", Valid: true},
				State: string(domain.StateRunning), DataGeneration: 1,
			},
			nil,
		)
		db2.rollout = string(domain.MultiCloudRolloutEnabled)
		db2.activePlacements = map[string]*sqlc.GetActiveSandboxPlacementForInstanceRow{
			"ins_1": {ID: "plm_active_1", TenantID: "tnt_1", InstanceID: "ins_1", TargetID: "tgt_1", DataGeneration: 1},
		}
		_, _, _, err = svc2.RedeemPlacement(context.Background(), rawMissingPlm, func(_ string, _ string, _ bool) (*x509.Certificate, error) {
			return &x509.Certificate{SerialNumber: big.NewInt(3)}, nil
		})
		if !errors.Is(err, tunnel.ErrInvalidToken) {
			t.Fatalf("expected ErrInvalidToken when active sandbox placement exists but token lacks placement_id, got %v", err)
		}
	})

	t.Run("renewal_topology_binding_fails_closed_on_missing_or_db_error", func(t *testing.T) {
		db := &fakeInstanceTunnelDB{}
		q := sqlc.New(db)
		instNoNode := sqlc.LockInstanceTunnelIdentityRow{
			ID: "ins_1", TenantID: "tnt_1", TargetID: pgtype.Text{String: "tgt_1", Valid: true}, DataGeneration: 1,
		}
		if err := verifyBindingMatchesCurrentTopology(context.Background(), q, instNoNode, "plm:plm_missing"); !errors.Is(err, errInstanceTunnelClosed) {
			t.Fatalf("expected errInstanceTunnelClosed when active placement absent, got %v", err)
		}
		if err := verifyBindingMatchesCurrentTopology(context.Background(), q, instNoNode, "node:tgt_1:nod_1:1"); !errors.Is(err, errInstanceTunnelClosed) {
			t.Fatalf("expected errInstanceTunnelClosed when node_id absent, got %v", err)
		}
		if err := verifyBindingMatchesCurrentTopology(context.Background(), q, instNoNode, "unknown:abc"); !errors.Is(err, errInstanceTunnelClosed) {
			t.Fatalf("expected errInstanceTunnelClosed for unknown claim format, got %v", err)
		}
		dbErr := errors.New("connection reset")
		db.placementErr = dbErr
		if err := verifyBindingMatchesCurrentTopology(context.Background(), q, instNoNode, "plm:plm_1"); !errors.Is(err, dbErr) {
			t.Fatalf("expected DB error propagation, got %v", err)
		}
	})

	t.Run("session_claim_and_validate_enforce_topology_binding", func(t *testing.T) {
		svc, _, db := newTestTunnelSetup(
			now,
			tunnel.InstanceTokenPrefix+"sess",
			sqlc.InstanceTunnelToken{ID: "itt_s", TenantID: "tnt_1", InstanceID: "ins_1"},
			sqlc.GetInstanceTunnelIdentityRow{
				ID: "ins_1", TenantID: "tnt_1",
				TargetID:           pgtype.Text{String: "tgt_new", Valid: true},
				NodeID:             pgtype.Text{String: "nod_new", Valid: true},
				State:              string(domain.StateRunning),
				DataGeneration:     2,
				TunnelCertSerial:   "ser1",
				TunnelCertV1Serial: "ser1",
			},
			nil,
		)
		if err := svc.ValidateInstanceTunnelWithBinding(context.Background(), "ins_1", "ser1", "node:tgt_old:nod_old:1"); !errors.Is(err, errInstanceTunnelClosed) {
			t.Fatalf("expected stale topology claim rejection on Validate, got %v", err)
		}
		if err := svc.ClaimInstanceTunnelWithBinding(context.Background(), "ins_1", "ser1", "", func() error { return nil }); !errors.Is(err, errInstanceTunnelClosed) {
			t.Fatalf("expected unbound cert rejection against V1 serial on Claim, got %v", err)
		}
		published := false
		if err := svc.ClaimInstanceTunnelWithBinding(context.Background(), "ins_1", "ser1", "node:tgt_new:nod_new:2", func() error {
			published = true
			return nil
		}); err != nil || !published {
			t.Fatalf("expected matching node topology Claim to succeed, err=%v published=%v", err, published)
		}
		db.instances["ins_1"].TunnelCertSerial = ""
		if err := svc.ValidateInstanceTunnelWithBinding(context.Background(), "ins_1", "ser1", "node:tgt_new:nod_new:2"); !errors.Is(err, errInstanceTunnelClosed) {
			t.Fatalf("expected cleared serial after cutover to fail Validate, got %v", err)
		}
	})
}

func TestInstanceTunnelValidateReadBatchAndFailClosed(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	dbBoom := errors.New("pg read timeout")

	cases := []struct {
		name      string
		inst      *sqlc.GetInstanceTunnelIdentityRow
		serial    string
		dbErr     error
		wantErr   error
		notClosed bool
	}{
		{
			name:   "valid_running_instance",
			inst:   &sqlc.GetInstanceTunnelIdentityRow{ID: "ins_1", TenantID: "tnt_1", State: string(domain.StateRunning), TunnelCertSerial: "ser_1"},
			serial: "ser_1",
		},
		{
			name:   "valid_provisioning_instance",
			inst:   &sqlc.GetInstanceTunnelIdentityRow{ID: "ins_1", TenantID: "tnt_1", State: string(domain.StateProvisioning), TunnelCertSerial: "ser_1"},
			serial: "ser_1",
		},
		{
			name:    "missing_instance_fail_closed",
			serial:  "ser_1",
			wantErr: errInstanceTunnelClosed,
		},
		{
			name:      "db_error_propagated_fail_closed",
			inst:      &sqlc.GetInstanceTunnelIdentityRow{ID: "ins_1", TenantID: "tnt_1", State: string(domain.StateRunning), TunnelCertSerial: "ser_1"},
			serial:    "ser_1",
			dbErr:     dbBoom,
			wantErr:   dbBoom,
			notClosed: true,
		},
		{
			name:    "state_delete_pending",
			inst:    &sqlc.GetInstanceTunnelIdentityRow{ID: "ins_1", TenantID: "tnt_1", State: string(domain.StateDeletePending), TunnelCertSerial: "ser_1"},
			serial:  "ser_1",
			wantErr: errInstanceTunnelClosed,
		},
		{
			name:    "state_deleting",
			inst:    &sqlc.GetInstanceTunnelIdentityRow{ID: "ins_1", TenantID: "tnt_1", State: string(domain.StateDeleting), TunnelCertSerial: "ser_1"},
			serial:  "ser_1",
			wantErr: errInstanceTunnelClosed,
		},
		{
			name:    "state_purged",
			inst:    &sqlc.GetInstanceTunnelIdentityRow{ID: "ins_1", TenantID: "tnt_1", State: string(domain.StatePurged), TunnelCertSerial: "ser_1"},
			serial:  "ser_1",
			wantErr: errInstanceTunnelClosed,
		},
		{
			name:    "empty_caller_serial",
			inst:    &sqlc.GetInstanceTunnelIdentityRow{ID: "ins_1", TenantID: "tnt_1", State: string(domain.StateRunning), TunnelCertSerial: "ser_1"},
			serial:  "",
			wantErr: errInstanceTunnelClosed,
		},
		{
			name:    "empty_stored_serial",
			inst:    &sqlc.GetInstanceTunnelIdentityRow{ID: "ins_1", TenantID: "tnt_1", State: string(domain.StateRunning), TunnelCertSerial: ""},
			serial:  "",
			wantErr: errInstanceTunnelClosed,
		},
		{
			name:    "mismatched_serial",
			inst:    &sqlc.GetInstanceTunnelIdentityRow{ID: "ins_1", TenantID: "tnt_1", State: string(domain.StateRunning), TunnelCertSerial: "ser_2"},
			serial:  "ser_1",
			wantErr: errInstanceTunnelClosed,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			instances := map[string]*sqlc.GetInstanceTunnelIdentityRow{}
			if tc.inst != nil {
				cp := *tc.inst
				instances[cp.ID] = &cp
			}
			db := &fakeInstanceTunnelDB{
				instances:   instances,
				identityErr: tc.dbErr,
			}
			st := &fakeInstanceTunnelStore{db: db}
			svc := NewInstanceTunnelService(st, fixedClock(now), InstallInfo{}, slog.New(slog.NewTextHandler(io.Discard, nil)))

			err := svc.ValidateInstanceTunnel(t.Context(), "ins_1", tc.serial)
			if tc.wantErr == nil {
				if err != nil {
					t.Fatalf("ValidateInstanceTunnel: unexpected error %v", err)
				}
			} else {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("ValidateInstanceTunnel error = %v, want %v", err, tc.wantErr)
				}
				if tc.notClosed && errors.Is(err, errInstanceTunnelClosed) {
					t.Fatalf("DB error must not be masked as errInstanceTunnelClosed: %v", err)
				}
			}

			rb, ws := st.callCounts()
			if rb != 1 || ws != 0 {
				t.Fatalf("store calls: readBatch=%d withScope=%d, want 1/0", rb, ws)
			}
			if db.identityHits != 1 {
				t.Fatalf("identityHits = %d, want 1", db.identityHits)
			}
			scopes := st.recordedScopes()
			if len(scopes) != 1 || !scopes[0].Platform || !scopes[0].ReadOnly {
				t.Fatalf("scopes = %+v, want [{Platform:true ReadOnly:true}]", scopes)
			}
		})
	}

	t.Run("heartbeat_skips_redundant_db_lookup", func(t *testing.T) {
		db := &fakeInstanceTunnelDB{
			instances: map[string]*sqlc.GetInstanceTunnelIdentityRow{
				"ins_1": {ID: "ins_1", TenantID: "tnt_1", State: string(domain.StateDeleting), TunnelCertSerial: "ser_1"},
			},
		}
		st := &fakeInstanceTunnelStore{db: db}
		svc := NewInstanceTunnelService(st, fixedClock(now), InstallInfo{}, slog.New(slog.NewTextHandler(io.Discard, nil)))

		if err := svc.InstanceMessage(t.Context(), "ins_1", &tunnelv1.AgentMessage{
			Payload: &tunnelv1.AgentMessage_Heartbeat{Heartbeat: &tunnelv1.Heartbeat{}},
		}); err != nil {
			t.Fatalf("InstanceMessage(heartbeat) = %v, want nil", err)
		}
		rb, ws := st.callCounts()
		if rb != 0 || ws != 0 {
			t.Fatalf("store calls: readBatch=%d withScope=%d, want 0/0", rb, ws)
		}
		if err := svc.ValidateInstanceTunnel(t.Context(), "ins_1", "ser_1"); !errors.Is(err, errInstanceTunnelClosed) {
			t.Fatalf("ValidateInstanceTunnel(deleting) = %v, want errInstanceTunnelClosed", err)
		}
		rb, ws = st.callCounts()
		if rb != 1 || ws != 0 {
			t.Fatalf("store calls after ValidateInstanceTunnel: readBatch=%d withScope=%d, want 1/0", rb, ws)
		}
	})
}
