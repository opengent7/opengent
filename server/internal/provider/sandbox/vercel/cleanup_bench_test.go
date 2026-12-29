package vercel

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
)

type paginatedSnapshotServer struct {
	srv       *httptest.Server
	teamID    string
	projectID string
	sandbox   string
	rtt       time.Duration

	mu        sync.Mutex
	snaps     map[string]string
	order     []string
	httpCalls atomic.Int64
	listPages atomic.Int64
	delCalls  atomic.Int64
}

func newPaginatedSnapshotServer(tb testing.TB, teamID, projectID, sandboxName string, rtt time.Duration) *paginatedSnapshotServer {
	tb.Helper()
	s := &paginatedSnapshotServer{
		teamID:    teamID,
		projectID: projectID,
		sandbox:   sandboxName,
		rtt:       rtt,
		snaps:     make(map[string]string),
	}
	s.srv = httptest.NewServer(http.HandlerFunc(s.serveHTTP))
	tb.Cleanup(s.srv.Close)
	return s
}

func (s *paginatedSnapshotServer) reset(count int) map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.snaps = make(map[string]string, count)
	s.order = make([]string, count)
	sources := make(map[string]string, count)
	for i := range count {
		id := fmt.Sprintf("snap_%06d", i)
		src := fmt.Sprintf("sbx_%06d", i)
		s.snaps[id] = src
		s.order[i] = id
		sources[id] = src
	}
	s.httpCalls.Store(0)
	s.listPages.Store(0)
	s.delCalls.Store(0)
	return sources
}

func (s *paginatedSnapshotServer) remaining() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.snaps)
}

func (s *paginatedSnapshotServer) serveHTTP(w http.ResponseWriter, r *http.Request) {
	s.httpCalls.Add(1)
	if s.rtt > 0 {
		select {
		case <-r.Context().Done():
			return
		case <-time.After(s.rtt):
		}
	}
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/v9/projects/"+s.projectID:
		_, _ = fmt.Fprintf(w, `{"id":%q,"accountId":%q,"name":"opengent"}`, s.projectID, s.teamID)
	case r.Method == http.MethodGet && r.URL.Path == "/v2/sandboxes/"+s.sandbox:
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":{"code":"not_found","message":"sandbox not found"}}`))
	case r.Method == http.MethodGet && r.URL.Path == "/v2/sandboxes/snapshots":
		s.listPages.Add(1)
		offset := 0
		if c := r.URL.Query().Get("cursor"); c != "" {
			var err error
			offset, err = strconv.Atoi(c)
			if err != nil || offset < 0 {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
		}
		s.mu.Lock()
		live := make([]apiSnapshot, 0, len(s.snaps))
		for _, id := range s.order {
			if src, ok := s.snaps[id]; ok {
				name, team, proj := s.sandbox, s.teamID, s.projectID
				live = append(live, apiSnapshot{
					ID:              id,
					SourceSessionID: src,
					SandboxName:     &name,
					TeamID:          &team,
					ProjectID:       &proj,
					Status:          "created",
				})
			}
		}
		s.mu.Unlock()
		if offset > len(live) {
			offset = len(live)
		}
		end := min(offset+50, len(live))
		page := live[offset:end]
		if page == nil {
			page = []apiSnapshot{}
		}
		var next any
		if end < len(live) {
			next = strconv.Itoa(end)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"snapshots":  page,
			"pagination": map[string]any{"count": len(page), "next": next},
		})
	case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/v2/sandboxes/snapshots/"):
		s.delCalls.Add(1)
		id := strings.TrimPrefix(r.URL.Path, "/v2/sandboxes/snapshots/")
		s.mu.Lock()
		src, ok := s.snaps[id]
		if ok {
			delete(s.snaps, id)
		}
		s.mu.Unlock()
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"code":"not_found","message":"snapshot not found"}}`))
			return
		}
		name, team, proj := s.sandbox, s.teamID, s.projectID
		_ = json.NewEncoder(w).Encode(map[string]any{
			"snapshot": apiSnapshot{
				ID:              id,
				SourceSessionID: src,
				SandboxName:     &name,
				TeamID:          &team,
				ProjectID:       &proj,
				Status:          "deleted",
			},
		})
	default:
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":{"code":"not_found","message":"no route"}}`))
	}
}

func makeSeededProof(tb testing.TB, target sandbox.Target, inst provider.Instance, sources map[string]string) []byte {
	tb.Helper()
	session := "sbx_000000"
	keys := make([]string, 0, len(sources))
	for k := range sources {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	if len(keys) > 0 {
		session = sources[keys[len(keys)-1]]
	}
	proof := resourceProof{
		Version: 1,
		Scope: proofScope{
			Tenant:    target.TenantID,
			Target:    target.ID,
			Instance:  inst.ID,
			Team:      target.Options[OptionTeamID],
			Project:   target.Options[OptionProjectID],
			Region:    target.Options[OptionRegion],
			Endpoint:  fmt.Sprintf("%x", sha256.Sum256([]byte(strings.TrimRight(target.Endpoint, "/")))),
			Name:      SandboxName(inst.ID),
			Ephemeral: inst.IsEphemeral(),
		},
		Session:  session,
		Sources:  sources,
		Deleting: true,
		Removed:  true,
	}
	raw, err := json.Marshal(proof)
	if err != nil {
		tb.Fatalf("marshal proof: %v", err)
	}
	return raw
}

func BenchmarkDeleteSnapshots(b *testing.B) {
	cases := []struct {
		name         string
		count        int
		pollInterval time.Duration
		rtt          time.Duration
	}{
		{name: "K50_0ms", count: 50, pollInterval: time.Nanosecond, rtt: 0},
		{name: "K250_5pages_0ms", count: 250, pollInterval: time.Nanosecond, rtt: 0},
		{name: "K50_10msPoll_5msRTT", count: 50, pollInterval: 10 * time.Millisecond, rtt: 5 * time.Millisecond},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			inst := provider.Instance{ID: "ins_bench", TenantID: "tnt_1", TargetID: "tgt_1"}
			srv := newPaginatedSnapshotServer(b, "team_1", "prj_1", SandboxName(inst.ID), tc.rtt)
			target := sandbox.Target{
				ID:       "tgt_1",
				TenantID: "tnt_1",
				Driver:   "vercel",
				Endpoint: srv.srv.URL,
				APIKey:   "tok_bench",
				Options:  map[string]string{OptionTeamID: "team_1", OptionProjectID: "prj_1"},
			}
			store := &proofStore{}
			tr := http.DefaultTransport.(*http.Transport).Clone()
			tr.MaxIdleConnsPerHost = 32
			b.Cleanup(tr.CloseIdleConnections)
			driver := &Driver{
				HTTP:         &http.Client{Transport: tr},
				Proofs:       store,
				PollInterval: tc.pollInterval,
				PurgeWait:    2 * time.Minute,
			}

			var totalHTTP, totalListPages int64
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				b.StopTimer()
				sources := srv.reset(tc.count)
				store.mu.Lock()
				store.raw = makeSeededProof(b, target, inst, sources)
				store.saves = 0
				store.mu.Unlock()
				b.StartTimer()

				if err := driver.Delete(context.Background(), target, provider.DeleteRequest{Instance: inst}); err != nil {
					b.Fatalf("Delete failed: %v", err)
				}

				b.StopTimer()
				if rem := srv.remaining(); rem != 0 {
					b.Fatalf("expected 0 remaining snapshots, got %d", rem)
				}
				totalHTTP += srv.httpCalls.Load()
				totalListPages += srv.listPages.Load()
				b.StartTimer()
			}
			b.StopTimer()
			b.ReportMetric(float64(totalHTTP)/float64(b.N), "http-calls/op")
			b.ReportMetric(float64(totalListPages)/float64(b.N), "list-pages/op")
		})
	}
}
