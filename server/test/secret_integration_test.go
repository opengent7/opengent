//go:build integration

package test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestSecrets(t *testing.T) {
	c := newClient(t, func(cfg *config.Server) { cfg.Secrets.MasterKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=" })
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)
	create := func(token string, body map[string]any) response {
		t.Helper()
		return c.do(http.MethodPost, "/secrets", body, bearer(token), h)
	}

	tenantBody := map[string]any{
		"scope": "tenant", "name": "npm-token", "type": "env", "env_name": "NPM_TOKEN",
		"value": "npm-TENANT-VALUE-1234", "allowed_project_ids": []string{w.p1},
	}
	expect(t, create(w.memberA, tenantBody), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, create(w.memberB, tenantBody), http.StatusNotFound, "NOT_FOUND")
	r := create(w.adminA, tenantBody)
	expect(t, r, http.StatusCreated, "")
	tenantSecret := r.str("id")
	if r.str("last4") != "1234" || strings.Contains(r.raw(), "TENANT-VALUE") {
		t.Fatalf("create response must not include the value: %s", r.raw())
	}
	expect(t, create(w.adminA, tenantBody), http.StatusConflict, "CONFLICT")
	bad := map[string]any{"scope": "tenant", "name": "x", "type": "env", "env_name": "PATH", "value": "v"}
	expect(t, create(w.adminA, bad), http.StatusBadRequest, "INVALID_ARGUMENT")
	bad = map[string]any{"scope": "tenant", "name": "x", "type": "env", "env_name": "X", "value": "v", "allowed_project_ids": []string{w.pB}}
	expect(t, create(w.adminA, bad), http.StatusBadRequest, "INVALID_ARGUMENT")

	projBody := func(project string) map[string]any {
		return map[string]any{"scope": "project", "project_id": project, "name": "deploy-key", "type": "file", "value": "-----KEY-----"}
	}
	r = create(w.memberA, projBody(w.p2))
	expect(t, r, http.StatusCreated, "")
	p2Secret := r.str("id")
	if r.str("file_name") != "deploy-key" {
		t.Fatalf("file name defaults to the name: %v", r.body)
	}
	expect(t, create(w.memberA, projBody(w.p1)), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, create(w.memberA, projBody(w.p3)), http.StatusNotFound, "NOT_FOUND")
	r = create(w.adminA, projBody(w.p1))
	expect(t, r, http.StatusCreated, "")
	p1Secret := r.str("id")

	r = create(w.memberA, map[string]any{"scope": "user", "name": "my-openai", "type": "env", "env_name": "OPENAI_API_KEY", "value": "sk-MEMBER-OWN-9876"})
	expect(t, r, http.StatusCreated, "")
	userSecret := r.str("id")
	expect(t, c.do(http.MethodGet, "/secrets/"+userSecret, nil, bearer(w.adminA), h), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodPatch, "/secrets/"+userSecret, map[string]any{"value": "x"}, bearer(w.adminA), h), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodGet, "/secrets/"+userSecret, nil, bearer(w.memberB), tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")

	ids := func(token, query string) map[string]bool {
		t.Helper()
		r := c.do(http.MethodGet, "/secrets"+query, nil, bearer(token), h)
		expect(t, r, http.StatusOK, "")
		if strings.Contains(r.raw(), "VALUE") || strings.Contains(r.raw(), "MEMBER-OWN") {
			t.Fatalf("list leaks values: %s", r.raw())
		}
		out := map[string]bool{}
		for _, it := range r.body["items"].([]any) {
			out[it.(map[string]any)["id"].(string)] = true
		}
		return out
	}
	if got := ids(w.memberA, ""); !got[tenantSecret] || !got[p1Secret] || !got[p2Secret] || !got[userSecret] || len(got) != 4 {
		t.Fatalf("member visibility: %v", got)
	}
	if got := ids(w.memberA, "?project_id="+w.p2); got[tenantSecret] || got[p1Secret] || !got[p2Secret] || !got[userSecret] {
		t.Fatalf("project filter: %v", got)
	}
	if got := ids(w.adminA, ""); !got[tenantSecret] || !got[p1Secret] || !got[p2Secret] || got[userSecret] {
		t.Fatalf("tenant admin visibility: %v", got)
	}
	expect(t, c.do(http.MethodGet, "/secrets?project_id="+w.p3, nil, bearer(w.memberA), h), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodGet, "/secrets/"+tenantSecret, nil, bearer(w.memberB), tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")

	expect(t, c.do(http.MethodPatch, "/secrets/"+tenantSecret, map[string]any{"value": "x"}, bearer(w.memberA), h), http.StatusForbidden, "PERMISSION_DENIED")
	r = c.do(http.MethodPatch, "/secrets/"+tenantSecret, map[string]any{"value": "npm-ROTATED-5678"}, bearer(w.adminA), h)
	expect(t, r, http.StatusOK, "")
	if r.str("last4") != "5678" {
		t.Fatalf("rotate: %v", r.body)
	}

	var leaked int
	if err := db.WithScopeTx(context.Background(), store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(context.Background(), `SELECT count(*) FROM audit_logs WHERE tenant_id = $1 AND resource_type = 'secret'
			AND (params_digest::text LIKE '%VALUE%' OR params_digest::text LIKE '%ROTATED%' OR params_digest::text LIKE '%MEMBER-OWN%')`, w.tenantA).Scan(&leaked)
	}); err != nil || leaked != 0 {
		t.Fatalf("audit leaks secret values: %d %v", leaked, err)
	}

	other := create(w.adminA, map[string]any{"scope": "tenant", "name": "tmp", "type": "file", "value": "v"})
	expect(t, other, http.StatusCreated, "")
	expect(t, c.do(http.MethodDelete, "/secrets/"+other.str("id"), nil, bearer(w.memberA), h), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodDelete, "/secrets/"+other.str("id"), nil, bearer(w.adminA), h), http.StatusNoContent, "")
	expect(t, c.do(http.MethodGet, "/secrets/"+other.str("id"), nil, bearer(w.adminA), h), http.StatusNotFound, "NOT_FOUND")
}

func TestSecretBindingsAndInjection(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	f, _, _ := lp.setupFakeNode(t)
	secret := func(token string, body map[string]any) string {
		t.Helper()
		r := c.do(http.MethodPost, "/secrets", body, bearer(token), h)
		expect(t, r, http.StatusCreated, "")
		return r.str("id")
	}
	tenantAll := secret(w.adminA, map[string]any{"scope": "tenant", "name": "npm", "type": "env", "env_name": "NPM_TOKEN", "value": "npm-value"})
	tenantP3 := secret(w.adminA, map[string]any{
		"scope": "tenant", "name": "p3only", "type": "env", "env_name": "P3_TOKEN", "value": "p3",
		"allowed_project_ids": []string{w.p3},
	})
	p2Secret := secret(w.memberA, map[string]any{"scope": "project", "project_id": w.p2, "name": "p2key", "type": "file", "value": "p2"})
	own := secret(w.memberA, map[string]any{"scope": "user", "name": "ssh", "type": "file", "file_name": "id_ed25519", "value": "PRIVATE-KEY"})

	expect(t, c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", map[string]any{
		"min_sandbox_level": "standard", "allow_member_capabilities": true, "instance_model_gateway": false,
	}, bearer(w.adminA)), http.StatusOK, "")
	r := c.do(http.MethodPost, "/model-providers", map[string]any{
		"type": "openai", "name": "OAI", "api_key": "sk-provider-key", "allowed_project_ids": []string{w.p1},
		"models": []map[string]any{{"slug": "gpt-6-luna"}},
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	providerKey := r.str("secret_id")
	if providerKey == "" || r.str("api_key_last4") != "-key" || len(r.body["allowed_project_ids"].([]any)) != 1 {
		t.Fatalf("provider: %v", r.body)
	}
	var legacyCompatible bool
	if err := db.WithScopeTx(context.Background(), store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(context.Background(), `SELECT api_key_enc IS NOT NULL AND api_key_last4 = '-key'
			FROM model_providers WHERE id = $1`, r.str("id")).Scan(&legacyCompatible)
	}); err != nil || !legacyCompatible {
		t.Fatalf("new provider must retain the previous-version key columns: %v", err)
	}
	expect(t, c.do(http.MethodDelete, "/secrets/"+providerKey, nil, bearer(w.adminA), h), http.StatusConflict, "CONFLICT")
	if got := c.do(http.MethodGet, "/secrets", nil, bearer(w.memberA), h); strings.Contains(got.raw(), providerKey) {
		t.Fatal("members must not see api_key secrets")
	}

	for _, bad := range []string{tenantP3, p2Secret, providerKey, "sec_01doesnotexist00000000000"} {
		expect(t, c.do(http.MethodPost, "/instances", map[string]any{"name": "bad", "project_id": w.p1, "secret_ids": []string{bad}},
			bearer(w.memberA), h), http.StatusBadRequest, "INVALID_ARGUMENT")
	}
	r = c.do(http.MethodPost, "/instances", map[string]any{"name": "with-secrets", "project_id": w.p1, "secret_ids": []string{tenantAll, own}},
		bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	id := instOf(r)["id"].(string)
	lp.waitState(t, id, "running")

	cfg := f.rt.lastConfig()
	if len(cfg.ModelProviders) != 1 || cfg.ModelProviders[0].APIKey != "sk-provider-key" {
		t.Fatalf("model providers: %+v", cfg.ModelProviders)
	}
	got := map[string]string{}
	for _, s := range cfg.Secrets {
		got[s.FileName+"|"+s.EnvName] = s.Value
	}
	if len(got) != 2 || got["npm|NPM_TOKEN"] != "npm-value" || got["id_ed25519|"] != "PRIVATE-KEY" {
		t.Fatalf("secrets: %v", got)
	}
	expect(t, c.do(http.MethodPatch, "/secrets/"+providerKey, map[string]any{"allowed_project_ids": []string{w.p3}}, bearer(w.adminA), h), http.StatusOK, "")
	before := f.rt.configs.Load()
	expect(t, c.do(http.MethodPost, "/instances/"+id+":restart", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	eventually(t, "provider config re-applied", func() bool { return f.rt.configs.Load() > before })
	lp.waitState(t, id, "running")
	if cfg = f.rt.lastConfig(); len(cfg.ModelProviders) != 0 {
		t.Fatalf("provider with project-restricted secret must be skipped: %+v", cfg.ModelProviders)
	}

	expect(t, c.do(http.MethodGet, "/instances/"+id+"/secret-bindings", nil, bearer(w.adminA), h), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPut, "/instances/"+id+"/secret-bindings", map[string]any{"secret_ids": []string{}}, bearer(w.adminA), h), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodGet, "/instances/"+id+"/secret-bindings", nil, bearer(w.memberB), tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")
	dup := secret(w.memberA, map[string]any{"scope": "user", "name": "npm2", "type": "env", "env_name": "NPM_TOKEN", "value": "x"})
	expect(t, c.do(http.MethodPut, "/instances/"+id+"/secret-bindings", map[string]any{"secret_ids": []string{tenantAll, dup}}, bearer(w.memberA), h),
		http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPatch, "/secrets/"+tenantAll, map[string]any{"env_name": "NPM_TOKEN"}, bearer(w.adminA), h), http.StatusOK, "")
	expect(t, c.do(http.MethodPatch, "/secrets/"+tenantAll, map[string]any{"env_name": "RENAMED_TOKEN"}, bearer(w.adminA), h), http.StatusConflict, "CONFLICT")
	expect(t, c.do(http.MethodPatch, "/secrets/"+own, map[string]any{"file_name": "id_ed25519"}, bearer(w.memberA), h), http.StatusOK, "")
	expect(t, c.do(http.MethodPatch, "/secrets/"+own, map[string]any{"file_name": "other_key"}, bearer(w.memberA), h), http.StatusConflict, "CONFLICT")

	raceA := secret(w.memberA, map[string]any{"scope": "user", "name": "race-a", "type": "file", "file_name": "race_a", "value": "a"})
	time.Sleep(time.Millisecond)
	raceB := secret(w.memberA, map[string]any{"scope": "user", "name": "race-b", "type": "file", "file_name": "shared", "value": "b"})
	bound := make(chan response, 1)
	err := db.WithScopeTx(context.Background(), store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		if _, err := tx.Exec(context.Background(), `UPDATE secrets SET file_name = 'shared' WHERE id = $1`, raceA); err != nil {
			return err
		}
		go func() {
			bound <- c.do(http.MethodPut, "/instances/"+id+"/secret-bindings", map[string]any{"secret_ids": []string{raceA, raceB}}, bearer(w.memberA), h)
		}()
		select {
		case r := <-bound:
			return fmt.Errorf("binding completed before rename commit: status %d", r.status)
		case <-time.After(200 * time.Millisecond):
			return nil
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-bound:
		expect(t, r, http.StatusBadRequest, "INVALID_ARGUMENT")
	case <-time.After(5 * time.Second):
		t.Fatal("binding did not resume after rename commit")
	}

	expect(t, c.do(http.MethodPatch, "/secrets/"+tenantAll, map[string]any{"allowed_project_ids": []string{w.p3}}, bearer(w.adminA), h), http.StatusOK, "")
	r = c.do(http.MethodGet, "/instances/"+id+"/secret-bindings", nil, bearer(w.memberA), h)
	expect(t, r, http.StatusOK, "")
	usable := map[string]bool{}
	for _, it := range r.body["items"].([]any) {
		m := it.(map[string]any)
		usable[m["secret_id"].(string)] = m["usable"].(bool)
	}
	if len(usable) != 2 || usable[tenantAll] || !usable[own] {
		t.Fatalf("bindings: %v", usable)
	}
	before = f.rt.configs.Load()
	expect(t, c.do(http.MethodPost, "/instances/"+id+":restart", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	eventually(t, "config re-applied", func() bool { return f.rt.configs.Load() > before })
	lp.waitState(t, id, "running")
	cfg = f.rt.lastConfig()
	if len(cfg.Secrets) != 1 || cfg.Secrets[0].Value != "PRIVATE-KEY" {
		t.Fatalf("revoked access must not be injected: %+v", cfg.Secrets)
	}

	expect(t, c.do(http.MethodDelete, "/secrets/"+own, nil, bearer(w.memberA), h), http.StatusNoContent, "")
	r = c.do(http.MethodGet, "/instances/"+id+"/secret-bindings", nil, bearer(w.memberA), h)
	if items := r.body["items"].([]any); len(items) != 1 {
		t.Fatalf("binding of a deleted secret must be removed: %v", items)
	}
}

var secretDeliveryCases = []struct {
	opts    lifecycle.ConfigOptions
	deliver bool
}{
	{lifecycle.ConfigOptions{}, false},
	{lifecycle.ConfigOptions{UserIsolation: true}, false},
	{lifecycle.ConfigOptions{SecretInjectionReady: true}, false},
	{lifecycle.ConfigOptions{UserIsolation: true, SecretInjectionReady: true}, true},
}

func checkDirectProviderKey(t *testing.T, svc *service.ModelProviderService, inst sqlc.AgentInstance, providerID, wantKey string) {
	t.Helper()
	for _, tc := range secretDeliveryCases {
		before := auditCount(t, "useModelProviderKeys", inst.ID, "success")
		cfg, err := svc.InstanceConfig(t.Context(), inst, tc.opts)
		if err != nil {
			t.Fatal(err)
		}
		used := auditCount(t, "useModelProviderKeys", inst.ID, "success") - before
		if !tc.deliver {
			if len(cfg.ModelProviders) != 0 || used != 0 {
				t.Fatalf("unexpected direct provider use: isolation=%t injection=%t providers=%d audits=%d",
					tc.opts.UserIsolation, tc.opts.SecretInjectionReady, len(cfg.ModelProviders), used)
			}
			continue
		}
		if len(cfg.ModelProviders) != 1 || cfg.ModelProviders[0].ID != providerID || cfg.ModelProviders[0].APIKey != wantKey || used != 1 {
			t.Fatalf("expected the current direct provider key and one use audit, got providers=%d audits=%d", len(cfg.ModelProviders), used)
		}
	}
}

func TestMigrateLegacyProviderKeys(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	expect(t, c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", map[string]any{
		"min_sandbox_level": "standard", "allow_member_capabilities": true, "allow_direct_model_keys": true, "instance_model_gateway": false,
	}, bearer(w.adminA)), http.StatusOK, "")
	ctx := context.Background()
	key, _ := secret.ParseMasterKey("MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=")
	box, err := secret.New(key)
	if err != nil {
		t.Fatal(err)
	}
	providerID := ids.New(ids.ModelProvider)
	enc, err := box.Seal([]byte("sk-legacy-abcd"), "model_provider:"+w.tenantA+":"+providerID)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO model_providers (id, tenant_id, type, name, api_key_enc, api_key_last4, models)
			VALUES ($1, $2, 'anthropic', 'legacy', $3, 'abcd', '[{"slug":"m"}]')`, providerID, w.tenantA, enc)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		execSQL(t, store.Scope{TenantID: w.tenantA}, `DELETE FROM model_providers WHERE tenant_id = $1 AND id = $2`, w.tenantA, providerID)
	})
	svc := service.NewModelProviderService(db, audit.NewRecorder(clock.Real{}), box)
	inst := sqlc.AgentInstance{ID: ids.New(ids.Instance), TenantID: w.tenantA, ProjectID: w.p1}
	checkDirectProviderKey(t, svc, inst, providerID, "sk-legacy-abcd")
	checkMigration := func(action string) {
		t.Helper()
		for i, want := range []int{1, 0} {
			before := auditCount(t, action, providerID, "success")
			n, err := svc.MigrateLegacyKeys(ctx)
			if err != nil || n != want {
				t.Fatalf("%s run %d: changed %d, want %d (%v)", action, i, n, want, err)
			}
			if auditCount(t, action, providerID, "success") != before+want {
				t.Fatalf("%s run %d: expected %d new audits for the provider", action, i, want)
			}
		}
	}
	checkMigration("migrateModelProviderKey")
	var secretID, boundDest string
	var aadVersion int16
	var value, legacyValue []byte
	var legacyLast4 string
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT s.id, s.value_enc, s.bound_destination, s.aad_version, p.api_key_enc, p.api_key_last4
			FROM model_providers p JOIN secrets s ON s.id = p.secret_id
			WHERE p.id = $1 AND s.type = 'api_key' AND s.scope = 'tenant'`, providerID).
			Scan(&secretID, &value, &boundDest, &aadVersion, &legacyValue, &legacyLast4)
	}); err != nil {
		t.Fatalf("provider must reference a tenant api_key secret: %v", err)
	}
	purpose := "secret:" + w.tenantA + ":" + secretID
	if aadVersion == 1 && boundDest != "" {
		purpose += ":dest:" + boundDest
	}
	plain, err := box.Open(value, purpose)
	if err != nil || string(plain) != "sk-legacy-abcd" {
		t.Fatalf("migrated key mismatch (aad=%d): %v", aadVersion, err)
	}
	legacyPlain, err := box.Open(legacyValue, "model_provider:"+w.tenantA+":"+providerID)
	if err != nil || string(legacyPlain) != "sk-legacy-abcd" || legacyLast4 != "abcd" {
		t.Fatalf("legacy compatibility key or metadata mismatch: %v", err)
	}

	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE model_providers SET api_key_enc = NULL, api_key_last4 = '' WHERE id = $1`, providerID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	checkMigration("repairModelProviderLegacyKey")
	scan(t, store.Scope{TenantID: w.tenantA}, `SELECT api_key_enc, api_key_last4 FROM model_providers WHERE id = $1 AND secret_id = $2`,
		[]any{providerID, secretID}, &legacyValue, &legacyLast4)
	legacyPlain, err = box.Open(legacyValue, "model_provider:"+w.tenantA+":"+providerID)
	if err != nil || string(legacyPlain) != "sk-legacy-abcd" || legacyLast4 != "abcd" {
		t.Fatalf("repaired compatibility key or metadata mismatch: %v", err)
	}

	secretOnly := "sk-secret-only-ijkl"
	secretOnlyEnc, err := box.Seal([]byte(secretOnly), purpose)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE secrets SET value_enc = $2, last4 = 'ijkl' WHERE id = $1`, secretID, secretOnlyEnc)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	r := c.do(http.MethodGet, "/model-providers/"+providerID, nil, bearer(w.adminA), tenantHeader(w.slugA))
	expect(t, r, http.StatusOK, "")
	if r.str("api_key_last4") != "ijkl" {
		t.Fatal("provider view must use the referenced secret")
	}
	checkDirectProviderKey(t, svc, inst, providerID, secretOnly)
}

func TestModelProviderReferenceWaitsForSecretRotation(t *testing.T) {
	c := newClient(t, func(cfg *config.Server) { cfg.Secrets.MasterKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=" })
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)
	expect(t, c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", map[string]any{
		"min_sandbox_level": "standard", "allow_member_capabilities": true, "allow_direct_model_keys": true, "instance_model_gateway": false,
	}, bearer(w.adminA)), http.StatusOK, "")

	r := c.do(http.MethodPost, "/secrets", map[string]any{
		"scope": "tenant", "name": "concurrent-provider-key", "type": "api_key", "value": "sk-before-abcd",
	}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	secretID := r.str("id")

	key, err := secret.ParseMasterKey("MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=")
	if err != nil {
		t.Fatal(err)
	}
	box, err := secret.New(key)
	if err != nil {
		t.Fatal(err)
	}
	rotated := "sk-after-wxyz"
	rotatedEnc, err := box.Seal([]byte(rotated), "secret:"+w.tenantA+":"+secretID)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	var requests sync.WaitGroup
	defer func() {
		cancel()
		requests.Wait()
	}()
	created := make(chan response, 1)
	err = db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		var blockerPID int32
		if err := tx.QueryRow(ctx, `SELECT pg_backend_pid() FROM secrets WHERE id = $1 FOR UPDATE`, secretID).Scan(&blockerPID); err != nil {
			return err
		}
		requests.Go(func() {
			created <- c.do(http.MethodPost, "/model-providers", map[string]any{
				"type": "openai", "name": "OpenAI", "secret_id": secretID,
				"models": []map[string]any{{"slug": "gpt-6-luna"}},
			}, bearer(w.adminA), h, func(r *http.Request) { *r = *r.WithContext(ctx) })
		})
		if err := waitModelKeyWrites(ctx, blockerPID, 1); err != nil {
			return fmt.Errorf("provider reference did not wait for the secret lock: %w", err)
		}
		_, err := tx.Exec(ctx, `UPDATE secrets SET value_enc = $2, last4 = 'wxyz' WHERE id = $1`, secretID, rotatedEnc)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case r = <-created:
		expect(t, r, http.StatusCreated, "")
	case <-time.After(5 * time.Second):
		t.Fatal("provider reference did not resume after secret rotation")
	}
	if r.str("api_key_last4") != "wxyz" {
		t.Fatal("provider response used stale secret metadata")
	}
	providerID := r.str("id")

	var legacyEnc []byte
	if err := db.WithScopeTx(context.Background(), store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(context.Background(), `SELECT api_key_enc FROM model_providers WHERE id = $1`, providerID).Scan(&legacyEnc)
	}); err != nil {
		t.Fatal(err)
	}
	legacy, err := box.Open(legacyEnc, "model_provider:"+w.tenantA+":"+providerID)
	if err != nil || string(legacy) != rotated {
		t.Fatalf("compatibility key was stale: %v", err)
	}
	svc := service.NewModelProviderService(db, audit.NewRecorder(clock.Real{}), box)
	inst := sqlc.AgentInstance{ID: ids.New(ids.Instance), TenantID: w.tenantA, ProjectID: w.p1}
	checkDirectProviderKey(t, svc, inst, providerID, rotated)
}
