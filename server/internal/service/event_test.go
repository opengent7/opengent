package service

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestEventStreamNextCancelledBacklog(t *testing.T) {
	want := Event{Seq: 1, Type: "instance.updated", Data: json.RawMessage(`{}`)}
	stream := &EventStream{backlog: []wireEvent{{Seq: want.Seq, Type: want.Type, Data: want.Data}}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	got, ok := stream.Next(ctx, nil, nil)
	require.False(t, ok, "cancelled reads must not deliver backlog events")
	require.Equal(t, Event{}, got)

	got, ok = stream.Next(context.Background(), nil, nil)
	require.True(t, ok)
	require.Equal(t, want, got, "cancelled reads must not consume a pending event")
}

func TestEventStreamPendingLiveInvalidatedByEnvironmentResyncAndDirectoryResync(t *testing.T) {
	ctx := context.Background()

	t.Run("pendingLive drops stale applied event when environment.resync arrives after last backlog item", func(t *testing.T) {
		live := make(chan []byte, 4)
		live <- []byte(`{"seq":2,"tenant_id":"tnt_1","project_id":"prj_1","instance_id":"ins_1","owner_id":"usr_1","type":"instance.updated","data":{"id":"ins_1","environment_id_status":"applied","environment_id_pending":false}}`)
		stream := &EventStream{
			backlog: []wireEvent{{Seq: 1, Type: "operation.updated", Data: json.RawMessage(`{"id":"op_1"}`)}},
			live:    live,
			filter:  eventFilter{tenantID: "tnt_1", userID: "usr_1", active: true, member: map[string]bool{"prj_1": true}},
			rollout: "complete",
			last:    1,
		}
		// 第一次 Next() 在消费最后一条 backlog 前将 live 中的 seq=2 缓入 pendingLive。
		first, ok := stream.Next(ctx, nil, nil)
		require.True(t, ok)
		require.Equal(t, int64(1), first.Seq)
		require.Len(t, stream.pendingLive, 1)

		// 随后闸门切换并发出 environment.resync，下一次 Next() 必须先丢弃 pendingLive 中的失效 applied 事件并返回 resync。
		live <- []byte(`{"type":"environment.resync"}`)
		second, ok := stream.Next(ctx, nil, nil)
		require.True(t, ok)
		require.Equal(t, EventResync, second.Type)
		require.Empty(t, stream.pendingLive)
	})

	t.Run("directory.resync notifies old owner scope=mine stream on instance transfer", func(t *testing.T) {
		live := make(chan []byte, 2)
		live <- []byte(`{"type":"directory.resync","tenant_id":"tnt_1","project_id":"prj_1","owner_id":"usr_new","user_id":"usr_old"}`)
		oldOwnerMine := &EventStream{
			live:   live,
			filter: eventFilter{tenantID: "tnt_1", userID: "usr_old", active: true, member: map[string]bool{"prj_1": true}},
		}
		ev, ok := oldOwnerMine.Next(ctx, nil, nil)
		require.True(t, ok)
		require.Equal(t, EventResync, ev.Type)
	})

	t.Run("ordinary live stream drains buffered environment.resync before emitting invalidated applied event", func(t *testing.T) {
		live := make(chan []byte, 4)
		live <- []byte(`{"seq":10,"tenant_id":"tnt_1","project_id":"prj_1","instance_id":"ins_1","owner_id":"usr_1","type":"instance.updated","data":{"id":"ins_1","environment_id_status":"applied","environment_id_pending":false}}`)
		live <- []byte(`{"type":"environment.resync"}`)
		stream := &EventStream{
			live:    live,
			filter:  eventFilter{tenantID: "tnt_1", userID: "usr_1", active: true, member: map[string]bool{"prj_1": true}},
			rollout: "complete",
			last:    9,
		}
		ev, ok := stream.Next(ctx, nil, nil)
		require.True(t, ok)
		require.Equal(t, EventResync, ev.Type, "buffered environment.resync must preempt invalidated applied event on first Next()")
		require.Empty(t, stream.pendingLive)
	})

	t.Run("pendingLive drops invisible notifications immediately and caps visible backlog at maxBacklog", func(t *testing.T) {
		live := make(chan []byte, 16)
		stream := &EventStream{
			live:    live,
			filter:  eventFilter{tenantID: "tnt_1", userID: "usr_1", active: true, member: map[string]bool{"prj_1": true}},
			rollout: "complete",
		}
		var seq int64
		sawOverflowResync := false
		for round := 0; round < 400; round++ {
			for i := 0; i < 8; i++ {
				seq++
				tenantID := "tnt_1"
				if i%2 == 1 {
					tenantID = "tnt_other"
				}
				live <- []byte(`{"seq":` + jsonNumber(seq) + `,"tenant_id":"` + tenantID + `","project_id":"prj_1","instance_id":"ins_1","owner_id":"usr_1","type":"instance.updated","data":{"id":"ins_1"}}`)
			}
			ev, ok := stream.Next(ctx, nil, nil)
			require.True(t, ok)
			require.LessOrEqual(t, len(stream.pendingLive), maxBacklog, "pendingLive must never exceed maxBacklog")
			if ev.Type == EventResync {
				sawOverflowResync = true
			}
		}
		require.True(t, sawOverflowResync, "slow stream exceeding maxBacklog visible events must collapse into resync")
	})

	t.Run("resync draining preserves instance.warning and subsequent live events without dropping them", func(t *testing.T) {
		live := make(chan []byte, 4)
		live <- []byte(`{"type":"environment.resync"}`)
		live <- []byte(`{"seq":11,"tenant_id":"tnt_1","project_id":"prj_1","instance_id":"ins_1","owner_id":"usr_1","type":"instance.warning","data":{"instance_id":"ins_1","code":"egress_blocked"}}`)
		live <- []byte(`{"seq":12,"tenant_id":"tnt_1","project_id":"prj_1","instance_id":"ins_1","owner_id":"usr_1","type":"instance.updated","data":{"id":"ins_1","state":"running"}}`)
		stream := &EventStream{
			live:    live,
			filter:  eventFilter{tenantID: "tnt_1", userID: "usr_1", active: true, member: map[string]bool{"prj_1": true}},
			rollout: "pending",
			last:    10,
		}
		first, ok := stream.Next(ctx, nil, nil)
		require.True(t, ok)
		require.Equal(t, EventResync, first.Type)

		second, ok := stream.Next(ctx, nil, nil)
		require.True(t, ok)
		require.Equal(t, int64(11), second.Seq)
		require.Equal(t, "instance.warning", second.Type)

		third, ok := stream.Next(ctx, nil, nil)
		require.True(t, ok)
		require.Equal(t, int64(12), third.Seq)
		require.Equal(t, "instance.updated", third.Type)
	})

	t.Run("directory.resync prunes only the transferred instance when instance_id is present while keeping same-project sibling warnings", func(t *testing.T) {
		live := make(chan []byte, 6)
		live <- []byte(`{"seq":10,"tenant_id":"tnt_1","project_id":"prj_1","instance_id":"ins_a","owner_id":"usr_old","type":"instance.warning","data":{"instance_id":"ins_a"}}`)
		live <- []byte(`{"seq":11,"tenant_id":"tnt_1","project_id":"prj_1","instance_id":"ins_b","owner_id":"usr_old","type":"instance.warning","data":{"instance_id":"ins_b"}}`)
		live <- []byte(`{"type":"directory.resync","tenant_id":"tnt_1","project_id":"prj_1","instance_id":"ins_a","owner_id":"usr_new","user_id":"usr_old"}`)
		live <- []byte(`{"seq":12,"tenant_id":"tnt_1","project_id":"prj_1","instance_id":"ins_a","owner_id":"usr_new","type":"instance.warning","data":{"instance_id":"ins_a"}}`)
		live <- []byte(`{"seq":13,"tenant_id":"tnt_1","project_id":"prj_1","instance_id":"ins_b","owner_id":"usr_old","type":"instance.warning","data":{"instance_id":"ins_b"}}`)
		stream := &EventStream{
			live: live,
			filter: eventFilter{
				tenantID: "tnt_1", userID: "usr_old", active: true,
				member: map[string]bool{"prj_1": true},
			},
			last: 9,
		}
		first, ok := stream.Next(ctx, nil, nil)
		require.True(t, ok)
		require.Equal(t, EventResync, first.Type)

		second, ok := stream.Next(ctx, nil, nil)
		require.True(t, ok)
		require.Equal(t, int64(11), second.Seq)
		require.Equal(t, "instance.warning", second.Type)

		third, ok := stream.Next(ctx, nil, nil)
		require.True(t, ok)
		require.Equal(t, int64(13), third.Seq)
		require.Equal(t, "instance.warning", third.Type)
		require.Empty(t, stream.pendingLive)
	})

	t.Run("directory.resync without instance_id falls back to pruning the affected project while preserving other projects", func(t *testing.T) {
		live := make(chan []byte, 4)
		live <- []byte(`{"seq":10,"tenant_id":"tnt_1","project_id":"prj_1","instance_id":"ins_1","owner_id":"usr_old","type":"instance.warning","data":{"instance_id":"ins_1"}}`)
		live <- []byte(`{"seq":11,"tenant_id":"tnt_1","project_id":"prj_2","instance_id":"ins_2","owner_id":"usr_old","type":"instance.warning","data":{"instance_id":"ins_2"}}`)
		live <- []byte(`{"type":"directory.resync","tenant_id":"tnt_1","project_id":"prj_1","owner_id":"usr_new","user_id":"usr_old"}`)
		stream := &EventStream{
			live: live,
			filter: eventFilter{
				tenantID: "tnt_1", userID: "usr_old", active: true,
				member: map[string]bool{"prj_1": true, "prj_2": true},
			},
			last: 9,
		}
		first, ok := stream.Next(ctx, nil, nil)
		require.True(t, ok)
		require.Equal(t, EventResync, first.Type)

		second, ok := stream.Next(ctx, nil, nil)
		require.True(t, ok)
		require.Equal(t, int64(11), second.Seq)
		require.Equal(t, "instance.warning", second.Type)
		require.Empty(t, stream.pendingLive)
	})

	t.Run("environment.resync drops pre-notification warnings together with their state transitions instead of orphaning stale restart warnings", func(t *testing.T) {
		live := make(chan []byte, 6)
		live <- []byte(`{"seq":6,"tenant_id":"tnt_1","project_id":"prj_1","instance_id":"ins_1","owner_id":"usr_1","type":"instance.warning","data":{"instance_id":"ins_1","code":"model_restart_required"}}`)
		live <- []byte(`{"seq":7,"tenant_id":"tnt_1","project_id":"prj_1","instance_id":"ins_1","owner_id":"usr_1","type":"instance.updated","data":{"id":"ins_1","state":"restarting"}}`)
		live <- []byte(`{"seq":8,"tenant_id":"tnt_1","project_id":"prj_1","instance_id":"ins_1","owner_id":"usr_1","type":"instance.updated","data":{"id":"ins_1","state":"running"}}`)
		live <- []byte(`{"type":"environment.resync"}`)
		live <- []byte(`{"seq":9,"tenant_id":"tnt_1","project_id":"prj_1","instance_id":"ins_1","owner_id":"usr_1","type":"instance.warning","data":{"instance_id":"ins_1","code":"egress_policy_fallback"}}`)
		stream := &EventStream{
			live:    live,
			filter:  eventFilter{tenantID: "tnt_1", userID: "usr_1", active: true, member: map[string]bool{"prj_1": true}},
			rollout: "complete",
			last:    5,
		}
		first, ok := stream.Next(ctx, nil, nil)
		require.True(t, ok)
		require.Equal(t, EventResync, first.Type)

		second, ok := stream.Next(ctx, nil, nil)
		require.True(t, ok)
		require.Equal(t, int64(9), second.Seq)
		require.Equal(t, "instance.warning", second.Type)
		require.Empty(t, stream.pendingLive)
	})

	t.Run("directory.resync keeps sibling instance state transitions alongside its warning so run boundaries stay intact", func(t *testing.T) {
		live := make(chan []byte, 6)
		live <- []byte(`{"seq":6,"tenant_id":"tnt_1","project_id":"prj_1","instance_id":"ins_b","owner_id":"usr_old","type":"instance.warning","data":{"instance_id":"ins_b","code":"model_restart_required"}}`)
		live <- []byte(`{"seq":7,"tenant_id":"tnt_1","project_id":"prj_1","instance_id":"ins_b","owner_id":"usr_old","type":"instance.updated","data":{"id":"ins_b","state":"restarting"}}`)
		live <- []byte(`{"seq":8,"tenant_id":"tnt_1","project_id":"prj_1","instance_id":"ins_b","owner_id":"usr_old","type":"instance.updated","data":{"id":"ins_b","state":"running"}}`)
		live <- []byte(`{"type":"directory.resync","tenant_id":"tnt_1","project_id":"prj_1","instance_id":"ins_a","owner_id":"usr_new","user_id":"usr_old"}`)
		stream := &EventStream{
			live: live,
			filter: eventFilter{
				tenantID: "tnt_1", userID: "usr_old", active: true,
				member: map[string]bool{"prj_1": true},
			},
			last: 5,
		}
		first, ok := stream.Next(ctx, nil, nil)
		require.True(t, ok)
		require.Equal(t, EventResync, first.Type)

		for _, want := range []struct {
			seq int64
			typ string
		}{{6, "instance.warning"}, {7, "instance.updated"}, {8, "instance.updated"}} {
			got, ok := stream.Next(ctx, nil, nil)
			require.True(t, ok)
			require.Equal(t, want.seq, got.Seq)
			require.Equal(t, want.typ, got.Type)
		}
		require.Empty(t, stream.pendingLive)
	})
}

func jsonNumber(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}
