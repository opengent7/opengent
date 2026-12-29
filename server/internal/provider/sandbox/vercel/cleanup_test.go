package vercel

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
)

type handlerRoundTripper struct {
	handler http.Handler
}

func (rt handlerRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	rt.handler.ServeHTTP(rec, req)
	resp := rec.Result()
	resp.Request = req
	return resp, nil
}

func TestDeleteManySnapshotsProductionDefaultsSynctest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		inst := provider.Instance{ID: "ins_k35", TenantID: "tnt_1", TargetID: "tgt_1"}
		srv := &paginatedSnapshotServer{
			teamID:    "team_1",
			projectID: "prj_1",
			sandbox:   SandboxName(inst.ID),
			snaps:     make(map[string]string),
		}
		sources := srv.reset(35)
		target := sandbox.Target{
			ID:       "tgt_1",
			TenantID: "tnt_1",
			Driver:   "vercel",
			Endpoint: "https://vercel.test",
			APIKey:   "tok_k35",
			Options:  map[string]string{OptionTeamID: "team_1", OptionProjectID: "prj_1"},
		}
		store := &proofStore{raw: makeSeededProof(t, target, inst, sources)}
		driver := &Driver{
			HTTP:   &http.Client{Transport: handlerRoundTripper{handler: http.HandlerFunc(srv.serveHTTP)}},
			Proofs: store,
		}
		start := time.Now()
		err := driver.Delete(context.Background(), target, provider.DeleteRequest{Instance: inst})
		elapsed := time.Since(start)
		require.NoError(t, err)
		require.Zero(t, srv.remaining())
		require.Nil(t, store.raw)
		require.Equal(t, int64(4), srv.listPages.Load())
		require.Equal(t, int64(35), srv.delCalls.Load())
		require.Less(t, elapsed, 2*time.Second)
	})
}

func TestDeleteManySnapshotsProductionDefaultsHTTP(t *testing.T) {
	t.Parallel()
	inst := provider.Instance{ID: "ins_k35_http", TenantID: "tnt_1", TargetID: "tgt_1"}
	srv := newPaginatedSnapshotServer(t, "team_1", "prj_1", SandboxName(inst.ID), 0)
	sources := srv.reset(35)
	target := sandbox.Target{
		ID:       "tgt_1",
		TenantID: "tnt_1",
		Driver:   "vercel",
		Endpoint: srv.srv.URL,
		APIKey:   "tok_k35",
		Options:  map[string]string{OptionTeamID: "team_1", OptionProjectID: "prj_1"},
	}
	store := &proofStore{raw: makeSeededProof(t, target, inst, sources)}
	driver := &Driver{
		HTTP:   srv.srv.Client(),
		Proofs: store,
	}
	start := time.Now()
	err := driver.Delete(t.Context(), target, provider.DeleteRequest{Instance: inst})
	elapsed := time.Since(start)
	t.Logf("K=35 HTTP production defaults (PollInterval=2s, PurgeWait=60s): err=%v elapsed=%v remaining=%d/35 httpCalls=%d listPages=%d delCalls=%d",
		err, elapsed, srv.remaining(), srv.httpCalls.Load(), srv.listPages.Load(), srv.delCalls.Load())
	require.NoError(t, err)
	require.Zero(t, srv.remaining())
	require.Nil(t, store.raw)
	require.Equal(t, int64(4), srv.listPages.Load())
	require.Equal(t, int64(35), srv.delCalls.Load())
	require.Less(t, elapsed, 2*time.Second)
}

func TestDeleteSnapshotsBatchParallelismBounded(t *testing.T) {
	t.Parallel()
	inst := provider.Instance{ID: "ins_par", TenantID: "tnt_1", TargetID: "tgt_1"}
	base := &paginatedSnapshotServer{
		teamID:    "team_1",
		projectID: "prj_1",
		sandbox:   SandboxName(inst.ID),
		snaps:     make(map[string]string),
	}
	sources := base.reset(40)
	var active, maxSeen atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/v2/sandboxes/snapshots/") {
			cur := active.Add(1)
			for {
				prev := maxSeen.Load()
				if cur <= prev || maxSeen.CompareAndSwap(prev, cur) {
					break
				}
			}
			time.Sleep(5 * time.Millisecond)
			active.Add(-1)
		}
		base.serveHTTP(w, r)
	}))
	defer srv.Close()

	target := sandbox.Target{
		ID:       "tgt_1",
		TenantID: "tnt_1",
		Driver:   "vercel",
		Endpoint: srv.URL,
		APIKey:   "tok_par",
		Options:  map[string]string{OptionTeamID: "team_1", OptionProjectID: "prj_1"},
	}
	store := &proofStore{raw: makeSeededProof(t, target, inst, sources)}
	driver := &Driver{
		HTTP:         srv.Client(),
		Proofs:       store,
		PollInterval: 5 * time.Millisecond,
		PurgeWait:    10 * time.Second,
	}
	require.NoError(t, driver.Delete(t.Context(), target, provider.DeleteRequest{Instance: inst}))
	require.Zero(t, base.remaining())
	require.Nil(t, store.raw)
	require.Equal(t, int64(4), base.listPages.Load())
	require.Equal(t, int64(40), base.delCalls.Load())
	assert.Greater(t, maxSeen.Load(), int32(1))
	assert.LessOrEqual(t, maxSeen.Load(), int32(snapshotDeleteWorkers))
}

func TestDeleteSnapshotsBatchOwnershipMismatchFailsClosedAndCancels(t *testing.T) {
	t.Parallel()
	for _, field := range []string{"id", "sourceSessionId", "sandboxName", "teamId", "projectId"} {
		t.Run(field, func(t *testing.T) {
			t.Parallel()
			inst := provider.Instance{ID: "ins_own", TenantID: "tnt_1", TargetID: "tgt_1"}
			base := &paginatedSnapshotServer{
				teamID:    "team_1",
				projectID: "prj_1",
				sandbox:   SandboxName(inst.ID),
				snaps:     make(map[string]string),
			}
			sources := base.reset(24)

			var (
				started          atomic.Int32
				canceledInFlight atomic.Int32
				otherEntered     = make(chan struct{})
				otherOnce        sync.Once
				badReturned      = make(chan struct{})
				badOnce          sync.Once
			)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/v2/sandboxes/snapshots/") {
					id := strings.TrimPrefix(r.URL.Path, "/v2/sandboxes/snapshots/")
					started.Add(1)
					if id == "snap_000000" {
						select {
						case <-otherEntered:
						case <-r.Context().Done():
							return
						}
						name, team, proj := base.sandbox, base.teamID, base.projectID
						snap := apiSnapshot{
							ID:              id,
							SourceSessionID: sources[id],
							SandboxName:     &name,
							TeamID:          &team,
							ProjectID:       &proj,
							Status:          "deleted",
						}
						other := "foreign"
						switch field {
						case "id":
							snap.ID = "snap_other"
						case "sourceSessionId":
							snap.SourceSessionID = "sbx_foreign"
						case "sandboxName":
							snap.SandboxName = &other
						case "teamId":
							snap.TeamID = &other
						case "projectId":
							snap.ProjectID = &other
						}
						w.Header().Set("Content-Type", "application/json")
						_ = json.NewEncoder(w).Encode(map[string]any{"snapshot": snap})
						badOnce.Do(func() { close(badReturned) })
						return
					}
					otherOnce.Do(func() { close(otherEntered) })
					select {
					case <-r.Context().Done():
						canceledInFlight.Add(1)
						return
					case <-time.After(5 * time.Second):
						w.WriteHeader(http.StatusGatewayTimeout)
						return
					}
				}
				base.serveHTTP(w, r)
			}))
			defer srv.Close()

			target := sandbox.Target{
				ID:       "tgt_1",
				TenantID: "tnt_1",
				Driver:   "vercel",
				Endpoint: srv.URL,
				APIKey:   "tok_own",
				Options:  map[string]string{OptionTeamID: "team_1", OptionProjectID: "prj_1"},
			}
			store := &proofStore{raw: makeSeededProof(t, target, inst, sources)}
			driver := &Driver{
				HTTP:         srv.Client(),
				Proofs:       store,
				PollInterval: 5 * time.Millisecond,
				PurgeWait:    10 * time.Second,
			}
			err := driver.Delete(t.Context(), target, provider.DeleteRequest{Instance: inst})
			<-badReturned
			require.ErrorIs(t, err, ErrDataCleanupRequired)
			require.ErrorIs(t, err, ErrOwnership)
			require.NotNil(t, store.raw)
			assert.Less(t, started.Load(), int32(24))
			require.Eventually(t, func() bool {
				return canceledInFlight.Load() > 0
			}, 2*time.Second, 5*time.Millisecond)
		})
	}
}

func TestDeleteSnapshotsBatchOwnershipWinsOverBusyConflict(t *testing.T) {
	t.Parallel()
	inst := provider.Instance{ID: "ins_own_busy", TenantID: "tnt_1", TargetID: "tgt_1"}
	base := &paginatedSnapshotServer{
		teamID:    "team_1",
		projectID: "prj_1",
		sandbox:   SandboxName(inst.ID),
		snaps:     make(map[string]string),
	}
	sources := base.reset(16)
	bothEntered := make(chan struct{})
	var entered atomic.Int32
	rt := responseTransport(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/v2/sandboxes/snapshots/") {
			id := strings.TrimPrefix(r.URL.Path, "/v2/sandboxes/snapshots/")
			if id == "snap_000000" || id == "snap_000001" {
				if entered.Add(1) == 2 {
					close(bothEntered)
				}
				<-bothEntered
				rec := httptest.NewRecorder()
				rec.Header().Set("Content-Type", "application/json")
				if id == "snap_000000" {
					rec.WriteHeader(http.StatusConflict)
					_, _ = rec.WriteString(`{"error":{"code":"sandbox_snapshotting","message":"busy"}}`)
				} else {
					_, _ = rec.WriteString(`{"snapshot":{"id":"snap_other","sourceSessionId":"sbx_other","status":"deleted"}}`)
				}
				resp := rec.Result()
				resp.Request = r
				return resp, nil
			}
			<-r.Context().Done()
			return nil, r.Context().Err()
		}
		return handlerRoundTripper{handler: http.HandlerFunc(base.serveHTTP)}.RoundTrip(r)
	})

	target := sandbox.Target{
		ID:       "tgt_1",
		TenantID: "tnt_1",
		Driver:   "vercel",
		Endpoint: "https://vercel.test",
		APIKey:   "tok_own_busy",
		Options:  map[string]string{OptionTeamID: "team_1", OptionProjectID: "prj_1"},
	}
	store := &proofStore{raw: makeSeededProof(t, target, inst, sources)}
	driver := &Driver{
		HTTP:         &http.Client{Transport: rt},
		Proofs:       store,
		PollInterval: 5 * time.Millisecond,
		PurgeWait:    10 * time.Second,
	}
	err := driver.Delete(t.Context(), target, provider.DeleteRequest{Instance: inst})
	require.ErrorIs(t, err, ErrOwnership)
	require.NotNil(t, store.raw)
}

func TestDeleteSnapshotsBatchBusyRechecksBeforeContinuing(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusConflict, http.StatusUnprocessableEntity} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			t.Parallel()
			inst := provider.Instance{ID: "ins_busy_batch", TenantID: "tnt_1", TargetID: "tgt_1"}
			base := &paginatedSnapshotServer{
				teamID:    "team_1",
				projectID: "prj_1",
				sandbox:   SandboxName(inst.ID),
				snaps:     make(map[string]string),
			}
			sources := base.reset(24)

			var (
				mu        sync.Mutex
				events    []string
				busyOnce  atomic.Bool
				busyWave  atomic.Int32
				releaseOK = make(chan struct{})
			)
			record := func(ev string) {
				mu.Lock()
				events = append(events, ev)
				mu.Unlock()
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/v2/sandboxes/snapshots":
					record("LIST")
				case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/v2/sandboxes/snapshots/"):
					id := strings.TrimPrefix(r.URL.Path, "/v2/sandboxes/snapshots/")
					if id == "snap_000001" && busyOnce.CompareAndSwap(false, true) {
						record("BUSY:" + id)
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(status)
						_, _ = fmt.Fprintf(w, `{"error":{"code":%q,"message":"snapshot busy"}}`, codeSnapshotting)
						close(releaseOK)
						return
					}
					if !busyOnce.Load() && id != "snap_000000" {
						busyWave.Add(1)
						select {
						case <-r.Context().Done():
							return
						case <-releaseOK:
							select {
							case <-r.Context().Done():
								return
							case <-time.After(15 * time.Millisecond):
							}
						}
					}
					record("DEL:" + id)
				}
				base.serveHTTP(w, r)
			}))
			defer srv.Close()

			target := sandbox.Target{
				ID:       "tgt_1",
				TenantID: "tnt_1",
				Driver:   "vercel",
				Endpoint: srv.URL,
				APIKey:   "tok_busy",
				Options:  map[string]string{OptionTeamID: "team_1", OptionProjectID: "prj_1"},
			}
			store := &proofStore{raw: makeSeededProof(t, target, inst, sources)}
			driver := &Driver{
				HTTP:         srv.Client(),
				Proofs:       store,
				PollInterval: 5 * time.Millisecond,
				PurgeWait:    10 * time.Second,
			}
			require.NoError(t, driver.Delete(t.Context(), target, provider.DeleteRequest{Instance: inst}))
			require.Zero(t, base.remaining())
			require.Nil(t, store.raw)

			mu.Lock()
			joined := strings.Join(events, "\n")
			busyIdx := slices.Index(events, "BUSY:snap_000001")
			retryDelIdx := slices.Index(events, "DEL:snap_000001")
			mu.Unlock()
			require.GreaterOrEqual(t, busyIdx, 0)
			require.Greater(t, retryDelIdx, busyIdx)
			require.Regexp(t, "(?s)BUSY:snap_000001.*LIST.*LIST.*DEL:snap_000001", joined)
		})
	}
}

func TestDeleteSnapshotsBatchNonRetryableWinsOverBusy(t *testing.T) {
	t.Parallel()
	inst := provider.Instance{ID: "ins_403_busy", TenantID: "tnt_1", TargetID: "tgt_1"}
	base := &paginatedSnapshotServer{
		teamID:    "team_1",
		projectID: "prj_1",
		sandbox:   SandboxName(inst.ID),
		snaps:     make(map[string]string),
	}
	sources := base.reset(16)
	bothEntered := make(chan struct{})
	var entered, listCalls atomic.Int32
	rt := responseTransport(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodGet && r.URL.Path == "/v2/sandboxes/snapshots" {
			listCalls.Add(1)
		}
		if r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/v2/sandboxes/snapshots/") {
			id := strings.TrimPrefix(r.URL.Path, "/v2/sandboxes/snapshots/")
			if id == "snap_000000" || id == "snap_000001" {
				if entered.Add(1) == 2 {
					close(bothEntered)
				}
				<-bothEntered
				rec := httptest.NewRecorder()
				rec.Header().Set("Content-Type", "application/json")
				if id == "snap_000000" {
					rec.WriteHeader(http.StatusConflict)
					_, _ = rec.WriteString(`{"error":{"code":"sandbox_snapshotting","message":"busy"}}`)
				} else {
					rec.WriteHeader(http.StatusForbidden)
					_, _ = rec.WriteString(`{"error":{"code":"forbidden","message":"denied"}}`)
				}
				resp := rec.Result()
				resp.Request = r
				return resp, nil
			}
			<-r.Context().Done()
			return nil, r.Context().Err()
		}
		return handlerRoundTripper{handler: http.HandlerFunc(base.serveHTTP)}.RoundTrip(r)
	})

	target := sandbox.Target{
		ID:       "tgt_1",
		TenantID: "tnt_1",
		Driver:   "vercel",
		Endpoint: "https://vercel.test",
		APIKey:   "tok_403_busy",
		Options:  map[string]string{OptionTeamID: "team_1", OptionProjectID: "prj_1"},
	}
	store := &proofStore{raw: makeSeededProof(t, target, inst, sources)}
	driver := &Driver{
		HTTP:         &http.Client{Transport: rt},
		Proofs:       store,
		PollInterval: 5 * time.Millisecond,
		PurgeWait:    10 * time.Second,
	}
	err := driver.Delete(t.Context(), target, provider.DeleteRequest{Instance: inst})
	require.ErrorIs(t, err, ErrDataCleanupRequired)
	apiErr, ok := asAPI(err)
	require.True(t, ok)
	require.Equal(t, http.StatusForbidden, apiErr.Status)
	require.Equal(t, int32(2), listCalls.Load())
}

func TestDeleteSnapshotsBatchMixedNotFoundAndSuccess(t *testing.T) {
	t.Parallel()
	inst := provider.Instance{ID: "ins_404_mix", TenantID: "tnt_1", TargetID: "tgt_1"}
	base := &paginatedSnapshotServer{
		teamID:    "team_1",
		projectID: "prj_1",
		sandbox:   SandboxName(inst.ID),
		snaps:     make(map[string]string),
	}
	sources := base.reset(12)
	notFoundIDs := map[string]bool{"snap_000001": true, "snap_000005": true, "snap_000010": true}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/v2/sandboxes/snapshots/") {
			id := strings.TrimPrefix(r.URL.Path, "/v2/sandboxes/snapshots/")
			if notFoundIDs[id] {
				base.mu.Lock()
				delete(base.snaps, id)
				base.mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":{"code":"not_found","message":"already gone"}}`))
				return
			}
		}
		base.serveHTTP(w, r)
	}))
	defer srv.Close()

	target := sandbox.Target{
		ID:       "tgt_1",
		TenantID: "tnt_1",
		Driver:   "vercel",
		Endpoint: srv.URL,
		APIKey:   "tok_mix",
		Options:  map[string]string{OptionTeamID: "team_1", OptionProjectID: "prj_1"},
	}
	store := &proofStore{raw: makeSeededProof(t, target, inst, sources)}
	driver := &Driver{
		HTTP:   srv.Client(),
		Proofs: store,
	}
	start := time.Now()
	require.NoError(t, driver.Delete(t.Context(), target, provider.DeleteRequest{Instance: inst}))
	require.Less(t, time.Since(start), 2*time.Second)
	require.Zero(t, base.remaining())
	require.Nil(t, store.raw)
	require.Equal(t, int64(4), base.listPages.Load())
}

func TestDeleteSnapshotsBatchAsyncAcceptedDoesNotSpin(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		inst := provider.Instance{ID: "ins_async", TenantID: "tnt_1", TargetID: "tgt_1"}
		base := &paginatedSnapshotServer{
			teamID:    "team_1",
			projectID: "prj_1",
			sandbox:   SandboxName(inst.ID),
			snaps:     make(map[string]string),
		}
		sources := base.reset(10)
		var (
			mu          sync.Mutex
			deleted     = make(map[string]bool)
			lagPolls    = 2
			deleteCount atomic.Int32
		)
		handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/v2/sandboxes/snapshots/") {
				id := strings.TrimPrefix(r.URL.Path, "/v2/sandboxes/snapshots/")
				deleteCount.Add(1)
				mu.Lock()
				deleted[id] = true
				mu.Unlock()
				name, team, proj := base.sandbox, base.teamID, base.projectID
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"snapshot": apiSnapshot{
						ID:              id,
						SourceSessionID: sources[id],
						SandboxName:     &name,
						TeamID:          &team,
						ProjectID:       &proj,
						Status:          "deleted",
					},
				})
				return
			}
			if r.Method == http.MethodGet && r.URL.Path == "/v2/sandboxes/snapshots" {
				mu.Lock()
				allAccepted := len(deleted) == len(sources)
				if allAccepted {
					if lagPolls > 0 {
						lagPolls--
					} else {
						base.mu.Lock()
						clear(base.snaps)
						base.mu.Unlock()
					}
				}
				mu.Unlock()
			}
			base.serveHTTP(w, r)
		})

		target := sandbox.Target{
			ID:       "tgt_1",
			TenantID: "tnt_1",
			Driver:   "vercel",
			Endpoint: "https://vercel.test",
			APIKey:   "tok_async",
			Options:  map[string]string{OptionTeamID: "team_1", OptionProjectID: "prj_1"},
		}
		store := &proofStore{raw: makeSeededProof(t, target, inst, sources)}
		driver := &Driver{
			HTTP:         &http.Client{Transport: handlerRoundTripper{handler: handler}},
			Proofs:       store,
			PollInterval: 2 * time.Second,
			PurgeWait:    time.Minute,
		}
		start := time.Now()
		require.NoError(t, driver.Delete(context.Background(), target, provider.DeleteRequest{Instance: inst}))
		elapsed := time.Since(start)
		require.Nil(t, store.raw)
		require.Equal(t, int32(10), deleteCount.Load())
		require.Equal(t, 2*time.Second, elapsed)
	})
}

func TestDeleteSnapshotsBatchContextCancelNoGoroutineLeak(t *testing.T) {
	t.Parallel()
	inst := provider.Instance{ID: "ins_cancel", TenantID: "tnt_1", TargetID: "tgt_1"}
	base := &paginatedSnapshotServer{
		teamID:    "team_1",
		projectID: "prj_1",
		sandbox:   SandboxName(inst.ID),
		snaps:     make(map[string]string),
	}
	sources := base.reset(24)

	var (
		inFlight      atomic.Int32
		exited        atomic.Int32
		workersFilled = make(chan struct{})
		filledOnce    sync.Once
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/v2/sandboxes/snapshots/") {
			if inFlight.Add(1) == snapshotDeleteWorkers {
				filledOnce.Do(func() { close(workersFilled) })
			}
			defer func() {
				inFlight.Add(-1)
				exited.Add(1)
			}()
			<-r.Context().Done()
			return
		}
		base.serveHTTP(w, r)
	}))
	defer srv.Close()

	target := sandbox.Target{
		ID:       "tgt_1",
		TenantID: "tnt_1",
		Driver:   "vercel",
		Endpoint: srv.URL,
		APIKey:   "tok_cancel",
		Options:  map[string]string{OptionTeamID: "team_1", OptionProjectID: "prj_1"},
	}
	store := &proofStore{raw: makeSeededProof(t, target, inst, sources)}
	driver := &Driver{
		HTTP:         srv.Client(),
		Proofs:       store,
		PollInterval: 5 * time.Millisecond,
		PurgeWait:    10 * time.Second,
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- driver.Delete(ctx, target, provider.DeleteRequest{Instance: inst})
	}()

	select {
	case <-workersFilled:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for worker pool to fill")
	}
	cancel()

	select {
	case err := <-done:
		require.ErrorIs(t, err, ErrDataCleanupRequired)
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(5 * time.Second):
		t.Fatal("Delete did not return promptly after context cancellation")
	}
	require.NotNil(t, store.raw)
	require.Eventually(t, func() bool {
		return inFlight.Load() == 0 && exited.Load() >= snapshotDeleteWorkers
	}, 2*time.Second, 5*time.Millisecond)
}

func TestDeleteRunningVsStoppedSandboxFinalSnapshotWaitSynctest(t *testing.T) {
	for _, running := range []bool{false, true} {
		name := "stopped_immediate"
		if running {
			name = "running_waits_for_final_snapshot"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				inst := provider.Instance{ID: "ins_mode", TenantID: "tnt_1", TargetID: "tgt_1"}
				sbName := SandboxName(inst.ID)
				base := &paginatedSnapshotServer{
					teamID:    "team_1",
					projectID: "prj_1",
					sandbox:   sbName,
					snaps:     make(map[string]string),
				}
				sources := base.reset(35)
				sessionID := sources["snap_000034"]
				bootSnap := "snap_000034"
				if running {
					sessionID = "sbx_live"
				}

				var (
					mu             sync.Mutex
					sandboxPresent = true
				)
				handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/v2/sandboxes/"+sbName {
						mu.Lock()
						present := sandboxPresent
						mu.Unlock()
						if !present {
							w.Header().Set("Content-Type", "application/json")
							w.WriteHeader(http.StatusNotFound)
							_, _ = w.Write([]byte(`{"error":{"code":"not_found","message":"gone"}}`))
							return
						}
						team, proj := base.teamID, base.projectID
						status := "stopped"
						if running {
							status = "running"
						}
						switch r.Method {
						case http.MethodGet:
							w.Header().Set("Content-Type", "application/json")
							_ = json.NewEncoder(w).Encode(sandboxResponse{
								Sandbox: apiSandbox{
									TeamID:            &team,
									ProjectID:         &proj,
									Name:              sbName,
									Status:            status,
									CurrentSessionID:  sessionID,
									CurrentSnapshotID: bootSnap,
									Tags:              map[string]any{tagInstance: inst.ID, tagTenant: inst.TenantID},
								},
								Session: &apiSession{
									TeamID:           &team,
									ProjectID:        proj,
									SandboxName:      sbName,
									SourceSnapshotID: bootSnap,
									ID:               sessionID,
									Status:           status,
								},
							})
							return
						case http.MethodDelete:
							mu.Lock()
							sandboxPresent = false
							mu.Unlock()
							finalSnap := bootSnap
							if running {
								finalSnap = "snap_final"
								base.mu.Lock()
								base.snaps[finalSnap] = sessionID
								base.order = append(base.order, finalSnap)
								base.mu.Unlock()
							}
							w.Header().Set("Content-Type", "application/json")
							_ = json.NewEncoder(w).Encode(map[string]any{
								"sandbox": apiSandbox{
									TeamID:            &team,
									ProjectID:         &proj,
									Name:              sbName,
									Status:            "stopped",
									CurrentSessionID:  sessionID,
									CurrentSnapshotID: finalSnap,
									Tags:              map[string]any{tagInstance: inst.ID, tagTenant: inst.TenantID},
								},
							})
							return
						}
					}
					base.serveHTTP(w, r)
				})

				target := sandbox.Target{
					ID:       "tgt_1",
					TenantID: "tnt_1",
					Driver:   "vercel",
					Endpoint: "https://vercel.test",
					APIKey:   "tok_mode",
					Options:  map[string]string{OptionTeamID: "team_1", OptionProjectID: "prj_1"},
				}
				proof := resourceProof{
					Version: 1,
					Scope: proofScope{
						Tenant:   target.TenantID,
						Target:   target.ID,
						Instance: inst.ID,
						Team:     base.teamID,
						Project:  base.projectID,
						Endpoint: makeEndpointHash(target.Endpoint),
						Name:     sbName,
					},
					Session:  sessionID,
					Snapshot: bootSnap,
					Sources:  sources,
				}
				raw, err := json.Marshal(proof)
				require.NoError(t, err)
				store := &proofStore{raw: raw}
				driver := &Driver{
					HTTP:         &http.Client{Transport: handlerRoundTripper{handler: handler}},
					Proofs:       store,
					PollInterval: 2 * time.Second,
					PurgeWait:    time.Minute,
				}
				start := time.Now()
				require.NoError(t, driver.Delete(context.Background(), target, provider.DeleteRequest{Instance: inst}))
				elapsed := time.Since(start)
				require.Zero(t, base.remaining())
				require.Nil(t, store.raw)
				if running {
					require.Equal(t, 2*time.Second, elapsed)
					require.Equal(t, int64(36), base.delCalls.Load())
				} else {
					require.Zero(t, elapsed)
					require.Equal(t, int64(35), base.delCalls.Load())
				}
			})
		})
	}
}

func TestDeleteSnapshotsBatchAllNotFoundLagsWithoutSpinning(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		inst := provider.Instance{ID: "ins_404_lag", TenantID: "tnt_1", TargetID: "tgt_1"}
		base := &paginatedSnapshotServer{
			teamID:    "team_1",
			projectID: "prj_1",
			sandbox:   SandboxName(inst.ID),
			snaps:     make(map[string]string),
		}
		sources := base.reset(4)
		var delWaves atomic.Int32
		handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/v2/sandboxes/snapshots/") {
				if delWaves.Add(1) >= 4 {
					base.mu.Lock()
					clear(base.snaps)
					base.mu.Unlock()
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":{"code":"not_found","message":"already gone"}}`))
				return
			}
			base.serveHTTP(w, r)
		})

		target := sandbox.Target{
			ID:       "tgt_1",
			TenantID: "tnt_1",
			Driver:   "vercel",
			Endpoint: "https://vercel.test",
			APIKey:   "tok_404_lag",
			Options:  map[string]string{OptionTeamID: "team_1", OptionProjectID: "prj_1"},
		}
		store := &proofStore{raw: makeSeededProof(t, target, inst, sources)}
		driver := &Driver{
			HTTP:         &http.Client{Transport: handlerRoundTripper{handler: handler}},
			Proofs:       store,
			PollInterval: 2 * time.Second,
			PurgeWait:    time.Minute,
		}
		start := time.Now()
		require.NoError(t, driver.Delete(context.Background(), target, provider.DeleteRequest{Instance: inst}))
		require.Equal(t, 2*time.Second, time.Since(start))
		require.Nil(t, store.raw)
	})
}

func TestDeleteSnapshotsBatchCollateralTransportErrDoesNotOverrideBusy(t *testing.T) {
	t.Parallel()
	inst := provider.Instance{ID: "ins_collat", TenantID: "tnt_1", TargetID: "tgt_1"}
	base := &paginatedSnapshotServer{
		teamID:    "team_1",
		projectID: "prj_1",
		sandbox:   SandboxName(inst.ID),
		snaps:     make(map[string]string),
	}
	sources := base.reset(12)
	var busyTriggered atomic.Bool
	rt := responseTransport(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/v2/sandboxes/snapshots/") {
			id := strings.TrimPrefix(r.URL.Path, "/v2/sandboxes/snapshots/")
			if id == "snap_000000" && busyTriggered.CompareAndSwap(false, true) {
				rec := httptest.NewRecorder()
				rec.Header().Set("Content-Type", "application/json")
				rec.WriteHeader(http.StatusConflict)
				_, _ = rec.WriteString(`{"error":{"code":"sandbox_snapshotting","message":"busy"}}`)
				resp := rec.Result()
				resp.Request = r
				return resp, nil
			}
			if busyTriggered.Load() && r.Context().Err() != nil {
				return nil, io.ErrUnexpectedEOF
			}
		}
		return handlerRoundTripper{handler: http.HandlerFunc(base.serveHTTP)}.RoundTrip(r)
	})

	target := sandbox.Target{
		ID:       "tgt_1",
		TenantID: "tnt_1",
		Driver:   "vercel",
		Endpoint: "https://vercel.test",
		APIKey:   "tok_collat",
		Options:  map[string]string{OptionTeamID: "team_1", OptionProjectID: "prj_1"},
	}
	store := &proofStore{raw: makeSeededProof(t, target, inst, sources)}
	driver := &Driver{
		HTTP:         &http.Client{Transport: rt},
		Proofs:       store,
		PollInterval: 5 * time.Millisecond,
		PurgeWait:    10 * time.Second,
	}
	require.NoError(t, driver.Delete(t.Context(), target, provider.DeleteRequest{Instance: inst}))
	require.Zero(t, base.remaining())
	require.Nil(t, store.raw)
}

func makeEndpointHash(endpoint string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.TrimRight(endpoint, "/"))))
}
