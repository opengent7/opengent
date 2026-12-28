package service

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/i18n"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tunnel"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

func TestNodeHeartbeatReturningQueriesAndBoundaries(t *testing.T) {
	nodeID := ids.New(ids.Node)
	tenantID := ids.New(ids.Tenant)
	targetID := ids.New(ids.Target)
	buildID := ids.New(ids.CustomImageBuild)
	now := time.Date(2026, 12, 26, 4, 0, 0, 0, time.UTC)
	clk := clocktest.New(now)
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))

	t.Run("steady_state_with_host_firewall_is_single_query_without_GetNodeByID", func(t *testing.T) {
		db := &batchCountingDB{
			node: sqlc.TargetNode{
				ID:                 nodeID,
				TenantID:           tenantID,
				TargetID:           targetID,
				Hostname:           "worker-01",
				FirewallHealthy:    true,
				FirewallIncidentID: "inc-1",
				FirewallSequence:   5,
				FirewallStatus:     "healthy",
			},
		}
		st := &batchCountingStore{db: db}
		svc := NewNodeService(st, audit.NewRecorder(clk), clk, nil, i18n.MustNew(), discard)

		msg := &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Heartbeat{
			Heartbeat: &tunnelv1.Heartbeat{
				Used:             &tunnelv1.Resources{CpuMillis: 1500, MemoryBytes: 2048 << 20, DiskBytes: 10 << 30},
				RunningInstances: 7,
				HostFirewall: &tunnelv1.HostFirewallStatus{
					Healthy:            true,
					IncidentId:         "inc-1",
					TransitionSequence: 5,
				},
			},
		}}
		require.NoError(t, svc.NodeMessage(t.Context(), nodeID, msg))
		require.Equal(t, int64(1), st.txs.Load())
		require.Equal(t, int64(1), st.committed.Load())
		require.Equal(t, int64(0), st.rolledBack.Load())
		require.Equal(t, int64(1), db.queries.Load(), "steady-state heartbeat must execute exactly 1 SQL query")
		require.Equal(t, int64(4), db.wireRTTs.Load())
		require.Len(t, db.lastSQLs, 1)
		require.Contains(t, db.lastSQLs[0], "UpdateNodeHeartbeat")
		require.Contains(t, db.lastSQLs[0], "RETURNING id, tenant_id, target_id, hostname, firewall_healthy, firewall_incident_id, firewall_sequence, firewall_status")
		require.NotContains(t, db.lastSQLs[0], "GetNodeByID")
		require.Equal(t, nodeID, db.lastArgs[0][0])
		require.Equal(t, int32(7), db.lastArgs[0][2])
		require.Equal(t, pgtype.Timestamptz{Time: now, Valid: true}, db.lastArgs[0][3])
	})

	t.Run("successful_heartbeat_with_active_builds_touches_builds_after_update", func(t *testing.T) {
		db := &batchCountingDB{
			node: sqlc.TargetNode{
				ID:               nodeID,
				TenantID:         tenantID,
				TargetID:         targetID,
				Hostname:         "worker-01",
				FirewallHealthy:  true,
				FirewallSequence: 1,
				FirewallStatus:   "healthy",
			},
		}
		st := &batchCountingStore{db: db}
		svc := NewNodeService(st, audit.NewRecorder(clk), clk, nil, i18n.MustNew(), discard)

		msg := &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Heartbeat{
			Heartbeat: &tunnelv1.Heartbeat{
				RunningInstances: 1,
				HostFirewall:     &tunnelv1.HostFirewallStatus{Healthy: true, TransitionSequence: 1},
				ActiveBuilds:     []string{buildID, "not-a-build-id"},
			},
		}}
		require.NoError(t, svc.NodeMessage(t.Context(), nodeID, msg))
		require.Equal(t, int64(2), st.txs.Load())
		require.Equal(t, int64(2), st.committed.Load())
		require.Equal(t, int64(2), db.queries.Load())
		require.Contains(t, db.lastSQLs[0], "UpdateNodeHeartbeat")
		require.Contains(t, db.lastSQLs[1], "TouchImageBuildsOfNode")
		for _, sqlText := range db.lastSQLs {
			require.NotContains(t, sqlText, "GetNodeByID")
		}
	})

	t.Run("nil_host_firewall_marks_unknown_without_GetNodeByID", func(t *testing.T) {
		db := &batchCountingDB{
			node: sqlc.TargetNode{
				ID:               nodeID,
				TenantID:         tenantID,
				TargetID:         targetID,
				Hostname:         "worker-legacy",
				FirewallHealthy:  true,
				FirewallSequence: 2,
				FirewallStatus:   "healthy",
			},
		}
		st := &batchCountingStore{db: db}
		svc := NewNodeService(st, audit.NewRecorder(clk), clk, nil, i18n.MustNew(), discard)

		msg := &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Heartbeat{
			Heartbeat: &tunnelv1.Heartbeat{
				RunningInstances: 3,
				ActiveBuilds:     []string{buildID},
			},
		}}
		require.NoError(t, svc.NodeMessage(t.Context(), nodeID, msg))
		require.Equal(t, int64(2), st.txs.Load())
		require.Equal(t, int64(2), st.committed.Load())
		require.Equal(t, int64(3), db.queries.Load())
		require.Contains(t, db.lastSQLs[0], "UpdateNodeHeartbeat")
		require.Contains(t, db.lastSQLs[1], "MarkNodeFirewallUnknown")
		require.Equal(t, []any{tenantID, nodeID}, db.lastArgs[1])
		require.Contains(t, db.lastSQLs[2], "TouchImageBuildsOfNode")
		for _, sqlText := range db.lastSQLs {
			require.NotContains(t, sqlText, "GetNodeByID")
		}
	})

	t.Run("missing_node_returns_ErrNodeRemoved_after_tx_and_skips_touchImageBuilds", func(t *testing.T) {
		db := &batchCountingDB{nodeErr: pgx.ErrNoRows}
		st := &batchCountingStore{db: db}
		svc := NewNodeService(st, audit.NewRecorder(clk), clk, nil, i18n.MustNew(), discard)

		msg := &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Heartbeat{
			Heartbeat: &tunnelv1.Heartbeat{
				RunningInstances: 2,
				HostFirewall:     &tunnelv1.HostFirewallStatus{Healthy: true, TransitionSequence: 1},
				ActiveBuilds:     []string{buildID},
			},
		}}
		err := svc.NodeMessage(t.Context(), nodeID, msg)
		require.ErrorIs(t, err, tunnel.ErrNodeRemoved)
		require.Equal(t, int64(1), st.txs.Load())
		require.Equal(t, int64(1), st.committed.Load(), "missing node must complete transaction cleanly like previous rows == 0 path")
		require.Equal(t, int64(0), st.rolledBack.Load())
		require.Equal(t, int64(1), db.queries.Load(), "must not execute GetNodeByID, MarkNodeFirewallUnknown, or TouchImageBuildsOfNode")
		require.Contains(t, db.lastSQLs[0], "UpdateNodeHeartbeat")
	})

	t.Run("db_error_rolls_back_and_skips_touchImageBuilds", func(t *testing.T) {
		boom := errors.New("connection reset by peer")
		db := &batchCountingDB{nodeErr: boom}
		st := &batchCountingStore{db: db}
		svc := NewNodeService(st, audit.NewRecorder(clk), clk, nil, i18n.MustNew(), discard)

		msg := &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Heartbeat{
			Heartbeat: &tunnelv1.Heartbeat{
				HostFirewall: &tunnelv1.HostFirewallStatus{Healthy: true, TransitionSequence: 1},
				ActiveBuilds: []string{buildID},
			},
		}}
		err := svc.NodeMessage(t.Context(), nodeID, msg)
		require.ErrorIs(t, err, boom)
		require.NotErrorIs(t, err, tunnel.ErrNodeRemoved)
		require.Equal(t, int64(1), st.txs.Load())
		require.Equal(t, int64(0), st.committed.Load())
		require.Equal(t, int64(1), st.rolledBack.Load())
		require.Equal(t, int64(1), db.queries.Load())
	})
}

type nodeHeartbeatRecordedNotification struct {
	userID   string
	tenantID string
	title    string
	body     string
	data     map[string]string
}

type recordedAudit struct {
	tenantID     string
	action       string
	resourceType string
	resourceID   string
	params       map[string]any
}

type firewallHeartbeatDB struct {
	t             *testing.T
	node          sqlc.UpdateNodeHeartbeatRow
	tenantLocale  string
	admins        []sqlc.ListActiveTenantAdminsRow
	superAdmins   []sqlc.ListSuperAdminsRow
	seenAudits    map[string]bool
	notifications []nodeHeartbeatRecordedNotification
	audits        []recordedAudit
	touchCalls    int
	sqls          []string
}

func (d *firewallHeartbeatDB) Exec(_ context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	d.sqls = append(d.sqls, query)
	switch {
	case strings.Contains(query, "UpdateNodeFirewallHealth"):
		d.node.FirewallHealthy = args[0].(bool)
		d.node.FirewallStatus = args[1].(string)
		d.node.FirewallIncidentID = args[2].(string)
		d.node.FirewallSequence = args[3].(int64)
		return pgconn.NewCommandTag("UPDATE 1"), nil
	case strings.Contains(query, "MarkNodeFirewallUnknown"):
		require.Equal(d.t, d.node.TenantID, args[0])
		require.Equal(d.t, d.node.ID, args[1])
		d.node.FirewallHealthy = false
		d.node.FirewallStatus = "unknown"
		return pgconn.NewCommandTag("UPDATE 1"), nil
	case strings.Contains(query, "CreateNotification"):
		var data map[string]string
		require.NoError(d.t, json.Unmarshal(args[6].([]byte), &data))
		d.notifications = append(d.notifications, nodeHeartbeatRecordedNotification{
			userID:   args[1].(string),
			tenantID: args[2].(pgtype.Text).String,
			title:    args[4].(string),
			body:     args[5].(string),
			data:     data,
		})
		return pgconn.NewCommandTag("INSERT 1"), nil
	case strings.Contains(query, "InsertAuditLog"):
		var params map[string]any
		require.NoError(d.t, json.Unmarshal(args[10].([]byte), &params))
		rec := recordedAudit{
			tenantID:     args[1].(pgtype.Text).String,
			action:       args[7].(string),
			resourceType: args[8].(string),
			resourceID:   args[9].(string),
			params:       params,
		}
		d.audits = append(d.audits, rec)
		if inc, _ := params["incident_id"].(string); inc != "" {
			d.seenAudits[rec.action+"/"+inc] = true
		}
		return pgconn.NewCommandTag("INSERT 1"), nil
	case strings.Contains(query, "TouchImageBuildsOfNode"):
		d.touchCalls++
		return pgconn.NewCommandTag("UPDATE 1"), nil
	default:
		d.t.Fatalf("unexpected Exec query: %s", query)
		return pgconn.CommandTag{}, nil
	}
}

func (d *firewallHeartbeatDB) Query(_ context.Context, query string, _ ...any) (pgx.Rows, error) {
	d.sqls = append(d.sqls, query)
	switch {
	case strings.Contains(query, "ListActiveTenantAdmins"):
		rows := make([][]any, len(d.admins))
		for i, a := range d.admins {
			rows[i] = []any{a.ID, a.Email, a.Name, a.Locale}
		}
		return &sliceRows{rows: rows}, nil
	case strings.Contains(query, "ListSuperAdmins"):
		rows := make([][]any, len(d.superAdmins))
		for i, u := range d.superAdmins {
			rows[i] = []any{u.ID, u.Email, u.Locale}
		}
		return &sliceRows{rows: rows}, nil
	default:
		d.t.Fatalf("unexpected Query: %s", query)
		return nil, nil
	}
}

func (d *firewallHeartbeatDB) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	d.sqls = append(d.sqls, query)
	switch {
	case strings.Contains(query, "GetNodeByID"):
		d.t.Fatalf("GetNodeByID must not be called during heartbeat")
		return nodeResultRow{err: errors.New("unexpected GetNodeByID")}
	case strings.Contains(query, "UpdateNodeHeartbeat"):
		return nodeResultRow{value: d.node}
	case strings.Contains(query, "HasNodeFirewallAuditEvent"):
		action := args[2].(string)
		incident := args[3].(string)
		return singleValueRow{val: d.seenAudits[action+"/"+incident]}
	case strings.Contains(query, "GetTenant"):
		return nodeResultRow{value: sqlc.Tenant{ID: d.node.TenantID, DefaultLocale: d.tenantLocale}}
	default:
		d.t.Fatalf("unexpected QueryRow: %s", query)
		return nodeResultRow{err: pgx.ErrNoRows}
	}
}

type sliceRows struct {
	pgx.Rows
	rows [][]any
	idx  int
}

func (r *sliceRows) Close()                                       {}
func (r *sliceRows) Err() error                                   { return nil }
func (r *sliceRows) CommandTag() pgconn.CommandTag                { return pgconn.NewCommandTag("SELECT") }
func (r *sliceRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (r *sliceRows) RawValues() [][]byte                          { return nil }
func (r *sliceRows) Conn() *pgx.Conn                              { return nil }
func (r *sliceRows) Values() ([]any, error)                       { return r.rows[r.idx-1], nil }

func (r *sliceRows) Next() bool {
	if r.idx >= len(r.rows) {
		return false
	}
	r.idx++
	return true
}

func (r *sliceRows) Scan(dest ...any) error {
	row := r.rows[r.idx-1]
	for i := range dest {
		reflect.ValueOf(dest[i]).Elem().Set(reflect.ValueOf(row[i]))
	}
	return nil
}

type firewallHeartbeatStore struct {
	db *firewallHeartbeatDB
}

func (s *firewallHeartbeatStore) WithTx(_ context.Context, fn func(q *sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *firewallHeartbeatStore) WithScope(_ context.Context, _ store.Scope, fn func(q *sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *firewallHeartbeatStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	return fn(sqlc.New(s.db), nil)
}

func (s *firewallHeartbeatStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func TestNodeHeartbeatFirewallStateTransitionAndIncidentParity(t *testing.T) {
	nodeID := ids.New(ids.Node)
	tenantID := ids.New(ids.Tenant)
	targetID := ids.New(ids.Target)
	adminID := ids.New(ids.User)
	buildID := ids.New(ids.CustomImageBuild)
	now := time.Date(2026, 12, 26, 5, 0, 0, 0, time.UTC)
	clk := clocktest.New(now)
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))

	db := &firewallHeartbeatDB{
		t: t,
		node: sqlc.UpdateNodeHeartbeatRow{
			ID:               nodeID,
			TenantID:         tenantID,
			TargetID:         targetID,
			Hostname:         "node-prod-1",
			FirewallHealthy:  false,
			FirewallStatus:   "unknown",
			FirewallSequence: 0,
		},
		tenantLocale: "en",
		admins: []sqlc.ListActiveTenantAdminsRow{
			{ID: adminID, Email: "admin@example.com", Name: "Admin", Locale: "en"},
		},
		seenAudits: map[string]bool{},
	}
	svc := NewNodeService(&firewallHeartbeatStore{db: db}, audit.NewRecorder(clk), clk, nil, i18n.MustNew(), discard)

	sendHB := func(fw *tunnelv1.HostFirewallStatus, builds ...string) error {
		return svc.NodeMessage(t.Context(), nodeID, &tunnelv1.AgentMessage{
			Payload: &tunnelv1.AgentMessage_Heartbeat{
				Heartbeat: &tunnelv1.Heartbeat{HostFirewall: fw, ActiveBuilds: builds},
			},
		})
	}

	require.NoError(t, sendHB(&tunnelv1.HostFirewallStatus{Healthy: true, TransitionSequence: 1}))
	require.True(t, db.node.FirewallHealthy)
	require.Equal(t, "healthy", db.node.FirewallStatus)
	require.Equal(t, int64(1), db.node.FirewallSequence)
	require.Empty(t, db.audits)
	require.Empty(t, db.notifications)

	require.NoError(t, sendHB(&tunnelv1.HostFirewallStatus{Healthy: false, IncidentId: "inc-1", TransitionSequence: 2}))
	require.False(t, db.node.FirewallHealthy)
	require.Equal(t, "unhealthy", db.node.FirewallStatus)
	require.Equal(t, "inc-1", db.node.FirewallIncidentID)
	require.Equal(t, int64(2), db.node.FirewallSequence)
	require.Len(t, db.audits, 1)
	require.Equal(t, "nodeFirewallFailed", db.audits[0].action)
	require.Equal(t, nodeID, db.audits[0].resourceID)
	require.Equal(t, "inc-1", db.audits[0].params["incident_id"])
	require.Equal(t, targetID, db.audits[0].params["target_id"])
	require.Len(t, db.notifications, 1)
	require.Equal(t, adminID, db.notifications[0].userID)
	require.Contains(t, db.notifications[0].body, "node-prod-1")
	require.Equal(t, map[string]string{"node_id": nodeID, "target_id": targetID, "incident_id": "inc-1"}, db.notifications[0].data)

	sqlBefore := len(db.sqls)
	require.NoError(t, sendHB(&tunnelv1.HostFirewallStatus{Healthy: false, IncidentId: "inc-1", TransitionSequence: 2}))
	require.Equal(t, 1, len(db.sqls)-sqlBefore)
	require.Len(t, db.audits, 1)
	require.Len(t, db.notifications, 1)

	require.NoError(t, sendHB(nil))
	require.False(t, db.node.FirewallHealthy)
	require.Equal(t, "unknown", db.node.FirewallStatus)
	require.Equal(t, "inc-1", db.node.FirewallIncidentID)
	require.Len(t, db.audits, 1)

	require.NoError(t, sendHB(&tunnelv1.HostFirewallStatus{Healthy: true, IncidentId: "inc-1", TransitionSequence: 3}))
	require.True(t, db.node.FirewallHealthy)
	require.Equal(t, "healthy", db.node.FirewallStatus)
	require.Equal(t, int64(3), db.node.FirewallSequence)
	require.Len(t, db.audits, 2)
	require.Equal(t, "nodeFirewallRecovered", db.audits[1].action)
	require.Len(t, db.notifications, 2)

	require.NoError(t, sendHB(&tunnelv1.HostFirewallStatus{Healthy: false, IncidentId: "inc-1", TransitionSequence: 4}))
	require.True(t, db.node.FirewallHealthy)
	require.Equal(t, "healthy", db.node.FirewallStatus)
	require.Equal(t, int64(4), db.node.FirewallSequence)
	require.Len(t, db.audits, 2)
	require.Len(t, db.notifications, 2)

	err := sendHB(&tunnelv1.HostFirewallStatus{Healthy: false, IncidentId: "", TransitionSequence: 5}, buildID)
	require.Error(t, err)
	require.Equal(t, 0, db.touchCalls)

	superID := ids.New(ids.User)
	poolDB := &firewallHeartbeatDB{
		t: t,
		node: sqlc.UpdateNodeHeartbeatRow{
			ID:               nodeID,
			TenantID:         ids.PoolTenant,
			TargetID:         targetID,
			Hostname:         "pool-node-1",
			FirewallHealthy:  true,
			FirewallStatus:   "healthy",
			FirewallSequence: 1,
		},
		tenantLocale: "en",
		superAdmins:  []sqlc.ListSuperAdminsRow{{ID: superID, Email: "super@example.com", Locale: pgtype.Text{String: "en", Valid: true}}},
		seenAudits:   map[string]bool{},
	}
	poolSvc := NewNodeService(&firewallHeartbeatStore{db: poolDB}, audit.NewRecorder(clk), clk, nil, i18n.MustNew(), discard)
	require.NoError(t, poolSvc.NodeMessage(t.Context(), nodeID, &tunnelv1.AgentMessage{
		Payload: &tunnelv1.AgentMessage_Heartbeat{
			Heartbeat: &tunnelv1.Heartbeat{
				HostFirewall: &tunnelv1.HostFirewallStatus{Healthy: false, IncidentId: "pool-inc-1", TransitionSequence: 2},
			},
		},
	}))
	require.Len(t, poolDB.notifications, 1)
	require.Equal(t, superID, poolDB.notifications[0].userID)
	require.Len(t, poolDB.audits, 1)
	require.Equal(t, ids.PoolTenant, poolDB.audits[0].tenantID)
}

func TestNodeHeartbeatProjectionAndQueryReductionMeasurement(t *testing.T) {
	fullType := reflect.TypeOf(sqlc.TargetNode{})
	narrowType := reflect.TypeOf(sqlc.UpdateNodeHeartbeatRow{})

	countByteSliceFields := func(rt reflect.Type) int {
		n := 0
		for i := range rt.NumField() {
			if rt.Field(i).Type == reflect.TypeOf([]byte(nil)) {
				n++
			}
		}
		return n
	}

	fullCols := fullType.NumField()
	narrowCols := narrowType.NumField()
	fullJSONBCols := countByteSliceFields(fullType)
	narrowJSONBCols := countByteSliceFields(narrowType)

	require.Equal(t, 34, fullCols, "baseline TargetNode has 34 columns")
	require.Equal(t, 4, fullJSONBCols, "baseline TargetNode has 4 JSONB columns (capacity, used, cluster, external)")
	require.Equal(t, 8, narrowCols, "UpdateNodeHeartbeatRow must project exactly 8 scalar columns")
	require.Equal(t, 0, narrowJSONBCols, "UpdateNodeHeartbeatRow must project 0 JSONB columns")

	nodeID := ids.New(ids.Node)
	clk := clocktest.New(time.Date(2026, 12, 26, 6, 0, 0, 0, time.UTC))
	db := &batchCountingDB{
		node: sqlc.TargetNode{
			ID:               nodeID,
			TenantID:         ids.New(ids.Tenant),
			TargetID:         ids.New(ids.Target),
			Hostname:         "node-measure-01",
			FirewallHealthy:  true,
			FirewallStatus:   "healthy",
			FirewallSequence: 1,
		},
	}
	st := &batchCountingStore{db: db}
	svc := NewNodeService(st, audit.NewRecorder(clk), clk, nil, i18n.MustNew(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	require.NoError(t, svc.NodeMessage(t.Context(), nodeID, &tunnelv1.AgentMessage{
		Payload: &tunnelv1.AgentMessage_Heartbeat{
			Heartbeat: &tunnelv1.Heartbeat{
				HostFirewall: &tunnelv1.HostFirewallStatus{Healthy: true, TransitionSequence: 1},
			},
		},
	}))

	const (
		beforeQueriesPerHeartbeat = 2
		heartbeatsPerNodePerDay   = 24 * 60 * 60 / 15
	)
	afterQueriesPerHeartbeat := db.queries.Load()
	require.Equal(t, int64(1), afterQueriesPerHeartbeat)

	sampleFull := sqlc.TargetNode{
		ID:                 nodeID,
		TenantID:           db.node.TenantID,
		TargetID:           db.node.TargetID,
		Hostname:           "node-measure-01.internal.example",
		AgentVersion:       "v0.1.17-abc1234",
		Os:                 "linux",
		Arch:               "amd64",
		Kernel:             "6.8.0-49-generic",
		FormFactor:         "vm",
		Kvm:                true,
		SandboxRuntimes:    []string{"runc", "runsc", "kata-fc"},
		CgroupVersion:      "v2",
		Capacity:           []byte(`{"cpu_millicores":64000,"memory_mb":262144,"disk_gb":2048}`),
		Used:               []byte(`{"cpu_millicores":18500,"memory_mb":98304,"disk_gb":640}`),
		RunningInstances:   42,
		EgressPolicyHash:   strings.Repeat("a", 64),
		FirewallHealthy:    true,
		FirewallIncidentID: "inc-20261226-001",
		FirewallSequence:   12,
		FirewallStatus:     "healthy",
		Cluster:            []byte(`{"provider":"eks","region":"us-west-2","node_group":"sandbox-pool-a","zone":"us-west-2a"}`),
		NodeSettingsHash:   strings.Repeat("b", 64),
		External:           []byte(`{"cpu_millicores":4000,"memory_mb":16384,"disk_gb":120}`),
		DurableStopAck:     true,
	}
	sampleNarrow := sqlc.UpdateNodeHeartbeatRow{
		ID:                 sampleFull.ID,
		TenantID:           sampleFull.TenantID,
		TargetID:           sampleFull.TargetID,
		Hostname:           sampleFull.Hostname,
		FirewallHealthy:    sampleFull.FirewallHealthy,
		FirewallIncidentID: sampleFull.FirewallIncidentID,
		FirewallSequence:   sampleFull.FirewallSequence,
		FirewallStatus:     sampleFull.FirewallStatus,
	}
	fullBytes, err := json.Marshal(sampleFull)
	require.NoError(t, err)
	narrowBytes, err := json.Marshal(sampleNarrow)
	require.NoError(t, err)
	require.Less(t, len(narrowBytes), len(fullBytes))

	savedPerNodePerDay := (beforeQueriesPerHeartbeat - afterQueriesPerHeartbeat) * heartbeatsPerNodePerDay
	t.Logf(
		"HEARTBEAT_MEASUREMENT before_queries=%d after_queries=%d query_delta=-50%% saved_queries_per_node_day=%d before_cols=%d(jsonb=%d) after_cols=%d(jsonb=%d) sample_row_bytes_before=%d sample_row_bytes_after=%d",
		beforeQueriesPerHeartbeat, afterQueriesPerHeartbeat, savedPerNodePerDay,
		fullCols, fullJSONBCols, narrowCols, narrowJSONBCols,
		len(fullBytes), len(narrowBytes),
	)
}
