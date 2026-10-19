//go:build integration

package test

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestServiceAccountsCannotJoinOtherTenants(t *testing.T) {
	c := newClient(t, nil)
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)
	sa := c.do(http.MethodPost, "/service-accounts", map[string]any{
		"name": "isolated", "role": "tenant_admin", "scopes": []string{"read", "write"},
	}, bearer(w.adminA), h)
	expect(t, sa, http.StatusCreated, "")
	saID := sa.str("id")
	key := c.do(http.MethodPost, "/service-accounts/"+saID+"/keys", map[string]any{
		"name": "key", "expires_in_days": 1,
	}, bearer(w.adminA), h)
	expect(t, key, http.StatusCreated, "")
	ctx := context.Background()
	var email string
	if err := db.WithScope(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries) error {
		u, err := q.GetUser(ctx, saID)
		email = u.Email
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for _, slug := range []string{w.slugA, w.slugB} {
		expect(t, c.do(http.MethodPost, "/tenants/"+slug+"/members", map[string]any{
			"email": email, "role": "tenant_admin",
		}, bearer(w.super)), http.StatusNotFound, "NOT_FOUND")
	}

	// An invitation persisted by an old server must not bypass the type check.
	token, hash, err := auth.NewOpaqueToken(auth.InvitationTokenPrefix)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.WithScope(ctx, store.Scope{TenantID: w.tenantB}, func(q *sqlc.Queries) error {
		_, err := q.CreateInvitation(ctx, sqlc.CreateInvitationParams{
			ID: ids.New(ids.Invitation), TenantID: w.tenantB, Email: email, Role: "tenant_admin",
			ProjectIds: []string{w.pB}, TokenHash: hash,
			ExpiresAt: pgtype.Timestamptz{Time: time.Now().UTC().Add(time.Hour), Valid: true},
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	expect(t, c.do(http.MethodPost, "/invitations:accept", map[string]any{
		"token": token, "name": "Invited", "password": "invitation-password-123",
	}), http.StatusGone, "INVITATION_INVALID")
	if err := db.WithScope(ctx, store.Scope{TenantID: w.tenantB}, func(q *sqlc.Queries) error {
		_, err := q.GetMembership(ctx, sqlc.GetMembershipParams{TenantID: w.tenantB, UserID: saID})
		if !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("invitation created a foreign membership: %v", err)
		}
		// Reproduce an already-existing foreign membership from an old server.
		_, err = q.CreateMembership(ctx, sqlc.CreateMembershipParams{TenantID: w.tenantB, UserID: saID, Role: "tenant_admin"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for _, tenant := range []string{w.tenantB, w.slugB} {
		expect(t, c.do(http.MethodGet, "/projects", nil, bearer(key.str("token")), tenantHeader(tenant)), http.StatusNotFound, "NOT_FOUND")
	}
	expect(t, c.do(http.MethodGet, "/projects", nil, bearer(key.str("token")), h), http.StatusOK, "")
}

func TestPersonalAndServiceCredentialsBypassIdempotency(t *testing.T) {
	c := newClient(t, func(cfg *config.Server) { cfg.Secrets.MasterKey = testMasterKey })
	w := setupWorld(t, c)
	sa := c.do(http.MethodPost, "/service-accounts", map[string]any{
		"name": "once", "role": "tenant_admin", "scopes": []string{"read"},
	}, bearer(w.adminA), tenantHeader(w.slugA))
	expect(t, sa, http.StatusCreated, "")
	for _, tc := range []struct {
		name, path, tenant string
		body               map[string]any
	}{
		{"personal", "/me/api-tokens", "", map[string]any{"name": "once", "scopes": []string{"read"}, "expires_in_days": 1}},
		{"service", "/service-accounts/" + sa.str("id") + "/keys", w.tenantA, map[string]any{"name": "once", "expires_in_days": 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			idem := "credential-" + ids.New(ids.Operation)
			opts := []opt{bearer(w.adminA), idempotencyKey(idem)}
			if tc.tenant != "" {
				opts = append(opts, tenantHeader(tc.tenant))
			}
			first := c.do(http.MethodPost, tc.path, tc.body, opts...)
			second := c.do(http.MethodPost, tc.path, tc.body, opts...)
			expect(t, first, http.StatusCreated, "")
			expect(t, second, http.StatusCreated, "")
			if first.str("token") == "" || first.str("token") == second.str("token") || first.str("id") == second.str("id") {
				t.Fatal("credential was reused by a repeated request")
			}
			if first.header.Get("Idempotent-Replayed") != "" || second.header.Get("Idempotent-Replayed") != "" {
				t.Fatal("credential response was replayed")
			}
			if got := countHTTPIdempotencyRecords(t, tc.tenant, idem); got != 0 {
				t.Fatalf("credential response was cached in %d records", got)
			}
		})
	}
}
