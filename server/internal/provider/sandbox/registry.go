package sandbox

import (
	"errors"
	"fmt"
	"reflect"
	"slices"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/provider"
)

type Registration struct {
	Descriptor domain.SandboxDriverDescriptor
	Driver     Driver
}

func (r Registration) CapabilitiesFor(t Target) provider.Capabilities {
	if driverIsNil(r.Driver) {
		return provider.Capabilities{}
	}
	return r.capabilitiesForTrusted(t)
}

func (r Registration) capabilitiesForTrusted(t Target) provider.Capabilities {
	caps := CapabilitiesFor(r.Driver, t)
	desc := r.Descriptor
	if desc.Driver == "" {
		return caps
	}
	wantUserIsolation := desc.RuntimeTrack != domain.RuntimeTrack2B
	if _, declared := r.Driver.(DescriptorProvider); declared &&
		(!slices.Contains(desc.Hostings, caps.Hosting) || !slices.Contains(desc.DefaultEgressModes, caps.Egress) ||
			caps.Persistence != desc.Persistence || caps.Hibernate != desc.Hibernate ||
			desc.UserIsolation != wantUserIsolation || caps.UserIsolation != wantUserIsolation) {
		return provider.Capabilities{}
	}
	caps.Ephemeral = caps.Ephemeral && desc.SupportsEphemeral
	caps.Fork = caps.Fork && desc.SupportsFork
	caps.WarmPool = caps.WarmPool && desc.SupportsWarmPool
	caps.Exec = caps.Exec && desc.SupportsExec
	caps.PortPreview = caps.PortPreview && desc.SupportsPortPreview
	caps.CustomImage = caps.CustomImage && desc.DefaultCustomImage
	if desc.DefaultMaxRun > 0 && (caps.MaxRun <= 0 || caps.MaxRun > desc.DefaultMaxRun) {
		caps.MaxRun = desc.DefaultMaxRun
	}
	return caps
}

type Registry struct {
	entries map[string]Registration
}

func NewRegistry(registrations []Registration) (*Registry, error) {
	entries := make(map[string]Registration, len(registrations))
	for _, registration := range registrations {
		desc, driver := registration.Descriptor, registration.Driver
		if !domain.ValidSandboxDriverKey(desc.Driver) {
			return nil, fmt.Errorf("invalid sandbox driver key %q", desc.Driver)
		}
		if _, exists := entries[desc.Driver]; exists {
			return nil, fmt.Errorf("sandbox driver %q is registered more than once", desc.Driver)
		}
		if err := validateRegistration(desc, driver); err != nil {
			return nil, err
		}
		entries[desc.Driver] = Registration{Descriptor: desc.Clone(), Driver: driver}
	}
	return &Registry{entries: entries}, nil
}

func driverIsNil(d Driver) bool {
	v := reflect.ValueOf(d)
	switch v.Kind() {
	case reflect.Invalid:
		return true
	case reflect.Chan, reflect.Func, reflect.Map, reflect.Pointer, reflect.Slice:
		return v.IsNil()
	default:
		return false
	}
}

func validateRegistration(desc domain.SandboxDriverDescriptor, driver Driver) error {
	if driverIsNil(driver) {
		return fmt.Errorf("sandbox driver %q is nil", desc.Driver)
	}
	dp, ok := driver.(DescriptorProvider)
	if !ok || !reflect.DeepEqual(dp.Descriptor(), desc) {
		return fmt.Errorf("sandbox driver %q must provide its trusted descriptor", desc.Driver)
	}
	return validateDescriptor(desc, driver, driver.Capabilities())
}

func validateDescriptor(desc domain.SandboxDriverDescriptor, driver Driver, caps provider.Capabilities) error {
	name := desc.Driver
	if !domain.ValidSandboxDriverKey(name) {
		return fmt.Errorf("invalid sandbox driver key %q", name)
	}
	if trusted, builtin := domain.LookupSandboxDriverDescriptor(name); builtin && !reflect.DeepEqual(trusted, desc) {
		return fmt.Errorf("sandbox driver %q cannot override a built-in descriptor", name)
	}
	if _, ok := driver.(StopStateInspector); !ok {
		return fmt.Errorf("sandbox driver %q must implement StopStateInspector", name)
	}
	if err := domain.ValidateSandboxOptionSpecs(desc); err != nil {
		return fmt.Errorf("sandbox driver %q: %w", name, err)
	}
	if err := validateDriverModes(desc, driver, caps); err != nil {
		return err
	}
	if err := validateDriverCapabilities(desc, caps); err != nil {
		return err
	}
	if _, ok := driver.(EphemeralAbsenceVerifier); desc.SupportsEphemeral && !ok {
		return fmt.Errorf("sandbox driver %q declares ephemeral support without absence verification", name)
	}
	_, isDeliverer := driver.(TokenDeliverer)
	_, isEnsureToken := driver.(EnsureTokenDriver)
	if desc.Hibernate == provider.HibernateStop && !isDeliverer && !isEnsureToken {
		return fmt.Errorf("sandbox driver %q declares stop hibernation without token delivery", name)
	}
	_, prepares := driver.(TemplatePreparer)
	_, removes := driver.(TemplateRemover)
	if desc.SupportsTemplates && (!prepares || !removes) {
		return fmt.Errorf("sandbox driver %q must prepare and remove templates", name)
	}
	if _, ok := driver.(ShapeFitter); desc.SupportsResourceShape && !ok {
		return fmt.Errorf("sandbox driver %q cannot enforce its declared resource shape", name)
	}
	if _, ok := driver.(RunLimiter); desc.SupportsSessionCap && !ok {
		return fmt.Errorf("sandbox driver %q cannot enforce its declared session cap", name)
	}
	return nil
}

func validateDriverModes(desc domain.SandboxDriverDescriptor, driver Driver, caps provider.Capabilities) error {
	for i, hosting := range desc.Hostings {
		if (hosting != domain.SandboxSelfHosted && hosting != domain.SandboxSaaS) || slices.Contains(desc.Hostings[:i], hosting) {
			return fmt.Errorf("sandbox driver %q has invalid or duplicate hosting %q", desc.Driver, hosting)
		}
	}
	if !slices.Contains(desc.Hostings, caps.Hosting) {
		return fmt.Errorf("sandbox driver %q must declare its hosting %q", desc.Driver, caps.Hosting)
	}
	if (desc.AllowsClusterEgress || desc.PrivateHTTPAllowed) && !slices.Contains(desc.Hostings, domain.SandboxSelfHosted) {
		return fmt.Errorf("sandbox driver %q requires self-hosting for cluster egress or private HTTP", desc.Driver)
	}
	for i, mode := range desc.DefaultEgressModes {
		if domain.ValidateSandboxEgressMode(mode) != nil || slices.Contains(desc.DefaultEgressModes[:i], mode) {
			return fmt.Errorf("sandbox driver %q has invalid or duplicate egress mode %q", desc.Driver, mode)
		}
	}
	_, applier := driver.(EgressApplier)
	if caps.Egress != provider.EgressTunnel || !slices.Contains(desc.DefaultEgressModes, provider.EgressTunnel) ||
		slices.Contains(desc.DefaultEgressModes, provider.EgressPlatform) != applier {
		return fmt.Errorf("sandbox driver %q has incompatible egress modes", desc.Driver)
	}
	return nil
}

func validateDriverCapabilities(desc domain.SandboxDriverDescriptor, caps provider.Capabilities) error {
	if caps.Nodes || caps.Access != provider.AccessInstanceTunnel || caps.Isolation != provider.IsolationProviderManaged {
		return fmt.Errorf("sandbox driver %q must use provider-managed isolation and an instance tunnel", desc.Driver)
	}
	if desc.RuntimeTrack == domain.RuntimeTrack2B {
		if desc.UserIsolation || caps.UserIsolation {
			return fmt.Errorf("sandbox driver %q is Track 2B and must set UserIsolation=false", desc.Driver)
		}
	} else if !desc.UserIsolation || !caps.UserIsolation {
		return fmt.Errorf("sandbox driver %q must isolate users unless declared Track 2B", desc.Driver)
	}
	if desc.ExternalOfflineExport || caps.ExternalOfflineExport {
		return fmt.Errorf("sandbox driver %q cannot enable ExternalOfflineExport in Phase 1", desc.Driver)
	}
	if caps.Persistence != desc.Persistence || (caps.Persistence != provider.PersistenceDisk && caps.Persistence != provider.PersistenceSnapshot && caps.Persistence != provider.PersistencePause) {
		return fmt.Errorf("sandbox driver %q has incompatible persistence", desc.Driver)
	}
	if caps.Hibernate != desc.Hibernate || (caps.Hibernate != provider.HibernateStop && caps.Hibernate != provider.HibernatePause) {
		return fmt.Errorf("sandbox driver %q has incompatible hibernation", desc.Driver)
	}
	if caps.MaxRun < 0 || desc.DefaultMaxRun < 0 || (desc.DefaultMaxRun > 0 && (caps.MaxRun == 0 || caps.MaxRun > desc.DefaultMaxRun)) {
		return fmt.Errorf("sandbox driver %q has incompatible runtime limits", desc.Driver)
	}
	if caps.Ephemeral && !desc.SupportsEphemeral || caps.Fork && !desc.SupportsFork ||
		caps.WarmPool && !desc.SupportsWarmPool || caps.Exec && !desc.SupportsExec ||
		caps.PortPreview && !desc.SupportsPortPreview || caps.CustomImage && !desc.DefaultCustomImage {
		return fmt.Errorf("sandbox driver %q runtime capabilities exceed its trusted descriptor", desc.Driver)
	}
	return nil
}

func (r *Registry) lookupEntry(key string) (Registration, bool) {
	if r == nil {
		return Registration{}, false
	}
	registration, ok := r.entries[key]
	return registration, ok
}

func (r *Registry) Lookup(key string) (Registration, bool) {
	registration, ok := r.lookupEntry(key)
	if !ok {
		return Registration{}, false
	}
	registration.Descriptor = registration.Descriptor.Clone()
	return registration, true
}

func (r *Registry) Keys() []string {
	if r == nil {
		return nil
	}
	keys := make([]string, 0, len(r.entries))
	for key := range r.entries {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

var ErrEmptyRegistry = errors.New("sandbox registry is empty")

func (r *Registry) Validate() error {
	if r == nil || len(r.entries) == 0 {
		return ErrEmptyRegistry
	}
	for key, registration := range r.entries {
		if key != registration.Descriptor.Driver || driverIsNil(registration.Driver) {
			return errors.New("sandbox registry contains an invalid entry")
		}
	}
	return nil
}
