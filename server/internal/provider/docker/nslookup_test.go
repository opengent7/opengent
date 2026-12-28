package docker

import (
	"net/netip"
	"strconv"
	"strings"
	"testing"
)

func busyboxNSLookupHasAddr(stdout, wantHost string, want netip.Addr) bool {
	if !want.IsValid() {
		return false
	}
	wantHost = strings.TrimSuffix(strings.TrimSpace(wantHost), ".")
	if wantHost == "" {
		return false
	}
	inMatchingName := false
	for _, rawLine := range strings.Split(stdout, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		if rest, ok := strings.CutPrefix(line, "Name:"); ok {
			gotHost := strings.TrimSuffix(strings.TrimSpace(rest), ".")
			inMatchingName = strings.EqualFold(gotHost, wantHost)
			continue
		}
		if strings.HasPrefix(line, "Server:") {
			inMatchingName = false
			continue
		}
		if !inMatchingName {
			continue
		}
		if rest, ok := strings.CutPrefix(line, "Address"); ok {
			beforeColon, afterColon, hasColon := strings.Cut(rest, ":")
			if !hasColon {
				continue
			}
			if idx := strings.TrimSpace(beforeColon); idx != "" {
				if _, err := strconv.Atoi(idx); err != nil {
					continue
				}
			}
			fields := strings.Fields(afterColon)
			if len(fields) == 0 {
				continue
			}
			addr, err := netip.ParseAddr(fields[0])
			if err == nil && addr == want {
				return true
			}
		}
	}
	return false
}

func TestBusyboxNSLookupHasAddr(t *testing.T) {
	want := netip.MustParseAddr("10.252.220.14")
	tests := []struct {
		name     string
		stdout   string
		wantHost string
		wantAddr netip.Addr
		expect   bool
	}{
		{
			name: "exact busybox 1.36 match",
			stdout: "Server:\t\t127.0.0.11\n" +
				"Address:\t127.0.0.11:53\n\n" +
				"Non-authoritative answer:\n" +
				"Name:\tog-no-masq-abc-proxy\n" +
				"Address: 10.252.220.14\n",
			wantHost: "og-no-masq-abc-proxy",
			wantAddr: want,
			expect:   true,
		},
		{
			name: "trailing dot in Name and wantHost",
			stdout: "Server:\t\t127.0.0.11\n" +
				"Address:\t127.0.0.11:53\n\n" +
				"Name:\tog-no-masq-abc-proxy.\n" +
				"Address: 10.252.220.14\n",
			wantHost: "og-no-masq-abc-proxy.",
			wantAddr: want,
			expect:   true,
		},
		{
			name: "prefix mismatch 10.252.220.140 rejected",
			stdout: "Server:\t\t127.0.0.11\n" +
				"Address:\t127.0.0.11:53\n\n" +
				"Non-authoritative answer:\n" +
				"Name:\tog-no-masq-abc-proxy\n" +
				"Address: 10.252.220.140\n",
			wantHost: "og-no-masq-abc-proxy",
			wantAddr: want,
			expect:   false,
		},
		{
			name: "server header IP matching want rejected",
			stdout: "Server:\t\t10.252.220.14\n" +
				"Address:\t10.252.220.14\n\n" +
				"Non-authoritative answer:\n" +
				"Name:\tog-no-masq-abc-proxy\n" +
				"Address: 10.252.220.99\n",
			wantHost: "og-no-masq-abc-proxy",
			wantAddr: want,
			expect:   false,
		},
		{
			name: "multiple Address lines including numbered busybox format",
			stdout: "Server:\t\t127.0.0.11\n" +
				"Address 1: 127.0.0.11\n\n" +
				"Name:      og-no-masq-abc-proxy\n" +
				"Address 1: 10.252.220.15\n" +
				"Address 2: 10.252.220.14 og-no-masq-abc-proxy.net\n",
			wantHost: "og-no-masq-abc-proxy",
			wantAddr: want,
			expect:   true,
		},
		{
			name: "non-matching Name rejected even when IP matches",
			stdout: "Server:\t\t127.0.0.11\n" +
				"Address:\t127.0.0.11:53\n\n" +
				"Non-authoritative answer:\n" +
				"Name:\tog-no-masq-abc-proxy.abc.internal.cloudapp.net\n" +
				"Address: 10.252.220.14\n",
			wantHost: "og-no-masq-abc-proxy",
			wantAddr: want,
			expect:   false,
		},
		{
			name: "second non-matching Name resets match state",
			stdout: "Server:\t\t127.0.0.11\n" +
				"Address:\t127.0.0.11:53\n\n" +
				"Name:\tog-no-masq-abc-proxy\n" +
				"Address: 10.252.220.15\n" +
				"Name:\tother-host\n" +
				"Address: 10.252.220.14\n",
			wantHost: "og-no-masq-abc-proxy",
			wantAddr: want,
			expect:   false,
		},
		{
			name: "trailing token cannot spoof IP",
			stdout: "Server:\t\t127.0.0.11\n" +
				"Address:\t127.0.0.11:53\n\n" +
				"Name:\tog-no-masq-abc-proxy\n" +
				"Address: 10.252.220.15 10.252.220.14\n",
			wantHost: "og-no-masq-abc-proxy",
			wantAddr: want,
			expect:   false,
		},
		{
			name: "unrelated AddressHint key rejected",
			stdout: "Name:\tog-no-masq-abc-proxy\n" +
				"AddressHint: 10.252.220.14\n",
			wantHost: "og-no-masq-abc-proxy",
			wantAddr: want,
			expect:   false,
		},
		{
			name:     "empty stdout rejected",
			stdout:   "",
			wantHost: "og-no-masq-abc-proxy",
			wantAddr: want,
			expect:   false,
		},
		{
			name:     "invalid want address rejected",
			stdout:   "Name:\tog-no-masq-abc-proxy\nAddress: 10.252.220.14\n",
			wantHost: "og-no-masq-abc-proxy",
			wantAddr: netip.Addr{},
			expect:   false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := busyboxNSLookupHasAddr(tc.stdout, tc.wantHost, tc.wantAddr); got != tc.expect {
				t.Fatalf("busyboxNSLookupHasAddr() = %v, want %v", got, tc.expect)
			}
		})
	}
}
