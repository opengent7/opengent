package e2bwire_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/e2bwire"
)

func TestTemplateInUseEarlyExitAndParity(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		totalPages int
		matchPage  int
		matchBy    string
		templateID string
		alias      string
		wantInUse  bool
		wantPages  int64
	}{
		{name: "match_page_1_by_id", totalPages: 50, matchPage: 1, matchBy: "id", templateID: "tpl_target", alias: "alias_target", wantInUse: true, wantPages: 1},
		{name: "match_page_1_by_alias", totalPages: 50, matchPage: 1, matchBy: "alias", templateID: "tpl_other", alias: "alias_target", wantInUse: true, wantPages: 1},
		{name: "match_middle_page", totalPages: 50, matchPage: 3, matchBy: "id", templateID: "tpl_target", alias: "alias_target", wantInUse: true, wantPages: 3},
		{name: "match_last_page", totalPages: 5, matchPage: 5, matchBy: "id", templateID: "tpl_target", alias: "alias_target", wantInUse: true, wantPages: 5},
		{name: "no_match_full_scan", totalPages: 5, matchPage: 0, matchBy: "id", templateID: "tpl_target", alias: "alias_target", wantInUse: false, wantPages: 5},
		{name: "empty_criteria_full_scan", totalPages: 3, matchPage: 1, matchBy: "id", templateID: "", alias: "", wantInUse: false, wantPages: 3},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv, calls := newPaginatedTemplateInUseServer(t, tc.totalPages, tc.matchPage, 0)
			client := &e2bwire.Client{HTTP: srv.Client()}
			target := sandbox.Target{Endpoint: srv.URL, APIKey: "tok_test"}

			templateID, alias := tc.templateID, tc.alias
			if tc.matchBy == "alias" {
				templateID = "tpl_unmatched"
			}
			inUse, err := client.TemplateInUse(t.Context(), target, templateID, alias)
			require.NoError(t, err)
			assert.Equal(t, tc.wantInUse, inUse)
			assert.Equal(t, tc.wantPages, calls.Load())
		})
	}
}

func TestTemplateInUseValidationAndErrorSemantics(t *testing.T) {
	t.Parallel()

	t.Run("invalid_item_before_match_fails_with_identity_error", func(t *testing.T) {
		t.Parallel()
		var pages atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			pages.Add(1)
			w.Header().Set("X-Next-Token", "p2")
			_, _ = w.Write([]byte(`[{"templateID":"../bad","alias":"alias_target"},{"templateID":"tpl_target"}]`))
		}))
		defer srv.Close()

		client := &e2bwire.Client{HTTP: srv.Client()}
		inUse, err := client.TemplateInUse(t.Context(), sandbox.Target{Endpoint: srv.URL}, "tpl_target", "alias_target")
		require.ErrorIs(t, err, sandbox.ErrTemplateIdentity)
		assert.False(t, inUse)
		assert.Equal(t, int32(1), pages.Load())
	})

	t.Run("empty_reference_before_match_fails_with_identity_error", func(t *testing.T) {
		t.Parallel()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`[{},{"templateID":"tpl_target"}]`))
		}))
		defer srv.Close()

		client := &e2bwire.Client{HTTP: srv.Client()}
		inUse, err := client.TemplateInUse(t.Context(), sandbox.Target{Endpoint: srv.URL}, "tpl_target", "alias_target")
		require.ErrorIs(t, err, sandbox.ErrTemplateIdentity)
		assert.False(t, inUse)
	})

	t.Run("match_on_page_1_exits_early_fail_closed_before_later_page_corruption", func(t *testing.T) {
		t.Parallel()
		var pages atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			n := pages.Add(1)
			if n == 1 {
				w.Header().Set("X-Next-Token", "p2")
				_, _ = w.Write([]byte(`[{"templateID":"tpl_target"}]`))
				return
			}
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer srv.Close()

		client := &e2bwire.Client{HTTP: srv.Client()}
		inUse, err := client.TemplateInUse(t.Context(), sandbox.Target{Endpoint: srv.URL}, "tpl_target", "")
		require.NoError(t, err)
		assert.True(t, inUse)
		assert.Equal(t, int32(1), pages.Load())
	})

	t.Run("server_error_on_page_2_when_no_match_on_page_1", func(t *testing.T) {
		t.Parallel()
		var pages atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if pages.Add(1) == 1 {
				w.Header().Set("X-Next-Token", "p2")
				_, _ = w.Write([]byte(`[{"templateID":"tpl_other"}]`))
				return
			}
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"message":"unavailable"}`))
		}))
		defer srv.Close()

		client := &e2bwire.Client{HTTP: srv.Client()}
		inUse, err := client.TemplateInUse(t.Context(), sandbox.Target{Endpoint: srv.URL}, "tpl_target", "")
		require.Error(t, err)
		assert.True(t, e2bwire.Unavailable(err))
		assert.False(t, inUse)
		assert.Equal(t, int32(2), pages.Load())
	})

	t.Run("context_canceled_mid_pagination", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var pages atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if pages.Add(1) == 1 {
				cancel()
				w.Header().Set("X-Next-Token", "p2")
				_, _ = w.Write([]byte(`[{"templateID":"tpl_other"}]`))
				return
			}
			_, _ = w.Write([]byte(`[]`))
		}))
		defer srv.Close()

		client := &e2bwire.Client{HTTP: srv.Client()}
		inUse, err := client.TemplateInUse(ctx, sandbox.Target{Endpoint: srv.URL}, "tpl_target", "")
		require.ErrorIs(t, err, context.Canceled)
		assert.False(t, inUse)
		assert.Equal(t, int32(1), pages.Load())
	})

	t.Run("repeated_pagination_token_on_no_match", func(t *testing.T) {
		t.Parallel()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-Next-Token", "loop")
			_, _ = w.Write([]byte(`[{"templateID":"tpl_other"}]`))
		}))
		defer srv.Close()

		client := &e2bwire.Client{HTTP: srv.Client()}
		inUse, err := client.TemplateInUse(t.Context(), sandbox.Target{Endpoint: srv.URL}, "tpl_target", "")
		require.Error(t, err)
		assert.False(t, inUse)
	})

	t.Run("remove_template_stops_after_first_matching_page", func(t *testing.T) {
		t.Parallel()
		var pages, deletes atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Method + " " + r.URL.Path {
			case "GET /templates/aliases/owned":
				_ = json.NewEncoder(w).Encode(map[string]string{"templateID": "tpl_target"})
			case "GET /v2/sandboxes":
				p := pages.Add(1)
				if p < 50 {
					w.Header().Set("X-Next-Token", strconv.Itoa(int(p)))
				}
				if p == 1 {
					_, _ = w.Write([]byte(`[{"templateID":"tpl_other"},{"templateID":"tpl_target"}]`))
					return
				}
				_, _ = w.Write([]byte(`[{"templateID":"tpl_other"}]`))
			case "DELETE /templates/tpl_target":
				deletes.Add(1)
				w.WriteHeader(http.StatusNoContent)
			default:
				t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
				w.WriteHeader(http.StatusBadRequest)
			}
		}))
		defer srv.Close()

		client := &e2bwire.Client{HTTP: srv.Client()}
		err := client.RemoveTemplate(t.Context(), sandbox.Target{Endpoint: srv.URL}, sandbox.Template{Name: "owned", ResourceID: "tpl_target"})
		require.ErrorIs(t, err, sandbox.ErrTemplateInUse)
		assert.Equal(t, int32(1), pages.Load())
		assert.Zero(t, deletes.Load())
	})
}
