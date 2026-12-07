package domain

import (
	"math/big"
	"slices"
	"strings"
	"time"
)

// 只读比对账本与后端记录，严禁篡改账本或回写后端。

const (
	MaxReconcileDays       = 7
	ReconcileRetentionDays = 30
	// 后端在请求结束时落库，末尾多读此宽限以匹配跨边界开始的尝试。
	ReconcileGrace = 10 * time.Minute
	// 读时刻前此窗口内的尝试可能尚未落库，不判为后端缺失。
	ReconcileSettleDelay    = 2 * time.Minute
	MaxReconcileLedger      = 5000
	MaxReconcileDifferences = 200
)

const (
	ReconcileMissingOnBackend  = "missing_on_backend"
	ReconcileMissingInOpenGent = "missing_in_opengent"
	ReconcileTokenMismatch     = "token_mismatch"
	ReconcileCostMismatch      = "cost_mismatch"
)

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

type ReconcileLedgerAttempt struct {
	AttemptID, RequestID                                         string
	TraceID                                                      string
	Status                                                       string
	StartedAt                                                    time.Time
	Model                                                        string
	InputTokens, OutputTokens, CacheReadTokens, CacheWriteTokens *int64
	CostUSD                                                      string
}

type ReconcileBackendRecord struct {
	RequestID                                                         string
	CreatedAt                                                         time.Time
	Model                                                             string
	PromptTokens, CompletionTokens, CacheReadTokens, CacheWriteTokens int64
	StandardCost, ActualCost                                          string
}

type ReconcileInput struct {
	Since, Until     time.Time
	Now              time.Time
	Ledger           []ReconcileLedgerAttempt
	LedgerTruncated  bool
	Backend          []ReconcileBackendRecord
	BackendTruncated bool
	// 租户账本另有记录的请求 ID（跨范围或同租户其他连接），计入 NotCompared 而非 OpenGent 缺失。
	KnownTraceIDs  map[string]bool
	CostComparable bool
}

type ReconcileCounts struct {
	LedgerAttempts, BackendRecords                                            int
	Matched, TokenMismatch, CostMismatch, MissingOnBackend, MissingInOpenGent int
	Untraced                                                                  int
	NotBilled                                                                 int
	NotCompared                                                               int
}

type ReconcileFigures struct {
	InputTokens, OutputTokens, CacheReadTokens, CacheWriteTokens *int64
	Cost, ActualCost                                             string
}

// 仅含不透明请求/尝试 ID，严禁暴露成员、项目或实例归属。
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

type ReconcileReport struct {
	ComparedSince, ComparedUntil time.Time
	CostCompared                 bool
	Counts                       ReconcileCounts
	Differences                  []ReconcileDifference
	DifferencesTruncated         bool
}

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
			// Duplicate backend request ID: treat the second attempt as missing.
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
			continue // grace window is match-only; unmatched rows belong to next range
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

// Input matches exact or +cache (New API bundles cache into Anthropic prompt); cache is checked only when backend reports it separately (Sub2API).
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
