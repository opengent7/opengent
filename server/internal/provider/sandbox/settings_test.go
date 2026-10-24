package sandbox

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/provider"
)

// accountDriver 声明两个账号提示（AccountChecker）。
type accountDriver struct{ plainDriver }

func (*accountDriver) Capabilities() provider.Capabilities {
	return provider.Capabilities{CustomImage: true}
}

func (*accountDriver) AccountWarnings() map[string]string {
	return map[string]string{"z_unknown": "cannot confirm z", "a_unknown": "cannot confirm a"}
}

// shapeDriver 只接受整数个 vCPU（ShapeFitter）。
type shapeDriver struct{ plainDriver }

func (*shapeDriver) ShapeMismatch(t Target, res provider.Resources) (string, bool) {
	if t.Settings.RejectResourceShape && res.CPUMillis%1000 != 0 {
		return "whole vCPUs only", true
	}
	return "", false
}

func TestSettingsFrom(t *testing.T) {
	if got := SettingsFrom(domain.DefaultSandboxTargetSettings()); got != (Settings{SnapshotRetention: 1}) {
		t.Fatalf("defaults map to the zero behaviour: %+v", got)
	}
	got := SettingsFrom(domain.SandboxTargetSettings{
		StrictAccountChecks: true, CustomImages: false, SnapshotRetention: 3, SnapshotExpirationDays: 2, ResourceShape: domain.SandboxResourceShapeReject,
	})
	want := Settings{StrictAccountChecks: true, CustomImagesOff: true, SnapshotRetention: 3, SnapshotExpiration: 48 * time.Hour, RejectResourceShape: true}
	if got != want {
		t.Fatalf("SettingsFrom = %+v, want %+v", got, want)
	}
	if (Settings{}).Retention() != 1 || (Settings{SnapshotRetention: 4}).Retention() != 4 {
		t.Fatal("Retention")
	}
}

func TestStrictCheck(t *testing.T) {
	warned := provider.SandboxCheck{Reachable: true, Authorized: true, Warnings: []string{"other", "z_unknown", "a_unknown"}}
	// 默认（关闭）：只提示。
	if got := StrictCheck(&accountDriver{}, Settings{}, warned); !got.OK() || len(got.Warnings) != 3 {
		t.Fatalf("strict off: %+v", got)
	}
	// 开启：第一个（按代码排序）账号提示成为失败原因，并从提示中移除；其余提示保留。
	got := StrictCheck(&accountDriver{}, Settings{StrictAccountChecks: true}, warned)
	if got.OK() || !strings.HasPrefix(got.Error, "a_unknown: ") || !strings.Contains(got.Error, "cannot confirm a") ||
		!slices.Equal(got.Warnings, []string{"other", "z_unknown"}) {
		t.Fatalf("strict on: %+v", got)
	}
	if !slices.Equal(warned.Warnings, []string{"other", "z_unknown", "a_unknown"}) {
		t.Fatal("the input must not be modified")
	}
	// 没有账号提示、驱动没有声明、或已经失败时不变。
	clean := provider.SandboxCheck{Reachable: true, Authorized: true, Warnings: []string{"other"}}
	if got := StrictCheck(&accountDriver{}, Settings{StrictAccountChecks: true}, clean); !got.OK() {
		t.Fatalf("no account warnings: %+v", got)
	}
	if got := StrictCheck(&plainDriver{}, Settings{StrictAccountChecks: true}, warned); !got.OK() {
		t.Fatalf("driver without AccountChecker: %+v", got)
	}
	failed := warned
	failed.Error = "daytona_network_tier: tier 1"
	if got := StrictCheck(&accountDriver{}, Settings{StrictAccountChecks: true}, failed); got.Error != failed.Error {
		t.Fatalf("already failed: %+v", got)
	}
}

func TestCapabilitiesForCustomImagesSetting(t *testing.T) {
	if !CapabilitiesFor(&accountDriver{}, Target{}).CustomImage {
		t.Fatal("custom images default to the driver's capability")
	}
	if CapabilitiesFor(&accountDriver{}, Target{Settings: Settings{CustomImagesOff: true}}).CustomImage {
		t.Fatal("custom_images=false turns the capability off")
	}
	r := &Router{Drivers: map[string]Driver{"x": &accountDriver{}}}
	if r.CapabilitiesOf(Target{Driver: "x", Settings: Settings{CustomImagesOff: true}}).CustomImage {
		t.Fatal("router honours the setting")
	}
}

func TestRouterShapeMismatch(t *testing.T) {
	r := &Router{Drivers: map[string]Driver{"shape": &shapeDriver{}, "plain": &plainDriver{}}}
	res := provider.Resources{CPUMillis: 1500}
	if _, bad := r.ShapeMismatch(Target{Driver: "shape"}, res); bad {
		t.Fatal("round_up (default) accepts every shape")
	}
	if reason, bad := r.ShapeMismatch(Target{Driver: "shape", Settings: Settings{RejectResourceShape: true}}, res); !bad || reason == "" {
		t.Fatal("reject excludes a mismatching shape")
	}
	if _, bad := r.ShapeMismatch(Target{Driver: "plain", Settings: Settings{RejectResourceShape: true}}, res); bad {
		t.Fatal("drivers without a fixed shape always fit")
	}
	if _, bad := r.ShapeMismatch(Target{Driver: "missing"}, res); bad {
		t.Fatal("unregistered drivers fit")
	}
}
