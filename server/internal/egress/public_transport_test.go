package egress

import (
	"context"
	"errors"
	"net/http"
	"net/netip"
	"testing"
	"time"
)

func TestGuardPublicTransportBlocksPrivateAndLoopback(t *testing.T) {
	lookup := func(addrs ...string) Lookup {
		return func(_ context.Context, _ string) ([]netip.Addr, error) {
			out := make([]netip.Addr, 0, len(addrs))
			for _, s := range addrs {
				out = append(out, netip.MustParseAddr(s))
			}
			return out, nil
		}
	}
	cases := []struct {
		name  string
		url   string
		addrs []string
	}{
		{"loopback literal", "https://127.0.0.1/mcp", []string{"127.0.0.1"}},
		{"rfc1918 10/8 literal", "https://10.0.0.5/mcp", []string{"10.0.0.5"}},
		{"rfc1918 192.168/16 literal", "https://192.168.1.10/mcp", []string{"192.168.1.10"}},
		{"metadata literal", "https://169.254.169.254/latest/meta-data", []string{"169.254.169.254"}},
		{"dns rebind loopback", "https://mcp.example.com/mcp", []string{"127.0.0.1"}},
		{"dns rebind private", "https://mcp.example.com/mcp", []string{"10.20.30.40"}},
		{"dns rebind metadata", "https://mcp.example.com/mcp", []string{"169.254.169.254"}},
		{"dns rebind ipv6 ula", "https://mcp.example.com/mcp", []string{"fd00::1"}},
		{"dns rebind nat64 private", "https://mcp.example.com/mcp", []string{"64:ff9b::10.0.0.5"}},
		{"dns rebind local nat64 private", "https://mcp.example.com/mcp", []string{"64:ff9b:1::192.168.1.10"}},
		{"dns rebind 6to4 private", "https://mcp.example.com/mcp", []string{"2002:0a00:0005::1"}},
		{"dns rebind ipv4-compatible private", "https://mcp.example.com/mcp", []string{"::10.0.0.5"}},
		{"literal nat64 private", "https://[64:ff9b::10.0.0.5]/mcp", []string{"64:ff9b::10.0.0.5"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tr := GuardPublicTransport(nil, lookup(tc.addrs...))
			req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, tc.url, nil)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := tr.RoundTrip(req)
			if resp != nil {
				_ = resp.Body.Close()
			}
			if !errors.Is(err, ErrForbiddenDestination) {
				t.Fatalf("expected ErrForbiddenDestination for %s, got %v", tc.url, err)
			}
		})
	}
}

func TestGuardPublicTransportSetsResponseHeaderTimeout(t *testing.T) {
	gt, ok := GuardPublicTransport(nil, nil).(*guardedTransport)
	if !ok {
		t.Fatalf("expected *guardedTransport")
	}
	if gt.base.ResponseHeaderTimeout != DefaultPublicResponseHeaderTimeout {
		t.Fatalf("ResponseHeaderTimeout = %v, want %v", gt.base.ResponseHeaderTimeout, DefaultPublicResponseHeaderTimeout)
	}
	custom := &http.Transport{ResponseHeaderTimeout: 5 * time.Second}
	gtCustom, ok := GuardPublicTransport(custom, nil).(*guardedTransport)
	if !ok || gtCustom.base.ResponseHeaderTimeout != 5*time.Second {
		t.Fatalf("custom ResponseHeaderTimeout not preserved: %v", gtCustom.base.ResponseHeaderTimeout)
	}
}
