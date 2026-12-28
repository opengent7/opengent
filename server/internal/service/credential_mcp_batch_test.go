package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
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
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

var errTestMCPBatchQueued = errors.New("test: mcp batch query queued")

type fakeMCPResolveDB struct {
	mu sync.Mutex

	callers     map[string]sqlc.GetInstanceCredentialIdentityRow
	servers     map[string]sqlc.McpServer
	assignments []sqlc.CapabilityAssignment
	overrides   []sqlc.InstanceCapability
	secrets     map[string]sqlc.Secret
	oauthTokens map[string]sqlc.McpOauthToken

	queryCounts  map[string]int
	rowsReturned atomic.Int64
	skipCounts   bool
	getSecretErr error
}

func newFakeMCPResolveDB() *fakeMCPResolveDB {
	return &fakeMCPResolveDB{
		callers:     map[string]sqlc.GetInstanceCredentialIdentityRow{},
		servers:     map[string]sqlc.McpServer{},
		secrets:     map[string]sqlc.Secret{},
		oauthTokens: map[string]sqlc.McpOauthToken{},
		queryCounts: map[string]int{},
	}
}

func (db *fakeMCPResolveDB) oauthKey(tenantID, mcpID, userID string) string {
	return tenantID + "|" + mcpID + "|" + userID
}

func (db *fakeMCPResolveDB) resetCounts() {
	db.mu.Lock()
	clear(db.queryCounts)
	db.mu.Unlock()
	db.rowsReturned.Store(0)
}

func (db *fakeMCPResolveDB) count(name string) int {
	db.mu.Lock()
	defer db.mu.Unlock()
	return db.queryCounts[name]
}

func (db *fakeMCPResolveDB) record(name string) {
	if db.skipCounts {
		return
	}
	db.queryCounts[name]++
}

func (db *fakeMCPResolveDB) Exec(_ context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	db.mu.Lock()
	defer db.mu.Unlock()
	if strings.Contains(query, "-- name: DeleteMCPOAuthToken ") {
		db.record("DeleteMCPOAuthToken")
		key := db.oauthKey(args[0].(string), args[1].(string), args[2].(string))
		if _, ok := db.oauthTokens[key]; ok {
			delete(db.oauthTokens, key)
			return pgconn.NewCommandTag("DELETE 1"), nil
		}
		return pgconn.NewCommandTag("DELETE 0"), nil
	}
	return pgconn.CommandTag{}, nil
}

func (db *fakeMCPResolveDB) Query(_ context.Context, query string, args ...any) (pgx.Rows, error) {
	db.mu.Lock()
	defer db.mu.Unlock()

	switch {
	case strings.Contains(query, "-- name: ListCapabilityAssignmentsForCapability "):
		db.record("ListCapabilityAssignmentsForCapability")
		tenantID := args[0].(string)
		capType := args[1].(string)
		capID := args[2].(string)
		projectID := args[3].(string)
		var out []sqlc.CapabilityAssignment
		for _, a := range db.assignments {
			if a.TenantID == tenantID && a.CapabilityType == capType && a.CapabilityID == capID &&
				(a.ProjectID == "" || a.ProjectID == projectID) {
				out = append(out, a)
			}
		}
		db.rowsReturned.Add(int64(len(out)))
		return &fakeMCPCapAssignmentRows{rows: out, idx: -1}, nil

	case strings.Contains(query, "-- name: ListCapabilityAssignments "):
		db.record("ListCapabilityAssignments")
		tenantID := args[0].(string)
		projectID := args[1].(string)
		var out []sqlc.CapabilityAssignment
		for _, a := range db.assignments {
			if a.TenantID == tenantID && (a.ProjectID == "" || a.ProjectID == projectID) {
				out = append(out, a)
			}
		}
		db.rowsReturned.Add(int64(len(out)))
		return &fakeMCPCapAssignmentRows{rows: out, idx: -1}, nil

	case strings.Contains(query, "-- name: ListInstanceCapabilityOverrides "):
		db.record("ListInstanceCapabilityOverrides")
		tenantID := args[0].(string)
		instanceID := args[1].(string)
		var out []sqlc.InstanceCapability
		for _, o := range db.overrides {
			if o.TenantID == tenantID && o.InstanceID == instanceID {
				out = append(out, o)
			}
		}
		db.rowsReturned.Add(int64(len(out)))
		return &fakeMCPInstanceCapRows{rows: out, idx: -1}, nil

	case strings.Contains(query, "-- name: ListSecretsByIDs "):
		db.record("ListSecretsByIDs")
		tenantID := args[0].(string)
		idList := args[1].([]string)
		var out []sqlc.Secret
		for _, id := range idList {
			if sec, ok := db.secrets[id]; ok && sec.TenantID == tenantID {
				out = append(out, sec)
			}
		}
		db.rowsReturned.Add(int64(len(out)))
		return &fakeMCPSecretRows{rows: out, idx: -1}, nil

	default:
		return nil, fmt.Errorf("unexpected Query: %s", query)
	}
}

func (db *fakeMCPResolveDB) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	db.mu.Lock()
	defer db.mu.Unlock()

	switch {
	case strings.Contains(query, "-- name: GetInstanceCredentialIdentity "):
		db.record("GetInstanceCredentialIdentity")
		id := args[0].(string)
		row, ok := db.callers[id]
		if !ok {
			return &fakeCredRow{err: pgx.ErrNoRows}
		}
		db.rowsReturned.Add(1)
		return &fakeCredRow{row: row}

	case strings.Contains(query, "-- name: GetMcpServer "):
		db.record("GetMcpServer")
		tenantID := args[0].(string)
		id := args[1].(string)
		row, ok := db.servers[id]
		if !ok || row.TenantID != tenantID {
			return &fakeMcpServerRow{err: pgx.ErrNoRows}
		}
		db.rowsReturned.Add(1)
		return &fakeMcpServerRow{row: row}

	case strings.Contains(query, "-- name: GetInstanceCapabilityOverride "):
		db.record("GetInstanceCapabilityOverride")
		tenantID := args[0].(string)
		instanceID := args[1].(string)
		capType := args[2].(string)
		capID := args[3].(string)
		for _, o := range db.overrides {
			if o.TenantID == tenantID && o.InstanceID == instanceID && o.CapabilityType == capType && o.CapabilityID == capID {
				db.rowsReturned.Add(1)
				return &fakeInstanceCapRow{row: o}
			}
		}
		return &fakeInstanceCapRow{err: pgx.ErrNoRows}

	case strings.Contains(query, "-- name: GetSecret "):
		db.record("GetSecret")
		if db.getSecretErr != nil {
			return &fakeSecretRow{err: db.getSecretErr}
		}
		tenantID := args[0].(string)
		id := args[1].(string)
		row, ok := db.secrets[id]
		if !ok || row.TenantID != tenantID {
			return &fakeSecretRow{err: pgx.ErrNoRows}
		}
		db.rowsReturned.Add(1)
		return &fakeSecretRow{row: row}

	case strings.Contains(query, "-- name: GetMCPOAuthToken "):
		db.record("GetMCPOAuthToken")
		key := db.oauthKey(args[0].(string), args[1].(string), args[2].(string))
		row, ok := db.oauthTokens[key]
		if !ok {
			return &fakeMCPOAuthTokenRow{err: pgx.ErrNoRows}
		}
		db.rowsReturned.Add(1)
		return &fakeMCPOAuthTokenRow{row: row}

	case strings.Contains(query, "-- name: UpsertMCPOAuthToken "):
		db.record("UpsertMCPOAuthToken")
		tok := sqlc.McpOauthToken{
			TenantID:        args[0].(string),
			McpServerID:     args[1].(string),
			UserID:          args[2].(string),
			AccessTokenEnc:  args[3].([]byte),
			RefreshTokenEnc: args[4].([]byte),
			TokenType:       args[5].(string),
			Scope:           args[6].(string),
			ExpiresAt:       args[7].(pgtype.Timestamptz),
			UpdatedAt:       ts(time.Now().UTC()),
		}
		key := db.oauthKey(tok.TenantID, tok.McpServerID, tok.UserID)
		if prev, ok := db.oauthTokens[key]; ok && len(tok.RefreshTokenEnc) == 0 {
			tok.RefreshTokenEnc = prev.RefreshTokenEnc
		}
		db.oauthTokens[key] = tok
		db.rowsReturned.Add(1)
		return &fakeMCPOAuthTokenRow{row: tok}

	default:
		return &fakeMcpServerRow{err: fmt.Errorf("unexpected QueryRow: %s", query)}
	}
}

type fakeMcpServerRow struct {
	row sqlc.McpServer
	err error
}

func (r *fakeMcpServerRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	*dest[0].(*string) = r.row.ID
	*dest[1].(*string) = r.row.TenantID
	*dest[2].(*string) = r.row.Scope
	*dest[3].(*string) = r.row.ProjectID
	*dest[4].(*string) = r.row.Name
	*dest[5].(*string) = r.row.Description
	*dest[6].(*string) = r.row.Kind
	*dest[7].(*[]byte) = r.row.Config
	*dest[8].(*[]string) = r.row.SecretIds
	*dest[9].(*[]string) = r.row.ApplicableAgents
	*dest[10].(*int32) = r.row.ConfigVersion
	*dest[11].(*string) = r.row.Status
	*dest[12].(*pgtype.Text) = r.row.CreatedBy
	*dest[13].(*pgtype.Timestamptz) = r.row.CreatedAt
	*dest[14].(*pgtype.Timestamptz) = r.row.UpdatedAt
	*dest[15].(*string) = r.row.ScanStatus
	*dest[16].(*[]byte) = r.row.ScanReport
	*dest[17].(*pgtype.Text) = r.row.ProjectRefID
	return nil
}

type fakeInstanceCapRow struct {
	row sqlc.InstanceCapability
	err error
}

func (r *fakeInstanceCapRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	*dest[0].(*string) = r.row.TenantID
	*dest[1].(*string) = r.row.InstanceID
	*dest[2].(*string) = r.row.CapabilityType
	*dest[3].(*string) = r.row.CapabilityID
	*dest[4].(*bool) = r.row.Enabled
	*dest[5].(*pgtype.Timestamptz) = r.row.CreatedAt
	*dest[6].(*pgtype.Timestamptz) = r.row.UpdatedAt
	return nil
}

type fakeSecretRow struct {
	row sqlc.Secret
	err error
}

func (r *fakeSecretRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	scanSecret(r.row, dest...)
	return nil
}

func scanSecret(row sqlc.Secret, dest ...any) {
	*dest[0].(*string) = row.ID
	*dest[1].(*string) = row.TenantID
	*dest[2].(*string) = row.Scope
	*dest[3].(*string) = row.ProjectID
	*dest[4].(*string) = row.OwnerID
	*dest[5].(*string) = row.Name
	*dest[6].(*string) = row.Type
	*dest[7].(*string) = row.EnvName
	*dest[8].(*string) = row.FileName
	*dest[9].(*string) = row.Description
	*dest[10].(*[]byte) = row.ValueEnc
	*dest[11].(*string) = row.Last4
	*dest[12].(*[]string) = row.AllowedProjectIds
	*dest[13].(*pgtype.Text) = row.CreatedBy
	*dest[14].(*pgtype.Timestamptz) = row.CreatedAt
	*dest[15].(*pgtype.Timestamptz) = row.UpdatedAt
	*dest[16].(*string) = row.Purpose
	*dest[17].(*int64) = row.ValueVersion
	*dest[18].(*pgtype.Text) = row.ProjectRefID
	*dest[19].(*string) = row.BoundDestination
	*dest[20].(*int16) = row.AadVersion
}

type fakeMCPOAuthTokenRow struct {
	row sqlc.McpOauthToken
	err error
}

func (r *fakeMCPOAuthTokenRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	*dest[0].(*string) = r.row.TenantID
	*dest[1].(*string) = r.row.McpServerID
	*dest[2].(*string) = r.row.UserID
	*dest[3].(*[]byte) = r.row.AccessTokenEnc
	*dest[4].(*[]byte) = r.row.RefreshTokenEnc
	*dest[5].(*string) = r.row.TokenType
	*dest[6].(*string) = r.row.Scope
	*dest[7].(*pgtype.Timestamptz) = r.row.ExpiresAt
	*dest[8].(*pgtype.Timestamptz) = r.row.CreatedAt
	*dest[9].(*pgtype.Timestamptz) = r.row.UpdatedAt
	return nil
}

type fakeMCPBaseRows struct {
	pgx.Rows
}

func (fakeMCPBaseRows) Close()                                       {}
func (fakeMCPBaseRows) Err() error                                   { return nil }
func (fakeMCPBaseRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (fakeMCPBaseRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (fakeMCPBaseRows) Values() ([]any, error)                       { return nil, nil }
func (fakeMCPBaseRows) RawValues() [][]byte                          { return nil }
func (fakeMCPBaseRows) Conn() *pgx.Conn                              { return nil }

type fakeMCPCapAssignmentRows struct {
	fakeMCPBaseRows
	rows []sqlc.CapabilityAssignment
	idx  int
}

func (r *fakeMCPCapAssignmentRows) Next() bool {
	r.idx++
	return r.idx < len(r.rows)
}

func (r *fakeMCPCapAssignmentRows) Scan(dest ...any) error {
	row := r.rows[r.idx]
	*dest[0].(*string) = row.TenantID
	*dest[1].(*string) = row.ProjectID
	*dest[2].(*string) = row.CapabilityType
	*dest[3].(*string) = row.CapabilityID
	*dest[4].(*string) = row.Mode
	*dest[5].(*pgtype.Timestamptz) = row.CreatedAt
	*dest[6].(*pgtype.Timestamptz) = row.UpdatedAt
	*dest[7].(*pgtype.Text) = row.ProjectRefID
	return nil
}

type fakeMCPInstanceCapRows struct {
	fakeMCPBaseRows
	rows []sqlc.InstanceCapability
	idx  int
}

func (r *fakeMCPInstanceCapRows) Next() bool {
	r.idx++
	return r.idx < len(r.rows)
}

func (r *fakeMCPInstanceCapRows) Scan(dest ...any) error {
	row := r.rows[r.idx]
	*dest[0].(*string) = row.TenantID
	*dest[1].(*string) = row.InstanceID
	*dest[2].(*string) = row.CapabilityType
	*dest[3].(*string) = row.CapabilityID
	*dest[4].(*bool) = row.Enabled
	*dest[5].(*pgtype.Timestamptz) = row.CreatedAt
	*dest[6].(*pgtype.Timestamptz) = row.UpdatedAt
	return nil
}

type fakeMCPSecretRows struct {
	fakeMCPBaseRows
	rows []sqlc.Secret
	idx  int
}

func (r *fakeMCPSecretRows) Next() bool {
	r.idx++
	return r.idx < len(r.rows)
}

func (r *fakeMCPSecretRows) Scan(dest ...any) error {
	scanSecret(r.rows[r.idx], dest...)
	return nil
}

type mcpCaptureDBTX struct {
	queued int
}

func (c *mcpCaptureDBTX) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	c.queued++
	return pgconn.CommandTag{}, errTestMCPBatchQueued
}

func (c *mcpCaptureDBTX) Query(context.Context, string, ...any) (pgx.Rows, error) {
	c.queued++
	return nil, errTestMCPBatchQueued
}

func (c *mcpCaptureDBTX) QueryRow(context.Context, string, ...any) pgx.Row {
	c.queued++
	return mcpCaptureRow{}
}

type mcpCaptureRow struct{}

func (mcpCaptureRow) Scan(...any) error { return errTestMCPBatchQueued }

type mcpCountingDBTX struct {
	db     sqlc.DBTX
	onCall func()
}

func (c *mcpCountingDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.onCall()
	return c.db.Exec(ctx, sql, args...)
}

func (c *mcpCountingDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.onCall()
	return c.db.Query(ctx, sql, args...)
}

func (c *mcpCountingDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.onCall()
	return c.db.QueryRow(ctx, sql, args...)
}

type mcpBatchStore struct {
	db *fakeMCPResolveDB

	tenantRTTs      atomic.Int64
	tenantQueries   atomic.Int64
	platformRTTs    atomic.Int64
	batchCalls      atomic.Int64
	withScopeCalls  atomic.Int64
	withScopeTxCall atomic.Int64

	mu                   sync.Mutex
	batchScopes          []store.Scope
	batchStepCount       []int
	skipHistory          bool
	commitErrOnBatchCall int64
	commitErr            error
}

func (s *mcpBatchStore) resetMetrics() {
	s.tenantRTTs.Store(0)
	s.tenantQueries.Store(0)
	s.platformRTTs.Store(0)
	s.batchCalls.Store(0)
	s.withScopeCalls.Store(0)
	s.withScopeTxCall.Store(0)
	s.mu.Lock()
	s.batchScopes = nil
	s.batchStepCount = nil
	s.mu.Unlock()
	s.db.resetCounts()
}

func (s *mcpBatchStore) WithTx(_ context.Context, fn func(q *sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *mcpBatchStore) WithScope(_ context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	s.withScopeCalls.Add(1)
	rtts := &s.tenantRTTs
	countQuery := true
	if scope.Platform {
		rtts = &s.platformRTTs
		countQuery = false
	}
	rtts.Add(1)
	err := fn(sqlc.New(&mcpCountingDBTX{
		db: s.db,
		onCall: func() {
			rtts.Add(1)
			if countQuery {
				s.tenantQueries.Add(1)
			}
		},
	}))
	rtts.Add(1)
	return err
}

func (s *mcpBatchStore) WithScopeTx(_ context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	s.withScopeTxCall.Add(1)
	rtts := &s.tenantRTTs
	if scope.Platform {
		rtts = &s.platformRTTs
	}
	rtts.Add(2)
	err := fn(sqlc.New(&mcpCountingDBTX{
		db:     s.db,
		onCall: func() { rtts.Add(1) },
	}), nil)
	rtts.Add(1)
	return err
}

func (s *mcpBatchStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *mcpBatchStore) WithScopeReadBatch(_ context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
	if len(steps) == 0 {
		return nil
	}
	scope.ReadOnly = true
	var callNum int64
	if !scope.Platform {
		callNum = s.batchCalls.Add(1)
		if !s.skipHistory {
			s.mu.Lock()
			s.batchScopes = append(s.batchScopes, scope)
			s.batchStepCount = append(s.batchStepCount, len(steps))
			s.mu.Unlock()
		}
	}

	capDB := &mcpCaptureDBTX{}
	capQ := sqlc.New(capDB)
	captured := make([]int, len(steps))
	totalQueued := 0
	for i, step := range steps {
		if step == nil {
			return fmt.Errorf("step %d is nil", i)
		}
		before := capDB.queued
		err := step(capQ)
		if err != nil && !errors.Is(err, errTestMCPBatchQueued) {
			return err
		}
		delta := capDB.queued - before
		if delta > 1 {
			return fmt.Errorf("step %d queued %d queries (max 1)", i, delta)
		}
		captured[i] = delta
		totalQueued += delta
	}
	if totalQueued == 0 {
		return nil
	}

	if scope.Platform {
		s.platformRTTs.Add(1)
	} else {
		s.tenantRTTs.Add(1)
	}

	replayCalls := 0
	repQ := sqlc.New(&mcpCountingDBTX{
		db: s.db,
		onCall: func() {
			replayCalls++
			if !scope.Platform {
				s.tenantQueries.Add(1)
			}
		},
	})
	for i, step := range steps {
		before := replayCalls
		if err := step(repQ); err != nil {
			return err
		}
		if consumed := replayCalls - before; consumed != captured[i] {
			return fmt.Errorf("step %d consumed %d queries on replay, want %d", i, consumed, captured[i])
		}
	}
	if !scope.Platform && s.commitErr != nil && callNum == s.commitErrOnBatchCall {
		return fmt.Errorf("commit tx: %w", s.commitErr)
	}
	return nil
}

type mcpFallbackStore struct {
	db                     *fakeMCPResolveDB
	withScopeCalls         atomic.Int64
	tenantScopeCalls       atomic.Int64
	tenantScopes           []store.Scope
	mu                     sync.Mutex
	commitErrOnTenantScope int64
	commitErr              error
}

func (s *mcpFallbackStore) WithTx(_ context.Context, fn func(q *sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *mcpFallbackStore) WithScope(_ context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	s.withScopeCalls.Add(1)
	var tenantCallNum int64
	if !scope.Platform {
		tenantCallNum = s.tenantScopeCalls.Add(1)
		s.mu.Lock()
		s.tenantScopes = append(s.tenantScopes, scope)
		s.mu.Unlock()
	}
	if err := fn(sqlc.New(s.db)); err != nil {
		return err
	}
	if !scope.Platform && s.commitErr != nil && tenantCallNum == s.commitErrOnTenantScope {
		return fmt.Errorf("commit tx: %w", s.commitErr)
	}
	return nil
}

func (s *mcpFallbackStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	return fn(sqlc.New(s.db), nil)
}

func (s *mcpFallbackStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func newTestMCPBox(t testing.TB) *secret.Box {
	t.Helper()
	box, err := secret.New(bytes.Repeat([]byte{0x3a}, 32))
	if err != nil {
		t.Fatalf("secret.New: %v", err)
	}
	return box
}

func mustMarshalMCPConfig(t testing.TB, cfg domain.MCPConfig) []byte {
	t.Helper()
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatalf("marshal mcp config: %v", err)
	}
	return raw
}

func makeActiveCaller(tenantID, projectID, userID, instID, serial string) sqlc.GetInstanceCredentialIdentityRow {
	return sqlc.GetInstanceCredentialIdentityRow{
		ID:               instID,
		TenantID:         tenantID,
		ProjectID:        projectID,
		OwnerID:          userID,
		State:            "running",
		TunnelCertSerial: serial,
		TenantStatus:     "active",
		ProjectStatus:    "active",
		UserStatus:       "active",
		MembershipStatus: "active",
		OwnerInProject:   true,
	}
}

func makeGatewayMCPServer(t testing.TB, tenantID, scope, projectID, mcpID, name string, cfg domain.MCPConfig) sqlc.McpServer {
	t.Helper()
	return sqlc.McpServer{
		ID:            mcpID,
		TenantID:      tenantID,
		Scope:         scope,
		ProjectID:     projectID,
		Name:          name,
		Kind:          "remote",
		Config:        mustMarshalMCPConfig(t, cfg),
		ConfigVersion: 3,
		Status:        domain.CapabilityActive,
	}
}

func sealTestSecret(t testing.TB, box *secret.Box, tenantID, secID, scope, projectID, typ, value string, allowedProjects []string) sqlc.Secret {
	t.Helper()
	enc, err := sealSecret(box, tenantID, secID, value)
	if err != nil {
		t.Fatalf("sealSecret(%s): %v", secID, err)
	}
	return sqlc.Secret{
		ID:                secID,
		TenantID:          tenantID,
		Scope:             scope,
		ProjectID:         projectID,
		Type:              typ,
		ValueEnc:          enc,
		AllowedProjectIds: allowedProjects,
		Purpose:           domain.SecretPurposeGeneral,
		AadVersion:        0,
	}
}

func runWithBothStores(t *testing.T, fn func(t *testing.T, mode string, st Store, batchSt *mcpBatchStore, db *fakeMCPResolveDB)) {
	t.Helper()
	for _, mode := range []string{"batch", "fallback"} {
		t.Run(mode, func(t *testing.T) {
			db := newFakeMCPResolveDB()
			if mode == "batch" {
				bs := &mcpBatchStore{db: db}
				fn(t, mode, bs, bs, db)
			} else {
				fs := &mcpFallbackStore{db: db}
				fn(t, mode, fs, nil, db)
			}
		})
	}
}

func TestResolveMCPAuthorizationMatrix(t *testing.T) {
	const (
		tenantID  = "tnt_auth_matrix"
		projectID = "prj_target"
		otherProj = "prj_other"
		userID    = "usr_owner"
		instID    = "ins_target"
		serial    = "serial-ok"
	)

	cases := []struct {
		name           string
		serverScope    string
		serverProjID   string
		serverKind     string
		serverStatus   string
		deliveryMode   string
		assignments    []sqlc.CapabilityAssignment
		override       *bool
		wantAllowed    bool
		wantAttrRemote bool
	}{
		{
			name:           "tenant_default_no_assignment_rows_enabled",
			serverScope:    "tenant",
			serverKind:     "remote",
			serverStatus:   domain.CapabilityActive,
			deliveryMode:   domain.MCPDeliveryGateway,
			wantAllowed:    true,
			wantAttrRemote: true,
		},
		{
			name:           "tenant_optional_no_project_no_override_disabled",
			serverScope:    "tenant",
			serverKind:     "remote",
			serverStatus:   domain.CapabilityActive,
			deliveryMode:   domain.MCPDeliveryGateway,
			assignments:    []sqlc.CapabilityAssignment{{TenantID: tenantID, ProjectID: "", CapabilityType: domain.CapabilityMCP, Mode: domain.ModeOptional}},
			wantAllowed:    false,
			wantAttrRemote: true,
		},
		{
			name:           "tenant_optional_no_project_override_true_enabled",
			serverScope:    "tenant",
			serverKind:     "remote",
			serverStatus:   domain.CapabilityActive,
			deliveryMode:   domain.MCPDeliveryGateway,
			assignments:    []sqlc.CapabilityAssignment{{TenantID: tenantID, ProjectID: "", CapabilityType: domain.CapabilityMCP, Mode: domain.ModeOptional}},
			override:       boolPtr(true),
			wantAllowed:    true,
			wantAttrRemote: true,
		},
		{
			name:           "tenant_optional_no_project_override_false_disabled",
			serverScope:    "tenant",
			serverKind:     "remote",
			serverStatus:   domain.CapabilityActive,
			deliveryMode:   domain.MCPDeliveryGateway,
			assignments:    []sqlc.CapabilityAssignment{{TenantID: tenantID, ProjectID: "", CapabilityType: domain.CapabilityMCP, Mode: domain.ModeOptional}},
			override:       boolPtr(false),
			wantAllowed:    false,
			wantAttrRemote: true,
		},
		{
			name:         "tenant_required_project_disabled_overrides_tenant",
			serverScope:  "tenant",
			serverKind:   "remote",
			serverStatus: domain.CapabilityActive,
			deliveryMode: domain.MCPDeliveryGateway,
			assignments: []sqlc.CapabilityAssignment{
				{TenantID: tenantID, ProjectID: "", CapabilityType: domain.CapabilityMCP, Mode: domain.ModeDefault},
				{TenantID: tenantID, ProjectID: projectID, CapabilityType: domain.CapabilityMCP, Mode: domain.ModeDisabled},
			},
			override:       boolPtr(true),
			wantAllowed:    false,
			wantAttrRemote: true,
		},
		{
			name:         "tenant_disabled_project_optional_override_true_enabled",
			serverScope:  "tenant",
			serverKind:   "remote",
			serverStatus: domain.CapabilityActive,
			deliveryMode: domain.MCPDeliveryGateway,
			assignments: []sqlc.CapabilityAssignment{
				{TenantID: tenantID, ProjectID: "", CapabilityType: domain.CapabilityMCP, Mode: domain.ModeDisabled},
				{TenantID: tenantID, ProjectID: projectID, CapabilityType: domain.CapabilityMCP, Mode: domain.ModeOptional},
			},
			override:       boolPtr(true),
			wantAllowed:    true,
			wantAttrRemote: true,
		},
		{
			name:           "tenant_enabled_instance_override_false_disabled",
			serverScope:    "tenant",
			serverKind:     "remote",
			serverStatus:   domain.CapabilityActive,
			deliveryMode:   domain.MCPDeliveryGateway,
			assignments:    []sqlc.CapabilityAssignment{{TenantID: tenantID, ProjectID: "", CapabilityType: domain.CapabilityMCP, Mode: domain.ModeDefault}},
			override:       boolPtr(false),
			wantAllowed:    false,
			wantAttrRemote: true,
		},
		{
			name:           "project_scoped_optional_no_override_disabled",
			serverScope:    "project",
			serverProjID:   projectID,
			serverKind:     "remote",
			serverStatus:   domain.CapabilityActive,
			deliveryMode:   domain.MCPDeliveryGateway,
			assignments:    []sqlc.CapabilityAssignment{{TenantID: tenantID, ProjectID: projectID, CapabilityType: domain.CapabilityMCP, Mode: domain.ModeOptional}},
			wantAllowed:    false,
			wantAttrRemote: true,
		},
		{
			name:           "project_scoped_optional_override_true_enabled",
			serverScope:    "project",
			serverProjID:   projectID,
			serverKind:     "remote",
			serverStatus:   domain.CapabilityActive,
			deliveryMode:   domain.MCPDeliveryGateway,
			assignments:    []sqlc.CapabilityAssignment{{TenantID: tenantID, ProjectID: projectID, CapabilityType: domain.CapabilityMCP, Mode: domain.ModeOptional}},
			override:       boolPtr(true),
			wantAllowed:    true,
			wantAttrRemote: true,
		},
		{
			name:           "project_scoped_other_project_disabled",
			serverScope:    "project",
			serverProjID:   otherProj,
			serverKind:     "remote",
			serverStatus:   domain.CapabilityActive,
			deliveryMode:   domain.MCPDeliveryGateway,
			override:       boolPtr(true),
			wantAllowed:    false,
			wantAttrRemote: true,
		},
		{
			name:           "inactive_server_denied_attribution_keeps_metadata",
			serverScope:    "tenant",
			serverKind:     "remote",
			serverStatus:   domain.CapabilityDisabled,
			deliveryMode:   domain.MCPDeliveryGateway,
			wantAllowed:    false,
			wantAttrRemote: true,
		},
		{
			name:           "direct_delivery_denied_attribution_keeps_metadata",
			serverScope:    "tenant",
			serverKind:     "remote",
			serverStatus:   domain.CapabilityActive,
			deliveryMode:   domain.MCPDeliveryDirect,
			wantAllowed:    false,
			wantAttrRemote: true,
		},
		{
			name:           "stdio_server_denied_attribution_keeps_metadata",
			serverScope:    "tenant",
			serverKind:     "stdio",
			serverStatus:   domain.CapabilityActive,
			deliveryMode:   domain.MCPDeliveryDirect,
			wantAllowed:    false,
			wantAttrRemote: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runWithBothStores(t, func(t *testing.T, mode string, st Store, batchSt *mcpBatchStore, db *fakeMCPResolveDB) {
				box := newTestMCPBox(t)
				mcpID := ids.New(ids.MCPServer)
				otherMCPID := ids.New(ids.MCPServer)
				secID := ids.New(ids.Secret)

				db.callers[instID] = makeActiveCaller(tenantID, projectID, userID, instID, serial)
				db.secrets[secID] = sealTestSecret(t, box, tenantID, secID, domain.SecretScopeTenant, "", domain.SecretTypeEnv, "top-secret-val", nil)

				var cfg domain.MCPConfig
				if tc.serverKind == "remote" {
					cfg = domain.MCPConfig{
						Remote: &domain.MCPRemote{
							URL:          "https://mcp.example.com/rpc",
							Transport:    "streamable-http",
							DeliveryMode: tc.deliveryMode,
							Headers:      []domain.MCPValue{{Name: "X-API-Key", SecretID: secID}},
						},
					}
				} else {
					cfg = domain.MCPConfig{
						Stdio: &domain.MCPStdio{Command: "npx"},
					}
				}

				srv := sqlc.McpServer{
					ID:            mcpID,
					TenantID:      tenantID,
					Scope:         tc.serverScope,
					ProjectID:     tc.serverProjID,
					Name:          "srv-" + tc.name,
					Kind:          tc.serverKind,
					Config:        mustMarshalMCPConfig(t, cfg),
					ConfigVersion: 7,
					Status:        tc.serverStatus,
				}
				db.servers[mcpID] = srv

				for _, a := range tc.assignments {
					a.CapabilityID = mcpID
					db.assignments = append(db.assignments, a)
				}
				db.assignments = append(db.assignments,
					sqlc.CapabilityAssignment{TenantID: tenantID, ProjectID: otherProj, CapabilityType: domain.CapabilityMCP, CapabilityID: mcpID, Mode: domain.ModeDisabled},
					sqlc.CapabilityAssignment{TenantID: tenantID, ProjectID: "", CapabilityType: domain.CapabilityMCP, CapabilityID: otherMCPID, Mode: domain.ModeOptional},
					sqlc.CapabilityAssignment{TenantID: tenantID, ProjectID: "", CapabilityType: domain.CapabilitySkill, CapabilityID: mcpID, Mode: domain.ModeOptional},
				)
				if tc.override != nil {
					db.overrides = append(db.overrides, sqlc.InstanceCapability{
						TenantID: tenantID, InstanceID: instID, CapabilityType: domain.CapabilityMCP, CapabilityID: mcpID, Enabled: *tc.override,
					})
				}
				db.overrides = append(db.overrides,
					sqlc.InstanceCapability{TenantID: tenantID, InstanceID: instID, CapabilityType: domain.CapabilityMCP, CapabilityID: otherMCPID, Enabled: true},
					sqlc.InstanceCapability{TenantID: tenantID, InstanceID: "ins_other", CapabilityType: domain.CapabilityMCP, CapabilityID: mcpID, Enabled: true},
				)

				svc := NewCredentialService(st, box)

				up, err := svc.ResolveMCP(t.Context(), instID, serial, mcpID)
				if tc.wantAllowed {
					if err != nil {
						t.Fatalf("ResolveMCP(%s): unexpected error %v", mode, err)
					}
					if len(up.Headers) != 1 || up.Headers[0].Value != "top-secret-val" {
						t.Fatalf("ResolveMCP(%s) headers = %+v, want decrypted secret", mode, up.Headers)
					}
					if batchSt != nil && batchSt.tenantRTTs.Load() != 2 {
						t.Fatalf("authorized ResolveMCP tenantRTTs = %d, want 2", batchSt.tenantRTTs.Load())
					}
				} else {
					if !errors.Is(err, gateway.ErrCredentialDenied) {
						t.Fatalf("ResolveMCP(%s) err = %v, want ErrCredentialDenied", mode, err)
					}
					if db.count("ListSecretsByIDs") != 0 || db.count("GetSecret") != 0 || db.count("GetMCPOAuthToken") != 0 {
						t.Fatalf("unauthorized ResolveMCP queried secrets/oauth: ListSecretsByIDs=%d GetSecret=%d GetMCPOAuthToken=%d",
							db.count("ListSecretsByIDs"), db.count("GetSecret"), db.count("GetMCPOAuthToken"))
					}
					if batchSt != nil && batchSt.tenantRTTs.Load() != 1 {
						t.Fatalf("unauthorized ResolveMCP tenantRTTs = %d, want 1", batchSt.tenantRTTs.Load())
					}
				}
				if db.count("ListCapabilityAssignments") != 0 || db.count("ListInstanceCapabilityOverrides") != 0 {
					t.Fatalf("ResolveMCP called full-scan query: ListCapabilityAssignments=%d ListInstanceCapabilityOverrides=%d",
						db.count("ListCapabilityAssignments"), db.count("ListInstanceCapabilityOverrides"))
				}

				if batchSt != nil {
					batchSt.resetMetrics()
				} else {
					db.resetCounts()
				}
				attr, aerr := svc.ResolveMCPAttribution(t.Context(), instID, serial, mcpID)
				if aerr != nil {
					t.Fatalf("ResolveMCPAttribution(%s): unexpected error %v", mode, aerr)
				}
				if attr.Authorized != tc.wantAllowed {
					t.Fatalf("ResolveMCPAttribution(%s).Authorized = %v, want %v", mode, attr.Authorized, tc.wantAllowed)
				}
				if attr.MCPServerName != srv.Name || attr.ConfigVersion != srv.ConfigVersion {
					t.Fatalf("ResolveMCPAttribution(%s) metadata = (%q, %d), want (%q, %d)",
						mode, attr.MCPServerName, attr.ConfigVersion, srv.Name, srv.ConfigVersion)
				}
				if tc.wantAttrRemote && attr.Transport != "streamable-http" {
					t.Fatalf("ResolveMCPAttribution(%s).Transport = %q, want streamable-http", mode, attr.Transport)
				}
				if db.count("ListSecretsByIDs") != 0 || db.count("GetSecret") != 0 || db.count("GetMCPOAuthToken") != 0 {
					t.Fatalf("ResolveMCPAttribution must never read secrets/oauth: ListSecretsByIDs=%d GetSecret=%d GetMCPOAuthToken=%d",
						db.count("ListSecretsByIDs"), db.count("GetSecret"), db.count("GetMCPOAuthToken"))
				}
				if db.count("ListCapabilityAssignments") != 0 || db.count("ListInstanceCapabilityOverrides") != 0 {
					t.Fatalf("ResolveMCPAttribution called full-scan query")
				}
				if batchSt != nil && batchSt.tenantRTTs.Load() != 1 {
					t.Fatalf("ResolveMCPAttribution tenantRTTs = %d, want 1", batchSt.tenantRTTs.Load())
				}
			})
		})
	}
}

func TestResolveMCPMissingServerParity(t *testing.T) {
	runWithBothStores(t, func(t *testing.T, mode string, st Store, batchSt *mcpBatchStore, db *fakeMCPResolveDB) {
		const (
			tenantID  = "tnt_missing"
			projectID = "prj_missing"
			userID    = "usr_missing"
			instID    = "ins_missing"
			serial    = "serial-missing"
		)
		mcpID := ids.New(ids.MCPServer)
		db.callers[instID] = makeActiveCaller(tenantID, projectID, userID, instID, serial)
		svc := NewCredentialService(st, newTestMCPBox(t))

		up, err := svc.ResolveMCP(t.Context(), instID, serial, mcpID)
		if !errors.Is(err, gateway.ErrCredentialDenied) {
			t.Fatalf("ResolveMCP(%s) missing server err = %v, want ErrCredentialDenied", mode, err)
		}
		if up.TenantID != tenantID || up.ProjectID != projectID || up.UserID != userID || up.MCPServerID != mcpID {
			t.Fatalf("ResolveMCP(%s) missing server up = %+v", mode, up)
		}
		if db.count("ListSecretsByIDs") != 0 || db.count("GetSecret") != 0 || db.count("GetMCPOAuthToken") != 0 {
			t.Fatalf("ResolveMCP missing server issued secret/oauth queries")
		}
		if batchSt != nil {
			if batchSt.tenantRTTs.Load() != 1 {
				t.Fatalf("ResolveMCP missing server tenantRTTs = %d, want 1", batchSt.tenantRTTs.Load())
			}
			batchSt.resetMetrics()
		} else {
			db.resetCounts()
		}

		attr, aerr := svc.ResolveMCPAttribution(t.Context(), instID, serial, mcpID)
		if aerr != nil {
			t.Fatalf("ResolveMCPAttribution(%s) missing server err = %v, want nil", mode, aerr)
		}
		if attr.Authorized || attr.MCPServerName != "" || attr.ConfigVersion != 0 || attr.Transport != "" {
			t.Fatalf("ResolveMCPAttribution(%s) missing server attr = %+v", mode, attr)
		}
		if attr.TenantID != tenantID || attr.ProjectID != projectID || attr.MCPServerID != mcpID {
			t.Fatalf("ResolveMCPAttribution(%s) missing server caller meta = %+v", mode, attr)
		}
		if db.count("ListSecretsByIDs") != 0 || db.count("GetSecret") != 0 || db.count("GetMCPOAuthToken") != 0 {
			t.Fatalf("ResolveMCPAttribution missing server issued secret/oauth queries")
		}
		if batchSt != nil && batchSt.tenantRTTs.Load() != 1 {
			t.Fatalf("ResolveMCPAttribution missing server tenantRTTs = %d, want 1", batchSt.tenantRTTs.Load())
		}
	})
}

func TestResolveMCPMethodCheckSkipsStage2(t *testing.T) {
	runWithBothStores(t, func(t *testing.T, mode string, st Store, batchSt *mcpBatchStore, db *fakeMCPResolveDB) {
		const (
			tenantID  = "tnt_method"
			projectID = "prj_method"
			userID    = "usr_method"
			instID    = "ins_method"
			serial    = "serial-method"
		)
		mcpID := ids.New(ids.MCPServer)
		secID := ids.New(ids.Secret)
		box := newTestMCPBox(t)

		db.callers[instID] = makeActiveCaller(tenantID, projectID, userID, instID, serial)
		db.secrets[secID] = sealTestSecret(t, box, tenantID, secID, domain.SecretScopeTenant, "", domain.SecretTypeEnv, "unused", nil)
		db.servers[mcpID] = makeGatewayMCPServer(t, tenantID, "tenant", "", mcpID, "method-srv", domain.MCPConfig{
			Remote: &domain.MCPRemote{
				URL:          "https://mcp.example.com/rpc",
				Transport:    "streamable-http",
				DeliveryMode: domain.MCPDeliveryGateway,
				Headers:      []domain.MCPValue{{Name: "Authorization", SecretID: secID, Prefix: "Bearer "}},
			},
		})
		svc := NewCredentialService(st, box)

		_, err := svc.ResolveMCPForMethod(t.Context(), instID, serial, mcpID, http.MethodPut, false)
		var methodErr *gateway.MCPMethodNotAllowedError
		if !errors.As(err, &methodErr) {
			t.Fatalf("ResolveMCPForMethod(%s) err = %v, want MCPMethodNotAllowedError", mode, err)
		}
		if db.count("ListSecretsByIDs") != 0 || db.count("GetMCPOAuthToken") != 0 {
			t.Fatalf("disallowed method must not run Stage 2")
		}
		if batchSt != nil && batchSt.tenantRTTs.Load() != 1 {
			t.Fatalf("disallowed method tenantRTTs = %d, want 1", batchSt.tenantRTTs.Load())
		}
	})
}

func TestResolveMCPNoSecretsNoOAuthSingleTenantRTT(t *testing.T) {
	runWithBothStores(t, func(t *testing.T, mode string, st Store, batchSt *mcpBatchStore, db *fakeMCPResolveDB) {
		const (
			tenantID  = "tnt_nosec"
			projectID = "prj_nosec"
			userID    = "usr_nosec"
			instID    = "ins_nosec"
			serial    = "serial-nosec"
		)
		mcpID := ids.New(ids.MCPServer)
		db.callers[instID] = makeActiveCaller(tenantID, projectID, userID, instID, serial)
		db.servers[mcpID] = makeGatewayMCPServer(t, tenantID, "tenant", "", mcpID, "static-mcp", domain.MCPConfig{
			Remote: &domain.MCPRemote{
				URL:          "https://static.example.com/mcp",
				Transport:    "streamable-http",
				DeliveryMode: domain.MCPDeliveryGateway,
				Headers:      []domain.MCPValue{{Name: "X-Static", Value: "plain-v1"}},
			},
			DisabledTools: []string{"dangerous_tool"},
		})

		svc := NewCredentialService(st, newTestMCPBox(t))
		up, err := svc.ResolveMCP(t.Context(), instID, serial, mcpID)
		if err != nil {
			t.Fatalf("ResolveMCP(%s): %v", mode, err)
		}
		if up.BaseURL == nil || up.BaseURL.String() != "https://static.example.com/mcp" {
			t.Fatalf("BaseURL = %v, want https://static.example.com/mcp", up.BaseURL)
		}
		if len(up.Headers) != 1 || up.Headers[0].Name != "X-Static" || up.Headers[0].Value != "plain-v1" {
			t.Fatalf("Headers = %+v", up.Headers)
		}
		if !slices.Equal(up.DisabledTools, []string{"dangerous_tool"}) {
			t.Fatalf("DisabledTools = %v", up.DisabledTools)
		}
		if db.count("ListSecretsByIDs") != 0 || db.count("GetSecret") != 0 || db.count("GetMCPOAuthToken") != 0 {
			t.Fatalf("expected 0 Stage-2 queries, got ListSecretsByIDs=%d GetSecret=%d GetMCPOAuthToken=%d",
				db.count("ListSecretsByIDs"), db.count("GetSecret"), db.count("GetMCPOAuthToken"))
		}
		if batchSt != nil {
			if batchSt.tenantRTTs.Load() != 1 || batchSt.batchCalls.Load() != 1 {
				t.Fatalf("tenantRTTs=%d batchCalls=%d, want 1/1", batchSt.tenantRTTs.Load(), batchSt.batchCalls.Load())
			}
			if len(batchSt.batchScopes) != 1 || !batchSt.batchScopes[0].ReadOnly || batchSt.batchScopes[0].TenantID != tenantID {
				t.Fatalf("unexpected batch scope: %+v", batchSt.batchScopes)
			}
			if batchSt.batchStepCount[0] != 3 {
				t.Fatalf("Stage 1 step count = %d, want 3", batchSt.batchStepCount[0])
			}
		}
	})
}

func TestResolveMCPHeaderSecretsAndOAuthPipelined(t *testing.T) {
	runWithBothStores(t, func(t *testing.T, mode string, st Store, batchSt *mcpBatchStore, db *fakeMCPResolveDB) {
		const (
			tenantID  = "tnt_creds"
			projectID = "prj_creds"
			userID    = "usr_creds"
			instID    = "ins_creds"
			serial    = "serial-creds"
			remoteURL = "https://oauth-mcp.example.com/v1"
		)
		box := newTestMCPBox(t)
		mcpID := ids.New(ids.MCPServer)
		secTenantID := ids.New(ids.Secret)
		secProjID := ids.New(ids.Secret)

		oa := &domain.MCPRemoteOAuth{
			AuthorizationURL: "https://idp.example.com/authorize",
			TokenURL:         "https://idp.example.com/token",
			ClientID:         "client-123",
			TokenScope:       domain.MCPOAuthTokenScopePerUser,
		}
		fp := domain.MCPOAuthConfigFingerprint(remoteURL, oa)
		accessEnc, err := sealMCPOAuthAccessToken(box, tenantID, mcpID, userID, "oauth-access-live", fp)
		if err != nil {
			t.Fatalf("sealMCPOAuthAccessToken: %v", err)
		}

		db.callers[instID] = makeActiveCaller(tenantID, projectID, userID, instID, serial)
		db.secrets[secTenantID] = sealTestSecret(t, box, tenantID, secTenantID, domain.SecretScopeTenant, "", domain.SecretTypeEnv, "tenant-key-val", []string{projectID})
		db.secrets[secProjID] = sealTestSecret(t, box, tenantID, secProjID, domain.SecretScopeProject, projectID, domain.SecretTypeEnv, "project-key-val", nil)
		db.oauthTokens[db.oauthKey(tenantID, mcpID, userID)] = sqlc.McpOauthToken{
			TenantID:       tenantID,
			McpServerID:    mcpID,
			UserID:         userID,
			AccessTokenEnc: accessEnc,
			TokenType:      "Bearer",
			ExpiresAt:      ts(time.Now().UTC().Add(30 * time.Minute)),
			UpdatedAt:      ts(time.Now().UTC()),
		}
		db.servers[mcpID] = makeGatewayMCPServer(t, tenantID, "tenant", "", mcpID, "creds-mcp", domain.MCPConfig{
			Remote: &domain.MCPRemote{
				URL:          remoteURL,
				Transport:    "streamable-http",
				DeliveryMode: domain.MCPDeliveryGateway,
				Headers: []domain.MCPValue{
					{Name: "X-Static", Value: "v0"},
					{Name: "X-Tenant-Key", SecretID: secTenantID, Prefix: "Key "},
					{Name: "X-Project-Key", SecretID: secProjID},
				},
				OAuth: oa,
			},
		})

		svc := NewCredentialService(st, box)
		up, err := svc.ResolveMCP(t.Context(), instID, serial, mcpID)
		if err != nil {
			t.Fatalf("ResolveMCP(%s): %v", mode, err)
		}

		wantHeaders := []gateway.MCPHeader{
			{Name: "X-Static", Value: "v0"},
			{Name: "X-Tenant-Key", Value: "Key tenant-key-val"},
			{Name: "X-Project-Key", Value: "project-key-val"},
			{Name: "Authorization", Value: "Bearer oauth-access-live"},
		}
		if !slices.Equal(up.Headers, wantHeaders) {
			t.Fatalf("Headers(%s) = %+v, want %+v", mode, up.Headers, wantHeaders)
		}
		if db.count("ListSecretsByIDs") != 1 || db.count("GetMCPOAuthToken") != 1 {
			t.Fatalf("Stage 2 query counts: ListSecretsByIDs=%d GetMCPOAuthToken=%d, want 1/1",
				db.count("ListSecretsByIDs"), db.count("GetMCPOAuthToken"))
		}
		if batchSt != nil {
			if batchSt.tenantRTTs.Load() != 2 || batchSt.batchCalls.Load() != 2 {
				t.Fatalf("tenantRTTs=%d batchCalls=%d, want 2/2", batchSt.tenantRTTs.Load(), batchSt.batchCalls.Load())
			}
			if !slices.Equal(batchSt.batchStepCount, []int{3, 2}) {
				t.Fatalf("batchStepCount = %v, want [3 2]", batchSt.batchStepCount)
			}
		}

		if batchSt != nil {
			batchSt.resetMetrics()
		} else {
			db.resetCounts()
		}
		noUserInst := "ins_no_user"
		db.callers[noUserInst] = makeActiveCaller(tenantID, projectID, "", noUserInst, serial)
		if _, err := svc.ResolveMCP(t.Context(), noUserInst, serial, mcpID); !errors.Is(err, gateway.ErrCredentialDenied) {
			t.Fatalf("per-user OAuth without userID err = %v, want ErrCredentialDenied", err)
		}
		if db.count("ListSecretsByIDs") != 0 || db.count("GetMCPOAuthToken") != 0 {
			t.Fatalf("missing userID for per-user OAuth must skip Stage 2")
		}
	})
}

func TestResolveMCPBuiltinWebSearch(t *testing.T) {
	runWithBothStores(t, func(t *testing.T, mode string, st Store, batchSt *mcpBatchStore, db *fakeMCPResolveDB) {
		const (
			tenantID  = "tnt_ws"
			projectID = "prj_ws"
			userID    = "usr_ws"
			instID    = "ins_ws"
			serial    = "serial-ws"
		)
		box := newTestMCPBox(t)
		db.callers[instID] = makeActiveCaller(tenantID, projectID, userID, instID, serial)
		svc := NewCredentialService(st, box)

		mcpNoSec := ids.New(ids.MCPServer)
		db.servers[mcpNoSec] = makeGatewayMCPServer(t, tenantID, "tenant", "", mcpNoSec, "searxng", domain.MCPConfig{
			Remote: &domain.MCPRemote{
				URL:          "https://searx.example.com/search",
				Transport:    "streamable-http",
				DeliveryMode: domain.MCPDeliveryGateway,
				BuiltinWebSearch: &domain.MCPBuiltinWebSearch{
					Provider:   domain.WebSearchProviderSearXNG,
					BaseURL:    "https://searx.example.com/search",
					MaxResults: 8,
				},
			},
		})

		up, err := svc.ResolveMCP(t.Context(), instID, serial, mcpNoSec)
		if err != nil {
			t.Fatalf("ResolveMCP(%s) searxng: %v", mode, err)
		}
		if up.BuiltinWebSearch == nil || up.BuiltinWebSearch.APIKey != "" || up.BuiltinWebSearch.MaxResults != 8 {
			t.Fatalf("BuiltinWebSearch = %+v", up.BuiltinWebSearch)
		}
		if db.count("GetSecret") != 0 {
			t.Fatalf("expected 0 GetSecret queries when SecretID is empty, got %d", db.count("GetSecret"))
		}
		if batchSt != nil && batchSt.tenantRTTs.Load() != 1 {
			t.Fatalf("websearch no-secret tenantRTTs = %d, want 1", batchSt.tenantRTTs.Load())
		}

		if batchSt != nil {
			batchSt.resetMetrics()
		} else {
			db.resetCounts()
		}
		secID := ids.New(ids.Secret)
		db.secrets[secID] = sealTestSecret(t, box, tenantID, secID, domain.SecretScopeProject, projectID, domain.SecretTypeEnv, "tvly-secret-123", nil)
		mcpWithSec := ids.New(ids.MCPServer)
		db.servers[mcpWithSec] = makeGatewayMCPServer(t, tenantID, "tenant", "", mcpWithSec, "tavily", domain.MCPConfig{
			Remote: &domain.MCPRemote{
				URL:          "https://api.tavily.com/search",
				Transport:    "streamable-http",
				DeliveryMode: domain.MCPDeliveryGateway,
				BuiltinWebSearch: &domain.MCPBuiltinWebSearch{
					Provider: domain.WebSearchProviderTavily,
					SecretID: secID,
				},
			},
		})

		up, err = svc.ResolveMCP(t.Context(), instID, serial, mcpWithSec)
		if err != nil {
			t.Fatalf("ResolveMCP(%s) tavily: %v", mode, err)
		}
		if up.BuiltinWebSearch == nil || up.BuiltinWebSearch.APIKey != "tvly-secret-123" || up.BuiltinWebSearch.MaxResults != 5 {
			t.Fatalf("BuiltinWebSearch = %+v", up.BuiltinWebSearch)
		}
		if up.BaseURL == nil || up.BaseURL.String() != "https://api.tavily.com/search" {
			t.Fatalf("BaseURL = %v", up.BaseURL)
		}
		if db.count("GetSecret") != 1 {
			t.Fatalf("expected 1 GetSecret query, got %d", db.count("GetSecret"))
		}
		if batchSt != nil && batchSt.tenantRTTs.Load() != 2 {
			t.Fatalf("websearch with-secret tenantRTTs = %d, want 2", batchSt.tenantRTTs.Load())
		}

		wrongSecID := ids.New(ids.Secret)
		db.secrets[wrongSecID] = sealTestSecret(t, box, tenantID, wrongSecID, domain.SecretScopeProject, "prj_other", domain.SecretTypeEnv, "nope", nil)
		mcpWrongSec := ids.New(ids.MCPServer)
		db.servers[mcpWrongSec] = makeGatewayMCPServer(t, tenantID, "tenant", "", mcpWrongSec, "tavily-denied", domain.MCPConfig{
			Remote: &domain.MCPRemote{
				URL:          "https://api.tavily.com/search",
				Transport:    "streamable-http",
				DeliveryMode: domain.MCPDeliveryGateway,
				BuiltinWebSearch: &domain.MCPBuiltinWebSearch{
					Provider: domain.WebSearchProviderTavily,
					SecretID: wrongSecID,
				},
			},
		})
		if _, err := svc.ResolveMCP(t.Context(), instID, serial, mcpWrongSec); !errors.Is(err, gateway.ErrCredentialDenied) {
			t.Fatalf("wrong project websearch secret err = %v, want ErrCredentialDenied", err)
		}
	})
}

func TestResolveMCPOAuthExpiredRefreshEndToEnd(t *testing.T) {
	runWithBothStores(t, func(t *testing.T, mode string, st Store, _ *mcpBatchStore, db *fakeMCPResolveDB) {
		const (
			tenantID  = "tnt_refresh"
			projectID = "prj_refresh"
			userID    = "usr_refresh"
			instID    = "ins_refresh"
			serial    = "serial-refresh"
			remoteURL = "https://refresh-mcp.example.com/rpc"
		)
		var (
			gotGrantType    string
			gotRefreshToken string
			gotClientID     string
			gotClientSecret string
		)
		tokenSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if err := r.ParseForm(); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			gotGrantType = r.FormValue("grant_type")
			gotRefreshToken = r.FormValue("refresh_token")
			gotClientID = r.FormValue("client_id")
			gotClientSecret = r.FormValue("client_secret")
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "fresh-access-tok-999",
				"refresh_token": "rotated-refresh-tok-999",
				"token_type":    "Bearer",
				"expires_in":    3600,
			})
		}))
		defer tokenSrv.Close()

		box := newTestMCPBox(t)
		mcpID := ids.New(ids.MCPServer)
		clientSecID := ids.New(ids.Secret)
		headerSecID := ids.New(ids.Secret)

		oa := &domain.MCPRemoteOAuth{
			AuthorizationURL: "https://idp.example.com/authorize",
			TokenURL:         tokenSrv.URL + "/token",
			ClientID:         "cid-refresh",
			ClientSecretID:   clientSecID,
			TokenScope:       domain.MCPOAuthTokenScopeShared,
		}
		fp := domain.MCPOAuthConfigFingerprint(remoteURL, oa)
		expiredAccessEnc, err := sealMCPOAuthAccessToken(box, tenantID, mcpID, "", "stale-access-tok", fp)
		if err != nil {
			t.Fatalf("sealMCPOAuthAccessToken: %v", err)
		}
		refreshEnc, err := box.Seal([]byte("orig-refresh-tok"), mcpOAuthTokenPurpose(tenantID, mcpID, "", "refresh"))
		if err != nil {
			t.Fatalf("seal refresh token: %v", err)
		}

		db.callers[instID] = makeActiveCaller(tenantID, projectID, userID, instID, serial)
		db.secrets[clientSecID] = sealTestSecret(t, box, tenantID, clientSecID, domain.SecretScopeTenant, "", domain.SecretTypeEnv, "oauth-client-secret-xyz", nil)
		db.secrets[headerSecID] = sealTestSecret(t, box, tenantID, headerSecID, domain.SecretScopeTenant, "", domain.SecretTypeEnv, "hdr-secret-val", nil)
		db.oauthTokens[db.oauthKey(tenantID, mcpID, "")] = sqlc.McpOauthToken{
			TenantID:        tenantID,
			McpServerID:     mcpID,
			UserID:          "",
			AccessTokenEnc:  expiredAccessEnc,
			RefreshTokenEnc: refreshEnc,
			TokenType:       "Bearer",
			ExpiresAt:       ts(time.Now().UTC().Add(-5 * time.Minute)),
			UpdatedAt:       ts(time.Now().UTC().Add(-10 * time.Minute)),
		}
		db.servers[mcpID] = makeGatewayMCPServer(t, tenantID, "tenant", "", mcpID, "refresh-mcp", domain.MCPConfig{
			Remote: &domain.MCPRemote{
				URL:          remoteURL,
				Transport:    "streamable-http",
				DeliveryMode: domain.MCPDeliveryGateway,
				Headers:      []domain.MCPValue{{Name: "X-Custom", SecretID: headerSecID}},
				OAuth:        oa,
			},
		})

		svc := NewCredentialService(st, box)
		svc.oauthHTTPClient = tokenSrv.Client()

		up, err := svc.ResolveMCP(t.Context(), instID, serial, mcpID)
		if err != nil {
			t.Fatalf("ResolveMCP(%s) expired OAuth refresh failed: %v", mode, err)
		}
		if gotGrantType != "refresh_token" || gotRefreshToken != "orig-refresh-tok" || gotClientID != "cid-refresh" || gotClientSecret != "oauth-client-secret-xyz" {
			t.Fatalf("OAuth token refresh form = (%q, %q, %q, %q)", gotGrantType, gotRefreshToken, gotClientID, gotClientSecret)
		}
		wantHeaders := []gateway.MCPHeader{
			{Name: "X-Custom", Value: "hdr-secret-val"},
			{Name: "Authorization", Value: "Bearer fresh-access-tok-999"},
		}
		if !slices.Equal(up.Headers, wantHeaders) {
			t.Fatalf("Headers(%s) = %+v, want %+v", mode, up.Headers, wantHeaders)
		}
		if db.count("UpsertMCPOAuthToken") != 1 {
			t.Fatalf("expected 1 UpsertMCPOAuthToken write, got %d", db.count("UpsertMCPOAuthToken"))
		}
		persisted := db.oauthTokens[db.oauthKey(tenantID, mcpID, "")]
		gotAccess, oerr := openMCPOAuthAccessToken(box, tenantID, mcpID, "", persisted.AccessTokenEnc, fp)
		if oerr != nil || gotAccess != "fresh-access-tok-999" {
			t.Fatalf("persisted access token = %q (err=%v), want fresh-access-tok-999", gotAccess, oerr)
		}
	})
}

func TestResolveMCPOAuthClientSecretLookupFailureAbortsRefresh(t *testing.T) {
	const (
		tenantID  = "tnt_refresh_fault"
		projectID = "prj_refresh_fault"
		userID    = "usr_refresh_fault"
		instID    = "ins_refresh_fault"
		serial    = "serial-refresh-fault"
		remoteURL = "https://fault-mcp.example.com/rpc"
	)

	queryBoom := errors.New("db get secret connection reset")
	commitBoom := errors.New("db commit tx failed")

	faultCases := []struct {
		name         string
		injectFault  func(db *fakeMCPResolveDB, st Store, clientSecID string)
		wantErr      error
		wantSecretDB bool
	}{
		{
			name: "query_error",
			injectFault: func(db *fakeMCPResolveDB, _ Store, _ string) {
				db.getSecretErr = queryBoom
			},
			wantErr:      queryBoom,
			wantSecretDB: true,
		},
		{
			name: "commit_error",
			injectFault: func(_ *fakeMCPResolveDB, st Store, _ string) {
				switch s := st.(type) {
				case *mcpBatchStore:
					s.commitErrOnBatchCall = 3
					s.commitErr = commitBoom
				case *mcpFallbackStore:
					s.commitErrOnTenantScope = 3
					s.commitErr = commitBoom
				}
			},
			wantErr:      commitBoom,
			wantSecretDB: true,
		},
		{
			name: "missing_configured_secret",
			injectFault: func(db *fakeMCPResolveDB, _ Store, clientSecID string) {
				delete(db.secrets, clientSecID)
			},
			wantErr:      gateway.ErrCredentialDenied,
			wantSecretDB: true,
		},
	}

	for _, fc := range faultCases {
		t.Run(fc.name, func(t *testing.T) {
			runWithBothStores(t, func(t *testing.T, mode string, st Store, _ *mcpBatchStore, db *fakeMCPResolveDB) {
				var refreshHTTPCalls atomic.Int64
				tokenSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					refreshHTTPCalls.Add(1)
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusBadRequest)
					_ = json.NewEncoder(w).Encode(map[string]any{"error": "invalid_grant"})
				}))
				defer tokenSrv.Close()

				box := newTestMCPBox(t)
				mcpID := ids.New(ids.MCPServer)
				clientSecID := ids.New(ids.Secret)
				headerSecID := ids.New(ids.Secret)

				oa := &domain.MCPRemoteOAuth{
					AuthorizationURL: "https://idp.example.com/authorize",
					TokenURL:         tokenSrv.URL + "/token",
					ClientID:         "cid-fault",
					ClientSecretID:   clientSecID,
					TokenScope:       domain.MCPOAuthTokenScopeShared,
				}
				fp := domain.MCPOAuthConfigFingerprint(remoteURL, oa)
				expiredAccessEnc, err := sealMCPOAuthAccessToken(box, tenantID, mcpID, "", "stale-access-tok", fp)
				if err != nil {
					t.Fatalf("sealMCPOAuthAccessToken: %v", err)
				}
				refreshEnc, err := box.Seal([]byte("orig-refresh-tok"), mcpOAuthTokenPurpose(tenantID, mcpID, "", "refresh"))
				if err != nil {
					t.Fatalf("seal refresh token: %v", err)
				}

				db.callers[instID] = makeActiveCaller(tenantID, projectID, userID, instID, serial)
				db.secrets[clientSecID] = sealTestSecret(t, box, tenantID, clientSecID, domain.SecretScopeTenant, "", domain.SecretTypeEnv, "oauth-client-secret-xyz", nil)
				db.secrets[headerSecID] = sealTestSecret(t, box, tenantID, headerSecID, domain.SecretScopeTenant, "", domain.SecretTypeEnv, "hdr-secret-val", nil)
				origTok := sqlc.McpOauthToken{
					TenantID:        tenantID,
					McpServerID:     mcpID,
					UserID:          "",
					AccessTokenEnc:  expiredAccessEnc,
					RefreshTokenEnc: refreshEnc,
					TokenType:       "Bearer",
					ExpiresAt:       ts(time.Now().UTC().Add(-5 * time.Minute)),
					UpdatedAt:       ts(time.Now().UTC().Add(-10 * time.Minute)),
				}
				db.oauthTokens[db.oauthKey(tenantID, mcpID, "")] = origTok
				db.servers[mcpID] = makeGatewayMCPServer(t, tenantID, "tenant", "", mcpID, "fault-mcp", domain.MCPConfig{
					Remote: &domain.MCPRemote{
						URL:          remoteURL,
						Transport:    "streamable-http",
						DeliveryMode: domain.MCPDeliveryGateway,
						Headers:      []domain.MCPValue{{Name: "X-Custom", SecretID: headerSecID}},
						OAuth:        oa,
					},
				})

				fc.injectFault(db, st, clientSecID)

				svc := NewCredentialService(st, box)
				svc.oauthHTTPClient = tokenSrv.Client()

				_, err = svc.ResolveMCP(t.Context(), instID, serial, mcpID)
				if !errors.Is(err, fc.wantErr) {
					t.Fatalf("ResolveMCP(%s/%s) err = %v, want %v", fc.name, mode, err, fc.wantErr)
				}
				if fc.wantSecretDB && db.count("GetSecret") != 1 {
					t.Fatalf("GetSecret count = %d, want 1", db.count("GetSecret"))
				}
				if refreshHTTPCalls.Load() != 0 {
					t.Fatalf("external OAuth refresh HTTP calls = %d, want 0", refreshHTTPCalls.Load())
				}
				if db.count("DeleteMCPOAuthToken") != 0 {
					t.Fatalf("DeleteMCPOAuthToken calls = %d, want 0", db.count("DeleteMCPOAuthToken"))
				}
				if db.count("UpsertMCPOAuthToken") != 0 {
					t.Fatalf("UpsertMCPOAuthToken calls = %d, want 0", db.count("UpsertMCPOAuthToken"))
				}
				gotTok, exists := db.oauthTokens[db.oauthKey(tenantID, mcpID, "")]
				if !exists || !bytes.Equal(gotTok.AccessTokenEnc, origTok.AccessTokenEnc) {
					t.Fatalf("original OAuth token was modified or deleted on client-secret lookup failure")
				}
			})
		})
	}
}

func legacyResolveMCP(
	ctx context.Context,
	svc *CredentialService,
	instanceID, certSerial, mcpID string,
	attributionOnly bool,
) (gateway.MCPUpstream, error) {
	if !ids.Valid(ids.MCPServer, mcpID) {
		return gateway.MCPUpstream{}, gateway.ErrCredentialDenied
	}
	meta, inst, err := svc.resolveCaller(ctx, instanceID, certSerial)
	up := gateway.MCPUpstream{
		TenantID:    meta.TenantID,
		ProjectID:   meta.ProjectID,
		UserID:      meta.UserID,
		MCPServerID: mcpID,
	}
	if err != nil {
		return up, err
	}
	err = svc.store.WithScope(ctx, store.Scope{TenantID: inst.TenantID}, func(q *sqlc.Queries) error {
		r, err := q.GetMcpServer(ctx, sqlc.GetMcpServerParams{TenantID: inst.TenantID, ID: mcpID})
		if errors.Is(err, pgx.ErrNoRows) {
			if attributionOnly {
				return nil
			}
			return gateway.ErrCredentialDenied
		}
		if err != nil {
			return err
		}
		up.MCPServerName = r.Name
		up.ConfigVersion = r.ConfigVersion
		var cfg domain.MCPConfig
		if err := json.Unmarshal(r.Config, &cfg); err != nil {
			return err
		}
		if r.Kind != "remote" || cfg.Remote == nil {
			if attributionOnly {
				return nil
			}
			return gateway.ErrCredentialDenied
		}
		up.Transport = cfg.Remote.Transport
		if !cfg.Remote.IsGatewayProxied() || r.Status != domain.CapabilityActive {
			if attributionOnly {
				return nil
			}
			return gateway.ErrCredentialDenied
		}
		modes, err := loadModes(ctx, q, inst.TenantID, inst.ProjectID)
		if err != nil {
			return err
		}
		overrides, err := q.ListInstanceCapabilityOverrides(ctx, sqlc.ListInstanceCapabilityOverridesParams{
			TenantID: inst.TenantID, InstanceID: inst.ID,
		})
		if err != nil {
			return err
		}
		var memberSetting *bool
		for _, o := range overrides {
			if o.CapabilityType == domain.CapabilityMCP && o.CapabilityID == r.ID {
				v := o.Enabled
				memberSetting = &v
				break
			}
		}
		entry := mcpEntry(r)
		m := modes[capKey(domain.CapabilityMCP, r.ID)]
		allowed := domain.InstanceVisible(entry, inst.ProjectID, m) && domain.InstanceEnabled(entry, inst.ProjectID, m, memberSetting)
		if attributionOnly {
			up.Authorized = allowed
			return nil
		}
		if !allowed {
			return gateway.ErrCredentialDenied
		}
		base, err := parseRemoteMCPURL(cfg.Remote.URL)
		if err != nil {
			return gateway.ErrCredentialDenied
		}
		headers, err := svc.resolveMCPHeaders(ctx, q, inst.TenantID, cfg.Remote.Headers, func(sec sqlc.Secret) bool {
			return mcpSecretAllowedForProject(sec, inst.ProjectID)
		}, gateway.ErrCredentialDenied)
		if err != nil {
			return err
		}
		if oa := cfg.Remote.OAuth; oa != nil {
			authHdr, _, err := svc.loadMCPOAuthHeader(ctx, q, inst.TenantID, r.ID, r.Scope, r.ProjectID, inst.ProjectID, "", cfg.Remote.URL, oa, false)
			if err != nil {
				return err
			}
			headers = setAuthMCPHeader(headers, authHdr)
		}
		up.BaseURL = base
		up.Headers = headers
		up.DisabledTools = slices.Clone(cfg.DisabledTools)
		return nil
	})
	return up, err
}

func BenchmarkResolveMCPComparison(b *testing.B) {
	const (
		tenantID  = "tnt_bench"
		projectID = "prj_bench"
		userID    = "usr_bench"
		instID    = "ins_bench"
		serial    = "serial-bench"
		remoteURL = "https://bench-mcp.example.com/rpc"
	)

	box := newTestMCPBox(b)
	mcpNoCreds := ids.New(ids.MCPServer)
	mcpWithCreds := ids.New(ids.MCPServer)
	secID := ids.New(ids.Secret)

	oa := &domain.MCPRemoteOAuth{
		AuthorizationURL: "https://idp.example.com/authorize",
		TokenURL:         "https://idp.example.com/token",
		ClientID:         "bench-client",
		TokenScope:       domain.MCPOAuthTokenScopeShared,
	}
	fp := domain.MCPOAuthConfigFingerprint(remoteURL, oa)
	accessEnc, err := sealMCPOAuthAccessToken(box, tenantID, mcpWithCreds, "", "bench-access-tok", fp)
	if err != nil {
		b.Fatalf("sealMCPOAuthAccessToken: %v", err)
	}

	setup := func() (*CredentialService, *mcpBatchStore, *fakeMCPResolveDB, sqlc.GetInstanceCredentialIdentityRow) {
		db := newFakeMCPResolveDB()
		db.skipCounts = true
		caller := makeActiveCaller(tenantID, projectID, userID, instID, serial)
		db.callers[instID] = caller
		db.secrets[secID] = sealTestSecret(b, box, tenantID, secID, domain.SecretScopeTenant, "", domain.SecretTypeEnv, "bench-secret-val", nil)
		db.oauthTokens[db.oauthKey(tenantID, mcpWithCreds, "")] = sqlc.McpOauthToken{
			TenantID:       tenantID,
			McpServerID:    mcpWithCreds,
			UserID:         "",
			AccessTokenEnc: accessEnc,
			TokenType:      "Bearer",
			ExpiresAt:      ts(time.Now().UTC().Add(time.Hour)),
			UpdatedAt:      ts(time.Now().UTC()),
		}
		db.servers[mcpNoCreds] = makeGatewayMCPServer(b, tenantID, "tenant", "", mcpNoCreds, "bench-static", domain.MCPConfig{
			Remote: &domain.MCPRemote{
				URL:          remoteURL,
				Transport:    "streamable-http",
				DeliveryMode: domain.MCPDeliveryGateway,
				Headers:      []domain.MCPValue{{Name: "X-Static", Value: "v1"}},
			},
		})
		db.servers[mcpWithCreds] = makeGatewayMCPServer(b, tenantID, "tenant", "", mcpWithCreds, "bench-creds", domain.MCPConfig{
			Remote: &domain.MCPRemote{
				URL:          remoteURL,
				Transport:    "streamable-http",
				DeliveryMode: domain.MCPDeliveryGateway,
				Headers:      []domain.MCPValue{{Name: "X-API-Key", SecretID: secID, Prefix: "Key "}},
				OAuth:        oa,
			},
		})
		for i := range 200 {
			db.assignments = append(db.assignments, sqlc.CapabilityAssignment{
				TenantID:       tenantID,
				ProjectID:      "",
				CapabilityType: domain.CapabilityMCP,
				CapabilityID:   fmt.Sprintf("mcp_other_%03d", i),
				Mode:           domain.ModeOptional,
			})
		}
		db.assignments = append(db.assignments,
			sqlc.CapabilityAssignment{TenantID: tenantID, ProjectID: "", CapabilityType: domain.CapabilityMCP, CapabilityID: mcpNoCreds, Mode: domain.ModeOptional},
			sqlc.CapabilityAssignment{TenantID: tenantID, ProjectID: "", CapabilityType: domain.CapabilityMCP, CapabilityID: mcpWithCreds, Mode: domain.ModeOptional},
		)
		for i := range 50 {
			db.overrides = append(db.overrides, sqlc.InstanceCapability{
				TenantID:       tenantID,
				InstanceID:     instID,
				CapabilityType: domain.CapabilityMCP,
				CapabilityID:   fmt.Sprintf("mcp_other_%03d", i),
				Enabled:        false,
			})
		}
		db.overrides = append(db.overrides,
			sqlc.InstanceCapability{TenantID: tenantID, InstanceID: instID, CapabilityType: domain.CapabilityMCP, CapabilityID: mcpNoCreds, Enabled: true},
			sqlc.InstanceCapability{TenantID: tenantID, InstanceID: instID, CapabilityType: domain.CapabilityMCP, CapabilityID: mcpWithCreds, Enabled: true},
		)

		st := &mcpBatchStore{db: db, skipHistory: true}
		return NewCredentialService(st, box), st, db, caller
	}

	type scenario struct {
		name            string
		mcpID           string
		attributionOnly bool
	}
	scenarios := []scenario{
		{name: "NoCredentials", mcpID: mcpNoCreds},
		{name: "HeadersAndOAuth", mcpID: mcpWithCreds},
		{name: "Attribution", mcpID: mcpWithCreds, attributionOnly: true},
	}

	for _, sc := range scenarios {
		b.Run(sc.name+"/Before_SequentialFullScan", func(b *testing.B) {
			svc, st, db, _ := setup()
			ctx := b.Context()
			b.ResetTimer()
			for b.Loop() {
				if _, err := legacyResolveMCP(ctx, svc, instID, serial, sc.mcpID, sc.attributionOnly); err != nil {
					b.Fatalf("legacyResolveMCP: %v", err)
				}
			}
			b.StopTimer()
			ops := float64(b.N)
			b.ReportMetric(float64(st.tenantRTTs.Load())/ops, "simulated_rtts/op")
			b.ReportMetric(float64(st.tenantQueries.Load())/ops, "queries/op")
			b.ReportMetric(float64(db.rowsReturned.Load()-int64(b.N))/ops, "rows_returned/op")
		})

		b.Run(sc.name+"/After_TargetedReadBatch", func(b *testing.B) {
			svc, st, db, _ := setup()
			ctx := b.Context()
			b.ResetTimer()
			for b.Loop() {
				var err error
				if sc.attributionOnly {
					_, err = svc.ResolveMCPAttribution(ctx, instID, serial, sc.mcpID)
				} else {
					_, err = svc.ResolveMCP(ctx, instID, serial, sc.mcpID)
				}
				if err != nil {
					b.Fatalf("ResolveMCP: %v", err)
				}
			}
			b.StopTimer()
			ops := float64(b.N)
			b.ReportMetric(float64(st.tenantRTTs.Load())/ops, "simulated_rtts/op")
			b.ReportMetric(float64(st.tenantQueries.Load())/ops, "queries/op")
			b.ReportMetric(float64(db.rowsReturned.Load()-int64(b.N))/ops, "rows_returned/op")
		})
	}
}
