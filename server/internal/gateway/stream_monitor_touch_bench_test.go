package gateway

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type benchNoopActivity struct{}

func (benchNoopActivity) TouchActivity(context.Context, string, string) error {
	return nil
}

type benchFastAuthorizer struct{}

func (benchFastAuthorizer) AuthorizeToken(context.Context, string, string, bool) (Route, error) {
	return Route{}, nil
}

func (benchFastAuthorizer) AuthorizeTicket(context.Context, string, string, bool) (Route, error) {
	return Route{}, nil
}

func (benchFastAuthorizer) AuthorizePreviewTicket(context.Context, string, string, int, bool) (Route, error) {
	return Route{}, nil
}

func (benchFastAuthorizer) AuthorizeSession(context.Context, string, string, string, bool) (Route, error) {
	return Route{}, nil
}

func (benchFastAuthorizer) ReauthorizeSession(ctx context.Context, userID, sessionID, instanceID string) (Route, error) {
	if bound := RequestAccess(ctx).Binding; bound != nil {
		return *bound, nil
	}
	return Route{InstanceID: instanceID, UserID: userID, SessionID: sessionID}, nil
}

func benchSeedTouched(p *instanceProxy, routes []Route, fn func(i int) time.Time) {
	for i, r := range routes {
		key := touchKey{tenantID: r.TenantID, instanceID: r.InstanceID}
		shard := &p.touched[touchShardIndex(key.tenantID, key.instanceID)]
		shard.mu.Lock()
		if shard.entries == nil {
			shard.entries = make(map[touchKey]time.Time)
		}
		shard.entries[key] = fn(i)
		shard.mu.Unlock()
	}
}

func benchSetGroupDueLocked(m *streamMonitor, g *streamGroup, past time.Time) {
	g.nextCheck = past
	m.heap.fix(g.heapIdx)
}

func BenchmarkStreamMonitorOnTick(b *testing.B) {
	for _, groups := range []int{10, 1000, 10000, 25000} {
		b.Run(fmt.Sprintf("G=%d/0Due", groups), func(b *testing.B) {
			m := &streamMonitor{
				interval:   24 * time.Hour,
				authorizer: benchFastAuthorizer{},
			}
			defer m.Stop()

			base := baseDedupRoute()
			base.TunnelGeneration = ""
			cancels := make([]context.CancelCauseFunc, groups)
			unregs := make([]func(), groups)
			for i := range groups {
				r := base
				r.InstanceID = fmt.Sprintf("ins_%026d", i)
				r.SessionID = fmt.Sprintf("ses_%d", i)
				ctx, cancel := context.WithCancelCause(context.Background())
				cancels[i] = cancel
				unregs[i] = m.register(ctx, cancel, r)
			}
			defer func() {
				for i := range groups {
					unregs[i]()
					cancels[i](nil)
				}
			}()

			past := time.Now().Add(-time.Millisecond)
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				m.mu.Lock()
				if m.timer != nil {
					m.timer.Stop()
					m.timer = nil
				}
				m.timerGen++
				gen := m.timerGen
				m.scheduled = true
				m.fireAt = past
				m.mu.Unlock()

				m.onTick(gen)
			}
			b.StopTimer()
		})

		b.Run(fmt.Sprintf("G=%d/10Due", groups), func(b *testing.B) {
			const dueCount = 10
			var tickWG sync.WaitGroup
			m := &streamMonitor{
				interval:   24 * time.Hour,
				authorizer: benchFastAuthorizer{},
				onSuccess: func(Route) {
					tickWG.Done()
				},
			}
			defer m.Stop()

			base := baseDedupRoute()
			base.TunnelGeneration = ""
			cancels := make([]context.CancelCauseFunc, groups)
			unregs := make([]func(), groups)
			dueKeys := make([]streamGroupKey, dueCount)
			for i := range groups {
				r := base
				r.InstanceID = fmt.Sprintf("ins_%026d", i)
				r.SessionID = fmt.Sprintf("ses_%d", i)
				ctx, cancel := context.WithCancelCause(context.Background())
				cancels[i] = cancel
				unregs[i] = m.register(ctx, cancel, r)
				if i < dueCount {
					dueKeys[i] = makeStreamGroupKey(r, AccessRequest{})
				}
			}
			defer func() {
				for i := range groups {
					unregs[i]()
					cancels[i](nil)
				}
			}()

			dueGroups := make([]*streamGroup, dueCount)
			m.mu.Lock()
			for i, k := range dueKeys {
				dueGroups[i] = m.groups[k]
			}
			m.mu.Unlock()

			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				b.StopTimer()
				past := time.Now().Add(-time.Millisecond)
				m.mu.Lock()
				if m.timer != nil {
					m.timer.Stop()
					m.timer = nil
				}
				for _, g := range dueGroups {
					benchSetGroupDueLocked(m, g, past)
				}
				m.timerGen++
				gen := m.timerGen
				m.scheduled = true
				m.fireAt = past
				m.mu.Unlock()
				tickWG.Add(dueCount)
				b.StartTimer()

				m.onTick(gen)
				tickWG.Wait()
			}
			b.StopTimer()
		})
	}
}

func BenchmarkStreamMonitorRegisterUnregister(b *testing.B) {
	for _, k := range []int{1, 100, 1000, 5000} {
		b.Run(fmt.Sprintf("K=%d/Serial", k), func(b *testing.B) {
			m := &streamMonitor{
				interval:   24 * time.Hour,
				authorizer: benchFastAuthorizer{},
			}
			defer m.Stop()

			route := baseDedupRoute()
			route.TunnelGeneration = ""
			bound := cloneRoute(route)
			req := AccessRequest{Version: route.Version, Binding: &bound}
			baseCtx := withAccessReq(context.Background(), req)

			cancels := make([]context.CancelCauseFunc, k)
			unregs := make([]func(), k)
			for i := range k {
				ctx, cancel := context.WithCancelCause(baseCtx)
				cancels[i] = cancel
				unregs[i] = m.register(ctx, cancel, route)
			}
			defer func() {
				for i := range k {
					unregs[i]()
					cancels[i](nil)
				}
			}()

			ctx, cancel := context.WithCancelCause(baseCtx)
			defer cancel(nil)

			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				unreg := m.register(ctx, cancel, route)
				unreg()
			}
			b.StopTimer()
		})

		b.Run(fmt.Sprintf("K=%d/Parallel", k), func(b *testing.B) {
			m := &streamMonitor{
				interval:   24 * time.Hour,
				authorizer: benchFastAuthorizer{},
			}
			defer m.Stop()

			route := baseDedupRoute()
			route.TunnelGeneration = ""
			bound := cloneRoute(route)
			req := AccessRequest{Version: route.Version, Binding: &bound}
			baseCtx := withAccessReq(context.Background(), req)

			cancels := make([]context.CancelCauseFunc, k)
			unregs := make([]func(), k)
			for i := range k {
				ctx, cancel := context.WithCancelCause(baseCtx)
				cancels[i] = cancel
				unregs[i] = m.register(ctx, cancel, route)
			}
			defer func() {
				for i := range k {
					unregs[i]()
					cancels[i](nil)
				}
			}()

			b.ReportAllocs()
			b.ResetTimer()
			b.RunParallel(func(pb *testing.PB) {
				ctx, cancel := context.WithCancelCause(baseCtx)
				defer cancel(nil)
				for pb.Next() {
					unreg := m.register(ctx, cancel, route)
					unreg()
				}
			})
			b.StopTimer()
		})
	}
}

func benchSeedCanceledMembers(m *streamMonitor, route Route, count int, keepOneLive bool) (streamGroupKey, func()) {
	liveCtx, liveCancel := context.WithCancelCause(context.Background())
	unregFirst := m.register(liveCtx, liveCancel, route)
	key := makeStreamGroupKey(route, AccessRequest{})

	canceledCtx, cancelFn := context.WithCancelCause(context.Background())
	cancelFn(context.Canceled)
	canceledFn := func() context.Context { return canceledCtx }

	m.mu.Lock()
	g := m.groups[key]
	if g != nil {
		extra := count
		if !keepOneLive {
			extra = count - 1
		}
		for range extra {
			entry := &monitoredStream{
				ctx:    canceledFn,
				cancel: cancelFn,
				group:  g,
			}
			g.members[entry] = struct{}{}
		}
	}
	m.mu.Unlock()

	if !keepOneLive {
		liveCancel(context.Canceled)
		return key, func() {}
	}
	return key, func() {
		unregFirst()
		liveCancel(nil)
	}
}

func BenchmarkStreamMonitorDroppedConnectionsBurst(b *testing.B) {
	const burst = 1000

	b.Run("Burst1000Canceled_AllDead_Register", func(b *testing.B) {
		m := &streamMonitor{
			interval:   24 * time.Hour,
			authorizer: benchFastAuthorizer{},
		}
		defer m.Stop()

		route := baseDedupRoute()
		route.TunnelGeneration = ""
		liveCtx, liveCancel := context.WithCancelCause(context.Background())
		defer liveCancel(nil)

		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			b.StopTimer()
			_, cleanup := benchSeedCanceledMembers(m, route, burst, false)
			b.StartTimer()

			unreg := m.register(liveCtx, liveCancel, route)
			b.StopTimer()
			unreg()
			cleanup()
			b.StartTimer()
		}
		b.StopTimer()
	})

	b.Run("Burst1000Canceled_With1Live_Register", func(b *testing.B) {
		m := &streamMonitor{
			interval:   24 * time.Hour,
			authorizer: benchFastAuthorizer{},
		}
		defer m.Stop()

		route := baseDedupRoute()
		route.TunnelGeneration = ""
		liveCtx, liveCancel := context.WithCancelCause(context.Background())
		defer liveCancel(nil)

		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			b.StopTimer()
			_, cleanup := benchSeedCanceledMembers(m, route, burst, true)
			b.StartTimer()

			unreg := m.register(liveCtx, liveCancel, route)
			b.StopTimer()
			unreg()
			cleanup()
			m.Stop()
			b.StartTimer()
		}
		b.StopTimer()
	})

	b.Run("Burst1000Canceled_OnTick_With10000LiveGroups", func(b *testing.B) {
		const bgGroups = 10000
		m := &streamMonitor{
			interval:   24 * time.Hour,
			authorizer: benchFastAuthorizer{},
		}
		defer m.Stop()

		base := baseDedupRoute()
		base.TunnelGeneration = ""
		bgCancels := make([]context.CancelCauseFunc, bgGroups)
		bgUnregs := make([]func(), bgGroups)
		for i := range bgGroups {
			r := base
			r.InstanceID = fmt.Sprintf("ins_bg_%023d", i)
			r.SessionID = fmt.Sprintf("ses_bg_%d", i)
			ctx, cancel := context.WithCancelCause(context.Background())
			bgCancels[i] = cancel
			bgUnregs[i] = m.register(ctx, cancel, r)
		}
		defer func() {
			for i := range bgGroups {
				bgUnregs[i]()
				bgCancels[i](nil)
			}
		}()

		burstRoute := base
		burstRoute.InstanceID = "ins_burst_0000000000000000"
		burstRoute.SessionID = "ses_burst"

		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			b.StopTimer()
			burstKey, _ := benchSeedCanceledMembers(m, burstRoute, burst, false)
			past := time.Now().Add(-time.Millisecond)
			m.mu.Lock()
			if m.timer != nil {
				m.timer.Stop()
				m.timer = nil
			}
			if g := m.groups[burstKey]; g != nil {
				benchSetGroupDueLocked(m, g, past)
			}
			m.timerGen++
			gen := m.timerGen
			m.scheduled = true
			m.fireAt = past
			m.mu.Unlock()
			b.StartTimer()

			m.onTick(gen)
		}
		b.StopTimer()
	})
}

func BenchmarkInstanceProxyTouch(b *testing.B) {
	for _, active := range []int{1000, 9999, 10001, 25000, 50000} {
		routes := make([]Route, active)
		for i := range active {
			routes[i] = Route{
				TenantID:   "tnt_1",
				InstanceID: fmt.Sprintf("ins_%026d", i),
			}
		}

		b.Run(fmt.Sprintf("Active=%d/ForceTrue", active), func(b *testing.B) {
			baseNow := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
			curNow := baseNow.Add(10 * time.Second)
			p := NewInstanceProxy(InstanceOptions{
				Activity: benchNoopActivity{},
				Now:      func() time.Time { return curNow },
			}).(*instanceProxy)
			benchSeedTouched(p, routes, func(int) time.Time { return baseNow })

			b.ReportAllocs()
			b.ResetTimer()
			for i := range b.N {
				p.touch(routes[i%active], true)
			}
			b.StopTimer()
		})

		b.Run(fmt.Sprintf("Active=%d/PeriodicExpired", active), func(b *testing.B) {
			baseNow := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
			step := (activityInterval + time.Duration(active) - 1) / time.Duration(active)
			var clockNano atomic.Int64
			clockNano.Store(baseNow.UnixNano())
			p := NewInstanceProxy(InstanceOptions{
				Activity: benchNoopActivity{},
				Now:      func() time.Time { return time.Unix(0, clockNano.Load()) },
			}).(*instanceProxy)
			benchSeedTouched(p, routes, func(i int) time.Time {
				return baseNow.Add(-time.Duration(active-i) * step)
			})

			b.ReportAllocs()
			b.ResetTimer()
			for i := range b.N {
				clockNano.Store(baseNow.Add(time.Duration(i) * step).UnixNano())
				p.touch(routes[i%active], false)
			}
			b.StopTimer()
		})
	}
}

func BenchmarkInstanceProxyAcquireWSWithTouchContention(b *testing.B) {
	for _, active := range []int{1000, 25000} {
		b.Run(fmt.Sprintf("Active=%d/90WS_10Touch", active), func(b *testing.B) {
			routes := make([]Route, active)
			for i := range active {
				routes[i] = Route{
					TenantID:   "tnt_1",
					InstanceID: fmt.Sprintf("ins_%026d", i),
				}
			}
			baseNow := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
			curNow := baseNow.Add(10 * time.Second)
			p := NewInstanceProxy(InstanceOptions{
				Activity:      benchNoopActivity{},
				MaxWebSockets: 10000,
				Now:           func() time.Time { return curNow },
			}).(*instanceProxy)
			benchSeedTouched(p, routes, func(int) time.Time { return baseNow })

			var workerSeed atomic.Int32
			b.ReportAllocs()
			b.ResetTimer()
			b.RunParallel(func(pb *testing.PB) {
				n := int(workerSeed.Add(1)) * 997
				for pb.Next() {
					idx := n % active
					if n%10 == 0 {
						p.touch(routes[idx], true)
					} else if release, ok := p.acquireWebSocket(routes[idx].InstanceID); ok {
						release()
					}
					n++
				}
			})
			b.StopTimer()
		})
	}
}
