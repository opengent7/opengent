package tunnel

import (
	"context"
	"errors"
	"testing"

	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

// 会话结束后发送队列仍有空位：Send 必须报告离线，而不是把消息写进无人读取的队列。
func TestSendToEndedSessionReportsOffline(t *testing.T) {
	h := NewHub(HubConfig{})
	s := &session{nodeID: "nod_a", send: make(chan *tunnelv1.ControlMessage, sendQueueDepth), done: make(chan struct{})}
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
