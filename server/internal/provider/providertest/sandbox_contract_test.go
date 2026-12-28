package providertest_test

import (
	"context"
	"testing"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/providertest"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/computesdk"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/cubesandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/daytona"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/e2b"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/nativesandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/opensandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/space"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/vercel"
)

func TestAllRegisteredSandboxDriversSatisfyContract(t *testing.T) {
	cases := []struct {
		name   string
		driver sandbox.Driver
	}{
		{domain.SandboxDriverOpenSandbox, &opensandbox.Driver{}},
		{domain.SandboxDriverE2B, &e2b.Driver{}},
		{domain.SandboxDriverCubeSandbox, &cubesandbox.Driver{}},
		{domain.SandboxDriverSpace, &space.Driver{}},
		{domain.SandboxDriverDaytona, &daytona.Driver{}},
		{domain.SandboxDriverVercel, &vercel.Driver{}},
		{domain.SandboxDriverComputeSDK, &computesdk.Driver{}},
	}
	for _, reg := range nativesandbox.Registrations(nil, nil) {
		cases = append(cases, struct {
			name   string
			driver sandbox.Driver
		}{reg.Descriptor.Driver, reg.Driver})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			providertest.CheckSandboxDriverContract(t, tc.name, tc.driver, sandbox.Target{Driver: tc.name})
		})
	}
}

type bareStubDriver struct {
	caps provider.Capabilities
}

func (d bareStubDriver) Capabilities() provider.Capabilities { return d.caps }

func (d bareStubDriver) Check(context.Context, sandbox.Target) provider.SandboxCheck {
	return provider.SandboxCheck{}
}

func (d bareStubDriver) Ensure(context.Context, sandbox.Target, provider.EnsureRequest) error {
	return nil
}

func (d bareStubDriver) Stop(context.Context, sandbox.Target, provider.StopRequest) error { return nil }

func (d bareStubDriver) Delete(context.Context, sandbox.Target, provider.DeleteRequest) error {
	return nil
}

type descriptorOnlyDriver struct {
	bareStubDriver
	desc domain.SandboxDriverDescriptor
}

func (d descriptorOnlyDriver) Descriptor() domain.SandboxDriverDescriptor { return d.desc }

func TestValidateSandboxDriverContractRejectsMissingInterfaces(t *testing.T) {
	if err := providertest.ValidateSandboxDriverContract("e2b", bareStubDriver{caps: provider.Capabilities{Ephemeral: true}}); err == nil {
		t.Fatal("expected Ephemeral driver without EphemeralAbsenceVerifier to fail")
	}
	if err := providertest.ValidateSandboxDriverContract("daytona", bareStubDriver{caps: provider.Capabilities{Hibernate: provider.HibernateStop}}); err == nil {
		t.Fatal("expected Hibernate=stop driver without TokenDeliverer to fail")
	}
	if err := providertest.ValidateSandboxDriverContract("opensandbox", bareStubDriver{}); err == nil {
		t.Fatal("expected driver without DescriptorProvider to fail")
	}
	desc, _ := domain.LookupSandboxDriverDescriptor(domain.SandboxDriverOpenSandbox)
	if err := providertest.ValidateSandboxDriverContract(domain.SandboxDriverOpenSandbox, descriptorOnlyDriver{desc: desc}); err == nil {
		t.Fatal("expected driver without StopStateInspector to fail")
	}
}
