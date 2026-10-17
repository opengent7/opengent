//go:build integration

package test

import (
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tunnel"
)

// TestInstanceIdentityForNodeTargets 覆盖节点型目标的实例证书（M2 V1）：引导令牌不带隧道标记，Runtime Agent 经出站代理
// （HTTP CONNECT）兑换证书并保存在 0700 目录；重启后从目录读取（令牌已失效）；证书属于别的实例或缺失时不能再用旧令牌。
func TestInstanceIdentityForNodeTargets(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	ctx := context.Background()
	rv := useDefaultRuntime(t, c, w.super, fakeDigestImage())
	memberID := mustUserID(t, c, w.memberA)
	instID := ids.New(ids.Instance)
	if err := db.WithPlatformScope(ctx, func(q *sqlc.Queries) error {
		_, err := q.CreateInstance(ctx, sqlc.CreateInstanceParams{
			ID: instID, TenantID: w.tenantA, ProjectID: w.p1, OwnerID: memberID, Name: "node-identity", InstanceClass: "standard-2c4g",
			CpuMillis: 1000, MemoryBytes: 2 << 30, DiskBytes: 10 << 30, RuntimeVersionID: rv, Image: fakeDigestImage(), SandboxLevel: "standard",
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	install := service.InstallInfo{
		EnrollAddr: lp.enrollAddr, HubAddr: lp.hubAddr, ServerName: "localhost",
		CAFingerprint: tunnel.CertificateFingerprint(lp.built.CA.Certificate()),
	}
	svc := service.NewInstanceTunnelService(db, clock.Real{}, install, discard)
	env, err := svc.BootstrapEnv(ctx, sqlc.AgentInstance{ID: instID, TenantID: w.tenantA}, false)
	if err != nil {
		t.Fatal(err)
	}
	if env[service.EnvTunnelToken] == "" || env[service.EnvInstanceTunnel] != "" || env[service.EnvTunnelHub] != "" {
		t.Fatalf("node target bootstrap env: %v", env)
	}
	// 未配置注册地址时返回可识别的错误，节点型目标据此跳过（实例照常启动）。
	if _, err := service.NewInstanceTunnelService(db, clock.Real{}, service.InstallInfo{}, discard).
		BootstrapEnv(ctx, sqlc.AgentInstance{ID: instID, TenantID: w.tenantA}, false); err == nil {
		t.Fatal("bootstrap without an enrollment address must fail")
	}

	proxy, connects := startConnectProxy(t)
	dir := filepath.Join(t.TempDir(), "identity")
	cfg := runtimeagent.IdentityConfig{
		InstanceID: instID, EnrollAddr: env[service.EnvTunnelEnroll], ServerName: env[service.EnvTunnelServerName],
		CAFingerprint: env[service.EnvTunnelCAFingerprint], Token: env[service.EnvTunnelToken], Dir: dir,
		EgressProxy: "http://" + proxy, Version: "test", Logger: discard,
	}
	ectx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	id, err := runtimeagent.LoadOrEnrollIdentity(ectx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if connects.Load() == 0 {
		t.Fatal("enrollment must go through the egress proxy")
	}
	crt, _ := id.Certificate()
	var serial string
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT tunnel_cert_serial FROM agent_instances WHERE id = $1`, instID).Scan(&serial)
	}); err != nil {
		t.Fatal(err)
	}
	if serial != crt.Leaf.SerialNumber.Text(16) {
		t.Fatalf("registered serial %q, certificate %q", serial, crt.Leaf.SerialNumber.Text(16))
	}
	if st, err := os.Stat(dir); err != nil || st.Mode().Perm() != 0o700 {
		t.Fatalf("identity directory mode: %v %v", st.Mode(), err)
	}
	for _, f := range []string{"instance.pem", "instance-key.pem", "ca.pem"} {
		if st, err := os.Stat(filepath.Join(dir, f)); err != nil || st.Mode().Perm() != 0o600 {
			t.Fatalf("%s mode: %v %v", f, st, err)
		}
	}

	// Runtime Agent 重启：从目录读取，不再兑换令牌（令牌已用）。
	before := connects.Load()
	again, err := runtimeagent.LoadOrEnrollIdentity(ectx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if c2, _ := again.Certificate(); c2.Leaf.SerialNumber.Cmp(crt.Leaf.SerialNumber) != 0 || connects.Load() != before {
		t.Fatal("a restarted runtime agent must reuse the saved certificate")
	}
	// 证书不属于本实例时不使用；已用的令牌不能再换证书。
	other := cfg
	other.InstanceID = ids.New(ids.Instance)
	if _, err := runtimeagent.LoadOrEnrollIdentity(ectx, other); err == nil {
		t.Fatal("a certificate of another instance was accepted")
	}
}

// startConnectProxy 启动一个只支持 CONNECT 的 HTTP 代理（出站代理的替身），返回地址与 CONNECT 次数。
func startConnectProxy(t *testing.T) (string, *atomic.Int32) {
	t.Helper()
	var n atomic.Int32
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			http.Error(w, "CONNECT only", http.StatusMethodNotAllowed)
			return
		}
		n.Add(1)
		up, err := net.DialTimeout("tcp", r.Host, 5*time.Second)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		hj, _ := w.(http.Hijacker)
		conn, _, err := hj.Hijack()
		if err != nil {
			_ = up.Close()
			return
		}
		_, _ = conn.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n"))
		go func() { _, _ = io.Copy(up, conn); _ = up.Close() }()
		go func() { _, _ = io.Copy(conn, up); _ = conn.Close() }()
	})}
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(func() { _ = srv.Close() })
	return lis.Addr().String(), &n
}
