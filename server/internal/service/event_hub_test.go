package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/auth"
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

	chA, unsubA, err := hub.subscribe(ctx, "tnt_a")
	require.NoError(t, err)
	defer unsubA()

	chB, unsubB, err := hub.subscribe(ctx, "tnt_b")
	require.NoError(t, err)
	defer unsubB()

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
			ch, _, err := hub.subscribe(ctx, tid)
			require.NoError(t, err)
			if ti == tenants-1 && si == subsPerTenant-1 {
				lastCh, lastCancel = ch, cancel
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
	ch2, _, err := hub.subscribe(ctx2, "tnt_001")
	require.NoError(t, err)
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

func TestEventHubSlowClientIsolation(t *testing.T) {
	t.Run("cross-tenant burst evicts 0 of 495 stalled unrelated subscribers", func(t *testing.T) {
		bus := newFakeEventBus(1024)
		hub := newEventHub(bus, slog.New(slog.NewTextHandler(io.Discard, nil)))
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		const numTenants = 100
		const subsPerTenant = 5
		const burst = 500

		healthyA := make([]<-chan routedEvent, subsPerTenant)
		for i := range subsPerTenant {
			ch, _, err := hub.subscribe(ctx, "tnt_000")
			require.NoError(t, err)
			healthyA[i] = ch
		}

		otherSubs := make([]<-chan routedEvent, 0, (numTenants-1)*subsPerTenant)
		for ti := 1; ti < numTenants; ti++ {
			tid := fmt.Sprintf("tnt_%03d", ti)
			for range subsPerTenant {
				ch, _, err := hub.subscribe(ctx, tid)
				require.NoError(t, err)
				otherSubs = append(otherSubs, ch)
			}
		}

		var wg sync.WaitGroup
		var received atomic.Int64
		for _, ch := range healthyA {
			wg.Go(func() {
				for range burst {
					ev, ok := <-ch
					if !ok || ev.wire.TenantID != "tnt_000" {
						return
					}
					received.Add(1)
				}
			})
		}

		for seq := int64(1); seq <= burst; seq++ {
			payload := fmt.Sprintf(`{"seq":%d,"tenant_id":"tnt_000","project_id":"prj_0","instance_id":"ins_0","owner_id":"usr_0","type":"instance.updated","data":{"id":"ins_0"}}`, seq)
			require.True(t, bus.emit([]byte(payload)))
		}
		wg.Wait()
		require.Equal(t, int64(burst*subsPerTenant), received.Load())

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
		const burst = 500

		stalledA, _, err := hub.subscribe(ctx, "tnt_a")
		require.NoError(t, err)

		healthyA := make([]<-chan routedEvent, healthyCount)
		for i := range healthyCount {
			ch, _, subErr := hub.subscribe(ctx, "tnt_a")
			require.NoError(t, subErr)
			healthyA[i] = ch
		}

		stalledOther := make([]<-chan routedEvent, 20)
		for i := range stalledOther {
			ch, _, subErr := hub.subscribe(ctx, fmt.Sprintf("tnt_other_%02d", i))
			require.NoError(t, subErr)
			stalledOther[i] = ch
		}

		var wg sync.WaitGroup
		var maxLatency atomic.Int64
		var received atomic.Int64
		start := time.Now()
		for _, ch := range healthyA {
			wg.Go(func() {
				for range burst {
					ev, ok := <-ch
					if !ok || ev.wire.TenantID != "tnt_a" {
						return
					}
					received.Add(1)
				}
				elapsed := time.Since(start).Nanoseconds()
				for {
					prev := maxLatency.Load()
					if elapsed <= prev || maxLatency.CompareAndSwap(prev, elapsed) {
						break
					}
				}
			})
		}

		for seq := int64(1); seq <= burst; seq++ {
			payload := fmt.Sprintf(`{"seq":%d,"tenant_id":"tnt_a","project_id":"prj_a","instance_id":"ins_a","owner_id":"usr_a","type":"instance.updated","data":{"id":"ins_a"}}`, seq)
			require.True(t, bus.emit([]byte(payload)))
		}
		wg.Wait()
		require.Equal(t, int64(burst*healthyCount), received.Load())
		require.Less(t, time.Duration(maxLatency.Load()), 2*time.Second)

		drained := 0
		for range stalledA {
			drained++
		}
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

		fullSub, _, err := hub.subscribe(ctx, "tnt_full")
		require.NoError(t, err)
		healthySub, _, err := hub.subscribe(ctx, "tnt_ok")
		require.NoError(t, err)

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

		drained := 0
		for range fullSub {
			drained++
		}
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
		routed, unsub, err := hub.subscribe(ctx, tid)
		require.NoError(t, err)
		streams = append(streams, &EventStream{
			routed:      routed,
			unsubscribe: unsub,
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

	routed2, unsub2, err := hub.subscribe(ctx, "tnt_00")
	require.NoError(t, err)
	defer unsub2()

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
	_, _, err := hub.subscribe(ctx1, "tnt_a")
	require.ErrorIs(t, err, context.DeadlineExceeded)
	waitForGoroutinesToSettle(t, baseline)

	ctxA, cancelA := context.WithCancel(t.Context())
	ctxB, cancelB := context.WithCancel(t.Context())
	defer cancelB()

	errA := make(chan error, 1)
	go func() {
		_, _, subErr := hub.subscribe(ctxA, "tnt_a")
		errA <- subErr
	}()

	chBResult := make(chan (<-chan routedEvent), 1)
	errB := make(chan error, 1)
	go func() {
		ch, _, subErr := hub.subscribe(ctxB, "tnt_b")
		chBResult <- ch
		errB <- subErr
	}()

	require.Eventually(t, func() bool {
		calls, _ := bus.stats()
		return calls == 2
	}, time.Second, 5*time.Millisecond)

	cancelA()
	require.ErrorIs(t, <-errA, context.Canceled)

	close(bus.subscribeGate)
	require.NoError(t, <-errB)
	chB := <-chBResult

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
				ch, unsub, err := hub.subscribe(ctx, tid)
				if err != nil {
					cancel()
					continue
				}
				if round%3 == 0 {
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
					unsub()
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

	routed1, unsub1, err := hub.subscribe(ctx, "tnt_1")
	require.NoError(t, err)
	defer unsub1()
	routed2, unsub2, err := hub.subscribe(ctx, "tnt_1")
	require.NoError(t, err)
	defer unsub2()
	routedOther, unsubOther, err := hub.subscribe(ctx, "tnt_2")
	require.NoError(t, err)
	defer unsubOther()

	streamPending := &EventStream{
		routed:  routed1,
		filter:  eventFilter{tenantID: "tnt_1", userID: "usr_1", active: true, member: map[string]bool{"prj_1": true}},
		rollout: "pending",
		logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	streamComplete := &EventStream{
		routed:  routed2,
		filter:  eventFilter{tenantID: "tnt_1", userID: "usr_admin", active: true, all: true},
		rollout: "complete",
		logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	streamOther := &EventStream{
		routed: routedOther,
		filter: eventFilter{tenantID: "tnt_2", userID: "usr_2", active: true, all: true},
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}

	require.True(t, bus.emit([]byte(`not-json`)))
	require.True(t, bus.emit([]byte(`{"seq":10,"tenant_id":"tnt_1","project_id":"prj_1","instance_id":"ins_1","owner_id":"usr_1","type":"instance.updated","data":{"id":"ins_1","environment_id_status":"applied","environment_id_pending":false}}`)))

	var wg sync.WaitGroup
	var evPending, evComplete Event
	wg.Go(func() {
		ev, ok := streamPending.Next(ctx, nil, nil)
		require.True(t, ok)
		evPending = ev
	})
	wg.Go(func() {
		ev, ok := streamComplete.Next(ctx, nil, nil)
		require.True(t, ok)
		evComplete = ev
	})
	wg.Wait()

	var docPending, docComplete map[string]any
	require.NoError(t, json.Unmarshal(evPending.Data, &docPending))
	require.NoError(t, json.Unmarshal(evComplete.Data, &docComplete))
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
				ch, _, err := hub.subscribe(ctx, tid)
				if err != nil {
					b.Fatal(err)
				}
				if ti == 0 {
					targetStreams = append(targetStreams, &EventStream{
						routed:  ch,
						filter:  eventFilter{tenantID: tid, userID: "usr_0", active: true, all: true},
						rollout: "complete",
						logger:  logger,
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
				ch, _, err := hub.subscribe(ctx, tid)
				if err != nil {
					b.Fatal(err)
				}
				if ti == 0 {
					activeA[si] = ch
				} else {
					otherSubs = append(otherSubs, ch)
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
				ch, _, err := hub.subscribe(ctx, tid)
				if err != nil {
					b.Fatal(err)
				}
				switch {
				case ti == 0 && si > 0:
					healthyA = append(healthyA, ch)
				case ti > 0:
					otherSubs = append(otherSubs, ch)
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
