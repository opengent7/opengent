package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type phasePipelineInt4Row struct {
	val pgtype.Int4
	err error
}

func (r phasePipelineInt4Row) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	if len(dest) > 0 {
		if p, ok := dest[0].(*pgtype.Int4); ok {
			*p = r.val
		}
	}
	return nil
}

type phasePipelineDB struct {
	mu sync.Mutex

	pinGraceCalls     atomic.Int64
	beginCommandCalls atomic.Int64
	setPhaseCalls     atomic.Int64
	finishOpCalls     atomic.Int64
	withdrawOpCalls   atomic.Int64
	updateStateCalls  atomic.Int64
	claimSandboxCalls atomic.Int64
	placementCalls    atomic.Int64
	queryCalls        atomic.Int64

	pinnedGraceReturning *pgtype.Int4
	pinGraceArgs         []int32
	beginCommandErr      error
	setPhaseErr          error
	hasPlacementHistory  bool
	skipHistory          bool

	events      *[]string
	recordEvent func(string)
	onQuery     func(query string)
}

func (db *phasePipelineDB) emit(name string) {
	if db.recordEvent != nil {
		db.recordEvent(name)
	}
	if db.events != nil {
		db.mu.Lock()
		*db.events = append(*db.events, name)
		db.mu.Unlock()
	}
}

func (db *phasePipelineDB) Exec(_ context.Context, query string, _ ...any) (pgconn.CommandTag, error) {
	db.queryCalls.Add(1)
	if db.onQuery != nil {
		db.onQuery(query)
	}
	switch {
	case strings.Contains(query, "ClaimInstanceSandboxImage"):
		db.claimSandboxCalls.Add(1)
		return pgconn.NewCommandTag("UPDATE 1"), nil
	default:
		return pgconn.CommandTag{}, fmt.Errorf("unexpected exec: %s", query)
	}
}

func (*phasePipelineDB) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, errors.New("unexpected query")
}

func (db *phasePipelineDB) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	db.queryCalls.Add(1)
	if db.onQuery != nil {
		db.onQuery(query)
	}
	switch {
	case strings.Contains(query, "PinOperationStopGrace"):
		db.pinGraceCalls.Add(1)
		db.emit("PinOperationStopGrace")
		var passed int32
		if len(args) > 0 {
			passed, _ = args[0].(int32)
		}
		if !db.skipHistory {
			db.mu.Lock()
			db.pinGraceArgs = append(db.pinGraceArgs, passed)
			db.mu.Unlock()
		}
		if db.pinnedGraceReturning != nil {
			return phasePipelineInt4Row{val: *db.pinnedGraceReturning}
		}
		return phasePipelineInt4Row{val: pgtype.Int4{Int32: passed, Valid: true}}
	case strings.Contains(query, "LockInstance"):
		return reliabilityRow{err: pgx.ErrNoRows}
	case strings.Contains(query, "BeginOperationCommand"):
		db.beginCommandCalls.Add(1)
		db.emit("BeginOperationCommand")
		if db.beginCommandErr != nil {
			return reliabilityRow{err: db.beginCommandErr}
		}
		phase, _ := args[0].(string)
		tenantID, _ := args[1].(string)
		id, _ := args[2].(string)
		_ = phase
		return commandScanRow{id: id, tenantID: tenantID, attempts: 1, phaseAttempts: 1}
	case strings.Contains(query, "GetInstanceNodeFenceSeq"):
		return reliabilityRow{err: pgx.ErrNoRows}
	case strings.Contains(query, "SetOperationPhase"):
		db.setPhaseCalls.Add(1)
		if db.setPhaseErr != nil {
			return reliabilityRow{err: db.setPhaseErr}
		}
		return reliabilityRow{}
	case strings.Contains(query, "FinishOperation"):
		db.finishOpCalls.Add(1)
		return reliabilityRow{}
	case strings.Contains(query, "WithdrawOperation"):
		db.withdrawOpCalls.Add(1)
		return reliabilityRow{}
	case strings.Contains(query, "UpdateInstanceState"):
		db.updateStateCalls.Add(1)
		return reliabilityRow{}
	case strings.Contains(query, "InstanceHasPlacementHistory"):
		db.placementCalls.Add(1)
		return boolScanRow{val: db.hasPlacementHistory}
	default:
		return reliabilityRow{err: fmt.Errorf("unexpected queryRow: %s", query)}
	}
}

type phasePipelineCountingDB struct {
	db     *phasePipelineDB
	onCall func(query string)
}

func (c *phasePipelineCountingDB) Exec(ctx context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	c.onCall(query)
	return c.db.Exec(ctx, query, args...)
}

func (c *phasePipelineCountingDB) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	c.onCall(query)
	return c.db.Query(ctx, query, args...)
}

func (c *phasePipelineCountingDB) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	c.onCall(query)
	return c.db.QueryRow(ctx, query, args...)
}

type phasePipelineStore struct {
	db          *phasePipelineDB
	rttDelay    time.Duration
	skipHistory bool

	mu              sync.Mutex
	withScopeScopes []store.Scope
	withTxScopes    []store.Scope

	withScopeCalls atomic.Int64
	withTxCalls    atomic.Int64
	rtts           atomic.Int64
	overheadRTTs   atomic.Int64
}

func (s *phasePipelineStore) addRTT(n int64, overhead bool) {
	s.rtts.Add(n)
	if overhead {
		s.overheadRTTs.Add(n)
	}
	if s.rttDelay > 0 {
		time.Sleep(time.Duration(n) * s.rttDelay)
	}
}

func (s *phasePipelineStore) WithScope(_ context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	s.withScopeCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeScopes = append(s.withScopeScopes, scope)
		s.mu.Unlock()
	}
	s.addRTT(1, true)
	err := fn(sqlc.New(&phasePipelineCountingDB{
		db: s.db,
		onCall: func(query string) {
			s.addRTT(1, strings.Contains(query, "PinOperationStopGrace"))
		},
	}))
	s.addRTT(1, true)
	return err
}

func (s *phasePipelineStore) WithScopeTx(_ context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	s.withTxCalls.Add(1)
	if !s.skipHistory {
		s.mu.Lock()
		s.withTxScopes = append(s.withTxScopes, scope)
		s.mu.Unlock()
	}
	s.addRTT(2, true)
	err := fn(sqlc.New(&phasePipelineCountingDB{
		db: s.db,
		onCall: func(query string) {
			s.addRTT(1, strings.Contains(query, "PinOperationStopGrace"))
		},
	}), nil)
	s.addRTT(1, true)
	return err
}

type stopRecordingProvider struct {
	mu sync.Mutex

	caps         provider.Capabilities
	stops        []provider.StopRequest
	stopErr      error
	runID        string
	runSupported bool
	runOK        bool
	runErr       error
	events       *[]string
}

func (p *stopRecordingProvider) emit(name string) {
	if p.events == nil {
		return
	}
	p.mu.Lock()
	*p.events = append(*p.events, name)
	p.mu.Unlock()
}

func (*stopRecordingProvider) Ensure(context.Context, provider.EnsureRequest) error { return nil }
func (*stopRecordingProvider) Delete(context.Context, provider.DeleteRequest) error { return nil }
func (*stopRecordingProvider) Dial(context.Context, provider.Instance, uint32) (net.Conn, error) {
	return nil, errors.New("unused")
}
func (p *stopRecordingProvider) Capabilities() provider.Capabilities { return p.caps }

func (p *stopRecordingProvider) Stop(_ context.Context, req provider.StopRequest) error {
	p.emit("Stop")
	p.mu.Lock()
	p.stops = append(p.stops, req)
	p.mu.Unlock()
	return p.stopErr
}

func (p *stopRecordingProvider) CurrentRunID(context.Context, provider.Instance) (string, bool, bool, error) {
	p.emit("CurrentRunID")
	return p.runID, p.runSupported, p.runOK, p.runErr
}

func newPhasePipelineController(st Store, prov Provider, metrics *StartupMetrics) *Controller {
	return NewController(Options{
		Logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
		Store:        st,
		Metrics:      metrics,
		PollInterval: 250 * time.Millisecond,
		StopTimeout:  2 * time.Minute,
		StopGrace:    30 * time.Second,
		MaxAttempts:  3,
		ProviderFor: func(context.Context, sqlc.AgentInstance) Provider {
			return prov
		},
	})
}

func TestSendStopCommandSkipsPinWhenStopGraceAlreadyPinned(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		opType    string
		pinned    pgtype.Int4
		wantGrace time.Duration
	}{
		{
			name:      "pinned_45s",
			opType:    OpStop,
			pinned:    pgtype.Int4{Int32: 45, Valid: true},
			wantGrace: 45 * time.Second,
		},
		{
			name:      "pinned_zero_seconds",
			opType:    OpStop,
			pinned:    pgtype.Int4{Int32: 0, Valid: true},
			wantGrace: 0,
		},
		{
			name:      "hibernate_pinned_zero_seconds",
			opType:    OpHibernate,
			pinned:    pgtype.Int4{Int32: 0, Valid: true},
			wantGrace: 0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			db := &phasePipelineDB{}
			st := &phasePipelineStore{db: db}
			prov := &stopRecordingProvider{caps: provider.Capabilities{Nodes: true}}
			ctrl := newPhasePipelineController(st, prov, nil)
			hibernateGraceCalls := 0
			ctrl.SetHibernateGraceSource(func(context.Context, sqlc.AgentInstance) (time.Duration, error) {
				hibernateGraceCalls++
				return 99 * time.Second, errors.New("must not load hibernate grace when already pinned")
			})

			op := sqlc.Operation{
				ID:               "op_stop_pinned",
				TenantID:         "tnt_pipe",
				InstanceID:       "ins_pipe",
				Type:             tc.opType,
				Phase:            phaseStop,
				StopGraceSeconds: tc.pinned,
			}
			inst := sqlc.AgentInstance{
				ID:       "ins_pipe",
				TenantID: "tnt_pipe",
				NodeID:   pgtype.Text{String: "nod_1", Valid: true},
			}

			n, err := ctrl.sendStopCommand(context.Background(), op, inst, phaseStop, phaseAwaitStop)
			if err != nil {
				t.Fatalf("sendStopCommand: %v", err)
			}
			if n.done || n.wait == 0 {
				t.Fatalf("next = %+v, want wait > 0", n)
			}
			if got := db.pinGraceCalls.Load(); got != 0 {
				t.Fatalf("PinOperationStopGrace calls = %d, want 0", got)
			}
			if hibernateGraceCalls != 0 {
				t.Fatalf("hibernateGrace calls = %d, want 0", hibernateGraceCalls)
			}
			if got := st.withScopeCalls.Load(); got != 1 {
				t.Fatalf("WithScope calls = %d, want 1 (sendCommand only)", got)
			}
			if got := st.withTxCalls.Load(); got != 0 {
				t.Fatalf("WithScopeTx calls = %d, want 0", got)
			}
			if len(st.withScopeScopes) != 1 || st.withScopeScopes[0] != (store.Scope{TenantID: op.TenantID}) {
				t.Fatalf("withScopeScopes = %+v, want writable tenant scope", st.withScopeScopes)
			}
			if len(prov.stops) != 1 {
				t.Fatalf("Stop calls = %d, want 1", len(prov.stops))
			}
			if prov.stops[0].Grace != tc.wantGrace {
				t.Fatalf("StopRequest.Grace = %v, want %v", prov.stops[0].Grace, tc.wantGrace)
			}
		})
	}
}

func TestSendStopCommandPinsGraceBeforeRestartRunIDPrecheckAndAdoptsReturningValue(t *testing.T) {
	t.Parallel()

	t.Run("pins_before_CurrentRunID_and_uses_returning_winner", func(t *testing.T) {
		t.Parallel()
		var events []string
		winningGrace := pgtype.Int4{Int32: 42, Valid: true}
		db := &phasePipelineDB{
			pinnedGraceReturning: &winningGrace,
			events:               &events,
		}
		st := &phasePipelineStore{db: db}
		prov := &stopRecordingProvider{
			caps:         provider.Capabilities{Nodes: false},
			runID:        "run_current_1",
			runSupported: true,
			runOK:        true,
			events:       &events,
		}
		ctrl := newPhasePipelineController(st, prov, nil)
		ctrl.o.StopGrace = 15 * time.Second

		op := sqlc.Operation{
			ID:               "op_restart_unpinned",
			TenantID:         "tnt_pipe",
			InstanceID:       "ins_pipe",
			Type:             OpRestart,
			Phase:            phaseStop,
			StopGraceSeconds: pgtype.Int4{Valid: false},
		}
		inst := sqlc.AgentInstance{
			ID:       "ins_pipe",
			TenantID: "tnt_pipe",
			TargetID: pgtype.Text{String: "tgt_sb", Valid: true},
		}

		n, err := ctrl.sendStopCommand(context.Background(), op, inst, phaseStop, phaseAwaitStop)
		if err != nil {
			t.Fatalf("sendStopCommand: %v", err)
		}
		if n.done || n.wait == 0 {
			t.Fatalf("next = %+v, want wait > 0", n)
		}
		wantOrder := []string{"PinOperationStopGrace", "CurrentRunID", "BeginOperationCommand", "Stop"}
		if !reflect.DeepEqual(events, wantOrder) {
			t.Fatalf("event order = %v, want %v", events, wantOrder)
		}
		if got := db.pinGraceCalls.Load(); got != 1 {
			t.Fatalf("PinOperationStopGrace calls = %d, want 1", got)
		}
		if !reflect.DeepEqual(db.pinGraceArgs, []int32{15}) {
			t.Fatalf("PinOperationStopGrace args = %v, want [15]", db.pinGraceArgs)
		}
		if got := st.withScopeCalls.Load(); got != 2 {
			t.Fatalf("WithScope calls = %d, want 2 (pin + sendCommand)", got)
		}
		if got := st.withTxCalls.Load(); got != 0 {
			t.Fatalf("WithScopeTx calls = %d, want 0", got)
		}
		if len(prov.stops) != 1 {
			t.Fatalf("Stop calls = %d, want 1", len(prov.stops))
		}
		if prov.stops[0].Grace != 42*time.Second {
			t.Fatalf("StopRequest.Grace = %v, want 42s (SQL RETURNING winner)", prov.stops[0].Grace)
		}
		if prov.stops[0].ExpectedRunID != "run_current_1" {
			t.Fatalf("StopRequest.ExpectedRunID = %q, want run_current_1", prov.stops[0].ExpectedRunID)
		}
	})

	t.Run("pin_commits_independently_when_CurrentRunID_precheck_fails", func(t *testing.T) {
		t.Parallel()
		var events []string
		winningGrace := pgtype.Int4{Int32: 20, Valid: true}
		db := &phasePipelineDB{
			pinnedGraceReturning: &winningGrace,
			events:               &events,
		}
		st := &phasePipelineStore{db: db}
		prov := &stopRecordingProvider{
			caps:         provider.Capabilities{Nodes: false},
			runSupported: true,
			runErr:       errors.New("temporary provider inspection outage"),
			events:       &events,
		}
		ctrl := newPhasePipelineController(st, prov, nil)
		ctrl.o.StopGrace = 20 * time.Second

		op := sqlc.Operation{
			ID:               "op_restart_runid_err",
			TenantID:         "tnt_pipe",
			InstanceID:       "ins_pipe",
			Type:             OpRestart,
			Phase:            phaseStop,
			StopGraceSeconds: pgtype.Int4{Valid: false},
		}
		inst := sqlc.AgentInstance{
			ID:       "ins_pipe",
			TenantID: "tnt_pipe",
			TargetID: pgtype.Text{String: "tgt_sb", Valid: true},
		}

		n, err := ctrl.sendStopCommand(context.Background(), op, inst, phaseStop, phaseAwaitStop)
		if err != nil {
			t.Fatalf("sendStopCommand: %v", err)
		}
		if n.done || n.wait == 0 {
			t.Fatalf("next = %+v, want retry wait > 0", n)
		}
		wantOrder := []string{"PinOperationStopGrace", "CurrentRunID"}
		if !reflect.DeepEqual(events, wantOrder) {
			t.Fatalf("event order = %v, want %v", events, wantOrder)
		}
		if got := db.pinGraceCalls.Load(); got != 1 {
			t.Fatalf("PinOperationStopGrace calls = %d, want 1", got)
		}
		if got := db.beginCommandCalls.Load(); got != 0 {
			t.Fatalf("BeginOperationCommand calls = %d, want 0", got)
		}
		if len(prov.stops) != 0 {
			t.Fatalf("Stop calls = %d, want 0", len(prov.stops))
		}
		if got := st.withTxCalls.Load(); got != 0 {
			t.Fatalf("WithScopeTx calls = %d, want 0", got)
		}
	})
}

func TestSendStopCommandPinnedRetryBlockedWhenOperationDeletedOrTerminal(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"deleted_operation", "terminal_operation"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := &phasePipelineDB{beginCommandErr: pgx.ErrNoRows}
			st := &phasePipelineStore{db: db}
			prov := &stopRecordingProvider{caps: provider.Capabilities{Nodes: true}}
			ctrl := newPhasePipelineController(st, prov, nil)

			op := sqlc.Operation{
				ID:               "op_gone",
				TenantID:         "tnt_pipe",
				InstanceID:       "ins_pipe",
				Type:             OpStop,
				Phase:            phaseStop,
				StopGraceSeconds: pgtype.Int4{Int32: 30, Valid: true},
			}
			inst := sqlc.AgentInstance{
				ID:       "ins_pipe",
				TenantID: "tnt_pipe",
				NodeID:   pgtype.Text{String: "nod_1", Valid: true},
			}

			n, err := ctrl.sendStopCommand(context.Background(), op, inst, phaseStop, phaseAwaitStop)
			if err != nil {
				t.Fatalf("sendStopCommand: %v", err)
			}
			if !n.done {
				t.Fatalf("next = %+v, want finished (done=true)", n)
			}
			if got := db.pinGraceCalls.Load(); got != 0 {
				t.Fatalf("PinOperationStopGrace calls = %d, want 0", got)
			}
			if got := db.beginCommandCalls.Load(); got != 1 {
				t.Fatalf("BeginOperationCommand calls = %d, want 1", got)
			}
			if len(prov.stops) != 0 {
				t.Fatalf("Stop calls = %d, want 0 when BeginOperationCommand blocks retry", len(prov.stops))
			}
			if got := st.withScopeCalls.Load(); got != 1 {
				t.Fatalf("WithScope calls = %d, want 1", got)
			}
			if got := st.withTxCalls.Load(); got != 0 {
				t.Fatalf("WithScopeTx calls = %d, want 0", got)
			}
		})
	}
}

func phaseHistogramSampleCount(t *testing.T, reg *prometheus.Registry, phase, opType string) uint64 {
	t.Helper()
	mfs, err := reg.Gather()
	if err != nil {
		t.Fatalf("gather metrics: %v", err)
	}
	var total uint64
	for _, mf := range mfs {
		if mf.GetName() != "opengent_lifecycle_phase_duration_seconds" {
			continue
		}
		for _, m := range mf.GetMetric() {
			var gotPhase, gotOp string
			for _, lp := range m.GetLabel() {
				switch lp.GetName() {
				case "phase":
					gotPhase = lp.GetValue()
				case "op_type":
					gotOp = lp.GetValue()
				}
			}
			if gotPhase == phase && gotOp == opType {
				total += m.GetHistogram().GetSampleCount()
			}
		}
	}
	return total
}

func TestLifecyclePhaseHelpersUseWithScopeAndPreserveSemantics(t *testing.T) {
	t.Parallel()

	t.Run("setPhaseFor_uses_WithScope_and_observes_post_commit_metrics", func(t *testing.T) {
		t.Parallel()
		reg := prometheus.NewRegistry()
		metrics := NewStartupMetrics()
		if err := metrics.Register(reg); err != nil {
			t.Fatalf("register metrics: %v", err)
		}
		db := &phasePipelineDB{}
		st := &phasePipelineStore{db: db}
		ctrl := newPhasePipelineController(st, &stopRecordingProvider{caps: provider.Capabilities{Nodes: true}}, metrics)

		op := sqlc.Operation{
			ID:             "op_phase_1",
			TenantID:       "tnt_alpha",
			InstanceID:     "ins_1",
			Type:           OpStart,
			Phase:          phaseSchedule,
			PhaseStartedAt: pgtype.Timestamptz{Time: timeNow().Add(-500 * time.Millisecond), Valid: true},
		}
		inst := sqlc.AgentInstance{
			ID:       "ins_1",
			TenantID: "tnt_alpha",
			NodeID:   pgtype.Text{String: "nod_1", Valid: true},
		}

		n, err := ctrl.setPhaseFor(context.Background(), op, inst, phaseEnsure, 0)
		if err != nil {
			t.Fatalf("setPhaseFor: %v", err)
		}
		if n != proceed {
			t.Fatalf("next = %+v, want proceed", n)
		}
		if got := st.withScopeCalls.Load(); got != 1 {
			t.Fatalf("WithScope calls = %d, want 1", got)
		}
		if got := st.withTxCalls.Load(); got != 0 {
			t.Fatalf("WithScopeTx calls = %d, want 0", got)
		}
		wantScopes := []store.Scope{{TenantID: "tnt_alpha"}}
		if !reflect.DeepEqual(st.withScopeScopes, wantScopes) {
			t.Fatalf("withScopeScopes = %+v, want %+v", st.withScopeScopes, wantScopes)
		}
		if got := db.setPhaseCalls.Load(); got != 1 {
			t.Fatalf("SetOperationPhase calls = %d, want 1", got)
		}
		if got := phaseHistogramSampleCount(t, reg, phaseSchedule, OpStart); got != 1 {
			t.Fatalf("phase metric sample count = %d, want 1", got)
		}
	})

	t.Run("setPhaseFor_handles_ErrNoRows_as_finished_without_metrics", func(t *testing.T) {
		t.Parallel()
		reg := prometheus.NewRegistry()
		metrics := NewStartupMetrics()
		if err := metrics.Register(reg); err != nil {
			t.Fatalf("register metrics: %v", err)
		}
		db := &phasePipelineDB{setPhaseErr: pgx.ErrNoRows}
		st := &phasePipelineStore{db: db}
		ctrl := newPhasePipelineController(st, &stopRecordingProvider{caps: provider.Capabilities{Nodes: true}}, metrics)

		op := sqlc.Operation{
			ID:             "op_phase_gone",
			TenantID:       "tnt_alpha",
			InstanceID:     "ins_1",
			Type:           OpStart,
			Phase:          phaseSchedule,
			PhaseStartedAt: pgtype.Timestamptz{Time: timeNow().Add(-500 * time.Millisecond), Valid: true},
		}

		n, err := ctrl.setPhaseFor(context.Background(), op, sqlc.AgentInstance{ID: "ins_1", TenantID: "tnt_alpha"}, phaseEnsure, 0)
		if err != nil {
			t.Fatalf("setPhaseFor: %v", err)
		}
		if n != finished {
			t.Fatalf("next = %+v, want finished", n)
		}
		if got := st.withScopeCalls.Load(); got != 1 || st.withTxCalls.Load() != 0 {
			t.Fatalf("calls: WithScope=%d WithScopeTx=%d, want 1/0", st.withScopeCalls.Load(), st.withTxCalls.Load())
		}
		if got := phaseHistogramSampleCount(t, reg, phaseSchedule, OpStart); got != 0 {
			t.Fatalf("phase metric sample count = %d, want 0 on ErrNoRows", got)
		}
	})

	t.Run("setPhaseFor_propagates_error_without_metrics", func(t *testing.T) {
		t.Parallel()
		reg := prometheus.NewRegistry()
		metrics := NewStartupMetrics()
		if err := metrics.Register(reg); err != nil {
			t.Fatalf("register metrics: %v", err)
		}
		boom := errors.New("connection reset")
		db := &phasePipelineDB{setPhaseErr: boom}
		st := &phasePipelineStore{db: db}
		ctrl := newPhasePipelineController(st, &stopRecordingProvider{caps: provider.Capabilities{Nodes: true}}, metrics)

		op := sqlc.Operation{
			ID:             "op_phase_err",
			TenantID:       "tnt_alpha",
			InstanceID:     "ins_1",
			Type:           OpStart,
			Phase:          phaseSchedule,
			PhaseStartedAt: pgtype.Timestamptz{Time: timeNow().Add(-500 * time.Millisecond), Valid: true},
		}

		_, err := ctrl.setPhaseFor(context.Background(), op, sqlc.AgentInstance{ID: "ins_1", TenantID: "tnt_alpha"}, phaseEnsure, 0)
		if !errors.Is(err, boom) {
			t.Fatalf("err = %v, want %v", err, boom)
		}
		if got := st.withScopeCalls.Load(); got != 1 || st.withTxCalls.Load() != 0 {
			t.Fatalf("calls: WithScope=%d WithScopeTx=%d, want 1/0", st.withScopeCalls.Load(), st.withTxCalls.Load())
		}
		if got := phaseHistogramSampleCount(t, reg, phaseSchedule, OpStart); got != 0 {
			t.Fatalf("phase metric sample count = %d, want 0 on DB error", got)
		}
	})

	t.Run("ensured_and_claimSandboxImage_use_WithScope", func(t *testing.T) {
		t.Parallel()
		reg := prometheus.NewRegistry()
		metrics := NewStartupMetrics()
		if err := metrics.Register(reg); err != nil {
			t.Fatalf("register metrics: %v", err)
		}
		db := &phasePipelineDB{}
		st := &phasePipelineStore{db: db}
		ctrl := newPhasePipelineController(st, &stopRecordingProvider{caps: provider.Capabilities{Nodes: false}}, metrics)

		op := sqlc.Operation{
			ID:             "op_ensured",
			TenantID:       "tnt_beta",
			InstanceID:     "ins_sb",
			Type:           OpCreate,
			Phase:          phaseAwaitEnsure,
			PhaseStartedAt: pgtype.Timestamptz{Time: timeNow().Add(-200 * time.Millisecond), Valid: true},
		}
		inst := sqlc.AgentInstance{
			ID:       "ins_sb",
			TenantID: "tnt_beta",
			State:    string(domain.StateProvisioning),
			TargetID: pgtype.Text{String: "tgt_sb", Valid: true},
		}

		n, err := ctrl.ensured(context.Background(), op, inst)
		if err != nil {
			t.Fatalf("ensured: %v", err)
		}
		if n != proceed {
			t.Fatalf("next = %+v, want proceed", n)
		}
		if got := db.claimSandboxCalls.Load(); got != 1 {
			t.Fatalf("ClaimInstanceSandboxImage calls = %d, want 1", got)
		}
		if got := db.updateStateCalls.Load(); got != 1 {
			t.Fatalf("UpdateInstanceState calls = %d, want 1", got)
		}
		if got := db.setPhaseCalls.Load(); got != 1 {
			t.Fatalf("SetOperationPhase calls = %d, want 1", got)
		}
		if got := st.withScopeCalls.Load(); got != 2 || st.withTxCalls.Load() != 0 {
			t.Fatalf("calls: WithScope=%d WithScopeTx=%d, want 2/0", st.withScopeCalls.Load(), st.withTxCalls.Load())
		}
		wantScopes := []store.Scope{{TenantID: "tnt_beta"}, {TenantID: "tnt_beta"}}
		if !reflect.DeepEqual(st.withScopeScopes, wantScopes) {
			t.Fatalf("withScopeScopes = %+v, want %+v", st.withScopeScopes, wantScopes)
		}
		if got := phaseHistogramSampleCount(t, reg, phaseAwaitEnsure, OpCreate); got != 1 {
			t.Fatalf("phase metric sample count = %d, want 1", got)
		}
	})

	t.Run("finishOp_and_withdrawUnschedulable_use_WithScope", func(t *testing.T) {
		t.Parallel()
		db := &phasePipelineDB{}
		st := &phasePipelineStore{db: db}
		ctrl := newPhasePipelineController(st, &stopRecordingProvider{caps: provider.Capabilities{Nodes: true}}, nil)

		op := sqlc.Operation{ID: "op_w", TenantID: "tnt_gamma", InstanceID: "ins_w", Type: OpCreate, Phase: phaseAwaitEnsure}
		if n, err := ctrl.withdrawUnschedulable(context.Background(), op, phaseEnsure, "unschedulable"); err != nil || n != proceed {
			t.Fatalf("withdrawUnschedulable: next=%+v err=%v", n, err)
		}
		if n, err := ctrl.finishOp(context.Background(), op, OpStatusFailed, ReasonInstanceNotFound, "gone"); err != nil || n != finished {
			t.Fatalf("finishOp: next=%+v err=%v", n, err)
		}
		if got := db.withdrawOpCalls.Load(); got != 1 {
			t.Fatalf("WithdrawOperation calls = %d, want 1", got)
		}
		if got := db.finishOpCalls.Load(); got != 1 {
			t.Fatalf("FinishOperation calls = %d, want 1", got)
		}
		if got := st.withScopeCalls.Load(); got != 2 || st.withTxCalls.Load() != 0 {
			t.Fatalf("calls: WithScope=%d WithScopeTx=%d, want 2/0", st.withScopeCalls.Load(), st.withTxCalls.Load())
		}
	})

	t.Run("begin_OpRetry_uses_ReadOnly_WithScope_then_writable_WithScope", func(t *testing.T) {
		t.Parallel()
		db := &phasePipelineDB{hasPlacementHistory: false}
		st := &phasePipelineStore{db: db}
		ctrl := newPhasePipelineController(st, &stopRecordingProvider{caps: provider.Capabilities{Nodes: true}}, nil)

		op := sqlc.Operation{ID: "op_retry", TenantID: "tnt_delta", InstanceID: "ins_retry", Type: OpRetry}
		inst := sqlc.AgentInstance{ID: "ins_retry", TenantID: "tnt_delta"}

		n, err := ctrl.begin(context.Background(), op, inst)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		if n != proceed {
			t.Fatalf("next = %+v, want proceed", n)
		}
		if got := db.placementCalls.Load(); got != 1 {
			t.Fatalf("InstanceHasPlacementHistory calls = %d, want 1", got)
		}
		if got := db.setPhaseCalls.Load(); got != 1 {
			t.Fatalf("SetOperationPhase calls = %d, want 1", got)
		}
		if got := st.withTxCalls.Load(); got != 0 {
			t.Fatalf("WithScopeTx calls = %d, want 0", got)
		}
		wantScopes := []store.Scope{
			{TenantID: "tnt_delta", ReadOnly: true},
			{TenantID: "tnt_delta"},
		}
		if !reflect.DeepEqual(st.withScopeScopes, wantScopes) {
			t.Fatalf("withScopeScopes = %+v, want %+v", st.withScopeScopes, wantScopes)
		}
	})
}

func legacySetPhaseFor(ctx context.Context, c *Controller, op sqlc.Operation, phase string, phaseAttempts int32) (next, error) {
	err := c.tx(ctx, op.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
		_, err := q.SetOperationPhase(ctx, sqlc.SetOperationPhaseParams{
			TenantID: op.TenantID, ID: op.ID, Phase: phase, PhaseAttempts: phaseAttempts,
		})
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return finished, nil
	}
	if err != nil {
		return next{}, err
	}
	return proceed, nil
}

func legacySendStopCommandPinnedRetry(ctx context.Context, c *Controller, op sqlc.Operation, inst sqlc.AgentInstance) (next, error) {
	grace := c.o.StopGrace
	if op.StopGraceSeconds.Valid {
		grace = time.Duration(op.StopGraceSeconds.Int32) * time.Second
	}
	var seconds pgtype.Int4
	if err := c.tx(ctx, op.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
		var err error
		seconds, err = q.PinOperationStopGrace(ctx, sqlc.PinOperationStopGraceParams{
			TenantID: op.TenantID, ID: op.ID, GraceSeconds: int32(grace / time.Second), //nolint:gosec // bounded test duration
		})
		return err
	}); err != nil {
		return next{}, err
	}
	var updated sqlc.Operation
	var fenceSeq uint64
	if err := c.tx(ctx, op.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
		if _, lerr := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: op.TenantID, ID: inst.ID}); lerr != nil && !errors.Is(lerr, pgx.ErrNoRows) {
			return lerr
		}
		var err error
		updated, err = q.BeginOperationCommand(ctx, sqlc.BeginOperationCommandParams{
			TenantID: op.TenantID, ID: op.ID, Phase: phaseAwaitStop,
		})
		if err != nil {
			return err
		}
		if seq, serr := q.GetInstanceNodeFenceSeq(ctx, sqlc.GetInstanceNodeFenceSeqParams{
			TenantID: op.TenantID, ID: inst.ID,
		}); serr != nil && !errors.Is(serr, pgx.ErrNoRows) {
			return serr
		} else if serr == nil && seq > 0 {
			fenceSeq = uint64(seq)
		}
		return nil
	}); err != nil {
		return next{}, err
	}
	if err := c.providerFor(ctx, inst).Stop(ctx, provider.StopRequest{
		AttemptID:   nodeOpID(updated, updated.Attempts),
		Instance:    instanceRef(inst),
		Grace:       time.Duration(seconds.Int32) * time.Second,
		AllowAbsent: true,
		FenceSeq:    fenceSeq,
	}); err != nil {
		return next{}, err
	}
	return waitFor(c.o.PollInterval), nil
}

func BenchmarkLifecyclePhasePipeliningComparison(b *testing.B) {
	ctx := context.Background()
	op := sqlc.Operation{
		ID:               "op_bench",
		TenantID:         "tnt_bench",
		InstanceID:       "ins_bench",
		Type:             OpStop,
		Phase:            phaseStop,
		StopGraceSeconds: pgtype.Int4{Int32: 45, Valid: true},
	}
	inst := sqlc.AgentInstance{
		ID:       "ins_bench",
		TenantID: "tnt_bench",
		NodeID:   pgtype.Text{String: "nod_bench", Valid: true},
	}

	for _, rtt := range []struct {
		name  string
		delay time.Duration
	}{
		{name: "0msRTT", delay: 0},
		{name: "1msRTT", delay: time.Millisecond},
	} {
		b.Run(rtt.name, func(b *testing.B) {
			b.Run("SetPhaseFor_Before_WithScopeTx_4RTTs", func(b *testing.B) {
				db := &phasePipelineDB{skipHistory: true}
				st := &phasePipelineStore{db: db, rttDelay: rtt.delay, skipHistory: true}
				ctrl := newPhasePipelineController(st, &stopRecordingProvider{caps: provider.Capabilities{Nodes: true}}, nil)

				b.ResetTimer()
				for range b.N {
					if n, err := legacySetPhaseFor(ctx, ctrl, op, phaseStop, 0); err != nil || n != proceed {
						b.Fatalf("legacySetPhaseFor: next=%+v err=%v", n, err)
					}
				}
				b.StopTimer()
				b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "simulated_rtts/op")
				b.ReportMetric(float64(st.overheadRTTs.Load())/float64(b.N), "tx_overhead_rtts/op")
				b.ReportMetric(float64(st.withScopeCalls.Load())/float64(b.N), "with_scope/op")
				b.ReportMetric(float64(st.withTxCalls.Load())/float64(b.N), "with_scope_tx/op")
			})

			b.Run("SetPhaseFor_After_WithScope_3RTTs", func(b *testing.B) {
				db := &phasePipelineDB{skipHistory: true}
				st := &phasePipelineStore{db: db, rttDelay: rtt.delay, skipHistory: true}
				ctrl := newPhasePipelineController(st, &stopRecordingProvider{caps: provider.Capabilities{Nodes: true}}, nil)

				b.ResetTimer()
				for range b.N {
					if n, err := ctrl.setPhaseFor(ctx, op, inst, phaseStop, 0); err != nil || n != proceed {
						b.Fatalf("setPhaseFor: next=%+v err=%v", n, err)
					}
				}
				b.StopTimer()
				b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "simulated_rtts/op")
				b.ReportMetric(float64(st.overheadRTTs.Load())/float64(b.N), "tx_overhead_rtts/op")
				b.ReportMetric(float64(st.withScopeCalls.Load())/float64(b.N), "with_scope/op")
				b.ReportMetric(float64(st.withTxCalls.Load())/float64(b.N), "with_scope_tx/op")
			})

			b.Run("PinnedStopRetry_Before_WithScopeTx_PinAndSend_10RTTs", func(b *testing.B) {
				db := &phasePipelineDB{skipHistory: true}
				st := &phasePipelineStore{db: db, rttDelay: rtt.delay, skipHistory: true}
				prov := &stopRecordingProvider{caps: provider.Capabilities{Nodes: true}}
				ctrl := newPhasePipelineController(st, prov, nil)

				b.ResetTimer()
				for range b.N {
					prov.stops = prov.stops[:0]
					if n, err := legacySendStopCommandPinnedRetry(ctx, ctrl, op, inst); err != nil || n.wait == 0 {
						b.Fatalf("legacySendStopCommandPinnedRetry: next=%+v err=%v", n, err)
					}
				}
				b.StopTimer()
				b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "simulated_rtts/op")
				b.ReportMetric(float64(st.overheadRTTs.Load())/float64(b.N), "pin_plus_tx_overhead_rtts/op")
				b.ReportMetric(float64(db.pinGraceCalls.Load())/float64(b.N), "pin_queries/op")
				b.ReportMetric(float64(st.withScopeCalls.Load())/float64(b.N), "with_scope/op")
				b.ReportMetric(float64(st.withTxCalls.Load())/float64(b.N), "with_scope_tx/op")
			})

			b.Run("PinnedStopRetry_After_WithScope_SkipPin_5RTTs", func(b *testing.B) {
				db := &phasePipelineDB{skipHistory: true}
				st := &phasePipelineStore{db: db, rttDelay: rtt.delay, skipHistory: true}
				prov := &stopRecordingProvider{caps: provider.Capabilities{Nodes: true}}
				ctrl := newPhasePipelineController(st, prov, nil)

				b.ResetTimer()
				for range b.N {
					prov.stops = prov.stops[:0]
					if n, err := ctrl.sendStopCommand(ctx, op, inst, phaseStop, phaseAwaitStop); err != nil || n.wait == 0 {
						b.Fatalf("sendStopCommand: next=%+v err=%v", n, err)
					}
				}
				b.StopTimer()
				b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "simulated_rtts/op")
				b.ReportMetric(float64(st.overheadRTTs.Load())/float64(b.N), "pin_plus_tx_overhead_rtts/op")
				b.ReportMetric(float64(db.pinGraceCalls.Load())/float64(b.N), "pin_queries/op")
				b.ReportMetric(float64(st.withScopeCalls.Load())/float64(b.N), "with_scope/op")
				b.ReportMetric(float64(st.withTxCalls.Load())/float64(b.N), "with_scope_tx/op")
			})
		})
	}
}
