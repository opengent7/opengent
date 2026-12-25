//go:build integration

package test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestAgentCatalog(t *testing.T) {
	useIsolatedTestDatabase(t)
	c := newClient(t, nil)
	w := setupWorld(t, c)

	list := c.do(http.MethodGet, "/agents", nil, bearer(w.memberA))
	expect(t, list, http.StatusOK, "")
	keys := map[string]map[string]any{}
	for _, it := range list.body["items"].([]any) {
		a := it.(map[string]any)
		keys[a["key"].(string)] = a
	}
	for _, k := range []string{"claude-code", "codex", "opencode", "cursor"} {
		if keys[k] == nil {
			t.Fatalf("missing preset %s: %v", k, keys)
		}
	}
	if keys["claude-code"]["t3_provider"] != "claude" || keys["claude-code"]["enabled_by_default"] != true {
		t.Fatalf("claude-code preset: %v", keys["claude-code"])
	}
	expect(t, c.do(http.MethodGet, "/agents/agt_codex", nil, bearer(w.memberA)), http.StatusOK, "")
	expect(t, c.do(http.MethodGet, "/agents/no-such-agent", nil, bearer(w.memberA)), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodGet, "/agents", nil), http.StatusUnauthorized, "UNAUTHENTICATED")

	expect(t, c.do(http.MethodPatch, "/agents/opencode", map[string]any{"enabled_by_default": true}, bearer(w.adminA)), http.StatusForbidden, "PERMISSION_DENIED")
	r := c.do(http.MethodPatch, "/agents/opencode", map[string]any{"display_name": "OpenCode CLI"}, bearer(w.super))
	expect(t, r, http.StatusOK, "")
	if r.str("display_name") != "OpenCode CLI" {
		t.Fatalf("update agent: %v", r.body)
	}

	ver := strings.ReplaceAll(uniqueSlug("2.1"), "-", ".")
	base := "/agents/claude-code/versions"
	expect(t, c.do(http.MethodPost, base, map[string]any{"version": ver}, bearer(w.adminA)), http.StatusForbidden, "PERMISSION_DENIED")
	r = c.do(http.MethodPost, base, map[string]any{"version": ver, "compatible_runtime": ">=rt-1.0.0"}, bearer(w.super))
	expect(t, r, http.StatusCreated, "")
	if r.str("status") != "discovered" || r.str("agent_key") != "claude-code" {
		t.Fatalf("create version: %v", r.body)
	}
	versionID := r.str("id")
	expect(t, c.do(http.MethodPost, base, map[string]any{"version": ver}, bearer(w.super)), http.StatusConflict, "CONFLICT")
	expect(t, c.do(http.MethodPost, base, map[string]any{"version": "bad version"}, bearer(w.super)), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPost, "/agents/nope/versions", map[string]any{"version": "1.0.0"}, bearer(w.super)), http.StatusNotFound, "NOT_FOUND")

	act := func(op string, body map[string]any) response {
		return c.do(http.MethodPost, base+"/"+ver+":"+op, body, bearer(w.super))
	}
	expect(t, act("publish", map[string]any{"channel": "stable"}), http.StatusConflict, "INVALID_STATE")
	expect(t, act("verify", nil), http.StatusOK, "")
	expect(t, act("publish", map[string]any{"channel": "nightly"}), http.StatusBadRequest, "INVALID_ARGUMENT")
	r = act("publish", map[string]any{"channel": "stable"})
	expect(t, r, http.StatusOK, "")
	if r.str("status") != "published" || r.str("channel") != "stable" || r.str("released_at") == "" {
		t.Fatalf("publish: %v", r.body)
	}
	if r = act("publish", map[string]any{"channel": "beta"}); r.str("channel") != "beta" {
		t.Fatalf("switch channel: %v", r.body)
	}
	expect(t, act("deprecate", nil), http.StatusOK, "")
	expect(t, act("block", map[string]any{"reason": "  "}), http.StatusBadRequest, "INVALID_ARGUMENT")
	r = act("block", map[string]any{"reason": "CVE-2026-0001"})
	expect(t, r, http.StatusOK, "")
	if r.str("status") != "blocked" || r.str("blocked_reason") != "CVE-2026-0001" {
		t.Fatalf("block: %v", r.body)
	}
	expect(t, act("verify", nil), http.StatusConflict, "INVALID_STATE")
	expect(t, c.do(http.MethodPost, base+"/9.9.9:verify", nil, bearer(w.super)), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodPost, base+"/"+ver+":deprecate", nil, bearer(w.adminA)), http.StatusForbidden, "PERMISSION_DENIED")

	versions := c.do(http.MethodGet, base, nil, bearer(w.memberA))
	found := false
	for _, it := range versions.body["items"].([]any) {
		found = found || it.(map[string]any)["id"] == versionID
	}
	if !found {
		t.Fatalf("version list misses %s", versionID)
	}
	for _, action := range []string{"createAgentVersion", "verifyAgentVersion", "deprecateAgentVersion", "blockAgentVersion"} {
		if n := auditCount(t, action, versionID, "success"); n != 1 {
			t.Errorf("%s audits: %d", action, n)
		}
	}
	if n := auditCount(t, "publishAgentVersion", versionID, "success"); n != 2 {
		t.Errorf("publishAgentVersion audits: %d", n)
	}
}

func TestRuntimeConstraintWrites(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	version := uniqueSlug("rt")
	image := "example.test/" + version + "@sha256:" + strings.Repeat("ac", 32)
	manifest := legacyGateBManifest("full")
	manifest.Version = version
	manifest.T3V2Migrations = []int{1, 2}
	manifest.ControlledAccessV2Known = true
	manual := map[string]any{"image": image, "version": version, "t3_version": manifest.T3Version}
	register := map[string]any{"image": image, "version": version, "manifest": manifest, "auto_verify": false}
	const endpoint = "/runtimes:register-from-image"
	successes := func(id string) int {
		return auditCount(t, "registerRuntimeFromImage", id, "success") + auditCount(t, "backfillRuntimeManifestMetadata", id, "success")
	}
	reject := func(stage, path string, body map[string]any) {
		t.Helper()
		before, err := db.Queries().GetRuntimeVersionByImageRef(t.Context(), image)
		if err != nil {
			require.ErrorIs(t, err, pgx.ErrNoRows)
		}
		audits := successes(before.ID)
		if body["manifest"] != nil {
			for _, fields := range []string{
				`"features":null`, `"variant":"full"`, `"features":[],"FEATURES":[]`,
				`"features":[],"controlled_access_v2":false,"controlled_access_v2":true`,
				`"features":[],"clis":{"codex":"1","code\u0078":"2"}`,
				`"features":[],"cli_order":null`, `"features":[],"t3_v2_migrations":null`,
			} {
				t.Run(stage+"/"+fields, func(t *testing.T) {
					raw := `{"schema":1,"version":"` + version + `","t3_version":"` + manifest.T3Version + `",` + fields + "}"
					body["manifest"] = json.RawMessage(raw)
					resp := c.do(http.MethodPost, path, body, bearer(w.super))
					body["manifest"] = manifest
					expect(t, resp, http.StatusBadRequest, "INVALID_ARGUMENT")
				})
			}
		}
		for _, raw := range []string{`{"codex":"` + strings.Repeat(" ", 129) + `"}`, `{"codex":null}`, `null`, `{"codex":"<3","codex":""}`, `{"codex":"<3","code\u0078":""}`, `{"codex":">=1rt-0"}`} {
			t.Run(stage+"/"+raw, func(t *testing.T) {
				body["agent_constraints"] = json.RawMessage(raw)
				resp := c.do(http.MethodPost, path, body, bearer(w.super))
				delete(body, "agent_constraints")
				expect(t, resp, http.StatusBadRequest, "INVALID_ARGUMENT")
			})
		}
		after, readErr := db.Queries().GetRuntimeVersionByImageRef(t.Context(), image)
		if err != nil {
			require.ErrorIs(t, readErr, pgx.ErrNoRows)
			return
		}
		require.NoError(t, readErr)
		require.Equal(t, before, after)
		require.Equal(t, audits, successes(after.ID))
		_, err = db.Queries().GetLatestRuntimeVerification(t.Context(), after.ID)
		require.ErrorIs(t, err, pgx.ErrNoRows)
	}
	reject("manual", "/runtimes", manual)
	reject("new", endpoint, register)
	manual["agent_constraints"] = map[string]string{"codex": ""}
	expect(t, c.do(http.MethodPost, "/runtimes", manual, bearer(w.super)), http.StatusCreated, "")
	reject("backfill", endpoint, register)
	before, err := db.Queries().GetRuntimeVersionByImageRef(t.Context(), image)
	require.NoError(t, err)
	expect(t, c.do(http.MethodPost, endpoint, register, bearer(w.super)), http.StatusOK, "")
	after, err := db.Queries().GetRuntimeVersionByImageRef(t.Context(), image)
	require.NoError(t, err)
	require.Greater(t, after.MetadataRevision, before.MetadataRevision)
	reject("replay", endpoint, register)
	delete(register, "manifest")
	reject("cached", endpoint, register)
}

func TestRuntimeVersions(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	digest := strings.Repeat("ab", 32)
	image := "ghcr.io/opengent7/runtime@sha256:" + digest
	create := func(token, version string, extra map[string]any) response {
		body := map[string]any{"version": version, "image": image, "t3_version": "0.0.46-nightly.20261010.2922"}
		for k, v := range extra {
			body[k] = v
		}
		return c.do(http.MethodPost, "/runtimes", body, bearer(token))
	}
	act := func(token, version, op string, body map[string]any) response {
		return c.do(http.MethodPost, "/runtimes/"+version+":"+op, body, bearer(token))
	}
	v1, v2 := uniqueSlug("rt"), uniqueSlug("rt")

	expect(t, create(w.adminA, v1, nil), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, create(w.super, v1, map[string]any{"image": "ghcr.io/opengent7/runtime:latest"}), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, create(w.super, v1, map[string]any{"agent_constraints": map[string]any{"unknown-agent": ">=1"}}), http.StatusBadRequest, "INVALID_ARGUMENT")
	r := create(w.super, v1, map[string]any{"runtime_agent_version": "0.1.0", "agent_constraints": map[string]any{"claude-code": ">=2.0.0"}})
	expect(t, r, http.StatusCreated, "")
	if r.str("status") != "testing" || r.body["is_default"] != false || r.str("image") != image {
		t.Fatalf("create runtime: %v", r.body)
	}
	if r.body["agent_constraints"].(map[string]any)["claude-code"] != ">=2.0.0" {
		t.Fatalf("constraints: %v", r.body)
	}
	rt1 := r.str("id")
	for _, constraints := range []map[string]string{{"agt_codex": "<2"}, {"codex": "newest"}, {"codex": strings.Repeat(">=1 ", 33)}} {
		expect(t, create(w.super, v2, map[string]any{"agent_constraints": constraints}), http.StatusBadRequest, "INVALID_ARGUMENT")
		expect(t, c.do(http.MethodPost, "/runtimes:register-from-image", map[string]any{
			"image": image, "version": v1, "agent_constraints": constraints,
		}, bearer(w.super)), http.StatusBadRequest, "INVALID_ARGUMENT")
	}
	expect(t, create(w.super, v1, nil), http.StatusConflict, "CONFLICT")

	expect(t, act(w.super, v1, "set-default", nil), http.StatusConflict, "INVALID_STATE")
	expect(t, act(w.adminA, v1, "publish", nil), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, act(w.super, v1, "publish", nil), http.StatusOK, "")
	if r = act(w.super, v1, "set-default", runtimeTestOverride()); r.body["is_default"] != true {
		t.Fatalf("set default: %v", r.body)
	}
	create(w.super, v2, nil)
	expect(t, act(w.super, v2, "publish", nil), http.StatusOK, "")
	expect(t, act(w.super, v2, "set-default", runtimeTestOverride()), http.StatusOK, "")
	defaults := 0
	for _, it := range c.do(http.MethodGet, "/runtimes", nil, bearer(w.memberA)).body["items"].([]any) {
		rt := it.(map[string]any)
		if rt["is_default"] == true {
			defaults++
			if rt["version"] != v2 {
				t.Fatalf("default should be %s, got %v", v2, rt["version"])
			}
		}
	}
	if defaults != 1 {
		t.Fatalf("expected exactly one default runtime, got %d", defaults)
	}

	expect(t, act(w.super, v2, "block", map[string]any{"reason": "bad"}), http.StatusConflict, "INVALID_STATE")
	expect(t, act(w.super, v2, "deprecate", nil), http.StatusConflict, "INVALID_STATE")
	expect(t, act(w.super, v1, "deprecate", nil), http.StatusOK, "")
	r = act(w.super, v1, "block", map[string]any{"reason": "CVE-2026-0002"})
	expect(t, r, http.StatusOK, "")
	if r.str("status") != "blocked" || r.str("blocked_reason") != "CVE-2026-0002" {
		t.Fatalf("block runtime: %v", r.body)
	}
	expect(t, act(w.super, v1, "publish", nil), http.StatusConflict, "INVALID_STATE")
	expect(t, act(w.super, "rt-missing", "publish", nil), http.StatusNotFound, "NOT_FOUND")

	for _, action := range []string{"createRuntime", "publishRuntime", "setDefaultRuntime", "deprecateRuntime", "blockRuntime"} {
		if n := auditCount(t, action, rt1, "success"); n != 1 {
			t.Errorf("%s audits for %s: %d", action, v1, n)
		}
	}
}

func TestAgentVersionRangeBoundaries(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	ctx := t.Context()
	agent, err := db.Queries().GetAgentDefinition(ctx, "codex")
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := db.Queries().UpdateAgentDefinition(context.Background(), sqlc.UpdateAgentDefinitionParams{ID: agent.ID, VersionPolicy: agent.VersionPolicy})
		require.NoError(t, err)
	})
	const path = "/agents/codex"
	platform := func(value string) response {
		return c.do(http.MethodPatch, path, map[string]any{"version_policy": map[string]any{"range": value}}, bearer(w.super))
	}
	tenant := func(value string) response {
		return c.do(http.MethodPatch, "/tenant-agents/codex", map[string]any{"version_range": value}, bearer(w.adminA), tenantHeader(w.tenantA))
	}
	preview := func(value string) response {
		return c.do(http.MethodGet, path+"/resolution-preview?range="+url.QueryEscape(value), nil, bearer(w.super))
	}
	for _, value := range []string{"", strings.Repeat(" ", 127), strings.Repeat(" ", 128), strings.Repeat(" ", 125) + ">=1", strings.Repeat("\u3000", 42) + "<3"} {
		for _, send := range []func(string) response{platform, tenant, preview} {
			expect(t, send(value), http.StatusOK, "")
		}
	}
	for _, entry := range []struct {
		action string
		send   func(string) response
	}{
		{"updateAgent", platform}, {"updateTenantAgent", tenant}, {"previewAgentVersionResolution", preview},
	} {
		t.Run(entry.action, func(t *testing.T) {
			expect(t, platform("<3"), http.StatusOK, "")
			expect(t, tenant("<2"), http.StatusOK, "")
			before := auditCount(t, entry.action, agent.ID, "success")
			for _, value := range []string{strings.Repeat(" ", 129), strings.Repeat(" ", 126) + ">=1", "<3" + strings.Repeat(" ", 127), strings.Repeat("\u3000", 43)} {
				expect(t, entry.send(value), http.StatusBadRequest, "INVALID_ARGUMENT")
			}
			require.Equal(t, before, auditCount(t, entry.action, agent.ID, "success"))
			require.Equal(t, "<3", c.do(http.MethodGet, path, nil, bearer(w.super)).body["version_policy"].(map[string]any)["range"])
			list := c.do(http.MethodGet, "/tenant-agents", nil, bearer(w.adminA), tenantHeader(w.tenantA))
			expect(t, list, http.StatusOK, "")
			for _, raw := range list.body["items"].([]any) {
				row := raw.(map[string]any)
				if row["agent_key"] == "codex" {
					require.Equal(t, "<2", row["version_range"])
					return
				}
			}
			t.Fatal("missing codex tenant policy")
		})
	}
}

func TestRuntimeCLIOrderEvidence(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	const endpoint = "/runtimes:register-from-image"
	inventory := map[string]string{"codex": "1.0.0"}
	order := []string{"codex"}
	wrong := []string{"claude-code"}
	for _, tc := range []struct {
		name          string
		first, second map[string]any
		status        int
	}{
		{"legacy known empty", map[string]any{"clis_known": true}, map[string]any{"clis": inventory}, 409},
		{"legacy known empty reverse", map[string]any{"clis": inventory}, map[string]any{"clis_known": true}, 409},
		{"legacy unknown", map[string]any{"clis_known": false}, map[string]any{"clis": inventory}, 200},
		{"unknown base", map[string]any{"variant": "base", "clis_known": false}, nil, 400},
		{"known base", map[string]any{"variant": "base", "clis_known": true}, map[string]any{"clis": inventory}, 409},
		{"base implies empty", map[string]any{"variant": "base"}, map[string]any{"clis": inventory}, 409},
		{"base reverse", map[string]any{"clis": inventory}, map[string]any{"variant": "base"}, 409},
		{"legacy order", map[string]any{"clis_known": true, "cli_order": order}, nil, 400},
		{"base default", map[string]any{"variant": "base"}, map[string]any{"cli_order": order}, 409},
		{"order then base", map[string]any{"cli_order": order}, map[string]any{"variant": "base"}, 409},
		{"legacy explicit empty", map[string]any{"clis_known": true, "clis": map[string]string{}}, map[string]any{"clis": inventory}, 409},
		{"legacy hidden inventory", map[string]any{"clis_known": false, "clis": inventory}, nil, 400},
		{"legacy hidden migrations", map[string]any{"t3_v2_migrations_known": false, "t3_v2_migrations": []int{}}, nil, 400},
		{"legacy hidden access", map[string]any{"controlled_access_v2_known": false, "controlled_access_v2": false}, nil, 400},
		{"legacy migration contradiction", map[string]any{"t3_v2_migrations_known": true, "t3_v2_migrations": []int{}}, map[string]any{"t3_v2_migrations": []int{1}}, 409},
		{"legacy access contradiction", map[string]any{"controlled_access_v2_known": true, "controlled_access_v2": false}, map[string]any{"controlled_access_v2": true}, 409},
		{"full can be completed", map[string]any{"variant": "full"}, map[string]any{"clis": inventory}, 200},
		{"mismatch", map[string]any{"clis": inventory, "cli_order": wrong}, nil, 400},
		{"partial", map[string]any{"clis": inventory, "cli_order": []string{"codex", "pi"}}, nil, 400},
		{"inventory first", map[string]any{"clis": inventory}, map[string]any{"cli_order": wrong}, 409},
		{"order first", map[string]any{"cli_order": wrong}, map[string]any{"clis": inventory}, 409},
		{"empty inventory", map[string]any{"clis": map[string]string{}}, map[string]any{"cli_order": order}, 409},
		{"empty order", map[string]any{"cli_order": []string{}}, map[string]any{"clis": inventory}, 409},
		{"match", map[string]any{"clis": inventory}, map[string]any{"cli_order": order}, 200},
		{"reverse match", map[string]any{"cli_order": order}, map[string]any{"clis": inventory}, 200},
		{"empty", map[string]any{"clis": map[string]string{}, "cli_order": []string{}}, nil, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			version := uniqueSlug("rt")
			image := "example.test/" + version + "@sha256:" + strings.Repeat("ac", 32)
			send := func(fields map[string]any) response {
				manifest := map[string]any{"schema": 1, "version": version, "t3_version": "1.0.0", "features": []string{}}
				for k, v := range fields {
					manifest[k] = v
				}
				return c.do(http.MethodPost, endpoint, map[string]any{"image": image, "manifest": manifest, "auto_verify": false}, bearer(w.super))
			}
			if tc.second == nil {
				resp := send(tc.first)
				if tc.status == 400 {
					expect(t, resp, http.StatusBadRequest, "INVALID_ARGUMENT")
					_, err := db.Queries().GetRuntimeVersionByImageRef(t.Context(), image)
					require.ErrorIs(t, err, pgx.ErrNoRows)
				} else {
					expect(t, resp, tc.status, "")
				}
				return
			}
			expect(t, send(tc.first), http.StatusOK, "")
			before, err := db.Queries().GetRuntimeVersionByImageRef(t.Context(), image)
			require.NoError(t, err)
			if tc.first["variant"] == "base" || tc.first["clis_known"] == true {
				require.True(t, before.InstalledClisKnown)
				require.JSONEq(t, "{}", string(before.InstalledClis))
			}
			count := auditCount(t, "backfillRuntimeManifestMetadata", before.ID, "success")
			expect(t, send(tc.first), http.StatusOK, "")
			replay, err := db.Queries().GetRuntimeVersionByImageRef(t.Context(), image)
			require.NoError(t, err)
			require.Equal(t, before, replay)
			require.Equal(t, count, auditCount(t, "backfillRuntimeManifestMetadata", before.ID, "success"))
			if tc.status == 200 {
				expect(t, send(tc.second), http.StatusOK, "")
				expect(t, send(tc.second), http.StatusOK, "")
				require.Equal(t, count+1, auditCount(t, "backfillRuntimeManifestMetadata", before.ID, "success"))
				return
			}
			for range 2 {
				expect(t, send(tc.second), http.StatusConflict, "CONFLICT")
			}
			after, err := db.Queries().GetRuntimeVersionByImageRef(t.Context(), image)
			require.NoError(t, err)
			require.Equal(t, before, after)
			require.Equal(t, count, auditCount(t, "backfillRuntimeManifestMetadata", before.ID, "success"))
			_, err = db.Queries().GetLatestRuntimeVerification(t.Context(), before.ID)
			require.ErrorIs(t, err, pgx.ErrNoRows)
		})
	}
}
