package egress

import (
	"context"
	"errors"
	"net/http"
	"net/netip"
	"testing"
)

func TestParsePrivateAllowlist(t *testing.T) {
	cidrs, hosts, err := ParsePrivateAllowlist([]string{
		"10.20.0.0/16",
		"192.168.10.5",
		"http://sub2api:8080",
		"llm.internal.corp.",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(cidrs) != 2 {
		t.Fatalf("cidrs = %v, want 2", cidrs)
	}
	if len(hosts) != 2 || hosts[0] != "sub2api" || hosts[1] != "llm.internal.corp" {
		t.Fatalf("hosts = %v, want [sub2api llm.internal.corp]", hosts)
	}

	for _, bad := range []string{
		"169.254.169.254",
		"169.254.0.0/16",
		"100.100.100.200",
		"127.0.0.1",
		"127.0.0.0/8",
		"metadata.google.internal",
		"localhost",
		"http://169.254.169.254/latest",
	} {
		if _, _, err := ParsePrivateAllowlist([]string{bad}); err == nil {
			t.Errorf("ParsePrivateAllowlist(%q) succeeded, want rejection", bad)
		}
	}
}

func TestGuardTransportPrivateAllowlist(t *testing.T) {
	cidrs, hosts, err := ParsePrivateAllowlist([]string{"10.20.0.0/16", "http://sub2api:8080"})
	if err != nil {
		t.Fatalf("ParsePrivateAllowlist: %v", err)
	}
	lookup := func(_ context.Context, host string) ([]netip.Addr, error) {
		switch host {
		case "sub2api":
			return []netip.Addr{netip.MustParseAddr("172.18.0.5")}, nil
		case "sub2api-meta":
			return []netip.Addr{netip.MustParseAddr("169.254.169.254")}, nil
		case "evil-internal":
			return []netip.Addr{netip.MustParseAddr("10.99.0.1")}, nil
		case "allowed-cidr":
			return []netip.Addr{netip.MustParseAddr("10.20.1.9")}, nil
		default:
			return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
		}
	}

	tr := GuardTransportWithOptions(nil, lookup, GuardOptions{
		BlockLoopback:       true,
		BlockDNSLoopback:    true,
		BlockPrivate:        true,
		Direct:              true,
		AllowedPrivateCIDRs: cidrs,
		AllowedPrivateHosts: hosts,
	})
	gt := tr.(*guardedTransport)

	// Unlisted private IP and hostname must be rejected before dial.
	for _, rawURL := range []string{
		"http://10.99.0.1:8080/v1",
		"http://192.168.1.10/v1",
		"http://169.254.169.254/latest",
		"http://127.0.0.1:8080/v1",
	} {
		req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, rawURL, nil)
		if _, err := gt.check(req); !errors.Is(err, ErrForbiddenDestination) {
			t.Errorf("check(%s) = %v, want ErrForbiddenDestination", rawURL, err)
		}
	}

	// Whitelisted private host and CIDR pass pre-check, while dialer still rejects unlisted private & metadata.
	for _, rawURL := range []string{
		"http://sub2api:8080/v1",
		"http://10.20.1.9:8080/v1",
	} {
		req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, rawURL, nil)
		if _, err := gt.check(req); err != nil {
			t.Errorf("check(%s) = %v, want nil", rawURL, err)
		}
	}

	if _, err := gt.dialer.DialContext(context.Background(), "tcp", "evil-internal:80"); !errors.Is(err, ErrForbiddenDestination) {
		t.Errorf("DialContext(evil-internal) = %v, want ErrForbiddenDestination", err)
	}
	if _, err := gt.dialer.DialContext(context.Background(), "tcp", "sub2api-meta:80"); !errors.Is(err, ErrForbiddenDestination) {
		t.Errorf("DialContext(sub2api-meta) = %v, want ErrForbiddenDestination", err)
	}
	if !gt.dialer.isAllowedPrivate("sub2api", netip.MustParseAddr("172.18.0.5")) {
		t.Error("expected sub2api private IP to be allowed")
	}
	if gt.dialer.isAllowedPrivate("sub2api", netip.MustParseAddr("169.254.169.254")) {
		t.Error("metadata IP must never be allowed even for whitelisted host")
	}
	if gt.dialer.isAllowedPrivate("sub2api", netip.MustParseAddr("127.0.0.1")) {
		t.Error("loopback IP must never be allowed even for whitelisted host")
	}
	if !gt.dialer.isAllowedPrivate("allowed-cidr", netip.MustParseAddr("10.20.1.9")) {
		t.Error("expected IP in allowed CIDR to be allowed")
	}
}
