package systemd

import (
	"context"
	"io"
	"log/slog"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/egress"
)

func TestClientKey(t *testing.T) {
	if clientKey(0) != netip.MustParseAddr("127.77.0.0") || clientKey(258) != netip.MustParseAddr("127.77.1.2") {
		t.Fatal(clientKey(258))
	}
}

func TestHostEgressBlockLog(t *testing.T) {
	h := NewHostEgress(slog.New(slog.NewTextHandler(io.Discard, nil)))
	before := time.Now()
	h.Proxy.Report.Blocked(egress.BlockEvent{Client: egress.Client{InstanceID: "ins_1", TenantID: "tnt_1"}, Host: "example.org", Port: 443, Reason: egress.ReasonDomainNotAllow})
	rc, err := h.EgressLogs(context.Background(), before)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(rc)
	if !strings.Contains(string(b), `"msg":"egress blocked"`) || !strings.Contains(string(b), `"instance_id":"ins_1"`) {
		t.Fatalf("block log: %s", b)
	}
	rc, _ = h.EgressLogs(context.Background(), time.Now().Add(time.Hour))
	if b, _ := io.ReadAll(rc); len(b) != 0 {
		t.Fatalf("lines before since must be skipped: %s", b)
	}
}
