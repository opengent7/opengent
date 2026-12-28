package providertest

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"reflect"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
)

func ValidateSandboxDriverContract(driverName string, d sandbox.Driver) error {
	if err := sandbox.ValidateDriver(driverName, d); err != nil {
		return err
	}
	dp, ok := d.(sandbox.DescriptorProvider)
	if !ok {
		return fmt.Errorf("sandbox driver %q does not implement sandbox.DescriptorProvider", driverName)
	}
	desc := dp.Descriptor()
	if want, found := domain.LookupSandboxDriverDescriptor(driverName); found {
		if !reflect.DeepEqual(desc, want) {
			return fmt.Errorf("sandbox driver %q Descriptor() = %+v, want %+v", driverName, desc, want)
		}
	} else if _, inCatalog := domain.LookupDriverCatalogEntry(driverName); inCatalog {
		if desc.Driver != driverName {
			return fmt.Errorf("sandbox driver %q Descriptor().Driver = %q", driverName, desc.Driver)
		}
		if _, err := sandbox.NewRegistry([]sandbox.Registration{{Descriptor: desc, Driver: d}}); err != nil {
			return fmt.Errorf("sandbox extension driver %q registry validation failed: %w", driverName, err)
		}
	} else {
		return fmt.Errorf("sandbox driver %q is not registered in domain.LookupSandboxDriverDescriptor or driver catalog", driverName)
	}
	if _, ok := d.(sandbox.StopStateInspector); !ok {
		return fmt.Errorf("sandbox driver %q does not implement sandbox.StopStateInspector", driverName)
	}
	caps := d.Capabilities()
	if caps.Ephemeral {
		if _, ok := d.(sandbox.EphemeralAbsenceVerifier); !ok {
			return fmt.Errorf("sandbox driver %q declares Ephemeral=true without sandbox.EphemeralAbsenceVerifier", driverName)
		}
	}
	if caps.Hibernate == provider.HibernateStop {
		if _, ok := d.(sandbox.TokenDeliverer); !ok {
			return fmt.Errorf("sandbox driver %q declares Hibernate=stop without sandbox.TokenDeliverer", driverName)
		}
	}
	return nil
}

func CheckSandboxDriverContract(t *testing.T, driverName string, d sandbox.Driver, target sandbox.Target) {
	t.Helper()
	if err := ValidateSandboxDriverContract(driverName, d); err != nil {
		t.Fatal(err)
	}
	if _, isDeliverer := d.(sandbox.TokenDeliverer); isDeliverer {
		CheckEnsureStripsTokenEnv(t, driverName, d.Capabilities(), target)
	}
}

type tokenStripProbeDriver struct {
	caps      provider.Capabilities
	ensureEnv map[string]string
	delivered string
}

func (p *tokenStripProbeDriver) Capabilities() provider.Capabilities { return p.caps }
func (p *tokenStripProbeDriver) Check(context.Context, sandbox.Target) provider.SandboxCheck {
	return provider.SandboxCheck{Reachable: true, Authorized: true}
}

func (p *tokenStripProbeDriver) Ensure(_ context.Context, _ sandbox.Target, r provider.EnsureRequest) error {
	p.ensureEnv = maps.Clone(r.Env)
	return nil
}

func (p *tokenStripProbeDriver) Stop(context.Context, sandbox.Target, provider.StopRequest) error {
	return nil
}

func (p *tokenStripProbeDriver) Delete(context.Context, sandbox.Target, provider.DeleteRequest) error {
	return nil
}

func (p *tokenStripProbeDriver) DeliverToken(_ context.Context, _ sandbox.Target, _ provider.Instance, token string) error {
	p.delivered = token
	return nil
}

func CheckEnsureStripsTokenEnv(t *testing.T, driverName string, caps provider.Capabilities, target sandbox.Target) {
	t.Helper()
	probe := &tokenStripProbeDriver{caps: caps}
	results := make(chan error, 1)
	tgt := target
	if tgt.ID == "" {
		tgt.ID = "tgt_probe"
	}
	tgt.Driver = driverName
	tgt.EgressMode = provider.EgressTunnel
	router := &sandbox.Router{
		Drivers: map[string]sandbox.Driver{driverName: probe},
		Lookup:  func(context.Context, string, string) (sandbox.Target, error) { return tgt, nil },
		Report: func(_ context.Context, _ string, err error) error {
			results <- err
			return nil
		},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	req := provider.EnsureRequest{
		AttemptID: "op_token_strip.1",
		Instance:  provider.Instance{ID: "ins_probe", TenantID: "tnt_probe", TargetID: tgt.ID},
		Env: map[string]string{
			sandbox.TokenEnv:       "ogi_probe_bootstrap_secret",
			"OPENGENT_INSTANCE_ID": "ins_probe",
		},
	}
	if err := router.Ensure(context.Background(), req); err != nil {
		t.Fatalf("router.Ensure: %v", err)
	}
	select {
	case err := <-results:
		if err != nil {
			t.Fatalf("router.Ensure reported error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for router.Ensure result")
	}
	if _, leaked := probe.ensureEnv[sandbox.TokenEnv]; leaked {
		t.Fatalf("driver %s received %s in Ensure env; Router must strip it before Ensure", driverName, sandbox.TokenEnv)
	}
	if probe.ensureEnv["OPENGENT_INSTANCE_ID"] != "ins_probe" {
		t.Fatalf("non-token env was lost during stripping: %v", probe.ensureEnv)
	}
	if probe.delivered != "ogi_probe_bootstrap_secret" {
		t.Fatalf("DeliverToken received %q, want original token", probe.delivered)
	}
	if req.Env[sandbox.TokenEnv] != "ogi_probe_bootstrap_secret" {
		t.Fatalf("caller req.Env was mutated")
	}
}
