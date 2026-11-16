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
