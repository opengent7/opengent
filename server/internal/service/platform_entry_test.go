package service

import (
	"context"
	"errors"
	"net/netip"
	"testing"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestInstallInfoPlatformEntry(t *testing.T) {
	direct := InstallInfo{EnrollAddr: "gw:8443", HubAddr: "gw:8444", CredentialAddr: "gw:8446"}
	for _, entry := range []string{"", domain.PlatformEntryDirect} {
		got, err := direct.PlatformEntry(entry)
		if err != nil || got != (PlatformAddrs{Enroll: "gw:8443", Hub: "gw:8444", Credential: "gw:8446"}) {
			t.Fatalf("PlatformEntry(%q) = %+v, %v", entry, got, err)
		}
	}
	_, err := direct.PlatformEntry(domain.PlatformEntryRelay)
	var e *errs.Error
	if !errors.As(err, &e) || e.Code != errs.CodeInvalidState || e.Details["reason"] != "relay_not_configured" {
		t.Fatalf("relay without a deployment relay: %v", err)
	}
	if direct.RelayAvailable() {
		t.Fatal("no relay is configured")
	}
	relay := direct
	relay.Relay = PlatformAddrs{Enroll: "relay:8443", Hub: "relay:8444", Credential: "relay:8446"}
	got, err := relay.PlatformEntry(domain.PlatformEntryRelay)
	if err != nil || got != relay.Relay || !relay.RelayAvailable() {
		t.Fatalf("relay entry = %+v, %v", got, err)
	}
	if _, err := relay.PlatformEntry("sni"); !errors.As(err, &e) || e.Code != errs.CodeInvalidArgument {
		t.Fatalf("unknown entry: %v", err)
	}
}

func TestEntryWarnings(t *testing.T) {
	lookups := map[string][]netip.Addr{
		"gw.internal": {netip.MustParseAddr("10.1.6.6")},
		"gw.example":  {netip.MustParseAddr("203.0.113.7")},
	}
	svc := func(addrs ...string) *TargetService {
		s := &TargetService{install: InstallInfo{EnrollAddr: addrs[0], HubAddr: addrs[1]}}
		if len(addrs) > 2 {
			s.install.CredentialAddr = addrs[2]
		}
		s.lookupHost = func(_ context.Context, host string) ([]netip.Addr, error) {
			if ips, ok := lookups[host]; ok {
				return ips, nil
			}
			return nil, errors.New("no such host")
		}
		return s
	}
	e2bDirect := sqlc.TargetSandboxConfig{Driver: domain.SandboxDriverE2B, PlatformEntry: domain.PlatformEntryDirect}
	for _, tc := range []struct {
		name  string
		svc   *TargetService
		cfg   sqlc.TargetSandboxConfig
		warns bool
	}{
		{"private IP", svc("10.1.6.6:8443", "10.1.6.6:8444"), e2bDirect, true},
		{"host name resolving to a private address", svc("gw.internal:8443", "gw.internal:8444"), e2bDirect, true},
		{"loopback credential endpoint", svc("gw.example:8443", "gw.example:8444", "127.0.0.1:8446"), e2bDirect, true},
		{"public addresses", svc("gw.example:8443", "gw.example:8444"), e2bDirect, false},
		{"unresolvable host", svc("gw.unknown:8443", "gw.unknown:8444"), e2bDirect, false},
		{"relay entry", svc("10.1.6.6:8443", "10.1.6.6:8444"), sqlc.TargetSandboxConfig{Driver: domain.SandboxDriverE2B, PlatformEntry: domain.PlatformEntryRelay}, false},
		{"daytona direct entry with a private IP (M7-3)", svc("10.1.6.6:8443", "10.1.6.6:8444"), sqlc.TargetSandboxConfig{Driver: domain.SandboxDriverDaytona, PlatformEntry: domain.PlatformEntryDirect}, true},
		{"space direct entry with a private IP", svc("10.1.6.6:8443", "10.1.6.6:8444"), sqlc.TargetSandboxConfig{Driver: domain.SandboxDriverSpace, PlatformEntry: domain.PlatformEntryDirect}, true},
		{"cubesandbox may reach private addresses", svc("10.1.6.6:8443", "10.1.6.6:8444"), sqlc.TargetSandboxConfig{Driver: domain.SandboxDriverCubeSandbox, PlatformEntry: domain.PlatformEntryDirect}, false},
		{"opensandbox may reach private addresses", svc("10.1.6.6:8443", "10.1.6.6:8444"), sqlc.TargetSandboxConfig{Driver: domain.SandboxDriverOpenSandbox, PlatformEntry: domain.PlatformEntryDirect}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.svc.entryWarnings(context.Background(), tc.cfg)
			if (len(got) > 0) != tc.warns || (tc.warns && got[0] != WarningPlatformEntryPrivate) {
				t.Fatalf("entryWarnings = %v, want warning %v", got, tc.warns)
			}
		})
	}
}

func TestDisplayedCheckDropsStaleEntryWarning(t *testing.T) {
	c := provider.SandboxCheck{Reachable: true, Authorized: true, Warnings: []string{WarningPlatformEntryPrivate}}
	if got := displayedCheck(c, domain.PlatformEntryDirect); len(got.Warnings) != 1 {
		t.Fatalf("direct keeps the warning: %v", got.Warnings)
	}
	if got := displayedCheck(c, domain.PlatformEntryRelay); len(got.Warnings) != 0 || !got.OK() {
		t.Fatalf("relay drops the warning: %v", got.Warnings)
	}
	if len(c.Warnings) != 1 {
		t.Fatal("the stored check must not be modified")
	}
}
