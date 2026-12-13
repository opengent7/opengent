//go:build integration

package test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestRuntimeVerificationGate(t *testing.T) {
	lp := startLifecyclePlatform(t, func(cfg *config.Server) { cfg.Lifecycle.IdleCheckInterval = time.Hour })
	ctx := context.Background()
	node, _, _ := lp.setupFakeNode(t)
	owner := mustUserID(t, lp.c, lp.w.memberA)
	original, err := db.Queries().GetPlatformSettings(ctx)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := db.Pool().Exec(ctx, `UPDATE platform_settings SET verification=$1, runtime_registration=$2 WHERE id='default'`, original.Verification, original.RuntimeRegistration)
		require.NoError(t, err)
	})
	_, err = db.Pool().Exec(ctx, `UPDATE platform_settings SET verification='{}'::jsonb WHERE id='default'`)
	require.NoError(t, err)
	create := func() string {
		r := lp.c.do(http.MethodPost, "/runtimes", map[string]any{"version": uniqueSlug("verify"), "image": fakeDigestImage(), "t3_version": "test"}, bearer(lp.w.super))
		expect(t, r, http.StatusCreated, "")
		return r.str("id")
	}
	candidate := create()
	verify := func(id, token string) response {
		return lp.c.do(http.MethodPost, "/runtimes/"+id+":verify", nil, bearer(token))
	}
	expect(t, verify(candidate, lp.w.super), http.StatusConflict, "INVALID_STATE")
	settings := map[string]any{"branding": map[string]any{}, "default_locale": "zh-CN", "default_timezone": "Asia/Shanghai", "verification": map[string]any{"tenant_id": lp.w.tenantA, "project_id": lp.w.p1, "owner_id": owner}}
	expect(t, lp.c.do(http.MethodPut, "/settings", settings, bearer(lp.w.adminA)), http.StatusForbidden, "PERMISSION_DENIED")
	for _, cfg := range []map[string]any{
		{"tenant_id": lp.w.tenantA, "project_id": lp.w.pB, "owner_id": owner},
		{"tenant_id": lp.w.tenantA, "project_id": lp.w.p1, "owner_id": mustUserID(t, lp.c, lp.w.memberB)},
		{"tenant_id": lp.w.tenantA, "project_id": lp.w.p1, "owner_id": owner, "instance_class": "nonexistent"},
	} {
		bad := map[string]any{"branding": map[string]any{}, "default_locale": "zh-CN", "default_timezone": "Asia/Shanghai", "verification": cfg}
		r := lp.c.do(http.MethodPut, "/settings", bad, bearer(lp.w.super))
		require.Contains(t, []int{http.StatusBadRequest, http.StatusNotFound}, r.status)
	}
	r := lp.c.do(http.MethodPut, "/settings", settings, bearer(lp.w.super))
	expect(t, r, http.StatusOK, "")
	require.Equal(t, owner, r.body["verification"].(map[string]any)["owner_id"])
	expect(t, lp.c.do(http.MethodPut, "/settings", map[string]any{"branding": map[string]any{}, "default_locale": "zh-CN", "default_timezone": "Asia/Shanghai"}, bearer(lp.w.super)), http.StatusOK, "")
	require.NotNil(t, lp.c.do(http.MethodGet, "/settings", nil, bearer(lp.w.super)).body["verification"])
	expect(t, verify(candidate, lp.w.adminA), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, lp.c.do(http.MethodGet, "/runtimes/"+candidate+"/verifications", nil, bearer(lp.w.adminA)), http.StatusForbidden, "PERMISSION_DENIED")
	load := func(id string) sqlc.RuntimeVerification {
		var v sqlc.RuntimeVerification
		require.NoError(t, db.WithTx(ctx, func(q *sqlc.Queries) error {
			var err error
			v, err = q.GetLatestRuntimeVerification(ctx, id)
			return err
		}))
		return v
	}
	sweep := func(now time.Time) { require.NoError(t, lp.built.RuntimeVerifications.SweepVerifications(ctx, now)) }
	run := func(id string, fail, timeout, changed bool) sqlc.RuntimeVerification {
		node.rt.selfcheckFails.Store(fail)
		r := verify(id, lp.w.super)
		expect(t, r, http.StatusAccepted, "")
		require.Equal(t, "pending", r.str("status"))
		expect(t, verify(id, lp.w.super), http.StatusConflict, "CONFLICT")
		sweep(time.Now().UTC())
		v := load(id)
		require.Equal(t, "running", v.Status)
		inst := lp.waitState(t, v.InstanceID.String, "running")
		require.Equal(t, id, inst.str("runtime_version_id"))
		runtime, err := db.Queries().GetRuntimeVersion(ctx, id)
		require.NoError(t, err)
		node.mu.Lock()
		require.Equal(t, runtime.ImageRef, node.lastEnsure.GetImage())
		node.mu.Unlock()
		if changed {
			require.NoError(t, db.WithTenant(ctx, v.TenantID, "", func(q *sqlc.Queries) error {
				_, err := q.SetPendingRuntime(ctx, sqlc.SetPendingRuntimeParams{TenantID: v.TenantID, ID: v.InstanceID.String, RuntimeVersionID: pgtype.Text{String: candidate, Valid: true}})
				return err
			}))
		}
		if timeout {
			require.NoError(t, db.WithTenant(ctx, v.TenantID, "", func(q *sqlc.Queries) error {
				_, err := q.UpdateInstanceState(ctx, sqlc.UpdateInstanceStateParams{TenantID: v.TenantID, ID: v.InstanceID.String, State: "starting"})
				return err
			}))
			sweep(v.CreatedAt.Time.Add(16 * time.Minute))
		} else {
			sweep(time.Now().UTC())
		}
		v = load(id)
		require.True(t, v.FinishedAt.Valid)
		if timeout {
			require.NoError(t, db.WithTenant(ctx, v.TenantID, "", func(q *sqlc.Queries) error {
				_, err := q.UpdateInstanceState(ctx, sqlc.UpdateInstanceStateParams{TenantID: v.TenantID, ID: v.InstanceID.String, State: "running"})
				return err
			}))
			sweep(time.Now().UTC())
		}
		eventually(t, "verification instance purged", func() bool {
			var row sqlc.AgentInstance
			err := db.WithTenant(ctx, v.TenantID, "", func(q *sqlc.Queries) error {
				var e error
				row, e = q.GetInstanceAnyState(ctx, sqlc.GetInstanceAnyStateParams{TenantID: v.TenantID, ID: v.InstanceID.String})
				return e
			})
			return err == nil && row.State == "purged"
		})
		require.Equal(t, 1, auditCount(t, "verifyRuntime", v.ID, "success"))
		require.Equal(t, 1, auditCount(t, "runtimeVerificationFinished", v.ID, "success"))
		return v
	}
	passed := run(candidate, false, false, false)
	require.Equal(t, "passed", passed.Status)
	expect(t, lp.c.do(http.MethodPost, "/runtimes/"+candidate+":publish", nil, bearer(lp.w.super)), http.StatusOK, "")
	// Default promotion_requires is ["selfcheck", "gate_b"]: fake node without /v1/run-verify produces
	// coverage.gate_b=blocked and must fail closed on :set-default until Gate B passes or policy overrides.
	expect(t, lp.c.do(http.MethodPost, "/runtimes/"+candidate+":set-default", nil, bearer(lp.w.super)), http.StatusConflict, "INVALID_STATE")
	// Explicit ["selfcheck"] override retains legacy D-070 compatibility for images/nodes without Gate B.
	expect(t, lp.c.do(http.MethodPut, "/platform/runtime-registration-settings", map[string]any{
		"promotion_requires": []string{"selfcheck"},
	}, bearer(lp.w.super)), http.StatusOK, "")
	expect(t, lp.c.do(http.MethodPost, "/runtimes/"+candidate+":set-default", nil, bearer(lp.w.super)), http.StatusOK, "")
	latest := lp.c.do(http.MethodGet, "/runtimes/"+candidate+"/verifications?page_size=1", nil, bearer(lp.w.super))
	expect(t, latest, http.StatusOK, "")
	require.Len(t, latest.body["items"].([]any), 1)
	failed := run(candidate, true, false, false)
	require.Equal(t, "failed", failed.Status)
	expect(t, lp.c.do(http.MethodPost, "/runtimes/"+candidate+":set-default", nil, bearer(lp.w.super)), http.StatusConflict, "INVALID_STATE")
	page := lp.c.do(http.MethodGet, "/runtimes/"+candidate+"/verifications?page_size=1", nil, bearer(lp.w.super))
	require.Equal(t, failed.ID, page.body["items"].([]any)[0].(map[string]any)["id"])
	next := lp.c.do(http.MethodGet, "/runtimes/"+candidate+"/verifications?page_size=1&page_token="+page.str("next_page_token"), nil, bearer(lp.w.super))
	require.Equal(t, passed.ID, next.body["items"].([]any)[0].(map[string]any)["id"])
	versions := lp.c.do(http.MethodGet, "/runtimes", nil, bearer(lp.w.memberA))
	for _, item := range versions.body["items"].([]any) {
		v := item.(map[string]any)
		if v["id"] == candidate {
			require.Equal(t, failed.ID, v["latest_verification"].(map[string]any)["id"])
		}
	}

	timed := run(create(), false, true, false)
	require.Equal(t, "failed", timed.Status)
	require.Contains(t, timed.Error, "timed out")
	changed := run(create(), false, false, true)
	require.Equal(t, "failed", changed.Status)
	require.Contains(t, changed.Error, "runtime version changed")
	unverified := create()
	expect(t, lp.c.do(http.MethodPost, "/runtimes/"+unverified+":publish", nil, bearer(lp.w.super)), http.StatusOK, "")
	expect(t, lp.c.do(http.MethodPost, "/runtimes/"+unverified+":set-default", nil, bearer(lp.w.super)), http.StatusConflict, "INVALID_STATE")
	expect(t, lp.c.do(http.MethodPost, "/runtimes/"+unverified+":set-default", map[string]any{"force": true}, bearer(lp.w.super)), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, lp.c.do(http.MethodPost, "/runtimes/"+unverified+":set-default", runtimeTestOverride(), bearer(lp.w.adminA)), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, lp.c.do(http.MethodPost, "/runtimes/"+unverified+":set-default", runtimeTestOverride(), bearer(lp.w.super)), http.StatusOK, "")
	var params map[string]any
	require.NoError(t, json.Unmarshal([]byte(latestAudit(t, "setDefaultRuntime", unverified, "success").params), &params))
	require.Equal(t, true, params["force"])
	require.Equal(t, runtimeTestOverride()["reason"], params["reason"])
	rollout := map[string]any{"runtime_version_id": unverified, "strategy": "on_next_start"}
	expect(t, lp.c.do(http.MethodPost, "/runtime-rollouts", rollout, bearer(lp.w.super)), http.StatusConflict, "INVALID_STATE")
	rollout["force"], rollout["reason"] = true, "Emergency rollout reviewed"
	r = lp.c.do(http.MethodPost, "/runtime-rollouts", rollout, bearer(lp.w.super))
	expect(t, r, http.StatusCreated, "")
	expect(t, lp.c.do(http.MethodPost, "/runtime-rollouts/"+r.str("id")+":cancel", nil, bearer(lp.w.super)), http.StatusOK, "")
	expect(t, lp.c.do(http.MethodPost, "/runtimes/"+candidate+":block", map[string]any{"reason": "failed re-verification"}, bearer(lp.w.super)), http.StatusOK, "")
	expect(t, verify(candidate, lp.w.super), http.StatusConflict, "INVALID_STATE")
	sweep(time.Now().UTC())
	require.Equal(t, 1, auditCount(t, "runtimeVerificationFinished", failed.ID, "success"))

	// 验证实例豁免成员/项目配额：即使验证所有者实例配额已打满（1/1），平台验证仍能正常拉起并完成自检。
	expect(t, lp.c.do(http.MethodPut, "/tenants/"+lp.w.slugA+"/members/"+owner+"/quota", map[string]any{"instances": 1, "running_instances": 1}, bearer(lp.w.adminA)), http.StatusOK, "")
	t.Cleanup(func() {
		lp.c.do(http.MethodPut, "/tenants/"+lp.w.slugA+"/members/"+owner+"/quota", map[string]any{"instances": nil, "running_instances": nil}, bearer(lp.w.adminA))
	})
	filled := lp.c.do(http.MethodPost, "/instances", map[string]any{"project_id": lp.w.p1, "name": uniqueSlug("quota-fill"), "instance_class": "small-1c2g"}, bearer(lp.w.memberA), tenantHeader(lp.w.slugA))
	expect(t, filled, http.StatusAccepted, "")
	filledID := filled.body["instance"].(map[string]any)["id"].(string)
	lp.waitState(t, filledID, "running")
	// 确认普通成员此刻确实已达配额上限。
	expect(t, lp.c.do(http.MethodPost, "/instances", map[string]any{"project_id": lp.w.p1, "name": uniqueSlug("quota-over"), "instance_class": "small-1c2g"}, bearer(lp.w.memberA), tenantHeader(lp.w.slugA)), http.StatusUnprocessableEntity, "QUOTA_EXCEEDED")
	quotaExempt := run(create(), false, false, false)
	require.Equal(t, "passed", quotaExempt.Status)

	// 验证实例创建失败时透出安全归类原因（例如验证项目已归档）。
	require.NoError(t, db.WithTenant(ctx, lp.w.tenantA, "", func(q *sqlc.Queries) error {
		_, err := q.UpdateProjectStatus(ctx, sqlc.UpdateProjectStatusParams{TenantID: lp.w.tenantA, ID: lp.w.p1, Status: "archived"})
		return err
	}))
	t.Cleanup(func() {
		_ = db.WithTenant(ctx, lp.w.tenantA, "", func(q *sqlc.Queries) error {
			_, err := q.UpdateProjectStatus(ctx, sqlc.UpdateProjectStatusParams{TenantID: lp.w.tenantA, ID: lp.w.p1, Status: "active"})
			return err
		})
	})
	archivedCandidate := create()
	expect(t, verify(archivedCandidate, lp.w.super), http.StatusAccepted, "")
	sweep(time.Now().UTC())
	archivedVerif := load(archivedCandidate)
	require.Equal(t, "failed", archivedVerif.Status)
	require.Equal(t, "verification project is archived", archivedVerif.Error)
}
