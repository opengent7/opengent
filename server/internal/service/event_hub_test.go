package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pubsub"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

type fakeEventBus struct {
	mu              sync.Mutex
	subscribeCalls  int
	activeUpstreams int
	upstream        chan []byte
	subscribeErr    error
	subscribeGate   chan struct{}
	bufSize         int
}

func newFakeEventBus(bufSize int) *fakeEventBus {
	if bufSize <= 0 {
		bufSize = 4096
	}
	return &fakeEventBus{bufSize: bufSize}
}

func (b *fakeEventBus) Subscribe(ctx context.Context, channel string) (<-chan []byte, error) {
	if channel != EventChannel {
		return nil, fmt.Errorf("unexpected channel %q", channel)
	}
	b.mu.Lock()
	b.subscribeCalls++
	gate := b.subscribeGate
	subErr := b.subscribeErr
	b.mu.Unlock()

	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if subErr != nil {
		return nil, subErr
	}

	ch := make(chan []byte, b.bufSize)
	b.mu.Lock()
	b.upstream = ch
	b.activeUpstreams++
	b.mu.Unlock()

	context.AfterFunc(ctx, func() {
		b.closeChannel(ch)
	})
	return ch, nil
}

func (b *fakeEventBus) closeChannel(ch chan []byte) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.upstream == ch {
		b.upstream = nil
		b.activeUpstreams--
		close(ch)
	}
}

func (b *fakeEventBus) emit(payload []byte) bool {
	b.mu.Lock()
	ch := b.upstream
	if ch == nil {
		b.mu.Unlock()
		return false
	}
	ch <- payload
	b.mu.Unlock()
	return true
}

func (b *fakeEventBus) disconnect() {
	b.mu.Lock()
	ch := b.upstream
	if ch != nil {
		b.upstream = nil
		b.activeUpstreams--
		close(ch)
	}
	b.mu.Unlock()
}

func (b *fakeEventBus) stats() (subscribeCalls, activeUpstreams int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.subscribeCalls, b.activeUpstreams
}

type eventNextResult struct {
	ev Event
	ok bool
}

func recvWithTimeout[T any](t *testing.T, ch <-chan T, desc string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", desc)
		var zero T
		return zero
	}
}

func waitForGoroutinesToSettle(t *testing.T, baseline int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		runtime.GC()
		if runtime.NumGoroutine() <= baseline+1 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	require.LessOrEqual(t, runtime.NumGoroutine(), baseline+1, "goroutine leak detected")
}

func TestEventHubRoutingBoundaryMatrix(t *testing.T) {
	bus := newFakeEventBus(64)
	hub := newEventHub(bus, slog.New(slog.NewTextHandler(io.Discard, nil)))

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	subA, err := hub.subscribe(ctx, "tnt_a")
	require.NoError(t, err)
	defer subA.close()
	chA := subA.ch

	subB, err := hub.subscribe(ctx, "tnt_b")
	require.NoError(t, err)
	defer subB.close()
	chB := subB.ch

	cases := []struct {
		name        string
		payload     string
		wantA       bool
		wantB       bool
		wantErr     bool
		wantType    string
		wantSeq     int64
		wantTenant  string
		wantUserID  string
		wantProject string
	}{
		{
			name:        "tenant-scoped instance.updated routes only to owning tenant",
			payload:     `{"seq":1,"tenant_id":"tnt_a","project_id":"prj_1","instance_id":"ins_1","owner_id":"usr_1","type":"instance.updated","data":{"id":"ins_1"}}`,
			wantA:       true,
			wantB:       false,
			wantType:    "instance.updated",
			wantSeq:     1,
			wantTenant:  "tnt_a",
			wantProject: "prj_1",
		},
		{
			name:        "tenant-scoped operation.updated routes only to owning tenant",
			payload:     `{"seq":2,"tenant_id":"tnt_b","project_id":"prj_2","instance_id":"ins_2","owner_id":"usr_2","type":"operation.updated","data":{"id":"op_2"}}`,
			wantA:       false,
			wantB:       true,
			wantType:    "operation.updated",
			wantSeq:     2,
			wantTenant:  "tnt_b",
			wantProject: "prj_2",
		},
		{
			name:        "tenant-scoped instance.warning routes only to owning tenant",
			payload:     `{"seq":3,"tenant_id":"tnt_a","project_id":"prj_1","instance_id":"ins_1","owner_id":"usr_1","type":"instance.warning","data":{"code":"egress_blocked"}}`,
			wantA:       true,
			wantB:       false,
			wantType:    "instance.warning",
			wantSeq:     3,
			wantTenant:  "tnt_a",
			wantProject: "prj_1",
		},
		{
			name:        "tenant-scoped directory.resync routes only to owning tenant",
			payload:     `{"type":"directory.resync","tenant_id":"tnt_a","project_id":"prj_1","instance_id":"ins_1","owner_id":"usr_new","user_id":"usr_old"}`,
			wantA:       true,
			wantB:       false,
			wantType:    EventDirectoryResync,
			wantTenant:  "tnt_a",
			wantUserID:  "usr_old",
			wantProject: "prj_1",
		},
		{
			name:       "tenant-scoped access.changed routes only to owning tenant",
			payload:    `{"type":"access.changed","tenant_id":"tnt_b","user_id":"usr_2"}`,
			wantA:      false,
			wantB:      true,
			wantType:   EventAccessChanged,
			wantTenant: "tnt_b",
			wantUserID: "usr_2",
		},
		{
			name:       "tenant status access.changed with null user_id routes only to owning tenant",
			payload:    `{"type":"access.changed","tenant_id":"tnt_a","user_id":null}`,
			wantA:      true,
			wantB:      false,
			wantType:   EventAccessChanged,
			wantTenant: "tnt_a",
		},
		{
			name:       "global user access.changed with null tenant_id broadcasts to all tenants",
			payload:    `{"type":"access.changed","tenant_id":null,"user_id":"usr_global"}`,
			wantA:      true,
			wantB:      true,
			wantType:   EventAccessChanged,
			wantUserID: "usr_global",
		},
		{
			name:       "global user access.changed with empty tenant_id broadcasts to all tenants",
			payload:    `{"type":"access.changed","tenant_id":"","user_id":"usr_global2"}`,
			wantA:      true,
			wantB:      true,
			wantType:   EventAccessChanged,
			wantUserID: "usr_global2",
		},
		{
			name:     "global environment.resync broadcasts to all tenants",
			payload:  `{"type":"environment.resync","seq":42}`,
			wantA:    true,
			wantB:    true,
			wantType: EventEnvironmentResync,
			wantSeq:  42,
		},
		{
			name:       "environment.resync with non-empty tenant_id still broadcasts to all tenants",
			payload:    `{"type":"environment.resync","tenant_id":"tnt_a","seq":43}`,
			wantA:      true,
			wantB:      true,
			wantType:   EventEnvironmentResync,
			wantSeq:    43,
			wantTenant: "tnt_a",
		},
		{
			name:     "unknown tenant-less event broadcasts fail-safe to all tenants",
			payload:  `{"type":"future.global","seq":99}`,
			wantA:    true,
			wantB:    true,
			wantType: "future.global",
			wantSeq:  99,
		},
		{
			name:    "malformed JSON broadcasts fail-safe with parseErr to all tenants",
			payload: `{"type":"instance.updated", broken`,
			wantA:   true,
			wantB:   true,
			wantErr: true,
		},
		{
			name:    "wrong-type tenant_id broadcasts fail-safe with parseErr to all tenants",
			payload: `{"type":"instance.updated","tenant_id":12345}`,
			wantA:   true,
			wantB:   true,
			wantErr: true,
		},
		{
			name:    "event for tenant with no subscribers is ignored without affecting others",
			payload: `{"seq":50,"tenant_id":"tnt_absent","project_id":"prj_9","instance_id":"ins_9","owner_id":"usr_9","type":"instance.updated","data":{"id":"ins_9"}}`,
			wantA:   false,
			wantB:   false,
		},
	}

	readEvent := func(t *testing.T, ch <-chan routedEvent, want bool, label string) (routedEvent, bool) {
		t.Helper()
		if want {
			select {
			case ev, ok := <-ch:
				require.True(t, ok, "%s channel unexpectedly closed", label)
				return ev, true
			case <-time.After(time.Second):
				t.Fatalf("timed out waiting for event on %s", label)
			}
		}
		select {
		case ev := <-ch:
			t.Fatalf("unexpected event delivered to %s: %+v", label, ev)
		case <-time.After(15 * time.Millisecond):
		}
		return routedEvent{}, false
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.True(t, bus.emit([]byte(tc.payload)))
			if ev, got := readEvent(t, chA, tc.wantA, "tnt_a"); got {
				if tc.wantErr {
					require.Error(t, ev.parseErr)
				} else {
					require.NoError(t, ev.parseErr)
					require.Equal(t, tc.wantType, ev.wire.Type)
					require.Equal(t, tc.wantSeq, ev.wire.Seq)
					require.Equal(t, tc.wantTenant, ev.wire.TenantID)
					require.Equal(t, tc.wantUserID, ev.wire.UserID)
					require.Equal(t, tc.wantProject, ev.wire.ProjectID)
				}
			}
			if ev, got := readEvent(t, chB, tc.wantB, "tnt_b"); got {
				if tc.wantErr {
					require.Error(t, ev.parseErr)
				} else {
					require.NoError(t, ev.parseErr)
					require.Equal(t, tc.wantType, ev.wire.Type)
					require.Equal(t, tc.wantSeq, ev.wire.Seq)
					require.Equal(t, tc.wantTenant, ev.wire.TenantID)
					require.Equal(t, tc.wantUserID, ev.wire.UserID)
					require.Equal(t, tc.wantProject, ev.wire.ProjectID)
				}
			}
		})
	}
}

func TestEventHubSingleUpstreamAndIdleTeardown(t *testing.T) {
	runtime.GC()
	baseline := runtime.NumGoroutine()

	bus := newFakeEventBus(64)
	hub := newEventHub(bus, slog.New(slog.NewTextHandler(io.Discard, nil)))

	const tenants = 10
	const subsPerTenant = 5
	cancels := make([]context.CancelFunc, 0, tenants*subsPerTenant)
	var lastCh <-chan routedEvent
	var lastCancel context.CancelFunc

	for ti := range tenants {
		tid := fmt.Sprintf("tnt_%03d", ti)
		for si := range subsPerTenant {
			ctx, cancel := context.WithCancel(t.Context())
			sub, err := hub.subscribe(ctx, tid)
			require.NoError(t, err)
			if ti == tenants-1 && si == subsPerTenant-1 {
				lastCh, lastCancel = sub.ch, cancel
			} else {
				cancels = append(cancels, cancel)
			}
		}
	}

	calls, active := bus.stats()
	require.Equal(t, 1, calls, "all subscribers across all tenants must share a single upstream Subscribe")
	require.Equal(t, 1, active)

	for _, cancel := range cancels {
		cancel()
	}
	require.Eventually(t, func() bool {
		_, activeNow := bus.stats()
		return activeNow == 1
	}, time.Second, 5*time.Millisecond)

	require.True(t, bus.emit([]byte(`{"seq":7,"tenant_id":"tnt_009","type":"instance.updated","data":{"id":"ins_7"}}`)))
	select {
	case ev, ok := <-lastCh:
		require.True(t, ok)
		require.Equal(t, int64(7), ev.wire.Seq)
	case <-time.After(time.Second):
		t.Fatal("last remaining subscriber did not receive event")
	}

	lastCancel()
	require.Eventually(t, func() bool {
		_, activeNow := bus.stats()
		return activeNow == 0
	}, time.Second, 5*time.Millisecond)
	waitForGoroutinesToSettle(t, baseline)

	ctx2, cancel2 := context.WithCancel(t.Context())
	defer cancel2()
	sub2, err := hub.subscribe(ctx2, "tnt_001")
	require.NoError(t, err)
	ch2 := sub2.ch
	calls, active = bus.stats()
	require.Equal(t, 2, calls)
	require.Equal(t, 1, active)

	require.True(t, bus.emit([]byte(`{"seq":8,"tenant_id":"tnt_001","type":"instance.updated","data":{"id":"ins_8"}}`)))
	select {
	case ev, ok := <-ch2:
		require.True(t, ok)
		require.Equal(t, int64(8), ev.wire.Seq)
	case <-time.After(time.Second):
		t.Fatal("generation 2 subscriber did not receive event")
	}
	cancel2()
	waitForGoroutinesToSettle(t, baseline)
}

func drainClosedWithTimeout(t *testing.T, ch <-chan routedEvent, timeout time.Duration, desc string) int {
	t.Helper()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	drained := 0
	for {
		select {
		case _, ok := <-ch:
			if !ok {
				return drained
			}
			drained++
		case <-timer.C:
			t.Fatalf("timed out waiting for %s to close after draining %d events", desc, drained)
		}
	}
}

func emitAndDrainBurstWaves(
	t *testing.T,
	bus *fakeEventBus,
	healthy []<-chan routedEvent,
	tenantID string,
	projectID string,
	instanceID string,
	ownerID string,
	waves int,
	waveSize int,
) int64 {
	t.Helper()
	require.Less(t, waveSize, eventSubscriberBuffer, "waveSize must stay below subscriber buffer so healthy readers never overflow under CPU starvation")
	require.Greater(t, waves*waveSize, eventSubscriberBuffer, "total burst must exceed subscriber buffer to exercise slow-client eviction")

	var received atomic.Int64
	for wave := range waves {
		var waveWG sync.WaitGroup
		errCh := make(chan error, len(healthy))
		for idx, ch := range healthy {
			waveWG.Go(func() {
				timer := time.NewTimer(5 * time.Second)
				defer timer.Stop()
				for i := range waveSize {
					select {
					case ev, ok := <-ch:
						if !ok {
							errCh <- fmt.Errorf("healthy subscriber %d closed prematurely during wave %d event %d", idx, wave, i)
							return
						}
						if ev.wire.TenantID != tenantID {
							errCh <- fmt.Errorf("healthy subscriber %d got unexpected tenant %q during wave %d event %d", idx, ev.wire.TenantID, wave, i)
							return
						}
						received.Add(1)
					case <-timer.C:
						errCh <- fmt.Errorf("healthy subscriber %d timed out draining wave %d event %d", idx, wave, i)
						return
					}
				}
			})
		}

		waveStart := int64(wave*waveSize) + 1
		for i := range waveSize {
			seq := waveStart + int64(i)
			payload := fmt.Sprintf(
				`{"seq":%d,"tenant_id":%q,"project_id":%q,"instance_id":%q,"owner_id":%q,"type":"instance.updated","data":{"id":%q}}`,
				seq, tenantID, projectID, instanceID, ownerID, instanceID,
			)
			require.True(t, bus.emit([]byte(payload)))
		}

		waveWG.Wait()
		close(errCh)
		for err := range errCh {
			require.NoError(t, err)
		}
	}
	return received.Load()
}

func TestEventHubSlowClientIsolation(t *testing.T) {
	t.Run("cross-tenant burst evicts 0 of 495 stalled unrelated subscribers", func(t *testing.T) {
		bus := newFakeEventBus(1024)
		hub := newEventHub(bus, slog.New(slog.NewTextHandler(io.Discard, nil)))
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		const numTenants = 100
		const subsPerTenant = 5
		const waveSize = 125
		const waves = 4
		const burst = waveSize * waves

		healthyA := make([]<-chan routedEvent, subsPerTenant)
		for i := range subsPerTenant {
			sub, err := hub.subscribe(ctx, "tnt_000")
			require.NoError(t, err)
			healthyA[i] = sub.ch
		}

		otherSubs := make([]<-chan routedEvent, 0, (numTenants-1)*subsPerTenant)
		for ti := 1; ti < numTenants; ti++ {
			tid := fmt.Sprintf("tnt_%03d", ti)
			for range subsPerTenant {
				sub, err := hub.subscribe(ctx, tid)
				require.NoError(t, err)
				otherSubs = append(otherSubs, sub.ch)
			}
		}

		received := emitAndDrainBurstWaves(t, bus, healthyA, "tnt_000", "prj_0", "ins_0", "usr_0", waves, waveSize)
		require.Equal(t, int64(burst*subsPerTenant), received)

		require.True(t, bus.emit([]byte(`{"type":"environment.resync","seq":999}`)))
		evicted := 0
		for _, ch := range otherSubs {
			select {
			case ev, ok := <-ch:
				if !ok || ev.wire.Type != EventEnvironmentResync {
					evicted++
				}
			case <-time.After(time.Second):
				t.Fatal("unrelated subscriber did not receive post-burst probe")
			}
		}
		require.Zero(t, evicted, "zero unrelated tenants may be evicted during noisy-neighbor burst")
	})

	t.Run("same-tenant slow client evicts only that stalled subscriber while healthy siblings and other tenants stay unaffected", func(t *testing.T) {
		bus := newFakeEventBus(1024)
		hub := newEventHub(bus, slog.New(slog.NewTextHandler(io.Discard, nil)))
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		const healthyCount = 9
		const waveSize = 125
		const waves = 4
		const burst = waveSize * waves

		stalledSubA, err := hub.subscribe(ctx, "tnt_a")
		require.NoError(t, err)
		stalledA := stalledSubA.ch

		healthyA := make([]<-chan routedEvent, healthyCount)
		for i := range healthyCount {
			sub, subErr := hub.subscribe(ctx, "tnt_a")
			require.NoError(t, subErr)
			healthyA[i] = sub.ch
		}

		stalledOther := make([]<-chan routedEvent, 20)
		for i := range stalledOther {
			sub, subErr := hub.subscribe(ctx, fmt.Sprintf("tnt_other_%02d", i))
			require.NoError(t, subErr)
			stalledOther[i] = sub.ch
		}

		start := time.Now()
		received := emitAndDrainBurstWaves(t, bus, healthyA, "tnt_a", "prj_a", "ins_a", "usr_a", waves, waveSize)
		elapsed := time.Since(start)
		require.Equal(t, int64(burst*healthyCount), received)
		require.Less(t, elapsed, 2*time.Second)

		drained := drainClosedWithTimeout(t, stalledA, time.Second, "evicted stalled same-tenant subscriber")
		require.Equal(t, eventSubscriberBuffer, drained)

		require.True(t, bus.emit([]byte(`{"type":"environment.resync","seq":1001}`)))
		for i, ch := range stalledOther {
			select {
			case ev, ok := <-ch:
				require.True(t, ok, "unrelated subscriber %d was unexpectedly closed", i)
				require.Equal(t, EventEnvironmentResync, ev.wire.Type)
			case <-time.After(time.Second):
				t.Fatalf("unrelated subscriber %d did not receive probe", i)
			}
		}
	})

	t.Run("global broadcast evicts only a full subscriber while delivering to all healthy ones", func(t *testing.T) {
		bus := newFakeEventBus(512)
		hub := newEventHub(bus, slog.New(slog.NewTextHandler(io.Discard, nil)))
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		fullSubHandle, err := hub.subscribe(ctx, "tnt_full")
		require.NoError(t, err)
		fullSub := fullSubHandle.ch
		healthySubHandle, err := hub.subscribe(ctx, "tnt_ok")
		require.NoError(t, err)
		healthySub := healthySubHandle.ch

		for seq := int64(1); seq <= eventSubscriberBuffer; seq++ {
			require.True(t, bus.emit([]byte(fmt.Sprintf(`{"seq":%d,"tenant_id":"tnt_full","type":"instance.updated","data":{}}`, seq))))
		}
		require.Eventually(t, func() bool { return len(fullSub) == eventSubscriberBuffer }, time.Second, 5*time.Millisecond)

		require.True(t, bus.emit([]byte(`{"type":"environment.resync","seq":777}`)))

		select {
		case ev, ok := <-healthySub:
			require.True(t, ok)
			require.Equal(t, EventEnvironmentResync, ev.wire.Type)
		case <-time.After(time.Second):
			t.Fatal("healthy subscriber missed global broadcast")
		}

		// external: Go map iteration order is randomized, so flush the hub pump before draining fullSub so broadcast eviction completes first.
		flushCtx, flushCancel := context.WithTimeout(ctx, time.Second)
		defer flushCancel()
		healthySubHandle.flush(flushCtx)
		require.NoError(t, flushCtx.Err(), "timed out flushing hub after global broadcast")

		drained := drainClosedWithTimeout(t, fullSub, time.Second, "evicted full subscriber")
		require.Equal(t, eventSubscriberBuffer, drained)
	})
}

func TestEventHubUpstreamDisconnectResyncAndNoLeak(t *testing.T) {
	runtime.GC()
	baseline := runtime.NumGoroutine()

	bus := newFakeEventBus(64)
	hub := newEventHub(bus, slog.New(slog.NewTextHandler(io.Discard, nil)))

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	const totalSubs = 50
	streams := make([]*EventStream, 0, totalSubs)
	for i := range totalSubs {
		tid := fmt.Sprintf("tnt_%02d", i%10)
		sub, err := hub.subscribe(ctx, tid)
		require.NoError(t, err)
		streams = append(streams, &EventStream{
			routed:      sub.ch,
			flushRouted: sub.flush,
			unsubscribe: sub.close,
			filter:      eventFilter{tenantID: tid, userID: "usr_1", active: true, all: true},
			logger:      slog.New(slog.NewTextHandler(io.Discard, nil)),
		})
	}

	bus.disconnect()

	var wg sync.WaitGroup
	for i, st := range streams {
		wg.Go(func() {
			readCtx, readCancel := context.WithTimeout(ctx, 2*time.Second)
			defer readCancel()
			_, ok := st.Next(readCtx, nil, nil)
			if ok || readCtx.Err() != nil {
				t.Errorf("stream %d did not close cleanly on upstream disconnect (ok=%v err=%v)", i, ok, readCtx.Err())
			}
		})
	}
	wg.Wait()
	waitForGoroutinesToSettle(t, baseline)

	sub2, err := hub.subscribe(ctx, "tnt_00")
	require.NoError(t, err)
	defer sub2.close()
	routed2 := sub2.ch

	require.True(t, bus.emit([]byte(`{"seq":101,"tenant_id":"tnt_00","project_id":"prj_1","instance_id":"ins_1","owner_id":"usr_1","type":"instance.updated","data":{"id":"ins_1"}}`)))
	select {
	case ev, ok := <-routed2:
		require.True(t, ok)
		require.Equal(t, int64(101), ev.wire.Seq)
	case <-time.After(time.Second):
		t.Fatal("post-reconnect subscriber did not receive event")
	}
}

func TestEventHubSubscribeCancellationDuringBlockedUpstream(t *testing.T) {
	runtime.GC()
	baseline := runtime.NumGoroutine()

	bus := newFakeEventBus(16)
	bus.subscribeGate = make(chan struct{})
	hub := newEventHub(bus, slog.New(slog.NewTextHandler(io.Discard, nil)))

	ctx1, cancel1 := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel1()
	_, err := hub.subscribe(ctx1, "tnt_a")
	require.ErrorIs(t, err, context.DeadlineExceeded)
	waitForGoroutinesToSettle(t, baseline)

	ctxA, cancelA := context.WithCancel(t.Context())
	ctxB, cancelB := context.WithCancel(t.Context())
	defer cancelB()

	errA := make(chan error, 1)
	go func() {
		_, subErr := hub.subscribe(ctxA, "tnt_a")
		errA <- subErr
	}()

	chBResult := make(chan (<-chan routedEvent), 1)
	errB := make(chan error, 1)
	go func() {
		sub, subErr := hub.subscribe(ctxB, "tnt_b")
		if sub != nil {
			chBResult <- sub.ch
		} else {
			chBResult <- nil
		}
		errB <- subErr
	}()

	require.Eventually(t, func() bool {
		calls, _ := bus.stats()
		return calls == 2
	}, time.Second, 5*time.Millisecond)

	cancelA()
	require.ErrorIs(t, recvWithTimeout(t, errA, "cancelled subscribe error"), context.Canceled)

	close(bus.subscribeGate)
	require.NoError(t, recvWithTimeout(t, errB, "surviving subscribe error"))
	chB := recvWithTimeout(t, chBResult, "surviving subscribe channel")

	require.True(t, bus.emit([]byte(`{"seq":5,"tenant_id":"tnt_b","type":"instance.updated","data":{}}`)))
	select {
	case ev, ok := <-chB:
		require.True(t, ok)
		require.Equal(t, int64(5), ev.wire.Seq)
	case <-time.After(time.Second):
		t.Fatal("surviving subscriber did not receive event after sibling cancelled during startup")
	}

	cancelB()
	waitForGoroutinesToSettle(t, baseline)
}

func TestEventHubConcurrentRaceStress(t *testing.T) {
	runtime.GC()
	baseline := runtime.NumGoroutine()

	bus := newFakeEventBus(2048)
	hub := newEventHub(bus, slog.New(slog.NewTextHandler(io.Discard, nil)))

	rootCtx, rootCancel := context.WithCancel(t.Context())
	defer rootCancel()

	var wg sync.WaitGroup
	for worker := range 24 {
		wg.Go(func() {
			for round := range 25 {
				tid := fmt.Sprintf("tnt_%02d", (worker+round)%20)
				ctx, cancel := context.WithCancel(rootCtx)
				sub, err := hub.subscribe(ctx, tid)
				if err != nil {
					cancel()
					continue
				}
				ch := sub.ch
				if round%3 == 0 {
					sub.flush(ctx)
				drainLoop:
					for range 4 {
						select {
						case _, ok := <-ch:
							if !ok {
								break drainLoop
							}
						default:
							break drainLoop
						}
					}
				}
				if round%2 == 0 {
					sub.close()
					cancel()
				} else {
					cancel()
				}
			}
		})
	}

	wg.Go(func() {
		for seq := int64(1); seq <= 400; seq++ {
			switch seq % 20 {
			case 0:
				bus.emit([]byte(fmt.Sprintf(`{"type":"environment.resync","seq":%d}`, seq)))
			case 5:
				bus.emit([]byte(`{"type":"access.changed","tenant_id":null,"user_id":"usr_1"}`))
			case 10:
				bus.emit([]byte(`{malformed`))
			case 15:
				bus.disconnect()
			default:
				tid := fmt.Sprintf("tnt_%02d", seq%20)
				bus.emit([]byte(fmt.Sprintf(`{"seq":%d,"tenant_id":%q,"project_id":"prj_1","instance_id":"ins_1","owner_id":"usr_1","type":"instance.updated","data":{"id":"ins_1"}}`, seq, tid)))
			}
			if seq%50 == 0 {
				runtime.Gosched()
			}
		}
	})

	wg.Wait()
	rootCancel()
	waitForGoroutinesToSettle(t, baseline)
}

func TestEventStreamWithHubVisibilityAndSanitizationRaceFree(t *testing.T) {
	bus := newFakeEventBus(64)
	hub := newEventHub(bus, slog.New(slog.NewTextHandler(io.Discard, nil)))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	sub1, err := hub.subscribe(ctx, "tnt_1")
	require.NoError(t, err)
	defer sub1.close()
	sub2, err := hub.subscribe(ctx, "tnt_1")
	require.NoError(t, err)
	defer sub2.close()
	subOther, err := hub.subscribe(ctx, "tnt_2")
	require.NoError(t, err)
	defer subOther.close()

	streamPending := &EventStream{
		routed:      sub1.ch,
		flushRouted: sub1.flush,
		unsubscribe: sub1.close,
		filter:      eventFilter{tenantID: "tnt_1", userID: "usr_1", active: true, member: map[string]bool{"prj_1": true}},
		rollout:     "pending",
		logger:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	streamComplete := &EventStream{
		routed:      sub2.ch,
		flushRouted: sub2.flush,
		unsubscribe: sub2.close,
		filter:      eventFilter{tenantID: "tnt_1", userID: "usr_admin", active: true, all: true},
		rollout:     "complete",
		logger:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	streamOther := &EventStream{
		routed:      subOther.ch,
		flushRouted: subOther.flush,
		unsubscribe: subOther.close,
		filter:      eventFilter{tenantID: "tnt_2", userID: "usr_2", active: true, all: true},
		logger:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	}

	require.True(t, bus.emit([]byte(`not-json`)))
	require.True(t, bus.emit([]byte(`{"seq":10,"tenant_id":"tnt_1","project_id":"prj_1","instance_id":"ins_1","owner_id":"usr_1","type":"instance.updated","data":{"id":"ins_1","environment_id_status":"applied","environment_id_pending":false}}`)))

	var wg sync.WaitGroup
	var resyncPending, resyncComplete, resyncOther eventNextResult
	var evPending, evComplete eventNextResult
	wg.Go(func() {
		ev, ok := streamPending.Next(ctx, nil, nil)
		resyncPending = eventNextResult{ev: ev, ok: ok}
		if !ok {
			return
		}
		ev, ok = streamPending.Next(ctx, nil, nil)
		evPending = eventNextResult{ev: ev, ok: ok}
	})
	wg.Go(func() {
		ev, ok := streamComplete.Next(ctx, nil, nil)
		resyncComplete = eventNextResult{ev: ev, ok: ok}
		if !ok {
			return
		}
		ev, ok = streamComplete.Next(ctx, nil, nil)
		evComplete = eventNextResult{ev: ev, ok: ok}
	})
	wg.Go(func() {
		ev, ok := streamOther.Next(ctx, nil, nil)
		resyncOther = eventNextResult{ev: ev, ok: ok}
	})
	wg.Wait()

	require.True(t, resyncPending.ok)
	require.True(t, evPending.ok)
	require.True(t, resyncComplete.ok)
	require.True(t, evComplete.ok)
	require.True(t, resyncOther.ok)

	require.Equal(t, EventResync, resyncPending.ev.Type)
	require.Equal(t, EventResync, resyncComplete.ev.Type)
	require.Equal(t, EventResync, resyncOther.ev.Type)

	var docPending, docComplete map[string]any
	require.NoError(t, json.Unmarshal(evPending.ev.Data, &docPending))
	require.NoError(t, json.Unmarshal(evComplete.ev.Data, &docComplete))
	require.Equal(t, "confirming", docPending["environment_id_status"])
	require.Equal(t, true, docPending["environment_id_pending"])
	require.Equal(t, "applied", docComplete["environment_id_status"])
	require.Equal(t, false, docComplete["environment_id_pending"])

	shortCtx, shortCancel := context.WithTimeout(ctx, 25*time.Millisecond)
	defer shortCancel()
	_, ok := streamOther.Next(shortCtx, nil, nil)
	require.False(t, ok)
}

type failingEventStore struct {
	Store
	err error
}

func (f failingEventStore) WithScope(context.Context, store.Scope, func(*sqlc.Queries) error) error {
	return f.err
}

func TestEventServiceOpenErrorReleasesHubSubscription(t *testing.T) {
	runtime.GC()
	baseline := runtime.NumGoroutine()

	bus := newFakeEventBus(16)
	svc := NewEventService(failingEventStore{err: errors.New("db unavailable")}, bus, slog.New(slog.NewTextHandler(io.Discard, nil)))

	ctx := tenant.With(t.Context(), tenant.Scope{
		TenantID: "tnt_fail", Slug: "fail", Status: "active", Role: "member",
	})
	ctx = auth.WithIdentity(ctx, auth.Identity{UserID: "usr_1", SessionID: "ses_1"})

	_, err := svc.Open(ctx, "mine", "")
	require.ErrorContains(t, err, "db unavailable")

	require.Eventually(t, func() bool {
		_, active := bus.stats()
		return active == 0
	}, time.Second, 5*time.Millisecond)
	waitForGoroutinesToSettle(t, baseline)
}

type fakeProjectRoleRows struct {
	pgx.Rows
	items []sqlc.ListProjectRolesOfUserRow
	idx   int
}

func (r *fakeProjectRoleRows) Close()     {}
func (r *fakeProjectRoleRows) Err() error { return nil }
func (r *fakeProjectRoleRows) Next() bool { r.idx++; return r.idx <= len(r.items) }
func (r *fakeProjectRoleRows) Scan(dest ...any) error {
	row := r.items[r.idx-1]
	*dest[0].(*string) = row.ProjectID
	*dest[1].(*string) = row.Role
	return nil
}

type fakeEventAuthStore struct {
	Store
	mu             sync.Mutex
	withScopeCalls int
	txDelay        time.Duration
	onQueryRow     func(query string)
	sessionActive  map[string]bool
	sessionExpiry  map[string]time.Time
	apiTokens      map[string]reauthTokenRecord
	userStatus     map[string]string
	tenantStatus   map[string]string
	memberRole     map[string]string
	memberStatus   map[string]string
	projectRoles   map[string][]sqlc.ListProjectRolesOfUserRow
	rollout        string
	resyncSeq      int64
}

func newFakeEventAuthStore() *fakeEventAuthStore {
	return &fakeEventAuthStore{
		sessionActive: map[string]bool{"ses_1": true},
		sessionExpiry: map[string]time.Time{},
		apiTokens:     map[string]reauthTokenRecord{},
		userStatus:    map[string]string{"usr_1": "active"},
		tenantStatus:  map[string]string{"tnt_1": domain.TenantActive},
		memberRole:    map[string]string{"tnt_1:usr_1": "member"},
		memberStatus:  map[string]string{"tnt_1:usr_1": "active"},
		projectRoles: map[string][]sqlc.ListProjectRolesOfUserRow{
			"tnt_1:usr_1": {{ProjectID: "prj_1", Role: "member"}},
		},
		rollout:   domain.EnvironmentIDRolloutComplete,
		resyncSeq: 0,
	}
}

func (s *fakeEventAuthStore) calls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.withScopeCalls
}

func (s *fakeEventAuthStore) WithScope(ctx context.Context, _ store.Scope, fn func(*sqlc.Queries) error) error {
	s.mu.Lock()
	s.withScopeCalls++
	delay := s.txDelay
	s.mu.Unlock()

	if delay > 0 {
		timer := time.NewTimer(delay)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		}
	}

	db := mockQueryDB{
		queryRow: func(query string, args ...any) pgx.Row {
			s.mu.Lock()
			hook := s.onQueryRow
			s.mu.Unlock()
			if hook != nil {
				hook(query)
			}
			s.mu.Lock()
			defer s.mu.Unlock()
			switch {
			case strings.Contains(query, "-- name: GetActiveSessionUser"):
				sessionID, _ := args[0].(string)
				userID, _ := args[1].(string)
				if !s.sessionActive[sessionID] {
					return funcRow{scan: func(...any) error { return pgx.ErrNoRows }}
				}
				status := s.userStatus[userID]
				if status == "" {
					return funcRow{scan: func(...any) error { return pgx.ErrNoRows }}
				}
				exp, hasExp := s.sessionExpiry[sessionID]
				if !hasExp {
					exp = time.Now().Add(time.Hour)
				}
				if nowArg, ok := args[2].(pgtype.Timestamptz); ok && nowArg.Valid && !exp.After(nowArg.Time) {
					return funcRow{scan: func(...any) error { return pgx.ErrNoRows }}
				}
				return funcRow{scan: func(dest ...any) error {
					*dest[0].(*string) = userID
					*dest[4].(*string) = status
					if len(dest) > 19 {
						*dest[19].(*pgtype.Timestamptz) = ts(exp)
					}
					return nil
				}}
			case strings.Contains(query, "-- name: GetActiveApiTokenByID"):
				tokenID, _ := args[0].(string)
				userID, _ := args[1].(string)
				nowArg, _ := args[2].(pgtype.Timestamptz)
				tok, ok := s.apiTokens[tokenID]
				if !ok || tok.UserID != userID || tok.Revoked {
					return funcRow{scan: func(...any) error { return pgx.ErrNoRows }}
				}
				if tok.ExpiresAt != nil && nowArg.Valid && !tok.ExpiresAt.After(nowArg.Time) {
					return funcRow{scan: func(...any) error { return pgx.ErrNoRows }}
				}
				var exp pgtype.Timestamptz
				if tok.ExpiresAt != nil {
					exp = ts(*tok.ExpiresAt)
				}
				scopes := append([]string(nil), tok.Scopes...)
				return funcRow{scan: func(dest ...any) error {
					*dest[0].(*string) = tok.ID
					*dest[1].(*[]string) = scopes
					*dest[2].(*pgtype.Timestamptz) = exp
					return nil
				}}
			case strings.Contains(query, "-- name: GetUser"):
				userID, _ := args[0].(string)
				status := s.userStatus[userID]
				if status == "" {
					return funcRow{scan: func(...any) error { return pgx.ErrNoRows }}
				}
				return funcRow{scan: func(dest ...any) error {
					*dest[0].(*string) = userID
					*dest[4].(*string) = status
					return nil
				}}
			case strings.Contains(query, "-- name: GetTenant"):
				tenantID, _ := args[0].(string)
				status := s.tenantStatus[tenantID]
				if status == "" {
					return funcRow{scan: func(...any) error { return pgx.ErrNoRows }}
				}
				return funcRow{scan: func(dest ...any) error {
					*dest[0].(*string) = tenantID
					*dest[3].(*string) = status
					return nil
				}}
			case strings.Contains(query, "-- name: GetMembership"):
				tenantID, _ := args[0].(string)
				userID, _ := args[1].(string)
				key := tenantID + ":" + userID
				status := s.memberStatus[key]
				if status == "" {
					return funcRow{scan: func(...any) error { return pgx.ErrNoRows }}
				}
				role := s.memberRole[key]
				return funcRow{scan: func(dest ...any) error {
					*dest[0].(*string) = tenantID
					*dest[1].(*string) = userID
					*dest[2].(*string) = role
					*dest[3].(*string) = status
					return nil
				}}
			case strings.Contains(query, "-- name: GetEnvironmentIDRolloutState"):
				rollout := s.rollout
				resyncSeq := s.resyncSeq
				return funcRow{scan: func(dest ...any) error {
					*dest[0].(*string) = rollout
					*dest[1].(*int64) = resyncSeq
					return nil
				}}
			default:
				return funcRow{scan: func(...any) error { return fmt.Errorf("unexpected QueryRow: %s", query) }}
			}
		},
		query: func(query string, args ...any) (pgx.Rows, error) {
			s.mu.Lock()
			defer s.mu.Unlock()
			if strings.Contains(query, "-- name: ListProjectRolesOfUser") {
				tenantID, _ := args[0].(string)
				userID, _ := args[1].(string)
				roles := append([]sqlc.ListProjectRolesOfUserRow(nil), s.projectRoles[tenantID+":"+userID]...)
				return &fakeProjectRoleRows{items: roles}, nil
			}
			return nil, fmt.Errorf("unexpected Query: %s", query)
		},
	}
	return fn(sqlc.New(db))
}

func openHubTestStream(ctx context.Context, t *testing.T, svc *EventService, tenantID, userID, sessionID, scope string) *EventStream {
	t.Helper()
	openCtx := tenant.With(ctx, tenant.Scope{
		TenantID: tenantID, Slug: tenantID, Status: domain.TenantActive, Role: "member",
	})
	openCtx = auth.WithIdentity(openCtx, auth.Identity{UserID: userID, SessionID: sessionID})
	st, err := svc.Open(openCtx, scope, "")
	require.NoError(t, err)
	return st
}

func TestEventHubBufferedSecurityNotificationPrecedence(t *testing.T) {
	t.Run("buffered access.changed revocation preempts already-forwarded instance.updated", func(t *testing.T) {
		bus := newFakeEventBus(64)
		authStore := newFakeEventAuthStore()
		svc := NewEventService(authStore, bus, slog.New(slog.NewTextHandler(io.Discard, nil)))

		dispatchedFirst := make(chan struct{})
		releasePump := make(chan struct{})
		var releaseOnce sync.Once
		release := func() { releaseOnce.Do(func() { close(releasePump) }) }
		defer release()
		var paused atomic.Bool
		svc.hub.testAfterDispatch = func(ev routedEvent) {
			if ev.wire.Seq == 10 && paused.CompareAndSwap(false, true) {
				close(dispatchedFirst)
				<-releasePump
			}
		}

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		st := openHubTestStream(ctx, t, svc, "tnt_1", "usr_1", "ses_1", "mine")
		defer st.closeSubscription()

		authStore.mu.Lock()
		authStore.memberStatus["tnt_1:usr_1"] = "suspended"
		authStore.mu.Unlock()

		require.True(t, bus.emit([]byte(`{"seq":10,"tenant_id":"tnt_1","project_id":"prj_1","instance_id":"ins_1","owner_id":"usr_1","type":"instance.updated","data":{"id":"ins_1","state":"running"}}`)))
		require.True(t, bus.emit([]byte(`{"type":"access.changed","tenant_id":"tnt_1","user_id":"usr_1"}`)))

		recvWithTimeout(t, dispatchedFirst, "first dispatch")

		resCh := make(chan eventNextResult, 1)
		go func() {
			ev, ok := st.Next(ctx, nil, nil)
			resCh <- eventNextResult{ev: ev, ok: ok}
		}()

		select {
		case res := <-resCh:
			t.Fatalf("Next() returned prematurely before upstream drain barrier completed: %+v", res)
		case <-time.After(30 * time.Millisecond):
		}

		release()
		res := recvWithTimeout(t, resCh, "Next() result after revocation barrier")
		require.False(t, res.ok, "revoked stream must close instead of emitting buffered instance.updated")
		require.Equal(t, Event{}, res.ev)
		require.GreaterOrEqual(t, authStore.calls(), 2, "access.changed must trigger authorization recheck")
	})

	t.Run("buffered access.changed project role removal prunes instance.updated and emits resync", func(t *testing.T) {
		bus := newFakeEventBus(64)
		authStore := newFakeEventAuthStore()
		svc := NewEventService(authStore, bus, slog.New(slog.NewTextHandler(io.Discard, nil)))

		dispatchedFirst := make(chan struct{})
		releasePump := make(chan struct{})
		var releaseOnce sync.Once
		release := func() { releaseOnce.Do(func() { close(releasePump) }) }
		defer release()
		var paused atomic.Bool
		svc.hub.testAfterDispatch = func(ev routedEvent) {
			if ev.wire.Seq == 10 && paused.CompareAndSwap(false, true) {
				close(dispatchedFirst)
				<-releasePump
			}
		}

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		st := openHubTestStream(ctx, t, svc, "tnt_1", "usr_1", "ses_1", "mine")
		defer st.closeSubscription()

		authStore.mu.Lock()
		authStore.projectRoles["tnt_1:usr_1"] = nil
		authStore.mu.Unlock()

		require.True(t, bus.emit([]byte(`{"seq":10,"tenant_id":"tnt_1","project_id":"prj_1","instance_id":"ins_1","owner_id":"usr_1","type":"instance.updated","data":{"id":"ins_1","state":"running"}}`)))
		require.True(t, bus.emit([]byte(`{"type":"access.changed","tenant_id":"tnt_1","user_id":"usr_1"}`)))
		recvWithTimeout(t, dispatchedFirst, "first dispatch")

		resCh := make(chan eventNextResult, 1)
		go func() {
			ev, ok := st.Next(ctx, nil, nil)
			resCh <- eventNextResult{ev: ev, ok: ok}
		}()

		select {
		case res := <-resCh:
			t.Fatalf("Next() emitted stale event before barrier: %+v", res)
		case <-time.After(30 * time.Millisecond):
		}

		release()
		res := recvWithTimeout(t, resCh, "Next() result after project role removal barrier")
		require.True(t, res.ok)
		require.Equal(t, EventResync, res.ev.Type)
		require.Empty(t, st.pendingLive, "narrowed project visibility must prune stale instance.updated")
	})

	t.Run("buffered environment.resync preempts already-forwarded applied instance.updated", func(t *testing.T) {
		bus := newFakeEventBus(64)
		authStore := newFakeEventAuthStore()
		authStore.rollout = domain.EnvironmentIDRolloutComplete
		authStore.resyncSeq = 5
		svc := NewEventService(authStore, bus, slog.New(slog.NewTextHandler(io.Discard, nil)))

		dispatchedFirst := make(chan struct{})
		releasePump := make(chan struct{})
		var releaseOnce sync.Once
		release := func() { releaseOnce.Do(func() { close(releasePump) }) }
		defer release()
		var paused atomic.Bool
		svc.hub.testAfterDispatch = func(ev routedEvent) {
			if ev.wire.Seq == 10 && paused.CompareAndSwap(false, true) {
				close(dispatchedFirst)
				<-releasePump
			}
		}

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		st := openHubTestStream(ctx, t, svc, "tnt_1", "usr_1", "ses_1", "mine")
		defer st.closeSubscription()

		authStore.mu.Lock()
		authStore.rollout = domain.EnvironmentIDRolloutPending
		authStore.resyncSeq = 10
		authStore.mu.Unlock()

		require.True(t, bus.emit([]byte(`{"seq":10,"tenant_id":"tnt_1","project_id":"prj_1","instance_id":"ins_1","owner_id":"usr_1","type":"instance.updated","data":{"id":"ins_1","environment_id_status":"applied","environment_id_pending":false}}`)))
		require.True(t, bus.emit([]byte(`{"type":"environment.resync","seq":10}`)))
		recvWithTimeout(t, dispatchedFirst, "first dispatch")

		resCh := make(chan eventNextResult, 1)
		go func() {
			ev, ok := st.Next(ctx, nil, nil)
			resCh <- eventNextResult{ev: ev, ok: ok}
		}()

		select {
		case res := <-resCh:
			t.Fatalf("Next() emitted stale applied instance.updated before environment.resync drained: %+v", res)
		case <-time.After(30 * time.Millisecond):
		}

		release()
		res := recvWithTimeout(t, resCh, "Next() result after environment.resync barrier")
		require.True(t, res.ok)
		require.Equal(t, EventResync, res.ev.Type)
		require.Empty(t, st.pendingLive, "environment.resync watermark must prune invalidated applied event")
	})

	t.Run("buffered directory.resync instance transfer preempts transferred instance event while keeping sibling", func(t *testing.T) {
		bus := newFakeEventBus(64)
		authStore := newFakeEventAuthStore()
		svc := NewEventService(authStore, bus, slog.New(slog.NewTextHandler(io.Discard, nil)))

		dispatchedFirst := make(chan struct{})
		releasePump := make(chan struct{})
		var releaseOnce sync.Once
		release := func() { releaseOnce.Do(func() { close(releasePump) }) }
		defer release()
		var paused atomic.Bool
		svc.hub.testAfterDispatch = func(ev routedEvent) {
			if ev.wire.Seq == 10 && paused.CompareAndSwap(false, true) {
				close(dispatchedFirst)
				<-releasePump
			}
		}

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		st := openHubTestStream(ctx, t, svc, "tnt_1", "usr_1", "ses_1", "mine")
		defer st.closeSubscription()

		require.True(t, bus.emit([]byte(`{"seq":10,"tenant_id":"tnt_1","project_id":"prj_1","instance_id":"ins_transferred","owner_id":"usr_1","type":"instance.updated","data":{"id":"ins_transferred"}}`)))
		require.True(t, bus.emit([]byte(`{"seq":11,"tenant_id":"tnt_1","project_id":"prj_1","instance_id":"ins_sibling","owner_id":"usr_1","type":"instance.updated","data":{"id":"ins_sibling"}}`)))
		require.True(t, bus.emit([]byte(`{"type":"directory.resync","tenant_id":"tnt_1","project_id":"prj_1","instance_id":"ins_transferred","owner_id":"usr_new","user_id":"usr_1"}`)))
		recvWithTimeout(t, dispatchedFirst, "first dispatch")

		resCh := make(chan eventNextResult, 1)
		go func() {
			ev, ok := st.Next(ctx, nil, nil)
			resCh <- eventNextResult{ev: ev, ok: ok}
		}()

		select {
		case res := <-resCh:
			t.Fatalf("Next() emitted transferred instance event before directory.resync drained: %+v", res)
		case <-time.After(30 * time.Millisecond):
		}

		release()
		first := recvWithTimeout(t, resCh, "Next() result after directory.resync barrier")
		require.True(t, first.ok)
		require.Equal(t, EventResync, first.ev.Type)

		second, ok := st.Next(ctx, nil, nil)
		require.True(t, ok)
		require.Equal(t, int64(11), second.Seq)
		require.Equal(t, "instance.updated", second.Type)
		require.Empty(t, st.pendingLive)
	})
}

func TestEventHubFlushBarrierDeadlockFreedom(t *testing.T) {
	t.Run("upstream disconnect during barrier closes stream cleanly without emitting stale event", func(t *testing.T) {
		runtime.GC()
		baseline := runtime.NumGoroutine()

		bus := newFakeEventBus(64)
		authStore := newFakeEventAuthStore()
		svc := NewEventService(authStore, bus, slog.New(slog.NewTextHandler(io.Discard, nil)))

		dispatchedFirst := make(chan struct{})
		releasePump := make(chan struct{})
		var releaseOnce sync.Once
		release := func() { releaseOnce.Do(func() { close(releasePump) }) }
		defer release()
		var paused atomic.Bool
		svc.hub.testAfterDispatch = func(ev routedEvent) {
			if ev.wire.Seq == 10 && paused.CompareAndSwap(false, true) {
				close(dispatchedFirst)
				<-releasePump
			}
		}

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		st := openHubTestStream(ctx, t, svc, "tnt_1", "usr_1", "ses_1", "mine")

		require.True(t, bus.emit([]byte(`{"seq":10,"tenant_id":"tnt_1","project_id":"prj_1","instance_id":"ins_1","owner_id":"usr_1","type":"instance.updated","data":{"id":"ins_1"}}`)))
		recvWithTimeout(t, dispatchedFirst, "first dispatch")

		resCh := make(chan eventNextResult, 1)
		go func() {
			ev, ok := st.Next(ctx, nil, nil)
			resCh <- eventNextResult{ev: ev, ok: ok}
		}()

		select {
		case res := <-resCh:
			t.Fatalf("Next() returned before barrier completed: %+v", res)
		case <-time.After(20 * time.Millisecond):
		}

		bus.disconnect()
		release()

		res := recvWithTimeout(t, resCh, "Next() result after upstream disconnect during barrier")
		require.False(t, res.ok, "upstream disconnect mid-barrier must close stream rather than emit stale event")

		cancel()
		waitForGoroutinesToSettle(t, baseline)
	})

	t.Run("context cancel during barrier returns immediately without emitting stale event", func(t *testing.T) {
		bus := newFakeEventBus(64)
		authStore := newFakeEventAuthStore()
		svc := NewEventService(authStore, bus, slog.New(slog.NewTextHandler(io.Discard, nil)))

		dispatchedFirst := make(chan struct{})
		releasePump := make(chan struct{})
		var releaseOnce sync.Once
		release := func() { releaseOnce.Do(func() { close(releasePump) }) }
		defer release()
		var paused atomic.Bool
		svc.hub.testAfterDispatch = func(ev routedEvent) {
			if ev.wire.Seq == 10 && paused.CompareAndSwap(false, true) {
				close(dispatchedFirst)
				<-releasePump
			}
		}

		rootCtx, rootCancel := context.WithCancel(t.Context())
		defer rootCancel()
		st := openHubTestStream(rootCtx, t, svc, "tnt_1", "usr_1", "ses_1", "mine")
		defer st.closeSubscription()

		require.True(t, bus.emit([]byte(`{"seq":10,"tenant_id":"tnt_1","project_id":"prj_1","instance_id":"ins_1","owner_id":"usr_1","type":"instance.updated","data":{"id":"ins_1"}}`)))
		require.True(t, bus.emit([]byte(`{"type":"environment.resync","seq":10}`)))
		recvWithTimeout(t, dispatchedFirst, "first dispatch")

		callCtx, callCancel := context.WithTimeout(rootCtx, 30*time.Millisecond)
		defer callCancel()
		ev, ok := st.Next(callCtx, nil, nil)
		require.False(t, ok, "cancelled barrier must not emit unverified ordinary event")
		require.Equal(t, Event{}, ev)

		release()
		ev, ok = st.Next(rootCtx, nil, nil)
		require.True(t, ok)
		require.Equal(t, EventResync, ev.Type, "subsequent Next() must observe buffered environment.resync")
	})

	t.Run("context cancel during barrier after malformed JSON preserves pending resync and defers emittedResyncSeq", func(t *testing.T) {
		bus := newFakeEventBus(64)
		authStore := newFakeEventAuthStore()
		authStore.resyncSeq = 7
		svc := NewEventService(authStore, bus, slog.New(slog.NewTextHandler(io.Discard, nil)))

		dispatchedMalformed := make(chan struct{})
		releasePump := make(chan struct{})
		var releaseOnce sync.Once
		release := func() { releaseOnce.Do(func() { close(releasePump) }) }
		defer release()
		var paused atomic.Bool
		svc.hub.testAfterDispatch = func(ev routedEvent) {
			if ev.parseErr != nil && paused.CompareAndSwap(false, true) {
				close(dispatchedMalformed)
				<-releasePump
			}
		}

		rootCtx, rootCancel := context.WithCancel(t.Context())
		defer rootCancel()
		st := openHubTestStream(rootCtx, t, svc, "tnt_1", "usr_1", "ses_1", "mine")
		defer st.closeSubscription()
		require.Equal(t, int64(0), st.emittedResyncSeq)

		require.True(t, bus.emit([]byte(`{malformed-json`)))
		require.True(t, bus.emit([]byte(`{"seq":11,"tenant_id":"tnt_1","project_id":"prj_1","instance_id":"ins_1","owner_id":"usr_1","type":"instance.updated","data":{"id":"ins_1","state":"running"}}`)))
		recvWithTimeout(t, dispatchedMalformed, "malformed dispatch")

		callCtx, callCancel := context.WithTimeout(rootCtx, 30*time.Millisecond)
		defer callCancel()
		ev, ok := st.Next(callCtx, nil, nil)
		require.False(t, ok, "cancelled barrier after malformed JSON must not emit EventResync")
		require.Equal(t, Event{}, ev)
		require.True(t, st.pendingResync, "pendingResync must persist across cancelled flushRouted")
		require.Equal(t, int64(0), st.emittedResyncSeq, "emittedResyncSeq must not advance before EventResync is returned")

		release()
		first, ok := st.Next(rootCtx, nil, nil)
		require.True(t, ok)
		require.Equal(t, EventResync, first.Type, "retry Next() must emit EventResync before ordinary event")
		require.False(t, st.pendingResync)
		require.Equal(t, int64(7), st.emittedResyncSeq, "emittedResyncSeq must advance when EventResync is emitted")

		second, ok := st.Next(rootCtx, nil, nil)
		require.True(t, ok)
		require.Equal(t, int64(11), second.Seq)
		require.Equal(t, "instance.updated", second.Type)
	})

	t.Run("context cancel during barrier after environment.resync preserves pending resync and defers emittedResyncSeq", func(t *testing.T) {
		bus := newFakeEventBus(64)
		authStore := newFakeEventAuthStore()
		authStore.rollout = domain.EnvironmentIDRolloutComplete
		authStore.resyncSeq = 5
		svc := NewEventService(authStore, bus, slog.New(slog.NewTextHandler(io.Discard, nil)))

		dispatchedResync := make(chan struct{})
		releasePump := make(chan struct{})
		var releaseOnce sync.Once
		release := func() { releaseOnce.Do(func() { close(releasePump) }) }
		defer release()
		var paused atomic.Bool
		svc.hub.testAfterDispatch = func(ev routedEvent) {
			if ev.wire.Type == EventEnvironmentResync && paused.CompareAndSwap(false, true) {
				close(dispatchedResync)
				<-releasePump
			}
		}

		rootCtx, rootCancel := context.WithCancel(t.Context())
		defer rootCancel()
		st := openHubTestStream(rootCtx, t, svc, "tnt_1", "usr_1", "ses_1", "mine")
		defer st.closeSubscription()
		require.Equal(t, int64(0), st.emittedResyncSeq)

		authStore.mu.Lock()
		authStore.rollout = domain.EnvironmentIDRolloutPending
		authStore.resyncSeq = 10
		authStore.mu.Unlock()

		require.True(t, bus.emit([]byte(`{"type":"environment.resync","seq":10}`)))
		require.True(t, bus.emit([]byte(`{"seq":11,"tenant_id":"tnt_1","project_id":"prj_1","instance_id":"ins_1","owner_id":"usr_1","type":"instance.updated","data":{"id":"ins_1","environment_id_status":"applied","environment_id_pending":false}}`)))
		recvWithTimeout(t, dispatchedResync, "environment.resync dispatch")

		callCtx, callCancel := context.WithTimeout(rootCtx, 30*time.Millisecond)
		defer callCancel()
		ev, ok := st.Next(callCtx, nil, nil)
		require.False(t, ok, "cancelled barrier after environment.resync must not emit EventResync")
		require.Equal(t, Event{}, ev)
		require.True(t, st.pendingResync, "pendingResync must persist across cancelled flushRouted")
		require.Equal(t, int64(0), st.emittedResyncSeq, "emittedResyncSeq must not advance before EventResync is returned")

		release()
		first, ok := st.Next(rootCtx, nil, nil)
		require.True(t, ok)
		require.Equal(t, EventResync, first.Type, "retry Next() must emit EventResync before ordinary event")
		require.False(t, st.pendingResync)
		require.Equal(t, int64(10), st.emittedResyncSeq, "emittedResyncSeq must advance when EventResync is emitted")

		second, ok := st.Next(rootCtx, nil, nil)
		require.True(t, ok)
		require.Equal(t, int64(11), second.Seq)
		require.Equal(t, "instance.updated", second.Type)

		require.True(t, bus.emit([]byte(`{"type":"environment.resync","seq":10}`)))
		require.True(t, bus.emit([]byte(`{"seq":12,"tenant_id":"tnt_1","project_id":"prj_1","instance_id":"ins_1","owner_id":"usr_1","type":"instance.updated","data":{"id":"ins_1","state":"running"}}`)))
		third, ok := st.Next(rootCtx, nil, nil)
		require.True(t, ok)
		require.Equal(t, int64(12), third.Seq, "duplicate environment.resync seq<=emittedResyncSeq must still be deduplicated after emission")
	})

	t.Run("context cancel during barrier after access.changed filter change preserves pending resync", func(t *testing.T) {
		bus := newFakeEventBus(64)
		authStore := newFakeEventAuthStore()
		svc := NewEventService(authStore, bus, slog.New(slog.NewTextHandler(io.Discard, nil)))

		dispatchedAccess := make(chan struct{})
		releasePump := make(chan struct{})
		var releaseOnce sync.Once
		release := func() { releaseOnce.Do(func() { close(releasePump) }) }
		defer release()
		var paused atomic.Bool
		svc.hub.testAfterDispatch = func(ev routedEvent) {
			if ev.wire.Type == EventAccessChanged && paused.CompareAndSwap(false, true) {
				close(dispatchedAccess)
				<-releasePump
			}
		}

		rootCtx, rootCancel := context.WithCancel(t.Context())
		defer rootCancel()
		st := openHubTestStream(rootCtx, t, svc, "tnt_1", "usr_1", "ses_1", "mine")
		defer st.closeSubscription()

		authStore.mu.Lock()
		authStore.projectRoles["tnt_1:usr_1"] = []sqlc.ListProjectRolesOfUserRow{
			{ProjectID: "prj_1", Role: "member"},
			{ProjectID: "prj_2", Role: "member"},
		}
		authStore.mu.Unlock()

		require.True(t, bus.emit([]byte(`{"type":"access.changed","tenant_id":"tnt_1","user_id":"usr_1"}`)))
		require.True(t, bus.emit([]byte(`{"seq":11,"tenant_id":"tnt_1","project_id":"prj_2","instance_id":"ins_2","owner_id":"usr_1","type":"instance.updated","data":{"id":"ins_2"}}`)))
		recvWithTimeout(t, dispatchedAccess, "access.changed dispatch")

		callCtx, callCancel := context.WithTimeout(rootCtx, 30*time.Millisecond)
		defer callCancel()
		ev, ok := st.Next(callCtx, nil, nil)
		require.False(t, ok)
		require.Equal(t, Event{}, ev)
		require.True(t, st.pendingResync)

		release()
		first, ok := st.Next(rootCtx, nil, nil)
		require.True(t, ok)
		require.Equal(t, EventResync, first.Type, "retry Next() must emit EventResync before newly visible ordinary event")
		require.False(t, st.pendingResync)

		second, ok := st.Next(rootCtx, nil, nil)
		require.True(t, ok)
		require.Equal(t, int64(11), second.Seq)
		require.Equal(t, "instance.updated", second.Type)
	})
}

func TestEventHubMalformedJSONFailSafe(t *testing.T) {
	t.Run("malformed JSON triggers auth revalidation and closes revoked stream without emitting buffered event", func(t *testing.T) {
		bus := newFakeEventBus(64)
		authStore := newFakeEventAuthStore()
		svc := NewEventService(authStore, bus, slog.New(slog.NewTextHandler(io.Discard, nil)))

		dispatchedFirst := make(chan struct{})
		releasePump := make(chan struct{})
		var releaseOnce sync.Once
		release := func() { releaseOnce.Do(func() { close(releasePump) }) }
		defer release()
		var paused atomic.Bool
		svc.hub.testAfterDispatch = func(ev routedEvent) {
			if ev.wire.Seq == 10 && paused.CompareAndSwap(false, true) {
				close(dispatchedFirst)
				<-releasePump
			}
		}

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		st := openHubTestStream(ctx, t, svc, "tnt_1", "usr_1", "ses_1", "mine")
		defer st.closeSubscription()

		authStore.mu.Lock()
		authStore.sessionActive["ses_1"] = false
		authStore.mu.Unlock()

		require.True(t, bus.emit([]byte(`{"seq":10,"tenant_id":"tnt_1","project_id":"prj_1","instance_id":"ins_1","owner_id":"usr_1","type":"instance.updated","data":{"id":"ins_1"}}`)))
		require.True(t, bus.emit([]byte(`{"type":"access.changed", corrupted`)))
		recvWithTimeout(t, dispatchedFirst, "first dispatch")

		resCh := make(chan eventNextResult, 1)
		go func() {
			ev, ok := st.Next(ctx, nil, nil)
			resCh <- eventNextResult{ev: ev, ok: ok}
		}()

		release()
		res := recvWithTimeout(t, resCh, "Next() result after malformed JSON on revoked stream")
		require.False(t, res.ok, "malformed JSON must trigger auth revalidation and close revoked stream")
		require.Equal(t, Event{}, res.ev)
		require.GreaterOrEqual(t, authStore.calls(), 2)
	})

	t.Run("malformed JSON on active stream revalidates auth, drops stale buffered events, and emits resync", func(t *testing.T) {
		bus := newFakeEventBus(64)
		authStore := newFakeEventAuthStore()
		svc := NewEventService(authStore, bus, slog.New(slog.NewTextHandler(io.Discard, nil)))

		dispatchedFirst := make(chan struct{})
		releasePump := make(chan struct{})
		var releaseOnce sync.Once
		release := func() { releaseOnce.Do(func() { close(releasePump) }) }
		defer release()
		var paused atomic.Bool
		svc.hub.testAfterDispatch = func(ev routedEvent) {
			if ev.wire.Seq == 10 && paused.CompareAndSwap(false, true) {
				close(dispatchedFirst)
				<-releasePump
			}
		}

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		st := openHubTestStream(ctx, t, svc, "tnt_1", "usr_1", "ses_1", "mine")
		defer st.closeSubscription()

		require.True(t, bus.emit([]byte(`{"seq":10,"tenant_id":"tnt_1","project_id":"prj_1","instance_id":"ins_1","owner_id":"usr_1","type":"instance.updated","data":{"id":"ins_1"}}`)))
		require.True(t, bus.emit([]byte(`{malformed-json`)))
		require.True(t, bus.emit([]byte(`{"seq":11,"tenant_id":"tnt_1","project_id":"prj_1","instance_id":"ins_1","owner_id":"usr_1","type":"instance.updated","data":{"id":"ins_1","state":"running"}}`)))
		recvWithTimeout(t, dispatchedFirst, "first dispatch")

		resCh := make(chan eventNextResult, 1)
		go func() {
			ev, ok := st.Next(ctx, nil, nil)
			resCh <- eventNextResult{ev: ev, ok: ok}
		}()

		release()
		first := recvWithTimeout(t, resCh, "Next() result after malformed JSON on active stream")
		require.True(t, first.ok)
		require.Equal(t, EventResync, first.ev.Type, "malformed JSON must force client resync and drop stale seq=10")
		require.GreaterOrEqual(t, authStore.calls(), 2, "malformed JSON must revalidate authorization against store")

		second, ok := st.Next(ctx, nil, nil)
		require.True(t, ok)
		require.Equal(t, int64(11), second.Seq, "valid post-malformed event must still be delivered after resync")
	})

	t.Run("malformed JSON broadcasts fail-safe across tenants: active tenant resyncs and revoked tenant closes", func(t *testing.T) {
		bus := newFakeEventBus(64)
		authStore := newFakeEventAuthStore()
		authStore.sessionActive["ses_2"] = true
		authStore.userStatus["usr_2"] = "active"
		authStore.tenantStatus["tnt_2"] = domain.TenantActive
		authStore.memberRole["tnt_2:usr_2"] = "member"
		authStore.memberStatus["tnt_2:usr_2"] = "active"
		authStore.projectRoles["tnt_2:usr_2"] = []sqlc.ListProjectRolesOfUserRow{{ProjectID: "prj_2", Role: "member"}}

		svc := NewEventService(authStore, bus, slog.New(slog.NewTextHandler(io.Discard, nil)))
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		stActive := openHubTestStream(ctx, t, svc, "tnt_1", "usr_1", "ses_1", "mine")
		defer stActive.closeSubscription()
		stRevoked := openHubTestStream(ctx, t, svc, "tnt_2", "usr_2", "ses_2", "mine")
		defer stRevoked.closeSubscription()

		authStore.mu.Lock()
		authStore.memberStatus["tnt_2:usr_2"] = "suspended"
		authStore.mu.Unlock()

		require.True(t, bus.emit([]byte(`not-json`)))

		evActive, ok := stActive.Next(ctx, nil, nil)
		require.True(t, ok)
		require.Equal(t, EventResync, evActive.Type)

		evRevoked, ok := stRevoked.Next(ctx, nil, nil)
		require.False(t, ok)
		require.Equal(t, Event{}, evRevoked)
	})
}

type legacyBroadcastBus struct {
	mu   sync.Mutex
	subs map[chan []byte]struct{}
}

func newLegacyBroadcastBus() *legacyBroadcastBus {
	return &legacyBroadcastBus{subs: make(map[chan []byte]struct{})}
}

func (b *legacyBroadcastBus) Subscribe(_ context.Context, _ string) (<-chan []byte, error) {
	ch := make(chan []byte, 256)
	b.mu.Lock()
	b.subs[ch] = struct{}{}
	b.mu.Unlock()
	return ch, nil
}

func (b *legacyBroadcastBus) dispatch(payload []byte) (evicted int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for ch := range b.subs {
		select {
		case ch <- payload:
		default:
			delete(b.subs, ch)
			close(ch)
			evicted++
		}
	}
	return evicted
}

func makeBenchmarkEvents(tenantID string, count int) [][]byte {
	events := make([][]byte, count)
	for i := range count {
		events[i] = []byte(fmt.Sprintf(
			`{"seq":%d,"tenant_id":%q,"project_id":"prj_0","instance_id":"ins_%d","owner_id":"usr_0","type":"instance.updated","data":{"id":"ins_%d","project_id":"prj_0","owner_id":"usr_0","name":"agent-%d","state":"running","desired_state":"running","environment_id_status":"applied","environment_id_pending":false,"revision":%d,"updated_at":"2026-12-25T00:00:00Z"}}`,
			i+1, tenantID, i%32, i%32, i%32, i+1,
		))
	}
	return events
}

var _ pubsub.Bus = (*legacyBroadcastBus)(nil)

func BenchmarkEventFanout_BeforeLegacyBroadcast_100Tenants_10Subs_1000Events(b *testing.B) {
	const (
		numTenants    = 100
		subsPerTenant = 10
		numEvents     = 1000
	)
	payloads := makeBenchmarkEvents("tnt_000", numEvents)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		b.StopTimer()
		legacy := newLegacyBroadcastBus()
		streams := make([]*EventStream, 0, numTenants*subsPerTenant)
		for ti := range numTenants {
			tid := fmt.Sprintf("tnt_%03d", ti)
			for range subsPerTenant {
				ch, _ := legacy.Subscribe(b.Context(), EventChannel)
				streams = append(streams, &EventStream{
					live:    ch,
					filter:  eventFilter{tenantID: tid, userID: "usr_0", active: true, all: true},
					rollout: "complete",
					logger:  logger,
				})
			}
		}
		b.StartTimer()

		for start := 0; start < numEvents; start += 200 {
			end := min(start+200, numEvents)
			for _, p := range payloads[start:end] {
				legacy.dispatch(p)
			}
			for _, st := range streams {
				st.drainLive(b.Context(), nil, nil, false, false)
				st.pendingLive = st.pendingLive[:0]
			}
		}
	}
}

func BenchmarkEventFanout_AfterTenantHub_100Tenants_10Subs_1000Events(b *testing.B) {
	const (
		numTenants    = 100
		subsPerTenant = 10
		numEvents     = 1000
	)
	payloads := makeBenchmarkEvents("tnt_000", numEvents)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		b.StopTimer()
		bus := newFakeEventBus(4096)
		hub := newEventHub(bus, logger)
		ctx, cancel := context.WithCancel(b.Context())

		targetStreams := make([]*EventStream, 0, subsPerTenant)
		for ti := range numTenants {
			tid := fmt.Sprintf("tnt_%03d", ti)
			for range subsPerTenant {
				sub, err := hub.subscribe(ctx, tid)
				if err != nil {
					b.Fatal(err)
				}
				if ti == 0 {
					targetStreams = append(targetStreams, &EventStream{
						routed:      sub.ch,
						flushRouted: sub.flush,
						filter:      eventFilter{tenantID: tid, userID: "usr_0", active: true, all: true},
						rollout:     "complete",
						logger:      logger,
					})
				}
			}
		}
		hub.mu.RLock()
		gen := hub.gen
		hub.mu.RUnlock()
		var scratch []tenantBucketEntry
		b.StartTimer()

		for start := 0; start < numEvents; start += 200 {
			end := min(start+200, numEvents)
			for _, p := range payloads[start:end] {
				hub.dispatch(gen, p, &scratch)
			}
			for _, st := range targetStreams {
				st.drainLive(ctx, nil, nil, false, false)
				st.pendingLive = st.pendingLive[:0]
			}
		}

		b.StopTimer()
		cancel()
	}
}

func BenchmarkEventFanout_BeforeBadCondition_StalledCrossTenant_100Tenants_5Subs_300Burst(b *testing.B) {
	const (
		numTenants    = 100
		subsPerTenant = 5
		burst         = 300
	)
	payloads := makeBenchmarkEvents("tnt_000", burst)

	b.ReportAllocs()
	b.ResetTimer()
	var totalEvicted int64
	for range b.N {
		b.StopTimer()
		legacy := newLegacyBroadcastBus()
		activeA := make([]<-chan []byte, subsPerTenant)
		for ti := range numTenants {
			for si := range subsPerTenant {
				ch, _ := legacy.Subscribe(b.Context(), EventChannel)
				if ti == 0 {
					activeA[si] = ch
				}
			}
		}
		b.StartTimer()

		for i, p := range payloads {
			totalEvicted += int64(legacy.dispatch(p))
			if i%64 == 63 {
				for _, ch := range activeA {
					for len(ch) > 0 {
						<-ch
					}
				}
			}
		}
	}
	b.ReportMetric(float64(totalEvicted)/float64(b.N), "cross_tenant_evictions/op")
}

func BenchmarkEventFanout_AfterBadCondition_StalledCrossTenant_100Tenants_5Subs_300Burst(b *testing.B) {
	const (
		numTenants    = 100
		subsPerTenant = 5
		burst         = 300
	)
	payloads := makeBenchmarkEvents("tnt_000", burst)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	b.ReportAllocs()
	b.ResetTimer()
	var totalEvicted int64
	for range b.N {
		b.StopTimer()
		bus := newFakeEventBus(4096)
		hub := newEventHub(bus, logger)
		ctx, cancel := context.WithCancel(b.Context())

		activeA := make([]<-chan routedEvent, subsPerTenant)
		otherSubs := make([]<-chan routedEvent, 0, (numTenants-1)*subsPerTenant)
		for ti := range numTenants {
			tid := fmt.Sprintf("tnt_%03d", ti)
			for si := range subsPerTenant {
				sub, err := hub.subscribe(ctx, tid)
				if err != nil {
					b.Fatal(err)
				}
				if ti == 0 {
					activeA[si] = sub.ch
				} else {
					otherSubs = append(otherSubs, sub.ch)
				}
			}
		}
		hub.mu.RLock()
		gen := hub.gen
		hub.mu.RUnlock()
		var scratch []tenantBucketEntry
		b.StartTimer()

		for i, p := range payloads {
			hub.dispatch(gen, p, &scratch)
			if i%64 == 63 {
				for _, ch := range activeA {
					for len(ch) > 0 {
						<-ch
					}
				}
			}
		}

		b.StopTimer()
		for _, ch := range otherSubs {
			select {
			case _, ok := <-ch:
				if !ok {
					totalEvicted++
				}
			default:
			}
		}
		cancel()
	}
	b.ReportMetric(float64(totalEvicted)/float64(b.N), "cross_tenant_evictions/op")
}

func BenchmarkEventFanout_AfterBadCondition_SameTenantStalledClient_100Tenants_10Subs_500Burst(b *testing.B) {
	const (
		numTenants    = 100
		subsPerTenant = 10
		burst         = 500
	)
	payloads := makeBenchmarkEvents("tnt_000", burst)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	b.ReportAllocs()
	b.ResetTimer()
	var crossEvicted int64
	for range b.N {
		b.StopTimer()
		bus := newFakeEventBus(4096)
		hub := newEventHub(bus, logger)
		ctx, cancel := context.WithCancel(b.Context())

		healthyA := make([]<-chan routedEvent, 0, subsPerTenant-1)
		otherSubs := make([]<-chan routedEvent, 0, (numTenants-1)*subsPerTenant)
		for ti := range numTenants {
			tid := fmt.Sprintf("tnt_%03d", ti)
			for si := range subsPerTenant {
				sub, err := hub.subscribe(ctx, tid)
				if err != nil {
					b.Fatal(err)
				}
				switch {
				case ti == 0 && si > 0:
					healthyA = append(healthyA, sub.ch)
				case ti > 0:
					otherSubs = append(otherSubs, sub.ch)
				}
			}
		}
		hub.mu.RLock()
		gen := hub.gen
		hub.mu.RUnlock()
		var scratch []tenantBucketEntry
		b.StartTimer()

		for i, p := range payloads {
			hub.dispatch(gen, p, &scratch)
			if i%64 == 63 {
				for _, ch := range healthyA {
					for len(ch) > 0 {
						<-ch
					}
				}
			}
		}

		b.StopTimer()
		for _, ch := range otherSubs {
			select {
			case _, ok := <-ch:
				if !ok {
					crossEvicted++
				}
			default:
			}
		}
		cancel()
	}
	b.ReportMetric(float64(crossEvicted)/float64(b.N), "cross_tenant_evictions/op")
}

func makeBenchmarkWireBacklog(tenantID string, count int) []wireEvent {
	out := make([]wireEvent, count)
	for i := range count {
		out[i] = wireEvent{
			Seq:        int64(i + 1),
			TenantID:   tenantID,
			ProjectID:  "prj_1",
			InstanceID: fmt.Sprintf("ins_%d", i%32),
			OwnerID:    "usr_1",
			Type:       "instance.updated",
			Data:       json.RawMessage(fmt.Sprintf(`{"id":"ins_%d","state":"running","environment_id_status":"applied","environment_id_pending":false}`, i%32)),
		}
	}
	return out
}

func BenchmarkEventStreamBacklog1000Drain(b *testing.B) {
	templateBacklog := makeBenchmarkWireBacklog("tnt_1", maxBacklog)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	for _, tc := range []struct {
		name  string
		delay time.Duration
	}{
		{name: "DBRTT_0ms", delay: 0},
		{name: "DBRTT_1ms", delay: time.Millisecond},
	} {
		b.Run(tc.name, func(b *testing.B) {
			var totalDBTx int64
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				b.StopTimer()
				bus := newFakeEventBus(4096)
				authStore := newFakeEventAuthStore()
				svc := NewEventService(authStore, bus, logger)
				ctx, cancel := context.WithCancel(b.Context())
				openCtx := tenant.With(ctx, tenant.Scope{
					TenantID: "tnt_1", Slug: "tnt_1", Status: domain.TenantActive, Role: "member",
				})
				openCtx = auth.WithIdentity(openCtx, auth.Identity{UserID: "usr_1", SessionID: "ses_1"})
				st, err := svc.Open(openCtx, "mine", "")
				if err != nil {
					b.Fatal(err)
				}
				st.backlog = append([]wireEvent(nil), templateBacklog...)
				st.last = int64(len(st.backlog))
				authStore.txDelay = tc.delay
				beforeTx := authStore.calls()
				b.StartTimer()

				for range len(templateBacklog) {
					if _, ok := st.Next(ctx, nil, nil); !ok {
						b.Fatal("unexpected stream close during backlog drain")
					}
				}

				b.StopTimer()
				totalDBTx += int64(authStore.calls() - beforeTx)
				st.closeSubscription()
				cancel()
			}
			b.ReportMetric(float64(totalDBTx)/float64(b.N), "db_tx/op")
		})
	}
}

func BenchmarkEventStreamReconnectStorm_100Clients_200BacklogDrain(b *testing.B) {
	const (
		numClients  = 100
		backlogSize = 200
	)
	templateBacklog := makeBenchmarkWireBacklog("tnt_1", backlogSize)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	for _, tc := range []struct {
		name  string
		delay time.Duration
	}{
		{name: "DBRTT_0ms", delay: 0},
		{name: "DBRTT_1ms", delay: time.Millisecond},
	} {
		b.Run(tc.name, func(b *testing.B) {
			var totalDBTx int64
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				b.StopTimer()
				bus := newFakeEventBus(4096)
				authStore := newFakeEventAuthStore()
				svc := NewEventService(authStore, bus, logger)
				ctx, cancel := context.WithCancel(b.Context())
				streams := make([]*EventStream, numClients)
				for i := range numClients {
					openCtx := tenant.With(ctx, tenant.Scope{
						TenantID: "tnt_1", Slug: "tnt_1", Status: domain.TenantActive, Role: "member",
					})
					openCtx = auth.WithIdentity(openCtx, auth.Identity{UserID: "usr_1", SessionID: "ses_1"})
					st, err := svc.Open(openCtx, "mine", "")
					if err != nil {
						b.Fatal(err)
					}
					st.backlog = append([]wireEvent(nil), templateBacklog...)
					st.last = int64(backlogSize)
					streams[i] = st
				}
				authStore.txDelay = tc.delay
				beforeTx := authStore.calls()
				b.StartTimer()

				var wg sync.WaitGroup
				for _, st := range streams {
					wg.Go(func() {
						for range backlogSize {
							if _, ok := st.Next(ctx, nil, nil); !ok {
								b.Errorf("unexpected stream close during reconnect storm")
								return
							}
						}
					})
				}
				wg.Wait()

				b.StopTimer()
				totalDBTx += int64(authStore.calls() - beforeTx)
				for _, st := range streams {
					st.closeSubscription()
				}
				cancel()
			}
			b.ReportMetric(float64(totalDBTx)/float64(b.N), "db_tx/op")
		})
	}
}

func BenchmarkEventStreamLiveBurst_200Subs_50EventsDrain(b *testing.B) {
	const (
		numSubs   = 200
		burstSize = 50
	)
	payloads := make([][]byte, burstSize)
	for i := range burstSize {
		payloads[i] = []byte(fmt.Sprintf(
			`{"seq":%d,"tenant_id":"tnt_1","project_id":"prj_1","instance_id":"ins_%d","owner_id":"usr_1","type":"instance.updated","data":{"id":"ins_%d","state":"running","environment_id_status":"applied","environment_id_pending":false}}`,
			i+1, i%16, i%16,
		))
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	for _, tc := range []struct {
		name  string
		delay time.Duration
	}{
		{name: "DBRTT_0ms", delay: 0},
		{name: "DBRTT_1ms", delay: time.Millisecond},
	} {
		b.Run(tc.name, func(b *testing.B) {
			var totalDBTx int64
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				b.StopTimer()
				bus := newFakeEventBus(4096)
				authStore := newFakeEventAuthStore()
				svc := NewEventService(authStore, bus, logger)
				ctx, cancel := context.WithCancel(b.Context())
				streams := make([]*EventStream, numSubs)
				for i := range numSubs {
					openCtx := tenant.With(ctx, tenant.Scope{
						TenantID: "tnt_1", Slug: "tnt_1", Status: domain.TenantActive, Role: "member",
					})
					openCtx = auth.WithIdentity(openCtx, auth.Identity{UserID: "usr_1", SessionID: "ses_1"})
					st, err := svc.Open(openCtx, "mine", "")
					if err != nil {
						b.Fatal(err)
					}
					streams[i] = st
				}
				for _, p := range payloads {
					if !bus.emit(p) {
						b.Fatal("emit failed")
					}
				}
				streams[0].flushRouted(ctx)
				authStore.txDelay = tc.delay
				beforeTx := authStore.calls()
				b.StartTimer()

				var wg sync.WaitGroup
				for _, st := range streams {
					wg.Go(func() {
						for range burstSize {
							if _, ok := st.Next(ctx, nil, nil); !ok {
								b.Errorf("unexpected stream close during live burst")
								return
							}
						}
					})
				}
				wg.Wait()

				b.StopTimer()
				totalDBTx += int64(authStore.calls() - beforeTx)
				for _, st := range streams {
					st.closeSubscription()
				}
				cancel()
			}
			b.ReportMetric(float64(totalDBTx)/float64(b.N), "db_tx/op")
		})
	}
}

func TestEventStreamBacklogRecheckCount(t *testing.T) {
	bus := newFakeEventBus(4096)
	authStore := newFakeEventAuthStore()
	svc := NewEventService(authStore, bus, slog.New(slog.NewTextHandler(io.Discard, nil)))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	st := openHubTestStream(ctx, t, svc, "tnt_1", "usr_1", "ses_1", "mine")
	defer st.closeSubscription()

	backlog := makeBenchmarkWireBacklog("tnt_1", maxBacklog)
	st.backlog = append([]wireEvent(nil), backlog...)
	st.last = int64(len(st.backlog))

	beforeBacklog := authStore.calls()
	for i := range len(backlog) {
		ev, ok := st.Next(ctx, nil, nil)
		require.True(t, ok, "event %d must succeed", i+1)
		require.Equal(t, int64(i+1), ev.Seq)
	}
	require.Equal(t, 1, authStore.calls()-beforeBacklog, "draining 1000 backlog events must execute at most 1 DB tx")

	const liveBurst = 50
	for i := range liveBurst {
		seq := int64(maxBacklog + i + 1)
		require.True(t, bus.emit([]byte(fmt.Sprintf(
			`{"seq":%d,"tenant_id":"tnt_1","project_id":"prj_1","instance_id":"ins_1","owner_id":"usr_1","type":"instance.updated","data":{"id":"ins_1"}}`,
			seq,
		))))
	}
	st.flushRouted(ctx)
	beforeLive := authStore.calls()
	for i := range liveBurst {
		ev, ok := st.Next(ctx, nil, nil)
		require.True(t, ok)
		require.Equal(t, int64(maxBacklog+i+1), ev.Seq)
	}
	require.Zero(t, authStore.calls()-beforeLive, "draining live burst through healthy eventHub must execute 0 DB txs")
}

func TestEventStreamBacklogBadConditions(t *testing.T) {
	t.Run("mid-backlog access.changed revocation closes stream before emitting remaining backlog", func(t *testing.T) {
		bus := newFakeEventBus(256)
		authStore := newFakeEventAuthStore()
		svc := NewEventService(authStore, bus, slog.New(slog.NewTextHandler(io.Discard, nil)))
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		st := openHubTestStream(ctx, t, svc, "tnt_1", "usr_1", "ses_1", "mine")
		defer st.closeSubscription()

		st.backlog = makeBenchmarkWireBacklog("tnt_1", 100)
		st.last = 100

		for i := range 25 {
			ev, ok := st.Next(ctx, nil, nil)
			require.True(t, ok)
			require.Equal(t, int64(i+1), ev.Seq)
		}

		authStore.mu.Lock()
		authStore.sessionActive["ses_1"] = false
		authStore.mu.Unlock()
		require.True(t, bus.emit([]byte(`{"type":"access.changed","tenant_id":null,"user_id":"usr_1"}`)))

		ev, ok := st.Next(ctx, nil, nil)
		require.False(t, ok, "revoked stream must close immediately mid-backlog")
		require.Equal(t, Event{}, ev)
		require.Empty(t, st.backlog)
	})

	t.Run("mid-backlog wall-clock session expiry fails closed without DB trigger", func(t *testing.T) {
		t0 := time.Now().UTC().Truncate(time.Second).Add(time.Hour)
		exp := t0.Add(5 * time.Second)
		clockNow := t0
		bus := newFakeEventBus(256)
		authStore := newFakeEventAuthStore()
		authStore.sessionExpiry["ses_1"] = exp
		svc := NewEventService(authStore, bus, slog.New(slog.NewTextHandler(io.Discard, nil)))
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		st := openHubTestStream(ctx, t, svc, "tnt_1", "usr_1", "ses_1", "mine")
		defer st.closeSubscription()
		require.Equal(t, exp, st.identityExpiresAt)
		st.now = func() time.Time { return clockNow }
		st.lastAuthCheck = t0
		st.backlog = makeBenchmarkWireBacklog("tnt_1", 50)
		st.last = 50

		for i := range 10 {
			ev, ok := st.Next(ctx, nil, nil)
			require.True(t, ok)
			require.Equal(t, int64(i+1), ev.Seq)
		}

		clockNow = exp
		ev, ok := st.Next(ctx, nil, nil)
		require.False(t, ok, "expired session must fail closed mid-backlog without waiting for DB trigger or 15s interval")
		require.Equal(t, Event{}, ev)
		require.Empty(t, st.backlog)
	})

	t.Run("mid-backlog wall-clock session expiry allows rotated session with extended expiry", func(t *testing.T) {
		t0 := time.Now().UTC().Truncate(time.Second).Add(time.Hour)
		exp := t0.Add(5 * time.Second)
		clockNow := t0
		bus := newFakeEventBus(256)
		authStore := newFakeEventAuthStore()
		authStore.sessionExpiry["ses_1"] = exp
		svc := NewEventService(authStore, bus, slog.New(slog.NewTextHandler(io.Discard, nil)))
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		st := openHubTestStream(ctx, t, svc, "tnt_1", "usr_1", "ses_1", "mine")
		defer st.closeSubscription()
		require.Equal(t, exp, st.identityExpiresAt)
		st.now = func() time.Time { return clockNow }
		st.lastAuthCheck = t0
		st.backlog = makeBenchmarkWireBacklog("tnt_1", 20)
		st.last = 20

		ev1, ok := st.Next(ctx, nil, nil)
		require.True(t, ok)
		require.Equal(t, int64(1), ev1.Seq)

		extended := t0.Add(time.Hour)
		authStore.mu.Lock()
		authStore.sessionExpiry["ses_1"] = extended
		authStore.mu.Unlock()
		clockNow = exp

		ev2, ok := st.Next(ctx, nil, nil)
		require.True(t, ok, "rotated session family with extended expiry must keep streaming")
		require.Equal(t, int64(2), ev2.Seq)
		require.Equal(t, extended, st.identityExpiresAt)
	})

	t.Run("mid-backlog wall-clock API token expiry fails closed without DB trigger", func(t *testing.T) {
		t0 := time.Now().UTC().Truncate(time.Second).Add(time.Hour)
		clockNow := t0
		tokExp := t0.Add(4 * time.Second)
		bus := newFakeEventBus(256)
		authStore := newFakeEventAuthStore()
		authStore.apiTokens["tok_1"] = reauthTokenRecord{
			ID: "tok_1", UserID: "usr_1", Scopes: []string{ScopeRead}, ExpiresAt: &tokExp,
		}
		svc := NewEventService(authStore, bus, slog.New(slog.NewTextHandler(io.Discard, nil)))
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		openCtx := tenant.With(ctx, tenant.Scope{
			TenantID: "tnt_1", Slug: "tnt_1", Status: domain.TenantActive, Role: "member",
		})
		openCtx = auth.WithIdentity(openCtx, auth.Identity{UserID: "usr_1", TokenID: "tok_1", Scopes: []string{ScopeRead}})
		st, err := svc.Open(openCtx, "mine", "")
		require.NoError(t, err)
		defer st.closeSubscription()
		require.Equal(t, tokExp, st.identityExpiresAt)

		st.now = func() time.Time { return clockNow }
		st.lastAuthCheck = t0
		st.backlog = makeBenchmarkWireBacklog("tnt_1", 20)
		st.last = 20

		ev1, ok := st.Next(ctx, nil, nil)
		require.True(t, ok)
		require.Equal(t, int64(1), ev1.Seq)

		clockNow = tokExp
		ev2, ok := st.Next(ctx, nil, nil)
		require.False(t, ok, "expired API token must fail closed mid-backlog without waiting for DB trigger")
		require.Equal(t, Event{}, ev2)
	})

	t.Run("live event arriving after wall-clock session expiry fails closed without emitting event", func(t *testing.T) {
		t0 := time.Now().UTC().Truncate(time.Second).Add(time.Hour)
		exp := t0.Add(3 * time.Second)
		var clockNano atomic.Int64
		clockNano.Store(t0.UnixNano())
		bus := newFakeEventBus(256)
		authStore := newFakeEventAuthStore()
		authStore.sessionExpiry["ses_1"] = exp
		svc := NewEventService(authStore, bus, slog.New(slog.NewTextHandler(io.Discard, nil)))
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		st := openHubTestStream(ctx, t, svc, "tnt_1", "usr_1", "ses_1", "mine")
		defer st.closeSubscription()
		require.Equal(t, exp, st.identityExpiresAt)
		st.now = func() time.Time { return time.Unix(0, clockNano.Load()).UTC() }
		st.lastAuthCheck = t0

		resCh := make(chan eventNextResult, 1)
		go func() {
			ev, ok := st.Next(ctx, nil, nil)
			resCh <- eventNextResult{ev: ev, ok: ok}
		}()

		time.Sleep(15 * time.Millisecond)
		clockNano.Store(t0.Add(4 * time.Second).UnixNano())
		require.True(t, bus.emit([]byte(`{"seq":1,"tenant_id":"tnt_1","project_id":"prj_1","instance_id":"ins_1","owner_id":"usr_1","type":"instance.updated","data":{"id":"ins_1"}}`)))

		res := recvWithTimeout(t, resCh, "Next() after wall-clock expiry while idle")
		require.False(t, res.ok, "live event arriving after session expiry must not be emitted")
		require.Equal(t, Event{}, res.ev)
	})

	t.Run("upstream pubsub disconnect mid-backlog fails closed without emitting remaining backlog", func(t *testing.T) {
		bus := newFakeEventBus(256)
		authStore := newFakeEventAuthStore()
		svc := NewEventService(authStore, bus, slog.New(slog.NewTextHandler(io.Discard, nil)))
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		st := openHubTestStream(ctx, t, svc, "tnt_1", "usr_1", "ses_1", "mine")
		defer st.closeSubscription()

		st.backlog = makeBenchmarkWireBacklog("tnt_1", 100)
		st.last = 100

		for i := range 10 {
			ev, ok := st.Next(ctx, nil, nil)
			require.True(t, ok)
			require.Equal(t, int64(i+1), ev.Seq)
		}

		bus.disconnect()
		ev, ok := st.Next(ctx, nil, nil)
		require.False(t, ok, "upstream disconnect mid-backlog must close stream rather than emit remaining backlog")
		require.Equal(t, Event{}, ev)
		require.Empty(t, st.backlog)
	})

	t.Run("slow client eviction mid-backlog isolates only slow client while healthy clients finish backlog", func(t *testing.T) {
		bus := newFakeEventBus(1024)
		authStore := newFakeEventAuthStore()
		svc := NewEventService(authStore, bus, slog.New(slog.NewTextHandler(io.Discard, nil)))
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		stSlow := openHubTestStream(ctx, t, svc, "tnt_1", "usr_1", "ses_1", "mine")
		defer stSlow.closeSubscription()
		stHealthy := openHubTestStream(ctx, t, svc, "tnt_1", "usr_1", "ses_1", "mine")
		defer stHealthy.closeSubscription()

		stSlow.backlog = makeBenchmarkWireBacklog("tnt_1", 20)
		stSlow.last = 20
		stHealthy.backlog = makeBenchmarkWireBacklog("tnt_1", 20)
		stHealthy.last = 20

		for seq := int64(101); seq <= int64(100+eventSubscriberBuffer+10); seq++ {
			require.True(t, bus.emit([]byte(fmt.Sprintf(
				`{"seq":%d,"tenant_id":"tnt_1","project_id":"prj_1","instance_id":"ins_1","owner_id":"usr_1","type":"instance.updated","data":{"id":"ins_1"}}`,
				seq,
			))))
			if seq%64 == 0 {
				ev, ok := stHealthy.Next(ctx, nil, nil)
				require.True(t, ok)
				require.Greater(t, ev.Seq, int64(0))
			}
		}
		stHealthy.flushRouted(ctx)

		_, okSlow := stSlow.Next(ctx, nil, nil)
		require.False(t, okSlow, "evicted slow client must fail closed instead of serving stale backlog")

		evHealthy, okHealthy := stHealthy.Next(ctx, nil, nil)
		require.True(t, okHealthy, "healthy sibling stream must stay open and continue draining")
		require.Greater(t, evHealthy.Seq, int64(0))
	})

	t.Run("concurrent backlog drain and coalesced flush under GOMAXPROCS=1 completes without deadlock", func(t *testing.T) {
		prev := runtime.GOMAXPROCS(1)
		defer runtime.GOMAXPROCS(prev)

		bus := newFakeEventBus(4096)
		authStore := newFakeEventAuthStore()
		svc := NewEventService(authStore, bus, slog.New(slog.NewTextHandler(io.Discard, nil)))
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()

		const numClients = 32
		const backlogSize = 50
		template := makeBenchmarkWireBacklog("tnt_1", backlogSize)
		streams := make([]*EventStream, numClients)
		for i := range numClients {
			st := openHubTestStream(ctx, t, svc, "tnt_1", "usr_1", "ses_1", "mine")
			st.backlog = append([]wireEvent(nil), template...)
			st.last = backlogSize
			streams[i] = st
		}
		defer func() {
			for _, st := range streams {
				st.closeSubscription()
			}
		}()

		var wg sync.WaitGroup
		errCh := make(chan error, numClients)
		for idx, st := range streams {
			wg.Go(func() {
				for i := range backlogSize {
					ev, ok := st.Next(ctx, nil, nil)
					if !ok {
						errCh <- fmt.Errorf("client %d closed early at event %d (ctx=%v)", idx, i+1, ctx.Err())
						return
					}
					if ev.Seq != int64(i+1) {
						errCh <- fmt.Errorf("client %d got seq %d want %d", idx, ev.Seq, i+1)
						return
					}
				}
			})
		}
		wg.Wait()
		close(errCh)
		for err := range errCh {
			require.NoError(t, err)
		}
		require.NoError(t, ctx.Err())
	})

	t.Run("session expiring during remaining refreshAuthorization batch queries fails closed without emitting event", func(t *testing.T) {
		t0 := time.Now().UTC().Truncate(time.Second).Add(time.Hour)
		exp := t0.Add(5 * time.Second)
		var clockNano atomic.Int64
		clockNano.Store(t0.UnixNano())

		bus := newFakeEventBus(256)
		authStore := newFakeEventAuthStore()
		authStore.sessionExpiry["ses_1"] = exp
		svc := NewEventService(authStore, bus, slog.New(slog.NewTextHandler(io.Discard, nil)))
		svc.now = func() time.Time { return time.Unix(0, clockNano.Load()).UTC() }
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		st := openHubTestStream(ctx, t, svc, "tnt_1", "usr_1", "ses_1", "mine")
		defer st.closeSubscription()
		require.Equal(t, exp, st.identityExpiresAt)
		st.backlog = makeBenchmarkWireBacklog("tnt_1", 10)
		st.last = 10

		authStore.mu.Lock()
		authStore.onQueryRow = func(query string) {
			if strings.Contains(query, "-- name: GetEnvironmentIDRolloutState") {
				clockNano.Store(exp.UnixNano())
			}
		}
		authStore.mu.Unlock()

		ev, ok := st.Next(ctx, nil, nil)
		require.False(t, ok, "session expiring during remaining refreshAuthorization queries must fail closed without emitting event")
		require.Equal(t, Event{}, ev)
		require.Empty(t, st.backlog)
		require.Equal(t, t0, st.lastAuthCheck, "rejected refresh must not advance lastAuthCheck")
	})

	t.Run("API token expiring during remaining refreshAuthorization batch queries fails closed without emitting event", func(t *testing.T) {
		t0 := time.Now().UTC().Truncate(time.Second).Add(time.Hour)
		tokExp := t0.Add(5 * time.Second)
		var clockNano atomic.Int64
		clockNano.Store(t0.UnixNano())

		bus := newFakeEventBus(256)
		authStore := newFakeEventAuthStore()
		authStore.apiTokens["tok_1"] = reauthTokenRecord{
			ID: "tok_1", UserID: "usr_1", Scopes: []string{ScopeRead}, ExpiresAt: &tokExp,
		}
		svc := NewEventService(authStore, bus, slog.New(slog.NewTextHandler(io.Discard, nil)))
		svc.now = func() time.Time { return time.Unix(0, clockNano.Load()).UTC() }
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		openCtx := tenant.With(ctx, tenant.Scope{
			TenantID: "tnt_1", Slug: "tnt_1", Status: domain.TenantActive, Role: "member",
		})
		openCtx = auth.WithIdentity(openCtx, auth.Identity{UserID: "usr_1", TokenID: "tok_1", Scopes: []string{ScopeRead}})
		st, err := svc.Open(openCtx, "mine", "")
		require.NoError(t, err)
		defer st.closeSubscription()
		require.Equal(t, tokExp, st.identityExpiresAt)
		st.backlog = makeBenchmarkWireBacklog("tnt_1", 10)
		st.last = 10

		authStore.mu.Lock()
		authStore.onQueryRow = func(query string) {
			if strings.Contains(query, "-- name: GetEnvironmentIDRolloutState") {
				clockNano.Store(tokExp.UnixNano())
			}
		}
		authStore.mu.Unlock()

		ev, ok := st.Next(ctx, nil, nil)
		require.False(t, ok, "API token expiring during remaining refreshAuthorization queries must fail closed without emitting event")
		require.Equal(t, Event{}, ev)
		require.Empty(t, st.backlog)
		require.Equal(t, t0, st.lastAuthCheck, "rejected refresh must not advance lastAuthCheck")
	})

	t.Run("session expiring during remaining Open queries fails closed and releases hub subscription", func(t *testing.T) {
		t0 := time.Now().UTC().Truncate(time.Second).Add(time.Hour)
		exp := t0.Add(5 * time.Second)
		var clockNano atomic.Int64
		clockNano.Store(t0.UnixNano())

		bus := newFakeEventBus(256)
		authStore := newFakeEventAuthStore()
		authStore.sessionExpiry["ses_1"] = exp
		authStore.onQueryRow = func(query string) {
			if strings.Contains(query, "-- name: GetEnvironmentIDRolloutState") {
				clockNano.Store(exp.UnixNano())
			}
		}
		svc := NewEventService(authStore, bus, slog.New(slog.NewTextHandler(io.Discard, nil)))
		svc.now = func() time.Time { return time.Unix(0, clockNano.Load()).UTC() }
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		openCtx := tenant.With(ctx, tenant.Scope{
			TenantID: "tnt_1", Slug: "tnt_1", Status: domain.TenantActive, Role: "member",
		})
		openCtx = auth.WithIdentity(openCtx, auth.Identity{UserID: "usr_1", SessionID: "ses_1"})
		_, err := svc.Open(openCtx, "mine", "")
		require.Error(t, err)
		require.Equal(t, errs.CodeUnauthenticated, errs.From(err).Code)
		require.Eventually(t, func() bool {
			_, active := bus.stats()
			return active == 0
		}, time.Second, 5*time.Millisecond)
	})
}

func TestEventHubCoalescedFlushMultiWaiterOrdering(t *testing.T) {
	runtime.GC()
	baseline := runtime.NumGoroutine()

	bus := newFakeEventBus(256)
	hub := newEventHub(bus, slog.New(slog.NewTextHandler(io.Discard, nil)))

	dispatchedSeq1 := make(chan struct{})
	releaseSeq1 := make(chan struct{})
	dispatchedSeq4 := make(chan struct{})
	releaseSeq4 := make(chan struct{})
	var seq1Once, seq4Once sync.Once
	var rel1Once, rel4Once sync.Once
	release1 := func() { rel1Once.Do(func() { close(releaseSeq1) }) }
	release4 := func() { rel4Once.Do(func() { close(releaseSeq4) }) }
	defer release1()
	defer release4()

	hub.testAfterDispatch = func(ev routedEvent) {
		switch ev.wire.Seq {
		case 1:
			seq1Once.Do(func() { close(dispatchedSeq1) })
			<-releaseSeq1
		case 4:
			seq4Once.Do(func() { close(dispatchedSeq4) })
			<-releaseSeq4
		}
	}
	registered := make(chan chan struct{}, 64)
	hub.testOnFlushRegister = func(wait chan struct{}) {
		registered <- wait
	}

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	const groupSize = 8
	subs1 := make([]*hubSubscription, groupSize)
	subs2 := make([]*hubSubscription, groupSize)
	for i := range groupSize {
		sub, err := hub.subscribe(ctx, "tnt_1")
		require.NoError(t, err)
		defer sub.close()
		subs1[i] = sub
	}
	for i := range groupSize {
		sub, err := hub.subscribe(ctx, "tnt_1")
		require.NoError(t, err)
		defer sub.close()
		subs2[i] = sub
	}

	emitSeq := func(seq int64) {
		t.Helper()
		require.True(t, bus.emit([]byte(fmt.Sprintf(
			`{"seq":%d,"tenant_id":"tnt_1","project_id":"prj_1","instance_id":"ins_1","owner_id":"usr_1","type":"instance.updated","data":{"id":"ins_1"}}`,
			seq,
		))))
	}
	drainNonBlockingSeqs := func(ch <-chan routedEvent) []int64 {
		var got []int64
		for {
			select {
			case ev, ok := <-ch:
				require.True(t, ok, "subscriber channel unexpectedly closed")
				got = append(got, ev.wire.Seq)
			default:
				return got
			}
		}
	}

	emitSeq(1)
	emitSeq(2)
	emitSeq(3)
	recvWithTimeout(t, dispatchedSeq1, "seq 1 dispatch")

	group1Done := make(chan int, groupSize)
	for i, sub := range subs1 {
		go func(idx int, s *hubSubscription) {
			s.flush(ctx)
			group1Done <- idx
		}(i, sub)
	}

	batch1Wait := recvWithTimeout(t, registered, "group 1 waiter 0 registration")
	for i := 1; i < groupSize; i++ {
		gotWait := recvWithTimeout(t, registered, fmt.Sprintf("group 1 waiter %d registration", i))
		require.Equal(t, batch1Wait, gotWait, "all %d group 1 waiters must coalesce onto the same barrier", groupSize)
	}

	select {
	case idx := <-group1Done:
		t.Fatalf("group 1 waiter %d returned before seq 1..3 barrier completed", idx)
	default:
	}

	release1()
	for range groupSize {
		recvWithTimeout(t, group1Done, "group 1 coalesced flush completion")
	}
	for i, sub := range subs1 {
		require.Equal(t, []int64{1, 2, 3}, drainNonBlockingSeqs(sub.ch), "group 1 subscriber %d must observe ordered seq 1..3 before flush returns", i)
	}

	emitSeq(4)
	emitSeq(5)
	emitSeq(6)
	recvWithTimeout(t, dispatchedSeq4, "seq 4 dispatch")

	group1Batch2Done := make(chan int, groupSize)
	for i, sub := range subs1 {
		go func(idx int, s *hubSubscription) {
			s.flush(ctx)
			group1Batch2Done <- idx
		}(i, sub)
	}
	batch2Wait := recvWithTimeout(t, registered, "group 1 batch 2 waiter 0 registration")
	require.NotEqual(t, batch1Wait, batch2Wait, "batch 2 must allocate a fresh barrier distinct from completed batch 1")
	for i := 1; i < groupSize; i++ {
		gotWait := recvWithTimeout(t, registered, fmt.Sprintf("group 1 batch 2 waiter %d registration", i))
		require.Equal(t, batch2Wait, gotWait, "all group 1 batch 2 waiters must coalesce onto batch 2 barrier")
	}

	emitSeq(7)
	group2Done := make(chan int, groupSize)
	for i, sub := range subs2 {
		go func(idx int, s *hubSubscription) {
			s.flush(ctx)
			group2Done <- idx
		}(i, sub)
	}
	for i := range groupSize {
		gotWait := recvWithTimeout(t, registered, fmt.Sprintf("group 2 waiter %d registration", i))
		require.Equal(t, batch2Wait, gotWait, "all group 2 waiters arriving before detach must share batch 2 barrier")
	}

	select {
	case idx := <-group1Batch2Done:
		t.Fatalf("group 1 batch 2 waiter %d returned before seq 4..7 barrier completed", idx)
	case idx := <-group2Done:
		t.Fatalf("group 2 waiter %d returned before seq 4..7 barrier completed", idx)
	default:
	}

	release4()
	for range groupSize {
		recvWithTimeout(t, group1Batch2Done, "group 1 batch 2 flush completion")
	}
	for range groupSize {
		recvWithTimeout(t, group2Done, "group 2 flush completion")
	}
	for i, sub := range subs1 {
		require.Equal(t, []int64{4, 5, 6, 7}, drainNonBlockingSeqs(sub.ch), "group 1 subscriber %d must observe ordered seq 4..7 before batch 2 flush returns", i)
	}
	for i, sub := range subs2 {
		require.Equal(t, []int64{1, 2, 3, 4, 5, 6, 7}, drainNonBlockingSeqs(sub.ch), "group 2 subscriber %d must observe ordered seq 1..7 before flush returns", i)
	}

	cancel()
	waitForGoroutinesToSettle(t, baseline)
}
