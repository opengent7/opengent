package gateway

import (
	"context"
	"log/slog"
	"sync"
	"testing"
	"time"
)

type recordingActivity struct {
	mu    sync.Mutex
	calls []string
	done  chan struct{}
}

func (r *recordingActivity) TouchActivity(_ context.Context, tenantID, instanceID string) error {
	r.mu.Lock()
	r.calls = append(r.calls, tenantID+"/"+instanceID)
	r.mu.Unlock()
	r.done <- struct{}{}
	return nil
}

func TestTouchIsThrottledPerInstance(t *testing.T) {
	rec := &recordingActivity{done: make(chan struct{}, 10)}
	now := time.Date(2026, 10, 12, 8, 0, 0, 0, time.UTC)
	p := NewInstanceProxy(InstanceOptions{
		Logger: slog.New(slog.DiscardHandler), EnvDomain: "env.test", Activity: rec,
		Now: func() time.Time { return now },
	}).(*instanceProxy)
	a := Route{InstanceID: "ins_a", TenantID: "tnt_1"}
	wait := func(n int) {
		t.Helper()
		for i := 0; i < n; i++ {
			select {
			case <-rec.done:
			case <-time.After(2 * time.Second):
				t.Fatalf("expected %d touches", n)
			}
		}
	}
	p.touch(a, false)
	p.touch(a, false) // 节流：同一实例 30 秒内只记录一次
	p.touch(Route{InstanceID: "ins_b", TenantID: "tnt_1"}, false)
	wait(2)
	now = now.Add(activityInterval)
	p.touch(a, false)
	p.touch(a, true) // WebSocket 期间与断开时强制记录
	wait(2)
	p.touch(Route{InstanceID: "ins_c"}, true) // 没有租户的路由不记录
	select {
	case <-rec.done:
		t.Fatal("route without tenant must not be recorded")
	case <-time.After(100 * time.Millisecond):
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	count := map[string]int{}
	for _, c := range rec.calls {
		count[c]++
	}
	if len(rec.calls) != 4 || count["tnt_1/ins_a"] != 3 || count["tnt_1/ins_b"] != 1 {
		t.Fatalf("touches: %v", rec.calls)
	}
}
