//go:build integration

package test

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	authorizationv1 "k8s.io/api/authorization/v1"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/k8s"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type countingSandboxDriver struct {
	calls        *atomic.Int32
	allow        *atomic.Bool
	warnings     []string
	strictWarn   string
	customImages bool
	onCheck      func(t sandbox.Target)
}

func (d countingSandboxDriver) Capabilities() provider.Capabilities {
	return provider.Capabilities{
		Persistence: provider.PersistencePause, Hibernate: provider.HibernatePause,
		Hosting: provider.HostingSelfHosted, UserIsolation: true, CustomImage: d.customImages,
	}
}

func (d countingSandboxDriver) Check(_ context.Context, t sandbox.Target) provider.SandboxCheck {
	d.calls.Add(1)
	if d.onCheck != nil {
		d.onCheck(t)
	}
	if !d.allow.Load() || (t.APIKey != "good-secret-key-9xYz" && t.APIKey != "rotated-good-key-7788") {
		return provider.SandboxCheck{Reachable: true, Authorized: false, Error: "401 unauthorized"}
	}
	return provider.SandboxCheck{Reachable: true, Authorized: true, Warnings: append([]string(nil), d.warnings...)}
}

func (d countingSandboxDriver) AccountWarnings() map[string]string {
	if d.strictWarn == "" {
		return nil
	}
	return map[string]string{d.strictWarn: "missing write:registries permission"}
}

type fixedProbeLimiter struct {
	limit int64
	used  atomic.Int64
}

func (l *fixedProbeLimiter) AllowN(_ context.Context, _ string, cost int) (bool, time.Duration, error) {
	if l.used.Add(int64(cost)) > l.limit {
		return false, 30 * time.Second, nil
	}
	return true, 0, nil
}

// waitForBlockedSQL 等待 PostgreSQL 中出现至少 want 个正在等行锁且匹配 sqlPattern 的会话，
// 替代不确定的 sleep，直接证明并发写事务已停在目标锁点上。
func waitForBlockedSQL(t *testing.T, sqlPattern string, want int) {
	t.Helper()
	ctx := t.Context()
	// db.Pool() 在 AfterConnect 中执行了 SET ROLE opengent_app，非超级用户无法读取其他会话的 pg_stat_activity 明细；
	// 这里以测试库原始连接串直连一次（不切换角色）以准确观测锁等待与 SQL 文本。
	conn, err := pgx.Connect(ctx, db.Pool().Config().ConnString())
	if err != nil {
		t.Fatalf("connect observer for pg_stat_activity: %v", err)
	}
	defer func() { _ = conn.Close(ctx) }()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var n int
		err := conn.QueryRow(ctx, `
			SELECT count(*)
			FROM pg_stat_activity
			WHERE datname = current_database()
			  AND pid <> pg_backend_pid()
			  AND wait_event_type = 'Lock'
			  AND query LIKE $1
		`, sqlPattern).Scan(&n)
		if err == nil && n >= want {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	var dump []string
	if rows, err := conn.Query(ctx, `
		SELECT coalesce(state, ''), coalesce(wait_event_type, ''), coalesce(wait_event, ''), left(coalesce(query, ''), 160)
		FROM pg_stat_activity
		WHERE datname = current_database() AND pid <> pg_backend_pid()
	`); err == nil {
		defer rows.Close()
		for rows.Next() {
			var st, wet, we, q string
			if rows.Scan(&st, &wet, &we, &q) == nil {
				dump = append(dump, st+"/"+wet+":"+we+" => "+q)
			}
		}
	}
	t.Fatalf("timed out waiting for %d blocked SQL session(s) matching %q; active=%v", want, sqlPattern, dump)
}

func TestSandboxPreCheckAndAtomicCreate(t *testing.T) {
	c, built := newNodeClientWith(t, func(cfg *config.Server) {
		cfg.Secrets.MasterKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
		cfg.Tunnel.EnrollPublicAddr = "10.1.6.6:8443"
		cfg.Tunnel.HubPublicAddr = "10.1.6.6:8444"
	})
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)
	ctx := context.Background()

	var calls atomic.Int32
	var allow atomic.Bool
	allow.Store(false)
	var blockKeyMu sync.Mutex
	var blockOnKey string
	var probeEntered chan struct{}
	var probeRelease chan struct{}

	driverHook := func(st sandbox.Target) {
		blockKeyMu.Lock()
		bk, entered, rel := blockOnKey, probeEntered, probeRelease
		blockKeyMu.Unlock()
		if bk != "" && st.APIKey == bk {
			close(entered)
			<-rel
		}
	}

	built.Targets.SetSandboxDrivers(map[string]service.SandboxDriver{
		"e2b":         countingSandboxDriver{calls: &calls, allow: &allow, customImages: true, onCheck: driverHook},
		"cubesandbox": countingSandboxDriver{calls: &calls, allow: &allow, customImages: true},
		"space":       countingSandboxDriver{calls: &calls, allow: &allow, customImages: false},
		"daytona":     countingSandboxDriver{calls: &calls, allow: &allow, warnings: []string{"daytona_registry_permission"}, strictWarn: "daytona_registry_permission"},
	})

	// 合法 API 路径前缀必须被保留。
	e2bCfg := map[string]any{
		"driver": "e2b", "hosting": "self-hosted", "endpoint": "http://10.0.0.5:3000/v1",
		"sandbox_url": "http://10.0.0.5:3002", "max_concurrency": 5,
	}
	// 非租户管理员无权调用预检；平台资源池 HTTP 白名单不开放沙箱预检（返回 404）。
	expect(t, c.do(http.MethodPost, "/sandbox-drivers:check", map[string]any{
		"sandbox": e2bCfg, "credential": map[string]any{"api_key": "bad-key"},
	}, bearer(w.memberA), h), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPost, "/sandbox-drivers:check", map[string]any{
		"sandbox": e2bCfg, "credential": map[string]any{"api_key": "bad-key"},
	}, bearer(w.super), tenantHeader("platform-pool")), http.StatusNotFound, "NOT_FOUND")

	// 携带 query 或 fragment 的地址在入口即被拒绝，绝不探测、绝不入库或记入审计。
	for _, badURL := range []string{"http://10.0.0.5:3000?leak=1", "http://10.0.0.5:3000#frag"} {
		expect(t, c.do(http.MethodPost, "/sandbox-drivers:check", map[string]any{
			"sandbox":    map[string]any{"driver": "e2b", "hosting": "self-hosted", "endpoint": badURL, "max_concurrency": 5},
			"credential": map[string]any{"api_key": "good-secret-key-9xYz"},
		}, bearer(w.adminA), h), http.StatusBadRequest, "INVALID_ARGUMENT")
	}
	// 全空白 API Key 在预检、一步创建与轮换入口均被拒绝。
	expect(t, c.do(http.MethodPost, "/sandbox-drivers:check", map[string]any{
		"sandbox": e2bCfg, "credential": map[string]any{"api_key": "   \t "},
	}, bearer(w.adminA), h), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPost, "/targets", map[string]any{
		"name": "ws-key", "type": "sandbox", "sandbox": e2bCfg,
		"sandbox_credential": map[string]any{"api_key": "   "},
	}, bearer(w.adminA), h), http.StatusBadRequest, "INVALID_ARGUMENT")

	// 云元数据地址被拒绝且不触发探测。
	expect(t, c.do(http.MethodPost, "/sandbox-drivers:check", map[string]any{
		"sandbox": map[string]any{
			"driver": "e2b", "hosting": "self-hosted", "endpoint": "http://169.254.169.254", "max_concurrency": 5,
		},
		"credential": map[string]any{"api_key": "good-secret-key-9xYz"},
	}, bearer(w.adminA), h), http.StatusBadRequest, "ADDRESS_NOT_ALLOWED")
	if calls.Load() != 0 {
		t.Fatalf("invalid/metadata requests must not probe upstream, got %d calls", calls.Load())
	}

	// 套餐未开放 SaaS 时预检直接返回 INVALID_STATE。
	expect(t, c.do(http.MethodPost, "/sandbox-drivers:check", map[string]any{
		"sandbox": map[string]any{
			"driver": "e2b", "hosting": "saas", "endpoint": "https://api.e2b.app", "max_concurrency": 5,
			"region": "us-east", "data_processor": "E2B", "acknowledge_data_processing": true,
		},
		"credential": map[string]any{"api_key": "good-secret-key-9xYz"},
	}, bearer(w.adminA), h), http.StatusConflict, "INVALID_STATE")

	// 预检失败：返回 200 ok=false、不创建目标、不泄露 Key。
	const secretKey = "good-secret-key-9xYz"
	const badKey = "bad-secret-key-0000"
	idem := func(k string) opt { return func(r *http.Request) { r.Header.Set("Idempotency-Key", k) } }
	r := c.do(http.MethodPost, "/sandbox-drivers:check", map[string]any{
		"sandbox": e2bCfg, "credential": map[string]any{"api_key": badKey},
	}, bearer(w.adminA), h, idem("probe-reuse-key"))
	expect(t, r, http.StatusOK, "")
	if r.body["ok"] != false || r.body["reachable"] != true || r.body["authorized"] != false {
		t.Fatalf("unexpected failed pre-check response: %v", r.body)
	}
	if list := c.do(http.MethodGet, "/targets", nil, bearer(w.adminA), h); len(list.body["items"].([]any)) != 0 {
		t.Fatalf("pre-check must not create targets, got %v", list.body["items"])
	}

	// 同一 Idempotency-Key 下切为可用：transientProbeOperations 禁止缓存旧结果，应实时返回 ok=true 与私网入口警告。
	allow.Store(true)
	r = c.do(http.MethodPost, "/sandbox-drivers:check", map[string]any{
		"sandbox": e2bCfg, "credential": map[string]any{"api_key": secretKey},
	}, bearer(w.adminA), h, idem("probe-reuse-key"))
	expect(t, r, http.StatusOK, "")
	if r.body["ok"] != true {
		t.Fatalf("expected live ok=true without stale replay, got %v", r.body)
	}
	warns, _ := r.body["warnings"].([]any)
	if len(warns) != 1 || warns[0] != "platform_entry_private" {
		t.Fatalf("expected platform_entry_private warning, got %v", r.body)
	}
	if auditCount(t, "checkSandboxDriver", "", "success") < 2 {
		t.Fatal("checkSandboxDriver must be audited")
	}

	// 原子创建失败（错误 Key）：返回 400 + 结构化 details.check（含 ok=false）、写脱敏审计且列表为空。
	callsBefore := calls.Load()
	failCreate := c.do(http.MethodPost, "/targets", map[string]any{
		"name": "e2b-fail", "type": "sandbox",
		"sandbox":            e2bCfg,
		"sandbox_credential": map[string]any{"api_key": badKey},
		"visibility":         map[string]any{"mode": "projects", "project_ids": []string{w.p1}},
	}, bearer(w.adminA), h)
	expect(t, failCreate, http.StatusBadRequest, "INVALID_ARGUMENT")
	details := failCreate.body["error"].(map[string]any)["details"].(map[string]any)
	checkDetail := details["check"].(map[string]any)
	if details["field"] != "sandbox_credential" || checkDetail["ok"] != false || checkDetail["reachable"] != true {
		t.Fatalf("unexpected failed create details: %v", details)
	}
	if calls.Load() != callsBefore+1 {
		t.Fatalf("expected 1 probe on failed create, got %d", calls.Load()-callsBefore)
	}
	if list := c.do(http.MethodGet, "/targets", nil, bearer(w.adminA), h); len(list.body["items"].([]any)) != 0 {
		t.Fatalf("failed atomic create must not leave orphan targets: %v", list.body["items"])
	}
	if auditCount(t, "createTarget", "", "success") < 1 {
		t.Fatal("failed atomic create probe must leave an audit entry")
	}

	// 跨租户项目可见范围：在探测前即拒绝 404，零探测、零目标。
	callsBefore = calls.Load()
	expect(t, c.do(http.MethodPost, "/targets", map[string]any{
		"name": "e2b-cross-tenant", "type": "sandbox",
		"sandbox":            e2bCfg,
		"sandbox_credential": map[string]any{"api_key": secretKey},
		"visibility":         map[string]any{"mode": "projects", "project_ids": []string{w.pB}},
	}, bearer(w.adminA), h), http.StatusNotFound, "NOT_FOUND")
	if calls.Load() != callsBefore {
		t.Fatalf("cross-tenant visibility must fail before probing, got %d probes", calls.Load()-callsBefore)
	}

	// 原子创建成功：1 次探测，一次写入目标 + 加密凭据 + 项目可见范围 + 审计，且保留合法路径前缀 /v1。
	callsBefore = calls.Load()
	okCreate := c.do(http.MethodPost, "/targets", map[string]any{
		"name": "e2b-atomic", "type": "sandbox",
		"sandbox":            e2bCfg,
		"sandbox_credential": map[string]any{"api_key": secretKey},
		"visibility":         map[string]any{"mode": "projects", "project_ids": []string{w.p1}},
	}, bearer(w.adminA), h)
	expect(t, okCreate, http.StatusCreated, "")
	if calls.Load() != callsBefore+1 {
		t.Fatalf("expected exactly 1 probe on atomic create, got %d", calls.Load()-callsBefore)
	}
	targetID := okCreate.str("id")
	sb := okCreate.body["sandbox"].(map[string]any)
	if okCreate.str("status") != "ready" || okCreate.str("visibility") != "projects" || sb["key_last4"] != "9xYz" || sb["endpoint"] != "http://10.0.0.5:3000/v1" {
		t.Fatalf("unexpected atomic created target: %v", okCreate.body)
	}
	pids := okCreate.body["project_ids"].([]any)
	if len(pids) != 1 || pids[0] != w.p1 {
		t.Fatalf("expected atomic project_ids [%s], got %v", w.p1, pids)
	}
	if sb["check"].(map[string]any)["ok"] != true {
		t.Fatalf("expected saved check ok=true, got %v", sb["check"])
	}
	rawResp, _ := json.Marshal(okCreate.body)
	if strings.Contains(string(rawResp), "good-secret-key") {
		t.Fatal("create response must never echo plaintext api_key")
	}

	// 同名重复创建应在探测前直接返回 409 CONFLICT，不浪费上游探测。
	callsBefore = calls.Load()
	expect(t, c.do(http.MethodPost, "/targets", map[string]any{
		"name": "e2b-atomic", "type": "sandbox",
		"sandbox":            e2bCfg,
		"sandbox_credential": map[string]any{"api_key": secretKey},
	}, bearer(w.adminA), h), http.StatusConflict, "CONFLICT")
	if calls.Load() != callsBefore {
		t.Fatalf("duplicate name must fail before probing, got %d probes", calls.Load()-callsBefore)
	}

	// PUT 轮换空白 Key 拒绝；PUT 轮换失败返回完整 DTO（含 ok=false）并保留原健康 Key。
	expect(t, c.do(http.MethodPut, "/targets/"+targetID+"/sandbox-credential", map[string]any{
		"api_key": "   ",
	}, bearer(w.adminA), h), http.StatusBadRequest, "INVALID_ARGUMENT")
	rotFail := c.do(http.MethodPut, "/targets/"+targetID+"/sandbox-credential", map[string]any{
		"api_key": badKey,
	}, bearer(w.adminA), h)
	expect(t, rotFail, http.StatusBadRequest, "INVALID_ARGUMENT")
	rotDetails := rotFail.body["error"].(map[string]any)["details"].(map[string]any)
	if rotDetails["field"] != "api_key" || rotDetails["check"].(map[string]any)["ok"] != false {
		t.Fatalf("PUT rotation failure must map SandboxCheck DTO: %v", rotDetails)
	}

	// 并发复检与换密竞态：旧 Key 的 verify 阻塞在探测中，期间轮换为新 Key 成功；旧 Key 随后返回失败，绝不能覆写新 Key 的健康状态。
	probeEntered = make(chan struct{})
	probeRelease = make(chan struct{})
	blockKeyMu.Lock()
	blockOnKey = secretKey
	blockKeyMu.Unlock()

	var verifyResp response
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		verifyResp = c.do(http.MethodPost, "/targets/"+targetID+"/sandbox-credential:verify", nil, bearer(w.adminA), h)
	}()
	<-probeEntered
	// 旋转为新健康 Key（不阻塞）
	rotOK := c.do(http.MethodPut, "/targets/"+targetID+"/sandbox-credential", map[string]any{
		"api_key": "rotated-good-key-7788",
	}, bearer(w.adminA), h)
	expect(t, rotOK, http.StatusOK, "")
	if rotOK.str("key_last4") != "7788" {
		t.Fatalf("expected rotated key_last4 7788, got %v", rotOK.body)
	}
	// 使旧探测以失败返回
	allow.Store(false)
	close(probeRelease)
	wg.Wait()
	blockKeyMu.Lock()
	blockOnKey = ""
	blockKeyMu.Unlock()
	expect(t, verifyResp, http.StatusOK, "")
	// 验证目标仍保持新 Key 且健康（未被旧 Key 探测覆写）。
	afterRace := c.do(http.MethodGet, "/targets/"+targetID, nil, bearer(w.adminA), h)
	expect(t, afterRace, http.StatusOK, "")
	afterSB := afterRace.body["sandbox"].(map[string]any)
	if afterRace.str("status") != "ready" || afterSB["key_last4"] != "7788" || afterSB["check"].(map[string]any)["ok"] != true {
		t.Fatalf("stale verify overwrote rotated credential health: %v", afterRace.body)
	}
	allow.Store(true)

	// 审计日志中绝不能出现 API Key 或 query 参数。
	var leaked int
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM audit_logs WHERE params_digest::text LIKE '%secret-key%' OR params_digest::text LIKE '%rotated-good-key%' OR params_digest::text LIKE '%leak=1%'`).Scan(&leaked)
	}); err != nil {
		t.Fatal(err)
	}
	if leaked != 0 {
		t.Fatalf("audit_logs leaked secret or query param (%d rows)", leaked)
	}

	// 严格账号校验一致性 + SaaS 详情编辑修改地域/处理方需重新确认数据处理。
	var planID string
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT plan_id FROM tenants WHERE id = $1`, w.tenantA).Scan(&planID)
	}); err != nil {
		t.Fatal(err)
	}
	expect(t, c.do(http.MethodPatch, "/plans/"+planID, map[string]any{"allow_saas_sandbox": true}, bearer(w.super)), http.StatusOK, "")
	t.Cleanup(func() {
		c.do(http.MethodPatch, "/plans/"+planID, map[string]any{"allow_saas_sandbox": false}, bearer(w.super))
	})
	daytonaStrict := map[string]any{
		"driver": "daytona", "hosting": "saas", "endpoint": "https://app.daytona.io/api", "max_concurrency": 2,
		"region": "us", "data_processor": "Daytona Platforms Inc.", "acknowledge_data_processing": true,
		"settings": map[string]any{"strict_account_checks": true},
	}
	strictCheck := c.do(http.MethodPost, "/sandbox-drivers:check", map[string]any{
		"sandbox": daytonaStrict, "credential": map[string]any{"api_key": secretKey},
	}, bearer(w.adminA), h)
	expect(t, strictCheck, http.StatusOK, "")
	if strictCheck.body["ok"] != false || !strings.HasPrefix(strictCheck.str("error"), "daytona_registry_permission:") {
		t.Fatalf("strict pre-check must fail with reason, got %v", strictCheck.body)
	}
	expect(t, c.do(http.MethodPost, "/targets", map[string]any{
		"name": "daytona-strict-fail", "type": "sandbox",
		"sandbox":            daytonaStrict,
		"sandbox_credential": map[string]any{"api_key": secretKey},
	}, bearer(w.adminA), h), http.StatusBadRequest, "INVALID_ARGUMENT")

	// 创建一个 SaaS 目标，修改 region 未传 acknowledge_data_processing=true 时必须拒绝；传入后成功。
	saasCreate := c.do(http.MethodPost, "/targets", map[string]any{
		"name": "e2b-saas", "type": "sandbox",
		"sandbox": map[string]any{
			"driver": "e2b", "hosting": "saas", "endpoint": "https://api.e2b.app", "max_concurrency": 2,
			"region": "us-east", "data_processor": "E2B", "acknowledge_data_processing": true,
		},
		"sandbox_credential": map[string]any{"api_key": secretKey},
	}, bearer(w.adminA), h)
	expect(t, saasCreate, http.StatusCreated, "")
	saasID := saasCreate.str("id")
	expect(t, c.do(http.MethodPatch, "/targets/"+saasID, map[string]any{
		"sandbox": map[string]any{"region": "eu-west"},
	}, bearer(w.adminA), h), http.StatusBadRequest, "INVALID_ARGUMENT")
	expect(t, c.do(http.MethodPatch, "/targets/"+saasID, map[string]any{
		"sandbox": map[string]any{"region": "eu-west", "acknowledge_data_processing": true},
	}, bearer(w.adminA), h), http.StatusOK, "")

	// 平台资源池目标不允许设置 visibility。
	expect(t, c.do(http.MethodPost, "/targets", map[string]any{
		"name": "pool-bad-vis", "type": "docker",
		"visibility": map[string]any{"mode": "projects", "project_ids": []string{w.p1}},
	}, bearer(w.super), tenantHeader("platform-pool")), http.StatusBadRequest, "INVALID_ARGUMENT")

	// 租户探测限流生效：超额返回 429 RATE_LIMITED，且修改已配置凭据目标的 sandbox.options 也受同一探测预算约束。
	built.Targets.SetProbeLimiter(&fixedProbeLimiter{limit: 1})
	expect(t, c.do(http.MethodPost, "/sandbox-drivers:check", map[string]any{
		"sandbox": e2bCfg, "credential": map[string]any{"api_key": secretKey},
	}, bearer(w.adminA), h), http.StatusOK, "")
	expect(t, c.do(http.MethodPost, "/sandbox-drivers:check", map[string]any{
		"sandbox": e2bCfg, "credential": map[string]any{"api_key": secretKey},
	}, bearer(w.adminA), h), http.StatusTooManyRequests, "RATE_LIMITED")
	expect(t, c.do(http.MethodPatch, "/targets/"+targetID, map[string]any{
		"sandbox": map[string]any{"options": map[string]any{"session_cap": "12h"}},
	}, bearer(w.adminA), h), http.StatusTooManyRequests, "RATE_LIMITED")

	// 放开预算后：并发 verify 与 options 修改（凭据密文不变）时，旧 verify 结果绝不能覆盖新 options 对应的健康结果。
	built.Targets.SetProbeLimiter(nil)
	probeEntered = make(chan struct{})
	probeRelease = make(chan struct{})
	blockKeyMu.Lock()
	blockOnKey = "rotated-good-key-7788"
	blockKeyMu.Unlock()

	var optVerifyResp response
	wg.Add(1)
	go func() {
		defer wg.Done()
		optVerifyResp = c.do(http.MethodPost, "/targets/"+targetID+"/sandbox-credential:verify", nil, bearer(w.adminA), h)
	}()
	<-probeEntered
	// 放开 hook 对新 options 的探测阻塞，先更新 options 并通过校验
	blockKeyMu.Lock()
	blockOnKey = ""
	blockKeyMu.Unlock()
	expect(t, c.do(http.MethodPatch, "/targets/"+targetID, map[string]any{
		"sandbox": map[string]any{"options": map[string]any{"session_cap": "12h"}},
	}, bearer(w.adminA), h), http.StatusOK, "")
	// 让旧 options 下的 verify 返回失败，不应覆盖新健康态
	allow.Store(false)
	close(probeRelease)
	wg.Wait()
	expect(t, optVerifyResp, http.StatusOK, "")
	afterOptRace := c.do(http.MethodGet, "/targets/"+targetID, nil, bearer(w.adminA), h)
	expect(t, afterOptRace, http.StatusOK, "")
	if afterOptRace.str("status") != "ready" {
		t.Fatalf("stale verify overwrote health after options change: %v", afterOptRace.body)
	}
	allow.Store(true)

	// 并发 options 更新与端点变更+换密竞态：
	// 请求 A 携带原 endpoint + 新 options（与前端 SandboxConfigEditor 提交形态一致）并在事务外探测中阻塞；
	// 期间请求 B 修改 endpoint 并写入新健康凭据；请求 A 恢复进入写事务时必须立刻返回 409，绝不回滚 endpoint 或误清新凭据。
	probeEntered = make(chan struct{})
	probeRelease = make(chan struct{})
	blockKeyMu.Lock()
	blockOnKey = "rotated-good-key-7788"
	blockKeyMu.Unlock()

	var optRaceResp response
	wg.Add(1)
	go func() {
		defer wg.Done()
		optRaceResp = c.do(http.MethodPatch, "/targets/"+targetID, map[string]any{
			"sandbox": map[string]any{
				"endpoint": "http://10.0.0.5:3000/v1",
				"options":  map[string]any{"session_cap": "24h"},
			},
		}, bearer(w.adminA), h)
	}()
	<-probeEntered
	blockKeyMu.Lock()
	blockOnKey = ""
	blockKeyMu.Unlock()

	expect(t, c.do(http.MethodPatch, "/targets/"+targetID, map[string]any{
		"sandbox": map[string]any{"endpoint": "http://10.0.0.9:3000/v1"},
	}, bearer(w.adminA), h), http.StatusOK, "")
	expect(t, c.do(http.MethodPut, "/targets/"+targetID+"/sandbox-credential", map[string]any{
		"api_key": secretKey,
	}, bearer(w.adminA), h), http.StatusOK, "")

	close(probeRelease)
	wg.Wait()
	expect(t, optRaceResp, http.StatusConflict, "CONFLICT")
	afterDestRace := c.do(http.MethodGet, "/targets/"+targetID, nil, bearer(w.adminA), h)
	expect(t, afterDestRace, http.StatusOK, "")
	afterDestSB := afterDestRace.body["sandbox"].(map[string]any)
	if afterDestSB["endpoint"] != "http://10.0.0.9:3000/v1" || afterDestSB["key_last4"] != "9xYz" || afterDestRace.str("status") != "ready" {
		t.Fatalf("stale options PATCH overwrote concurrent endpoint/credential update: %v", afterDestRace.body)
	}

	// 初始无凭据目标的并发 options PATCH 竞态：
	// 目标最初未配置凭据（endpoint = 10.0.0.5），事务 B 持配置行锁更新 endpoint 为 10.0.0.9 并写入健康凭据（尚未提交）；
	// 同时请求 A 携带旧 endpoint + 新 options 进来，在 precheck 读取已提交的无凭据快照后阻塞在写事务的行锁上；
	// 事务 B 提交后请求 A 必须立刻返回 409，绝不能误判 destChanged 回滚 endpoint 或清空刚写入的健康凭据。
	credlessCreate := c.do(http.MethodPost, "/targets", map[string]any{
		"name": "e2b-credless-race", "type": "sandbox", "sandbox": e2bCfg,
	}, bearer(w.adminA), h)
	expect(t, credlessCreate, http.StatusCreated, "")
	credlessID := credlessCreate.str("id")

	credTxReady := make(chan struct{})
	commitCredTx := make(chan struct{})
	var closeCommitCredTx sync.Once
	releaseCredTx := func() { closeCommitCredTx.Do(func() { close(commitCredTx) }) }
	defer releaseCredTx()
	credTxDone := make(chan struct{})
	var credTxErr error
	go func() {
		defer close(credTxDone)
		credTxErr = db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries, _ pgx.Tx) error {
			cur, err := q.GetTargetSandboxConfigForUpdate(ctx, sqlc.GetTargetSandboxConfigForUpdateParams{
				TenantID: w.tenantA, TargetID: credlessID,
			})
			if err != nil {
				return err
			}
			if _, err := q.UpdateTargetSandboxConfig(ctx, sqlc.UpdateTargetSandboxConfigParams{
				TenantID: w.tenantA, TargetID: credlessID,
				Driver: cur.Driver, Hosting: cur.Hosting, Endpoint: "http://10.0.0.9:3000/v1",
				SandboxUrl: cur.SandboxUrl, EgressPolicy: cur.EgressPolicy, Region: cur.Region,
				DataProcessor: cur.DataProcessor, MaxConcurrency: cur.MaxConcurrency,
				Options: cur.Options, Settings: cur.Settings, EgressMode: cur.EgressMode,
			}); err != nil {
				return err
			}
			if _, err := q.SetTargetSandboxCredential(ctx, sqlc.SetTargetSandboxCredentialParams{
				TenantID:      w.tenantA,
				TargetID:      credlessID,
				CredentialEnc: []byte("sealed-cred-placeholder"),
				KeyLast4:      "9xYz",
				CheckResult:   []byte(`{"reachable":true,"authorized":true,"checked_at":"2026-12-08T00:00:00Z"}`),
				CheckedAt:     pgtype.Timestamptz{Time: time.Now().UTC(), Valid: true},
				Healthy:       true,
			}); err != nil {
				return err
			}
			close(credTxReady)
			<-commitCredTx
			return nil
		})
	}()
	<-credTxReady

	var credlessPatchResp response
	credlessDone := make(chan struct{})
	go func() {
		defer close(credlessDone)
		credlessPatchResp = c.do(http.MethodPatch, "/targets/"+credlessID, map[string]any{
			"sandbox": map[string]any{
				"endpoint": "http://10.0.0.5:3000/v1",
				"options":  map[string]any{"session_cap": "24h"},
			},
		}, bearer(w.adminA), h)
	}()
	waitForBlockedSQL(t, "%-- name: GetTargetSandboxConfigForUpdate%FOR UPDATE%", 1)
	releaseCredTx()
	<-credTxDone
	if credTxErr != nil {
		t.Fatalf("concurrent credless endpoint+credential commit tx failed: %v", credTxErr)
	}
	<-credlessDone
	expect(t, credlessPatchResp, http.StatusConflict, "CONFLICT")
	afterCredlessRace := c.do(http.MethodGet, "/targets/"+credlessID, nil, bearer(w.adminA), h)
	expect(t, afterCredlessRace, http.StatusOK, "")
	afterCredlessSB := afterCredlessRace.body["sandbox"].(map[string]any)
	if afterCredlessSB["endpoint"] != "http://10.0.0.9:3000/v1" || afterCredlessSB["key_last4"] != "9xYz" || afterCredlessRace.str("status") != "ready" {
		t.Fatalf("stale credless PATCH overwrote concurrent endpoint/credential update: %v", afterCredlessRace.body)
	}
}

func TestPGTargetProbeBudgetMultiReplica(t *testing.T) {
	c, _ := newNodeClientWith(t, func(cfg *config.Server) {
		cfg.Secrets.MasterKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
	})
	w := setupWorld(t, c)
	clk := clocktest.New(time.Date(2026, 12, 8, 1, 0, 0, 0, time.UTC))
	// 两个独立实例模拟多副本 API 共享同一个 PostgreSQL 预算。
	replicaA := service.NewPGTargetProbeBudget(db, clk)
	replicaB := service.NewPGTargetProbeBudget(db, clk)
	ctx := context.Background()

	var releases []func()
	for i := range 2 {
		rel, err := replicaA.Acquire(ctx, w.tenantA)
		if err != nil {
			t.Fatalf("replicaA slot %d failed: %v", i, err)
		}
		releases = append(releases, rel)
	}
	for i := range 2 {
		rel, err := replicaB.Acquire(ctx, w.tenantA)
		if err != nil {
			t.Fatalf("replicaB slot %d failed: %v", i, err)
		}
		releases = append(releases, rel)
	}
	// 跨副本总并发已达 4，第 5 个请求在任一副本均应返回 RATE_LIMITED。
	if _, err := replicaA.Acquire(ctx, w.tenantA); err == nil {
		t.Fatal("expected cross-replica concurrency cap on 5th probe")
	} else {
		var e *errs.Error
		if !errors.As(err, &e) || e.Code != errs.CodeRateLimited {
			t.Fatalf("expected RATE_LIMITED, got %v", err)
		}
	}
	// 另一租户配额独立。
	relB, err := replicaB.Acquire(ctx, w.tenantB)
	if err != nil {
		t.Fatalf("tenant B should not be blocked by tenant A: %v", err)
	}
	relB()

	// 释放全部租约后，继续跨副本消耗至 20 次/分上限，第 21 次被限流。
	for _, rel := range releases {
		rel()
	}
	for i := range 16 {
		budget := replicaA
		if i%2 == 1 {
			budget = replicaB
		}
		rel, err := budget.Acquire(ctx, w.tenantA)
		if err != nil {
			t.Fatalf("probe %d/20 failed unexpectedly: %v", i+5, err)
		}
		rel()
	}
	if _, err := replicaB.Acquire(ctx, w.tenantA); err == nil {
		t.Fatal("expected cross-replica minute rate limit on 21st probe")
	}
	// 推进时钟跨过 1 分钟窗口后立即恢复。
	clk.Advance(61 * time.Second)
	relAfter, err := replicaA.Acquire(ctx, w.tenantA)
	if err != nil {
		t.Fatalf("expected probe to succeed after window reset: %v", err)
	}
	relAfter()

	// 生产默认 DB 时钟在持锁后再单独读取 clock_timestamp()：
	// 先持桶行锁并观测 Acquire 已阻塞在 FOR UPDATE 上，再额外保持锁 1 秒（使其事务开始时间 now() 落后锁释放时间 >= 1 秒），
	// 锁释放前用独立原生 SQL `SELECT clock_timestamp()` 采样参考时间（不复用生产 sqlc helper，避免同源退化漏测），
	// 锁释放后校验落库 lease 的 expires_at 相对于锁释放时刻仍保有完整 45 秒租期。
	prodBudget := service.NewPGTargetProbeBudget(db, nil)
	lockHeld := make(chan struct{})
	releaseLock := make(chan struct{})
	var closeReleaseLock sync.Once
	unlockBucket := func() { closeReleaseLock.Do(func() { close(releaseLock) }) }
	defer unlockBucket()
	lockDone := make(chan struct{})
	var lockReleaseDBTime time.Time
	var lockErr error
	go func() {
		defer close(lockDone)
		lockErr = db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantB}, func(q *sqlc.Queries, tx pgx.Tx) error {
			if err := q.EnsureTargetProbeBucket(ctx, sqlc.EnsureTargetProbeBucketParams{TenantID: w.tenantB, WindowStart: pgtype.Timestamptz{Time: time.Unix(0, 0).UTC(), Valid: true}}); err != nil {
				return err
			}
			if _, err := q.GetTargetProbeBucketForUpdate(ctx, w.tenantB); err != nil {
				return err
			}
			close(lockHeld)
			<-releaseLock
			var ts pgtype.Timestamptz
			if err := tx.QueryRow(ctx, `SELECT clock_timestamp()::timestamptz`).Scan(&ts); err != nil {
				return err
			}
			lockReleaseDBTime = ts.Time.UTC()
			return nil
		})
	}()
	<-lockHeld
	var (
		relDB   func()
		acqErr  error
		acqDone = make(chan struct{})
	)
	go func() {
		defer close(acqDone)
		relDB, acqErr = prodBudget.Acquire(ctx, w.tenantB)
	}()
	waitForBlockedSQL(t, "%-- name: GetTargetProbeBucketForUpdate%FOR UPDATE%", 1)
	time.Sleep(1 * time.Second)
	unlockBucket()
	<-lockDone
	if lockErr != nil {
		t.Fatalf("bucket lock holder tx failed: %v", lockErr)
	}
	<-acqDone
	if acqErr != nil {
		t.Fatalf("DB-clock Acquire after row lock wait failed: %v", acqErr)
	}
	defer relDB()
	var leaseExpiresAt time.Time
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantB}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT expires_at FROM target_probe_leases WHERE tenant_id = $1`, w.tenantB).Scan(&leaseExpiresAt)
	}); err != nil {
		t.Fatalf("read persisted probe lease: %v", err)
	}
	remaining := leaseExpiresAt.UTC().Sub(lockReleaseDBTime)
	if remaining < 45*time.Second-100*time.Millisecond || remaining > 47*time.Second {
		t.Fatalf("probe lease expiry must use post-lock clock_timestamp(), not tx start now(): remaining=%v (lease=%v, lockReleased=%v)",
			remaining, leaseExpiresAt.UTC(), lockReleaseDBTime)
	}
}

func TestK8sPreCheckAndAtomicCreate(t *testing.T) {
	const token = "eyJhbGciOiJSUzI1NiJ9.atomic-k8s-secret-token-Ab9Z"
	const rotatedToken = "eyJhbGciOiJSUzI1NiJ9.rotated-k8s-secret-token-Xy12"
	var allowAll atomic.Bool
	var tunnelSecret atomic.Bool
	var blockMu sync.Mutex
	var blockOnAuth string
	var k8sProbeEntered chan struct{}
	var k8sProbeRelease chan struct{}
	var failOldToken atomic.Bool

	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		if r.URL.Path == "/version" {
			blockMu.Lock()
			ba, ent, rel := blockOnAuth, k8sProbeEntered, k8sProbeRelease
			blockMu.Unlock()
			if ba != "" && auth == ba {
				close(ent)
				<-rel
			}
		}
		if auth != "Bearer "+token && auth != "Bearer "+rotatedToken {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if auth == "Bearer "+token && failOldToken.Load() {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/version":
			_, _ = io.WriteString(w, `{"major":"1","minor":"31","gitVersion":"v1.31.2"}`)
		case strings.HasSuffix(r.URL.Path, "/selfsubjectaccessreviews"):
			var review authorizationv1.SelfSubjectAccessReview
			_ = json.NewDecoder(r.Body).Decode(&review)
			a := review.Spec.ResourceAttributes
			review.Status.Allowed = allowAll.Load() || a.Resource != "daemonsets" || a.Verb != "create"
			review.APIVersion, review.Kind = "authorization.k8s.io/v1", "SelfSubjectAccessReview"
			_ = json.NewEncoder(w).Encode(review)
		case strings.HasSuffix(r.URL.Path, "/subjectaccessreviews"):
			var review authorizationv1.SubjectAccessReview
			_ = json.NewDecoder(r.Body).Decode(&review)
			review.Status.Allowed = tunnelSecret.Load()
			review.APIVersion, review.Kind = "authorization.k8s.io/v1", "SubjectAccessReview"
			_ = json.NewEncoder(w).Encode(review)
		case strings.HasSuffix(r.URL.Path, "/storageclasses"):
			_, _ = io.WriteString(w, `{"kind":"StorageClassList","apiVersion":"storage.k8s.io/v1","items":[{"metadata":{"name":"local-path"},"provisioner":"x"}]}`)
		case strings.HasSuffix(r.URL.Path, "/runtimeclasses"):
			_, _ = io.WriteString(w, `{"kind":"RuntimeClassList","apiVersion":"node.k8s.io/v1","items":[]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer api.Close()
	caPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: api.Certificate().Raw}))

	c, built := newNodeClientWith(t, func(cfg *config.Server) {
		cfg.Mode = config.ModeProduction
		cfg.Secrets.MasterKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
	})
	built.Targets.SetCustomImagesEnabled(true)
	w := setupWorld(t, c)
	h := tenantHeader(w.slugA)
	ctx := context.Background()

	// 1. 接入前 GET /k8s-rbac：普通成员拒绝、平台资源池 HTTP 白名单隔离（404）、租户管理员直接拿到清单且无需目标。
	expect(t, c.do(http.MethodGet, "/k8s-rbac", nil, bearer(w.memberA), h), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodGet, "/k8s-rbac", nil, bearer(w.super), tenantHeader("platform-pool")), http.StatusNotFound, "NOT_FOUND")
	rbac := c.do(http.MethodGet, "/k8s-rbac", nil, bearer(w.adminA), h)
	expect(t, rbac, http.StatusOK, "")
	if !strings.Contains(rbac.str("manifest"), "kind: ClusterRole") || !strings.Contains(rbac.str("manifest"), "opengent-platform") {
		t.Fatalf("unexpected pre-create rbac manifest: %v", rbac.body)
	}

	cred := map[string]any{"kind": "token", "api_server": api.URL, "ca_pem": caPEM, "token": token}
	// 2. 预检先鉴权再解析（普通成员传入畸形 kubeconfig 也必须返回 403，而不是 400）；校验精确字段错误与 query 拒绝。
	expect(t, c.do(http.MethodPost, "/k8s-credential:check", map[string]any{
		"kind": "kubeconfig", "kubeconfig": "{not-yaml",
	}, bearer(w.memberA), h), http.StatusForbidden, "PERMISSION_DENIED")
	expect(t, c.do(http.MethodPost, "/k8s-credential:check", cred, bearer(w.super), tenantHeader("platform-pool")), http.StatusNotFound, "NOT_FOUND")
	// 生产模式默认禁止 api_server 指向控制面本机回环地址（SSRF 防护）。
	expect(t, c.do(http.MethodPost, "/k8s-credential:check", cred, bearer(w.adminA), h), http.StatusBadRequest, "ADDRESS_NOT_ALLOWED")
	// 放开本机测试回环限制后，校验字段错误、拒绝 insecure_skip_tls_verify=true 并完成本地 TLS 桩探测闭环。
	built.Targets.SetBlockLoopback(false)
	expectInvalidField(t, c.do(http.MethodPost, "/k8s-credential:check", map[string]any{
		"kind": "token", "api_server": api.URL + "?token=leak", "ca_pem": caPEM, "token": token,
	}, bearer(w.adminA), h), "api_server")
	expectInvalidField(t, c.do(http.MethodPost, "/k8s-credential:check", map[string]any{
		"kind": "token", "api_server": api.URL, "token": token,
	}, bearer(w.adminA), h), "ca_pem")
	expectInvalidField(t, c.do(http.MethodPost, "/k8s-credential:check", map[string]any{
		"kind": "token", "api_server": api.URL, "token": token, "insecure_skip_tls_verify": true,
	}, bearer(w.adminA), h), "insecure_skip_tls_verify")

	idem := func(k string) opt { return func(r *http.Request) { r.Header.Set("Idempotency-Key", k) } }
	chk := c.do(http.MethodPost, "/k8s-credential:check", cred, bearer(w.adminA), h, idem("k8s-probe"))
	expect(t, chk, http.StatusOK, "")
	if chk.body["ok"] != false || chk.body["reachable"] != true {
		t.Fatalf("expected missing-permission k8s check, got %v", chk.body)
	}
	if missing := chk.body["missing"].([]any); len(missing) != 1 || missing[0] != "create daemonsets.apps in opengent-system" {
		t.Fatalf("unexpected missing permissions: %v", missing)
	}

	// 3. 原子创建在缺权限时返回 400 + details.check 且不留目标。
	failCreate := c.do(http.MethodPost, "/targets", map[string]any{
		"name": "k8s-direct-fail", "type": "kubernetes", "access_mode": "api",
		"k8s_credential": cred,
		"visibility":     map[string]any{"mode": "projects", "project_ids": []string{w.p1}},
	}, bearer(w.adminA), h)
	expect(t, failCreate, http.StatusBadRequest, "INVALID_ARGUMENT")
	details := failCreate.body["error"].(map[string]any)["details"].(map[string]any)
	if details["field"] != "k8s_credential" || details["check"].(map[string]any)["ok"] != false {
		t.Fatalf("unexpected k8s failed create details: %v", details)
	}
	if list := c.do(http.MethodGet, "/targets", nil, bearer(w.adminA), h); len(list.body["items"].([]any)) != 0 {
		t.Fatalf("failed atomic k8s create must not leave orphan targets: %v", list.body["items"])
	}

	// 4. 补齐权限后：同一 Idempotency-Key 预检返回 ok=true（附 custom_image_pull_secret 告警），原子创建立即发出 1 次站内通知，且后台复检不重复通知。
	allowAll.Store(true)
	chk2 := c.do(http.MethodPost, "/k8s-credential:check", cred, bearer(w.adminA), h, idem("k8s-probe"))
	expect(t, chk2, http.StatusOK, "")
	if chk2.body["ok"] != true {
		t.Fatalf("expected live k8s check ok=true, got %v", chk2.body)
	}
	if ws := chk2.body["warnings"].([]any); len(ws) != 1 || ws[0].(map[string]any)["code"] != k8s.WarningCustomImagePullSecret {
		t.Fatalf("expected custom_image_pull_secret warning, got %v", ws)
	}

	okCreate := c.do(http.MethodPost, "/targets", map[string]any{
		"name": "k8s-direct-ok", "type": "kubernetes", "access_mode": "api",
		"k8s_credential": cred,
		"visibility":     map[string]any{"mode": "projects", "project_ids": []string{w.p1}},
	}, bearer(w.adminA), h)
	expect(t, okCreate, http.StatusCreated, "")
	targetID := okCreate.str("id")
	if okCreate.str("status") != "pending" || okCreate.str("visibility") != "projects" || okCreate.str("access_mode") != "api" {
		t.Fatalf("unexpected atomic k8s target: %v", okCreate.body)
	}
	// 首次创建自带 custom_image_pull_secret 告警时，在开启自定义镜像构建下必须立即触发一次通知。
	countWarnNotices := func() int {
		n := 0
		for _, typ := range notificationTypes(t, c, w.adminA) {
			if typ == "k8s.custom.image.permission.missing" {
				n++
			}
		}
		return n
	}
	if got := countWarnNotices(); got != 1 {
		t.Fatalf("expected 1 initial custom_image_pull_secret notification on atomic create, got %d", got)
	}
	// 后台复检不应重复通知同一持续告警。
	var k8sRow sqlc.ListK8sAPITargetsRow
	if err := db.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		rows, err := q.ListK8sAPITargets(ctx)
		if err != nil {
			return err
		}
		for _, r := range rows {
			if r.ID == targetID {
				k8sRow = r
				return nil
			}
		}
		return pgx.ErrNoRows
	}); err != nil {
		t.Fatal(err)
	}
	parsedForRecheck, err := k8s.Parse(k8s.Credential{Kind: k8s.CredentialToken, APIServer: api.URL, CAPEM: caPEM, Token: token}, false)
	if err != nil {
		t.Fatal(err)
	}
	if healthy, err := built.Targets.RecheckK8sCredential(ctx, k8sRow, parsedForRecheck); err != nil || !healthy {
		t.Fatalf("recheck failed: %v %v", healthy, err)
	}
	if got := countWarnNotices(); got != 1 {
		t.Fatalf("recheck must not duplicate initial warning notification, got %d", got)
	}

	// 5. PUT 轮换失败（不可达/鉴权失败）必须映射完整 K8sCredentialCheck DTO（missing 为 [] 而非省略），防止前端渲染崩溃。
	rotFail := c.do(http.MethodPut, "/targets/"+targetID+"/k8s-credential", map[string]any{
		"kind": "token", "api_server": api.URL, "ca_pem": caPEM, "token": "wrong-token-0000",
	}, bearer(w.adminA), h)
	expect(t, rotFail, http.StatusBadRequest, "INVALID_ARGUMENT")
	rotCheck := rotFail.body["error"].(map[string]any)["details"].(map[string]any)["check"].(map[string]any)
	if rotCheck["ok"] != false || rotCheck["missing"] == nil || rotCheck["storage_classes"] == nil || rotCheck["runtime_classes"] == nil {
		t.Fatalf("PUT rotation failure must return full K8sCredentialCheck DTO with non-nil arrays: %v", rotCheck)
	}

	// 6. 并发 K8s 复检与换密竞态：旧 token 的 verify 阻塞中，换密为新 token 成功后，旧 verify 返回失败绝不能覆写新凭据健康状态。
	k8sProbeEntered = make(chan struct{})
	k8sProbeRelease = make(chan struct{})
	blockMu.Lock()
	blockOnAuth = "Bearer " + token
	blockMu.Unlock()

	var k8sVerifyResp response
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		k8sVerifyResp = c.do(http.MethodPost, "/targets/"+targetID+"/k8s-credential:verify", nil, bearer(w.adminA), h)
	}()
	<-k8sProbeEntered
	rotOK := c.do(http.MethodPut, "/targets/"+targetID+"/k8s-credential", map[string]any{
		"kind": "token", "api_server": api.URL, "ca_pem": caPEM, "token": rotatedToken,
	}, bearer(w.adminA), h)
	expect(t, rotOK, http.StatusOK, "")
	if rotOK.str("token_last4") != "Xy12" {
		t.Fatalf("expected rotated token_last4 Xy12, got %v", rotOK.body)
	}
	failOldToken.Store(true)
	close(k8sProbeRelease)
	wg.Wait()
	blockMu.Lock()
	blockOnAuth = ""
	blockMu.Unlock()
	expect(t, k8sVerifyResp, http.StatusOK, "")

	gotCred := c.do(http.MethodGet, "/targets/"+targetID+"/k8s-credential", nil, bearer(w.adminA), h)
	expect(t, gotCred, http.StatusOK, "")
	if gotCred.str("token_last4") != "Xy12" || gotCred.body["check"].(map[string]any)["ok"] != true {
		t.Fatalf("stale k8s verify overwrote rotated credential health: %v", gotCred.body)
	}

	// 非 API 目标传 k8s_credential 应被拒绝。
	expect(t, c.do(http.MethodPost, "/targets", map[string]any{
		"name": "k8s-agent-bad", "type": "kubernetes", "access_mode": "agent", "k8s_credential": cred,
	}, bearer(w.adminA), h), http.StatusBadRequest, "INVALID_ARGUMENT")

	// 审计中记录了 checkK8sCredential 且绝不泄露 token。
	if auditCount(t, "checkK8sCredential", "", "success") < 2 {
		t.Fatal("checkK8sCredential must be audited")
	}
	var leaked int
	if err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM audit_logs WHERE params_digest::text LIKE '%atomic-k8s-secret-token%' OR params_digest::text LIKE '%rotated-k8s-secret-token%'`).Scan(&leaked)
	}); err != nil {
		t.Fatal(err)
	}
	if leaked != 0 {
		t.Fatalf("audit_logs leaked k8s token (%d rows)", leaked)
	}

	// 7. 并发首次 PUT 保护（空目标上提交阶段真实竞态）：
	// 事务 A 持目标行锁并插入未提交的健康凭据；同时失败 PUT 完成事务外探测并进入写事务。
	// 若没有父目标行锁，失败 PUT 会在空表读到 ErrNoRows、等主键锁释放后用 ON CONFLICT DO UPDATE 覆盖健康凭据；
	// 加父目标行锁后，失败 PUT 必被串行阻塞直到事务 A 提交，再读到健康行并返回 400 拒绝覆盖。
	emptyTarget := c.do(http.MethodPost, "/targets", map[string]any{
		"name": "k8s-empty-race", "type": "kubernetes", "access_mode": "api",
	}, bearer(w.adminA), h)
	expect(t, emptyTarget, http.StatusCreated, "")
	emptyID := emptyTarget.str("id")

	txReady := make(chan struct{})
	commitTx := make(chan struct{})
	var closeCommitTx sync.Once
	releaseK8sTx := func() { closeCommitTx.Do(func() { close(commitTx) }) }
	defer releaseK8sTx()
	txDone := make(chan struct{})
	var txErr error
	go func() {
		defer close(txDone)
		txErr = db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries, _ pgx.Tx) error {
			if _, err := q.LockTarget(ctx, sqlc.LockTargetParams{TenantID: w.tenantA, ID: emptyID}); err != nil {
				return err
			}
			if _, err := q.UpsertTargetK8sCredential(ctx, sqlc.UpsertTargetK8sCredentialParams{
				TargetID:      emptyID,
				TenantID:      w.tenantA,
				Kind:          k8s.CredentialToken,
				ApiServer:     api.URL,
				TokenLast4:    "Xy12",
				Insecure:      false,
				CredentialEnc: []byte("sealed-healthy-placeholder"),
				CheckResult:   []byte(`{"ok":true,"reachable":true,"missing":[],"storage_classes":[],"runtime_classes":[],"warnings":[],"checked_at":"2026-12-08T00:00:00Z"}`),
				CheckedAt:     pgtype.Timestamptz{Time: time.Now().UTC(), Valid: true},
				CreatedBy:     pgtype.Text{},
				Healthy:       true,
			}); err != nil {
				return err
			}
			close(txReady)
			<-commitTx
			return nil
		})
	}()
	<-txReady

	var rBad response
	badDone := make(chan struct{})
	go func() {
		defer close(badDone)
		rBad = c.do(http.MethodPut, "/targets/"+emptyID+"/k8s-credential", map[string]any{
			"kind": "token", "api_server": api.URL, "ca_pem": caPEM, "token": "bad-token-race-0000",
		}, bearer(w.adminA), h)
	}()
	// 直接在 PostgreSQL pg_stat_activity 中观测失败 PUT 已完成探测并阻塞在父目标行锁 LockTarget 上。
	waitForBlockedSQL(t, "%-- name: LockTarget%FOR UPDATE%", 1)
	releaseK8sTx()
	<-txDone
	if txErr != nil {
		t.Fatalf("concurrent healthy commit tx failed: %v", txErr)
	}
	<-badDone
	expect(t, rBad, http.StatusBadRequest, "INVALID_ARGUMENT")
	finalEmpty := c.do(http.MethodGet, "/targets/"+emptyID+"/k8s-credential", nil, bearer(w.adminA), h)
	expect(t, finalEmpty, http.StatusOK, "")
	if finalEmpty.str("token_last4") != "Xy12" || finalEmpty.body["check"].(map[string]any)["ok"] != true {
		t.Fatalf("concurrent first PUT left unhealthy credential: %v", finalEmpty.body)
	}

	// 另一空目标上两笔健康带告警 PUT：先用外部事务持父目标行锁拦截在写事务入口，
	// 观测到两笔请求全部完成探测并同时停在 LockTarget 后再放行，确保两笔写事务在空表上真正同时竞争，首次告警通知严格只发 1 次。
	emptyTarget2 := c.do(http.MethodPost, "/targets", map[string]any{
		"name": "k8s-empty-warn-race", "type": "kubernetes", "access_mode": "api",
	}, bearer(w.adminA), h)
	expect(t, emptyTarget2, http.StatusCreated, "")
	emptyID2 := emptyTarget2.str("id")
	tunnelSecret.Store(false)
	noticesBeforeFirstPut := countWarnNotices()

	putGateHeld := make(chan struct{})
	putGateRelease := make(chan struct{})
	var closePutGate sync.Once
	unlockPutGate := func() { closePutGate.Do(func() { close(putGateRelease) }) }
	defer unlockPutGate()
	putGateDone := make(chan struct{})
	go func() {
		defer close(putGateDone)
		_ = db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries, _ pgx.Tx) error {
			if _, err := q.LockTarget(ctx, sqlc.LockTargetParams{TenantID: w.tenantA, ID: emptyID2}); err != nil {
				return err
			}
			close(putGateHeld)
			<-putGateRelease
			return nil
		})
	}()
	<-putGateHeld
	var p1, p2 response
	var putWG sync.WaitGroup
	putWG.Add(2)
	go func() {
		defer putWG.Done()
		p1 = c.do(http.MethodPut, "/targets/"+emptyID2+"/k8s-credential", map[string]any{
			"kind": "token", "api_server": api.URL, "ca_pem": caPEM, "token": rotatedToken,
		}, bearer(w.adminA), h)
	}()
	go func() {
		defer putWG.Done()
		p2 = c.do(http.MethodPut, "/targets/"+emptyID2+"/k8s-credential", map[string]any{
			"kind": "token", "api_server": api.URL, "ca_pem": caPEM, "token": rotatedToken,
		}, bearer(w.adminA), h)
	}()
	waitForBlockedSQL(t, "%-- name: LockTarget%FOR UPDATE%", 2)
	unlockPutGate()
	<-putGateDone
	putWG.Wait()
	expect(t, p1, http.StatusOK, "")
	expect(t, p2, http.StatusOK, "")
	if got := countWarnNotices() - noticesBeforeFirstPut; got != 1 {
		t.Fatalf("concurrent first healthy PUTs duplicated warning notifications: got %d, want 1", got)
	}

	// 8. 并发手动 verify：告警从无到有时先用行锁拦截在写回入口，确认两笔均已完成探测并同时阻塞在条件更新行锁后再放行，严格只发 1 次通知。
	tunnelSecret.Store(true)
	expect(t, c.do(http.MethodPost, "/targets/"+emptyID2+"/k8s-credential:verify", nil, bearer(w.adminA), h), http.StatusOK, "")
	noticesBefore := countWarnNotices()
	tunnelSecret.Store(false)

	verGateHeld := make(chan struct{})
	verGateRelease := make(chan struct{})
	var closeVerGate sync.Once
	unlockVerGate := func() { closeVerGate.Do(func() { close(verGateRelease) }) }
	defer unlockVerGate()
	verGateDone := make(chan struct{})
	go func() {
		defer close(verGateDone)
		_ = db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantA}, func(q *sqlc.Queries, _ pgx.Tx) error {
			if _, err := q.GetTargetK8sCredentialForUpdate(ctx, sqlc.GetTargetK8sCredentialForUpdateParams{
				TenantID: w.tenantA, TargetID: emptyID2,
			}); err != nil {
				return err
			}
			close(verGateHeld)
			<-verGateRelease
			return nil
		})
	}()
	<-verGateHeld
	var v1, v2 response
	var verWG sync.WaitGroup
	verWG.Add(2)
	go func() {
		defer verWG.Done()
		v1 = c.do(http.MethodPost, "/targets/"+emptyID2+"/k8s-credential:verify", nil, bearer(w.adminA), h)
	}()
	go func() {
		defer verWG.Done()
		v2 = c.do(http.MethodPost, "/targets/"+emptyID2+"/k8s-credential:verify", nil, bearer(w.adminA), h)
	}()
	waitForBlockedSQL(t, "%-- name: SetTargetK8sCredentialCheckIfMatches%FOR UPDATE%", 2)
	unlockVerGate()
	<-verGateDone
	verWG.Wait()
	expect(t, v1, http.StatusOK, "")
	expect(t, v2, http.StatusOK, "")
	if got := countWarnNotices() - noticesBefore; got != 1 {
		t.Fatalf("concurrent manual K8s verifies duplicated warning notifications: got %d, want 1", got)
	}
}
