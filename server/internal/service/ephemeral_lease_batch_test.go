package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

var errEphemeralLeaseBatchQueued = errors.New("test: sqlc query queued into ephemeral lease read batch")

type ephemeralLeaseCapturedQuery struct {
	sql  string
	args []any
}

type ephemeralLeaseCaptureDBTX struct {
	queries []ephemeralLeaseCapturedQuery
}

func (c *ephemeralLeaseCaptureDBTX) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.queries = append(c.queries, ephemeralLeaseCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return pgconn.CommandTag{}, errEphemeralLeaseBatchQueued
}

func (c *ephemeralLeaseCaptureDBTX) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.queries = append(c.queries, ephemeralLeaseCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return nil, errEphemeralLeaseBatchQueued
}

func (c *ephemeralLeaseCaptureDBTX) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	c.queries = append(c.queries, ephemeralLeaseCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return ephemeralLeaseCaptureRow{}
}

type ephemeralLeaseCaptureRow struct{}

func (ephemeralLeaseCaptureRow) Scan(_ ...any) error { return errEphemeralLeaseBatchQueued }

type ephemeralLeaseReplayDBTX struct {
	db       *ephemeralLeaseFakeDB
	captured []ephemeralLeaseCapturedQuery
	used     int
}

func (r *ephemeralLeaseReplayDBTX) nextCaptured() (ephemeralLeaseCapturedQuery, error) {
	if r.used >= len(r.captured) {
		return ephemeralLeaseCapturedQuery{}, fmt.Errorf("replay issued more queries than captured (%d)", len(r.captured))
	}
	q := r.captured[r.used]
	r.used++
	return q, nil
}

func (r *ephemeralLeaseReplayDBTX) Exec(ctx context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return r.db.Exec(ctx, q.sql, q.args...)
}

func (r *ephemeralLeaseReplayDBTX) Query(ctx context.Context, _ string, _ ...any) (pgx.Rows, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return nil, err
	}
	return r.db.Query(ctx, q.sql, q.args...)
}

func (r *ephemeralLeaseReplayDBTX) QueryRow(ctx context.Context, _ string, _ ...any) pgx.Row {
	q, err := r.nextCaptured()
	if err != nil {
		return ephemeralLeaseRow{err: err}
	}
	return r.db.QueryRow(ctx, q.sql, q.args...)
}

type ephemeralLeaseCountingDBTX struct {
	db     *ephemeralLeaseFakeDB
	onCall func()
}

func (c *ephemeralLeaseCountingDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.onCall()
	return c.db.Exec(ctx, sql, args...)
}

func (c *ephemeralLeaseCountingDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.onCall()
	return c.db.Query(ctx, sql, args...)
}

func (c *ephemeralLeaseCountingDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.onCall()
	return c.db.QueryRow(ctx, sql, args...)
}

type ephemeralLeaseRow struct {
	val any
	err error
}

func (r ephemeralLeaseRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	switch v := r.val.(type) {
	case sqlc.ResolveEphemeralLeaseBindingRow:
		if len(dest) != 16 {
			return fmt.Errorf("ResolveEphemeralLeaseBinding scan: got %d dests, want 16", len(dest))
		}
		*dest[0].(*string) = v.OwnerKind
		*dest[1].(*string) = v.OwnerRefID
		*dest[2].(*bool) = v.RsFound
		*dest[3].(*string) = v.FixtureDigest
		*dest[4].(*bool) = v.EvFound
		*dest[5].(*string) = v.TrialID
		*dest[6].(*string) = v.RunID
		*dest[7].(*string) = v.SuiteID
		*dest[8].(*string) = v.RouteGroupID
		*dest[9].(*string) = v.RequestedModel
		*dest[10].(*string) = v.EvalApprovalID
		*dest[11].(*string) = v.EvalApprovalDigest
		*dest[12].(*string) = v.ApprovalPluginID
		*dest[13].(*bool) = v.ApprovalActive
		*dest[14].(*bool) = v.CaptureEnabled
		*dest[15].(*int64) = v.CaptureEpoch
		return nil
	case sqlc.EphemeralInstanceLease:
		if len(dest) != 18 {
			return fmt.Errorf("GetEphemeralLeaseByInstance scan: got %d dests, want 18", len(dest))
		}
		*dest[0].(*string) = v.ID
		*dest[1].(*string) = v.TenantID
		*dest[2].(*string) = v.InstanceID
		*dest[3].(*string) = v.OwnerKind
		*dest[4].(*string) = v.OwnerRefID
		*dest[5].(*string) = v.ProviderHandle
		*dest[6].(*string) = v.State
		*dest[7].(*int32) = v.DeleteAttempts
		*dest[8].(*string) = v.LastError
		*dest[9].(*pgtype.Timestamptz) = v.ExpiresAt
		*dest[10].(*pgtype.Timestamptz) = v.DeleteRequestedAt
		*dest[11].(*pgtype.Timestamptz) = v.PurgeVerifiedAt
		*dest[12].(*pgtype.Timestamptz) = v.CreatedAt
		*dest[13].(*pgtype.Timestamptz) = v.UpdatedAt
		*dest[14].(*string) = v.TargetID
		*dest[15].(*int32) = v.DataGeneration
		*dest[16].(*string) = v.CurrentDeleteAttemptID
		*dest[17].(*string) = v.VerifiedDeleteAttemptID
		return nil
	case sqlc.ReplayVerificationSession:
		if len(dest) != 14 {
			return fmt.Errorf("GetLatestReplaySessionByRun scan: got %d dests, want 14", len(dest))
		}
		*dest[0].(*string) = v.VerificationRunID
		*dest[1].(*string) = v.InstanceCertID
		*dest[2].(*string) = v.TenantID
		*dest[3].(*string) = v.FixtureDigest
		*dest[4].(*int32) = v.ExpectedSteps
		*dest[5].(*int32) = v.ConsumedSteps
		*dest[6].(*int32) = v.DuplicateHits
		*dest[7].(*int32) = v.UnmatchedHits
		*dest[8].(*int32) = v.FallbackAttempts
		*dest[9].(*int32) = v.T3RestartsObserved
		*dest[10].(*int32) = v.LastSeq
		*dest[11].(*string) = v.LastRequestDigest
		*dest[12].(*pgtype.Timestamptz) = v.CreatedAt
		*dest[13].(*pgtype.Timestamptz) = v.UpdatedAt
		return nil
	case sqlc.ResolveEvalTrialGatewayBindingRow:
		if len(dest) != 13 {
			return fmt.Errorf("ResolveEvalTrialGatewayBinding scan: got %d dests, want 13", len(dest))
		}
		*dest[0].(*string) = v.TrialID
		*dest[1].(*string) = v.RunID
		*dest[2].(*string) = v.SuiteID
		*dest[3].(*string) = v.RouteGroupID
		*dest[4].(*string) = v.RequestedModel
		*dest[5].(*string) = v.RouteGroupModelSlug
		*dest[6].(*pgtype.Text) = v.EvalApprovalID
		*dest[7].(*string) = v.EvalApprovalDigest
		*dest[8].(*string) = v.ApprovalPluginID
		*dest[9].(*string) = v.ApprovalDigest
		*dest[10].(*pgtype.Bool) = v.ApprovalActive
		*dest[11].(*bool) = v.CaptureEnabled
		*dest[12].(*int64) = v.CaptureEpoch
		return nil
	default:
		return fmt.Errorf("unexpected fake row type %T", r.val)
	}
}

type fakeTenantKey struct {
	tenantID string
	id       string
}

type fakeEvalTrial struct {
	TrialID            string
	TenantID           string
	RunID              string
	SuiteID            string
	RouteGroupID       string
	RequestedModel     string
	EvalApprovalID     pgtype.Text
	EvalApprovalDigest string
}

type fakeEvalSuite struct {
	SuiteID        string
	TenantID       string
	CaptureEnabled bool
	CaptureEpoch   int64
}

type fakePluginEvalApproval struct {
	ID              string
	TenantID        string
	PluginID        string
	IntegrityDigest string
	RevokedAt       pgtype.Timestamptz
}

type fakeGatewayPlugin struct {
	ID            string
	TenantID      string
	Status        string
	PackageDigest string
}

type ephemeralLeaseFakeDB struct {
	mu             sync.RWMutex
	leases         map[fakeTenantKey]sqlc.EphemeralInstanceLease
	replaySessions []sqlc.ReplayVerificationSession
	evalTrials     map[fakeTenantKey]fakeEvalTrial
	evalSuites     map[fakeTenantKey]fakeEvalSuite
	approvals      map[fakeTenantKey]fakePluginEvalApproval
	plugins        map[fakeTenantKey]fakeGatewayPlugin
	queryErr       error
	skipHistory    bool

	queries       atomic.Int64
	recordedNames []string
}

func newEphemeralLeaseFakeDB() *ephemeralLeaseFakeDB {
	return &ephemeralLeaseFakeDB{
		leases:     make(map[fakeTenantKey]sqlc.EphemeralInstanceLease),
		evalTrials: make(map[fakeTenantKey]fakeEvalTrial),
		evalSuites: make(map[fakeTenantKey]fakeEvalSuite),
		approvals:  make(map[fakeTenantKey]fakePluginEvalApproval),
		plugins:    make(map[fakeTenantKey]fakeGatewayPlugin),
	}
}

func (db *ephemeralLeaseFakeDB) Exec(_ context.Context, query string, _ ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec in read-only ephemeral lease test: %s", query)
}

func (db *ephemeralLeaseFakeDB) Query(_ context.Context, query string, _ ...any) (pgx.Rows, error) {
	return nil, fmt.Errorf("unexpected Query in ephemeral lease test: %s", query)
}

func (db *ephemeralLeaseFakeDB) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	db.queries.Add(1)
	db.mu.RLock()
	defer db.mu.RUnlock()

	if !db.skipHistory {
		firstLine, _, _ := strings.Cut(query, "\n")
		db.recordedNames = append(db.recordedNames, strings.TrimSpace(firstLine))
	}
	if db.queryErr != nil {
		return ephemeralLeaseRow{err: db.queryErr}
	}

	switch {
	case strings.Contains(query, "-- name: ResolveEphemeralLeaseBinding :one"):
		tenantID, instanceID := args[0].(string), args[1].(string)
		lease, ok := db.leases[fakeTenantKey{tenantID: tenantID, id: instanceID}]
		if !ok {
			return ephemeralLeaseRow{err: pgx.ErrNoRows}
		}
		out := sqlc.ResolveEphemeralLeaseBindingRow{
			OwnerKind:  lease.OwnerKind,
			OwnerRefID: lease.OwnerRefID,
		}
		if lease.OwnerKind == domain.EphemeralOwnerRuntimeVerification {
			if sess, found := db.latestReplaySessionLocked(lease.TenantID, lease.OwnerRefID); found {
				out.RsFound = true
				out.FixtureDigest = sess.FixtureDigest
			}
		}
		if lease.OwnerKind == domain.EphemeralOwnerAgentEval {
			if ev, found := db.evalTrialBindingLocked(lease.TenantID, lease.OwnerRefID); found {
				out.EvFound = true
				out.TrialID = ev.TrialID
				out.RunID = ev.RunID
				out.SuiteID = ev.SuiteID
				out.RouteGroupID = ev.RouteGroupID
				out.RequestedModel = ev.RequestedModel
				out.EvalApprovalID = ev.EvalApprovalID.String
				out.EvalApprovalDigest = ev.EvalApprovalDigest
				out.ApprovalPluginID = ev.ApprovalPluginID
				out.ApprovalActive = ev.ApprovalActive.Valid && ev.ApprovalActive.Bool
				out.CaptureEnabled = ev.CaptureEnabled
				out.CaptureEpoch = ev.CaptureEpoch
			}
		}
		return ephemeralLeaseRow{val: out}

	case strings.Contains(query, "-- name: GetEphemeralLeaseByInstance :one"):
		tenantID, instanceID := args[0].(string), args[1].(string)
		lease, ok := db.leases[fakeTenantKey{tenantID: tenantID, id: instanceID}]
		if !ok {
			return ephemeralLeaseRow{err: pgx.ErrNoRows}
		}
		return ephemeralLeaseRow{val: lease}

	case strings.Contains(query, "-- name: GetLatestReplaySessionByRun :one"):
		tenantID, runID := args[0].(string), args[1].(string)
		sess, found := db.latestReplaySessionLocked(tenantID, runID)
		if !found {
			return ephemeralLeaseRow{err: pgx.ErrNoRows}
		}
		return ephemeralLeaseRow{val: sess}

	case strings.Contains(query, "-- name: ResolveEvalTrialGatewayBinding :one"):
		tenantID, trialID := args[0].(string), args[1].(string)
		row, found := db.evalTrialBindingLocked(tenantID, trialID)
		if !found {
			return ephemeralLeaseRow{err: pgx.ErrNoRows}
		}
		return ephemeralLeaseRow{val: row}

	default:
		return ephemeralLeaseRow{err: fmt.Errorf("unexpected query: %s", query)}
	}
}

func (db *ephemeralLeaseFakeDB) latestReplaySessionLocked(tenantID, runID string) (sqlc.ReplayVerificationSession, bool) {
	var (
		best  sqlc.ReplayVerificationSession
		found bool
	)
	for _, s := range db.replaySessions {
		if s.TenantID != tenantID || s.VerificationRunID != runID {
			continue
		}
		if !found || s.UpdatedAt.Time.After(best.UpdatedAt.Time) {
			best = s
			found = true
		}
	}
	return best, found
}

func (db *ephemeralLeaseFakeDB) evalTrialBindingLocked(tenantID, trialID string) (sqlc.ResolveEvalTrialGatewayBindingRow, bool) {
	tr, ok := db.evalTrials[fakeTenantKey{tenantID: tenantID, id: trialID}]
	if !ok {
		return sqlc.ResolveEvalTrialGatewayBindingRow{}, false
	}
	suite, ok := db.evalSuites[fakeTenantKey{tenantID: tr.TenantID, id: tr.SuiteID}]
	if !ok {
		return sqlc.ResolveEvalTrialGatewayBindingRow{}, false
	}
	var (
		approvalFound bool
		approval      fakePluginEvalApproval
		pluginFound   bool
		plugin        fakeGatewayPlugin
	)
	if tr.EvalApprovalID.Valid {
		approval, approvalFound = db.approvals[fakeTenantKey{tenantID: tr.TenantID, id: tr.EvalApprovalID.String}]
		if approvalFound {
			plugin, pluginFound = db.plugins[fakeTenantKey{tenantID: approval.TenantID, id: approval.PluginID}]
		}
	}
	active := approvalFound &&
		!approval.RevokedAt.Valid &&
		pluginFound &&
		plugin.Status != "disabled" &&
		plugin.PackageDigest == tr.EvalApprovalDigest &&
		approval.IntegrityDigest == tr.EvalApprovalDigest

	return sqlc.ResolveEvalTrialGatewayBindingRow{
		TrialID:            tr.TrialID,
		RunID:              tr.RunID,
		SuiteID:            tr.SuiteID,
		RouteGroupID:       tr.RouteGroupID,
		RequestedModel:     tr.RequestedModel,
		EvalApprovalID:     tr.EvalApprovalID,
		EvalApprovalDigest: tr.EvalApprovalDigest,
		ApprovalPluginID:   approval.PluginID,
		ApprovalDigest:     approval.IntegrityDigest,
		ApprovalActive:     pgtype.Bool{Bool: active, Valid: true},
		CaptureEnabled:     suite.CaptureEnabled,
		CaptureEpoch:       suite.CaptureEpoch,
	}, true
}

type ephemeralLeaseBaseStore struct {
	db          *ephemeralLeaseFakeDB
	rttDelay    time.Duration
	skipHistory bool
	commitErr   error

	withScopeCalls atomic.Int64
	batchCalls     atomic.Int64
	rtts           atomic.Int64

	mu              sync.Mutex
	withScopeScopes []store.Scope
	batchScopes     []store.Scope
}

func (s *ephemeralLeaseBaseStore) addRTT(n int64) {
	s.rtts.Add(n)
	if s.rttDelay > 0 {
		time.Sleep(time.Duration(n) * s.rttDelay)
	}
}

func (s *ephemeralLeaseBaseStore) Queries() *sqlc.Queries {
	return sqlc.New(s.db)
}

func (s *ephemeralLeaseBaseStore) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	return s.WithScope(ctx, store.Scope{}, fn)
}

func (s *ephemeralLeaseBaseStore) WithScope(_ context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	s.withScopeCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeScopes = append(s.withScopeScopes, scope)
		s.mu.Unlock()
	}
	s.addRTT(1)
	err := fn(sqlc.New(&ephemeralLeaseCountingDBTX{db: s.db, onCall: func() { s.addRTT(1) }}))
	if err != nil {
		s.addRTT(1)
		return err
	}
	s.addRTT(1)
	if s.commitErr != nil {
		return fmt.Errorf("commit tx: %w", s.commitErr)
	}
	return nil
}

func (s *ephemeralLeaseBaseStore) WithScopeTx(_ context.Context, _ store.Scope, _ func(q *sqlc.Queries, tx pgx.Tx) error) error {
	return errors.New("unexpected WithScopeTx in ephemeral lease resolver")
}

type ephemeralLeaseFallbackStore struct {
	ephemeralLeaseBaseStore
}

type ephemeralLeaseBatchStore struct {
	ephemeralLeaseBaseStore
}

func (s *ephemeralLeaseBatchStore) WithScopeReadBatch(_ context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
	if len(steps) == 0 {
		return nil
	}
	scope.ReadOnly = true
	s.batchCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.batchScopes = append(s.batchScopes, scope)
		s.mu.Unlock()
	}

	capDB := &ephemeralLeaseCaptureDBTX{}
	capQ := sqlc.New(capDB)
	capturedCounts := make([]int, len(steps))
	totalQueued := 0
	for i, step := range steps {
		if step == nil {
			return fmt.Errorf("store.WithScopeReadBatch: step %d is nil", i)
		}
		before := len(capDB.queries)
		err := step(capQ)
		if err != nil && !errors.Is(err, errEphemeralLeaseBatchQueued) {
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

	s.addRTT(1)

	repDB := &ephemeralLeaseReplayDBTX{db: s.db, captured: capDB.queries}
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
	if s.commitErr != nil {
		return fmt.Errorf("commit tx: %w", s.commitErr)
	}
	return nil
}

func legacyLookupEphemeralLeaseDB(ctx context.Context, st Store, tenantID, instanceID string) (*gateway.EphemeralLeaseBinding, error) {
	if st == nil {
		return nil, nil
	}
	var out *gateway.EphemeralLeaseBinding
	err := st.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		lease, err := q.GetEphemeralLeaseByInstance(ctx, sqlc.GetEphemeralLeaseByInstanceParams{
			TenantID:   tenantID,
			InstanceID: instanceID,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		b := &gateway.EphemeralLeaseBinding{
			OwnerKind:  lease.OwnerKind,
			OwnerRefID: lease.OwnerRefID,
		}
		if lease.OwnerKind == domain.EphemeralOwnerRuntimeVerification {
			sess, err := q.GetLatestReplaySessionByRun(ctx, sqlc.GetLatestReplaySessionByRunParams{
				TenantID:          tenantID,
				VerificationRunID: lease.OwnerRefID,
			})
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			if err == nil {
				b.FixtureDigest = sess.FixtureDigest
			}
		}
		if lease.OwnerKind == domain.EphemeralOwnerAgentEval {
			row, err := q.ResolveEvalTrialGatewayBinding(ctx, sqlc.ResolveEvalTrialGatewayBindingParams{
				TenantID: tenantID,
				ID:       lease.OwnerRefID,
			})
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			if err == nil {
				b.TrialID = row.TrialID
				b.RunID = row.RunID
				b.SuiteID = row.SuiteID
				b.RouteGroupID = row.RouteGroupID
				b.RequestedModel = row.RequestedModel
				b.EvalApprovalID = row.EvalApprovalID.String
				b.EvalApprovalPlugin = row.ApprovalPluginID
				b.EvalApprovalDigest = row.EvalApprovalDigest
				b.EvalApprovalActive = row.ApprovalActive.Valid && row.ApprovalActive.Bool
				b.CaptureEnabled = row.CaptureEnabled
				b.EvalCaptureEpoch = row.CaptureEpoch
			}
		}
		out = b
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("resolve ephemeral lease %s: %w", instanceID, err)
	}
	return out, nil
}

func seedComprehensiveEphemeralLeaseDB(now time.Time) *ephemeralLeaseFakeDB {
	db := newEphemeralLeaseFakeDB()
	ts := func(t time.Time) pgtype.Timestamptz { return pgtype.Timestamptz{Time: t, Valid: true} }
	const tnt = "tnt_1"
	const otherTnt = "tnt_other"
	const digestOK = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const digestOld = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	const fixtureOld = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
	const fixtureLatest = "sha256:2222222222222222222222222222222222222222222222222222222222222222"
	const fixtureOtherTnt = "sha256:9999999999999999999999999999999999999999999999999999999999999999"

	for _, spec := range []struct {
		id        string
		state     string
		expiresAt time.Time
	}{
		{id: "ins_rv_active", state: "active", expiresAt: now.Add(time.Hour)},
		{id: "ins_rv_expired", state: "active", expiresAt: now.Add(-time.Hour)},
		{id: "ins_rv_deleting", state: "deleting", expiresAt: now.Add(-10 * time.Minute)},
		{id: "ins_rv_purged", state: "purged", expiresAt: now.Add(-20 * time.Minute)},
		{id: "ins_rv_cleanup_required", state: "cleanup_required", expiresAt: now.Add(-30 * time.Minute)},
	} {
		db.leases[fakeTenantKey{tenantID: tnt, id: spec.id}] = sqlc.EphemeralInstanceLease{
			ID:         "epl_" + spec.id,
			TenantID:   tnt,
			InstanceID: spec.id,
			OwnerKind:  domain.EphemeralOwnerRuntimeVerification,
			OwnerRefID: "ver_1",
			State:      spec.state,
			ExpiresAt:  ts(spec.expiresAt),
		}
	}
	db.replaySessions = append(db.replaySessions,
		sqlc.ReplayVerificationSession{
			VerificationRunID: "ver_1",
			InstanceCertID:    "cert_old",
			TenantID:          tnt,
			FixtureDigest:     fixtureOld,
			UpdatedAt:         ts(now.Add(-5 * time.Minute)),
		},
		sqlc.ReplayVerificationSession{
			VerificationRunID: "ver_1",
			InstanceCertID:    "cert_latest",
			TenantID:          tnt,
			FixtureDigest:     fixtureLatest,
			UpdatedAt:         ts(now.Add(-1 * time.Minute)),
		},
		sqlc.ReplayVerificationSession{
			VerificationRunID: "ver_1",
			InstanceCertID:    "cert_other_tnt",
			TenantID:          otherTnt,
			FixtureDigest:     fixtureOtherTnt,
			UpdatedAt:         ts(now),
		},
	)

	db.leases[fakeTenantKey{tenantID: tnt, id: "ins_rv_no_session"}] = sqlc.EphemeralInstanceLease{
		ID:         "epl_rv_no_session",
		TenantID:   tnt,
		InstanceID: "ins_rv_no_session",
		OwnerKind:  domain.EphemeralOwnerRuntimeVerification,
		OwnerRefID: "ver_missing",
		State:      "active",
		ExpiresAt:  ts(now.Add(time.Hour)),
	}

	db.evalSuites[fakeTenantKey{tenantID: tnt, id: "evs_1"}] = fakeEvalSuite{
		SuiteID:        "evs_1",
		TenantID:       tnt,
		CaptureEnabled: true,
		CaptureEpoch:   7,
	}
	db.evalSuites[fakeTenantKey{tenantID: tnt, id: "evs_no_capture"}] = fakeEvalSuite{
		SuiteID:        "evs_no_capture",
		TenantID:       tnt,
		CaptureEnabled: false,
		CaptureEpoch:   3,
	}
	db.plugins[fakeTenantKey{tenantID: tnt, id: "plg_active"}] = fakeGatewayPlugin{
		ID:            "plg_active",
		TenantID:      tnt,
		Status:        "active",
		PackageDigest: digestOK,
	}
	db.plugins[fakeTenantKey{tenantID: tnt, id: "plg_disabled"}] = fakeGatewayPlugin{
		ID:            "plg_disabled",
		TenantID:      tnt,
		Status:        "disabled",
		PackageDigest: digestOK,
	}
	db.plugins[fakeTenantKey{tenantID: tnt, id: "plg_digest_mismatch"}] = fakeGatewayPlugin{
		ID:            "plg_digest_mismatch",
		TenantID:      tnt,
		Status:        "active",
		PackageDigest: digestOld,
	}

	db.approvals[fakeTenantKey{tenantID: tnt, id: "pea_active"}] = fakePluginEvalApproval{
		ID:              "pea_active",
		TenantID:        tnt,
		PluginID:        "plg_active",
		IntegrityDigest: digestOK,
	}
	db.approvals[fakeTenantKey{tenantID: tnt, id: "pea_revoked"}] = fakePluginEvalApproval{
		ID:              "pea_revoked",
		TenantID:        tnt,
		PluginID:        "plg_active",
		IntegrityDigest: digestOK,
		RevokedAt:       pgtype.Timestamptz{Time: now.Add(-time.Minute), Valid: true},
	}
	db.approvals[fakeTenantKey{tenantID: tnt, id: "pea_plugin_disabled"}] = fakePluginEvalApproval{
		ID:              "pea_plugin_disabled",
		TenantID:        tnt,
		PluginID:        "plg_disabled",
		IntegrityDigest: digestOK,
	}
	db.approvals[fakeTenantKey{tenantID: tnt, id: "pea_pkg_digest_mismatch"}] = fakePluginEvalApproval{
		ID:              "pea_pkg_digest_mismatch",
		TenantID:        tnt,
		PluginID:        "plg_digest_mismatch",
		IntegrityDigest: digestOK,
	}
	db.approvals[fakeTenantKey{tenantID: tnt, id: "pea_approval_digest_mismatch"}] = fakePluginEvalApproval{
		ID:              "pea_approval_digest_mismatch",
		TenantID:        tnt,
		PluginID:        "plg_active",
		IntegrityDigest: digestOld,
	}
	db.approvals[fakeTenantKey{tenantID: tnt, id: "pea_missing_plugin"}] = fakePluginEvalApproval{
		ID:              "pea_missing_plugin",
		TenantID:        tnt,
		PluginID:        "plg_does_not_exist",
		IntegrityDigest: digestOK,
	}

	addEvalCase := func(instanceID, leaseState string, expiresAt time.Time, trial fakeEvalTrial) {
		db.leases[fakeTenantKey{tenantID: tnt, id: instanceID}] = sqlc.EphemeralInstanceLease{
			ID:         "epl_" + instanceID,
			TenantID:   tnt,
			InstanceID: instanceID,
			OwnerKind:  domain.EphemeralOwnerAgentEval,
			OwnerRefID: trial.TrialID,
			State:      leaseState,
			ExpiresAt:  ts(expiresAt),
		}
		db.evalTrials[fakeTenantKey{tenantID: tnt, id: trial.TrialID}] = trial
	}

	addEvalCase("ins_eval_active", "active", now.Add(time.Hour), fakeEvalTrial{
		TrialID:            "evt_active",
		TenantID:           tnt,
		RunID:              "evr_1",
		SuiteID:            "evs_1",
		RouteGroupID:       "rg_1",
		RequestedModel:     "claude-sonnet-4-6",
		EvalApprovalID:     pgtype.Text{String: "pea_active", Valid: true},
		EvalApprovalDigest: digestOK,
	})
	db.leases[fakeTenantKey{tenantID: tnt, id: "ins_eval_expired_lease"}] = sqlc.EphemeralInstanceLease{
		ID:         "epl_eval_expired_lease",
		TenantID:   tnt,
		InstanceID: "ins_eval_expired_lease",
		OwnerKind:  domain.EphemeralOwnerAgentEval,
		OwnerRefID: "evt_active",
		State:      "deleting",
		ExpiresAt:  ts(now.Add(-time.Hour)),
	}

	addEvalCase("ins_eval_revoked", "active", now.Add(time.Hour), fakeEvalTrial{
		TrialID:            "evt_revoked",
		TenantID:           tnt,
		RunID:              "evr_1",
		SuiteID:            "evs_1",
		RouteGroupID:       "rg_1",
		RequestedModel:     "gpt-5",
		EvalApprovalID:     pgtype.Text{String: "pea_revoked", Valid: true},
		EvalApprovalDigest: digestOK,
	})
	addEvalCase("ins_eval_plugin_disabled", "active", now.Add(time.Hour), fakeEvalTrial{
		TrialID:            "evt_plugin_disabled",
		TenantID:           tnt,
		RunID:              "evr_1",
		SuiteID:            "evs_1",
		RouteGroupID:       "rg_1",
		RequestedModel:     "gpt-5",
		EvalApprovalID:     pgtype.Text{String: "pea_plugin_disabled", Valid: true},
		EvalApprovalDigest: digestOK,
	})
	addEvalCase("ins_eval_pkg_digest_mismatch", "active", now.Add(time.Hour), fakeEvalTrial{
		TrialID:            "evt_pkg_digest_mismatch",
		TenantID:           tnt,
		RunID:              "evr_1",
		SuiteID:            "evs_1",
		RouteGroupID:       "rg_1",
		RequestedModel:     "gpt-5",
		EvalApprovalID:     pgtype.Text{String: "pea_pkg_digest_mismatch", Valid: true},
		EvalApprovalDigest: digestOK,
	})
	addEvalCase("ins_eval_approval_digest_mismatch", "active", now.Add(time.Hour), fakeEvalTrial{
		TrialID:            "evt_approval_digest_mismatch",
		TenantID:           tnt,
		RunID:              "evr_1",
		SuiteID:            "evs_1",
		RouteGroupID:       "rg_1",
		RequestedModel:     "gpt-5",
		EvalApprovalID:     pgtype.Text{String: "pea_approval_digest_mismatch", Valid: true},
		EvalApprovalDigest: digestOK,
	})
	addEvalCase("ins_eval_missing_approval", "active", now.Add(time.Hour), fakeEvalTrial{
		TrialID:            "evt_missing_approval",
		TenantID:           tnt,
		RunID:              "evr_1",
		SuiteID:            "evs_no_capture",
		RouteGroupID:       "rg_2",
		RequestedModel:     "gpt-5",
		EvalApprovalID:     pgtype.Text{String: "pea_missing_row", Valid: true},
		EvalApprovalDigest: digestOK,
	})
	addEvalCase("ins_eval_missing_plugin", "active", now.Add(time.Hour), fakeEvalTrial{
		TrialID:            "evt_missing_plugin",
		TenantID:           tnt,
		RunID:              "evr_1",
		SuiteID:            "evs_1",
		RouteGroupID:       "rg_1",
		RequestedModel:     "gpt-5",
		EvalApprovalID:     pgtype.Text{String: "pea_missing_plugin", Valid: true},
		EvalApprovalDigest: digestOK,
	})
	addEvalCase("ins_eval_null_approval", "active", now.Add(time.Hour), fakeEvalTrial{
		TrialID:            "evt_null_approval",
		TenantID:           tnt,
		RunID:              "evr_1",
		SuiteID:            "evs_no_capture",
		RouteGroupID:       "rg_builtin",
		RequestedModel:     "gemini-2.5-pro",
		EvalApprovalID:     pgtype.Text{Valid: false},
		EvalApprovalDigest: "",
	})

	db.leases[fakeTenantKey{tenantID: tnt, id: "ins_eval_missing_trial"}] = sqlc.EphemeralInstanceLease{
		ID:         "epl_eval_missing_trial",
		TenantID:   tnt,
		InstanceID: "ins_eval_missing_trial",
		OwnerKind:  domain.EphemeralOwnerAgentEval,
		OwnerRefID: "evt_does_not_exist",
		State:      "active",
		ExpiresAt:  ts(now.Add(time.Hour)),
	}

	addEvalCase("ins_eval_missing_suite", "active", now.Add(time.Hour), fakeEvalTrial{
		TrialID:            "evt_missing_suite",
		TenantID:           tnt,
		RunID:              "evr_orphan",
		SuiteID:            "evs_does_not_exist",
		RouteGroupID:       "rg_1",
		RequestedModel:     "gpt-5",
		EvalApprovalID:     pgtype.Text{String: "pea_active", Valid: true},
		EvalApprovalDigest: digestOK,
	})

	db.leases[fakeTenantKey{tenantID: tnt, id: "ins_unknown_kind"}] = sqlc.EphemeralInstanceLease{
		ID:         "epl_unknown_kind",
		TenantID:   tnt,
		InstanceID: "ins_unknown_kind",
		OwnerKind:  "future_ephemeral_kind",
		OwnerRefID: "evt_active",
		State:      "active",
		ExpiresAt:  ts(now.Add(time.Hour)),
	}

	db.leases[fakeTenantKey{tenantID: otherTnt, id: "ins_other_tenant"}] = sqlc.EphemeralInstanceLease{
		ID:         "epl_other_tnt",
		TenantID:   otherTnt,
		InstanceID: "ins_other_tenant",
		OwnerKind:  domain.EphemeralOwnerRuntimeVerification,
		OwnerRefID: "ver_1",
		State:      "active",
		ExpiresAt:  ts(now.Add(time.Hour)),
	}

	return db
}

func TestDBEphemeralLeaseLookupAllStates(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	const tnt = "tnt_1"
	const digestOK = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const fixtureLatest = "sha256:2222222222222222222222222222222222222222222222222222222222222222"

	cases := []struct {
		name           string
		instanceID     string
		want           *gateway.EphemeralLeaseBinding
		expectCached   bool
		injectQueryErr error
		injectCommit   error
	}{
		{
			name:         "1_no_lease_durable_negative_cached",
			instanceID:   "ins_durable_1",
			want:         nil,
			expectCached: true,
		},
		{
			name:         "1b_cross_tenant_lease_invisible",
			instanceID:   "ins_other_tenant",
			want:         nil,
			expectCached: true,
		},
		{
			name:       "2a_rv_active_latest_session",
			instanceID: "ins_rv_active",
			want: &gateway.EphemeralLeaseBinding{
				OwnerKind:     domain.EphemeralOwnerRuntimeVerification,
				OwnerRefID:    "ver_1",
				FixtureDigest: fixtureLatest,
			},
		},
		{
			name:       "2b_rv_expired_not_cached_as_durable",
			instanceID: "ins_rv_expired",
			want: &gateway.EphemeralLeaseBinding{
				OwnerKind:     domain.EphemeralOwnerRuntimeVerification,
				OwnerRefID:    "ver_1",
				FixtureDigest: fixtureLatest,
			},
		},
		{
			name:       "2c_rv_deleting_not_cached_as_durable",
			instanceID: "ins_rv_deleting",
			want: &gateway.EphemeralLeaseBinding{
				OwnerKind:     domain.EphemeralOwnerRuntimeVerification,
				OwnerRefID:    "ver_1",
				FixtureDigest: fixtureLatest,
			},
		},
		{
			name:       "2d_rv_purged_not_cached_as_durable",
			instanceID: "ins_rv_purged",
			want: &gateway.EphemeralLeaseBinding{
				OwnerKind:     domain.EphemeralOwnerRuntimeVerification,
				OwnerRefID:    "ver_1",
				FixtureDigest: fixtureLatest,
			},
		},
		{
			name:       "2e_rv_cleanup_required_not_cached_as_durable",
			instanceID: "ins_rv_cleanup_required",
			want: &gateway.EphemeralLeaseBinding{
				OwnerKind:     domain.EphemeralOwnerRuntimeVerification,
				OwnerRefID:    "ver_1",
				FixtureDigest: fixtureLatest,
			},
		},
		{
			name:       "3_rv_missing_session",
			instanceID: "ins_rv_no_session",
			want: &gateway.EphemeralLeaseBinding{
				OwnerKind:     domain.EphemeralOwnerRuntimeVerification,
				OwnerRefID:    "ver_missing",
				FixtureDigest: "",
			},
		},
		{
			name:       "4a_eval_active_approval",
			instanceID: "ins_eval_active",
			want: &gateway.EphemeralLeaseBinding{
				OwnerKind:          domain.EphemeralOwnerAgentEval,
				OwnerRefID:         "evt_active",
				TrialID:            "evt_active",
				RunID:              "evr_1",
				SuiteID:            "evs_1",
				RouteGroupID:       "rg_1",
				RequestedModel:     "claude-sonnet-4-6",
				EvalApprovalID:     "pea_active",
				EvalApprovalPlugin: "plg_active",
				EvalApprovalDigest: digestOK,
				EvalApprovalActive: true,
				CaptureEnabled:     true,
				EvalCaptureEpoch:   7,
			},
		},
		{
			name:       "4b_eval_expired_deleting_lease_not_cached_as_durable",
			instanceID: "ins_eval_expired_lease",
			want: &gateway.EphemeralLeaseBinding{
				OwnerKind:          domain.EphemeralOwnerAgentEval,
				OwnerRefID:         "evt_active",
				TrialID:            "evt_active",
				RunID:              "evr_1",
				SuiteID:            "evs_1",
				RouteGroupID:       "rg_1",
				RequestedModel:     "claude-sonnet-4-6",
				EvalApprovalID:     "pea_active",
				EvalApprovalPlugin: "plg_active",
				EvalApprovalDigest: digestOK,
				EvalApprovalActive: true,
				CaptureEnabled:     true,
				EvalCaptureEpoch:   7,
			},
		},
		{
			name:       "5a_eval_revoked_approval",
			instanceID: "ins_eval_revoked",
			want: &gateway.EphemeralLeaseBinding{
				OwnerKind:          domain.EphemeralOwnerAgentEval,
				OwnerRefID:         "evt_revoked",
				TrialID:            "evt_revoked",
				RunID:              "evr_1",
				SuiteID:            "evs_1",
				RouteGroupID:       "rg_1",
				RequestedModel:     "gpt-5",
				EvalApprovalID:     "pea_revoked",
				EvalApprovalPlugin: "plg_active",
				EvalApprovalDigest: digestOK,
				EvalApprovalActive: false,
				CaptureEnabled:     true,
				EvalCaptureEpoch:   7,
			},
		},
		{
			name:       "5b_eval_plugin_disabled",
			instanceID: "ins_eval_plugin_disabled",
			want: &gateway.EphemeralLeaseBinding{
				OwnerKind:          domain.EphemeralOwnerAgentEval,
				OwnerRefID:         "evt_plugin_disabled",
				TrialID:            "evt_plugin_disabled",
				RunID:              "evr_1",
				SuiteID:            "evs_1",
				RouteGroupID:       "rg_1",
				RequestedModel:     "gpt-5",
				EvalApprovalID:     "pea_plugin_disabled",
				EvalApprovalPlugin: "plg_disabled",
				EvalApprovalDigest: digestOK,
				EvalApprovalActive: false,
				CaptureEnabled:     true,
				EvalCaptureEpoch:   7,
			},
		},
		{
			name:       "5c_eval_plugin_package_digest_mismatch",
			instanceID: "ins_eval_pkg_digest_mismatch",
			want: &gateway.EphemeralLeaseBinding{
				OwnerKind:          domain.EphemeralOwnerAgentEval,
				OwnerRefID:         "evt_pkg_digest_mismatch",
				TrialID:            "evt_pkg_digest_mismatch",
				RunID:              "evr_1",
				SuiteID:            "evs_1",
				RouteGroupID:       "rg_1",
				RequestedModel:     "gpt-5",
				EvalApprovalID:     "pea_pkg_digest_mismatch",
				EvalApprovalPlugin: "plg_digest_mismatch",
				EvalApprovalDigest: digestOK,
				EvalApprovalActive: false,
				CaptureEnabled:     true,
				EvalCaptureEpoch:   7,
			},
		},
		{
			name:       "5d_eval_approval_integrity_digest_mismatch",
			instanceID: "ins_eval_approval_digest_mismatch",
			want: &gateway.EphemeralLeaseBinding{
				OwnerKind:          domain.EphemeralOwnerAgentEval,
				OwnerRefID:         "evt_approval_digest_mismatch",
				TrialID:            "evt_approval_digest_mismatch",
				RunID:              "evr_1",
				SuiteID:            "evs_1",
				RouteGroupID:       "rg_1",
				RequestedModel:     "gpt-5",
				EvalApprovalID:     "pea_approval_digest_mismatch",
				EvalApprovalPlugin: "plg_active",
				EvalApprovalDigest: digestOK,
				EvalApprovalActive: false,
				CaptureEnabled:     true,
				EvalCaptureEpoch:   7,
			},
		},
		{
			name:       "5e_eval_missing_approval_row_preserves_approval_id",
			instanceID: "ins_eval_missing_approval",
			want: &gateway.EphemeralLeaseBinding{
				OwnerKind:          domain.EphemeralOwnerAgentEval,
				OwnerRefID:         "evt_missing_approval",
				TrialID:            "evt_missing_approval",
				RunID:              "evr_1",
				SuiteID:            "evs_no_capture",
				RouteGroupID:       "rg_2",
				RequestedModel:     "gpt-5",
				EvalApprovalID:     "pea_missing_row",
				EvalApprovalPlugin: "",
				EvalApprovalDigest: digestOK,
				EvalApprovalActive: false,
				CaptureEnabled:     false,
				EvalCaptureEpoch:   3,
			},
		},
		{
			name:       "5f_eval_missing_plugin_row_preserves_approval_id",
			instanceID: "ins_eval_missing_plugin",
			want: &gateway.EphemeralLeaseBinding{
				OwnerKind:          domain.EphemeralOwnerAgentEval,
				OwnerRefID:         "evt_missing_plugin",
				TrialID:            "evt_missing_plugin",
				RunID:              "evr_1",
				SuiteID:            "evs_1",
				RouteGroupID:       "rg_1",
				RequestedModel:     "gpt-5",
				EvalApprovalID:     "pea_missing_plugin",
				EvalApprovalPlugin: "plg_does_not_exist",
				EvalApprovalDigest: digestOK,
				EvalApprovalActive: false,
				CaptureEnabled:     true,
				EvalCaptureEpoch:   7,
			},
		},
		{
			name:       "5g_eval_null_approval_id",
			instanceID: "ins_eval_null_approval",
			want: &gateway.EphemeralLeaseBinding{
				OwnerKind:          domain.EphemeralOwnerAgentEval,
				OwnerRefID:         "evt_null_approval",
				TrialID:            "evt_null_approval",
				RunID:              "evr_1",
				SuiteID:            "evs_no_capture",
				RouteGroupID:       "rg_builtin",
				RequestedModel:     "gemini-2.5-pro",
				EvalApprovalID:     "",
				EvalApprovalPlugin: "",
				EvalApprovalDigest: "",
				EvalApprovalActive: false,
				CaptureEnabled:     false,
				EvalCaptureEpoch:   3,
			},
		},
		{
			name:       "6a_eval_missing_trial",
			instanceID: "ins_eval_missing_trial",
			want: &gateway.EphemeralLeaseBinding{
				OwnerKind:  domain.EphemeralOwnerAgentEval,
				OwnerRefID: "evt_does_not_exist",
			},
		},
		{
			name:       "6b_eval_missing_suite_inner_join_nullifies_ev",
			instanceID: "ins_eval_missing_suite",
			want: &gateway.EphemeralLeaseBinding{
				OwnerKind:  domain.EphemeralOwnerAgentEval,
				OwnerRefID: "evt_missing_suite",
			},
		},
		{
			name:       "7_unknown_owner_kind",
			instanceID: "ins_unknown_kind",
			want: &gateway.EphemeralLeaseBinding{
				OwnerKind:  "future_ephemeral_kind",
				OwnerRefID: "evt_active",
			},
		},
		{
			name:           "8a_db_query_error_propagates",
			instanceID:     "ins_eval_active",
			injectQueryErr: errors.New("connection reset by peer"),
		},
		{
			name:         "8b_db_commit_error_propagates",
			instanceID:   "ins_eval_active",
			injectCommit: errors.New("commit timeout"),
		},
	}

	storeModes := []struct {
		name      string
		wantBatch bool
		makeStore func(db *ephemeralLeaseFakeDB, commitErr error) (Store, *ephemeralLeaseBaseStore)
	}{
		{
			name:      "WithScopeReadBatch",
			wantBatch: true,
			makeStore: func(db *ephemeralLeaseFakeDB, commitErr error) (Store, *ephemeralLeaseBaseStore) {
				st := &ephemeralLeaseBatchStore{
					ephemeralLeaseBaseStore: ephemeralLeaseBaseStore{db: db, commitErr: commitErr},
				}
				return st, &st.ephemeralLeaseBaseStore
			},
		},
		{
			name:      "FallbackWithScope",
			wantBatch: false,
			makeStore: func(db *ephemeralLeaseFakeDB, commitErr error) (Store, *ephemeralLeaseBaseStore) {
				st := &ephemeralLeaseFallbackStore{
					ephemeralLeaseBaseStore: ephemeralLeaseBaseStore{db: db, commitErr: commitErr},
				}
				return st, &st.ephemeralLeaseBaseStore
			},
		},
	}

	for _, mode := range storeModes {
		t.Run(mode.name, func(t *testing.T) {
			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					db := seedComprehensiveEphemeralLeaseDB(now)
					db.queryErr = tc.injectQueryErr

					legacyStore := &ephemeralLeaseFallbackStore{
						ephemeralLeaseBaseStore: ephemeralLeaseBaseStore{db: db, commitErr: tc.injectCommit},
					}
					legacyGot, legacyErr := legacyLookupEphemeralLeaseDB(t.Context(), legacyStore, tnt, tc.instanceID)

					db.queries.Store(0)
					db.recordedNames = nil

					st, base := mode.makeStore(db, tc.injectCommit)
					resolver := NewDBEphemeralLeaseResolver(st).
						WithDurableCache(2*time.Minute, 16).
						WithClock(func() time.Time { return now })

					got, err := resolver.ResolveEphemeralLease(t.Context(), tnt, tc.instanceID)

					if tc.injectQueryErr != nil || tc.injectCommit != nil {
						if err == nil {
							t.Fatalf("expected error, got nil (binding=%+v)", got)
						}
						if legacyErr == nil {
							t.Fatalf("expected legacy error parity, got nil")
						}
						if got != nil {
							t.Fatalf("expected nil binding on error, got %+v", got)
						}
						if stats := resolver.CacheStats(); stats.CachedDurableEntries != 0 {
							t.Fatalf("DB error must never populate durable cache, got %+v", stats)
						}
						return
					}

					if err != nil {
						t.Fatalf("unexpected error: %v", err)
					}
					if legacyErr != nil {
						t.Fatalf("unexpected legacy error: %v", legacyErr)
					}
					if !reflect.DeepEqual(got, tc.want) {
						t.Fatalf("binding mismatch:\ngot:  %#v\nwant: %#v", got, tc.want)
					}
					if !reflect.DeepEqual(got, legacyGot) {
						t.Fatalf("parity mismatch vs legacy 2-query lookup:\nnew:    %#v\nlegacy: %#v", got, legacyGot)
					}

					if q := db.queries.Load(); q != 1 {
						t.Fatalf("expected exactly 1 SQL query, got %d (%v)", q, db.recordedNames)
					}
					if mode.wantBatch {
						if base.batchCalls.Load() != 1 || base.withScopeCalls.Load() != 0 {
							t.Fatalf("expected batchCalls=1 withScopeCalls=0, got batch=%d withScope=%d", base.batchCalls.Load(), base.withScopeCalls.Load())
						}
						if len(base.batchScopes) != 1 || base.batchScopes[0].TenantID != tnt || !base.batchScopes[0].ReadOnly || base.batchScopes[0].Platform {
							t.Fatalf("unexpected batch scope: %+v", base.batchScopes)
						}
					} else {
						if base.withScopeCalls.Load() != 1 || base.batchCalls.Load() != 0 {
							t.Fatalf("expected withScopeCalls=1 batchCalls=0, got withScope=%d batch=%d", base.withScopeCalls.Load(), base.batchCalls.Load())
						}
						if len(base.withScopeScopes) != 1 || base.withScopeScopes[0].TenantID != tnt || !base.withScopeScopes[0].ReadOnly || base.withScopeScopes[0].Platform {
							t.Fatalf("unexpected fallback scope: %+v", base.withScopeScopes)
						}
					}

					got2, err := resolver.ResolveEphemeralLease(t.Context(), tnt, tc.instanceID)
					if err != nil {
						t.Fatalf("second lookup error: %v", err)
					}
					if !reflect.DeepEqual(got2, tc.want) {
						t.Fatalf("second lookup mismatch:\ngot:  %#v\nwant: %#v", got2, tc.want)
					}
					stats := resolver.CacheStats()
					if tc.expectCached {
						if db.queries.Load() != 1 {
							t.Fatalf("expected durable negative cache hit (1 total query), got %d", db.queries.Load())
						}
						if stats.DurableHits != 1 || stats.CachedDurableEntries != 1 {
							t.Fatalf("unexpected durable cache stats: %+v", stats)
						}
					} else {
						if db.queries.Load() != 2 {
							t.Fatalf("ephemeral lease must NEVER be cached as durable (want 2 queries), got %d", db.queries.Load())
						}
						if stats.CachedDurableEntries != 0 || stats.EphemeralLiveLookups != 2 {
							t.Fatalf("unexpected ephemeral cache stats: %+v", stats)
						}
					}
				})
			}
		})
	}
}

func TestDBEphemeralLeaseLiveRevocationAndErrNoRowsReplayIsolation(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	db := seedComprehensiveEphemeralLeaseDB(now)
	st := &ephemeralLeaseBatchStore{
		ephemeralLeaseBaseStore: ephemeralLeaseBaseStore{db: db},
	}
	resolver := NewDBEphemeralLeaseResolver(st).
		WithDurableCache(2*time.Minute, 16).
		WithClock(func() time.Time { return now })

	b1, err := resolver.ResolveEphemeralLease(t.Context(), "tnt_1", "ins_eval_active")
	if err != nil || b1 == nil || !b1.EvalApprovalActive {
		t.Fatalf("expected active eval binding, got b=%+v err=%v", b1, err)
	}

	bMiss, err := resolver.ResolveEphemeralLease(t.Context(), "tnt_1", "ins_durable_miss")
	if err != nil || bMiss != nil {
		t.Fatalf("expected nil binding on ErrNoRows, got b=%+v err=%v", bMiss, err)
	}

	db.mu.Lock()
	ap := db.approvals[fakeTenantKey{tenantID: "tnt_1", id: "pea_active"}]
	ap.RevokedAt = pgtype.Timestamptz{Time: now, Valid: true}
	db.approvals[fakeTenantKey{tenantID: "tnt_1", id: "pea_active"}] = ap
	db.mu.Unlock()

	b2, err := resolver.ResolveEphemeralLease(t.Context(), "tnt_1", "ins_eval_active")
	if err != nil || b2 == nil {
		t.Fatalf("expected binding after revocation, got b=%+v err=%v", b2, err)
	}
	if b2.EvalApprovalActive {
		t.Fatalf("revoked #31 approval must take effect immediately without caching, got %+v", b2)
	}
	if b2.EvalApprovalID != "pea_active" {
		t.Fatalf("expected EvalApprovalID preserved after revocation, got %q", b2.EvalApprovalID)
	}

	if gotBatch, gotRTTs := st.batchCalls.Load(), st.rtts.Load(); gotBatch != 3 || gotRTTs != 3 {
		t.Fatalf("expected 3 batch calls / 3 RTTs, got batch=%d rtts=%d", gotBatch, gotRTTs)
	}
}

func extractNamedSQLQuery(t *testing.T, relPath, queryName string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "store", "queries", relPath)) //nolint:gosec // test reads repo SQL query files
	if err != nil {
		t.Fatalf("read %s: %v", relPath, err)
	}
	marker := "-- name: " + queryName + " :"
	idx := strings.Index(string(raw), marker)
	if idx < 0 {
		t.Fatalf("query %q not found in %s", queryName, relPath)
	}
	rest := string(raw)[idx:]
	if next := strings.Index(rest[len(marker):], "\n-- name: "); next >= 0 {
		rest = rest[:len(marker)+next]
	}
	return strings.TrimSpace(rest)
}

func normalizeSQLWhitespace(s string) string {
	re := regexp.MustCompile(`\s+`)
	return strings.TrimSpace(re.ReplaceAllString(s, " "))
}

func TestDBEphemeralLeaseBindingSQLParity(t *testing.T) {
	joinedSQL := extractNamedSQLQuery(t, "ephemeral_and_fork.sql", "ResolveEphemeralLeaseBinding")
	getLeaseSQL := extractNamedSQLQuery(t, "ephemeral_and_fork.sql", "GetEphemeralLeaseByInstance")
	replaySQL := extractNamedSQLQuery(t, "replay_sessions.sql", "GetLatestReplaySessionByRun")
	evalSQL := extractNamedSQLQuery(t, "agent_eval.sql", "ResolveEvalTrialGatewayBinding")

	if !strings.Contains(getLeaseSQL, "SELECT * FROM ephemeral_instance_leases") ||
		!strings.Contains(getLeaseSQL, "WHERE tenant_id = $1 AND instance_id = $2;") {
		t.Fatalf("GetEphemeralLeaseByInstance was modified unexpectedly:\n%s", getLeaseSQL)
	}

	joinedNorm := normalizeSQLWhitespace(joinedSQL)
	for _, forbidden := range []string{
		"l.state",
		"state = 'active'",
		"expires_at",
	} {
		var codeLines []string
		for _, line := range strings.Split(joinedSQL, "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "--") {
				continue
			}
			codeLines = append(codeLines, line)
		}
		codeOnly := normalizeSQLWhitespace(strings.Join(codeLines, "\n"))
		if strings.Contains(strings.ToLower(codeOnly), strings.ToLower(forbidden)) {
			t.Fatalf("ResolveEphemeralLeaseBinding must NOT filter by %q (would cache expired/deleting leases as durable):\n%s", forbidden, codeOnly)
		}
	}

	for _, required := range []string{
		"FROM ephemeral_instance_leases l",
		"LEFT JOIN LATERAL (",
		") rs ON l.owner_kind = 'runtime_verification'",
		") ev ON l.owner_kind = 'agent_eval'",
		"WHERE l.tenant_id = sqlc.arg('tenant_id') AND l.instance_id = sqlc.arg('instance_id');",
	} {
		if !strings.Contains(joinedNorm, required) {
			t.Fatalf("ResolveEphemeralLeaseBinding missing required clause %q:\n%s", required, joinedNorm)
		}
	}

	replayNorm := normalizeSQLWhitespace(replaySQL)
	if !strings.Contains(replayNorm, "FROM replay_verification_sessions") || !strings.Contains(replayNorm, "ORDER BY updated_at DESC LIMIT 1") {
		t.Fatalf("unexpected GetLatestReplaySessionByRun baseline:\n%s", replayNorm)
	}
	for _, required := range []string{
		"FROM replay_verification_sessions r",
		"r.tenant_id = l.tenant_id",
		"r.verification_run_id = l.owner_ref_id",
		"ORDER BY r.updated_at DESC LIMIT 1",
	} {
		if !strings.Contains(joinedNorm, required) {
			t.Fatalf("ResolveEphemeralLeaseBinding missing replay_verification_sessions parity clause %q", required)
		}
	}

	approvalRE := regexp.MustCompile(`\([^\n]+?\)\s+AS\s+approval_active`)
	wantApprovalExpr := approvalRE.FindString(evalSQL)
	gotApprovalExpr := approvalRE.FindString(joinedSQL)
	if wantApprovalExpr == "" || gotApprovalExpr == "" {
		t.Fatalf("failed to extract approval_active expression: want=%q got=%q", wantApprovalExpr, gotApprovalExpr)
	}
	if normalizeSQLWhitespace(gotApprovalExpr) != normalizeSQLWhitespace(wantApprovalExpr) {
		t.Fatalf("approval_active expression drifted from ResolveEvalTrialGatewayBinding:\ngot:  %s\nwant: %s", gotApprovalExpr, wantApprovalExpr)
	}
	for _, required := range []string{
		"FROM eval_trials t JOIN eval_suites s ON s.tenant_id = t.tenant_id AND s.id = t.suite_id",
		"LEFT JOIN plugin_eval_approvals a ON a.tenant_id = t.tenant_id AND a.id = t.eval_approval_id",
		"LEFT JOIN model_gateway_provider_plugins p ON p.tenant_id = a.tenant_id AND p.id = a.plugin_id",
		"t.tenant_id = l.tenant_id AND t.id = l.owner_ref_id",
	} {
		if !strings.Contains(joinedNorm, required) {
			t.Fatalf("ResolveEphemeralLeaseBinding missing eval join parity clause %q", required)
		}
	}

	expectedCols := []string{
		"l.owner_kind",
		"l.owner_ref_id",
		"AS rs_found",
		"AS fixture_digest",
		"AS ev_found",
		"AS trial_id",
		"AS run_id",
		"AS suite_id",
		"AS route_group_id",
		"AS requested_model",
		"AS eval_approval_id",
		"AS eval_approval_digest",
		"AS approval_plugin_id",
		"AS approval_active",
		"AS capture_enabled",
		"AS capture_epoch",
	}
	for _, col := range expectedCols {
		if !strings.Contains(joinedNorm, col) {
			t.Fatalf("ResolveEphemeralLeaseBinding missing expected projection %q", col)
		}
	}
	rowType := reflect.TypeOf(sqlc.ResolveEphemeralLeaseBindingRow{})
	if rowType.NumField() != len(expectedCols) {
		t.Fatalf("sqlc.ResolveEphemeralLeaseBindingRow has %d fields, want %d", rowType.NumField(), len(expectedCols))
	}
}

func BenchmarkEphemeralLeaseLookup(b *testing.B) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	const tnt = "tnt_1"

	workloads := []struct {
		name       string
		instanceID string
		beforeTag  string
		afterTag   string
	}{
		{
			name:       "EphemeralEval",
			instanceID: "ins_eval_active",
			beforeTag:  "Before_WithScope_2Queries_4RTTs",
			afterTag:   "After_JoinedBatch_1Query_1RTT",
		},
		{
			name:       "EphemeralRuntimeVerification",
			instanceID: "ins_rv_active",
			beforeTag:  "Before_WithScope_2Queries_4RTTs",
			afterTag:   "After_JoinedBatch_1Query_1RTT",
		},
		{
			name:       "DurableColdMiss",
			instanceID: "ins_durable_cold",
			beforeTag:  "Before_WithScope_1Query_3RTTs",
			afterTag:   "After_JoinedBatch_1Query_1RTT",
		},
	}

	rtts := []struct {
		name  string
		delay time.Duration
	}{
		{name: "0msRTT", delay: 0},
		{name: "1msRTT", delay: time.Millisecond},
	}

	for _, wl := range workloads {
		b.Run(wl.name, func(b *testing.B) {
			for _, rtt := range rtts {
				b.Run(rtt.name, func(b *testing.B) {
					b.Run(wl.beforeTag, func(b *testing.B) {
						db := seedComprehensiveEphemeralLeaseDB(now)
						db.skipHistory = true
						st := &ephemeralLeaseFallbackStore{
							ephemeralLeaseBaseStore: ephemeralLeaseBaseStore{
								db:          db,
								rttDelay:    rtt.delay,
								skipHistory: true,
							},
						}
						ctx := b.Context()
						b.ResetTimer()
						for range b.N {
							if _, err := legacyLookupEphemeralLeaseDB(ctx, st, tnt, wl.instanceID); err != nil {
								b.Fatalf("legacy lookup: %v", err)
							}
						}
						b.StopTimer()
						b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
						b.ReportMetric(float64(st.batchCalls.Load())/float64(b.N), "batch_calls/op")
						if rtt.delay > 0 {
							b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "simulated_rtts/op")
						}
					})

					b.Run(wl.afterTag, func(b *testing.B) {
						db := seedComprehensiveEphemeralLeaseDB(now)
						db.skipHistory = true
						st := &ephemeralLeaseBatchStore{
							ephemeralLeaseBaseStore: ephemeralLeaseBaseStore{
								db:          db,
								rttDelay:    rtt.delay,
								skipHistory: true,
							},
						}
						resolver := NewDBEphemeralLeaseResolver(st).WithDurableCache(0, 0)
						ctx := b.Context()
						b.ResetTimer()
						for range b.N {
							if _, err := resolver.ResolveEphemeralLease(ctx, tnt, wl.instanceID); err != nil {
								b.Fatalf("joined batch lookup: %v", err)
							}
						}
						b.StopTimer()
						b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
						b.ReportMetric(float64(st.batchCalls.Load())/float64(b.N), "batch_calls/op")
						if rtt.delay > 0 {
							b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "simulated_rtts/op")
						}
					})
				})
			}
		})
	}
}
