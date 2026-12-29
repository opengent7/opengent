package computesdk

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"strings"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/restclient"
)

const (
	DefaultEndpoint   = "https://api.computesdk.com"
	OptionSubProvider = "sub_provider"
)

var ErrSandboxMissing = errors.New("computesdk sandbox missing")

type Driver struct {
	HTTP       *http.Client
	Production bool
	Quarantine func(ctx context.Context) ([]string, error)
	stopGate   sandbox.AttemptGate
}

var (
	_ sandbox.Driver                    = (*Driver)(nil)
	_ sandbox.DescriptorProvider        = (*Driver)(nil)
	_ sandbox.StopStateInspector        = (*Driver)(nil)
	_ sandbox.TokenDeliverer            = (*Driver)(nil)
	_ sandbox.EphemeralAbsenceVerifier  = (*Driver)(nil)
	_ sandbox.MigrationHandleDriver     = (*Driver)(nil)
	_ sandbox.HandleStateInspector      = (*Driver)(nil)
	_ sandbox.PlacementHandleDiscoverer = (*Driver)(nil)
)

func (*Driver) SupportsMigrationHandles() bool { return true }

func Descriptor() domain.SandboxDriverDescriptor {
	return domain.SandboxDriverDescriptor{
		Driver:              domain.SandboxDriverComputeSDK,
		DisplayName:         "ComputeSDK",
		Hostings:            []string{domain.SandboxSaaS},
		DefaultEgressModes:  []string{provider.EgressTunnel},
		RequiresPublicEntry: true,
		SaaSRequiresHTTPS:   true,
		SupportsEphemeral:   true,
		DefaultCustomImage:  true,
		Persistence:         provider.PersistenceDisk,
		Hibernate:           provider.HibernateStop,
		UserIsolation:       true,
		RuntimeTrack:        domain.RuntimeTrack1,
		OptionSpecs: []domain.SandboxDriverOptionSpec{
			{
				Key:        OptionSubProvider,
				Label:      "Sub-Provider",
				Storage:    domain.SandboxOptionStorageExtraOptions,
				Required:   true,
				Addressing: true,
				Format:     "identifier",
				MaxLength:  64,
			},
		},
	}
}

func Registration(httpClient *http.Client, production bool, quarantine func(ctx context.Context) ([]string, error)) sandbox.Registration {
	return sandbox.Registration{
		Descriptor: Descriptor(),
		Driver:     &Driver{HTTP: httpClient, Production: production, Quarantine: quarantine},
	}
}

func (d *Driver) Descriptor() domain.SandboxDriverDescriptor { return Descriptor() }

func (d *Driver) Capabilities() provider.Capabilities {
	return provider.Capabilities{
		Persistence:    provider.PersistenceDisk,
		Hibernate:      provider.HibernateStop,
		Access:         provider.AccessInstanceTunnel,
		Egress:         provider.EgressTunnel,
		Isolation:      provider.IsolationProviderManaged,
		Hosting:        domain.SandboxSaaS,
		UserIsolation:  true,
		CustomImage:    true,
		Ephemeral:      true,
		EgressProfiles: []string{"default", "hermetic"},
	}
}

func (d *Driver) rest() restclient.Client {
	return restclient.Client{
		Driver:          domain.SandboxDriverComputeSDK,
		DefaultEndpoint: DefaultEndpoint,
		ResourcePath:    "/v1/sandboxes",
		ResourceNoun:    "sandbox",
		ErrMissing:      ErrSandboxMissing,
		HTTP:            d.HTTP,
		Production:      d.Production,
		Quarantine:      d.Quarantine,
	}
}

func (d *Driver) subProviderForAdmission(ctx context.Context, t sandbox.Target) (string, error) {
	sub := strings.TrimSpace(t.ExtraOptions[OptionSubProvider])
	quarantined, err := restclient.LoadQuarantined(ctx, d.Quarantine)
	if err != nil {
		return "", err
	}
	if err := domain.RequireProductionSchedulable(domain.SandboxDriverComputeSDK, d.Production, quarantined); err != nil {
		return "", err
	}
	if err := domain.ValidateComputeSDKSubProvider(sub, d.Production, quarantined); err != nil {
		return "", err
	}
	return sub, nil
}

func (d *Driver) subProviderForTeardown(t sandbox.Target) (string, error) {
	sub := strings.TrimSpace(t.ExtraOptions[OptionSubProvider])
	if sub == "" {
		return "", fmt.Errorf("%w: sub_provider is required", domain.ErrComputeSDKSubProviderUnknown)
	}
	return sub, nil
}

func (d *Driver) Check(ctx context.Context, t sandbox.Target) provider.SandboxCheck {
	return d.rest().Check(ctx, t, func(ctx context.Context, t sandbox.Target) error {
		_, err := d.subProviderForAdmission(ctx, t)
		return err
	})
}

type createSandboxRequest struct {
	Name      string            `json:"name"`
	Image     string            `json:"image,omitempty"`
	Only      []string          `json:"only"`
	BYOK      string            `json:"byok"`
	Env       map[string]string `json:"env,omitempty"`
	Labels    map[string]string `json:"labels,omitempty"`
	Ephemeral bool              `json:"ephemeral,omitempty"`
	AttemptID string            `json:"attempt_id,omitempty"`
	FenceSeq  uint64            `json:"fence_seq,omitempty"`
}

func (d *Driver) Ensure(ctx context.Context, t sandbox.Target, r provider.EnsureRequest) error {
	sub, err := d.subProviderForAdmission(ctx, t)
	if err != nil {
		return err
	}
	_, err = d.rest().EnsureHandle(ctx, t, r, restclient.EnsureOptions{
		CreatePayload: func(_ context.Context, _ sandbox.Target, r provider.EnsureRequest) (any, []string, error) {
			env := maps.Clone(r.Env)
			delete(env, sandbox.TokenEnv)
			return createSandboxRequest{
				Name:      r.Instance.ID,
				Image:     r.Image,
				Only:      []string{sub},
				BYOK:      "off",
				Env:       env,
				Labels:    map[string]string{"opengent.instance": r.Instance.ID, "opengent.tenant": r.Instance.TenantID},
				Ephemeral: r.Instance.IsEphemeral(),
				AttemptID: r.AttemptID,
				FenceSeq:  r.FenceSeq,
			}, nil, nil
		},
	})
	return err
}

func (d *Driver) DeliverToken(ctx context.Context, t sandbox.Target, inst provider.Instance, token string) error {
	if _, err := d.subProviderForAdmission(ctx, t); err != nil {
		return restclient.RedactSecretsError(err, t.APIKey, token)
	}
	return d.rest().DeliverBootstrapToken(ctx, t, inst.ID, token)
}

func (d *Driver) Stop(ctx context.Context, t sandbox.Target, r provider.StopRequest) error {
	if _, err := d.subProviderForTeardown(t); err != nil {
		return err
	}
	return d.rest().Stop(ctx, t, r, &d.stopGate, restclient.StopOptions{})
}

func (d *Driver) Delete(ctx context.Context, t sandbox.Target, r provider.DeleteRequest) error {
	if _, err := d.subProviderForTeardown(t); err != nil {
		return err
	}
	return d.rest().Delete(ctx, t, r)
}

func (d *Driver) IsStopped(ctx context.Context, t sandbox.Target, inst provider.Instance) (stopped, known bool, err error) {
	if _, err := d.subProviderForTeardown(t); err != nil {
		return false, false, err
	}
	return d.rest().IsStopped(ctx, t, inst)
}

func (d *Driver) DiscoverHandle(ctx context.Context, t sandbox.Target, inst provider.Instance) (string, bool, error) {
	if _, err := d.subProviderForTeardown(t); err != nil {
		return "", false, err
	}
	return d.rest().DiscoverHandle(ctx, t, inst)
}

func (d *Driver) InspectHandleState(ctx context.Context, t sandbox.Target, inst provider.Instance, providerHandle string) (sandbox.HandleState, error) {
	if _, err := d.subProviderForTeardown(t); err != nil {
		return sandbox.HandleStateUnknown, err
	}
	return d.rest().InspectHandleState(ctx, t, inst, providerHandle)
}

func (d *Driver) VerifyEphemeralAbsent(ctx context.Context, t sandbox.Target, inst provider.Instance, providerHandle string) (bool, error) {
	if _, err := d.subProviderForTeardown(t); err != nil {
		return false, err
	}
	return d.rest().VerifyEphemeralAbsent(ctx, t, inst, providerHandle)
}
