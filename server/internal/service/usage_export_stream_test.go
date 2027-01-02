package service

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type streamExportAuditEvent struct {
	action string
	params map[string]any
}

type streamExportDB struct {
	usageReportsFakeDB
	auditErr    error
	auditMu     sync.Mutex
	auditEvents []streamExportAuditEvent
	onAudit     func()
}

func (db *streamExportDB) Exec(_ context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	if strings.Contains(query, "-- name: InsertAuditLog ") {
		if db.onAudit != nil {
			db.onAudit()
		}
		if db.auditErr != nil {
			return pgconn.CommandTag{}, db.auditErr
		}
		ev := streamExportAuditEvent{}
		if len(args) >= 8 {
			ev.action, _ = args[7].(string)
		}
		if len(args) >= 11 {
			if raw, ok := args[10].([]byte); ok {
				_ = json.Unmarshal(raw, &ev.params)
			}
		}
		db.auditMu.Lock()
		db.auditEvents = append(db.auditEvents, ev)
		db.auditMu.Unlock()
		return pgconn.NewCommandTag("INSERT 0 1"), nil
	}
	return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec: %s", query)
}

func (db *streamExportDB) audits() []streamExportAuditEvent {
	db.auditMu.Lock()
	defer db.auditMu.Unlock()
	return slices.Clone(db.auditEvents)
}

type streamExportStore struct {
	db *streamExportDB
}

func (s *streamExportStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }
func (s *streamExportStore) WithTx(_ context.Context, fn func(*sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *streamExportStore) WithScope(ctx context.Context, _ store.Scope, fn func(*sqlc.Queries) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return fn(sqlc.New(s.db))
}

func (s *streamExportStore) WithScopeTx(ctx context.Context, _ store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return fn(sqlc.New(s.db), nil)
}

func (s *streamExportStore) WithScopeReadBatch(ctx context.Context, _ store.Scope, steps ...func(*sqlc.Queries) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	q := sqlc.New(s.db)
	for _, step := range steps {
		if err := step(q); err != nil {
			return err
		}
	}
	return nil
}

type trackingWriter struct {
	buf       bytes.Buffer
	bytesAt   atomic.Int64
	flushes   atomic.Int64
	failAfter int64
	writeErr  error
}

func (w *trackingWriter) Write(p []byte) (int, error) {
	if w.failAfter > 0 && w.bytesAt.Load() >= w.failAfter {
		return 0, w.writeErr
	}
	n, err := w.buf.Write(p)
	w.bytesAt.Add(int64(n))
	return n, err
}

func (w *trackingWriter) FlushError() error {
	w.flushes.Add(1)
	return nil
}

func buildUsageStreamDB(groupBy string, totalKeys int) *streamExportDB {
	db := &streamExportDB{
		usageReportsFakeDB: *newRichUsageReportsDB(""),
	}
	db.usageRows = make([]sqlc.UsageReportRow, 0, totalKeys*3)
	db.projectLabels = nil
	db.instanceLabels = nil
	db.targetLabels = nil
	db.memberLabels = nil
	for i := range totalKeys {
		key := fmt.Sprintf("%s_%05d", groupBy, i)
		switch i {
		case 0:
			key = "=HYPERLINK(\"http://evil\")"
		case 1:
			key = "+SUM(A1)"
		}
		runSec := float64((totalKeys-i)%17)*10.25 + 1.5
		db.usageRows = append(db.usageRows,
			sqlc.UsageReportRow{Key: key, Metric: "instance_running_seconds", Total: runSec},
			sqlc.UsageReportRow{Key: key, Metric: "vcpu_seconds", Total: runSec * 2},
			sqlc.UsageReportRow{Key: key, Metric: "image_build_seconds", Total: float64(i % 7)},
		)
		label := fmt.Sprintf("Name %05d", i)
		if i == 0 {
			label = "@cmd|calc"
		}
		switch groupBy {
		case "project":
			db.projectLabels = append(db.projectLabels, [2]string{key, label})
		case "instance", "custom_image":
			db.instanceLabels = append(db.instanceLabels, [2]string{key, label})
		case "target":
			db.targetLabels = append(db.targetLabels, [2]string{key, label})
		case "member":
			db.memberLabels = append(db.memberLabels, [3]string{key, label, fmt.Sprintf("u%d@example.com", i)})
		}
	}
	return db
}

func buildLLMStreamDB(groupBy string, totalKeys int, day time.Time) *streamExportDB {
	db := &streamExportDB{
		usageReportsFakeDB: *newRichUsageReportsDB(groupBy),
	}
	db.llmMainRows = nil
	db.projectLabels = nil
	db.providerLabels = nil
	db.memberLabels = nil
	db.routeGroupLabels = nil
	if groupBy == LLMGroupDay {
		for i := range 5 {
			k := day.AddDate(0, 0, -i*2).Format(time.DateOnly)
			db.llmMainRows = append(db.llmMainRows,
				sqlc.LLMUsageReportRow{
					Key: k, CostCurrency: "USD", Estimated: true, CostAmount: "1.250000",
					RequestCount: int64(i + 2), InputTokens: 500, OutputTokens: 200, LatencyMs: 400, AttemptCount: int64(i + 2),
				},
				sqlc.LLMUsageReportRow{
					Key: k, Subscription: true, RequestCount: 1, WebSearchRequests: 2,
				},
			)
		}
		return db
	}
	for i := range totalKeys {
		key := fmt.Sprintf("%s_%05d", groupBy, i)
		if i == 0 {
			key = "=cmd|calc"
		}
		reqs := int64((totalKeys-i)%23) + 1
		db.llmMainRows = append(db.llmMainRows, sqlc.LLMUsageReportRow{
			Key: key, RequestedModel: key, ServedModel: "served-" + key,
			CostCurrency: "USD", Estimated: true, CostAmount: "1.125000",
			RequestCount: reqs, InputTokens: reqs * 100, OutputTokens: reqs * 50,
			LatencyMs: reqs * 120, AttemptCount: reqs + 1, WebSearchRequests: int64(i % 3),
		})
		if i%4 == 0 {
			db.llmMainRows = append(db.llmMainRows, sqlc.LLMUsageReportRow{
				Key: key, RequestedModel: key, ServedModel: "served-alt",
				CostCurrency: "EUR", Estimated: true, CostAmount: "0.750000",
				RequestCount: 2, LatencyMs: 200, AttemptCount: 2,
			})
		}
		if i%5 == 0 {
			db.llmMainRows = append(db.llmMainRows, sqlc.LLMUsageReportRow{
				Key: key, RequestedModel: key, ServedModel: "served-" + key,
				Subscription: true, RequestCount: 1,
			})
		}
		if i%7 == 0 {
			db.llmMainRows = append(db.llmMainRows, sqlc.LLMUsageReportRow{
				Key: key, RequestedModel: key, ServedModel: "served-" + key,
				RequestCount: 3,
			})
		}
		label := fmt.Sprintf("Lbl %05d", i)
		if i == 0 {
			label = "-formula"
		}
		switch groupBy {
		case LLMGroupProject:
			db.projectLabels = append(db.projectLabels, [2]string{key, label})
		case LLMGroupProvider:
			db.providerLabels = append(db.providerLabels, [2]string{key, label})
		case LLMGroupMember:
			db.memberLabels = append(db.memberLabels, [3]string{key, label, fmt.Sprintf("m%d@example.com", i)})
		case LLMGroupRouteGroup:
			db.routeGroupLabels = append(db.routeGroupLabels, [3]string{key, label, "gpt-5"})
		}
	}
	return db
}

func TestUsageService_StreamExportCSV_ParityAndChunking(t *testing.T) {
	t.Parallel()
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	day := time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC)
	ctx := usageReportsCtx("tnt_1", "usr_admin", authz.TenantAdmin, false)

	for _, tc := range []struct {
		groupBy   string
		totalKeys int
	}{
		{"instance", 1250},
		{"project", 600},
		{"member", 501},
		{"target", 120},
		{"custom_image", 40},
		{"instance_class", 5},
		{"target_scope", 0},
	} {
		t.Run(fmt.Sprintf("%s_n=%d", tc.groupBy, tc.totalKeys), func(t *testing.T) {
			t.Parallel()
			in := UsageReportInput{GroupBy: tc.groupBy, From: day, To: day, TZ: "UTC"}

			bufDB := buildUsageStreamDB(tc.groupBy, tc.totalKeys)
			bufSvc := NewUsageService(&streamExportStore{db: bufDB}, nil)
			bufSvc.SetAudit(audit.NewRecorder(clocktest.New(now)))
			wantCSV, wantRep, err := bufSvc.ExportCSV(ctx, in, now)
			if err != nil {
				t.Fatalf("ExportCSV: %v", err)
			}

			streamDB := buildUsageStreamDB(tc.groupBy, tc.totalKeys)
			tw := &trackingWriter{}
			var bytesWhenAudited int64 = -1
			streamDB.onAudit = func() {
				bytesWhenAudited = tw.bytesAt.Load()
			}
			streamSvc := NewUsageService(&streamExportStore{db: streamDB}, nil)
			streamSvc.SetAudit(audit.NewRecorder(clocktest.New(now)))
			gotRep, err := streamSvc.StreamExportCSV(ctx, in, now, tw)
			if err != nil {
				t.Fatalf("StreamExportCSV: %v", err)
			}
			if bytesWhenAudited != 0 {
				t.Fatalf("audit must execute before any CSV bytes written, bytesWhenAudited=%d", bytesWhenAudited)
			}
			if !bytes.Equal(tw.buf.Bytes(), wantCSV) {
				t.Fatalf("streamed CSV differs from buffered ExportCSV (got %d bytes, want %d bytes)", tw.buf.Len(), len(wantCSV))
			}
			if gotRep.Totals != wantRep.Totals {
				t.Fatalf("Totals = %+v, want %+v", gotRep.Totals, wantRep.Totals)
			}
			audits := streamDB.audits()
			if len(audits) != 1 || audits[0].action != "exportUsageReport" {
				t.Fatalf("audits = %+v, want 1 exportUsageReport", audits)
			}
			if gotRows, _ := audits[0].params["rows"].(float64); int(gotRows) != tc.totalKeys {
				t.Fatalf("audit rows = %v, want %d", audits[0].params["rows"], tc.totalKeys)
			}
			if usageGroupNeedsLabels(tc.groupBy) && tc.totalKeys > 0 {
				totalLabeled := 0
				for _, batch := range streamDB.labelIDsCalls {
					if len(batch) > usageCSVExportChunkSize {
						t.Fatalf("label lookup batch exceeded chunk limit: %d > %d", len(batch), usageCSVExportChunkSize)
					}
					totalLabeled += len(batch)
				}
				if totalLabeled != tc.totalKeys {
					t.Fatalf("total labeled keys = %d, want %d", totalLabeled, tc.totalKeys)
				}
			}
			wantFlushes := int64((tc.totalKeys + usageCSVExportChunkSize - 1) / usageCSVExportChunkSize)
			if wantFlushes < 1 {
				wantFlushes = 1
			}
			if tw.flushes.Load() < wantFlushes {
				t.Fatalf("expected incremental chunk flushes >= %d for %d rows, got %d", wantFlushes, tc.totalKeys, tw.flushes.Load())
			}
		})
	}
}

func TestUsageService_StreamExportCSV_FailClosedBeforeBytes(t *testing.T) {
	t.Parallel()
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	day := time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC)
	ctx := usageReportsCtx("tnt_1", "usr_admin", authz.TenantAdmin, false)

	t.Run("invalid_group_by", func(t *testing.T) {
		db := buildUsageStreamDB("instance", 10)
		svc := NewUsageService(&streamExportStore{db: db}, nil)
		svc.SetAudit(audit.NewRecorder(clocktest.New(now)))
		tw := &trackingWriter{}
		_, err := svc.StreamExportCSV(ctx, UsageReportInput{GroupBy: "bogus", From: day, To: day, TZ: "UTC"}, now, tw)
		if err == nil || errs.From(err).Code != errs.CodeInvalidArgument {
			t.Fatalf("err = %v, want CodeInvalidArgument", err)
		}
		if tw.buf.Len() != 0 || len(db.audits()) != 0 {
			t.Fatalf("wrote %d bytes, audits=%d; want 0/0", tw.buf.Len(), len(db.audits()))
		}
	})

	t.Run("first_chunk_query_failure", func(t *testing.T) {
		db := buildUsageStreamDB("instance", 10)
		db.usageReportErr = errors.New("db query failed")
		svc := NewUsageService(&streamExportStore{db: db}, nil)
		svc.SetAudit(audit.NewRecorder(clocktest.New(now)))
		tw := &trackingWriter{}
		_, err := svc.StreamExportCSV(ctx, UsageReportInput{GroupBy: "instance", From: day, To: day, TZ: "UTC"}, now, tw)
		if !errors.Is(err, db.usageReportErr) {
			t.Fatalf("err = %v, want %v", err, db.usageReportErr)
		}
		if tw.buf.Len() != 0 || len(db.audits()) != 0 {
			t.Fatalf("wrote %d bytes, audits=%d; want 0/0", tw.buf.Len(), len(db.audits()))
		}
	})

	t.Run("audit_failure_fail_closed", func(t *testing.T) {
		db := buildUsageStreamDB("instance", 10)
		db.auditErr = errors.New("audit write denied")
		svc := NewUsageService(&streamExportStore{db: db}, nil)
		svc.SetAudit(audit.NewRecorder(clocktest.New(now)))
		tw := &trackingWriter{}
		_, err := svc.StreamExportCSV(ctx, UsageReportInput{GroupBy: "instance", From: day, To: day, TZ: "UTC"}, now, tw)
		if !errors.Is(err, db.auditErr) {
			t.Fatalf("err = %v, want %v", err, db.auditErr)
		}
		if tw.buf.Len() != 0 {
			t.Fatalf("wrote %d bytes on audit failure, want 0", tw.buf.Len())
		}
	})
}

func TestLLMUsageService_StreamExportCSV_ParityAndFailClosed(t *testing.T) {
	t.Parallel()
	now := time.Date(2027, 1, 10, 12, 0, 0, 0, time.UTC)
	day := time.Date(2027, 1, 10, 0, 0, 0, 0, time.UTC)
	ctx := usageReportsCtx("tnt_1", "usr_admin", authz.TenantAdmin, false)

	for _, tc := range []struct {
		groupBy   string
		totalKeys int
		from      time.Time
	}{
		{LLMGroupMember, 1150, day},
		{LLMGroupProvider, 505, day},
		{LLMGroupProject, 40, day},
		{LLMGroupModel, 80, day},
		{LLMGroupRouteGroup, 25, day},
		{LLMGroupDay, 10, day.AddDate(0, 0, -9)},
		{LLMGroupProvider, 0, day},
	} {
		t.Run(fmt.Sprintf("%s_n=%d", tc.groupBy, tc.totalKeys), func(t *testing.T) {
			t.Parallel()
			in := LLMUsageReportInput{GroupBy: tc.groupBy, From: tc.from, To: day, TZ: "UTC"}

			bufDB := buildLLMStreamDB(tc.groupBy, tc.totalKeys, day)
			bufSvc := NewLLMUsageService(&streamExportStore{db: bufDB}, nil)
			bufSvc.SetAudit(audit.NewRecorder(clocktest.New(now)))
			wantCSV, _, err := bufSvc.ExportCSV(ctx, in, now)
			if err != nil {
				t.Fatalf("ExportCSV: %v", err)
			}

			streamDB := buildLLMStreamDB(tc.groupBy, tc.totalKeys, day)
			tw := &trackingWriter{}
			var bytesWhenAudited int64 = -1
			streamDB.onAudit = func() {
				bytesWhenAudited = tw.bytesAt.Load()
			}
			streamSvc := NewLLMUsageService(&streamExportStore{db: streamDB}, nil)
			streamSvc.SetAudit(audit.NewRecorder(clocktest.New(now)))
			_, err = streamSvc.StreamExportCSV(ctx, in, now, tw)
			if err != nil {
				t.Fatalf("StreamExportCSV: %v", err)
			}
			if bytesWhenAudited != 0 {
				t.Fatalf("audit must execute before any CSV bytes written, bytesWhenAudited=%d", bytesWhenAudited)
			}
			if !bytes.Equal(tw.buf.Bytes(), wantCSV) {
				gotRecs, _ := csv.NewReader(bytes.NewReader(tw.buf.Bytes())).ReadAll()
				wantRecs, _ := csv.NewReader(bytes.NewReader(wantCSV)).ReadAll()
				t.Fatalf("streamed LLM CSV differs from buffered ExportCSV (got %d rows/%d bytes, want %d rows/%d bytes)",
					len(gotRecs), tw.buf.Len(), len(wantRecs), len(wantCSV))
			}
			if llmUsageGroupNeedsLabels(tc.groupBy) && tc.totalKeys > 0 {
				for _, batch := range streamDB.labelIDsCalls {
					if len(batch) > usageCSVExportChunkSize {
						t.Fatalf("LLM label batch exceeded chunk limit: %d > %d", len(batch), usageCSVExportChunkSize)
					}
				}
			}
		})
	}

	t.Run("audit_failure_writes_zero_bytes", func(t *testing.T) {
		db := buildLLMStreamDB(LLMGroupProvider, 20, day)
		db.auditErr = errors.New("audit down")
		svc := NewLLMUsageService(&streamExportStore{db: db}, nil)
		svc.SetAudit(audit.NewRecorder(clocktest.New(now)))
		tw := &trackingWriter{}
		_, err := svc.StreamExportCSV(ctx, LLMUsageReportInput{GroupBy: LLMGroupProvider, From: day, To: day, TZ: "UTC"}, now, tw)
		if !errors.Is(err, db.auditErr) {
			t.Fatalf("err = %v, want %v", err, db.auditErr)
		}
		if tw.buf.Len() != 0 {
			t.Fatalf("wrote %d bytes on audit failure, want 0", tw.buf.Len())
		}
	})
}

type prePivotedUsageBenchDB struct {
	pages  map[string][]sqlc.UsageReportPageRow
	labels map[string]string
}

func (db *prePivotedUsageBenchDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}

func (db *prePivotedUsageBenchDB) QueryRow(context.Context, string, ...any) pgx.Row {
	return usageReportsErrorRow{err: errors.New("unexpected QueryRow")}
}

func (db *prePivotedUsageBenchDB) Query(_ context.Context, query string, args ...any) (pgx.Rows, error) {
	switch {
	case strings.Contains(query, "-- name: UsageReportPage :many"):
		afterKey, _ := args[7].(pgtype.Text)
		key := ""
		if afterKey.Valid {
			key = afterKey.String
		}
		return &usageReportsUsagePageRows{rows: db.pages[key]}, nil
	case strings.Contains(query, "-- name: UsageInstanceLabels :many"):
		ids := args[1].([]string)
		matched := make([][2]string, 0, len(ids))
		for _, id := range ids {
			if name, ok := db.labels[id]; ok {
				matched = append(matched, [2]string{id, name})
			}
		}
		return &usageReportsIDNameRows{rows: matched}, nil
	default:
		return nil, fmt.Errorf("unexpected Query: %s", query)
	}
}

func BenchmarkUsageExportCSV_BufferedVsStreaming(b *testing.B) {
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	day := time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC)
	ctx := usageReportsCtx("tnt_1", "usr_admin", authz.TenantAdmin, false)
	const nKeys = 10000

	sorted := makeSortedUsageRows(nKeys)
	allRows := make([]sqlc.UsageReportPageRow, nKeys)
	labels := make(map[string]string, nKeys)
	for i, r := range sorted {
		labels[r.Key] = "Instance " + r.Key
		allRows[i] = sqlc.UsageReportPageRow{
			HasItem:                     true,
			Key:                         r.Key,
			InstanceRunningSeconds:      r.Metrics.InstanceRunningSeconds,
			VcpuSeconds:                 r.Metrics.VCPUSeconds,
			TotalInstanceRunningSeconds: 100000,
			TotalGroups:                 nKeys,
		}
	}
	pages := make(map[string][]sqlc.UsageReportPageRow, nKeys/usageCSVExportChunkSize+2)
	pages[""] = allRows[:min(usageCSVExportChunkSize+1, nKeys)]
	for off := usageCSVExportChunkSize; off < nKeys; off += usageCSVExportChunkSize {
		prevKey := allRows[off-1].Key
		end := min(off+usageCSVExportChunkSize+1, nKeys)
		pages[prevKey] = allRows[off:end]
	}

	b.Run("Buffered_ExportCSV_N10000", func(b *testing.B) {
		unpaged := map[string][]sqlc.UsageReportPageRow{"": allRows}
		db := &prePivotedUsageBenchDB{pages: unpaged, labels: labels}
		svc := NewUsageService(&prePivotedBenchStore{db: db}, nil)
		in := UsageReportInput{GroupBy: "instance", From: day, To: day, TZ: "UTC"}
		runtime.GC()
		var baseMS runtime.MemStats
		runtime.ReadMemStats(&baseMS)
		var peakLive uint64
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			data, _, err := svc.ExportCSV(ctx, in, now)
			if err != nil {
				b.Fatal(err)
			}
			if uint64(len(data)) > peakLive {
				peakLive = uint64(len(data))
			}
			if len(data) == 0 {
				b.Fatal("empty csv")
			}
		}
		b.StopTimer()
		runtime.GC()
		data, _, err := svc.ExportCSV(ctx, in, now)
		if err != nil {
			b.Fatal(err)
		}
		runtime.GC()
		var afterMS runtime.MemStats
		runtime.ReadMemStats(&afterMS)
		var retained uint64
		if afterMS.HeapAlloc > baseMS.HeapAlloc {
			retained = afterMS.HeapAlloc - baseMS.HeapAlloc
		}
		if dataLen := uint64(len(data)); retained < dataLen {
			retained = dataLen
		}
		runtime.KeepAlive(data)
		b.ReportMetric(float64(retained)/1024, "retained_heap_KiB")
		b.ReportMetric(float64(peakLive)/1024, "buffered_csv_KiB")
	})

	b.Run("Streaming_StreamExportCSV_N10000", func(b *testing.B) {
		db := &prePivotedUsageBenchDB{pages: pages, labels: labels}
		svc := NewUsageService(&prePivotedBenchStore{db: db}, nil)
		in := UsageReportInput{GroupBy: "instance", From: day, To: day, TZ: "UTC"}
		runtime.GC()
		var baseMS runtime.MemStats
		runtime.ReadMemStats(&baseMS)
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			if _, err := svc.StreamExportCSV(ctx, in, now, io.Discard); err != nil {
				b.Fatal(err)
			}
		}
		b.StopTimer()
		var peakChunkBuf int64
		probe := &peakBufferProbeWriter{}
		if _, err := svc.StreamExportCSV(ctx, in, now, probe); err != nil {
			b.Fatal(err)
		}
		peakChunkBuf = probe.maxWrite
		runtime.GC()
		var afterMS runtime.MemStats
		runtime.ReadMemStats(&afterMS)
		var retained uint64
		if afterMS.HeapAlloc > baseMS.HeapAlloc {
			retained = afterMS.HeapAlloc - baseMS.HeapAlloc
		}
		b.ReportMetric(float64(retained)/1024, "retained_heap_KiB")
		b.ReportMetric(float64(peakChunkBuf)/1024, "max_write_KiB")
	})
}

type peakBufferProbeWriter struct {
	maxWrite int64
}

func (w *peakBufferProbeWriter) Write(p []byte) (int, error) {
	if int64(len(p)) > w.maxWrite {
		w.maxWrite = int64(len(p))
	}
	return len(p), nil
}

func TestUsageService_StreamExportCSV_BoundedMemory(t *testing.T) {
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	day := time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC)
	ctx := usageReportsCtx("tnt_1", "usr_admin", authz.TenantAdmin, false)
	const nKeys = 50000

	sorted := makeSortedUsageRows(nKeys)
	allRows := make([]sqlc.UsageReportPageRow, nKeys)
	labels := make(map[string]string, nKeys)
	for i, r := range sorted {
		labels[r.Key] = "Instance " + r.Key
		allRows[i] = sqlc.UsageReportPageRow{
			HasItem:                     true,
			Key:                         r.Key,
			InstanceRunningSeconds:      r.Metrics.InstanceRunningSeconds,
			VcpuSeconds:                 r.Metrics.VCPUSeconds,
			TotalInstanceRunningSeconds: 500000,
			TotalGroups:                 nKeys,
		}
	}
	pages := make(map[string][]sqlc.UsageReportPageRow, nKeys/usageCSVExportChunkSize+2)
	pages[""] = allRows[:min(usageCSVExportChunkSize+1, nKeys)]
	for off := usageCSVExportChunkSize; off < nKeys; off += usageCSVExportChunkSize {
		prevKey := allRows[off-1].Key
		end := min(off+usageCSVExportChunkSize+1, nKeys)
		pages[prevKey] = allRows[off:end]
	}

	unpagedDB := &prePivotedUsageBenchDB{pages: map[string][]sqlc.UsageReportPageRow{"": allRows}, labels: labels}
	bufSvc := NewUsageService(&prePivotedBenchStore{db: unpagedDB}, nil)
	bufData, _, err := bufSvc.ExportCSV(ctx, UsageReportInput{GroupBy: "instance", From: day, To: day, TZ: "UTC"}, now)
	if err != nil {
		t.Fatalf("ExportCSV: %v", err)
	}

	streamDB := &prePivotedUsageBenchDB{pages: pages, labels: labels}
	streamSvc := NewUsageService(&prePivotedBenchStore{db: streamDB}, nil)
	probe := &peakBufferProbeWriter{}
	var streamBytes int64
	if _, err := streamSvc.StreamExportCSV(ctx, UsageReportInput{GroupBy: "instance", From: day, To: day, TZ: "UTC"}, now, &countingWriter{w: probe, n: &streamBytes}); err != nil {
		t.Fatalf("StreamExportCSV: %v", err)
	}
	if streamBytes != int64(len(bufData)) {
		t.Fatalf("stream bytes = %d, buffered len = %d", streamBytes, len(bufData))
	}
	if probe.maxWrite > 64*1024 {
		t.Fatalf("streaming write chunk = %d bytes, want <= 64 KiB (buffered total = %d bytes)", probe.maxWrite, len(bufData))
	}
	t.Logf("N=%d CSV export: buffered_bytes=%d (%.1f KiB) vs streaming_max_chunk_write=%d (%.1f KiB, %.1fx peak buffer reduction)",
		nKeys, len(bufData), float64(len(bufData))/1024, probe.maxWrite, float64(probe.maxWrite)/1024, float64(len(bufData))/float64(max(int64(1), probe.maxWrite)))
}

type prePivotedLLMUsageBenchDB struct {
	legacyRows []sqlc.LLMUsageReportRow
	pages      map[string][]sqlc.LLMUsageReportExportPageRow
	labels     map[string]string
}

func (db *prePivotedLLMUsageBenchDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}

func (db *prePivotedLLMUsageBenchDB) QueryRow(context.Context, string, ...any) pgx.Row {
	return usageReportsErrorRow{err: errors.New("unexpected QueryRow")}
}

func (db *prePivotedLLMUsageBenchDB) Query(_ context.Context, query string, args ...any) (pgx.Rows, error) {
	switch {
	case strings.Contains(query, "-- name: LLMUsageReportExportPage :many"):
		afterKey, _ := args[8].(pgtype.Text)
		key := ""
		if afterKey.Valid {
			key = afterKey.String
		}
		return &usageReportsLLMExportPageRows{rows: db.pages[key]}, nil
	case strings.Contains(query, "-- name: LLMUsageReport :many"):
		return &usageReportsLLMReportRows{rows: db.legacyRows}, nil
	case strings.Contains(query, "-- name: LLMUsageProviderLabels :many"):
		ids := args[1].([]string)
		matched := make([][2]string, 0, len(ids))
		for _, id := range ids {
			if name, ok := db.labels[id]; ok {
				matched = append(matched, [2]string{id, name})
			}
		}
		return &usageReportsIDNameRows{rows: matched}, nil
	default:
		return nil, fmt.Errorf("unexpected Query: %s", query)
	}
}

func BenchmarkLLMUsageExportCSV_BufferedVsStreaming(b *testing.B) {
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	day := time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC)
	ctx := usageReportsCtx("tnt_1", "usr_admin", authz.TenantAdmin, false)
	const nKeys = 10000

	sorted := makeSortedLLMRows(nKeys)
	legacyRows := make([]sqlc.LLMUsageReportRow, nKeys)
	allPages := make([]sqlc.LLMUsageReportExportPageRow, nKeys)
	labels := make(map[string]string, nKeys)
	for i, r := range sorted {
		labels[r.Key] = "Provider " + r.Key
		legacyRows[i] = sqlc.LLMUsageReportRow{
			Key:          r.Key,
			CostCurrency: "USD",
			Estimated:    true,
			CostAmount:   "1.250000",
			RequestCount: r.Metrics.RequestCount,
			InputTokens:  r.Metrics.InputTokens,
		}
		allPages[i] = sqlc.LLMUsageReportExportPageRow{
			HasItem:        true,
			Key:            r.Key,
			RequestCount:   r.Metrics.RequestCount,
			InputTokens:    r.Metrics.InputTokens,
			EstimatedCosts: []byte(`{"USD":"1.250000"}`),
			TotalGroups:    nKeys,
			Currencies:     []string{"USD"},
		}
	}
	pages := make(map[string][]sqlc.LLMUsageReportExportPageRow, nKeys/usageCSVExportChunkSize+2)
	pages[""] = allPages[:min(usageCSVExportChunkSize+1, nKeys)]
	for off := usageCSVExportChunkSize; off < nKeys; off += usageCSVExportChunkSize {
		prevKey := allPages[off-1].Key
		end := min(off+usageCSVExportChunkSize+1, nKeys)
		pages[prevKey] = allPages[off:end]
	}

	b.Run("Buffered_ExportCSV_N10000", func(b *testing.B) {
		db := &prePivotedLLMUsageBenchDB{legacyRows: legacyRows, labels: labels}
		svc := NewLLMUsageService(&prePivotedBenchStore{db: db}, nil)
		in := LLMUsageReportInput{GroupBy: LLMGroupProvider, From: day, To: day, TZ: "UTC"}
		b.ReportAllocs()
		b.ResetTimer()
		var bufLen int
		for range b.N {
			data, _, err := svc.ExportCSV(ctx, in, now)
			if err != nil {
				b.Fatal(err)
			}
			bufLen = len(data)
		}
		b.ReportMetric(float64(bufLen)/1024, "buffered_csv_KiB")
	})

	b.Run("Streaming_StreamExportCSV_N10000", func(b *testing.B) {
		db := &prePivotedLLMUsageBenchDB{pages: pages, labels: labels}
		svc := NewLLMUsageService(&prePivotedBenchStore{db: db}, nil)
		in := LLMUsageReportInput{GroupBy: LLMGroupProvider, From: day, To: day, TZ: "UTC"}
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			if _, err := svc.StreamExportCSV(ctx, in, now, io.Discard); err != nil {
				b.Fatal(err)
			}
		}
		b.StopTimer()
		probe := &peakBufferProbeWriter{}
		if _, err := svc.StreamExportCSV(ctx, in, now, probe); err != nil {
			b.Fatal(err)
		}
		b.ReportMetric(float64(probe.maxWrite)/1024, "max_write_KiB")
	})
}

type countingWriter struct {
	w io.Writer
	n *int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	*c.n += int64(n)
	return n, err
}

type prePivotedBenchStore struct {
	db sqlc.DBTX
}

func (s *prePivotedBenchStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }
func (s *prePivotedBenchStore) WithTx(_ context.Context, fn func(*sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *prePivotedBenchStore) WithScope(_ context.Context, _ store.Scope, fn func(*sqlc.Queries) error) error {
	return fn(sqlc.New(s.db))
}

func (s *prePivotedBenchStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	return fn(sqlc.New(s.db), nil)
}

func (s *prePivotedBenchStore) WithScopeReadBatch(_ context.Context, _ store.Scope, steps ...func(*sqlc.Queries) error) error {
	q := sqlc.New(s.db)
	for _, step := range steps {
		if err := step(q); err != nil {
			return err
		}
	}
	return nil
}
