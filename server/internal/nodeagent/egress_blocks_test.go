package nodeagent

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

type fakeLogs struct{ text string }

func (f fakeLogs) EgressLogs(context.Context, time.Time) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader(f.text)), nil
}

func TestBlockCollector(t *testing.T) {
	now := time.Now().Add(time.Second).UTC()
	line := func(offset time.Duration, extra string) string {
		return `{"time":"` + now.Add(offset).Format(time.RFC3339Nano) + `","level":"INFO","msg":"egress blocked",` + extra + "}\n"
	}
	logs := line(0, `"reason":"dns_not_allowed","instance_id":"ins_1","tenant_id":"tnt_1","host":"example.org","port":0`) +
		line(time.Millisecond, `"reason":"dns_not_allowed","instance_id":"ins_1","tenant_id":"tnt_1","host":"example.org","port":0`) +
		line(2*time.Millisecond, `"reason":"address_not_allowed","instance_id":"ins_1","tenant_id":"tnt_1","host":"","addr":"10.0.0.1","port":5432`) +
		line(3*time.Millisecond, `"reason":"unknown_client","client_ip":"172.30.0.9"`) + // 没有实例：不上报
		`{"time":"` + now.Add(4*time.Millisecond).Format(time.RFC3339Nano) + `","msg":"egress policy loaded"}` + "\n" +
		"not json\n"
	var (
		mu    sync.Mutex
		sent  []*tunnelv1.EgressBlock
		fails = 1
	)
	c := &BlockCollector{
		Source: fakeLogs{logs}, Interval: 20 * time.Millisecond, Logger: slog.New(slog.DiscardHandler),
		Send: func(_ context.Context, msg *tunnelv1.AgentMessage) error {
			mu.Lock()
			defer mu.Unlock()
			if fails > 0 { // 第一次发送失败：记录保留到下次
				fails--
				return errors.New("not connected")
			}
			sent = append(sent, msg.GetEgressBlocks().GetBlocks()...)
			return nil
		},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	go c.Run(ctx)
	deadline := time.Now().Add(2 * time.Second)
	for {
		mu.Lock()
		n := len(sent)
		mu.Unlock()
		if n >= 2 || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(sent) != 2 {
		t.Fatalf("blocks: %v", sent)
	}
	for _, b := range sent {
		switch b.GetReason() {
		case "dns_not_allowed":
			if b.GetCount() != 2 || b.GetHost() != "example.org" || b.GetInstanceId() != "ins_1" {
				t.Fatalf("dns block: %v", b)
			}
		case "address_not_allowed":
			if b.GetAddr() != "10.0.0.1" || b.GetPort() != 5432 || b.GetCount() != 1 {
				t.Fatalf("address block: %v", b)
			}
		default:
			t.Fatalf("unexpected block: %v", b)
		}
	}
}
