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

// 旧会话的断开晚于新会话的连接（同一副本的重连窗口，或节点重连到另一个副本）时，节点必须保持在线；只有当前会话断开才记为离线。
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

// TestStaleSessionNodeInfoDoesNotRestoreDurableStopAck 覆盖 v34 P2-7：
// 升级节点在会话 t1 建立连接（durable_stop_ack=true），随后降级/旧节点在 t2 重连（durable_stop_ack=false），
// 此时来自已取代旧会话 t1 的迟到 NodeInfo（携带 durable_stop_ack=true）以及未绑定会话上下文的 NodeInfo，
// 均不可把新会话已清除的 durable_stop_ack 覆写回 true；仅当前活跃会话 t2 的 NodeInfo 允许更新。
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
	if !t2.After(t1) {
		t.Fatalf("connection times %v and %v must differ", t1, t2)
	}
	if nodeDurableStopAck(t, nodeID) {
		t.Fatal("expected durable_stop_ack=false after legacy reconnect")
	}

	// 1) 来自旧会话 t1 的迟到 NodeInfo（DurableStopAck=true）必须被静默忽略，不可恢复 durable_stop_ack=true。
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

	// 2) 未绑定 session_connected_at 的 NodeInfo 也不可把 durable_stop_ack 改回 true。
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

	// 3) 仅当前活跃会话 t2 上报的 NodeInfo 才允许更新 durable_stop_ack。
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
