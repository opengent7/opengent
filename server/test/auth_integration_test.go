//go:build integration

// 认证的端到端集成测试（M1a 任务 A3）：经与生产一致的 HTTP 处理链，在真实 PostgreSQL 上验证
// 首次启动创建超级管理员、登录、刷新轮换、重放检测、登出吊销、账号锁定、登录限流与登录设备管理。
package test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/app"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/store/storetest"
)

// fastArgon 降低 Argon2 开销，只用于测试。
var fastArgon = auth.Argon2Params{MemoryKiB: 1024, Time: 1, Threads: 1, SaltLen: 16, KeyLen: 32}

var (
	db *store.Store
	// bootstrapLog 是首次组装处理链时的日志输出，用于验证初始密码不进入日志。
	bootstrapLog bytes.Buffer
	// initialPasswordFile 是首次启动写入超级管理员初始密码的文件。
	initialPasswordFile string
	discard             = slog.New(slog.NewTextHandler(io.Discard, nil))
	// dbURL 是测试数据库的连接串（超级用户，绕过 RLS；红线测试据此逐表扫描整个数据库）。
	dbURL string
	// testLogLevel 是测试处理链的日志级别；红线测试临时调为 Debug。
	testLogLevel = new(slog.LevelVar)
	// testLogTee 不为 nil 时，测试处理链的日志同时写入它（红线测试收集全部日志）。
	testLogTee *syncBuffer
)

func TestMain(m *testing.M) {
	os.Exit(run(m))
}

func run(m *testing.M) int {
	ctx := context.Background()
	url, terminate, err := storetest.StartPostgres(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer terminate()
	dbURL = url
	dir, err := os.MkdirTemp("", "opengent-bootstrap-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer func() { _ = os.RemoveAll(dir) }()
	initialPasswordFile = dir + "/initial-admin-password"
	if err := store.Migrate(ctx, url, discard); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if db, err = store.Open(ctx, url, 10, "opengent_app"); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer db.Close()
	// 首次组装：没有超级管理员，应生成初始密码并写入文件（不进入日志）。
	if _, err := app.NewServerHandler(ctx, testConfig(), db, fastArgon, slog.New(slog.NewJSONHandler(&bootstrapLog, nil))); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return m.Run()
}

func testConfig() *config.Server {
	return &config.Server{
		Auth: config.Auth{
			AccessTokenTTL: 15 * time.Minute, RefreshTokenTTL: 720 * time.Hour,
			RefreshReuseGrace: 0, LockoutThreshold: 5, LockoutDuration: 15 * time.Minute,
			LoginRateLimit: 1000, LoginRateWindow: time.Minute, ServiceAccountRateLimit: 1000,
			// 固定签名密钥，使多个处理链实例签发的令牌互认。
			SigningKey:         "AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8=",
			NativeRedirectURIs: []string{"opengent://auth/callback"},
		},
		Signup: config.Signup{Mode: config.SignupDisabled, RateLimit: 1000},
		// 没有容量时等待的时间（D-115）：缩短后期望 NO_CAPACITY 的用例不必等默认的 10 分钟。
		Lifecycle: config.Lifecycle{ScheduleTimeout: 3 * time.Second},
		Bootstrap: config.Bootstrap{
			AdminEmail: "admin@opengent.test", AdminName: "Admin", InitialPasswordFile: initialPasswordFile,
		},
	}
}

// client 是绑定到一个处理链的测试客户端。
type client struct {
	t *testing.T
	h http.Handler
}

func newClient(t *testing.T, mutate func(*config.Server)) *client {
	t.Helper()
	cfg := testConfig()
	if mutate != nil {
		mutate(cfg)
	}
	var logs syncBuffer
	h, err := app.NewServerHandler(context.Background(), cfg, db, fastArgon, newTestLogger(&logs))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { checkAuditLogs(t, &logs) })
	return &client{t: t, h: h}
}

func newTestLogger(buf *syncBuffer) *slog.Logger {
	var w io.Writer = buf
	if testLogTee != nil {
		w = io.MultiWriter(buf, testLogTee)
	}
	return slog.New(slog.NewJSONHandler(w, &slog.HandlerOptions{Level: testLogLevel}))
}

// checkAuditLogs 断言日志中没有审计遗漏：每个成功的写操作都必须写审计（AGENTS.md §3.6），
// 审计中间件发现遗漏时记错误日志。
func checkAuditLogs(t *testing.T, logs *syncBuffer) {
	t.Helper()
	if out := logs.String(); strings.Contains(out, "without an audit record") || strings.Contains(out, "record failure audit") {
		t.Errorf("audit problems logged:\n%s", out)
	}
}

// syncBuffer 是并发安全的日志缓冲。
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type response struct {
	status int
	header http.Header
	body   map[string]any
}

func (r response) code() string {
	e, _ := r.body["error"].(map[string]any)
	s, _ := e["code"].(string)
	return s
}

func (r response) str(key string) string {
	s, _ := r.body[key].(string)
	return s
}

// refreshCookie 返回响应中 __Host-og_refresh 的值；没有该 Cookie 时返回空串。
func (r response) refreshCookie() string {
	for _, c := range (&http.Response{Header: r.header}).Cookies() {
		if c.Name == "__Host-og_refresh" {
			return c.Value
		}
	}
	return ""
}

type opt func(*http.Request)

func bearer(token string) opt {
	return func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+token) }
}

func cookie(value string) opt {
	return func(r *http.Request) {
		r.AddCookie(&http.Cookie{
			Name: "__Host-og_refresh", Value: value, Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode,
		})
	}
}

func tenantHeader(ref string) opt {
	return func(r *http.Request) { r.Header.Set("X-OpenGent-Tenant", ref) }
}

func fromIP(ip string) opt {
	return func(r *http.Request) { r.RemoteAddr = ip + ":40000" }
}

func (c *client) do(method, path string, body any, opts ...opt) response {
	c.t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req := httptest.NewRequest(method, "/api/v1"+path, rd)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("User-Agent", "integration-test")
	for _, o := range opts {
		o(req)
	}
	rec := httptest.NewRecorder()
	c.h.ServeHTTP(rec, req)
	out := response{status: rec.Code, header: rec.Header()}
	if rec.Body.Len() > 0 {
		if err := json.Unmarshal(rec.Body.Bytes(), &out.body); err != nil {
			c.t.Fatalf("%s %s: decode body %q: %v", method, path, rec.Body.String(), err)
		}
	}
	return out
}

func (c *client) login(email, password string, opts ...opt) response {
	c.t.Helper()
	return c.do(http.MethodPost, "/auth/login", map[string]any{"email": email, "password": password}, opts...)
}

func (c *client) loginBody(email, password string) response {
	c.t.Helper()
	return c.do(http.MethodPost, "/auth/login",
		map[string]any{"email": email, "password": password, "refresh_token_delivery": "body"})
}

func expect(t *testing.T, r response, status int, code string) {
	t.Helper()
	if r.status != status || r.code() != code {
		t.Fatalf("got %d %q (%v), want %d %q", r.status, r.code(), r.body, status, code)
	}
}

// createUser 直接写库创建一个本地账号。
func createUser(t *testing.T, email, password string) string {
	t.Helper()
	h, err := auth.NewHasher(fastArgon)
	if err != nil {
		t.Fatal(err)
	}
	hash, err := h.Hash(password)
	if err != nil {
		t.Fatal(err)
	}
	id := ids.New(ids.User)
	if err := db.WithTx(context.Background(), func(q *sqlc.Queries) error {
		_, err := q.CreateUser(context.Background(), sqlc.CreateUserParams{
			ID: id, Email: email, Name: email, PasswordHash: pgtype.Text{String: hash, Valid: true},
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return id
}

func auditCount(t *testing.T, action, resourceID, result string) int {
	t.Helper()
	// audit_logs 受 RLS 约束，平台作用域必须与查询处于同一事务。
	ctx := context.Background()
	tx, err := db.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SELECT set_config('app.platform_scope', 'on', true)`); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := tx.QueryRowContext(ctx,
		`SELECT count(*) FROM audit_logs WHERE action = $1 AND resource_id = $2 AND result = $3`,
		action, resourceID, result).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func auditCountByActor(t *testing.T, action, actorID, result string) int {
	t.Helper()
	ctx := context.Background()
	tx, err := db.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SELECT set_config('app.platform_scope', 'on', true)`); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := tx.QueryRowContext(ctx,
		`SELECT count(*) FROM audit_logs WHERE action = $1 AND actor_id = $2 AND result = $3`,
		action, actorID, result).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

type auditRecord struct {
	actorID      string
	resourceType string
	params       string
}

func latestAudit(t *testing.T, action, resourceID, result string) auditRecord {
	t.Helper()
	ctx := context.Background()
	tx, err := db.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SELECT set_config('app.platform_scope', 'on', true)`); err != nil {
		t.Fatal(err)
	}
	var got auditRecord
	if err := tx.QueryRowContext(ctx, `
		SELECT actor_id, resource_type, params_digest::text
		FROM audit_logs
		WHERE action = $1 AND resource_id = $2 AND result = $3
		ORDER BY created_at DESC, id DESC LIMIT 1`, action, resourceID, result,
	).Scan(&got.actorID, &got.resourceType, &got.params); err != nil {
		t.Fatal(err)
	}
	return got
}

func initialPassword(t *testing.T) string {
	t.Helper()
	info, err := os.Stat(initialPasswordFile)
	if err != nil {
		t.Fatalf("initial password file: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("initial password file mode = %o, want 600", perm)
	}
	raw, err := os.ReadFile(initialPasswordFile) //nolint:gosec // path is created and owned by this test process
	if err != nil {
		t.Fatal(err)
	}
	p := strings.TrimSpace(string(raw))
	if p == "" || strings.Contains(bootstrapLog.String(), p) {
		t.Fatalf("initial password must be delivered only via file; log: %s", bootstrapLog.String())
	}
	return p
}

func TestBootstrapSuperAdminAndForcedPasswordChange(t *testing.T) {
	countSuperAdmins := func() int64 {
		t.Helper()
		var n int64
		if err := db.WithTx(context.Background(), func(q *sqlc.Queries) error {
			var err error
			n, err = q.CountSuperAdmins(context.Background())
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}
	// 其他测试的夹具也会创建超级管理员，因此比较再次组装前后的数量，而不是假定只有一个。
	before := countSuperAdmins()
	c := newClient(t, nil) // 再次组装不应创建第二个超级管理员。
	if n := countSuperAdmins(); before < 1 || n != before {
		t.Fatalf("re-assembling created a super admin: before %d, after %d", before, n)
	}

	initial := initialPassword(t)
	r := c.login("ADMIN@opengent.test", initial) // 邮箱大小写不敏感
	expect(t, r, http.StatusOK, "")
	if r.body["must_change_password"] != true || r.refreshCookie() == "" || r.body["refresh_token"] != nil {
		t.Fatalf("login response: %v, cookie %q", r.body, r.refreshCookie())
	}
	access := r.str("access_token")

	me := c.do(http.MethodGet, "/me", nil, bearer(access))
	expect(t, me, http.StatusOK, "")
	if u := me.body["user"].(map[string]any); u["is_super_admin"] != true || u["must_change_password"] != true {
		t.Fatalf("me: %v", me.body)
	}
	expect(t, c.do(http.MethodGet, "/me/sessions", nil, bearer(access)), http.StatusForbidden, "PASSWORD_CHANGE_REQUIRED")

	change := func(current, next string) response {
		return c.do(http.MethodPut, "/me/password", map[string]any{"current_password": current, "new_password": next}, bearer(access))
	}
	expect(t, change("wrong-password-1", "new-admin-password"), http.StatusBadRequest, "INVALID_CURRENT_PASSWORD")
	expect(t, change(initial, "short"), http.StatusBadRequest, "WEAK_PASSWORD")
	expect(t, change(initial, initial), http.StatusBadRequest, "WEAK_PASSWORD")
	if r := change(initial, "new-admin-password"); r.status != http.StatusNoContent {
		t.Fatalf("change password: %d %v", r.status, r.body)
	}
	expect(t, c.do(http.MethodGet, "/me/sessions", nil, bearer(access)), http.StatusOK, "")
	expect(t, c.login("admin@opengent.test", initial), http.StatusUnauthorized, "INVALID_CREDENTIALS")
	expect(t, c.login("admin@opengent.test", "new-admin-password"), http.StatusOK, "")
}

func TestRefreshRotationAndReuseDetection(t *testing.T) {
	c := newClient(t, nil)
	uid := createUser(t, "rotate@example.com", "rotate-password-1")
	login := c.login("rotate@example.com", "rotate-password-1")
	expect(t, login, http.StatusOK, "")
	first := login.refreshCookie()

	r := c.do(http.MethodPost, "/auth/refresh", nil, cookie(first))
	expect(t, r, http.StatusOK, "")
	second := r.refreshCookie()
	if second == "" || second == first || r.body["refresh_token"] != nil {
		t.Fatalf("refresh must rotate the cookie: first %q second %q body %v", first, second, r.body)
	}
	access := r.str("access_token")
	expect(t, c.do(http.MethodGet, "/me", nil, bearer(access)), http.StatusOK, "")
	familyID := sessionIDOf(t, access, uid)
	if n := auditCount(t, "refreshToken", familyID, "success"); n != 1 {
		t.Fatalf("successful refresh audits = %d, want 1", n)
	}
	a := latestAudit(t, "refreshToken", familyID, "success")
	if a.actorID != uid || a.resourceType != "session" || strings.Contains(a.params, first) ||
		strings.Contains(a.params, second) || strings.Contains(a.params, auth.HashRefreshToken(first)) {
		t.Fatalf("refresh audit leaked token or has wrong attribution: %+v", a)
	}

	// 宽限期为 0：旧令牌再次出现即视为泄露，整次登录被吊销，新令牌与 Access Token 一并失效。
	expect(t, c.do(http.MethodPost, "/auth/refresh", nil, cookie(first)), http.StatusUnauthorized, "UNAUTHENTICATED")
	expect(t, c.do(http.MethodPost, "/auth/refresh", nil, cookie(second)), http.StatusUnauthorized, "UNAUTHENTICATED")
	expect(t, c.do(http.MethodGet, "/me", nil, bearer(access)), http.StatusUnauthorized, "UNAUTHENTICATED")
	if n := auditCount(t, "refreshTokenReuse", familyID, "failure"); n != 1 {
		t.Fatalf("expected one reuse audit record, got %d", n)
	}
	// 第二次请求看到已整体吊销的会话，只记普通拒绝，不能重复制造 reuse 事件。
	if n := auditCount(t, "refreshToken", familyID, "failure"); n != 1 {
		t.Fatalf("rejected refresh audits = %d, want 1", n)
	}
}

func TestRejectedRefreshesAreAuditedWithoutTokens(t *testing.T) {
	c := newClient(t, nil)
	beforeAnonymous := auditCount(t, "refreshToken", "", "failure")
	expect(t, c.do(http.MethodPost, "/auth/refresh", nil), http.StatusUnauthorized, "UNAUTHENTICATED")
	expect(t, c.do(http.MethodPost, "/auth/refresh", map[string]any{"refresh_token": ""}),
		http.StatusUnauthorized, "UNAUTHENTICATED")
	if n := auditCount(t, "refreshToken", "", "failure"); n != beforeAnonymous {
		t.Fatalf("missing/empty-token refresh audits = %d, want %d", n, beforeAnonymous)
	}
	expect(t, c.do(http.MethodPost, "/auth/refresh", map[string]any{"refresh_token": "malformed"}),
		http.StatusUnauthorized, "UNAUTHENTICATED")
	unknown, _, err := auth.NewRefreshToken()
	if err != nil {
		t.Fatal(err)
	}
	expect(t, c.do(http.MethodPost, "/auth/refresh", map[string]any{"refresh_token": unknown}),
		http.StatusUnauthorized, "UNAUTHENTICATED")
	if n := auditCount(t, "refreshToken", "", "failure"); n != beforeAnonymous+2 {
		t.Fatalf("anonymous rejected refresh audits = %d, want %d", n, beforeAnonymous+2)
	}
	a := latestAudit(t, "refreshToken", "", "failure")
	if a.actorID != "anonymous" || a.resourceType != "session" || strings.Contains(a.params, unknown) ||
		strings.Contains(a.params, auth.HashRefreshToken(unknown)) {
		t.Fatalf("anonymous refresh audit leaked token or has wrong attribution: %+v", a)
	}

	uid := createUser(t, "expired-refresh@example.com", "expired-refresh-password")
	login := c.login("expired-refresh@example.com", "expired-refresh-password")
	expect(t, login, http.StatusOK, "")
	familyID := sessionIDOf(t, login.str("access_token"), uid)
	if _, err := db.DB().ExecContext(context.Background(),
		`UPDATE auth_sessions SET expires_at = now() - interval '1 minute' WHERE family_id = $1`, familyID); err != nil {
		t.Fatal(err)
	}
	expect(t, c.do(http.MethodPost, "/auth/refresh", nil, cookie(login.refreshCookie())),
		http.StatusUnauthorized, "UNAUTHENTICATED")
	a = latestAudit(t, "refreshToken", familyID, "failure")
	if a.actorID != uid || a.resourceType != "session" || !strings.Contains(a.params, "expired") {
		t.Fatalf("expired refresh audit = %+v", a)
	}
}

// sessionIDOf 从 Access Token 中取出会话 ID（不校验签名，只用于断言）。
func sessionIDOf(t *testing.T, access, wantUser string) string {
	t.Helper()
	parts := strings.Split(access, ".")
	var claims struct {
		Sub string `json:"sub"`
		Sid string `json:"sid"`
	}
	b, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil || json.Unmarshal(b, &claims) != nil || claims.Sub != wantUser {
		t.Fatalf("decode claims: %v %+v", err, claims)
	}
	return claims.Sid
}

func TestRefreshReuseWithinGraceKeepsSession(t *testing.T) {
	c := newClient(t, func(cfg *config.Server) { cfg.Auth.RefreshReuseGrace = time.Hour })
	createUser(t, "grace@example.com", "grace-password-1")
	login := c.loginBody("grace@example.com", "grace-password-1")
	expect(t, login, http.StatusOK, "")
	if login.refreshCookie() != "" {
		t.Fatal("body delivery must not set a cookie")
	}
	first := login.str("refresh_token")

	r := c.do(http.MethodPost, "/auth/refresh", map[string]any{"refresh_token": first})
	expect(t, r, http.StatusOK, "")
	second := r.str("refresh_token")
	if second == "" || second == first {
		t.Fatalf("body refresh must return a rotated token: %v", r.body)
	}
	// 宽限期内的并发重放：拒绝旧令牌，但不吊销整次登录。
	expect(t, c.do(http.MethodPost, "/auth/refresh", map[string]any{"refresh_token": first}), http.StatusUnauthorized, "UNAUTHENTICATED")
	expect(t, c.do(http.MethodPost, "/auth/refresh", map[string]any{"refresh_token": second}), http.StatusOK, "")
}

func TestLogoutRevokesSession(t *testing.T) {
	c := newClient(t, nil)
	createUser(t, "logout@example.com", "logout-password-1")
	login := c.login("logout@example.com", "logout-password-1")
	refresh, access := login.refreshCookie(), login.str("access_token")

	out := c.do(http.MethodPost, "/auth/logout", nil, cookie(refresh))
	if out.status != http.StatusNoContent || !strings.Contains(out.header.Get("Set-Cookie"), "Max-Age=0") {
		t.Fatalf("logout: %d, Set-Cookie %q", out.status, out.header.Get("Set-Cookie"))
	}
	expect(t, c.do(http.MethodGet, "/me", nil, bearer(access)), http.StatusUnauthorized, "UNAUTHENTICATED")
	expect(t, c.do(http.MethodPost, "/auth/refresh", nil, cookie(refresh)), http.StatusUnauthorized, "UNAUTHENTICATED")
	// 幂等：重复登出、无令牌登出都返回 204。
	if r := c.do(http.MethodPost, "/auth/logout", nil, cookie(refresh)); r.status != http.StatusNoContent {
		t.Fatalf("repeated logout: %d", r.status)
	}
	if r := c.do(http.MethodPost, "/auth/logout", nil); r.status != http.StatusNoContent {
		t.Fatalf("logout without token: %d", r.status)
	}
}

func TestAccountLockout(t *testing.T) {
	c := newClient(t, nil)
	uid := createUser(t, "lock@example.com", "lock-password-12")
	for i := 1; i <= 4; i++ {
		expect(t, c.login("lock@example.com", "wrong-password"), http.StatusUnauthorized, "INVALID_CREDENTIALS")
	}
	r := c.login("lock@example.com", "wrong-password")
	expect(t, r, http.StatusForbidden, "ACCOUNT_LOCKED")
	if r.header.Get("Retry-After") == "" {
		t.Fatal("locked response must carry Retry-After")
	}
	// 锁定期间即使密码正确也拒绝。
	expect(t, c.login("lock@example.com", "lock-password-12"), http.StatusForbidden, "ACCOUNT_LOCKED")
	if n := auditCount(t, "login", uid, "failure"); n != 6 {
		t.Fatalf("expected 6 failed login audit records, got %d", n)
	}

	expect(t, c.login("nobody@example.com", "whatever-password"), http.StatusUnauthorized, "INVALID_CREDENTIALS")
}

func TestDisabledAccount(t *testing.T) {
	c := newClient(t, nil)
	uid := createUser(t, "disabled@example.com", "disabled-password")
	login := c.login("disabled@example.com", "disabled-password")
	expect(t, login, http.StatusOK, "")
	familyID := sessionIDOf(t, login.str("access_token"), uid)
	if _, err := db.DB().ExecContext(context.Background(), `UPDATE users SET status = 'disabled' WHERE id = $1`, uid); err != nil {
		t.Fatal(err)
	}
	expect(t, c.do(http.MethodGet, "/me", nil, bearer(login.str("access_token"))), http.StatusForbidden, "ACCOUNT_DISABLED")
	expect(t, c.do(http.MethodPost, "/auth/refresh", nil, cookie(login.refreshCookie())), http.StatusForbidden, "ACCOUNT_DISABLED")
	if a := latestAudit(t, "refreshToken", familyID, "failure"); a.actorID != uid || a.resourceType != "session" ||
		!strings.Contains(a.params, "account_disabled") {
		t.Fatalf("disabled refresh audit = %+v", a)
	}
	expect(t, c.login("disabled@example.com", "disabled-password"), http.StatusForbidden, "ACCOUNT_DISABLED")
	// 密码错误时不暴露账号已停用。
	expect(t, c.login("disabled@example.com", "wrong-password"), http.StatusUnauthorized, "INVALID_CREDENTIALS")
}

func TestLoginRateLimitPerIP(t *testing.T) {
	c := newClient(t, func(cfg *config.Server) { cfg.Auth.LoginRateLimit = 3 })
	for range 3 {
		expect(t, c.login("nobody@example.com", "x", fromIP("198.51.100.1")), http.StatusUnauthorized, "INVALID_CREDENTIALS")
	}
	r := c.login("nobody@example.com", "x", fromIP("198.51.100.1"))
	expect(t, r, http.StatusTooManyRequests, "RATE_LIMITED")
	if r.header.Get("Retry-After") == "" {
		t.Fatal("rate limited response must carry Retry-After")
	}
	expect(t, c.login("nobody@example.com", "x", fromIP("198.51.100.2")), http.StatusUnauthorized, "INVALID_CREDENTIALS")
}

// 修改密码的旧密码校验也是一次 Argon2 计算：锁定期间不校验直接拒绝，并按用户限流。
func TestChangePasswordLockoutAndRateLimit(t *testing.T) {
	c := newClient(t, nil)
	uid := createUser(t, "change-lock@example.com", "change-password-12")
	login := c.login("change-lock@example.com", "change-password-12")
	expect(t, login, http.StatusOK, "")
	access := login.str("access_token")
	change := func(current string) response {
		return c.do(http.MethodPut, "/me/password", map[string]any{"current_password": current, "new_password": "another-password-12"}, bearer(access))
	}
	for range 5 {
		expect(t, change("wrong-password"), http.StatusBadRequest, "INVALID_CURRENT_PASSWORD")
	}
	// 第 5 次错误触发锁定：之后即使旧密码正确也拒绝，且不再计入失败。
	r := change("change-password-12")
	expect(t, r, http.StatusForbidden, "ACCOUNT_LOCKED")
	if r.header.Get("Retry-After") == "" {
		t.Fatal("locked response must carry Retry-After")
	}
	if n := auditCount(t, "changeMyPassword", uid, "failure"); n != 5 {
		t.Fatalf("changeMyPassword failure audits = %d, want 5", n)
	}
	if n := auditCountByActor(t, "changeMyPassword", uid, "failure"); n != 5 {
		t.Fatalf("changeMyPassword actor failure audits = %d, want 5 (locked short-circuit must not write empty-resource rows)", n)
	}

	limited := newClient(t, func(cfg *config.Server) {
		cfg.Auth.LoginRateLimit = 3
		cfg.Secrets.MasterKey = testMasterKey
	})
	rateUID := createUser(t, "change-rate@example.com", "change-password-12")
	login = limited.login("change-rate@example.com", "change-password-12", fromIP("198.51.100.30"))
	expect(t, login, http.StatusOK, "")
	access = login.str("access_token")
	expect(t, limited.do(http.MethodPut, "/me/password", map[string]any{"current_password": "change-password-12", "new_password": "short"},
		bearer(access), fromIP("198.51.100.30")), http.StatusBadRequest, "WEAK_PASSWORD")
	if n := auditCount(t, "changeMyPassword", rateUID, "failure"); n != 1 {
		t.Fatalf("weak password audit must populate resource_id=%s, got count %d", rateUID, n)
	}
	for range 3 {
		expect(t, limited.do(http.MethodPut, "/me/password", map[string]any{"current_password": "wrong-password", "new_password": "another-password-12"},
			bearer(access), fromIP("198.51.100.30")), http.StatusBadRequest, "INVALID_CURRENT_PASSWORD")
	}
	// 按用户计数：换一个来源 IP 仍被限流，且限流与幂等重放都不继续刷写审计表。
	r = limited.do(http.MethodPut, "/me/password", map[string]any{"current_password": "wrong-password", "new_password": "another-password-12"},
		bearer(access), fromIP("198.51.100.31"), idempotencyKey("rate-limit-idem"))
	expect(t, r, http.StatusTooManyRequests, "RATE_LIMITED")
	r = limited.do(http.MethodPut, "/me/password", map[string]any{"current_password": "wrong-password", "new_password": "another-password-12"},
		bearer(access), fromIP("198.51.100.31"), idempotencyKey("rate-limit-idem"))
	expect(t, r, http.StatusTooManyRequests, "RATE_LIMITED")
	if n := auditCountByActor(t, "changeMyPassword", rateUID, "failure"); n != 4 {
		t.Fatalf("changeMyPassword actor failure audits after rate limit + replay = %d, want 4", n)
	}

	nativeBefore := auditCount(t, "exchangeNativeAuthorization", "", "failure")
	expect(t, limited.do(http.MethodPost, "/auth/native/token", map[string]any{
		"code": "unknown-code", "code_verifier": strings.Repeat("v", 43), "redirect_uri": "http://127.0.0.1:9999/callback",
	}, fromIP("198.51.100.32")), http.StatusUnauthorized, "UNAUTHENTICATED")
	if n := auditCount(t, "exchangeNativeAuthorization", "", "failure"); n != nativeBefore {
		t.Fatalf("unattributed native token failure must not write audit rows: got %d, want %d", n, nativeBefore)
	}
}

func TestAnonymousRefreshFailuresAreRateLimitedPerIP(t *testing.T) {
	c := newClient(t, func(cfg *config.Server) { cfg.Auth.LoginRateLimit = 3 })
	unknown, _, err := auth.NewRefreshToken()
	if err != nil {
		t.Fatal(err)
	}
	before := auditCount(t, "refreshToken", "", "failure")
	for _, token := range []string{"malformed", unknown, "malformed"} {
		expect(t, c.do(http.MethodPost, "/auth/refresh", map[string]any{"refresh_token": token}, fromIP("198.51.100.7")),
			http.StatusUnauthorized, "UNAUTHENTICATED")
	}
	for _, token := range []string{"malformed", unknown} {
		r := c.do(http.MethodPost, "/auth/refresh", map[string]any{"refresh_token": token}, fromIP("198.51.100.7"))
		expect(t, r, http.StatusTooManyRequests, "RATE_LIMITED")
		if r.header.Get("Retry-After") == "" {
			t.Fatal("rate limited refresh must carry Retry-After")
		}
	}
	if n := auditCount(t, "refreshToken", "", "failure"); n != before+3 {
		t.Fatalf("anonymous refresh audits = %d, want %d", n, before+3)
	}
	// 有效令牌不受同一 IP 的失败额度影响。
	createUser(t, "refresh-limit@example.com", "refresh-limit-password")
	login := c.login("refresh-limit@example.com", "refresh-limit-password", fromIP("198.51.100.8"))
	expect(t, login, http.StatusOK, "")
	expect(t, c.do(http.MethodPost, "/auth/refresh", nil, cookie(login.refreshCookie()), fromIP("198.51.100.7")),
		http.StatusOK, "")
	expect(t, c.do(http.MethodPost, "/auth/refresh", map[string]any{"refresh_token": "malformed"}, fromIP("198.51.100.9")),
		http.StatusUnauthorized, "UNAUTHENTICATED")
}

func TestSessionManagement(t *testing.T) {
	c := newClient(t, nil)
	createUser(t, "sessions@example.com", "sessions-password")
	a := c.login("sessions@example.com", "sessions-password")
	b := c.do(http.MethodPost, "/auth/login",
		map[string]any{"email": "sessions@example.com", "password": "sessions-password", "device": "laptop"})
	accessA, accessB := a.str("access_token"), b.str("access_token")

	list := c.do(http.MethodGet, "/me/sessions", nil, bearer(accessA))
	expect(t, list, http.StatusOK, "")
	items := list.body["items"].([]any)
	if len(items) != 2 {
		t.Fatalf("expected 2 sessions, got %v", items)
	}
	var other string
	for _, it := range items {
		s := it.(map[string]any)
		if s["current"] == true {
			if s["ip"] == "" || s["user_agent"] != "integration-test" {
				t.Fatalf("session metadata: %v", s)
			}
			continue
		}
		other = s["id"].(string)
		if s["device"] != "laptop" {
			t.Fatalf("other session: %v", s)
		}
	}

	expect(t, c.do(http.MethodDelete, "/me/sessions/"+ids.New(ids.Session), nil, bearer(accessA)), http.StatusNotFound, "NOT_FOUND")
	if r := c.do(http.MethodDelete, "/me/sessions/"+other, nil, bearer(accessA)); r.status != http.StatusNoContent {
		t.Fatalf("revoke session: %d %v", r.status, r.body)
	}
	expect(t, c.do(http.MethodGet, "/me", nil, bearer(accessB)), http.StatusUnauthorized, "UNAUTHENTICATED")
	expect(t, c.do(http.MethodGet, "/me", nil, bearer(accessA)), http.StatusOK, "")

	// 他人的会话：返回 404，不能注销。
	createUser(t, "intruder@example.com", "intruder-password")
	intruder := c.login("intruder@example.com", "intruder-password").str("access_token")
	sid := sessionIDOf(t, accessA, mustUserID(t, c, accessA))
	expect(t, c.do(http.MethodDelete, "/me/sessions/"+sid, nil, bearer(intruder)), http.StatusNotFound, "NOT_FOUND")
	expect(t, c.do(http.MethodGet, "/me", nil, bearer(accessA)), http.StatusOK, "")
}

func TestChangePasswordRevokesOtherSessions(t *testing.T) {
	c := newClient(t, nil)
	createUser(t, "chpw@example.com", "chpw-password-12")
	a := c.login("chpw@example.com", "chpw-password-12")
	b := c.login("chpw@example.com", "chpw-password-12")
	r := c.do(http.MethodPut, "/me/password",
		map[string]any{"current_password": "chpw-password-12", "new_password": "chpw-password-34"}, bearer(a.str("access_token")))
	if r.status != http.StatusNoContent {
		t.Fatalf("change password: %d %v", r.status, r.body)
	}
	expect(t, c.do(http.MethodGet, "/me", nil, bearer(a.str("access_token"))), http.StatusOK, "")
	expect(t, c.do(http.MethodGet, "/me", nil, bearer(b.str("access_token"))), http.StatusUnauthorized, "UNAUTHENTICATED")
	expect(t, c.do(http.MethodPost, "/auth/refresh", nil, cookie(b.refreshCookie())), http.StatusUnauthorized, "UNAUTHENTICATED")
}

func TestMeListsActiveTenantMemberships(t *testing.T) {
	c := newClient(t, nil)
	uid := createUser(t, "member@example.com", "member-password")
	ctx := context.Background()
	tid := ids.New(ids.Tenant)
	if err := db.WithPlatformScope(ctx, func(q *sqlc.Queries) error {
		if _, err := q.CreateTenant(ctx, sqlc.CreateTenantParams{
			ID: tid, Name: "Acme", Slug: "acme", PlanID: "pln_default", DefaultLocale: "zh-CN", DefaultTimezone: "Asia/Shanghai",
		}); err != nil {
			return err
		}
		_, err := q.CreateMembership(ctx, sqlc.CreateMembershipParams{TenantID: tid, UserID: uid, Role: "member"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	access := c.login("member@example.com", "member-password").str("access_token")
	me := c.do(http.MethodGet, "/me", nil, bearer(access))
	expect(t, me, http.StatusOK, "")
	tenants := me.body["tenants"].([]any)
	if len(tenants) != 1 || tenants[0].(map[string]any)["slug"] != "acme" || tenants[0].(map[string]any)["role"] != "member" {
		t.Fatalf("tenants: %v", tenants)
	}
	if u := me.body["user"].(map[string]any); u["is_super_admin"] != false || u["id"] != uid {
		t.Fatalf("user: %v", u)
	}
}

func mustUserID(t *testing.T, c *client, access string) string {
	t.Helper()
	me := c.do(http.MethodGet, "/me", nil, bearer(access))
	return me.body["user"].(map[string]any)["id"].(string)
}
