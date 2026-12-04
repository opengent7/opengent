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

// Dispatch 按 cs 的顺序（Order 的结果）尝试候选，最多 budget 次（≤ 0 时为 1）：成功时结束冷却并返回；失败而还没有写出
// 任何字节、错误类别可切换（凭据被拒、限流、上游 5xx、不可达）时让该账户冷却（有协议范围的候选的 403 只冷却该协议，
// 见 Candidate.ProtocolScope）并换下一个；已经写出字节、请求不合法、
// 客户端中止或流中断时立即返回，不再切换（不重放）。同时请求数已满或每分钟请求数已满的账户先让位给后面马上可发的候选；
// 排队被拒只换下一个，不冷却、不计入尝试次数。
func (s *State) Dispatch(ctx context.Context, cs []Candidate, budget int, try TryFunc) Outcome {
	if budget <= 0 {
		budget = 1
	}
	cands := slices.Clone(cs)
	gave := map[string]bool{}
	var out Outcome
	for i := 0; i < len(cands) && out.Tried < budget; i++ {
		if j := s.laneMate(cands, i, gave); j > i {
			gave[cands[i].Who()] = true
			mate := cands[j]
			copy(cands[i+1:j+1], cands[i:j])
			cands[i] = mate
		}
		c := cands[i]
		release, err := s.acquire(ctx, c)
		if err != nil {
			if ctx.Err() != nil {
				out.Err = modelgateway.NewError(modelgateway.ErrorClientAborted, 0, ctx.Err())
				return out
			}
			if out.Err == nil || modelgateway.Classify(out.Err) == modelgateway.ErrorRateLimited {
				out.Err = busy(err)
			}
			continue
		}
		out.Tried++
		out.Last = c
		wrote, err := try(ctx, c)
		release()
		out.Wrote, out.Err = wrote, err
		if err == nil {
			s.Served(c)
			return out
		}
		class := modelgateway.Classify(err)
		if wrote || !class.Retryable() {
			return out
		}
		var e *modelgateway.Error
		var retry time.Duration
		status := 0
		modelScoped := false
		if errors.As(err, &e) {
			retry, status, modelScoped = e.RetryAfter, e.StatusCode, e.ModelScoped
		}
		s.failedWithScope(c, class, status, retry, modelScoped)
	}
	return out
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
