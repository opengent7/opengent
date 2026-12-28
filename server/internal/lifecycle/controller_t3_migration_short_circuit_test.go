package lifecycle

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type t3MigAdvanceRecord struct {
	MaxSeenBootID       int64
	UnverifiedRuntimeID string
	ExpectedConfigSeq   int64
	ExpectedBootEpoch   string
}

type t3MigCommitRecord struct {
	RecordedMigrations     []byte
	ObservedBootID         int64
	ObservedRunOpID        string
	ExpectedDataGeneration int32
	ExpectedConfigSeq      int64
	ExpectedBootEpoch      string
}

type t3MigFakeStore struct {
	mu       sync.Mutex
	inst     sqlc.AgentInstance
	op       sqlc.Operation
	instGone bool

	finishOpErr error
	rttDelay    time.Duration
	skipHistory bool

	txCalls           atomic.Int64
	lockInstanceCalls atomic.Int64
	advanceCalls      atomic.Int64
	commitCalls       atomic.Int64
	finishOpCalls     atomic.Int64
	queries           atomic.Int64
	rtts              atomic.Int64

	advances []t3MigAdvanceRecord
	commits  []t3MigCommitRecord
}

func (s *t3MigFakeStore) addRTT(n int64) {
	s.rtts.Add(n)
	if s.rttDelay > 0 {
		time.Sleep(time.Duration(n) * s.rttDelay)
	}
}

func (s *t3MigFakeStore) WithScope(_ context.Context, _ store.Scope, fn func(*sqlc.Queries) error) error {
	s.mu.Lock()
	tx := &t3MigFakeTx{
		store:  s,
		txInst: s.inst,
		txOp:   s.op,
	}
	s.mu.Unlock()
	s.addRTT(1)
	err := fn(sqlc.New(tx))
	s.addRTT(1)
	return err
}

func (s *t3MigFakeStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	s.txCalls.Add(1)
	s.mu.Lock()
	tx := &t3MigFakeTx{
		store:  s,
		txInst: s.inst,
		txOp:   s.op,
	}
	s.mu.Unlock()

	s.addRTT(2)
	err := fn(sqlc.New(tx), tx)
	s.addRTT(1)
	if err != nil {
		return err
	}

	s.mu.Lock()
	s.inst = tx.txInst
	s.op = tx.txOp
	if !s.skipHistory {
		s.advances = append(s.advances, tx.advances...)
		s.commits = append(s.commits, tx.commits...)
	}
	s.mu.Unlock()
	return nil
}

type t3MigFakeTx struct {
	pgx.Tx
	store    *t3MigFakeStore
	txInst   sqlc.AgentInstance
	txOp     sqlc.Operation
	advances []t3MigAdvanceRecord
	commits  []t3MigCommitRecord
}

func (t *t3MigFakeTx) Conn() *pgx.Conn { return nil }

func (t *t3MigFakeTx) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	t.store.queries.Add(1)
	t.store.addRTT(1)
	switch {
	case strings.Contains(sql, "name: AdvanceInstanceT3MigrationMaxSeenBootID :execrows"):
		t.store.advanceCalls.Add(1)
		maxSeen := args[0].(int64)
		unverified := args[1].(string)
		tenantID := args[2].(string)
		id := args[3].(string)
		expectedSeq := args[4].(int64)
		expectedEpoch := args[5].(string)
		if t.txInst.TenantID != tenantID || t.txInst.ID != id ||
			t.txInst.T3MigrationConfigSeq != expectedSeq ||
			t.txInst.T3MigrationBootEpoch != expectedEpoch ||
			t.txInst.T3MigrationMaxSeenBootID >= maxSeen {
			return pgconn.NewCommandTag("UPDATE 0"), nil
		}
		t.txInst.T3MigrationMaxSeenBootID = maxSeen
		if unverified != "" {
			t.txInst.T3MigrationUnverifiedRuntimeID = unverified
		}
		if !t.store.skipHistory {
			t.advances = append(t.advances, t3MigAdvanceRecord{
				MaxSeenBootID:       maxSeen,
				UnverifiedRuntimeID: unverified,
				ExpectedConfigSeq:   expectedSeq,
				ExpectedBootEpoch:   expectedEpoch,
			})
		}
		return pgconn.NewCommandTag("UPDATE 1"), nil

	case strings.Contains(sql, "name: CommitInstanceT3RecordedMigrations :execrows"):
		t.store.commitCalls.Add(1)
		recorded := append([]byte(nil), args[0].([]byte)...)
		observedBootID := args[1].(int64)
		observedRunOpID := args[2].(string)
		tenantID := args[3].(string)
		id := args[4].(string)
		expectedDataGen := args[5].(int32)
		expectedSeq := args[6].(int64)
		expectedEpoch := args[7].(string)
		if t.txInst.TenantID != tenantID || t.txInst.ID != id ||
			t.txInst.DataGeneration != expectedDataGen ||
			t.txInst.T3MigrationConfigSeq != expectedSeq ||
			t.txInst.T3MigrationBootEpoch != expectedEpoch ||
			observedBootID < t.txInst.T3MigrationMaxSeenBootID {
			return pgconn.NewCommandTag("UPDATE 0"), nil
		}
		t.txInst.T3RecordedMigrations = recorded
		t.txInst.T3MigrationUnverifiedRuntimeID = ""
		if observedBootID > t.txInst.T3MigrationMaxSeenBootID {
			t.txInst.T3MigrationMaxSeenBootID = observedBootID
		}
		t.txInst.T3MigrationObservedRunOpID = observedRunOpID
		if !t.store.skipHistory {
			t.commits = append(t.commits, t3MigCommitRecord{
				RecordedMigrations:     recorded,
				ObservedBootID:         observedBootID,
				ObservedRunOpID:        observedRunOpID,
				ExpectedDataGeneration: expectedDataGen,
				ExpectedConfigSeq:      expectedSeq,
				ExpectedBootEpoch:      expectedEpoch,
			})
		}
		return pgconn.NewCommandTag("UPDATE 1"), nil

	case strings.Contains(sql, "name: ClearInstanceModelRestartRequired :exec"),
		strings.Contains(sql, "name: ClearInstanceCapabilityRestartRequired :exec"),
		strings.Contains(sql, "name: ClearInstancePolicyRestartRequired :exec"),
		strings.Contains(sql, "PGNotifyMany"):
		return pgconn.NewCommandTag("UPDATE 1"), nil

	default:
		return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec: %s", sql)
	}
}

func (t *t3MigFakeTx) Query(_ context.Context, sql string, _ ...any) (pgx.Rows, error) {
	t.store.queries.Add(1)
	t.store.addRTT(1)
	if strings.Contains(sql, "river_job") {
		now := time.Now().UTC()
		return &capFanoutFakeRows{rows: [][]any{{
			int64(1), []byte(`{}`), int16(0), nil, nil, now, nil, nil,
			"instance_environment_probe", int16(8), []byte(`{}`), int16(1), "default", "available", now, nil, nil, nil, false,
		}}}, nil
	}
	return nil, fmt.Errorf("unexpected Query: %s", sql)
}

func (t *t3MigFakeTx) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	t.store.queries.Add(1)
	t.store.addRTT(1)
	switch {
	case strings.Contains(sql, "name: LockInstance :one"):
		t.store.lockInstanceCalls.Add(1)
		if t.store.instGone {
			return structScanRow{err: pgx.ErrNoRows}
		}
		return structScanRow{val: t.txInst}

	case strings.Contains(sql, "name: EnterInstanceRunning :one"):
		t.txInst.State = string(domain.StateRunning)
		if len(args) >= 1 {
			if runID, ok := args[0].(pgtype.Text); ok {
				t.txInst.RuntimeRunOpID = runID
			}
		}
		return structScanRow{val: t.txInst}

	case strings.Contains(sql, "name: FinishOperation :one"):
		t.store.finishOpCalls.Add(1)
		if t.store.finishOpErr != nil {
			return structScanRow{err: t.store.finishOpErr}
		}
		if len(args) >= 1 {
			t.txOp.Status = fmt.Sprint(args[0])
		}
		return structScanRow{val: t.txOp}

	case strings.Contains(sql, "server_version_num") || strings.Contains(sql, "version()"):
		return capFanoutVersionRow{}

	case strings.Contains(sql, "river_job"):
		now := time.Now().UTC()
		rows := &capFanoutFakeRows{rows: [][]any{{
			int64(1), []byte(`{}`), int16(0), nil, nil, now, nil, nil,
			"instance_environment_probe", int16(8), []byte(`{}`), int16(1), "default", "available", now, nil, nil, nil, false,
		}}}
		rows.Next()
		return rows

	default:
		return structScanRow{err: fmt.Errorf("unexpected QueryRow: %s", sql)}
	}
}

func newT3MigTestController(t testing.TB, st Store, handler http.HandlerFunc) *Controller {
	t.Helper()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	riverClient, err := river.NewClient(riverpgxv5.New(nil), &river.Config{Logger: logger})
	if err != nil {
		t.Fatalf("river.NewClient: %v", err)
	}
	opts := Options{
		Logger:       logger,
		Store:        st,
		ReadyTimeout: 5 * time.Minute,
		PollInterval: 10 * time.Millisecond,
	}
	if handler != nil {
		srv := httptest.NewTLSServer(handler)
		t.Cleanup(srv.Close)
		opts.PlatformCert = srv.TLS.Certificates[0]
		opts.ProviderFor = func(context.Context, sqlc.AgentInstance) Provider {
			return &warmSandboxStubProvider{
				caps: provider.Capabilities{UserIsolation: true, Nodes: true},
				dial: func(ctx context.Context) (net.Conn, error) {
					var d net.Dialer
					return d.DialContext(ctx, "tcp", srv.Listener.Addr().String())
				},
			}
		}
	}
	c := NewController(opts)
	c.queue = &Queue{client: riverClient, logger: opts.Logger}
	return c
}

func baseT3MigInstance() sqlc.AgentInstance {
	return sqlc.AgentInstance{
		ID:                             "ins_t3",
		TenantID:                       "tnt_t3",
		NodeID:                         pgtype.Text{String: "nod_1", Valid: true},
		State:                          string(domain.StateStarting),
		DesiredState:                   string(domain.StateRunning),
		RuntimeVersionID:               "rtv_cur",
		DataGeneration:                 3,
		T3MigrationConfigSeq:           5,
		T3MigrationBootEpoch:           "ogb_epoch_1",
		T3MigrationMaxSeenBootID:       2,
		T3MigrationUnverifiedRuntimeID: "rtv_cur",
	}
}

func TestRecordT3MigrationObservationBoundaryMatrix(t *testing.T) {
	recordedPayload := []oginit.T3MigrationEntry{{ID: 1, Name: "init"}, {ID: 2, Name: "v2"}}
	recordedJSON, err := json.Marshal([]domain.T3RecordedMigration{{ID: 1, Name: "init"}, {ID: 2, Name: "v2"}})
	if err != nil {
		t.Fatal(err)
	}

	type testCase struct {
		name               string
		snapMut            func(*sqlc.AgentInstance)
		dbMut              func(*sqlc.AgentInstance)
		activeRunOpID      string
		st                 runtimeagent.StatusResponse
		wantTxCalls        int64
		wantAdvanceCalls   int64
		wantCommitCalls    int64
		wantMaxSeenBootID  int64
		wantUnverifiedID   string
		wantCommitRunOpID  string
		wantCommittedBytes []byte
	}

	cases := []testCase{
		{
			name:          "short-circuit: steady-state non-ready pending poll (CurrentBoot == MaxSeen)",
			activeRunOpID: "op_run_1",
			st: runtimeagent.StatusResponse{
				OgInitBootEpoch:        "ogb_epoch_1",
				ObservedConfigSeq:      5,
				ObservedRunOpID:        "op_run_1",
				CurrentProcessBootID:   2,
				ObservedProcessBootID:  2,
				VerifiedMigrationState: domain.T3MigrationStatePending,
			},
			wantTxCalls:       0,
			wantMaxSeenBootID: 2,
			wantUnverifiedID:  "rtv_cur",
		},
		{
			name:          "short-circuit: stale boot pending (CurrentBoot < MaxSeen)",
			activeRunOpID: "op_run_1",
			st: runtimeagent.StatusResponse{
				OgInitBootEpoch:        "ogb_epoch_1",
				ObservedConfigSeq:      5,
				ObservedRunOpID:        "op_run_1",
				CurrentProcessBootID:   1,
				ObservedProcessBootID:  1,
				VerifiedMigrationState: domain.T3MigrationStatePending,
			},
			wantTxCalls:       0,
			wantMaxSeenBootID: 2,
			wantUnverifiedID:  "rtv_cur",
		},
		{
			name:          "short-circuit: stale boot post_ready (CurrentBoot == ObservedBoot < MaxSeen)",
			activeRunOpID: "op_run_1",
			st: runtimeagent.StatusResponse{
				OgInitBootEpoch:        "ogb_epoch_1",
				ObservedConfigSeq:      5,
				ObservedRunOpID:        "op_run_1",
				CurrentProcessBootID:   1,
				ObservedProcessBootID:  1,
				VerifiedMigrationState: domain.T3MigrationStatePostReady,
				RecordedMigrations:     recordedPayload,
			},
			wantTxCalls:       0,
			wantMaxSeenBootID: 2,
			wantUnverifiedID:  "rtv_cur",
		},
		{
			name:          "short-circuit: stale boot at_rest (CurrentBoot == ObservedBoot < MaxSeen)",
			activeRunOpID: "op_run_1",
			st: runtimeagent.StatusResponse{
				OgInitBootEpoch:        "ogb_epoch_1",
				ObservedConfigSeq:      5,
				ObservedRunOpID:        "op_run_1",
				CurrentProcessBootID:   1,
				ObservedProcessBootID:  1,
				VerifiedMigrationState: domain.T3MigrationStateAtRest,
				RecordedMigrations:     recordedPayload,
			},
			wantTxCalls:       0,
			wantMaxSeenBootID: 2,
			wantUnverifiedID:  "rtv_cur",
		},
		{
			name:          "short-circuit: CurrentBoot == MaxSeen with empty VerifiedMigrationState",
			activeRunOpID: "op_run_1",
			st: runtimeagent.StatusResponse{
				OgInitBootEpoch:        "ogb_epoch_1",
				ObservedConfigSeq:      5,
				ObservedRunOpID:        "op_run_1",
				CurrentProcessBootID:   2,
				ObservedProcessBootID:  2,
				VerifiedMigrationState: "",
			},
			wantTxCalls:       0,
			wantMaxSeenBootID: 2,
			wantUnverifiedID:  "rtv_cur",
		},
		{
			name:          "short-circuit: CurrentBoot == MaxSeen with failed VerifiedMigrationState",
			activeRunOpID: "op_run_1",
			st: runtimeagent.StatusResponse{
				OgInitBootEpoch:        "ogb_epoch_1",
				ObservedConfigSeq:      5,
				ObservedRunOpID:        "op_run_1",
				CurrentProcessBootID:   2,
				ObservedProcessBootID:  2,
				VerifiedMigrationState: "failed",
			},
			wantTxCalls:       0,
			wantMaxSeenBootID: 2,
			wantUnverifiedID:  "rtv_cur",
		},
		{
			name:          "short-circuit: post_ready with empty activeRunOpID",
			activeRunOpID: "",
			st: runtimeagent.StatusResponse{
				OgInitBootEpoch:        "ogb_epoch_1",
				ObservedConfigSeq:      5,
				ObservedRunOpID:        "",
				CurrentProcessBootID:   2,
				ObservedProcessBootID:  2,
				VerifiedMigrationState: domain.T3MigrationStatePostReady,
				RecordedMigrations:     recordedPayload,
			},
			wantTxCalls:       0,
			wantMaxSeenBootID: 2,
			wantUnverifiedID:  "rtv_cur",
		},
		{
			name:          "short-circuit: post_ready with mismatched ObservedRunOpID",
			activeRunOpID: "op_run_1",
			st: runtimeagent.StatusResponse{
				OgInitBootEpoch:        "ogb_epoch_1",
				ObservedConfigSeq:      5,
				ObservedRunOpID:        "op_other",
				CurrentProcessBootID:   2,
				ObservedProcessBootID:  2,
				VerifiedMigrationState: domain.T3MigrationStatePostReady,
				RecordedMigrations:     recordedPayload,
			},
			wantTxCalls:       0,
			wantMaxSeenBootID: 2,
			wantUnverifiedID:  "rtv_cur",
		},
		{
			name:          "short-circuit: post_ready with ObservedProcessBootID != CurrentProcessBootID",
			activeRunOpID: "op_run_1",
			st: runtimeagent.StatusResponse{
				OgInitBootEpoch:        "ogb_epoch_1",
				ObservedConfigSeq:      5,
				ObservedRunOpID:        "op_run_1",
				CurrentProcessBootID:   2,
				ObservedProcessBootID:  1,
				VerifiedMigrationState: domain.T3MigrationStatePostReady,
				RecordedMigrations:     recordedPayload,
			},
			wantTxCalls:       0,
			wantMaxSeenBootID: 2,
			wantUnverifiedID:  "rtv_cur",
		},
		{
			name:          "short-circuit: at_rest with ObservedProcessBootID > CurrentProcessBootID",
			activeRunOpID: "op_run_1",
			st: runtimeagent.StatusResponse{
				OgInitBootEpoch:        "ogb_epoch_1",
				ObservedConfigSeq:      5,
				ObservedRunOpID:        "op_run_1",
				CurrentProcessBootID:   2,
				ObservedProcessBootID:  3,
				VerifiedMigrationState: domain.T3MigrationStateAtRest,
				RecordedMigrations:     recordedPayload,
			},
			wantTxCalls:       0,
			wantMaxSeenBootID: 2,
			wantUnverifiedID:  "rtv_cur",
		},
		{
			name: "short-circuit: bound handshake with MaxSeen == 0 and CurrentBoot == 0 pending",
			snapMut: func(i *sqlc.AgentInstance) {
				i.T3MigrationMaxSeenBootID = 0
			},
			dbMut: func(i *sqlc.AgentInstance) {
				i.T3MigrationMaxSeenBootID = 0
			},
			activeRunOpID: "op_run_1",
			st: runtimeagent.StatusResponse{
				OgInitBootEpoch:        "ogb_epoch_1",
				ObservedConfigSeq:      5,
				ObservedRunOpID:        "op_run_1",
				CurrentProcessBootID:   0,
				ObservedProcessBootID:  0,
				VerifiedMigrationState: domain.T3MigrationStatePending,
			},
			wantTxCalls:       0,
			wantMaxSeenBootID: 0,
			wantUnverifiedID:  "rtv_cur",
		},

		{
			name: "must-open-tx: CurrentBoot > MaxSeen with pending advances high-water mark and sets unverified",
			snapMut: func(i *sqlc.AgentInstance) {
				i.T3MigrationUnverifiedRuntimeID = ""
			},
			dbMut: func(i *sqlc.AgentInstance) {
				i.T3MigrationUnverifiedRuntimeID = ""
			},
			activeRunOpID: "op_run_1",
			st: runtimeagent.StatusResponse{
				OgInitBootEpoch:        "ogb_epoch_1",
				ObservedConfigSeq:      5,
				ObservedRunOpID:        "op_run_1",
				CurrentProcessBootID:   3,
				ObservedProcessBootID:  3,
				VerifiedMigrationState: domain.T3MigrationStatePending,
			},
			wantTxCalls:       1,
			wantAdvanceCalls:  1,
			wantCommitCalls:   0,
			wantMaxSeenBootID: 3,
			wantUnverifiedID:  "rtv_cur",
		},
		{
			name:          "must-open-tx: CurrentBoot > MaxSeen with post_ready advances and commits",
			activeRunOpID: "op_run_1",
			st: runtimeagent.StatusResponse{
				OgInitBootEpoch:        "ogb_epoch_1",
				ObservedConfigSeq:      5,
				ObservedRunOpID:        "op_run_1",
				CurrentProcessBootID:   3,
				ObservedProcessBootID:  3,
				VerifiedMigrationState: domain.T3MigrationStatePostReady,
				RecordedMigrations:     recordedPayload,
			},
			wantTxCalls:        1,
			wantAdvanceCalls:   1,
			wantCommitCalls:    1,
			wantMaxSeenBootID:  3,
			wantUnverifiedID:   "",
			wantCommitRunOpID:  "op_run_1",
			wantCommittedBytes: recordedJSON,
		},
		{
			name:          "must-open-tx: CurrentBoot > MaxSeen with at_rest advances and commits",
			activeRunOpID: "op_run_1",
			st: runtimeagent.StatusResponse{
				OgInitBootEpoch:        "ogb_epoch_1",
				ObservedConfigSeq:      5,
				ObservedRunOpID:        "op_run_1",
				CurrentProcessBootID:   3,
				ObservedProcessBootID:  3,
				VerifiedMigrationState: domain.T3MigrationStateAtRest,
				RecordedMigrations:     recordedPayload,
			},
			wantTxCalls:        1,
			wantAdvanceCalls:   1,
			wantCommitCalls:    1,
			wantMaxSeenBootID:  3,
			wantUnverifiedID:   "",
			wantCommitRunOpID:  "op_run_1",
			wantCommittedBytes: recordedJSON,
		},
		{
			name: "must-open-tx: CurrentBoot > MaxSeen with empty state advances without marking unverified",
			snapMut: func(i *sqlc.AgentInstance) {
				i.T3MigrationUnverifiedRuntimeID = ""
			},
			dbMut: func(i *sqlc.AgentInstance) {
				i.T3MigrationUnverifiedRuntimeID = ""
			},
			activeRunOpID: "op_run_1",
			st: runtimeagent.StatusResponse{
				OgInitBootEpoch:        "ogb_epoch_1",
				ObservedConfigSeq:      5,
				ObservedRunOpID:        "op_run_1",
				CurrentProcessBootID:   3,
				ObservedProcessBootID:  3,
				VerifiedMigrationState: "",
			},
			wantTxCalls:       1,
			wantAdvanceCalls:  1,
			wantCommitCalls:   0,
			wantMaxSeenBootID: 3,
			wantUnverifiedID:  "",
		},
		{
			name: "must-open-tx: CurrentBoot > MaxSeen with failed state advances without marking unverified",
			snapMut: func(i *sqlc.AgentInstance) {
				i.T3MigrationUnverifiedRuntimeID = ""
			},
			dbMut: func(i *sqlc.AgentInstance) {
				i.T3MigrationUnverifiedRuntimeID = ""
			},
			activeRunOpID: "op_run_1",
			st: runtimeagent.StatusResponse{
				OgInitBootEpoch:        "ogb_epoch_1",
				ObservedConfigSeq:      5,
				ObservedRunOpID:        "op_run_1",
				CurrentProcessBootID:   3,
				ObservedProcessBootID:  3,
				VerifiedMigrationState: "failed",
			},
			wantTxCalls:       1,
			wantAdvanceCalls:  1,
			wantCommitCalls:   0,
			wantMaxSeenBootID: 3,
			wantUnverifiedID:  "",
		},

		{
			name:          "must-open-tx: CurrentBoot == MaxSeen with post_ready commits",
			activeRunOpID: "op_run_1",
			st: runtimeagent.StatusResponse{
				OgInitBootEpoch:        "ogb_epoch_1",
				ObservedConfigSeq:      5,
				ObservedRunOpID:        "op_run_1",
				CurrentProcessBootID:   2,
				ObservedProcessBootID:  2,
				VerifiedMigrationState: domain.T3MigrationStatePostReady,
				RecordedMigrations:     recordedPayload,
			},
			wantTxCalls:        1,
			wantAdvanceCalls:   0,
			wantCommitCalls:    1,
			wantMaxSeenBootID:  2,
			wantUnverifiedID:   "",
			wantCommitRunOpID:  "op_run_1",
			wantCommittedBytes: recordedJSON,
		},
		{
			name:          "must-open-tx: CurrentBoot == MaxSeen with at_rest commits",
			activeRunOpID: "op_run_1",
			st: runtimeagent.StatusResponse{
				OgInitBootEpoch:        "ogb_epoch_1",
				ObservedConfigSeq:      5,
				ObservedRunOpID:        "op_run_1",
				CurrentProcessBootID:   2,
				ObservedProcessBootID:  2,
				VerifiedMigrationState: domain.T3MigrationStateAtRest,
				RecordedMigrations:     recordedPayload,
			},
			wantTxCalls:        1,
			wantAdvanceCalls:   0,
			wantCommitCalls:    1,
			wantMaxSeenBootID:  2,
			wantUnverifiedID:   "",
			wantCommitRunOpID:  "op_run_1",
			wantCommittedBytes: recordedJSON,
		},
		{
			name: "must-open-tx: CurrentBoot == MaxSeen with post_ready even when RecordedMigrations already populated and identical",
			snapMut: func(i *sqlc.AgentInstance) {
				i.T3RecordedMigrations = recordedJSON
				i.T3MigrationUnverifiedRuntimeID = ""
			},
			dbMut: func(i *sqlc.AgentInstance) {
				i.T3RecordedMigrations = recordedJSON
				i.T3MigrationUnverifiedRuntimeID = ""
			},
			activeRunOpID: "op_run_1",
			st: runtimeagent.StatusResponse{
				OgInitBootEpoch:        "ogb_epoch_1",
				ObservedConfigSeq:      5,
				ObservedRunOpID:        "op_run_1",
				CurrentProcessBootID:   2,
				ObservedProcessBootID:  2,
				VerifiedMigrationState: domain.T3MigrationStatePostReady,
				RecordedMigrations:     recordedPayload,
			},
			wantTxCalls:        1,
			wantAdvanceCalls:   0,
			wantCommitCalls:    1,
			wantMaxSeenBootID:  2,
			wantUnverifiedID:   "",
			wantCommitRunOpID:  "op_run_1",
			wantCommittedBytes: recordedJSON,
		},
		{
			name: "must-open-tx: no extra snapshot check on DataGeneration or effectiveRuntime when mayCommit is true",
			dbMut: func(i *sqlc.AgentInstance) {
				i.DataGeneration = 4
			},
			activeRunOpID: "op_run_1",
			st: runtimeagent.StatusResponse{
				OgInitBootEpoch:        "ogb_epoch_1",
				ObservedConfigSeq:      5,
				ObservedRunOpID:        "op_run_1",
				CurrentProcessBootID:   2,
				ObservedProcessBootID:  2,
				VerifiedMigrationState: domain.T3MigrationStatePostReady,
				RecordedMigrations:     recordedPayload,
			},
			wantTxCalls:       1,
			wantAdvanceCalls:  0,
			wantCommitCalls:   0,
			wantMaxSeenBootID: 2,
			wantUnverifiedID:  "rtv_cur",
		},

		{
			name: "must-open-tx: snapshot T3MigrationConfigSeq == 0 (concurrent configure bound DB row)",
			snapMut: func(i *sqlc.AgentInstance) {
				i.T3MigrationConfigSeq = 0
				i.T3MigrationBootEpoch = ""
				i.T3MigrationMaxSeenBootID = 0
			},
			dbMut: func(i *sqlc.AgentInstance) {
				i.T3MigrationMaxSeenBootID = 1
				i.T3MigrationUnverifiedRuntimeID = ""
			},
			activeRunOpID: "op_run_1",
			st: runtimeagent.StatusResponse{
				OgInitBootEpoch:        "ogb_epoch_1",
				ObservedConfigSeq:      5,
				ObservedRunOpID:        "op_run_1",
				CurrentProcessBootID:   2,
				ObservedProcessBootID:  2,
				VerifiedMigrationState: domain.T3MigrationStatePending,
			},
			wantTxCalls:       1,
			wantAdvanceCalls:  1,
			wantCommitCalls:   0,
			wantMaxSeenBootID: 2,
			wantUnverifiedID:  "rtv_cur",
		},
		{
			name: "must-open-tx: snapshot T3MigrationBootEpoch empty (concurrent configure bound DB row)",
			snapMut: func(i *sqlc.AgentInstance) {
				i.T3MigrationBootEpoch = ""
				i.T3MigrationMaxSeenBootID = 0
			},
			dbMut: func(i *sqlc.AgentInstance) {
				i.T3MigrationMaxSeenBootID = 1
				i.T3MigrationUnverifiedRuntimeID = ""
			},
			activeRunOpID: "op_run_1",
			st: runtimeagent.StatusResponse{
				OgInitBootEpoch:        "ogb_epoch_1",
				ObservedConfigSeq:      5,
				ObservedRunOpID:        "op_run_1",
				CurrentProcessBootID:   2,
				ObservedProcessBootID:  2,
				VerifiedMigrationState: domain.T3MigrationStatePending,
			},
			wantTxCalls:       1,
			wantAdvanceCalls:  1,
			wantCommitCalls:   0,
			wantMaxSeenBootID: 2,
			wantUnverifiedID:  "rtv_cur",
		},
		{
			name: "must-open-tx: snapshot T3MigrationConfigSeq mismatch (concurrent configure advanced seq)",
			snapMut: func(i *sqlc.AgentInstance) {
				i.T3MigrationConfigSeq = 4
				i.T3MigrationMaxSeenBootID = 99
			},
			dbMut: func(i *sqlc.AgentInstance) {
				i.T3MigrationConfigSeq = 5
				i.T3MigrationMaxSeenBootID = 1
				i.T3MigrationUnverifiedRuntimeID = ""
			},
			activeRunOpID: "op_run_1",
			st: runtimeagent.StatusResponse{
				OgInitBootEpoch:        "ogb_epoch_1",
				ObservedConfigSeq:      5,
				ObservedRunOpID:        "op_run_1",
				CurrentProcessBootID:   2,
				ObservedProcessBootID:  2,
				VerifiedMigrationState: domain.T3MigrationStatePending,
			},
			wantTxCalls:       1,
			wantAdvanceCalls:  1,
			wantCommitCalls:   0,
			wantMaxSeenBootID: 2,
			wantUnverifiedID:  "rtv_cur",
		},
		{
			name: "must-open-tx: snapshot T3MigrationBootEpoch mismatch (concurrent configure bound new epoch)",
			snapMut: func(i *sqlc.AgentInstance) {
				i.T3MigrationBootEpoch = "ogb_old_epoch"
				i.T3MigrationMaxSeenBootID = 99
			},
			dbMut: func(i *sqlc.AgentInstance) {
				i.T3MigrationBootEpoch = "ogb_epoch_1"
				i.T3MigrationMaxSeenBootID = 1
				i.T3MigrationUnverifiedRuntimeID = ""
			},
			activeRunOpID: "op_run_1",
			st: runtimeagent.StatusResponse{
				OgInitBootEpoch:        "ogb_epoch_1",
				ObservedConfigSeq:      5,
				ObservedRunOpID:        "op_run_1",
				CurrentProcessBootID:   2,
				ObservedProcessBootID:  2,
				VerifiedMigrationState: domain.T3MigrationStatePending,
			},
			wantTxCalls:       1,
			wantAdvanceCalls:  1,
			wantCommitCalls:   0,
			wantMaxSeenBootID: 2,
			wantUnverifiedID:  "rtv_cur",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			snap := baseT3MigInstance()
			if tc.snapMut != nil {
				tc.snapMut(&snap)
			}
			dbInst := baseT3MigInstance()
			if tc.dbMut != nil {
				tc.dbMut(&dbInst)
			}
			st := &t3MigFakeStore{inst: dbInst}
			c := newT3MigTestController(t, st, nil)

			if err := c.recordT3MigrationObservation(context.Background(), snap, tc.activeRunOpID, tc.st); err != nil {
				t.Fatalf("recordT3MigrationObservation: %v", err)
			}
			if got := st.txCalls.Load(); got != tc.wantTxCalls {
				t.Fatalf("txCalls = %d, want %d", got, tc.wantTxCalls)
			}
			if got := st.lockInstanceCalls.Load(); got != tc.wantTxCalls {
				t.Fatalf("lockInstanceCalls = %d, want %d", got, tc.wantTxCalls)
			}
			if got := st.advanceCalls.Load(); got != tc.wantAdvanceCalls {
				t.Fatalf("advanceCalls = %d, want %d", got, tc.wantAdvanceCalls)
			}
			if got := st.commitCalls.Load(); got != tc.wantCommitCalls {
				t.Fatalf("commitCalls = %d, want %d", got, tc.wantCommitCalls)
			}
			if st.inst.T3MigrationMaxSeenBootID != tc.wantMaxSeenBootID {
				t.Fatalf("T3MigrationMaxSeenBootID = %d, want %d", st.inst.T3MigrationMaxSeenBootID, tc.wantMaxSeenBootID)
			}
			if st.inst.T3MigrationUnverifiedRuntimeID != tc.wantUnverifiedID {
				t.Fatalf("T3MigrationUnverifiedRuntimeID = %q, want %q", st.inst.T3MigrationUnverifiedRuntimeID, tc.wantUnverifiedID)
			}
			if tc.wantCommitCalls > 0 {
				if len(st.commits) != int(tc.wantCommitCalls) {
					t.Fatalf("recorded commits = %d, want %d", len(st.commits), tc.wantCommitCalls)
				}
				last := st.commits[len(st.commits)-1]
				if last.ObservedRunOpID != tc.wantCommitRunOpID {
					t.Fatalf("commit ObservedRunOpID = %q, want %q", last.ObservedRunOpID, tc.wantCommitRunOpID)
				}
				if string(last.RecordedMigrations) != string(tc.wantCommittedBytes) {
					t.Fatalf("commit RecordedMigrations = %s, want %s", last.RecordedMigrations, tc.wantCommittedBytes)
				}
			}
		})
	}
}

func TestAwaitReadyT3MigrationShortCircuitAndInvariants(t *testing.T) {
	origNow := timeNow
	t.Cleanup(func() { timeNow = origNow })
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	timeNow = func() time.Time { return now }

	recorded := []oginit.T3MigrationEntry{{ID: 1, Name: "init"}, {ID: 2, Name: "v2"}}

	t.Run("Ready=true + pending + CurrentBoot==MaxSeen skips observation tx and proceeds to running()", func(t *testing.T) {
		inst := baseT3MigInstance()
		op := sqlc.Operation{
			ID:             "op_start_1",
			TenantID:       inst.TenantID,
			InstanceID:     inst.ID,
			Type:           OpStart,
			Phase:          phaseAwaitReady,
			PhaseStartedAt: pgtype.Timestamptz{Time: now.Add(-2 * time.Second), Valid: true},
		}
		st := &t3MigFakeStore{inst: inst, op: op}
		c := newT3MigTestController(t, st, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v1/status" {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(runtimeagent.StatusResponse{
				Ready:                  true,
				DrainRunID:             op.ID,
				OgInitBootEpoch:        inst.T3MigrationBootEpoch,
				ObservedConfigSeq:      inst.T3MigrationConfigSeq,
				ObservedRunOpID:        op.ID,
				CurrentProcessBootID:   inst.T3MigrationMaxSeenBootID,
				ObservedProcessBootID:  inst.T3MigrationMaxSeenBootID,
				VerifiedMigrationState: domain.T3MigrationStatePending,
			})
		})

		n, err := c.awaitReady(context.Background(), op, inst)
		if err != nil {
			t.Fatalf("awaitReady: %v", err)
		}
		if !n.done {
			t.Fatalf("expected finished, got %+v", n)
		}
		if got := st.txCalls.Load(); got != 1 {
			t.Fatalf("txCalls = %d, want 1 (c.running() only, 0 observation txs)", got)
		}
		if got := st.advanceCalls.Load(); got != 0 {
			t.Fatalf("advanceCalls = %d, want 0", got)
		}
		if got := st.commitCalls.Load(); got != 0 {
			t.Fatalf("commitCalls = %d, want 0", got)
		}
		if got := st.finishOpCalls.Load(); got != 1 {
			t.Fatalf("finishOpCalls = %d, want 1", got)
		}
		if st.inst.State != string(domain.StateRunning) {
			t.Fatalf("inst.State = %q, want %q", st.inst.State, domain.StateRunning)
		}
	})

	t.Run("Ready=false + at_rest + CurrentBoot==MaxSeen still opens tx and commits", func(t *testing.T) {
		inst := baseT3MigInstance()
		op := sqlc.Operation{
			ID:             "op_start_2",
			TenantID:       inst.TenantID,
			InstanceID:     inst.ID,
			Type:           OpStart,
			Phase:          phaseAwaitReady,
			PhaseStartedAt: pgtype.Timestamptz{Time: now.Add(-2 * time.Second), Valid: true},
		}
		st := &t3MigFakeStore{inst: inst, op: op}
		c := newT3MigTestController(t, st, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(runtimeagent.StatusResponse{
				Ready:                  false,
				DrainRunID:             op.ID,
				OgInitBootEpoch:        inst.T3MigrationBootEpoch,
				ObservedConfigSeq:      inst.T3MigrationConfigSeq,
				ObservedRunOpID:        op.ID,
				CurrentProcessBootID:   inst.T3MigrationMaxSeenBootID,
				ObservedProcessBootID:  inst.T3MigrationMaxSeenBootID,
				VerifiedMigrationState: domain.T3MigrationStateAtRest,
				RecordedMigrations:     recorded,
			})
		})

		n, err := c.awaitReady(context.Background(), op, inst)
		if err != nil {
			t.Fatalf("awaitReady: %v", err)
		}
		if n.done || n.wait == 0 {
			t.Fatalf("expected wait poll, got %+v", n)
		}
		if got := st.txCalls.Load(); got != 1 {
			t.Fatalf("txCalls = %d, want 1", got)
		}
		if got := st.commitCalls.Load(); got != 1 {
			t.Fatalf("commitCalls = %d, want 1", got)
		}
		if st.inst.T3MigrationUnverifiedRuntimeID != "" {
			t.Fatalf("T3MigrationUnverifiedRuntimeID = %q, want empty after at_rest commit", st.inst.T3MigrationUnverifiedRuntimeID)
		}
	})

	t.Run("Red-Team independent commit: Ready=true + CurrentBoot>MaxSeen + pending survives c.running() failure", func(t *testing.T) {
		inst := baseT3MigInstance()
		inst.T3MigrationMaxSeenBootID = 2
		inst.T3MigrationUnverifiedRuntimeID = ""
		op := sqlc.Operation{
			ID:             "op_start_fail_running",
			TenantID:       inst.TenantID,
			InstanceID:     inst.ID,
			Type:           OpStart,
			Phase:          phaseAwaitReady,
			PhaseStartedAt: pgtype.Timestamptz{Time: now.Add(-2 * time.Second), Valid: true},
		}
		finishErr := errors.New("injected FinishOperation failure")
		st := &t3MigFakeStore{inst: inst, op: op, finishOpErr: finishErr}
		c := newT3MigTestController(t, st, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(runtimeagent.StatusResponse{
				Ready:                  true,
				DrainRunID:             op.ID,
				OgInitBootEpoch:        inst.T3MigrationBootEpoch,
				ObservedConfigSeq:      inst.T3MigrationConfigSeq,
				ObservedRunOpID:        op.ID,
				CurrentProcessBootID:   3,
				ObservedProcessBootID:  3,
				VerifiedMigrationState: domain.T3MigrationStatePending,
			})
		})

		_, err := c.awaitReady(context.Background(), op, inst)
		if !errors.Is(err, finishErr) {
			t.Fatalf("awaitReady err = %v, want %v", err, finishErr)
		}
		if got := st.txCalls.Load(); got != 2 {
			t.Fatalf("txCalls = %d, want 2", got)
		}
		if got := st.advanceCalls.Load(); got != 1 {
			t.Fatalf("advanceCalls = %d, want 1", got)
		}
		if st.inst.State != string(domain.StateStarting) {
			t.Fatalf("inst.State = %q, want %q (c.running() tx must roll back)", st.inst.State, domain.StateStarting)
		}
		if st.inst.T3MigrationMaxSeenBootID != 3 {
			t.Fatalf("T3MigrationMaxSeenBootID = %d, want 3 (must not roll back with c.running())", st.inst.T3MigrationMaxSeenBootID)
		}
		if st.inst.T3MigrationUnverifiedRuntimeID != "rtv_cur" {
			t.Fatalf("T3MigrationUnverifiedRuntimeID = %q, want %q (must not roll back with c.running())", st.inst.T3MigrationUnverifiedRuntimeID, "rtv_cur")
		}
	})

	t.Run("in-place repair preserves runtimeRunOpID(inst) activeRunOpID selection", func(t *testing.T) {
		inst := baseT3MigInstance()
		inst.RuntimeRunOpID = pgtype.Text{String: "op_orig_run", Valid: true}
		repairOp := sqlc.Operation{
			ID:             "op_repair_new",
			TenantID:       inst.TenantID,
			InstanceID:     inst.ID,
			Type:           OpStart,
			ActorType:      "system",
			IdempotencyKey: pgtype.Text{String: IdentityRepairIdempotencyPrefix + "01test", Valid: true},
			Phase:          phaseAwaitReady,
			PhaseStartedAt: pgtype.Timestamptz{Time: now.Add(-2 * time.Second), Valid: true},
		}
		if !IsSystemInPlaceIdentityRepair(repairOp) {
			t.Fatal("expected IsSystemInPlaceIdentityRepair(repairOp) == true")
		}

		stMatch := &t3MigFakeStore{inst: inst, op: repairOp}
		cMatch := newT3MigTestController(t, stMatch, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(runtimeagent.StatusResponse{
				Ready:                  false,
				DrainRunID:             "op_orig_run",
				OgInitBootEpoch:        inst.T3MigrationBootEpoch,
				ObservedConfigSeq:      inst.T3MigrationConfigSeq,
				ObservedRunOpID:        "op_orig_run",
				CurrentProcessBootID:   inst.T3MigrationMaxSeenBootID,
				ObservedProcessBootID:  inst.T3MigrationMaxSeenBootID,
				VerifiedMigrationState: domain.T3MigrationStateAtRest,
				RecordedMigrations:     recorded,
			})
		})
		if _, err := cMatch.awaitReady(context.Background(), repairOp, inst); err != nil {
			t.Fatalf("awaitReady (matching runtimeRunOpID): %v", err)
		}
		if got := stMatch.txCalls.Load(); got != 1 {
			t.Fatalf("txCalls = %d, want 1", got)
		}
		if got := stMatch.commitCalls.Load(); got != 1 {
			t.Fatalf("commitCalls = %d, want 1", got)
		}
		if len(stMatch.commits) != 1 || stMatch.commits[0].ObservedRunOpID != "op_orig_run" {
			t.Fatalf("commits = %+v, want ObservedRunOpID=op_orig_run", stMatch.commits)
		}

		stMismatch := &t3MigFakeStore{inst: inst, op: repairOp}
		cMismatch := newT3MigTestController(t, stMismatch, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(runtimeagent.StatusResponse{
				Ready:                  false,
				DrainRunID:             "op_orig_run",
				OgInitBootEpoch:        inst.T3MigrationBootEpoch,
				ObservedConfigSeq:      inst.T3MigrationConfigSeq,
				ObservedRunOpID:        repairOp.ID,
				CurrentProcessBootID:   inst.T3MigrationMaxSeenBootID,
				ObservedProcessBootID:  inst.T3MigrationMaxSeenBootID,
				VerifiedMigrationState: domain.T3MigrationStatePostReady,
				RecordedMigrations:     recorded,
			})
		})
		if _, err := cMismatch.awaitReady(context.Background(), repairOp, inst); err != nil {
			t.Fatalf("awaitReady (mismatched repairOp.ID): %v", err)
		}
		if got := stMismatch.txCalls.Load(); got != 0 {
			t.Fatalf("txCalls = %d, want 0 (mismatched repairOp.ID must short-circuit)", got)
		}
		if got := stMismatch.commitCalls.Load(); got != 0 {
			t.Fatalf("commitCalls = %d, want 0", got)
		}
	})

	t.Run("30 awaitReady polls (29 pending + 1 ready post_ready) execute 1 observation tx + 1 running tx", func(t *testing.T) {
		inst := baseT3MigInstance()
		op := sqlc.Operation{
			ID:             "op_start_30",
			TenantID:       inst.TenantID,
			InstanceID:     inst.ID,
			Type:           OpStart,
			Phase:          phaseAwaitReady,
			PhaseStartedAt: pgtype.Timestamptz{Time: now.Add(-2 * time.Second), Valid: true},
		}
		var pollNum atomic.Int64
		st := &t3MigFakeStore{inst: inst, op: op}
		c := newT3MigTestController(t, st, func(w http.ResponseWriter, _ *http.Request) {
			n := pollNum.Add(1)
			resp := runtimeagent.StatusResponse{
				DrainRunID:            op.ID,
				OgInitBootEpoch:       inst.T3MigrationBootEpoch,
				ObservedConfigSeq:     inst.T3MigrationConfigSeq,
				ObservedRunOpID:       op.ID,
				CurrentProcessBootID:  inst.T3MigrationMaxSeenBootID,
				ObservedProcessBootID: inst.T3MigrationMaxSeenBootID,
			}
			if n < 30 {
				resp.Ready = false
				resp.VerifiedMigrationState = domain.T3MigrationStatePending
			} else {
				resp.Ready = true
				resp.VerifiedMigrationState = domain.T3MigrationStatePostReady
				resp.RecordedMigrations = recorded
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(resp)
		})

		for i := range 29 {
			n, err := c.awaitReady(context.Background(), op, inst)
			if err != nil {
				t.Fatalf("poll %d: %v", i+1, err)
			}
			if n.done || n.wait == 0 {
				t.Fatalf("poll %d: expected wait, got %+v", i+1, n)
			}
		}
		if got := st.txCalls.Load(); got != 0 {
			t.Fatalf("after 29 pending polls: txCalls = %d, want 0", got)
		}
		if got := st.rtts.Load(); got != 0 {
			t.Fatalf("after 29 pending polls: rtts = %d, want 0", got)
		}

		n, err := c.awaitReady(context.Background(), op, inst)
		if err != nil {
			t.Fatalf("poll 30: %v", err)
		}
		if !n.done {
			t.Fatalf("poll 30: expected finished, got %+v", n)
		}
		if got := st.txCalls.Load(); got != 2 {
			t.Fatalf("after 30 polls: txCalls = %d, want 2 (1 observation + 1 running)", got)
		}
		if got := st.commitCalls.Load(); got != 1 {
			t.Fatalf("after 30 polls: commitCalls = %d, want 1", got)
		}
		if st.inst.T3MigrationUnverifiedRuntimeID != "" {
			t.Fatalf("T3MigrationUnverifiedRuntimeID = %q, want empty", st.inst.T3MigrationUnverifiedRuntimeID)
		}
	})
}

func legacyRecordT3MigrationObservation(ctx context.Context, c *Controller, inst sqlc.AgentInstance, activeRunOpID string, st runtimeagent.StatusResponse) error {
	if c.o.Store == nil || st.OgInitBootEpoch == "" || st.ObservedConfigSeq <= 0 {
		return nil
	}
	expectedRuntimeID := effectiveRuntimeVersionID(inst)
	expectedDataGen := inst.DataGeneration
	return c.tx(ctx, inst.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
		cur, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: inst.TenantID, ID: inst.ID})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if cur.T3MigrationConfigSeq <= 0 || cur.T3MigrationBootEpoch == "" {
			return nil
		}
		if st.ObservedConfigSeq != cur.T3MigrationConfigSeq || st.OgInitBootEpoch != cur.T3MigrationBootEpoch {
			return nil
		}
		if st.CurrentProcessBootID < cur.T3MigrationMaxSeenBootID {
			return nil
		}
		if st.CurrentProcessBootID > cur.T3MigrationMaxSeenBootID {
			unverifiedID := ""
			if st.VerifiedMigrationState == domain.T3MigrationStatePending {
				unverifiedID = effectiveRuntimeVersionID(cur)
			}
			if _, err := q.AdvanceInstanceT3MigrationMaxSeenBootID(ctx, sqlc.AdvanceInstanceT3MigrationMaxSeenBootIDParams{
				TenantID:            cur.TenantID,
				ID:                  cur.ID,
				MaxSeenBootID:       st.CurrentProcessBootID,
				UnverifiedRuntimeID: unverifiedID,
				ExpectedConfigSeq:   cur.T3MigrationConfigSeq,
				ExpectedBootEpoch:   cur.T3MigrationBootEpoch,
			}); err != nil {
				return err
			}
			cur.T3MigrationMaxSeenBootID = st.CurrentProcessBootID
		}
		if activeRunOpID == "" || st.ObservedRunOpID != activeRunOpID {
			return nil
		}
		if cur.DataGeneration != expectedDataGen {
			return nil
		}
		if effectiveRuntimeVersionID(cur) != expectedRuntimeID {
			return nil
		}
		if st.VerifiedMigrationState != domain.T3MigrationStatePostReady && st.VerifiedMigrationState != domain.T3MigrationStateAtRest {
			return nil
		}
		if st.ObservedProcessBootID != st.CurrentProcessBootID || st.ObservedProcessBootID < cur.T3MigrationMaxSeenBootID {
			return nil
		}
		entries := make([]domain.T3RecordedMigration, 0, len(st.RecordedMigrations))
		for _, m := range st.RecordedMigrations {
			entries = append(entries, domain.T3RecordedMigration{ID: m.ID, Name: m.Name})
		}
		encoded, err := json.Marshal(entries)
		if err != nil {
			return err
		}
		_, err = q.CommitInstanceT3RecordedMigrations(ctx, sqlc.CommitInstanceT3RecordedMigrationsParams{
			TenantID:               cur.TenantID,
			ID:                     cur.ID,
			RecordedMigrations:     encoded,
			ObservedBootID:         st.ObservedProcessBootID,
			ObservedRunOpID:        activeRunOpID,
			ExpectedDataGeneration: expectedDataGen,
			ExpectedConfigSeq:      cur.T3MigrationConfigSeq,
			ExpectedBootEpoch:      cur.T3MigrationBootEpoch,
		})
		return err
	})
}

func BenchmarkAwaitReadyT3MigrationObservation30Polls(b *testing.B) {
	const (
		pendingPolls = 29
		activeRunOp  = "op_bench_start"
	)
	inst := baseT3MigInstance()
	pendingStatus := runtimeagent.StatusResponse{
		Ready:                  false,
		DrainRunID:             activeRunOp,
		OgInitBootEpoch:        inst.T3MigrationBootEpoch,
		ObservedConfigSeq:      inst.T3MigrationConfigSeq,
		ObservedRunOpID:        activeRunOp,
		CurrentProcessBootID:   inst.T3MigrationMaxSeenBootID,
		ObservedProcessBootID:  inst.T3MigrationMaxSeenBootID,
		VerifiedMigrationState: domain.T3MigrationStatePending,
	}
	readyStatus := runtimeagent.StatusResponse{
		Ready:                  true,
		DrainRunID:             activeRunOp,
		OgInitBootEpoch:        inst.T3MigrationBootEpoch,
		ObservedConfigSeq:      inst.T3MigrationConfigSeq,
		ObservedRunOpID:        activeRunOp,
		CurrentProcessBootID:   inst.T3MigrationMaxSeenBootID,
		ObservedProcessBootID:  inst.T3MigrationMaxSeenBootID,
		VerifiedMigrationState: domain.T3MigrationStatePostReady,
		RecordedMigrations:     []oginit.T3MigrationEntry{{ID: 1, Name: "init"}, {ID: 2, Name: "v2"}},
	}

	for _, rtt := range []struct {
		name  string
		delay time.Duration
	}{
		{name: "0msRTT", delay: 0},
		{name: "1msRTT", delay: time.Millisecond},
	} {
		b.Run(rtt.name, func(b *testing.B) {
			b.Run("Before_NoShortCircuit_30WriteTxs", func(b *testing.B) {
				st := &t3MigFakeStore{inst: inst, rttDelay: rtt.delay, skipHistory: true}
				c := newT3MigTestController(b, st, nil)
				ctx := context.Background()

				b.ResetTimer()
				for range b.N {
					for range pendingPolls {
						if err := legacyRecordT3MigrationObservation(ctx, c, inst, activeRunOp, pendingStatus); err != nil {
							b.Fatal(err)
						}
					}
					if err := legacyRecordT3MigrationObservation(ctx, c, inst, activeRunOp, readyStatus); err != nil {
						b.Fatal(err)
					}
				}
				b.StopTimer()
				txsPerOp := float64(st.txCalls.Load()) / float64(b.N)
				rttsPerOp := float64(st.rtts.Load()) / float64(b.N)
				if txsPerOp != 30 || rttsPerOp != 121 {
					b.Fatalf("unexpected Before metrics: write_txs/op=%v (want 30), simulated_rtts/op=%v (want 121)", txsPerOp, rttsPerOp)
				}
				b.ReportMetric(rttsPerOp, "simulated_rtts/op")
				b.ReportMetric(txsPerOp, "write_txs/op")
				b.ReportMetric(float64(st.lockInstanceCalls.Load())/float64(b.N), "lock_instance/op")
				b.ReportMetric(float64(st.queries.Load())/float64(b.N), "queries/op")
			})

			b.Run("After_ShortCircuit_1WriteTx", func(b *testing.B) {
				st := &t3MigFakeStore{inst: inst, rttDelay: rtt.delay, skipHistory: true}
				c := newT3MigTestController(b, st, nil)
				ctx := context.Background()

				b.ResetTimer()
				for range b.N {
					for range pendingPolls {
						if err := c.recordT3MigrationObservation(ctx, inst, activeRunOp, pendingStatus); err != nil {
							b.Fatal(err)
						}
					}
					if err := c.recordT3MigrationObservation(ctx, inst, activeRunOp, readyStatus); err != nil {
						b.Fatal(err)
					}
				}
				b.StopTimer()
				txsPerOp := float64(st.txCalls.Load()) / float64(b.N)
				rttsPerOp := float64(st.rtts.Load()) / float64(b.N)
				if txsPerOp != 1 || rttsPerOp != 5 {
					b.Fatalf("unexpected After metrics: write_txs/op=%v (want 1), simulated_rtts/op=%v (want 5)", txsPerOp, rttsPerOp)
				}
				b.ReportMetric(rttsPerOp, "simulated_rtts/op")
				b.ReportMetric(txsPerOp, "write_txs/op")
				b.ReportMetric(float64(st.lockInstanceCalls.Load())/float64(b.N), "lock_instance/op")
				b.ReportMetric(float64(st.queries.Load())/float64(b.N), "queries/op")
			})
		})
	}
}
