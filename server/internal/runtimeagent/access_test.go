package runtimeagent

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/oginit"
)

func TestAccessManagerMutationAcknowledgements(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		legacy bool
	}{
		{"lost reply", 0, "", false},
		{"redirect", http.StatusTemporaryRedirect, "", false},
		{"forbidden", 403, "", false},
		{"expired after renewal", 401, "", false},
		{"revoked", 409, "", false},
		{"unavailable", 503, "", false},
		{"missing fields", 200, "{}", false},
		{"null", 200, "null", false},
		{"invalid", 200, "{\"revoked\":-1}", false},
		{"oversize", 200, "{\"revoked\":1,\"id\":\"id\",\"credential\":\"stub\"}" + strings.Repeat(" ", 64<<10), false},
		{"missing route", 404, "", true},
		{"method unavailable", 405, "", true},
		{"not implemented", 501, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var redirects atomic.Int32
			rt := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/unexpected" {
					redirects.Add(1)
					_, _ = fmt.Fprint(w, "{\"id\":\"id\",\"credential\":\"stub\",\"revoked\":1}")
					return
				}
				if tc.status == 0 {
					panic(http.ErrAbortHandler)
				}
				w.Header().Set("Location", "/unexpected")
				w.WriteHeader(tc.status)
				_, _ = fmt.Fprint(w, tc.body)
			}))
			defer rt.Close()
			init := &stubAccessInit{}
			mgr := newAccessManager(init, rt.Listener.Addr().String())
			_, pairErr := mgr.issuePairing(t.Context(), nil, "")
			_, revokeErr := mgr.revokeSessions(t.Context(), "")
			require.Zero(t, redirects.Load())
			if tc.legacy {
				require.NoError(t, pairErr)
				require.NoError(t, revokeErr)
				require.Equal(t, 1, init.fallbackPairs)
				require.Equal(t, 1, init.fallbackRevs)
				return
			}
			require.Error(t, pairErr)
			require.Error(t, revokeErr)
			require.Zero(t, init.fallbackPairs)
			require.Zero(t, init.fallbackRevs)
		})
	}
}

func TestAccessManagerAdminSessionFailure(t *testing.T) {
	for _, tc := range []struct {
		name   string
		reply  *oginit.Response
		legacy bool
	}{
		{"missing command", &oginit.Response{Error: "unknown operation"}, true},
		{"ambiguous failure", &oginit.Response{Error: "unknown"}, false},
		{"refused", &oginit.Response{Error: "forbidden"}, false},
		{"stale boot", &oginit.Response{Error: "T3 authentication process changed"}, false},
		{"missing session", &oginit.Response{OK: true}, false},
		{"no response", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			legacy := &stubAccessInit{}
			init := stubInitFunc(func(ctx context.Context, req oginit.Request) (*oginit.Response, error) {
				if req.Op != oginit.OpIssueAdminSession {
					return legacy.Do(ctx, req)
				}
				if tc.reply != nil && !tc.reply.OK {
					return tc.reply, fmt.Errorf("og-init: %s", tc.reply.Error)
				}
				return tc.reply, nil
			})
			_, err := newAccessManager(init, "127.0.0.1:1").issuePairing(t.Context(), nil, "")
			if tc.legacy {
				require.NoError(t, err)
				require.Equal(t, 1, legacy.fallbackPairs)
				return
			}
			require.Error(t, err)
			require.Zero(t, legacy.fallbackPairs)
		})
	}
}

const accessGrantLabel = "opengent-share-bkg_01234567890123456789012345"

func TestAccessRevocationScope(t *testing.T) {
	for _, tc := range []struct {
		body       string
		label      string
		wantStatus int
	}{
		{"", "", 200},
		{"{}", "", 200},
		{fmt.Sprintf(`{"label":%q}`, accessGrantLabel), accessGrantLabel, 200},
		{`{"label":""}`, "", 400},
		{`{"label":null}`, "", 400},
		{`{"label":"bad"}`, "", 400},
		{`{"labels":"bad"}`, "", 400},
		{`{"scopes":[]}`, "", 400},
		{`{"Label":""}`, "", 400},
		{fmt.Sprintf(`{"label":%q,"l\u0061bel":""}`, accessGrantLabel), "", 400},
		{`{}{}`, "", 400},
		{"null", "", 400},
		{"{}" + strings.Repeat(" ", 4096), "", 400},
	} {
		init := stubInitFunc(func(_ context.Context, req oginit.Request) (*oginit.Response, error) {
			require.Equal(t, 200, tc.wantStatus, "invalid request reached og-init")
			require.Equal(t, oginit.OpRevokeSessions, req.Op)
			require.Equal(t, tc.label, req.Label)
			return &oginit.Response{OK: true}, nil
		})
		a := Agent{access: newAccessManager(init, "")}
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, "/v1/sessions:revoke", strings.NewReader(tc.body))
		a.revokeSessions(w, r)
		require.Equal(t, tc.wantStatus, w.Code)
	}
}

func TestAccessRevocationClient(t *testing.T) {
	for _, tc := range []struct {
		name  string
		label string
		reply string
		ok    bool
	}{
		{"success", accessGrantLabel, `{"revoked":1}`, true},
		{"idempotent", accessGrantLabel, `{"revoked":0}`, true},
		{"missing", accessGrantLabel, "{}", false},
		{"nil", accessGrantLabel, `{"revoked":null}`, false},
		{"negative", accessGrantLabel, `{"revoked":-1}`, false},
		{"duplicate", accessGrantLabel, `{"revoked":0,"revoked":1}`, false},
		{"trailing", accessGrantLabel, `{"revoked":1}{}`, false},
		{"empty label", "", `{"revoked":1}`, false},
		{"wrong label", "opengent", `{"revoked":1}`, false},
		{"redirect", accessGrantLabel, "redirect", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			c := descriptorClient(t, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if tc.reply == "redirect" {
					if r.URL.Path == "/other" {
						_, _ = fmt.Fprint(w, `{"revoked":1}`)
					} else {
						http.Redirect(w, r, "/other", http.StatusTemporaryRedirect)
					}
					return
				}
				_, _ = fmt.Fprint(w, tc.reply)
			})
			defer c.Close()
			_, err := c.RevokeLabeledSessions(t.Context(), tc.label)
			if tc.label != accessGrantLabel {
				require.Zero(t, calls.Load())
			} else {
				require.EqualValues(t, 1, calls.Load())
			}
			if tc.ok {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
		})
	}
}

func TestAccessPairingReceipt(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		valid      bool
	}{
		{"owner legacy", `{"id":"pair","credential":"fixture"}`, true},
		{"current", `{"id":"pair","credential":"fixture","scopes":["orchestration:read"],"expires_at":"2026-03-01T01:00:00Z","extra":1}`, true},
		{"native", `{"id":"pair","credential":"fixture","scopes":["orchestration:read"],"expiresAt":"2026-03-01T01:00:00Z"}`, true},
		{"conflicting expiry", `{"id":"pair","credential":"fixture","expiresAt":"a","expires_at":"b"}`, false},
		{"null", "null", false},
		{"empty", "{}", false},
		{"missing id", `{"credential":"fixture"}`, false},
		{"missing credential", `{"id":"pair"}`, false},
		{"blank id", `{"id":"  ","credential":"fixture"}`, false},
		{"oversize id", `{"id":"` + strings.Repeat("i", 257) + `","credential":"fixture"}`, false},
		{"blank credential", `{"id":"pair","credential":" "}`, false},
		{"credential as id", `{"id":"fixture","credential":"fixture"}`, false},
		{"duplicate id", `{"id":"first","i\u0064":"pair","credential":"fixture"}`, false},
		{"ambiguous id", `{"ID":"first","id":"pair","credential":"fixture"}`, false},
		{"trailing", `{"id":"pair","credential":"fixture"}{}`, false},
		{"oversize", `{"id":"pair","credential":"fixture"}` + strings.Repeat(" ", 1<<20), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := descriptorClient(t, func(w http.ResponseWriter, _ *http.Request) {
				_, _ = fmt.Fprint(w, tc.body)
			})
			p, err := c.IssuePairing(t.Context())
			if tc.valid {
				require.NoError(t, err)
				require.Equal(t, "pair", p.ID)
				require.Equal(t, "fixture", p.Credential)
				if tc.name != "owner legacy" {
					require.Equal(t, "2026-03-01T01:00:00Z", p.ExpiresAt)
					require.Equal(t, oginit.ReaderScopes, p.Scopes)
				}
				return
			}
			require.Error(t, err)
			require.NotContains(t, err.Error(), "fixture")
			require.Empty(t, p)
		})
	}
}

func TestAccessAbortRequest(t *testing.T) {
	for _, body := range []string{
		`{}`, `null`, `{"id":""}`, `{"id":" pair"}`, `{"ID":"pair"}`,
		`{"id":"one","i\u0064":"two"}`, `{"id":"pair"}{}`, `{"id":"pair","label":"label"}`,
		`{"id":"` + strings.Repeat("i", 257) + `"}`, `{"id":"pair"}` + strings.Repeat(" ", 4096),
	} {
		a := Agent{access: newAccessManager(stubInitFunc(func(context.Context, oginit.Request) (*oginit.Response, error) {
			t.Fatal("invalid abort request reached og-init")
			return nil, nil
		}), "")}
		w := httptest.NewRecorder()
		a.abortPairing(w, httptest.NewRequest(http.MethodPost, "/v1/pairing:abort", strings.NewReader(body)))
		require.Equal(t, http.StatusBadRequest, w.Code)
	}
}

func TestAccessClientBoundaries(t *testing.T) {
	var calls atomic.Int32
	c := descriptorClient(t, func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		http.Error(w, "private-fixture", http.StatusBadGateway)
	})
	ctx := t.Context()
	_, err := c.IssueBreakGlassPairing(ctx, nil, "")
	require.Error(t, err)
	_, err = c.IssueBreakGlassPairing(ctx, oginit.MemberScopes, accessGrantLabel)
	require.Error(t, err)
	require.Error(t, c.AbortPairing(ctx, "  "))
	require.Zero(t, calls.Load())
	_, issueErr := c.IssuePairing(ctx)
	_, grantErr := c.IssueBreakGlassPairing(ctx, oginit.ReaderScopes, accessGrantLabel)
	_, revokeErr := c.RevokeLabeledSessions(ctx, accessGrantLabel)
	for _, err := range []error{issueErr, grantErr, revokeErr, c.AbortPairing(ctx, "pair")} {
		var se *StatusError
		require.ErrorAs(t, err, &se)
		require.Equal(t, http.StatusBadGateway, se.Code)
		require.Empty(t, se.Body)
		require.NotContains(t, err.Error(), "private-fixture")
	}
}

func TestAccessAbortReceipt(t *testing.T) {
	for _, tc := range []struct {
		body string
		ok   bool
	}{
		{`{"aborted":true}`, true},
		{`{"ok":true,"aborted":true}`, true},
		{`{"ok":false,"aborted":true}`, false},
		{`{"aborted":false,"aborted":true}`, false},
		{`{"aborted":null}`, false},
		{`{"ok":true}`, false},
	} {
		c := descriptorClient(t, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = fmt.Fprint(w, tc.body)
		})
		err := c.AbortPairing(t.Context(), "pair")
		require.Equal(t, tc.ok, err == nil, tc.body)
	}
}

func TestAccessDescriptorConcurrent(t *testing.T) {
	c := descriptorClient(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, `{"environmentId":"env"}`)
	})
	defer c.Close()
	errs := make(chan error, 4)
	for range cap(errs) {
		go func() {
			_, err := c.EnvironmentID(t.Context())
			errs <- err
		}()
	}
	for range cap(errs) {
		require.NoError(t, <-errs)
	}
}

func TestAccessAbortLegacyAndCancellation(t *testing.T) {
	for _, tc := range []struct {
		name  string
		reply *oginit.Response
		err   error
		want  error
	}{
		{"unsupported", &oginit.Response{Error: oginit.ErrAbortPairingUnsupported.Error()}, errors.New("og-init: unsupported"), ErrAbortPairingUnsupported},
		{"unrecognized", &oginit.Response{Error: "unknown operation"}, errors.New("og-init: unknown operation"), ErrAbortPairingUnsupported},
		{"lost", nil, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mgr := newAccessManager(stubInitFunc(func(context.Context, oginit.Request) (*oginit.Response, error) { return tc.reply, tc.err }), "")
			err := mgr.abortPairing(t.Context(), "fixture")
			require.Error(t, err)
			if tc.want != nil {
				require.ErrorIs(t, err, tc.want)
			}
		})
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	mgr := newAccessManager(&stubAccessInit{}, "127.0.0.1:1")
	_, err := mgr.issuePairing(ctx, nil, "")
	require.ErrorIs(t, err, context.Canceled)
}
