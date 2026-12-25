package node

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/provider"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

type fakeNodes struct {
	sentTo  []string
	sent    []*tunnelv1.ControlMessage
	sendErr error
	opened  [][3]any
}

func (f *fakeNodes) Send(_ context.Context, nodeID string, msg *tunnelv1.ControlMessage) error {
	f.sentTo = append(f.sentTo, nodeID)
	f.sent = append(f.sent, msg)
	return f.sendErr
}

func (f *fakeNodes) OpenStream(_ context.Context, nodeID, instanceID string, port uint32) (net.Conn, error) {
	f.opened = append(f.opened, [3]any{nodeID, instanceID, port})
	return nil, errors.New("no stream in tests")
}

var inst = provider.Instance{ID: "ins_a", TenantID: "tnt_a", ProjectID: "prj_a", NodeID: "nod_a"}

func TestEnsureStopDeleteMapToNodeControlMessages(t *testing.T) {
	nodes := &fakeNodes{}
	p := New(nodes)
	ctx := context.Background()
	env := map[string]string{"OPENGENT_INSTANCE_ID": "ins_a"}
	if err := p.Ensure(ctx, provider.EnsureRequest{
		AttemptID: "op_a.1", Instance: inst, Image: "img@sha256:1",
		Resources:      provider.Resources{CPUMillis: 1000, MemoryBytes: 2 << 30, DiskBytes: 10 << 30},
		SandboxRuntime: "runsc", Env: env,
	}); err != nil {
		t.Fatal(err)
	}
	if err := p.Stop(ctx, provider.StopRequest{AttemptID: "op_b.2", Instance: inst, Grace: 90 * time.Second}); err != nil {
		t.Fatal(err)
	}
	if err := p.Delete(ctx, provider.DeleteRequest{AttemptID: "op_c.1", Instance: inst}); err != nil {
		t.Fatal(err)
	}
	for _, to := range nodes.sentTo {
		if to != "nod_a" {
			t.Fatalf("message sent to %q, want nod_a", to)
		}
	}
	ensure := nodes.sent[0].GetEnsure()
	if ensure.GetOperationId() != "op_a.1" || ensure.GetInstanceId() != "ins_a" || ensure.GetTenantId() != "tnt_a" || ensure.GetProjectId() != "prj_a" ||
		ensure.GetImage() != "img@sha256:1" || ensure.GetSandboxRuntime() != "runsc" || ensure.GetEnv()["OPENGENT_INSTANCE_ID"] != "ins_a" {
		t.Fatalf("ensure = %+v", ensure)
	}
	if l := ensure.GetLimits(); l.GetCpuMillis() != 1000 || l.GetMemoryBytes() != 2<<30 || l.GetDiskBytes() != 10<<30 {
		t.Fatalf("limits = %+v", l)
	}
	if stop := nodes.sent[1].GetStop(); stop.GetOperationId() != "op_b.2" || stop.GetInstanceId() != "ins_a" || stop.GetGraceSeconds() != 90 {
		t.Fatalf("stop = %+v", stop)
	}
	if del := nodes.sent[2].GetDelete(); del.GetOperationId() != "op_c.1" || del.GetInstanceId() != "ins_a" {
		t.Fatalf("delete = %+v", del)
	}
}

func TestSendFailureKeepsTheCause(t *testing.T) {
	cause := errors.New("node is not connected")
	p := New(&fakeNodes{sendErr: cause})
	err := p.Delete(context.Background(), provider.DeleteRequest{AttemptID: "op.1", Instance: inst})
	if !errors.Is(err, cause) {
		t.Fatalf("err = %v, want it to wrap the node error", err)
	}
}

func TestDialOpensANodeTunnelStream(t *testing.T) {
	nodes := &fakeNodes{}
	_, _ = New(nodes).Dial(context.Background(), inst, 7444)
	if len(nodes.opened) != 1 || nodes.opened[0] != [3]any{"nod_a", "ins_a", uint32(7444)} {
		t.Fatalf("opened = %v", nodes.opened)
	}
}

func TestCapabilitiesDescribeTheDockerNodeTarget(t *testing.T) {
	c := New(&fakeNodes{}).Capabilities()
	if c.Access != provider.AccessNodeTunnel || c.Persistence != provider.PersistenceDisk || c.Egress != provider.EgressProxy ||
		!c.Nodes || !c.UserIsolation || c.MaxRun != 0 {
		t.Fatalf("capabilities = %+v", c)
	}
}

func TestEnsureForwardsEphemeralDataClass(t *testing.T) {
	nodes := &fakeNodes{}
	p := New(nodes)
	eph := inst
	eph.DataClass = "ephemeral"
	if err := p.Ensure(context.Background(), provider.EnsureRequest{AttemptID: "op_eph.1", Instance: eph, Image: "img@sha256:1"}); err != nil {
		t.Fatal(err)
	}
	if !nodes.sent[0].GetEnsure().GetEphemeral() {
		t.Fatal("ephemeral instance must set EnsureInstance.ephemeral=true")
	}
	dur := inst
	dur.DataClass = "durable"
	if err := p.Ensure(context.Background(), provider.EnsureRequest{AttemptID: "op_dur.1", Instance: dur, Image: "img@sha256:1"}); err != nil {
		t.Fatal(err)
	}
	if nodes.sent[1].GetEnsure().GetEphemeral() {
		t.Fatal("durable instance must set EnsureInstance.ephemeral=false")
	}
}

func TestEnsureMapsExplicitDataProtectionFields(t *testing.T) {
	nodes := &fakeNodes{}
	p := New(nodes)
	if err := p.Ensure(context.Background(), provider.EnsureRequest{
		AttemptID: "op_data.1", Instance: inst, AllowCreateData: true, DataGeneration: 7,
		DataOwnerOpID: "op_data", DataProtection: true,
	}); err != nil {
		t.Fatal(err)
	}
	ensure := nodes.sent[0].GetEnsure()
	if ensure.GetAllowCreateData() != true || ensure.AllowCreateData == nil || ensure.GetDataGeneration() != 7 || ensure.GetDataOwnerOpId() != "op_data" {
		t.Fatalf("explicit data protection = %+v", ensure)
	}
}

func TestEnsureLeavesDataProtectionFieldsAbsentForLegacyRequest(t *testing.T) {
	nodes := &fakeNodes{}
	p := New(nodes)
	if err := p.Ensure(context.Background(), provider.EnsureRequest{
		AttemptID: "op_legacy.1", Instance: inst, AllowCreateData: true, DataGeneration: 7, DataOwnerOpID: "op_legacy",
	}); err != nil {
		t.Fatal(err)
	}
	ensure := nodes.sent[0].GetEnsure()
	if ensure.AllowCreateData != nil || ensure.GetDataGeneration() != 0 || ensure.GetDataOwnerOpId() != "" {
		t.Fatalf("legacy data protection fields = %+v", ensure)
	}
}
