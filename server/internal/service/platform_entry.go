package service

import (
	"context"
	"net"
	"net/netip"
	"slices"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type PlatformAddrs struct {
	Enroll     string
	Hub        string
	Credential string
}

// 仅提示不阻断校验：E2B/SPACE/Daytona 默认无法直连私有/保留地址，而 CubeSandbox 可显式放行私网。
const WarningPlatformEntryPrivate = "platform_entry_private"

func (i InstallInfo) RelayAvailable() bool { return i.Relay.Enroll != "" }

func (i InstallInfo) PlatformEntry(entry string) (PlatformAddrs, error) {
	switch entry {
	case "", domain.PlatformEntryDirect:
		return PlatformAddrs{Enroll: i.EnrollAddr, Hub: i.HubAddr, Credential: i.CredentialAddr}, nil
	case domain.PlatformEntryRelay:
		if !i.RelayAvailable() {
			return PlatformAddrs{}, errRelayNotConfigured()
		}
		return i.Relay, nil
	}
	return PlatformAddrs{}, invalidArgument("platform_entry", domain.ErrInvalidPlatformEntry)
}

func errRelayNotConfigured() error {
	return errs.New(errs.CodeInvalidState, "this deployment has no public relay; set tunnel.relay_entry (enroll_addr, hub_addr and credential_addr) on the control plane first").
		WithDetails(map[string]any{"reason": "relay_not_configured"})
}

func (s *TargetService) RelayAvailable() bool { return s.install.RelayAvailable() }

func (s *TargetService) setSandboxPlatformEntry(ctx context.Context, q *sqlc.Queries, t sqlc.ExecutionTarget, entry string) error {
	if t.Type != "sandbox" {
		return errs.New(errs.CodeInvalidArgument, "platform_entry is only for sandbox platform targets").
			WithDetails(map[string]any{"field": "platform_entry", "type": t.Type})
	}
	if _, err := s.install.PlatformEntry(entry); err != nil {
		return err
	}
	cur, err := q.GetTargetSandboxConfig(ctx, sqlc.GetTargetSandboxConfigParams{TenantID: t.TenantID, TargetID: t.ID})
	if err != nil {
		return err
	}
	if err := checkPlatformEntryChoice(ctx, q, t.TenantID, cur.PlatformEntry, entry); err != nil {
		return err
	}
	_, err = q.SetTargetSandboxPlatformEntry(ctx, sqlc.SetTargetSandboxPlatformEntryParams{
		TenantID: t.TenantID, TargetID: t.ID, PlatformEntry: entry,
	})
	return err
}

func (s *TargetService) entryWarnings(ctx context.Context, cfg sqlc.TargetSandboxConfig) []string {
	if (cfg.Driver != domain.SandboxDriverE2B && cfg.Driver != domain.SandboxDriverSpace && cfg.Driver != domain.SandboxDriverDaytona) || cfg.PlatformEntry == domain.PlatformEntryRelay {
		return nil
	}
	for _, a := range []string{s.install.EnrollAddr, s.install.HubAddr, s.install.CredentialAddr} {
		host, _, err := net.SplitHostPort(a)
		if err != nil || host == "" {
			continue
		}
		if s.nonPublicHost(ctx, host) {
			return []string{WarningPlatformEntryPrivate}
		}
	}
	return nil
}

func (s *TargetService) nonPublicHost(ctx context.Context, host string) bool {
	if ip, err := netip.ParseAddr(host); err == nil {
		return domain.NonPublicIP(ip)
	}
	lookup := s.lookupHost
	if lookup == nil {
		lookup = func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		}
	}
	lctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	ips, err := lookup(lctx, host)
	if err != nil {
		return false
	}
	return slices.ContainsFunc(ips, domain.NonPublicIP)
}

func displayedCheck(c provider.SandboxCheck, entry string) provider.SandboxCheck {
	if entry == domain.PlatformEntryRelay {
		c.Warnings = slices.DeleteFunc(slices.Clone(c.Warnings), func(w string) bool { return w == WarningPlatformEntryPrivate })
	}
	return c
}
