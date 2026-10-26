//go:build integration

package test

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestModelVirtualKeyConcurrentQuota(t *testing.T) {
	for _, tc := range []struct {
		name           string
		crossProject   bool
		serviceAccount bool
		rotateFirst    bool
		rotateSecond   bool
	}{
		{name: "same project"},
		{name: "cross project", crossProject: true},
		{name: "service account", crossProject: true, serviceAccount: true},
		{name: "create and expired rotation", crossProject: true, rotateSecond: true},
		{name: "two expired rotations", crossProject: true, rotateFirst: true, rotateSecond: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, w := vkClient(t)
			h := tenantHeader(w.slugA)
			token, userID := w.memberA, mustUserID(t, c, w.memberA)
			if tc.serviceAccount {
				r := c.do(http.MethodPost, "/service-accounts", map[string]any{
					"name": "quota-bot", "role": "project_member", "project_ids": []string{w.p1, w.p2}, "scopes": []string{"read", "write"},
				}, bearer(w.adminA), h)
				expect(t, r, http.StatusCreated, "")
				userID = r.str("id")
				r = c.do(http.MethodPost, "/service-accounts/"+userID+"/keys", map[string]any{"name": "quota", "expires_in_days": 1}, bearer(w.adminA), h)
				expect(t, r, http.StatusCreated, "")
				token = r.str("token")
			}
			projects := []string{w.p1, w.p1}
			if tc.crossProject {
				projects[1] = w.p2
			}
			paths := []string{"/me/model-keys", "/me/model-keys"}
			bodies := []map[string]any{{"project_id": projects[0]}, {"project_id": projects[1]}}
			for i, rotate := range []bool{tc.rotateFirst, tc.rotateSecond} {
				if !rotate {
					continue
				}
				r := c.do(http.MethodPost, paths[i], bodies[i], bearer(token), h)
				expect(t, r, http.StatusCreated, "")
				keyID := r.str("id")
				execSQL(t, store.Scope{TenantID: w.tenantA}, `UPDATE model_virtual_keys SET created_at = now() - interval '2 hours', expires_at = now() - interval '1 hour'
					WHERE tenant_id = $1 AND id = $2`, w.tenantA, keyID)
				paths[i], bodies[i] = "/me/model-keys/"+keyID+":rotate", nil
			}
			expect(t, c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", map[string]any{
				"min_sandbox_level": "standard", "allow_member_capabilities": true,
				"allow_model_virtual_keys": true, "model_virtual_key_member_limit": 1,
			}, bearer(w.adminA)), http.StatusOK, "")

			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			var requests sync.WaitGroup
			defer func() {
				cancel()
				requests.Wait()
			}()
			results := []chan response{make(chan response, 1), make(chan response, 1)}
			err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
				// SHARE 允许 COUNT 和身份校验，阻塞 INSERT / UPDATE。在第一个请求读完
				// 配额、等待写入后再启动第二个，稳定复现原先两个事务都通过检查的窗口。
				if _, err := tx.Exec(ctx, `LOCK TABLE model_virtual_keys IN SHARE MODE`); err != nil {
					return err
				}
				var blockerPID int32
				if err := tx.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&blockerPID); err != nil {
					return err
				}
				for i := range results {
					requests.Go(func() {
						results[i] <- c.do(http.MethodPost, paths[i], bodies[i], bearer(token), h,
							func(r *http.Request) { *r = *r.WithContext(ctx) })
					})
					if err := waitModelKeyWrites(ctx, blockerPID, i+1); err != nil {
						return err
					}
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			created, rejected := 0, 0
			for _, result := range results {
				select {
				case r := <-result:
					switch r.status {
					case http.StatusCreated, http.StatusOK:
						created++
					case http.StatusUnprocessableEntity:
						expect(t, r, http.StatusUnprocessableEntity, "QUOTA_EXCEEDED")
						rejected++
					default:
						t.Fatalf("unexpected issuance status: %d %v", r.status, r.body)
					}
				case <-ctx.Done():
					t.Fatal("virtual key write did not resume")
				}
			}
			var active int
			scan(t, store.Scope{TenantID: w.tenantA}, `SELECT count(*) FROM model_virtual_keys
				WHERE tenant_id = $1 AND user_id = $2 AND revoked_at IS NULL AND expires_at > now()`, []any{w.tenantA, userID}, &active)
			if created != 1 || rejected != 1 || active != 1 {
				t.Fatalf("limit=1: succeeded=%d rejected=%d active=%d", created, rejected, active)
			}
		})
	}
}

func waitModelKeyWrites(ctx context.Context, blockerPID int32, want int) error {
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		var n int
		// 修复后第二个请求等待第一个请求持有的配额锁；修复前两个都等待表锁。
		// 递归检查阻塞链，两种实现都不需要依赖固定延时或生产代码测试钩子。
		if err := db.Pool().QueryRow(ctx, `WITH RECURSIVE blocked(pid) AS (
			SELECT pid FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid))
			UNION
			SELECT a.pid FROM pg_stat_activity a JOIN blocked b ON b.pid = ANY(pg_blocking_pids(a.pid))
		) SELECT count(*) FROM blocked`, blockerPID).Scan(&n); err != nil {
			return err
		}
		if n == want {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for %d blocked virtual key writes: %w", want, ctx.Err())
		case <-ticker.C:
		}
	}
}

func TestModelVirtualKeyRotationQuota(t *testing.T) {
	c, w := vkClient(t)
	h := tenantHeader(w.slugA)
	issue := func() string {
		t.Helper()
		r := c.do(http.MethodPost, "/me/model-keys", map[string]any{"project_id": w.p1}, bearer(w.memberA), h)
		expect(t, r, http.StatusCreated, "")
		return r.str("id")
	}
	active, expired := issue(), issue()
	execSQL(t, store.Scope{TenantID: w.tenantA}, `UPDATE model_virtual_keys SET created_at = now() - interval '2 hours', expires_at = now() - interval '1 hour'
		WHERE tenant_id = $1 AND id = $2`, w.tenantA, expired)
	expect(t, c.do(http.MethodPut, "/tenants/"+w.slugA+"/security-policy", map[string]any{
		"min_sandbox_level": "standard", "allow_member_capabilities": true,
		"allow_model_virtual_keys": true, "model_virtual_key_member_limit": 1,
	}, bearer(w.adminA)), http.StatusOK, "")
	// 已有效的 Key 轮换不新增名额；过期 Key 恢复有效则必须重新检查。
	expect(t, c.do(http.MethodPost, "/me/model-keys/"+active+":rotate", nil, bearer(w.memberA), h), http.StatusOK, "")
	expect(t, c.do(http.MethodPost, "/me/model-keys/"+expired+":rotate", nil, bearer(w.memberA), h), http.StatusUnprocessableEntity, "QUOTA_EXCEEDED")
	expect(t, c.do(http.MethodPost, "/me/model-keys/"+active+":revoke", nil, bearer(w.memberA), h), http.StatusOK, "")
	expect(t, c.do(http.MethodPost, "/me/model-keys/"+expired+":rotate", nil, bearer(w.memberA), h), http.StatusOK, "")
}
