// 来源：yetone/magpie internal/gateway/fallback.go 的首字节之前切换（forward 循环中"回复还没有发出任何字节时换下一个
// 候选"）与 concurrency.go 的 laneMate 让位@588ad98b8aa48abc55f40be551b080d777732a10（MIT，见 ../LICENSE.magpie）。

package route

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway"
)

type TryWithTimeoutFunc func(ctx context.Context, c Candidate, firstTokenTimeout time.Duration) (wrote bool, err error)

type DispatchOptions struct {
	Budget            int
	Group             string
	Strategy          string
	FirstTokenTimeout time.Duration
	Patience          time.Duration
	RequestTokens     int64
	Sleep             func(ctx context.Context, d time.Duration) error
}

type Outcome struct {
	Last  Candidate
	Tried int
	Wrote bool
	Err   error
}

const maxPatienceRounds = 12

type retryEntry struct {
	cand    Candidate
	readyAt time.Time
}

func (s *State) DispatchWithOptions(ctx context.Context, cs []Candidate, opt DispatchOptions, try TryWithTimeoutFunc) Outcome {
	if len(cs) == 0 {
		return Outcome{}
	}
	if ctx.Err() != nil {
		return Outcome{Err: modelgateway.NewError(modelgateway.ErrorClientAborted, 0, ctx.Err())}
	}
	budget := opt.Budget
	if budget <= 0 {
		budget = 1
	}
	deadline := time.Time{}
	if opt.Patience > 0 {
		deadline = s.now().Add(opt.Patience)
	}
	sleepFn := opt.Sleep
	if sleepFn == nil {
		sleepFn = func(ctx context.Context, d time.Duration) error {
			timer := time.NewTimer(d)
			defer timer.Stop()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-timer.C:
				return nil
			}
		}
	}
	backoff := 2 * time.Second
	const maxBackoff = 30 * time.Second

	var totalOut Outcome

	runPass := func(cands []Candidate, passBudget int, checkDeadline bool) (pool []retryEntry, done bool) {
		var gave map[string]bool
		var readiness passReadiness
		triedThisPass := 0
		for i := 0; i < len(cands) && triedThisPass < passBudget; i++ {
			if ctx.Err() != nil {
				totalOut.Err = modelgateway.NewError(modelgateway.ErrorClientAborted, 0, ctx.Err())
				return nil, true
			}
			if checkDeadline && !deadline.IsZero() && s.now().After(deadline) {
				return nil, true
			}
			if j := readiness.laneMate(s, cands, i, gave, opt.RequestTokens); j > i {
				if gave == nil {
					gave = map[string]bool{}
				}
				gave[cands[i].Who()] = true
				mate := cands[j]
				copy(cands[i+1:j+1], cands[i:j])
				cands[i] = mate
				readiness.onPromote(i, j)
			}
			c := cands[i]
			acqCtx := ctx
			var acqCancel context.CancelFunc
			if checkDeadline && !deadline.IsZero() {
				rem := deadline.Sub(s.now())
				if rem <= 0 {
					return nil, true
				}
				acqCtx, acqCancel = context.WithTimeout(ctx, rem)
			}
			release, selfLanesDelta, err := s.acquireWithDelta(acqCtx, c)
			if acqCancel != nil {
				acqCancel()
			}
			if err != nil {
				if ctx.Err() != nil {
					totalOut.Err = modelgateway.NewError(modelgateway.ErrorClientAborted, 0, ctx.Err())
					return nil, true
				}
				if checkDeadline && !deadline.IsZero() && (errors.Is(err, context.DeadlineExceeded) || s.now().After(deadline)) {
					return nil, true
				}
				readiness.absorbSelfLanesDelta(s, selfLanesDelta)
				bErr := busy(err)
				if totalOut.Err == nil || modelgateway.Classify(totalOut.Err) == modelgateway.ErrorRateLimited {
					totalOut.Err = bErr
				}
				if opt.Patience > 0 {
					var readyAt time.Time
					var be *modelgateway.Error
					if errors.As(bErr, &be) && be.RetryAfter > 0 {
						readyAt = s.now().Add(be.RetryAfter)
					}
					pool = append(pool, retryEntry{cand: c, readyAt: readyAt})
				}
				continue
			}
			if checkDeadline && !deadline.IsZero() && s.now().After(deadline) {
				release()
				return nil, true
			}
			readiness.invalidate()
			triedThisPass++
			totalOut.Tried++
			totalOut.Last = c

			ftTimeout := time.Duration(0)
			if opt.FirstTokenTimeout > 0 && i < len(cands)-1 && triedThisPass < passBudget {
				ftTimeout = opt.FirstTokenTimeout
			}
			wrote, err := try(ctx, c, ftTimeout)
			release()
			totalOut.Wrote, totalOut.Err = wrote, err
			if err == nil {
				s.Served(c)
				return nil, true
			}
			class := modelgateway.Classify(err)
			if wrote || !class.Retryable() {
				return nil, true
			}
			var e *modelgateway.Error
			var retry time.Duration
			status := 0
			modelScoped := false
			quotaExhausted := false
			noRest := false
			noRetry := false
			restricted := false
			slowStart := false
			if errors.As(err, &e) {
				retry, status, modelScoped, quotaExhausted = e.RetryAfter, e.StatusCode, e.ModelScoped, e.QuotaExhausted
				noRest, noRetry, restricted, slowStart = e.NoRest, e.NoRetry, e.Restricted, e.SlowStart
			}
			switch {
			case slowStart:
				s.recordSlowStart(c)
			case noRest:
			default:
				s.failedWithRestricted(c, class, status, retry, modelScoped, restricted)
				if quotaExhausted && (opt.Strategy == StrategyDrain || opt.Strategy == StrategyPaceDrain) {
					s.MarkQuotaExhausted(opt.Group, c, cands)
				}
				if opt.Patience > 0 && !noRetry && isTransientBusy(class, status, quotaExhausted) {
					var readyAt time.Time
					if retry > 0 {
						readyAt = s.now().Add(retry)
					}
					pool = append(pool, retryEntry{cand: c, readyAt: readyAt})
				}
			}
		}
		return pool, false
	}

	retryPool, finished := runPass(slices.Clone(cs), budget, false)
	if finished || totalOut.Wrote || opt.Patience <= 0 || len(retryPool) == 0 {
		return totalOut
	}

	for round := 0; round < maxPatienceRounds && len(retryPool) > 0; round++ {
		now := s.now()
		remaining := deadline.Sub(now)
		if remaining <= 0 {
			return totalOut
		}
		earliest := time.Time{}
		allHaveWait := true
		for _, entry := range retryPool {
			if entry.readyAt.IsZero() || !entry.readyAt.After(now) {
				allHaveWait = false
				break
			}
			if earliest.IsZero() || entry.readyAt.Before(earliest) {
				earliest = entry.readyAt
			}
		}
		wait := backoff
		if allHaveWait {
			needed := earliest.Sub(now)
			if needed > remaining {
				return totalOut
			}
			if needed > wait {
				wait = needed
			}
		}
		if wait > remaining {
			wait = remaining
		}
		if wait <= 0 {
			return totalOut
		}
		if err := sleepFn(ctx, wait); err != nil {
			totalOut.Err = modelgateway.NewError(modelgateway.ErrorClientAborted, 0, ctx.Err())
			return totalOut
		}

		afterSleep := s.now()
		if !deadline.IsZero() && afterSleep.After(deadline) {
			return totalOut
		}
		var ready []Candidate
		var deferred []retryEntry
		for _, entry := range retryPool {
			if !entry.readyAt.IsZero() && entry.readyAt.After(afterSleep) {
				deferred = append(deferred, entry)
			} else {
				ready = append(ready, entry.cand)
			}
		}
		if len(ready) == 0 {
			retryPool = deferred
			backoff = min(backoff*2, maxBackoff)
			continue
		}
		ready = s.restLast(ready)
		if fits, tooSmall := RoomySplit(ready, opt.RequestTokens); len(tooSmall) > 0 {
			ready = append(fits, tooSmall...)
		}
		nextPool, done := runPass(ready, len(ready), true)
		if done || totalOut.Wrote {
			return totalOut
		}
		retryPool = append(deferred, nextPool...)
		backoff = min(backoff*2, maxBackoff)
	}
	return totalOut
}

func isTransientBusy(class modelgateway.ErrorClass, status int, quotaExhausted bool) bool {
	if quotaExhausted {
		return false
	}
	if class == modelgateway.ErrorRateLimited {
		return true
	}
	return status == 429 || status == 529 || status == 503
}

func busy(err error) error {
	e := modelgateway.NewError(modelgateway.ErrorRateLimited, 0, err)
	var r *RPMError
	if errors.As(err, &r) {
		e.RetryAfter = r.After
	}
	return e
}
