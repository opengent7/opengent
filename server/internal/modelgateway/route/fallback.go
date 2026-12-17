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

type TryFunc func(ctx context.Context, c Candidate) (wrote bool, err error)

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
	Last Candidate
	// 发往上游的尝试次数（排队被拒不计入）。
	Tried int
	Wrote bool
	Err   error
}

func (s *State) Dispatch(ctx context.Context, cs []Candidate, budget int, try TryFunc) Outcome {
	return s.DispatchWithOptions(ctx, cs, DispatchOptions{Budget: budget}, func(ctx context.Context, c Candidate, _ time.Duration) (bool, error) {
		return try(ctx, c)
	})
}

const maxPatienceRounds = 12

type retryEntry struct {
	cand    Candidate
	readyAt time.Time
}

// 首轮遵守 budget；仅当全部失败均为临时限流/满载/过载时在 patience 窗口内按 Retry-After 重试（绝不重试认证失败/额度耗尽/慢启动/不可达）。
func (s *State) DispatchWithOptions(ctx context.Context, cs []Candidate, opt DispatchOptions, try TryWithTimeoutFunc) Outcome {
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
		gave := map[string]bool{}
		triedThisPass := 0
		for i := 0; i < len(cands) && triedThisPass < passBudget; i++ {
			if checkDeadline && !deadline.IsZero() && s.now().After(deadline) {
				return nil, true
			}
			if j := s.laneMate(cands, i, gave, opt.RequestTokens); j > i {
				gave[cands[i].Who()] = true
				mate := cands[j]
				copy(cands[i+1:j+1], cands[i:j])
				cands[i] = mate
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
			release, err := s.acquire(acqCtx, c)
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
				bErr := busy(err)
				if totalOut.Err == nil || modelgateway.Classify(totalOut.Err) == modelgateway.ErrorRateLimited {
					totalOut.Err = bErr
				}
				var readyAt time.Time
				var be *modelgateway.Error
				if errors.As(bErr, &be) && be.RetryAfter > 0 {
					readyAt = s.now().Add(be.RetryAfter)
				}
				pool = append(pool, retryEntry{cand: c, readyAt: readyAt})
				continue
			}
			if checkDeadline && !deadline.IsZero() && s.now().After(deadline) {
				release()
				return nil, true
			}
			triedThisPass++
			totalOut.Tried++
			totalOut.Last = c

			// 仅非末尾候选启用首内容超时，末尾候选始终等待。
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
			slowStart := false
			if errors.As(err, &e) {
				retry, status, modelScoped, quotaExhausted, slowStart = e.RetryAfter, e.StatusCode, e.ModelScoped, e.QuotaExhausted, e.SlowStart
			}
			switch {
			case slowStart:
				s.recordSlowStart(c)
			default:
				s.failedWithScope(c, class, status, retry, modelScoped)
				if quotaExhausted && (opt.Strategy == StrategyDrain || opt.Strategy == StrategyPaceDrain) {
					s.MarkQuotaExhausted(opt.Group, c, cands)
				}
				if isTransientBusy(class, status, quotaExhausted) {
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
