//go:build integration

package test

import (
	"net/http"
	"strings"
	"testing"
)

func TestAPITokens(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)
	create := func(token string, body map[string]any) response {
		return c.do(http.MethodPost, "/me/api-tokens", body, bearer(token))
	}
	expect(t, create(w.memberA, map[string]any{"name": "x", "scopes": []string{"read"}, "expires_in_days": 0}), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, create(w.memberA, map[string]any{"name": "x", "scopes": []string{"admin"}, "expires_in_days": 30}), http.StatusBadRequest, "INVALID_ARGUMENT")

	r := create(w.memberA, map[string]any{"name": "ci-read", "scopes": []string{"read"}, "expires_in_days": 30})
	expect(t, r, http.StatusCreated, "")
	readTok, readID := r.str("token"), r.str("id")
	if !strings.HasPrefix(readTok, "ogt_") || r.str("last4") != readTok[len(readTok)-4:] || !strings.HasPrefix(readTok, r.str("prefix")) {
		t.Fatalf("created token: %v", r.body)
	}
	list := c.do(http.MethodGet, "/me/api-tokens", nil, bearer(w.memberA))
	expect(t, list, http.StatusOK, "")
	if items := list.body["items"].([]any); len(items) != 1 || items[0].(map[string]any)["token"] != nil {
		t.Fatalf("list must not return tokens: %v", list.body)
	}

	expect(t, c.do(http.MethodGet, "/me", nil, bearer(readTok)), http.StatusOK, "")
	expect(t, c.do(http.MethodGet, "/instances", nil, bearer(readTok), h), http.StatusOK, "")
	expect(t, c.do(http.MethodPost, "/me/notifications:read-all", nil, bearer(readTok)), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, create(readTok, map[string]any{"name": "y", "scopes": []string{"read"}, "expires_in_days": 1}), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodGet, "/audit-logs", nil, bearer(readTok), h), http.StatusForbidden, "PERMISSION_DENIED")

	r = create(w.memberA, map[string]any{"name": "ci-write", "scopes": []string{"read", "write"}, "expires_in_days": 7})
	expect(t, r, http.StatusCreated, "")
	writeTok, writeID := r.str("token"), r.str("id")
	expect(t, c.do(http.MethodPost, "/me/notifications:read-all", nil, bearer(writeTok)), http.StatusNoContent, "")
	expect(t, c.do(http.MethodDelete, "/me/api-tokens/"+readID, nil, bearer(writeTok)), http.StatusForbidden, "PERMISSION_DENIED")

	expect(t, c.do(http.MethodDelete, "/me/api-tokens/"+readID, nil, bearer(w.adminA)), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodDelete, "/me/api-tokens/"+readID, nil, bearer(w.memberA)), http.StatusNoContent, "")
	expect(t, c.do(http.MethodGet, "/me", nil, bearer(readTok)), http.StatusUnauthorized, "UNAUTHENTICATED")
	expect(t, c.do(http.MethodGet, "/me", nil, bearer("ogt_not-a-token")), http.StatusUnauthorized, "UNAUTHENTICATED")

	if auditCount(t, "createMyAPIToken", writeID, "success") != 1 || auditCount(t, "revokeMyAPIToken", readID, "success") != 1 {
		t.Fatal("creating and revoking API tokens must be audited")
	}
}
