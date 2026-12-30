package objectstore

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type mockS3DeleteRequest struct {
	XMLName xml.Name `xml:"Delete"`
	Quiet   bool     `xml:"Quiet"`
	Objects []struct {
		Key string `xml:"Key"`
	} `xml:"Object"`
}

type mockS3DeleteResult struct {
	XMLName xml.Name          `xml:"DeleteResult"`
	Deleted []mockS3Deleted   `xml:"Deleted"`
	Errors  []mockS3DeleteErr `xml:"Error"`
}

type mockS3Deleted struct {
	Key string `xml:"Key"`
}

type mockS3DeleteErr struct {
	Key     string `xml:"Key"`
	Code    string `xml:"Code"`
	Message string `xml:"Message"`
}

type mockS3ErrorXML struct {
	XMLName xml.Name `xml:"Error"`
	Code    string   `xml:"Code"`
	Message string   `xml:"Message"`
	Key     string   `xml:"Key,omitempty"`
}

type mockS3SingleFail struct {
	status      int
	code        string
	rawBody     bool
	body        string
	contentType string
}

type mockS3Config struct {
	rtt                 time.Duration
	batchUnsupported    int
	batchHTTPStatus     int
	batchFailReqNum     int64
	batchRawBody        string
	batchErrorCode      string
	tcpResetOnReq       int64
	tcpResetMidBody     bool
	failKeys            map[string]mockS3DeleteErr
	singleFailKeys      map[string]int
	singleFailDetails   map[string]mockS3SingleFail
	singleNotFoundKeys  map[string]bool
	cancelAfterRequests int32
	cancelFn            context.CancelFunc
	recordKeys          bool
}

type mockS3Server struct {
	srv              *httptest.Server
	cfg              mockS3Config
	totalReqs        atomic.Int64
	singleDeleteReqs atomic.Int64
	batchDeleteReqs  atomic.Int64
	maxBatchSize     atomic.Int64

	mu          sync.Mutex
	deletedKeys []string
}

func newMockS3Server(cfg mockS3Config) *mockS3Server {
	m := &mockS3Server{cfg: cfg}
	m.srv = httptest.NewServer(http.HandlerFunc(m.handle))
	return m
}

func (m *mockS3Server) close() { m.srv.Close() }

func (m *mockS3Server) store(tb testing.TB) *Store {
	tb.Helper()
	endpoint := strings.TrimPrefix(m.srv.URL, "http://")
	st, err := New(Config{
		Endpoint:        endpoint,
		Secure:          false,
		Region:          "us-east-1",
		Bucket:          "bench-bucket",
		AccessKey:       "ak",
		SecretKey:       "sk",
		AddressingStyle: AddressingPath,
		PresignTTL:      5 * time.Minute,
	})
	if err != nil {
		tb.Fatalf("objectstore.New: %v", err)
	}
	return st
}

func (m *mockS3Server) handle(w http.ResponseWriter, r *http.Request) {
	reqNum := m.totalReqs.Add(1)
	if m.cfg.cancelAfterRequests > 0 && reqNum == int64(m.cfg.cancelAfterRequests) && m.cfg.cancelFn != nil {
		m.cfg.cancelFn()
	}
	if m.cfg.rtt > 0 {
		select {
		case <-time.After(m.cfg.rtt):
		case <-r.Context().Done():
			return
		}
	}

	if r.Method == http.MethodPost && r.URL.Query().Has("delete") {
		batchReqNum := m.batchDeleteReqs.Add(1)
		if m.cfg.tcpResetOnReq > 0 && batchReqNum == m.cfg.tcpResetOnReq {
			if hj, ok := w.(http.Hijacker); ok {
				if m.cfg.tcpResetMidBody {
					w.Header().Set("Content-Type", "application/xml")
					w.Header().Set("Content-Length", "4096")
					w.WriteHeader(http.StatusOK)
					_, _ = io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?><DeleteResult><Deleted><Key>partial`)
					if fl, ok := w.(http.Flusher); ok {
						fl.Flush()
					}
				}
				conn, _, err := hj.Hijack()
				if err == nil {
					_ = conn.Close()
					return
				}
			}
			return
		}
		if m.cfg.batchUnsupported != 0 {
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(m.cfg.batchUnsupported)
			code := "NotImplemented"
			if m.cfg.batchUnsupported == http.StatusMethodNotAllowed {
				code = "MethodNotAllowed"
			}
			_ = xml.NewEncoder(w).Encode(mockS3ErrorXML{Code: code, Message: "not supported"})
			return
		}
		if m.cfg.batchHTTPStatus != 0 && (m.cfg.batchFailReqNum == 0 || batchReqNum == m.cfg.batchFailReqNum) {
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(m.cfg.batchHTTPStatus)
			code := m.cfg.batchErrorCode
			if code == "" {
				code = "InternalError"
			}
			_ = xml.NewEncoder(w).Encode(mockS3ErrorXML{Code: code, Message: "forced error"})
			return
		}
		if m.cfg.batchRawBody != "" {
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, m.cfg.batchRawBody)
			return
		}
		var req mockS3DeleteRequest
		if err := xml.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		batchLen := int64(len(req.Objects))
		for {
			prev := m.maxBatchSize.Load()
			if batchLen <= prev || m.maxBatchSize.CompareAndSwap(prev, batchLen) {
				break
			}
		}
		res := mockS3DeleteResult{
			Deleted: make([]mockS3Deleted, 0, len(req.Objects)),
		}
		var rec []string
		for _, obj := range req.Objects {
			if fe, fail := m.cfg.failKeys[obj.Key]; fail {
				if fe.Key == "" {
					fe.Key = obj.Key
				}
				res.Errors = append(res.Errors, fe)
				continue
			}
			res.Deleted = append(res.Deleted, mockS3Deleted{Key: obj.Key})
			if m.cfg.recordKeys {
				rec = append(rec, obj.Key)
			}
		}
		if len(rec) > 0 {
			m.mu.Lock()
			m.deletedKeys = append(m.deletedKeys, rec...)
			m.mu.Unlock()
		}
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusOK)
		_ = xml.NewEncoder(w).Encode(res)
		return
	}

	if r.Method == http.MethodDelete {
		m.singleDeleteReqs.Add(1)
		trimmed := strings.TrimPrefix(r.URL.Path, "/")
		_, key, _ := strings.Cut(trimmed, "/")
		if m.cfg.singleNotFoundKeys[key] {
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusNotFound)
			_ = xml.NewEncoder(w).Encode(mockS3ErrorXML{Code: "NoSuchKey", Message: "not found", Key: key})
			return
		}
		if detail, fail := m.cfg.singleFailDetails[key]; fail {
			if detail.rawBody {
				if detail.contentType != "" {
					w.Header().Set("Content-Type", detail.contentType)
				}
				w.WriteHeader(detail.status)
				_, _ = io.WriteString(w, detail.body)
				return
			}
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(detail.status)
			_ = xml.NewEncoder(w).Encode(mockS3ErrorXML{Code: detail.code, Message: "denied", Key: key})
			return
		}
		if status, fail := m.cfg.singleFailKeys[key]; fail {
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(status)
			_ = xml.NewEncoder(w).Encode(mockS3ErrorXML{Code: "AccessDenied", Message: "denied", Key: key})
			return
		}
		if m.cfg.recordKeys {
			m.mu.Lock()
			m.deletedKeys = append(m.deletedKeys, key)
			m.mu.Unlock()
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}

	w.WriteHeader(http.StatusNotImplemented)
}

func makeBenchKeys(tb testing.TB, scope Scope, n int) []string {
	tb.Helper()
	keys := make([]string, n)
	for i := range n {
		k, err := scope.Key("instances", "ins_01bench", "packs", fmt.Sprintf("pck_%05d.pack", i))
		if err != nil {
			tb.Fatal(err)
		}
		keys[i] = k
	}
	return keys
}

func BenchmarkStoreDeleteBaselineSingleLoop(b *testing.B) {
	scope, err := TenantScope(tenantA)
	if err != nil {
		b.Fatal(err)
	}
	cases := []struct {
		name string
		n    int
		rtt  time.Duration
	}{
		{name: "N500_loopback_0ms", n: 500, rtt: 0},
		{name: "N1000_loopback_0ms", n: 1000, rtt: 0},
		{name: "N2000_loopback_0ms", n: 2000, rtt: 0},
		{name: "N1000_s3_5ms_rtt", n: 1000, rtt: 5 * time.Millisecond},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			srv := newMockS3Server(mockS3Config{rtt: tc.rtt})
			defer srv.close()
			st := srv.store(b)
			keys := makeBenchKeys(b, scope, tc.n)
			ctx := context.Background()

			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				for _, k := range keys {
					if err := st.Delete(ctx, scope, k); err != nil {
						b.Fatal(err)
					}
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(srv.totalReqs.Load())/float64(b.N), "http_reqs/op")
		})
	}
}

func BenchmarkStoreDeleteBaselineSingleLoopBadConditions(b *testing.B) {
	scope, err := TenantScope(tenantA)
	if err != nil {
		b.Fatal(err)
	}
	b.Run("canceled_mid_batch_N1000_5ms", func(b *testing.B) {
		keys := makeBenchKeys(b, scope, 1000)
		b.ReportAllocs()
		var totalReqs int64
		for b.Loop() {
			ctx, cancel := context.WithCancel(context.Background())
			srv := newMockS3Server(mockS3Config{
				rtt:                 5 * time.Millisecond,
				cancelAfterRequests: 5,
				cancelFn:            cancel,
			})
			st := srv.store(b)
			var gotErr error
			for _, k := range keys {
				if err := st.Delete(ctx, scope, k); err != nil {
					gotErr = err
					break
				}
			}
			cancel()
			totalReqs += srv.totalReqs.Load()
			srv.close()
			if !errors.Is(gotErr, context.Canceled) {
				b.Fatalf("expected context.Canceled, got %v", gotErr)
			}
		}
		b.ReportMetric(float64(totalReqs)/float64(b.N), "http_reqs/op")
	})
}

func BenchmarkStoreDeleteBatch(b *testing.B) {
	scope, err := TenantScope(tenantA)
	if err != nil {
		b.Fatal(err)
	}
	cases := []struct {
		name string
		n    int
		rtt  time.Duration
	}{
		{name: "N500_loopback_0ms", n: 500, rtt: 0},
		{name: "N1000_loopback_0ms", n: 1000, rtt: 0},
		{name: "N2000_loopback_0ms", n: 2000, rtt: 0},
		{name: "N1000_s3_5ms_rtt", n: 1000, rtt: 5 * time.Millisecond},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			srv := newMockS3Server(mockS3Config{rtt: tc.rtt})
			defer srv.close()
			st := srv.store(b)
			keys := makeBenchKeys(b, scope, tc.n)
			ctx := context.Background()

			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				if err := st.DeleteBatch(ctx, scope, keys); err != nil {
					b.Fatal(err)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(srv.totalReqs.Load())/float64(b.N), "http_reqs/op")
		})
	}
}

func BenchmarkStoreDeleteBatchBadConditions(b *testing.B) {
	scope, err := TenantScope(tenantA)
	if err != nil {
		b.Fatal(err)
	}

	b.Run("partial_error_N1000_5ms", func(b *testing.B) {
		keys := makeBenchKeys(b, scope, 1000)
		srv := newMockS3Server(mockS3Config{
			rtt: 5 * time.Millisecond,
			failKeys: map[string]mockS3DeleteErr{
				keys[5]:   {Key: keys[5], Code: "AccessDenied", Message: "denied"},
				keys[500]: {Key: keys[500], Code: "AccessDenied", Message: "denied"},
			},
		})
		defer srv.close()
		st := srv.store(b)
		ctx := context.Background()

		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			err := st.DeleteBatch(ctx, scope, keys)
			var batchErr *DeleteBatchError
			if !errors.As(err, &batchErr) || len(batchErr.Failed) != 2 {
				b.Fatalf("expected 2 failed keys, got %v", err)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(srv.totalReqs.Load())/float64(b.N), "http_reqs/op")
	})

	b.Run("canceled_mid_batch_N2000_5ms", func(b *testing.B) {
		keys := makeBenchKeys(b, scope, 2000)
		b.ReportAllocs()
		var totalReqs int64
		for b.Loop() {
			ctx, cancel := context.WithCancel(context.Background())
			srv := newMockS3Server(mockS3Config{
				rtt:                 5 * time.Millisecond,
				cancelAfterRequests: 1,
				cancelFn:            cancel,
			})
			st := srv.store(b)
			err := st.DeleteBatch(ctx, scope, keys)
			cancel()
			totalReqs += srv.totalReqs.Load()
			srv.close()
			if !errors.Is(err, context.Canceled) {
				b.Fatalf("expected context.Canceled, got %v", err)
			}
		}
		b.ReportMetric(float64(totalReqs)/float64(b.N), "http_reqs/op")
	})

	b.Run("fallback_501_N500_5ms", func(b *testing.B) {
		keys := makeBenchKeys(b, scope, 500)
		srv := newMockS3Server(mockS3Config{
			rtt:              5 * time.Millisecond,
			batchUnsupported: http.StatusNotImplemented,
		})
		defer srv.close()
		st := srv.store(b)
		ctx := context.Background()

		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			if err := st.DeleteBatch(ctx, scope, keys); err != nil {
				b.Fatal(err)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(srv.totalReqs.Load())/float64(b.N), "http_reqs/op")
	})
}
