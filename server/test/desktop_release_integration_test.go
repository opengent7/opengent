//go:build integration

package test

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
)

func TestDesktopReleases(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	version := "1.2.3+" + strings.TrimPrefix(ids.New(ids.DesktopRelease), "drl_")
	body := map[string]any{
		"version": version, "channel": "stable", "platform": "mac", "arch": "arm64",
		"files":  []map[string]any{{"name": "OpenGent.dmg", "size": 1024, "sha512": base64.StdEncoding.EncodeToString(make([]byte, 64))}},
		"sha256": strings.Repeat("a", 64),
	}
	r := c.do(http.MethodPost, "/desktop-releases", body, bearer(w.super))
	expect(t, r, http.StatusCreated, "")
	if !ids.Valid(ids.DesktopRelease, r.str("id")) || r.body["staging_percentage"] != float64(100) || r.str("created_by") == "" {
		t.Fatalf("release: %v", r.body)
	}
	firstID := r.str("id")
	expect(t, c.do(http.MethodPost, "/desktop-releases", body, bearer(w.super)), http.StatusConflict, "CONFLICT")
	body["version"] = version + ".2"
	body["staging_percentage"] = 0
	r = c.do(http.MethodPost, "/desktop-releases", body, bearer(w.super))
	expect(t, r, http.StatusCreated, "")
	secondID := r.str("id")
	if r.body["staging_percentage"] != float64(0) {
		t.Fatalf("zero rollout lost: %v", r.body)
	}
	r = c.do(http.MethodGet, "/desktop-releases?channel=stable&page_size=1", nil, bearer(w.super))
	expect(t, r, http.StatusOK, "")
	if items := r.body["items"].([]any); len(items) != 1 || items[0].(map[string]any)["id"] != secondID {
		t.Fatalf("newest first: %v", r.body)
	}
	r = c.do(http.MethodGet, "/desktop-releases?channel=stable&page_size=1&page_token="+url.QueryEscape(r.str("next_page_token")), nil, bearer(w.super))
	expect(t, r, http.StatusOK, "")
	if items := r.body["items"].([]any); len(items) != 1 || items[0].(map[string]any)["id"] != firstID {
		t.Fatalf("next page: %v", r.body)
	}

	policy := map[string]any{"recommended_version": "1.10.0", "minimum_version": "1.9.0"}
	for _, token := range []string{w.adminA, w.memberA, w.memberB} {
		expect(t, c.do(http.MethodGet, "/desktop-releases", nil, bearer(token)), http.StatusForbidden, "PERMISSION_DENIED")
		expect(t, c.do(http.MethodPost, "/desktop-releases", body, bearer(token)), http.StatusForbidden, "PERMISSION_DENIED")
		expect(t, c.do(http.MethodPut, "/desktop-releases/policy/stable", policy, bearer(token)), http.StatusForbidden, "PERMISSION_DENIED")
	}
	expect(t, c.do(http.MethodGet, "/desktop-releases", nil), http.StatusUnauthorized, "UNAUTHENTICATED")

	for _, channel := range []string{"stable", "beta"} {
		r = c.do(http.MethodPut, "/desktop-releases/policy/"+channel, policy, bearer(w.super))
		expect(t, r, http.StatusOK, "")
		if r.str("recommended_version") != "1.10.0" {
			t.Fatalf("updated policy: %v", r.body)
		}
	}
	r = c.do(http.MethodGet, "/desktop-releases/policy", nil)
	expect(t, r, http.StatusOK, "")
	items := r.body["items"].([]any)
	if len(items) != 2 {
		t.Fatalf("public policy: %v", r.body)
	}
	for _, item := range items {
		p := item.(map[string]any)
		want := testConfig().HTTP.PublicURL + "/downloads/desktop/" + fmt.Sprint(p["channel"]) + "/"
		if p["minimum_version"] != "1.9.0" || p["update_url"] != want {
			t.Fatalf("public policy: %v", p)
		}
	}
	expect(t, c.do(http.MethodPut, "/desktop-releases/policy/stable", map[string]any{"recommended_version": "1.0.0", "minimum_version": "2.0.0"}, bearer(w.super)), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPut, "/desktop-releases/policy/nightly", policy, bearer(w.super)), http.StatusBadRequest, "INVALID_ARGUMENT")
	body["version"] = "v1.2.3"
	expect(t, c.do(http.MethodPost, "/desktop-releases", body, bearer(w.super)), http.StatusBadRequest, "INVALID_ARGUMENT")
	for _, channel := range []string{"stable", "beta"} {
		expect(t, c.do(http.MethodPut, "/desktop-releases/policy/"+channel, map[string]any{"recommended_version": "", "minimum_version": ""}, bearer(w.super)), http.StatusOK, "")
	}
}
