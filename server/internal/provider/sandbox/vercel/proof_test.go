package vercel

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
)

type proofStore struct {
	mu       sync.Mutex
	raw      []byte
	saves    int
	failSave int
	failLoad bool
}

var errProofStore = errors.New("test proof store unavailable")

func (s *proofStore) LoadVercelProof(_ context.Context, tenant, target, instance string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failLoad || tenant == "" || target == "" || instance == "" {
		return nil, errProofStore
	}
	return bytes.Clone(s.raw), nil
}

func (s *proofStore) SaveVercelProof(_ context.Context, tenant, target, instance string, previous, next []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if tenant == "" || target == "" || instance == "" || (s.raw == nil) != (previous == nil) || !bytes.Equal(previous, s.raw) {
		return errors.New("stale proof")
	}
	s.saves++
	if s.saves == s.failSave {
		return errProofStore
	}
	s.raw = bytes.Clone(next)
	return nil
}

func (x *fixture) intercept(t *testing.T, fn func(http.ResponseWriter, *http.Request) bool) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !fn(w, r) {
			x.f.API.Config.Handler.ServeHTTP(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	x.target.Endpoint = srv.URL
}

func (x *fixture) rewrite(t *testing.T, path string, edit func(map[string]any)) {
	t.Helper()
	x.intercept(t, func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodGet || r.URL.Path != path {
			return false
		}
		rec := httptest.NewRecorder()
		x.f.API.Config.Handler.ServeHTTP(rec, r)
		var body map[string]any
		if rec.Code == http.StatusOK && json.Unmarshal(rec.Body.Bytes(), &body) == nil {
			edit(body)
			_ = json.NewEncoder(w).Encode(body)
		} else {
			w.WriteHeader(rec.Code)
			_, _ = w.Write(rec.Body.Bytes())
		}
		return true
	})
}

func TestRejectMismatchedSessionBeforeDelivery(t *testing.T) {
	t.Parallel()
	x := setup(t)
	req := x.req("ins_a", "")
	require.NoError(t, x.d.Ensure(t.Context(), x.target, req))
	x.rewrite(t, "/v2/sandboxes/og-a", func(body map[string]any) {
		body["session"].(map[string]any)["id"] = "sbx_foreign"
	})
	require.ErrorIs(t, x.d.DeliverToken(t.Context(), x.target, req.Instance, "ogi_next"), ErrOwnership)
	session, _ := x.f.Session("og-a")
	require.Empty(t, session.Tokens)
}

func TestRejectForeignSnapshotBeforeDeletingSandbox(t *testing.T) {
	t.Parallel()
	x := setup(t)
	req := x.req("ins_a", "")
	require.NoError(t, x.d.Ensure(t.Context(), x.target, req))
	x.rewrite(t, "/v2/sandboxes/snapshots", func(body map[string]any) {
		items := body["snapshots"].([]any)
		body["pagination"].(map[string]any)["count"] = len(items) + 1
		body["snapshots"] = append(items, map[string]any{
			"id": "snap_other", "sourceSessionId": "sbx_other", "sandboxName": "og-a",
			"teamId": x.f.TeamID, "projectId": x.f.ProjectID, "status": "created",
		})
	})
	err := x.d.Delete(t.Context(), x.target, provider.DeleteRequest{Instance: req.Instance})
	require.ErrorIs(t, err, ErrOwnership)
	require.Zero(t, countCalls(x.f, "DELETE "))
}

func TestRetryBusySnapshotOnlyAfterRecheck(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusConflict, http.StatusUnprocessableEntity} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			t.Parallel()
			x := setup(t)
			x.f.KeepOrphans = true
			req := x.req("ins_a", "")
			require.NoError(t, x.d.Ensure(t.Context(), x.target, req))
			x.f.Fail(http.MethodDelete, "/v2/sandboxes/snapshots/", status, codeSnapshotting, 1)
			require.NoError(t, x.d.Delete(t.Context(), x.target, provider.DeleteRequest{Instance: req.Instance}))
			calls := strings.Join(x.f.Calls(), "\n")
			require.Regexp(t, "(?s)DELETE /v2/sandboxes/snapshots/.*GET /v2/sandboxes/snapshots[?].*DELETE /v2/sandboxes/snapshots/", calls)
			require.Empty(t, x.f.Snapshots("og-a"))
		})
	}
}

func TestRejectUnprovenOrphansWithoutProofStore(t *testing.T) {
	t.Parallel()
	x := setup(t)
	ctx := t.Context()
	x.f.KeepOrphans = true
	req := x.req("ins_a", "")
	require.NoError(t, x.d.Ensure(ctx, x.target, req))
	x.f.Fail(http.MethodDelete, "/v2/sandboxes/snapshots/", http.StatusForbidden, "forbidden", 1)
	r := provider.DeleteRequest{Instance: req.Instance}
	require.ErrorIs(t, x.d.Delete(ctx, x.target, r), ErrDataCleanupRequired)
	require.Nil(t, x.f.Get("og-a"))
	require.ErrorIs(t, x.d.Delete(ctx, x.target, r), ErrOwnership)
	require.Len(t, x.f.Snapshots("og-a"), 1)
}

func (x *fixture) restart() {
	d := x.d
	x.d = &Driver{
		Proofs: d.Proofs, HTTP: d.HTTP, Registry: d.Registry, RegistryInsecure: d.RegistryInsecure,
		Allow: d.Allow, ServerName: d.ServerName, PollInterval: d.PollInterval, PurgeWait: d.PurgeWait,
	}
}

func TestProofSurvivesCleanupFailuresAndRestart(t *testing.T) {
	t.Parallel()
	for _, stage := range []string{"load", "intent", "after primary", "orphan", "clear"} {
		t.Run(stage, func(t *testing.T) {
			t.Parallel()
			x := setup(t)
			x.f.KeepOrphans = true
			store := &proofStore{}
			x.d.Proofs = store
			ctx := t.Context()
			req := x.req("ins_a", "ogi_private_bootstrap")
			require.NoError(t, x.d.Ensure(ctx, x.target, req))
			session, _ := x.f.Session("og-a")
			require.Contains(t, string(store.raw), session.ID)
			require.NotContains(t, string(store.raw), x.target.APIKey)
			require.NotContains(t, string(store.raw), "ogi_private_bootstrap")
			require.NotContains(t, string(store.raw), x.target.Endpoint)
			switch stage {
			case "load":
				store.failLoad = true
			case "intent":
				store.failSave = store.saves + 1
			case "after primary":
				store.failSave = store.saves + 2
			case "orphan":
				x.f.Fail(http.MethodDelete, "/v2/sandboxes/snapshots/", http.StatusForbidden, "forbidden", 1)
			case "clear":
				store.failSave = store.saves + 3
			}
			del := provider.DeleteRequest{Instance: req.Instance}
			err := x.d.Delete(ctx, x.target, del)
			if stage == "orphan" {
				require.ErrorIs(t, err, ErrDataCleanupRequired)
			} else {
				require.ErrorIs(t, err, errProofStore)
			}
			require.NotNil(t, store.raw)
			if stage == "load" || stage == "intent" {
				require.Zero(t, countCalls(x.f, "DELETE "))
			} else {
				require.Nil(t, x.f.Get("og-a"))
				require.ErrorIs(t, x.d.Ensure(ctx, x.target, req), ErrDataCleanupRequired)
				if stage == "clear" {
					require.Empty(t, x.f.Snapshots("og-a"))
				} else {
					require.Len(t, x.f.Snapshots("og-a"), 1)
				}
			}
			store.failLoad = false
			x.restart()
			require.NoError(t, x.d.Delete(ctx, x.target, del))
			require.Nil(t, store.raw)
			require.Empty(t, x.f.Snapshots("og-a"))
			require.Equal(t, 1, countCalls(x.f, "DELETE /v2/sandboxes/og-a?"))
			require.NoError(t, x.d.Delete(ctx, x.target, del))
		})
	}
}

func TestProofFollowsAutomaticSnapshotsAndRetention(t *testing.T) {
	t.Parallel()
	x := setup(t)
	x.target.Settings.SnapshotRetention = 3
	x.f.KeepOrphans = true
	store := &proofStore{}
	x.d.Proofs = store
	req := x.req("ins_a", "")
	for i := range 5 {
		x.restart()
		require.NoError(t, x.d.EnsureWithToken(t.Context(), x.target, req, "ogi_renew"))
		s, ok := x.f.Session("og-a")
		require.True(t, ok)
		require.Contains(t, string(store.raw), s.ID)
		if i%2 == 0 {
			x.f.Expire("og-a")
		} else {
			require.NoError(t, x.d.Stop(t.Context(), x.target, provider.StopRequest{Instance: req.Instance, ExpectedRunID: s.ID}))
		}
		require.Len(t, x.f.Snapshots("og-a"), min(3, i+1))
	}
	x.restart()
	require.NoError(t, x.d.Delete(t.Context(), x.target, provider.DeleteRequest{Instance: req.Instance}))
	require.Nil(t, store.raw)
	require.Empty(t, x.f.Snapshots("og-a"))
	require.Equal(t, 3, countCalls(x.f, "DELETE /v2/sandboxes/snapshots/"))
}

func TestProofRejectsChangedSourceAndSameNameReplacement(t *testing.T) {
	t.Parallel()
	for _, stage := range []string{"expired", "stopped", "orphan", "session", "changed id"} {
		t.Run(stage, func(t *testing.T) {
			t.Parallel()
			x := setup(t)
			store := &proofStore{}
			x.d.Proofs = store
			x.f.KeepOrphans = true
			var change atomic.Bool
			path := "/v2/sandboxes/snapshots"
			if stage == "session" {
				path = "/v2/sandboxes/og-a"
			}
			x.rewrite(t, path, func(body map[string]any) {
				if !change.Load() {
					return
				}
				if stage == "session" {
					body["sandbox"].(map[string]any)["currentSessionId"] = "sbx_other"
					body["session"].(map[string]any)["id"] = "sbx_other"
					return
				}
				for _, item := range body["snapshots"].([]any) {
					if stage == "changed id" {
						item.(map[string]any)["id"] = "snap_alternate"
					} else {
						item.(map[string]any)["sourceSessionId"] = "sbx_foreign"
					}
				}
			})
			ctx := t.Context()
			req := x.req("ins_a", "")
			require.NoError(t, x.d.Ensure(ctx, x.target, req))
			del := provider.DeleteRequest{Instance: req.Instance}
			switch stage {
			case "expired":
				x.f.Expire("og-a")
			case "stopped":
				require.NoError(t, x.d.Stop(ctx, x.target, provider.StopRequest{Instance: req.Instance}))
			case "orphan", "changed id":
				x.f.Fail(http.MethodDelete, "/v2/sandboxes/snapshots/", http.StatusForbidden, "forbidden", 1)
				require.ErrorIs(t, x.d.Delete(ctx, x.target, del), ErrDataCleanupRequired)
			}
			change.Store(true)
			x.restart()
			before, deletes := bytes.Clone(store.raw), countCalls(x.f, "DELETE ")
			require.ErrorIs(t, x.d.Delete(ctx, x.target, del), ErrOwnership)
			require.Equal(t, deletes, countCalls(x.f, "DELETE "))
			require.Equal(t, before, store.raw)
			if stage == "session" || stage == "expired" || stage == "stopped" {
				require.ErrorIs(t, x.d.EnsureWithToken(ctx, x.target, req, "ogi_next"), ErrOwnership)
				require.Zero(t, x.f.Resumes())
			}
		})
	}
}

func TestLegacyOwnershipRequiresCompleteEvidence(t *testing.T) {
	t.Parallel()
	x := setup(t)
	ctx := t.Context()
	req := x.req("ins_a", "")
	require.NoError(t, x.d.Ensure(ctx, x.target, req))
	store := &proofStore{}
	x.d.Proofs = store
	var edit atomic.Value
	x.rewrite(t, "/v2/sandboxes/og-a", func(body map[string]any) {
		edit.Load().(func(map[string]any))(body)
	})
	for _, tc := range []struct {
		part, key string
		value     any
	}{
		{"sandbox", "teamId", ""},
		{"sandbox", "projectId", ""},
		{"sandbox", "name", "og-b"},
		{"sandbox", "tags", nil},
		{"sandbox", "tags", map[string]string{tagTenant: "other", tagInstance: "ins_a"}},
		{"sandbox", "tags", map[string]string{tagTenant: "tnt_1", tagInstance: "a"}},
		{"sandbox", "currentSessionId", ""},
		{"sandbox", "currentSnapshotId", "../snap"},
		{"session", "sandboxName", ""},
		{"session", "sourceSandboxName", ""},
		{"session", "teamId", "team_other"},
		{"session", "projectId", "prj_other"},
		{"session", "id", ".."},
		{"session", "status", "stopped"},
		{"session", "status", "failed"},
		{"", "session", nil},
	} {
		t.Run(tc.part+"-"+tc.key, func(t *testing.T) {
			edit.Store(func(body map[string]any) {
				if tc.part != "" {
					body = body[tc.part].(map[string]any)
				}
				body[tc.key] = tc.value
			})
			before := countCalls(x.f, "POST ")
			_, _, err := x.d.CurrentRunID(ctx, x.target, req.Instance)
			require.ErrorIs(t, err, ErrOwnership)
			require.ErrorIs(t, x.d.Stop(ctx, x.target, provider.StopRequest{Instance: req.Instance}), ErrOwnership)
			require.ErrorIs(t, x.d.Delete(ctx, x.target, provider.DeleteRequest{Instance: req.Instance}), ErrOwnership)
			require.ErrorIs(t, x.d.EnsureWithToken(ctx, x.target, req, "ogi_next"), ErrOwnership)
			require.Nil(t, store.raw)
			require.Equal(t, before, countCalls(x.f, "POST "))
			require.Zero(t, countCalls(x.f, "DELETE "))
			require.Zero(t, countCalls(x.f, "PATCH "))
		})
	}
	edit.Store(func(map[string]any) {})
	require.NoError(t, x.d.Ensure(ctx, x.target, req))
	require.NotEmpty(t, store.raw)
	require.Equal(t, 1, x.f.Get("og-a").Sessions)
}

func TestProofRejectsMalformedStateAndScopeDrift(t *testing.T) {
	t.Parallel()
	x := setup(t)
	ctx := t.Context()
	store := &proofStore{}
	x.d.Proofs = store
	req := x.req("ins_a", "")
	require.NoError(t, x.d.Ensure(ctx, x.target, req))
	valid := bytes.Clone(store.raw)
	before := len(x.f.Calls())
	for _, raw := range [][]byte{
		{},
		[]byte("null"), []byte("{}"), []byte("{"), append(bytes.Clone(valid), ' '),
		bytes.Replace(valid, []byte(`"version":1`), []byte(`"version":2`), 1),
		bytes.Replace(valid, []byte(`"version":1`), []byte(`"version":1,"version":1`), 1),
		bytes.Replace(valid, []byte(`"removed":false`), []byte(`"removed":true`), 1),
		bytes.Replace(valid, []byte(`"sources":{}`), []byte(`"sources":{"..":"session"}`), 1),
	} {
		store.raw = raw
		require.ErrorIs(t, x.d.Delete(ctx, x.target, provider.DeleteRequest{Instance: req.Instance}), ErrOwnership)
	}
	store.raw = valid
	for _, field := range []string{"tenant", "instance", "target", "class", "endpoint", "team_id", "project_id", "region"} {
		t.Run(field, func(t *testing.T) {
			target, inst := x.target, req.Instance
			target.Options = maps.Clone(target.Options)
			switch field {
			case "tenant":
				target.TenantID, inst.TenantID = "tnt_other", "tnt_other"
			case "instance":
				inst.ID = "ins_b"
			case "target":
				target.ID, inst.TargetID = "target_other", "target_other"
			case "class":
				inst.DataClass = "ephemeral"
			case "endpoint":
				target.Endpoint += "/other"
			default:
				target.Options[field] = "other"
			}
			require.ErrorIs(t, x.d.Delete(ctx, target, provider.DeleteRequest{Instance: inst}), ErrOwnership)
		})
	}
	require.Equal(t, before, len(x.f.Calls()))
	require.Equal(t, 1, store.saves)
}

func TestSameInstanceConcurrencyAndProofCAS(t *testing.T) {
	t.Parallel()
	x := setup(t)
	ctx := t.Context()
	store := &proofStore{}
	x.d.Proofs = store
	req := x.req("ins_a", "")
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() { assert.NoError(t, x.d.EnsureWithToken(ctx, x.target, req, "ogi_parallel")) })
	}
	wg.Wait()
	require.Equal(t, 1, countCalls(x.f, "POST /v3/sandboxes"))
	state, _ := x.f.Session("og-a")
	require.Len(t, state.Tokens, 4)
	stale, err := x.d.resource(ctx, x.target, req.Instance)
	require.NoError(t, err)
	require.NoError(t, x.d.Stop(ctx, x.target, provider.StopRequest{Instance: req.Instance}))
	stale.proof.Deleting = true
	require.ErrorContains(t, stale.save(ctx), "stale proof")
	require.ErrorIs(t, stale.checkRevision(ctx), ErrOwnership)
	for range 4 {
		wg.Go(func() { assert.NoError(t, x.d.Delete(ctx, x.target, provider.DeleteRequest{Instance: req.Instance})) })
	}
	wg.Wait()
	require.Nil(t, store.raw)
	require.Equal(t, 1, countCalls(x.f, "DELETE /v2/sandboxes/og-a?"))
}

func TestConflictCannotAdoptUnrelatedResources(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"foreign owner", "unrelated conflict", "owned"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			x := setup(t)
			req := x.req("ins_a", "")
			require.NoError(t, x.d.Ensure(t.Context(), x.target, req))
			var attempted atomic.Bool
			x.intercept(t, func(w http.ResponseWriter, r *http.Request) bool {
				switch {
				case r.URL.Path == "/v3/sandboxes":
					attempted.Store(true)
					if mode != "unrelated conflict" {
						return false
					}
					w.WriteHeader(http.StatusConflict)
					_, _ = w.Write([]byte(`{"error":{"code":"conflict","message":"unrelated conflict"}}`))
					return true
				case r.URL.Path == "/v2/sandboxes/og-a" && r.Method == http.MethodGet:
					if !attempted.Load() {
						w.WriteHeader(http.StatusNotFound)
						_, _ = w.Write([]byte(`{"error":{"code":"not_found"}}`))
						return true
					}
					if mode == "foreign owner" {
						rec := httptest.NewRecorder()
						x.f.API.Config.Handler.ServeHTTP(rec, r)
						_, _ = w.Write(bytes.ReplaceAll(rec.Body.Bytes(), []byte("tnt_1"), []byte("tnt_other")))
						return true
					}
				}
				return false
			})
			req.Env[serverNameEnv] = "changed.example.com"
			err := x.d.EnsureWithToken(t.Context(), x.target, req, "ogi_pending")
			require.True(t, attempted.Load())
			session, _ := x.f.Session("og-a")
			if mode == "owned" {
				require.NoError(t, err)
				require.Len(t, session.Tokens, 1)
			} else {
				require.Error(t, err)
				require.Zero(t, countCalls(x.f, "PATCH "))
				require.Empty(t, session.Tokens)
			}
		})
	}
}

func TestRouterRefusesReplacementBetweenInitAndDelivery(t *testing.T) {
	t.Parallel()
	x := setup(t)
	var afterInit atomic.Bool
	x.intercept(t, func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/cmd/") && !strings.HasSuffix(r.URL.Path, "/logs") {
			afterInit.Store(true)
		}
		if afterInit.Load() && r.URL.Path == "/v2/sandboxes/og-a" {
			rec := httptest.NewRecorder()
			x.f.API.Config.Handler.ServeHTTP(rec, r)
			s, _ := x.f.Session("og-a")
			_, _ = w.Write(bytes.ReplaceAll(rec.Body.Bytes(), []byte(s.ID), []byte("sbx_another")))
			return true
		}
		return false
	})
	router, results := x.router()
	require.NoError(t, router.Ensure(t.Context(), x.req("ins_a", "ogi_router")))
	require.ErrorIs(t, <-results, ErrOwnership)
	require.True(t, afterInit.Load())
	s, _ := x.f.Session("og-a")
	require.NotContains(t, s.InitEnv, sandbox.TokenEnv)
	require.Empty(t, s.Tokens)
	require.Zero(t, countCalls(x.f, "POST /v2/sandboxes/sessions/sbx_another/"))
}

func TestPrimaryDeleteBusyRechecksAndDoesNotTouchSnapshots(t *testing.T) {
	t.Parallel()
	for _, status := range []int{409, 422, 503} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			t.Parallel()
			x := setup(t)
			x.f.KeepOrphans = true
			x.d.Proofs = &proofStore{}
			req := x.req("ins_a", "")
			require.NoError(t, x.d.Ensure(t.Context(), x.target, req))
			require.NoError(t, x.d.Stop(t.Context(), x.target, provider.StopRequest{Instance: req.Instance}))
			code := "conflict"
			if status == 422 {
				code = codeSandboxStopping
			}
			x.f.Fail(http.MethodDelete, "/v2/sandboxes/og-a", status, code, 1)
			require.NoError(t, x.d.Delete(t.Context(), x.target, provider.DeleteRequest{Instance: req.Instance}))
			calls := strings.Join(x.f.Calls(), "\n")
			require.Regexp(t, "(?s)DELETE /v2/sandboxes/og-a.*GET /v2/sandboxes/og-a.*DELETE /v2/sandboxes/og-a.*DELETE /v2/sandboxes/snapshots/", calls)
			require.Equal(t, 1, countCalls(x.f, "DELETE /v2/sandboxes/snapshots/"))
		})
	}
}

func TestDeleteCancellationLeavesIntentAndSnapshot(t *testing.T) {
	t.Parallel()
	x := setup(t)
	store := &proofStore{}
	x.d.Proofs = store
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	x.intercept(t, func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodDelete && r.URL.Path == "/v2/sandboxes/og-a" {
			cancel()
			w.WriteHeader(http.StatusConflict)
			return true
		}
		return false
	})
	req := x.req("ins_a", "")
	require.NoError(t, x.d.Ensure(ctx, x.target, req))
	require.NoError(t, x.d.Stop(ctx, x.target, provider.StopRequest{Instance: req.Instance}))
	err := x.d.Delete(ctx, x.target, provider.DeleteRequest{Instance: req.Instance})
	require.ErrorIs(t, err, context.Canceled)
	require.ErrorIs(t, err, ErrDataCleanupRequired)
	require.Contains(t, string(store.raw), `"deleting":true`)
	require.Len(t, x.f.Snapshots("og-a"), 1)
	require.Zero(t, countCalls(x.f, "DELETE /v2/sandboxes/snapshots/"))
}

func TestRevalidateOrphanImmediatelyBeforeDelete(t *testing.T) {
	t.Parallel()
	x := setup(t)
	x.d.Proofs = &proofStore{}
	x.f.KeepOrphans = true
	var listed atomic.Int32
	x.rewrite(t, "/v2/sandboxes/snapshots", func(body map[string]any) {
		for _, item := range body["snapshots"].([]any) {
			if listed.Add(1) > 1 {
				item.(map[string]any)["sourceSessionId"] = "sbx_other"
			}
		}
	})
	req := x.req("ins_a", "")
	require.NoError(t, x.d.Ensure(t.Context(), x.target, req))
	require.ErrorIs(t, x.d.Delete(t.Context(), x.target, provider.DeleteRequest{Instance: req.Instance}), ErrOwnership)
	require.Zero(t, countCalls(x.f, "DELETE /v2/sandboxes/snapshots/"))
	require.Len(t, x.f.Snapshots("og-a"), 1)
}

func TestDeliveryRejectsUnboundSnapshotsAndUnknownPagination(t *testing.T) {
	t.Parallel()
	for _, field := range []string{"id", "sourceSessionId", "sandboxName", "teamId", "projectId", "status", "unknown source", "cursor"} {
		t.Run(field, func(t *testing.T) {
			t.Parallel()
			x := setup(t)
			req := x.req("ins_a", "")
			require.NoError(t, x.d.Ensure(t.Context(), x.target, req))
			x.rewrite(t, "/v2/sandboxes/snapshots", func(body map[string]any) {
				if field == "cursor" {
					body["pagination"] = map[string]any{"count": 0, "next": false}
					return
				}
				snap := map[string]any{"id": "snap_a", "sourceSessionId": "sbx_foreign", "teamId": x.f.TeamID, "projectId": x.f.ProjectID, "sandboxName": "og-a", "status": "created"}
				delete(snap, field)
				body["snapshots"] = []any{snap}
				body["pagination"].(map[string]any)["count"] = 1
			})
			err := x.d.DeliverToken(t.Context(), x.target, req.Instance, "ogi_late")
			require.ErrorIs(t, err, ErrOwnership)
			state, _ := x.f.Session("og-a")
			require.Empty(t, state.Tokens)
		})
	}
}

func TestDeleteRejectsMismatchedAcknowledgment(t *testing.T) {
	t.Parallel()
	for _, snapshot := range []bool{false, true} {
		x := setup(t)
		x.d.Proofs = &proofStore{}
		x.f.KeepOrphans = true
		var once atomic.Bool
		x.intercept(t, func(w http.ResponseWriter, r *http.Request) bool {
			if r.Method != http.MethodDelete || strings.Contains(r.URL.Path, "/snapshots/") != snapshot || !once.CompareAndSwap(false, true) {
				return false
			}
			if snapshot {
				_, _ = w.Write([]byte(`{"snapshot":{"id":"snap_other","status":"deleted"}}`))
			} else {
				_, _ = w.Write([]byte(`{"sandbox":{"name":"og-other","status":"stopped"}}`))
			}
			return true
		})
		req := x.req("ins_a", "")
		require.NoError(t, x.d.Ensure(t.Context(), x.target, req))
		del := provider.DeleteRequest{Instance: req.Instance}
		require.ErrorIs(t, x.d.Delete(t.Context(), x.target, del), ErrOwnership)
		require.NoError(t, x.d.Delete(t.Context(), x.target, del))
	}
}

func TestEnsureWaitsForStoppingSession(t *testing.T) {
	t.Parallel()
	x := setup(t)
	x.d.Proofs = &proofStore{}
	var busy atomic.Bool
	x.rewrite(t, "/v2/sandboxes/og-a", func(body map[string]any) {
		if busy.Swap(false) {
			body["sandbox"].(map[string]any)["status"] = "stopping"
		}
	})
	req := x.req("ins_a", "")
	require.NoError(t, x.d.Ensure(t.Context(), x.target, req))
	x.f.Expire("og-a")
	busy.Store(true)
	require.NoError(t, x.d.Ensure(t.Context(), x.target, req))
	require.Equal(t, 1, x.f.Resumes())
}

func TestCommandsRejectChangedOrMissingHandles(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ command, session string }{
		{"cmd_changed", "sbx_current"},
		{"cmd_original", "sbx_replaced"},
		{"cmd_original", ""},
		{"../other", "sbx_current"},
		{"", "sbx_current"},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost {
				t.Error("read logs for an unverified command")
				return
			}
			enc := json.NewEncoder(w)
			_ = enc.Encode(map[string]any{"command": commandRecord{ID: "cmd_original", SessionID: "sbx_current"}})
			_ = enc.Encode(map[string]any{"command": commandRecord{ID: tc.command, SessionID: tc.session, ExitCode: new(int)}})
		}))
		d := &Driver{HTTP: srv.Client()}
		_, err := d.runWait(t.Context(), sandbox.Target{Endpoint: srv.URL}, "sbx_current", map[string]any{})
		srv.Close()
		require.ErrorIs(t, err, ErrOwnership)
	}
}

func TestEphemeralAbsenceRequiresVerifiedHandleAndNoResidualObject(t *testing.T) {
	t.Parallel()
	x := setup(t)
	req := x.req("ins_ephemeral", "")
	req.Instance.DataClass = "ephemeral"
	require.NoError(t, x.d.Ensure(t.Context(), x.target, req))
	x.f.Expire("og-ephemeral")
	absent, err := x.d.VerifyEphemeralAbsent(t.Context(), x.target, req.Instance, "og-ephemeral")
	require.NoError(t, err)
	require.False(t, absent)
	for _, handle := range []string{"../other", "og-other", "sbx_unknown"} {
		absent, err := x.d.VerifyEphemeralAbsent(t.Context(), x.target, req.Instance, handle)
		require.ErrorIs(t, err, ErrOwnership)
		require.False(t, absent)
	}
}

func TestMissingSnapshotOrChangedResumeNeverStartsAnotherSession(t *testing.T) {
	t.Parallel()
	x := setup(t)
	x.d.Proofs = &proofStore{}
	var resume atomic.Bool
	x.intercept(t, func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Query().Get("resume") != "true" {
			return false
		}
		resume.Store(true)
		rec := httptest.NewRecorder()
		x.f.API.Config.Handler.ServeHTTP(rec, r)
		var body map[string]any
		if json.Unmarshal(rec.Body.Bytes(), &body) != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return true
		}
		body["sandbox"].(map[string]any)["currentSnapshotId"] = "snap_wrong"
		_ = json.NewEncoder(w).Encode(body)
		return true
	})
	ctx := t.Context()
	req := x.req("ins_a", "")
	require.NoError(t, x.d.Ensure(ctx, x.target, req))
	require.NoError(t, x.d.Stop(ctx, x.target, provider.StopRequest{Instance: req.Instance}))
	require.ErrorIs(t, x.d.EnsureWithToken(ctx, x.target, req, "ogi_resume"), ErrOwnership)
	require.True(t, resume.Load())
	x.restart()
	require.ErrorIs(t, x.d.EnsureWithToken(ctx, x.target, req, "ogi_retry"), ErrOwnership)
	require.Equal(t, 1, x.f.Resumes())
	s, _ := x.f.Session("og-a")
	require.False(t, s.InitRunning)
	require.Empty(t, s.Tokens)
}

func TestTransientNotFoundCannotTombstoneALiveSandbox(t *testing.T) {
	t.Parallel()
	x := setup(t)
	store := &proofStore{}
	x.d.Proofs = store
	req := x.req("ins_a", "")
	require.NoError(t, x.d.Ensure(t.Context(), x.target, req))
	x.f.Fail(http.MethodGet, "/v2/sandboxes/og-a", http.StatusNotFound, codeNotFound, 1)
	del := provider.DeleteRequest{Instance: req.Instance}
	require.ErrorIs(t, x.d.Delete(t.Context(), x.target, del), ErrOwnership)
	require.Zero(t, countCalls(x.f, "DELETE "))
	x.restart()
	require.NoError(t, x.d.Delete(t.Context(), x.target, del))
	require.Nil(t, store.raw)
}

func TestStopMustVerifyReceiptAndSourceSession(t *testing.T) {
	t.Parallel()
	x := setup(t)
	x.d.Proofs = &proofStore{}
	x.intercept(t, func(w http.ResponseWriter, r *http.Request) bool {
		if !strings.HasSuffix(r.URL.Path, "/stop") {
			return false
		}
		rec := httptest.NewRecorder()
		x.f.API.Config.Handler.ServeHTTP(rec, r)
		_, _ = w.Write([]byte(`{"session":{"id":"sbx_other","status":"stopped"}}`))
		return true
	})
	req := x.req("ins_a", "")
	require.NoError(t, x.d.Ensure(t.Context(), x.target, req))
	err := x.d.Stop(t.Context(), x.target, provider.StopRequest{Instance: req.Instance})
	require.ErrorIs(t, err, ErrOwnership)
	require.NotErrorIs(t, err, provider.ErrStopNotDispatched)
	require.NoError(t, x.d.Stop(t.Context(), x.target, provider.StopRequest{Instance: req.Instance}))
}

func TestReplayedStopAttemptCannotStopResumedSession(t *testing.T) {
	t.Parallel()
	x := setup(t)
	x.d.Proofs = &proofStore{}
	req := x.req("ins_a", "")
	ctx := t.Context()
	require.NoError(t, x.d.Ensure(ctx, x.target, req))
	first, _ := x.f.Session("og-a")
	stop := provider.StopRequest{Instance: req.Instance, AttemptID: "op_1.1", ExpectedRunID: first.ID}
	require.NoError(t, x.d.Stop(ctx, x.target, stop))
	require.NoError(t, x.d.Ensure(ctx, x.target, req))
	second, _ := x.f.Session("og-a")
	stop.ExpectedRunID = second.ID
	require.NoError(t, x.d.Stop(ctx, x.target, stop))
	got, running := x.f.Session("og-a")
	require.True(t, running)
	require.Equal(t, second.ID, got.ID)
}

func TestProofCannotReplaceLiveOwnershipEvidence(t *testing.T) {
	t.Parallel()
	for _, field := range []string{"tags", "sourceSandboxName", "project", "account", "missing account"} {
		t.Run(field, func(t *testing.T) {
			t.Parallel()
			x := setup(t)
			store := &proofStore{}
			x.d.Proofs = store
			var change atomic.Bool
			path := "/v9/projects/" + x.f.ProjectID
			if field == "tags" || field == "sourceSandboxName" {
				path = "/v2/sandboxes/og-a"
			}
			x.rewrite(t, path, func(body map[string]any) {
				if !change.Load() {
					return
				}
				switch field {
				case "tags":
					delete(body["sandbox"].(map[string]any), "tags")
				case "sourceSandboxName":
					s := body["session"].(map[string]any)
					delete(s, "sourceSandboxName")
					s["sandboxName"] = "og-a"
				case "project":
					body["id"] = "prj_other"
				case "account":
					body["accountId"] = "team_other"
				case "missing account":
					delete(body, "accountId")
				}
			})
			ctx := t.Context()
			req := x.req("ins_a", "")
			require.NoError(t, x.d.Ensure(ctx, x.target, req))
			change.Store(true)
			x.restart()
			before := bytes.Clone(store.raw)
			require.ErrorIs(t, x.d.DeliverToken(ctx, x.target, req.Instance, "ogi_new"), ErrOwnership)
			require.ErrorIs(t, x.d.Delete(ctx, x.target, provider.DeleteRequest{Instance: req.Instance}), ErrOwnership)
			require.Zero(t, countCalls(x.f, "DELETE "))
			require.Equal(t, before, store.raw)
			if strings.HasPrefix(path, "/v9/") {
				require.False(t, x.d.Check(ctx, x.target).OK())
				absent, err := x.d.VerifyEphemeralAbsent(ctx, x.target, req.Instance, "og-a")
				require.ErrorIs(t, err, ErrOwnership)
				require.False(t, absent)
			}
		})
	}
}

func TestStoppedSessionCannotRevertToAnOlderSnapshot(t *testing.T) {
	t.Parallel()
	x := setup(t)
	x.target.Settings.SnapshotRetention = 3
	x.d.Proofs = &proofStore{}
	var replay atomic.Bool
	var old map[string]any
	x.rewrite(t, "/v2/sandboxes/og-a", func(body map[string]any) {
		if replay.Load() {
			body["sandbox"], body["session"] = old["sandbox"], old["session"]
		} else if body["sandbox"].(map[string]any)["status"] == "stopped" && old == nil {
			old = body
		}
	})
	req := x.req("ins_a", "")
	for range 2 {
		require.NoError(t, x.d.Ensure(t.Context(), x.target, req))
		require.NoError(t, x.d.Stop(t.Context(), x.target, provider.StopRequest{Instance: req.Instance}))
	}
	replay.Store(true)
	x.restart()
	require.ErrorIs(t, x.d.Delete(t.Context(), x.target, provider.DeleteRequest{Instance: req.Instance}), ErrOwnership)
	require.Zero(t, countCalls(x.f, "DELETE "))
}

func TestStoppedSessionMayReferToItsPreviousBootSnapshot(t *testing.T) {
	t.Parallel()
	x := setup(t)
	x.d.Proofs = &proofStore{}
	var source atomic.Value
	x.rewrite(t, "/v2/sandboxes/og-a", func(body map[string]any) {
		if prior := source.Load(); prior != nil {
			body["session"].(map[string]any)["sourceSnapshotId"] = prior
		}
	})
	req := x.req("ins_a", "")
	require.NoError(t, x.d.Ensure(t.Context(), x.target, req))
	x.f.Expire("og-a")
	sourceID := x.f.Get("og-a").CurrentSnapshot
	require.NoError(t, x.d.Ensure(t.Context(), x.target, req))
	source.Store(sourceID)
	x.f.Expire("og-a")
	require.NotEqual(t, sourceID, x.f.Get("og-a").CurrentSnapshot)
	stopped, known, err := x.d.IsStopped(t.Context(), x.target, req.Instance)
	require.NoError(t, err)
	require.True(t, stopped && known)
}

func TestRecheckRefusesTransitionalSessionBeforeToken(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"pending", "snapshotting"} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			x := setup(t)
			req := x.req("ins_a", "")
			require.NoError(t, x.d.Ensure(t.Context(), x.target, req))
			var reads atomic.Int32
			x.rewrite(t, "/v2/sandboxes/og-a", func(body map[string]any) {
				if reads.Add(1) > 1 {
					body["session"].(map[string]any)["status"] = status
				}
			})
			err := x.d.DeliverToken(t.Context(), x.target, req.Instance, "ogi_next")
			require.ErrorIs(t, err, errSnapshotBusy)
			s, _ := x.f.Session("og-a")
			require.Empty(t, s.Tokens)
		})
	}
}

func TestLegacyRunningSnapshotRequiresAnOwnedSourceSession(t *testing.T) {
	t.Parallel()
	for _, defect := range []string{"foreign", "missing", "unverified", "valid"} {
		t.Run(defect, func(t *testing.T) {
			t.Parallel()
			x := setup(t)
			ctx := t.Context()
			req := x.req("ins_a", "")
			require.NoError(t, x.d.Ensure(ctx, x.target, req))
			x.f.Expire("og-a")
			require.NoError(t, x.d.Ensure(ctx, x.target, req))
			source := x.f.Snapshots("og-a")[0].SourceSessionID
			store := &proofStore{}
			x.d.Proofs = store
			x.intercept(t, func(w http.ResponseWriter, r *http.Request) bool {
				if r.URL.Path == "/v2/sandboxes/sessions/"+source {
					if defect == "missing" {
						w.WriteHeader(http.StatusNotFound)
						return true
					}
					if defect == "foreign" {
						_ = json.NewEncoder(w).Encode(map[string]any{"session": map[string]any{
							"id": source, "projectId": x.f.ProjectID, "sourceSandboxName": "og-other", "status": "stopped",
						}})
						return true
					}
				}
				if defect == "unverified" && r.URL.Path == "/v2/sandboxes/og-a" {
					rec := httptest.NewRecorder()
					x.f.API.Config.Handler.ServeHTTP(rec, r)
					var body map[string]any
					_ = json.Unmarshal(rec.Body.Bytes(), &body)
					delete(body["session"].(map[string]any), "sourceSnapshotId")
					_ = json.NewEncoder(w).Encode(body)
					return true
				}
				return false
			})
			err := x.d.DeliverToken(ctx, x.target, req.Instance, "ogi_next")
			s, _ := x.f.Session("og-a")
			if defect == "valid" {
				require.NoError(t, err)
				require.Contains(t, string(store.raw), source)
				require.Len(t, s.Tokens, 1)
			} else {
				require.ErrorIs(t, err, ErrOwnership)
				require.Empty(t, s.Tokens)
				require.Nil(t, store.raw)
			}
		})
	}
}

func TestDeleteDoesNotFollowAReplacementWhileBusy(t *testing.T) {
	t.Parallel()
	x := setup(t)
	ctx := t.Context()
	req := x.req("ins_a", "")
	require.NoError(t, x.d.Ensure(ctx, x.target, req))
	var first atomic.Bool
	x.rewrite(t, "/v2/sandboxes/og-a", func(body map[string]any) {
		if !first.Swap(true) {
			body["sandbox"].(map[string]any)["currentSessionId"] = "sbx_busy"
			ss := body["session"].(map[string]any)
			ss["status"], ss["id"] = "pending", "sbx_busy"
		}
	})
	require.ErrorIs(t, x.d.Delete(ctx, x.target, provider.DeleteRequest{Instance: req.Instance}), ErrOwnership)
	require.Zero(t, countCalls(x.f, "DELETE "))
}

func TestCleanupRejectsConflictingFinalSnapshot(t *testing.T) {
	t.Parallel()
	x := setup(t)
	x.d.Proofs = &proofStore{}
	x.intercept(t, func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodDelete || r.URL.Path != "/v2/sandboxes/og-a" {
			return false
		}
		rec := httptest.NewRecorder()
		x.f.API.Config.Handler.ServeHTTP(rec, r)
		var body map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		body["sandbox"].(map[string]any)["currentSnapshotId"] = "snap_wrong"
		_ = json.NewEncoder(w).Encode(body)
		return true
	})
	ctx := t.Context()
	req := x.req("ins_a", "")
	require.NoError(t, x.d.Ensure(ctx, x.target, req))
	del := provider.DeleteRequest{Instance: req.Instance}
	require.ErrorIs(t, x.d.Delete(ctx, x.target, del), ErrOwnership)
	require.Nil(t, x.f.Get("og-a"))
	require.Zero(t, countCalls(x.f, "DELETE /v2/sandboxes/snapshots/"))
	x.restart()
	require.NoError(t, x.d.Delete(ctx, x.target, del))
	require.Empty(t, x.f.Snapshots("og-a"))
}

func TestCreateAndResumePinPendingSession(t *testing.T) {
	t.Parallel()
	for _, stage := range []string{"create", "resume"} {
		for _, outcome := range []string{"ready", "replaced", "no tags"} {
			t.Run(stage+" "+outcome, func(t *testing.T) {
				t.Parallel()
				x := setup(t)
				x.d.Proofs = &proofStore{}
				var starts atomic.Int32
				x.intercept(t, func(w http.ResponseWriter, r *http.Request) bool {
					start := stage == "create" && r.URL.Path == "/v3/sandboxes" || stage == "resume" && r.URL.Query().Get("resume") == "true"
					if !start {
						return false
					}
					starts.Add(1)
					rec := httptest.NewRecorder()
					x.f.API.Config.Handler.ServeHTTP(rec, r)
					var body map[string]any
					_ = json.Unmarshal(rec.Body.Bytes(), &body)
					ss, sb := body["session"].(map[string]any), body["sandbox"].(map[string]any)
					ss["status"] = "pending"
					switch outcome {
					case "replaced":
						ss["id"], sb["currentSessionId"] = "sbx_pending", "sbx_pending"
					case "no tags":
						delete(sb, "tags")
					}
					_ = json.NewEncoder(w).Encode(body)
					return true
				})
				ctx := t.Context()
				req := x.req("ins_a", "")
				if stage == "resume" {
					require.NoError(t, x.d.Ensure(ctx, x.target, req))
					x.f.Expire("og-a")
				}
				err := x.d.EnsureWithToken(ctx, x.target, req, "ogi_pending")
				require.Equal(t, int32(1), starts.Load())
				s, _ := x.f.Session("og-a")
				if outcome == "ready" {
					require.NoError(t, err)
					require.Len(t, s.Tokens, 1)
				} else {
					require.ErrorIs(t, err, ErrOwnership)
					require.Empty(t, s.Tokens)
					require.False(t, s.InitRunning)
				}
			})
		}
	}
}

func TestSnapshotListRejectsContradictoryScopeAndCount(t *testing.T) {
	t.Parallel()
	for _, field := range []string{"teamId", "projectId", "sandboxName", "count"} {
		t.Run(field, func(t *testing.T) {
			t.Parallel()
			x := setup(t)
			x.rewrite(t, "/v2/sandboxes/snapshots", func(body map[string]any) {
				item := map[string]any{"id": "snap_1", "sourceSessionId": "sbx_1", "status": "created"}
				body["snapshots"] = []any{item}
				if field != "count" {
					body["pagination"].(map[string]any)["count"] = 1
					item[field] = ""
				}
			})
			_, err := x.d.snapshots(t.Context(), x.target, "og-a")
			require.ErrorIs(t, err, ErrOwnership)
		})
	}
}
