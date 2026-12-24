package e2bwire

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
)

const (
	running = `{"sandboxID":"a","state":"running","startedAt":"2026-12-01T00:00:00Z","templateID":"tpl","metadata":{"opengent.instance":"ins","opengent.tenant":"tenant"}}`
	paused  = `{"sandboxID":"b","state":"paused","startedAt":"2026-12-01T00:00:00Z","templateID":"tpl","metadata":{"opengent.instance":"ins","opengent.tenant":"tenant"}}`
)

func TestOwnershipPagination(t *testing.T) {
	for _, tc := range []struct {
		name  string
		pages []string
		next  []string
	}{
		{"paused first", []string{"[" + paused + "," + running + "]"}, nil},
		{"running first", []string{"[" + running + "," + paused + "]"}, nil},
		{"same id twice", []string{"[" + running + "]", "[" + running + "]"}, []string{"next"}},
		{"second match", []string{"[" + paused + "]", "[" + running + "]"}, []string{"next"}},
		{"missing metadata", []string{`[{"sandboxID":"a","state":"paused"}]`}, nil},
		{"foreign tenant", []string{`[{"sandboxID":"a","state":"paused","metadata":{"opengent.instance":"ins","opengent.tenant":"foreign"}}]`}, nil},
		{"foreign instance", []string{`[{"sandboxID":"a","state":"paused","metadata":{"opengent.instance":"other","opengent.tenant":"tenant"}}]`}, nil},
		{"unexpected state", []string{`[{"sandboxID":"a","state":"starting","metadata":{"opengent.instance":"ins","opengent.tenant":"tenant"}}]`}, nil},
		{"null", []string{"null"}, nil},
		{"no body", []string{""}, nil},
		{"self loop", []string{"[]", "[]"}, []string{"one", "one"}},
		{"alternating loop", []string{"[]", "[]", "[]"}, []string{"one", "two", "one"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" {
					t.Errorf("unexpected %s", r.Method)
					w.WriteHeader(400)
					return
				}
				i := map[string]int{"": 0, "one": 1, "two": 2, "next": 1}[r.URL.Query().Get("nextToken")]
				if i < len(tc.next) {
					w.Header().Set("X-Next-Token", tc.next[i])
				}
				_, err := fmt.Fprint(w, tc.pages[i])
				assert.NoError(t, err)
			}))
			defer srv.Close()
			tgt := sandbox.Target{Endpoint: srv.URL, TenantID: "tenant"}
			c := Client{HTTP: srv.Client(), PollInterval: time.Millisecond}
			inst := provider.Instance{ID: "ins", TenantID: "tenant"}
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			_, known, err := c.IsStopped(ctx, tgt, inst)
			require.Error(t, err)
			require.False(t, known)
			absent, err := c.VerifyEphemeralAbsent(ctx, tgt, inst, "")
			require.Error(t, err)
			require.False(t, absent)
			require.Error(t, c.Delete(ctx, tgt, provider.DeleteRequest{Instance: inst}))
			require.ErrorIs(t, c.Stop(ctx, tgt, provider.StopRequest{Instance: inst, AllowAbsent: true}, nil, false), provider.ErrStopNotDispatched)
			require.Error(t, c.Renew(ctx, tgt, inst))
		})
	}
}

func TestFindUniquePausedOrRunningAcrossEmptyPages(t *testing.T) {
	for _, tc := range []struct{ name, state string }{{"paused", "paused"}, {"running", "running"}} {
		t.Run(tc.name, func(t *testing.T) {
			var pages atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, http.MethodGet, r.Method)
				assert.Equal(t, "/v2/sandboxes", r.URL.Path)
				assert.Equal(t, MetaInstance+"=ins", r.URL.Query().Get("metadata"))
				cursor := r.URL.Query().Get("nextToken")
				if pages.Add(1) == 1 {
					assert.Empty(t, cursor)
					w.Header().Set("X-Next-Token", "visible-later")
					_, err := fmt.Fprint(w, `[]`)
					assert.NoError(t, err)
					return
				}
				assert.Equal(t, "visible-later", cursor)
				_, err := fmt.Fprintf(w, `[{"sandboxID":"sb_owned","state":%q,"startedAt":"2026-12-01T00:00:00Z","metadata":{"opengent.instance":"ins","opengent.tenant":"tenant"}}]`, tc.state)
				assert.NoError(t, err)
			}))
			defer srv.Close()
			c := Client{HTTP: srv.Client()}
			tgt := sandbox.Target{Endpoint: srv.URL, TenantID: "tenant"}
			found, err := c.FindInstance(t.Context(), tgt, provider.Instance{ID: "ins", TenantID: "tenant"})
			require.NoError(t, err)
			require.NotNil(t, found)
			require.Equal(t, tc.state, found.State)
			require.Equal(t, int32(2), pages.Load())
		})
	}
}
