package sandbox_test

import (
	"context"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/cubesandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/daytona"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/e2b"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/opensandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/space"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/vercel"
)

type acmeV2Driver struct{ *opensandbox.Driver }

func (d *acmeV2Driver) Descriptor() domain.SandboxDriverDescriptor {
	return domain.SandboxDriverDescriptor{
		Driver: "acme-v2", DisplayName: "Acme v2", Hostings: []string{domain.SandboxSelfHosted},
		DefaultEgressModes: []string{"tunnel"}, Persistence: provider.PersistenceDisk,
		Hibernate: provider.HibernatePause, UserIsolation: true, SupportsPortPreview: true, DefaultCustomImage: true,
		OptionSpecs: []domain.SandboxDriverOptionSpec{{Key: "workspace", Storage: domain.SandboxOptionStorageExtraOptions, MaxLength: 32}},
	}
}

func TestRegistryAcceptsAcmeV2AndReturnsDefensiveDescriptorCopies(t *testing.T) {
	driver := &acmeV2Driver{Driver: &opensandbox.Driver{}}
	desc := driver.Descriptor()
	registry, err := sandbox.NewRegistry([]sandbox.Registration{{Descriptor: desc, Driver: driver}})
	if err != nil {
		t.Fatal(err)
	}
	desc.Hostings[0] = "saas"
	desc.DefaultEgressModes[0] = "platform"
	desc.OptionSpecs[0].Key = "alias"
	registered, ok := registry.Lookup("acme-v2")
	if !ok || registered.Driver != driver || registered.Descriptor.DisplayName != "Acme v2" {
		t.Fatalf("registered driver lookup = %#v, %t", registered, ok)
	}
	if registered.Descriptor.Hostings[0] != "self-hosted" || registered.Descriptor.DefaultEgressModes[0] != "tunnel" || registered.Descriptor.OptionSpecs[0].Key != "workspace" {
		t.Fatal("registration retained caller-owned descriptor slices")
	}
	registered.Descriptor.Hostings[0] = "saas"
	registered.Descriptor.DefaultEgressModes[0] = "platform"
	registered.Descriptor.OptionSpecs[0].Key = "alias"
	again, _ := registry.Lookup("acme-v2")
	if again.Descriptor.Hostings[0] != domain.SandboxSelfHosted || again.Descriptor.DefaultEgressModes[0] != "tunnel" || again.Descriptor.OptionSpecs[0].Key != "workspace" {
		t.Fatalf("registry descriptor was modified through a lookup: %#v", again.Descriptor.Hostings)
	}
	if err := registry.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestRegistryRejectsDuplicateAndMalformedDrivers(t *testing.T) {
	driver := &acmeV2Driver{Driver: &opensandbox.Driver{}}
	registration := sandbox.Registration{Descriptor: driver.Descriptor(), Driver: driver}
	if _, err := sandbox.NewRegistry([]sandbox.Registration{registration, registration}); err == nil {
		t.Fatal("duplicate driver registration was accepted")
	}
	registration.Descriptor.Driver = "Acme-v2"
	if _, err := sandbox.NewRegistry([]sandbox.Registration{registration}); err == nil {
		t.Fatal("malformed driver key was accepted")
	}
}

func TestRegistryRejectsCapabilityClaimsBeyondDescriptor(t *testing.T) {
	driver := &acmeV2Driver{Driver: &opensandbox.Driver{}}
	registration := sandbox.Registration{Descriptor: driver.Descriptor(), Driver: driver}
	registration.Descriptor.SupportsFork = true
	if _, err := sandbox.NewRegistry([]sandbox.Registration{registration}); err == nil {
		t.Fatal("descriptor inconsistent with implementation was accepted")
	}
}

type registryDriver struct {
	*opensandbox.Driver
	desc domain.SandboxDriverDescriptor
	caps provider.Capabilities
}

func (d *registryDriver) Descriptor() domain.SandboxDriverDescriptor { return d.desc }
func (d *registryDriver) Capabilities() provider.Capabilities        { return d.caps }

func TestRegistryRejectsContradictions(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*registryDriver)
	}{
		{"empty hosting", func(d *registryDriver) { d.desc.Hostings = nil }},
		{"unknown hosting", func(d *registryDriver) { d.desc.Hostings = append(d.desc.Hostings, "public") }},
		{"duplicate hosting", func(d *registryDriver) { d.desc.Hostings = append(d.desc.Hostings, "self-hosted") }},
		{"incompatible hosting", func(d *registryDriver) { d.caps.Hosting = "saas" }},
		{"private HTTP on SaaS only", func(d *registryDriver) {
			d.caps.Hosting = "saas"
			d.desc.Hostings = []string{"saas"}
			d.desc.PrivateHTTPAllowed = true
		}},
		{"cluster on SaaS only", func(d *registryDriver) {
			d.caps.Hosting = "saas"
			d.desc.Hostings = []string{"saas"}
			d.desc.AllowsClusterEgress = true
		}},
		{"empty egress", func(d *registryDriver) { d.desc.DefaultEgressModes = nil }},
		{"missing tunnel", func(d *registryDriver) { d.desc.DefaultEgressModes = []string{"platform"} }},
		{"invalid egress", func(d *registryDriver) { d.desc.DefaultEgressModes = append(d.desc.DefaultEgressModes, "proxy") }},
		{"duplicate egress", func(d *registryDriver) { d.desc.DefaultEgressModes = append(d.desc.DefaultEgressModes, "tunnel") }},
		{"no applier", func(d *registryDriver) { d.desc.DefaultEgressModes = append(d.desc.DefaultEgressModes, "platform") }},
		{"unexpected egress", func(d *registryDriver) { d.caps.Egress = provider.EgressNone }},
		{"access", func(d *registryDriver) { d.caps.Access = provider.AccessNodeTunnel }},
		{"nodes", func(d *registryDriver) { d.caps.Nodes = true }},
		{"isolation", func(d *registryDriver) { d.caps.Isolation = provider.IsolationL1 }},
		{"isolation mismatch", func(d *registryDriver) { d.caps.UserIsolation = false }},
		{"no user isolation", func(d *registryDriver) { d.desc.UserIsolation = false; d.caps.UserIsolation = false }},
		{"persistence", func(d *registryDriver) { d.desc.Persistence = provider.PersistenceSnapshot }},
		{"unknown persistence", func(d *registryDriver) { d.caps.Persistence = "unknown"; d.desc.Persistence = d.caps.Persistence }},
		{"hibernate", func(d *registryDriver) { d.desc.Hibernate = provider.HibernateStop }},
		{"unknown hibernation", func(d *registryDriver) { d.desc.Hibernate = "unknown"; d.caps.Hibernate = d.desc.Hibernate }},
		{"run duration", func(d *registryDriver) { d.caps.MaxRun = -time.Second }},
		{"negative limit", func(d *registryDriver) { d.desc.DefaultMaxRun = -time.Second }},
		{"longer than declared", func(d *registryDriver) { d.desc.DefaultMaxRun = time.Hour; d.caps.MaxRun = 2 * time.Hour }},
		{"uncapped runtime", func(d *registryDriver) { d.desc.DefaultMaxRun = time.Hour }},
		{"custom image", func(d *registryDriver) { d.desc.DefaultCustomImage = false }},
		{"ephemeral", func(d *registryDriver) { d.caps.Ephemeral = true }},
		{"fork", func(d *registryDriver) { d.caps.Fork = true }},
		{"warm pool", func(d *registryDriver) { d.caps.WarmPool = true }},
		{"exec", func(d *registryDriver) { d.caps.Exec = true }},
		{"preview", func(d *registryDriver) { d.desc.SupportsPortPreview = false }},
		{"template lifecycle", func(d *registryDriver) { d.desc.SupportsTemplates = true }},
		{"shape", func(d *registryDriver) { d.desc.SupportsResourceShape = true }},
		{"session limit", func(d *registryDriver) { d.desc.SupportsSessionCap = true }},
		{"reserved option", func(d *registryDriver) { d.desc.OptionSpecs[0].Key = "api_key" }},
		{"reserved driver", func(d *registryDriver) { d.desc.Driver = domain.SandboxDriverOpenSandbox }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := &acmeV2Driver{Driver: &opensandbox.Driver{}}
			d := &registryDriver{Driver: base.Driver, desc: base.Descriptor(), caps: base.Capabilities()}
			tc.change(d)
			if err := sandbox.ValidateDriver(d.desc.Driver, d); err == nil {
				t.Error("inconsistent driver passed validation")
			}
			if _, err := sandbox.NewRegistry([]sandbox.Registration{{Descriptor: d.desc, Driver: d}}); err == nil {
				t.Fatal("inconsistent driver accepted")
			}
		})
	}
}

func TestRegistryRequiresLifecycleInterfaces(t *testing.T) {
	base := &acmeV2Driver{Driver: &opensandbox.Driver{}}
	d := &registryDriver{Driver: base.Driver, desc: base.Descriptor(), caps: base.Capabilities()}
	withoutStop := struct {
		sandbox.Driver
		sandbox.DescriptorProvider
	}{d, d}
	withoutOptional := struct {
		sandbox.Driver
		sandbox.DescriptorProvider
		sandbox.StopStateInspector
	}{d, d, d}
	check := func(driver sandbox.Driver) {
		t.Helper()
		if err := sandbox.ValidateDriver(d.desc.Driver, driver); err == nil {
			t.Error("missing interface passed validation")
		}
		if _, err := sandbox.NewRegistry([]sandbox.Registration{{Descriptor: d.desc, Driver: driver}}); err == nil {
			t.Error("missing interface passed registration")
		}
	}
	check(withoutStop)
	d.desc.SupportsEphemeral = true
	check(withoutOptional)
	d.desc.SupportsEphemeral = false
	d.desc.Hibernate, d.caps.Hibernate = provider.HibernateStop, provider.HibernateStop
	check(withoutOptional)
}

func TestRegistryRejectsTypedNil(t *testing.T) {
	desc, _ := domain.LookupSandboxDriverDescriptor(domain.SandboxDriverOpenSandbox)
	var d *opensandbox.Driver
	if err := sandbox.ValidateDriver(desc.Driver, d); err == nil {
		t.Error("typed nil passed driver validation")
	}
	if _, err := sandbox.NewRegistry([]sandbox.Registration{{Descriptor: desc, Driver: d}}); err == nil {
		t.Error("typed nil registered")
	}
}

func TestRegistryEgressToggle(t *testing.T) {
	for _, driver := range []interface {
		sandbox.Driver
		sandbox.DescriptorProvider
	}{
		&e2b.Driver{}, &e2b.Driver{PlatformEgress: true},
		&vercel.Driver{}, &vercel.Driver{PlatformEgress: true},
		&cubesandbox.Driver{}, &space.Driver{}, &opensandbox.Driver{}, &daytona.Driver{},
	} {
		desc := driver.Descriptor()
		registry, err := sandbox.NewRegistry([]sandbox.Registration{{Descriptor: desc, Driver: driver}})
		if err != nil {
			t.Fatalf("%s: %v", desc.Driver, err)
		}
		applier, ok := driver.(sandbox.EgressApplier)
		enabled := ok && applier.PlatformEgressEnabled()
		if slices.Contains(desc.DefaultEgressModes, provider.EgressPlatform) != ok || slices.Contains(sandbox.EgressModes(driver), provider.EgressPlatform) != enabled {
			t.Errorf("%s: invalid static or active egress modes", desc.Driver)
		}
		router := &sandbox.Router{}
		if err := router.SetRegistry(registry); err != nil {
			t.Fatal(err)
		}
		caps := router.CapabilitiesOf(sandbox.Target{Driver: desc.Driver, EgressMode: provider.EgressPlatform})
		if (caps.Egress == provider.EgressPlatform) != enabled || !enabled && caps.Egress != provider.EgressTunnel {
			t.Errorf("%s: unexpected egress %q", desc.Driver, caps.Egress)
		}
	}
}

func TestRegistryFrozenCapabilities(t *testing.T) {
	base := &acmeV2Driver{Driver: &opensandbox.Driver{}}
	d := &registryDriver{Driver: base.Driver, desc: base.Descriptor(), caps: base.Capabilities()}
	d.desc.SupportsPortPreview, d.desc.DefaultCustomImage = false, false
	d.caps.PortPreview, d.caps.CustomImage = false, false
	d.desc.DefaultMaxRun, d.caps.MaxRun = time.Hour, time.Hour
	registry, err := sandbox.NewRegistry([]sandbox.Registration{{Descriptor: d.desc, Driver: d}})
	if err != nil {
		t.Fatal(err)
	}
	target := sandbox.Target{Driver: d.desc.Driver, ID: "target"}
	router := &sandbox.Router{Lookup: func(context.Context, string, string) (sandbox.Target, error) {
		return target, nil
	}}
	if err := router.SetRegistry(registry); err != nil {
		t.Fatal(err)
	}
	want := d.caps
	d.desc.SupportsPortPreview, d.desc.DefaultCustomImage, d.desc.SupportsEphemeral = true, true, true
	d.desc.SupportsFork, d.desc.SupportsWarmPool, d.desc.SupportsExec = true, true, true
	d.desc.DefaultMaxRun = 0
	d.caps.PortPreview, d.caps.CustomImage, d.caps.Ephemeral = true, true, true
	d.caps.Fork, d.caps.WarmPool, d.caps.Exec = true, true, true
	for _, duration := range []time.Duration{0, 2 * time.Hour, time.Hour, time.Minute} {
		d.caps.MaxRun = duration
		want.MaxRun = time.Hour
		if duration > 0 && duration < time.Hour {
			want.MaxRun = duration
		}
		if got := router.CapabilitiesOf(target); !reflect.DeepEqual(got, want) {
			t.Errorf("target capabilities at %v = %+v, want %+v", duration, got, want)
		}
		got, err := router.CapabilitiesFor(t.Context(), provider.Instance{TargetID: target.ID})
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("instance capabilities at %v = %+v, %v, want %+v", duration, got, err, want)
		}
	}
}

func TestRegistryRuntimeReductions(t *testing.T) {
	base := &acmeV2Driver{Driver: &opensandbox.Driver{}}
	d := &registryDriver{Driver: base.Driver, desc: base.Descriptor(), caps: base.Capabilities()}
	d.desc.SupportsFork, d.desc.SupportsEphemeral, d.desc.SupportsWarmPool, d.desc.SupportsExec = true, true, true, true
	registry, err := sandbox.NewRegistry([]sandbox.Registration{{Descriptor: d.desc, Driver: d}})
	if err != nil {
		t.Fatal(err)
	}
	router := &sandbox.Router{}
	if err := router.SetRegistry(registry); err != nil {
		t.Fatal(err)
	}
	target := sandbox.Target{Driver: d.desc.Driver}
	if got := router.CapabilitiesOf(target); !reflect.DeepEqual(got, d.caps) {
		t.Fatalf("runtime reductions lost: %+v", got)
	}
	target.Settings.CustomImagesOff = true
	d.caps.PortPreview = false
	if got := router.CapabilitiesOf(target); got.PortPreview || got.CustomImage {
		t.Fatalf("runtime or target restrictions lost: %+v", got)
	}
}

func TestRegistryRuntimeIncompatibleModes(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*provider.Capabilities, *sandbox.Target)
	}{
		{"user isolation", func(c *provider.Capabilities, _ *sandbox.Target) { c.UserIsolation = false }},
		{"persistence", func(c *provider.Capabilities, _ *sandbox.Target) { c.Persistence = provider.PersistenceSnapshot }},
		{"hibernation", func(c *provider.Capabilities, _ *sandbox.Target) { c.Hibernate = provider.HibernateStop }},
		{"hosting", func(c *provider.Capabilities, _ *sandbox.Target) { c.Hosting = provider.HostingSaaS }},
		{"target hosting", func(_ *provider.Capabilities, t *sandbox.Target) { t.Hosting = provider.HostingSaaS }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := &acmeV2Driver{Driver: &opensandbox.Driver{}}
			d := &registryDriver{Driver: base.Driver, desc: base.Descriptor(), caps: base.Capabilities()}
			registry, err := sandbox.NewRegistry([]sandbox.Registration{{Descriptor: d.desc, Driver: d}})
			if err != nil {
				t.Fatal(err)
			}
			target := sandbox.Target{Driver: d.desc.Driver, ID: "target"}
			router := &sandbox.Router{Lookup: func(context.Context, string, string) (sandbox.Target, error) {
				return target, nil
			}}
			if err := router.SetRegistry(registry); err != nil {
				t.Fatal(err)
			}
			tc.change(&d.caps, &target)
			if got := router.CapabilitiesOf(target); !reflect.DeepEqual(got, provider.Capabilities{}) {
				t.Errorf("incompatible capabilities reported: %+v", got)
			}
			if _, err := router.CapabilitiesFor(t.Context(), provider.Instance{TargetID: target.ID}); err == nil {
				t.Error("incompatible driver accepted")
			}
		})
	}
}

func TestRegistryTrackCapabilitiesResolution(t *testing.T) {
	cases := []struct {
		name              string
		driverKey         string
		track             domain.RuntimeTrack
		userIsolation     bool
		runtimeBadUserIso bool
	}{
		{
			name:              "track_1_preserves_capabilities",
			driverKey:         "track1-drv",
			track:             domain.RuntimeTrack1,
			userIsolation:     true,
			runtimeBadUserIso: false,
		},
		{
			name:              "track_2a_preserves_capabilities",
			driverKey:         "track2a-drv",
			track:             domain.RuntimeTrack2A,
			userIsolation:     true,
			runtimeBadUserIso: false,
		},
		{
			name:              "track_2b_preserves_capabilities",
			driverKey:         "track2b-drv",
			track:             domain.RuntimeTrack2B,
			userIsolation:     false,
			runtimeBadUserIso: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			base := &acmeV2Driver{Driver: &opensandbox.Driver{}}
			d := &registryDriver{Driver: base.Driver, desc: base.Descriptor(), caps: base.Capabilities()}
			d.desc.Driver = tc.driverKey
			d.desc.RuntimeTrack = tc.track
			d.desc.UserIsolation = tc.userIsolation
			d.caps.UserIsolation = tc.userIsolation
			d.desc.DefaultMaxRun = 2 * time.Hour
			d.caps.MaxRun = time.Hour

			registry, err := sandbox.NewRegistry([]sandbox.Registration{{Descriptor: d.desc, Driver: d}})
			if err != nil {
				t.Fatalf("NewRegistry(%s): %v", tc.driverKey, err)
			}
			reg, ok := registry.Lookup(tc.driverKey)
			if !ok {
				t.Fatalf("Lookup(%s) returned false", tc.driverKey)
			}
			target := sandbox.Target{Driver: tc.driverKey, ID: "tgt-" + tc.driverKey}
			want := d.caps
			if got := reg.CapabilitiesFor(target); !reflect.DeepEqual(got, want) {
				t.Fatalf("Registration.CapabilitiesFor(%s) = %+v, want %+v", tc.driverKey, got, want)
			}

			router := &sandbox.Router{Lookup: func(context.Context, string, string) (sandbox.Target, error) {
				return target, nil
			}}
			if err := router.SetRegistry(registry); err != nil {
				t.Fatal(err)
			}
			if got := router.CapabilitiesOf(target); !reflect.DeepEqual(got, want) {
				t.Fatalf("Router.CapabilitiesOf(%s) = %+v, want %+v", tc.driverKey, got, want)
			}
			got, err := router.CapabilitiesFor(t.Context(), provider.Instance{TargetID: target.ID})
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("Router.CapabilitiesFor(%s) = (%+v, %v), want (%+v, nil)", tc.driverKey, got, err, want)
			}

			d.caps.UserIsolation = tc.runtimeBadUserIso
			if got := reg.CapabilitiesFor(target); !reflect.DeepEqual(got, provider.Capabilities{}) {
				t.Fatalf("Registration.CapabilitiesFor(%s) with flipped UserIsolation=%v = %+v, want zero", tc.driverKey, tc.runtimeBadUserIso, got)
			}
			if got := router.CapabilitiesOf(target); !reflect.DeepEqual(got, provider.Capabilities{}) {
				t.Fatalf("Router.CapabilitiesOf(%s) with flipped UserIsolation=%v = %+v, want zero", tc.driverKey, tc.runtimeBadUserIso, got)
			}
			if _, err := router.CapabilitiesFor(t.Context(), provider.Instance{TargetID: target.ID}); err == nil {
				t.Fatalf("Router.CapabilitiesFor(%s) accepted flipped UserIsolation=%v", tc.driverKey, tc.runtimeBadUserIso)
			}
		})
	}

	t.Run("track_2b_with_user_isolation_true_rejected_at_registration", func(t *testing.T) {
		base := &acmeV2Driver{Driver: &opensandbox.Driver{}}
		d := &registryDriver{Driver: base.Driver, desc: base.Descriptor(), caps: base.Capabilities()}
		d.desc.Driver = "track2b-bad"
		d.desc.RuntimeTrack = domain.RuntimeTrack2B
		d.desc.UserIsolation = true
		d.caps.UserIsolation = true
		if _, err := sandbox.NewRegistry([]sandbox.Registration{{Descriptor: d.desc, Driver: d}}); err == nil {
			t.Fatal("Track 2B driver with UserIsolation=true was accepted")
		}
	})
}
