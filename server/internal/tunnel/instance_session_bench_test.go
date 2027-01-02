package tunnel

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/cache"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
)

type delayedOwners struct {
	*cache.Memory
	rtt      time.Duration
	getCalls atomic.Int64
}

func (o *delayedOwners) Get(ctx context.Context, key string) (string, bool, error) {
	o.getCalls.Add(1)
	if o.rtt > 0 {
		timer := time.NewTimer(o.rtt)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return "", false, ctx.Err()
		}
	}
	return o.Memory.Get(ctx, key)
}

type delayedSessionValidator struct {
	*instanceRecorder
	rtt           time.Duration
	validateCalls atomic.Int64
}

func (v *delayedSessionValidator) ValidateInstanceTunnel(ctx context.Context, id, serial string) error {
	v.validateCalls.Add(1)
	if v.rtt > 0 {
		timer := time.NewTimer(v.rtt)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		}
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.serials[id] != serial {
		return errors.New("serial mismatch")
	}
	return nil
}

func (v *delayedSessionValidator) ClaimInstanceTunnel(ctx context.Context, id, serial string, publish func() error) error {
	if err := v.ValidateInstanceTunnel(ctx, id, serial); err != nil {
		return err
	}
	return publish()
}

func BenchmarkCheckInstanceSessionStampede(b *testing.B) {
	const (
		validatorRTT = 1 * time.Millisecond
		ownerRTT     = 500 * time.Microsecond
	)

	for _, concurrency := range []int{1, 100, 200} {
		name := fmt.Sprintf("Normal_C%d", concurrency)
		if concurrency > 1 {
			name = fmt.Sprintf("Stampede_C%d", concurrency)
		}
		b.Run(name, func(b *testing.B) {
			rec := newInstanceRecorder()
			instID := ids.New(ids.Instance)
			rec.serials[instID] = "ser_bench_1"

			validator := &delayedSessionValidator{
				instanceRecorder: rec,
				rtt:              validatorRTT,
			}
			owners := &delayedOwners{
				Memory: cache.NewMemory(),
				rtt:    ownerRTT,
			}
			if err := owners.Set(context.Background(), ownerKey(instID), "hub-1", time.Hour); err != nil {
				b.Fatal(err)
			}

			h := NewHub(HubConfig{
				Logger:    quiet,
				Instances: validator,
				Owners:    owners,
				Self:      "hub-1",
				OwnerTTL:  time.Hour,
			})
			s := &session{
				nodeID:        instID,
				certSerial:    "ser_bench_1",
				certExpiresAt: time.Now().Add(time.Hour),
				gen:           "1",
				instance:      true,
				done:          make(chan struct{}),
				cancel:        func() {},
			}
			h.sessions[instID] = s

			validator.validateCalls.Store(0)
			owners.getCalls.Store(0)

			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				if concurrency == 1 {
					if err := h.checkInstanceSession(context.Background(), s, false); err != nil {
						b.Fatal(err)
					}
					continue
				}
				start := make(chan struct{})
				var ready sync.WaitGroup
				var done sync.WaitGroup
				ready.Add(concurrency)
				done.Add(concurrency)
				errCh := make(chan error, concurrency)
				for range concurrency {
					go func() {
						defer done.Done()
						ready.Done()
						<-start
						if err := h.checkInstanceSession(context.Background(), s, false); err != nil {
							errCh <- err
						}
					}()
				}
				ready.Wait()
				close(start)
				done.Wait()
				close(errCh)
				for err := range errCh {
					b.Fatal(err)
				}
			}
			b.StopTimer()

			valCalls := float64(validator.validateCalls.Load()) / float64(b.N)
			ownCalls := float64(owners.getCalls.Load()) / float64(b.N)
			b.ReportMetric(valCalls, "validator_rpcs/op")
			b.ReportMetric(ownCalls, "owner_rpcs/op")
			b.ReportMetric(valCalls+ownCalls, "total_rpcs/op")
		})
	}
}

type benchSerialOwnerStore struct {
	rtt  time.Duration
	rpcs atomic.Int64
}

func (o *benchSerialOwnerStore) Get(context.Context, string) (string, bool, error) {
	return "hub-1", true, nil
}

func (o *benchSerialOwnerStore) Set(context.Context, string, string, time.Duration) error {
	return nil
}

func (o *benchSerialOwnerStore) SetNX(context.Context, string, string, time.Duration) (bool, error) {
	return true, nil
}

func (o *benchSerialOwnerStore) CompareAndDelete(context.Context, string, string) (bool, error) {
	return true, nil
}

func (o *benchSerialOwnerStore) CompareAndExpire(ctx context.Context, _, _ string, _ time.Duration) (bool, error) {
	o.rpcs.Add(1)
	if o.rtt > 0 {
		timer := time.NewTimer(o.rtt)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return false, ctx.Err()
		}
	}
	return true, nil
}

type benchBatchOwnerStore struct {
	benchSerialOwnerStore
}

func (o *benchBatchOwnerStore) CompareAndExpireBatch(ctx context.Context, keys []string, _ string, _ time.Duration) ([]bool, error) {
	o.rpcs.Add(1)
	if o.rtt > 0 {
		timer := time.NewTimer(o.rtt)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		}
	}
	res := make([]bool, len(keys))
	for i := range res {
		res[i] = true
	}
	return res, nil
}

func BenchmarkRunInstanceFastTickOwnerRenewal(b *testing.B) {
	for _, sessions := range []int{4000, 10000} {
		for _, rtt := range []time.Duration{0, 2 * time.Millisecond, 10 * time.Millisecond} {
			for _, batched := range []bool{false, true} {
				mode := "Serial_OwnerStore"
				if batched {
					mode = "Batch_BatchOwnerStore"
				}
				name := fmt.Sprintf("Sessions%d/RTT_%dms/%s", sessions, rtt.Milliseconds(), mode)
				b.Run(name, func(b *testing.B) {
					var (
						owners OwnerStore
						rpcs   *atomic.Int64
					)
					if batched {
						bo := &benchBatchOwnerStore{benchSerialOwnerStore: benchSerialOwnerStore{rtt: rtt}}
						owners = bo
						rpcs = &bo.rpcs
					} else {
						so := &benchSerialOwnerStore{rtt: rtt}
						owners = so
						rpcs = &so.rpcs
					}

					h := NewHub(HubConfig{
						Logger:   quiet,
						Owners:   owners,
						Self:     "hub-1",
						OwnerTTL: 45 * time.Second,
					})
					ctx, cancel := context.WithCancel(context.Background())
					h.watcher.watched = make(map[*session]*watchedInstanceSession, sessions)
					exp := time.Now().Add(time.Hour)
					for i := range sessions {
						id := fmt.Sprintf("ins_bench_%05d", i)
						s := &session{
							nodeID:        id,
							certSerial:    "ser-1",
							certExpiresAt: exp,
							gen:           "1",
							instance:      true,
							done:          make(chan struct{}),
							cancel:        func() {},
						}
						h.sessions[id] = s
						h.watcher.watched[s] = &watchedInstanceSession{
							session:  s,
							ownerKey: ownerKey(id),
							ctxDone:  ctx.Done(),
							active:   true,
						}
					}

					pool := newOwnerCheckPool(h)
					defer func() {
						cancel()
						pool.drainAndWait()
					}()

					rpcs.Store(0)
					locksBefore := h.watcher.mu.lockCount()

					b.ReportAllocs()
					b.ResetTimer()
					for range b.N {
						h.runInstanceFastTick(ctx, pool)
						pool.waitIdle()
					}
					b.StopTimer()

					locksDelta := h.watcher.mu.lockCount() - locksBefore
					b.ReportMetric(float64(rpcs.Load())/float64(b.N), "rpcs/op")
					b.ReportMetric(float64(locksDelta)/float64(b.N), "watcher_locks/op")
				})
			}
		}
	}
}
