package sandbox_test

import (
	"slices"
	"testing"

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

func TestRegisteredSandboxDriverDescriptorsMatchDomainCatalog(t *testing.T) {
	registered := map[string]sandbox.Driver{
		domain.SandboxDriverOpenSandbox: &opensandbox.Driver{},
		domain.SandboxDriverE2B:         &e2b.Driver{},
		domain.SandboxDriverCubeSandbox: &cubesandbox.Driver{},
		domain.SandboxDriverSpace:       &space.Driver{},
		domain.SandboxDriverDaytona:     &daytona.Driver{},
		domain.SandboxDriverVercel:      &vercel.Driver{},
	}

	catalog := domain.AllSandboxDriverDescriptors()
	if len(catalog) != len(registered) {
		t.Fatalf("domain sandbox driver descriptor count = %d, want %d registered drivers", len(catalog), len(registered))
	}

	router := &sandbox.Router{}
	for _, cat := range catalog {
		d, ok := registered[cat.Driver]
		if !ok {
			t.Fatalf("domain catalog declares driver %q with no registered implementation", cat.Driver)
		}
		if err := router.Register(cat.Driver, d); err != nil {
			t.Fatalf("Router.Register(%q): %v", cat.Driver, err)
		}
		dp, ok := d.(sandbox.DescriptorProvider)
		if !ok {
			t.Fatalf("driver %q must implement sandbox.DescriptorProvider", cat.Driver)
		}
		if _, ok := d.(sandbox.StopStateInspector); !ok {
			t.Fatalf("driver %q must implement sandbox.StopStateInspector", cat.Driver)
		}
		desc := dp.Descriptor()
		if desc.Driver != cat.Driver ||
			desc.DisplayName != cat.DisplayName ||
			desc.SupportsEphemeral != cat.SupportsEphemeral ||
			desc.DefaultCustomImage != cat.DefaultCustomImage ||
			desc.AllowsClusterEgress != cat.AllowsClusterEgress ||
			desc.Hibernate != cat.Hibernate ||
			desc.Persistence != cat.Persistence ||
			!slices.Equal(desc.Hostings, cat.Hostings) ||
			!slices.Equal(desc.DefaultEgressModes, cat.DefaultEgressModes) {
			t.Fatalf("driver %q descriptor %+v disagrees with domain catalog %+v", cat.Driver, desc, cat)
		}
		caps := d.Capabilities()
		if caps.Ephemeral != desc.SupportsEphemeral {
			t.Fatalf("driver %q caps.Ephemeral=%t != descriptor.SupportsEphemeral=%t", cat.Driver, caps.Ephemeral, desc.SupportsEphemeral)
		}
		if caps.Ephemeral {
			if _, ok := d.(sandbox.EphemeralAbsenceVerifier); !ok {
				t.Fatalf("driver %q declares Ephemeral=true without implementing EphemeralAbsenceVerifier", cat.Driver)
			}
		}
		if caps.Hibernate == provider.HibernateStop {
			if _, ok := d.(sandbox.TokenDeliverer); !ok {
				t.Fatalf("driver %q declares Hibernate=stop without implementing TokenDeliverer", cat.Driver)
			}
		}
	}
	if err := router.ValidateDrivers(); err != nil {
		t.Fatalf("Router.ValidateDrivers() failed: %v", err)
	}
}
