//go:build integration

package test

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/egress"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tunnel"
)

// TestInstanceTunnelEgress 覆盖实例主动隧道的出站（M2 U4，D-061）：实例内的出站入口把连接经隧道交给 Gateway，Gateway
// 按控制面下发的规则判定并连接目标。按 M1b 出站负向验收的条目：白名单内的域名可达；白名单外的域名、直连 IP、云元数据
// 地址与伪造的 SNI 被拦截并记录；规则删除后不再放行。目标的解析与连接在测试中替换为本地服务（其余逻辑与生产相同）。
func TestInstanceTunnelEgress(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	ctx := context.Background()
	h := tenantHeader(w.slugA)

	// 目标：一个"公网"地址，连接被替换为本地 TLS 服务。
	target := httptest.NewTLSServer(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(rw, "reached") }))
	t.Cleanup(target.Close)
	public := netip.MustParseAddr("93.184.216.34")
	var dialed atomic.Int32
	tunnelEgress := egress.NewTunnelEgress(egress.TunnelEgressConfig{
		Resolve: func(_ context.Context, host string) ([]netip.Addr, error) {
			if strings.HasSuffix(host, ".example.com") {
				return []netip.Addr{public}, nil
			}
			return nil, errors.New("no such host")
		},
		Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
			if address != netip.AddrPortFrom(public, 443).String() {
				return nil, fmt.Errorf("unexpected dial %s", address)
			}
			dialed.Add(1)
			var d net.Dialer
			return d.DialContext(ctx, network, target.Listener.Addr().String())
		},
		SendBlocks: lp.built.InstanceTunnels.RecordEgressBlocks,
		Logger:     discard,
	})
	ectx, stopEgress := context.WithCancel(ctx)
	egressDone := make(chan struct{})
	go func() { tunnelEgress.Run(ectx); close(egressDone) }()
	t.Cleanup(func() { stopEgress(); <-egressDone })
	lp.hub.SetEgress(tunnelEgress)

	// 没有节点的运行中实例，以真实的隧道客户端与出站入口连入。
	rv := useDefaultRuntime(t, c, w.super, fakeDigestImage())
	instID := ids.New(ids.Instance)
	if err := db.WithPlatformScope(ctx, func(q *sqlc.Queries) error {
		_, err := q.CreateInstance(ctx, sqlc.CreateInstanceParams{
			ID: instID, TenantID: w.tenantA, ProjectID: w.p1, OwnerID: mustUserID(t, c, w.memberA), Name: "sandboxed",
			InstanceClass: "standard-2c4g", CpuMillis: 1000, MemoryBytes: 2 << 30, DiskBytes: 10 << 30, RuntimeVersionID: rv,
			Image: fakeDigestImage(), SandboxLevel: "standard",
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE agent_instances SET state = 'running', desired_state = 'running' WHERE id = $1`, instID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	install := service.InstallInfo{
		EnrollAddr: lp.enrollAddr, HubAddr: lp.hubAddr, ServerName: "localhost",
		CAFingerprint: tunnel.CertificateFingerprint(lp.built.CA.Certificate()),
	}
	env, err := service.NewInstanceTunnelService(db, clock.Real{}, install, discard).BootstrapEnv(ctx, sqlc.AgentInstance{ID: instID, TenantID: w.tenantA}, true)
	if err != nil {
		t.Fatal(err)
	}
	identity, err := runtimeagent.LoadOrEnrollIdentity(ctx, runtimeagent.IdentityConfig{
		InstanceID: instID, EnrollAddr: env[service.EnvTunnelEnroll], ServerName: env[service.EnvTunnelServerName],
		CAFingerprint: env[service.EnvTunnelCAFingerprint], Token: env[service.EnvTunnelToken], Dir: t.TempDir(),
		Version: "test", Logger: discard,
	})
	if err != nil {
		t.Fatal(err)
	}
	https, connect := freeTCPPort(t), freeTCPPort(t)
	tctx, stopTunnel := context.WithCancel(ctx)
	tunnelDone := make(chan error, 1)
	go func() {
		tunnelDone <- runtimeagent.RunInstanceTunnel(tctx, runtimeagent.TunnelConfig{
			InstanceID: instID, HubAddr: env[service.EnvTunnelHub], ServerName: env[service.EnvTunnelServerName],
			Identity: identity, Version: "test", Targets: map[uint32]string{}, Logger: slog.New(slog.DiscardHandler),
			Egress: &runtimeagent.EgressEntryConfig{
				DNSAddr: "127.0.0.1:" + strconv.Itoa(freeTCPPort(t)), TransparentIP: "127.0.0.1",
				Ports: map[uint16]uint16{443: uint16(https)}, ConnectAddr: "127.0.0.1:" + strconv.Itoa(connect), //nolint:gosec // 端口号
			},
		})
	}()
	t.Cleanup(func() { stopTunnel(); <-tunnelDone })
	eventually(t, "instance tunnel connected", func() bool { return lp.hub.Connected(instID) })

	// 租户放行 allowed.example.com（规则变更即触发策略下发）。
	r := c.do(http.MethodPost, "/egress-rules", map[string]any{"domain": "allowed.example.com", "action": "allow"}, bearer(w.adminA), h)
	expect(t, r, http.StatusCreated, "")
	ruleID := r.str("id")

	// 透明入口：按 SNI 判定。
	viaSNI := func(name string) error {
		conn, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(https), 5*time.Second)
		if err != nil {
			return err
		}
		defer func() { _ = conn.Close() }()
		tc := tls.Client(conn, &tls.Config{ServerName: name, InsecureSkipVerify: true}) //nolint:gosec // 测试服务的自签证书
		_ = tc.SetDeadline(time.Now().Add(10 * time.Second))
		if err := tc.Handshake(); err != nil {
			return err
		}
		_, _ = io.WriteString(tc, "GET / HTTP/1.1\r\nHost: "+name+"\r\nConnection: close\r\n\r\n")
		resp, err := http.ReadResponse(bufio.NewReader(tc), nil)
		if err != nil {
			return err
		}
		defer func() { _ = resp.Body.Close() }()
		body, _ := io.ReadAll(resp.Body)
		if string(body) != "reached" {
			return fmt.Errorf("unexpected body %q", body)
		}
		return nil
	}
	// CONNECT 入口：返回代理的状态行。
	viaConnect := func(target string) string {
		conn, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(connect), 5*time.Second)
		if err != nil {
			return err.Error()
		}
		defer func() { _ = conn.Close() }()
		_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
		_, _ = io.WriteString(conn, "CONNECT "+target+" HTTP/1.1\r\nHost: "+target+"\r\n\r\n")
		line, err := bufio.NewReader(conn).ReadString('\n')
		if err != nil {
			return "closed"
		}
		return strings.TrimSpace(line)
	}

	eventually(t, "the allowed domain is reachable once the policy arrives", func() bool { return viaSNI("allowed.example.com") == nil })
	if got := viaConnect("allowed.example.com:443"); !strings.Contains(got, " 200 ") {
		t.Fatalf("CONNECT to the allowed domain: %s", got)
	}
	before := dialed.Load()
	if err := viaSNI("blocked.example.com"); err == nil {
		t.Fatal("a domain outside the allowlist was reachable")
	}
	for _, target := range []string{"blocked.example.com:443", public.String() + ":443", "169.254.169.254:80", "127.0.0.1:" + strconv.Itoa(connect)} {
		if got := viaConnect(target); !strings.Contains(got, " 403 ") {
			t.Fatalf("CONNECT %s: %s", target, got)
		}
	}
	if dialed.Load() != before {
		t.Fatal("a blocked connection reached the target")
	}

	// 拦截记录写入 egress_blocks，成员只看到自己的实例。
	eventually2 := func(what string, cond func() bool) {
		t.Helper()
		deadline := time.Now().Add(30 * time.Second)
		for !cond() {
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %s", what)
			}
			time.Sleep(200 * time.Millisecond)
		}
	}
	reasons := func() map[string]bool {
		r := c.do(http.MethodGet, "/egress-blocks", nil, bearer(w.adminA), h)
		out := map[string]bool{}
		items, _ := r.body["items"].([]any)
		for _, it := range items {
			m := it.(map[string]any)
			if m["instance_id"] == instID {
				target, _ := m["host"].(string) // 直连地址的记录中 host 也是该地址
				if target == "" {
					target, _ = m["addr"].(string)
				}
				out[fmt.Sprintf("%v %s", m["reason"], target)] = true
			}
		}
		return out
	}
	var last map[string]bool
	defer func() {
		if t.Failed() {
			t.Logf("recorded blocks: %v", last)
		}
	}()
	eventually2("blocks recorded", func() bool {
		got := reasons()
		last = got
		return got["domain_not_allowed blocked.example.com"] && got["address_not_allowed "+public.String()] && got["address_not_allowed 169.254.169.254"]
	})

	// 删除规则后不再放行。
	expect(t, c.do(http.MethodDelete, "/egress-rules/"+ruleID, nil, bearer(w.adminA), h), http.StatusNoContent, "")
	eventually2("the removed rule stops applying", func() bool { return viaSNI("allowed.example.com") != nil })
}

func freeTCPPort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	return l.Addr().(*net.TCPAddr).Port
}
