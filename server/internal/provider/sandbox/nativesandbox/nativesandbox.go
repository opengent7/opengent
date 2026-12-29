package nativesandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
)

const (
	callTimeout     = 45 * time.Second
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

var (
	defaultHTTPClient      = &http.Client{Timeout: callTimeout, CheckRedirect: noRedirect}
	nativeProfilesByDriver map[string]Profile
)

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

func (d *Driver) endpoint(t sandbox.Target) string {
	ep := strings.TrimRight(strings.TrimSpace(t.Endpoint), "/")
	if ep != "" {
		return ep
	}
	return d.Profile.DefaultEndpoint
}

func noRedirect(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}

func (d *Driver) clientFor(t sandbox.Target) *http.Client {
	if t.Hosting == domain.SandboxSelfHosted && d.SelfHostedHTTP != nil {
		cp := *d.SelfHostedHTTP
		cp.CheckRedirect = noRedirect
		return &cp
	}
	if d.SaaSHTTP != nil {
		cp := *d.SaaSHTTP
		cp.CheckRedirect = noRedirect
		return &cp
	}
	return defaultHTTPClient
}

func (d *Driver) checkAdmission(ctx context.Context) error {
	var quarantined []string
	if d.Quarantine != nil {
		var err error
		quarantined, err = d.Quarantine(ctx)
		if err != nil {
			return fmt.Errorf("load quarantined drivers policy: %w", err)
		}
	}
	return domain.RequireProductionSchedulable(d.Profile.Descriptor.Driver, d.Production, quarantined)
}

func redactSecretsError(err error, apiKey string, extraSecrets []string) error {
	if err == nil {
		return nil
	}
	if len(extraSecrets) == 0 {
		return sandbox.RedactError(err, apiKey)
	}
	secrets := make([]string, 0, 1+len(extraSecrets))
	secrets = append(secrets, apiKey)
	secrets = append(secrets, extraSecrets...)
	return sandbox.RedactError(err, secrets...)
}

func (d *Driver) doJSON(ctx context.Context, t sandbox.Target, method, path string, body any, out any, extraSecrets ...string) (int, error) {
	cctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	var reqBody io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return 0, err
		}
		reqBody = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(cctx, method, d.endpoint(t)+path, reqBody)
	if err != nil {
		return 0, redactSecretsError(err, t.APIKey, extraSecrets)
	}
	if t.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+t.APIKey)
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := d.clientFor(t).Do(req)
	if err != nil {
		return 0, redactSecretsError(err, t.APIKey, extraSecrets)
	}
	defer func() { _ = resp.Body.Close() }()
	if out == nil {
		if _, err := io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20)); err != nil {
			return resp.StatusCode, redactSecretsError(err, t.APIKey, extraSecrets)
		}
		if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
			return resp.StatusCode, redactSecretsError(fmt.Errorf("%s %s %s: status %d",
				d.Profile.Descriptor.Driver, method, path, resp.StatusCode), t.APIKey, extraSecrets)
		}
		return resp.StatusCode, nil
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return resp.StatusCode, redactSecretsError(err, t.APIKey, extraSecrets)
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return resp.StatusCode, redactSecretsError(fmt.Errorf("%s %s %s: status %d",
			d.Profile.Descriptor.Driver, method, path, resp.StatusCode), t.APIKey, extraSecrets)
	}
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return resp.StatusCode, err
		}
	}
	return resp.StatusCode, nil
}

func (d *Driver) validateTargetOptions(t sandbox.Target) error {
	if err := domain.ValidateSandboxOptionsWithDescriptor(d.Profile.Descriptor, t.Options); err != nil {
		return err
	}
	return domain.ValidateSandboxExtraOptionsWithDescriptor(d.Profile.Descriptor, t.ExtraOptions)
}

func (d *Driver) Check(ctx context.Context, t sandbox.Target) provider.SandboxCheck {
	if err := d.checkAdmission(ctx); err != nil {
		return provider.SandboxCheck{Reachable: false, Authorized: false, Error: err.Error()}
	}
	if err := d.validateTargetOptions(t); err != nil {
		return provider.SandboxCheck{Reachable: false, Authorized: false, Error: err.Error()}
	}
	status, err := d.doJSON(ctx, t, http.MethodGet, "/v1/health", nil, nil)
	if err != nil {
		if status == http.StatusUnauthorized || status == http.StatusForbidden {
			return provider.SandboxCheck{Reachable: true, Authorized: false, Error: err.Error()}
		}
		return provider.SandboxCheck{Reachable: false, Authorized: false, Error: err.Error()}
	}
	return provider.SandboxCheck{Reachable: true, Authorized: true}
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

type sandboxWire struct {
	ID    string `json:"id"`
	State string `json:"state"`
}

func (d *Driver) ensureByHandle(ctx context.Context, t sandbox.Target, r provider.EnsureRequest, expectedHandle string) error {
	var existing sandboxWire
	status, getErr := d.doJSON(ctx, t, http.MethodGet, "/v1/sandboxes/"+url.PathEscape(expectedHandle), nil, &existing)
	if status == http.StatusNotFound {
		return fmt.Errorf("%s: %w (%s)", d.Profile.Descriptor.Driver, ErrSandboxMissing, expectedHandle)
	}
	if getErr != nil {
		return getErr
	}
	obsID := strings.TrimSpace(existing.ID)
	if obsID == "" || obsID != expectedHandle {
		return fmt.Errorf("%s: sandbox handle mismatch: got %q, want %q", d.Profile.Descriptor.Driver, obsID, expectedHandle)
	}
	switch strings.ToLower(strings.TrimSpace(existing.State)) {
	case "running":
		if r.OnCreatedHandle != nil {
			r.OnCreatedHandle(obsID)
		}
		return nil
	case "stopped", "paused", "suspended", "exited":
		if _, serr := d.doJSON(ctx, t, http.MethodPost, "/v1/sandboxes/"+url.PathEscape(expectedHandle)+"/start", nil, nil); serr != nil {
			return serr
		}
		var after sandboxWire
		if _, gerr := d.doJSON(ctx, t, http.MethodGet, "/v1/sandboxes/"+url.PathEscape(expectedHandle), nil, &after); gerr != nil {
			return gerr
		}
		afterID := strings.TrimSpace(after.ID)
		if afterID == "" || afterID != expectedHandle {
			return fmt.Errorf("%s: sandbox handle changed on start: got %q, want %q", d.Profile.Descriptor.Driver, afterID, expectedHandle)
		}
		if strings.ToLower(strings.TrimSpace(after.State)) != "running" {
			return fmt.Errorf("%s: sandbox %s is not running after start (state=%q)", d.Profile.Descriptor.Driver, expectedHandle, after.State)
		}
		if r.OnCreatedHandle != nil {
			r.OnCreatedHandle(afterID)
		}
		return nil
	default:
		return fmt.Errorf("%s: sandbox %s is not running (state=%q)", d.Profile.Descriptor.Driver, expectedHandle, existing.State)
	}
}

func (d *Driver) Ensure(ctx context.Context, t sandbox.Target, r provider.EnsureRequest) error {
	if err := d.checkAdmission(ctx); err != nil {
		return err
	}
	if err := d.validateTargetOptions(t); err != nil {
		return err
	}
	if expectedHandle := strings.TrimSpace(r.ExpectedProviderHandle); expectedHandle != "" {
		return d.ensureByHandle(ctx, t, r, expectedHandle)
	}
	var existing sandboxWire
	status, getErr := d.doJSON(ctx, t, http.MethodGet, "/v1/sandboxes/"+url.PathEscape(r.Instance.ID), nil, &existing)
	if getErr == nil {
		handle := strings.TrimSpace(existing.ID)
		state := strings.ToLower(strings.TrimSpace(existing.State))
		if r.OnCreatedHandle != nil {
			if handle == "" {
				return errors.New(d.Profile.Descriptor.Driver + ": existing sandbox response missing sandbox id")
			}
			switch state {
			case "running":
				r.OnCreatedHandle(handle)
				return nil
			case "stopped", "paused", "suspended", "exited":
				if _, serr := d.doJSON(ctx, t, http.MethodPost, "/v1/sandboxes/"+url.PathEscape(handle)+"/start", nil, nil); serr != nil {
					return serr
				}
				var after sandboxWire
				if _, gerr := d.doJSON(ctx, t, http.MethodGet, "/v1/sandboxes/"+url.PathEscape(handle), nil, &after); gerr != nil {
					return gerr
				}
				afterID := strings.TrimSpace(after.ID)
				if afterID == "" || afterID != handle {
					return fmt.Errorf("%s: sandbox handle changed on start: got %q, want %q", d.Profile.Descriptor.Driver, afterID, handle)
				}
				if strings.ToLower(strings.TrimSpace(after.State)) != "running" {
					return fmt.Errorf("%s: sandbox %s is not running after start (state=%q)", d.Profile.Descriptor.Driver, handle, after.State)
				}
				r.OnCreatedHandle(afterID)
				return nil
			default:
				return fmt.Errorf("%s: sandbox %s is not running (state=%q)", d.Profile.Descriptor.Driver, handle, existing.State)
			}
		}
		switch state {
		case "running", "starting", "provisioning":
			return nil
		default:
			if _, serr := d.doJSON(ctx, t, http.MethodPost, "/v1/sandboxes/"+url.PathEscape(r.Instance.ID)+"/start", nil, nil); serr != nil {
				return serr
			}
			return nil
		}
	}
	if status != http.StatusNotFound {
		return getErr
	}
	if !r.AllowCreateData || r.InPlaceIdentityRepair {
		return fmt.Errorf("%s: %w (%s)", d.Profile.Descriptor.Driver, ErrSandboxMissing, r.Instance.ID)
	}
	env := maps.Clone(r.Env)
	delete(env, sandbox.TokenEnv)
	var maxSecs int64
	if maxRun := d.effectiveMaxRun(t); maxRun > 0 {
		maxSecs = int64(maxRun / time.Second)
	}
	payload := ensurePayload{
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
	}
	var out sandboxWire
	if _, err := d.doJSON(ctx, t, http.MethodPost, "/v1/sandboxes", payload, &out); err != nil {
		return err
	}
	handle := strings.TrimSpace(out.ID)
	if handle == "" {
		return errors.New(d.Profile.Descriptor.Driver + ": create response missing sandbox id")
	}
	if r.OnCreatedHandle != nil {
		r.OnCreatedHandle(handle)
	}
	return nil
}

func (d *Driver) DeliverToken(ctx context.Context, t sandbox.Target, inst provider.Instance, token string) error {
	if err := d.checkAdmission(ctx); err != nil {
		return err
	}
	if token == "" {
		return errors.New(d.Profile.Descriptor.Driver + ": bootstrap token is empty")
	}
	body := map[string]string{"path": sandbox.TokenFile, "content": token}
	_, err := d.doJSON(ctx, t, http.MethodPost, "/v1/sandboxes/"+url.PathEscape(inst.ID)+"/bootstrap-token", body, nil, token)
	return err
}

func (d *Driver) Stop(ctx context.Context, t sandbox.Target, r provider.StopRequest) error {
	targetID := strings.TrimSpace(r.ProviderHandle)
	if targetID == "" {
		targetID = r.Instance.ID
	}
	key := ""
	if r.AttemptID != "" {
		key = fmt.Sprintf("stop\x00%s\x00%s\x00%s\x00%d", t.ID, targetID, r.AttemptID, r.FenceSeq)
	}
	return d.stopGate.DoRetryOnError(ctx, key, func() error {
		escaped := url.PathEscape(targetID)
		if d.Profile.DrainBeforeStop {
			status, err := d.doJSON(ctx, t, http.MethodPost, "/v1/sandboxes/"+escaped+"/drain", nil, nil)
			if status == http.StatusNotFound {
				if !r.AllowAbsent && strings.TrimSpace(r.ProviderHandle) != "" {
					return fmt.Errorf("%s: %w (%s)", d.Profile.Descriptor.Driver, ErrSandboxMissing, targetID)
				}
				return nil
			}
			if err != nil {
				return err
			}
		}
		action := "/stop"
		if d.Profile.SuspendOnStop {
			action = "/suspend"
		}
		status, err := d.doJSON(ctx, t, http.MethodPost, "/v1/sandboxes/"+escaped+action, nil, nil)
		if status == http.StatusNotFound {
			if !r.AllowAbsent && strings.TrimSpace(r.ProviderHandle) != "" {
				return fmt.Errorf("%s: %w (%s)", d.Profile.Descriptor.Driver, ErrSandboxMissing, targetID)
			}
			return nil
		}
		return err
	})
}

func (d *Driver) Delete(ctx context.Context, t sandbox.Target, r provider.DeleteRequest) error {
	if r.KeepData && !d.Profile.SupportsKeepData {
		return provider.ErrDataNotProtected
	}
	suffix := ""
	if r.KeepData {
		suffix = "?keep_data=1"
	}
	if handle := strings.TrimSpace(r.ProviderHandle); handle != "" {
		status, err := d.doJSON(ctx, t, http.MethodDelete, "/v1/sandboxes/"+url.PathEscape(handle)+suffix, nil, nil)
		if status == http.StatusNotFound {
			return nil
		}
		return err
	}
	var existing sandboxWire
	gstatus, gerr := d.doJSON(ctx, t, http.MethodGet, "/v1/sandboxes/"+url.PathEscape(r.Instance.ID), nil, &existing)
	if gstatus == http.StatusNotFound {
		return nil
	}
	if gerr != nil {
		return gerr
	}
	if discovered := strings.TrimSpace(existing.ID); discovered != "" {
		if r.OnDiscoveredHandle != nil {
			r.OnDiscoveredHandle(discovered)
			return fmt.Errorf("%w: %s", provider.ErrDiscoveredHandleRequiresPersist, discovered)
		}
		status, derr := d.doJSON(ctx, t, http.MethodDelete, "/v1/sandboxes/"+url.PathEscape(discovered)+suffix, nil, nil)
		if status == http.StatusNotFound {
			return nil
		}
		if derr != nil {
			return derr
		}
		if status == http.StatusAccepted {
			absent, verr := d.VerifyEphemeralAbsent(ctx, t, r.Instance, discovered)
			if verr != nil {
				return verr
			}
			if !absent {
				return fmt.Errorf("%s: sandbox %s still present after delete accepted", d.Profile.Descriptor.Driver, discovered)
			}
		}
		return nil
	}
	if r.OnDiscoveredHandle != nil {
		return errors.New(d.Profile.Descriptor.Driver + ": discovered sandbox missing provider handle; refusing alias delete")
	}
	status, err := d.doJSON(ctx, t, http.MethodDelete, "/v1/sandboxes/"+url.PathEscape(r.Instance.ID)+suffix, nil, nil)
	if status == http.StatusNotFound {
		return nil
	}
	return err
}

func (d *Driver) IsStopped(ctx context.Context, t sandbox.Target, inst provider.Instance) (stopped, known bool, err error) {
	var out sandboxWire
	status, err := d.doJSON(ctx, t, http.MethodGet, "/v1/sandboxes/"+url.PathEscape(inst.ID), nil, &out)
	if status == http.StatusNotFound {
		return true, true, nil
	}
	if err != nil {
		return false, false, err
	}
	switch strings.ToLower(strings.TrimSpace(out.State)) {
	case "stopped", "paused", "suspended", "terminated", "exited":
		return true, true, nil
	case "running":
		return false, true, nil
	default:
		return false, false, nil
	}
}

func (d *Driver) DiscoverHandle(ctx context.Context, t sandbox.Target, inst provider.Instance) (string, bool, error) {
	var out sandboxWire
	status, err := d.doJSON(ctx, t, http.MethodGet, "/v1/sandboxes/"+url.PathEscape(inst.ID), nil, &out)
	if status == http.StatusNotFound {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	switch strings.ToLower(strings.TrimSpace(out.State)) {
	case "deleted", "terminated", "destroyed":
		return "", false, nil
	}
	id := strings.TrimSpace(out.ID)
	if id == "" {
		return "", false, errors.New(d.Profile.Descriptor.Driver + ": discovered sandbox response missing id")
	}
	return id, true, nil
}

func (d *Driver) InspectHandleState(ctx context.Context, t sandbox.Target, _ provider.Instance, providerHandle string) (sandbox.HandleState, error) {
	handle := strings.TrimSpace(providerHandle)
	if handle == "" {
		return sandbox.HandleStateUnknown, errors.New(d.Profile.Descriptor.Driver + ": provider handle is required to inspect state")
	}
	var out sandboxWire
	status, err := d.doJSON(ctx, t, http.MethodGet, "/v1/sandboxes/"+url.PathEscape(handle), nil, &out)
	if status == http.StatusNotFound {
		return sandbox.HandleStateAbsent, nil
	}
	if err != nil {
		return sandbox.HandleStateUnknown, err
	}
	obsID := strings.TrimSpace(out.ID)
	if obsID == "" || obsID != handle {
		return sandbox.HandleStateUnknown, fmt.Errorf("%s: sandbox handle mismatch: got %q, want %q", d.Profile.Descriptor.Driver, obsID, handle)
	}
	switch strings.ToLower(strings.TrimSpace(out.State)) {
	case "running":
		return sandbox.HandleStateRunning, nil
	case "stopped", "paused", "suspended", "exited":
		return sandbox.HandleStateStopped, nil
	case "deleted", "terminated", "destroyed":
		return sandbox.HandleStateAbsent, nil
	case "starting", "provisioning", "pending", "creating", "stopping", "pausing", "resuming", "deleting", "terminating":
		return sandbox.HandleStateTransitioning, nil
	case "failed", "error":
		return sandbox.HandleStateFailed, nil
	default:
		return sandbox.HandleStateUnknown, nil
	}
}

func (d *Driver) VerifyEphemeralAbsent(ctx context.Context, t sandbox.Target, inst provider.Instance, providerHandle string) (bool, error) {
	lookupID := strings.TrimSpace(providerHandle)
	if lookupID == "" {
		lookupID = inst.ID
	}
	var out sandboxWire
	status, err := d.doJSON(ctx, t, http.MethodGet, "/v1/sandboxes/"+url.PathEscape(lookupID), nil, &out)
	if status == http.StatusNotFound {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	switch strings.ToLower(strings.TrimSpace(out.State)) {
	case "deleted", "terminated", "destroyed":
		return true, nil
	default:
		return false, nil
	}
}
