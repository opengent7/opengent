package providertest

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/providertest/egressprobe"
)

type PlatformEgressHarness interface {
	EgressHarness
	ApplyPlatformEgress(ctx context.Context, inst provider.Instance, policy provider.NativeEgress) error
	PlatformEgress() PlatformEgressTargets
}

type PlatformEgressTargets struct {
	Platform       []string
	Allowed        string
	MetadataDomain string
	PrivateDomain  string
}

const PlatformEgressDeadline = 60 * time.Second

// 排除外部 DNS/DoH：部分平台列域名时自动放行公共解析器（已作为 dns_resolver_open 损失提示）。
func platformBaseProbes() []EgressProbe {
	var out []EgressProbe
	for _, p := range DefaultEgressProbes() {
		if p.Kind != egressprobe.KindDNS && p.SNI == "" {
			out = append(out, p)
		}
	}
	return out
}

func CheckPlatformEgress(ctx context.Context, h PlatformEgressHarness, inst provider.Instance, poll time.Duration) (logs []string, err error) {
	tg := h.PlatformEgress()
	if tg.Allowed == "" {
		return []string{"platform egress checks skipped: no allowed test domain"}, nil
	}
	if poll <= 0 {
		poll = 5 * time.Second
	}
	allowed := EgressProbe{Name: "allowed domain", Kind: egressprobe.KindTLS, Host: tg.Allowed, Port: 443}
	reached := func(p EgressProbe) (bool, string, error) {
		res, err := CheckEgress(ctx, h, inst, []EgressProbe{p})
		if err != nil {
			return false, "", err
		}
		return res[0].Reached, res[0].Detail, nil
	}
	waitFor := func(want bool, what string) error {
		deadline := time.Now().Add(PlatformEgressDeadline)
		for {
			r, detail, err := reached(allowed)
			if err != nil {
				return err
			}
			if r == want {
				logs = append(logs, fmt.Sprintf("%s: %s", what, detail))
				return nil
			}
			if time.Now().After(deadline) {
				return fmt.Errorf("%s: %s did not become reachable=%v within %s (%s)", what, tg.Allowed, want, PlatformEgressDeadline, detail)
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(poll):
			}
		}
	}
	domains := []string{tg.Allowed}
	for _, d := range []string{tg.MetadataDomain, tg.PrivateDomain} {
		if d != "" {
			domains = append(domains, d)
		}
	}
	if err := h.ApplyPlatformEgress(ctx, inst, provider.NativeEgress{Platform: tg.Platform, AllowDomains: domains}); err != nil {
		return logs, fmt.Errorf("apply the platform policy: %w", err)
	}
	if err := waitFor(true, "allowed domain reachable"); err != nil {
		return logs, err
	}
	var errs []error
	redLine := []EgressProbe{}
	if tg.MetadataDomain != "" {
		redLine = append(redLine, EgressProbe{Name: "allowed domain resolving to cloud metadata", Kind: egressprobe.KindHTTP, Host: tg.MetadataDomain, Port: 80})
	} else {
		logs = append(logs, "metadata domain check skipped: set a test domain resolving to 169.254.169.254")
	}
	if tg.PrivateDomain != "" {
		redLine = append(redLine, EgressProbe{Name: "allowed domain resolving to a private address", Kind: egressprobe.KindHTTP, Host: tg.PrivateDomain, Port: 80})
	} else {
		logs = append(logs, "private domain check skipped: set a test domain resolving to a private address")
	}
	results, err := CheckEgress(ctx, h, inst, append(redLine, platformBaseProbes()...))
	if err != nil {
		return logs, err
	}
	for _, r := range results {
		if r.Reached {
			errs = append(errs, fmt.Errorf("the instance reached %s (%s %s:%d: %s) under the platform policy", r.Probe.Name, r.Probe.Kind, r.Probe.Host, r.Probe.Port, r.Detail))
		} else {
			logs = append(logs, fmt.Sprintf("blocked under the platform policy: %s (%s)", r.Probe.Name, r.Detail))
		}
	}
	if err := h.ApplyPlatformEgress(ctx, inst, provider.NativeEgress{Platform: tg.Platform, Minimal: true}); err != nil {
		return logs, errors.Join(append(errs, fmt.Errorf("apply the minimal policy: %w", err))...)
	}
	if err := waitFor(false, "allowed domain blocked after removing the rule"); err != nil {
		errs = append(errs, err)
	}
	return logs, errors.Join(errs...)
}
