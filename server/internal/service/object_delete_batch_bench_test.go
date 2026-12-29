package service

import (
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/agentartifact"
	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/objectstore"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type svcMockS3DeleteReq struct {
	XMLName xml.Name `xml:"Delete"`
	Objects []struct {
		Key string `xml:"Key"`
	} `xml:"Object"`
}

type svcMockS3DeleteResp struct {
	XMLName xml.Name             `xml:"DeleteResult"`
	Deleted []svcMockS3Deleted   `xml:"Deleted"`
	Errors  []svcMockS3DeleteErr `xml:"Error"`
}

type svcMockS3Deleted struct {
	Key string `xml:"Key"`
}

type svcMockS3DeleteErr struct {
	Key     string `xml:"Key"`
	Code    string `xml:"Code"`
	Message string `xml:"Message"`
}

type svcMockS3ListResp struct {
	XMLName               xml.Name          `xml:"ListBucketResult"`
	Name                  string            `xml:"Name"`
	Prefix                string            `xml:"Prefix"`
	KeyCount              int               `xml:"KeyCount"`
	MaxKeys               int               `xml:"MaxKeys"`
	IsTruncated           bool              `xml:"IsTruncated"`
	NextContinuationToken string            `xml:"NextContinuationToken,omitempty"`
	Contents              []svcMockS3Object `xml:"Contents"`
}

type svcMockS3Object struct {
	Key          string `xml:"Key"`
	LastModified string `xml:"LastModified"`
	ETag         string `xml:"ETag"`
	Size         int64  `xml:"Size"`
}

type svcMockS3ErrorXML struct {
	XMLName xml.Name `xml:"Error"`
	Code    string   `xml:"Code"`
	Message string   `xml:"Message"`
	Key     string   `xml:"Key,omitempty"`
}

type svcMockS3 struct {
	srv              *httptest.Server
	listKeys         []string
	lastModified     time.Time
	rtt              time.Duration
	deleteRTT        time.Duration
	failKeys         map[string]string
	batchHTTPStatus  int
	batchErrorCode   string
	rawDeleteBody    string
	totalReqs        atomic.Int64
	deleteHTTPReqs   atomic.Int64
	singleDeleteReqs atomic.Int64
	batchDeleteReqs  atomic.Int64
}

func newSvcMockS3(listKeys []string, lastModified time.Time, rtt time.Duration, failKeys map[string]string) *svcMockS3 {
	sorted := slices.Clone(listKeys)
	slices.Sort(sorted)
	m := &svcMockS3{
		listKeys:     sorted,
		lastModified: lastModified,
		rtt:          rtt,
		failKeys:     failKeys,
	}
	m.srv = httptest.NewServer(http.HandlerFunc(m.handle))
	return m
}

func (m *svcMockS3) close() { m.srv.Close() }

func (m *svcMockS3) store(tb testing.TB) *objectstore.Store {
	tb.Helper()
	st, err := objectstore.New(objectstore.Config{
		Endpoint:        strings.TrimPrefix(m.srv.URL, "http://"),
		Secure:          false,
		Region:          "us-east-1",
		Bucket:          "bench-bucket",
		AccessKey:       "ak",
		SecretKey:       "sk",
		AddressingStyle: objectstore.AddressingPath,
		PresignTTL:      5 * time.Minute,
	})
	if err != nil {
		tb.Fatalf("objectstore.New: %v", err)
	}
	return st
}

func (m *svcMockS3) handle(w http.ResponseWriter, r *http.Request) {
	m.totalReqs.Add(1)
	if m.rtt > 0 {
		select {
		case <-time.After(m.rtt):
		case <-r.Context().Done():
			return
		}
	}
	switch {
	case r.Method == http.MethodGet:
		prefix := r.URL.Query().Get("prefix")
		start := 0
		if tok := r.URL.Query().Get("continuation-token"); tok != "" {
			if n, err := strconv.Atoi(tok); err == nil && n >= 0 {
				start = n
			}
		}
		const pageSize = 1000
		var matched []string
		for _, k := range m.listKeys {
			if strings.HasPrefix(k, prefix) {
				matched = append(matched, k)
			}
		}
		end := min(start+pageSize, len(matched))
		page := matched[start:end]
		resp := svcMockS3ListResp{
			Name:        "bench-bucket",
			Prefix:      prefix,
			KeyCount:    len(page),
			MaxKeys:     pageSize,
			IsTruncated: end < len(matched),
			Contents:    make([]svcMockS3Object, len(page)),
		}
		if resp.IsTruncated {
			resp.NextContinuationToken = strconv.Itoa(end)
		}
		lm := m.lastModified.UTC().Format(time.RFC3339)
		for i, k := range page {
			resp.Contents[i] = svcMockS3Object{
				Key:          k,
				LastModified: lm,
				ETag:         `"etag"`,
				Size:         1024,
			}
		}
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusOK)
		_ = xml.NewEncoder(w).Encode(resp)

	case r.Method == http.MethodPost && r.URL.Query().Has("delete"):
		m.deleteHTTPReqs.Add(1)
		m.batchDeleteReqs.Add(1)
		if m.deleteRTT > 0 {
			select {
			case <-time.After(m.deleteRTT):
			case <-r.Context().Done():
				return
			}
		}
		if m.batchHTTPStatus != 0 {
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(m.batchHTTPStatus)
			code := m.batchErrorCode
			if code == "" {
				code = "InternalError"
			}
			_ = xml.NewEncoder(w).Encode(svcMockS3ErrorXML{Code: code, Message: "forced error"})
			return
		}
		if m.rawDeleteBody != "" {
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, m.rawDeleteBody)
			return
		}
		var req svcMockS3DeleteReq
		if err := xml.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		resp := svcMockS3DeleteResp{
			Deleted: make([]svcMockS3Deleted, 0, len(req.Objects)),
		}
		for _, o := range req.Objects {
			if code, fail := m.failKeys[o.Key]; fail {
				resp.Errors = append(resp.Errors, svcMockS3DeleteErr{Key: o.Key, Code: code, Message: "injected"})
				continue
			}
			resp.Deleted = append(resp.Deleted, svcMockS3Deleted{Key: o.Key})
		}
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusOK)
		_ = xml.NewEncoder(w).Encode(resp)

	case r.Method == http.MethodDelete:
		m.deleteHTTPReqs.Add(1)
		m.singleDeleteReqs.Add(1)
		trimmed := strings.TrimPrefix(r.URL.Path, "/")
		_, key, _ := strings.Cut(trimmed, "/")
		if code, fail := m.failKeys[key]; fail {
			if code == "NoSuchKey" {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusForbidden)
			_ = xml.NewEncoder(w).Encode(svcMockS3ErrorXML{Code: code, Message: "injected", Key: key})
			return
		}
		if m.batchHTTPStatus != 0 {
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(m.batchHTTPStatus)
			code := m.batchErrorCode
			if code == "" {
				code = "InternalError"
			}
			_ = xml.NewEncoder(w).Encode(svcMockS3ErrorXML{Code: code, Message: "forced error", Key: key})
			return
		}
		w.WriteHeader(http.StatusNoContent)

	default:
		w.WriteHeader(http.StatusNotImplemented)
	}
}

type benchArtifactGCStore struct {
	Store
	q *sqlc.Queries
}

func (s benchArtifactGCStore) Queries() *sqlc.Queries { return s.q }
func (s benchArtifactGCStore) WithTx(_ context.Context, fn func(*sqlc.Queries) error) error {
	return fn(s.q)
}

func BenchmarkServiceObjectDeletePaths(b *testing.B) {
	const (
		tenantID = "tnt_01h00000000000000000000001"
		instID   = "ins_01bench"
		snapID   = "snp_01bench"
	)
	osScope, err := objectstore.TenantScope(tenantID)
	if err != nil {
		b.Fatal(err)
	}
	now := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)

	b.Run("SnapshotRemove_N500_0ms", func(b *testing.B) {
		benchSnapshotRemove(b, tenantID, instID, snapID, osScope, now, 500, 0)
	})
	b.Run("SnapshotRemove_N500_5ms", func(b *testing.B) {
		benchSnapshotRemove(b, tenantID, instID, snapID, osScope, now, 500, 5*time.Millisecond)
	})
	b.Run("SnapshotCollectPacks_N500_0ms", func(b *testing.B) {
		benchSnapshotCollectPacks(b, tenantID, instID, osScope, 500, 0, nil)
	})
	b.Run("SnapshotCollectPacks_N500_5ms", func(b *testing.B) {
		benchSnapshotCollectPacks(b, tenantID, instID, osScope, 500, 5*time.Millisecond, nil)
	})
	b.Run("SnapshotCollectPacks_PartialErr_N200_5ms", func(b *testing.B) {
		k3, _ := osScope.Key("instances", instID, "packs", "pck_00003.pack")
		k99, _ := osScope.Key("instances", instID, "packs", "pck_00099.pack")
		benchSnapshotCollectPacks(b, tenantID, instID, osScope, 200, 5*time.Millisecond, map[string]string{
			k3:  "AccessDenied",
			k99: "AccessDenied",
		})
	})
	b.Run("SnapshotStorageDeleteKeys_N500_5ms", func(b *testing.B) {
		keys := make([]string, 500)
		for i := range 500 {
			k, _ := osScope.Key("instances", instID, "packs", fmt.Sprintf("pck_%05d.pack", i))
			keys[i] = k
		}
		srv := newSvcMockS3(keys, now, 5*time.Millisecond, nil)
		defer srv.close()
		st := NewSnapshotStorage(srv.store(b), nil)
		ctx := context.Background()

		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			if err := st.DeleteKeys(ctx, tenantID, keys); err != nil {
				b.Fatal(err)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(srv.deleteHTTPReqs.Load())/float64(b.N), "del_http_reqs/op")
	})
	b.Run("TenantDeletionPurge_N500_0ms", func(b *testing.B) {
		benchTenantDeletionPurge(b, tenantID, osScope, now, 500, 0)
	})
	b.Run("TenantDeletionPurge_N500_5ms", func(b *testing.B) {
		benchTenantDeletionPurge(b, tenantID, osScope, now, 500, 5*time.Millisecond)
	})
	b.Run("AgentArtifactGC_N200_5ms", func(b *testing.B) {
		benchAgentArtifactGC(b, now, 200, 5*time.Millisecond)
	})
}

func benchSnapshotRemove(b *testing.B, tenantID, instID, snapID string, osScope objectstore.Scope, now time.Time, n int, rtt time.Duration) {
	b.Helper()
	snapPrefix, err := osScope.Key("instances", instID, "snapshots", snapID)
	if err != nil {
		b.Fatal(err)
	}
	keys := make([]string, n)
	for i := range n {
		keys[i] = fmt.Sprintf("%s/%05d", snapPrefix, i)
	}
	srv := newSvcMockS3(keys, now, rtt, nil)
	defer srv.close()

	q := sqlc.New(mockExecQueryDB{
		exec: func(query string, _ ...any) (pgconn.CommandTag, error) {
			switch {
			case strings.Contains(query, "-- name: DeleteSnapshot "):
				return pgconn.NewCommandTag("DELETE 1"), nil
			case strings.Contains(query, "-- name: InsertAuditLog "):
				return pgconn.NewCommandTag("INSERT 1"), nil
			default:
				return pgconn.NewCommandTag(""), nil
			}
		},
	})
	svc := NewSnapshotService(bothScopeMockStore{q: q}, audit.NewRecorder(fixedClock(now)), srv.store(b))
	snap := sqlc.Snapshot{
		ID:            snapID,
		TenantID:      tenantID,
		InstanceID:    instID,
		ObjectKey:     snapPrefix,
		FormatVersion: 1,
	}
	entry := audit.Entry{
		TenantID:     tenantID,
		ActorType:    audit.ActorSystem,
		ActorID:      "system",
		Action:       "deleteInstanceSnapshot",
		ResourceType: "snapshot",
		ResourceID:   snapID,
	}
	ctx := context.Background()

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if err := svc.remove(ctx, store.Scope{TenantID: tenantID}, snap, entry); err != nil {
			b.Fatal(err)
		}
	}
	b.StopTimer()
	b.ReportMetric(float64(srv.deleteHTTPReqs.Load())/float64(b.N), "del_http_reqs/op")
}

func benchSnapshotCollectPacks(b *testing.B, tenantID, instID string, osScope objectstore.Scope, n int, rtt time.Duration, failKeys map[string]string) {
	b.Helper()
	orphans := make([]sqlc.SnapshotPack, n)
	keys := make([]string, n)
	for i := range n {
		id := fmt.Sprintf("pck_%05d", i)
		k, err := osScope.Key("instances", instID, "packs", id+".pack")
		if err != nil {
			b.Fatal(err)
		}
		keys[i] = k
		orphans[i] = sqlc.SnapshotPack{
			ID: id, TenantID: tenantID, ProjectID: "prj_1", InstanceID: instID, ObjectKey: k, Deleting: true,
		}
	}
	srv := newSvcMockS3(keys, time.Now(), rtt, failKeys)
	defer srv.close()

	q := sqlc.New(mockQueryDB{
		queryRow: func(query string, _ ...any) pgx.Row {
			switch {
			case strings.Contains(query, "-- name: LockSnapshotInstance "):
				return funcRow{scan: func(dest ...any) error {
					*dest[0].(*string) = instID
					*dest[1].(*string) = tenantID
					return nil
				}}
			case strings.Contains(query, "-- name: SnapshotOperationInProgress "),
				strings.Contains(query, "-- name: InstanceSnapshotRestoreGrantReferenced "):
				return funcRow{scan: func(dest ...any) error { *dest[0].(*bool) = false; return nil }}
			case strings.Contains(query, "-- name: GetInstanceRecovery "):
				return instanceErrorRow{err: pgx.ErrNoRows}
			default:
				b.Fatalf("unexpected QueryRow: %s", query)
				return nil
			}
		},
		query: func(query string, _ ...any) (pgx.Rows, error) {
			switch {
			case strings.Contains(query, "-- name: LockSnapshotPacksForGC "):
				return &stringSliceRows{items: []string{"pck_00000"}}, nil
			case strings.Contains(query, "-- name: ClaimOrphanSnapshotPacks "):
				return &snapshotPackSliceRows{items: orphans}, nil
			default:
				b.Fatalf("unexpected Query: %s", query)
				return emptyRows{}, nil
			}
		},
		exec: func(query string, _ ...any) (pgconn.CommandTag, error) {
			if strings.Contains(query, "-- name: DeleteSnapshotPacksBatch ") {
				return pgconn.NewCommandTag("DELETE"), nil
			}
			b.Fatalf("unexpected Exec: %s", query)
			return pgconn.CommandTag{}, nil
		},
	})
	svc := NewSnapshotService(bothScopeMockStore{q: q}, nil, srv.store(b))
	ctx := context.Background()

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		err := svc.collectPacks(ctx, store.Scope{TenantID: tenantID}, instID)
		if len(failKeys) == 0 && err != nil {
			b.Fatal(err)
		}
		if len(failKeys) > 0 && err == nil {
			b.Fatal("expected partial failure error")
		}
	}
	b.StopTimer()
	b.ReportMetric(float64(srv.deleteHTTPReqs.Load())/float64(b.N), "del_http_reqs/op")
}

func benchTenantDeletionPurge(b *testing.B, tenantID string, osScope objectstore.Scope, now time.Time, n int, rtt time.Duration) {
	b.Helper()
	keys := make([]string, n)
	for i := range n {
		k, err := osScope.Key("instances", "ins_01", "packs", fmt.Sprintf("pck_%05d.pack", i))
		if err != nil {
			b.Fatal(err)
		}
		keys[i] = k
	}
	srv := newSvcMockS3(keys, now, rtt, nil)
	defer srv.close()

	q := sqlc.New(mockQueryDB{
		query: func(query string, _ ...any) (pgx.Rows, error) {
			switch {
			case strings.Contains(query, "-- name: ListUnpurgedTenantInstances "),
				strings.Contains(query, "-- name: ListTenantSnapshotIDs "):
				return emptyRows{}, nil
			default:
				b.Fatalf("unexpected Query: %s", query)
				return emptyRows{}, nil
			}
		},
		exec: func(query string, _ ...any) (pgconn.CommandTag, error) {
			switch {
			case strings.Contains(query, "-- name: InsertAuditLog "):
				return pgconn.NewCommandTag("INSERT 1"), nil
			case strings.Contains(query, "-- name: DeleteTenant "):
				return pgconn.NewCommandTag("DELETE 1"), nil
			default:
				b.Fatalf("unexpected Exec: %s", query)
				return pgconn.CommandTag{}, nil
			}
		},
	})
	svc := NewTenantDeletionService(
		bothScopeMockStore{q: q},
		audit.NewRecorder(fixedClock(now)),
		fixedClock(now),
		nil,
		nil,
		nil,
		srv.store(b),
		nil,
		DefaultTenantDeletionGrace,
		slog.New(slog.NewTextHandler(io.Discard, nil)),
	)
	tnt := sqlc.Tenant{ID: tenantID, Slug: "bench-tenant", Name: "Bench Tenant"}
	ctx := context.Background()

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if err := svc.purge(ctx, tnt); err != nil {
			b.Fatal(err)
		}
	}
	b.StopTimer()
	b.ReportMetric(float64(srv.deleteHTTPReqs.Load())/float64(b.N), "del_http_reqs/op")
}

func benchAgentArtifactGC(b *testing.B, now time.Time, n int, rtt time.Duration) {
	b.Helper()
	keys := make([]string, n)
	for i := range n {
		sha := fmt.Sprintf("%064x", i+1)
		k, err := agentartifact.ObjectKey(sha)
		if err != nil {
			b.Fatal(err)
		}
		keys[i] = k
	}
	oldMod := now.Add(-72 * time.Hour)
	markedAt := now.Add(-48 * time.Hour)
	srv := newSvcMockS3(keys, oldMod, rtt, nil)
	defer srv.close()

	q := sqlc.New(mockQueryDB{
		queryRow: func(query string, args ...any) pgx.Row {
			switch {
			case strings.Contains(query, "-- name: GetAgentPackageSettings "):
				return funcRow{scan: func(dest ...any) error {
					*dest[0].(*[]byte) = []byte(`{"gc_unreferenced_objects":true}`)
					return nil
				}}
			case strings.Contains(query, "-- name: AgentArtifactObjectReferenced "):
				return funcRow{scan: func(dest ...any) error {
					*dest[0].(*bool) = false
					return nil
				}}
			case strings.Contains(query, "-- name: GetAgentArtifactHold "):
				sha := args[0].(string)
				return funcRow{scan: func(dest ...any) error {
					*dest[0].(*string) = sha
					*dest[1].(*pgtype.Timestamptz) = pgtype.Timestamptz{Time: oldMod, Valid: true}
					*dest[2].(*pgtype.Timestamptz) = pgtype.Timestamptz{Time: markedAt, Valid: true}
					*dest[3].(*pgtype.Timestamptz) = pgtype.Timestamptz{Time: oldMod, Valid: true}
					*dest[4].(*pgtype.Timestamptz) = pgtype.Timestamptz{Time: markedAt, Valid: true}
					return nil
				}}
			default:
				b.Fatalf("unexpected QueryRow: %s", query)
				return nil
			}
		},
		exec: func(query string, _ ...any) (pgconn.CommandTag, error) {
			switch {
			case strings.Contains(query, "-- name: LockAgentArtifactObject "),
				strings.Contains(query, "-- name: DeleteAgentArtifactHold "),
				strings.Contains(query, "-- name: DeleteExpiredAgentArtifactHolds "),
				strings.Contains(query, "-- name: InsertAuditLog "):
				return pgconn.NewCommandTag("OK 1"), nil
			default:
				b.Fatalf("unexpected Exec: %s", query)
				return pgconn.CommandTag{}, nil
			}
		},
	})
	gc := NewAgentArtifactGC(
		benchArtifactGCStore{q: q},
		audit.NewRecorder(fixedClock(now)),
		fixedClock(now),
		srv.store(b),
		slog.New(slog.NewTextHandler(io.Discard, nil)),
	)
	ctx := context.Background()

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		deleted, err := gc.CollectAgentArtifactObjects(ctx)
		if err != nil {
			b.Fatal(err)
		}
		if deleted != n {
			b.Fatalf("deleted = %d, want %d", deleted, n)
		}
	}
	b.StopTimer()
	b.ReportMetric(float64(srv.deleteHTTPReqs.Load())/float64(b.N), "del_http_reqs/op")
}
