//go:build integration

package test

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/app/gatewayapp"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pki"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tunnel"
)

//nolint:gosec // 测试用的假密钥
func TestModelGatewayRevocation(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	ctx := context.Background()
	fixture, err := os.ReadFile("../internal/modelgateway/testdata/anthropic_messages.sse")
	if err != nil {
		t.Fatal(err)
	}
	upstreamCalls := make(chan string, 64)
	hold := make(chan struct{}, 2)
	cancelled := make(chan string, 2)
	upstream := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		upstreamCalls <- r.URL.Path
		rw.Header().Set("Content-Type", "text/event-stream")
		select {
		case <-hold:
			_, _ = io.WriteString(rw, ": ping\n\n")
			rw.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
				cancelled <- r.URL.Path
			case <-time.After(8 * time.Second):
			}
			return
		default:
		}
		if r.URL.Path == "/v1/messages" {
			_, _ = rw.Write(fixture)
			return
		}
		_, _ = io.WriteString(rw, "data: ok\n\n")
	}))
	defer upstream.Close()

	r := c.do(http.MethodPost, "/model-providers", map[string]any{
		"type": "openai", "name": "revoke", "base_url": upstream.URL + "/v1", "api_key": "sk-REVOKE-PROVIDER-KEY",
		"models": []map[string]any{{"slug": "gpt-test"}}, "allowed_project_ids": []string{w.p1},
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	substituteID := r.str("id")
	r = c.do(http.MethodPost, "/model-gateway/providers", map[string]any{
		"plugin_key": "opengent", "name": "anthropic-revoke", "upstream_provider": "anthropic",
		"upstream_base_url": "https://upstream.example.com", "allowed_project_ids": []string{w.p1},
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	gatewayProvider := r.str("id")
	expect(t, c.do(http.MethodPost, "/model-gateway/providers/"+gatewayProvider+"/accounts",
		map[string]any{"account_label": "a", "auth_kind": "api_key", "api_key": "sk-ant-REVOKE-ACCOUNT"}, bearer(w.adminA), h), http.StatusCreated, "")
	expect(t, c.do(http.MethodPost, "/model-gateway/providers/"+gatewayProvider+"/models", map[string]any{
		"backend_model": "claude-backend", "model_slug": "claude-backend", "protocols": []string{"anthropic"},
	}, bearer(w.adminA), h), http.StatusCreated, "")
	r = c.do(http.MethodPost, "/model-route-groups", map[string]any{
		"name": "claude", "model_slug": "claude-revoke", "allowed_project_ids": []string{w.p1},
		"members": []any{map[string]any{"provider_id": gatewayProvider, "backend_model": "claude-backend", "protocol": "anthropic"}},
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	groupID := r.str("id")
	expect(t, c.do(http.MethodPost, "/model-route-groups/"+groupID+":publish", map[string]any{"expected_version": 1}, bearer(w.adminA), h), http.StatusOK, "")
	exec := func(scope store.Scope, sql string, args ...any) {
		t.Helper()
		if err := db.WithScopeTx(ctx, scope, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, sql, args...)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	exec(store.Scope{TenantID: w.tenantA}, `UPDATE model_gateway_providers SET upstream_base_url = $2 WHERE tenant_id = $1 AND id = $3`,
		w.tenantA, upstream.URL, gatewayProvider)
	syncGatewayProviderSecretBindingsForTest(t, w.tenantA, gatewayProvider)

	rv := useDefaultRuntime(t, c, w.super, fakeDigestImage())
	newInstance := func(owner string) (string, *runtimeagent.Identity) {
		t.Helper()
		id := ids.New(ids.Instance)
		if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
			if _, err := q.CreateInstance(ctx, sqlc.CreateInstanceParams{
				ID: id, TenantID: w.tenantA, ProjectID: w.p1, OwnerID: owner, Name: "rv-" + id[len(id)-6:], InstanceClass: "standard-2c4g",
				CpuMillis: 1000, MemoryBytes: 2 << 30, DiskBytes: 10 << 30, RuntimeVersionID: rv, Image: fakeDigestImage(), SandboxLevel: "standard",
			}); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `UPDATE agent_instances SET state = 'running', desired_state = 'running' WHERE id = $1`, id)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		install := service.InstallInfo{EnrollAddr: lp.enrollAddr, ServerName: "localhost", CAFingerprint: tunnel.CertificateFingerprint(lp.built.CA.Certificate())}
		env, err := service.NewInstanceTunnelService(db, clock.Real{}, install, discard).BootstrapEnv(ctx, sqlc.AgentInstance{ID: id, TenantID: w.tenantA}, false)
		if err != nil {
			t.Fatal(err)
		}
		identity, err := runtimeagent.LoadOrEnrollIdentity(ctx, runtimeagent.IdentityConfig{
			InstanceID: id, EnrollAddr: lp.enrollAddr, ServerName: "localhost", CAFingerprint: install.CAFingerprint,
			Token: env[service.EnvTunnelToken], Dir: filepath.Join(t.TempDir(), "identity"), Version: "test", Logger: discard,
		})
		if err != nil {
			t.Fatal(err)
		}
		return id, identity
	}
	setState := func(id, state string) {
		t.Helper()
		exec(store.Scope{Platform: true}, `UPDATE agent_instances SET state = $2 WHERE id = $1`, id, state)
	}
	stateOf := func(id string) string {
		t.Helper()
		var s string
		if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT state FROM agent_instances WHERE id = $1`, id).Scan(&s)
		}); err != nil {
			t.Fatal(err)
		}
		return s
	}

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := lis.Addr().String()
	_ = lis.Close()
	serve := func() func() {
		t.Helper()
		gcfg := &config.Gateway{
			Tunnel:  config.Tunnel{CredentialListenAddr: addr, ServerName: "localhost", NodeCertTTL: time.Hour},
			Secrets: config.Secrets{MasterKey: "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="},
			ModelGateway: config.ModelGateway{
				Enabled: true, MaxRequestBytes: 1 << 20, RequestReadTimeout: time.Minute, MaxAttempts: 3, AffinityTTL: time.Hour,
			},
		}
		stop, _, err := gatewayapp.ServeCredentials(gcfg, db, lp.built.CA, clock.Real{}, discard)
		if err != nil {
			t.Fatal(err)
		}
		eventually(t, "credential proxy listening", func() bool {
			conn, err := net.Dial("tcp", addr)
			if err == nil {
				_ = conn.Close()
			}
			return err == nil
		})
		return stop
	}
	stop := serve()
	t.Cleanup(func() { stop() })

	const gatewayBody = `{"model":"claude-revoke","stream":true,"max_tokens":16,"messages":[{"role":"user","content":"SECRET_PROMPT"}]}`
	const substituteBody = `{"model":"gpt-test","messages":[{"role":"user","content":"SECRET_PROMPT"}]}`
	try := func(id *runtimeagent.Identity, gateway bool) (int, error) {
		client, err := id.CredentialClient("localhost", "")
		if err != nil {
			return 0, err
		}
		path, body := "/p/"+substituteID+"/chat/completions", substituteBody
		if gateway {
			path, body = "/m/anthropic/v1/messages", gatewayBody
		}
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://"+addr+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer og-ph-placeholder")
		resp, err := client.Do(req)
		if err != nil {
			return 0, err
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		return resp.StatusCode, nil
	}
	drainUpstream := func() int {
		n := 0
		for {
			select {
			case <-upstreamCalls:
				n++
			case <-time.After(200 * time.Millisecond):
				return n
			}
		}
	}
	expectBoth := func(what string, id *runtimeagent.Identity, gatewayStatus, substituteStatus int) {
		t.Helper()
		for _, tc := range []struct {
			gateway bool
			want    int
		}{{true, gatewayStatus}, {false, substituteStatus}} {
			got, err := try(id, tc.gateway)
			if err != nil {
				t.Fatalf("%s (gateway=%v): %v", what, tc.gateway, err)
			}
			if got != tc.want {
				t.Fatalf("%s (gateway=%v): status %d, want %d", what, tc.gateway, got, tc.want)
			}
		}
		calls := drainUpstream()
		want := 0
		for _, s := range []int{gatewayStatus, substituteStatus} {
			if s == http.StatusOK {
				want++
			}
		}
		if calls != want {
			t.Fatalf("%s: %d upstream calls, want %d", what, calls, want)
		}
	}
	memberID := mustUserID(t, c, w.memberA)
	ok, denied := http.StatusOK, http.StatusForbidden

	inst, identity := newInstance(memberID)
	expectBoth("baseline", identity, ok, ok)
	client, err := identity.CredentialClient("localhost", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []struct{ method, path string }{
		{http.MethodGet, "/m/anthropic/v1/messages/batches"},
		{http.MethodPost, "/m/anthropic/v1/messages/batches"},
		{http.MethodGet, "/m/anthropic/v1/messages/batches/msgbatch_1/results"},
		{http.MethodGet, "/m/chat/v1/files"},
		{http.MethodDelete, "/m/chat/v1/files/file_1"},
		{http.MethodPost, "/m/chat/v1/fine_tuning/jobs"},
		{http.MethodGet, "/m/responses/v1/responses/resp_1"},
	} {
		req, _ := http.NewRequest(d.method, "https://"+addr+d.path, strings.NewReader(gatewayBody))
		req.Header.Set("Authorization", "Bearer og-ph-placeholder")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("%s %s: %d", d.method, d.path, resp.StatusCode)
		}
	}
	if n := drainUpstream(); n != 0 {
		t.Fatalf("non-inference endpoints reached the upstream %d times", n)
	}

	setState(inst, "stopping")
	expectBoth("stopping (drain)", identity, denied, denied)
	setState(inst, "stopped")
	expectBoth("stopped", identity, denied, denied)

	setState(inst, "hibernated")
	expectBoth("hibernated", identity, denied, denied)
	setState(inst, "waking")
	expectBoth("waking", identity, ok, ok)
	setState(inst, "running")
	expectBoth("woken", identity, ok, ok)

	var streams sync.WaitGroup
	startStream := func(id *runtimeagent.Identity, gateway bool) {
		t.Helper()
		hold <- struct{}{}
		streams.Go(func() { _, _ = try(id, gateway) })
		select {
		case <-upstreamCalls:
		case <-time.After(5 * time.Second):
			t.Fatal("credential stream never reached upstream")
		}
	}
	expectCancelled := func(paths ...string) {
		t.Helper()
		deadline := time.After(3 * time.Second)
		var got []string
		for range paths {
			select {
			case path := <-cancelled:
				got = append(got, path)
			case <-deadline:
				t.Fatalf("expected cancelled streams %v, got %v", paths, got)
			}
		}
		streams.Wait()
		slices.Sort(got)
		if !slices.Equal(got, paths) {
			t.Fatalf("expected cancelled streams %v, got %v", paths, got)
		}
	}
	inst3, identity3 := newInstance(memberID)
	startStream(identity3, false)
	oldClient, _ := identity3.CredentialClient("localhost", "")
	before, _ := identity3.Certificate()
	_, csr, _ := pki.NewKeyAndCSR(inst3)
	resp, err := oldClient.Post("https://"+addr+"/v1/certificate", "application/pkcs10", bytes.NewReader(csr))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || lp.instanceCertSerial(t, inst3) == before.Leaf.SerialNumber.Text(16) {
		t.Fatalf("renewal: %d", resp.StatusCode)
	}
	expectCancelled("/v1/chat/completions")
	expectBoth("superseded certificate", identity3, denied, denied)

	for _, tc := range []struct {
		name, revoke, restore string
		scope                 store.Scope
	}{
		{"account disabled", `UPDATE users SET status = 'disabled' WHERE id = $1`, `UPDATE users SET status = 'active' WHERE id = $1`, store.Scope{Platform: true}},
		{
			"membership disabled", `UPDATE memberships SET status = 'disabled' WHERE user_id = $1 AND tenant_id = $2`,
			`UPDATE memberships SET status = 'active' WHERE user_id = $1 AND tenant_id = $2`,
			store.Scope{TenantID: w.tenantA},
		},
		{
			"removed from project", `DELETE FROM project_members WHERE user_id = $1 AND tenant_id = $2 AND project_id = $3`,
			`INSERT INTO project_members (project_id, tenant_id, user_id, role) VALUES ($3, $2, $1, 'project_member')`,
			store.Scope{TenantID: w.tenantA},
		},
		{
			"project archived", `UPDATE projects SET status = 'archived' WHERE tenant_id = $2 AND id = $3 AND $1 <> ''`,
			`UPDATE projects SET status = 'active' WHERE tenant_id = $2 AND id = $3 AND $1 <> ''`,
			store.Scope{TenantID: w.tenantA},
		},
	} {
		args := []any{memberID}
		if strings.Contains(tc.revoke, "$2") {
			args = append(args, w.tenantA)
		}
		if strings.Contains(tc.revoke, "$3") {
			args = append(args, w.p1)
		}
		exec(tc.scope, tc.revoke, args...)
		expectBoth(tc.name, identity, denied, denied)
		if s := stateOf(inst); s != "running" {
			t.Fatalf("%s: instance state %s", tc.name, s)
		}
		exec(tc.scope, tc.restore, args...)
		expectBoth(tc.name+" restored", identity, ok, ok)
	}

	disabledUser := createRevocationMember(t, w, "rv-disabled")
	_, identityD := newInstance(disabledUser)
	expectBoth("member before disable", identityD, ok, ok)
	expect(t, c.do(http.MethodDelete, "/tenants/"+w.slugA+"/members/"+disabledUser, nil, bearer(w.adminA)), http.StatusNoContent, "")
	expectBoth("member disabled via API", identityD, denied, denied)

	removedUser := createRevocationMember(t, w, "rv-removed")
	_, identityR := newInstance(removedUser)
	expectBoth("member before removal", identityR, ok, ok)
	expect(t, c.do(http.MethodDelete, "/projects/"+w.p1+"/members/"+removedUser, nil, bearer(w.adminA), h), http.StatusNoContent, "")
	expectBoth("member removed via API", identityR, denied, denied)

	expect(t, c.do(http.MethodPatch, "/model-route-groups/"+groupID, map[string]any{"status": "disabled"}, bearer(w.adminA), h), http.StatusOK, "")
	expectBoth("route group disabled", identity, http.StatusNotFound, ok)
	expect(t, c.do(http.MethodPatch, "/model-route-groups/"+groupID, map[string]any{"status": "published"}, bearer(w.adminA), h), http.StatusOK, "")
	expectBoth("route group republished", identity, ok, ok)
	expect(t, c.do(http.MethodPatch, "/model-route-groups/"+groupID, map[string]any{"allowed_project_ids": []string{w.p2}}, bearer(w.adminA), h), http.StatusOK, "")
	expectBoth("project removed from the route group", identity, http.StatusNotFound, ok)
	expect(t, c.do(http.MethodPatch, "/model-route-groups/"+groupID, map[string]any{"allowed_project_ids": []string{w.p1}}, bearer(w.adminA), h), http.StatusOK, "")
	expect(t, c.do(http.MethodPatch, "/model-providers/"+substituteID, map[string]any{"allowed_project_ids": []string{w.p2}}, bearer(w.adminA), h), http.StatusOK, "")
	expectBoth("project removed from the provider", identity, ok, denied)
	expect(t, c.do(http.MethodPatch, "/model-providers/"+substituteID, map[string]any{"allowed_project_ids": []string{w.p1}}, bearer(w.adminA), h), http.StatusOK, "")
	expectBoth("provider restored", identity, ok, ok)

	stop()
	if _, err := try(identity, true); err == nil {
		t.Fatal("a request must fail while the gateway is down")
	}
	stop = serve()
	expectBoth("reconnected", identity, ok, ok)

	pinned, old := newInstance(memberID)
	revoke := preparePinnedMCPRevocation(t, lp, pinned, "")
	startStream(old, true)
	startStream(old, false)
	revoke()
	expectBoth("capability revoked", old, denied, denied)
	expectCancelled("/v1/chat/completions", "/v1/messages")
	expectBoth("other instance of same owner", identity, ok, ok)

	renewalClient, err := old.CredentialClient("localhost", "")
	if err != nil {
		t.Fatal(err)
	}
	key, renewalCSR, err := pki.NewKeyAndCSR(pinned)
	if err != nil {
		t.Fatal(err)
	}
	renewal, err := renewalClient.Post("https://"+addr+"/v1/certificate", "application/pkcs10", bytes.NewReader(renewalCSR))
	if err != nil {
		t.Fatal(err)
	}
	der, err := io.ReadAll(renewal.Body)
	_ = renewal.Body.Close()
	if err != nil || renewal.StatusCode != http.StatusOK {
		t.Fatalf("pending instance renewal: %d, %v", renewal.StatusCode, err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	execPlatform(t, "UPDATE agent_instances SET capability_revocation_pending=false WHERE id=$1", pinned)
	expectBoth("superseded after recovery", old, denied, denied)
	execPlatform(t, "UPDATE agent_instances SET capability_revocation_pending=true WHERE id=$1", pinned)
	if err := old.Replace(tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}); err != nil {
		t.Fatal(err)
	}
	expectBoth("renewed but pending", old, denied, denied)
	execPlatform(t, "UPDATE agent_instances SET capability_revocation_pending=false WHERE id=$1", pinned)
	expectBoth("only remote policy pending", old, ok, ok)

	setState(inst, "delete_pending")
	expectBoth("delete pending", identity, denied, denied)
	setState(inst, "purged")
	expectBoth("purged", identity, denied, denied)

	var deniedEvents int
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM llm_usage_events WHERE tenant_id = $1 AND instance_id = $2 AND status = 'denied'`,
			w.tenantA, inst).Scan(&deniedEvents)
	}); err != nil {
		t.Fatal(err)
	}
	if deniedEvents == 0 {
		t.Fatal("denied requests must be recorded")
	}
}

func createRevocationMember(t *testing.T, w world, name string) string {
	t.Helper()
	ctx := context.Background()
	uid := createUser(t, name+"-"+w.slugA+"@example.com", "revoke-password-1")
	if err := db.WithPlatformScope(ctx, func(q *sqlc.Queries) error {
		if _, err := q.CreateMembership(ctx, sqlc.CreateMembershipParams{TenantID: w.tenantA, UserID: uid, Role: "member"}); err != nil {
			return err
		}
		_, err := q.AddProjectMember(ctx, sqlc.AddProjectMemberParams{ProjectID: w.p1, TenantID: w.tenantA, UserID: uid, Role: "project_member"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return uid
}
