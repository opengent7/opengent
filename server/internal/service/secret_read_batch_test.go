package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

var errSecretBatchQueued = errors.New("test: sqlc query queued into secret read batch")

type secretCapturedQuery struct {
	sql  string
	args []any
}

type secretCaptureDBTX struct {
	queries []secretCapturedQuery
}

func (c *secretCaptureDBTX) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.queries = append(c.queries, secretCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return pgconn.CommandTag{}, errSecretBatchQueued
}

func (c *secretCaptureDBTX) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.queries = append(c.queries, secretCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return nil, errSecretBatchQueued
}

func (c *secretCaptureDBTX) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	c.queries = append(c.queries, secretCapturedQuery{sql: sql, args: append([]any(nil), args...)})
	return secretCaptureRow{}
}

type secretCaptureRow struct{}

func (secretCaptureRow) Scan(_ ...any) error { return errSecretBatchQueued }

type secretReplayDBTX struct {
	db           *secretBatchFakeDB
	captured     []secretCapturedQuery
	used         int
	stepIdx      int
	stepExpected int
	stepLimit    int
}

func (r *secretReplayDBTX) nextCaptured() (secretCapturedQuery, error) {
	if r.stepLimit >= 0 && r.used >= r.stepLimit {
		return secretCapturedQuery{}, fmt.Errorf("replay step %d issued more queries than captured (%d)", r.stepIdx, r.stepExpected)
	}
	if r.used >= len(r.captured) {
		return secretCapturedQuery{}, fmt.Errorf("replay issued more queries than captured (%d)", len(r.captured))
	}
	q := r.captured[r.used]
	r.used++
	return q, nil
}

func (r *secretReplayDBTX) Exec(ctx context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return r.db.Exec(ctx, q.sql, q.args...)
}

func (r *secretReplayDBTX) Query(ctx context.Context, _ string, _ ...any) (pgx.Rows, error) {
	q, err := r.nextCaptured()
	if err != nil {
		return nil, err
	}
	return r.db.Query(ctx, q.sql, q.args...)
}

func (r *secretReplayDBTX) QueryRow(ctx context.Context, _ string, _ ...any) pgx.Row {
	q, err := r.nextCaptured()
	if err != nil {
		return errRow{err: err}
	}
	return r.db.QueryRow(ctx, q.sql, q.args...)
}

type secretCountingDBTX struct {
	db     *secretBatchFakeDB
	onCall func()
}

func (c *secretCountingDBTX) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.onCall()
	return c.db.Exec(ctx, sql, args...)
}

func (c *secretCountingDBTX) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.onCall()
	return c.db.Query(ctx, sql, args...)
}

func (c *secretCountingDBTX) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.onCall()
	return c.db.QueryRow(ctx, sql, args...)
}

type secretStructRow[T any] struct {
	val T
}

func (r secretStructRow[T]) Scan(dest ...any) error {
	return scanStructFields(r.val, dest...)
}

type secretInt64Row struct{ val int64 }

func (r secretInt64Row) Scan(dest ...any) error {
	if len(dest) != 1 {
		return fmt.Errorf("int64 row: got %d scan dests, want 1", len(dest))
	}
	*dest[0].(*int64) = r.val
	return nil
}

type secretStringRow struct{ val string }

func (r secretStringRow) Scan(dest ...any) error {
	if len(dest) != 1 {
		return fmt.Errorf("string row: got %d scan dests, want 1", len(dest))
	}
	*dest[0].(*string) = r.val
	return nil
}

type secretRoleKey struct {
	tenantID  string
	projectID string
	userID    string
}

type secretRoleOutcome struct {
	role string
	err  error
}

type secretBatchFakeDB struct {
	mu          sync.Mutex
	skipHistory bool

	projects     map[string]sqlc.Project
	userRoles    map[string][]sqlc.ListProjectRolesOfUserRow
	projectRoles map[secretRoleKey]string
	// Optional sequential outcomes for GetProjectMemberRole (popped in FIFO order per call).
	projectRoleSeq []secretRoleOutcome
	secrets        []sqlc.Secret
	mcpServers     []sqlc.McpServer
	instances      map[string]sqlc.AgentInstance
	bindings       map[string][]sqlc.Secret

	listRolesErr     error
	getProjectErr    error
	getProjectErrID  string
	getRoleErr       error
	listSecretsErr   error
	getSecretErr     error
	listMcpErr       error
	getInstanceErr   error
	listBindingsErr  error
	countProjectsErr error

	queryOrder    []string
	getProjectIDs []string

	queries            atomic.Int64
	listRolesCalls     atomic.Int64
	getProjectCalls    atomic.Int64
	countProjectsCalls atomic.Int64
	getRoleCalls       atomic.Int64
	listSecretsCalls   atomic.Int64
	getSecretCalls     atomic.Int64
	listMcpCalls       atomic.Int64
	getInstanceCalls   atomic.Int64
	listBindingsCalls  atomic.Int64
}

func (d *secretBatchFakeDB) recordQuery(name string) {
	d.queries.Add(1)
	if d.skipHistory {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.queryOrder = append(d.queryOrder, name)
}

func (d *secretBatchFakeDB) Exec(_ context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	d.queries.Add(1)
	return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec: %s", sql)
}

func (d *secretBatchFakeDB) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	switch {
	case strings.Contains(sql, "name: CountProjectsByIDs :one"):
		d.recordQuery("CountProjectsByIDs")
		d.countProjectsCalls.Add(1)
		tenantID, _ := args[0].(string)
		ids, _ := args[1].([]string)
		d.mu.Lock()
		qErr := d.countProjectsErr
		var count int64
		if qErr == nil {
			seen := make(map[string]struct{}, len(ids))
			for _, id := range ids {
				if _, dup := seen[id]; dup {
					continue
				}
				seen[id] = struct{}{}
				if p, ok := d.projects[id]; ok && p.TenantID == tenantID {
					count++
				}
			}
		}
		d.mu.Unlock()
		if qErr != nil {
			return errRow{err: qErr}
		}
		return secretInt64Row{val: count}

	case strings.Contains(sql, "name: GetProject :one"):
		d.recordQuery("GetProject")
		d.getProjectCalls.Add(1)
		tenantID, _ := args[0].(string)
		id, _ := args[1].(string)
		d.mu.Lock()
		if !d.skipHistory {
			d.getProjectIDs = append(d.getProjectIDs, id)
		}
		qErr := d.getProjectErr
		errID := d.getProjectErrID
		p, ok := d.projects[id]
		d.mu.Unlock()
		if qErr != nil && (errID == "" || errID == id) {
			return errRow{err: qErr}
		}
		if !ok || p.TenantID != tenantID {
			return errRow{err: pgx.ErrNoRows}
		}
		return secretStructRow[sqlc.Project]{val: p}

	case strings.Contains(sql, "name: GetProjectMemberRole :one"):
		d.recordQuery("GetProjectMemberRole")
		d.getRoleCalls.Add(1)
		tenantID, _ := args[0].(string)
		projectID, _ := args[1].(string)
		userID, _ := args[2].(string)
		d.mu.Lock()
		if len(d.projectRoleSeq) > 0 {
			out := d.projectRoleSeq[0]
			d.projectRoleSeq = d.projectRoleSeq[1:]
			d.mu.Unlock()
			if out.err != nil {
				return errRow{err: out.err}
			}
			return secretStringRow{val: out.role}
		}
		qErr := d.getRoleErr
		role, ok := d.projectRoles[secretRoleKey{tenantID: tenantID, projectID: projectID, userID: userID}]
		d.mu.Unlock()
		if qErr != nil {
			return errRow{err: qErr}
		}
		if !ok {
			return errRow{err: pgx.ErrNoRows}
		}
		return secretStringRow{val: role}

	case strings.Contains(sql, "name: GetSecret :one"):
		d.recordQuery("GetSecret")
		d.getSecretCalls.Add(1)
		tenantID, _ := args[0].(string)
		id, _ := args[1].(string)
		d.mu.Lock()
		qErr := d.getSecretErr
		secrets := slices.Clone(d.secrets)
		d.mu.Unlock()
		if qErr != nil {
			return errRow{err: qErr}
		}
		for _, s := range secrets {
			if s.TenantID == tenantID && s.ID == id {
				return secretStructRow[sqlc.Secret]{val: s}
			}
		}
		return errRow{err: pgx.ErrNoRows}

	case strings.Contains(sql, "name: GetInstance :one"):
		d.recordQuery("GetInstance")
		d.getInstanceCalls.Add(1)
		tenantID, _ := args[0].(string)
		id, _ := args[1].(string)
		d.mu.Lock()
		qErr := d.getInstanceErr
		inst, ok := d.instances[id]
		d.mu.Unlock()
		if qErr != nil {
			return errRow{err: qErr}
		}
		if !ok || inst.TenantID != tenantID || inst.State == string(domain.StatePurged) {
			return errRow{err: pgx.ErrNoRows}
		}
		return secretStructRow[sqlc.AgentInstance]{val: inst}

	default:
		d.queries.Add(1)
		return errRow{err: fmt.Errorf("unexpected QueryRow: %s", sql)}
	}
}

func (d *secretBatchFakeDB) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	switch {
	case strings.Contains(sql, "name: ListProjectRolesOfUser :many"):
		d.recordQuery("ListProjectRolesOfUser")
		d.listRolesCalls.Add(1)
		tenantID, _ := args[0].(string)
		userID, _ := args[1].(string)
		d.mu.Lock()
		qErr := d.listRolesErr
		roles := slices.Clone(d.userRoles[tenantID+":"+userID])
		d.mu.Unlock()
		if qErr != nil {
			return nil, qErr
		}
		return &structRows[sqlc.ListProjectRolesOfUserRow]{rows: roles, idx: -1}, nil

	case strings.Contains(sql, "name: ListTenantSecrets :many"):
		d.recordQuery("ListTenantSecrets")
		d.listSecretsCalls.Add(1)
		tenantID, _ := args[0].(string)
		userID, _ := args[1].(string)
		d.mu.Lock()
		qErr := d.listSecretsErr
		secrets := slices.Clone(d.secrets)
		d.mu.Unlock()
		if qErr != nil {
			return nil, qErr
		}
		var out []sqlc.Secret
		for _, s := range secrets {
			if s.TenantID != tenantID {
				continue
			}
			if s.Purpose != domain.SecretPurposeGeneral {
				continue
			}
			if s.Scope == domain.SecretScopeUser && s.OwnerID != userID {
				continue
			}
			out = append(out, s)
		}
		return &structRows[sqlc.Secret]{rows: out, idx: -1}, nil

	case strings.Contains(sql, "name: ListMcpServers :many"):
		d.recordQuery("ListMcpServers")
		d.listMcpCalls.Add(1)
		tenantID, _ := args[0].(string)
		d.mu.Lock()
		qErr := d.listMcpErr
		servers := slices.Clone(d.mcpServers)
		d.mu.Unlock()
		if qErr != nil {
			return nil, qErr
		}
		var out []sqlc.McpServer
		for _, srv := range servers {
			if srv.TenantID == tenantID {
				out = append(out, srv)
			}
		}
		return &structRows[sqlc.McpServer]{rows: out, idx: -1}, nil

	case strings.Contains(sql, "name: ListInstanceSecretBindings :many"):
		d.recordQuery("ListInstanceSecretBindings")
		d.listBindingsCalls.Add(1)
		tenantID, _ := args[0].(string)
		instanceID, _ := args[1].(string)
		d.mu.Lock()
		qErr := d.listBindingsErr
		rows := slices.Clone(d.bindings[tenantID+":"+instanceID])
		d.mu.Unlock()
		if qErr != nil {
			return nil, qErr
		}
		return &structRows[sqlc.Secret]{rows: rows, idx: -1}, nil

	default:
		d.queries.Add(1)
		return nil, fmt.Errorf("unexpected Query: %s", sql)
	}
}

type secretBatchBaseStore struct {
	db          *secretBatchFakeDB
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

func (s *secretBatchBaseStore) addRTT(n int64) {
	s.rtts.Add(n)
	if s.rttDelay > 0 {
		time.Sleep(time.Duration(n) * s.rttDelay)
	}
}

func (s *secretBatchBaseStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *secretBatchBaseStore) WithTx(_ context.Context, fn func(q *sqlc.Queries) error) error {
	s.txs.Add(1)
	s.addRTT(1)
	err := fn(sqlc.New(&secretCountingDBTX{db: s.db, onCall: func() { s.addRTT(1) }}))
	s.addRTT(1)
	return err
}

func (s *secretBatchBaseStore) WithScope(_ context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	s.withScopeCalls.Add(1)
	s.txs.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeScopes = append(s.withScopeScopes, scope)
		s.mu.Unlock()
	}
	// BEGIN + set_config pipelined = 1 RTT; each query = 1 RTT; COMMIT = 1 RTT.
	s.addRTT(1)
	err := fn(sqlc.New(&secretCountingDBTX{db: s.db, onCall: func() { s.addRTT(1) }}))
	s.addRTT(1)
	return err
}

func (s *secretBatchBaseStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	return s.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		return fn(q, nil)
	})
}

type secretBatchFallbackStore struct {
	secretBatchBaseStore
}

type secretBatchStore struct {
	secretBatchBaseStore
}

func (s *secretBatchStore) WithScopeReadBatch(_ context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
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

	capDB := &secretCaptureDBTX{}
	capQ := sqlc.New(capDB)
	capturedCounts := make([]int, len(steps))
	totalQueued := 0
	for i, step := range steps {
		if step == nil {
			return fmt.Errorf("store.WithScopeReadBatch: step %d is nil", i)
		}
		before := len(capDB.queries)
		err := step(capQ)
		if err != nil && !errors.Is(err, errSecretBatchQueued) {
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
	s.addRTT(1)

	repDB := &secretReplayDBTX{db: s.db, captured: capDB.queries}
	repQ := sqlc.New(repDB)
	for i, step := range steps {
		usedBefore := repDB.used
		repDB.stepIdx = i
		repDB.stepExpected = capturedCounts[i]
		repDB.stepLimit = usedBefore + capturedCounts[i]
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

func secretTestCtx(tenantID, userID, tenantRole string) context.Context {
	ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: userID})
	return tenant.With(ctx, tenant.Scope{
		TenantID: tenantID,
		Slug:     "acme",
		Status:   domain.TenantActive,
		Role:     tenantRole,
	})
}

func mustGatewayMCPConfig(tb testing.TB, secretID string) []byte {
	tb.Helper()
	b, err := json.Marshal(domain.MCPConfig{
		Remote: &domain.MCPRemote{
			URL:          "https://mcp.example.com",
			Transport:    "streamable_http",
			DeliveryMode: domain.MCPDeliveryGateway,
			Headers:      []domain.MCPValue{{Name: "Authorization", SecretID: secretID}},
		},
	})
	if err != nil {
		tb.Fatalf("marshal gateway mcp config: %v", err)
	}
	return b
}

func mustDirectMCPConfig(tb testing.TB, secretID string) []byte {
	tb.Helper()
	b, err := json.Marshal(domain.MCPConfig{
		Remote: &domain.MCPRemote{
			URL:          "https://direct-mcp.example.com",
			Transport:    "streamable_http",
			DeliveryMode: domain.MCPDeliveryDirect,
			Headers:      []domain.MCPValue{{Name: "Authorization", SecretID: secretID}},
		},
	})
	if err != nil {
		tb.Fatalf("marshal direct mcp config: %v", err)
	}
	return b
}

func makeTestSecretRow(tenantID, id, scope, projectID, ownerID, secType, name string, allowedProjects []string) sqlc.Secret {
	now := pgtype.Timestamptz{Time: time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC), Valid: true}
	return sqlc.Secret{
		ID:                id,
		TenantID:          tenantID,
		Scope:             scope,
		ProjectID:         projectID,
		OwnerID:           ownerID,
		Name:              name,
		Type:              secType,
		EnvName:           "ENV_" + strings.ToUpper(id),
		FileName:          id + ".txt",
		Last4:             "0000",
		AllowedProjectIds: allowedProjects,
		CreatedAt:         now,
		UpdatedAt:         now,
		Purpose:           domain.SecretPurposeGeneral,
	}
}

func makeSecretStoreForMode(db *secretBatchFakeDB, mode string) (Store, *secretBatchBaseStore) {
	if mode == "WithScopeReadBatch" {
		st := &secretBatchStore{secretBatchBaseStore: secretBatchBaseStore{db: db}}
		return st, &st.secretBatchBaseStore
	}
	st := &secretBatchFallbackStore{secretBatchBaseStore: secretBatchBaseStore{db: db}}
	return st, &st.secretBatchBaseStore
}

func assertSameError(t *testing.T, label string, a, b error) {
	t.Helper()
	if (a == nil) != (b == nil) {
		t.Fatalf("%s: error presence mismatch: modeA=%v, modeB=%v", label, a, b)
	}
	if a == nil {
		return
	}
	if a.Error() != b.Error() {
		t.Fatalf("%s: error message mismatch:\n  modeA: %q\n  modeB: %q", label, a.Error(), b.Error())
	}
	var ea, eb *errs.Error
	if errors.As(a, &ea) != errors.As(b, &eb) {
		t.Fatalf("%s: errs.Error wrapping mismatch", label)
	}
	if ea != nil && eb != nil {
		if ea.Code != eb.Code || ea.Message != eb.Message || !reflect.DeepEqual(ea.Details, eb.Details) {
			t.Fatalf("%s: errs.Error mismatch: (%s, %q, %v) vs (%s, %q, %v)",
				label, ea.Code, ea.Message, ea.Details, eb.Code, eb.Message, eb.Details)
		}
	}
}

func assertReadOnlyDefaultScopes(t *testing.T, scopes []store.Scope, wantTenant, wantUser string) {
	t.Helper()
	if len(scopes) == 0 {
		t.Fatalf("expected at least 1 recorded scope")
	}
	for i, sc := range scopes {
		if !sc.ReadOnly {
			t.Errorf("scope[%d].ReadOnly = false, want true", i)
		}
		if sc.RepeatableRead {
			t.Errorf("scope[%d].RepeatableRead = true, want false", i)
		}
		if sc.Platform {
			t.Errorf("scope[%d].Platform = true, want false", i)
		}
		if sc.TenantID != wantTenant || sc.UserID != wantUser {
			t.Errorf("scope[%d] = (%q, %q), want (%q, %q)", i, sc.TenantID, sc.UserID, wantTenant, wantUser)
		}
	}
}

func TestSecretCheckAllowedProjectsBatch(t *testing.T) {
	ctx := context.Background()
	const tenantID = "tnt_1"

	makeProjects := func(n int) (map[string]sqlc.Project, []string) {
		projs := make(map[string]sqlc.Project, n)
		ids := make([]string, n)
		for i := range n {
			id := fmt.Sprintf("prj_%03d", i+1)
			projs[id] = sqlc.Project{ID: id, TenantID: tenantID}
			ids[i] = id
		}
		return projs, ids
	}

	t.Run("EmptySliceZeroQueriesNonNil", func(t *testing.T) {
		for _, in := range [][]string{nil, {}} {
			db := &secretBatchFakeDB{}
			got, err := checkAllowedProjects(ctx, sqlc.New(db), tenantID, in)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got == nil || len(got) != 0 {
				t.Fatalf("got %#v, want non-nil empty slice", got)
			}
			if db.queries.Load() != 0 {
				t.Fatalf("queries = %d, want 0", db.queries.Load())
			}
		}
	})

	t.Run("Over200LimitZeroQueries", func(t *testing.T) {
		projs, ids := makeProjects(201)
		db := &secretBatchFakeDB{projects: projs}
		_, err := checkAllowedProjects(ctx, sqlc.New(db), tenantID, ids)
		var e *errs.Error
		if !errors.As(err, &e) || e.Code != errs.CodeInvalidArgument || e.Details["field"] != "allowed_project_ids" {
			t.Fatalf("err = %v, want InvalidArgument(allowed_project_ids)", err)
		}
		if db.queries.Load() != 0 {
			t.Fatalf("queries = %d, want 0", db.queries.Load())
		}
	})

	t.Run("Valid50And200DeduplicatedSingleCountQuery", func(t *testing.T) {
		for _, count := range []int{50, 200} {
			projs, sortedIDs := makeProjects(count)
			// Build unsorted input with duplicates to verify Clone->Sort->Compact and no input mutation.
			input := make([]string, 0, count+5)
			for i := count - 1; i >= 0; i-- {
				input = append(input, sortedIDs[i])
			}
			input = append(input, sortedIDs[0], sortedIDs[count-1], sortedIDs[count/2])
			origInput := slices.Clone(input)

			db := &secretBatchFakeDB{projects: projs}
			got, err := checkAllowedProjects(ctx, sqlc.New(db), tenantID, input)
			if err != nil {
				t.Fatalf("count=%d unexpected error: %v", count, err)
			}
			if !slices.Equal(got, sortedIDs) {
				t.Fatalf("count=%d got len=%d mismatch want len=%d", count, len(got), len(sortedIDs))
			}
			if !slices.Equal(input, origInput) {
				t.Fatalf("count=%d input slice was mutated", count)
			}
			if db.countProjectsCalls.Load() != 1 || db.getProjectCalls.Load() != 0 || db.queries.Load() != 1 {
				t.Fatalf("count=%d calls: count=%d get=%d total=%d, want 1/0/1",
					count, db.countProjectsCalls.Load(), db.getProjectCalls.Load(), db.queries.Load())
			}
		}
	})

	t.Run("MissingIDFallsBackToExactFirstSortedID", func(t *testing.T) {
		projs, _ := makeProjects(3)
		db := &secretBatchFakeDB{projects: projs}
		// Unsorted with two missing IDs; prj_002_missing sorts before prj_999_missing.
		in := []string{"prj_999_missing", "prj_003", "prj_002_missing", "prj_001", "prj_002_missing"}
		_, err := checkAllowedProjects(ctx, sqlc.New(db), tenantID, in)
		var e *errs.Error
		if !errors.As(err, &e) {
			t.Fatalf("expected *errs.Error, got %v", err)
		}
		if e.Code != errs.CodeInvalidArgument {
			t.Fatalf("code = %s, want %s", e.Code, errs.CodeInvalidArgument)
		}
		if e.Details["field"] != "allowed_project_ids" {
			t.Fatalf("field = %v, want allowed_project_ids", e.Details["field"])
		}
		if !strings.Contains(e.Message, "project prj_002_missing does not exist") {
			t.Fatalf("message = %q, want substring %q", e.Message, "project prj_002_missing does not exist")
		}
		if db.countProjectsCalls.Load() != 1 {
			t.Fatalf("countProjectsCalls = %d, want 1", db.countProjectsCalls.Load())
		}
		// Should stop at first missing sorted ID: prj_001 (hit), prj_002_missing (miss) -> 2 GetProject calls.
		wantGetIDs := []string{"prj_001", "prj_002_missing"}
		if !slices.Equal(db.getProjectIDs, wantGetIDs) {
			t.Fatalf("fallback GetProject IDs = %v, want %v", db.getProjectIDs, wantGetIDs)
		}
	})

	t.Run("EmptyStringIDPreservesOriginalFallbackError", func(t *testing.T) {
		projs, _ := makeProjects(2)
		db := &secretBatchFakeDB{projects: projs}
		_, err := checkAllowedProjects(ctx, sqlc.New(db), tenantID, []string{"prj_001", ""})
		var e *errs.Error
		if !errors.As(err, &e) || e.Code != errs.CodeInvalidArgument || e.Details["field"] != "allowed_project_ids" {
			t.Fatalf("err = %v, want InvalidArgument(allowed_project_ids)", err)
		}
		if !strings.Contains(e.Message, "project  does not exist") {
			t.Fatalf("message = %q, want %q", e.Message, "project  does not exist")
		}
		if !slices.Equal(db.getProjectIDs, []string{""}) {
			t.Fatalf("fallback GetProject IDs = %v, want [\"\"]", db.getProjectIDs)
		}
	})

	t.Run("CountDBErrorPropagatesWithoutFallback", func(t *testing.T) {
		dbErr := errors.New("count query failed")
		db := &secretBatchFakeDB{countProjectsErr: dbErr}
		_, err := checkAllowedProjects(ctx, sqlc.New(db), tenantID, []string{"prj_001", "prj_002"})
		if !errors.Is(err, dbErr) {
			t.Fatalf("err = %v, want %v", err, dbErr)
		}
		if db.countProjectsCalls.Load() != 1 || db.getProjectCalls.Load() != 0 {
			t.Fatalf("calls: count=%d get=%d, want 1/0", db.countProjectsCalls.Load(), db.getProjectCalls.Load())
		}
	})

	t.Run("FallbackGetProjectDBErrorPropagates", func(t *testing.T) {
		projs, _ := makeProjects(1)
		dbErr := errors.New("get project failed")
		db := &secretBatchFakeDB{
			projects:        projs,
			getProjectErr:   dbErr,
			getProjectErrID: "prj_002",
		}
		_, err := checkAllowedProjects(ctx, sqlc.New(db), tenantID, []string{"prj_001", "prj_002"})
		if !errors.Is(err, dbErr) {
			t.Fatalf("err = %v, want %v", err, dbErr)
		}
		if db.countProjectsCalls.Load() != 1 || db.getProjectCalls.Load() != 2 {
			t.Fatalf("calls: count=%d get=%d, want 1/2", db.countProjectsCalls.Load(), db.getProjectCalls.Load())
		}
	})
}

func makeSecretListFixture(t *testing.T) *secretBatchFakeDB {
	t.Helper()
	const tenantID = "tnt_1"
	return &secretBatchFakeDB{
		projects: map[string]sqlc.Project{
			"prj_1": {ID: "prj_1", TenantID: tenantID},
			"prj_2": {ID: "prj_2", TenantID: tenantID},
		},
		userRoles: map[string][]sqlc.ListProjectRolesOfUserRow{
			"tnt_1:usr_admin":  {{ProjectID: "prj_1", Role: authz.ProjectAdmin}},
			"tnt_1:usr_member": {{ProjectID: "prj_1", Role: authz.ProjectMember}, {ProjectID: "prj_2", Role: authz.ProjectAdmin}},
		},
		projectRoles: map[secretRoleKey]string{
			{tenantID: tenantID, projectID: "prj_1", userID: "usr_admin"}:  authz.ProjectAdmin,
			{tenantID: tenantID, projectID: "prj_1", userID: "usr_member"}: authz.ProjectMember,
			{tenantID: tenantID, projectID: "prj_2", userID: "usr_member"}: authz.ProjectAdmin,
		},
		secrets: []sqlc.Secret{
			makeTestSecretRow(tenantID, "sec_tnt_env", domain.SecretScopeTenant, "", "", domain.SecretTypeEnv, "tnt-env", []string{"prj_1"}),
			makeTestSecretRow(tenantID, "sec_tnt_api", domain.SecretScopeTenant, "", "", domain.SecretTypeAPIKey, "tnt-api", []string{"prj_1"}),
			makeTestSecretRow(tenantID, "sec_tnt_gw", domain.SecretScopeTenant, "", "", domain.SecretTypeEnv, "tnt-gw", []string{"prj_1"}),
			makeTestSecretRow(tenantID, "sec_tnt_direct", domain.SecretScopeTenant, "", "", domain.SecretTypeEnv, "tnt-direct", []string{"prj_1"}),
			makeTestSecretRow(tenantID, "sec_prj1_gw", domain.SecretScopeProject, "prj_1", "", domain.SecretTypeEnv, "prj1-gw", nil),
			makeTestSecretRow(tenantID, "sec_prj2_gw", domain.SecretScopeProject, "prj_2", "", domain.SecretTypeEnv, "prj2-gw", nil),
			makeTestSecretRow(tenantID, "sec_usr_member", domain.SecretScopeUser, "", "usr_member", domain.SecretTypeEnv, "usr-member", nil),
			makeTestSecretRow(tenantID, "sec_usr_other", domain.SecretScopeUser, "", "usr_other", domain.SecretTypeEnv, "usr-other", nil),
		},
		mcpServers: []sqlc.McpServer{
			{
				ID:        "mcp_gw_tnt",
				TenantID:  tenantID,
				Scope:     "tenant",
				Kind:      "remote",
				Config:    mustGatewayMCPConfig(t, "sec_tnt_gw"),
				SecretIds: []string{"sec_tnt_gw"},
			},
			{
				ID:        "mcp_gw_prj1",
				TenantID:  tenantID,
				Scope:     "project",
				ProjectID: "prj_1",
				Kind:      "remote",
				Config:    mustGatewayMCPConfig(t, "sec_prj1_gw"),
				SecretIds: []string{"sec_prj1_gw"},
			},
			{
				ID:        "mcp_gw_prj2",
				TenantID:  tenantID,
				Scope:     "project",
				ProjectID: "prj_2",
				Kind:      "remote",
				Config:    mustGatewayMCPConfig(t, "sec_prj2_gw"),
				SecretIds: []string{"sec_prj2_gw"},
			},
			{
				ID:        "mcp_direct",
				TenantID:  tenantID,
				Scope:     "tenant",
				Kind:      "remote",
				Config:    mustDirectMCPConfig(t, "sec_tnt_direct"),
				SecretIds: []string{"sec_tnt_direct"},
			},
		},
	}
}

func secretViewIDs(views []SecretView) []string {
	ids := make([]string, len(views))
	for i, v := range views {
		ids[i] = v.ID
	}
	return ids
}

func TestSecretListReadBatchParity(t *testing.T) {
	type listResult struct {
		views []SecretView
		err   error
	}

	modes := []string{"WithScopeReadBatch", "FallbackWithScope"}

	t.Run("AdminWithoutProjectID", func(t *testing.T) {
		results := make(map[string]listResult, 2)
		for _, mode := range modes {
			t.Run(mode, func(t *testing.T) {
				db := makeSecretListFixture(t)
				st, base := makeSecretStoreForMode(db, mode)
				svc := NewSecretService(st, nil, nil)
				ctx := secretTestCtx("tnt_1", "usr_admin", authz.TenantAdmin)

				views, err := svc.List(ctx, "", "")
				if err != nil {
					t.Fatalf("List failed: %v", err)
				}
				results[mode] = listResult{views: views, err: err}

				if db.listMcpCalls.Load() != 0 {
					t.Fatalf("ListMcpServers calls = %d, want 0 for tenantAdmin", db.listMcpCalls.Load())
				}
				if db.listRolesCalls.Load() != 1 || db.listSecretsCalls.Load() != 1 {
					t.Fatalf("calls: roles=%d secrets=%d, want 1/1", db.listRolesCalls.Load(), db.listSecretsCalls.Load())
				}
				if mode == "WithScopeReadBatch" {
					if base.rtts.Load() != 1 || base.batchCalls.Load() != 1 {
						t.Fatalf("batch RTTs=%d batchCalls=%d, want 1/1", base.rtts.Load(), base.batchCalls.Load())
					}
					assertReadOnlyDefaultScopes(t, base.batchScopes, "tnt_1", "usr_admin")
					wantOrder := []string{"ListProjectRolesOfUser", "ListTenantSecrets"}
					if !slices.Equal(db.queryOrder, wantOrder) {
						t.Fatalf("queryOrder = %v, want %v", db.queryOrder, wantOrder)
					}
				} else {
					if base.rtts.Load() != 4 {
						t.Fatalf("fallback RTTs = %d, want 4", base.rtts.Load())
					}
					assertReadOnlyDefaultScopes(t, base.withScopeScopes, "tnt_1", "usr_admin")
				}
				// Admin sees tenant gateway & API key secrets and project secrets (not other users' user secrets).
				gotIDs := secretViewIDs(views)
				if !slices.Contains(gotIDs, "sec_tnt_gw") || !slices.Contains(gotIDs, "sec_tnt_api") || !slices.Contains(gotIDs, "sec_prj1_gw") {
					t.Fatalf("admin missing expected secret IDs: got %v", gotIDs)
				}
			})
		}
		if len(results) == 2 {
			if !reflect.DeepEqual(results["WithScopeReadBatch"].views, results["FallbackWithScope"].views) {
				t.Fatalf("views mismatch across modes: %v vs %v",
					secretViewIDs(results["WithScopeReadBatch"].views),
					secretViewIDs(results["FallbackWithScope"].views))
			}
		}
	})

	t.Run("AdminWithProjectID", func(t *testing.T) {
		results := make(map[string]listResult, 2)
		for _, mode := range modes {
			t.Run(mode, func(t *testing.T) {
				db := makeSecretListFixture(t)
				st, base := makeSecretStoreForMode(db, mode)
				svc := NewSecretService(st, nil, nil)
				ctx := secretTestCtx("tnt_1", "usr_admin", authz.TenantAdmin)

				views, err := svc.List(ctx, "", "prj_1")
				if err != nil {
					t.Fatalf("List failed: %v", err)
				}
				results[mode] = listResult{views: views, err: err}

				if db.listMcpCalls.Load() != 0 {
					t.Fatalf("ListMcpServers calls = %d, want 0 for tenantAdmin", db.listMcpCalls.Load())
				}
				wantOrder := []string{"ListProjectRolesOfUser", "GetProject", "GetProjectMemberRole", "ListTenantSecrets"}
				if !slices.Equal(db.queryOrder, wantOrder) {
					t.Fatalf("queryOrder = %v, want %v", db.queryOrder, wantOrder)
				}
				if mode == "WithScopeReadBatch" {
					if base.rtts.Load() != 1 || base.batchCalls.Load() != 1 {
						t.Fatalf("batch RTTs=%d batchCalls=%d, want 1/1", base.rtts.Load(), base.batchCalls.Load())
					}
				} else if base.rtts.Load() != 6 {
					t.Fatalf("fallback RTTs = %d, want 6", base.rtts.Load())
				}
			})
		}
		if len(results) == 2 {
			if !reflect.DeepEqual(results["WithScopeReadBatch"].views, results["FallbackWithScope"].views) {
				t.Fatalf("views mismatch across modes: %v vs %v",
					secretViewIDs(results["WithScopeReadBatch"].views),
					secretViewIDs(results["FallbackWithScope"].views))
			}
		}
	})

	t.Run("AdminWithProjectID_GetProjectMemberRoleErrorPrecedence", func(t *testing.T) {
		roleErr := errors.New("project_members db outage")
		secretsErr := errors.New("secrets db outage")
		results := make(map[string]listResult, 2)
		for _, mode := range modes {
			t.Run(mode, func(t *testing.T) {
				db := makeSecretListFixture(t)
				db.getRoleErr = roleErr
				db.listSecretsErr = secretsErr
				st, base := makeSecretStoreForMode(db, mode)
				svc := NewSecretService(st, nil, nil)
				ctx := secretTestCtx("tnt_1", "usr_admin", authz.TenantAdmin)

				views, err := svc.List(ctx, "", "prj_1")
				results[mode] = listResult{views: views, err: err}

				if !errors.Is(err, roleErr) {
					t.Fatalf("err = %v, want %v (must preserve GetProjectMemberRole error precedence for tenantAdmin)", err, roleErr)
				}
				if db.listMcpCalls.Load() != 0 {
					t.Fatalf("ListMcpServers calls = %d, want 0", db.listMcpCalls.Load())
				}
				if mode == "WithScopeReadBatch" && base.rtts.Load() != 1 {
					t.Fatalf("batch RTTs = %d, want 1", base.rtts.Load())
				}
			})
		}
		if len(results) == 2 {
			assertSameError(t, "AdminWithProjectID_GetProjectMemberRoleErrorPrecedence",
				results["WithScopeReadBatch"].err, results["FallbackWithScope"].err)
		}
	})

	t.Run("AdminWithProjectID_MissingProject", func(t *testing.T) {
		results := make(map[string]listResult, 2)
		for _, mode := range modes {
			t.Run(mode, func(t *testing.T) {
				db := makeSecretListFixture(t)
				st, base := makeSecretStoreForMode(db, mode)
				svc := NewSecretService(st, nil, nil)
				ctx := secretTestCtx("tnt_1", "usr_admin", authz.TenantAdmin)

				views, err := svc.List(ctx, "", "prj_missing")
				results[mode] = listResult{views: views, err: err}

				var e *errs.Error
				if !errors.As(err, &e) || e.Code != errs.CodeNotFound {
					t.Fatalf("err = %v, want NotFound", err)
				}
				if db.listMcpCalls.Load() != 0 {
					t.Fatalf("ListMcpServers calls = %d, want 0", db.listMcpCalls.Load())
				}
				if mode == "WithScopeReadBatch" && base.rtts.Load() != 1 {
					t.Fatalf("batch RTTs = %d, want 1", base.rtts.Load())
				}
			})
		}
		if len(results) == 2 {
			assertSameError(t, "AdminWithProjectID_MissingProject",
				results["WithScopeReadBatch"].err, results["FallbackWithScope"].err)
		}
	})

	t.Run("ListProjectRolesErrorPrecedenceOverMissingProject", func(t *testing.T) {
		rolesErr := errors.New("list project roles failed")
		results := make(map[string]listResult, 2)
		for _, mode := range modes {
			t.Run(mode, func(t *testing.T) {
				db := makeSecretListFixture(t)
				db.listRolesErr = rolesErr
				st, _ := makeSecretStoreForMode(db, mode)
				svc := NewSecretService(st, nil, nil)
				ctx := secretTestCtx("tnt_1", "usr_member", authz.Member)

				views, err := svc.List(ctx, "", "prj_missing")
				results[mode] = listResult{views: views, err: err}
				if !errors.Is(err, rolesErr) {
					t.Fatalf("err = %v, want %v", err, rolesErr)
				}
			})
		}
		if len(results) == 2 {
			assertSameError(t, "ListProjectRolesErrorPrecedence",
				results["WithScopeReadBatch"].err, results["FallbackWithScope"].err)
		}
	})

	t.Run("NonAdminEmptyRowsSkipsMcp", func(t *testing.T) {
		results := make(map[string]listResult, 2)
		for _, mode := range modes {
			t.Run(mode, func(t *testing.T) {
				db := makeSecretListFixture(t)
				db.secrets = nil
				st, base := makeSecretStoreForMode(db, mode)
				svc := NewSecretService(st, nil, nil)
				ctx := secretTestCtx("tnt_1", "usr_member", authz.Member)

				views, err := svc.List(ctx, "", "prj_1")
				if err != nil {
					t.Fatalf("List failed: %v", err)
				}
				results[mode] = listResult{views: views, err: err}

				if views != nil {
					t.Fatalf("views len=%d (non-nil), want nil empty slice", len(views))
				}
				if db.listMcpCalls.Load() != 0 {
					t.Fatalf("ListMcpServers calls = %d, want 0 when rows empty", db.listMcpCalls.Load())
				}
				if mode == "WithScopeReadBatch" && base.rtts.Load() != 1 {
					t.Fatalf("batch RTTs = %d, want 1", base.rtts.Load())
				}
			})
		}
		if len(results) == 2 {
			if !reflect.DeepEqual(results["WithScopeReadBatch"].views, results["FallbackWithScope"].views) {
				t.Fatalf("views mismatch across modes")
			}
		}
	})

	t.Run("NonAdminNonEmptyGatewayExclusion", func(t *testing.T) {
		results := make(map[string]listResult, 2)
		for _, mode := range modes {
			t.Run(mode, func(t *testing.T) {
				db := makeSecretListFixture(t)
				st, base := makeSecretStoreForMode(db, mode)
				svc := NewSecretService(st, nil, nil)
				ctx := secretTestCtx("tnt_1", "usr_member", authz.Member)

				views, err := svc.List(ctx, "", "")
				if err != nil {
					t.Fatalf("List failed: %v", err)
				}
				results[mode] = listResult{views: views, err: err}

				gotIDs := secretViewIDs(views)
				// Visible to usr_member: sec_tnt_env, sec_tnt_direct, sec_prj2_gw (project_admin of prj_2), sec_usr_member.
				// Excluded: sec_tnt_api (non-admin), sec_tnt_gw (gateway), sec_prj1_gw (gateway + member only), sec_usr_other.
				wantIDs := []string{"sec_tnt_env", "sec_tnt_direct", "sec_prj2_gw", "sec_usr_member"}
				if !slices.Equal(gotIDs, wantIDs) {
					t.Fatalf("visible secret IDs = %v, want %v", gotIDs, wantIDs)
				}
				if db.listMcpCalls.Load() != 1 {
					t.Fatalf("ListMcpServers calls = %d, want 1", db.listMcpCalls.Load())
				}
				if mode == "WithScopeReadBatch" {
					if base.rtts.Load() != 2 || base.batchCalls.Load() != 2 {
						t.Fatalf("batch RTTs=%d batchCalls=%d, want 2/2", base.rtts.Load(), base.batchCalls.Load())
					}
					assertReadOnlyDefaultScopes(t, base.batchScopes, "tnt_1", "usr_member")
				} else if base.rtts.Load() != 7 {
					// Fallback uses 2 sequential WithScope calls (Stage 1: 2 queries + 2 = 4 RTTs, Stage 2: 1 query + 2 = 3 RTTs = 7 RTTs).
					t.Fatalf("fallback RTTs = %d, want 7", base.rtts.Load())
				}
			})
		}
		if len(results) == 2 {
			if !reflect.DeepEqual(results["WithScopeReadBatch"].views, results["FallbackWithScope"].views) {
				t.Fatalf("views mismatch across modes")
			}
		}
	})

	t.Run("NonAdminGatewayMcpJSONErrorParity", func(t *testing.T) {
		results := make(map[string]listResult, 2)
		for _, mode := range modes {
			t.Run(mode, func(t *testing.T) {
				db := makeSecretListFixture(t)
				db.mcpServers = []sqlc.McpServer{
					{
						ID:        "mcp_corrupt",
						TenantID:  "tnt_1",
						Scope:     "tenant",
						Kind:      "remote",
						Config:    []byte(`{invalid-json`),
						SecretIds: []string{"sec_tnt_gw"},
					},
				}
				st, base := makeSecretStoreForMode(db, mode)
				svc := NewSecretService(st, nil, nil)
				ctx := secretTestCtx("tnt_1", "usr_member", authz.Member)

				views, err := svc.List(ctx, "", "prj_1")
				results[mode] = listResult{views: views, err: err}
				if err == nil || !strings.Contains(err.Error(), "decode mcp mcp_corrupt") {
					t.Fatalf("err = %v, want decode mcp mcp_corrupt", err)
				}
				if mode == "WithScopeReadBatch" && base.rtts.Load() != 2 {
					t.Fatalf("batch RTTs = %d, want 2", base.rtts.Load())
				}
			})
		}
		if len(results) == 2 {
			assertSameError(t, "NonAdminGatewayMcpJSONErrorParity",
				results["WithScopeReadBatch"].err, results["FallbackWithScope"].err)
		}
	})

	t.Run("NonAdminUnauthorizedProjectShortCircuitsStage1", func(t *testing.T) {
		results := make(map[string]listResult, 2)
		for _, mode := range modes {
			t.Run(mode, func(t *testing.T) {
				db := makeSecretListFixture(t)
				st, base := makeSecretStoreForMode(db, mode)
				svc := NewSecretService(st, nil, nil)
				ctx := secretTestCtx("tnt_1", "usr_outsider", authz.Member)

				views, err := svc.List(ctx, "", "prj_1")
				results[mode] = listResult{views: views, err: err}
				var e *errs.Error
				if !errors.As(err, &e) || e.Code != errs.CodeNotFound {
					t.Fatalf("err = %v, want NotFound (authz.CanProject hides non-member project)", err)
				}
				if db.listMcpCalls.Load() != 0 {
					t.Fatalf("ListMcpServers calls = %d, want 0", db.listMcpCalls.Load())
				}
				if mode == "WithScopeReadBatch" && base.rtts.Load() != 1 {
					t.Fatalf("batch RTTs = %d, want 1", base.rtts.Load())
				}
			})
		}
		if len(results) == 2 {
			assertSameError(t, "NonAdminUnauthorizedProjectShortCircuitsStage1",
				results["WithScopeReadBatch"].err, results["FallbackWithScope"].err)
		}
	})

	t.Run("InvalidScopeZeroQueries", func(t *testing.T) {
		db := makeSecretListFixture(t)
		st, base := makeSecretStoreForMode(db, "WithScopeReadBatch")
		svc := NewSecretService(st, nil, nil)
		ctx := secretTestCtx("tnt_1", "usr_admin", authz.TenantAdmin)

		_, err := svc.List(ctx, "bogus", "")
		var e *errs.Error
		if !errors.As(err, &e) || e.Code != errs.CodeInvalidArgument {
			t.Fatalf("err = %v, want InvalidArgument", err)
		}
		if base.rtts.Load() != 0 || db.queries.Load() != 0 {
			t.Fatalf("rtts=%d queries=%d, want 0/0", base.rtts.Load(), db.queries.Load())
		}
	})
}

func TestSecretGetReadBatchParity(t *testing.T) {
	type getResult struct {
		view SecretView
		err  error
	}

	modes := []string{"WithScopeReadBatch", "FallbackWithScope"}

	t.Run("AdminVisibleSingleRTT", func(t *testing.T) {
		results := make(map[string]getResult, 2)
		for _, mode := range modes {
			t.Run(mode, func(t *testing.T) {
				db := makeSecretListFixture(t)
				st, base := makeSecretStoreForMode(db, mode)
				svc := NewSecretService(st, nil, nil)
				ctx := secretTestCtx("tnt_1", "usr_admin", authz.TenantAdmin)

				view, err := svc.Get(ctx, "sec_tnt_gw")
				if err != nil {
					t.Fatalf("Get failed: %v", err)
				}
				results[mode] = getResult{view: view, err: err}
				if view.ID != "sec_tnt_gw" {
					t.Fatalf("view.ID = %q, want sec_tnt_gw", view.ID)
				}
				if db.listMcpCalls.Load() != 0 {
					t.Fatalf("ListMcpServers calls = %d, want 0 for tenantAdmin", db.listMcpCalls.Load())
				}
				if mode == "WithScopeReadBatch" {
					if base.rtts.Load() != 1 || base.batchCalls.Load() != 1 {
						t.Fatalf("batch RTTs=%d batchCalls=%d, want 1/1", base.rtts.Load(), base.batchCalls.Load())
					}
					assertReadOnlyDefaultScopes(t, base.batchScopes, "tnt_1", "usr_admin")
					wantOrder := []string{"ListProjectRolesOfUser", "GetSecret"}
					if !slices.Equal(db.queryOrder, wantOrder) {
						t.Fatalf("queryOrder = %v, want %v", db.queryOrder, wantOrder)
					}
				} else if base.rtts.Load() != 4 {
					t.Fatalf("fallback RTTs = %d, want 4", base.rtts.Load())
				}
			})
		}
		if len(results) == 2 {
			if !reflect.DeepEqual(results["WithScopeReadBatch"].view, results["FallbackWithScope"].view) {
				t.Fatalf("view mismatch across modes")
			}
		}
	})

	t.Run("NonAdminMissingSkipsMcp", func(t *testing.T) {
		results := make(map[string]getResult, 2)
		for _, mode := range modes {
			t.Run(mode, func(t *testing.T) {
				db := makeSecretListFixture(t)
				st, base := makeSecretStoreForMode(db, mode)
				svc := NewSecretService(st, nil, nil)
				ctx := secretTestCtx("tnt_1", "usr_member", authz.Member)

				view, err := svc.Get(ctx, "sec_nonexistent")
				results[mode] = getResult{view: view, err: err}
				var e *errs.Error
				if !errors.As(err, &e) || e.Code != errs.CodeNotFound {
					t.Fatalf("err = %v, want NotFound", err)
				}
				if db.listMcpCalls.Load() != 0 {
					t.Fatalf("ListMcpServers calls = %d, want 0", db.listMcpCalls.Load())
				}
				if mode == "WithScopeReadBatch" && base.rtts.Load() != 1 {
					t.Fatalf("batch RTTs = %d, want 1", base.rtts.Load())
				}
			})
		}
		if len(results) == 2 {
			assertSameError(t, "NonAdminMissingSkipsMcp",
				results["WithScopeReadBatch"].err, results["FallbackWithScope"].err)
		}
	})

	t.Run("NonAdminNotBaseVisibleSkipsMcp", func(t *testing.T) {
		results := make(map[string]getResult, 2)
		for _, mode := range modes {
			t.Run(mode, func(t *testing.T) {
				db := makeSecretListFixture(t)
				st, base := makeSecretStoreForMode(db, mode)
				svc := NewSecretService(st, nil, nil)
				ctx := secretTestCtx("tnt_1", "usr_member", authz.Member)

				// Tenant API key is not base-visible to non-admins.
				view, err := svc.Get(ctx, "sec_tnt_api")
				results[mode] = getResult{view: view, err: err}
				var e *errs.Error
				if !errors.As(err, &e) || e.Code != errs.CodeNotFound {
					t.Fatalf("err = %v, want NotFound", err)
				}
				if db.listMcpCalls.Load() != 0 {
					t.Fatalf("ListMcpServers calls = %d, want 0 when not base-visible", db.listMcpCalls.Load())
				}
				if mode == "WithScopeReadBatch" && base.rtts.Load() != 1 {
					t.Fatalf("batch RTTs = %d, want 1", base.rtts.Load())
				}
			})
		}
		if len(results) == 2 {
			assertSameError(t, "NonAdminNotBaseVisibleSkipsMcp",
				results["WithScopeReadBatch"].err, results["FallbackWithScope"].err)
		}
	})

	t.Run("NonAdminBaseVisibleGatewayExcluded", func(t *testing.T) {
		results := make(map[string]getResult, 2)
		for _, mode := range modes {
			t.Run(mode, func(t *testing.T) {
				db := makeSecretListFixture(t)
				st, base := makeSecretStoreForMode(db, mode)
				svc := NewSecretService(st, nil, nil)
				ctx := secretTestCtx("tnt_1", "usr_member", authz.Member)

				// Gateway-proxied tenant secret is base-visible, then excluded by Stage 2 MCP check.
				view, err := svc.Get(ctx, "sec_tnt_gw")
				results[mode] = getResult{view: view, err: err}
				var e *errs.Error
				if !errors.As(err, &e) || e.Code != errs.CodeNotFound {
					t.Fatalf("err = %v, want NotFound", err)
				}
				if db.listMcpCalls.Load() != 1 {
					t.Fatalf("ListMcpServers calls = %d, want 1", db.listMcpCalls.Load())
				}
				if mode == "WithScopeReadBatch" && base.rtts.Load() != 2 {
					t.Fatalf("batch RTTs = %d, want 2", base.rtts.Load())
				}
			})
		}
		if len(results) == 2 {
			assertSameError(t, "NonAdminBaseVisibleGatewayExcluded",
				results["WithScopeReadBatch"].err, results["FallbackWithScope"].err)
		}
	})

	t.Run("NonAdminBaseVisibleAllowed", func(t *testing.T) {
		results := make(map[string]getResult, 2)
		for _, mode := range modes {
			t.Run(mode, func(t *testing.T) {
				db := makeSecretListFixture(t)
				st, base := makeSecretStoreForMode(db, mode)
				svc := NewSecretService(st, nil, nil)
				ctx := secretTestCtx("tnt_1", "usr_member", authz.Member)

				// Gateway-proxied project secret in prj_2 where usr_member is project_admin.
				view, err := svc.Get(ctx, "sec_prj2_gw")
				if err != nil {
					t.Fatalf("Get failed: %v", err)
				}
				results[mode] = getResult{view: view, err: err}
				if view.ID != "sec_prj2_gw" {
					t.Fatalf("view.ID = %q, want sec_prj2_gw", view.ID)
				}
				if db.listMcpCalls.Load() != 1 {
					t.Fatalf("ListMcpServers calls = %d, want 1", db.listMcpCalls.Load())
				}
				if mode == "WithScopeReadBatch" {
					if base.rtts.Load() != 2 || base.batchCalls.Load() != 2 {
						t.Fatalf("batch RTTs=%d batchCalls=%d, want 2/2", base.rtts.Load(), base.batchCalls.Load())
					}
					assertReadOnlyDefaultScopes(t, base.batchScopes, "tnt_1", "usr_member")
				}
			})
		}
		if len(results) == 2 {
			if !reflect.DeepEqual(results["WithScopeReadBatch"].view, results["FallbackWithScope"].view) {
				t.Fatalf("view mismatch across modes")
			}
		}
	})

	t.Run("ListRolesErrorPrecedenceOverMissingSecret", func(t *testing.T) {
		rolesErr := errors.New("roles lookup error")
		results := make(map[string]getResult, 2)
		for _, mode := range modes {
			t.Run(mode, func(t *testing.T) {
				db := makeSecretListFixture(t)
				db.listRolesErr = rolesErr
				st, _ := makeSecretStoreForMode(db, mode)
				svc := NewSecretService(st, nil, nil)
				ctx := secretTestCtx("tnt_1", "usr_member", authz.Member)

				view, err := svc.Get(ctx, "sec_nonexistent")
				results[mode] = getResult{view: view, err: err}
				if !errors.Is(err, rolesErr) {
					t.Fatalf("err = %v, want %v", err, rolesErr)
				}
			})
		}
		if len(results) == 2 {
			assertSameError(t, "ListRolesErrorPrecedenceOverMissingSecret",
				results["WithScopeReadBatch"].err, results["FallbackWithScope"].err)
		}
	})
}

func makeListBindingsFixture(t *testing.T) *secretBatchFakeDB {
	t.Helper()
	const tenantID = "tnt_1"
	nonSelectable := makeTestSecretRow(tenantID, "sec_model_only", domain.SecretScopeTenant, "", "", domain.SecretTypeEnv, "model-only", []string{"prj_1"})
	nonSelectable.Purpose = "model_provider"

	return &secretBatchFakeDB{
		userRoles: map[string][]sqlc.ListProjectRolesOfUserRow{
			"tnt_1:usr_owner": {{ProjectID: "prj_1", Role: authz.ProjectMember}},
			"tnt_1:usr_admin": {{ProjectID: "prj_1", Role: authz.ProjectAdmin}},
		},
		projectRoles: map[secretRoleKey]string{
			{tenantID: tenantID, projectID: "prj_1", userID: "usr_owner"}: authz.ProjectMember,
			{tenantID: tenantID, projectID: "prj_1", userID: "usr_admin"}: authz.ProjectAdmin,
		},
		instances: map[string]sqlc.AgentInstance{
			"ins_1": {
				ID:        "ins_1",
				TenantID:  tenantID,
				ProjectID: "prj_1",
				OwnerID:   "usr_owner",
				State:     string(domain.StateRunning),
			},
		},
		bindings: map[string][]sqlc.Secret{
			"tnt_1:ins_1": {
				makeTestSecretRow(tenantID, "sec_usr_owner", domain.SecretScopeUser, "", "usr_owner", domain.SecretTypeEnv, "a-usr", nil),
				makeTestSecretRow(tenantID, "sec_prj1_env", domain.SecretScopeProject, "prj_1", "", domain.SecretTypeEnv, "b-prj", nil),
				makeTestSecretRow(tenantID, "sec_tnt_env", domain.SecretScopeTenant, "", "", domain.SecretTypeEnv, "c-tnt", []string{"prj_1"}),
				makeTestSecretRow(tenantID, "sec_tnt_gw", domain.SecretScopeTenant, "", "", domain.SecretTypeEnv, "d-gw", []string{"prj_1"}),
				nonSelectable,
			},
		},
		mcpServers: []sqlc.McpServer{
			{
				ID:        "mcp_gw",
				TenantID:  tenantID,
				Scope:     "tenant",
				Kind:      "remote",
				Config:    mustGatewayMCPConfig(t, "sec_tnt_gw"),
				SecretIds: []string{"sec_tnt_gw"},
			},
		},
	}
}

func TestSecretListBindingsReadBatchParity(t *testing.T) {
	type bindingsResult struct {
		bindings []SecretBinding
		err      error
	}

	modes := []string{"WithScopeReadBatch", "FallbackWithScope"}

	t.Run("MissingInstanceSingleRTT", func(t *testing.T) {
		results := make(map[string]bindingsResult, 2)
		for _, mode := range modes {
			t.Run(mode, func(t *testing.T) {
				db := makeListBindingsFixture(t)
				st, base := makeSecretStoreForMode(db, mode)
				svc := NewSecretService(st, nil, nil)
				ctx := secretTestCtx("tnt_1", "usr_owner", authz.Member)

				got, err := svc.ListBindings(ctx, "ins_missing")
				results[mode] = bindingsResult{bindings: got, err: err}
				var e *errs.Error
				if !errors.As(err, &e) || e.Code != errs.CodeNotFound {
					t.Fatalf("err = %v, want NotFound", err)
				}
				if db.getRoleCalls.Load() != 0 || db.listBindingsCalls.Load() != 0 || db.listMcpCalls.Load() != 0 {
					t.Fatalf("unexpected downstream calls: role=%d bindings=%d mcp=%d",
						db.getRoleCalls.Load(), db.listBindingsCalls.Load(), db.listMcpCalls.Load())
				}
				if mode == "WithScopeReadBatch" && base.rtts.Load() != 1 {
					t.Fatalf("batch RTTs = %d, want 1", base.rtts.Load())
				}
			})
		}
		if len(results) == 2 {
			assertSameError(t, "MissingInstanceSingleRTT",
				results["WithScopeReadBatch"].err, results["FallbackWithScope"].err)
		}
	})

	t.Run("ListRolesErrorPrecedenceOverMissingInstance", func(t *testing.T) {
		rolesErr := errors.New("roles db error")
		results := make(map[string]bindingsResult, 2)
		for _, mode := range modes {
			t.Run(mode, func(t *testing.T) {
				db := makeListBindingsFixture(t)
				db.listRolesErr = rolesErr
				st, base := makeSecretStoreForMode(db, mode)
				svc := NewSecretService(st, nil, nil)
				ctx := secretTestCtx("tnt_1", "usr_owner", authz.Member)

				got, err := svc.ListBindings(ctx, "ins_missing")
				results[mode] = bindingsResult{bindings: got, err: err}
				if !errors.Is(err, rolesErr) {
					t.Fatalf("err = %v, want %v", err, rolesErr)
				}
				if mode == "WithScopeReadBatch" && base.rtts.Load() != 1 {
					t.Fatalf("batch RTTs = %d, want 1", base.rtts.Load())
				}
			})
		}
		if len(results) == 2 {
			assertSameError(t, "ListRolesErrorPrecedenceOverMissingInstance",
				results["WithScopeReadBatch"].err, results["FallbackWithScope"].err)
		}
	})

	t.Run("NonOwnerTenantAdminTwoRTTsZeroMcp", func(t *testing.T) {
		results := make(map[string]bindingsResult, 2)
		for _, mode := range modes {
			t.Run(mode, func(t *testing.T) {
				db := makeListBindingsFixture(t)
				st, base := makeSecretStoreForMode(db, mode)
				svc := NewSecretService(st, nil, nil)
				ctx := secretTestCtx("tnt_1", "usr_admin", authz.TenantAdmin)

				got, err := svc.ListBindings(ctx, "ins_1")
				results[mode] = bindingsResult{bindings: got, err: err}
				var e *errs.Error
				if !errors.As(err, &e) || e.Code != errs.CodePermissionDenied || e.Details["action"] != "instance.manage_secrets" {
					t.Fatalf("err = %v, want PermissionDenied(action=instance.manage_secrets)", err)
				}
				if db.listMcpCalls.Load() != 0 {
					t.Fatalf("ListMcpServers calls = %d, want 0", db.listMcpCalls.Load())
				}
				if mode == "WithScopeReadBatch" && base.rtts.Load() != 2 {
					t.Fatalf("batch RTTs = %d, want 2", base.rtts.Load())
				}
			})
		}
		if len(results) == 2 {
			assertSameError(t, "NonOwnerTenantAdminTwoRTTsZeroMcp",
				results["WithScopeReadBatch"].err, results["FallbackWithScope"].err)
		}
	})

	t.Run("OwnerRevokedProjectRoleTwoRTTsZeroMcp", func(t *testing.T) {
		results := make(map[string]bindingsResult, 2)
		for _, mode := range modes {
			t.Run(mode, func(t *testing.T) {
				db := makeListBindingsFixture(t)
				// Tenant admin owns ins_1 (so CanInstance allows), but has no project_members row (revoked).
				inst := db.instances["ins_1"]
				inst.OwnerID = "usr_admin"
				db.instances["ins_1"] = inst
				delete(db.projectRoles, secretRoleKey{tenantID: "tnt_1", projectID: "prj_1", userID: "usr_admin"})

				st, base := makeSecretStoreForMode(db, mode)
				svc := NewSecretService(st, nil, nil)
				ctx := secretTestCtx("tnt_1", "usr_admin", authz.TenantAdmin)

				got, err := svc.ListBindings(ctx, "ins_1")
				results[mode] = bindingsResult{bindings: got, err: err}
				var e *errs.Error
				if !errors.As(err, &e) || e.Code != errs.CodePermissionDenied || !strings.Contains(e.Message, "revoked") {
					t.Fatalf("err = %v, want PermissionDenied(revoked)", err)
				}
				if db.listMcpCalls.Load() != 0 {
					t.Fatalf("ListMcpServers calls = %d, want 0", db.listMcpCalls.Load())
				}
				if mode == "WithScopeReadBatch" && base.rtts.Load() != 2 {
					t.Fatalf("batch RTTs = %d, want 2", base.rtts.Load())
				}
			})
		}
		if len(results) == 2 {
			assertSameError(t, "OwnerRevokedProjectRoleTwoRTTsZeroMcp",
				results["WithScopeReadBatch"].err, results["FallbackWithScope"].err)
		}
	})

	t.Run("EmptyBindingsTwoRTTsNonNilEmptySlice", func(t *testing.T) {
		results := make(map[string]bindingsResult, 2)
		for _, mode := range modes {
			t.Run(mode, func(t *testing.T) {
				db := makeListBindingsFixture(t)
				db.bindings["tnt_1:ins_1"] = nil
				st, base := makeSecretStoreForMode(db, mode)
				svc := NewSecretService(st, nil, nil)
				ctx := secretTestCtx("tnt_1", "usr_owner", authz.Member)

				got, err := svc.ListBindings(ctx, "ins_1")
				if err != nil {
					t.Fatalf("ListBindings failed: %v", err)
				}
				results[mode] = bindingsResult{bindings: got, err: err}
				if got == nil || len(got) != 0 {
					t.Fatalf("got %#v, want non-nil empty []SecretBinding{}", got)
				}
				if db.listMcpCalls.Load() != 0 || db.getRoleCalls.Load() != 1 {
					t.Fatalf("calls: mcp=%d role=%d, want 0/1 (no Stage 3)", db.listMcpCalls.Load(), db.getRoleCalls.Load())
				}
				if mode == "WithScopeReadBatch" {
					if base.rtts.Load() != 2 || base.batchCalls.Load() != 2 {
						t.Fatalf("batch RTTs=%d batchCalls=%d, want 2/2", base.rtts.Load(), base.batchCalls.Load())
					}
					assertReadOnlyDefaultScopes(t, base.batchScopes, "tnt_1", "usr_owner")
				}
			})
		}
		if len(results) == 2 {
			if !reflect.DeepEqual(results["WithScopeReadBatch"].bindings, results["FallbackWithScope"].bindings) {
				t.Fatalf("bindings mismatch across modes")
			}
		}
	})

	t.Run("NonEmptyBindingsThreeRTTsGatewayAndUsableParity", func(t *testing.T) {
		results := make(map[string]bindingsResult, 2)
		for _, mode := range modes {
			t.Run(mode, func(t *testing.T) {
				db := makeListBindingsFixture(t)
				st, base := makeSecretStoreForMode(db, mode)
				svc := NewSecretService(st, nil, nil)
				ctx := secretTestCtx("tnt_1", "usr_owner", authz.Member)

				got, err := svc.ListBindings(ctx, "ins_1")
				if err != nil {
					t.Fatalf("ListBindings failed: %v", err)
				}
				results[mode] = bindingsResult{bindings: got, err: err}

				usableByID := make(map[string]bool, len(got))
				for _, b := range got {
					usableByID[b.Secret.ID] = b.Usable
				}
				wantUsable := map[string]bool{
					"sec_usr_owner":  true,
					"sec_prj1_env":   true,
					"sec_tnt_env":    true,
					"sec_tnt_gw":     false,
					"sec_model_only": false,
				}
				if !reflect.DeepEqual(usableByID, wantUsable) {
					t.Fatalf("usable map = %v, want %v", usableByID, wantUsable)
				}
				if db.listMcpCalls.Load() != 1 || db.getRoleCalls.Load() != 2 {
					t.Fatalf("calls: mcp=%d role=%d, want 1/2", db.listMcpCalls.Load(), db.getRoleCalls.Load())
				}
				wantOrder := []string{
					"ListProjectRolesOfUser",
					"GetInstance",
					"GetProjectMemberRole",
					"ListInstanceSecretBindings",
					"ListMcpServers",
					"GetProjectMemberRole",
				}
				if !slices.Equal(db.queryOrder, wantOrder) {
					t.Fatalf("queryOrder = %v, want %v", db.queryOrder, wantOrder)
				}
				if mode == "WithScopeReadBatch" {
					if base.rtts.Load() != 3 || base.batchCalls.Load() != 3 {
						t.Fatalf("batch RTTs=%d batchCalls=%d, want 3/3", base.rtts.Load(), base.batchCalls.Load())
					}
					assertReadOnlyDefaultScopes(t, base.batchScopes, "tnt_1", "usr_owner")
				}
			})
		}
		if len(results) == 2 {
			if !reflect.DeepEqual(results["WithScopeReadBatch"].bindings, results["FallbackWithScope"].bindings) {
				t.Fatalf("bindings mismatch across modes")
			}
		}
	})

	t.Run("NonEmptyBindingsConcurrentOwnerRoleRevocationRecheck", func(t *testing.T) {
		results := make(map[string]bindingsResult, 2)
		for _, mode := range modes {
			t.Run(mode, func(t *testing.T) {
				db := makeListBindingsFixture(t)
				// Stage 2 caller role check sees "member", Stage 3 owner role re-check sees ErrNoRows!
				db.projectRoleSeq = []secretRoleOutcome{
					{role: authz.ProjectMember},
					{err: pgx.ErrNoRows},
				}
				st, base := makeSecretStoreForMode(db, mode)
				svc := NewSecretService(st, nil, nil)
				ctx := secretTestCtx("tnt_1", "usr_owner", authz.Member)

				got, err := svc.ListBindings(ctx, "ins_1")
				if err != nil {
					t.Fatalf("ListBindings failed: %v", err)
				}
				results[mode] = bindingsResult{bindings: got, err: err}

				usableByID := make(map[string]bool, len(got))
				for _, b := range got {
					usableByID[b.Secret.ID] = b.Usable
				}
				// When ownerIsProjectMember == false, domain.SecretUsable returns false for all scopes.
				wantUsable := map[string]bool{
					"sec_usr_owner":  false,
					"sec_prj1_env":   false,
					"sec_tnt_env":    false,
					"sec_tnt_gw":     false,
					"sec_model_only": false,
				}
				if !reflect.DeepEqual(usableByID, wantUsable) {
					t.Fatalf("usable map after concurrent role revocation = %v, want %v", usableByID, wantUsable)
				}
				if mode == "WithScopeReadBatch" && base.rtts.Load() != 3 {
					t.Fatalf("batch RTTs = %d, want 3", base.rtts.Load())
				}
			})
		}
		if len(results) == 2 {
			if !reflect.DeepEqual(results["WithScopeReadBatch"].bindings, results["FallbackWithScope"].bindings) {
				t.Fatalf("bindings mismatch across modes")
			}
		}
	})

	t.Run("NonEmptyBindingsMcpJSONErrorPrecedenceOverFinalRoleError", func(t *testing.T) {
		roleErr := errors.New("stage3 owner role db error")
		results := make(map[string]bindingsResult, 2)
		for _, mode := range modes {
			t.Run(mode, func(t *testing.T) {
				db := makeListBindingsFixture(t)
				db.mcpServers = []sqlc.McpServer{
					{
						ID:        "mcp_bad_json",
						TenantID:  "tnt_1",
						Scope:     "tenant",
						Kind:      "remote",
						Config:    []byte(`{bad`),
						SecretIds: []string{"sec_tnt_gw"},
					},
				}
				db.projectRoleSeq = []secretRoleOutcome{
					{role: authz.ProjectMember},
					{err: roleErr},
				}
				st, _ := makeSecretStoreForMode(db, mode)
				svc := NewSecretService(st, nil, nil)
				ctx := secretTestCtx("tnt_1", "usr_owner", authz.Member)

				got, err := svc.ListBindings(ctx, "ins_1")
				results[mode] = bindingsResult{bindings: got, err: err}
				if err == nil || !strings.Contains(err.Error(), "decode mcp mcp_bad_json") {
					t.Fatalf("err = %v, want decode mcp mcp_bad_json", err)
				}
			})
		}
		if len(results) == 2 {
			assertSameError(t, "NonEmptyBindingsMcpJSONErrorPrecedenceOverFinalRoleError",
				results["WithScopeReadBatch"].err, results["FallbackWithScope"].err)
		}
	})
}

// Legacy sequential implementations kept strictly in tests for symmetric Before vs After RTT benchmarks.
func legacySecretList(ctx context.Context, s *SecretService, scope, projectID string) ([]SecretView, error) {
	if scope != "" && scope != domain.SecretScopeTenant && scope != domain.SecretScopeProject && scope != domain.SecretScopeUser {
		return nil, invalidArgument("scope", errors.New("must be tenant, project or user"))
	}
	var out []SecretView
	err := s.withAccess(ctx, func(q *sqlc.Queries, a secretAccess) error {
		if projectID != "" {
			if err := projectVisible(ctx, q, a.tenantID, projectID, a.p); err != nil {
				return err
			}
		}
		rows, err := q.ListTenantSecrets(ctx, sqlc.ListTenantSecretsParams{TenantID: a.tenantID, UserID: a.p.UserID})
		if err != nil {
			return err
		}
		var gwSecrets map[string]bool
		if !a.tenantAdmin && len(rows) > 0 {
			if gwSecrets, err = gatewayMcpSecretSet(ctx, q, a.tenantID); err != nil {
				return err
			}
		}
		for _, r := range rows {
			if !a.visibleWithGateway(r, gwSecrets) || (scope != "" && r.Scope != scope) {
				continue
			}
			if projectID != "" && !availableInProject(r, projectID) {
				continue
			}
			out = append(out, newSecretView(r))
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list secrets: %w", err)
	}
	return out, nil
}

func legacySecretGet(ctx context.Context, s *SecretService, id string) (SecretView, error) {
	var out SecretView
	err := s.withAccess(ctx, func(q *sqlc.Queries, a secretAccess) error {
		r, err := loadVisibleSecret(ctx, q, a, id, false)
		if err != nil {
			return err
		}
		out = newSecretView(r)
		return nil
	})
	if err != nil {
		return SecretView{}, fmt.Errorf("get secret: %w", err)
	}
	return out, nil
}

func legacySecretListBindings(ctx context.Context, s *SecretService, instanceID string) ([]SecretBinding, error) {
	sc, p, err := tenantAuth(ctx, authz.TenantRead)
	if err != nil {
		return nil, fmt.Errorf("list secret bindings: %w", err)
	}
	sc.ReadOnly = true
	var out []SecretBinding
	err = s.store.WithScope(ctx, sc, func(q *sqlc.Queries) error {
		a, err := s.access(ctx, q, sc.TenantID, p)
		if err != nil {
			return err
		}
		inst, err := ownerOfInstance(ctx, q, a.tenantID, instanceID, a.p)
		if err != nil {
			return err
		}
		out, err = instanceBindings(ctx, q, inst)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("list secret bindings: %w", err)
	}
	return out, nil
}

func legacyCheckAllowedProjects(ctx context.Context, q *sqlc.Queries, tenantID string, projects []string) ([]string, error) {
	out := slices.Clone(projects)
	slices.Sort(out)
	out = slices.Compact(out)
	if len(out) > 200 {
		return nil, invalidArgument("allowed_project_ids", errors.New("at most 200 projects"))
	}
	for _, id := range out {
		if _, err := q.GetProject(ctx, sqlc.GetProjectParams{TenantID: tenantID, ID: id}); errors.Is(err, pgx.ErrNoRows) {
			return nil, invalidArgument("allowed_project_ids", fmt.Errorf("project %s does not exist", id))
		} else if err != nil {
			return nil, err
		}
	}
	if out == nil {
		out = []string{}
	}
	return out, nil
}

func makeBenchListFixture(b *testing.B) *secretBatchFakeDB {
	b.Helper()
	const tenantID = "tnt_1"
	return &secretBatchFakeDB{
		skipHistory: true,
		projects: map[string]sqlc.Project{
			"prj_1": {ID: "prj_1", TenantID: tenantID},
			"prj_2": {ID: "prj_2", TenantID: tenantID},
		},
		userRoles: map[string][]sqlc.ListProjectRolesOfUserRow{
			"tnt_1:usr_admin":  {{ProjectID: "prj_1", Role: authz.ProjectAdmin}},
			"tnt_1:usr_member": {{ProjectID: "prj_1", Role: authz.ProjectMember}, {ProjectID: "prj_2", Role: authz.ProjectAdmin}},
		},
		projectRoles: map[secretRoleKey]string{
			{tenantID: tenantID, projectID: "prj_1", userID: "usr_admin"}:  authz.ProjectAdmin,
			{tenantID: tenantID, projectID: "prj_1", userID: "usr_member"}: authz.ProjectMember,
			{tenantID: tenantID, projectID: "prj_2", userID: "usr_member"}: authz.ProjectAdmin,
		},
		secrets: []sqlc.Secret{
			makeTestSecretRow(tenantID, "sec_tnt_env", domain.SecretScopeTenant, "", "", domain.SecretTypeEnv, "tnt-env", []string{"prj_1"}),
			makeTestSecretRow(tenantID, "sec_tnt_gw", domain.SecretScopeTenant, "", "", domain.SecretTypeEnv, "tnt-gw", []string{"prj_1"}),
			makeTestSecretRow(tenantID, "sec_prj1_env", domain.SecretScopeProject, "prj_1", "", domain.SecretTypeEnv, "prj1-env", nil),
			makeTestSecretRow(tenantID, "sec_usr_member", domain.SecretScopeUser, "", "usr_member", domain.SecretTypeEnv, "usr-member", nil),
		},
		mcpServers: []sqlc.McpServer{
			{
				ID:        "mcp_gw_tnt",
				TenantID:  tenantID,
				Scope:     "tenant",
				Kind:      "remote",
				Config:    mustGatewayMCPConfig(b, "sec_tnt_gw"),
				SecretIds: []string{"sec_tnt_gw"},
			},
		},
	}
}

func makeBenchListBindingsFixture(b *testing.B) *secretBatchFakeDB {
	b.Helper()
	const tenantID = "tnt_1"
	return &secretBatchFakeDB{
		skipHistory: true,
		userRoles: map[string][]sqlc.ListProjectRolesOfUserRow{
			"tnt_1:usr_owner": {{ProjectID: "prj_1", Role: authz.ProjectMember}},
		},
		projectRoles: map[secretRoleKey]string{
			{tenantID: tenantID, projectID: "prj_1", userID: "usr_owner"}: authz.ProjectMember,
		},
		instances: map[string]sqlc.AgentInstance{
			"ins_1": {
				ID:        "ins_1",
				TenantID:  tenantID,
				ProjectID: "prj_1",
				OwnerID:   "usr_owner",
				State:     string(domain.StateRunning),
			},
		},
		bindings: map[string][]sqlc.Secret{
			"tnt_1:ins_1": {
				makeTestSecretRow(tenantID, "sec_usr_owner", domain.SecretScopeUser, "", "usr_owner", domain.SecretTypeEnv, "a-usr", nil),
				makeTestSecretRow(tenantID, "sec_prj1_env", domain.SecretScopeProject, "prj_1", "", domain.SecretTypeEnv, "b-prj", nil),
				makeTestSecretRow(tenantID, "sec_tnt_gw", domain.SecretScopeTenant, "", "", domain.SecretTypeEnv, "c-gw", []string{"prj_1"}),
			},
		},
		mcpServers: []sqlc.McpServer{
			{
				ID:        "mcp_gw",
				TenantID:  tenantID,
				Scope:     "tenant",
				Kind:      "remote",
				Config:    mustGatewayMCPConfig(b, "sec_tnt_gw"),
				SecretIds: []string{"sec_tnt_gw"},
			},
		},
	}
}

func BenchmarkSecretReadBatch(b *testing.B) {
	const rttDelay = 5 * time.Millisecond

	b.Run("ListBindings/Before_WithScope_8RTTs", func(b *testing.B) {
		db := makeBenchListBindingsFixture(b)
		st := &secretBatchFallbackStore{
			secretBatchBaseStore: secretBatchBaseStore{db: db, rttDelay: rttDelay, skipHistory: true},
		}
		svc := NewSecretService(st, nil, nil)
		ctx := secretTestCtx("tnt_1", "usr_owner", authz.Member)

		b.ResetTimer()
		for range b.N {
			if _, err := legacySecretListBindings(ctx, svc, "ins_1"); err != nil {
				b.Fatalf("legacySecretListBindings: %v", err)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
		b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		b.ReportMetric(float64(st.txs.Load())/float64(b.N), "txs/op")
	})

	b.Run("ListBindings/After_WithScopeReadBatch_3RTTs", func(b *testing.B) {
		db := makeBenchListBindingsFixture(b)
		st := &secretBatchStore{
			secretBatchBaseStore: secretBatchBaseStore{db: db, rttDelay: rttDelay, skipHistory: true},
		}
		svc := NewSecretService(st, nil, nil)
		ctx := secretTestCtx("tnt_1", "usr_owner", authz.Member)

		b.ResetTimer()
		for range b.N {
			if _, err := svc.ListBindings(ctx, "ins_1"); err != nil {
				b.Fatalf("ListBindings: %v", err)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
		b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		b.ReportMetric(float64(st.txs.Load())/float64(b.N), "txs/op")
	})

	b.Run("List_AdminWithProject/Before_WithScope_6RTTs", func(b *testing.B) {
		db := makeBenchListFixture(b)
		st := &secretBatchFallbackStore{
			secretBatchBaseStore: secretBatchBaseStore{db: db, rttDelay: rttDelay, skipHistory: true},
		}
		svc := NewSecretService(st, nil, nil)
		ctx := secretTestCtx("tnt_1", "usr_admin", authz.TenantAdmin)

		b.ResetTimer()
		for range b.N {
			if _, err := legacySecretList(ctx, svc, "", "prj_1"); err != nil {
				b.Fatalf("legacySecretList: %v", err)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
		b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		b.ReportMetric(float64(st.txs.Load())/float64(b.N), "txs/op")
	})

	b.Run("List_AdminWithProject/After_WithScopeReadBatch_1RTT", func(b *testing.B) {
		db := makeBenchListFixture(b)
		st := &secretBatchStore{
			secretBatchBaseStore: secretBatchBaseStore{db: db, rttDelay: rttDelay, skipHistory: true},
		}
		svc := NewSecretService(st, nil, nil)
		ctx := secretTestCtx("tnt_1", "usr_admin", authz.TenantAdmin)

		b.ResetTimer()
		for range b.N {
			if _, err := svc.List(ctx, "", "prj_1"); err != nil {
				b.Fatalf("List: %v", err)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
		b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		b.ReportMetric(float64(st.txs.Load())/float64(b.N), "txs/op")
	})

	b.Run("List_NonAdminWithProject/Before_WithScope_7RTTs", func(b *testing.B) {
		db := makeBenchListFixture(b)
		st := &secretBatchFallbackStore{
			secretBatchBaseStore: secretBatchBaseStore{db: db, rttDelay: rttDelay, skipHistory: true},
		}
		svc := NewSecretService(st, nil, nil)
		ctx := secretTestCtx("tnt_1", "usr_member", authz.Member)

		b.ResetTimer()
		for range b.N {
			if _, err := legacySecretList(ctx, svc, "", "prj_1"); err != nil {
				b.Fatalf("legacySecretList: %v", err)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
		b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		b.ReportMetric(float64(st.txs.Load())/float64(b.N), "txs/op")
	})

	b.Run("List_NonAdminWithProject/After_WithScopeReadBatch_2RTTs", func(b *testing.B) {
		db := makeBenchListFixture(b)
		st := &secretBatchStore{
			secretBatchBaseStore: secretBatchBaseStore{db: db, rttDelay: rttDelay, skipHistory: true},
		}
		svc := NewSecretService(st, nil, nil)
		ctx := secretTestCtx("tnt_1", "usr_member", authz.Member)

		b.ResetTimer()
		for range b.N {
			if _, err := svc.List(ctx, "", "prj_1"); err != nil {
				b.Fatalf("List: %v", err)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
		b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		b.ReportMetric(float64(st.txs.Load())/float64(b.N), "txs/op")
	})

	b.Run("Get_NonAdminVisible/Before_WithScope_5RTTs", func(b *testing.B) {
		db := makeBenchListFixture(b)
		st := &secretBatchFallbackStore{
			secretBatchBaseStore: secretBatchBaseStore{db: db, rttDelay: rttDelay, skipHistory: true},
		}
		svc := NewSecretService(st, nil, nil)
		ctx := secretTestCtx("tnt_1", "usr_member", authz.Member)

		b.ResetTimer()
		for range b.N {
			if _, err := legacySecretGet(ctx, svc, "sec_tnt_env"); err != nil {
				b.Fatalf("legacySecretGet: %v", err)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
		b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		b.ReportMetric(float64(st.txs.Load())/float64(b.N), "txs/op")
	})

	b.Run("Get_NonAdminVisible/After_WithScopeReadBatch_2RTTs", func(b *testing.B) {
		db := makeBenchListFixture(b)
		st := &secretBatchStore{
			secretBatchBaseStore: secretBatchBaseStore{db: db, rttDelay: rttDelay, skipHistory: true},
		}
		svc := NewSecretService(st, nil, nil)
		ctx := secretTestCtx("tnt_1", "usr_member", authz.Member)

		b.ResetTimer()
		for range b.N {
			if _, err := svc.Get(ctx, "sec_tnt_env"); err != nil {
				b.Fatalf("Get: %v", err)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
		b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		b.ReportMetric(float64(st.txs.Load())/float64(b.N), "txs/op")
	})

	b.Run("CheckAllowedProjects_50IDs/Before_PerIDGetProject_50Queries", func(b *testing.B) {
		const tenantID = "tnt_1"
		projs := make(map[string]sqlc.Project, 50)
		ids := make([]string, 50)
		for i := range 50 {
			id := fmt.Sprintf("prj_%03d", i+1)
			projs[id] = sqlc.Project{ID: id, TenantID: tenantID}
			ids[i] = id
		}
		db := &secretBatchFakeDB{skipHistory: true, projects: projs}
		var rtts atomic.Int64
		q := sqlc.New(&secretCountingDBTX{
			db: db,
			onCall: func() {
				rtts.Add(1)
				time.Sleep(rttDelay)
			},
		})
		ctx := context.Background()

		b.ResetTimer()
		for range b.N {
			if _, err := legacyCheckAllowedProjects(ctx, q, tenantID, ids); err != nil {
				b.Fatalf("legacyCheckAllowedProjects: %v", err)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(rtts.Load())/float64(b.N), "rtts/op")
		b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
	})

	b.Run("CheckAllowedProjects_50IDs/After_CountProjectsByIDs_1Query", func(b *testing.B) {
		const tenantID = "tnt_1"
		projs := make(map[string]sqlc.Project, 50)
		ids := make([]string, 50)
		for i := range 50 {
			id := fmt.Sprintf("prj_%03d", i+1)
			projs[id] = sqlc.Project{ID: id, TenantID: tenantID}
			ids[i] = id
		}
		db := &secretBatchFakeDB{skipHistory: true, projects: projs}
		var rtts atomic.Int64
		q := sqlc.New(&secretCountingDBTX{
			db: db,
			onCall: func() {
				rtts.Add(1)
				time.Sleep(rttDelay)
			},
		})
		ctx := context.Background()

		b.ResetTimer()
		for range b.N {
			if _, err := checkAllowedProjects(ctx, q, tenantID, ids); err != nil {
				b.Fatalf("checkAllowedProjects: %v", err)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(rtts.Load())/float64(b.N), "rtts/op")
		b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
	})
}
