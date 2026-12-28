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
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tunnel"
)

type phaseStore struct {
	phases           []string
	attempts         int32
	phaseAttempts    int32
	withdraw         string
	withdrawMsg      string
	waitingReasons   []string
	finishedCode     string
	hasEnsureHistory bool
}

type boolScanRow struct{ val bool }

type policyScanRow struct{}

func (policyScanRow) Scan(dest ...any) error {
	for _, value := range dest {
		if raw, ok := value.(*[]byte); ok {
			*raw = nil
		}
	}
	return nil
}

func (r boolScanRow) Scan(dest ...any) error {
	if len(dest) > 0 {
		if p, ok := dest[0].(*bool); ok {
			*p = r.val
		}
	}
	return nil
}

type commandScanRow struct {
	id, tenantID  string
	attempts      int32
	phaseAttempts int32
}

func (r commandScanRow) Scan(dest ...any) error {
	if len(dest) > 0 {
		if p, ok := dest[0].(*string); ok {
			*p = r.id
		}
	}
	if len(dest) > 1 {
		if p, ok := dest[1].(*string); ok {
			*p = r.tenantID
		}
	}
	if len(dest) > 11 {
		if p, ok := dest[11].(*int32); ok {
			*p = r.attempts
		}
	}
	if len(dest) >= 5 {
		if p, ok := dest[len(dest)-5].(*int32); ok {
			*p = r.phaseAttempts
		}
	}
	return nil
}

func (s *phaseStore) WithScope(_ context.Context, scope store.Scope, fn func(*sqlc.Queries) error) error {
	if scope.TenantID == "" || scope.Platform {
		return errors.New("unexpected scope")
	}
	return fn(sqlc.New(s))
}

func (s *phaseStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	return fn(sqlc.New(s), nil)
}

func (s *phaseStore) Exec(_ context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	if strings.Contains(query, "SetOperationWaiting") && len(args) >= 1 {
		reason, _ := args[0].(string)
		s.waitingReasons = append(s.waitingReasons, reason)
		return pgconn.NewCommandTag("UPDATE 1"), nil
	}
	if strings.Contains(query, "SetInstanceLastEnsureOpID") {
		return pgconn.NewCommandTag("UPDATE 1"), nil
	}
	return pgconn.CommandTag{}, errors.New("unexpected exec")
}

func (*phaseStore) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, errors.New("unexpected query")
}

func (s *phaseStore) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	switch {
	case strings.Contains(query, "BeginOperationCommand") && len(args) >= 3:
		phase, _ := args[0].(string)
		tenantID, _ := args[1].(string)
		id, _ := args[2].(string)
		s.phases = append(s.phases, phase)
		s.attempts++
		s.phaseAttempts++
		return commandScanRow{id: id, tenantID: tenantID, attempts: s.attempts, phaseAttempts: s.phaseAttempts}
	case strings.Contains(query, "GetInstanceNodeFenceSeq"):
		return reliabilityRow{err: pgx.ErrNoRows}
	case strings.Contains(query, "InstanceHasEnsureHistory"):
		return boolScanRow{val: s.hasEnsureHistory}
	case strings.Contains(query, "GetPlatformT3Policy"), strings.Contains(query, "GetTenantT3Policy"):
		return policyScanRow{}
	case strings.Contains(query, "WithdrawOperation") && len(args) >= 2:
		s.phases = append(s.phases, phaseStop)
		s.phaseAttempts = 0
		s.withdraw, _ = args[0].(string)
		s.withdrawMsg, _ = args[1].(string)
		return reliabilityRow{}
	case strings.Contains(query, "PinOperationStopGrace"):
		return reliabilityRow{}
	case strings.Contains(query, "SetOperationPhase") && len(args) >= 2:
		phase, _ := args[0].(string)
		pa, _ := args[1].(int32)
		s.phases = append(s.phases, phase)
		s.phaseAttempts = pa
		if phase != phaseStop && phase != phaseRevokeBeforeStop && phase != phaseStopWithPendingRevoke {
			s.withdraw, s.withdrawMsg = "", ""
		}
		return reliabilityRow{}
	case strings.Contains(query, "LockInstance"):
		return reliabilityRow{err: pgx.ErrNoRows}
	case strings.Contains(query, "FinishOperation") && len(args) >= 2:
		s.finishedCode, _ = args[1].(string)
		return reliabilityRow{}
	default:
		return reliabilityRow{err: errors.New("unexpected query row")}
	}
}

func drainController(t *testing.T, handler http.HandlerFunc) (*Controller, *phaseStore, *bytes.Buffer) {
	t.Helper()
	nodes := &reliabilityNodeControl{openErr: errors.New("node is not connected")}
	logs := &bytes.Buffer{}
	st := &phaseStore{}
	c := NewController(Options{Logger: slog.New(slog.NewTextHandler(logs, nil)), Store: st, Nodes: nodes})
	if handler != nil {
		srv := httptest.NewTLSServer(handler)
		t.Cleanup(srv.Close)
		nodes.dial = func(ctx context.Context) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "tcp", srv.Listener.Addr().String())
		}
		c.o.PlatformCert = srv.TLS.Certificates[0]
	}
	return c, st, logs
}

func TestStopTypesBeginWithDrain(t *testing.T) {
	inst := sqlc.AgentInstance{ID: "ins_test", TenantID: "tnt_test", NodeID: pgtype.Text{String: "nod_test", Valid: true}, SessionRevokeVersion: 1}
	for _, opType := range []string{OpStop, OpHibernate, OpRestart, OpDelete} {
		t.Run(opType, func(t *testing.T) {
			c, st, _ := drainController(t, nil)
			if _, err := c.begin(context.Background(), sqlc.Operation{ID: "op_test", TenantID: "tnt_test", Type: opType}, inst); err != nil {
				t.Fatal(err)
			}
			if len(st.phases) != 1 || st.phases[0] != phaseDrainBeforeStop {
				t.Fatalf("phases = %v, want [%s]", st.phases, phaseDrainBeforeStop)
			}
		})
	}
}

func TestDrainBeforeStop(t *testing.T) {
	tests := []struct {
		name    string
		handler http.HandlerFunc
		logs    string
	}{
		{
			name: "drained",
			handler: func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/v1/drain" {
					http.Error(w, "not found", http.StatusNotFound)
					return
				}
				_ = json.NewEncoder(w).Encode(runtimeagent.DrainResult{Settled: true, RuntimeRunning: true})
			},
			logs: "runtime drained",
		},
		{
			name: "timed out",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				_ = json.NewEncoder(w).Encode(runtimeagent.DrainResult{RuntimeRunning: true, RunningEffects: 1})
			},
			logs: "runtime did not settle before stop",
		},
		{
			name:    "drain failed",
			handler: func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "drain failed", http.StatusBadGateway) },
			logs:    "drain runtime before stop",
		},
		{name: "runtime unreachable", logs: "drain runtime before stop"},
	}
	inst := sqlc.AgentInstance{ID: "ins_test", TenantID: "tnt_test", NodeID: pgtype.Text{String: "nod_test", Valid: true}}
	op := sqlc.Operation{ID: "op_test", TenantID: "tnt_test", Type: OpHibernate, Phase: phaseDrainBeforeStop}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, st, logs := drainController(t, tt.handler)
			if _, err := c.drainBeforeStop(context.Background(), op, inst); err != nil {
				t.Fatal(err)
			}
			if len(st.phases) != 1 || st.phases[0] != phaseStop {
				t.Fatalf("phases = %v, want [%s]", st.phases, phaseStop)
			}
			if !strings.Contains(logs.String(), tt.logs) {
				t.Fatalf("logs do not mention %q:\n%s", tt.logs, logs.String())
			}
		})
	}
}

func TestDrainSkippedWhenTheRuntimeIsNotRunning(t *testing.T) {
	for _, actual := range []string{"stopped", "missing"} {
		t.Run(actual, func(t *testing.T) {
			called := false
			c, st, logs := drainController(t, func(w http.ResponseWriter, _ *http.Request) {
				called = true
				_ = json.NewEncoder(w).Encode(runtimeagent.DrainResult{Settled: true, RuntimeRunning: true})
			})
			inst := sqlc.AgentInstance{
				ID: "ins_test", TenantID: "tnt_test", NodeID: pgtype.Text{String: "nod_test", Valid: true}, ActualState: actual,
			}
			op := sqlc.Operation{ID: "op_test", TenantID: "tnt_test", Type: OpRestart, Phase: phaseDrainBeforeStop}
			if _, err := c.drainBeforeStop(context.Background(), op, inst); err != nil {
				t.Fatal(err)
			}
			if called {
				t.Fatal("must not call the Runtime Agent when the node reports the container is not running")
			}
			if len(st.phases) != 1 || st.phases[0] != phaseStop {
				t.Fatalf("phases = %v, want [%s]", st.phases, phaseStop)
			}
			if !strings.Contains(logs.String(), "skip drain") {
				t.Fatalf("logs do not mention the skipped drain:\n%s", logs.String())
			}
		})
	}
}

func TestIsConfirmedPostgresRollback(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{name: "integrity constraint violation", err: &pgconn.PgError{Code: "23505"}, want: true},
		{name: "deferred integrity violation", err: &pgconn.PgError{Code: "23000"}, want: true},
		{name: "data exception", err: &pgconn.PgError{Code: "22P02"}, want: true},
		{name: "serialization failure", err: &pgconn.PgError{Code: "40001"}, want: true},
		{name: "transaction integrity rollback", err: &pgconn.PgError{Code: "40002"}, want: true},
		{name: "deadlock detected", err: &pgconn.PgError{Code: "40P01"}, want: true},
		{name: "raise exception", err: &pgconn.PgError{Code: "P0001"}, want: true},
		{name: "statement completion unknown is NOT confirmed rollback", err: &pgconn.PgError{Code: "40003"}, want: false},
		{name: "connection failure is NOT confirmed rollback", err: &pgconn.PgError{Code: "08006"}, want: false},
		{name: "admin shutdown is NOT confirmed rollback", err: &pgconn.PgError{Code: "57P01"}, want: false},
		{name: "generic context canceled is NOT confirmed rollback", err: context.Canceled, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isConfirmedPostgresRollback(tt.err); got != tt.want {
				t.Fatalf("isConfirmedPostgresRollback(%v) = %v, want %v", tt.err, got, tt.want)
			}
		})
	}
}

func TestRevokePendingSessionsSkipsRetriesWhenTunnelOffline(t *testing.T) {
	nodes := &reliabilityNodeControl{openErr: tunnel.ErrNodeOffline}
	logs := &bytes.Buffer{}
	st := &phaseStore{}
	c := NewController(Options{
		Logger:      slog.New(slog.NewTextHandler(logs, nil)),
		Store:       st,
		Nodes:       nodes,
		MaxAttempts: 3,
	})
	inst := sqlc.AgentInstance{
		ID:                   "ins_test",
		TenantID:             "tnt_test",
		TargetID:             pgtype.Text{String: "tgt_e2b", Valid: true},
		SessionRevokeVersion: 1,
	}
	op := sqlc.Operation{ID: "op_del", TenantID: "tnt_test", Type: OpDelete, Phase: phaseRevokeBeforeStop}
	n, err := c.revokePendingSessions(context.Background(), op, inst, phaseStop)
	if err != nil {
		t.Fatal(err)
	}
	if n.wait != 0 {
		t.Fatalf("expected 0 wait when tunnel is offline, got %v", n.wait)
	}
	if len(st.phases) != 1 || st.phases[0] != phaseStopWithPendingRevoke {
		t.Fatalf("phases = %v, want [%s]", st.phases, phaseStopWithPendingRevoke)
	}
}

func TestSendStopSkipsRevokePhaseWhenRuntimeKnownInactive(t *testing.T) {
	for _, actual := range []string{"stopped", "missing", "paused"} {
		t.Run(actual, func(t *testing.T) {
			c, st, _ := drainController(t, nil)
			inst := sqlc.AgentInstance{
				ID:                   "ins_test",
				TenantID:             "tnt_test",
				NodeID:               pgtype.Text{String: "nod_test", Valid: true},
				ActualState:          actual,
				SessionRevokeVersion: 2,
			}
			op := sqlc.Operation{ID: "op_del", TenantID: "tnt_test", Type: OpDelete, Phase: phaseStop}
			_, _ = c.sendStop(context.Background(), op, inst)
			if len(st.phases) == 0 || st.phases[0] == phaseRevokeBeforeStop {
				t.Fatalf("actual=%s entered %v; must skip phaseRevokeBeforeStop", actual, st.phases)
			}
		})
	}
}
