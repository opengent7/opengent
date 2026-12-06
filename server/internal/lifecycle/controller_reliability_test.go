package lifecycle

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

func TestSyncCapabilitiesReturnsBuildFailure(t *testing.T) {
	buildErr := errors.New("invalid capability bundle")
	statusServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/status" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"credential_proxy":"ready","mcp_gateway":true}`))
			return
		}
		t.Errorf("unexpected runtime push on build failure: %s", r.URL.Path)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer statusServer.Close()
	nodes := &reliabilityNodeControl{dial: func(ctx context.Context) (net.Conn, error) {
		var dialer net.Dialer
		return dialer.DialContext(ctx, "tcp", statusServer.Listener.Addr().String())
	}}
	c := reliabilityController([]sqlc.AgentInstance{
		{ID: "ins_bad", TenantID: "tnt_test", NodeID: pgtype.Text{String: "nod_test", Valid: true}},
	}, nodes)
	c.o.PlatformCert = statusServer.TLS.Certificates[0]
	c.SetCapabilitySource(func(context.Context, sqlc.AgentInstance, ConfigOptions) (*runtimeagent.Capabilities, error) {
		return nil, buildErr
	})
	if err := c.syncCapabilities(context.Background(), "tnt_test", "ins_bad"); !errors.Is(err, buildErr) {
		t.Fatalf("sync error = %v, want build error", err)
	}
}

func TestSyncCapabilitiesReturnsRuntimeFailure(t *testing.T) {
	rpcErr := errors.New("runtime unavailable")
	nodes := &reliabilityNodeControl{openErr: rpcErr}
	c := reliabilityController([]sqlc.AgentInstance{
		{ID: "ins_test", TenantID: "tnt_test", NodeID: pgtype.Text{String: "nod_test", Valid: true}},
	}, nodes)
	c.SetCapabilitySource(func(context.Context, sqlc.AgentInstance, ConfigOptions) (*runtimeagent.Capabilities, error) {
		return &runtimeagent.Capabilities{}, nil
	})

	err := c.syncCapabilities(context.Background(), "tnt_test", "ins_test")
	if !errors.Is(err, rpcErr) {
		t.Fatalf("sync error = %v, want runtime error", err)
	}
	if !reflect.DeepEqual(nodes.opened, []string{"ins_test"}) {
		t.Fatalf("runtime calls = %v, want ins_test", nodes.opened)
	}
}

func TestStopTimeoutIncludesPersistedGrace(t *testing.T) {
	c := NewController(Options{StopTimeout: 3 * time.Minute, StopGrace: time.Minute})
	for _, graceSeconds := range []int32{300, 600} {
		t.Run((time.Duration(graceSeconds) * time.Second).String(), func(t *testing.T) {
			op := sqlc.Operation{StopGraceSeconds: pgtype.Int4{Int32: graceSeconds, Valid: true}}
			want := time.Duration(graceSeconds)*time.Second + time.Minute
			if got := c.stopTimeout(op); got != want {
				t.Fatalf("stopTimeout(%ds) = %s, want %s", graceSeconds, got, want)
			}
		})
	}
}

func TestOperationWorkerTimeoutCoversRuntimeConfiguration(t *testing.T) {
	got := (&operationWorker{}).Timeout(nil)
	if got <= runtimeConfigureTimeout {
		t.Fatalf("operation worker timeout = %s, must exceed runtime configuration timeout %s", got, runtimeConfigureTimeout)
	}
	if got < 8*time.Minute {
		t.Fatalf("operation worker timeout = %s, want at least 8m", got)
	}
}

func reliabilityController(instances []sqlc.AgentInstance, nodes *reliabilityNodeControl) *Controller {
	return NewController(Options{
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Store:  reliabilityStore{db: &reliabilityDB{instances: instances}},
		Nodes:  nodes,
	})
}

type reliabilityStore struct{ db *reliabilityDB }

func (s reliabilityStore) WithScope(_ context.Context, _ store.Scope, fn func(*sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (reliabilityStore) WithScopeTx(context.Context, store.Scope, func(*sqlc.Queries, pgx.Tx) error) error {
	return errors.New("unexpected transaction")
}

type reliabilityDB struct {
	instances []sqlc.AgentInstance
	audits    [][]any
	auditErr  error
}

func (db *reliabilityDB) Exec(_ context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	if strings.Contains(query, "InsertAuditLog") {
		db.audits = append(db.audits, args)
		return pgconn.NewCommandTag("INSERT 0 1"), db.auditErr
	}
	return pgconn.CommandTag{}, errors.New("unexpected exec")
}

func (db *reliabilityDB) Query(_ context.Context, query string, _ ...any) (pgx.Rows, error) {
	if !strings.Contains(query, "ListRunningInstancesForSync") {
		return nil, errors.New("unexpected query")
	}
	return &reliabilityRows{instances: db.instances, index: -1}, nil
}

func (*reliabilityDB) QueryRow(context.Context, string, ...any) pgx.Row {
	return reliabilityRow{err: errors.New("unexpected query row")}
}

type reliabilityRow struct{ err error }

func (r reliabilityRow) Scan(...any) error { return r.err }

type reliabilityRows struct {
	instances []sqlc.AgentInstance
	index     int
	closed    bool
}

func (r *reliabilityRows) Close()                                     { r.closed = true }
func (*reliabilityRows) Err() error                                   { return nil }
func (*reliabilityRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (*reliabilityRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (*reliabilityRows) RawValues() [][]byte                          { return nil }
func (*reliabilityRows) Conn() *pgx.Conn                              { return nil }
func (*reliabilityRows) TypeMap() *pgtype.Map                         { return nil }

func (r *reliabilityRows) Next() bool {
	r.index++
	if r.index >= len(r.instances) {
		r.Close()
		return false
	}
	return true
}

func (r *reliabilityRows) Values() ([]any, error) {
	if r.index < 0 || r.index >= len(r.instances) {
		return nil, errors.New("no current row")
	}
	return reliabilityInstanceValues(r.instances[r.index]), nil
}

func (r *reliabilityRows) Scan(dest ...any) error {
	values, err := r.Values()
	if err != nil {
		return err
	}
	if len(dest) != len(values) {
		return errors.New("unexpected scan width")
	}
	for i := range dest {
		dst := reflect.ValueOf(dest[i])
		if dst.Kind() != reflect.Pointer || dst.IsNil() {
			return errors.New("scan destination is not a pointer")
		}
		dst.Elem().Set(reflect.ValueOf(values[i]))
	}
	return nil
}

func reliabilityInstanceValues(i sqlc.AgentInstance) []any {
	return []any{
		i.ID, i.TenantID, i.ProjectID, i.OwnerID, i.Name, i.State, i.DesiredState, i.TargetID, i.NodeID,
		i.InstanceClass, i.CpuMillis, i.MemoryBytes, i.DiskBytes, i.RuntimeVersionID, i.Image, i.SandboxRuntime,
		i.ActualState, i.ActualDetail, i.StatusReason, i.StatusMessage, i.DeleteAfter, i.Pinned, i.LastActiveAt,
		i.StateChangedAt, i.CreatedAt, i.UpdatedAt, i.SandboxLevel, i.KeepAwakeUntil, i.SessionRevokeVersion,
		i.ActualStateChangedAt, i.NodeRecoveryAttempts, i.NodeRecoveryNotBefore, i.TunnelCertSerial, i.SnapshotKey,
		i.ReclaimNoticeRef, i.ReclaimNoticeDay, i.ReclaimNoticeAt, i.ArchiveSnapshotID, i.ArchiveExpiresAt,
		i.PendingRuntimeVersionID, i.NextScheduledRunAt, i.DataGeneration, i.CustomImageID, i.CustomImageBuildID, i.PendingImage, i.PlatformEntry, i.ImageWarning,
		i.SessionDeadline, i.SessionCheckedAt, i.SandboxImage, i.SandboxRuntimeVersionID, i.EgressWarning, i.SessionWarnedAt, i.RebuildWarning,
		i.ModelRestartRequiredAt,
		i.AgentVersions, i.ModelPlatformRestartedAt, i.EnvironmentIDStatus, i.EnvironmentIDRunOpID, i.Revision,
		i.CapabilityRestartRequiredAt, i.CapabilityPlatformRestartedAt,
		i.DeliveredDirectMcpRunOpID, i.DeliveredDirectMcpEnvKeys, i.McpGatewayUnsupportedServers, i.CapabilitySyncRevision,
		i.RuntimeRunOpID, i.LastEnsureOpID, i.NodeFenceSeq,
	}
}

type reliabilityNodeControl struct {
	dial    func(context.Context) (net.Conn, error)
	openErr error
	opened  []string
}

func (*reliabilityNodeControl) Send(context.Context, string, *tunnelv1.ControlMessage) error {
	return errors.New("unexpected control message")
}

func (n *reliabilityNodeControl) OpenStream(ctx context.Context, _, instanceID string, _ uint32) (net.Conn, error) {
	n.opened = append(n.opened, instanceID)
	if n.dial != nil {
		return n.dial(ctx)
	}
	return nil, n.openErr
}

func TestConfigureRebuildsSnapshotAfterStaleResponse(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/status" {
			_, _ = w.Write([]byte(`{"ready":false}`))
			return
		}
		http.Error(w, "stale configuration", http.StatusConflict)
	}))
	defer server.Close()
	nodes := &reliabilityNodeControl{dial: func(ctx context.Context) (net.Conn, error) {
		var dialer net.Dialer
		return dialer.DialContext(ctx, "tcp", server.Listener.Addr().String())
	}}
	c := reliabilityController(nil, nodes)
	c.o.PlatformCert = server.TLS.Certificates[0]
	calls := 0
	c.o.Config = func(context.Context, sqlc.AgentInstance, ConfigOptions) (runtimeagent.ConfigRequest, error) {
		calls++
		return runtimeagent.ConfigRequest{Capabilities: &runtimeagent.Capabilities{Revision: int64(calls)}}, nil
	}
	inst := sqlc.AgentInstance{ID: "ins_test", TenantID: "tnt_test", NodeID: pgtype.Text{String: "nod_test", Valid: true}}
	op := sqlc.Operation{ID: "op_test", TenantID: "tnt_test"}
	next, err := c.configure(context.Background(), op, inst)
	if err != nil || next.wait == 0 {
		t.Fatalf("stale configuration should retry: next=%+v err=%v", next, err)
	}
	cfg, err := c.configFor(context.Background(), op.ID, inst, ConfigOptions{})
	if err != nil || calls != 2 || cfg.Capabilities.Revision != 2 {
		t.Fatalf("configuration was not rebuilt: calls=%d err=%v", calls, err)
	}
	c.clearConfig(op.ID)
}

func TestFirewallPauseLogsWarnOncePerOperation(t *testing.T) {
	var logs strings.Builder
	c := &Controller{o: Options{Logger: slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelInfo}))}}
	inst := sqlc.AgentInstance{ID: "ins_test", NodeID: pgtype.Text{String: "nod_test", Valid: true}}
	op := sqlc.Operation{ID: "op_test"}
	for range 3 {
		c.logStartupPaused(context.Background(), op, inst, "instance startup paused for unhealthy host firewall")
	}
	if n := strings.Count(logs.String(), "level=WARN"); n != 1 {
		t.Fatalf("pause warnings = %d, want 1:\n%s", n, logs.String())
	}
	if !c.forgetStartupPause(op.ID) || c.forgetStartupPause(op.ID) {
		t.Fatal("forgetStartupPause must report the pause exactly once")
	}
	c.logStartupPaused(context.Background(), op, inst, "instance startup paused for unhealthy host firewall")
	if n := strings.Count(logs.String(), "level=WARN"); n != 2 {
		t.Fatalf("a new pause after recovery must warn again; warnings = %d", n)
	}
}

func TestSyncCapabilitiesAuditsRemovals(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusInternalServerError} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.URL.Path == "/v1/status" {
					_, _ = w.Write([]byte(`{"credential_proxy":"ready","mcp_gateway":true}`))
					return
				}
				w.WriteHeader(status)
				_, _ = w.Write([]byte(`{"removed":["claude-code skill personal","codex mcp local"]}`))
			}))
			defer server.Close()
			nodes := &reliabilityNodeControl{dial: func(ctx context.Context) (net.Conn, error) {
				var dialer net.Dialer
				return dialer.DialContext(ctx, "tcp", server.Listener.Addr().String())
			}}
			c := reliabilityController([]sqlc.AgentInstance{
				{
					ID: "ins_test", TenantID: "tnt_test", NodeID: pgtype.Text{String: "nod_test", Valid: true},
					EnvironmentIDRunOpID:      pgtype.Text{String: "op_boot_1", Valid: true},
					DeliveredDirectMcpRunOpID: pgtype.Text{String: "op_boot_1", Valid: true},
				},
			}, nodes)
			c.o.PlatformCert = server.TLS.Certificates[0]
			c.o.Audit = audit.NewRecorder(clock.Real{})
			c.SetCapabilitySource(func(context.Context, sqlc.AgentInstance, ConfigOptions) (*runtimeagent.Capabilities, error) {
				return &runtimeagent.Capabilities{ManagedOnly: true}, nil
			})
			err := c.syncCapabilities(context.Background(), "tnt_test", "ins_test")
			if (err != nil) != (status != http.StatusOK) {
				t.Fatalf("sync error = %v for HTTP status %d", err, status)
			}
			db := c.o.Store.(reliabilityStore).db
			if len(db.audits) != 1 {
				t.Fatalf("audits = %d, want 1", len(db.audits))
			}
			args := db.audits[0]
			if args[1] != (pgtype.Text{String: "tnt_test", Valid: true}) || args[2] != audit.ActorSystem ||
				args[7] != "removeUnmanagedCapabilities" || args[8] != "instance" || args[9] != "ins_test" {
				t.Fatalf("incorrect removal audit: %v", args)
			}
			var params struct {
				Removed []string `json:"removed"`
				Count   int      `json:"count"`
			}
			if err := json.Unmarshal(args[10].([]byte), &params); err != nil {
				t.Fatal(err)
			}
			if params.Count != 2 || !reflect.DeepEqual(params.Removed, []string{"claude-code skill personal", "codex mcp local"}) {
				t.Fatalf("incorrect removal params: %+v", params)
			}
		})
	}
}

func TestAuditRemovedCapabilitiesPropagatesFailure(t *testing.T) {
	writeErr := errors.New("audit unavailable")
	db := &reliabilityDB{auditErr: writeErr}
	c := NewController(Options{Store: reliabilityStore{db: db}, Audit: audit.NewRecorder(clock.Real{})})
	inst := sqlc.AgentInstance{ID: "ins_test", TenantID: "tnt_test"}
	if err := c.auditRemovedCapabilities(context.Background(), inst, nil); err != nil || len(db.audits) != 0 {
		t.Fatalf("empty removal result wrote audit: err=%v audits=%d", err, len(db.audits))
	}
	if err := c.auditRemovedCapabilities(context.Background(), inst, []string{"codex mcp personal"}); !errors.Is(err, writeErr) {
		t.Fatalf("audit error = %v, want %v", err, writeErr)
	}
}

func TestConfigureAuditsRemovalsBeforeRetry(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/status" {
			_, _ = w.Write([]byte(`{"ready":false}`))
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"removed":["codex mcp personal"]}`))
	}))
	defer server.Close()
	nodes := &reliabilityNodeControl{dial: func(ctx context.Context) (net.Conn, error) {
		var dialer net.Dialer
		return dialer.DialContext(ctx, "tcp", server.Listener.Addr().String())
	}}
	c := reliabilityController(nil, nodes)
	c.o.PlatformCert = server.TLS.Certificates[0]
	c.o.Audit = audit.NewRecorder(clock.Real{})
	c.o.Config = func(context.Context, sqlc.AgentInstance, ConfigOptions) (runtimeagent.ConfigRequest, error) {
		return runtimeagent.ConfigRequest{Capabilities: &runtimeagent.Capabilities{ManagedOnly: true}}, nil
	}
	inst := sqlc.AgentInstance{ID: "ins_test", TenantID: "tnt_test", NodeID: pgtype.Text{String: "nod_test", Valid: true}}
	op := sqlc.Operation{ID: "op_test", TenantID: "tnt_test", PhaseStartedAt: pgtype.Timestamptz{Time: timeNow(), Valid: true}}
	result, err := c.configure(context.Background(), op, inst)
	if err != nil || result.wait == 0 {
		t.Fatalf("failed configuration must retry: result=%+v err=%v", result, err)
	}
	db := c.o.Store.(reliabilityStore).db
	if len(db.audits) != 1 || db.audits[0][7] != "removeUnmanagedCapabilities" {
		t.Fatalf("partial startup removal was not audited: %v", db.audits)
	}
	c.clearConfig(op.ID)
}

// TestSyncCapabilitiesPushesGatewayModels 覆盖路由组变更的热更新：能力同步后向支持模型网关的 Runtime 推送模型网关条目；
// Runtime 不支持模型网关、实例模型不来自网关或旧版 Runtime Agent（没有 PUT /v1/models）时不推送也不报错。
func TestSyncCapabilitiesPushesGatewayModels(t *testing.T) {
	entries := runtimeagent.ModelsRequest{ModelProviders: []adapter.ModelProvider{
		{Gateway: adapter.GatewayAnthropic, Type: adapter.GatewayType(adapter.GatewayAnthropic), Models: []adapter.Model{{Slug: "route-a"}}},
	}}
	cases := []struct {
		name         string
		status       string
		fromGateway  bool
		modelsStatus int
		wantPush     bool
	}{
		{"gateway runtime", `{"credential_proxy":"ready","model_gateway":true}`, true, http.StatusOK, true},
		{"old runtime agent", `{"credential_proxy":"ready","model_gateway":true}`, true, http.StatusNotFound, true},
		{"runtime without gateway", `{"credential_proxy":"ready"}`, true, http.StatusOK, false},
		{"provider mode", `{"credential_proxy":"ready","model_gateway":true}`, false, http.StatusOK, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var pushed []runtimeagent.ModelsRequest
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/v1/capabilities":
					_, _ = w.Write([]byte(`{}`))
				case "/v1/status":
					_, _ = w.Write([]byte(tc.status))
				case "/v1/models":
					var body runtimeagent.ModelsRequest
					_ = json.NewDecoder(r.Body).Decode(&body)
					pushed = append(pushed, body)
					w.WriteHeader(tc.modelsStatus)
					_, _ = w.Write([]byte(`{"restart_required":false}`))
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer server.Close()
			nodes := &reliabilityNodeControl{dial: func(ctx context.Context) (net.Conn, error) {
				var dialer net.Dialer
				return dialer.DialContext(ctx, "tcp", server.Listener.Addr().String())
			}}
			c := reliabilityController([]sqlc.AgentInstance{
				{
					ID: "ins_test", TenantID: "tnt_test", NodeID: pgtype.Text{String: "nod_test", Valid: true},
					EnvironmentIDRunOpID:      pgtype.Text{String: "op_boot_1", Valid: true},
					DeliveredDirectMcpRunOpID: pgtype.Text{String: "op_boot_1", Valid: true},
				},
			}, nodes)
			c.o.PlatformCert = server.TLS.Certificates[0]
			c.SetCapabilitySource(func(context.Context, sqlc.AgentInstance, ConfigOptions) (*runtimeagent.Capabilities, error) {
				return &runtimeagent.Capabilities{}, nil
			})
			c.SetModelSource(func(_ context.Context, _ sqlc.AgentInstance, opts ConfigOptions) (runtimeagent.ModelsRequest, bool, error) {
				if !opts.Substitute || !opts.ModelGateway {
					t.Fatalf("model source called with %+v", opts)
				}
				return entries, tc.fromGateway, nil
			})
			if err := c.syncCapabilities(context.Background(), "tnt_test", "ins_test"); err != nil {
				t.Fatalf("sync: %v", err)
			}
			if tc.wantPush != (len(pushed) == 1) {
				t.Fatalf("pushed %v, want push %v", pushed, tc.wantPush)
			}
			if tc.wantPush && !reflect.DeepEqual(pushed[0], entries) {
				t.Fatalf("pushed %+v, want %+v", pushed[0], entries)
			}
		})
	}
}

func TestSyncCapabilitiesIgnoresStaleSyncAndPreservesRestartMarker(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/status":
			_, _ = w.Write([]byte(`{"credential_proxy":"ready","mcp_gateway":true}`))
		case "/v1/capabilities":
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"error":"stale runtime capabilities"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	nodes := &reliabilityNodeControl{dial: func(ctx context.Context) (net.Conn, error) {
		var dialer net.Dialer
		return dialer.DialContext(ctx, "tcp", server.Listener.Addr().String())
	}}
	// reliabilityDB 对未匹配的 UPDATE/Clear 会直接报错，因此若误调 ClearInstanceCapabilityRestartRequired 会立即失败。
	c := reliabilityController([]sqlc.AgentInstance{
		{
			ID:                          "ins_stale",
			TenantID:                    "tnt_test",
			NodeID:                      pgtype.Text{String: "nod_test", Valid: true},
			CapabilityRestartRequiredAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
		},
	}, nodes)
	c.o.PlatformCert = server.TLS.Certificates[0]
	c.SetCapabilitySource(func(context.Context, sqlc.AgentInstance, ConfigOptions) (*runtimeagent.Capabilities, error) {
		return &runtimeagent.Capabilities{Revision: 1}, nil
	})
	if err := c.syncCapabilities(context.Background(), "tnt_test", "ins_stale"); err != nil {
		t.Fatalf("stale capability sync must be ignored cleanly without clearing restart marker, got: %v", err)
	}
}

func TestDirectSecretMCPEnvKeysAndStaleDetection(t *testing.T) {
	caps := &runtimeagent.Capabilities{
		MCP: []runtimeagent.MCPPayload{
			{
				ID: "mcp_direct_secret", Name: "linear", Kind: "remote",
				Headers: []runtimeagent.MCPValue{
					{Name: "Authorization", Value: "secret-a", Secret: true, SecretRef: "sec_1@100"},
					{Name: "X-Team-Key", Value: "secret-b", Secret: true, SecretRef: "sec_2@100"},
				},
			},
			{ID: "mcp_direct_literal", Name: "plain", Kind: "remote", Headers: []runtimeagent.MCPValue{{Name: "X-Mode", Value: "plain", Secret: false}}},
			{ID: "mcp_gateway", Name: "gw", Kind: "remote", GatewayProxy: true, Headers: []runtimeagent.MCPValue{{Name: "Authorization", Value: "ignored", Secret: true}}},
			{ID: "mcp_stdio", Name: "local", Kind: "stdio", Env: []runtimeagent.MCPValue{{Name: "TOK", Value: "secret", Secret: true}}},
		},
	}
	got := directSecretMCPEnvKeys(caps)
	want := []string{
		"mcp_direct_secret:OG_MCP_LINEAR_AUTHORIZATION:sec_1@100",
		"mcp_direct_secret:OG_MCP_LINEAR_X_TEAM_KEY:sec_2@100",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("directSecretMCPEnvKeys = %v, want %v", got, want)
	}
	if empty := directSecretMCPEnvKeys(nil); empty == nil || len(empty) != 0 {
		t.Fatalf("directSecretMCPEnvKeys(nil) = %#v, want non-nil empty slice", empty)
	}
	// 交付快照绑定具体启动轮次：run_op_id 匹配为已跟踪；升级前 NULL 或回滚后旧控制面重启（run_op_id 不匹配）均为未跟踪。
	if !directMCPDeliveryTracked(sqlc.AgentInstance{
		EnvironmentIDRunOpID:      pgtype.Text{String: "op_2", Valid: true},
		DeliveredDirectMcpRunOpID: pgtype.Text{String: "op_2", Valid: true},
	}) {
		t.Fatal("matching run_op_id must be tracked")
	}
	if directMCPDeliveryTracked(sqlc.AgentInstance{
		EnvironmentIDRunOpID: pgtype.Text{String: "op_2", Valid: true},
	}) {
		t.Fatal("NULL delivered_direct_mcp_run_op_id (pre-upgrade) must be untracked")
	}
	if directMCPDeliveryTracked(sqlc.AgentInstance{
		EnvironmentIDRunOpID:      pgtype.Text{String: "op_3", Valid: true},
		DeliveredDirectMcpRunOpID: pgtype.Text{String: "op_2", Valid: true},
	}) {
		t.Fatal("mismatched run_op_id (post-rollback restart by old worker) must be untracked")
	}
	// environment_id_rollout complete 将 environment_id_run_op_id 重置为 erun_* 但不重启 T3：
	// runtimeRunOpID 必须保持原 op_2 且继续处于已跟踪状态（D-126）。
	rolloutInst := sqlc.AgentInstance{
		EnvironmentIDRunOpID:      pgtype.Text{String: "erun_01j9z3k6x8q2w5e7r9t1y3u5i7", Valid: true},
		DeliveredDirectMcpRunOpID: pgtype.Text{String: "op_2", Valid: true},
		RuntimeRunOpID:            pgtype.Text{String: "op_2", Valid: true},
	}
	if got := runtimeRunOpID(rolloutInst); got != "op_2" || !directMCPDeliveryTracked(rolloutInst) {
		t.Fatalf("environment_id_rollout erun_* must keep runtimeRunOpID=op_2 and tracked=true, got %q", got)
	}
	// 未跟踪的旧实例（delivered_direct_mcp_run_op_id 为空或滞后）只要已知当前 T3 启动操作（runtime_run_op_id=op_3），
	// 仍必须返回 tracked=false 且保留可核验的 runtimeRunOpID=op_3 以便空闲后完成一次性清理重启（P1 回归）。
	untrackedWithBoot := sqlc.AgentInstance{
		EnvironmentIDRunOpID:      pgtype.Text{String: "op_3", Valid: true},
		DeliveredDirectMcpRunOpID: pgtype.Text{String: "op_stale", Valid: true},
		RuntimeRunOpID:            pgtype.Text{String: "op_3", Valid: true},
	}
	if got := runtimeRunOpID(untrackedWithBoot); got != "op_3" || directMCPDeliveryTracked(untrackedWithBoot) {
		t.Fatalf("untracked instance with known boot op must have runtimeRunOpID=op_3 and tracked=false, got %q", got)
	}
	// 完全未知轮次（迁移前已处 erun_* 且 runtime_run_op_id 为空）：runtimeRunOpID 为空，且旧 erun_* 快照绝不得匹配旧控制面重启后的新 op_* 行（P2 回归）。
	unknownErunSnap := sqlc.AgentInstance{
		EnvironmentIDRunOpID: pgtype.Text{String: "erun_01j9z3k6x8q2w5e7r9t1y3u5i7", Valid: true},
	}
	oldCPRestartedCur := sqlc.AgentInstance{
		EnvironmentIDRunOpID: pgtype.Text{String: "op_old_cp_reboot_4", Valid: true},
		RuntimeRunOpID:       pgtype.Text{String: "op_old_cp_reboot_4", Valid: true},
	}
	if got := runtimeRunOpID(unknownErunSnap); got != "" {
		t.Fatalf("unknown erun_* instance must return empty runtimeRunOpID, got %q", got)
	}
	if sameCapabilityRunRound(oldCPRestartedCur, unknownErunSnap) {
		t.Fatal("stale untracked erun_* snapshot must NOT match post-restart op_* row")
	}
	// 即使两侧均无 runtime_run_op_id，不同 environment_id_run_op_id 也绝不得被视作同一轮次。
	if sameCapabilityRunRound(
		sqlc.AgentInstance{EnvironmentIDRunOpID: pgtype.Text{String: "op_old_cp_reboot_4", Valid: true}},
		unknownErunSnap,
	) {
		t.Fatal("mismatched untracked erun_* vs op_* must NOT match")
	}
	// 已跟踪实例在同一 runtime_run_op_id 下可安全跨 environment_id_rollout（op_2 -> erun_*）。
	if !sameCapabilityRunRound(
		rolloutInst,
		sqlc.AgentInstance{EnvironmentIDRunOpID: pgtype.Text{String: "op_2", Valid: true}, DeliveredDirectMcpRunOpID: pgtype.Text{String: "op_2", Valid: true}, RuntimeRunOpID: pgtype.Text{String: "op_2", Valid: true}},
	) {
		t.Fatal("tracked instance with identical runtime_run_op_id must stay in same run round across erun_* rollout")
	}
	// 干净旧版实例（tracked=true 且 delivered 为空）即使存在被跳过的 Gateway MCP 也不得触发重启。
	if hasStaleDirectMCP(true, []string{}, []string{}, true) {
		t.Fatal("clean tracked legacy instance with no delivered direct MCPs must not report stale direct MCP")
	}
	// 升级前已运行或回滚后重启的旧版实例（tracked=false）无论是否存在被跳过的 Gateway MCP，均须触发一次清理（覆盖仅移除单个直连密钥头场景）。
	if !hasStaleDirectMCP(false, nil, []string{}, true) {
		t.Fatal("untracked pre-upgrade/rolled-back legacy instance must require one-time cleanup even without skipped gateway MCP")
	}
	// 现代 Runtime（legacyRuntime=false）由 og-init 自身精确比对 runEnv 上报 restart_required，不因 untracked 误重启。
	if hasStaleDirectMCP(false, nil, []string{}, false) {
		t.Fatal("modern runtime must rely on runtimeagent restart_required rather than untracked fallback")
	}
	// 仅移除同一 MCP 两个密钥请求头之一时必须识别残留旧凭据。
	partial := []string{"mcp_direct_secret:OG_MCP_LINEAR_AUTHORIZATION:sec_1@100"}
	if !hasStaleDirectMCP(true, want, partial, false) {
		t.Fatal("removing one of two secret headers on the same direct MCP must report stale direct MCP")
	}
	// 轮换密钥值版本号时同样必须识别残留旧凭据。
	rotated := []string{
		"mcp_direct_secret:OG_MCP_LINEAR_AUTHORIZATION:sec_1@200",
		"mcp_direct_secret:OG_MCP_LINEAR_X_TEAM_KEY:sec_2@100",
	}
	if !hasStaleDirectMCP(true, want, rotated, false) {
		t.Fatal("rotating a direct MCP secret value_version must report stale direct MCP")
	}
	// 未变化时不报告残留。
	if hasStaleDirectMCP(true, want, want, false) {
		t.Fatal("unchanged direct secret headers must not report stale")
	}
}
