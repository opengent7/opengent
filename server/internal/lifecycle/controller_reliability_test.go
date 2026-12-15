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
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/i18n"
	"github.com/opengent7/opengent/server/internal/notify"
	"github.com/opengent7/opengent/server/internal/oginit"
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

func (s reliabilityStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	if !s.db.allowTx {
		return errors.New("unexpected transaction")
	}
	s.db.txCalls++
	return fn(sqlc.New(s.db), nil)
}

type reliabilityDB struct {
	instances             []sqlc.AgentInstance
	audits                [][]any
	auditErr              error
	notifications         [][]any
	users                 map[string]sqlc.User
	tenantAdmins          []sqlc.ListTenantAdminContactsRow
	allowTx               bool
	txCalls               int
	lockedInst            *sqlc.AgentInstance
	markedModelRestart    int
	createdOpTypes        []string
	updatedInstanceStates []string
}

func (db *reliabilityDB) Exec(_ context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	if strings.Contains(query, "InsertAuditLog") {
		if db.auditErr != nil {
			return pgconn.CommandTag{}, db.auditErr
		}
		db.audits = append(db.audits, args)
		return pgconn.NewCommandTag("INSERT 0 1"), nil
	}
	if strings.Contains(query, "CreateNotification") {
		db.notifications = append(db.notifications, args)
		return pgconn.NewCommandTag("INSERT 0 1"), nil
	}
	if strings.Contains(query, "EmitInstanceEvent") {
		return pgconn.NewCommandTag("INSERT 0 1"), nil
	}
	return pgconn.CommandTag{}, errors.New("unexpected exec")
}

func (db *reliabilityDB) Query(_ context.Context, query string, _ ...any) (pgx.Rows, error) {
	if strings.Contains(query, "ListTenantAdminContacts") {
		return &reliabilityAdminRows{admins: db.tenantAdmins, index: -1}, nil
	}
	if !strings.Contains(query, "ListRunningInstancesForSync") {
		return nil, errors.New("unexpected query")
	}
	return &reliabilityRows{instances: db.instances, index: -1}, nil
}

func (db *reliabilityDB) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	if strings.Contains(query, "GetUser") && len(args) > 0 {
		if id, ok := args[0].(string); ok {
			if u, found := db.users[id]; found {
				return reliabilityUserRow{user: u}
			}
			return reliabilityRow{err: pgx.ErrNoRows}
		}
	}
	if strings.Contains(query, "LockInstance") {
		if db.lockedInst != nil {
			return reliabilityInstanceRow{inst: *db.lockedInst}
		}
		return reliabilityRow{err: pgx.ErrNoRows}
	}
	if strings.Contains(query, "MarkInstanceModelRestartRequired") {
		db.markedModelRestart++
		return reliabilityInt32Row{v: 1}
	}
	if strings.Contains(query, "GetActiveOperation") || strings.Contains(query, "GetInstanceRecovery") {
		return reliabilityRow{err: pgx.ErrNoRows}
	}
	if strings.Contains(query, "CreateOperation") {
		if len(args) >= 5 {
			if opType, ok := args[4].(string); ok {
				db.createdOpTypes = append(db.createdOpTypes, opType)
			}
		}
		return reliabilityOperationRow{op: sqlc.Operation{ID: "op_sec_restart"}}
	}
	if strings.Contains(query, "UpdateInstanceState") && db.lockedInst != nil {
		next := *db.lockedInst
		if len(args) >= 3 {
			if state, ok := args[2].(string); ok {
				next.State = state
				db.updatedInstanceStates = append(db.updatedInstanceStates, state)
			}
		}
		return reliabilityInstanceRow{inst: next}
	}
	return reliabilityRow{err: errors.New("unexpected query row")}
}

type reliabilityInt32Row struct{ v int32 }

func (r reliabilityInt32Row) Scan(dest ...any) error {
	if len(dest) != 1 {
		return errors.New("unexpected int32 scan width")
	}
	p, ok := dest[0].(*int32)
	if !ok {
		return errors.New("destination is not *int32")
	}
	*p = r.v
	return nil
}

type reliabilityInstanceRow struct{ inst sqlc.AgentInstance }

func (r reliabilityInstanceRow) Scan(dest ...any) error {
	values := reliabilityInstanceValues(r.inst)
	if len(dest) != len(values) {
		return errors.New("unexpected instance scan width")
	}
	for i := range dest {
		reflect.ValueOf(dest[i]).Elem().Set(reflect.ValueOf(values[i]))
	}
	return nil
}

type reliabilityOperationRow struct{ op sqlc.Operation }

func (r reliabilityOperationRow) Scan(dest ...any) error {
	v := reflect.ValueOf(r.op)
	if len(dest) != v.NumField() {
		return errors.New("unexpected operation scan width")
	}
	for i := range dest {
		reflect.ValueOf(dest[i]).Elem().Set(v.Field(i))
	}
	return nil
}

type reliabilityUserRow struct{ user sqlc.User }

func (r reliabilityUserRow) Scan(dest ...any) error {
	values := []any{
		r.user.ID, r.user.Email, r.user.Name, r.user.PasswordHash, r.user.Status,
		r.user.IsSuperAdmin, r.user.MustChangePassword, r.user.Locale, r.user.Timezone, r.user.Preferences,
		r.user.LastTenantID, r.user.LastLoginAt, r.user.CreatedAt, r.user.UpdatedAt,
		r.user.FailedLoginCount, r.user.LockedUntil, r.user.PasswordChangedAt, r.user.PreferencesUpdatedAt, r.user.Kind,
	}
	if len(dest) != len(values) {
		return errors.New("unexpected user scan width")
	}
	for i := range dest {
		reflect.ValueOf(dest[i]).Elem().Set(reflect.ValueOf(values[i]))
	}
	return nil
}

type reliabilityAdminRows struct {
	admins []sqlc.ListTenantAdminContactsRow
	index  int
	closed bool
}

func (r *reliabilityAdminRows) Close()                                     { r.closed = true }
func (*reliabilityAdminRows) Err() error                                   { return nil }
func (*reliabilityAdminRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (*reliabilityAdminRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (*reliabilityAdminRows) RawValues() [][]byte                          { return nil }
func (*reliabilityAdminRows) Conn() *pgx.Conn                              { return nil }
func (*reliabilityAdminRows) TypeMap() *pgtype.Map                         { return nil }
func (r *reliabilityAdminRows) Next() bool {
	r.index++
	if r.index >= len(r.admins) {
		r.Close()
		return false
	}
	return true
}

func (r *reliabilityAdminRows) Values() ([]any, error) {
	if r.index < 0 || r.index >= len(r.admins) {
		return nil, errors.New("no current admin row")
	}
	a := r.admins[r.index]
	return []any{a.ID, a.Email, a.Locale}, nil
}

func (r *reliabilityAdminRows) Scan(dest ...any) error {
	values, err := r.Values()
	if err != nil {
		return err
	}
	for i := range dest {
		reflect.ValueOf(dest[i]).Elem().Set(reflect.ValueOf(values[i]))
	}
	return nil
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
		i.RuntimeRunOpID, i.LastEnsureOpID, i.DataClass, i.ResolvedAgentVersions,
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

func TestAuditScrubbedSubscriptionsRecordsAuditAndNotifiesOwnerAndAdmins(t *testing.T) {
	tr, err := i18n.New()
	if err != nil {
		t.Fatal(err)
	}
	db := &reliabilityDB{
		users: map[string]sqlc.User{
			"usr_owner": {ID: "usr_owner", Locale: pgtype.Text{String: "en-US", Valid: true}},
		},
		tenantAdmins: []sqlc.ListTenantAdminContactsRow{
			{ID: "usr_owner", Email: "owner@example.com", Locale: pgtype.Text{String: "en-US", Valid: true}},
			{ID: "usr_admin", Email: "admin@example.com", Locale: pgtype.Text{String: "zh-CN", Valid: true}},
		},
	}
	c := NewController(Options{
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Store:  reliabilityStore{db: db},
		Audit:  audit.NewRecorder(clock.Real{}),
	})
	c.SetNotifier(notify.New(nil, tr, "https://opengent.example.com"))
	inst := sqlc.AgentInstance{ID: "ins_sub", TenantID: "tnt_test", OwnerID: "usr_owner", Name: "dev-box"}

	if err := c.auditScrubbedSubscriptions(context.Background(), inst, nil); err != nil || len(db.audits) != 0 {
		t.Fatalf("empty scrub must be a no-op: err=%v audits=%d", err, len(db.audits))
	}
	if err := c.auditScrubbedSubscriptions(context.Background(), inst, []string{".codex/auth.json", ".claude/.credentials.json", ".codex/auth.json"}); err != nil {
		t.Fatalf("auditScrubbedSubscriptions error: %v", err)
	}
	if len(db.audits) != 1 {
		t.Fatalf("audits = %d, want 1", len(db.audits))
	}
	args := db.audits[0]
	if args[7] != "scrubPersonalSubscriptionCredentials" || args[8] != "instance" || args[9] != "ins_sub" {
		t.Fatalf("unexpected audit entry: %v", args)
	}
	var params struct {
		Files []string `json:"files"`
		Count int      `json:"count"`
	}
	if err := json.Unmarshal(args[10].([]byte), &params); err != nil {
		t.Fatal(err)
	}
	if params.Count != 2 || !reflect.DeepEqual(params.Files, []string{".claude/.credentials.json", ".codex/auth.json"}) {
		t.Fatalf("audit params = %+v, want sorted deduplicated relative paths", params)
	}
	// Owner (en-US) + non-owner tenant admin (zh-CN) -> exactly 2 notifications (owner-admin deduplicated).
	if len(db.notifications) != 2 {
		t.Fatalf("notifications = %d, want 2 (owner + distinct tenant admin)", len(db.notifications))
	}
	if db.notifications[0][1] != "usr_owner" || db.notifications[0][3] != "instance.personal_subscription_scrubbed" {
		t.Fatalf("owner notification = %v", db.notifications[0])
	}
	if db.notifications[1][1] != "usr_admin" || db.notifications[1][3] != "instance.personal_subscription_scrubbed" {
		t.Fatalf("admin notification = %v", db.notifications[1])
	}
}

func TestConfigureAndPushModelsAuditScrubbedSubscriptions(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/status":
			_, _ = w.Write([]byte(`{"ready":false}`))
		case "/v1/config":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"scrubbed_subscriptions":[".claude/.credentials.json"]}`))
		case "/v1/models":
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = w.Write([]byte(`{"restart_required":true,"security_restart_required":true,"scrubbed_subscriptions":[".codex/auth.json"],"error":"partial"}`))
		}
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
		return runtimeagent.ConfigRequest{}, nil
	}
	c.SetModelSource(func(context.Context, sqlc.AgentInstance, ConfigOptions) (runtimeagent.ModelsRequest, bool, error) {
		return runtimeagent.ModelsRequest{ModelProviders: []adapter.ModelProvider{{Gateway: adapter.GatewayAnthropic}}}, true, nil
	})
	inst := sqlc.AgentInstance{
		ID: "ins_sub", TenantID: "tnt_test", State: string(domain.StateRunning),
		NodeID: pgtype.Text{String: "nod_test", Valid: true},
	}
	db := c.o.Store.(reliabilityStore).db
	db.allowTx = true
	db.lockedInst = &inst
	op := sqlc.Operation{ID: "op_sub", TenantID: "tnt_test", PhaseStartedAt: pgtype.Timestamptz{Time: timeNow(), Valid: true}}

	if _, err := c.configure(context.Background(), op, inst); err != nil {
		t.Fatalf("configure should retry after auditing partial scrub, got err=%v", err)
	}
	c.clearConfig(op.ID)
	err := c.pushModelsWithOptions(context.Background(), inst, ConfigOptions{ModelGateway: true})
	if err == nil {
		t.Fatal("pushModelsWithOptions should surface partial 422 error after auditing scrub")
	}
	var statusErr *runtimeagent.StatusError
	if !errors.As(err, &statusErr) || statusErr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected joined HTTP 422 StatusError, got %v", err)
	}
	if !errors.Is(err, ErrQueueNotStarted) {
		t.Fatalf("expected SecurityRestartRequired on HTTP 422 to enter handleModelRestart -> Begin(OpRestart), got err=%v", err)
	}
	if db.markedModelRestart != 1 || !reflect.DeepEqual(db.createdOpTypes, []string{OpRestart}) {
		t.Fatalf("expected security restart to mark restart and begin OpRestart, got marked=%d ops=%v", db.markedModelRestart, db.createdOpTypes)
	}
	if len(db.audits) != 2 || db.audits[0][7] != "scrubPersonalSubscriptionCredentials" || db.audits[1][7] != "scrubPersonalSubscriptionCredentials" {
		t.Fatalf("expected 2 scrubPersonalSubscriptionCredentials audits, got %v", db.audits)
	}
}

func TestPushModelsSecurityRestartRunsEvenWhenAuditFailsAndRetainsPendingAudit(t *testing.T) {
	attempts := 0
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/models" {
			attempts++
			if attempts == 1 {
				_, _ = w.Write([]byte(`{"restart_required":true,"security_restart_required":true,"scrubbed_subscriptions":[".claude/.credentials.json"]}`))
				return
			}
			// On retry the file is already deleted from disk, so Runtime reports empty scrubbed_subscriptions.
			_, _ = w.Write([]byte(`{"restart_required":false,"security_restart_required":false}`))
		}
	}))
	defer server.Close()
	nodes := &reliabilityNodeControl{dial: func(ctx context.Context) (net.Conn, error) {
		var dialer net.Dialer
		return dialer.DialContext(ctx, "tcp", server.Listener.Addr().String())
	}}
	inst := sqlc.AgentInstance{
		ID: "ins_sec", TenantID: "tnt_test", State: string(domain.StateRunning),
		NodeID: pgtype.Text{String: "nod_test", Valid: true},
	}
	c := reliabilityController(nil, nodes)
	c.o.PlatformCert = server.TLS.Certificates[0]
	c.o.Audit = audit.NewRecorder(clock.Real{})
	c.SetModelSource(func(context.Context, sqlc.AgentInstance, ConfigOptions) (runtimeagent.ModelsRequest, bool, error) {
		return runtimeagent.ModelsRequest{ModelProviders: []adapter.ModelProvider{{Gateway: adapter.GatewayAnthropic}}}, true, nil
	})
	db := c.o.Store.(reliabilityStore).db
	db.allowTx = true
	db.lockedInst = &inst
	db.auditErr = errors.New("transient pg write failure")

	// Attempt 1: audit fails, yet SecurityRestartRequired STILL triggers handleModelRestart.
	err := c.pushModelsWithOptions(context.Background(), inst, ConfigOptions{ModelGateway: true})
	if err == nil || !errors.Is(err, db.auditErr) || !errors.Is(err, ErrQueueNotStarted) {
		t.Fatalf("expected joined audit error and security restart attempt, got %v", err)
	}
	if db.markedModelRestart != 1 || !reflect.DeepEqual(db.createdOpTypes, []string{OpRestart}) {
		t.Fatalf("expected security restart despite audit failure, got marked=%d ops=%v", db.markedModelRestart, db.createdOpTypes)
	}
	if len(db.audits) != 0 {
		t.Fatalf("failed audit must not be recorded yet, got %d", len(db.audits))
	}

	// Attempt 2: DB recovers; Runtime reports empty scrubbed list, yet retained pending audit flushes cleanly.
	db.auditErr = nil
	if err := c.pushModelsWithOptions(context.Background(), inst, ConfigOptions{ModelGateway: true}); err != nil {
		t.Fatalf("retry after DB recovery should succeed, got %v", err)
	}
	if len(db.audits) != 1 || db.audits[0][7] != "scrubPersonalSubscriptionCredentials" {
		t.Fatalf("expected retained scrub audit to flush on retry, got %v", db.audits)
	}
}

// pgTxSimStore 模拟 PostgreSQL 严格事务中止语义：单个 WithScope 事务内任一 SQL 出错会中止并回滚该事务内此前所有写入。
type pgTxSimStore struct {
	mu             sync.Mutex
	users          map[string]sqlc.User
	tenantAdmins   []sqlc.ListTenantAdminContactsRow
	failAudit      bool
	failNotifUsers map[string]error
	audits         [][]any
	notifications  [][]any
	onAuditInsert  func()
}

func (s *pgTxSimStore) WithScope(_ context.Context, _ store.Scope, fn func(*sqlc.Queries) error) error {
	txDB := &pgTxSimDB{store: s}
	err := fn(sqlc.New(txDB))
	if err != nil || txDB.aborted {
		// 模拟 PostgreSQL 事务中止回滚：丢弃本事务全部未提交写入。
		if err == nil && txDB.aborted {
			return errors.New("SQLSTATE 25P02: current transaction is aborted")
		}
		return err
	}
	s.mu.Lock()
	s.audits = append(s.audits, txDB.stagedAudits...)
	s.notifications = append(s.notifications, txDB.stagedNotifications...)
	s.mu.Unlock()
	return nil
}

func (*pgTxSimStore) WithScopeTx(context.Context, store.Scope, func(*sqlc.Queries, pgx.Tx) error) error {
	return errors.New("unexpected transaction")
}

type pgTxSimDB struct {
	store               *pgTxSimStore
	aborted             bool
	stagedAudits        [][]any
	stagedNotifications [][]any
}

func (db *pgTxSimDB) Exec(_ context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	if db.aborted {
		return pgconn.CommandTag{}, errors.New("SQLSTATE 25P02: current transaction is aborted")
	}
	if strings.Contains(query, "InsertAuditLog") {
		db.store.mu.Lock()
		hook := db.store.onAuditInsert
		failAudit := db.store.failAudit
		db.store.mu.Unlock()
		if hook != nil {
			hook()
		}
		if failAudit {
			db.aborted = true
			return pgconn.CommandTag{}, errors.New("simulated audit insert failure")
		}
		db.stagedAudits = append(db.stagedAudits, args)
		return pgconn.NewCommandTag("INSERT 0 1"), nil
	}
	if strings.Contains(query, "CreateNotification") {
		if len(args) >= 2 {
			if uid, ok := args[1].(string); ok {
				db.store.mu.Lock()
				nerr := db.store.failNotifUsers[uid]
				db.store.mu.Unlock()
				if nerr != nil {
					db.aborted = true
					return pgconn.CommandTag{}, nerr
				}
			}
		}
		db.stagedNotifications = append(db.stagedNotifications, args)
		return pgconn.NewCommandTag("INSERT 0 1"), nil
	}
	db.aborted = true
	return pgconn.CommandTag{}, errors.New("unexpected exec")
}

func (db *pgTxSimDB) Query(_ context.Context, query string, _ ...any) (pgx.Rows, error) {
	if db.aborted {
		return nil, errors.New("SQLSTATE 25P02: current transaction is aborted")
	}
	if strings.Contains(query, "ListTenantAdminContacts") {
		return &reliabilityAdminRows{admins: db.store.tenantAdmins, index: -1}, nil
	}
	db.aborted = true
	return nil, errors.New("unexpected query")
}

func (db *pgTxSimDB) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	if db.aborted {
		return reliabilityRow{err: errors.New("SQLSTATE 25P02: current transaction is aborted")}
	}
	if strings.Contains(query, "GetUser") && len(args) > 0 {
		if id, ok := args[0].(string); ok {
			if u, found := db.store.users[id]; found {
				return reliabilityUserRow{user: u}
			}
			return reliabilityRow{err: pgx.ErrNoRows}
		}
	}
	db.aborted = true
	return reliabilityRow{err: errors.New("unexpected query row")}
}

func TestAuditScrubbedSubscriptionsIsolatedFromNotificationFailureAndRetainedOnAuditError(t *testing.T) {
	tr, err := i18n.New()
	if err != nil {
		t.Fatal(err)
	}
	st := &pgTxSimStore{
		users: map[string]sqlc.User{
			"usr_owner": {ID: "usr_owner", Locale: pgtype.Text{String: "en-US", Valid: true}},
		},
		tenantAdmins: []sqlc.ListTenantAdminContactsRow{
			{ID: "usr_admin_bad", Email: "bad@example.com", Locale: pgtype.Text{String: "en-US", Valid: true}},
			{ID: "usr_admin_ok", Email: "ok@example.com", Locale: pgtype.Text{String: "zh-CN", Valid: true}},
		},
		failNotifUsers: map[string]error{
			"usr_owner":     errors.New("simulated owner notification DB error"),
			"usr_admin_bad": errors.New("simulated admin notification DB error"),
		},
	}
	c := NewController(Options{
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Store:  st,
		Audit:  audit.NewRecorder(clock.Real{}),
	})
	c.SetNotifier(notify.New(nil, tr, "https://opengent.example.com"))
	inst := sqlc.AgentInstance{ID: "ins_pg", TenantID: "tnt_test", OwnerID: "usr_owner", Name: "pg-box"}

	// 1. Owner + admin_bad notification DB failures must NOT roll back the audit or block admin_ok.
	// Also verify dynamic profile segments & untrusted paths are sanitized before audit/notification.
	if err := c.auditScrubbedSubscriptions(context.Background(), inst, []string{
		".t3/userdata/providers/codex/secret-profile/shadow/auth.json",
		"../etc/passwd",
		".claude/.credentials.json",
	}); err != nil {
		t.Fatalf("notification failure must not fail auditScrubbedSubscriptions: %v", err)
	}
	if len(st.audits) != 1 {
		t.Fatalf("audit must commit even when notification SQL errors abort notification tx, got %d audits", len(st.audits))
	}
	var p1 struct {
		EventID string   `json:"event_id"`
		Files   []string `json:"files"`
		Count   int      `json:"count"`
	}
	if err := json.Unmarshal(st.audits[0][10].([]byte), &p1); err != nil {
		t.Fatal(err)
	}
	wantSanitized := []string{".claude/.credentials.json", ".t3/userdata/providers/codex/*/shadow/auth.json"}
	if p1.EventID == "" || p1.Count != 2 || !reflect.DeepEqual(p1.Files, wantSanitized) {
		t.Fatalf("audit params = %+v, want non-empty event_id and sanitized files %v", p1, wantSanitized)
	}
	if len(st.notifications) != 1 || st.notifications[0][1] != "usr_admin_ok" {
		t.Fatalf("healthy admin notification should still commit independently, got %v", st.notifications)
	}

	// 2. When audit.Record fails transiently, pending event retains stable event_id and flushes once on retry without duplicate notifications.
	st.audits = nil
	st.notifications = nil
	st.failNotifUsers = nil
	st.failAudit = true
	if err := c.auditScrubbedSubscriptions(context.Background(), inst, []string{".codex/auth.json"}); err == nil {
		t.Fatal("expected error when audit.Record fails")
	}
	if len(st.audits) != 0 || len(st.notifications) != 0 {
		t.Fatalf("failed audit must commit nothing and send no notifications, got audits=%d notifs=%d", len(st.audits), len(st.notifications))
	}
	pendingBefore := c.pendingScrubAudit[scrubAuditKey(inst)]
	if pendingBefore.eventID == "" || !reflect.DeepEqual(pendingBefore.files, []string{".codex/auth.json"}) {
		t.Fatalf("unexpected pending scrub audit: %+v", pendingBefore)
	}

	// Retry after DB recovery with empty incoming slice (file already removed on disk).
	st.failAudit = false
	if err := c.auditScrubbedSubscriptions(context.Background(), inst, nil); err != nil {
		t.Fatalf("retry flush failed: %v", err)
	}
	if len(st.audits) != 1 || len(st.notifications) != 3 {
		t.Fatalf("expected 1 committed audit and 3 notifications (owner + 2 admins), got audits=%d notifs=%d", len(st.audits), len(st.notifications))
	}
	var p2 struct {
		EventID string   `json:"event_id"`
		Files   []string `json:"files"`
	}
	if err := json.Unmarshal(st.audits[0][10].([]byte), &p2); err != nil {
		t.Fatal(err)
	}
	if p2.EventID != pendingBefore.eventID {
		t.Fatalf("retry audit event_id = %q, want stable pending event_id %q", p2.EventID, pendingBefore.eventID)
	}

	// Subsequent retry emits zero duplicate audits or notifications.
	if err := c.auditScrubbedSubscriptions(context.Background(), inst, nil); err != nil {
		t.Fatalf("post-commit no-op retry failed: %v", err)
	}
	if len(st.audits) != 1 || len(st.notifications) != 3 {
		t.Fatalf("post-commit retry must not duplicate audits or notifications, got audits=%d notifs=%d", len(st.audits), len(st.notifications))
	}
}

func TestAuditScrubbedSubscriptionsConcurrentRetriesDeduplicateAuditAndNotifications(t *testing.T) {
	tr, err := i18n.New()
	if err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{})
	release := make(chan struct{})
	var enterOnce sync.Once
	st := &pgTxSimStore{
		users: map[string]sqlc.User{
			"usr_owner": {ID: "usr_owner", Locale: pgtype.Text{String: "en-US", Valid: true}},
		},
		tenantAdmins: []sqlc.ListTenantAdminContactsRow{
			{ID: "usr_admin", Email: "admin@example.com", Locale: pgtype.Text{String: "zh-CN", Valid: true}},
		},
	}
	c := NewController(Options{
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Store:  st,
		Audit:  audit.NewRecorder(clock.Real{}),
	})
	c.SetNotifier(notify.New(nil, tr, "https://opengent.example.com"))
	inst := sqlc.AgentInstance{ID: "ins_conc", TenantID: "tnt_test", OwnerID: "usr_owner", Name: "conc-box"}

	// Seed a pending event via a failed initial audit attempt, then race two concurrent retries.
	st.failAudit = true
	if err := c.auditScrubbedSubscriptions(context.Background(), inst, []string{".claude/.credentials.json"}); err == nil {
		t.Fatal("expected seeded failure")
	}
	st.failAudit = false
	st.onAuditInsert = func() {
		enterOnce.Do(func() {
			close(entered)
			<-release
		})
	}

	var wg sync.WaitGroup
	errs := make([]error, 2)
	wg.Add(1)
	go func() {
		defer wg.Done()
		errs[0] = c.auditScrubbedSubscriptions(context.Background(), inst, []string{".claude/.credentials.json"})
	}()
	<-entered
	// Start second concurrent retry while first audit transaction is in flight.
	wg.Add(1)
	go func() {
		defer wg.Done()
		errs[1] = c.auditScrubbedSubscriptions(context.Background(), inst, []string{".claude/.credentials.json"})
	}()
	// Wait briefly until goroutine B has merged and blocked on inFlight waitCh, then release goroutine A.
	time.Sleep(25 * time.Millisecond)
	close(release)
	wg.Wait()
	if errs[0] != nil || errs[1] != nil {
		t.Fatalf("concurrent retries returned errors: %v", errs)
	}
	if len(st.audits) != 1 {
		t.Fatalf("concurrent retries must emit exactly 1 audit, got %d", len(st.audits))
	}
	if len(st.notifications) != 2 {
		t.Fatalf("concurrent retries must notify each recipient once (owner + admin = 2), got %d", len(st.notifications))
	}

	// Verify a concurrent arrival with a NEW file commits only the new file under a distinct event_id.
	entered2 := make(chan struct{})
	release2 := make(chan struct{})
	var enterOnce2 sync.Once
	st.mu.Lock()
	st.audits = nil
	st.notifications = nil
	st.onAuditInsert = func() {
		enterOnce2.Do(func() {
			close(entered2)
			<-release2
		})
	}
	st.mu.Unlock()

	var wg2 sync.WaitGroup
	errs2 := make([]error, 2)
	wg2.Add(1)
	go func() {
		defer wg2.Done()
		errs2[0] = c.auditScrubbedSubscriptions(context.Background(), inst, []string{".claude/.credentials.json"})
	}()
	<-entered2
	wg2.Add(1)
	go func() {
		defer wg2.Done()
		errs2[1] = c.auditScrubbedSubscriptions(context.Background(), inst, []string{".codex/auth.json"})
	}()
	time.Sleep(25 * time.Millisecond)
	close(release2)
	wg2.Wait()
	if errs2[0] != nil || errs2[1] != nil {
		t.Fatalf("concurrent distinct-file audits returned errors: %v", errs2)
	}
	if len(st.audits) != 2 {
		t.Fatalf("expected 2 separate audits for distinct files, got %d", len(st.audits))
	}
	var a1, a2 struct {
		EventID string   `json:"event_id"`
		Files   []string `json:"files"`
	}
	_ = json.Unmarshal(st.audits[0][10].([]byte), &a1)
	_ = json.Unmarshal(st.audits[1][10].([]byte), &a2)
	if a1.EventID == "" || a2.EventID == "" || a1.EventID == a2.EventID {
		t.Fatalf("distinct concurrent audits must have distinct non-empty event_ids: %+v vs %+v", a1, a2)
	}
	if !reflect.DeepEqual(a1.Files, []string{".claude/.credentials.json"}) || !reflect.DeepEqual(a2.Files, []string{".codex/auth.json"}) {
		t.Fatalf("distinct concurrent audit files mismatch: %+v vs %+v", a1.Files, a2.Files)
	}
}

func TestSelfCheckTimeoutBudgetHierarchy(t *testing.T) {
	if oginit.SelfCheckTimeout < 60*time.Second {
		t.Fatalf("oginit.SelfCheckTimeout = %s, must cover 6 serial 10s CLI checks", oginit.SelfCheckTimeout)
	}
	if runtimeagent.SelfCheckTimeout <= oginit.SelfCheckTimeout {
		t.Fatalf("runtimeagent.SelfCheckTimeout (%s) must exceed oginit.SelfCheckTimeout (%s)", runtimeagent.SelfCheckTimeout, oginit.SelfCheckTimeout)
	}
	if SelfCheckTimeout <= runtimeagent.SelfCheckTimeout {
		t.Fatalf("lifecycle.SelfCheckTimeout (%s) must exceed runtimeagent.SelfCheckTimeout (%s)", SelfCheckTimeout, runtimeagent.SelfCheckTimeout)
	}
	if workerTimeout := (&runtimeVerificationWorker{}).Timeout(nil); workerTimeout <= SelfCheckTimeout {
		t.Fatalf("runtimeVerificationWorker.Timeout (%s) must exceed lifecycle.SelfCheckTimeout (%s)", workerTimeout, SelfCheckTimeout)
	}
}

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
	rolloutInst := sqlc.AgentInstance{
		EnvironmentIDRunOpID:      pgtype.Text{String: "erun_01j9z3k6x8q2w5e7r9t1y3u5i7", Valid: true},
		DeliveredDirectMcpRunOpID: pgtype.Text{String: "op_2", Valid: true},
		RuntimeRunOpID:            pgtype.Text{String: "op_2", Valid: true},
	}
	if got := runtimeRunOpID(rolloutInst); got != "op_2" || !directMCPDeliveryTracked(rolloutInst) {
		t.Fatalf("environment_id_rollout erun_* must keep runtimeRunOpID=op_2 and tracked=true, got %q", got)
	}
	untrackedWithBoot := sqlc.AgentInstance{
		EnvironmentIDRunOpID:      pgtype.Text{String: "op_3", Valid: true},
		DeliveredDirectMcpRunOpID: pgtype.Text{String: "op_stale", Valid: true},
		RuntimeRunOpID:            pgtype.Text{String: "op_3", Valid: true},
	}
	if got := runtimeRunOpID(untrackedWithBoot); got != "op_3" || directMCPDeliveryTracked(untrackedWithBoot) {
		t.Fatalf("untracked instance with known boot op must have runtimeRunOpID=op_3 and tracked=false, got %q", got)
	}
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
	if sameCapabilityRunRound(
		sqlc.AgentInstance{EnvironmentIDRunOpID: pgtype.Text{String: "op_old_cp_reboot_4", Valid: true}},
		unknownErunSnap,
	) {
		t.Fatal("mismatched untracked erun_* vs op_* must NOT match")
	}
	if !sameCapabilityRunRound(
		rolloutInst,
		sqlc.AgentInstance{EnvironmentIDRunOpID: pgtype.Text{String: "op_2", Valid: true}, DeliveredDirectMcpRunOpID: pgtype.Text{String: "op_2", Valid: true}, RuntimeRunOpID: pgtype.Text{String: "op_2", Valid: true}},
	) {
		t.Fatal("tracked instance with identical runtime_run_op_id must stay in same run round across erun_* rollout")
	}
	if hasStaleDirectMCP(true, []string{}, []string{}, true) {
		t.Fatal("clean tracked legacy instance with no delivered direct MCPs must not report stale direct MCP")
	}
	if !hasStaleDirectMCP(false, nil, []string{}, true) {
		t.Fatal("untracked pre-upgrade/rolled-back legacy instance must require one-time cleanup even without skipped gateway MCP")
	}
	if hasStaleDirectMCP(false, nil, []string{}, false) {
		t.Fatal("modern runtime must rely on runtimeagent restart_required rather than untracked fallback")
	}
	partial := []string{"mcp_direct_secret:OG_MCP_LINEAR_AUTHORIZATION:sec_1@100"}
	if !hasStaleDirectMCP(true, want, partial, false) {
		t.Fatal("removing one of two secret headers on the same direct MCP must report stale direct MCP")
	}
	rotated := []string{
		"mcp_direct_secret:OG_MCP_LINEAR_AUTHORIZATION:sec_1@200",
		"mcp_direct_secret:OG_MCP_LINEAR_X_TEAM_KEY:sec_2@100",
	}
	if !hasStaleDirectMCP(true, want, rotated, false) {
		t.Fatal("rotating a direct MCP secret value_version must report stale direct MCP")
	}
	if hasStaleDirectMCP(true, want, want, false) {
		t.Fatal("unchanged direct secret headers must not report stale")
	}
}
