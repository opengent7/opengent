package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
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
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type acpBatchEvent struct {
	txID       int64
	kind       string // "direct" or "batch"
	queryNames []string
}

type acpBatchWarning struct {
	tenantID   string
	projectID  string
	instanceID string
	ownerID    string
	eventType  string
	data       map[string]any
}

type acpDeliveryFakeDB struct {
	mu sync.Mutex

	persistedInstance *sqlc.AgentInstance
	runtimeVersions   map[string]sqlc.RuntimeVersion
	agents            []sqlc.AgentDefinition
	tenantAgents      []sqlc.TenantAgent
	agentVersions     []sqlc.AgentVersion
	tenantProviders   []sqlc.TenantProvider

	lockInstanceErr        error
	getRuntimeVersionErr   error
	listAgentsErr          error
	listTenantAgentsErr    error
	listAgentVersionsErr   error
	listTenantProvidersErr error
	emitEventErr           error
	setResolvedErr         error
	insertAuditErr         error

	skipHistory bool

	queries          atomic.Int64
	sqlNames         []string
	tenantIDArgs     []string
	emittedWarnings  []acpBatchWarning
	resolvedUpdates  []sqlc.SetInstanceResolvedAgentVersionsParams
	auditActions     []string
	auditResourceIDs []string
}

func acpSQLName(query string) string {
	line, _, _ := strings.Cut(query, "\n")
	line = strings.TrimPrefix(line, "-- name: ")
	name, _, _ := strings.Cut(line, " ")
	return strings.TrimSpace(name)
}

func (db *acpDeliveryFakeDB) recordSQL(query string) string {
	db.queries.Add(1)
	name := acpSQLName(query)
	if !db.skipHistory {
		db.mu.Lock()
		db.sqlNames = append(db.sqlNames, name)
		db.mu.Unlock()
	}
	return name
}

func (db *acpDeliveryFakeDB) Exec(_ context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	name := db.recordSQL(query)
	switch name {
	case "EmitInstanceEvent":
		if db.emitEventErr != nil {
			return pgconn.CommandTag{}, db.emitEventErr
		}
		if !db.skipHistory && len(args) >= 6 {
			var payload map[string]any
			if raw, ok := args[5].([]byte); ok && len(raw) > 0 {
				_ = json.Unmarshal(raw, &payload)
			}
			db.mu.Lock()
			db.emittedWarnings = append(db.emittedWarnings, acpBatchWarning{
				tenantID:   fmt.Sprint(args[0]),
				projectID:  fmt.Sprint(args[1]),
				instanceID: fmt.Sprint(args[2]),
				ownerID:    fmt.Sprint(args[3]),
				eventType:  fmt.Sprint(args[4]),
				data:       payload,
			})
			db.mu.Unlock()
		}
		return pgconn.NewCommandTag("SELECT 1"), nil

	case "InsertAuditLog":
		if db.insertAuditErr != nil {
			return pgconn.CommandTag{}, db.insertAuditErr
		}
		if !db.skipHistory && len(args) >= 10 {
			db.mu.Lock()
			db.auditActions = append(db.auditActions, fmt.Sprint(args[7]))
			if resID, ok := args[9].(pgtype.Text); ok && resID.Valid {
				db.auditResourceIDs = append(db.auditResourceIDs, resID.String)
			} else {
				db.auditResourceIDs = append(db.auditResourceIDs, fmt.Sprint(args[9]))
			}
			db.mu.Unlock()
		}
		return pgconn.NewCommandTag("INSERT 0 1"), nil

	default:
		return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec %q: %s", name, query)
	}
}

func (db *acpDeliveryFakeDB) Query(_ context.Context, query string, args ...any) (pgx.Rows, error) {
	name := db.recordSQL(query)
	switch name {
	case "ListAgentDefinitions":
		if db.listAgentsErr != nil {
			return nil, db.listAgentsErr
		}
		return &structRows[sqlc.AgentDefinition]{rows: slices.Clone(db.agents), idx: -1}, nil

	case "ListTenantAgents":
		if !db.skipHistory && len(args) > 0 {
			db.mu.Lock()
			db.tenantIDArgs = append(db.tenantIDArgs, fmt.Sprint(args[0]))
			db.mu.Unlock()
		}
		if db.listTenantAgentsErr != nil {
			return nil, db.listTenantAgentsErr
		}
		return &structRows[sqlc.TenantAgent]{rows: slices.Clone(db.tenantAgents), idx: -1}, nil

	case "ListAllAgentVersions":
		if db.listAgentVersionsErr != nil {
			return nil, db.listAgentVersionsErr
		}
		return &structRows[sqlc.AgentVersion]{rows: slices.Clone(db.agentVersions), idx: -1}, nil

	case "ListTenantProviders":
		if !db.skipHistory && len(args) > 0 {
			db.mu.Lock()
			db.tenantIDArgs = append(db.tenantIDArgs, fmt.Sprint(args[0]))
			db.mu.Unlock()
		}
		if db.listTenantProvidersErr != nil {
			return nil, db.listTenantProvidersErr
		}
		return &structRows[sqlc.TenantProvider]{rows: slices.Clone(db.tenantProviders), idx: -1}, nil

	default:
		return nil, fmt.Errorf("unexpected Query %q: %s", name, query)
	}
}

func (db *acpDeliveryFakeDB) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	name := db.recordSQL(query)
	switch name {
	case "LockInstance":
		if !strings.Contains(query, "FOR UPDATE") {
			return errRow{err: errors.New("LockInstance query missing FOR UPDATE")}
		}
		if db.lockInstanceErr != nil {
			return errRow{err: db.lockInstanceErr}
		}
		if db.persistedInstance == nil {
			return errRow{err: pgx.ErrNoRows}
		}
		tenantID := fmt.Sprint(args[0])
		instID := fmt.Sprint(args[1])
		if db.persistedInstance.TenantID != tenantID || db.persistedInstance.ID != instID {
			return errRow{err: pgx.ErrNoRows}
		}
		inst := *db.persistedInstance
		return funcRow{scan: func(dest ...any) error {
			return scanStructFields(inst, dest...)
		}}

	case "GetRuntimeVersionByID":
		if db.getRuntimeVersionErr != nil {
			return errRow{err: db.getRuntimeVersionErr}
		}
		id := fmt.Sprint(args[0])
		rv, ok := db.runtimeVersions[id]
		if !ok {
			return errRow{err: pgx.ErrNoRows}
		}
		return funcRow{scan: func(dest ...any) error {
			return scanStructFields(rv, dest...)
		}}

	case "SetInstanceResolvedAgentVersions":
		if db.setResolvedErr != nil {
			return errRow{err: db.setResolvedErr}
		}
		raw, _ := args[0].([]byte)
		tenantID := fmt.Sprint(args[1])
		instID := fmt.Sprint(args[2])
		var updated sqlc.AgentInstance
		if !db.skipHistory {
			db.mu.Lock()
			db.resolvedUpdates = append(db.resolvedUpdates, sqlc.SetInstanceResolvedAgentVersionsParams{
				ResolvedAgentVersions: append([]byte(nil), raw...),
				TenantID:              tenantID,
				ID:                    instID,
			})
			if db.persistedInstance != nil {
				db.persistedInstance.ResolvedAgentVersions = append([]byte(nil), raw...)
				updated = *db.persistedInstance
			} else {
				updated = sqlc.AgentInstance{ID: instID, TenantID: tenantID, ResolvedAgentVersions: append([]byte(nil), raw...)}
			}
			db.mu.Unlock()
		} else if db.persistedInstance != nil {
			updated = *db.persistedInstance
			updated.ResolvedAgentVersions = append([]byte(nil), raw...)
		}
		return funcRow{scan: func(dest ...any) error {
			return scanStructFields(updated, dest...)
		}}

	default:
		return errRow{err: fmt.Errorf("unexpected QueryRow %q: %s", name, query)}
	}
}

type acpDeliveryBatchStore struct {
	db          *acpDeliveryFakeDB
	enableTx    bool
	rttDelay    time.Duration
	skipHistory bool

	mu               sync.Mutex
	withScopeScopes  []store.Scope
	withScopeTxScope []store.Scope
	events           []acpBatchEvent
	batchQueryNames  [][]string

	nextTxID         atomic.Int64
	openBatches      atomic.Int64
	closedBatches    atomic.Int64
	withScopeCalls   atomic.Int64
	withScopeTxCalls atomic.Int64
	sentBatches      atomic.Int64
	directQueries    atomic.Int64
	queryStages      atomic.Int64
	rtts             atomic.Int64
}

func (s *acpDeliveryBatchStore) addRTT(n int64) {
	s.rtts.Add(n)
	if s.rttDelay > 0 {
		time.Sleep(time.Duration(n) * s.rttDelay)
	}
}

func (s *acpDeliveryBatchStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *acpDeliveryBatchStore) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	return s.WithScope(ctx, store.Scope{}, fn)
}

func (s *acpDeliveryBatchStore) WithScope(_ context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	s.withScopeCalls.Add(1)
	txID := s.nextTxID.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeScopes = append(s.withScopeScopes, scope)
		s.mu.Unlock()
	}
	// Matches store.runScopeOnConn: 1 RTT for batched BEGIN+set_config, 1 RTT for COMMIT.
	s.addRTT(1)
	err := fn(sqlc.New(&acpDirectDBTX{store: s, txID: txID}))
	s.addRTT(1)
	return err
}

func (s *acpDeliveryBatchStore) WithScopeTx(_ context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	s.withScopeTxCalls.Add(1)
	txID := s.nextTxID.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeTxScope = append(s.withScopeTxScope, scope)
		s.mu.Unlock()
	}
	// Matches store.WithScopeTx: 1 RTT for BEGIN + 1 RTT for set_config + 1 RTT for COMMIT.
	s.addRTT(2)
	var err error
	if s.enableTx {
		tx := &acpBatchTx{store: s, txID: txID}
		err = fn(sqlc.New(tx), tx)
	} else {
		err = fn(sqlc.New(&acpDirectDBTX{store: s, txID: txID}), nil)
	}
	s.addRTT(1)
	return err
}

type acpDirectDBTX struct {
	store *acpDeliveryBatchStore
	txID  int64
}

func (d *acpDirectDBTX) onDirect(query string) {
	d.store.directQueries.Add(1)
	d.store.queryStages.Add(1)
	d.store.addRTT(1)
	if !d.store.skipHistory {
		name := acpSQLName(query)
		d.store.mu.Lock()
		d.store.events = append(d.store.events, acpBatchEvent{
			txID:       d.txID,
			kind:       "direct",
			queryNames: []string{name},
		})
		d.store.mu.Unlock()
	}
}

func (d *acpDirectDBTX) Exec(ctx context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	d.onDirect(query)
	return d.store.db.Exec(ctx, query, args...)
}

func (d *acpDirectDBTX) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	d.onDirect(query)
	return d.store.db.Query(ctx, query, args...)
}

func (d *acpDirectDBTX) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	d.onDirect(query)
	return d.store.db.QueryRow(ctx, query, args...)
}

type acpBatchTx struct {
	pgx.Tx
	store *acpDeliveryBatchStore
	txID  int64
}

func (t *acpBatchTx) Exec(ctx context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	return (&acpDirectDBTX{store: t.store, txID: t.txID}).Exec(ctx, query, args...)
}

func (t *acpBatchTx) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	return (&acpDirectDBTX{store: t.store, txID: t.txID}).Query(ctx, query, args...)
}

func (t *acpBatchTx) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	return (&acpDirectDBTX{store: t.store, txID: t.txID}).QueryRow(ctx, query, args...)
}

func (t *acpBatchTx) SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults {
	t.store.sentBatches.Add(1)
	t.store.queryStages.Add(1)
	t.store.openBatches.Add(1)
	t.store.addRTT(1)
	if !t.store.skipHistory {
		names := make([]string, 0, len(b.QueuedQueries))
		for _, qq := range b.QueuedQueries {
			names = append(names, acpSQLName(qq.SQL))
		}
		t.store.mu.Lock()
		t.store.batchQueryNames = append(t.store.batchQueryNames, names)
		t.store.events = append(t.store.events, acpBatchEvent{
			txID:       t.txID,
			kind:       "batch",
			queryNames: names,
		})
		t.store.mu.Unlock()
	}
	return &acpBatchResults{
		ctx:     ctx,
		store:   t.store,
		queries: b.QueuedQueries,
	}
}

type acpBatchResults struct {
	pgx.BatchResults
	ctx     context.Context
	store   *acpDeliveryBatchStore
	queries []*pgx.QueuedQuery
	idx     int
	closed  bool
}

func (r *acpBatchResults) nextQuery() (*pgx.QueuedQuery, error) {
	if r.idx >= len(r.queries) {
		return nil, fmt.Errorf("batch replay consumed more queries than queued (%d)", len(r.queries))
	}
	qq := r.queries[r.idx]
	r.idx++
	return qq, nil
}

func (r *acpBatchResults) Exec() (pgconn.CommandTag, error) {
	qq, err := r.nextQuery()
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return r.store.db.Exec(r.ctx, qq.SQL, qq.Arguments...)
}

func (r *acpBatchResults) Query() (pgx.Rows, error) {
	qq, err := r.nextQuery()
	if err != nil {
		return nil, err
	}
	return r.store.db.Query(r.ctx, qq.SQL, qq.Arguments...)
}

func (r *acpBatchResults) QueryRow() pgx.Row {
	qq, err := r.nextQuery()
	if err != nil {
		return errRow{err: err}
	}
	return r.store.db.QueryRow(r.ctx, qq.SQL, qq.Arguments...)
}

func (r *acpBatchResults) Close() error {
	if !r.closed {
		r.closed = true
		r.store.closedBatches.Add(1)
	}
	return nil
}

type acpDeliveryMode struct {
	name     string
	enableTx bool
}

func acpDeliveryBatchModes() []acpDeliveryMode {
	return []acpDeliveryMode{
		{name: "RealTxSendBatch", enableTx: true},
		{name: "NilTxFallback", enableTx: false},
	}
}

func mustACPJSON(tb testing.TB, v any) []byte {
	tb.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		tb.Fatalf("marshal json: %v", err)
	}
	return b
}

func sampleACPDeliveryFixture(tb testing.TB) (*acpDeliveryFakeDB, sqlc.AgentInstance) {
	tb.Helper()
	now := pgtype.Timestamptz{Time: time.Date(2026, 12, 27, 1, 0, 0, 0, time.UTC), Valid: true}
	imageRef := "registry.test/runtime@sha256:" + strings.Repeat("a", 64)
	inst := sqlc.AgentInstance{
		ID:               "ins_acp_1",
		TenantID:         "tnt_acp_1",
		ProjectID:        "prj_acp_1",
		OwnerID:          "usr_acp_1",
		RuntimeVersionID: "rt_acp_1",
		Image:            imageRef,
		State:            string(domain.StateRunning),
	}
	qwenPkg := mustACPJSON(tb, domain.AgentPackages{
		NPM:       "@qwen-code/qwen-code@1.5.0",
		Integrity: "sha512-" + strings.Repeat("Q", 86) + "==",
	})
	otherPkg := mustACPJSON(tb, domain.AgentPackages{
		NPM:       "@other/acp@2.0.0",
		Integrity: "sha512-" + strings.Repeat("O", 86) + "==",
	})
	persisted := inst
	db := &acpDeliveryFakeDB{
		persistedInstance: &persisted,
		runtimeVersions: map[string]sqlc.RuntimeVersion{
			"rt_acp_1": {
				ID:        "rt_acp_1",
				Version:   "1.12.0",
				ImageRef:  imageRef,
				Status:    domain.RuntimePublished,
				Features:  []string{"acp:qwen-code", "acp:other-acp"},
				CreatedAt: now,
				UpdatedAt: now,
			},
		},
		agents: []sqlc.AgentDefinition{
			{
				ID:               "agt_builtin",
				Key:              "codex",
				DisplayName:      "Codex",
				Kind:             domain.AgentKindBuiltin,
				EnabledByDefault: true,
				VersionPolicy:    []byte(`{}`),
				CreatedAt:        now,
				UpdatedAt:        now,
			},
			{
				ID:               "agt_qwen",
				Key:              domain.QwenCodeKey,
				DisplayName:      "Qwen Code",
				Kind:             domain.AgentKindACP,
				EnabledByDefault: false,
				Acp: mustACPJSON(tb, domain.ACPSpec{
					ModelProviderType: "openai",
					Wrapper:           "qwen",
					Args:              []string{"--acp"},
					AuthMethodID:      "openai-api-key",
				}),
				VersionPolicy: []byte(`{}`),
				CreatedAt:     now,
				UpdatedAt:     now,
			},
			{
				ID:               "agt_other_acp",
				Key:              "other-acp",
				DisplayName:      "Other ACP",
				Kind:             domain.AgentKindACP,
				EnabledByDefault: false,
				Acp: mustACPJSON(tb, domain.ACPSpec{
					ModelProviderType: "anthropic",
					Wrapper:           "other",
				}),
				VersionPolicy: []byte(`{}`),
				CreatedAt:     now,
				UpdatedAt:     now,
			},
		},
		tenantAgents: []sqlc.TenantAgent{
			{
				TenantID:      inst.TenantID,
				AgentID:       "agt_qwen",
				Enabled:       false, // overridden to enabled by TenantProvider below
				Channel:       "stable",
				UpgradePolicy: domain.TenantAgentUpgradeKeep,
				CreatedAt:     now,
				UpdatedAt:     now,
			},
			{
				TenantID:      inst.TenantID,
				AgentID:       "agt_other_acp",
				Enabled:       true, // overridden to disabled by TenantProvider below
				Channel:       "stable",
				UpgradePolicy: domain.TenantAgentUpgradeKeep,
				CreatedAt:     now,
				UpdatedAt:     now,
			},
		},
		agentVersions: []sqlc.AgentVersion{
			{
				ID:        "av_qwen_150",
				AgentID:   "agt_qwen",
				Version:   "1.5.0",
				Status:    domain.AgentVersionPublished,
				Channel:   pgtype.Text{String: "stable", Valid: true},
				Packages:  qwenPkg,
				CreatedAt: now,
				UpdatedAt: now,
			},
			{
				ID:        "av_other_200",
				AgentID:   "agt_other_acp",
				Version:   "2.0.0",
				Status:    domain.AgentVersionPublished,
				Channel:   pgtype.Text{String: "stable", Valid: true},
				Packages:  otherPkg,
				CreatedAt: now,
				UpdatedAt: now,
			},
		},
		tenantProviders: []sqlc.TenantProvider{
			{
				TenantID:  inst.TenantID,
				Driver:    domain.ProviderDriverACPRegistry,
				AcpKey:    domain.QwenCodeKey,
				Enabled:   true,
				UpdatedAt: now,
			},
			{
				TenantID:  inst.TenantID,
				Driver:    domain.ProviderDriverACPRegistry,
				AcpKey:    "other-acp",
				Enabled:   false,
				UpdatedAt: now,
			},
		},
	}
	return db, inst
}

func newTestACPDelivery(st Store) *ACPDelivery {
	now := time.Date(2026, 12, 27, 1, 0, 0, 0, time.UTC)
	d := NewACPDelivery(st, DefaultNPMRegistry, slog.New(slog.NewTextHandler(io.Discard, nil)))
	d.SetAudit(audit.NewRecorder(clocktest.New(now)))
	return d
}

func assertACPDeliveryTxScope(t *testing.T, st *acpDeliveryBatchStore, tenantID string) {
	t.Helper()
	wantScope := store.Scope{TenantID: tenantID}
	if st.withScopeCalls.Load() != 0 {
		t.Fatalf("withScopeCalls = %d, want 0 (instanceAgents must use WithScopeTx)", st.withScopeCalls.Load())
	}
	if st.withScopeTxCalls.Load() != 1 {
		t.Fatalf("withScopeTxCalls = %d, want 1", st.withScopeTxCalls.Load())
	}
	if len(st.withScopeTxScope) != 1 || st.withScopeTxScope[0] != wantScope {
		t.Fatalf("WithScopeTx scope = %+v, want [%+v] (must remain writable default scope for LockInstance)", st.withScopeTxScope, wantScope)
	}
	if st.openBatches.Load() != st.closedBatches.Load() {
		t.Fatalf("openBatches=%d != closedBatches=%d (BatchResults leaked)", st.openBatches.Load(), st.closedBatches.Load())
	}
}

func assertSameTxEvents(t *testing.T, events []acpBatchEvent) {
	t.Helper()
	if len(events) == 0 {
		t.Fatal("expected at least one recorded event")
	}
	txID := events[0].txID
	for i, ev := range events {
		if ev.txID != txID {
			t.Fatalf("event[%d] (%s %v) ran on txID=%d, want same txID=%d", i, ev.kind, ev.queryNames, ev.txID, txID)
		}
	}
}

var wantACPCatalogBatchOrder = []string{
	"ListAgentDefinitions",
	"ListTenantAgents",
	"ListAllAgentVersions",
	"ListTenantProviders",
}

func TestACPDeliveryBatch_ZeroCandidates(t *testing.T) {
	t.Parallel()

	type modeResult struct {
		agents []adapter.ACPAgent
	}
	results := make([]modeResult, 0, 2)

	for _, mode := range acpDeliveryBatchModes() {
		t.Run(mode.name, func(t *testing.T) {
			db, inst := sampleACPDeliveryFixture(t)
			db.agents = []sqlc.AgentDefinition{db.agents[0]} // builtin only -> 0 ACP candidates
			st := &acpDeliveryBatchStore{db: db, enableTx: mode.enableTx}
			svc := newTestACPDelivery(st)

			got, err := svc.InstanceAgentsForConfig(t.Context(), inst, runtimeagent.ConfigRequest{
				ModelProviders: []adapter.ModelProvider{{Type: "openai"}},
			})
			if err != nil {
				t.Fatalf("InstanceAgentsForConfig: %v", err)
			}
			if len(got) != 0 {
				t.Fatalf("got %d agents, want 0", len(got))
			}
			assertACPDeliveryTxScope(t, st, inst.TenantID)
			assertSameTxEvents(t, st.events)

			if len(db.resolvedUpdates) != 0 || len(db.emittedWarnings) != 0 || len(db.auditActions) != 0 {
				t.Fatalf("expected 0 writes on 0 candidates, got updates=%d warnings=%d audits=%d",
					len(db.resolvedUpdates), len(db.emittedWarnings), len(db.auditActions))
			}

			if mode.enableTx {
				if st.sentBatches.Load() != 1 {
					t.Fatalf("sentBatches = %d, want 1", st.sentBatches.Load())
				}
				wantEvents := []acpBatchEvent{
					{txID: 1, kind: "direct", queryNames: []string{"LockInstance"}},
					{txID: 1, kind: "direct", queryNames: []string{"GetRuntimeVersionByID"}},
					{txID: 1, kind: "batch", queryNames: wantACPCatalogBatchOrder},
				}
				if !reflect.DeepEqual(st.events, wantEvents) {
					t.Fatalf("events = %+v, want %+v", st.events, wantEvents)
				}
				if st.rtts.Load() != 6 {
					t.Fatalf("rtts = %d, want 6 (3 tx + 1 lock + 1 runtime + 1 batch)", st.rtts.Load())
				}
			} else {
				if st.sentBatches.Load() != 0 {
					t.Fatalf("sentBatches = %d, want 0", st.sentBatches.Load())
				}
				wantSQL := append([]string{"LockInstance", "GetRuntimeVersionByID"}, wantACPCatalogBatchOrder...)
				if !slices.Equal(db.sqlNames, wantSQL) {
					t.Fatalf("sqlNames = %v, want %v", db.sqlNames, wantSQL)
				}
			}
			results = append(results, modeResult{agents: got})
		})
	}

	if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
		t.Fatalf("RealTxSendBatch vs NilTxFallback mismatch:\n real=%+v\n  nil=%+v", results[0], results[1])
	}
}

func TestACPDeliveryBatch_DeliveredAndPersistedUnderLock(t *testing.T) {
	t.Parallel()

	type modeResult struct {
		agents          []adapter.ACPAgent
		resolvedUpdates []sqlc.SetInstanceResolvedAgentVersionsParams
		auditActions    []string
	}
	results := make([]modeResult, 0, 2)

	for _, mode := range acpDeliveryBatchModes() {
		t.Run(mode.name, func(t *testing.T) {
			db, inst := sampleACPDeliveryFixture(t)
			st := &acpDeliveryBatchStore{db: db, enableTx: mode.enableTx}
			svc := newTestACPDelivery(st)

			got, err := svc.InstanceAgentsForConfig(t.Context(), inst, runtimeagent.ConfigRequest{
				ModelProviders: []adapter.ModelProvider{{Type: "openai"}},
			})
			if err != nil {
				t.Fatalf("InstanceAgentsForConfig: %v", err)
			}
			assertACPDeliveryTxScope(t, st, inst.TenantID)
			assertSameTxEvents(t, st.events)

			if len(got) != 1 {
				t.Fatalf("len(agents) = %d, want 1: %+v", len(got), got)
			}
			if got[0].Key != domain.QwenCodeKey || got[0].Version != "1.5.0" || got[0].Wrapper != "qwen" || got[0].ModelProviderType != "openai" {
				t.Fatalf("unexpected delivered agent: %+v", got[0])
			}
			if !slices.Equal(got[0].Args, []string{"--acp"}) || got[0].AuthMethodID != "openai-api-key" {
				t.Fatalf("unexpected agent args/auth: %+v", got[0])
			}
			if got[0].Package.NPM != "@qwen-code/qwen-code@1.5.0" || got[0].Package.Registry != DefaultNPMRegistry {
				t.Fatalf("unexpected agent package: %+v", got[0].Package)
			}
			if len(db.resolvedUpdates) != 1 {
				t.Fatalf("resolvedUpdates len = %d, want 1", len(db.resolvedUpdates))
			}
			if gotResolved := domain.ParseMemberAgentVersions(db.resolvedUpdates[0].ResolvedAgentVersions); !maps.Equal(gotResolved, map[string]string{domain.QwenCodeKey: "1.5.0"}) {
				t.Fatalf("persisted resolved versions = %v, want {qwen-code: 1.5.0}", gotResolved)
			}
			if !slices.Equal(db.auditActions, []string{"syncInstanceResolvedAgentVersions"}) {
				t.Fatalf("auditActions = %v, want [syncInstanceResolvedAgentVersions]", db.auditActions)
			}
			if len(db.emittedWarnings) != 0 {
				t.Fatalf("unexpected warnings: %+v", db.emittedWarnings)
			}

			if mode.enableTx {
				if st.sentBatches.Load() != 1 {
					t.Fatalf("sentBatches = %d, want 1", st.sentBatches.Load())
				}
				wantEvents := []acpBatchEvent{
					{txID: 1, kind: "direct", queryNames: []string{"LockInstance"}},
					{txID: 1, kind: "direct", queryNames: []string{"GetRuntimeVersionByID"}},
					{txID: 1, kind: "batch", queryNames: wantACPCatalogBatchOrder},
					{txID: 1, kind: "direct", queryNames: []string{"SetInstanceResolvedAgentVersions"}},
					{txID: 1, kind: "direct", queryNames: []string{"InsertAuditLog"}},
				}
				if !reflect.DeepEqual(st.events, wantEvents) {
					t.Fatalf("events = %+v, want %+v", st.events, wantEvents)
				}
			} else {
				if st.sentBatches.Load() != 0 {
					t.Fatalf("sentBatches = %d, want 0", st.sentBatches.Load())
				}
				wantSQL := []string{
					"LockInstance",
					"GetRuntimeVersionByID",
					"ListAgentDefinitions",
					"ListTenantAgents",
					"ListAllAgentVersions",
					"ListTenantProviders",
					"SetInstanceResolvedAgentVersions",
					"InsertAuditLog",
				}
				if !slices.Equal(db.sqlNames, wantSQL) {
					t.Fatalf("sqlNames = %v, want %v", db.sqlNames, wantSQL)
				}
			}

			results = append(results, modeResult{
				agents:          got,
				resolvedUpdates: db.resolvedUpdates,
				auditActions:    db.auditActions,
			})
		})
	}

	if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
		t.Fatalf("RealTxSendBatch vs NilTxFallback mismatch:\n real=%+v\n  nil=%+v", results[0], results[1])
	}
}

func TestACPDeliveryBatch_WarningEmittedUnderLock(t *testing.T) {
	t.Parallel()

	type warningCase struct {
		name             string
		setup            func(db *acpDeliveryFakeDB, inst *sqlc.AgentInstance) runtimeagent.ConfigRequest
		wantAgents       int
		wantWarningCodes []string
		wantPersist      bool
		wantAuditAction  string
	}

	cases := []warningCase{
		{
			name: "ModelProviderMissingEmitsWarningAfterBatch",
			setup: func(_ *acpDeliveryFakeDB, _ *sqlc.AgentInstance) runtimeagent.ConfigRequest {
				return runtimeagent.ConfigRequest{
					ModelProviders: []adapter.ModelProvider{{Type: "anthropic"}},
				}
			},
			wantAgents:       0,
			wantWarningCodes: []string{lifecycle.WarningACPAgentUnavailable},
		},
		{
			name: "GatewayOnlyNoModelRouteEmitsWarningAfterBatch",
			setup: func(_ *acpDeliveryFakeDB, _ *sqlc.AgentInstance) runtimeagent.ConfigRequest {
				return runtimeagent.ConfigRequest{
					ModelGatewayOnly: true,
					ModelProviders:   []adapter.ModelProvider{{Type: "anthropic", Gateway: adapter.GatewayAnthropic}},
				}
			},
			wantAgents:       0,
			wantWarningCodes: []string{lifecycle.WarningNoModelRoute},
		},
		{
			name: "RecordedVersionInvalidatedEmitsWarningAndPersistsUnderLock",
			setup: func(db *acpDeliveryFakeDB, inst *sqlc.AgentInstance) runtimeagent.ConfigRequest {
				inst.ResolvedAgentVersions = []byte(`{"qwen-code":"1.0.0"}`)
				db.persistedInstance.ResolvedAgentVersions = []byte(`{"qwen-code":"1.0.0"}`)
				return runtimeagent.ConfigRequest{
					ModelProviders: []adapter.ModelProvider{{Type: "openai"}},
				}
			},
			wantAgents:       1,
			wantWarningCodes: []string{lifecycle.WarningAgentVersionChanged},
			wantPersist:      true,
			wantAuditAction:  lifecycle.WarningAgentVersionChanged,
		},
	}

	type modeSnapshot struct {
		agents       []adapter.ACPAgent
		warningCodes []string
		auditActions []string
	}
	results := make([]map[string]modeSnapshot, 0, 2)

	for _, mode := range acpDeliveryBatchModes() {
		t.Run(mode.name, func(t *testing.T) {
			modeOut := make(map[string]modeSnapshot, len(cases))
			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					db, inst := sampleACPDeliveryFixture(t)
					cfg := tc.setup(db, &inst)
					st := &acpDeliveryBatchStore{db: db, enableTx: mode.enableTx}
					svc := newTestACPDelivery(st)

					got, err := svc.InstanceAgentsForConfig(t.Context(), inst, cfg)
					if err != nil {
						t.Fatalf("InstanceAgentsForConfig: %v", err)
					}
					assertACPDeliveryTxScope(t, st, inst.TenantID)
					assertSameTxEvents(t, st.events)

					if len(got) != tc.wantAgents {
						t.Fatalf("len(agents) = %d, want %d", len(got), tc.wantAgents)
					}
					gotCodes := make([]string, 0, len(db.emittedWarnings))
					for _, w := range db.emittedWarnings {
						if w.eventType != lifecycle.EventInstanceWarning {
							t.Fatalf("eventType = %q, want %q", w.eventType, lifecycle.EventInstanceWarning)
						}
						gotCodes = append(gotCodes, fmt.Sprint(w.data["code"]))
					}
					if !slices.Equal(gotCodes, tc.wantWarningCodes) {
						t.Fatalf("warning codes = %v, want %v", gotCodes, tc.wantWarningCodes)
					}
					if tc.wantPersist {
						if len(db.resolvedUpdates) != 1 {
							t.Fatalf("resolvedUpdates len = %d, want 1", len(db.resolvedUpdates))
						}
						if !slices.Equal(db.auditActions, []string{tc.wantAuditAction}) {
							t.Fatalf("auditActions = %v, want [%s]", db.auditActions, tc.wantAuditAction)
						}
					} else if len(db.resolvedUpdates) != 0 {
						t.Fatalf("unexpected resolvedUpdates = %+v", db.resolvedUpdates)
					}

					if mode.enableTx {
						if st.sentBatches.Load() != 1 {
							t.Fatalf("sentBatches = %d, want 1", st.sentBatches.Load())
						}
						// LockInstance (0) -> GetRuntimeVersionByID (1) -> SendBatch (2) -> writes (3+)
						if len(st.events) < 4 {
							t.Fatalf("expected >=4 events (lock, runtime, batch, writes), got %+v", st.events)
						}
						if st.events[0].kind != "direct" || !slices.Equal(st.events[0].queryNames, []string{"LockInstance"}) {
							t.Fatalf("event[0] = %+v, want direct LockInstance", st.events[0])
						}
						if st.events[1].kind != "direct" || !slices.Equal(st.events[1].queryNames, []string{"GetRuntimeVersionByID"}) {
							t.Fatalf("event[1] = %+v, want direct GetRuntimeVersionByID", st.events[1])
						}
						if st.events[2].kind != "batch" || !slices.Equal(st.events[2].queryNames, wantACPCatalogBatchOrder) {
							t.Fatalf("event[2] = %+v, want batch %v", st.events[2], wantACPCatalogBatchOrder)
						}
						postNames := make([]string, 0, len(st.events)-3)
						for _, ev := range st.events[3:] {
							if ev.kind != "direct" {
								t.Fatalf("expected direct post-batch write event, got %+v", ev)
							}
							postNames = append(postNames, ev.queryNames...)
						}
						if !slices.Contains(postNames, "EmitInstanceEvent") {
							t.Fatalf("expected EmitInstanceEvent after batch, got %v", postNames)
						}
					} else if st.sentBatches.Load() != 0 {
						t.Fatalf("sentBatches = %d, want 0", st.sentBatches.Load())
					}

					modeOut[tc.name] = modeSnapshot{
						agents:       got,
						warningCodes: gotCodes,
						auditActions: slices.Clone(db.auditActions),
					}
				})
			}
			results = append(results, modeOut)
		})
	}

	if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
		t.Fatalf("RealTxSendBatch vs NilTxFallback mismatch:\n real=%+v\n  nil=%+v", results[0], results[1])
	}
}

func TestACPDeliveryBatch_UnpersistedInstanceSkipsPersist(t *testing.T) {
	t.Parallel()

	type modeResult struct {
		agents []adapter.ACPAgent
	}
	results := make([]modeResult, 0, 2)

	for _, mode := range acpDeliveryBatchModes() {
		t.Run(mode.name, func(t *testing.T) {
			db, inst := sampleACPDeliveryFixture(t)
			db.persistedInstance = nil // LockInstance returns pgx.ErrNoRows
			st := &acpDeliveryBatchStore{db: db, enableTx: mode.enableTx}
			svc := newTestACPDelivery(st)

			got, err := svc.InstanceAgentsForConfig(t.Context(), inst, runtimeagent.ConfigRequest{
				ModelProviders: []adapter.ModelProvider{{Type: "openai"}},
			})
			if err != nil {
				t.Fatalf("InstanceAgentsForConfig: %v", err)
			}
			assertACPDeliveryTxScope(t, st, inst.TenantID)
			assertSameTxEvents(t, st.events)

			if len(got) != 1 || got[0].Key != domain.QwenCodeKey || got[0].Version != "1.5.0" {
				t.Fatalf("unexpected delivered agents: %+v", got)
			}
			if len(db.resolvedUpdates) != 0 || len(db.auditActions) != 0 {
				t.Fatalf("unpersisted instance must not persist resolved versions or audit: updates=%d audits=%d",
					len(db.resolvedUpdates), len(db.auditActions))
			}

			if mode.enableTx {
				wantEvents := []acpBatchEvent{
					{txID: 1, kind: "direct", queryNames: []string{"LockInstance"}},
					{txID: 1, kind: "direct", queryNames: []string{"GetRuntimeVersionByID"}},
					{txID: 1, kind: "batch", queryNames: wantACPCatalogBatchOrder},
				}
				if !reflect.DeepEqual(st.events, wantEvents) {
					t.Fatalf("events = %+v, want %+v", st.events, wantEvents)
				}
			} else if st.sentBatches.Load() != 0 {
				t.Fatalf("sentBatches = %d, want 0", st.sentBatches.Load())
			}

			results = append(results, modeResult{agents: got})
		})
	}

	if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
		t.Fatalf("RealTxSendBatch vs NilTxFallback mismatch:\n real=%+v\n  nil=%+v", results[0], results[1])
	}
}

func legacyACPInstanceAgents(ctx context.Context, d *ACPDelivery, inst sqlc.AgentInstance, providerTypes []string, gw *acpGatewayOnly) ([]adapter.ACPAgent, error) {
	var out []adapter.ACPAgent
	err := d.store.WithScope(ctx, store.Scope{TenantID: inst.TenantID}, func(q *sqlc.Queries) error {
		current, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: inst.TenantID, ID: inst.ID})
		hasPersisted := err == nil
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if hasPersisted {
			inst = current
		}
		rv, _, err := agentRuntimeMetadata(ctx, q, inst, agentRuntimeRunning)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if rv.Status == domain.RuntimeBlocked {
			rv = sqlc.RuntimeVersion{}
		}
		rtCtx := runtimeVersionContextFromRow(rv)
		prevResolved := domain.ParseMemberAgentVersions(inst.ResolvedAgentVersions)
		nextResolved := maps.Clone(prevResolved)

		catalog, err := loadAgentDeliveryCatalog(ctx, q, inst.TenantID, []sqlc.RuntimeCliOverride{})
		if err != nil {
			return err
		}
		providers, err := q.ListTenantProviders(ctx, inst.TenantID)
		if err != nil {
			return err
		}
		candidates, err := catalog.resolveACPAgents(providers, rtCtx, prevResolved)
		if err != nil || len(candidates) == 0 {
			return err
		}
		var changes []map[string]any
		for _, c := range candidates {
			ok, reason := c.delivery(rv.Features, providerTypes)
			if gw != nil && acpGatewayOnlyMissing(c.spec.ModelProviderType, ok, reason, gw.protocols) {
				if err := lifecycle.EmitInstanceWarning(ctx, q, inst,
					noModelRouteWarning(c.agent.Key, acpGatewayProtocol(c.spec.ModelProviderType), gw.reason)); err != nil {
					return err
				}
				continue
			}
			if ok {
				nextResolved[c.agent.Key] = c.version
			} else if !c.enabled || reason == domain.ACPSkipNoVersion {
				delete(nextResolved, c.agent.Key)
			}
			if c.recordedInvalid && prevResolved[c.agent.Key] != nextResolved[c.agent.Key] {
				changes = append(changes, map[string]any{
					"code":             lifecycle.WarningAgentVersionChanged,
					"agent":            c.agent.Key,
					"previous_version": prevResolved[c.agent.Key],
					"version":          nextResolved[c.agent.Key],
					"reason":           domain.VersionWarningRecordedInvalidated,
				})
			}
			if !ok {
				if reason == "" || reason == domain.ACPSkipRuntimeUnsupported {
					continue
				}
				if err := lifecycle.EmitInstanceWarning(ctx, q, inst, map[string]any{
					"code": lifecycle.WarningACPAgentUnavailable, "agent": c.agent.Key, "reason": reason,
				}); err != nil {
					return err
				}
				continue
			}
			out = append(out, d.agentOf(c))
		}
		if hasPersisted {
			if err := persistResolvedAgentVersions(ctx, q, d.audit, inst, "acp", prevResolved, nextResolved, changes...); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("acp agents of %s: %w", inst.ID, err)
	}
	return out, nil
}

func TestACPDeliveryBatch_ErrorPrecedence(t *testing.T) {
	t.Parallel()

	errLock := errors.New("lock instance boom")
	errRuntime := errors.New("get runtime version boom")
	errDefs := errors.New("list agent definitions boom")
	errTenantAgents := errors.New("list tenant agents boom")
	errVersions := errors.New("list all agent versions boom")
	errProviders := errors.New("list tenant providers boom")

	cases := []struct {
		name            string
		mutate          func(db *acpDeliveryFakeDB)
		wantErr         error
		wantBatchInReal int64
	}{
		{
			name: "ListAgentDefinitionsBeatsTenantAgentsAndRest",
			mutate: func(db *acpDeliveryFakeDB) {
				db.listAgentsErr = errDefs
				db.listTenantAgentsErr = errTenantAgents
				db.listAgentVersionsErr = errVersions
				db.listTenantProvidersErr = errProviders
			},
			wantErr:         errDefs,
			wantBatchInReal: 1,
		},
		{
			name: "ListTenantAgentsBeatsVersionsAndProviders",
			mutate: func(db *acpDeliveryFakeDB) {
				db.listTenantAgentsErr = errTenantAgents
				db.listAgentVersionsErr = errVersions
				db.listTenantProvidersErr = errProviders
			},
			wantErr:         errTenantAgents,
			wantBatchInReal: 1,
		},
		{
			name: "ListAllAgentVersionsBeatsProviders",
			mutate: func(db *acpDeliveryFakeDB) {
				db.listAgentVersionsErr = errVersions
				db.listTenantProvidersErr = errProviders
			},
			wantErr:         errVersions,
			wantBatchInReal: 1,
		},
		{
			name: "ListTenantProvidersError",
			mutate: func(db *acpDeliveryFakeDB) {
				db.listTenantProvidersErr = errProviders
			},
			wantErr:         errProviders,
			wantBatchInReal: 1,
		},
		{
			name: "LockInstanceErrorAbortsBeforeRuntimeAndBatch",
			mutate: func(db *acpDeliveryFakeDB) {
				db.lockInstanceErr = errLock
				db.listAgentsErr = errDefs
			},
			wantErr:         errLock,
			wantBatchInReal: 0,
		},
		{
			name: "RuntimeMetadataErrorAbortsBeforeBatch",
			mutate: func(db *acpDeliveryFakeDB) {
				db.getRuntimeVersionErr = errRuntime
				db.listAgentsErr = errDefs
			},
			wantErr:         errRuntime,
			wantBatchInReal: 0,
		},
	}

	results := make([]map[string]string, 0, 2)

	for _, mode := range acpDeliveryBatchModes() {
		t.Run(mode.name, func(t *testing.T) {
			modeErrs := make(map[string]string, len(cases))
			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					// Run legacy baseline to verify verbatim error wrapping parity.
					legacyDB, legacyInst := sampleACPDeliveryFixture(t)
					tc.mutate(legacyDB)
					legacyStore := &acpDeliveryBatchStore{db: legacyDB, enableTx: false}
					legacySvc := newTestACPDelivery(legacyStore)
					_, legacyErr := legacyACPInstanceAgents(t.Context(), legacySvc, legacyInst, []string{"openai"}, nil)
					if legacyErr == nil {
						t.Fatal("expected legacy error, got nil")
					}

					db, inst := sampleACPDeliveryFixture(t)
					tc.mutate(db)
					st := &acpDeliveryBatchStore{db: db, enableTx: mode.enableTx}
					svc := newTestACPDelivery(st)

					_, err := svc.InstanceAgentsForConfig(t.Context(), inst, runtimeagent.ConfigRequest{
						ModelProviders: []adapter.ModelProvider{{Type: "openai"}},
					})
					if err == nil {
						t.Fatal("expected error, got nil")
					}
					if !errors.Is(err, tc.wantErr) {
						t.Fatalf("err = %v, want errors.Is(_, %v)", err, tc.wantErr)
					}
					if err.Error() != legacyErr.Error() {
						t.Fatalf("error wrapping mismatch:\n got=%q\nwant=%q", err.Error(), legacyErr.Error())
					}
					assertACPDeliveryTxScope(t, st, inst.TenantID)
					if len(db.resolvedUpdates) != 0 || len(db.emittedWarnings) != 0 || len(db.auditActions) != 0 {
						t.Fatalf("expected 0 writes on error, got updates=%d warnings=%d audits=%d",
							len(db.resolvedUpdates), len(db.emittedWarnings), len(db.auditActions))
					}
					if mode.enableTx {
						if st.sentBatches.Load() != tc.wantBatchInReal {
							t.Fatalf("sentBatches = %d, want %d", st.sentBatches.Load(), tc.wantBatchInReal)
						}
					} else if st.sentBatches.Load() != 0 {
						t.Fatalf("sentBatches = %d, want 0", st.sentBatches.Load())
					}
					modeErrs[tc.name] = err.Error()
				})
			}
			results = append(results, modeErrs)
		})
	}

	if len(results) == 2 && !reflect.DeepEqual(results[0], results[1]) {
		t.Fatalf("RealTxSendBatch vs NilTxFallback error mismatch:\n real=%+v\n  nil=%+v", results[0], results[1])
	}
}

func BenchmarkACPDelivery(b *testing.B) {
	const simRTT = 5 * time.Millisecond
	ctx := context.Background()
	cfg := runtimeagent.ConfigRequest{
		ModelProviders: []adapter.ModelProvider{{Type: "openai"}},
	}

	run := func(b *testing.B, batched bool, wantRTTs int64, wantBatches int64) {
		db, inst := sampleACPDeliveryFixture(b)
		// Steady state: resolved version already matches 1.5.0, so 0 writes (R=1 runtime query).
		inst.ResolvedAgentVersions = []byte(`{"qwen-code":"1.5.0"}`)
		db.persistedInstance.ResolvedAgentVersions = []byte(`{"qwen-code":"1.5.0"}`)
		db.skipHistory = true

		st := &acpDeliveryBatchStore{
			db:          db,
			enableTx:    batched,
			rttDelay:    simRTT,
			skipHistory: true,
		}
		svc := newTestACPDelivery(st)

		b.ResetTimer()
		for range b.N {
			var (
				agents []adapter.ACPAgent
				err    error
			)
			if batched {
				agents, err = svc.InstanceAgentsForConfig(ctx, inst, cfg)
			} else {
				agents, err = legacyACPInstanceAgents(ctx, svc, inst, TypesOf(cfg.ModelProviders), nil)
			}
			if err != nil {
				b.Fatalf("InstanceAgentsForConfig: %v", err)
			}
			if len(agents) != 1 || agents[0].Key != domain.QwenCodeKey {
				b.Fatalf("unexpected agents: %+v", agents)
			}
		}
		b.StopTimer()

		rttsPerOp := st.rtts.Load() / int64(b.N)
		batchesPerOp := st.sentBatches.Load() / int64(b.N)
		if rttsPerOp != wantRTTs {
			b.Fatalf("rtts/op = %d, want %d", rttsPerOp, wantRTTs)
		}
		if batchesPerOp != wantBatches {
			b.Fatalf("batches/op = %d, want %d", batchesPerOp, wantBatches)
		}
		b.ReportMetric(float64(db.queries.Load())/float64(b.N), "queries/op")
		b.ReportMetric(float64(st.sentBatches.Load())/float64(b.N), "batches/op")
		b.ReportMetric(float64(st.queryStages.Load())/float64(b.N), "query_stages/op")
		b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "simulated_rtts/op")
	}

	b.Run("Before_WithScope_Sequential_8RTTs_5msRTT", func(b *testing.B) {
		run(b, false, 8, 0)
	})
	b.Run("After_WithScopeTx_Batched_6RTTs_5msRTT", func(b *testing.B) {
		run(b, true, 6, 1)
	})
}
