//go:build integration

package mgupgrade

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// harness 管理一套平台进程（控制面 + Gateway，各一个），二进制来自 binDir/{old,mid,new}，共用同一个数据库、CA 与端口，
// 以便切换版本时实例证书、配置与地址保持不变（与原地升级的部署一致）。
type harness struct {
	t      *testing.T
	binDir string
	work   string
	dbURL  string
	ports  struct{ serverHTTP, enroll, gatewayHTTP, hub, control, credential string }
	server *proc
	gw     *proc
}

type proc struct {
	name    string
	cmd     *exec.Cmd
	logPath string
	done    chan struct{}
}

func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	return l.Addr().String()
}

func newHarness(t *testing.T, binDir, dbURL string) *harness {
	work := t.TempDir()
	// OPENGENT_TEST_MG_UPGRADE_WORK 指定时日志、CA 与实例证书留在该目录，便于事后核对。
	if keep := os.Getenv("OPENGENT_TEST_MG_UPGRADE_WORK"); keep != "" {
		work = filepath.Join(keep, time.Now().UTC().Format("20060102T150405"))
		if err := os.MkdirAll(work, 0o700); err != nil { //nolint:gosec // 调用方指定的测试目录
			t.Fatal(err)
		}
	}
	h := &harness{t: t, binDir: binDir, work: work, dbURL: dbURL}
	h.ports.serverHTTP, h.ports.enroll = freeAddr(t), freeAddr(t)
	h.ports.gatewayHTTP, h.ports.hub, h.ports.control, h.ports.credential = freeAddr(t), freeAddr(t), freeAddr(t), freeAddr(t)
	t.Cleanup(h.stopAll)
	return h
}

const (
	masterKey  = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
	superEmail = "super@mgup.test"
	superPass  = "Super-Pass-123456"
)

var signingKey = base64.StdEncoding.EncodeToString([]byte("signing-key-mgup-0123456789abcde"))

func (h *harness) baseEnv() []string {
	env := []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + h.work, "TMPDIR=" + h.work,
		"OPENGENT_MODE=development", "OPENGENT_LOG__FORMAT=json",
		"OPENGENT_DATABASE__URL=" + h.dbURL,
		"OPENGENT_AUTH__SIGNING_KEY=" + signingKey, "OPENGENT_SECRETS__MASTER_KEY=" + masterKey,
		"OPENGENT_TUNNEL__CA_CERT_FILE=" + filepath.Join(h.work, "ca.pem"),
		"OPENGENT_TUNNEL__CA_KEY_FILE=" + filepath.Join(h.work, "ca-key.pem"),
		"OPENGENT_TUNNEL__SERVER_NAME=localhost",
		"OPENGENT_BOOTSTRAP__ADMIN_EMAIL=" + superEmail, "OPENGENT_BOOTSTRAP__ADMIN_PASSWORD=" + superPass,
	}
	return env
}

// startServer 启动 version 的控制面（启动时执行内嵌迁移）。modelGateway 为 nil 时不设置该变量（旧版本不认识它）。
func (h *harness) startServer(version string, modelGateway *bool) {
	h.t.Helper()
	env := append(h.baseEnv(),
		"OPENGENT_HTTP__ADDR="+h.ports.serverHTTP, "OPENGENT_HTTP__PUBLIC_URL=http://"+h.ports.gatewayHTTP,
		"OPENGENT_TUNNEL__CA_GENERATE=true",
		"OPENGENT_TUNNEL__ENROLL_LISTEN_ADDR="+h.ports.enroll, "OPENGENT_TUNNEL__ENROLL_PUBLIC_ADDR="+h.ports.enroll,
		"OPENGENT_TUNNEL__CREDENTIAL_PUBLIC_ADDR="+h.ports.credential,
	)
	if modelGateway != nil {
		env = append(env, fmt.Sprintf("OPENGENT_MODEL_GATEWAY__ENABLED=%t", *modelGateway),
			"OPENGENT_TUNNEL__CREDENTIAL_ADDR="+h.ports.credential)
	}
	h.server = h.start(version+"-server", filepath.Join(h.binDir, version, "server"), env, "http://"+h.ports.serverHTTP+"/api/v1/healthz")
}

// startGateway 启动 version 的 Gateway（凭据代换监听 = 实例的模型端点）。
func (h *harness) startGateway(version string, modelGateway *bool) {
	h.t.Helper()
	env := append(h.baseEnv(),
		"OPENGENT_HTTP__ADDR="+h.ports.gatewayHTTP, "OPENGENT_HTTP__CONTROL_PLANE_URL=http://"+h.ports.serverHTTP,
		"OPENGENT_TUNNEL__HUB_LISTEN_ADDR="+h.ports.hub, "OPENGENT_TUNNEL__CONTROL_LISTEN_ADDR="+h.ports.control,
		"OPENGENT_TUNNEL__CREDENTIAL_LISTEN_ADDR="+h.ports.credential,
	)
	if modelGateway != nil {
		env = append(env, fmt.Sprintf("OPENGENT_MODEL_GATEWAY__ENABLED=%t", *modelGateway))
	}
	h.gw = h.start(version+"-gateway", filepath.Join(h.binDir, version, "gateway"), env, "http://"+h.ports.gatewayHTTP+"/api/v1/healthz")
}

var logSeq int

func (h *harness) start(name, bin string, env []string, health string) *proc {
	h.t.Helper()
	logSeq++
	p := &proc{name: name, logPath: filepath.Join(h.work, fmt.Sprintf("%02d-%s.log", logSeq, name)), done: make(chan struct{})}
	f, err := os.Create(p.logPath)
	if err != nil {
		h.t.Fatal(err)
	}
	p.cmd = exec.Command(bin) //nolint:gosec // 测试启动脚本构建的二进制
	p.cmd.Env, p.cmd.Stdout, p.cmd.Stderr, p.cmd.Dir = env, f, f, h.work
	if err := p.cmd.Start(); err != nil {
		h.t.Fatalf("start %s: %v", name, err)
	}
	go func() { _ = p.cmd.Wait(); _ = f.Close(); close(p.done) }()
	deadline := time.Now().Add(90 * time.Second)
	for {
		select {
		case <-p.done:
			h.t.Fatalf("%s exited before becoming healthy:\n%s", name, tail(p.logPath, 4000))
		default:
		}
		if resp, err := plainClient.Get(health); err == nil { //nolint:gosec // 本机 127.0.0.1 上测试启动的进程
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				h.t.Logf("started %s (log %s)", name, p.logPath)
				return p
			}
		}
		if time.Now().After(deadline) {
			h.t.Fatalf("%s not healthy:\n%s", name, tail(p.logPath, 4000))
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func (p *proc) stop() {
	if p == nil {
		return
	}
	select {
	case <-p.done:
		return
	default:
	}
	_ = p.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-p.done:
	case <-time.After(30 * time.Second):
		_ = p.cmd.Process.Kill()
		<-p.done
	}
}

func (p *proc) logs() string {
	raw, _ := os.ReadFile(p.logPath)
	return string(raw)
}

func (h *harness) stopServer()  { h.server.stop(); h.server = nil }
func (h *harness) stopGateway() { h.gw.stop(); h.gw = nil }
func (h *harness) stopAll()     { h.stopGateway(); h.stopServer() }

func tail(path string, n int) string {
	raw, _ := os.ReadFile(path) //nolint:gosec // 测试自己的日志文件
	if len(raw) > n {
		raw = raw[len(raw)-n:]
	}
	return string(raw)
}

func (h *harness) caFingerprintCert() *x509.Certificate {
	h.t.Helper()
	raw, err := os.ReadFile(filepath.Join(h.work, "ca.pem")) //nolint:gosec // 测试工作目录
	if err != nil {
		h.t.Fatal(err)
	}
	b, _ := pem.Decode(raw)
	if b == nil {
		h.t.Fatal("ca.pem is not PEM")
	}
	c, err := x509.ParseCertificate(b.Bytes)
	if err != nil {
		h.t.Fatal(err)
	}
	return c
}

// --- 平台 API ---

var plainClient = &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{Proxy: nil}}

type api struct {
	t    *testing.T
	base string
}

type resp struct {
	status int
	body   map[string]any
	raw    string
}

func (r resp) str(path ...string) string {
	var cur any = r.body
	for _, k := range path {
		m, _ := cur.(map[string]any)
		cur = m[k]
	}
	s, _ := cur.(string)
	return s
}

func (a api) do(method, path string, body any, token, tenant string) resp {
	a.t.Helper()
	var rd io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		rd = bytes.NewReader(raw)
	}
	req, _ := http.NewRequest(method, a.base+"/api/v1"+path, rd)
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if tenant != "" {
		req.Header.Set("X-OpenGent-Tenant", tenant)
	}
	res, err := plainClient.Do(req)
	if err != nil {
		a.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer func() { _ = res.Body.Close() }()
	raw, _ := io.ReadAll(res.Body)
	out := resp{status: res.StatusCode, raw: string(raw)}
	_ = json.Unmarshal(raw, &out.body)
	return out
}

func (a api) must(want int, method, path string, body any, token, tenant string) resp {
	a.t.Helper()
	r := a.do(method, path, body, token, tenant)
	if r.status != want {
		a.t.Fatalf("%s %s: status %d, want %d: %s", method, path, r.status, want, r.raw)
	}
	return r
}

// firstLogin 登录；需要修改初始密码时改为 newPass 后重新登录，返回 Access Token。
func (a api) firstLogin(email, pass, newPass string) string {
	a.t.Helper()
	r := a.must(http.StatusOK, http.MethodPost, "/auth/login", map[string]any{"email": email, "password": pass}, "", "")
	if must, _ := r.body["must_change_password"].(bool); !must {
		return r.str("access_token")
	}
	a.must(http.StatusNoContent, http.MethodPut, "/me/password",
		map[string]any{"current_password": pass, "new_password": newPass}, r.str("access_token"), "")
	return a.login(email, newPass)
}

func (a api) login(email, pass string) string {
	a.t.Helper()
	return a.must(http.StatusOK, http.MethodPost, "/auth/login", map[string]any{"email": email, "password": pass}, "", "").str("access_token")
}

// --- 数据库（表所有者 / 超级用户连接，绕过 RLS，只用于准备与核对） ---

type sqlDB struct {
	t   *testing.T
	url string
}

func (d sqlDB) conn() *pgx.Conn {
	d.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c, err := pgx.Connect(ctx, d.url)
	if err != nil {
		d.t.Fatal(err)
	}
	return c
}

func (d sqlDB) exec(q string, args ...any) {
	d.t.Helper()
	c := d.conn()
	defer func() { _ = c.Close(context.Background()) }()
	if _, err := c.Exec(context.Background(), q, args...); err != nil {
		d.t.Fatalf("%s: %v", q, err)
	}
}

// scalar 返回单个值的文本形式（NULL 为 "<nil>"）。
func (d sqlDB) scalar(q string, args ...any) string {
	d.t.Helper()
	c := d.conn()
	defer func() { _ = c.Close(context.Background()) }()
	var v any
	if err := c.QueryRow(context.Background(), q, args...).Scan(&v); err != nil {
		d.t.Fatalf("%s: %v", q, err)
	}
	if v == nil {
		return "<nil>"
	}
	return fmt.Sprint(v)
}

func (d sqlDB) version() string {
	return d.scalar(`SELECT max(version_id)::text FROM goose_db_version WHERE is_applied`)
}

func (d sqlDB) tableExists(name string) bool {
	return d.scalar(`SELECT to_regclass($1) IS NOT NULL`, "public."+name) == "true"
}

func (d sqlDB) columnExists(table, column string) bool {
	return d.scalar(`SELECT count(*) FROM information_schema.columns WHERE table_schema = 'public' AND table_name = $1 AND column_name = $2`,
		table, column) == "1"
}

// gooseDownTo 以表所有者身份执行发布检查中的回退命令（当前版本的迁移文件）：
// go tool goose -dir internal/store/migrations postgres "$DATABASE_URL" down-to <version>。
func gooseDownTo(t *testing.T, serverDir, dbURL, version string) string {
	t.Helper()
	cmd := exec.Command("go", "tool", "goose", "-dir", "internal/store/migrations", "postgres", dbURL, "down-to", version) //nolint:gosec // 测试参数
	cmd.Dir = serverDir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("goose down-to %s: %v\n%s", version, err, out)
	}
	return string(out)
}

func lines(s string, contains string) []string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if strings.Contains(l, contains) {
			out = append(out, l)
		}
	}
	return out
}
