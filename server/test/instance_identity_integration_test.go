//go:build integration

package test

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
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

func TestInstanceIdentityForNodeTargets(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	ctx := context.Background()
	rv := useDefaultRuntime(t, c, w.super, fakeDigestImage())
	memberID := mustUserID(t, c, w.memberA)
	instID := ids.New(ids.Instance)
	if err := db.WithPlatformScope(ctx, func(q *sqlc.Queries) error {
		_, err := q.CreateInstance(ctx, sqlc.CreateInstanceParams{
			ID: instID, TenantID: w.tenantA, ProjectID: w.p1, OwnerID: memberID, Name: "node-identity", InstanceClass: "standard-2c4g",
			CpuMillis: 1000, MemoryBytes: 2 << 30, DiskBytes: 10 << 30, RuntimeVersionID: rv, Image: fakeDigestImage(), SandboxLevel: "standard",
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	install := service.InstallInfo{
		EnrollAddr: lp.enrollAddr, HubAddr: lp.hubAddr, ServerName: "localhost",
		CAFingerprint: tunnel.CertificateFingerprint(lp.built.CA.Certificate()),
	}
	svc := service.NewInstanceTunnelService(db, clock.Real{}, install, discard)
	env, err := svc.BootstrapEnv(ctx, sqlc.AgentInstance{ID: instID, TenantID: w.tenantA}, false)
	if err != nil {
		t.Fatal(err)
	}
	if env[service.EnvTunnelToken] == "" || env[service.EnvInstanceTunnel] != "" || env[service.EnvTunnelHub] != "" {
		t.Fatalf("node target bootstrap env: %v", env)
	}
	if _, err := service.NewInstanceTunnelService(db, clock.Real{}, service.InstallInfo{}, discard).
		BootstrapEnv(ctx, sqlc.AgentInstance{ID: instID, TenantID: w.tenantA}, false); err == nil {
		t.Fatal("bootstrap without an enrollment address must fail")
	}

	proxy, connects := startConnectProxy(t)
	dir := filepath.Join(t.TempDir(), "identity")
	cfg := runtimeagent.IdentityConfig{
		InstanceID: instID, EnrollAddr: env[service.EnvTunnelEnroll], ServerName: env[service.EnvTunnelServerName],
		CAFingerprint: env[service.EnvTunnelCAFingerprint], Token: env[service.EnvTunnelToken], Dir: dir,
		EgressProxy: "http://" + proxy, Version: "test", Logger: discard,
	}
	ectx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	id, err := runtimeagent.LoadOrEnrollIdentity(ectx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if connects.Load() == 0 {
		t.Fatal("enrollment must go through the egress proxy")
	}
	crt, _ := id.Certificate()
	var serial string
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT tunnel_cert_serial FROM agent_instances WHERE id = $1`, instID).Scan(&serial)
	}); err != nil {
		t.Fatal(err)
	}
	if serial != crt.Leaf.SerialNumber.Text(16) {
		t.Fatalf("registered serial %q, certificate %q", serial, crt.Leaf.SerialNumber.Text(16))
	}
	if st, err := os.Stat(dir); err != nil || st.Mode().Perm() != 0o700 {
		t.Fatalf("identity directory mode: %v %v", st.Mode(), err)
	}
	for _, f := range []string{"instance.pem", "instance-key.pem", "ca.pem"} {
		if st, err := os.Stat(filepath.Join(dir, f)); err != nil || st.Mode().Perm() != 0o600 {
			t.Fatalf("%s mode: %v %v", f, st, err)
		}
	}

	before := connects.Load()
	again, err := runtimeagent.LoadOrEnrollIdentity(ectx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if c2, _ := again.Certificate(); c2.Leaf.SerialNumber.Cmp(crt.Leaf.SerialNumber) != 0 || connects.Load() != before {
		t.Fatal("a restarted runtime agent must reuse the saved certificate")
	}
	other := cfg
	other.InstanceID = ids.New(ids.Instance)
	if _, err := runtimeagent.LoadOrEnrollIdentity(ectx, other); err == nil {
		t.Fatal("a certificate of another instance was accepted")
	}

	for _, f := range []string{"instance.pem", "instance-key.pem"} {
		_ = os.Remove(filepath.Join(dir, f))
	}
	if _, err := runtimeagent.LoadOrEnrollIdentity(ectx, cfg); err == nil {
		t.Fatal("a used bootstrap token was accepted again")
	}
	fresh, err := svc.BootstrapEnv(ctx, sqlc.AgentInstance{ID: instID, TenantID: w.tenantA}, false)
	if err != nil {
		t.Fatal(err)
	}
	tokenFile := filepath.Join(dir, runtimeagent.BootstrapTokenFile)
	if err := os.WriteFile(tokenFile, []byte(fresh[service.EnvTunnelToken]+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := runtimeagent.LoadOrEnrollIdentity(ectx, cfg); err != nil {
		t.Fatalf("enroll with the delivered token: %v", err)
	}
	if _, err := os.Stat(tokenFile); !os.IsNotExist(err) {
		t.Fatalf("the delivered token must be removed after use: %v", err)
	}
}

func startConnectProxy(t *testing.T) (string, *atomic.Int32) {
	t.Helper()
	var n atomic.Int32
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			http.Error(w, "CONNECT only", http.StatusMethodNotAllowed)
			return
		}
		n.Add(1)
		up, err := net.DialTimeout("tcp", r.Host, 5*time.Second)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		hj, _ := w.(http.Hijacker)
		conn, _, err := hj.Hijack()
		if err != nil {
			_ = up.Close()
			return
		}
		_, _ = conn.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n"))
		go func() { _, _ = io.Copy(up, conn); _ = up.Close() }()
		go func() { _, _ = io.Copy(conn, up); _ = conn.Close() }()
	})}
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(func() { _ = srv.Close() })
	return lis.Addr().String(), &n
}

func TestCredentialSubstitution(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	ctx := context.Background()
	const key = "sk-real-provider-key-0001"
	seen := make(chan string, 8)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen <- r.URL.Path + " " + r.Header.Get("Authorization") + " " + r.Header.Get("X-Api-Key")
		_, _ = io.WriteString(w, "data: ok\n\n")
	}))
	defer upstream.Close()
	r := c.do(http.MethodPost, "/model-providers", map[string]any{
		"type": "openai", "name": "gw", "base_url": upstream.URL + "/v1", "api_key": key,
		"models": []map[string]any{{"slug": "gpt-test"}}, "allowed_project_ids": []string{w.p1},
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	providerID := r.str("id")

	rv := useDefaultRuntime(t, c, w.super, fakeDigestImage())
	memberID := mustUserID(t, c, w.memberA)
	newInstance := func(project string) (string, *runtimeagent.Identity) {
		t.Helper()
		id := ids.New(ids.Instance)
		if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
			if _, err := q.CreateInstance(ctx, sqlc.CreateInstanceParams{
				ID: id, TenantID: w.tenantA, ProjectID: project, OwnerID: memberID, Name: "cred-" + id[len(id)-6:], InstanceClass: "standard-2c4g",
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
	inst, identity := newInstance(w.p1)

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := lis.Addr().String()
	_ = lis.Close()
	gcfg := &config.Gateway{
		Tunnel:       config.Tunnel{CredentialListenAddr: addr, ServerName: "localhost", NodeCertTTL: time.Hour},
		Secrets:      config.Secrets{MasterKey: "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="},
		ModelGateway: config.ModelGateway{Enabled: true},
	}
	stop, _, err := gatewayapp.ServeCredentials(gcfg, db, lp.built.CA, clock.Real{}, discard)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	callPath := func(id *runtimeagent.Identity, path string) int {
		t.Helper()
		client, err := id.CredentialClient("localhost", "")
		if err != nil {
			t.Fatal(err)
		}
		req, _ := http.NewRequest(http.MethodPost, "https://"+addr+path, strings.NewReader(`{"model":"m","messages":"secret prompt"}`))
		req.Header.Set("Authorization", "Bearer og-ph-placeholder")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	call := func(id *runtimeagent.Identity, provider string) int {
		t.Helper()
		return callPath(id, "/p/"+provider+"/chat/completions")
	}
	eventually(t, "credential proxy listening", func() bool {
		conn, err := net.Dial("tcp", addr)
		if err == nil {
			_ = conn.Close()
		}
		return err == nil
	})

	if s := call(identity, providerID); s != http.StatusOK {
		t.Fatalf("substitution: %d", s)
	}
	if got := <-seen; got != "/v1/chat/completions Bearer "+key+" " {
		t.Fatalf("upstream saw %q", got)
	}
	if s := call(identity, "mdp_01j9z3k6x8q2w5e7r9t1y3u5i7"); s != http.StatusForbidden {
		t.Fatalf("unknown provider: %d", s)
	}
	otherID, other := newInstance(w.p2)
	if s := call(other, providerID); s != http.StatusForbidden {
		t.Fatalf("provider not allowed in the project: %d", s)
	}
	ledger := func(instanceID string) []string {
		t.Helper()
		var out []string
		if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			rows, err := tx.Query(ctx, `SELECT concat_ws('|', status, error_class, status_code, coalesce(provider_id, '-'), user_id,
				project_id, target_scope, protocol_path, method, usage_status) FROM llm_usage_events
				WHERE tenant_id = $1 AND instance_id = $2 ORDER BY occurred_at, event_id`, w.tenantA, instanceID)
			if err != nil {
				return err
			}
			out, err = pgx.CollectRows(rows, pgx.RowTo[string])
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return out
	}
	common := memberID + "|" + w.p1 + "|tenant|chat_completions|POST|unknown"
	wantLedger := []string{"succeeded|none|200|" + providerID + "|" + common, "denied|denied|403|-|" + common}
	eventually(t, "model request events", func() bool { return len(ledger(inst)) == len(wantLedger) })
	if got := ledger(inst); strings.Join(got, "\n") != strings.Join(wantLedger, "\n") {
		t.Fatalf("ledger:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(wantLedger, "\n"))
	}
	eventually(t, "denied event of another project", func() bool { return len(ledger(otherID)) == 1 })
	if got := ledger(otherID)[0]; got != "denied|denied|403|"+providerID+"|"+memberID+"|"+w.p2+"|tenant|chat_completions|POST|unknown" {
		t.Fatalf("denied event: %s", got)
	}
	var leaky []string
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT column_name::text FROM information_schema.columns
			WHERE table_name IN ('llm_usage_events', 'llm_usage_hourly')
			  AND column_name ~ '(body|prompt|content|header|message|path$|url|key$)'
			  AND column_name <> 'protocol_path'
			  AND NOT (column_name = 'messages_bytes' AND data_type IN ('integer', 'bigint'))`)
		if err != nil {
			return err
		}
		leaky, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	}); err != nil || len(leaky) != 0 {
		t.Fatalf("ledger columns that could carry content: %v %v", leaky, err)
	}

	if s := callPath(identity, "/m/anthropic/v1/messages"); s != http.StatusNotFound {
		t.Fatalf("model gateway: %d", s)
	}
	if s := callPath(identity, "/m/gemini/v1/models"); s != http.StatusNotFound {
		t.Fatalf("model gateway with an unknown protocol: %d", s)
	}
	wantLedger = append(wantLedger, "denied|denied|404|-|"+memberID+"|"+w.p1+"|tenant|model_gateway|POST|unknown")
	eventually(t, "model gateway event", func() bool { return len(ledger(inst)) == len(wantLedger) })
	if got := ledger(inst); strings.Join(got, "\n") != strings.Join(wantLedger, "\n") {
		t.Fatalf("ledger with the model gateway:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(wantLedger, "\n"))
	}

	oldClient, _ := identity.CredentialClient("localhost", "")
	before, _ := identity.Certificate()
	_, csr, _ := pki.NewKeyAndCSR(inst)
	resp, err := oldClient.Post("https://"+addr+"/v1/certificate", "application/pkcs10", bytes.NewReader(csr))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || lp.instanceCertSerial(t, inst) == before.Leaf.SerialNumber.Text(16) {
		t.Fatalf("renewal: %d", resp.StatusCode)
	}
	if s := call(identity, providerID); s != http.StatusForbidden {
		t.Fatalf("a replaced certificate must be rejected: %d", s)
	}
	if s := callPath(identity, "/m/anthropic/v1/messages"); s != http.StatusForbidden {
		t.Fatalf("the model gateway must reject a replaced certificate: %d", s)
	}

	_, fresh := newInstance(w.p1)
	if s := call(fresh, providerID); s != http.StatusOK {
		t.Fatalf("fresh instance: %d", s)
	}
	<-seen
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE agent_instances SET state = 'stopped' WHERE tenant_id = $1 AND project_id = $2 AND name LIKE 'cred-%'`, w.tenantA, w.p1)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if s := call(fresh, providerID); s != http.StatusForbidden {
		t.Fatalf("stopped instance: %d", s)
	}
	if s := callPath(fresh, "/m/chat/v1/chat/completions"); s != http.StatusForbidden {
		t.Fatalf("model gateway for a stopped instance: %d", s)
	}
}

func TestInstanceConfigSubstitutesModelKeys(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	expect(t, c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", map[string]any{
		"min_sandbox_level": "standard", "allow_member_capabilities": true, "instance_model_gateway": false,
	}, bearer(w.adminA)), http.StatusOK, "")
	r := c.do(http.MethodPost, "/model-providers", map[string]any{
		"type": "anthropic", "name": "a", "api_key": "sk-ant-real-0001", "models": []map[string]any{{"slug": "claude-x"}},
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	providerID := r.str("id")
	f, _, _ := lp.setupFakeNode(t)

	f.rt.credentialProxy.Store(runtimeagent.CredentialProxyPending)
	r = c.do(http.MethodPost, "/instances", map[string]any{"name": "subst", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	id := instOf(r)["id"].(string)
	eventually(t, "instance enters starting state while awaiting credential proxy", func() bool {
		return lp.instance(w.adminA, id).str("state") == "starting"
	})
	time.Sleep(400 * time.Millisecond)
	if f.rt.configs.Load() != 0 || lp.instance(w.adminA, id).str("state") == "running" {
		t.Fatal("configuration must wait until credential substitution is ready")
	}
	f.rt.credentialProxy.Store(runtimeagent.CredentialProxyReady)
	lp.waitState(t, id, "running")
	cfg := f.rt.lastConfig()
	if len(cfg.ModelProviders) != 1 || !cfg.ModelProviders[0].Substitute || cfg.ModelProviders[0].APIKey != "" || cfg.ModelProviders[0].ID != providerID {
		t.Fatalf("substituted providers: %+v", cfg.ModelProviders)
	}
	if auditCount(t, "useModelProviderKeys", id, "success") != 0 {
		t.Fatal("substituted keys are not delivered and must not be audited as used")
	}

	f.rt.credentialProxy.Store("")
	r = c.do(http.MethodPost, "/instances", map[string]any{"name": "direct", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	id2 := instOf(r)["id"].(string)
	lp.waitState(t, id2, "running")
	if cfg := f.rt.lastConfig(); len(cfg.ModelProviders) != 1 || cfg.ModelProviders[0].APIKey != "sk-ant-real-0001" || cfg.ModelProviders[0].Substitute {
		t.Fatalf("direct providers: %+v", cfg.ModelProviders)
	}
}
