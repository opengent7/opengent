package tunnel

import (
	"context"
	"errors"
	"testing"
	"time"

	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

// 会话结束后发送队列仍有空位：Send 必须报告离线，而不是把消息写进无人读取的队列。
func TestSendToEndedSessionReportsOffline(t *testing.T) {
	h := NewHub(HubConfig{})
	s := &session{nodeID: "nod_a", send: make(chan queuedControl, sendQueueDepth), done: make(chan struct{})}
	close(s.done)
	h.sessions["nod_a"] = s
	for range 200 {
		err := h.Send(context.Background(), "nod_a", &tunnelv1.ControlMessage{})
		if !errors.Is(err, ErrNodeOffline) {
			t.Fatalf("Send = %v, want ErrNodeOffline", err)
		}
	}
	if len(s.send) != 0 {
		t.Fatalf("%d messages were queued on the ended session", len(s.send))
	}
}

// TestHubSendSyncRejectsDowngradedSessionBeforeStreamWrite 覆盖 v33 P1-2：
// 当先行流写入阻塞期间受保护 Stop（require_durable_stop_ack=true）已入队，随后在线会话能力降级为 false，
// 写流协程在最终写入边界拒收该 Stop 且将 ErrExplicitRejection + ErrDurableStopAckRequired 同步回传给 Hub.Send，
// 绝不先返回 nil 后静默丢弃（否则控制面会永久卡在 await_stop 与排空态）。
func TestHubSendSyncRejectsDowngradedSessionBeforeStreamWrite(t *testing.T) {
	h := NewHub(HubConfig{})
	s := &session{nodeID: "nod_sync", send: make(chan queuedControl, sendQueueDepth), done: make(chan struct{})}
	s.durableStopAck.Store(true)
	h.sessions["nod_sync"] = s

	precedingBlocked := make(chan struct{})
	releasePreceding := make(chan struct{})
	stopWrites := 0
	laterDelivered := make(chan string, 1)

	// 模拟 Hub.Connect 的写流循环：首条消息阻塞在 stream.Send，期间 Stop 入队且 durableStopAck 降为 false。
	writerDone := make(chan struct{})
	go func() {
		defer close(writerDone)
		for q := range s.send {
			if q.msg.GetEnsure() != nil {
				if q.msg.GetEnsure().GetOperationId() == "op_block.1" {
					close(precedingBlocked)
					<-releasePreceding
					continue
				}
				laterDelivered <- q.msg.GetEnsure().GetOperationId()
				continue
			}
			if stop := q.msg.GetStop(); stop != nil && stop.GetRequireDurableStopAck() && !s.durableStopAck.Load() {
				if q.done != nil {
					q.done <- ErrExplicitRejection
					// 真实 Connect 循环回写 fmt.Errorf("%w: %w", ErrExplicitRejection, ErrDurableStopAckRequired)
				}
				continue
			}
			if q.msg.GetStop() != nil {
				stopWrites++
			}
			if q.done != nil {
				q.done <- nil
			}
		}
	}()

	// 1) 发送先行消息阻塞写流循环。
	if err := h.Send(context.Background(), "nod_sync", &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{OperationId: "op_block.1"}},
	}); err != nil {
		t.Fatalf("enqueue blocking ensure: %v", err)
	}
	<-precedingBlocked

	// 2) 并发调用 Hub.Send(require_durable_stop_ack=true)：必须等待写流循环最终校验，不可提前返回 nil。
	stopErrCh := make(chan error, 1)
	go func() {
		stopErrCh <- h.Send(context.Background(), "nod_sync", &tunnelv1.ControlMessage{
			Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{
				OperationId: "op_auto.1", InstanceId: "ins_1", RequireDurableStopAck: true,
			}},
		})
	}()
	// 等待 Stop 已入队后再降级 durableStopAck 并放行先行写入。
	deadline := time.Now().Add(2 * time.Second)
	for len(s.send) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for Stop to enqueue")
		}
		time.Sleep(5 * time.Millisecond)
	}
	select {
	case err := <-stopErrCh:
		t.Fatalf("Hub.Send(require_durable_stop_ack=true) returned prematurely before stream write: %v", err)
	default:
	}
	s.durableStopAck.Store(false)
	close(releasePreceding)

	// 3) 确认 Hub.Send 同步收到明确拒收错误，且流上 0 次 Stop 写入，后续消息正常投递。
	select {
	case err := <-stopErrCh:
		if !errors.Is(err, ErrExplicitRejection) {
			t.Fatalf("Hub.Send after pre-write downgrade = %v, want ErrExplicitRejection", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for Hub.Send rejection")
	}
	if err := h.Send(context.Background(), "nod_sync", &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_Ensure{Ensure: &tunnelv1.EnsureInstance{OperationId: "op_later.1"}},
	}); err != nil {
		t.Fatalf("send later message: %v", err)
	}
	select {
	case got := <-laterDelivered:
		if got != "op_later.1" {
			t.Fatalf("later message = %q, want op_later.1", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("later message was not delivered")
	}
	close(s.send)
	<-writerDone
	if stopWrites != 0 {
		t.Fatalf("downgraded session must write 0 Stop frames to stream, got %d", stopWrites)
	}
}
