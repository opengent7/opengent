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
	"reflect"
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
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type sessionRevokeTestStore struct {
	phaseStore
	mu                sync.Mutex
	op                sqlc.Operation
	lockInst          sqlc.AgentInstance
	clearVersions     []int64
	clearAffected     []int64
	updatedStates     []string
	enterRunningCalls int
	finishedStatus    string
	finishedCode      string
}

func (s *sessionRevokeTestStore) WithScope(_ context.Context, scope store.Scope, fn func(*sqlc.Queries) error) error {
	if scope.TenantID == "" || scope.Platform {
		return errors.New("unexpected scope")
	}
	return fn(sqlc.New(s))
}

func (s *sessionRevokeTestStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	return fn(sqlc.New(s), &sessionRevokeFakeTx{store: s})
}

type sessionRevokeFakeTx struct {
	pgx.Tx
	store *sessionRevokeTestStore
}

func (*sessionRevokeFakeTx) Conn() *pgx.Conn { return nil }

func (t *sessionRevokeFakeTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return t.store.Exec(ctx, sql, args...)
}

func (t *sessionRevokeFakeTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return t.store.Query(ctx, sql, args...)
}

func (t *sessionRevokeFakeTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return t.store.QueryRow(ctx, sql, args...)
}

func (s *sessionRevokeTestStore) Exec(_ context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case strings.Contains(query, "ClearInstanceSessionRevokePending") && len(args) >= 3:
		v, _ := args[2].(int64)
		s.clearVersions = append(s.clearVersions, v)
		var rows int64
		if s.lockInst.SessionRevokeVersion == v {
			s.lockInst.SessionRevokeVersion = 0
			rows = 1
		}
		s.clearAffected = append(s.clearAffected, rows)
		return pgconn.NewCommandTag(fmt.Sprintf("UPDATE %d", rows)), nil
	case strings.Contains(query, "ClearInstanceModelRestartRequired"),
		strings.Contains(query, "ClearInstanceCapabilityRestartRequired"),
		strings.Contains(query, "ClearInstancePolicyRestartRequired"),
		strings.Contains(query, "DeleteCapabilityDrainHoldersByRestartOp"),
		strings.Contains(query, "ClearInstanceRebuildWarning"),
		strings.Contains(query, "NotifyModelGatewayCache"),
		strings.Contains(query, "SetInstanceDesiredState"),
		strings.Contains(query, "PGNotifyMany"):
		return pgconn.NewCommandTag("UPDATE 1"), nil
	}
	return s.phaseStore.Exec(context.Background(), query, args...)
}

func (s *sessionRevokeTestStore) Query(_ context.Context, query string, _ ...any) (pgx.Rows, error) {
	if strings.Contains(query, "river_job") {
		now := time.Now().UTC()
		return &capFanoutFakeRows{rows: [][]any{{
			int64(1), []byte(`{}`), int16(0), nil, nil, now, nil, nil,
			"instance_environment_probe", int16(8), []byte(`{}`), int16(1), "default", "available", now, nil, nil, nil, false,
		}}}, nil
	}
	return nil, fmt.Errorf("unexpected query: %s", query)
}

func (s *sessionRevokeTestStore) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case strings.Contains(query, "GetInstanceRecovery"):
		return reliabilityRow{err: pgx.ErrNoRows}
	case strings.Contains(query, "GetInstanceNode"):
		return reliabilityRow{err: pgx.ErrNoRows}
	case strings.Contains(query, "GetOperation"), strings.Contains(query, "LockOperation"):
		return &revokeStructScanRow[sqlc.Operation]{val: s.op}
	case strings.Contains(query, "AllocateInstanceT3MigrationConfigSeq"):
		s.lockInst.T3MigrationConfigSeq++
		return &revokeStructScanRow[sqlc.AgentInstance]{val: s.lockInst}
	case strings.Contains(query, "GetInstance"), strings.Contains(query, "LockInstance"):
		if s.lockInst.ID == "" {
			return reliabilityRow{err: pgx.ErrNoRows}
		}
		return &revokeStructScanRow[sqlc.AgentInstance]{val: s.lockInst}
	case strings.Contains(query, "SetOperationPhase") && len(args) >= 2:
		phase, _ := args[0].(string)
		pa, _ := args[1].(int32)
		s.phases = append(s.phases, phase)
		s.phaseAttempts = pa
		s.op.Phase = phase
		s.op.PhaseAttempts = pa
		s.op.PhaseStartedAt = pgtype.Timestamptz{Time: timeNow(), Valid: true}
		return reliabilityRow{}
	case strings.Contains(query, "UpdateInstanceState") && len(args) >= 3:
		state, _ := args[0].(string)
		s.updatedStates = append(s.updatedStates, state)
		s.lockInst.State = state
		return &revokeStructScanRow[sqlc.AgentInstance]{val: s.lockInst}
	case strings.Contains(query, "EnterInstanceRunning"):
		s.enterRunningCalls++
		s.updatedStates = append(s.updatedStates, string(domain.StateRunning))
		s.lockInst.State = string(domain.StateRunning)
		return &revokeStructScanRow[sqlc.AgentInstance]{val: s.lockInst}
	case strings.Contains(query, "FinishOperation") && len(args) >= 3:
		s.finishedStatus, _ = args[0].(string)
		s.finishedCode, _ = args[1].(string)
		s.op.Status = s.finishedStatus
		s.op.ErrorCode = s.finishedCode
		return reliabilityRow{}
	case strings.Contains(query, "CreateOperation"):
		return &revokeStructScanRow[sqlc.Operation]{val: sqlc.Operation{ID: "op_new", TenantID: s.lockInst.TenantID, InstanceID: s.lockInst.ID}}
	case strings.Contains(query, "server_version_num") || strings.Contains(query, "version()"):
		return capFanoutVersionRow{}
	case strings.Contains(query, "river_job"):
		now := time.Now().UTC()
		rows := &capFanoutFakeRows{rows: [][]any{{
			int64(1), []byte(`{}`), int16(0), nil, nil, now, nil, nil,
			"instance_environment_probe", int16(8), []byte(`{}`), int16(1), "default", "available", now, nil, nil, nil, false,
		}}}
		rows.Next()
		return rows
	default:
		return s.phaseStore.QueryRow(context.Background(), query, args...)
	}
}

type revokeStructScanRow[T any] struct {
	val T
}

func (r *revokeStructScanRow[T]) Scan(dest ...any) error {
	rv := reflect.ValueOf(r.val)
	if len(dest) != rv.NumField() {
		return fmt.Errorf("%T scan mismatch: got %d dests, struct has %d fields", r.val, len(dest), rv.NumField())
	}
	for i := range dest {
		dv := reflect.ValueOf(dest[i])
		if dv.Kind() != reflect.Pointer || dv.IsNil() {
			return fmt.Errorf("dest[%d] is not a non-nil pointer", i)
		}
		dv.Elem().Set(rv.Field(i))
	}
	return nil
}

func newSessionRevokeController(t *testing.T, st *sessionRevokeTestStore, handler http.HandlerFunc) *Controller {
	t.Helper()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	riverClient, err := river.NewClient(riverpgxv5.New(nil), &river.Config{Logger: logger})
	if err != nil {
		t.Fatalf("river.NewClient: %v", err)
	}
	nodes := &reliabilityNodeControl{openErr: errors.New("node is not connected")}
	c := NewController(Options{
		Logger:       logger,
		Store:        st,
		Nodes:        nodes,
		ReadyTimeout: 5 * time.Minute,
	})
	c.queue = &Queue{client: riverClient, logger: logger}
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

func TestStartupSessionRevocationTransitionsAndAwaitReady(t *testing.T) {
	t.Parallel()

	t.Run("ensured with pending session revoke advances directly to configure", func(t *testing.T) {
		t.Parallel()
		st := &sessionRevokeTestStore{}
		c := newSessionRevokeController(t, st, nil)
		inst := sqlc.AgentInstance{
			ID: "ins_1", TenantID: "tnt_1",
			State:                string(domain.StateStarting),
			DesiredState:         "running",
			SessionRevokeVersion: 2,
		}
		op := sqlc.Operation{ID: "op_1", TenantID: "tnt_1", Type: OpStart, Phase: phaseAwaitEnsure}

		n, err := c.ensured(context.Background(), op, inst)
		if err != nil {
			t.Fatalf("ensured: %v", err)
		}
		if n != proceed {
			t.Fatalf("next = %+v, want proceed", n)
		}
		if len(st.phases) != 1 || st.phases[0] != phaseConfigure {
			t.Fatalf("phases = %v, want [%s]", st.phases, phaseConfigure)
		}
	})

	t.Run("rolling upgrade op in phaseRevokeBeforeConfigure advances to configure", func(t *testing.T) {
		t.Parallel()
		inst := sqlc.AgentInstance{
			ID: "ins_1", TenantID: "tnt_1",
			State:                string(domain.StateStarting),
			DesiredState:         "running",
			SessionRevokeVersion: 3,
		}
		op := sqlc.Operation{
			ID: "op_1", TenantID: "tnt_1", InstanceID: "ins_1",
			Type: OpStart, Status: OpStatusRunning, Phase: phaseRevokeBeforeConfigure,
			WorkerVersion: 2,
		}
		st := &sessionRevokeTestStore{op: op, lockInst: inst}
		c := newSessionRevokeController(t, st, nil)

		n, err := c.step(context.Background(), "tnt_1", "op_1")
		if err != nil {
			t.Fatalf("step: %v", err)
		}
		if n != proceed {
			t.Fatalf("next = %+v, want proceed", n)
		}
		if len(st.phases) != 1 || st.phases[0] != phaseConfigure {
			t.Fatalf("phases = %v, want [%s]", st.phases, phaseConfigure)
		}
	})

	t.Run("pending revoke survives stop and clears on next startup", func(t *testing.T) {
		t.Parallel()
		for _, opType := range []string{OpStop, OpHibernate} {
			t.Run(opType, func(t *testing.T) {
				t.Parallel()
				wantState := string(domain.StateStopped)
				if opType == OpHibernate {
					wantState = string(domain.StateHibernated)
				}
				inst := sqlc.AgentInstance{
					ID: "ins_1", TenantID: "tnt_1",
					State:                string(domain.StateStopping),
					DesiredState:         wantState,
					SessionRevokeVersion: 2,
				}
				op := sqlc.Operation{
					ID: "op_stop", TenantID: "tnt_1", InstanceID: "ins_1",
					Type: opType, Status: OpStatusRunning, Phase: phaseAwaitStopPendingRevoke,
					WorkerVersion: 2,
				}
				st := &sessionRevokeTestStore{op: op, lockInst: inst}
				c := newSessionRevokeController(t, st, nil)

				n, err := c.stopped(context.Background(), op, inst)
				if err != nil {
					t.Fatalf("stopped must succeed with pending SessionRevokeVersion: %v", err)
				}
				if n != finished {
					t.Fatalf("next = %+v, want finished", n)
				}
				if st.lockInst.State != wantState || st.finishedStatus != OpStatusSucceeded {
					t.Fatalf("got state=%q status=%q, want %q/succeeded", st.lockInst.State, st.finishedStatus, wantState)
				}
				if st.lockInst.SessionRevokeVersion != 2 {
					t.Fatalf("SessionRevokeVersion must be retained across stop for next startup, got %d", st.lockInst.SessionRevokeVersion)
				}
			})
		}
	})

	t.Run("sequential step CAS miss converges 4 -> 5 -> 0 and commits running once", func(t *testing.T) {
		t.Parallel()
		var revokeCalls atomic.Int32
		inst := sqlc.AgentInstance{
			ID: "ins_1", TenantID: "tnt_1",
			NodeID:               pgtype.Text{String: "nod_1", Valid: true},
			State:                string(domain.StateStarting),
			DesiredState:         "running",
			SessionRevokeVersion: 4,
		}
		op := sqlc.Operation{
			ID: "op_1", TenantID: "tnt_1", InstanceID: "ins_1",
			Type: OpStart, Status: OpStatusRunning, Phase: phaseAwaitReady,
			PhaseStartedAt: pgtype.Timestamptz{Time: time.Now().UTC(), Valid: true},
			WorkerVersion:  2,
		}
		st := &sessionRevokeTestStore{op: op, lockInst: inst}
		c := newSessionRevokeController(t, st, func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/v1/status":
				_ = json.NewEncoder(w).Encode(runtimeagent.StatusResponse{
					Ready:      true,
					DrainRunID: "op_1",
				})
			case "/v1/sessions:revoke":
				call := revokeCalls.Add(1)
				if call == 1 {
					st.mu.Lock()
					st.lockInst.SessionRevokeVersion = 5
					st.mu.Unlock()
				}
				_ = json.NewEncoder(w).Encode(map[string]int{"revoked": 1})
			default:
				http.NotFound(w, r)
			}
		})
		n, err := c.step(context.Background(), "tnt_1", "op_1")
		if err != nil {
			t.Fatalf("step 1: %v", err)
		}
		if n != proceed || revokeCalls.Load() != 1 || st.lockInst.SessionRevokeVersion != 5 || st.enterRunningCalls != 0 {
			t.Fatalf("after step 1: next=%+v revokes=%d ver=%d running=%d", n, revokeCalls.Load(), st.lockInst.SessionRevokeVersion, st.enterRunningCalls)
		}
		if len(st.clearAffected) != 1 || st.clearAffected[0] != 0 || st.clearVersions[0] != 4 {
			t.Fatalf("expected CAS miss on v4, got versions=%v affected=%v", st.clearVersions, st.clearAffected)
		}

		n, err = c.step(context.Background(), "tnt_1", "op_1")
		if err != nil {
			t.Fatalf("step 2: %v", err)
		}
		if n != proceed || revokeCalls.Load() != 2 || st.lockInst.SessionRevokeVersion != 0 || st.enterRunningCalls != 0 {
			t.Fatalf("after step 2: next=%+v revokes=%d ver=%d running=%d", n, revokeCalls.Load(), st.lockInst.SessionRevokeVersion, st.enterRunningCalls)
		}
		if len(st.clearAffected) != 2 || st.clearAffected[1] != 1 || st.clearVersions[1] != 5 {
			t.Fatalf("expected CAS clear on v5, got versions=%v affected=%v", st.clearVersions, st.clearAffected)
		}

		n, err = c.step(context.Background(), "tnt_1", "op_1")
		if err != nil {
			t.Fatalf("step 3: %v", err)
		}
		if n != finished || st.enterRunningCalls != 1 || st.lockInst.State != string(domain.StateRunning) || st.finishedStatus != OpStatusSucceeded {
			t.Fatalf("after step 3: next=%+v enterRunning=%d state=%q status=%q", n, st.enterRunningCalls, st.lockInst.State, st.finishedStatus)
		}
	})

	t.Run("awaitReady waits on stale DrainRunID and unconfirmed policy before revoking", func(t *testing.T) {
		t.Parallel()
		validReceipt := domain.PolicyReceipt{
			ProjectionVersion: domain.ManagedProjectionVersion,
			RunOpID:           "op_1",
			BootEpoch:         "ogb_1",
			ConfigSeq:         1,
			PolicyGeneration:  2,
			Loaded:            true,
			NormalizedDigest:  strings.Repeat("a", 64),
		}
		validReceiptJSON, err := json.Marshal(validReceipt)
		if err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			name        string
			policyGen   int64
			appliedDig  string
			receiptJSON []byte
			status      runtimeagent.StatusResponse
			wantRevokes int32
		}{
			{
				name:        "stale DrainRunID blocks revoke",
				status:      runtimeagent.StatusResponse{Ready: true, DrainRunID: "op_old"},
				wantRevokes: 0,
			},
			{
				name:        "unconfirmed policy digest blocks revoke",
				policyGen:   2,
				appliedDig:  "sha256:expected",
				receiptJSON: validReceiptJSON,
				status: runtimeagent.StatusResponse{
					Ready:                    true,
					DrainRunID:               "op_1",
					OgInitBootEpoch:          "ogb_1",
					ObservedConfigSeq:        1,
					ManagedProjectionVersion: domain.ManagedProjectionVersion,
					ManagedPolicy:            true,
					ManagedPolicyDigest:      "sha256:wrong",
					PolicyReceipt:            &validReceipt,
				},
				wantRevokes: 0,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var revokeCalls atomic.Int32
				inst := sqlc.AgentInstance{
					ID: "ins_1", TenantID: "tnt_1",
					NodeID:                     pgtype.Text{String: "nod_1", Valid: true},
					State:                      string(domain.StateStarting),
					DesiredState:               "running",
					RuntimeRunOpID:             pgtype.Text{String: "op_1", Valid: true},
					T3MigrationObservedRunOpID: "op_1",
					T3MigrationBootEpoch:       "ogb_1",
					T3MigrationConfigSeq:       1,
					SessionRevokeVersion:       3,
					PolicyGeneration:           tc.policyGen,
					PolicyReceiptSeq:           1,
					PolicyReceipt:              tc.receiptJSON,
					AppliedManagedPolicyDigest: tc.appliedDig,
				}
				op := sqlc.Operation{
					ID: "op_1", TenantID: "tnt_1", InstanceID: "ins_1",
					Type: OpRestore, Status: OpStatusRunning, Phase: phaseAwaitReady,
					PhaseStartedAt: pgtype.Timestamptz{Time: time.Now().UTC(), Valid: true},
				}
				st := &sessionRevokeTestStore{op: op, lockInst: inst}
				c := newSessionRevokeController(t, st, func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/v1/status":
						_ = json.NewEncoder(w).Encode(tc.status)
					case "/v1/sessions:revoke":
						revokeCalls.Add(1)
						_ = json.NewEncoder(w).Encode(map[string]int{"revoked": 1})
					default:
						http.NotFound(w, r)
					}
				})
				if tc.policyGen > 0 {
					c.readyPolicy = func(_ context.Context, _ *sqlc.Queries, cur sqlc.AgentInstance, _ runtimeagent.StatusResponse) (sqlc.AgentInstance, error) {
						return cur, nil
					}
				}
				n, err := c.awaitReady(context.Background(), op, inst)
				if err != nil {
					t.Fatalf("awaitReady: %v", err)
				}
				if n.wait <= 0 || revokeCalls.Load() != tc.wantRevokes {
					t.Fatalf("got next=%+v revokes=%d, want wait>0 and revokes=%d", n, revokeCalls.Load(), tc.wantRevokes)
				}
			})
		}
	})

	t.Run("awaitReady retries revocation failure and fails closed after ReadyTimeout", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name        string
			elapsed     time.Duration
			wantFail    bool
			wantWait    bool
			wantErrCode string
		}{
			{"within timeout retries", 10 * time.Second, false, true, ""},
			{"past timeout fails closed", 6 * time.Minute, true, false, ReasonSessionRevokeFailed},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				st := &sessionRevokeTestStore{
					lockInst: sqlc.AgentInstance{
						ID: "ins_1", TenantID: "tnt_1",
						State: string(domain.StateStarting), DesiredState: "running",
						SessionRevokeVersion: 5,
					},
				}
				c := newSessionRevokeController(t, st, func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/v1/status":
						_ = json.NewEncoder(w).Encode(runtimeagent.StatusResponse{
							Ready:      true,
							DrainRunID: "op_1",
						})
					case "/v1/sessions:revoke":
						http.Error(w, "boom", http.StatusBadGateway)
					default:
						http.NotFound(w, r)
					}
				})
				inst := sqlc.AgentInstance{
					ID: "ins_1", TenantID: "tnt_1",
					NodeID:               pgtype.Text{String: "nod_1", Valid: true},
					State:                string(domain.StateStarting),
					DesiredState:         "running",
					SessionRevokeVersion: 5,
				}
				op := sqlc.Operation{
					ID: "op_1", TenantID: "tnt_1", Type: OpStart, Phase: phaseAwaitReady,
					PhaseStartedAt: pgtype.Timestamptz{Time: time.Now().UTC().Add(-tc.elapsed), Valid: true},
				}

				n, err := c.awaitReady(context.Background(), op, inst)
				if err != nil {
					t.Fatalf("awaitReady: %v", err)
				}
				if tc.wantFail {
					if n != finished || st.finishedCode != tc.wantErrCode {
						t.Fatalf("got next=%+v finishedCode=%q, want finished/%s", n, st.finishedCode, tc.wantErrCode)
					}
					if len(st.clearVersions) != 0 {
						t.Fatalf("failed revoke must never clear SessionRevokeVersion: %v", st.clearVersions)
					}
				}
				if tc.wantWait {
					if n.wait <= 0 {
						t.Fatalf("expected retry wait > 0, got %+v", n)
					}
					if st.finishedCode != "" || len(st.clearVersions) != 0 {
						t.Fatalf("retry must neither fail nor clear: code=%q clear=%v", st.finishedCode, st.clearVersions)
					}
				}
			})
		}
	})

	t.Run("in-place identity repair with pending revoke fences running state and forbids warm fast-path", func(t *testing.T) {
		t.Parallel()
		t.Run("BeginIdentityRepair with pending revoke starts in restarting state", func(t *testing.T) {
			t.Parallel()
			inst := sqlc.AgentInstance{
				ID: "ins_1", TenantID: "tnt_1",
				State:                string(domain.StateRunning),
				DesiredState:         "running",
				SessionRevokeVersion: 2,
			}
			st := &sessionRevokeTestStore{lockInst: inst}
			c := newSessionRevokeController(t, st, nil)
			_, updated, err := BeginIdentityRepair(context.Background(), sqlc.New(st), &sessionRevokeFakeTx{store: st}, c.queue, inst, Actor{System: true}, "")
			if err != nil {
				t.Fatalf("BeginIdentityRepair: %v", err)
			}
			if updated.State != string(domain.StateRestarting) {
				t.Fatalf("state = %q, want %q", updated.State, domain.StateRestarting)
			}
		})

		t.Run("configure fast-path runs for revoke=0 and fences + forces cold non-repair for revoke>0 on identical fixture", func(t *testing.T) {
			t.Parallel()
			for _, tc := range []struct {
				name              string
				revokeVer         int64
				wantFastPath      bool
				wantStateAtStatus string
				wantPutCalled     bool
			}{
				{"revoke=0 takes direct awaitReady fast-path", 0, true, string(domain.StateRunning), false},
				{"revoke>0 fences before status RPC and forces cold non-repair config", 3, false, string(domain.StateRestarting), true},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					var gotPutCfg runtimeagent.ConfigRequest
					var putCalled atomic.Bool
					var stateObservedAtStatus string
					inst := sqlc.AgentInstance{
						ID: "ins_1", TenantID: "tnt_1",
						NodeID:               pgtype.Text{String: "nod_1", Valid: true},
						State:                string(domain.StateRunning),
						DesiredState:         "running",
						RuntimeRunOpID:       pgtype.Text{String: "op_prev", Valid: true},
						T3MigrationConfigSeq: 1,
						T3MigrationBootEpoch: "ogb_1",
						SessionRevokeVersion: tc.revokeVer,
					}
					op := sqlc.Operation{
						ID: "op_repair", TenantID: "tnt_1", InstanceID: "ins_1",
						Type: OpStart, ActorType: "system", Status: OpStatusRunning,
						IdempotencyKey: pgtype.Text{String: IdentityRepairIdempotencyPrefix + tc.name, Valid: true},
						Phase:          phaseConfigure,
						PhaseStartedAt: pgtype.Timestamptz{Time: time.Now().UTC(), Valid: true},
					}
					st := &sessionRevokeTestStore{op: op, lockInst: inst}
					c := newSessionRevokeController(t, st, func(w http.ResponseWriter, r *http.Request) {
						switch r.URL.Path {
						case "/v1/status":
							st.mu.Lock()
							stateObservedAtStatus = st.lockInst.State
							st.mu.Unlock()
							_ = json.NewEncoder(w).Encode(runtimeagent.StatusResponse{
								Ready:             true,
								ConfigApplied:     true,
								DrainRunID:        "op_prev",
								ObservedConfigSeq: 1,
								OgInitBootEpoch:   "ogb_1",
							})
						case "/v1/config":
							putCalled.Store(true)
							_ = json.NewDecoder(r.Body).Decode(&gotPutCfg)
							http.Error(w, "stop after inspect", http.StatusServiceUnavailable)
						default:
							http.NotFound(w, r)
						}
					})
					c.o.Config = func(context.Context, sqlc.AgentInstance, ConfigOptions) (runtimeagent.ConfigRequest, error) {
						return runtimeagent.ConfigRequest{RunOpID: "op_repair"}, nil
					}

					n, err := c.configure(context.Background(), op, inst)
					if err != nil {
						t.Fatalf("configure: %v", err)
					}
					if stateObservedAtStatus != tc.wantStateAtStatus {
						t.Fatalf("state at /v1/status = %q, want %q", stateObservedAtStatus, tc.wantStateAtStatus)
					}
					if putCalled.Load() != tc.wantPutCalled {
						t.Fatalf("putCalled = %v, want %v", putCalled.Load(), tc.wantPutCalled)
					}
					if tc.wantFastPath {
						if n != proceed || len(st.phases) != 1 || st.phases[0] != phaseAwaitReady {
							t.Fatalf("expected direct fast-path to await_ready: next=%+v phases=%v", n, st.phases)
						}
						if st.lockInst.State != string(domain.StateRunning) {
							t.Fatalf("revoke=0 fast-path must keep running state, got %q", st.lockInst.State)
						}
					} else {
						if gotPutCfg.AllowWarm || gotPutCfg.InPlaceIdentityRepair {
							t.Fatalf("expected AllowWarm=false and InPlaceIdentityRepair=false, got AllowWarm=%v InPlaceIdentityRepair=%v",
								gotPutCfg.AllowWarm, gotPutCfg.InPlaceIdentityRepair)
						}
						if st.lockInst.State != string(domain.StateRestarting) {
							t.Fatalf("running instance must be fenced to restarting before configure: state=%q", st.lockInst.State)
						}
					}
				})
			}
		})

		t.Run("configure and awaitReady fence running -> restarting before status RPC even on RPC failure, not-ready, stale run, or unconfirmed policy", func(t *testing.T) {
			t.Parallel()
			validReceipt := domain.PolicyReceipt{
				ProjectionVersion: domain.ManagedProjectionVersion,
				RunOpID:           "op_prev",
				BootEpoch:         "ogb_1",
				ConfigSeq:         1,
				PolicyGeneration:  2,
				Loaded:            true,
				NormalizedDigest:  strings.Repeat("b", 64),
			}
			validReceiptJSON, err := json.Marshal(validReceipt)
			if err != nil {
				t.Fatal(err)
			}
			for _, tc := range []struct {
				name       string
				phase      string
				statusCode int
				status     runtimeagent.StatusResponse
				policyGen  int64
				appliedDig string
			}{
				{"configure status RPC fails", phaseConfigure, http.StatusBadGateway, runtimeagent.StatusResponse{}, 0, ""},
				{"awaitReady status RPC fails", phaseAwaitReady, http.StatusBadGateway, runtimeagent.StatusResponse{}, 0, ""},
				{"awaitReady runtime not ready", phaseAwaitReady, http.StatusOK, runtimeagent.StatusResponse{Ready: false, DrainRunID: "op_prev"}, 0, ""},
				{"awaitReady stale DrainRunID", phaseAwaitReady, http.StatusOK, runtimeagent.StatusResponse{Ready: true, DrainRunID: "op_other"}, 0, ""},
				{
					name: "awaitReady unconfirmed policy digest", phase: phaseAwaitReady, statusCode: http.StatusOK,
					policyGen: 2, appliedDig: "sha256:expected",
					status: runtimeagent.StatusResponse{
						Ready: true, DrainRunID: "op_prev", OgInitBootEpoch: "ogb_1", ObservedConfigSeq: 1,
						ManagedProjectionVersion: domain.ManagedProjectionVersion, ManagedPolicy: true,
						ManagedPolicyDigest: "sha256:wrong", PolicyReceipt: &validReceipt,
					},
				},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					var stateObservedAtStatus string
					inst := sqlc.AgentInstance{
						ID: "ins_1", TenantID: "tnt_1",
						NodeID:                     pgtype.Text{String: "nod_1", Valid: true},
						State:                      string(domain.StateRunning),
						DesiredState:               "running",
						RuntimeRunOpID:             pgtype.Text{String: "op_prev", Valid: true},
						T3MigrationObservedRunOpID: "op_prev",
						T3MigrationBootEpoch:       "ogb_1",
						T3MigrationConfigSeq:       1,
						SessionRevokeVersion:       4,
						PolicyGeneration:           tc.policyGen,
						PolicyReceiptSeq:           1,
						PolicyReceipt:              validReceiptJSON,
						AppliedManagedPolicyDigest: tc.appliedDig,
					}
					op := sqlc.Operation{
						ID: "op_repair", TenantID: "tnt_1", InstanceID: "ins_1",
						Type: OpStart, ActorType: "system", Status: OpStatusRunning,
						IdempotencyKey: pgtype.Text{String: IdentityRepairIdempotencyPrefix + tc.name, Valid: true},
						Phase:          tc.phase,
						PhaseStartedAt: pgtype.Timestamptz{Time: time.Now().UTC(), Valid: true},
						WorkerVersion:  2,
					}
					st := &sessionRevokeTestStore{op: op, lockInst: inst}
					c := newSessionRevokeController(t, st, func(w http.ResponseWriter, r *http.Request) {
						if r.URL.Path == "/v1/status" {
							st.mu.Lock()
							stateObservedAtStatus = st.lockInst.State
							st.mu.Unlock()
							if tc.statusCode != http.StatusOK {
								http.Error(w, "status down", tc.statusCode)
								return
							}
							_ = json.NewEncoder(w).Encode(tc.status)
							return
						}
						http.NotFound(w, r)
					})
					if tc.policyGen > 0 {
						c.readyPolicy = func(_ context.Context, _ *sqlc.Queries, cur sqlc.AgentInstance, _ runtimeagent.StatusResponse) (sqlc.AgentInstance, error) {
							return cur, nil
						}
					}

					n, err := c.step(context.Background(), "tnt_1", "op_repair")
					if err != nil {
						t.Fatalf("step: %v", err)
					}
					if n.wait <= 0 {
						t.Fatalf("expected retry wait > 0, got %+v", n)
					}
					if stateObservedAtStatus != string(domain.StateRestarting) {
						t.Fatalf("instance must be fenced to restarting BEFORE /v1/status RPC; observed %q", stateObservedAtStatus)
					}
					if st.lockInst.State != string(domain.StateRestarting) {
						t.Fatalf("expected persisted state restarting, got %q", st.lockInst.State)
					}
				})
			}
		})

		t.Run("awaitReady fences running state on concurrent mid-repair revoke and recovers running on completion", func(t *testing.T) {
			t.Parallel()
			var failRevoke atomic.Bool
			failRevoke.Store(true)
			inst := sqlc.AgentInstance{
				ID: "ins_1", TenantID: "tnt_1",
				NodeID:               pgtype.Text{String: "nod_1", Valid: true},
				State:                string(domain.StateRunning),
				DesiredState:         "running",
				RuntimeRunOpID:       pgtype.Text{String: "op_prev", Valid: true},
				SessionRevokeVersion: 6,
			}
			op := sqlc.Operation{
				ID: "op_repair", TenantID: "tnt_1", InstanceID: "ins_1",
				Type: OpStart, ActorType: "system",
				IdempotencyKey: pgtype.Text{String: IdentityRepairIdempotencyPrefix + "2", Valid: true},
				Status:         OpStatusRunning,
				Phase:          phaseAwaitReady,
				PhaseStartedAt: pgtype.Timestamptz{Time: time.Now().UTC(), Valid: true},
				WorkerVersion:  2,
			}
			st := &sessionRevokeTestStore{op: op, lockInst: inst}
			c := newSessionRevokeController(t, st, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/v1/status":
					_ = json.NewEncoder(w).Encode(runtimeagent.StatusResponse{
						Ready:      true,
						DrainRunID: "op_prev",
					})
				case "/v1/sessions:revoke":
					if failRevoke.Load() {
						http.Error(w, "temporary error", http.StatusBadGateway)
						return
					}
					_ = json.NewEncoder(w).Encode(map[string]int{"revoked": 1})
				default:
					http.NotFound(w, r)
				}
			})

			n, err := c.step(context.Background(), "tnt_1", "op_repair")
			if err != nil {
				t.Fatalf("tick 1: %v", err)
			}
			if n.wait <= 0 || st.lockInst.State != string(domain.StateRestarting) || st.lockInst.SessionRevokeVersion != 6 {
				t.Fatalf("tick 1: next=%+v state=%q ver=%d", n, st.lockInst.State, st.lockInst.SessionRevokeVersion)
			}

			failRevoke.Store(false)
			n, err = c.step(context.Background(), "tnt_1", "op_repair")
			if err != nil {
				t.Fatalf("tick 2: %v", err)
			}
			if n != proceed || st.lockInst.SessionRevokeVersion != 0 || st.lockInst.State != string(domain.StateRestarting) {
				t.Fatalf("tick 2: next=%+v state=%q ver=%d", n, st.lockInst.State, st.lockInst.SessionRevokeVersion)
			}

			n, err = c.step(context.Background(), "tnt_1", "op_repair")
			if err != nil {
				t.Fatalf("tick 3: %v", err)
			}
			if n != finished || st.lockInst.State != string(domain.StateRunning) || st.finishedStatus != OpStatusSucceeded {
				t.Fatalf("tick 3: next=%+v state=%q status=%q", n, st.lockInst.State, st.finishedStatus)
			}
		})
	})

	t.Run("running refuses commit if concurrent revoke bumped SessionRevokeVersion", func(t *testing.T) {
		t.Parallel()
		st := &sessionRevokeTestStore{
			lockInst: sqlc.AgentInstance{
				ID: "ins_1", TenantID: "tnt_1",
				State: string(domain.StateStarting), DesiredState: "running",
				SessionRevokeVersion: 7,
			},
		}
		c := newSessionRevokeController(t, st, nil)
		inst := sqlc.AgentInstance{
			ID: "ins_1", TenantID: "tnt_1",
			State: string(domain.StateStarting), DesiredState: "running",
			SessionRevokeVersion: 0,
		}
		op := sqlc.Operation{ID: "op_1", TenantID: "tnt_1", Type: OpStart, Phase: phaseAwaitReady}

		n, err := c.running(context.Background(), op, inst, runtimeagent.StatusResponse{Ready: true})
		if err != nil {
			t.Fatalf("running: %v", err)
		}
		if n != proceed {
			t.Fatalf("next = %+v, want proceed so awaitReady revokes again", n)
		}
		if st.finishedStatus != "" || len(st.updatedStates) != 0 {
			t.Fatalf("running must abort commit when SessionRevokeVersion>0: status=%q states=%v", st.finishedStatus, st.updatedStates)
		}
	})

	t.Run("stale or terminal operation discovered during revoke fence stops immediately with zero Runtime RPCs", func(t *testing.T) {
		t.Parallel()
		for _, caller := range []string{"configure", "awaitReady", "revokeBeforeReady"} {
			for _, tc := range []struct {
				name     string
				dbStatus string
				dbPhase  string
				wantNext next
				callerPh string
			}{
				{"terminal succeeded", OpStatusSucceeded, phaseAwaitReady, finished, phaseAwaitReady},
				{"terminal failed", OpStatusFailed, phaseAwaitReady, finished, phaseAwaitReady},
				{"phase changed to stop", OpStatusRunning, phaseStop, proceed, phaseAwaitReady},
			} {
				if caller == "configure" {
					tc.callerPh = phaseConfigure
					if tc.dbStatus != OpStatusRunning {
						tc.dbPhase = phaseConfigure
					}
				}
				t.Run(caller+"/"+tc.name, func(t *testing.T) {
					t.Parallel()
					var rpcCalls atomic.Int32
					inst := sqlc.AgentInstance{
						ID: "ins_1", TenantID: "tnt_1",
						NodeID:               pgtype.Text{String: "nod_1", Valid: true},
						State:                string(domain.StateRunning),
						DesiredState:         "running",
						SessionRevokeVersion: 4,
					}
					callerOp := sqlc.Operation{
						ID: "op_repair", TenantID: "tnt_1", InstanceID: "ins_1",
						Type: OpStart, ActorType: "system", Status: OpStatusRunning,
						IdempotencyKey: pgtype.Text{String: IdentityRepairIdempotencyPrefix + caller, Valid: true},
						Phase:          tc.callerPh,
						PhaseStartedAt: pgtype.Timestamptz{Time: time.Now().UTC(), Valid: true},
					}
					dbOp := callerOp
					dbOp.Status = tc.dbStatus
					dbOp.Phase = tc.dbPhase
					st := &sessionRevokeTestStore{op: dbOp, lockInst: inst}
					c := newSessionRevokeController(t, st, func(w http.ResponseWriter, _ *http.Request) {
						rpcCalls.Add(1)
						http.Error(w, "must not be called", http.StatusInternalServerError)
					})

					var (
						n   next
						err error
					)
					switch caller {
					case "configure":
						n, err = c.configure(context.Background(), callerOp, inst)
					case "awaitReady":
						n, err = c.awaitReady(context.Background(), callerOp, inst)
					case "revokeBeforeReady":
						n, err = c.revokePendingSessionsBeforeReady(context.Background(), callerOp, inst)
					}
					if err != nil {
						t.Fatalf("%s: %v", caller, err)
					}
					if n != tc.wantNext {
						t.Fatalf("next = %+v, want %+v", n, tc.wantNext)
					}
					if rpcCalls.Load() != 0 {
						t.Fatalf("stale/terminal op must make 0 Runtime RPCs, got %d", rpcCalls.Load())
					}
					if st.lockInst.State != string(domain.StateRunning) {
						t.Fatalf("stale/terminal op must not mutate instance state, got %q", st.lockInst.State)
					}
				})
			}
		}
	})
}
