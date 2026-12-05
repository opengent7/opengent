// 来源：yetone/magpie internal/gateway/fallback.go 的首字节之前切换（forward 循环中"回复还没有发出任何字节时换下一个
// 候选"）与 concurrency.go 的 laneMate 让位@588ad98b8aa48abc55f40be551b080d777732a10（MIT，见 ../LICENSE.magpie）。
// OpenGent 改动：重写为独立的 Dispatch：尝试次数由 Host 给出上限（plan §4.4 统一尝试预算）；是否切换看插件的固定错误类别
// （modelgateway.ErrorClass.Retryable）、ModelScoped 与是否已经写出字节，不保存/不回显上游错误文本；去掉 fallback 模型、
// 区域与形状回退。

package route

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway"
)

// TryFunc 尝试一个候选：wrote 表示已经向客户端写出了字节（此后不能再切换）；err 为插件错误（modelgateway.Error）。
type TryFunc func(ctx context.Context, c Candidate) (wrote bool, err error)

// TryWithTimeoutFunc 允许调度器按候选位置（非末尾候选启用首内容超时，末尾候选始终等待）下发本次尝试的首内容超时（D-124）。
type TryWithTimeoutFunc func(ctx context.Context, c Candidate, firstTokenTimeout time.Duration) (wrote bool, err error)

// DispatchOptions 配置一次调度的预算、策略、首内容超时与全员繁忙重试耐心（D-124）。
type DispatchOptions struct {
	Budget            int
	Group             string
	Strategy          string
	FirstTokenTimeout time.Duration
	Patience          time.Duration
	// RequestTokens 是本次请求估算 Token 数，用于在并发让位（laneMate）时保持上下文窗口分区（D-124）。
	RequestTokens int64
	// Sleep 允许测试注入与假时钟同步的等待函数；为 nil 时使用真实 time.NewTimer。
	Sleep func(ctx context.Context, d time.Duration) error
}

// Outcome 是一次调度的结果。
type Outcome struct {
	// Last 是最后一个真正发出请求的候选；Tried 为 0 时无意义。
	Last Candidate
	// Tried 是发往上游的尝试次数（排队被拒的候选不计）。
	Tried int
	// Wrote 表示最后一次尝试已经向客户端写出了字节。
	Wrote bool
	// Err 是最后的错误；成功时为 nil。所有候选都因排队被拒时为限流类错误（带 Retry-After）。
	Err error
}

// Dispatch 按 cs 的顺序（Order 的结果）尝试候选，最多 budget 次（≤ 0 时为 1）。
func (s *State) Dispatch(ctx context.Context, cs []Candidate, budget int, try TryFunc) Outcome {
	return s.DispatchWithOptions(ctx, cs, DispatchOptions{Budget: budget}, func(ctx context.Context, c Candidate, _ time.Duration) (bool, error) {
		return try(ctx, c)
	})
}

// maxPatienceRounds bounds how many patience retry rounds may run inside the patience window
// (matches Magpie's 12-round cap so multi-member groups aren't cut off by the first-pass budget).
const maxPatienceRounds = 12

type retryEntry struct {
	cand    Candidate
	readyAt time.Time
}

// DispatchWithOptions 扩展 Dispatch 以支持首内容超时（非末尾候选生效、连续两次慢启动按模型冷却）、
// drain 额度耗尽推进以及全员临时繁忙时的首字节前静默退避重试（Patience，D-124）。
// 首轮严格遵守尝试预算 budget；开启 Patience 且所有尝试候选仅因临时限流/并发满载/过载失败时，
// 在 patience 窗口内按各候选各自的 Retry-After 等待并最多重试 maxPatienceRounds 轮，绝不重试认证失败、
// 额度耗尽、慢启动或网络不可达候选。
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
	// Magpie patience.go cadence: 2s, 4s, 8s, 16s, 30s... covers the full 240s max window in 11 rounds.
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

			// 非末尾候选且本轮仍有剩余尝试预算时启用首内容超时；最后一个候选始终等待（与 Magpie 对齐）。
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
				if quotaExhausted && opt.Strategy == StrategyDrain {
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

	// First pass: strictly bounded by request budget.
	retryPool, finished := runPass(slices.Clone(cs), budget, false)
	if finished || totalOut.Wrote || opt.Patience <= 0 || len(retryPool) == 0 {
		return totalOut
	}

	// Patience loop (Magpie parity): bounded by deadline + maxPatienceRounds, honoring each candidate's own Retry-After.
	for round := 0; round < maxPatienceRounds && len(retryPool) > 0; round++ {
		now := s.now()
		remaining := deadline.Sub(now)
		if remaining <= 0 {
			return totalOut
		}
		// Compute earliest known Retry-After across all waiting candidates; if even the earliest exceeds remaining, stop.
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

		// Do not start a new retry attempt if the wakeup ran past the patience deadline.
		afterSleep := s.now()
		if !deadline.IsZero() && afterSleep.After(deadline) {
			return totalOut
		}
		// Only retry candidates whose own Retry-After has elapsed; keep still-cooling candidates deferred.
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

// isTransientBusy 判定是否属于值得在 patience 窗口内等待重试的临时限流或上游过载（严格排除认证失败、
// 永久额度耗尽、慢启动与普通网络不可达，D-124）。
func isTransientBusy(class modelgateway.ErrorClass, status int, quotaExhausted bool) bool {
	if quotaExhausted {
		return false
	}
	if class == modelgateway.ErrorRateLimited {
		return true
	}
	return status == 429 || status == 529 || status == 503
}

// busy is the error of a candidate turned away by its account's queue or minute: rate limited, with when it
// could go where that is known.
func busy(err error) error {
	e := modelgateway.NewError(modelgateway.ErrorRateLimited, 0, err)
	var r *RPMError
	if errors.As(err, &r) {
		e.RetryAfter = r.After
	}
	return e
}
