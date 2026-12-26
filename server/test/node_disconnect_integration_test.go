//go:build integration

package test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tunnel"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

func TestStaleSessionDisconnectKeepsReconnectedNodeOnline(t *testing.T) {
	lp := startNodeRecoveryPlatform(t)
	_, _, nodeID := lp.setupFakeNode(t)
	ctx := context.Background()
	hello := &tunnelv1.Hello{Node: &tunnelv1.NodeInfo{Hostname: "reconnect-test", AgentVersion: "test"}}

	oldSession, err := lp.built.Nodes.NodeConnected(ctx, nodeID, "", hello)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Millisecond)
	newSession, err := lp.built.Nodes.NodeConnected(ctx, nodeID, "", hello)
	if err != nil {
		t.Fatal(err)
	}
	if !newSession.After(oldSession) {
		t.Fatalf("connection times %v and %v must differ", oldSession, newSession)
	}

	lp.built.Nodes.NodeDisconnected(ctx, nodeID, oldSession)
	if got := nodeConnectedAt(t, nodeID); !got.Valid || !got.Time.Equal(newSession) {
		t.Fatalf("after the stale session disconnected, connected_at = %+v, want %v", got, newSession)
	}

	lp.built.Nodes.NodeDisconnected(ctx, nodeID, newSession)
	if got := nodeConnectedAt(t, nodeID); got.Valid {
		t.Fatalf("after the current session disconnected, connected_at = %v, want NULL", got.Time)
	}
}

func TestStaleSessionNodeInfoDoesNotRestoreDurableStopAck(t *testing.T) {
	lp := startNodeRecoveryPlatform(t)
	_, _, nodeID := lp.setupFakeNode(t)
	ctx := context.Background()

	t1, err := lp.built.Nodes.NodeConnected(ctx, nodeID, "", &tunnelv1.Hello{
		Node: &tunnelv1.NodeInfo{Hostname: "v35-node", AgentVersion: "0.2.0", DurableStopAck: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { lp.built.Nodes.NodeDisconnected(context.Background(), nodeID, t1) })
	if !nodeDurableStopAck(t, nodeID) {
		t.Fatal("expected durable_stop_ack=true after upgraded connect")
	}

	time.Sleep(time.Millisecond)
	t2, err := lp.built.Nodes.NodeConnected(ctx, nodeID, "", &tunnelv1.Hello{
		Node: &tunnelv1.NodeInfo{Hostname: "legacy-node", AgentVersion: "0.1.0", DurableStopAck: false},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { lp.built.Nodes.NodeDisconnected(context.Background(), nodeID, t2) })
	if !t2.After(t1) {
		t.Fatalf("connection times %v and %v must differ", t1, t2)
	}
	if nodeDurableStopAck(t, nodeID) {
		t.Fatal("expected durable_stop_ack=false after legacy reconnect")
	}

	staleCtx := tunnel.WithSessionConnectedAt(ctx, t1)
	if err := lp.built.Nodes.NodeMessage(staleCtx, nodeID, &tunnelv1.AgentMessage{
		Payload: &tunnelv1.AgentMessage_NodeInfo{NodeInfo: &tunnelv1.NodeInfo{
			Hostname: "v35-node", AgentVersion: "0.2.0", DurableStopAck: true,
		}},
	}); err != nil {
		t.Fatalf("stale session NodeInfo returned error %v, want nil (ignored)", err)
	}
	if nodeDurableStopAck(t, nodeID) {
		t.Fatal("stale session NodeInfo MUST NOT restore durable_stop_ack=true on newer legacy connection")
	}

	if err := lp.built.Nodes.NodeMessage(ctx, nodeID, &tunnelv1.AgentMessage{
		Payload: &tunnelv1.AgentMessage_NodeInfo{NodeInfo: &tunnelv1.NodeInfo{
			Hostname: "legacy-node-updated", AgentVersion: "0.1.0", DurableStopAck: true,
		}},
	}); err != nil {
		t.Fatalf("contextless NodeInfo returned error %v", err)
	}
	if nodeDurableStopAck(t, nodeID) {
		t.Fatal("contextless NodeInfo MUST NOT flip durable_stop_ack back to true")
	}

	activeCtx := tunnel.WithSessionConnectedAt(ctx, t2)
	if err := lp.built.Nodes.NodeMessage(activeCtx, nodeID, &tunnelv1.AgentMessage{
		Payload: &tunnelv1.AgentMessage_NodeInfo{NodeInfo: &tunnelv1.NodeInfo{
			Hostname: "upgraded-active-node", AgentVersion: "0.2.0", DurableStopAck: true,
		}},
	}); err != nil {
		t.Fatalf("active session NodeInfo returned error %v", err)
	}
	if !nodeDurableStopAck(t, nodeID) {
		t.Fatal("active session NodeInfo should update durable_stop_ack to true")
	}
}

func nodeDurableStopAck(t *testing.T, nodeID string) bool {
	t.Helper()
	var durable bool
	ctx := context.Background()
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT durable_stop_ack FROM target_nodes WHERE id = $1`, nodeID).Scan(&durable)
	}); err != nil {
		t.Fatal(err)
	}
	return durable
}

func nodeConnectedAt(t *testing.T, nodeID string) pgtype.Timestamptz {
	t.Helper()
	var at pgtype.Timestamptz
	ctx := context.Background()
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT connected_at FROM target_nodes WHERE id = $1`, nodeID).Scan(&at)
	}); err != nil {
		t.Fatal(err)
	}
	return at
}
