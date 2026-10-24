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

// PlatformAddrs 是实例访问平台三个服务的 host:port（D-080）：注册服务、Tunnel Hub 与凭据代换端点（为空表示未启用）。
type PlatformAddrs struct {
	Enroll     string
	Hub        string
	Credential string
}

// WarningPlatformEntryPrivate 是凭据校验的提示：E2B / Daytona 目标使用直连入口，而平台公布的地址是私有或保留地址（E2B 云拒绝沙箱
// 访问这些地址，D-062）。只是提示，不影响校验结果（CubeSandbox 等平台可以放行私有地址）。
const WarningPlatformEntryPrivate = "platform_entry_private"

// RelayAvailable 报告部署是否配置了公网中继地址（tunnel.relay_entry）。
func (i InstallInfo) RelayAvailable() bool { return i.Relay.Enroll != "" }

// PlatformEntry 返回入口对应的平台地址（D-080）：direct（或空）为平台公布的地址，relay 为部署配置的中继地址。部署未配置
// 中继时选择 relay 返回 INVALID_STATE（details.reason=relay_not_configured）。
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

// RelayAvailable 报告沙箱目标能否选择 platform_entry=relay（部署配置了中继地址）。
func (s *TargetService) RelayAvailable() bool { return s.install.RelayAvailable() }

// setSandboxPlatformEntry 在修改目标的事务中更换沙箱目标的平台入口（租户管理员）。只影响之后新建的沙箱；已有实例的沙箱
// 记录了创建时的入口（agent_instances.platform_entry），重建前沿用。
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

// entryWarnings 返回凭据校验的入口提示：E2B 或 Daytona（M7-3，Daytona Cloud 同样只能访问公网地址）目标使用直连入口，而平台公布的任一地址是（或解析为）私有、回环等公网
// 沙箱无法访问的地址时，提示改用中继或开放公网入口。不自动切换入口。
func (s *TargetService) entryWarnings(ctx context.Context, cfg sqlc.TargetSandboxConfig) []string {
	if (cfg.Driver != domain.SandboxDriverE2B && cfg.Driver != domain.SandboxDriverDaytona) || cfg.PlatformEntry == domain.PlatformEntryRelay {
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

// nonPublicHost 判断主机是（或解析为）非公网地址；解析失败时不提示。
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

// displayedCheck 去掉已不适用的入口提示：目标改用中继之后，上一次校验留下的 platform_entry_private 不再显示。
func displayedCheck(c provider.SandboxCheck, entry string) provider.SandboxCheck {
	if entry == domain.PlatformEntryRelay {
		c.Warnings = slices.DeleteFunc(slices.Clone(c.Warnings), func(w string) bool { return w == WarningPlatformEntryPrivate })
	}
	return c
}
