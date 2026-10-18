package lifecycle

import (
	"context"
	"errors"
	"net"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// recordingProvider 记录控制器经 Provider 接口发出的调用。
type recordingProvider struct {
	ensures []provider.EnsureRequest
	stops   []provider.StopRequest
	deletes []provider.DeleteRequest
	dials   []uint32
	caps    provider.Capabilities
}

func (p *recordingProvider) Ensure(_ context.Context, r provider.EnsureRequest) error {
	p.ensures = append(p.ensures, r)
	return nil
}

func (p *recordingProvider) Stop(_ context.Context, r provider.StopRequest) error {
	p.stops = append(p.stops, r)
	return nil
}

func (p *recordingProvider) Delete(_ context.Context, r provider.DeleteRequest) error {
	p.deletes = append(p.deletes, r)
	return nil
}

func (p *recordingProvider) Dial(_ context.Context, _ provider.Instance, port uint32) (net.Conn, error) {
	p.dials = append(p.dials, port)
	return nil, errors.New("unreachable in tests")
}

func (p *recordingProvider) Capabilities() provider.Capabilities { return p.caps }

func TestControllerDispatchesThroughTheInstancesProvider(t *testing.T) {
	c, st, _ := drainController(t, nil)
	rec := &recordingProvider{}
	var chosen []string
	c.o.ProviderFor = func(_ context.Context, inst sqlc.AgentInstance) Provider {
		chosen = append(chosen, inst.ID)
		return rec
	}
	inst := sqlc.AgentInstance{
		ID: "ins_test", TenantID: "tnt_test", NodeID: pgtype.Text{String: "nod_test", Valid: true},
		Image: "img@sha256:1", CpuMillis: 500, MemoryBytes: 1 << 30, SandboxRuntime: "runc",
	}
	op := sqlc.Operation{ID: "op_test", TenantID: "tnt_test", Type: OpDelete}
	if _, err := c.sendDelete(context.Background(), op, inst); err != nil {
		t.Fatal(err)
	}
	if len(rec.deletes) != 1 || rec.deletes[0].AttemptID != "op_test.1" ||
		rec.deletes[0].Instance != (provider.Instance{ID: "ins_test", TenantID: "tnt_test", NodeID: "nod_test"}) {
		t.Fatalf("deletes = %+v", rec.deletes)
	}
	if len(st.phases) != 1 || st.phases[0] != phaseAwaitDelete {
		t.Fatalf("phases = %v, want [%s]", st.phases, phaseAwaitDelete)
	}
	// Runtime Agent 的控制端口同样经 Provider 打开。
	if _, err := c.drainBeforeStop(context.Background(), sqlc.Operation{ID: "op_test", TenantID: "tnt_test", Phase: phaseDrainBeforeStop}, inst); err != nil {
		t.Fatal(err)
	}
	if len(rec.dials) == 0 || rec.dials[0] != runtimeagent.ControlPort {
		t.Fatalf("dials = %v, want the Runtime Agent control port", rec.dials)
	}
	if len(chosen) < 2 {
		t.Fatalf("ProviderFor consulted %d times", len(chosen))
	}
}

func TestEnsureCarriesInstanceIdentityBootstrapForAllTargets(t *testing.T) {
	c, _, _ := drainController(t, nil)
	issued := 0
	unconfigured := false
	c.o.TunnelBootstrap = func(_ context.Context, inst sqlc.AgentInstance, tunnel bool) (map[string]string, error) {
		if unconfigured {
			return nil, ErrIdentityUnconfigured
		}
		issued++
		env := map[string]string{"OPENGENT_TUNNEL_TOKEN": "ogi_" + inst.ID}
		if tunnel {
			env["OPENGENT_INSTANCE_TUNNEL"] = "1"
		}
		return env, nil
	}
	inst := sqlc.AgentInstance{ID: "ins_test", TenantID: "tnt_test", Image: "img@sha256:1"}
	op := sqlc.Operation{ID: "op_test", TenantID: "tnt_test", Type: OpStart}

	// 节点型目标也拿到引导令牌（实例证书用于模型凭据代换，M2 V1），但不建立实例主动隧道。
	nodeTarget := &recordingProvider{caps: provider.Capabilities{Access: provider.AccessNodeTunnel}}
	c.o.ProviderFor = func(context.Context, sqlc.AgentInstance) Provider { return nodeTarget }
	if _, err := c.sendEnsure(context.Background(), op, inst); err != nil {
		t.Fatal(err)
	}
	if env := nodeTarget.ensures[0].Env; env["OPENGENT_TUNNEL_TOKEN"] != "ogi_ins_test" || env["OPENGENT_INSTANCE_TUNNEL"] != "" || issued != 1 {
		t.Fatalf("node target env = %v", env)
	}
	// 平台没有配置注册地址时节点型目标照常启动，只是没有实例证书。
	unconfigured = true
	if _, err := c.sendEnsure(context.Background(), op, inst); err != nil {
		t.Fatal(err)
	}
	if len(nodeTarget.ensures) != 2 || nodeTarget.ensures[1].Env["OPENGENT_TUNNEL_TOKEN"] != "" {
		t.Fatalf("node target must start without identity when enrollment is unconfigured: %v", nodeTarget.ensures)
	}
	unconfigured = false

	sandbox := &recordingProvider{caps: provider.Capabilities{Access: provider.AccessInstanceTunnel}}
	c.o.ProviderFor = func(context.Context, sqlc.AgentInstance) Provider { return sandbox }
	for range 2 {
		if _, err := c.sendEnsure(context.Background(), op, inst); err != nil {
			t.Fatal(err)
		}
	}
	env := sandbox.ensures[0].Env
	if env["OPENGENT_TUNNEL_TOKEN"] != "ogi_ins_test" || env["OPENGENT_INSTANCE_TUNNEL"] != "1" || env["OPENGENT_INSTANCE_ID"] != "ins_test" || issued != 3 {
		t.Fatalf("instance tunnel env = %v, tokens issued %d (one per attempt)", env, issued)
	}

	// 没有节点的目标必须有令牌：未配置时下发失败，按重试规则处理，不会以缺少令牌的配置启动实例。
	for _, bootstrap := range []bool{true, false} {
		unconfigured = bootstrap
		if !bootstrap {
			c.o.TunnelBootstrap = nil
		}
		before := len(sandbox.ensures)
		if _, err := c.sendEnsure(context.Background(), op, inst); err != nil {
			t.Fatal(err)
		}
		if len(sandbox.ensures) != before {
			t.Fatal("ensure was sent without a bootstrap token")
		}
	}
}
