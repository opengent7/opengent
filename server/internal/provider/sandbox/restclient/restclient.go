package restclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
)

const (
	CallTimeout      = 45 * time.Second
	MaxResponseBytes = 1 << 20
)

var netguardBlockedCIDRs = []string{
	"169.254.0.0/16",
	"100.64.0.0/10",
	"100.100.100.200/32",
	"10.0.0.0/8",
	"172.16.0.0/12",
	"192.168.0.0/16",
	"0.0.0.0/8",
	"fd00:ec2::254/128",
	"fd20:ce::254/128",
	"fe80::/10",
	"fc00::/7",
}

func NetguardBlockedCIDRs() []string {
	return slices.Clone(netguardBlockedCIDRs)
}

func NoRedirect(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}

var defaultHTTPClient = &http.Client{Timeout: CallTimeout, CheckRedirect: NoRedirect}

type Resource struct {
	ID    string `json:"id"`
	State string `json:"state"`
}

type Client struct {
	Driver           string
	DefaultEndpoint  string
	ResourcePath     string
	ResourceNoun     string
	ErrMissing       error
	HTTP             *http.Client
	SelfHostedHTTP   *http.Client
	Production       bool
	Quarantine       func(ctx context.Context) ([]string, error)
	SupportsKeepData bool
	MapHandleState   func(state string) sandbox.HandleState
	IsStoppedState   func(state string) (stopped, known bool)
}

type EnsureOptions struct {
	StrictExisting bool
	CreatePayload  func(ctx context.Context, t sandbox.Target, r provider.EnsureRequest) (payload any, extraSecrets []string, err error)
	AfterEnsure    func(ctx context.Context, t sandbox.Target, handle string) error
}

type StopOptions struct {
	Actions   []string
	AfterStop func(ctx context.Context, t sandbox.Target, targetID string) error
}

func LoadQuarantined(ctx context.Context, quarantine func(context.Context) ([]string, error)) ([]string, error) {
	if quarantine == nil {
		return nil, nil
	}
	quarantined, err := quarantine(ctx)
	if err != nil {
		return nil, fmt.Errorf("load quarantined drivers policy: %w", err)
	}
	return quarantined, nil
}

func ValidateTargetOptions(desc domain.SandboxDriverDescriptor, t sandbox.Target) error {
	if err := domain.ValidateSandboxOptionsWithDescriptor(desc, t.Options); err != nil {
		return err
	}
	return domain.ValidateSandboxExtraOptionsWithDescriptor(desc, t.ExtraOptions)
}

func RedactSecretsError(err error, apiKey string, extraSecrets ...string) error {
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

func IsAbsentState(state string) bool {
	switch strings.ToLower(strings.TrimSpace(state)) {
	case "deleted", "terminated", "destroyed":
		return true
	default:
		return false
	}
}

func DefaultIsStoppedState(state string) (stopped, known bool) {
	switch strings.ToLower(strings.TrimSpace(state)) {
	case "stopped", "paused", "suspended", "terminated", "exited", "deleted", "destroyed":
		return true, true
	case "running":
		return false, true
	default:
		return false, false
	}
}

func DefaultMapHandleState(state string) sandbox.HandleState {
	switch strings.ToLower(strings.TrimSpace(state)) {
	case "running":
		return sandbox.HandleStateRunning
	case "stopped", "paused", "suspended", "exited":
		return sandbox.HandleStateStopped
	case "deleted", "terminated", "destroyed":
		return sandbox.HandleStateAbsent
	case "starting", "provisioning", "pending", "creating", "stopping", "pausing", "resuming", "deleting", "terminating":
		return sandbox.HandleStateTransitioning
	case "failed", "error":
		return sandbox.HandleStateFailed
	default:
		return sandbox.HandleStateUnknown
	}
}

func (c Client) HTTPClientFor(t sandbox.Target) *http.Client {
	if t.Hosting == domain.SandboxSelfHosted && c.SelfHostedHTTP != nil {
		cp := *c.SelfHostedHTTP
		cp.CheckRedirect = NoRedirect
		return &cp
	}
	if c.HTTP != nil {
		cp := *c.HTTP
		cp.CheckRedirect = NoRedirect
		return &cp
	}
	return defaultHTTPClient
}

func (c Client) Endpoint(t sandbox.Target) string {
	ep := strings.TrimRight(strings.TrimSpace(t.Endpoint), "/")
	if ep != "" {
		return ep
	}
	return c.DefaultEndpoint
}

func (c Client) ItemPath(id string) string {
	return c.ResourcePath + "/" + url.PathEscape(id)
}

func (c Client) CheckAdmission(ctx context.Context) error {
	quarantined, err := LoadQuarantined(ctx, c.Quarantine)
	if err != nil {
		return err
	}
	return domain.RequireProductionSchedulable(c.Driver, c.Production, quarantined)
}

func (c Client) doRequest(ctx context.Context, t sandbox.Target, method, path string, body any, readBody bool, extraSecrets ...string) (int, []byte, error) {
	cctx, cancel := context.WithTimeout(ctx, CallTimeout)
	defer cancel()
	var reqBody io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return 0, nil, RedactSecretsError(err, t.APIKey, extraSecrets...)
		}
		defer clear(raw)
		reqBody = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(cctx, method, c.Endpoint(t)+path, reqBody)
	if err != nil {
		return 0, nil, RedactSecretsError(err, t.APIKey, extraSecrets...)
	}
	if t.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+t.APIKey)
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.HTTPClientFor(t).Do(req)
	if err != nil {
		return 0, nil, RedactSecretsError(err, t.APIKey, extraSecrets...)
	}
	defer func() { _ = resp.Body.Close() }()
	if !readBody {
		if _, err := io.Copy(io.Discard, io.LimitReader(resp.Body, MaxResponseBytes)); err != nil {
			return resp.StatusCode, nil, RedactSecretsError(err, t.APIKey, extraSecrets...)
		}
		if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
			return resp.StatusCode, nil, RedactSecretsError(
				fmt.Errorf("%s %s %s: status %d", c.Driver, method, path, resp.StatusCode),
				t.APIKey, extraSecrets...,
			)
		}
		return resp.StatusCode, nil, nil
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, MaxResponseBytes))
	if err != nil {
		return resp.StatusCode, nil, RedactSecretsError(err, t.APIKey, extraSecrets...)
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		clear(raw)
		return resp.StatusCode, nil, RedactSecretsError(
			fmt.Errorf("%s %s %s: status %d", c.Driver, method, path, resp.StatusCode),
			t.APIKey, extraSecrets...,
		)
	}
	return resp.StatusCode, raw, nil
}

func (c Client) DoJSONRaw(ctx context.Context, t sandbox.Target, method, path string, body any, extraSecrets ...string) (int, []byte, error) {
	return c.doRequest(ctx, t, method, path, body, true, extraSecrets...)
}

func (c Client) DoJSON(ctx context.Context, t sandbox.Target, method, path string, body, out any, extraSecrets ...string) (int, error) {
	if out == nil {
		status, _, err := c.doRequest(ctx, t, method, path, body, false, extraSecrets...)
		return status, err
	}
	status, raw, err := c.doRequest(ctx, t, method, path, body, true, extraSecrets...)
	if err != nil {
		return status, err
	}
	defer clear(raw)
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return status, RedactSecretsError(err, t.APIKey, extraSecrets...)
		}
	}
	return status, nil
}

func (c Client) Check(ctx context.Context, t sandbox.Target, preCheck func(context.Context, sandbox.Target) error) provider.SandboxCheck {
	if preCheck != nil {
		if err := preCheck(ctx, t); err != nil {
			return provider.SandboxCheck{Reachable: false, Authorized: false, Error: RedactSecretsError(err, t.APIKey).Error()}
		}
	}
	status, err := c.DoJSON(ctx, t, http.MethodGet, "/v1/health", nil, nil)
	if err != nil {
		if status == http.StatusUnauthorized || status == http.StatusForbidden {
			return provider.SandboxCheck{Reachable: true, Authorized: false, Error: err.Error()}
		}
		return provider.SandboxCheck{Reachable: false, Authorized: false, Error: err.Error()}
	}
	return provider.SandboxCheck{Reachable: true, Authorized: true}
}

func (c Client) activateHandle(ctx context.Context, t sandbox.Target, r provider.EnsureRequest, handle, state string, opts EnsureOptions) (string, error) {
	switch strings.ToLower(strings.TrimSpace(state)) {
	case "running":
		if r.OnCreatedHandle != nil {
			r.OnCreatedHandle(handle)
		}
		if opts.AfterEnsure != nil {
			if err := opts.AfterEnsure(ctx, t, handle); err != nil {
				return "", err
			}
		}
		return handle, nil
	case "stopped", "paused", "suspended", "exited":
		if _, serr := c.DoJSON(ctx, t, http.MethodPost, c.ItemPath(handle)+"/start", nil, nil); serr != nil {
			return "", serr
		}
		var after Resource
		if _, gerr := c.DoJSON(ctx, t, http.MethodGet, c.ItemPath(handle), nil, &after); gerr != nil {
			return "", gerr
		}
		afterID := strings.TrimSpace(after.ID)
		if afterID == "" || afterID != handle {
			return "", fmt.Errorf("%s: %s handle changed on start: got %q, want %q", c.Driver, c.ResourceNoun, afterID, handle)
		}
		if strings.ToLower(strings.TrimSpace(after.State)) != "running" {
			return "", fmt.Errorf("%s: %s %s is not running after start (state=%q)", c.Driver, c.ResourceNoun, handle, after.State)
		}
		if r.OnCreatedHandle != nil {
			r.OnCreatedHandle(afterID)
		}
		if opts.AfterEnsure != nil {
			if err := opts.AfterEnsure(ctx, t, afterID); err != nil {
				return "", err
			}
		}
		return afterID, nil
	default:
		return "", fmt.Errorf("%s: %s %s is not running (state=%q)", c.Driver, c.ResourceNoun, handle, state)
	}
}

func (c Client) ensureByHandle(ctx context.Context, t sandbox.Target, r provider.EnsureRequest, expectedHandle string, opts EnsureOptions) (string, error) {
	var existing Resource
	status, getErr := c.DoJSON(ctx, t, http.MethodGet, c.ItemPath(expectedHandle), nil, &existing)
	if status == http.StatusNotFound {
		return "", fmt.Errorf("%s: %w (%s)", c.Driver, c.ErrMissing, expectedHandle)
	}
	if getErr != nil {
		return "", getErr
	}
	obsID := strings.TrimSpace(existing.ID)
	if obsID == "" || obsID != expectedHandle {
		return "", fmt.Errorf("%s: %s handle mismatch: got %q, want %q", c.Driver, c.ResourceNoun, obsID, expectedHandle)
	}
	return c.activateHandle(ctx, t, r, obsID, existing.State, opts)
}

func (c Client) EnsureHandle(ctx context.Context, t sandbox.Target, r provider.EnsureRequest, opts EnsureOptions) (string, error) {
	if expectedHandle := strings.TrimSpace(r.ExpectedProviderHandle); expectedHandle != "" {
		return c.ensureByHandle(ctx, t, r, expectedHandle, opts)
	}
	var existing Resource
	status, getErr := c.DoJSON(ctx, t, http.MethodGet, c.ItemPath(r.Instance.ID), nil, &existing)
	if getErr == nil {
		handle := strings.TrimSpace(existing.ID)
		if opts.StrictExisting || r.OnCreatedHandle != nil {
			if handle == "" {
				return "", fmt.Errorf("%s: existing %s response missing id", c.Driver, c.ResourceNoun)
			}
			return c.activateHandle(ctx, t, r, handle, existing.State, opts)
		}
		switch strings.ToLower(strings.TrimSpace(existing.State)) {
		case "running", "starting", "provisioning":
			return handle, nil
		default:
			if _, serr := c.DoJSON(ctx, t, http.MethodPost, c.ItemPath(r.Instance.ID)+"/start", nil, nil); serr != nil {
				return "", serr
			}
			return handle, nil
		}
	}
	if status != http.StatusNotFound {
		return "", getErr
	}
	if !r.AllowCreateData || r.InPlaceIdentityRepair {
		return "", fmt.Errorf("%s: %w (%s)", c.Driver, c.ErrMissing, r.Instance.ID)
	}
	if opts.CreatePayload == nil {
		return "", fmt.Errorf("%s: create payload builder is required", c.Driver)
	}
	payload, extraSecrets, err := opts.CreatePayload(ctx, t, r)
	if err != nil {
		return "", err
	}
	var out Resource
	if _, err := c.DoJSON(ctx, t, http.MethodPost, c.ResourcePath, payload, &out, extraSecrets...); err != nil {
		return "", err
	}
	handle := strings.TrimSpace(out.ID)
	if handle == "" {
		return "", fmt.Errorf("%s: create response missing %s id", c.Driver, c.ResourceNoun)
	}
	if r.OnCreatedHandle != nil {
		r.OnCreatedHandle(handle)
	}
	if opts.AfterEnsure != nil {
		if err := opts.AfterEnsure(ctx, t, handle); err != nil {
			return "", err
		}
	}
	return handle, nil
}

func (c Client) DeliverBootstrapToken(ctx context.Context, t sandbox.Target, targetID, token string) error {
	if token == "" {
		return errors.New(c.Driver + ": bootstrap token is empty")
	}
	body := map[string]string{"path": sandbox.TokenFile, "content": token}
	_, err := c.DoJSON(ctx, t, http.MethodPost, c.ItemPath(targetID)+"/bootstrap-token", body, nil, token)
	return err
}

func (c Client) Stop(ctx context.Context, t sandbox.Target, r provider.StopRequest, gate *sandbox.AttemptGate, opts StopOptions) error {
	targetID := strings.TrimSpace(r.ProviderHandle)
	if targetID == "" {
		targetID = r.Instance.ID
	}
	key := ""
	if r.AttemptID != "" {
		key = fmt.Sprintf("stop\x00%s\x00%s\x00%s\x00%d", t.ID, targetID, r.AttemptID, r.FenceSeq)
	}
	actions := opts.Actions
	if len(actions) == 0 {
		actions = []string{"stop"}
	}
	run := func() error {
		base := c.ItemPath(targetID)
		for _, action := range actions {
			status, err := c.DoJSON(ctx, t, http.MethodPost, base+"/"+action, nil, nil)
			if status == http.StatusNotFound {
				if !r.AllowAbsent && strings.TrimSpace(r.ProviderHandle) != "" {
					return fmt.Errorf("%s: %w (%s)", c.Driver, c.ErrMissing, targetID)
				}
				return nil
			}
			if err != nil {
				return err
			}
		}
		if opts.AfterStop != nil {
			return opts.AfterStop(ctx, t, targetID)
		}
		return nil
	}
	if gate == nil {
		return run()
	}
	return gate.DoRetryOnError(ctx, key, run)
}

func (c Client) deleteAndVerify202(ctx context.Context, t sandbox.Target, inst provider.Instance, targetID, verifyHandle, suffix string) error {
	status, err := c.DoJSON(ctx, t, http.MethodDelete, c.ItemPath(targetID)+suffix, nil, nil)
	if status == http.StatusNotFound {
		return nil
	}
	if err != nil {
		return err
	}
	if status == http.StatusAccepted {
		absent, verr := c.VerifyEphemeralAbsent(ctx, t, inst, verifyHandle)
		if verr != nil {
			return verr
		}
		if !absent {
			return fmt.Errorf("%s: %s %s still present after delete accepted", c.Driver, c.ResourceNoun, targetID)
		}
	}
	return nil
}

func (c Client) Delete(ctx context.Context, t sandbox.Target, r provider.DeleteRequest) error {
	if r.KeepData && !c.SupportsKeepData {
		return provider.ErrDataNotProtected
	}
	suffix := ""
	if r.KeepData {
		suffix = "?keep_data=1"
	}
	if handle := strings.TrimSpace(r.ProviderHandle); handle != "" {
		return c.deleteAndVerify202(ctx, t, r.Instance, handle, handle, suffix)
	}
	var existing Resource
	gstatus, gerr := c.DoJSON(ctx, t, http.MethodGet, c.ItemPath(r.Instance.ID), nil, &existing)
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
		return c.deleteAndVerify202(ctx, t, r.Instance, discovered, discovered, suffix)
	}
	if r.OnDiscoveredHandle != nil {
		return fmt.Errorf("%s: discovered %s missing provider handle; refusing alias delete", c.Driver, c.ResourceNoun)
	}
	return c.deleteAndVerify202(ctx, t, r.Instance, r.Instance.ID, "", suffix)
}

func (c Client) IsStopped(ctx context.Context, t sandbox.Target, inst provider.Instance) (stopped, known bool, err error) {
	var out Resource
	status, err := c.DoJSON(ctx, t, http.MethodGet, c.ItemPath(inst.ID), nil, &out)
	if status == http.StatusNotFound {
		return true, true, nil
	}
	if err != nil {
		return false, false, err
	}
	fn := c.IsStoppedState
	if fn == nil {
		fn = DefaultIsStoppedState
	}
	stopped, known = fn(out.State)
	return stopped, known, nil
}

func (c Client) DiscoverHandle(ctx context.Context, t sandbox.Target, inst provider.Instance) (string, bool, error) {
	var out Resource
	status, err := c.DoJSON(ctx, t, http.MethodGet, c.ItemPath(inst.ID), nil, &out)
	if status == http.StatusNotFound {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if IsAbsentState(out.State) {
		return "", false, nil
	}
	id := strings.TrimSpace(out.ID)
	if id == "" {
		return "", false, fmt.Errorf("%s: discovered %s response missing id", c.Driver, c.ResourceNoun)
	}
	return id, true, nil
}

func (c Client) InspectHandleState(ctx context.Context, t sandbox.Target, _ provider.Instance, providerHandle string) (sandbox.HandleState, error) {
	handle := strings.TrimSpace(providerHandle)
	if handle == "" {
		return sandbox.HandleStateUnknown, errors.New(c.Driver + ": provider handle is required to inspect state")
	}
	var out Resource
	status, err := c.DoJSON(ctx, t, http.MethodGet, c.ItemPath(handle), nil, &out)
	if status == http.StatusNotFound {
		return sandbox.HandleStateAbsent, nil
	}
	if err != nil {
		return sandbox.HandleStateUnknown, err
	}
	obsID := strings.TrimSpace(out.ID)
	if obsID == "" || obsID != handle {
		return sandbox.HandleStateUnknown, fmt.Errorf("%s: %s handle mismatch: got %q, want %q", c.Driver, c.ResourceNoun, obsID, handle)
	}
	fn := c.MapHandleState
	if fn == nil {
		fn = DefaultMapHandleState
	}
	return fn(out.State), nil
}

func (c Client) VerifyEphemeralAbsent(ctx context.Context, t sandbox.Target, inst provider.Instance, providerHandle string) (bool, error) {
	handle := strings.TrimSpace(providerHandle)
	lookupID := handle
	if lookupID == "" {
		lookupID = inst.ID
	}
	var out Resource
	status, err := c.DoJSON(ctx, t, http.MethodGet, c.ItemPath(lookupID), nil, &out)
	if status == http.StatusNotFound {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if handle != "" {
		if obsID := strings.TrimSpace(out.ID); obsID == "" || obsID != handle {
			return false, fmt.Errorf("%s: %s handle mismatch during absence verification: got %q, want %q", c.Driver, c.ResourceNoun, obsID, handle)
		}
	}
	return IsAbsentState(out.State), nil
}
