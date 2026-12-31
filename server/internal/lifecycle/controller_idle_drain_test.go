package lifecycle

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type structScanRow struct {
	val any
	err error
}

func (r structScanRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	rv := reflect.ValueOf(r.val)
	if rv.Kind() != reflect.Struct {
		return errors.New("structScanRow expects struct")
	}
	for i := 0; i < len(dest) && i < rv.NumField(); i++ {
		reflect.ValueOf(dest[i]).Elem().Set(rv.Field(i))
	}
	return nil
}

type idleDrainStore struct {
	mu                  sync.Mutex
	inst                sqlc.AgentInstance
	op                  sqlc.Operation
	snap                sqlc.Snapshot
	holders             map[string]sqlc.CapabilityDrainHolder
	phases              []string
	nextScheduledRun    pgtype.Timestamptz
	nextScheduledSet    bool
	touchedAt           []time.Time
	deletedSnapshots    []string
	modelRestartCleared bool
	desiredStateUpdates []string
	beginCommandCalls   int
	finishedCode        string
	finishedStatus      string
}

func newIdleDrainStore(inst sqlc.AgentInstance, op sqlc.Operation) *idleDrainStore {
	return &idleDrainStore{
		inst:    inst,
		op:      op,
		holders: map[string]sqlc.CapabilityDrainHolder{},
	}
}

func (s *idleDrainStore) WithScope(_ context.Context, _ store.Scope, fn func(*sqlc.Queries) error) error {
	return fn(sqlc.New(s))
}

func (s *idleDrainStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	return fn(sqlc.New(s), nil)
}

func (s *idleDrainStore) Exec(_ context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case strings.Contains(query, "InsertCapabilityDrainHolder"):
		h := sqlc.CapabilityDrainHolder{
			Holder:     args[0].(string),
			TenantID:   args[1].(string),
			InstanceID: args[2].(string),
			RunOpID:    args[3].(string),
		}
		s.holders[h.Holder] = h
		return pgconn.NewCommandTag("INSERT 1"), nil
	case strings.Contains(query, "DeleteCapabilityDrainHolderIfToken"):
		holder, token := args[1].(string), args[2].(string)
		if h, ok := s.holders[holder]; ok && h.ReleaseToken == token {
			delete(s.holders, holder)
		}
		return pgconn.NewCommandTag("DELETE 1"), nil
	case strings.Contains(query, "DeleteCapabilityDrainHolder"):
		holder := args[1].(string)
		delete(s.holders, holder)
		return pgconn.NewCommandTag("DELETE 1"), nil
	case strings.Contains(query, "DeferCapabilityRestartDrainHolder"):
		holder := args[1].(string)
		if h, ok := s.holders[holder]; ok {
			h.RestartOpID = ""
			h.ReleaseToken = ""
			h.UnackedStopAttempt = 0
			h.ReleaseRequestedAt = pgtype.Timestamptz{Time: time.Now().UTC(), Valid: true}
			s.holders[holder] = h
		}
		return pgconn.NewCommandTag("UPDATE 1"), nil
	case strings.Contains(query, "MarkCapabilityDrainHolderReleasing"):
		holder := args[0].(string)
		h := s.holders[holder]
		h.Holder = holder
		h.TenantID = args[1].(string)
		h.InstanceID = args[2].(string)
		h.RunOpID = args[3].(string)
		h.ReleaseToken = args[5].(string)
		h.ReleaseRequestedAt = pgtype.Timestamptz{Time: time.Now().UTC(), Valid: true}
		s.holders[holder] = h
		return pgconn.NewCommandTag("INSERT 1"), nil
	case strings.Contains(query, "ClaimCapabilityDrainHolderForRelease"):
		token, holder := args[0].(string), args[2].(string)
		h, ok := s.holders[holder]
		if !ok {
			return pgconn.NewCommandTag("UPDATE 0"), nil
		}
		h.RestartOpID = ""
		h.ReleaseToken = token
		h.ReleaseRequestedAt = pgtype.Timestamptz{Time: time.Now().UTC(), Valid: true}
		s.holders[holder] = h
		return pgconn.NewCommandTag("UPDATE 1"), nil
	case strings.Contains(query, "SetInstanceNextScheduledRun"):
		s.nextScheduledRun = args[0].(pgtype.Timestamptz)
		s.nextScheduledSet = true
		return pgconn.NewCommandTag("UPDATE 1"), nil
	case strings.Contains(query, "TouchInstanceActivity"):
		if ts, ok := args[0].(pgtype.Timestamptz); ok && ts.Valid {
			s.touchedAt = append(s.touchedAt, ts.Time)
		}
		return pgconn.NewCommandTag("UPDATE 1"), nil
	case strings.Contains(query, "DeleteSnapshot"):
		s.deletedSnapshots = append(s.deletedSnapshots, args[1].(string))
		return pgconn.NewCommandTag("DELETE 1"), nil
	case strings.Contains(query, "ClearInstanceModelPlatformRestarted"):
		s.modelRestartCleared = true
		return pgconn.NewCommandTag("UPDATE 1"), nil
	case strings.Contains(query, "SetInstanceDesiredState"):
		desired := args[0].(string)
		s.inst.DesiredState = desired
		s.desiredStateUpdates = append(s.desiredStateUpdates, desired)
		return pgconn.NewCommandTag("UPDATE 1"), nil
	default:
		return pgconn.CommandTag{}, errors.New("unexpected exec: " + query)
	}
}

func (*idleDrainStore) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, errors.New("unexpected query")
}

func (s *idleDrainStore) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case strings.Contains(query, "GetCapabilityDrainHolderByRestartOp"):
		opID := args[1].(string)
		for _, h := range s.holders {
			if h.RestartOpID == opID && !h.ReleaseRequestedAt.Valid {
				return structScanRow{val: h}
			}
		}
		return structScanRow{err: pgx.ErrNoRows}
	case strings.Contains(query, "GetCapabilityDrainHolderForUpdate"):
		holder := args[1].(string)
		if h, ok := s.holders[holder]; ok {
			return structScanRow{val: h}
		}
		return structScanRow{err: pgx.ErrNoRows}
	case strings.Contains(query, "LockInstance"):
		return structScanRow{val: s.inst}
	case strings.Contains(query, "LockOperation"), strings.Contains(query, "GetOperation"):
		return structScanRow{val: s.op}
	case strings.Contains(query, "UpdateInstanceState"):
		s.inst.State = args[0].(string)
		return structScanRow{val: s.inst}
	case strings.Contains(query, "SetOperationPhase"):
		phase := args[0].(string)
		s.phases = append(s.phases, phase)
		s.op.Phase = phase
		return structScanRow{val: s.op}
	case strings.Contains(query, "GetSnapshotByID"):
		return structScanRow{val: s.snap}
	case strings.Contains(query, "BeginOperationCommand"):
		s.beginCommandCalls++
		if s.op.Status == OpStatusFailed || s.op.Status == OpStatusSucceeded {
			return structScanRow{err: pgx.ErrNoRows}
		}
		s.op.Attempts++
		return structScanRow{val: s.op}
	case strings.Contains(query, "FinishOperation"):
		s.finishedStatus = args[0].(string)
		s.finishedCode = args[1].(string)
		s.op.Status = s.finishedStatus
		s.op.ErrorCode = s.finishedCode
		return structScanRow{val: s.op}
	case strings.Contains(query, "CreateOperation"):
		return structScanRow{val: sqlc.Operation{
			ID: args[0].(string), TenantID: args[1].(string), ProjectID: args[2].(string),
			InstanceID: args[3].(string), Type: args[4].(string), Status: args[5].(string),
		}}
	default:
		return structScanRow{err: errors.New("unexpected query row: " + query)}
	}
}

func newIdleDrainController(t *testing.T, st *idleDrainStore, handler http.HandlerFunc) *Controller {
	t.Helper()
	nodes := &reliabilityNodeControl{openErr: errors.New("node is not connected")}
	c := NewController(Options{Logger: slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)), Store: st, Nodes: nodes})
	if handler != nil {
		srv := httptest.NewTLSServer(handler)
		t.Cleanup(srv.Close)
		nodes.dial = func(ctx context.Context) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "tcp", srv.Listener.Addr().String())
		}
		c.o.PlatformCert = srv.TLS.Certificates[0]
	}
	return c
}

func TestAcquireIdleDrain(t *testing.T) {
	inst := sqlc.AgentInstance{
		ID: "ins_idle", TenantID: "tnt_1", State: string(domain.StateRunning), DesiredState: "running",
		NodeID: pgtype.Text{String: "nod_1", Valid: true}, RuntimeRunOpID: pgtype.Text{String: "op_run1", Valid: true},
	}

	t.Run("drain-if-idle busy deletes holder without leaking", func(t *testing.T) {
		st := newIdleDrainStore(inst, sqlc.Operation{})
		c := newIdleDrainController(t, st, func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost || r.URL.Path != "/v1/drain-if-idle" {
				http.Error(w, "unexpected path "+r.URL.Path, http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(runtimeagent.DrainIfIdleResult{
				Drained: false, Busy: true, RuntimeRunning: true,
				Activity: runtimeagent.Activity{Known: true, QueuedRuns: 1},
			})
		})
		res, err := c.AcquireIdleDrain(context.Background(), inst)
		if err != nil {
			t.Fatal(err)
		}
		if res.Drained || res.Reason != "queued_run" || len(st.holders) != 0 {
			t.Fatalf("res=%+v holders=%d, want not drained / queued_run / 0 holders", res, len(st.holders))
		}
	})

	t.Run("drain-if-idle idle persists holder", func(t *testing.T) {
		st := newIdleDrainStore(inst, sqlc.Operation{})
		c := newIdleDrainController(t, st, func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost || r.URL.Path != "/v1/drain-if-idle" {
				http.Error(w, "not found", http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(runtimeagent.DrainIfIdleResult{
				Drained: true, Settled: true, RuntimeRunning: true,
				Activity: runtimeagent.Activity{Known: true},
			})
		})
		res, err := c.AcquireIdleDrain(context.Background(), inst)
		if err != nil {
			t.Fatal(err)
		}
		if !res.Drained || !strings.HasPrefix(res.Holder, idleDrainHolderPrefix) || len(st.holders) != 1 {
			t.Fatalf("res=%+v holders=%d, want drained with persisted idle holder", res, len(st.holders))
		}
	})

	t.Run("legacy 404 fallback undrains if activity is busy after drain", func(t *testing.T) {
		st := newIdleDrainStore(inst, sqlc.Operation{})
		undrained := false
		c := newIdleDrainController(t, st, func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodPost && r.URL.Path == "/v1/drain-if-idle":
				http.NotFound(w, r)
			case r.Method == http.MethodGet && r.URL.Path == "/v1/status":
				_ = json.NewEncoder(w).Encode(runtimeagent.StatusResponse{Ready: true, RuntimeRunning: true, Undrain: true})
			case r.Method == http.MethodPost && r.URL.Path == "/v1/drain":
				_ = json.NewEncoder(w).Encode(runtimeagent.DrainResult{Settled: true, RuntimeRunning: true})
			case r.Method == http.MethodGet && r.URL.Path == "/v1/activity":
				_ = json.NewEncoder(w).Encode(runtimeagent.Activity{Known: true, BackgroundTasks: 1})
			case r.Method == http.MethodDelete && r.URL.Path == "/v1/drain":
				undrained = true
				w.WriteHeader(http.StatusNoContent)
			default:
				http.Error(w, "unexpected "+r.Method+" "+r.URL.Path, http.StatusNotFound)
			}
		})
		res, err := c.AcquireIdleDrain(context.Background(), inst)
		if err != nil {
			t.Fatal(err)
		}
		if res.Drained || res.Reason != "background_task" || !undrained || len(st.holders) != 0 {
			t.Fatalf("res=%+v undrained=%v holders=%d", res, undrained, len(st.holders))
		}
	})

	t.Run("rollback_pending keeps durable release path and invokes undrain", func(t *testing.T) {
		st := newIdleDrainStore(inst, sqlc.Operation{})
		undrained := false
		c := newIdleDrainController(t, st, func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodPost && r.URL.Path == "/v1/drain-if-idle":
				_ = json.NewEncoder(w).Encode(runtimeagent.DrainIfIdleResult{
					Drained: false, Busy: true, RollbackPending: true, RuntimeRunning: true,
					Activity: runtimeagent.Activity{Known: true, ActiveRuns: 1},
				})
			case r.Method == http.MethodDelete && r.URL.Path == "/v1/drain":
				undrained = true
				w.WriteHeader(http.StatusNoContent)
			default:
				http.NotFound(w, r)
			}
		})
		res, err := c.AcquireIdleDrain(context.Background(), inst)
		if err != nil {
			t.Fatal(err)
		}
		if res.Drained || !undrained || len(st.holders) != 0 {
			t.Fatalf("rollback_pending must trigger releaseOrScheduleDrainHolder undrain: res=%+v undrained=%v holders=%d", res, undrained, len(st.holders))
		}
	})

	t.Run("legacy runtime without undrain refuses unguarded idle drain", func(t *testing.T) {
		st := newIdleDrainStore(inst, sqlc.Operation{})
		c := newIdleDrainController(t, st, func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodPost && r.URL.Path == "/v1/drain-if-idle":
				http.NotFound(w, r)
			case r.Method == http.MethodGet && r.URL.Path == "/v1/status":
				_ = json.NewEncoder(w).Encode(runtimeagent.StatusResponse{Ready: true, RuntimeRunning: true, Undrain: false})
			default:
				http.NotFound(w, r)
			}
		})
		res, err := c.AcquireIdleDrain(context.Background(), inst)
		if err != nil {
			t.Fatal(err)
		}
		if res.Drained || res.Reason != "undrain_unsupported" || len(st.holders) != 0 {
			t.Fatalf("legacy !Undrain must refuse idle drain: res=%+v holders=%d", res, len(st.holders))
		}
	})
}

func TestIdleHibernateDrainBeforeStopAbortsWhenBusyAndPersistsWakeWhenIdle(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	inst := sqlc.AgentInstance{
		ID: "ins_hib", TenantID: "tnt_1", State: string(domain.StateHibernating), DesiredState: "running",
		NodeID: pgtype.Text{String: "nod_1", Valid: true}, RuntimeRunOpID: pgtype.Text{String: "op_run1", Valid: true},
		LastActiveAt: pgtype.Timestamptz{Time: now.Add(-3 * time.Hour), Valid: true},
	}
	op := sqlc.Operation{
		ID: "op_hib", TenantID: "tnt_1", InstanceID: "ins_hib",
		Type: OpHibernate, ActorType: "system", Status: OpStatusRunning, Phase: phaseDrainBeforeStop,
	}

	t.Run("idle proceeds to stop and persists post-drain next_scheduled_run_at", func(t *testing.T) {
		st := newIdleDrainStore(inst, op)
		st.holders["idle:op_1"] = sqlc.CapabilityDrainHolder{
			Holder: "idle:op_1", TenantID: "tnt_1", InstanceID: "ins_hib", RunOpID: "op_run1", RestartOpID: op.ID,
		}
		nextWake := now.Add(2 * time.Hour)
		c := newIdleDrainController(t, st, func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/v1/drain":
				_ = json.NewEncoder(w).Encode(runtimeagent.DrainResult{Settled: true, RuntimeRunning: true})
			case "/v1/activity":
				_ = json.NewEncoder(w).Encode(runtimeagent.Activity{Known: true, NextScheduledRunAt: &nextWake})
			default:
				http.NotFound(w, r)
			}
		})
		if _, err := c.drainBeforeStop(context.Background(), op, inst); err != nil {
			t.Fatal(err)
		}
		if len(st.phases) != 1 || st.phases[0] != phaseStop {
			t.Fatalf("phases = %v, want [%s]", st.phases, phaseStop)
		}
		if !st.nextScheduledSet || !st.nextScheduledRun.Valid || !st.nextScheduledRun.Time.Equal(nextWake) {
			t.Fatalf("next_scheduled_run_at = %+v (set=%v), want %v", st.nextScheduledRun, st.nextScheduledSet, nextWake)
		}
	})

	t.Run("busy before stop aborts hibernate back to running and undrains", func(t *testing.T) {
		st := newIdleDrainStore(inst, op)
		st.holders["idle:op_2"] = sqlc.CapabilityDrainHolder{
			Holder: "idle:op_2", TenantID: "tnt_1", InstanceID: "ins_hib", RunOpID: "op_run1", RestartOpID: op.ID,
		}
		undrained := false
		c := newIdleDrainController(t, st, func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodPost && r.URL.Path == "/v1/drain":
				_ = json.NewEncoder(w).Encode(runtimeagent.DrainResult{Settled: true, RuntimeRunning: true})
			case r.Method == http.MethodGet && r.URL.Path == "/v1/activity":
				_ = json.NewEncoder(w).Encode(runtimeagent.Activity{Known: true, ActiveWorkflows: 1})
			case r.Method == http.MethodDelete && r.URL.Path == "/v1/drain":
				undrained = true
				w.WriteHeader(http.StatusNoContent)
			default:
				http.NotFound(w, r)
			}
		})
		if _, err := c.drainBeforeStop(context.Background(), op, inst); err != nil {
			t.Fatal(err)
		}
		if len(st.phases) != 0 {
			t.Fatalf("aborted hibernate must not advance to phaseStop, phases=%v", st.phases)
		}
		if st.inst.State != string(domain.StateRunning) {
			t.Fatalf("instance state = %q, want running", st.inst.State)
		}
		if st.finishedCode != ReasonIdleHibernateDeferred || !undrained || len(st.holders) != 0 {
			t.Fatalf("finishedCode=%q undrained=%v holders=%d", st.finishedCode, undrained, len(st.holders))
		}
	})

	t.Run("recent last_work_ended_at after last_active_at aborts hibernate and touches activity", func(t *testing.T) {
		st := newIdleDrainStore(inst, op)
		st.holders["idle:op_3"] = sqlc.CapabilityDrainHolder{
			Holder: "idle:op_3", TenantID: "tnt_1", InstanceID: "ins_hib", RunOpID: "op_run1", RestartOpID: op.ID,
		}
		ended := now.Add(-5 * time.Minute)
		undrained := false
		c := newIdleDrainController(t, st, func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodPost && r.URL.Path == "/v1/drain":
				_ = json.NewEncoder(w).Encode(runtimeagent.DrainResult{Settled: true, RuntimeRunning: true})
			case r.Method == http.MethodGet && r.URL.Path == "/v1/activity":
				_ = json.NewEncoder(w).Encode(runtimeagent.Activity{Known: true, LastWorkEndedAt: &ended})
			case r.Method == http.MethodDelete && r.URL.Path == "/v1/drain":
				undrained = true
				w.WriteHeader(http.StatusNoContent)
			default:
				http.NotFound(w, r)
			}
		})
		if _, err := c.drainBeforeStop(context.Background(), op, inst); err != nil {
			t.Fatal(err)
		}
		if st.inst.State != string(domain.StateRunning) || st.finishedCode != ReasonIdleHibernateDeferred || !undrained {
			t.Fatalf("state=%q code=%q undrained=%v", st.inst.State, st.finishedCode, undrained)
		}
		if len(st.touchedAt) != 1 || !st.touchedAt[0].Equal(ended) {
			t.Fatalf("touchedAt = %v, want [%v]", st.touchedAt, ended)
		}
	})

	t.Run("activity arriving after hibernate op creation aborts without touching activity", func(t *testing.T) {
		recentOp := op
		recentOp.CreatedAt = pgtype.Timestamptz{Time: now.Add(-10 * time.Second), Valid: true}
		recentInst := inst
		recentInst.LastActiveAt = pgtype.Timestamptz{Time: now.Add(-2 * time.Second), Valid: true}
		st := newIdleDrainStore(recentInst, recentOp)
		st.holders["idle:op_4"] = sqlc.CapabilityDrainHolder{
			Holder: "idle:op_4", TenantID: "tnt_1", InstanceID: "ins_hib", RunOpID: "op_run1", RestartOpID: recentOp.ID,
		}
		undrained := false
		c := newIdleDrainController(t, st, func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodPost && r.URL.Path == "/v1/drain":
				_ = json.NewEncoder(w).Encode(runtimeagent.DrainResult{Settled: true, RuntimeRunning: true})
			case r.Method == http.MethodGet && r.URL.Path == "/v1/activity":
				_ = json.NewEncoder(w).Encode(runtimeagent.Activity{Known: true})
			case r.Method == http.MethodDelete && r.URL.Path == "/v1/drain":
				undrained = true
				w.WriteHeader(http.StatusNoContent)
			default:
				http.NotFound(w, r)
			}
		})
		if _, err := c.drainBeforeStop(context.Background(), recentOp, recentInst); err != nil {
			t.Fatal(err)
		}
		if len(st.phases) != 0 {
			t.Fatalf("aborted hibernate must not advance to phaseStop, phases=%v", st.phases)
		}
		if st.inst.State != string(domain.StateRunning) || st.finishedCode != ReasonIdleHibernateDeferred || !undrained {
			t.Fatalf("state=%q code=%q undrained=%v", st.inst.State, st.finishedCode, undrained)
		}
		if len(st.touchedAt) != 0 {
			t.Fatalf("touchedAt = %v, want empty", st.touchedAt)
		}
	})

	t.Run("recent last_work_ended_at still aborts hibernate when last_active_at is already newer", func(t *testing.T) {
		endedAt := now.Add(-30 * time.Minute)
		recentInst := inst
		recentInst.LastActiveAt = pgtype.Timestamptz{Time: endedAt.Add(time.Minute), Valid: true}
		st := newIdleDrainStore(recentInst, op)
		st.holders["idle:op_5"] = sqlc.CapabilityDrainHolder{
			Holder: "idle:op_5", TenantID: "tnt_1", InstanceID: "ins_hib", RunOpID: "op_run1", RestartOpID: op.ID,
		}
		undrained := false
		c := newIdleDrainController(t, st, func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodPost && r.URL.Path == "/v1/drain":
				_ = json.NewEncoder(w).Encode(runtimeagent.DrainResult{Settled: true, RuntimeRunning: true})
			case r.Method == http.MethodGet && r.URL.Path == "/v1/activity":
				_ = json.NewEncoder(w).Encode(runtimeagent.Activity{Known: true, LastWorkEndedAt: &endedAt})
			case r.Method == http.MethodDelete && r.URL.Path == "/v1/drain":
				undrained = true
				w.WriteHeader(http.StatusNoContent)
			default:
				http.NotFound(w, r)
			}
		})
		if _, err := c.drainBeforeStop(context.Background(), op, recentInst); err != nil {
			t.Fatal(err)
		}
		if len(st.phases) != 0 {
			t.Fatalf("aborted hibernate must not advance to phaseStop, phases=%v", st.phases)
		}
		if st.inst.State != string(domain.StateRunning) || st.finishedCode != ReasonIdleHibernateDeferred || !undrained {
			t.Fatalf("state=%q code=%q undrained=%v", st.inst.State, st.finishedCode, undrained)
		}
		if len(st.touchedAt) != 0 {
			t.Fatalf("touchedAt = %v, want empty", st.touchedAt)
		}
	})

	t.Run("policy switched to never hibernate aborts before stop", func(t *testing.T) {
		st := newIdleDrainStore(inst, op)
		st.holders["idle:op_4"] = sqlc.CapabilityDrainHolder{
			Holder: "idle:op_4", TenantID: "tnt_1", InstanceID: "ins_hib", RunOpID: "op_run1", RestartOpID: op.ID,
		}
		undrained := false
		c := newIdleDrainController(t, st, func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodPost && r.URL.Path == "/v1/drain":
				_ = json.NewEncoder(w).Encode(runtimeagent.DrainResult{Settled: true, RuntimeRunning: true})
			case r.Method == http.MethodGet && r.URL.Path == "/v1/activity":
				_ = json.NewEncoder(w).Encode(runtimeagent.Activity{Known: true})
			case r.Method == http.MethodDelete && r.URL.Path == "/v1/drain":
				undrained = true
				w.WriteHeader(http.StatusNoContent)
			default:
				http.NotFound(w, r)
			}
		})
		c.SetLifecyclePolicySource(func(context.Context, sqlc.AgentInstance) (domain.Lifecycle, error) {
			p := domain.PlatformLifecycleDefaults()
			p.IdleTimeoutMinutes = domain.NeverHibernate
			return p, nil
		})
		if _, err := c.drainBeforeStop(context.Background(), op, inst); err != nil {
			t.Fatal(err)
		}
		if len(st.phases) != 0 || st.inst.State != string(domain.StateRunning) || st.finishedCode != ReasonIdleHibernateDeferred || !undrained {
			t.Fatalf("never-hibernate policy change must abort: phases=%v state=%q code=%q undrained=%v", st.phases, st.inst.State, st.finishedCode, undrained)
		}
	})
}

type noopSnapshotStorage struct{ SnapshotStorage }

func TestIdleRestartVerifyAndDeferBeforeStop(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	inst := sqlc.AgentInstance{
		ID: "ins_rst", TenantID: "tnt_1", State: string(domain.StateRestarting), DesiredState: "running",
		NodeID: pgtype.Text{String: "nod_1", Valid: true}, RuntimeRunOpID: pgtype.Text{String: "op_run1", Valid: true},
	}
	op := sqlc.Operation{
		ID: "op_rst", TenantID: "tnt_1", InstanceID: "ins_rst",
		Type: OpRestart, ActorType: "system", Status: OpStatusRunning, Phase: phaseDrainBeforeStop,
	}

	t.Run("model idle restart busy aborts to running and clears model_platform_restarted_at", func(t *testing.T) {
		st := newIdleDrainStore(inst, op)
		st.holders[idleRestartModelPrefix+"1"] = sqlc.CapabilityDrainHolder{
			Holder: idleRestartModelPrefix + "1", TenantID: "tnt_1", InstanceID: "ins_rst", RunOpID: "op_run1", RestartOpID: op.ID,
		}
		undrained := false
		c := newIdleDrainController(t, st, func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodPost && r.URL.Path == "/v1/drain":
				_ = json.NewEncoder(w).Encode(runtimeagent.DrainResult{Settled: true, RuntimeRunning: true})
			case r.Method == http.MethodGet && r.URL.Path == "/v1/activity":
				_ = json.NewEncoder(w).Encode(runtimeagent.Activity{Known: true, ActiveRuns: 1})
			case r.Method == http.MethodDelete && r.URL.Path == "/v1/drain":
				undrained = true
				w.WriteHeader(http.StatusNoContent)
			default:
				http.NotFound(w, r)
			}
		})
		if _, err := c.drainBeforeStop(context.Background(), op, inst); err != nil {
			t.Fatal(err)
		}
		if len(st.phases) != 0 || st.inst.State != string(domain.StateRunning) || st.finishedCode != ReasonIdleRestartDeferred || !st.modelRestartCleared || !undrained {
			t.Fatalf("phases=%v state=%q code=%q cleared=%v undrained=%v", st.phases, st.inst.State, st.finishedCode, st.modelRestartCleared, undrained)
		}
	})

	t.Run("session idle restart defers when scheduled task is imminent", func(t *testing.T) {
		st := newIdleDrainStore(inst, op)
		st.holders[idleRestartSessionPrefix+"1"] = sqlc.CapabilityDrainHolder{
			Holder: idleRestartSessionPrefix + "1", TenantID: "tnt_1", InstanceID: "ins_rst", RunOpID: "op_run1", RestartOpID: op.ID,
		}
		soon := now.Add(5 * time.Minute)
		undrained := false
		c := newIdleDrainController(t, st, func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodPost && r.URL.Path == "/v1/drain":
				_ = json.NewEncoder(w).Encode(runtimeagent.DrainResult{Settled: true, RuntimeRunning: true})
			case r.Method == http.MethodGet && r.URL.Path == "/v1/activity":
				_ = json.NewEncoder(w).Encode(runtimeagent.Activity{Known: true, NextScheduledRunAt: &soon})
			case r.Method == http.MethodDelete && r.URL.Path == "/v1/drain":
				undrained = true
				w.WriteHeader(http.StatusNoContent)
			default:
				http.NotFound(w, r)
			}
		})
		if _, err := c.drainBeforeStop(context.Background(), op, inst); err != nil {
			t.Fatal(err)
		}
		if len(st.phases) != 0 || st.inst.State != string(domain.StateRunning) || st.finishedCode != ReasonIdleRestartDeferred || st.modelRestartCleared || !undrained {
			t.Fatalf("phases=%v state=%q code=%q cleared=%v undrained=%v", st.phases, st.inst.State, st.finishedCode, st.modelRestartCleared, undrained)
		}
	})
}

func TestSendWithHolderGuardAbortsWithoutDispatchWhenHolderConcurrentlyDeferred(t *testing.T) {
	inst := sqlc.AgentInstance{
		ID: "ins_race", TenantID: "tnt_1", State: string(domain.StateHibernating), DesiredState: "running",
		NodeID: pgtype.Text{String: "nod_1", Valid: true},
	}
	op := sqlc.Operation{
		ID: "op_race", TenantID: "tnt_1", InstanceID: "ins_race",
		Type: OpHibernate, ActorType: "system", Status: OpStatusRunning, Phase: phaseStop,
	}
	st := newIdleDrainStore(inst, op)
	c := newIdleDrainController(t, st, nil)
	dispatched := false
	n, err := c.sendWithHolderGuard(context.Background(), op, inst, phaseStop, phaseAwaitStop, true, func(context.Context, Provider, string, uint64) error {
		dispatched = true
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if dispatched || st.beginCommandCalls != 0 || !n.done {
		t.Fatalf("concurrently deferred op must not dispatch stop: dispatched=%v beginCalls=%d next=%+v", dispatched, st.beginCommandCalls, n)
	}
}

func TestStartSnapshotUploadReverifiesIdleAndAbortsBeforeStartSnapshot(t *testing.T) {
	inst := sqlc.AgentInstance{
		ID: "ins_snap2", TenantID: "tnt_1", State: string(domain.StateSnapshotting), DesiredState: "running",
		NodeID: pgtype.Text{String: "nod_1", Valid: true}, RuntimeRunOpID: pgtype.Text{String: "op_run1", Valid: true},
	}
	op := sqlc.Operation{
		ID: "op_snap2", TenantID: "tnt_1", InstanceID: "ins_snap2",
		Type: OpSnapshot, ActorType: "system", Status: OpStatusRunning, Phase: phaseSnapshotUpload,
		ResumeState: string(domain.StateRunning),
		SnapshotID:  pgtype.Text{String: "snp_2", Valid: true},
	}
	st := newIdleDrainStore(inst, op)
	st.snap = sqlc.Snapshot{ID: "snp_2", TenantID: "tnt_1", InstanceID: "ins_snap2", Status: "pending"}
	st.holders["idle:snap_2"] = sqlc.CapabilityDrainHolder{
		Holder: "idle:snap_2", TenantID: "tnt_1", InstanceID: "ins_snap2", RunOpID: "op_run1", RestartOpID: op.ID,
	}
	startSnapshotCalled := false
	undrained := false
	c := newIdleDrainController(t, st, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/drain":
			_ = json.NewEncoder(w).Encode(runtimeagent.DrainResult{Settled: true, RuntimeRunning: true})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/activity":
			_ = json.NewEncoder(w).Encode(runtimeagent.Activity{Known: true, TerminalProcesses: 1})
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/drain":
			undrained = true
			w.WriteHeader(http.StatusNoContent)
		case r.URL.Path == "/v1/snapshot":
			startSnapshotCalled = true
			w.WriteHeader(http.StatusAccepted)
		default:
			http.NotFound(w, r)
		}
	})
	c.SetSnapshotStorage(noopSnapshotStorage{})
	if _, err := c.startSnapshotUpload(context.Background(), op, inst); err != nil {
		t.Fatal(err)
	}
	if startSnapshotCalled || st.inst.State != string(domain.StateRunning) || st.finishedCode != ReasonIdleSnapshotDeferred || !undrained {
		t.Fatalf("startSnapshotCalled=%v state=%q code=%q undrained=%v", startSnapshotCalled, st.inst.State, st.finishedCode, undrained)
	}

	t.Run("uploading snapshot with stale previous job id still re-verifies idle and aborts when busy", func(t *testing.T) {
		stPrev := newIdleDrainStore(inst, op)
		stPrev.snap = sqlc.Snapshot{ID: "snp_2", TenantID: "tnt_1", InstanceID: "ins_snap2", Status: "uploading"}
		stPrev.holders["idle:snap_prev"] = sqlc.CapabilityDrainHolder{
			Holder: "idle:snap_prev", TenantID: "tnt_1", InstanceID: "ins_snap2", RunOpID: "op_run1", RestartOpID: op.ID,
		}
		prevStartCalled := false
		prevUndrained := false
		cPrev := newIdleDrainController(t, stPrev, func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/v1/snapshot":
				_ = json.NewEncoder(w).Encode(runtimeagent.JobStatus{SnapshotID: "snp_older", State: runtimeagent.JobSucceeded})
			case r.Method == http.MethodPost && r.URL.Path == "/v1/drain":
				_ = json.NewEncoder(w).Encode(runtimeagent.DrainResult{Settled: true, RuntimeRunning: true})
			case r.Method == http.MethodGet && r.URL.Path == "/v1/activity":
				_ = json.NewEncoder(w).Encode(runtimeagent.Activity{Known: true, ActiveRuns: 1})
			case r.Method == http.MethodDelete && r.URL.Path == "/v1/drain":
				prevUndrained = true
				w.WriteHeader(http.StatusNoContent)
			case r.Method == http.MethodPost && r.URL.Path == "/v1/snapshot":
				prevStartCalled = true
				w.WriteHeader(http.StatusAccepted)
			default:
				http.NotFound(w, r)
			}
		})
		cPrev.SetSnapshotStorage(noopSnapshotStorage{})
		if _, err := cPrev.startSnapshotUpload(context.Background(), op, inst); err != nil {
			t.Fatal(err)
		}
		if prevStartCalled || stPrev.inst.State != string(domain.StateRunning) || stPrev.finishedCode != ReasonIdleSnapshotDeferred || !prevUndrained {
			t.Fatalf("stale previous job status must not bypass idle verify: start=%v state=%q code=%q undrained=%v",
				prevStartCalled, stPrev.inst.State, stPrev.finishedCode, prevUndrained)
		}
	})

	t.Run("commitIdleSnapshotDispatch serializes StartSnapshot vs concurrent deferIdleSnapshot", func(t *testing.T) {
		stRace := newIdleDrainStore(inst, op)
		stRace.snap = sqlc.Snapshot{ID: "snp_2", TenantID: "tnt_1", InstanceID: "ins_snap2", Status: "uploading"}
		stRace.holders["idle:snap_race"] = sqlc.CapabilityDrainHolder{
			Holder: "idle:snap_race", TenantID: "tnt_1", InstanceID: "ins_snap2", RunOpID: "op_run1", RestartOpID: op.ID,
		}
		cRace := newIdleDrainController(t, stRace, nil)
		aborted, err := cRace.commitIdleSnapshotDispatch(context.Background(), op, inst, "snp_2")
		if err != nil || aborted || stRace.op.Phase != phaseAwaitSnapshot {
			t.Fatalf("commitIdleSnapshotDispatch: aborted=%v phase=%q err=%v", aborted, stRace.op.Phase, err)
		}
		outcome, _, err := cRace.deferIdleSnapshot(context.Background(), op, inst, stRace.holders["idle:snap_race"], false, phaseSnapshotUpload, "busy")
		if err != nil || outcome != autoRestartVerifyRetry || len(stRace.deletedSnapshots) != 0 || stRace.inst.State != string(domain.StateSnapshotting) {
			t.Fatalf("racing defer after dispatch commit must retry without deleting snapshot: outcome=%v deleted=%v state=%q err=%v",
				outcome, stRace.deletedSnapshots, stRace.inst.State, err)
		}
	})
}

func TestIdleSnapshotDrainBeforeCaptureAbortsWhenBusy(t *testing.T) {
	inst := sqlc.AgentInstance{
		ID: "ins_snap", TenantID: "tnt_1", State: string(domain.StateSnapshotting), DesiredState: "running",
		NodeID: pgtype.Text{String: "nod_1", Valid: true}, RuntimeRunOpID: pgtype.Text{String: "op_run1", Valid: true},
	}
	op := sqlc.Operation{
		ID: "op_snap", TenantID: "tnt_1", InstanceID: "ins_snap",
		Type: OpSnapshot, ActorType: "system", Status: OpStatusRunning, Phase: phaseDrainBeforeSnapshot,
		SnapshotID: pgtype.Text{String: "snp_1", Valid: true},
	}
	st := newIdleDrainStore(inst, op)
	st.holders["idle:snap_1"] = sqlc.CapabilityDrainHolder{
		Holder: "idle:snap_1", TenantID: "tnt_1", InstanceID: "ins_snap", RunOpID: "op_run1", RestartOpID: op.ID,
	}
	undrained := false
	c := newIdleDrainController(t, st, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/drain":
			_ = json.NewEncoder(w).Encode(runtimeagent.DrainResult{Settled: true, RuntimeRunning: true})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/activity":
			_ = json.NewEncoder(w).Encode(runtimeagent.Activity{Known: true, ActiveRuns: 1})
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/drain":
			undrained = true
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	})
	if _, err := c.drainBeforeSnapshot(context.Background(), op, inst); err != nil {
		t.Fatal(err)
	}
	if len(st.phases) != 0 || st.inst.State != string(domain.StateRunning) || st.finishedCode != ReasonIdleSnapshotDeferred || !undrained {
		t.Fatalf("phases=%v state=%q code=%q undrained=%v", st.phases, st.inst.State, st.finishedCode, undrained)
	}
	if len(st.deletedSnapshots) != 1 || st.deletedSnapshots[0] != "snp_1" {
		t.Fatalf("deletedSnapshots = %v, want [snp_1]", st.deletedSnapshots)
	}
}

func TestStoppedOpHibernateUpdatesDesiredState(t *testing.T) {
	t.Run("idle auto-hibernate sets desired_state to hibernated on completion", func(t *testing.T) {
		inst := sqlc.AgentInstance{
			ID: "ins_idle_done", TenantID: "tnt_1", ProjectID: "prj_1",
			State: string(domain.StateHibernating), DesiredState: "running",
		}
		op := sqlc.Operation{
			ID: "op_idle_done", TenantID: "tnt_1", InstanceID: "ins_idle_done",
			Type: OpHibernate, ActorType: "system", Status: OpStatusRunning, Phase: phaseAwaitStop,
		}
		st := newIdleDrainStore(inst, op)
		c := newIdleDrainController(t, st, nil)

		n, err := c.stopped(context.Background(), op, inst)
		if err != nil {
			t.Fatalf("stopped() err = %v", err)
		}
		if !n.done || st.finishedStatus != OpStatusSucceeded {
			t.Fatalf("next=%+v finishedStatus=%q", n, st.finishedStatus)
		}
		if st.inst.State != string(domain.StateHibernated) || st.inst.DesiredState != string(domain.StateHibernated) {
			t.Fatalf("state=%q desired_state=%q, want hibernated/hibernated", st.inst.State, st.inst.DesiredState)
		}
		if len(st.desiredStateUpdates) != 1 || st.desiredStateUpdates[0] != string(domain.StateHibernated) {
			t.Fatalf("desiredStateUpdates = %v, want [hibernated]", st.desiredStateUpdates)
		}
	})

	t.Run("manual hibernate already hibernated skips redundant desired_state update", func(t *testing.T) {
		inst := sqlc.AgentInstance{
			ID: "ins_man_done", TenantID: "tnt_1", ProjectID: "prj_1",
			State: string(domain.StateHibernating), DesiredState: string(domain.StateHibernated),
		}
		op := sqlc.Operation{
			ID: "op_man_done", TenantID: "tnt_1", InstanceID: "ins_man_done",
			Type: OpHibernate, ActorType: "user", Status: OpStatusRunning, Phase: phaseAwaitStop,
		}
		st := newIdleDrainStore(inst, op)
		c := newIdleDrainController(t, st, nil)

		if _, err := c.stopped(context.Background(), op, inst); err != nil {
			t.Fatalf("stopped() err = %v", err)
		}
		if st.inst.State != string(domain.StateHibernated) || st.inst.DesiredState != string(domain.StateHibernated) {
			t.Fatalf("state=%q desired_state=%q, want hibernated/hibernated", st.inst.State, st.inst.DesiredState)
		}
		if len(st.desiredStateUpdates) != 0 {
			t.Fatalf("desiredStateUpdates = %v, want none", st.desiredStateUpdates)
		}
	})

	t.Run("concurrent stop during hibernate preserves stopped desired_state and transitions to stopped", func(t *testing.T) {
		inst := sqlc.AgentInstance{
			ID: "ins_stop_race", TenantID: "tnt_1", ProjectID: "prj_1",
			State: string(domain.StateHibernating), DesiredState: "stopped",
		}
		op := sqlc.Operation{
			ID: "op_stop_race", TenantID: "tnt_1", InstanceID: "ins_stop_race",
			Type: OpHibernate, ActorType: "system", Status: OpStatusRunning, Phase: phaseAwaitStop,
		}
		st := newIdleDrainStore(inst, op)
		c := newIdleDrainController(t, st, nil)

		if _, err := c.stopped(context.Background(), op, inst); err != nil {
			t.Fatalf("stopped() err = %v", err)
		}
		if st.inst.DesiredState != "stopped" || st.inst.State != string(domain.StateStopped) {
			t.Fatalf("state=%q desired_state=%q, want stopped/stopped", st.inst.State, st.inst.DesiredState)
		}
		if len(st.desiredStateUpdates) != 0 {
			t.Fatalf("desiredStateUpdates = %v, want none", st.desiredStateUpdates)
		}
	})
}

func TestIdleDeferGuardsStaleAttemptEmptyPhaseAndMissingHolder(t *testing.T) {
	cases := []struct {
		name      string
		opType    string
		state     domain.InstanceState
		phase     string
		holder    string
		callDefer func(c *Controller, op sqlc.Operation, inst sqlc.AgentInstance, h sqlc.CapabilityDrainHolder) (autoRestartVerifyOutcome, next, error)
	}{
		{
			name:   "hibernate",
			opType: OpHibernate,
			state:  domain.StateHibernating,
			phase:  phaseStop,
			holder: "idle:hib_guard",
			callDefer: func(c *Controller, op sqlc.Operation, inst sqlc.AgentInstance, h sqlc.CapabilityDrainHolder) (autoRestartVerifyOutcome, next, error) {
				return c.deferIdleHibernate(context.Background(), op, inst, h, false, phaseStop, time.Time{}, "busy")
			},
		},
		{
			name:   "restart",
			opType: OpRestart,
			state:  domain.StateRestarting,
			phase:  phaseStop,
			holder: idleRestartModelPrefix + "guard",
			callDefer: func(c *Controller, op sqlc.Operation, inst sqlc.AgentInstance, h sqlc.CapabilityDrainHolder) (autoRestartVerifyOutcome, next, error) {
				return c.deferIdleRestart(context.Background(), op, inst, h, false, phaseStop, "busy")
			},
		},
		{
			name:   "snapshot",
			opType: OpSnapshot,
			state:  domain.StateSnapshotting,
			phase:  phaseSnapshotUpload,
			holder: "idle:snap_guard",
			callDefer: func(c *Controller, op sqlc.Operation, inst sqlc.AgentInstance, h sqlc.CapabilityDrainHolder) (autoRestartVerifyOutcome, next, error) {
				return c.deferIdleSnapshot(context.Background(), op, inst, h, false, phaseSnapshotUpload, "busy")
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name+"/stale_attempts", func(t *testing.T) {
			inst := sqlc.AgentInstance{ID: "ins_guard", TenantID: "tnt_1", State: string(tc.state), DesiredState: "running"}
			staleOp := sqlc.Operation{
				ID: "op_guard", TenantID: "tnt_1", InstanceID: inst.ID,
				Type: tc.opType, ActorType: "system", Status: OpStatusRunning, Phase: tc.phase, Attempts: 0,
				SnapshotID: pgtype.Text{String: "snp_guard", Valid: tc.opType == OpSnapshot},
			}
			curOp := staleOp
			curOp.Attempts = 1
			st := newIdleDrainStore(inst, curOp)
			holder := sqlc.CapabilityDrainHolder{
				Holder: tc.holder, TenantID: "tnt_1", InstanceID: inst.ID, RunOpID: "op_run1", RestartOpID: curOp.ID,
			}
			st.holders[holder.Holder] = holder
			c := newIdleDrainController(t, st, nil)

			outcome, _, err := tc.callDefer(c, staleOp, inst, holder)
			if err != nil {
				t.Fatalf("defer err = %v", err)
			}
			if outcome != autoRestartVerifyRetry {
				t.Fatalf("outcome = %v, want retry", outcome)
			}
			if st.finishedStatus != "" || st.inst.State != string(tc.state) || st.holders[holder.Holder].ReleaseRequestedAt.Valid || len(st.deletedSnapshots) != 0 {
				t.Fatalf("stale defer mutated state: finished=%q state=%q releaseReq=%v deletedSnaps=%v",
					st.finishedStatus, st.inst.State, st.holders[holder.Holder].ReleaseRequestedAt, st.deletedSnapshots)
			}
		})

		t.Run(tc.name+"/empty_current_phase", func(t *testing.T) {
			inst := sqlc.AgentInstance{ID: "ins_guard", TenantID: "tnt_1", State: string(tc.state), DesiredState: "running"}
			op := sqlc.Operation{
				ID: "op_guard", TenantID: "tnt_1", InstanceID: inst.ID,
				Type: tc.opType, ActorType: "system", Status: OpStatusRunning, Phase: tc.phase, Attempts: 1,
				SnapshotID: pgtype.Text{String: "snp_guard", Valid: tc.opType == OpSnapshot},
			}
			curOp := op
			curOp.Phase = ""
			st := newIdleDrainStore(inst, curOp)
			holder := sqlc.CapabilityDrainHolder{
				Holder: tc.holder, TenantID: "tnt_1", InstanceID: inst.ID, RunOpID: "op_run1", RestartOpID: curOp.ID,
			}
			st.holders[holder.Holder] = holder
			c := newIdleDrainController(t, st, nil)

			outcome, _, err := tc.callDefer(c, op, inst, holder)
			if err != nil {
				t.Fatalf("defer err = %v", err)
			}
			if outcome != autoRestartVerifyRetry {
				t.Fatalf("outcome = %v, want retry when curOp.Phase is empty", outcome)
			}
			if st.finishedStatus != "" || st.inst.State != string(tc.state) || len(st.deletedSnapshots) != 0 {
				t.Fatalf("empty-phase defer mutated state: finished=%q state=%q deletedSnaps=%v",
					st.finishedStatus, st.inst.State, st.deletedSnapshots)
			}
		})

		t.Run(tc.name+"/missing_holder", func(t *testing.T) {
			inst := sqlc.AgentInstance{ID: "ins_guard", TenantID: "tnt_1", State: string(tc.state), DesiredState: "running"}
			op := sqlc.Operation{
				ID: "op_guard", TenantID: "tnt_1", InstanceID: inst.ID,
				Type: tc.opType, ActorType: "system", Status: OpStatusRunning, Phase: tc.phase, Attempts: 1,
				SnapshotID: pgtype.Text{String: "snp_guard", Valid: tc.opType == OpSnapshot},
			}
			st := newIdleDrainStore(inst, op)
			holder := sqlc.CapabilityDrainHolder{
				Holder: tc.holder, TenantID: "tnt_1", InstanceID: inst.ID, RunOpID: "op_run1", RestartOpID: op.ID,
			}
			c := newIdleDrainController(t, st, nil)

			outcome, _, err := tc.callDefer(c, op, inst, holder)
			if err != nil {
				t.Fatalf("defer err = %v", err)
			}
			if outcome != autoRestartVerifyRetry {
				t.Fatalf("outcome = %v, want retry when drain holder is missing", outcome)
			}
			if st.finishedStatus != "" || st.inst.State != string(tc.state) || len(st.deletedSnapshots) != 0 {
				t.Fatalf("missing-holder defer mutated state: finished=%q state=%q deletedSnaps=%v",
					st.finishedStatus, st.inst.State, st.deletedSnapshots)
			}
		})
	}
}

func TestManualHibernatePersistsLastWorkEndedAtIntoLastActiveAt(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	ended := now.Add(-15 * time.Minute)
	nextWake := now.Add(3 * time.Hour)
	inst := sqlc.AgentInstance{
		ID: "ins_manual_hib", TenantID: "tnt_1",
		State: string(domain.StateHibernating), DesiredState: "hibernated", ActualState: "running",
	}
	op := sqlc.Operation{
		ID: "op_manual_hib", TenantID: "tnt_1", InstanceID: inst.ID,
		Type: OpHibernate, ActorType: "user", Status: OpStatusRunning, Phase: phaseDrainBeforeStop,
	}
	st := newIdleDrainStore(inst, op)
	c := newIdleDrainController(t, st, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/drain":
			_ = json.NewEncoder(w).Encode(runtimeagent.DrainResult{Settled: true, RuntimeRunning: true})
		case "/v1/activity":
			_ = json.NewEncoder(w).Encode(runtimeagent.Activity{
				Known:              true,
				NextScheduledRunAt: &nextWake,
				LastWorkEndedAt:    &ended,
			})
		default:
			http.NotFound(w, r)
		}
	})
	if _, err := c.drainBeforeStop(context.Background(), op, inst); err != nil {
		t.Fatal(err)
	}
	if !st.nextScheduledSet || !st.nextScheduledRun.Valid || !st.nextScheduledRun.Time.Equal(nextWake) {
		t.Fatalf("next_scheduled_run_at = %+v (set=%v), want %v", st.nextScheduledRun, st.nextScheduledSet, nextWake)
	}
	if len(st.touchedAt) != 1 || !st.touchedAt[0].Equal(ended) {
		t.Fatalf("touchedAt = %v, want [%v]", st.touchedAt, ended)
	}
}
