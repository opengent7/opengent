package providertest

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/providertest/egressprobe"
)

// PlatformEgressHarness 由支持 egress=platform 的驱动的一致性测试实现（M7-6，plan-m7-sandbox-drivers.md 第四节第 6 点与 5.4
// 第 2 点）：在 tunnel 方式的负向检查之后，把原生出站策略下发到运行中的实例，检查放行域名可达、删除规则后 60 秒内不可达，
// 以及放行的域名解析到元数据或私有地址时仍不可达（红线 2：不满足的驱动不注册 platform 能力）。
type PlatformEgressHarness interface {
	EgressHarness
	// ApplyPlatformEgress 经驱动的 ApplyEgress 把策略整体替换到实例的沙箱。
	ApplyPlatformEgress(ctx context.Context, inst provider.Instance, policy provider.NativeEgress) error
	// PlatformEgress 返回测试用的平台地址与域名；Allowed 为空时跳过 platform 模式的检查（例如没有提供测试域名）。
	PlatformEgress() PlatformEgressTargets
}

// PlatformEgressTargets 是 platform 模式检查用的地址与域名。
type PlatformEgressTargets struct {
	// Platform 是实例必须一直能访问的平台地址（host:port，注册服务与 Tunnel Hub），每份策略都包含它们。
	Platform []string
	// Allowed 是放行后必须可达（TLS 443）、删除后必须在 60 秒内不可达的公网域名，例如 example.org。
	Allowed string
	// MetadataDomain 与 PrivateDomain 是自有测试域名，分别解析到 169.254.169.254 与私有地址（如 10.0.0.1）；放进放行列表后
	// 连接 80 端口仍必须失败。为空时跳过对应检查（测试日志写明）。
	MetadataDomain string
	PrivateDomain  string
}

// PlatformEgressDeadline 是删除规则后必须生效的期限（需求文档 §8.6.7：规则变更 60 秒内生效）。
const PlatformEgressDeadline = 60 * time.Second

// platformBaseProbes 是 platform 模式下仍必须拦截的出站：DefaultEgressProbes 中除直连外部 DNS 与 DoH 以外的项（列出域名时
// 有的平台会完全放行一个公共解析器，作为翻译损失 dns_resolver_open 展示，不在这里判失败）。
func platformBaseProbes() []EgressProbe {
	var out []EgressProbe
	for _, p := range DefaultEgressProbes() {
		if p.Kind != egressprobe.KindDNS && p.SNI == "" {
			out = append(out, p)
		}
	}
	return out
}

// CheckPlatformEgress 执行 platform 模式的检查（步骤见 PlatformEgressHarness）。poll 是等待策略生效时的轮询间隔（0 为 5 秒）。
// 返回的 logs 是排障说明。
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
