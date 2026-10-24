package domain

import (
	"math/big"
	"slices"
	"strings"
	"time"
)

// 对账报告（plan-model-gateway-plugins.md §6.1.1、§9 阶段 2 第 6 项 PR E.6）：把 OpenGent 账本中一个外部连接的尝试记录（llm_attempts，
// 按后端请求 ID backend_trace_id）与后端上报的逐条请求记录（New API 消费日志、Sub2API 管理员用量）逐条比对，给出差异报告。报告只读：
// 从不更正账本、不写入后端；后端的数字只用于比较与显示（source = backend_reported）。

// 对账报告的范围与上限。
const (
	// MaxReconcileDays 是一次对账覆盖的最多天数（UTC 日期，含两端）。
	MaxReconcileDays = 7
	// ReconcileRetentionDays 是可对账的最早日期距今天的天数：尝试记录只保留 30 天（spec-usage-metering.md）。
	ReconcileRetentionDays = 30
	// ReconcileGrace 是读取后端记录时在范围末尾多读的时间：后端在请求结束时写记录，范围最后几秒开始的尝试可能在范围之后才被记录。
	ReconcileGrace = 10 * time.Minute
	// ReconcileSettleDelay 是读取时刻之前的一段时间：在此之内开始的尝试可能还没有结束或还没有写入后端，不判为"后端缺失"。
	ReconcileSettleDelay = 2 * time.Minute
	// MaxReconcileLedger 是一次对账最多读取的账本尝试数（按时间倒序；更多时只比较读到的时间段）。
	MaxReconcileLedger = 5000
	// MaxReconcileDifferences 是报告最多列出的差异条数（最近的在前；计数总是完整的）。
	MaxReconcileDifferences = 200
)

// 差异的种类。
const (
	// ReconcileMissingOnBackend：OpenGent 记录了成功的尝试与后端请求 ID，后端没有这条请求的记录。
	ReconcileMissingOnBackend = "missing_on_backend"
	// ReconcileMissingInOpenGent：后端有这条请求的记录，OpenGent 账本中没有带这个请求 ID 的尝试。
	ReconcileMissingInOpenGent = "missing_in_opengent"
	// ReconcileTokenMismatch：两边都有，Token 数不一致。
	ReconcileTokenMismatch = "token_mismatch"
	// ReconcileCostMismatch：两边都有、Token 一致，OpenGent 按目录价格估算的费用与后端的标准费用不一致（只在单位可比时比较）。
	ReconcileCostMismatch = "cost_mismatch"
)

// ReconcileDayRange 校验并补全对账的日期范围（UTC 日期，含两端）：没有给出时为今天；结束不能早于开始、不能晚于今天；最多
// MaxReconcileDays 天；开始不能早于今天之前 ReconcileRetentionDays-1 天。返回的错误是带字段的 *GatewayFieldError。
func ReconcileDayRange(from, to *time.Time, now time.Time) (time.Time, time.Time, error) {
	day := func(t time.Time) time.Time { return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC) }
	today := day(now.UTC())
	end := today
	if to != nil {
		end = day(*to)
	}
	start := end
	if from != nil {
		start = day(*from)
	}
	oldest := today.AddDate(0, 0, -(ReconcileRetentionDays - 1))
	switch {
	case end.After(today):
		return time.Time{}, time.Time{}, gatewayErr("to", "must not be after today")
	case start.After(end):
		return time.Time{}, time.Time{}, gatewayErr("from", "must not be after to")
	case start.Before(oldest):
		return time.Time{}, time.Time{}, gatewayErr("from", "must be within the last 30 days (the attempt records are kept 30 days)")
	case end.Sub(start) > (MaxReconcileDays-1)*24*time.Hour:
		return time.Time{}, time.Time{}, gatewayErr("to", "the range must be at most 7 days")
	}
	return start, end, nil
}

// ReconcileLedgerAttempt 是账本中一个外部连接的一次尝试（llm_attempts），以及该尝试是请求最后一次尝试时请求的用量与估算费用
// （llm_usage_events.attempt_id 指向它）；Token 为 nil 表示未知（失败切换中的尝试、用量未报告）。
type ReconcileLedgerAttempt struct {
	AttemptID, RequestID string
	// TraceID 是后端请求 ID（backend_trace_id）；后端没有回复或没有报告时为空。
	TraceID                                                      string
	Status                                                       string
	StartedAt                                                    time.Time
	Model                                                        string
	InputTokens, OutputTokens, CacheReadTokens, CacheWriteTokens *int64
	// CostUSD 是按目录价格估算的费用（美元，十进制）；没有估算时为空。
	CostUSD string
}

// ReconcileBackendRecord 是后端上报的一条请求记录（只有白名单字段）。
type ReconcileBackendRecord struct {
	RequestID                                                         string
	CreatedAt                                                         time.Time
	Model                                                             string
	PromptTokens, CompletionTokens, CacheReadTokens, CacheWriteTokens int64
	// StandardCost 是后端的标准费用（Sub2API total_cost，美元）；ActualCost 是倍率后的实际扣除（Sub2API actual_cost 或 New API 的
	// 额度点数）。没有时为空。
	StandardCost, ActualCost string
}

// ReconcileInput 是一次对账的输入。
type ReconcileInput struct {
	// Since / Until 是账本的范围 [Since, Until)（UTC 日期边界）；后端记录另读到 Until + ReconcileGrace。
	Since, Until time.Time
	Now          time.Time
	Ledger       []ReconcileLedgerAttempt
	// LedgerTruncated 表示范围内的尝试多于 MaxReconcileLedger（Ledger 是最近的部分）。
	LedgerTruncated bool
	Backend         []ReconcileBackendRecord
	// BackendTruncated 表示后端记录多于读取上限（Backend 是最近的部分）。
	BackendTruncated bool
	// KnownTraceIDs 是后端记录中在租户账本里另有尝试的请求 ID（范围之外开始、或属于本租户的其他连接）：它们不是"OpenGent 缺失"。
	KnownTraceIDs map[string]bool
	// CostComparable 表示后端的金额单位与 OpenGent 的估算可比（Sub2API 的美元）；New API 的额度点数不可比。
	CostComparable bool
}

// ReconcileCounts 是报告的计数（总是完整的，不受差异列表上限影响）。
type ReconcileCounts struct {
	// LedgerAttempts 是范围内读到的尝试数；BackendRecords 是范围内读到的后端记录数。
	LedgerAttempts, BackendRecords                                            int
	Matched, TokenMismatch, CostMismatch, MissingOnBackend, MissingInOpenGent int
	// Untraced 是没有后端请求 ID 的尝试（后端没有回复，或尝试在拿到回复前结束），无法逐条比对。
	Untraced int
	// NotBilled 是后端没有记录、但 OpenGent 记录为失败 / 中止 / 未知的尝试：后端只记录计费的请求，属于预期。
	NotBilled int
	// NotCompared 是因读取上限截断或刚刚发生而没有参与比较的尝试与后端记录，以及在范围之外开始的尝试对应的后端记录。
	NotCompared int
}

// ReconcileFigures 是一边的数字。
type ReconcileFigures struct {
	InputTokens, OutputTokens, CacheReadTokens, CacheWriteTokens *int64
	// Cost 是 OpenGent 的估算费用（美元）或后端的标准费用；ActualCost 是后端的实际扣除（后端的单位）。
	Cost, ActualCost string
}

// ReconcileDifference 是一条差异。OpenGent 一侧只有不透明的请求 / 尝试 ID，没有成员、项目与实例。
type ReconcileDifference struct {
	Kind             string
	BackendRequestID string
	AttemptID        string
	RequestID        string
	At               time.Time
	Model            string
	Ledger           *ReconcileFigures
	Backend          *ReconcileFigures
}

// ReconcileReport 是对账结果。ComparedSince 之前（读取被截断时）与 ComparedUntil 之后（刚刚开始的尝试）的记录不参与比较。
type ReconcileReport struct {
	ComparedSince, ComparedUntil time.Time
	CostCompared                 bool
	Counts                       ReconcileCounts
	Differences                  []ReconcileDifference
	DifferencesTruncated         bool
}

// Reconcile 逐条比对账本与后端记录（纯函数，不读写任何存储）：
//   - 尝试有后端请求 ID 且后端有记录：比较 Token（输入允许后端把缓存 Token 计入输入；后端单独报告缓存时缓存也比较），单位可比时再比较费用
//     （相差超过 1% 且超过 0.000001 美元为不一致），否则为一致；尝试没有用量时只确认存在。
//   - 尝试有后端请求 ID、后端没有记录：成功的尝试为 missing_on_backend；失败 / 中止 / 未知的为 not_billed；比较窗口之外的不比较。
//   - 尝试没有后端请求 ID：untraced。
//   - 后端记录没有对应的尝试：在租户账本里另有尝试（KnownTraceIDs）或在比较窗口之外的不比较，否则为 missing_in_opengent；范围末尾的宽限
//     时间内的记录只用于匹配，不计数。
func Reconcile(in ReconcileInput) ReconcileReport {
	rep := ReconcileReport{ComparedSince: in.Since, ComparedUntil: in.Until, CostCompared: in.CostComparable}
	if settled := in.Now.Add(-ReconcileSettleDelay); settled.Before(rep.ComparedUntil) {
		rep.ComparedUntil = settled
	}
	oldest := func(ts []time.Time) time.Time {
		return slices.MinFunc(ts, func(a, b time.Time) int { return a.Compare(b) })
	}
	if in.BackendTruncated && len(in.Backend) > 0 {
		ts := make([]time.Time, len(in.Backend))
		for i, b := range in.Backend {
			ts[i] = b.CreatedAt
		}
		if o := oldest(ts); o.After(rep.ComparedSince) {
			rep.ComparedSince = o
		}
	}
	if in.LedgerTruncated && len(in.Ledger) > 0 {
		ts := make([]time.Time, len(in.Ledger))
		for i, a := range in.Ledger {
			ts[i] = a.StartedAt
		}
		if o := oldest(ts); o.After(rep.ComparedSince) {
			rep.ComparedSince = o
		}
	}
	compared := func(t time.Time) bool { return !t.Before(rep.ComparedSince) && t.Before(rep.ComparedUntil) }

	backend := make(map[string]int, len(in.Backend))
	for i, b := range in.Backend {
		if _, dup := backend[b.RequestID]; !dup {
			backend[b.RequestID] = i
		}
	}
	consumed := make(map[string]bool, len(in.Ledger))
	var diffs []ReconcileDifference
	rep.Counts.LedgerAttempts = len(in.Ledger)
	for _, a := range in.Ledger {
		if a.TraceID == "" {
			rep.Counts.Untraced++
			continue
		}
		i, found := backend[a.TraceID]
		if !found {
			switch {
			case !compared(a.StartedAt):
				rep.Counts.NotCompared++
			case a.Status != LLMStatusSucceeded:
				rep.Counts.NotBilled++
			default:
				rep.Counts.MissingOnBackend++
				diffs = append(diffs, ReconcileDifference{
					Kind: ReconcileMissingOnBackend, BackendRequestID: a.TraceID, AttemptID: a.AttemptID, RequestID: a.RequestID,
					At: a.StartedAt, Model: a.Model, Ledger: ledgerFigures(a),
				})
			}
			continue
		}
		if consumed[a.TraceID] {
			// two attempts reporting the same backend request ID: the second one is compared as if missing
			rep.Counts.NotCompared++
			continue
		}
		consumed[a.TraceID] = true
		b := in.Backend[i]
		kind := ""
		switch {
		case !tokensMatch(a, b):
			kind = ReconcileTokenMismatch
		case in.CostComparable && !costMatches(a.CostUSD, b.StandardCost):
			kind = ReconcileCostMismatch
		}
		if kind == "" {
			rep.Counts.Matched++
			continue
		}
		if kind == ReconcileTokenMismatch {
			rep.Counts.TokenMismatch++
		} else {
			rep.Counts.CostMismatch++
		}
		diffs = append(diffs, ReconcileDifference{
			Kind: kind, BackendRequestID: a.TraceID, AttemptID: a.AttemptID, RequestID: a.RequestID, At: a.StartedAt,
			Model: a.Model, Ledger: ledgerFigures(a), Backend: backendFigures(b),
		})
	}
	for _, b := range in.Backend {
		if b.CreatedAt.Before(in.Since) || !b.CreatedAt.Before(in.Until) {
			continue // the grace after the range: only for matching
		}
		rep.Counts.BackendRecords++
		if consumed[b.RequestID] {
			continue
		}
		consumed[b.RequestID] = true
		if in.KnownTraceIDs[b.RequestID] || b.CreatedAt.Before(rep.ComparedSince) {
			rep.Counts.NotCompared++
			continue
		}
		rep.Counts.MissingInOpenGent++
		diffs = append(diffs, ReconcileDifference{
			Kind: ReconcileMissingInOpenGent, BackendRequestID: b.RequestID, At: b.CreatedAt, Model: b.Model, Backend: backendFigures(b),
		})
	}
	slices.SortStableFunc(diffs, func(x, y ReconcileDifference) int {
		if c := y.At.Compare(x.At); c != 0 {
			return c
		}
		return strings.Compare(x.BackendRequestID, y.BackendRequestID)
	})
	if len(diffs) > MaxReconcileDifferences {
		diffs, rep.DifferencesTruncated = diffs[:MaxReconcileDifferences], true
	}
	rep.Differences = diffs
	if rep.Differences == nil {
		rep.Differences = []ReconcileDifference{}
	}
	return rep
}

func ledgerFigures(a ReconcileLedgerAttempt) *ReconcileFigures {
	return &ReconcileFigures{
		InputTokens: a.InputTokens, OutputTokens: a.OutputTokens, CacheReadTokens: a.CacheReadTokens, CacheWriteTokens: a.CacheWriteTokens,
		Cost: a.CostUSD,
	}
}

func backendFigures(b ReconcileBackendRecord) *ReconcileFigures {
	p := func(v int64) *int64 { return &v }
	f := &ReconcileFigures{InputTokens: p(b.PromptTokens), OutputTokens: p(b.CompletionTokens), Cost: b.StandardCost, ActualCost: b.ActualCost}
	if b.CacheReadTokens > 0 || b.CacheWriteTokens > 0 {
		f.CacheReadTokens, f.CacheWriteTokens = p(b.CacheReadTokens), p(b.CacheWriteTokens)
	}
	return f
}

// tokensMatch compares the known ledger figures with the backend's: output exactly; input either exactly or with
// the cache tokens included (New API reports Anthropic prompts with the cached part); the cache tokens exactly when
// the backend reports them separately (Sub2API). Unknown ledger figures are not compared.
func tokensMatch(a ReconcileLedgerAttempt, b ReconcileBackendRecord) bool {
	val := func(p *int64) int64 {
		if p == nil {
			return 0
		}
		return *p
	}
	if a.OutputTokens != nil && *a.OutputTokens != b.CompletionTokens {
		return false
	}
	if a.InputTokens != nil {
		in := *a.InputTokens
		if b.PromptTokens != in && b.PromptTokens != in+val(a.CacheReadTokens)+val(a.CacheWriteTokens) {
			return false
		}
	}
	if b.CacheReadTokens > 0 || b.CacheWriteTokens > 0 {
		if (a.CacheReadTokens != nil && *a.CacheReadTokens != b.CacheReadTokens) || (a.CacheWriteTokens != nil && *a.CacheWriteTokens != b.CacheWriteTokens) {
			return false
		}
	}
	return true
}

// costMatches compares OpenGent's estimate with the backend's standard cost (both USD): unknown on either side
// is not compared; otherwise they differ when the gap exceeds both 1 % of the larger amount and 0.000001.
func costMatches(ledger, backend string) bool {
	a, okA := new(big.Rat).SetString(ledger)
	b, okB := new(big.Rat).SetString(backend)
	if ledger == "" || backend == "" || !okA || !okB {
		return true
	}
	diff := new(big.Rat).Sub(a, b)
	diff.Abs(diff)
	larger := new(big.Rat).Abs(a)
	if bb := new(big.Rat).Abs(b); bb.Cmp(larger) > 0 {
		larger = bb
	}
	rel := new(big.Rat).Mul(larger, big.NewRat(1, 100))
	return diff.Cmp(rel) <= 0 || diff.Cmp(big.NewRat(1, 1_000_000)) <= 0
}
