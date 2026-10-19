//go:build integration

package test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestServiceAccountConcurrentScopeReduction(t *testing.T) {
	for _, action := range []string{"create-key", "rename-account"} {
		t.Run(action, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			c := newClient(t, nil)
			w := setupWorld(t, c)
			h := tenantHeader(w.slugA)
			sa := c.do(http.MethodPost, "/service-accounts", map[string]any{
				"name": "concurrent-scopes", "role": "tenant_admin", "scopes": []string{"read", "write"},
			}, bearer(w.adminA), h)
			expect(t, sa, http.StatusCreated, "")
			saID := sa.str("id")
			path := "/service-accounts/" + saID
			keyBody := map[string]any{"name": "existing", "expires_in_days": 1}
			key := c.do(http.MethodPost, path+"/keys", keyBody, bearer(w.adminA), h)
			expect(t, key, http.StatusCreated, "")

			result := make(chan response, 1)
			var early *response
			err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries, tx pgx.Tx) error {
				var blockerPID int32
				if err := tx.QueryRow(ctx, `SELECT pg_backend_pid() FROM service_accounts
					WHERE tenant_id = $1 AND id = $2 FOR UPDATE`, w.tenantA, saID).Scan(&blockerPID); err != nil {
					return err
				}
				// Simulate a scope reduction already holding the account lock but
				// not yet committed. The competing API must read after this commit.
				go func() {
					opts := []opt{bearer(w.adminA), h, func(r *http.Request) { *r = *r.WithContext(ctx) }}
					if action == "create-key" {
						result <- c.do(http.MethodPost, path+"/keys", map[string]any{"name": "new", "expires_in_days": 1}, opts...)
						return
					}
					result <- c.do(http.MethodPatch, path, map[string]any{"name": "renamed"}, opts...)
				}()
				eventually(t, "service account operation to wait for the scope change", func() bool {
					select {
					case r := <-result:
						early = &r
						return true
					default:
					}
					var blocked bool
					if err := db.DB().QueryRowContext(ctx, `SELECT EXISTS (
						SELECT 1 FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid))
					)`, blockerPID).Scan(&blocked); err != nil {
						t.Fatal(err)
					}
					return blocked
				})
				if _, err := tx.Exec(ctx, `UPDATE service_accounts SET scopes = ARRAY['read']::text[]
					WHERE tenant_id = $1 AND id = $2`, w.tenantA, saID); err != nil {
					return err
				}
				return q.SetApiTokenScopes(ctx, sqlc.SetApiTokenScopesParams{Scopes: []string{"read"}, UserID: saID})
			})
			if err != nil {
				t.Fatal(err)
			}
			if early != nil {
				t.Fatalf("%s completed before the concurrent scope reduction committed", action)
			}
			var r response
			select {
			case r = <-result:
			case <-ctx.Done():
				t.Fatal("service account operation did not resume after scope change")
			}
			if action == "create-key" {
				expect(t, r, http.StatusCreated, "")
				key = r
			} else {
				expect(t, r, http.StatusOK, "")
			}
			scopes := r.body["scopes"].([]any)
			if len(scopes) != 1 || scopes[0] != "read" {
				t.Fatalf("%s retained stale scopes: %v", action, scopes)
			}
			expect(t, c.do(http.MethodPost, "/projects", map[string]any{"name": "denied", "slug": "denied"}, bearer(key.str("token")), h),
				http.StatusForbidden, "PERMISSION_DENIED")
		})
	}
}
