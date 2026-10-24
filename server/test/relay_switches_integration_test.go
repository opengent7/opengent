//go:build integration

// 公网中继的管理员开关（产品负责人 2026-10-24，确认事项 34/53、49、54）：谁可以选择沙箱目标的平台入口（tenant_admin 默认 /
// super_admin_only / by_plan）、中继证书续期是否需要超级管理员批准（auto 默认 / manual）、修改入口后已有实例的处理
// （keep_until_rebuild 默认 / rebuild_on_next_wake）。
package test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/relay"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// putRelaySettings 以超级管理员修改中继设置，测试结束时恢复默认（平台单例，其他测试依赖默认值）。
func putRelaySettings(t *testing.T, c *client, super, chooser, renewal string) response {
	t.Helper()
	r := c.do(http.MethodPut, "/platform/relay-settings", map[string]any{"platform_entry_chooser": chooser, "cert_renewal": renewal}, bearer(super))
	expect(t, r, http.StatusOK, "")
	t.Cleanup(func() {
		if _, err := db.DB().ExecContext(context.Background(), `UPDATE platform_settings SET relay = '{}' WHERE id = 'default'`); err != nil {
			t.Errorf("reset relay settings: %v", err)
		}
	})
	return r
}

// TestRelaySettingsPlatformEntryChooser 覆盖确认事项 34/53：中继设置只有超级管理员能读写（写审计、校验取值）；三种取值下创建与
// 修改沙箱目标入口的权限（租户管理员、超级管理员、套餐 allow_relay），界面所需的 platform_entry_editable / relay_selectable，
// 以及成员 403、跨租户 404。
func TestRelaySettingsPlatformEntryChooser(t *testing.T) {
	c, built := newNodeClientWith(t, func(cfg *config.Server) {
		cfg.Secrets.MasterKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
		cfg.Tunnel.RelayEntry = relayEntry
	})
	built.Targets.SetSandboxDrivers(map[string]service.SandboxDriver{"opensandbox": fakeSandboxDriver{}})
	w := setupWorld(t, c)
	hA := tenantHeader(w.slugA)
	t.Cleanup(func() {
		if _, err := db.DB().ExecContext(context.Background(), `UPDATE plans SET allow_relay = false WHERE id = 'pln_default'`); err != nil {
			t.Errorf("reset plan: %v", err)
		}
	})

	// 设置：默认值、只有超级管理员、取值校验、审计。
	r := c.do(http.MethodGet, "/platform/relay-settings", nil, bearer(w.super))
	expect(t, r, http.StatusOK, "")
	if r.str("platform_entry_chooser") != "tenant_admin" || r.str("cert_renewal") != "auto" || r.body["relay_available"] != true {
		t.Fatalf("defaults: %v", r.body)
	}
	expect(t, c.do(http.MethodGet, "/platform/relay-settings", nil, bearer(w.adminA)), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPut, "/platform/relay-settings", map[string]any{"platform_entry_chooser": "tenant_admin", "cert_renewal": "auto"},
		bearer(w.adminA)), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPut, "/platform/relay-settings", map[string]any{"platform_entry_chooser": "everyone", "cert_renewal": "auto"},
		bearer(w.super)), http.StatusBadRequest, "INVALID_ARGUMENT")

	osb := func(name, entry string) map[string]any {
		return map[string]any{"name": name, "type": "sandbox", "sandbox": map[string]any{
			"driver": "opensandbox", "hosting": "self-hosted", "endpoint": "http://10.0.0.5:8090", "max_concurrency": 2, "platform_entry": entry,
		}}
	}
	sandboxOf := func(r response) map[string]any { return r.body["sandbox"].(map[string]any) }
	drivers := func(token string) map[string]any {
		r := c.do(http.MethodGet, "/sandbox-drivers", nil, bearer(token), hA)
		expect(t, r, http.StatusOK, "")
		return r.body
	}

	// tenant_admin（默认）：租户管理员可以选中继。
	r = c.do(http.MethodPost, "/targets", osb("relay-default", "relay"), bearer(w.adminA), hA)
	expect(t, r, http.StatusCreated, "")
	if sb := sandboxOf(r); sb["platform_entry_editable"] != true || sb["relay_selectable"] != true || sb["platform_entry_migration"] != "keep_until_rebuild" {
		t.Fatalf("tenant_admin view: %v", sb)
	}
	if d := drivers(w.adminA); d["relay_selectable"] != true {
		t.Fatalf("drivers under tenant_admin: %v", d)
	}

	// super_admin_only：租户管理员不能选中继、也不能改入口（两个方向）；直连新建不受影响；超级管理员可以。
	r = putRelaySettings(t, c, w.super, "super_admin_only", "auto")
	if r.str("platform_entry_chooser") != "super_admin_only" {
		t.Fatalf("saved: %v", r.body)
	}
	if a := latestAudit(t, "updateRelaySettings", "relay", "success"); !strings.Contains(a.params, "super_admin_only") {
		t.Fatalf("audit: %+v", a)
	}
	r = c.do(http.MethodPost, "/targets", osb("relay-tenant", "relay"), bearer(w.adminA), hA)
	expect(t, r, http.StatusForbidden, "PERMISSION_DENIED")
	if errorReason(r) != "platform_entry_super_admin_only" {
		t.Fatalf("reason: %v", r.body)
	}
	r = c.do(http.MethodPost, "/targets", osb("direct-tenant", "direct"), bearer(w.adminA), hA)
	expect(t, r, http.StatusCreated, "")
	direct := r.str("id")
	if sb := sandboxOf(r); sb["platform_entry_editable"] != false || sb["relay_selectable"] != false {
		t.Fatalf("super_admin_only view for the tenant admin: %v", sb)
	}
	if d := drivers(w.adminA); d["relay_selectable"] != false || d["relay_available"] != true {
		t.Fatalf("drivers under super_admin_only: %v", d)
	}
	r = c.do(http.MethodPatch, "/targets/"+direct, map[string]any{"platform_entry": "relay"}, bearer(w.adminA), hA)
	expect(t, r, http.StatusForbidden, "PERMISSION_DENIED")
	// 入口不变的修改（只改其他字段或同值）仍然允许。
	expect(t, c.do(http.MethodPatch, "/targets/"+direct, map[string]any{"platform_entry": "direct", "name": "direct-renamed"}, bearer(w.adminA), hA),
		http.StatusOK, "")
	expect(t, c.do(http.MethodPatch, "/targets/"+direct, map[string]any{"platform_entry": "relay"}, bearer(w.memberA), hA), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPatch, "/targets/"+direct, map[string]any{"platform_entry": "relay"}, bearer(w.super), tenantHeader(w.slugB)),
		http.StatusNotFound, "NOT_FOUND")
	r = c.do(http.MethodPatch, "/targets/"+direct, map[string]any{"platform_entry": "relay"}, bearer(w.super), hA)
	expect(t, r, http.StatusOK, "")
	if sb := sandboxOf(r); sb["platform_entry"] != "relay" || sb["platform_entry_editable"] != true || sb["relay_selectable"] != true {
		t.Fatalf("super admin view: %v", sb)
	}
	expect(t, c.do(http.MethodPatch, "/targets/"+direct, map[string]any{"platform_entry": "direct"}, bearer(w.adminA), hA), http.StatusForbidden, "PERMISSION_DENIED")

	// by_plan：套餐未开放时不能改为中继（改回直连始终允许）；套餐开放后可以。
	putRelaySettings(t, c, w.super, "by_plan", "auto")
	if d := drivers(w.adminA); d["relay_selectable"] != false {
		t.Fatalf("drivers under by_plan without the plan flag: %v", d)
	}
	r = c.do(http.MethodPatch, "/targets/"+direct, map[string]any{"platform_entry": "direct"}, bearer(w.adminA), hA)
	expect(t, r, http.StatusOK, "")
	if sb := sandboxOf(r); sb["platform_entry_editable"] != true || sb["relay_selectable"] != false {
		t.Fatalf("by_plan view without the plan flag: %v", sb)
	}
	r = c.do(http.MethodPatch, "/targets/"+direct, map[string]any{"platform_entry": "relay"}, bearer(w.adminA), hA)
	expect(t, r, http.StatusForbidden, "PERMISSION_DENIED")
	if errorReason(r) != "relay_not_in_plan" {
		t.Fatalf("reason: %v", r.body)
	}
	r = c.do(http.MethodPost, "/targets", osb("relay-plan", "relay"), bearer(w.adminA), hA)
	expect(t, r, http.StatusForbidden, "PERMISSION_DENIED")
	// 套餐开关：只有超级管理员，写审计。
	expect(t, c.do(http.MethodPatch, "/plans/pln_default", map[string]any{"allow_relay": true}, bearer(w.adminA)), http.StatusForbidden, "PERMISSION_DENIED")
	r = c.do(http.MethodPatch, "/plans/pln_default", map[string]any{"allow_relay": true}, bearer(w.super))
	expect(t, r, http.StatusOK, "")
	if r.body["allow_relay"] != true {
		t.Fatalf("plan: %v", r.body)
	}
	if a := latestAudit(t, "updatePlan", "pln_default", "success"); !strings.Contains(a.params, "allow_relay") {
		t.Fatalf("plan audit: %+v", a)
	}
	if d := drivers(w.adminA); d["relay_selectable"] != true {
		t.Fatalf("drivers under by_plan with the plan flag: %v", d)
	}
	r = c.do(http.MethodPatch, "/targets/"+direct, map[string]any{"platform_entry": "relay"}, bearer(w.adminA), hA)
	expect(t, r, http.StatusOK, "")
	if a := latestAudit(t, "updateTarget", direct, "success"); !strings.Contains(a.params, "relay") {
		t.Fatalf("target audit: %+v", a)
	}
	// 收回套餐开关不影响已选择中继的目标，改回直连仍然允许。
	expect(t, c.do(http.MethodPatch, "/plans/pln_default", map[string]any{"allow_relay": false}, bearer(w.super)), http.StatusOK, "")
	if sb := sandboxOf(c.do(http.MethodGet, "/targets/"+direct, nil, bearer(w.adminA), hA)); sb["platform_entry"] != "relay" {
		t.Fatalf("existing relay target: %v", sb)
	}
	expect(t, c.do(http.MethodPatch, "/targets/"+direct, map[string]any{"platform_entry": "direct"}, bearer(w.adminA), hA), http.StatusOK, "")

	// 修改入口后已有实例的处理：只用于沙箱目标，校验取值，写审计。
	r = c.do(http.MethodPatch, "/targets/"+direct, map[string]any{"platform_entry_migration": "rebuild_on_next_wake"}, bearer(w.adminA), hA)
	expect(t, r, http.StatusOK, "")
	if sb := sandboxOf(r); sb["platform_entry_migration"] != "rebuild_on_next_wake" {
		t.Fatalf("migration: %v", sb)
	}
	if a := latestAudit(t, "updateTarget", direct, "success"); !strings.Contains(a.params, "rebuild_on_next_wake") {
		t.Fatalf("migration audit: %+v", a)
	}
	expect(t, c.do(http.MethodPatch, "/targets/"+direct, map[string]any{"platform_entry_migration": "now"}, bearer(w.adminA), hA), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPatch, "/targets/"+direct, map[string]any{"platform_entry_migration": "keep_until_rebuild"}, bearer(w.memberA), hA),
		http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPatch, "/targets/"+direct, map[string]any{"platform_entry_migration": "keep_until_rebuild"}, bearer(w.super), tenantHeader(w.slugB)),
		http.StatusNotFound, "NOT_FOUND")
	docker := c.do(http.MethodPost, "/targets", map[string]any{"name": "docker", "type": "docker"}, bearer(w.adminA), hA).str("id")
	expect(t, c.do(http.MethodPatch, "/targets/"+docker, map[string]any{"platform_entry_migration": "rebuild_on_next_wake"}, bearer(w.adminA), hA),
		http.StatusBadRequest, "INVALID_ARGUMENT")
	in := osb("migrate-on-create", "direct")
	in["sandbox"].(map[string]any)["platform_entry_migration"] = "rebuild_on_next_wake"
	r = c.do(http.MethodPost, "/targets", in, bearer(w.adminA), hA)
	expect(t, r, http.StatusCreated, "")
	if sb := sandboxOf(r); sb["platform_entry_migration"] != "rebuild_on_next_wake" {
		t.Fatalf("migration on create: %v", sb)
	}
}

// TestRelayCertRenewalApproval 覆盖确认事项 49：cert_renewal=auto 时 Gateway 直接放行；manual 时登记申请（重复请求只累计次数、
// 写一条审计），超级管理员批准后放行，签发后申请结束；中继换私钥时批准作废；驳回；接口只有超级管理员。
func TestRelayCertRenewalApproval(t *testing.T) {
	ctx := context.Background()
	c := newClient(t, nil)
	w := setupWorld(t, c)
	name := "relay-it-" + w.slugA
	gate := service.NewRelayRenewalGate(db, clock.Real{}, "gw-0", discard)
	notAfter := time.Now().Add(10 * 24 * time.Hour).UTC().Truncate(time.Second)
	req := relay.RenewalRequest{Name: name, SPKISHA256: strings.Repeat("ab", 32), CurrentNotAfter: notAfter}
	listOpen := func() []any {
		t.Helper()
		r := c.do(http.MethodGet, "/platform/relay-cert-renewals?open_only=true", nil, bearer(w.super))
		expect(t, r, http.StatusOK, "")
		var out []any
		for _, it := range r.body["items"].([]any) {
			if it.(map[string]any)["relay_name"] == name {
				out = append(out, it)
			}
		}
		return out
	}

	// auto（默认）：直接放行，不登记。
	if err := gate.Authorize(ctx, req); err != nil {
		t.Fatalf("auto renewal: %v", err)
	}
	if got := listOpen(); len(got) != 0 {
		t.Fatalf("auto renewal must not create requests: %v", got)
	}

	// manual：登记待批准的申请，重复请求累计次数。
	putRelaySettings(t, c, w.super, "tenant_admin", "manual")
	for range 2 {
		if err := gate.Authorize(ctx, req); !errors.Is(err, relay.ErrRenewalAwaitingApproval) {
			t.Fatalf("manual renewal must wait for approval: %v", err)
		}
	}
	open := listOpen()
	if len(open) != 1 {
		t.Fatalf("open requests: %v", open)
	}
	item := open[0].(map[string]any)
	id := item["id"].(string)
	if item["status"] != "pending" || item["request_count"] != float64(2) || item["requested_by"] != "gateway:gw-0" ||
		item["current_not_after"] != notAfter.Format(time.RFC3339) || item["spki_sha256"] != req.SPKISHA256 {
		t.Fatalf("request: %v", item)
	}
	if a := latestAudit(t, "requestRelayCertificateRenewal", name, "success"); !strings.Contains(a.params, id) {
		t.Fatalf("request audit: %+v", a)
	}

	// 只有超级管理员能查看与批准；不存在 404；批准后放行，重复批准 409。
	expect(t, c.do(http.MethodGet, "/platform/relay-cert-renewals", nil, bearer(w.adminA)), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPost, "/platform/relay-cert-renewals/"+id+":approve", nil, bearer(w.adminA)), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPost, "/platform/relay-cert-renewals/rcr_missing:approve", nil, bearer(w.super)), http.StatusNotFound, "NOT_FOUND")
	r := c.do(http.MethodPost, "/platform/relay-cert-renewals/"+id+":approve", nil, bearer(w.super))
	expect(t, r, http.StatusOK, "")
	if r.str("status") != "approved" || r.str("decided_by") == "" || r.str("decided_at") == "" {
		t.Fatalf("approved: %v", r.body)
	}
	if a := latestAudit(t, "approveRelayCertRenewal", name, "success"); !strings.Contains(a.params, id) {
		t.Fatalf("approve audit: %+v", a)
	}
	expect(t, c.do(http.MethodPost, "/platform/relay-cert-renewals/"+id+":approve", nil, bearer(w.super)), http.StatusConflict, "INVALID_STATE")
	if err := gate.Authorize(ctx, req); err != nil {
		t.Fatalf("approved renewal: %v", err)
	}
	// 签发（连接器的 OnRenewed / relay sign 结束未结束的申请）。
	if err := db.WithPlatformScope(ctx, func(q *sqlc.Queries) error {
		_, err := q.CloseRelayCertRenewals(ctx, sqlc.CloseRelayCertRenewalsParams{
			RelayName: name, IssuedSerial: "abc123", IssuedNotAfter: pgtype.Timestamptz{Time: notAfter.Add(90 * 24 * time.Hour), Valid: true},
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got := listOpen(); len(got) != 0 {
		t.Fatalf("issued request still open: %v", got)
	}
	r = c.do(http.MethodGet, "/platform/relay-cert-renewals", nil, bearer(w.super))
	expect(t, r, http.StatusOK, "")
	found := false
	for _, it := range r.body["items"].([]any) {
		if m := it.(map[string]any); m["id"] == id {
			found = m["status"] == "issued" && m["issued_serial"] == "abc123"
		}
	}
	if !found {
		t.Fatalf("issued request: %v", r.body)
	}

	// 中继换了私钥：已有的批准作废，回到待批准。
	if err := gate.Authorize(ctx, req); !errors.Is(err, relay.ErrRenewalAwaitingApproval) {
		t.Fatalf("a new renewal needs a new approval: %v", err)
	}
	id2 := listOpen()[0].(map[string]any)["id"].(string)
	expect(t, c.do(http.MethodPost, "/platform/relay-cert-renewals/"+id2+":approve", nil, bearer(w.super)), http.StatusOK, "")
	rekeyed := req
	rekeyed.SPKISHA256 = strings.Repeat("cd", 32)
	if err := gate.Authorize(ctx, rekeyed); !errors.Is(err, relay.ErrRenewalAwaitingApproval) {
		t.Fatalf("a new key must not reuse the approval: %v", err)
	}
	if open := listOpen(); len(open) != 1 || open[0].(map[string]any)["status"] != "pending" ||
		open[0].(map[string]any)["spki_sha256"] != rekeyed.SPKISHA256 || open[0].(map[string]any)["request_count"] != float64(1) {
		t.Fatalf("rekeyed request: %v", open)
	}
	if a := latestAudit(t, "requestRelayCertificateRenewal", name, "success"); !strings.Contains(a.params, rekeyed.SPKISHA256) {
		t.Fatalf("rekeyed request audit: %+v", a)
	}

	// 驳回：申请结束，中继下一次请求登记新的申请。
	r = c.do(http.MethodPost, "/platform/relay-cert-renewals/"+id2+":reject", nil, bearer(w.super))
	expect(t, r, http.StatusOK, "")
	if r.str("status") != "rejected" {
		t.Fatalf("rejected: %v", r.body)
	}
	expect(t, c.do(http.MethodPost, "/platform/relay-cert-renewals/"+id2+":reject", nil, bearer(w.super)), http.StatusConflict, "INVALID_STATE")
	if got := listOpen(); len(got) != 0 {
		t.Fatalf("rejected request still open: %v", got)
	}
	if err := gate.Authorize(ctx, rekeyed); !errors.Is(err, relay.ErrRenewalAwaitingApproval) {
		t.Fatalf("after rejection: %v", err)
	}
	if got := listOpen(); len(got) != 1 || got[0].(map[string]any)["id"] == id2 {
		t.Fatalf("a new request after rejection: %v", got)
	}

	// 改回 auto：直接放行。
	putRelaySettings(t, c, w.super, "tenant_admin", "auto")
	if err := gate.Authorize(ctx, rekeyed); err != nil {
		t.Fatalf("auto again: %v", err)
	}
}

// entryRecordingPlatform 是记录每次 Ensure 注入地址的假沙箱平台（保留卷，可以从快照重建）。
type entryRecordingPlatform struct {
	*fakeSandboxPlatform
	mu      sync.Mutex
	ensures map[string][]provider.EnsureRequest
}

func (k *entryRecordingPlatform) KeepsData() bool { return true }

func (k *entryRecordingPlatform) Ensure(ctx context.Context, tgt sandbox.Target, r provider.EnsureRequest) error {
	k.mu.Lock()
	k.ensures[r.Instance.ID] = append(k.ensures[r.Instance.ID], r)
	k.mu.Unlock()
	return k.fakeSandboxPlatform.Ensure(ctx, tgt, r)
}

// TestSandboxPlatformEntryRebuildOnNextWake 覆盖确认事项 54：keep_until_rebuild（默认）时唤醒沿用原入口；改为
// rebuild_on_next_wake 后，使用另一个入口的实例下一次唤醒时改为重建（先做重建前快照，写审计），新沙箱使用目标当前的入口。
func TestSandboxPlatformEntryRebuildOnNextWake(t *testing.T) {
	lp := startLifecyclePlatform(t, func(cfg *config.Server) {
		cfg.Tunnel.RelayEntry = relayEntry
		cfg.ObjectStore = config.ObjectStore{Endpoint: "objects.example.test", Secure: true, Bucket: "snapshots", AccessKey: "ak", SecretKey: "sk", Region: "us-east-1", AddressingStyle: config.AddressingVirtual, PresignTTL: time.Hour}
	})
	c, w := lp.c, lp.w
	h := tenantHeader(w.slugA)
	ctx := context.Background()
	useDefaultRuntime(t, c, w.super, fakeDigestImage())
	runtimeAddr, _ := startFakeRuntimeAgent(t, lp.nodePlatform)
	platform := &entryRecordingPlatform{
		fakeSandboxPlatform: &fakeSandboxPlatform{t: t, runtime: runtimeAddr, enroll: lp.enrollAddr, hub: lp.hubAddr, dirs: map[string]string{}, running: map[string]context.CancelFunc{}, calls: map[string]int{}},
		ensures:             map[string][]provider.EnsureRequest{},
	}
	lp.built.Lifecycle.Sandboxes.Drivers["opensandbox"] = platform
	lp.built.Targets.SetSandboxDrivers(map[string]service.SandboxDriver{"opensandbox": platform})
	t.Cleanup(func() {
		platform.fakeSandboxPlatform.mu.Lock()
		defer platform.fakeSandboxPlatform.mu.Unlock()
		for _, cancel := range platform.running {
			cancel()
		}
	})
	r := c.do(http.MethodPost, "/targets", map[string]any{"name": "osb", "type": "sandbox", "sandbox": map[string]any{
		"driver": "opensandbox", "hosting": "self-hosted", "endpoint": "http://opensandbox.test:8090", "max_concurrency": 4,
	}}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	target := r.str("id")
	expect(t, c.do(http.MethodPut, "/targets/"+target+"/sandbox-credential", map[string]any{"api_key": "good-key"}, bearer(w.adminA), h), http.StatusOK, "")
	expect(t, c.do(http.MethodGet, "/instance-classes", nil, bearer(w.adminA), h), http.StatusOK, "")
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE instance_classes SET allowed_target_types = ARRAY['sandbox'] WHERE tenant_id = $1`, w.tenantA)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	lastAddrs := func(id string) []string {
		platform.mu.Lock()
		defer platform.mu.Unlock()
		e := platform.ensures[id]
		if len(e) == 0 {
			return nil
		}
		return sandbox.PlatformAddrs(e[len(e)-1].Env, nil)
	}
	direct := []string{"opengent.test:8443", "opengent.test:8444"}
	relayAddrs := []string{relayEntry.EnrollAddr, relayEntry.HubAddr}
	waitOp := func(opID, want string) response {
		t.Helper()
		var op response
		eventually(t, "operation "+opID+" is "+want, func() bool {
			op = c.do(http.MethodGet, "/operations/"+opID, nil, bearer(w.memberA), h)
			return op.str("status") == want
		})
		return op
	}

	r = c.do(http.MethodPost, "/instances", map[string]any{"name": "keep", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	keep := instOf(r)["id"].(string)
	lp.waitState(t, keep, "running")
	r = c.do(http.MethodPost, "/instances", map[string]any{"name": "move", "project_id": w.p1}, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	move := instOf(r)["id"].(string)
	lp.waitState(t, move, "running")
	if got := lastAddrs(move); !slices.Equal(got, direct) {
		t.Fatalf("created on the direct entry: %v", got)
	}

	// keep_until_rebuild（默认）：改为中继后，唤醒仍用直连。
	expect(t, c.do(http.MethodPatch, "/targets/"+target, map[string]any{"platform_entry": "relay"}, bearer(w.adminA), h), http.StatusOK, "")
	expect(t, c.do(http.MethodPost, "/instances/"+keep+":hibernate", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	lp.waitState(t, keep, "hibernated")
	r = c.do(http.MethodPost, "/instances/"+keep+":wake", nil, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	if typ := r.body["operation"].(map[string]any)["type"]; typ != "wake" {
		t.Fatalf("keep_until_rebuild must wake normally: %v", typ)
	}
	lp.waitState(t, keep, "running")
	if got := lastAddrs(keep); !slices.Equal(got, direct) {
		t.Fatalf("kept entry after wake: %v", got)
	}

	// rebuild_on_next_wake：下一次唤醒改为重建（重建前快照），新沙箱使用中继。
	expect(t, c.do(http.MethodPatch, "/targets/"+target, map[string]any{"platform_entry_migration": "rebuild_on_next_wake"}, bearer(w.adminA), h), http.StatusOK, "")
	expect(t, c.do(http.MethodPost, "/instances/"+move+":hibernate", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	lp.waitState(t, move, "hibernated")
	r = c.do(http.MethodPost, "/instances/"+move+":wake", nil, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	op := r.body["operation"].(map[string]any)
	if op["type"] != "rebuild" {
		t.Fatalf("rebuild_on_next_wake must rebuild: %v", op)
	}
	waitOp(op["id"].(string), "succeeded")
	lp.waitState(t, move, "running")
	if got := lastAddrs(move); !slices.Equal(got, relayAddrs) {
		t.Fatalf("rebuilt onto the relay: %v", got)
	}
	if a := latestAudit(t, "rebuildInstance", move, "success"); !strings.Contains(a.params, "platform_entry_changed") {
		t.Fatalf("rebuild audit: %+v", a)
	}
	var snaps int
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM snapshots WHERE tenant_id = $1 AND instance_id = $2 AND type = 'pre_rebuild'`, w.tenantA, move).Scan(&snaps)
	}); err != nil {
		t.Fatal(err)
	}
	if snaps != 1 {
		t.Fatalf("pre-rebuild snapshots: %d", snaps)
	}
	// 已在新入口上：再次休眠与唤醒是普通唤醒。
	expect(t, c.do(http.MethodPost, "/instances/"+move+":hibernate", nil, bearer(w.memberA), h), http.StatusAccepted, "")
	lp.waitState(t, move, "hibernated")
	r = c.do(http.MethodPost, "/instances/"+move+":wake", nil, bearer(w.memberA), h)
	expect(t, r, http.StatusAccepted, "")
	if typ := r.body["operation"].(map[string]any)["type"]; typ != "wake" {
		t.Fatalf("an instance already on the target's entry wakes normally: %v", typ)
	}
	lp.waitState(t, move, "running")
}
