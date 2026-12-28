package sandbox_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/computesdk"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/nativesandbox"
)

func BenchmarkRouterRegistryDispatch(b *testing.B) {
	httpClient := &http.Client{}
	regs := nativesandbox.Registrations(httpClient, httpClient)
	regs = append(regs, computesdk.Registration(httpClient, false, nil))
	reg, err := sandbox.NewRegistry(regs)
	if err != nil {
		b.Fatalf("NewRegistry: %v", err)
	}
	router := &sandbox.Router{}
	if err := router.SetRegistry(reg); err != nil {
		b.Fatalf("SetRegistry: %v", err)
	}

	targets := make([]sandbox.Target, 200)
	drivers := []string{
		domain.SandboxDriverModal,
		domain.SandboxDriverCloudflare,
		domain.SandboxDriverSprites,
		domain.SandboxDriverRailway,
		domain.SandboxDriverMicrosandbox,
		domain.SandboxDriverComputeSDK,
	}
	for i := range targets {
		targets[i] = sandbox.Target{
			ID:       "tgt",
			TenantID: "tnt",
			Driver:   drivers[i%len(drivers)],
			Hosting:  domain.SandboxSaaS,
		}
	}

	b.Run("CapabilitiesOf_200Targets", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			for i := range targets {
				caps := router.CapabilitiesOf(targets[i])
				if caps.Access == "" {
					b.Fatal("empty capabilities")
				}
			}
		}
	})

	b.Run("CapabilitiesOf_Parallel", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		b.RunParallel(func(pb *testing.PB) {
			i := 0
			for pb.Next() {
				caps := router.CapabilitiesOf(targets[i%len(targets)])
				if caps.Access == "" {
					b.Fatal("empty capabilities")
				}
				i++
			}
		})
	})

	b.Run("ShapeMismatchAndLimits_200Targets", func(b *testing.B) {
		res := provider.Resources{CPUMillis: 1000, MemoryBytes: 1 << 30}
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			for i := range targets {
				_, _ = router.ShapeMismatch(targets[i], res)
				_ = router.LimitsFor(targets[i], nil)
			}
		}
	})

	b.Run("LookupProfile_TailDriver", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			if _, ok := nativesandbox.LookupProfile(domain.SandboxDriverCubicle); !ok {
				b.Fatal("expected cubicle profile")
			}
		}
	})

	b.Run("SessionDrivers", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			_ = router.SessionDrivers()
		}
	})

	_ = context.Background()
}

func TestRegistryLookupIsolationAndCapabilitiesParity(t *testing.T) {
	httpClient := &http.Client{}
	regs := nativesandbox.Registrations(httpClient, httpClient)
	regs = append(regs, computesdk.Registration(httpClient, false, nil))
	reg, err := sandbox.NewRegistry(regs)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	router := &sandbox.Router{}
	if err := router.SetRegistry(reg); err != nil {
		t.Fatalf("SetRegistry: %v", err)
	}

	for _, key := range reg.Keys() {
		got, ok := reg.Lookup(key)
		if !ok {
			t.Fatalf("Lookup(%q) missing", key)
		}
		if len(got.Descriptor.Hostings) > 0 {
			got.Descriptor.Hostings[0] = "mutated"
		}
		again, ok := reg.Lookup(key)
		if !ok || (len(again.Descriptor.Hostings) > 0 && again.Descriptor.Hostings[0] == "mutated") {
			t.Fatalf("Lookup(%q) leaked mutable descriptor slice", key)
		}
		tgt := sandbox.Target{ID: "tgt_1", TenantID: "tnt_1", Driver: key, Hosting: domain.SandboxSaaS}
		if gotCaps, wantCaps := router.CapabilitiesOf(tgt), again.CapabilitiesFor(tgt); gotCaps.Access != wantCaps.Access ||
			gotCaps.Persistence != wantCaps.Persistence || gotCaps.Hibernate != wantCaps.Hibernate ||
			gotCaps.MaxRun != wantCaps.MaxRun || gotCaps.CustomImage != wantCaps.CustomImage {
			t.Fatalf("driver %q CapabilitiesOf mismatch: got %+v want %+v", key, gotCaps, wantCaps)
		}
	}

	prof, ok := nativesandbox.LookupProfile(domain.SandboxDriverModal)
	if !ok {
		t.Fatal("expected modal profile")
	}
	prof.Descriptor.Hostings[0] = "mutated"
	prof2, ok := nativesandbox.LookupProfile(domain.SandboxDriverModal)
	if !ok || prof2.Descriptor.Hostings[0] == "mutated" {
		t.Fatal("LookupProfile leaked mutable descriptor slice")
	}
}

func TestCapabilitiesEgressProfilesMutationIsolation(t *testing.T) {
	checkFresh := func(name string, get func() provider.Capabilities) {
		t.Helper()
		first := get()
		if len(first.EgressProfiles) < 2 || first.EgressProfiles[0] != "default" {
			t.Fatalf("%s: unexpected initial EgressProfiles=%v", name, first.EgressProfiles)
		}
		first.EgressProfiles[0] = "mutated"
		second := get()
		if len(second.EgressProfiles) < 2 || second.EgressProfiles[0] != "default" {
			t.Fatalf("%s: EgressProfiles shared across calls: got %v", name, second.EgressProfiles)
		}
	}

	router := &sandbox.Router{}
	checkFresh("Router", router.Capabilities)

	csdk := &computesdk.Driver{}
	checkFresh("ComputeSDK", csdk.Capabilities)

	for _, p := range nativesandbox.Profiles() {
		drv := nativesandbox.NewDriver(p, nil, nil)
		checkFresh("NativeSandbox/"+p.Descriptor.Driver, drv.Capabilities)
	}
}
