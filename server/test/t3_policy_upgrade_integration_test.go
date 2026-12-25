//go:build integration

package test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestLegacyPlatformSupportURL(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	f, _, _ := lp.setupFakeNode(t)
	f.rt.managedPolicy.Store(true)
	f.forward = startFakeForward(t, lp.nodePlatform)
	ctx := t.Context()
	write := func(raw []byte) {
		t.Helper()
		require.NoError(t, db.WithPlatformScope(ctx, func(q *sqlc.Queries) error {
			_, err := q.UpdatePlatformT3Policy(ctx, raw)
			return err
		}))
	}
	var original []byte
	require.NoError(t, db.WithPlatformScope(ctx, func(q *sqlc.Queries) error {
		var err error
		original, err = q.GetPlatformT3Policy(ctx)
		return err
	}))
	defer write(original)
	policy := domain.DefaultPlatformT3Policy()
	policy.MaxRuntimeModeCeiling = domain.T3RuntimeModeAuto
	policy.AllowedClients = []string{"local-browser", "remote"}
	policy.ManagedSettings["workflowsEnabled"] = domain.T3ManagedSettingRule{Value: false, Locked: true}
	put := func(link string) response {
		return c.do(http.MethodPut, "/platform/t3-policy", map[string]any{"support_url": link}, bearer(w.super))
	}
	const fixed = "https://support.example.test/help"
	for _, tc := range []struct{ legacy, replacement string }{
		{"https://example.com:65536/help", ""},
		{"https://example.com/?q=%zz", fixed},
	} {
		policy.SupportURL = tc.legacy
		raw, err := json.Marshal(policy)
		require.NoError(t, err)
		write(raw)
		admin := c.do(http.MethodGet, "/platform/t3-policy", nil, bearer(w.super))
		expect(t, admin, http.StatusOK, "")
		require.Equal(t, tc.legacy, admin.str("support_url"))
		require.Equal(t, true, admin.body["runnable"])
		tenant := c.do(http.MethodGet, "/t3-policy", nil, bearer(w.adminA), h)
		expect(t, tenant, http.StatusOK, "")
		require.Empty(t, tenant.str("effective_support_url"))
		require.Equal(t, "auto", tenant.str("effective_max_runtime_mode"))
		expect(t, put(tc.legacy), http.StatusBadRequest, "INVALID_ARGUMENT")
		if tc.replacement == "" {
			r := c.do(http.MethodPost, "/instances", map[string]any{"name": "legacy-link", "project_id": w.p1}, bearer(w.memberA), h)
			expect(t, r, http.StatusAccepted, "")
			id := instOf(r)["id"].(string)
			lp.waitState(t, id, "running")
			cfg, err := runtimeagent.Expand(f.rt.lastConfig())
			require.NoError(t, err)
			var doc domain.ManagedPolicyDocument
			require.NoError(t, json.Unmarshal(cfg.ManagedPolicy, &doc))
			require.Empty(t, doc.SupportURL)
			require.NotNil(t, doc.Limits)
			require.Equal(t, "auto", doc.Limits.MaxRuntimeMode)
			require.Equal(t, policy.AllowedClients, doc.Limits.Clients)
			require.Equal(t, domain.ManagedPolicySetting{Value: false, Locked: true}, doc.Settings["workflowsEnabled"])
			path := "/instances/" + id
			expect(t, c.do(http.MethodGet, path+"/content-access", nil, bearer(w.memberA), h), http.StatusOK, "")
			require.Equal(t, http.StatusOK, c.do(http.MethodPost, path+":connect", nil, bearer(w.memberA), h).status)
			ticket := c.do(http.MethodPost, path+"/gateway-tickets", nil, bearer(w.memberA), h)
			require.Equal(t, http.StatusCreated, ticket.status)
			gw := startGateway(t, lp)
			result, _ := gwRequest(t, gw, http.MethodGet, id+"."+envDomain, "/_og/session?og_ticket="+ticket.str("ticket"), nil)
			require.Equal(t, http.StatusNoContent, result.StatusCode)
			var cookie *http.Cookie
			for _, entry := range result.Cookies() {
				if entry.Name == "og_gw" {
					cookie = entry
				}
			}
			require.NotNil(t, cookie)
			content, _ := gwRequest(t, gw, http.MethodGet, id+"."+envDomain, "/asset.png", map[string]string{"Cookie": "og_gw=" + cookie.Value})
			require.Equal(t, http.StatusOK, content.StatusCode)
		}
		saved := put(tc.replacement)
		expect(t, saved, http.StatusOK, "")
		require.Equal(t, tc.replacement, saved.str("support_url"))
		require.Equal(t, admin.body["allowed_clients"], saved.body["allowed_clients"])
		require.Equal(t, admin.body["managed_settings"], saved.body["managed_settings"])
		require.Equal(t, "auto", saved.str("max_runtime_mode_ceiling"))
		after := c.do(http.MethodGet, "/t3-policy", nil, bearer(w.adminA), h)
		expect(t, after, http.StatusOK, "")
		require.Equal(t, tc.replacement, after.str("effective_support_url"))
	}
}
