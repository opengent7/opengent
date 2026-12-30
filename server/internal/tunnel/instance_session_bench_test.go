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
