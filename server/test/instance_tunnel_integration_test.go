//go:build integration

package test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tunnel"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

// TestInstanceTunnel 覆盖实例主动隧道（M2 U3）：控制面签发一次性引导令牌，实例内的 Runtime Agent（真实的隧道客户端）
// 换取只对本实例有效的证书并连入 Tunnel Hub；没有节点的实例经它被 Gateway 访问。负向：令牌重用与过期被拒绝、旧证书
// 被取代后无法连接、实例删除后会话结束且不能重连。
func TestInstanceTunnel(t *testing.T) {
	lp := startLifecyclePlatform(t)
	c, w := lp.c, lp.w
	ctx := context.Background()
	rv := useDefaultRuntime(t, c, w.super, fakeDigestImage())
	memberID := mustUserID(t, c, w.memberA)

	// 没有节点的运行中实例（沙箱平台等 API 型目标上的实例形态）。
	instID := ids.New(ids.Instance)
	err := db.WithPlatformScope(ctx, func(q *sqlc.Queries) error {
		if _, err := q.CreateInstance(ctx, sqlc.CreateInstanceParams{
			ID: instID, TenantID: w.tenantA, ProjectID: w.p1, OwnerID: memberID, Name: "sandboxed", InstanceClass: "standard-2c4g",
			CpuMillis: 1000, MemoryBytes: 2 << 30, DiskBytes: 10 << 30, RuntimeVersionID: rv, Image: fakeDigestImage(), SandboxLevel: "standard",
		}); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	setState := func(state string) {
		t.Helper()
		if err := db.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE agent_instances SET state = $2, desired_state = 'running' WHERE id = $1`, instID, state)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	setState("running")
	inst := sqlc.AgentInstance{ID: instID, TenantID: w.tenantA}
	install := service.InstallInfo{
		EnrollAddr: lp.enrollAddr, HubAddr: lp.hubAddr, ServerName: "localhost",
		CAFingerprint: tunnel.CertificateFingerprint(lp.built.CA.Certificate()),
	}
	issuer := service.NewInstanceTunnelService(db, clock.Real{}, install, discard)
	bootstrap := func(svc *service.InstanceTunnelService) map[string]string {
		t.Helper()
		env, err := svc.BootstrapEnv(ctx, inst, true)
		if err != nil {
			t.Fatal(err)
		}
		return env
	}
	enroll := func(token string) (*tunnel.Enrollment, error) {
		ectx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		return tunnel.Enroll(ectx, install.EnrollAddr, install.ServerName, install.CAFingerprint, token, &tunnelv1.NodeInfo{Hostname: instID})
	}
	denied := func(err error) bool {
		for e := err; e != nil; {
			if status.Code(e) == codes.PermissionDenied {
				return true
			}
			u, ok := e.(interface{ Unwrap() error })
			if !ok {
				return false
			}
			e = u.Unwrap()
		}
		return false
	}

	forward := startFakeForward(t, lp.nodePlatform)
	env := bootstrap(issuer)
	if env[service.EnvTunnelHub] != lp.hubAddr || env[service.EnvTunnelToken] == "" || env[service.EnvInstanceTunnel] != "1" {
		t.Fatalf("bootstrap env: %v", env)
	}
	identity, err := runtimeagent.LoadOrEnrollIdentity(ctx, runtimeagent.IdentityConfig{
		InstanceID: instID, EnrollAddr: env[service.EnvTunnelEnroll], ServerName: env[service.EnvTunnelServerName],
		CAFingerprint: env[service.EnvTunnelCAFingerprint], Token: env[service.EnvTunnelToken], Dir: t.TempDir(),
		Version: "test", Logger: discard,
	})
	if err != nil {
		t.Fatal(err)
	}
	tctx, stopTunnel := context.WithCancel(ctx)
	tunnelDone := make(chan error, 1)
	go func() {
		tunnelDone <- runtimeagent.RunInstanceTunnel(tctx, runtimeagent.TunnelConfig{
			InstanceID: instID, HubAddr: env[service.EnvTunnelHub], ServerName: env[service.EnvTunnelServerName],
			Identity: identity, Version: "test", Targets: map[uint32]string{7443: forward}, Logger: discard,
		})
	}()
	t.Cleanup(func() { stopTunnel(); <-tunnelDone })
	eventually(t, "instance tunnel connected", func() bool { return lp.hub.Connected(instID) })

	t.Run("the gateway reaches an instance without a node through its tunnel", func(t *testing.T) {
		gw := startGateway(t, lp)
		resp, body := gwRequest(t, gw, http.MethodGet, instID+"."+envDomain, "/api/orchestration",
			map[string]string{"X-OpenGent-Authorization": "Bearer " + w.memberA})
		if resp.StatusCode != http.StatusOK || body["path"] != "/api/orchestration" {
			t.Fatalf("request through the instance tunnel: %d %v", resp.StatusCode, body)
		}
	})

	t.Run("the instance certificate cannot reach other instances", func(t *testing.T) {
		octx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		if _, err := lp.hub.OpenStream(octx, instID, ids.New(ids.Instance), 7443); err == nil {
			t.Fatal("an instance tunnel opened a stream to another instance")
		}
		// 实例隧道不接受生命周期指令。
		if err := lp.hub.Send(octx, instID, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_Stop{Stop: &tunnelv1.StopInstance{InstanceId: instID}}}); err == nil {
			t.Fatal("a lifecycle command was sent over an instance tunnel")
		}
	})

	t.Run("bootstrap tokens are single use and expire", func(t *testing.T) {
		if _, err := enroll(env[service.EnvTunnelToken]); !denied(err) {
			t.Fatalf("reused token: %v", err)
		}
		past := service.NewInstanceTunnelService(db, clocktest.New(time.Now().Add(-time.Hour)), install, discard)
		if _, err := enroll(bootstrap(past)[service.EnvTunnelToken]); !denied(err) {
			t.Fatalf("expired token: %v", err)
		}
		if _, err := enroll(tunnel.InstanceTokenPrefix + "forged"); !denied(err) {
			t.Fatalf("forged token: %v", err)
		}
	})

	t.Run("a replaced certificate cannot connect", func(t *testing.T) {
		old, err := enroll(bootstrap(issuer)[service.EnvTunnelToken])
		if err != nil {
			t.Fatal(err)
		}
		if _, err := enroll(bootstrap(issuer)[service.EnvTunnelToken]); err != nil { // 新的启动签发了新证书
			t.Fatal(err)
		}
		if err := service.NewInstanceTunnelService(db, clock.Real{}, install, discard).InstanceConnected(ctx, instID, old.Cert.Leaf.SerialNumber.Text(16)); err == nil {
			t.Fatal("the replaced certificate was accepted")
		}
	})

	t.Run("deleting the instance closes its tunnel", func(t *testing.T) {
		setState("purged")
		eventually(t, "instance tunnel closed", func() bool { return !lp.hub.Connected(instID) })
		if _, err := enroll(bootstrap(issuer)[service.EnvTunnelToken]); !denied(err) {
			t.Fatalf("token for a deleted instance: %v", err)
		}
	})

	t.Run("bootstrap tokens stay inside their tenant", func(t *testing.T) {
		count := func(scope store.Scope) int {
			var n int
			if err := db.WithScopeTx(ctx, scope, func(_ *sqlc.Queries, tx pgx.Tx) error {
				return tx.QueryRow(ctx, `SELECT count(*) FROM instance_tunnel_tokens WHERE instance_id = $1`, instID).Scan(&n)
			}); err != nil {
				t.Fatal(err)
			}
			return n
		}
		if own, other, none := count(store.Scope{TenantID: w.tenantA}), count(store.Scope{TenantID: w.tenantB}), count(store.Scope{}); own == 0 || other != 0 || none != 0 {
			t.Fatalf("visible tokens: own tenant %d, other tenant %d, no scope %d", own, other, none)
		}
		err := db.WithScopeTx(ctx, store.Scope{TenantID: w.tenantB}, func(q *sqlc.Queries, _ pgx.Tx) error {
			_, err := q.CreateInstanceTunnelToken(ctx, sqlc.CreateInstanceTunnelTokenParams{
				ID: ids.New(ids.InstanceTunnelToken), TenantID: w.tenantA, InstanceID: instID, TokenHash: "h-" + ids.New(ids.InstanceTunnelToken),
				ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(time.Minute), Valid: true},
			})
			return err
		})
		if err == nil || !strings.Contains(err.Error(), "row-level security") {
			t.Fatalf("cross-tenant insert must be rejected by RLS, got %v", err)
		}
	})
}
