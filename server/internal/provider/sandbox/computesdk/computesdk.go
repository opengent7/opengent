package computesdk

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
	DefaultEndpoint   = "https://api.computesdk.com"
	OptionSubProvider = "sub_provider"
	callTimeout       = 45 * time.Second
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

var defaultHTTPClient = &http.Client{Timeout: callTimeout, CheckRedirect: noRedirect}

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

func (d *Driver) subProviderForAdmission(ctx context.Context, t sandbox.Target) (string, error) {
	sub := strings.TrimSpace(t.ExtraOptions[OptionSubProvider])
	var quarantined []string
	if d.Quarantine != nil {
		var err error
		quarantined, err = d.Quarantine(ctx)
		if err != nil {
			return "", fmt.Errorf("load quarantined drivers policy: %w", err)
		}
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

func (d *Driver) endpoint(t sandbox.Target) string {
	ep := strings.TrimRight(strings.TrimSpace(t.Endpoint), "/")
	if ep == "" {
		return DefaultEndpoint
	}
	return ep
}

func noRedirect(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}

func (d *Driver) client() *http.Client {
	if d.HTTP != nil {
		cp := *d.HTTP
		cp.CheckRedirect = noRedirect
		return &cp
	}
	return defaultHTTPClient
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
	req.Header.Set("Authorization", "Bearer "+t.APIKey)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := d.client().Do(req)
	if err != nil {
		return 0, redactSecretsError(err, t.APIKey, extraSecrets)
	}
	defer func() { _ = resp.Body.Close() }()
	if out == nil {
		if _, err := io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20)); err != nil {
			return resp.StatusCode, redactSecretsError(err, t.APIKey, extraSecrets)
		}
		if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
			return resp.StatusCode, redactSecretsError(fmt.Errorf("computesdk %s %s: status %d", method, path, resp.StatusCode), t.APIKey, extraSecrets)
		}
		return resp.StatusCode, nil
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return resp.StatusCode, redactSecretsError(err, t.APIKey, extraSecrets)
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return resp.StatusCode, redactSecretsError(fmt.Errorf("computesdk %s %s: status %d", method, path, resp.StatusCode), t.APIKey, extraSecrets)
	}
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return resp.StatusCode, err
		}
	}
	return resp.StatusCode, nil
}

func (d *Driver) Check(ctx context.Context, t sandbox.Target) provider.SandboxCheck {
	if _, err := d.subProviderForAdmission(ctx, t); err != nil {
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

type sandboxResponse struct {
	ID    string `json:"id"`
	State string `json:"state"`
}

func (d *Driver) ensureByHandle(ctx context.Context, t sandbox.Target, r provider.EnsureRequest, expectedHandle string) error {
	var existing sandboxResponse
	status, getErr := d.doJSON(ctx, t, http.MethodGet, "/v1/sandboxes/"+url.PathEscape(expectedHandle), nil, &existing)
	if status == http.StatusNotFound {
		return fmt.Errorf("computesdk: %w (%s)", ErrSandboxMissing, expectedHandle)
	}
	if getErr != nil {
		return getErr
	}
	obsID := strings.TrimSpace(existing.ID)
	if obsID == "" || obsID != expectedHandle {
		return fmt.Errorf("computesdk: sandbox handle mismatch: got %q, want %q", obsID, expectedHandle)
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
		var after sandboxResponse
		if _, gerr := d.doJSON(ctx, t, http.MethodGet, "/v1/sandboxes/"+url.PathEscape(expectedHandle), nil, &after); gerr != nil {
			return gerr
		}
		afterID := strings.TrimSpace(after.ID)
		if afterID == "" || afterID != expectedHandle {
			return fmt.Errorf("computesdk: sandbox handle changed on start: got %q, want %q", afterID, expectedHandle)
		}
		if strings.ToLower(strings.TrimSpace(after.State)) != "running" {
			return fmt.Errorf("computesdk: sandbox %s is not running after start (state=%q)", expectedHandle, after.State)
		}
		if r.OnCreatedHandle != nil {
			r.OnCreatedHandle(afterID)
		}
		return nil
	default:
		return fmt.Errorf("computesdk: sandbox %s is not running (state=%q)", expectedHandle, existing.State)
	}
}

func (d *Driver) Ensure(ctx context.Context, t sandbox.Target, r provider.EnsureRequest) error {
	sub, err := d.subProviderForAdmission(ctx, t)
	if err != nil {
		return err
	}
	if expectedHandle := strings.TrimSpace(r.ExpectedProviderHandle); expectedHandle != "" {
		return d.ensureByHandle(ctx, t, r, expectedHandle)
	}
	var existing sandboxResponse
	status, getErr := d.doJSON(ctx, t, http.MethodGet, "/v1/sandboxes/"+url.PathEscape(r.Instance.ID), nil, &existing)
	if getErr == nil {
		handle := strings.TrimSpace(existing.ID)
		state := strings.ToLower(strings.TrimSpace(existing.State))
		if r.OnCreatedHandle != nil {
			if handle == "" {
				return errors.New("computesdk: existing sandbox response missing sandbox id")
			}
			switch state {
			case "running":
				r.OnCreatedHandle(handle)
				return nil
			case "stopped", "paused", "suspended", "exited":
				if _, serr := d.doJSON(ctx, t, http.MethodPost, "/v1/sandboxes/"+url.PathEscape(handle)+"/start", nil, nil); serr != nil {
					return serr
				}
				var after sandboxResponse
				if _, gerr := d.doJSON(ctx, t, http.MethodGet, "/v1/sandboxes/"+url.PathEscape(handle), nil, &after); gerr != nil {
					return gerr
				}
				afterID := strings.TrimSpace(after.ID)
				if afterID == "" || afterID != handle {
					return fmt.Errorf("computesdk: sandbox handle changed on start: got %q, want %q", afterID, handle)
				}
				if strings.ToLower(strings.TrimSpace(after.State)) != "running" {
					return fmt.Errorf("computesdk: sandbox %s is not running after start (state=%q)", handle, after.State)
				}
				r.OnCreatedHandle(afterID)
				return nil
			default:
				return fmt.Errorf("computesdk: sandbox %s is not running (state=%q)", handle, existing.State)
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
		return fmt.Errorf("computesdk: %w (%s)", ErrSandboxMissing, r.Instance.ID)
	}
	env := maps.Clone(r.Env)
	delete(env, sandbox.TokenEnv)
	payload := createSandboxRequest{
		Name:      r.Instance.ID,
		Image:     r.Image,
		Only:      []string{sub},
		BYOK:      "off",
		Env:       env,
		Labels:    map[string]string{"opengent.instance": r.Instance.ID, "opengent.tenant": r.Instance.TenantID},
		Ephemeral: r.Instance.IsEphemeral(),
		AttemptID: r.AttemptID,
		FenceSeq:  r.FenceSeq,
	}
	var out sandboxResponse
	if _, err := d.doJSON(ctx, t, http.MethodPost, "/v1/sandboxes", payload, &out); err != nil {
		return err
	}
	handle := strings.TrimSpace(out.ID)
	if handle == "" {
		return errors.New("computesdk: create response missing sandbox id")
	}
	if r.OnCreatedHandle != nil {
		r.OnCreatedHandle(handle)
	}
	return nil
}

func (d *Driver) DeliverToken(ctx context.Context, t sandbox.Target, inst provider.Instance, token string) error {
	if _, err := d.subProviderForAdmission(ctx, t); err != nil {
		return err
	}
	if token == "" {
		return errors.New("computesdk: bootstrap token is empty")
	}
	body := map[string]string{"path": sandbox.TokenFile, "content": token}
	_, err := d.doJSON(ctx, t, http.MethodPost, "/v1/sandboxes/"+url.PathEscape(inst.ID)+"/bootstrap-token", body, nil, token)
	return err
}

func (d *Driver) Stop(ctx context.Context, t sandbox.Target, r provider.StopRequest) error {
	if _, err := d.subProviderForTeardown(t); err != nil {
		return err
	}
	targetID := strings.TrimSpace(r.ProviderHandle)
	if targetID == "" {
		targetID = r.Instance.ID
	}
	key := ""
	if r.AttemptID != "" {
		key = fmt.Sprintf("stop\x00%s\x00%s\x00%s\x00%d", t.ID, targetID, r.AttemptID, r.FenceSeq)
	}
	return d.stopGate.DoRetryOnError(ctx, key, func() error {
		status, err := d.doJSON(ctx, t, http.MethodPost, "/v1/sandboxes/"+url.PathEscape(targetID)+"/stop", nil, nil)
		if status == http.StatusNotFound {
			if !r.AllowAbsent && strings.TrimSpace(r.ProviderHandle) != "" {
				return fmt.Errorf("computesdk: %w (%s)", ErrSandboxMissing, targetID)
			}
			return nil
		}
		return err
	})
}

func (d *Driver) Delete(ctx context.Context, t sandbox.Target, r provider.DeleteRequest) error {
	if _, err := d.subProviderForTeardown(t); err != nil {
		return err
	}
	if handle := strings.TrimSpace(r.ProviderHandle); handle != "" {
		status, err := d.doJSON(ctx, t, http.MethodDelete, "/v1/sandboxes/"+url.PathEscape(handle), nil, nil)
		if status == http.StatusNotFound {
			return nil
		}
		return err
	}
	var existing sandboxResponse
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
		status, derr := d.doJSON(ctx, t, http.MethodDelete, "/v1/sandboxes/"+url.PathEscape(discovered), nil, nil)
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
				return fmt.Errorf("computesdk: sandbox %s still present after delete accepted", discovered)
			}
		}
		return nil
	}
	if r.OnDiscoveredHandle != nil {
		return errors.New("computesdk: discovered sandbox missing provider handle; refusing alias delete")
	}
	status, err := d.doJSON(ctx, t, http.MethodDelete, "/v1/sandboxes/"+url.PathEscape(r.Instance.ID), nil, nil)
	if status == http.StatusNotFound {
		return nil
	}
	return err
}

func (d *Driver) IsStopped(ctx context.Context, t sandbox.Target, inst provider.Instance) (stopped, known bool, err error) {
	if _, err := d.subProviderForTeardown(t); err != nil {
		return false, false, err
	}
	var out sandboxResponse
	status, err := d.doJSON(ctx, t, http.MethodGet, "/v1/sandboxes/"+url.PathEscape(inst.ID), nil, &out)
	if status == http.StatusNotFound {
		return true, true, nil
	}
	if err != nil {
		return false, false, err
	}
	switch strings.ToLower(strings.TrimSpace(out.State)) {
	case "stopped", "paused", "terminated", "exited":
		return true, true, nil
	case "running":
		return false, true, nil
	default:
		return false, false, nil
	}
}

func (d *Driver) DiscoverHandle(ctx context.Context, t sandbox.Target, inst provider.Instance) (string, bool, error) {
	if _, err := d.subProviderForTeardown(t); err != nil {
		return "", false, err
	}
	var out sandboxResponse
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
		return "", false, errors.New("computesdk: discovered sandbox response missing id")
	}
	return id, true, nil
}

func (d *Driver) InspectHandleState(ctx context.Context, t sandbox.Target, _ provider.Instance, providerHandle string) (sandbox.HandleState, error) {
	if _, err := d.subProviderForTeardown(t); err != nil {
		return sandbox.HandleStateUnknown, err
	}
	handle := strings.TrimSpace(providerHandle)
	if handle == "" {
		return sandbox.HandleStateUnknown, errors.New("computesdk: provider handle is required to inspect state")
	}
	var out sandboxResponse
	status, err := d.doJSON(ctx, t, http.MethodGet, "/v1/sandboxes/"+url.PathEscape(handle), nil, &out)
	if status == http.StatusNotFound {
		return sandbox.HandleStateAbsent, nil
	}
	if err != nil {
		return sandbox.HandleStateUnknown, err
	}
	obsID := strings.TrimSpace(out.ID)
	if obsID == "" || obsID != handle {
		return sandbox.HandleStateUnknown, fmt.Errorf("computesdk: sandbox handle mismatch: got %q, want %q", obsID, handle)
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
	if _, err := d.subProviderForTeardown(t); err != nil {
		return false, err
	}
	lookupID := strings.TrimSpace(providerHandle)
	if lookupID == "" {
		lookupID = inst.ID
	}
	var out sandboxResponse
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
