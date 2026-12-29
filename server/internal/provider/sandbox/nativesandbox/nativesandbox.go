package nativesandbox

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"strings"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/restclient"
)

const (
	modalMaxRun     = 24 * time.Hour
	OptionAccountID = "account_id"
	OptionEnvID     = "environment_id"
)

var ErrSandboxMissing = errors.New("native sandbox missing")

type Profile struct {
	Descriptor        domain.SandboxDriverDescriptor
	DefaultEndpoint   string
	DrainBeforeStop   bool
	SuspendOnStop     bool
	SupportsKeepData  bool
	SupportsSessionOp bool
}

var nativeProfiles = []Profile{
	{
		Descriptor: domain.SandboxDriverDescriptor{
			Driver:              domain.SandboxDriverModal,
			DisplayName:         "Modal",
			Hostings:            []string{domain.SandboxSaaS},
			DefaultEgressModes:  []string{provider.EgressTunnel},
			RequiresPublicEntry: true,
			SaaSRequiresHTTPS:   true,
			SupportsSessionCap:  true,
			SupportsEphemeral:   true,
			DefaultCustomImage:  true,
			DefaultMaxRun:       modalMaxRun,
			Persistence:         provider.PersistenceSnapshot,
			Hibernate:           provider.HibernateStop,
			UserIsolation:       true,
			RuntimeTrack:        domain.RuntimeTrack1,
			OptionSpecs: []domain.SandboxDriverOptionSpec{
				{
					Key:       domain.SandboxOptionSessionCap,
					Label:     "Session Cap",
					Storage:   domain.SandboxOptionStorageOptions,
					Format:    "duration",
					MaxLength: 32,
				},
			},
		},
		DefaultEndpoint:   "https://api.modal.com",
		SupportsSessionOp: true,
	},
	{
		Descriptor: domain.SandboxDriverDescriptor{
			Driver:              domain.SandboxDriverCloudflare,
			DisplayName:         "Cloudflare Sandbox",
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
					Key:        OptionAccountID,
					Label:      "Account ID",
					Storage:    domain.SandboxOptionStorageExtraOptions,
					Required:   true,
					Addressing: true,
					Format:     "identifier",
					MaxLength:  64,
				},
			},
		},
		DefaultEndpoint:  "https://api.cloudflare.com/client/v4",
		SupportsKeepData: true,
	},
	{
		Descriptor: domain.SandboxDriverDescriptor{
			Driver:              domain.SandboxDriverSprites,
			DisplayName:         "Sprites",
			Hostings:            []string{domain.SandboxSaaS},
			DefaultEgressModes:  []string{provider.EgressTunnel},
			RequiresPublicEntry: true,
			SaaSRequiresHTTPS:   true,
			SupportsEphemeral:   true,
			DefaultCustomImage:  true,
			Persistence:         provider.PersistencePause,
			Hibernate:           provider.HibernatePause,
			UserIsolation:       true,
			RuntimeTrack:        domain.RuntimeTrack1,
		},
		DefaultEndpoint: "https://api.sprites.dev",
		DrainBeforeStop: true,
		SuspendOnStop:   true,
	},
	{
		Descriptor: domain.SandboxDriverDescriptor{
			Driver:              domain.SandboxDriverRailway,
			DisplayName:         "Railway",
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
					Key:        "project_id",
					Label:      "Project ID",
					Storage:    domain.SandboxOptionStorageOptions,
					Required:   true,
					Addressing: true,
					Format:     "identifier",
					MaxLength:  64,
				},
				{
					Key:        OptionEnvID,
					Label:      "Environment ID",
					Storage:    domain.SandboxOptionStorageExtraOptions,
					Addressing: true,
					Format:     "identifier",
					MaxLength:  64,
				},
			},
		},
		DefaultEndpoint:  "https://backboard.railway.com",
		SupportsKeepData: true,
	},
	{
		Descriptor: domain.SandboxDriverDescriptor{
			Driver:              domain.SandboxDriverInstabox,
			DisplayName:         "Instabox",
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
		},
		DefaultEndpoint: "https://api.instabox.dev",
	},
	{
		Descriptor: domain.SandboxDriverDescriptor{
			Driver:              domain.SandboxDriverAgent37,
			DisplayName:         "Agent37",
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
		},
		DefaultEndpoint: "https://api.agent37.com",
	},
	{
		Descriptor: domain.SandboxDriverDescriptor{
			Driver:             domain.SandboxDriverMicrosandbox,
			DisplayName:        "Microsandbox",
			Hostings:           []string{domain.SandboxSelfHosted, domain.SandboxSaaS},
			DefaultEgressModes: []string{provider.EgressTunnel},
			PrivateHTTPAllowed: true,
			SupportsEphemeral:  true,
			DefaultCustomImage: true,
			Persistence:        provider.PersistenceDisk,
			Hibernate:          provider.HibernateStop,
			UserIsolation:      true,
			RuntimeTrack:       domain.RuntimeTrack1,
		},
		DefaultEndpoint:  "https://api.microsandbox.dev",
		SupportsKeepData: true,
	},
	{
		Descriptor: domain.SandboxDriverDescriptor{
			Driver:              domain.SandboxDriverFreestyle,
			DisplayName:         "Freestyle",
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
		},
		DefaultEndpoint: "https://api.freestyle.sh",
	},
	{
		Descriptor: domain.SandboxDriverDescriptor{
			Driver:              domain.SandboxDriverBoat,
			DisplayName:         "Boat",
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
		},
		DefaultEndpoint: "https://api.boat.dev",
	},
	{
		Descriptor: domain.SandboxDriverDescriptor{
			Driver:              domain.SandboxDriverBoxd,
			DisplayName:         "Boxd",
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
		},
		DefaultEndpoint: "https://api.boxd.dev",
	},
	{
		Descriptor: domain.SandboxDriverDescriptor{
			Driver:              domain.SandboxDriverCubicle,
			DisplayName:         "Cubicle",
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
		},
		DefaultEndpoint: "https://api.cubicle.dev",
	},
}

var nativeProfilesByDriver map[string]Profile

func init() {
	nativeProfilesByDriver = make(map[string]Profile, len(nativeProfiles))
	for _, p := range nativeProfiles {
		nativeProfilesByDriver[p.Descriptor.Driver] = p
	}
}

func Profiles() []Profile {
	out := make([]Profile, len(nativeProfiles))
	for i, p := range nativeProfiles {
		p.Descriptor = p.Descriptor.Clone()
		out[i] = p
	}
	return out
}

func LookupProfile(driver string) (Profile, bool) {
	p, ok := nativeProfilesByDriver[driver]
	if !ok {
		return Profile{}, false
	}
	p.Descriptor = p.Descriptor.Clone()
	return p, true
}

type Driver struct {
	Profile        Profile
	SaaSHTTP       *http.Client
	SelfHostedHTTP *http.Client
	Production     bool
	Quarantine     func(ctx context.Context) ([]string, error)
	stopGate       sandbox.AttemptGate
}

type SessionCappedDriver struct {
	*Driver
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
	_ sandbox.MigrationHandleDriver     = (*SessionCappedDriver)(nil)
	_ sandbox.HandleStateInspector      = (*SessionCappedDriver)(nil)
	_ sandbox.PlacementHandleDiscoverer = (*SessionCappedDriver)(nil)
	_ sandbox.RunLimiter                = (*SessionCappedDriver)(nil)
)

func (*Driver) SupportsMigrationHandles() bool { return true }

func NewDriver(p Profile, saasHTTP, selfHostedHTTP *http.Client) sandbox.Driver {
	return NewDriverWithPolicy(p, saasHTTP, selfHostedHTTP, false, nil)
}

func NewDriverWithPolicy(
	p Profile,
	saasHTTP, selfHostedHTTP *http.Client,
	production bool,
	quarantine func(ctx context.Context) ([]string, error),
) sandbox.Driver {
	base := &Driver{
		Profile:        p,
		SaaSHTTP:       saasHTTP,
		SelfHostedHTTP: selfHostedHTTP,
		Production:     production,
		Quarantine:     quarantine,
	}
	if p.SupportsSessionOp {
		return &SessionCappedDriver{Driver: base}
	}
	return base
}

func Registrations(saasHTTP, selfHostedHTTP *http.Client) []sandbox.Registration {
	return RegistrationsWithPolicy(saasHTTP, selfHostedHTTP, false, nil)
}

func RegistrationsWithPolicy(
	saasHTTP, selfHostedHTTP *http.Client,
	production bool,
	quarantine func(ctx context.Context) ([]string, error),
) []sandbox.Registration {
	out := make([]sandbox.Registration, 0, len(nativeProfiles))
	for _, p := range nativeProfiles {
		p.Descriptor = p.Descriptor.Clone()
		out = append(out, sandbox.Registration{
			Descriptor: p.Descriptor,
			Driver:     NewDriverWithPolicy(p, saasHTTP, selfHostedHTTP, production, quarantine),
		})
	}
	return out
}

func (d *Driver) Descriptor() domain.SandboxDriverDescriptor {
	return d.Profile.Descriptor.Clone()
}

func (d *Driver) Capabilities() provider.Capabilities {
	desc := d.Profile.Descriptor
	hosting := domain.SandboxSaaS
	if len(desc.Hostings) > 0 {
		hosting = desc.Hostings[0]
	}
	return provider.Capabilities{
		Persistence:    desc.Persistence,
		Hibernate:      desc.Hibernate,
		Access:         provider.AccessInstanceTunnel,
		Egress:         provider.EgressTunnel,
		Isolation:      provider.IsolationProviderManaged,
		Hosting:        hosting,
		UserIsolation:  desc.UserIsolation,
		CustomImage:    desc.DefaultCustomImage,
		Ephemeral:      desc.SupportsEphemeral,
		MaxRun:         desc.DefaultMaxRun,
		EgressProfiles: []string{"default", "hermetic"},
	}
}

func (d *Driver) KeepsData() bool { return d.Profile.SupportsKeepData }

func (d *Driver) effectiveMaxRun(t sandbox.Target) time.Duration {
	limit := d.Profile.Descriptor.DefaultMaxRun
	if raw := strings.TrimSpace(t.Options[domain.SandboxOptionSessionCap]); raw != "" {
		if parsed, err := domain.ParseSandboxSessionCap(raw); err == nil && parsed > 0 {
			if limit == 0 || parsed < limit {
				return parsed
			}
		}
	}
	return limit
}

func (d *SessionCappedDriver) MaxRunFor(t sandbox.Target) time.Duration {
	return d.effectiveMaxRun(t)
}

func (d *Driver) rest() restclient.Client {
	return restclient.Client{
		Driver:           d.Profile.Descriptor.Driver,
		DefaultEndpoint:  d.Profile.DefaultEndpoint,
		ResourcePath:     "/v1/sandboxes",
		ResourceNoun:     "sandbox",
		ErrMissing:       ErrSandboxMissing,
		HTTP:             d.SaaSHTTP,
		SelfHostedHTTP:   d.SelfHostedHTTP,
		Production:       d.Production,
		Quarantine:       d.Quarantine,
		SupportsKeepData: d.Profile.SupportsKeepData,
	}
}

func (d *Driver) preCheck(ctx context.Context, t sandbox.Target) error {
	if err := d.rest().CheckAdmission(ctx); err != nil {
		return err
	}
	return restclient.ValidateTargetOptions(d.Profile.Descriptor, t)
}

func (d *Driver) Check(ctx context.Context, t sandbox.Target) provider.SandboxCheck {
	return d.rest().Check(ctx, t, d.preCheck)
}

type ensurePayload struct {
	Name       string            `json:"name"`
	Driver     string            `json:"driver"`
	Image      string            `json:"image,omitempty"`
	Env        map[string]string `json:"env,omitempty"`
	Options    map[string]string `json:"options,omitempty"`
	ExtraOpts  map[string]string `json:"extra_options,omitempty"`
	Ephemeral  bool              `json:"ephemeral,omitempty"`
	AttemptID  string            `json:"attempt_id,omitempty"`
	FenceSeq   uint64            `json:"fence_seq,omitempty"`
	MaxRunSecs int64             `json:"max_run_seconds,omitempty"`
}

func (d *Driver) Ensure(ctx context.Context, t sandbox.Target, r provider.EnsureRequest) error {
	if err := d.preCheck(ctx, t); err != nil {
		return err
	}
	_, err := d.rest().EnsureHandle(ctx, t, r, restclient.EnsureOptions{
		CreatePayload: func(_ context.Context, t sandbox.Target, r provider.EnsureRequest) (any, []string, error) {
			env := maps.Clone(r.Env)
			delete(env, sandbox.TokenEnv)
			var maxSecs int64
			if maxRun := d.effectiveMaxRun(t); maxRun > 0 {
				maxSecs = int64(maxRun / time.Second)
			}
			return ensurePayload{
				Name:       r.Instance.ID,
				Driver:     d.Profile.Descriptor.Driver,
				Image:      r.Image,
				Env:        env,
				Options:    t.Options,
				ExtraOpts:  t.ExtraOptions,
				Ephemeral:  r.Instance.IsEphemeral(),
				AttemptID:  r.AttemptID,
				FenceSeq:   r.FenceSeq,
				MaxRunSecs: maxSecs,
			}, nil, nil
		},
	})
	return err
}

func (d *Driver) DeliverToken(ctx context.Context, t sandbox.Target, inst provider.Instance, token string) error {
	c := d.rest()
	if err := c.CheckAdmission(ctx); err != nil {
		return restclient.RedactSecretsError(err, t.APIKey, token)
	}
	return c.DeliverBootstrapToken(ctx, t, inst.ID, token)
}

func (d *Driver) Stop(ctx context.Context, t sandbox.Target, r provider.StopRequest) error {
	actions := make([]string, 0, 2)
	if d.Profile.DrainBeforeStop {
		actions = append(actions, "drain")
	}
	if d.Profile.SuspendOnStop {
		actions = append(actions, "suspend")
	} else {
		actions = append(actions, "stop")
	}
	return d.rest().Stop(ctx, t, r, &d.stopGate, restclient.StopOptions{Actions: actions})
}

func (d *Driver) Delete(ctx context.Context, t sandbox.Target, r provider.DeleteRequest) error {
	return d.rest().Delete(ctx, t, r)
}

func (d *Driver) IsStopped(ctx context.Context, t sandbox.Target, inst provider.Instance) (stopped, known bool, err error) {
	return d.rest().IsStopped(ctx, t, inst)
}

func (d *Driver) DiscoverHandle(ctx context.Context, t sandbox.Target, inst provider.Instance) (string, bool, error) {
	return d.rest().DiscoverHandle(ctx, t, inst)
}

func (d *Driver) InspectHandleState(ctx context.Context, t sandbox.Target, inst provider.Instance, providerHandle string) (sandbox.HandleState, error) {
	return d.rest().InspectHandleState(ctx, t, inst, providerHandle)
}

func (d *Driver) VerifyEphemeralAbsent(ctx context.Context, t sandbox.Target, inst provider.Instance, providerHandle string) (bool, error) {
	return d.rest().VerifyEphemeralAbsent(ctx, t, inst, providerHandle)
}
