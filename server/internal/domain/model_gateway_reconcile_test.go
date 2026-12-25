package domain

import (
	"fmt"
	"testing"
	"time"
)

func TestReconcileDayRange(t *testing.T) {
	now := time.Date(2026, 10, 25, 8, 0, 0, 0, time.UTC)
	d := func(s string) *time.Time {
		v, _ := time.Parse(time.DateOnly, s)
		return &v
	}
	cases := []struct {
		name       string
		from, to   *time.Time
		start, end string
		field      string
	}{
		{name: "default today", start: "2026-10-25", end: "2026-10-25"},
		{name: "to only", to: d("2026-10-20"), start: "2026-10-20", end: "2026-10-20"},
		{name: "seven days", from: d("2026-10-19"), to: d("2026-10-25"), start: "2026-10-19", end: "2026-10-25"},
		{name: "eight days", from: d("2026-10-18"), to: d("2026-10-25"), field: "to"},
		{name: "future", to: d("2026-10-26"), field: "to"},
		{name: "reversed", from: d("2026-10-24"), to: d("2026-10-23"), field: "from"},
		{name: "oldest kept", from: d("2026-09-26"), to: d("2026-09-27"), start: "2026-09-26", end: "2026-09-27"},
		{name: "beyond retention", from: d("2026-09-25"), to: d("2026-09-26"), field: "from"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s, e, err := ReconcileDayRange(c.from, c.to, now)
			if c.field != "" {
				fe, ok := err.(*GatewayFieldError)
				if !ok || fe.Field != c.field {
					t.Fatalf("err %v, want field %s", err, c.field)
				}
				return
			}
			if err != nil || s.Format(time.DateOnly) != c.start || e.Format(time.DateOnly) != c.end {
				t.Fatalf("%s %s %v", s, e, err)
			}
		})
	}
}

func TestReconcile(t *testing.T) {
	since := time.Date(2026, 10, 24, 0, 0, 0, 0, time.UTC)
	until := since.Add(24 * time.Hour)
	now := until.Add(time.Hour)
	at := func(m int) time.Time { return since.Add(time.Duration(m) * time.Minute) }
	ok := func(id, trace string, m int, in, out int64) ReconcileLedgerAttempt {
		return ReconcileLedgerAttempt{
			AttemptID: "lat_" + id, RequestID: "req_" + id, TraceID: trace, Status: LLMStatusSucceeded, StartedAt: at(m), Model: "m",
			InputTokens: i64(in), OutputTokens: i64(out),
		}
	}
	rec := func(id string, m int, prompt, completion int64) ReconcileBackendRecord {
		return ReconcileBackendRecord{RequestID: id, CreatedAt: at(m).Add(5 * time.Second), Model: "m", PromptTokens: prompt, CompletionTokens: completion}
	}
	withCache := ok("c", "t-cache", 30, 10, 2)
	withCache.CacheReadTokens, withCache.CacheWriteTokens = i64(5), i64(1)
	costly := ok("cost", "t-cost", 40, 10, 2)
	costly.CostUSD = "0.100000000000"
	near := ok("near", "t-near", 41, 10, 2)
	near.CostUSD = "0.100500000000"
	failed := ReconcileLedgerAttempt{AttemptID: "lat_f", RequestID: "req_f", TraceID: "t-failed", Status: "failed", StartedAt: at(50), Model: "m"}
	noUsage := ReconcileLedgerAttempt{AttemptID: "lat_nu", RequestID: "req_nu", TraceID: "t-nousage", Status: LLMStatusSucceeded, StartedAt: at(60), Model: "m"}
	untraced := ReconcileLedgerAttempt{AttemptID: "lat_u", RequestID: "req_u", Status: "failed", StartedAt: at(70)}
	lastSecond := ok("edge", "t-edge", 24*60-1, 3, 3)
	in := ReconcileInput{
		Since: since, Until: until, Now: now, CostComparable: true,
		Ledger: []ReconcileLedgerAttempt{
			ok("a", "t-match", 10, 10, 2),
			ok("b", "t-tokens", 20, 10, 2),
			withCache,
			costly, near, failed, noUsage, untraced, lastSecond,
			ok("g", "t-gone", 80, 1, 1),
		},
		Backend: []ReconcileBackendRecord{
			rec("t-match", 10, 10, 2),
			rec("t-tokens", 20, 10, 3),
			rec("t-cache", 30, 16, 2),
			{RequestID: "t-cost", CreatedAt: at(40), PromptTokens: 10, CompletionTokens: 2, StandardCost: "0.2", ActualCost: "0.3"},
			{RequestID: "t-near", CreatedAt: at(41), PromptTokens: 10, CompletionTokens: 2, StandardCost: "0.1"},
			rec("t-nousage", 60, 999, 999),
			rec("t-extra", 90, 1, 1),
			rec("t-known", 100, 1, 1),
			{RequestID: "t-edge", CreatedAt: until.Add(3 * time.Second), PromptTokens: 3, CompletionTokens: 3},
			rec("t-grace-only", 24*60+5, 1, 1),
		},
		KnownTraceIDs: map[string]bool{"t-known": true},
	}
	rep := Reconcile(in)
	want := ReconcileCounts{
		LedgerAttempts: 10, BackendRecords: 8, Matched: 5, TokenMismatch: 1, CostMismatch: 1, MissingOnBackend: 1, MissingInOpenGent: 1,
		Untraced: 1, NotBilled: 1, NotCompared: 1,
	}
	if rep.Counts != want {
		t.Fatalf("counts %+v\nwant   %+v", rep.Counts, want)
	}
	kinds := map[string]string{}
	for _, d := range rep.Differences {
		kinds[d.BackendRequestID] = d.Kind
	}
	if len(rep.Differences) != 4 || kinds["t-tokens"] != ReconcileTokenMismatch || kinds["t-cost"] != ReconcileCostMismatch ||
		kinds["t-gone"] != ReconcileMissingOnBackend || kinds["t-extra"] != ReconcileMissingInOpenGent {
		t.Fatalf("differences %+v", rep.Differences)
	}
	if rep.Differences[0].BackendRequestID != "t-extra" || rep.Differences[0].AttemptID != "" || rep.Differences[0].Ledger != nil ||
		rep.Differences[0].Backend == nil || *rep.Differences[0].Backend.InputTokens != 1 {
		t.Fatalf("first difference %+v", rep.Differences[0])
	}
	gone := rep.Differences[1]
	if gone.Kind != ReconcileMissingOnBackend || gone.AttemptID != "lat_g" || gone.RequestID != "req_g" || gone.Backend != nil || *gone.Ledger.InputTokens != 1 {
		t.Fatalf("missing on backend %+v", gone)
	}
	if !rep.CostCompared || !rep.ComparedSince.Equal(since) || !rep.ComparedUntil.Equal(until) || rep.DifferencesTruncated {
		t.Fatalf("window %+v", rep)
	}

	in.CostComparable = false
	if r := Reconcile(in); r.Counts.CostMismatch != 0 || r.Counts.Matched != 6 || r.CostCompared {
		t.Fatalf("not comparable %+v", r.Counts)
	}
}

func TestReconcileWindow(t *testing.T) {
	since := time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC)
	until := since.Add(24 * time.Hour)
	now := since.Add(10 * time.Hour)
	at := func(m int) time.Time { return since.Add(time.Duration(m) * time.Minute) }
	att := func(trace string, m int) ReconcileLedgerAttempt {
		return ReconcileLedgerAttempt{AttemptID: "lat_" + trace, TraceID: trace, Status: LLMStatusSucceeded, StartedAt: at(m)}
	}
	rep := Reconcile(ReconcileInput{
		Since: since, Until: until, Now: now,
		Ledger:           []ReconcileLedgerAttempt{att("recent", 10*60-1), att("old", 5), att("mid", 300)},
		Backend:          []ReconcileBackendRecord{{RequestID: "mid", CreatedAt: at(300)}, {RequestID: "b-later", CreatedAt: at(400)}},
		BackendTruncated: true,
	})
	if !rep.ComparedUntil.Equal(now.Add(-ReconcileSettleDelay)) || !rep.ComparedSince.Equal(at(300)) {
		t.Fatalf("window %s – %s", rep.ComparedSince, rep.ComparedUntil)
	}
	want := ReconcileCounts{LedgerAttempts: 3, BackendRecords: 2, Matched: 1, MissingInOpenGent: 1, NotCompared: 2}
	if rep.Counts != want {
		t.Fatalf("counts %+v", rep.Counts)
	}
	settledAt := now.Add(-ReconcileSettleDelay)
	rep = Reconcile(ReconcileInput{
		Since: since, Until: until, Now: now,
		Backend: []ReconcileBackendRecord{
			{RequestID: "b-just-before", CreatedAt: settledAt.Add(-time.Nanosecond)},
			{RequestID: "b-at-cutoff", CreatedAt: settledAt},
			{RequestID: "b-unsettled", CreatedAt: now.Add(-time.Minute)},
		},
	})
	wantUnsettled := ReconcileCounts{BackendRecords: 3, MissingInOpenGent: 1, NotCompared: 2}
	if rep.Counts != wantUnsettled || len(rep.Differences) != 1 || rep.Differences[0].BackendRequestID != "b-just-before" {
		t.Fatalf("unsettled backend: counts=%+v diffs=%+v", rep.Counts, rep.Differences)
	}
	rep = Reconcile(ReconcileInput{
		Since: since, Until: until, Now: until.Add(time.Hour),
		Ledger:          []ReconcileLedgerAttempt{att("x", 600)},
		LedgerTruncated: true,
		Backend:         []ReconcileBackendRecord{{RequestID: "x", CreatedAt: at(600)}, {RequestID: "older", CreatedAt: at(10)}},
	})
	if rep.Counts.Matched != 1 || rep.Counts.NotCompared != 1 || rep.Counts.MissingInOpenGent != 0 || !rep.ComparedSince.Equal(at(600)) {
		t.Fatalf("ledger truncated %+v", rep.Counts)
	}
	var backend []ReconcileBackendRecord
	for i := range MaxReconcileDifferences + 10 {
		backend = append(backend, ReconcileBackendRecord{RequestID: fmt.Sprintf("x-%d", i), CreatedAt: at(i)})
	}
	rep = Reconcile(ReconcileInput{Since: since, Until: until, Now: until.Add(time.Hour), Backend: backend})
	if rep.Counts.MissingInOpenGent != MaxReconcileDifferences+10 || len(rep.Differences) != MaxReconcileDifferences || !rep.DifferencesTruncated ||
		rep.Differences[0].BackendRequestID != fmt.Sprintf("x-%d", MaxReconcileDifferences+9) {
		t.Fatalf("cap: %d %d %v", rep.Counts.MissingInOpenGent, len(rep.Differences), rep.DifferencesTruncated)
	}
	if rep = Reconcile(ReconcileInput{Since: since, Until: until, Now: now}); rep.Differences == nil {
		t.Fatal("nil differences")
	}
}

func TestReconcileTokenRules(t *testing.T) {
	a := ReconcileLedgerAttempt{InputTokens: i64(10), OutputTokens: i64(2), CacheReadTokens: i64(4), CacheWriteTokens: i64(1)}
	cases := []struct {
		name string
		b    ReconcileBackendRecord
		want bool
	}{
		{"exact", ReconcileBackendRecord{PromptTokens: 10, CompletionTokens: 2}, true},
		{"prompt with cache", ReconcileBackendRecord{PromptTokens: 15, CompletionTokens: 2}, true},
		{"prompt with read cache only", ReconcileBackendRecord{PromptTokens: 14, CompletionTokens: 2}, false},
		{"output differs", ReconcileBackendRecord{PromptTokens: 10, CompletionTokens: 3}, false},
		{"separate cache equal", ReconcileBackendRecord{PromptTokens: 10, CompletionTokens: 2, CacheReadTokens: 4, CacheWriteTokens: 1}, true},
		{"separate cache differs", ReconcileBackendRecord{PromptTokens: 10, CompletionTokens: 2, CacheReadTokens: 3, CacheWriteTokens: 1}, false},
	}
	for _, c := range cases {
		if got := tokensMatch(a, c.b); got != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
	}
	if !tokensMatch(ReconcileLedgerAttempt{}, ReconcileBackendRecord{PromptTokens: 5}) {
		t.Error("unknown ledger figures are not compared")
	}
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"1", "1.0099", true}, {"1", "1.02", false}, {"0.0000001", "0.0000009", true}, {"", "5", true}, {"x", "1", true}, {"0", "0.00001", false},
	} {
		if got := costMatches(c.a, c.b); got != c.want {
			t.Errorf("cost %s vs %s: %v", c.a, c.b, got)
		}
	}
}
