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
)

// phaseStore 记录 SetOperationPhase 写入的阶段；其他查询一律报错。
type phaseStore struct{ phases []string }

func (s *phaseStore) WithScope(context.Context, store.Scope, func(*sqlc.Queries) error) error {
	return errors.New("unexpected scope")
}

func (s *phaseStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	return fn(sqlc.New(s), nil)
}

func (*phaseStore) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, errors.New("unexpected exec")
}

func (*phaseStore) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, errors.New("unexpected query")
}

func (s *phaseStore) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	if !strings.Contains(query, "SetOperationPhase") || len(args) == 0 {
		return reliabilityRow{err: errors.New("unexpected query row")}
	}
	phase, _ := args[0].(string)
	s.phases = append(s.phases, phase)
	return reliabilityRow{}
}

// drainController 返回一个控制器：Runtime Agent 的控制端口由 handler 模拟（handler 为 nil 时不可达）。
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
			// 待吊销的会话在停止阶段处理（sendStop），排空总是第一步。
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
			// 无论排空结果如何都继续停止。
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
