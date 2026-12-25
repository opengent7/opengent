//go:build integration

package test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestAgentPackageChoiceApplicability(t *testing.T) {
	cfg, _ := startArtifactStore(t)
	c := newClient(t, func(s *config.Server) { s.ObjectStore = cfg })
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)
	resetAgentPackageSettings(t, c, w.super)
	t.Cleanup(func() { resetAgentPackageSettings(t, c, w.super) })
	setSource := func(source string) {
		t.Helper()
		expect(t, c.do(http.MethodPut, "/platform/agent-package-settings", map[string]any{"cli_source": source, "auto_fetch_on_publish": false}, bearer(w.super)), http.StatusOK, "")
	}
	setSource("package")
	enable := func(on bool) {
		t.Helper()
		expect(t, c.do(http.MethodPatch, "/agent-package-policy", map[string]any{"member_version_choice": on}, bearer(w.adminA), h), http.StatusOK, "")
	}
	enable(true)
	supported := createPublishedRuntime(t, c, w.super, fakeDigestImage(), map[string]any{"features": []string{"agent-packages"}})
	legacy := createPublishedRuntime(t, c, w.super, fakeDigestImage(), map[string]any{"features": []string{}})
	expect(t, c.do(http.MethodPost, "/runtimes/"+supported+":set-default", runtimeTestOverride(), bearer(w.super)), http.StatusOK, "")
	docker := createTargetOfType(t, w.tenantA, "docker")
	node := ids.New(ids.Node)
	ctx := context.Background()
	if err := db.WithScope(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries) error {
		return q.CreateTargetNode(ctx, sqlc.CreateTargetNodeParams{ID: node, TenantID: w.tenantA, TargetID: docker, Hostname: "choice", AgentVersion: "test", Arch: "amd64"})
	}); err != nil {
		t.Fatal(err)
	}
	id := insertRecoverableInstance(t, w, docker, node, mustUserID(t, c, w.memberA))
	path := "/instances/" + id + "/agent-versions"
	saved := map[string]string{}
	for _, key := range []string{"claude-code", "codex"} {
		hidePublishedAgentVersions(t, key)
		version := strings.ReplaceAll(uniqueSlug("8"), "-", ".")
		saved[key] = version
		base := "/agents/" + key + "/versions"
		expect(t, c.do(http.MethodPost, base, map[string]any{"version": version}, bearer(w.super)), http.StatusCreated, "")
		base += "/" + version
		expect(t, c.do(http.MethodPost, base+":verify", nil, bearer(w.super)), http.StatusOK, "")
		expect(t, c.do(http.MethodPost, base+":publish", map[string]any{"channel": "stable"}, bearer(w.super)), http.StatusOK, "")
		if key == "claude-code" {
			for _, platform := range []string{"linux-x64", "linux-arm64"} {
				expect(t, c.putGzip(base+"/artifacts/"+platform, artifactTarball(t, key, version, platform), bearer(w.super)), http.StatusOK, "")
			}
		}
	}
	body := map[string]any{"agent_versions": saved}
	expect(t, c.do(http.MethodPut, path, body, bearer(w.memberA), h), http.StatusOK, "")
	for _, tc := range []struct{ name, source, target, runtime, reason string }{
		{"image", "image", docker, supported, "cli_source_image"},
		{"legacy", "package", docker, legacy, "runtime_unsupported"},
		{"kubernetes", "package", createTargetOfType(t, w.tenantA, "kubernetes"), supported, "target_unsupported"},
		{"sandbox", "package", createTargetOfType(t, w.tenantA, "sandbox"), supported, "target_unsupported"},
		{"restored", "package", docker, supported, ""},
	} {
		setSource(tc.source)
		execPlatform(t, "UPDATE agent_instances SET node_id=NULL,target_id=$1,runtime_version_id=$2,image=(SELECT image_ref FROM runtime_versions WHERE id=$2) WHERE id=$3", tc.target, tc.runtime, id)
		t.Run(tc.name, func(t *testing.T) {
			expect(t, c.do(http.MethodGet, path, nil, bearer(w.memberB), tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")
			expect(t, c.do(http.MethodPut, path, map[string]any{"agent_versions": map[string]string{}}, bearer(w.memberB), tenantHeader(w.slugB)), http.StatusNotFound, "NOT_FOUND")
			r := c.do(http.MethodGet, path, nil, bearer(w.memberA), h)
			expect(t, r, http.StatusOK, "")
			if r.body["applies"] != (tc.reason == "") || r.str("not_applied_reason") != tc.reason {
				t.Errorf("applies=%v reason=%v", r.body["applies"], r.body["not_applied_reason"])
			}
			seen := map[string]bool{}
			for _, item := range r.body["agents"].([]any) {
				a := item.(map[string]any)
				key := a["agent_key"].(string)
				version, ok := saved[key]
				if !ok {
					continue
				}
				var invalid any
				if key == "codex" {
					invalid = "artifact"
				}
				if a["selected_version"] != version || a["selected_version_invalid_reason"] != invalid {
					t.Errorf("%s preserved=%t invalid=%v want %v", key, a["selected_version"] == version, a["selected_version_invalid_reason"], invalid)
				}
				for _, option := range a["versions"].([]any) {
					v := option.(map[string]any)
					if v["version"] == version {
						seen[key] = true
						if v["ready"] != (key == "claude-code") {
							t.Errorf("%s ready=%v", key, v["ready"])
						}
					}
				}
			}
			if len(seen) != len(saved) {
				t.Errorf("saved options seen: %v", seen)
			}
		})
		if tc.name == "image" {
			enable(false)
			expect(t, c.do(http.MethodPut, path, body, bearer(w.memberA), h), http.StatusForbidden, "PERMISSION_DENIED")
			r := c.do(http.MethodGet, path, nil, bearer(w.memberA), h)
			expect(t, r, http.StatusOK, "")
			if r.body["member_version_choice"] != false || len(r.body["agents"].([]any)) != 0 {
				t.Fatal("disabled choice exposed options")
			}
			enable(true)
		}
	}
}
