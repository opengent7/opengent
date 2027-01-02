//go:build integration

package store

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestSessionAndAPITokenAccessNotifyTriggers(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	s, url := startPostgres(t)
	listener, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatalf("connect listener: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close(context.Background()) })
	if _, err := listener.Exec(ctx, "LISTEN og_events"); err != nil {
		t.Fatalf("listen og_events: %v", err)
	}

	expectAccessChanged := func(userID, desc string) {
		t.Helper()
		waitCtx, waitCancel := context.WithTimeout(ctx, 2*time.Second)
		defer waitCancel()
		n, err := listener.WaitForNotification(waitCtx)
		if err != nil {
			t.Fatalf("%s: expected access.changed notification, got err=%v", desc, err)
		}
		var payload struct {
			Type     string  `json:"type"`
			TenantID *string `json:"tenant_id"`
			UserID   string  `json:"user_id"`
		}
		if err := json.Unmarshal([]byte(n.Payload), &payload); err != nil {
			t.Fatalf("%s: unmarshal payload %q: %v", desc, n.Payload, err)
		}
		if payload.Type != "access.changed" || payload.TenantID != nil || payload.UserID != userID {
			t.Fatalf("%s: unexpected payload %s", desc, n.Payload)
		}
	}

	expectNoNotification := func(desc string) {
		t.Helper()
		waitCtx, waitCancel := context.WithTimeout(ctx, 120*time.Millisecond)
		defer waitCancel()
		n, err := listener.WaitForNotification(waitCtx)
		if err == nil {
			t.Fatalf("%s: unexpected notification %s", desc, n.Payload)
		}
		if !errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
			t.Fatalf("%s: notification listener failed: %v", desc, err)
		}
	}

	userID := ids.New(ids.User)
	otherUserID := ids.New(ids.User)
	now := time.Now().UTC()
	future := now.Add(time.Hour)
	past := now.Add(-time.Hour)
	ts := func(v time.Time) pgtype.Timestamptz { return pgtype.Timestamptz{Time: v, Valid: true} }

	for _, uid := range []string{userID, otherUserID} {
		if err := s.WithScope(ctx, Scope{Platform: true}, func(q *sqlc.Queries) error {
			_, err := q.CreateUser(ctx, sqlc.CreateUserParams{
				ID: uid, Email: uid + "@example.com", Name: "Notify Test", PasswordHash: pgtype.Text{String: "x", Valid: true},
			})
			return err
		}); err != nil {
			t.Fatalf("create user %s: %v", uid, err)
		}
	}

	sesActive := ids.New(ids.Session)
	sesShorten := ids.New(ids.Session)
	sesDeleteActive := ids.New(ids.Session)
	sesExpired := ids.New(ids.Session)
	for _, item := range []struct {
		id  string
		exp time.Time
	}{
		{sesActive, future},
		{sesShorten, future},
		{sesDeleteActive, future},
		{sesExpired, past},
	} {
		if err := s.WithScope(ctx, Scope{Platform: true}, func(q *sqlc.Queries) error {
			_, err := q.CreateAuthSession(ctx, sqlc.CreateAuthSessionParams{
				ID: item.id, FamilyID: item.id, UserID: userID,
				RefreshTokenHash: "hash_" + item.id, ExpiresAt: ts(item.exp),
			})
			return err
		}); err != nil {
			t.Fatalf("create session %s: %v", item.id, err)
		}
	}
	expectNoNotification("session inserts")

	if err := s.WithScope(ctx, Scope{Platform: true}, func(q *sqlc.Queries) error {
		return q.RevokeAuthSession(ctx, sqlc.RevokeAuthSessionParams{ID: sesActive, RevokedAt: ts(now)})
	}); err != nil {
		t.Fatalf("revoke active session: %v", err)
	}
	expectAccessChanged(userID, "revoke active session")

	if _, err := s.pool.Exec(ctx, `UPDATE auth_sessions SET updated_at = now() WHERE id = $1`, sesActive); err != nil {
		t.Fatalf("touch revoked session: %v", err)
	}
	expectNoNotification("update already-revoked session")

	if _, err := s.pool.Exec(ctx, `UPDATE auth_sessions SET expires_at = $2 WHERE id = $1`, sesShorten, ts(now.Add(5*time.Minute))); err != nil {
		t.Fatalf("shorten active session expiry: %v", err)
	}
	expectAccessChanged(userID, "shorten active session expiry")

	if _, err := s.pool.Exec(ctx, `UPDATE auth_sessions SET family_id = $2 WHERE id = $1`, sesShorten, ids.New(ids.Session)); err != nil {
		t.Fatalf("change active session family_id: %v", err)
	}
	expectAccessChanged(userID, "change active session family_id")

	if _, err := s.pool.Exec(ctx, `UPDATE auth_sessions SET user_id = $2 WHERE id = $1`, sesShorten, otherUserID); err != nil {
		t.Fatalf("reassign active session user_id: %v", err)
	}
	expectAccessChanged(userID, "reassign active session user_id")

	if _, err := s.pool.Exec(ctx, `DELETE FROM auth_sessions WHERE id = $1`, sesDeleteActive); err != nil {
		t.Fatalf("delete active session: %v", err)
	}
	expectAccessChanged(userID, "delete active session")

	if _, err := s.pool.Exec(ctx, `UPDATE auth_sessions SET revoked_at = now() WHERE id = $1`, sesExpired); err != nil {
		t.Fatalf("revoke expired session: %v", err)
	}
	expectNoNotification("revoke already-expired session")

	if _, err := s.pool.Exec(ctx, `DELETE FROM auth_sessions WHERE id IN ($1, $2)`, sesExpired, sesActive); err != nil {
		t.Fatalf("delete expired and revoked sessions: %v", err)
	}
	expectNoNotification("delete expired or revoked sessions")

	tokRevoke := ids.New(ids.APIToken)
	tokScopes := ids.New(ids.APIToken)
	tokShorten := ids.New(ids.APIToken)
	tokDeleteActive := ids.New(ids.APIToken)
	tokExpired := ids.New(ids.APIToken)
	for _, item := range []struct {
		id  string
		exp time.Time
	}{
		{tokRevoke, future},
		{tokScopes, future},
		{tokShorten, future},
		{tokDeleteActive, future},
		{tokExpired, past},
	} {
		if err := s.WithScope(ctx, Scope{Platform: true}, func(q *sqlc.Queries) error {
			_, err := q.CreateApiToken(ctx, sqlc.CreateApiTokenParams{
				ID: item.id, UserID: userID, Name: item.id,
				TokenHash: "thash_" + item.id, Prefix: "og_", Last4: "1234",
				Scopes: []string{"read", "write"}, ExpiresAt: ts(item.exp),
			})
			return err
		}); err != nil {
			t.Fatalf("create api token %s: %v", item.id, err)
		}
	}
	expectNoNotification("api token inserts")

	if err := s.WithScope(ctx, Scope{Platform: true}, func(q *sqlc.Queries) error {
		return q.TouchApiToken(ctx, sqlc.TouchApiTokenParams{ID: tokRevoke, At: ts(now)})
	}); err != nil {
		t.Fatalf("touch api token: %v", err)
	}
	expectNoNotification("TouchApiToken last_used_at update")

	if err := s.WithScope(ctx, Scope{Platform: true}, func(q *sqlc.Queries) error {
		_, err := q.RevokeApiToken(ctx, sqlc.RevokeApiTokenParams{UserID: userID, ID: tokRevoke})
		return err
	}); err != nil {
		t.Fatalf("revoke api token: %v", err)
	}
	expectAccessChanged(userID, "revoke active api token")

	if err := s.WithScope(ctx, Scope{Platform: true}, func(q *sqlc.Queries) error {
		return q.SetApiTokenScopes(ctx, sqlc.SetApiTokenScopesParams{UserID: userID, Scopes: []string{"read"}})
	}); err != nil {
		t.Fatalf("set api token scopes: %v", err)
	}
	expectAccessChanged(userID, "change active api token scopes")

	if err := s.WithScope(ctx, Scope{Platform: true}, func(q *sqlc.Queries) error {
		_, err := q.ExpireApiTokenAt(ctx, sqlc.ExpireApiTokenAtParams{
			UserID: userID, ID: tokShorten, At: ts(now.Add(5 * time.Minute)), Now: ts(now),
		})
		return err
	}); err != nil {
		t.Fatalf("shorten api token expiry: %v", err)
	}
	expectAccessChanged(userID, "shorten active api token expiry")

	if _, err := s.pool.Exec(ctx, `UPDATE api_tokens SET user_id = $2 WHERE id = $1`, tokShorten, otherUserID); err != nil {
		t.Fatalf("reassign active api token user_id: %v", err)
	}
	expectAccessChanged(userID, "reassign active api token user_id")

	if _, err := s.pool.Exec(ctx, `DELETE FROM api_tokens WHERE id = $1`, tokDeleteActive); err != nil {
		t.Fatalf("delete active api token: %v", err)
	}
	expectAccessChanged(userID, "delete active api token")

	if _, err := s.pool.Exec(ctx, `UPDATE api_tokens SET revoked_at = now() WHERE id = $1`, tokExpired); err != nil {
		t.Fatalf("revoke expired api token: %v", err)
	}
	expectNoNotification("revoke already-expired api token")

	if _, err := s.pool.Exec(ctx, `DELETE FROM api_tokens WHERE id IN ($1, $2)`, tokExpired, tokRevoke); err != nil {
		t.Fatalf("delete expired and revoked api tokens: %v", err)
	}
	expectNoNotification("delete expired or revoked api tokens")
}
