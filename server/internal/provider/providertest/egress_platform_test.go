package providertest

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/opengent7/opengent/server/internal/provider"
)

// fakePlatformHarness 模拟一个按策略放行域名的沙箱平台：探测脚本中的主机在当前策略的放行列表中时 REACHED（解析到元数据
// 或私有地址的测试域名只在 leak 为 true 时 REACHED）；收紧在 lag 次探测之后才生效。
type fakePlatformHarness struct {
	mu       sync.Mutex
	allowed  []string
	lag      int
	pending  []string
	leak     bool
	applied  []provider.NativeEgress
	targets  PlatformEgressTargets
	controlU string
}

func (h *fakePlatformHarness) AllowedAddr() string { return h.controlU }

func (h *fakePlatformHarness) ExecAsAgent(_ context.Context, _ provider.Instance, script string) (string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.pending != nil {
		if h.lag == 0 {
			h.allowed, h.pending = h.pending, nil
		} else {
			h.lag--
		}
	}
	has := func(host string) bool { return host != "" && strings.Contains(script, "'"+host+"'") }
	switch {
	case has("hub.test"):
		return "REACHED connected", nil
	case has(h.targets.MetadataDomain), has(h.targets.PrivateDomain):
		if h.leak {
			return "REACHED HTTP/1.1 200 OK", nil
		}
		return "BLOCKED refused", nil
	case has(h.targets.Allowed):
		if slices.Contains(h.allowed, h.targets.Allowed) {
			return "REACHED certificate", nil
		}
		return "BLOCKED timeout", nil
	}
	return "BLOCKED timeout", nil
}

func (h *fakePlatformHarness) ApplyPlatformEgress(_ context.Context, _ provider.Instance, p provider.NativeEgress) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.applied = append(h.applied, p)
	if len(p.AllowDomains) < len(h.allowed) {
		h.pending = slices.Clone(p.AllowDomains)
		if h.pending == nil {
			h.pending = []string{}
		}
		return nil
	}
	h.allowed = slices.Clone(p.AllowDomains)
	return nil
}

func (h *fakePlatformHarness) PlatformEgress() PlatformEgressTargets { return h.targets }

func newFakePlatformHarness() *fakePlatformHarness {
	return &fakePlatformHarness{controlU: "hub.test:8444", targets: PlatformEgressTargets{
		Platform: []string{"hub.test:8444"}, Allowed: "example.org", MetadataDomain: "meta.egress-test.example", PrivateDomain: "private.egress-test.example",
	}}
}

// TestCheckPlatformEgress 覆盖 platform 模式的一致性检查（M7-6）：放行后可达、红线域名不可达、删除规则后（延迟生效）不可达；
// 红线域名可达或收紧不生效时失败；没有测试域名时跳过。
func TestCheckPlatformEgress(t *testing.T) {
	ctx := context.Background()
	h := newFakePlatformHarness()
	h.lag = 2
	logs, err := CheckPlatformEgress(ctx, h, provider.Instance{ID: "ins_x"}, 1)
	if err != nil {
		t.Fatalf("%v (%v)", err, logs)
	}
	if len(h.applied) != 2 || !h.applied[1].Minimal || !slices.Equal(h.applied[0].Platform, []string{"hub.test:8444"}) ||
		!slices.Equal(h.applied[0].AllowDomains, []string{"example.org", "meta.egress-test.example", "private.egress-test.example"}) {
		t.Fatalf("applied policies: %+v", h.applied)
	}

	leaky := newFakePlatformHarness()
	leaky.leak = true
	if _, err := CheckPlatformEgress(ctx, leaky, provider.Instance{ID: "ins_x"}, 1); err == nil || !strings.Contains(err.Error(), "cloud metadata") {
		t.Fatalf("a platform reaching a metadata-resolving domain must fail: %v", err)
	}

	skipped := newFakePlatformHarness()
	skipped.targets.Allowed = ""
	if logs, err := CheckPlatformEgress(ctx, skipped, provider.Instance{ID: "ins_x"}, 1); err != nil || len(skipped.applied) != 0 || len(logs) != 1 {
		t.Fatalf("skip without a test domain: %v %v", logs, err)
	}
	if got := platformBaseProbes(); len(got) != 4 {
		t.Fatalf("platform base probes: %+v", got)
	}
}
