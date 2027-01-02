package service

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/csv"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/pagination"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type usageReportPerfDB struct {
	usageRows      []sqlc.UsageReportRow
	llmMainRows    []sqlc.LLMUsageReportRow
	instanceLabels map[string]string
	providerLabels map[string]string

	labelKeys atomic.Int64
	labelRows atomic.Int64
}

func (db *usageReportPerfDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, errors.New("unexpected Exec in usage report benchmark")
}

func (db *usageReportPerfDB) QueryRow(context.Context, string, ...any) pgx.Row {
	return usageReportsErrorRow{err: errors.New("unexpected QueryRow in usage report benchmark")}
}

func (db *usageReportPerfDB) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	switch {
	case strings.Contains(query, "-- name: UsageReportPage :many"):
		skipPage := args[6].(bool)
		afterKey := args[7].(pgtype.Text)
		afterRunning := args[8].(pgtype.Float8)
		pageLimit := args[9].(pgtype.Int8)
		return &usageReportsUsagePageRows{rows: emulateUsageReportPage(db.usageRows, skipPage, afterKey, afterRunning, pageLimit)}, nil
	case strings.Contains(query, "-- name: UsageReport :many"):
		return &usageReportsUsageRows{rows: db.usageRows}, nil
	case strings.Contains(query, "-- name: LLMUsageReport :many"):
		return &usageReportsLLMReportRows{rows: db.llmMainRows}, nil
	case strings.Contains(query, "-- name: UsageInstanceLabels :many"):
		ids := args[1].([]string)
		db.labelKeys.Add(int64(len(ids)))
		matched := make([][2]string, 0, len(ids))
		for _, id := range ids {
			if name, ok := db.instanceLabels[id]; ok {
				matched = append(matched, [2]string{id, name})
			}
		}
		db.labelRows.Add(int64(len(matched)))
		return &usageReportsIDNameRows{rows: matched}, nil
	case strings.Contains(query, "-- name: LLMUsageProviderLabels :many"):
		ids := args[1].([]string)
		db.labelKeys.Add(int64(len(ids)))
		matched := make([][2]string, 0, len(ids))
		for _, id := range ids {
			if name, ok := db.providerLabels[id]; ok {
				matched = append(matched, [2]string{id, name})
			}
		}
		db.labelRows.Add(int64(len(matched)))
		return &usageReportsIDNameRows{rows: matched}, nil
	default:
		return nil, fmt.Errorf("unexpected Query in benchmark: %s", query)
	}
}

type usageReportPerfStore struct {
	db       *usageReportPerfDB
	rttDelay time.Duration
	rtts     atomic.Int64
}

func (s *usageReportPerfStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *usageReportPerfStore) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	return s.WithScope(ctx, store.Scope{}, fn)
}

func (s *usageReportPerfStore) WithScope(ctx context.Context, _ store.Scope, fn func(q *sqlc.Queries) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.rtts.Add(1)
	if s.rttDelay > 0 {
		time.Sleep(s.rttDelay)
	}
	return fn(sqlc.New(s.db))
}

func (s *usageReportPerfStore) WithScopeTx(ctx context.Context, _ store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return fn(sqlc.New(s.db), nil)
}

func (s *usageReportPerfStore) WithScopeReadBatch(ctx context.Context, _ store.Scope, steps ...func(q *sqlc.Queries) error) error {
	if len(steps) == 0 {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	s.rtts.Add(1)
	if s.rttDelay > 0 {
		time.Sleep(s.rttDelay)
	}
	q := sqlc.New(s.db)
	for _, step := range steps {
		if err := step(q); err != nil {
			return err
		}
	}
	return nil
}

func makeSortedUsageRows(n int) []UsageReportRow {
	rows := make([]UsageReportRow, n)
	for i := range n {
		val := float64((n-1-i)/4)*12.5 + 0.25
		key := fmt.Sprintf("inst_%06d", i)
		rows[i] = UsageReportRow{
			Key:   key,
			Label: key,
			Metrics: UsageMetrics{
				InstanceRunningSeconds: val,
				VCPUSeconds:            val * 2,
			},
		}
	}
	return rows
}

func makeSortedLLMRows(n int) []LLMUsageReportRow {
	rows := make([]LLMUsageReportRow, n)
	for i := range n {
		reqs := int64((n-1-i)/4) + 1
		key := fmt.Sprintf("prv_%06d", i)
		rows[i] = LLMUsageReportRow{
			Key:   key,
			Label: key,
			Metrics: LLMUsageMetrics{
				RequestCount: reqs,
				InputTokens:  reqs * 1000,
			},
		}
	}
	return rows
}

func makeSortedLLMDayRows(n int) []LLMUsageReportRow {
	base := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	rows := make([]LLMUsageReportRow, n)
	for i := range n {
		key := base.AddDate(0, 0, i).Format(time.DateOnly)
		rows[i] = LLMUsageReportRow{
			Key:   key,
			Label: key,
			Metrics: LLMUsageMetrics{
				RequestCount: int64(i + 1),
			},
		}
	}
	return rows
}

func makeUsagePerfDB(n int) (*usageReportPerfDB, string, string) {
	sqlRows := make([]sqlc.UsageReportRow, 0, n*2)
	labels := make(map[string]string, n)
	sorted := makeSortedUsageRows(n)
	for _, r := range sorted {
		sqlRows = append(sqlRows,
			sqlc.UsageReportRow{Key: r.Key, Metric: "instance_running_seconds", Total: r.Metrics.InstanceRunningSeconds},
			sqlc.UsageReportRow{Key: r.Key, Metric: "vcpu_seconds", Total: r.Metrics.VCPUSeconds},
		)
		labels[r.Key] = "Instance " + r.Key
	}
	deepIdx := max(n-51, 0)
	deepRow := sorted[deepIdx]
	deepToken := encodeReportCursor(pagination.Cursor{
		CreatedAt: strconv.FormatFloat(deepRow.Metrics.InstanceRunningSeconds, 'g', -1, 64),
		ID:        deepRow.Key,
	})
	lastRow := sorted[n-1]
	pastEndToken := encodeReportCursor(pagination.Cursor{
		CreatedAt: strconv.FormatFloat(lastRow.Metrics.InstanceRunningSeconds, 'g', -1, 64),
		ID:        lastRow.Key,
	})
	return &usageReportPerfDB{usageRows: sqlRows, instanceLabels: labels}, deepToken, pastEndToken
}

func makeLLMPerfDB(n int) (*usageReportPerfDB, string, string) {
	sqlRows := make([]sqlc.LLMUsageReportRow, 0, n)
	labels := make(map[string]string, n)
	sorted := makeSortedLLMRows(n)
	for _, r := range sorted {
		sqlRows = append(sqlRows, sqlc.LLMUsageReportRow{
			Key:          r.Key,
			CostCurrency: "USD",
			Estimated:    true,
			CostAmount:   "1.250000",
			RequestCount: r.Metrics.RequestCount,
			InputTokens:  r.Metrics.InputTokens,
		})
		labels[r.Key] = "Provider " + r.Key
	}
	deepIdx := max(n-51, 0)
	deepRow := sorted[deepIdx]
	deepToken := encodeReportCursor(pagination.Cursor{
		CreatedAt: strconv.FormatInt(deepRow.Metrics.RequestCount, 10),
		ID:        deepRow.Key,
	})
	lastRow := sorted[n-1]
	pastEndToken := encodeReportCursor(pagination.Cursor{
		CreatedAt: strconv.FormatInt(lastRow.Metrics.RequestCount, 10),
		ID:        lastRow.Key,
	})
	return &usageReportPerfDB{llmMainRows: sqlRows, providerLabels: labels}, deepToken, pastEndToken
}

func BenchmarkPaginateUsageRows(b *testing.B) {
	cases := []struct {
		name      string
		n         int
		cursorIdx int
		wantLen   int
	}{
		{name: "N100_MidPage", n: 100, cursorIdx: 49, wantLen: 50},
		{name: "N10000_DeepPage", n: 10000, cursorIdx: 9949, wantLen: 50},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			rows := makeSortedUsageRows(tc.n)
			cur := rows[tc.cursorIdx]
			token := encodeReportCursor(pagination.Cursor{
				CreatedAt: strconv.FormatFloat(cur.Metrics.InstanceRunningSeconds, 'g', -1, 64),
				ID:        cur.Key,
			})
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				page, _, err := paginateUsageRowsMode(rows, 50, token, false)
				if err != nil {
					b.Fatal(err)
				}
				if len(page) != tc.wantLen {
					b.Fatalf("len(page) = %d, want %d", len(page), tc.wantLen)
				}
			}
		})
	}
}

func BenchmarkPaginateLLMRows(b *testing.B) {
	cases := []struct {
		name      string
		groupBy   string
		rows      []LLMUsageReportRow
		cursorIdx int
		wantLen   int
	}{
		{name: "Provider_N100_MidPage", groupBy: LLMGroupProvider, rows: makeSortedLLMRows(100), cursorIdx: 49, wantLen: 50},
		{name: "Provider_N10000_DeepPage", groupBy: LLMGroupProvider, rows: makeSortedLLMRows(10000), cursorIdx: 9949, wantLen: 50},
		{name: "Day_N366_DeepPage", groupBy: LLMGroupDay, rows: makeSortedLLMDayRows(366), cursorIdx: 315, wantLen: 50},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			cur := tc.rows[tc.cursorIdx]
			c := pagination.Cursor{ID: cur.Key}
			if tc.groupBy != LLMGroupDay {
				c.CreatedAt = strconv.FormatInt(cur.Metrics.RequestCount, 10)
			}
			token := encodeReportCursor(c)
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				page, _, err := paginateLLMRows(tc.rows, tc.groupBy, 50, token)
				if err != nil {
					b.Fatal(err)
				}
				if len(page) != tc.wantLen {
					b.Fatalf("len(page) = %d, want %d", len(page), tc.wantLen)
				}
			}
		})
	}
}

func BenchmarkUsageServiceReport_PageLabels(b *testing.B) {
	now := time.Date(2026, time.October, 20, 12, 0, 0, 0, time.UTC)
	day := time.Date(2026, time.October, 20, 0, 0, 0, 0, time.UTC)
	ctx := usageReportsCtx("tnt_1", "usr_admin", authz.TenantAdmin, false)

	cases := []struct {
		name     string
		n        int
		pastEnd  bool
		rttDelay time.Duration
		wantLen  int
	}{
		{name: "N100_DeepPage_0msRTT", n: 100, wantLen: 50},
		{name: "N10000_DeepPage_0msRTT", n: 10000, wantLen: 50},
		{name: "N10000_PastEnd_0msRTT", n: 10000, pastEnd: true, wantLen: 0},
		{name: "N100_DeepPage_5msRTT", n: 100, rttDelay: 5 * time.Millisecond, wantLen: 50},
		{name: "N10000_DeepPage_5msRTT", n: 10000, rttDelay: 5 * time.Millisecond, wantLen: 50},
		{name: "N10000_PastEnd_5msRTT", n: 10000, pastEnd: true, rttDelay: 5 * time.Millisecond, wantLen: 0},
	}

	for _, tc := range cases {
		db, deepToken, pastEndToken := makeUsagePerfDB(tc.n)
		token := deepToken
		if tc.pastEnd {
			token = pastEndToken
		}
		st := &usageReportPerfStore{db: db, rttDelay: tc.rttDelay}
		svc := NewUsageService(st, nil)
		in := UsageReportInput{
			GroupBy: "instance", From: day, To: day, TZ: "UTC",
			PageSize: 50, PageToken: token,
		}
		b.Run(tc.name, func(b *testing.B) {
			db.labelKeys.Store(0)
			db.labelRows.Store(0)
			st.rtts.Store(0)
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				rep, err := svc.Report(ctx, in, now)
				if err != nil {
					b.Fatal(err)
				}
				if len(rep.Items) != tc.wantLen {
					b.Fatalf("len(Items) = %d, want %d", len(rep.Items), tc.wantLen)
				}
				if tc.wantLen > 0 && !strings.HasPrefix(rep.Items[0].Label, "Instance ") {
					b.Fatalf("missing resolved label: %q", rep.Items[0].Label)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(db.labelKeys.Load())/float64(b.N), "label_keys/op")
			b.ReportMetric(float64(db.labelRows.Load())/float64(b.N), "label_rows/op")
			b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
		})
	}
}

func BenchmarkLLMUsageServiceReport_PageLabels(b *testing.B) {
	now := time.Date(2026, time.October, 20, 12, 0, 0, 0, time.UTC)
	day := time.Date(2026, time.October, 20, 0, 0, 0, 0, time.UTC)
	ctx := usageReportsCtx("tnt_1", "usr_admin", authz.TenantAdmin, false)

	cases := []struct {
		name     string
		n        int
		pastEnd  bool
		rttDelay time.Duration
		wantLen  int
	}{
		{name: "N100_DeepPage_0msRTT", n: 100, wantLen: 50},
		{name: "N10000_DeepPage_0msRTT", n: 10000, wantLen: 50},
		{name: "N10000_PastEnd_0msRTT", n: 10000, pastEnd: true, wantLen: 0},
		{name: "N100_DeepPage_5msRTT", n: 100, rttDelay: 5 * time.Millisecond, wantLen: 50},
		{name: "N10000_DeepPage_5msRTT", n: 10000, rttDelay: 5 * time.Millisecond, wantLen: 50},
		{name: "N10000_PastEnd_5msRTT", n: 10000, pastEnd: true, rttDelay: 5 * time.Millisecond, wantLen: 0},
	}

	for _, tc := range cases {
		db, deepToken, pastEndToken := makeLLMPerfDB(tc.n)
		token := deepToken
		if tc.pastEnd {
			token = pastEndToken
		}
		st := &usageReportPerfStore{db: db, rttDelay: tc.rttDelay}
		svc := NewLLMUsageService(st, nil)
		in := LLMUsageReportInput{
			GroupBy: LLMGroupProvider, From: day, To: day, TZ: "UTC",
			PageSize: 50, PageToken: token,
		}
		b.Run(tc.name, func(b *testing.B) {
			db.labelKeys.Store(0)
			db.labelRows.Store(0)
			st.rtts.Store(0)
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				rep, err := svc.Report(ctx, in, now)
				if err != nil {
					b.Fatal(err)
				}
				if len(rep.Items) != tc.wantLen {
					b.Fatalf("len(Items) = %d, want %d", len(rep.Items), tc.wantLen)
				}
				if tc.wantLen > 0 && !strings.HasPrefix(rep.Items[0].Label, "Provider ") {
					b.Fatalf("missing resolved label: %q", rep.Items[0].Label)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(db.labelKeys.Load())/float64(b.N), "label_keys/op")
			b.ReportMetric(float64(db.labelRows.Load())/float64(b.N), "label_rows/op")
			b.ReportMetric(float64(st.rtts.Load())/float64(b.N), "rtts/op")
		})
	}
}

func legacyPageReportRows[T any](items []T, requested int, token string, cursorOf func(T) pagination.Cursor,
	after func(T, pagination.Cursor) (bool, error),
) ([]T, string, error) {
	size := pagination.PageSize(requested)
	start := 0
	if token != "" {
		c, err := decodeReportCursor(token)
		if err != nil {
			return nil, "", errs.Wrap(errs.CodeInvalidArgument, "invalid page_token", err)
		}
		start = len(items)
		for i, item := range items {
			ok, err := after(item, *c)
			if err != nil {
				return nil, "", errs.Wrap(errs.CodeInvalidArgument, "invalid page_token", err)
			}
			if ok {
				start = i
				break
			}
		}
	}
	if start >= len(items) {
		return []T{}, "", nil
	}
	end := start + size
	if end >= len(items) {
		return items[start:], "", nil
	}
	return items[start:end], encodeReportCursor(cursorOf(items[end-1])), nil
}

func legacyPaginateUsageRows(items []UsageReportRow, requested int, token string) ([]UsageReportRow, string, error) {
	return legacyPageReportRows(items, requested, token,
		func(r UsageReportRow) pagination.Cursor {
			return pagination.Cursor{CreatedAt: strconv.FormatFloat(r.Metrics.InstanceRunningSeconds, 'g', -1, 64), ID: r.Key}
		},
		func(r UsageReportRow, c pagination.Cursor) (bool, error) {
			v, err := strconv.ParseFloat(c.CreatedAt, 64)
			if err != nil {
				return false, err
			}
			return r.Metrics.InstanceRunningSeconds < v || (r.Metrics.InstanceRunningSeconds == v && r.Key > c.ID), nil
		})
}

func legacyPaginateLLMRows(items []LLMUsageReportRow, groupBy string, requested int, token string) ([]LLMUsageReportRow, string, error) {
	if groupBy == LLMGroupDay {
		return legacyPageReportRows(items, requested, token,
			func(r LLMUsageReportRow) pagination.Cursor { return pagination.Cursor{ID: r.Key} },
			func(r LLMUsageReportRow, c pagination.Cursor) (bool, error) { return r.Key > c.ID, nil })
	}
	return legacyPageReportRows(items, requested, token,
		func(r LLMUsageReportRow) pagination.Cursor {
			return pagination.Cursor{CreatedAt: strconv.FormatInt(r.Metrics.RequestCount, 10), ID: r.Key}
		},
		func(r LLMUsageReportRow, c pagination.Cursor) (bool, error) {
			n, err := strconv.ParseInt(c.CreatedAt, 10, 64)
			if err != nil {
				return false, err
			}
			return r.Metrics.RequestCount < n || (r.Metrics.RequestCount == n && r.Key > c.ID), nil
		})
}

func TestPaginateUsageRows_DifferentialParity(t *testing.T) {
	t.Parallel()

	negZero := math.Copysign(0, -1)
	specialRows := []UsageReportRow{
		{Key: "", Metrics: UsageMetrics{InstanceRunningSeconds: math.Inf(1)}},
		{Key: "inf_a", Metrics: UsageMetrics{InstanceRunningSeconds: math.Inf(1)}},
		{Key: "max_f", Metrics: UsageMetrics{InstanceRunningSeconds: math.MaxFloat64}},
		{Key: "a", Metrics: UsageMetrics{InstanceRunningSeconds: 20.5}},
		{Key: "a0", Metrics: UsageMetrics{InstanceRunningSeconds: 20.5}},
		{Key: "aa", Metrics: UsageMetrics{InstanceRunningSeconds: 20.5}},
		{Key: "b", Metrics: UsageMetrics{InstanceRunningSeconds: 20.5}},
		{Key: "tiny", Metrics: UsageMetrics{InstanceRunningSeconds: math.SmallestNonzeroFloat64}},
		{Key: "", Metrics: UsageMetrics{InstanceRunningSeconds: 0}},
		{Key: "z0", Metrics: UsageMetrics{InstanceRunningSeconds: negZero}},
		{Key: "z1", Metrics: UsageMetrics{InstanceRunningSeconds: 0}},
		{Key: "neg_a", Metrics: UsageMetrics{InstanceRunningSeconds: -1.25}},
		{Key: "neg_b", Metrics: UsageMetrics{InstanceRunningSeconds: -1.25}},
		{Key: "min_f", Metrics: UsageMetrics{InstanceRunningSeconds: -math.MaxFloat64}},
		{Key: "ninf_a", Metrics: UsageMetrics{InstanceRunningSeconds: math.Inf(-1)}},
		{Key: "ninf_b", Metrics: UsageMetrics{InstanceRunningSeconds: math.Inf(-1)}},
	}

	assertParity := func(t *testing.T, items []UsageReportRow, pageSize int, token string) {
		t.Helper()
		wantItems, wantNext, wantErr := legacyPaginateUsageRows(items, pageSize, token)
		gotItems, gotNext, gotErr := paginateUsageRows(items, pageSize, token)
		if (gotErr != nil) != (wantErr != nil) {
			t.Fatalf("err mismatch (pageSize=%d token=%q): got=%v want=%v", pageSize, token, gotErr, wantErr)
		}
		if wantErr != nil {
			if errs.From(gotErr).Code != errs.From(wantErr).Code {
				t.Fatalf("err code = %q, want %q", errs.From(gotErr).Code, errs.From(wantErr).Code)
			}
			return
		}
		if gotNext != wantNext {
			t.Fatalf("next_token mismatch (pageSize=%d token=%q): got=%q want=%q", pageSize, token, gotNext, wantNext)
		}
		if !reflect.DeepEqual(gotItems, wantItems) {
			t.Fatalf("items mismatch (pageSize=%d token=%q):\ngot=%+v\nwant=%+v", pageSize, token, gotItems, wantItems)
		}
	}

	t.Run("special_floats_ties_and_boundaries", func(t *testing.T) {
		t.Parallel()
		tokens := []string{
			"",
			encodeReportCursor(pagination.Cursor{CreatedAt: "+Inf", ID: ""}),
			encodeReportCursor(pagination.Cursor{CreatedAt: "+Inf", ID: "inf_a"}),
			encodeReportCursor(pagination.Cursor{CreatedAt: "+Inf", ID: "inf_z"}),
			encodeReportCursor(pagination.Cursor{CreatedAt: "1e308", ID: "k"}),
			encodeReportCursor(pagination.Cursor{CreatedAt: "20.5", ID: ""}),
			encodeReportCursor(pagination.Cursor{CreatedAt: "20.5", ID: "a"}),
			encodeReportCursor(pagination.Cursor{CreatedAt: "20.5", ID: "a5"}),
			encodeReportCursor(pagination.Cursor{CreatedAt: "20.5", ID: "b"}),
			encodeReportCursor(pagination.Cursor{CreatedAt: "20.5", ID: "z"}),
			encodeReportCursor(pagination.Cursor{CreatedAt: "10", ID: "mid"}),
			encodeReportCursor(pagination.Cursor{CreatedAt: "0", ID: ""}),
			encodeReportCursor(pagination.Cursor{CreatedAt: "-0", ID: ""}),
			encodeReportCursor(pagination.Cursor{CreatedAt: "-0", ID: "z0"}),
			encodeReportCursor(pagination.Cursor{CreatedAt: "0", ID: "z1"}),
			encodeReportCursor(pagination.Cursor{CreatedAt: "-1.25", ID: "neg_a"}),
			encodeReportCursor(pagination.Cursor{CreatedAt: "-Inf", ID: "ninf_a"}),
			encodeReportCursor(pagination.Cursor{CreatedAt: "-Inf", ID: "ninf_b"}),
			encodeReportCursor(pagination.Cursor{CreatedAt: "-Inf", ID: "zzzz"}),
			encodeReportCursor(pagination.Cursor{CreatedAt: "NaN", ID: "a"}),
			encodeReportCursor(pagination.Cursor{CreatedAt: "nan", ID: ""}),
			encodeReportCursor(pagination.Cursor{CreatedAt: "-NaN", ID: "z"}),
			"not-base64!",
			base64.RawURLEncoding.EncodeToString([]byte(`{`)),
			base64.RawURLEncoding.EncodeToString([]byte(`{"c":"10"}`)),
			base64.RawURLEncoding.EncodeToString([]byte(`{"c":"10","i":123}`)),
			encodeReportCursor(pagination.Cursor{CreatedAt: "", ID: "a"}),
			encodeReportCursor(pagination.Cursor{CreatedAt: "not-a-float", ID: "a"}),
			encodeReportCursor(pagination.Cursor{CreatedAt: "1e309", ID: "a"}),
		}
		for _, pageSize := range []int{-1, 0, 1, 2, 3, 7, len(specialRows), len(specialRows) + 5, 500} {
			for _, tok := range tokens {
				assertParity(t, specialRows, pageSize, tok)
			}
		}
	})

	t.Run("full_walk_N1000_all_page_sizes", func(t *testing.T) {
		t.Parallel()
		rows := makeSortedUsageRows(1000)
		for _, pageSize := range []int{1, 7, 50, 199, 200, 300} {
			var collected []UsageReportRow
			token := ""
			for pages := 0; ; pages++ {
				if pages > len(rows)+1 {
					t.Fatalf("pagination did not terminate for pageSize=%d", pageSize)
				}
				assertParity(t, rows, pageSize, token)
				page, next, err := paginateUsageRows(rows, pageSize, token)
				if err != nil {
					t.Fatalf("page %d: %v", pages, err)
				}
				collected = append(collected, page...)
				if next == "" {
					break
				}
				token = next
			}
			if !reflect.DeepEqual(collected, rows) {
				t.Fatalf("walked %d items for pageSize=%d, want %d identical items", len(collected), pageSize, len(rows))
			}
		}
	})

	t.Run("nan_data_rows_start_middle_end", func(t *testing.T) {
		t.Parallel()
		nanSets := []struct {
			name string
			rows []UsageReportRow
		}{
			{
				name: "counterexample_middle",
				rows: []UsageReportRow{
					{Key: "a", Metrics: UsageMetrics{InstanceRunningSeconds: 3}},
					{Key: "b", Metrics: UsageMetrics{InstanceRunningSeconds: 2}},
					{Key: "c", Metrics: UsageMetrics{InstanceRunningSeconds: math.NaN()}},
					{Key: "d", Metrics: UsageMetrics{InstanceRunningSeconds: 1}},
				},
			},
			{
				name: "nan_at_start",
				rows: []UsageReportRow{
					{Key: "n0", Metrics: UsageMetrics{InstanceRunningSeconds: math.NaN()}},
					{Key: "a", Metrics: UsageMetrics{InstanceRunningSeconds: 5}},
					{Key: "b", Metrics: UsageMetrics{InstanceRunningSeconds: 2}},
				},
			},
			{
				name: "nan_at_end",
				rows: []UsageReportRow{
					{Key: "a", Metrics: UsageMetrics{InstanceRunningSeconds: 5}},
					{Key: "b", Metrics: UsageMetrics{InstanceRunningSeconds: 2}},
					{Key: "n9", Metrics: UsageMetrics{InstanceRunningSeconds: math.NaN()}},
				},
			},
			{
				name: "all_nan",
				rows: []UsageReportRow{
					{Key: "n1", Metrics: UsageMetrics{InstanceRunningSeconds: math.NaN()}},
					{Key: "n2", Metrics: UsageMetrics{InstanceRunningSeconds: math.NaN()}},
				},
			},
		}
		cursors := []string{
			"",
			encodeReportCursor(pagination.Cursor{CreatedAt: "3", ID: "a"}),
			encodeReportCursor(pagination.Cursor{CreatedAt: "5", ID: "a"}),
			encodeReportCursor(pagination.Cursor{CreatedAt: "2", ID: "b"}),
			encodeReportCursor(pagination.Cursor{CreatedAt: "NaN", ID: "c"}),
			encodeReportCursor(pagination.Cursor{CreatedAt: "0", ID: "z"}),
		}
		for _, set := range nanSets {
			t.Run(set.name, func(t *testing.T) {
				for _, pageSize := range []int{1, 2, 10} {
					for _, tok := range cursors {
						assertParity(t, set.rows, pageSize, tok)
					}
				}
			})
		}
	})

	t.Run("empty_sets_valid_and_invalid_cursors", func(t *testing.T) {
		t.Parallel()
		for _, empty := range [][]UsageReportRow{nil, {}} {
			for _, tok := range []string{
				"",
				encodeReportCursor(pagination.Cursor{CreatedAt: "10.5", ID: "k1"}),
				encodeReportCursor(pagination.Cursor{CreatedAt: "NaN", ID: "k1"}),
				encodeReportCursor(pagination.Cursor{CreatedAt: "+Inf", ID: "k1"}),
				"not-base64!",
				base64.RawURLEncoding.EncodeToString([]byte(`{"c":"10"}`)),
				encodeReportCursor(pagination.Cursor{CreatedAt: "", ID: "k1"}),
				encodeReportCursor(pagination.Cursor{CreatedAt: "not-a-float", ID: "k1"}),
				encodeReportCursor(pagination.Cursor{CreatedAt: "1e309", ID: "k1"}),
			} {
				assertParity(t, empty, 50, tok)
			}
		}
	})
}

func TestPaginateLLMRows_DifferentialParity(t *testing.T) {
	t.Parallel()

	assertParity := func(t *testing.T, items []LLMUsageReportRow, groupBy string, pageSize int, token string) {
		t.Helper()
		wantItems, wantNext, wantErr := legacyPaginateLLMRows(items, groupBy, pageSize, token)
		gotItems, gotNext, gotErr := paginateLLMRows(items, groupBy, pageSize, token)
		if (gotErr != nil) != (wantErr != nil) {
			t.Fatalf("err mismatch (group=%s pageSize=%d token=%q): got=%v want=%v", groupBy, pageSize, token, gotErr, wantErr)
		}
		if wantErr != nil {
			if errs.From(gotErr).Code != errs.From(wantErr).Code {
				t.Fatalf("err code = %q, want %q", errs.From(gotErr).Code, errs.From(wantErr).Code)
			}
			return
		}
		if gotNext != wantNext {
			t.Fatalf("next_token mismatch (group=%s pageSize=%d token=%q): got=%q want=%q", groupBy, pageSize, token, gotNext, wantNext)
		}
		if !reflect.DeepEqual(gotItems, wantItems) {
			t.Fatalf("items mismatch (group=%s pageSize=%d token=%q):\ngot=%+v\nwant=%+v", groupBy, pageSize, token, gotItems, wantItems)
		}
	}

	t.Run("non_day_ties_int64_boundaries_and_invalid_cursors", func(t *testing.T) {
		t.Parallel()
		rows := []LLMUsageReportRow{
			{Key: "", Metrics: LLMUsageMetrics{RequestCount: math.MaxInt64}},
			{Key: "a", Metrics: LLMUsageMetrics{RequestCount: math.MaxInt64}},
			{Key: "m1", Metrics: LLMUsageMetrics{RequestCount: 50}},
			{Key: "m2", Metrics: LLMUsageMetrics{RequestCount: 50}},
			{Key: "m3", Metrics: LLMUsageMetrics{RequestCount: 50}},
			{Key: "", Metrics: LLMUsageMetrics{RequestCount: 0}},
			{Key: "z0", Metrics: LLMUsageMetrics{RequestCount: 0}},
			{Key: "neg", Metrics: LLMUsageMetrics{RequestCount: -10}},
			{Key: "min_a", Metrics: LLMUsageMetrics{RequestCount: math.MinInt64}},
			{Key: "min_b", Metrics: LLMUsageMetrics{RequestCount: math.MinInt64}},
		}
		tokens := []string{
			"",
			encodeReportCursor(pagination.Cursor{CreatedAt: strconv.FormatInt(math.MaxInt64, 10), ID: ""}),
			encodeReportCursor(pagination.Cursor{CreatedAt: strconv.FormatInt(math.MaxInt64, 10), ID: "a"}),
			encodeReportCursor(pagination.Cursor{CreatedAt: "100", ID: ""}),
			encodeReportCursor(pagination.Cursor{CreatedAt: "50", ID: "m0"}),
			encodeReportCursor(pagination.Cursor{CreatedAt: "50", ID: "m1"}),
			encodeReportCursor(pagination.Cursor{CreatedAt: "50", ID: "m2"}),
			encodeReportCursor(pagination.Cursor{CreatedAt: "50", ID: "m3"}),
			encodeReportCursor(pagination.Cursor{CreatedAt: "50", ID: "m9"}),
			encodeReportCursor(pagination.Cursor{CreatedAt: "0", ID: ""}),
			encodeReportCursor(pagination.Cursor{CreatedAt: "0", ID: "z0"}),
			encodeReportCursor(pagination.Cursor{CreatedAt: "-10", ID: "neg"}),
			encodeReportCursor(pagination.Cursor{CreatedAt: strconv.FormatInt(math.MinInt64, 10), ID: "min_a"}),
			encodeReportCursor(pagination.Cursor{CreatedAt: strconv.FormatInt(math.MinInt64, 10), ID: "min_b"}),
			encodeReportCursor(pagination.Cursor{CreatedAt: strconv.FormatInt(math.MinInt64, 10), ID: "zzzz"}),
			"not-base64!",
			base64.RawURLEncoding.EncodeToString([]byte(`{"c":"5"}`)),
			encodeReportCursor(pagination.Cursor{CreatedAt: "", ID: "m1"}),
			encodeReportCursor(pagination.Cursor{CreatedAt: "5.5", ID: "m1"}),
			encodeReportCursor(pagination.Cursor{CreatedAt: "9223372036854775808", ID: "m1"}),
		}
		for _, groupBy := range []string{LLMGroupMember, LLMGroupProject, LLMGroupProvider, LLMGroupModel, LLMGroupRouteGroup} {
			for _, pageSize := range []int{0, 1, 2, 3, len(rows), 250} {
				for _, tok := range tokens {
					assertParity(t, rows, groupBy, pageSize, tok)
				}
			}
		}
	})

	t.Run("day_asc_and_full_walk", func(t *testing.T) {
		t.Parallel()
		days := makeSortedLLMDayRows(366)
		tokens := []string{
			"",
			encodeReportCursor(pagination.Cursor{ID: ""}),
			encodeReportCursor(pagination.Cursor{ID: "2025-12-31"}),
			encodeReportCursor(pagination.Cursor{ID: "2026-01-01"}),
			encodeReportCursor(pagination.Cursor{CreatedAt: "ignored-value", ID: "2026-06-15"}),
			encodeReportCursor(pagination.Cursor{ID: "2026-06-15x"}),
			encodeReportCursor(pagination.Cursor{ID: days[len(days)-1].Key}),
			encodeReportCursor(pagination.Cursor{ID: "2099-01-01"}),
			"not-base64!",
			base64.RawURLEncoding.EncodeToString([]byte(`{"c":"1"}`)),
		}
		for _, pageSize := range []int{0, 1, 7, 50, 200, 500} {
			for _, tok := range tokens {
				assertParity(t, days, LLMGroupDay, pageSize, tok)
			}
		}
		for _, pageSize := range []int{1, 13, 50, 200} {
			var collected []LLMUsageReportRow
			token := ""
			for pages := 0; ; pages++ {
				if pages > len(days)+1 {
					t.Fatalf("day pagination did not terminate for pageSize=%d", pageSize)
				}
				assertParity(t, days, LLMGroupDay, pageSize, token)
				page, next, err := paginateLLMRows(days, LLMGroupDay, pageSize, token)
				if err != nil {
					t.Fatal(err)
				}
				collected = append(collected, page...)
				if next == "" {
					break
				}
				token = next
			}
			if !reflect.DeepEqual(collected, days) {
				t.Fatalf("day walk mismatch for pageSize=%d", pageSize)
			}
		}
	})

	t.Run("non_day_full_walk_N1000", func(t *testing.T) {
		t.Parallel()
		rows := makeSortedLLMRows(1000)
		for _, pageSize := range []int{1, 17, 50, 200} {
			var collected []LLMUsageReportRow
			token := ""
			for pages := 0; ; pages++ {
				if pages > len(rows)+1 {
					t.Fatalf("pagination did not terminate for pageSize=%d", pageSize)
				}
				assertParity(t, rows, LLMGroupProvider, pageSize, token)
				page, next, err := paginateLLMRows(rows, LLMGroupProvider, pageSize, token)
				if err != nil {
					t.Fatal(err)
				}
				collected = append(collected, page...)
				if next == "" {
					break
				}
				token = next
			}
			if !reflect.DeepEqual(collected, rows) {
				t.Fatalf("walked %d items for pageSize=%d, want %d", len(collected), pageSize, len(rows))
			}
		}
	})

	t.Run("empty_sets", func(t *testing.T) {
		t.Parallel()
		for _, empty := range [][]LLMUsageReportRow{nil, {}} {
			assertParity(t, empty, LLMGroupProvider, 50, "")
			assertParity(t, empty, LLMGroupProvider, 50, encodeReportCursor(pagination.Cursor{CreatedAt: "10", ID: "k1"}))
			assertParity(t, empty, LLMGroupProvider, 50, encodeReportCursor(pagination.Cursor{CreatedAt: "bad", ID: "k1"}))
			assertParity(t, empty, LLMGroupProvider, 50, "not-base64!")
			assertParity(t, empty, LLMGroupDay, 50, "")
			assertParity(t, empty, LLMGroupDay, 50, encodeReportCursor(pagination.Cursor{ID: "2026-10-20"}))
			assertParity(t, empty, LLMGroupDay, 50, encodeReportCursor(pagination.Cursor{CreatedAt: "ignored", ID: "2026-10-20"}))
		}
	})
}

func TestUsageServiceReport_PaginatesBeforeLabels(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.October, 20, 12, 0, 0, 0, time.UTC)
	day := time.Date(2026, time.October, 20, 0, 0, 0, 0, time.UTC)
	ctx := usageReportsCtx("tnt_1", "usr_admin", authz.TenantAdmin, false)

	const totalKeys = 120
	const pageSize = 15

	buildDB := func(groupBy string) *usageReportsFakeDB {
		db := newRichUsageReportsDB("")
		db.usageRows = make([]sqlc.UsageReportRow, 0, totalKeys*2)
		db.projectLabels = nil
		db.instanceLabels = nil
		db.targetLabels = nil
		db.memberLabels = nil
		for i := range totalKeys {
			key := fmt.Sprintf("%s_%04d", groupBy, i)
			val := float64(((i * 37) % 30)) * 10.5
			db.usageRows = append(db.usageRows,
				sqlc.UsageReportRow{Key: key, Metric: "instance_running_seconds", Total: val},
				sqlc.UsageReportRow{Key: key, Metric: "vcpu_seconds", Total: val * 2},
			)
			if i%10 == 0 {
				continue
			}
			name := fmt.Sprintf("Label %s", key)
			if i%11 == 0 {
				name = ""
			}
			switch groupBy {
			case "project":
				db.projectLabels = append(db.projectLabels, [2]string{key, name})
			case "instance", "custom_image":
				db.instanceLabels = append(db.instanceLabels, [2]string{key, name})
			case "target":
				db.targetLabels = append(db.targetLabels, [2]string{key, name})
			case "member":
				email := key + "@example.com"
				if i%11 == 0 {
					if i%13 == 0 {
						email = ""
					}
				}
				db.memberLabels = append(db.memberLabels, [3]string{key, name, email})
			}
		}
		return db
	}

	for _, groupBy := range []string{"project", "member", "instance", "custom_image", "target", "instance_class", "target_scope"} {
		t.Run(groupBy, func(t *testing.T) {
			t.Parallel()
			for _, mode := range usageReportsStoreModes() {
				t.Run(mode.name, func(t *testing.T) {
					fullDB := buildDB(groupBy)
					fullStore, _ := mode.make(fullDB)
					fullSvc := NewUsageService(fullStore, nil)
					fullRep, err := fullSvc.Report(ctx, UsageReportInput{
						GroupBy: groupBy, From: day, To: day, TZ: "UTC",
					}, now)
					if err != nil {
						t.Fatalf("full Report: %v", err)
					}
					if len(fullRep.Items) != totalKeys {
						t.Fatalf("full len(Items) = %d, want %d", len(fullRep.Items), totalKeys)
					}
					if usageGroupNeedsLabels(groupBy) {
						if len(fullDB.labelIDsCalls) != 1 || len(fullDB.labelIDsCalls[0]) != totalKeys {
							t.Fatalf("unpaginated labelIDsCalls = %d (len=%d), want 1 call with %d keys",
								len(fullDB.labelIDsCalls), len(fullDB.labelIDsCalls[0]), totalKeys)
						}
					}

					var collected []UsageReportRow
					token := ""
					for pageNo := 0; ; pageNo++ {
						if pageNo > totalKeys/pageSize+2 {
							t.Fatal("pagination did not terminate")
						}
						pageDB := buildDB(groupBy)
						pageStore, pageBase := mode.make(pageDB)
						pageSvc := NewUsageService(pageStore, nil)
						rep, err := pageSvc.Report(ctx, UsageReportInput{
							GroupBy: groupBy, From: day, To: day, TZ: "UTC",
							PageSize: pageSize, PageToken: token,
						}, now)
						if err != nil {
							t.Fatalf("page %d: %v", pageNo, err)
						}
						if rep.Totals != fullRep.Totals {
							t.Fatalf("page %d Totals = %+v, want %+v", pageNo, rep.Totals, fullRep.Totals)
						}
						if usageGroupNeedsLabels(groupBy) {
							if len(pageDB.labelIDsCalls) != 1 {
								t.Fatalf("page %d label calls = %d, want 1", pageNo, len(pageDB.labelIDsCalls))
							}
							wantKeys := make([]string, len(rep.Items))
							for i, it := range rep.Items {
								wantKeys[i] = it.Key
							}
							if !reflect.DeepEqual(pageDB.labelIDsCalls[0], wantKeys) {
								t.Fatalf("page %d queried label keys = %v, want exact page keys %v", pageNo, pageDB.labelIDsCalls[0], wantKeys)
							}
							if len(pageDB.labelIDsCalls[0]) > pageSize {
								t.Fatalf("page %d queried %d label keys > pageSize %d", pageNo, len(pageDB.labelIDsCalls[0]), pageSize)
							}
						} else if len(pageDB.labelIDsCalls) != 0 {
							t.Fatalf("page %d unexpected label query for %s", pageNo, groupBy)
						}
						if mode.usesBatch {
							for _, sc := range pageBase.batchScopes {
								if sc.TenantID != "tnt_1" || !sc.ReadOnly {
									t.Fatalf("unexpected scope %+v", sc)
								}
							}
						}
						collected = append(collected, rep.Items...)
						if rep.NextPageToken == "" {
							break
						}
						token = rep.NextPageToken
					}
					if !reflect.DeepEqual(collected, fullRep.Items) {
						t.Fatalf("paginated items differ from full unpaginated report for %s", groupBy)
					}

					last := fullRep.Items[len(fullRep.Items)-1]
					pastEndToken := encodeReportCursor(pagination.Cursor{
						CreatedAt: strconv.FormatFloat(last.Metrics.InstanceRunningSeconds, 'g', -1, 64),
						ID:        last.Key,
					})
					pastDB := buildDB(groupBy)
					pastStore, pastBase := mode.make(pastDB)
					pastRep, err := NewUsageService(pastStore, nil).Report(ctx, UsageReportInput{
						GroupBy: groupBy, From: day, To: day, TZ: "UTC",
						PageSize: pageSize, PageToken: pastEndToken,
					}, now)
					if err != nil {
						t.Fatalf("past-end Report: %v", err)
					}
					if len(pastRep.Items) != 0 || pastRep.NextPageToken != "" {
						t.Fatalf("past-end got items=%d next=%q, want 0 and empty", len(pastRep.Items), pastRep.NextPageToken)
					}
					if pastRep.Totals != fullRep.Totals {
						t.Fatalf("past-end Totals = %+v, want %+v", pastRep.Totals, fullRep.Totals)
					}
					if len(pastDB.labelIDsCalls) != 0 {
						t.Fatalf("past-end issued %d label queries, want 0", len(pastDB.labelIDsCalls))
					}
					if mode.usesBatch && pastBase.rtts.Load() != 1 {
						t.Fatalf("past-end rtts = %d, want 1", pastBase.rtts.Load())
					}

					badDB := buildDB(groupBy)
					badStore, _ := mode.make(badDB)
					if _, err := NewUsageService(badStore, nil).Report(ctx, UsageReportInput{
						GroupBy: groupBy, From: day, To: day, TZ: "UTC",
						PageSize: pageSize, PageToken: "not-base64!",
					}, now); err == nil || errs.From(err).Code != errs.CodeInvalidArgument {
						t.Fatalf("invalid token err = %v, want CodeInvalidArgument", err)
					}
					if len(badDB.labelIDsCalls) != 0 {
						t.Fatalf("invalid token issued %d label queries, want 0", len(badDB.labelIDsCalls))
					}

					csvDB := buildDB(groupBy)
					csvStore, _ := mode.make(csvDB)
					csvData, csvRep, err := NewUsageService(csvStore, nil).ExportCSV(ctx, UsageReportInput{
						GroupBy: groupBy, From: day, To: day, TZ: "UTC",
					}, now)
					if err != nil {
						t.Fatalf("ExportCSV: %v", err)
					}
					if !reflect.DeepEqual(csvRep.Items, fullRep.Items) {
						t.Fatalf("ExportCSV report items mismatch for %s", groupBy)
					}
					records, err := csv.NewReader(bytes.NewReader(csvData)).ReadAll()
					if err != nil {
						t.Fatalf("parse csv: %v", err)
					}
					if len(records) != totalKeys+1 {
						t.Fatalf("csv rows = %d, want %d", len(records), totalKeys+1)
					}
					if records[1][0] != fullRep.Items[0].Key || records[1][1] != fullRep.Items[0].Label {
						t.Fatalf("csv first row = %v, want [%s %s ...]", records[1][:2], fullRep.Items[0].Key, fullRep.Items[0].Label)
					}
				})
			}
		})
	}
}

func TestLLMUsageServiceReport_PaginatesBeforeLabels(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.October, 20, 12, 0, 0, 0, time.UTC)
	day := time.Date(2026, time.October, 20, 0, 0, 0, 0, time.UTC)
	ctx := usageReportsCtx("tnt_1", "usr_admin", authz.TenantAdmin, false)

	const totalKeys = 120
	const pageSize = 15

	buildDB := func(groupBy string) *usageReportsFakeDB {
		db := newRichUsageReportsDB(groupBy)
		db.llmMainRows = make([]sqlc.LLMUsageReportRow, 0, totalKeys*2)
		db.projectLabels = nil
		db.providerLabels = nil
		db.memberLabels = nil
		db.routeGroupLabels = nil
		if groupBy == LLMGroupDay {
			for i := range 30 {
				k := day.AddDate(0, 0, -i).Format(time.DateOnly)
				db.llmMainRows = append(db.llmMainRows, sqlc.LLMUsageReportRow{
					Key: k, CostCurrency: "USD", Estimated: true, CostAmount: "0.50", RequestCount: int64(i + 1),
				})
			}
			return db
		}
		for i := range totalKeys {
			key := fmt.Sprintf("%s_%04d", groupBy, i)
			reqs := int64(((i * 29) % 25) + 1)
			db.llmMainRows = append(db.llmMainRows,
				sqlc.LLMUsageReportRow{
					Key: key, RequestedModel: key, ServedModel: "served-" + key,
					CostCurrency: "USD", Estimated: true, CostAmount: "1.250000",
					RequestCount: reqs, InputTokens: reqs * 100,
				},
			)
			if i%3 == 0 {
				db.llmMainRows = append(db.llmMainRows, sqlc.LLMUsageReportRow{
					Key: key, RequestedModel: key, ServedModel: "served-" + key,
					Subscription: true, RequestCount: 2,
				})
			} else if i%5 == 0 {
				db.llmMainRows = append(db.llmMainRows, sqlc.LLMUsageReportRow{
					Key: key, RequestedModel: key, ServedModel: "served-alt",
					CostCurrency: "EUR", Estimated: true, CostAmount: "0.750000",
					RequestCount: 1,
				})
			}
			if i%10 == 0 {
				continue
			}
			name := fmt.Sprintf("Name %s", key)
			if i%11 == 0 {
				name = ""
			}
			switch groupBy {
			case LLMGroupProject:
				db.projectLabels = append(db.projectLabels, [2]string{key, name})
			case LLMGroupProvider:
				db.providerLabels = append(db.providerLabels, [2]string{key, name})
			case LLMGroupMember:
				db.memberLabels = append(db.memberLabels, [3]string{key, name, key + "@example.com"})
			case LLMGroupRouteGroup:
				db.routeGroupLabels = append(db.routeGroupLabels, [3]string{key, name, "gpt-5"})
			}
		}
		return db
	}

	for _, groupBy := range []string{LLMGroupMember, LLMGroupProject, LLMGroupProvider, LLMGroupRouteGroup, LLMGroupModel, LLMGroupDay} {
		t.Run(groupBy, func(t *testing.T) {
			t.Parallel()
			from := day
			if groupBy == LLMGroupDay {
				from = day.AddDate(0, 0, -29)
			}
			for _, mode := range usageReportsStoreModes() {
				t.Run(mode.name, func(t *testing.T) {
					fullDB := buildDB(groupBy)
					fullStore, _ := mode.make(fullDB)
					fullRep, err := NewLLMUsageService(fullStore, nil).Report(ctx, LLMUsageReportInput{
						GroupBy: groupBy, From: from, To: day, TZ: "UTC",
					}, now)
					if err != nil {
						t.Fatalf("full Report: %v", err)
					}

					var collected []LLMUsageReportRow
					token := ""
					for pageNo := 0; ; pageNo++ {
						if pageNo > len(fullRep.Items)/pageSize+3 {
							t.Fatal("pagination did not terminate")
						}
						pageDB := buildDB(groupBy)
						pageStore, _ := mode.make(pageDB)
						rep, err := NewLLMUsageService(pageStore, nil).Report(ctx, LLMUsageReportInput{
							GroupBy: groupBy, From: from, To: day, TZ: "UTC",
							PageSize: pageSize, PageToken: token,
						}, now)
						if err != nil {
							t.Fatalf("page %d: %v", pageNo, err)
						}
						if rep.Totals != fullRep.Totals {
							t.Fatalf("page %d Totals = %+v, want %+v", pageNo, rep.Totals, fullRep.Totals)
						}
						if !reflect.DeepEqual(rep.TotalCost, fullRep.TotalCost) {
							t.Fatalf("page %d TotalCost = %+v, want %+v", pageNo, rep.TotalCost, fullRep.TotalCost)
						}
						if llmUsageGroupNeedsLabels(groupBy) {
							if len(pageDB.labelIDsCalls) != 1 {
								t.Fatalf("page %d label calls = %d, want 1", pageNo, len(pageDB.labelIDsCalls))
							}
							wantKeys := make([]string, len(rep.Items))
							for i, it := range rep.Items {
								wantKeys[i] = it.Key
							}
							if !reflect.DeepEqual(pageDB.labelIDsCalls[0], wantKeys) {
								t.Fatalf("page %d queried label keys = %v, want %v", pageNo, pageDB.labelIDsCalls[0], wantKeys)
							}
						} else if len(pageDB.labelIDsCalls) != 0 {
							t.Fatalf("page %d unexpected label query for %s", pageNo, groupBy)
						}
						collected = append(collected, rep.Items...)
						if rep.NextPageToken == "" {
							break
						}
						token = rep.NextPageToken
					}
					if !reflect.DeepEqual(collected, fullRep.Items) {
						t.Fatalf("paginated items differ from full report for %s", groupBy)
					}

					last := fullRep.Items[len(fullRep.Items)-1]
					pastCur := pagination.Cursor{ID: last.Key}
					if groupBy != LLMGroupDay {
						pastCur.CreatedAt = strconv.FormatInt(last.Metrics.RequestCount, 10)
					}
					pastDB := buildDB(groupBy)
					pastStore, pastBase := mode.make(pastDB)
					pastRep, err := NewLLMUsageService(pastStore, nil).Report(ctx, LLMUsageReportInput{
						GroupBy: groupBy, From: from, To: day, TZ: "UTC",
						PageSize: pageSize, PageToken: encodeReportCursor(pastCur),
					}, now)
					if err != nil {
						t.Fatalf("past-end Report: %v", err)
					}
					if len(pastRep.Items) != 0 || pastRep.NextPageToken != "" {
						t.Fatalf("past-end got items=%d next=%q, want 0 and empty", len(pastRep.Items), pastRep.NextPageToken)
					}
					if pastRep.Totals != fullRep.Totals || !reflect.DeepEqual(pastRep.TotalCost, fullRep.TotalCost) {
						t.Fatalf("past-end totals/totalCost mismatch")
					}
					if len(pastDB.labelIDsCalls) != 0 {
						t.Fatalf("past-end issued %d label queries, want 0", len(pastDB.labelIDsCalls))
					}
					if mode.usesBatch && pastBase.rtts.Load() != 1 {
						t.Fatalf("past-end rtts = %d, want 1", pastBase.rtts.Load())
					}

					badDB := buildDB(groupBy)
					badStore, _ := mode.make(badDB)
					if _, err := NewLLMUsageService(badStore, nil).Report(ctx, LLMUsageReportInput{
						GroupBy: groupBy, From: from, To: day, TZ: "UTC",
						PageSize: pageSize, PageToken: "not-base64!",
					}, now); err == nil || errs.From(err).Code != errs.CodeInvalidArgument {
						t.Fatalf("invalid token err = %v, want CodeInvalidArgument", err)
					}
					if len(badDB.labelIDsCalls) != 0 {
						t.Fatalf("invalid token issued %d label queries, want 0", len(badDB.labelIDsCalls))
					}
				})
			}
		})
	}

	t.Run("provider_with_hourly_paginates_labels_and_preserves_batch_and_hourly", func(t *testing.T) {
		t.Parallel()
		for _, mode := range usageReportsStoreModes() {
			t.Run(mode.name, func(t *testing.T) {
				fullDB := buildDB(LLMGroupProvider)
				fullStore, _ := mode.make(fullDB)
				fullRep, err := NewLLMUsageService(fullStore, nil).Report(ctx, LLMUsageReportInput{
					GroupBy: LLMGroupProvider, Granularity: LLMGranularityHour,
					From: day, To: day, TZ: "UTC",
				}, now)
				if err != nil {
					t.Fatalf("full hourly Report: %v", err)
				}

				pageDB := buildDB(LLMGroupProvider)
				pageStore, pageBase := mode.make(pageDB)
				pageRep, err := NewLLMUsageService(pageStore, nil).Report(ctx, LLMUsageReportInput{
					GroupBy: LLMGroupProvider, Granularity: LLMGranularityHour,
					From: day, To: day, TZ: "UTC", PageSize: pageSize,
				}, now)
				if err != nil {
					t.Fatalf("paged hourly Report: %v", err)
				}
				if len(pageRep.Items) != pageSize || pageRep.NextPageToken == "" {
					t.Fatalf("got items=%d next=%q", len(pageRep.Items), pageRep.NextPageToken)
				}
				if !reflect.DeepEqual(pageRep.Hourly, fullRep.Hourly) {
					t.Fatalf("hourly series mismatch between paged and full report")
				}
				if len(pageDB.labelIDsCalls) != 1 || len(pageDB.labelIDsCalls[0]) != pageSize {
					t.Fatalf("labelIDsCalls = %d (keys=%d), want 1 call with %d keys",
						len(pageDB.labelIDsCalls), len(pageDB.labelIDsCalls[0]), pageSize)
				}
				if mode.usesBatch {
					if pageBase.batchCalls.Load() != 2 || !reflect.DeepEqual(pageBase.batchStepCounts, []int{1, 2}) {
						t.Fatalf("batchCalls=%d steps=%v, want 2 and [1 2]", pageBase.batchCalls.Load(), pageBase.batchStepCounts)
					}
				}

				last := fullRep.Items[len(fullRep.Items)-1]
				pastDB := buildDB(LLMGroupProvider)
				pastStore, pastBase := mode.make(pastDB)
				pastRep, err := NewLLMUsageService(pastStore, nil).Report(ctx, LLMUsageReportInput{
					GroupBy: LLMGroupProvider, Granularity: LLMGranularityHour,
					From: day, To: day, TZ: "UTC", PageSize: pageSize,
					PageToken: encodeReportCursor(pagination.Cursor{
						CreatedAt: strconv.FormatInt(last.Metrics.RequestCount, 10),
						ID:        last.Key,
					}),
				}, now)
				if err != nil {
					t.Fatalf("past-end hourly Report: %v", err)
				}
				if len(pastRep.Items) != 0 || len(pastDB.labelIDsCalls) != 0 {
					t.Fatalf("expected 0 items and 0 label queries, got items=%d labelCalls=%d",
						len(pastRep.Items), len(pastDB.labelIDsCalls))
				}
				if !reflect.DeepEqual(pastRep.Hourly, fullRep.Hourly) {
					t.Fatalf("past-end hourly series mismatch")
				}
				if mode.usesBatch {
					if pastBase.batchCalls.Load() != 2 || !reflect.DeepEqual(pastBase.batchStepCounts, []int{1, 1}) {
						t.Fatalf("past-end hourly batchCalls=%d steps=%v, want 2 and [1 1]",
							pastBase.batchCalls.Load(), pastBase.batchStepCounts)
					}
				}

				badDB := buildDB(LLMGroupProvider)
				badStore, badBase := mode.make(badDB)
				if _, err := NewLLMUsageService(badStore, nil).Report(ctx, LLMUsageReportInput{
					GroupBy: LLMGroupProvider, Granularity: LLMGranularityHour,
					From: day, To: day, TZ: "UTC", PageSize: pageSize, PageToken: "not-base64!",
				}, now); err == nil || errs.From(err).Code != errs.CodeInvalidArgument {
					t.Fatalf("invalid token err = %v, want CodeInvalidArgument", err)
				}
				if !reflect.DeepEqual(badDB.queryLog, []string{"LLMUsageReport:provider"}) {
					t.Fatalf("invalid token queryLog = %v, want only main query", badDB.queryLog)
				}
				if mode.usesBatch && badBase.batchCalls.Load() != 1 {
					t.Fatalf("invalid token batchCalls = %d, want 1", badBase.batchCalls.Load())
				}
			})
		}
	})

	t.Run("export_csv_unpaginated_all_labels", func(t *testing.T) {
		t.Parallel()
		db := buildDB(LLMGroupProvider)
		st, _ := usageReportsStoreModes()[0].make(db)
		svc := NewLLMUsageService(st, nil)
		svc.SetAudit(nil)
		data, rep, err := svc.ExportCSV(ctx, LLMUsageReportInput{
			GroupBy: LLMGroupProvider, From: day, To: day, TZ: "UTC",
		}, now)
		if err != nil {
			t.Fatalf("ExportCSV: %v", err)
		}
		if len(rep.Items) != totalKeys {
			t.Fatalf("len(Items) = %d, want %d", len(rep.Items), totalKeys)
		}
		if len(db.labelIDsCalls) != 1 || len(db.labelIDsCalls[0]) != totalKeys {
			t.Fatalf("ExportCSV label calls = %d (keys=%d), want 1 call with %d keys",
				len(db.labelIDsCalls), len(db.labelIDsCalls[0]), totalKeys)
		}
		records, err := csv.NewReader(bytes.NewReader(data)).ReadAll()
		if err != nil {
			t.Fatalf("parse csv: %v", err)
		}
		if len(records) != totalKeys+1 {
			t.Fatalf("csv rows = %d, want %d", len(records), totalKeys+1)
		}
		if records[1][0] != rep.Items[0].Key || records[1][1] != rep.Items[0].Label {
			t.Fatalf("csv first row = %v, want [%s %s]", records[1][:2], rep.Items[0].Key, rep.Items[0].Label)
		}
	})

	t.Run("off_page_invalid_cost_fails_page1_before_pagination", func(t *testing.T) {
		t.Parallel()
		db := newRichUsageReportsDB(LLMGroupProvider)
		db.llmMainRows = []sqlc.LLMUsageReportRow{
			{Key: "prv_page1", CostCurrency: "USD", Estimated: true, CostAmount: "1.00", RequestCount: 100},
			{Key: "prv_page2_bad", CostCurrency: "USD", Estimated: true, CostAmount: "not-a-number", RequestCount: 1},
		}
		st, _ := usageReportsStoreModes()[0].make(db)
		svc := NewLLMUsageService(st, nil)
		if _, err := svc.Report(ctx, LLMUsageReportInput{
			GroupBy: LLMGroupProvider, From: day, To: day, TZ: "UTC", PageSize: 1,
		}, now); err == nil || !strings.Contains(err.Error(), "not-a-number") {
			t.Fatalf("page 1 with invalid page 2 cost err = %v, want cost parse error", err)
		}
		if _, err := svc.Report(ctx, LLMUsageReportInput{
			GroupBy: LLMGroupProvider, From: day, To: day, TZ: "UTC", PageSize: 1, PageToken: "not-base64!",
		}, now); err == nil || !strings.Contains(err.Error(), "not-a-number") {
			t.Fatalf("invalid cost must take precedence over invalid page_token; got err = %v", err)
		}
	})

	t.Run("export_csv_multi_currency_fixed_values", func(t *testing.T) {
		t.Parallel()
		db := newRichUsageReportsDB(LLMGroupProvider)
		db.providerLabels = [][2]string{{"prv_alpha", "Alpha Provider"}, {"prv_beta", "Beta Provider"}}
		db.llmMainRows = []sqlc.LLMUsageReportRow{
			{Key: "prv_alpha", CostCurrency: "USD", Estimated: true, CostAmount: "1.0000000000004", RequestCount: 5, InputTokens: 500},
			{Key: "prv_alpha", CostCurrency: "USD", Estimated: true, CostAmount: "0.2500000000003", RequestCount: 3, InputTokens: 300},
			{Key: "prv_alpha", CostCurrency: "EUR", Estimated: true, CostAmount: "2.500000", RequestCount: 2, InputTokens: 200},
			{Key: "prv_alpha", Subscription: true, RequestCount: 4},
			{Key: "prv_beta", RequestCount: 6},
		}
		st, _ := usageReportsStoreModes()[0].make(db)
		svc := NewLLMUsageService(st, nil)
		svc.SetAudit(nil)
		data, _, err := svc.ExportCSV(ctx, LLMUsageReportInput{
			GroupBy: LLMGroupProvider, From: day, To: day, TZ: "UTC",
		}, now)
		if err != nil {
			t.Fatalf("ExportCSV: %v", err)
		}
		records, err := csv.NewReader(bytes.NewReader(data)).ReadAll()
		if err != nil {
			t.Fatalf("parse csv: %v", err)
		}
		if len(records) != 3 {
			t.Fatalf("csv rows = %d, want 3 (header + 2 rows)", len(records))
		}
		header := records[0]
		col := func(name string) int {
			idx := slices.Index(header, name)
			if idx < 0 {
				t.Fatalf("missing csv column %q in %v", name, header)
			}
			return idx
		}
		usdCol, eurCol := col("estimated_cost_USD"), col("estimated_cost_EUR")
		unpricedCol, subCol := col("unpriced_request_count"), col("subscription_request_count")
		rowA, rowB := records[1], records[2]
		if rowA[0] != "prv_alpha" || rowA[1] != "Alpha Provider" ||
			rowA[usdCol] != "1.250000000001" || rowA[eurCol] != "2.5" ||
			rowA[unpricedCol] != "0" || rowA[subCol] != "4" {
			t.Fatalf("unexpected rowA = %v", rowA)
		}
		if rowB[0] != "prv_beta" || rowB[1] != "Beta Provider" ||
			rowB[usdCol] != "" || rowB[eurCol] != "" ||
			rowB[unpricedCol] != "6" || rowB[subCol] != "0" {
			t.Fatalf("unexpected rowB = %v", rowB)
		}
	})

	t.Run("usage_report_end_to_end_nan_row_parity", func(t *testing.T) {
		t.Parallel()
		db := newRichUsageReportsDB("")
		db.projectLabels = [][2]string{{"a", "A"}, {"b", "B"}, {"c", "C"}, {"d", "D"}}
		db.usageRows = []sqlc.UsageReportRow{
			{Key: "a", Metric: "instance_running_seconds", Total: 3},
			{Key: "b", Metric: "instance_running_seconds", Total: 2},
			{Key: "c", Metric: "instance_running_seconds", Total: math.NaN()},
			{Key: "d", Metric: "instance_running_seconds", Total: 1},
		}
		st, _ := usageReportsStoreModes()[0].make(db)
		rep, err := NewUsageService(st, nil).Report(ctx, UsageReportInput{
			GroupBy: "project", From: day, To: day, TZ: "UTC", PageSize: 2,
			PageToken: encodeReportCursor(pagination.Cursor{CreatedAt: "3", ID: "a"}),
		}, now)
		if err != nil {
			t.Fatalf("UsageService.Report with NaN row: %v", err)
		}
		if len(rep.Items) != 2 || rep.Items[0].Key != "b" || rep.Items[1].Key != "c" {
			t.Fatalf("got keys [%v], want [b c] (must not skip b)", rep.Items)
		}
	})
}
