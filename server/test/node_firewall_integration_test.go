//go:build integration

package test

import (
	"context"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

type firewallEventState struct {
	healthy               bool
	status                string
	incidentID            string
	sequence              int64
	notifications         map[string]int
	notificationIncidents map[string]int
	auditIncidents        map[string]int
	failedAudits          int
	recoveredAudits       int
}

func TestNodeFirewallIncidentNotificationsAndRecovery(t *testing.T) {
	lp := startNodeRecoveryPlatform(t)
	c, w := lp.c, lp.w
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	_, targetID, nodeID := lp.setupFakeNode(t)
	adminAID := mustUserID(t, c, w.adminA)
	memberAID := mustUserID(t, c, w.memberA)
	auditorAID := mustUserID(t, c, w.auditorA)
	otherTenantAdminID := mustUserID(t, c, w.memberB)
	superID := mustUserID(t, c, w.super)

	// Make tenant B's existing user an administrator so the recipient check proves
	// both role and tenant boundaries, while tenant A's member and auditor remain non-admins.
	ctx := context.Background()
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE memberships SET role = 'tenant_admin' WHERE tenant_id = $1 AND user_id = $2`,
			w.tenantB, otherTenantAdminID)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	reconnectNode(t, lp, nodeID)
	initial := readFirewallEventState(t, nodeID)
	if initial.healthy || initial.status != "unknown" || initial.incidentID != "" || initial.sequence != 0 {
		t.Fatalf("connected node firewall = %+v, want unknown/false/empty/0", initial)
	}
	assertNodeFirewallAPI(t, c, w, targetID, nodeID, false, "unknown", true)
	sendNodeMessage(t, lp, nodeID, firewallHeartbeat(true, "", 1))

	instanceID := insertRecoverableInstance(t, w, targetID, nodeID, mustUserID(t, c, w.memberA))
	failed := firewallHeartbeat(false, "incident-one", 2)
	sendNodeMessage(t, lp, nodeID, failed)
	sendNodeMessage(t, lp, nodeID, failed)

	afterFailure := readFirewallEventState(t, nodeID)
	assertFirewallRecipients(t, afterFailure, map[string]int{adminAID: 1}, memberAID, auditorAID, otherTenantAdminID, superID)
	assertFirewallEpisodes(t, afterFailure, map[string]int{"incident-one": 1}, map[string]int{"nodeFirewallFailed/incident-one": 1})
	if afterFailure.healthy || afterFailure.status != "unhealthy" || afterFailure.incidentID != "incident-one" || afterFailure.sequence != 2 ||
		afterFailure.failedAudits != 1 || afterFailure.recoveredAudits != 0 {
		t.Fatalf("first failure state: %+v", afterFailure)
	}
	if got := schedulableNodeCount(t, w.tenantA, targetID); got != 0 {
		t.Fatalf("unhealthy node remained schedulable: %d candidates", got)
	}

	// A heartbeat without host_firewall cannot prove either health or failure.
	// It becomes unknown/fail-closed while retaining the incident for a later recovery.
	sendNodeMessage(t, lp, nodeID, &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Heartbeat{
		Heartbeat: &tunnelv1.Heartbeat{},
	}})
	afterLegacy := readFirewallEventState(t, nodeID)
	assertFirewallRecipients(t, afterLegacy, map[string]int{adminAID: 1}, memberAID, auditorAID, otherTenantAdminID, superID)
	assertFirewallEpisodes(t, afterLegacy, map[string]int{"incident-one": 1}, map[string]int{"nodeFirewallFailed/incident-one": 1})
	if afterLegacy.healthy || afterLegacy.status != "unknown" || afterLegacy.incidentID != "incident-one" || afterLegacy.failedAudits != 1 {
		t.Fatalf("missing firewall report did not become unknown or duplicated failure: %+v", afterLegacy)
	}
	assertNodeFirewallAPI(t, c, w, targetID, nodeID, false, "unknown", false)

	reconcile := &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Reconcile{Reconcile: &tunnelv1.ReconcileReport{
		Instances: []*tunnelv1.InstanceStatus{{InstanceId: instanceID, State: "stopped"}},
	}}}
	sendNodeMessage(t, lp, nodeID, reconcile)
	assertFirewallRecovery(t, w.tenantA, instanceID, "running", 0)

	recovered := firewallHeartbeat(true, "incident-one", 3)
	sendNodeMessage(t, lp, nodeID, recovered)
	sendNodeMessage(t, lp, nodeID, recovered)
	afterRecovery := readFirewallEventState(t, nodeID)
	assertFirewallRecipients(t, afterRecovery, map[string]int{adminAID: 2}, memberAID, auditorAID, otherTenantAdminID, superID)
	assertFirewallEpisodes(t, afterRecovery, map[string]int{"incident-one": 2}, map[string]int{
		"nodeFirewallFailed/incident-one": 1, "nodeFirewallRecovered/incident-one": 1,
	})
	if !afterRecovery.healthy || afterRecovery.status != "healthy" || afterRecovery.incidentID != "incident-one" || afterRecovery.sequence != 3 ||
		afterRecovery.failedAudits != 1 || afterRecovery.recoveredAudits != 1 {
		t.Fatalf("recovery state: %+v", afterRecovery)
	}
	if got := schedulableNodeCount(t, w.tenantA, targetID); got != 1 {
		t.Fatalf("healthy node schedulable candidates = %d, want 1", got)
	}
	assertNodeFirewallAPI(t, c, w, targetID, nodeID, true, "healthy", false)

	makeNodeRecoveryDue(t, w.tenantA, instanceID)
	sendNodeMessage(t, lp, nodeID, reconcile)
	assertFirewallRecovery(t, w.tenantA, instanceID, "restarting", 1)

	secondFailure := firewallHeartbeat(false, "incident-two", 4)
	sendNodeMessage(t, lp, nodeID, secondFailure)
	sendNodeMessage(t, lp, nodeID, secondFailure)
	afterSecondFailure := readFirewallEventState(t, nodeID)
	assertFirewallRecipients(t, afterSecondFailure, map[string]int{adminAID: 3}, memberAID, auditorAID, otherTenantAdminID, superID)
	assertFirewallEpisodes(t, afterSecondFailure, map[string]int{"incident-one": 2, "incident-two": 1}, map[string]int{
		"nodeFirewallFailed/incident-one": 1, "nodeFirewallRecovered/incident-one": 1, "nodeFirewallFailed/incident-two": 1,
	})
	if afterSecondFailure.healthy || afterSecondFailure.status != "unhealthy" || afterSecondFailure.incidentID != "incident-two" || afterSecondFailure.sequence != 4 ||
		afterSecondFailure.failedAudits != 2 || afterSecondFailure.recoveredAudits != 1 {
		t.Fatalf("second failure state: %+v", afterSecondFailure)
	}

	// Across a reconnect the current failure snapshot may arrive before older
	// queued transitions. Neither the stale failure nor its recovery may replace
	// or clear the newer incident.
	reconnectNode(t, lp, nodeID)
	sendNodeMessage(t, lp, nodeID, secondFailure)
	sendNodeMessage(t, lp, nodeID, failed)
	sendNodeMessage(t, lp, nodeID, recovered)
	afterStaleRecovery := readFirewallEventState(t, nodeID)
	assertFirewallRecipients(t, afterStaleRecovery, map[string]int{adminAID: 3}, memberAID, auditorAID, otherTenantAdminID, superID)
	assertFirewallEpisodes(t, afterStaleRecovery, map[string]int{"incident-one": 2, "incident-two": 1}, map[string]int{
		"nodeFirewallFailed/incident-one": 1, "nodeFirewallRecovered/incident-one": 1, "nodeFirewallFailed/incident-two": 1,
	})
	if afterStaleRecovery.healthy || afterStaleRecovery.status != "unhealthy" || afterStaleRecovery.incidentID != "incident-two" || afterStaleRecovery.sequence != 4 ||
		afterStaleRecovery.failedAudits != 2 || afterStaleRecovery.recoveredAudits != 1 {
		t.Fatalf("stale recovery changed current incident: %+v", afterStaleRecovery)
	}

	// A new Node process has no previous in-memory incident ID. Its first healthy
	// startup report may close the failure left by the old process, while a later
	// replay of that closed failure must remain a no-op.
	reconnectNode(t, lp, nodeID)
	sendNodeMessage(t, lp, nodeID, firewallHeartbeat(true, "", 1))
	sendNodeMessage(t, lp, nodeID, secondFailure)
	afterFreshProcessRecovery := readFirewallEventState(t, nodeID)
	assertFirewallRecipients(t, afterFreshProcessRecovery, map[string]int{adminAID: 4}, memberAID, auditorAID, otherTenantAdminID, superID)
	assertFirewallEpisodes(t, afterFreshProcessRecovery, map[string]int{"incident-one": 2, "incident-two": 2}, map[string]int{
		"nodeFirewallFailed/incident-one": 1, "nodeFirewallRecovered/incident-one": 1,
		"nodeFirewallFailed/incident-two": 1, "nodeFirewallRecovered/incident-two": 1,
	})
	if !afterFreshProcessRecovery.healthy || afterFreshProcessRecovery.status != "healthy" || afterFreshProcessRecovery.incidentID != "incident-two" || afterFreshProcessRecovery.sequence != 4 ||
		afterFreshProcessRecovery.failedAudits != 2 || afterFreshProcessRecovery.recoveredAudits != 2 {
		t.Fatalf("fresh process recovery or closed failure replay state: %+v", afterFreshProcessRecovery)
	}
}

func TestNodeFirewallSequenceZeroCanEstablishAndRecoverHealth(t *testing.T) {
	lp := startNodeRecoveryPlatform(t)
	_, targetID, nodeID := lp.setupFakeNode(t)
	reconnectNode(t, lp, nodeID)
	sendNodeMessage(t, lp, nodeID, firewallHeartbeat(true, "", 0))
	state := readFirewallEventState(t, nodeID)
	if !state.healthy || state.status != "healthy" || state.sequence != 0 {
		t.Fatalf("sequence-zero initial health = %+v", state)
	}
	if got := schedulableNodeCount(t, lp.w.tenantA, targetID); got != 1 {
		t.Fatalf("sequence-zero healthy node candidates = %d, want 1", got)
	}
	sendNodeMessage(t, lp, nodeID, firewallHeartbeat(false, "legacy-incident", 0))
	sendNodeMessage(t, lp, nodeID, firewallHeartbeat(true, "legacy-incident", 0))
	state = readFirewallEventState(t, nodeID)
	if !state.healthy || state.status != "healthy" || state.incidentID != "legacy-incident" ||
		state.failedAudits != 1 || state.recoveredAudits != 1 {
		t.Fatalf("sequence-zero recovery = %+v", state)
	}
}

func TestNodeFirewallRecordsUnseenQueuedTransitionsWithoutStateRollback(t *testing.T) {
	lp := startNodeRecoveryPlatform(t)
	_, _, nodeID := lp.setupFakeNode(t)
	adminID := mustUserID(t, lp.c, lp.w.adminA)

	current := firewallHeartbeat(false, "incident-current", 6)
	sendNodeMessage(t, lp, nodeID, current)
	sendNodeMessage(t, lp, nodeID, firewallHeartbeat(false, "incident-missed", 2))
	sendNodeMessage(t, lp, nodeID, firewallHeartbeat(true, "incident-missed", 3))
	// Replayed queued transitions remain idempotent.
	sendNodeMessage(t, lp, nodeID, firewallHeartbeat(false, "incident-missed", 2))
	sendNodeMessage(t, lp, nodeID, firewallHeartbeat(true, "incident-missed", 3))

	state := readFirewallEventState(t, nodeID)
	assertFirewallRecipients(t, state, map[string]int{adminID: 2})
	assertFirewallEpisodes(t, state, map[string]int{"incident-current": 1, "incident-missed": 1}, map[string]int{
		"nodeFirewallFailed/incident-current":   1,
		"nodeFirewallFailed/incident-missed":    1,
		"nodeFirewallRecovered/incident-missed": 1,
	})
	if state.healthy || state.status != "unhealthy" || state.incidentID != "incident-current" || state.sequence != 6 ||
		state.failedAudits != 2 || state.recoveredAudits != 1 {
		t.Fatalf("queued transition replay changed current state: %+v", state)
	}
}

func firewallHeartbeat(healthy bool, incidentID string, sequence int64) *tunnelv1.AgentMessage {
	return &tunnelv1.AgentMessage{Payload: &tunnelv1.AgentMessage_Heartbeat{Heartbeat: &tunnelv1.Heartbeat{
		HostFirewall: &tunnelv1.HostFirewallStatus{
			Healthy: healthy, IncidentId: incidentID, TransitionSequence: sequence,
		},
	}}}
}

func reconnectNode(t *testing.T, lp *lifecyclePlatform, nodeID string) {
	t.Helper()
	if _, err := lp.built.Nodes.NodeConnected(context.Background(), nodeID, "", &tunnelv1.Hello{
		Node: &tunnelv1.NodeInfo{Hostname: "firewall-test", AgentVersion: "test"},
	}); err != nil {
		t.Fatal(err)
	}
}

func sendNodeMessage(t *testing.T, lp *lifecyclePlatform, nodeID string, msg *tunnelv1.AgentMessage) {
	t.Helper()
	if err := lp.built.Nodes.NodeMessage(context.Background(), nodeID, msg); err != nil {
		t.Fatal(err)
	}
}

func assertNodeFirewallAPI(
	t *testing.T, c *client, w world, targetID, nodeID string, healthy bool, status string, checkPermissions bool,
) {
	t.Helper()
	h := tenantHeader(w.slugA)
	r := c.do(http.MethodGet, "/targets/"+targetID+"/nodes", nil, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	var found map[string]any
	for _, item := range r.body["items"].([]any) {
		node := item.(map[string]any)
		if node["id"] == nodeID {
			found = node
			break
		}
	}
	if found == nil || found["firewall_healthy"] != healthy || found["firewall_status"] != status {
		t.Fatalf("node firewall API = %v, want healthy=%v status=%s", found, healthy, status)
	}
	if checkPermissions {
		expect(t, c.do(http.MethodGet, "/targets/"+targetID+"/nodes", nil, bearer(w.memberA), h), http.StatusOK, "")
		expect(t, c.do(http.MethodGet, "/targets/"+targetID+"/nodes", nil, bearer(w.memberB), h), http.StatusNotFound, "NOT_FOUND")
	}
}

func insertRecoverableInstance(t *testing.T, w world, targetID, nodeID, ownerID string) string {
	t.Helper()
	id := ids.New(ids.Instance)
	ctx := context.Background()
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO agent_instances
			    (id, tenant_id, project_id, owner_id, name, state, desired_state, target_id, node_id, instance_class,
			     cpu_millis, memory_bytes, disk_bytes, runtime_version_id, image, sandbox_level, actual_state)
			SELECT $1, $2, $3, $4, $1, 'running', 'running', $5, $6, 'standard-2c4g',
			       2000, 4294967296, 21474836480, id, image_ref, 'standard', 'running'
			FROM runtime_versions WHERE is_default LIMIT 1`,
			id, w.tenantA, w.p1, ownerID, targetID, nodeID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return id
}

func readFirewallEventState(t *testing.T, nodeID string) firewallEventState {
	t.Helper()
	ctx := context.Background()
	out := firewallEventState{
		notifications: make(map[string]int), notificationIncidents: make(map[string]int), auditIncidents: make(map[string]int),
	}
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT firewall_healthy, firewall_status, firewall_incident_id, firewall_sequence FROM target_nodes WHERE id = $1`, nodeID).
			Scan(&out.healthy, &out.status, &out.incidentID, &out.sequence); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `
			SELECT user_id, coalesce(data->>'incident_id', ''), count(*)
			FROM notifications
			WHERE type = 'node.firewall' AND data->>'node_id' = $1
			GROUP BY user_id, data->>'incident_id'`, nodeID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var userID, incidentID string
			var count int
			if err := rows.Scan(&userID, &incidentID, &count); err != nil {
				return err
			}
			out.notifications[userID] += count
			out.notificationIncidents[incidentID] += count
		}
		if err := rows.Err(); err != nil {
			return err
		}
		audits, err := tx.Query(ctx, `
			SELECT action, coalesce(params_digest->>'incident_id', ''), count(*)
			FROM audit_logs
			WHERE resource_type = 'node' AND resource_id = $1
			  AND action IN ('nodeFirewallFailed', 'nodeFirewallRecovered')
			GROUP BY action, params_digest->>'incident_id'`, nodeID)
		if err != nil {
			return err
		}
		defer audits.Close()
		for audits.Next() {
			var action, incidentID string
			var count int
			if err := audits.Scan(&action, &incidentID, &count); err != nil {
				return err
			}
			out.auditIncidents[action+"/"+incidentID] += count
			switch action {
			case "nodeFirewallFailed":
				out.failedAudits += count
			case "nodeFirewallRecovered":
				out.recoveredAudits += count
			}
		}
		return audits.Err()
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func assertFirewallRecipients(t *testing.T, state firewallEventState, want map[string]int, excluded ...string) {
	t.Helper()
	for userID, count := range want {
		if state.notifications[userID] != count {
			t.Fatalf("notifications for %s = %d, want %d; all=%v", userID, state.notifications[userID], count, state.notifications)
		}
	}
	for _, userID := range excluded {
		if state.notifications[userID] != 0 {
			t.Fatalf("excluded user %s received %d firewall notifications; all=%v", userID, state.notifications[userID], state.notifications)
		}
	}
	if len(state.notifications) != len(want) {
		t.Fatalf("unexpected firewall notification recipients: %v", state.notifications)
	}
}

func assertFirewallEpisodes(t *testing.T, state firewallEventState, notifications, audits map[string]int) {
	t.Helper()
	assertFirewallCounts(t, "notification incidents", state.notificationIncidents, notifications)
	assertFirewallCounts(t, "audit incidents", state.auditIncidents, audits)
}

func assertFirewallCounts(t *testing.T, label string, got, want map[string]int) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s = %v, want %v", label, got, want)
	}
	for key, count := range want {
		if got[key] != count {
			t.Fatalf("%s[%s] = %d, want %d; all=%v", label, key, got[key], count, got)
		}
	}
}

func schedulableNodeCount(t *testing.T, tenantID, targetID string) int {
	t.Helper()
	ctx := context.Background()
	count := 0
	if err := db.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		nodes, err := q.ListSchedulableNodes(ctx, sqlc.ListSchedulableNodesParams{
			RunningStates: domain.RunningStates(), TenantID: tenantID, TargetIds: []string{targetID},
		})
		count = len(nodes)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return count
}

func assertFirewallRecovery(t *testing.T, tenantID, instanceID, wantState string, wantOperations int) {
	t.Helper()
	ctx := context.Background()
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		var state string
		var operations int
		if err := tx.QueryRow(ctx, `
			SELECT state,
			       (SELECT count(*) FROM operations o WHERE o.tenant_id = i.tenant_id AND o.instance_id = i.id AND o.type = 'restart')
			FROM agent_instances i WHERE i.tenant_id = $1 AND i.id = $2`, tenantID, instanceID).
			Scan(&state, &operations); err != nil {
			return err
		}
		if state != wantState || operations != wantOperations {
			t.Fatalf("instance recovery = state %s operations %d, want %s/%d", state, operations, wantState, wantOperations)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
