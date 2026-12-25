package node

import (
	"context"
	"errors"
	"net"
	"testing"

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
