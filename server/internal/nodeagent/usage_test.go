package nodeagent

import (
	"context"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/provider/docker"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

type fakeUsage []docker.VolumeUsage

func (f fakeUsage) VolumeUsage(context.Context) ([]docker.VolumeUsage, error) { return f, nil }

func TestUsageReporter(t *testing.T) {
	at := time.Date(2026, 10, 12, 9, 30, 0, 0, time.UTC)
	var sent []*tunnelv1.AgentMessage
	r := &UsageReporter{
		Source: fakeUsage{{InstanceID: "ins_a", TenantID: "tnt_a", Bytes: 3 << 30}},
		Send: func(_ context.Context, m *tunnelv1.AgentMessage) error {
			sent = append(sent, m)
			return nil
		},
		Now: func() time.Time { return at },
	}
	if err := r.Report(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(sent) != 1 {
		t.Fatalf("sent %d messages", len(sent))
	}
	u := sent[0].GetVolumeUsage()
	if u.GetAtUnix() != at.Unix() || len(u.GetInstances()) != 1 || u.GetInstances()[0].GetBytes() != 3<<30 ||
		u.GetInstances()[0].GetTenantId() != "tnt_a" {
		t.Fatalf("unexpected message: %v", u)
	}
	// 没有实例卷时不发送。
	r.Source = fakeUsage{}
	if err := r.Report(context.Background()); err != nil || len(sent) != 1 {
		t.Fatalf("empty usage: err=%v sent=%d", err, len(sent))
	}
}
