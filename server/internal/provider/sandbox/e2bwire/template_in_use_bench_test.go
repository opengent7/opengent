package e2bwire_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/e2bwire"
)

func newPaginatedTemplateInUseServer(tb testing.TB, totalPages, matchPage int, rtt time.Duration) (*httptest.Server, *atomic.Int64) {
	tb.Helper()
	const perPage = 100
	pages := make([][]byte, totalPages)
	for p := range totalPages {
		items := make([]e2bwire.Listed, perPage)
		for i := range perPage {
			tplID := fmt.Sprintf("tpl_other_%02d_%02d", p, i)
			alias := fmt.Sprintf("alias_other_%02d_%02d", p, i)
			if matchPage > 0 && p == matchPage-1 && i == 0 {
				tplID = "tpl_target"
				alias = "alias_target"
			}
			items[i] = e2bwire.Listed{
				SandboxID:  fmt.Sprintf("sb_%02d_%02d", p, i),
				TemplateID: tplID,
				Alias:      alias,
				State:      "running",
			}
		}
		raw, err := json.Marshal(items)
		if err != nil {
			tb.Fatalf("marshal page %d: %v", p, err)
		}
		pages[p] = raw
	}

	var calls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v2/sandboxes" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		calls.Add(1)
		if rtt > 0 {
			select {
			case <-r.Context().Done():
				return
			case <-time.After(rtt):
			}
		}
		pageIdx := 0
		if tok := r.URL.Query().Get("nextToken"); tok != "" {
			var err error
			pageIdx, err = strconv.Atoi(tok)
			if err != nil || pageIdx < 0 || pageIdx >= totalPages {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
		}
		if pageIdx+1 < totalPages {
			w.Header().Set("X-Next-Token", strconv.Itoa(pageIdx+1))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(pages[pageIdx])
	}))
	tb.Cleanup(srv.Close)
	return srv, &calls
}

func BenchmarkTemplateInUse(b *testing.B) {
	cases := []struct {
		name      string
		pages     int
		matchPage int
		rtt       time.Duration
		wantInUse bool
	}{
		{name: "20pages_matchPage1_0ms", pages: 20, matchPage: 1, rtt: 0, wantInUse: true},
		{name: "50pages_matchPage1_0ms", pages: 50, matchPage: 1, rtt: 0, wantInUse: true},
		{name: "50pages_matchPage1_10msRTT", pages: 50, matchPage: 1, rtt: 10 * time.Millisecond, wantInUse: true},
		{name: "20pages_noMatch_0ms", pages: 20, matchPage: 0, rtt: 0, wantInUse: false},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			srv, calls := newPaginatedTemplateInUseServer(b, tc.pages, tc.matchPage, tc.rtt)
			tr := http.DefaultTransport.(*http.Transport).Clone()
			tr.MaxIdleConnsPerHost = 16
			b.Cleanup(tr.CloseIdleConnections)
			client := &e2bwire.Client{HTTP: &http.Client{Transport: tr}}
			target := sandbox.Target{Endpoint: srv.URL, APIKey: "tok_bench"}

			var totalPages int64
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				calls.Store(0)
				inUse, err := client.TemplateInUse(context.Background(), target, "tpl_target", "alias_target")
				if err != nil {
					b.Fatalf("TemplateInUse failed: %v", err)
				}
				if inUse != tc.wantInUse {
					b.Fatalf("TemplateInUse = %v, want %v", inUse, tc.wantInUse)
				}
				totalPages += calls.Load()
			}
			b.StopTimer()
			b.ReportMetric(float64(totalPages)/float64(b.N), "pages/op")
		})
	}
}
