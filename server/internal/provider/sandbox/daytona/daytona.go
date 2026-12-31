package daytona

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/egress"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/e2bwire"
)

const (
	cloudOrigin        = "https://app.daytona.io"
	DefaultEndpoint    = cloudOrigin + "/api"
	defaultToolbox     = "https://proxy.app.daytona.io/toolbox"
	LabelInstance      = "opengent.instance"
	LabelTenant        = "opengent.tenant"
	labelSnapshot      = "opengent.snapshot"
	OptionRegion       = "region"
	callTimeout        = 60 * time.Second
	execTimeout        = 60
	autoArchiveMinutes = 7 * 24 * 60
	keyExpiryWarning   = 30 * 24 * time.Hour
)

const (
	WarningNetworkTierUnknown = "daytona_network_tier_unknown"
	WarningAPIKeyExpiring     = "daytona_api_key_expiring"
	WarningRegistryPermission = "daytona_registry_permission"
)

const RegistryPermission = "write:registries"

const (
	ReasonNetworkTier = "daytona_network_tier"
	ReasonPermissions = "daytona_api_key_permissions"
	ReasonSuspended   = "daytona_organization_suspended"
	ReasonRegion      = "daytona_region"
)

var RequiredPermissions = []string{"write:sandboxes", "delete:sandboxes", "write:snapshots", "delete:snapshots"}

var snapshotEntrypoint = []string{"sleep", "infinity"}

var sandboxLimits = provider.ResourceLimits{MaxCPUMillis: 4000, MaxMemoryBytes: 8 << 30, MaxDiskBytes: 10 << 30}

var ErrSandboxMissing = errors.New("daytona: the instance's sandbox no longer exists; its data was only in the sandbox, so no empty sandbox is created in its place (rebuild from a snapshot)")

var ErrNetworkNotApplied = errors.New("daytona: the sandbox did not keep the network allow list (Tier 3 or above is required)")

type Driver struct {
	Allow        []string
	HTTP         *http.Client
	PollInterval time.Duration
	Templates    sandbox.TemplateRecorder
	Resolve      func(ctx context.Context, host string) ([]netip.Addr, error)
	Clock        clock.Clock

	registries singleflight.Group
	stopGate   sandbox.AttemptGate
}

var (
	_ sandbox.Driver                    = (*Driver)(nil)
	_ sandbox.DescriptorProvider        = (*Driver)(nil)
	_ sandbox.EphemeralAbsenceVerifier  = (*Driver)(nil)
	_ sandbox.StopStateInspector        = (*Driver)(nil)
	_ sandbox.Limits                    = (*Driver)(nil)
	_ sandbox.TokenDeliverer            = (*Driver)(nil)
	_ sandbox.EnsureTokenDriver         = (*Driver)(nil)
	_ sandbox.TemplatePreparer          = (*Driver)(nil)
	_ sandbox.TemplateRemover           = (*Driver)(nil)
	_ sandbox.AccountChecker            = (*Driver)(nil)
	_ sandbox.MigrationHandleDriver     = (*Driver)(nil)
	_ sandbox.HandleStateInspector      = (*Driver)(nil)
	_ sandbox.PlacementHandleDiscoverer = (*Driver)(nil)
)

func (*Driver) SupportsMigrationHandles() bool { return true }

func (d *Driver) Descriptor() domain.SandboxDriverDescriptor {
	desc, _ := domain.LookupSandboxDriverDescriptor(domain.SandboxDriverDaytona)
	return desc
}

func (d *Driver) AccountWarnings() map[string]string {
	return map[string]string{
		WarningNetworkTierUnknown: "the Daytona organization's network tier could not be read, so Tier 3 or above cannot be confirmed",
		WarningRegistryPermission: "the API key lacks " + RegistryPermission + ", so custom images cannot be used on this target",
	}
}

func (d *Driver) Capabilities() provider.Capabilities {
	return provider.Capabilities{
		Persistence: provider.PersistenceDisk, Hibernate: provider.HibernateStop, Access: provider.AccessInstanceTunnel,
		Egress: provider.EgressTunnel, Isolation: provider.IsolationProviderManaged, Hosting: provider.HostingSaaS,
		UserIsolation: true, CustomImage: true, Ephemeral: true, Fork: true,
		EgressProfiles: []string{"default", "hermetic"},
	}
}

func (d *Driver) Limits(sandbox.Target) provider.ResourceLimits { return sandboxLimits }

type APIError struct {
	Status  int
	Message string
	Kind    string
}

func (e *APIError) Error() string {
	msg := strings.TrimSpace(e.Kind + ": " + e.Message)
	switch e.Status {
	case http.StatusUnauthorized, http.StatusForbidden:
		msg = "the API key was rejected: " + e.Message
	case http.StatusTooManyRequests:
		msg = "rate limited by Daytona: " + e.Message
	}
	return fmt.Sprintf("daytona: HTTP %d %s", e.Status, strings.TrimSpace(strings.TrimSuffix(msg, ":")))
}

func parseAPIError(status int, raw []byte) *APIError {
	e := &APIError{Status: status}
	var body struct {
		Message json.RawMessage `json:"message"`
		Error   string          `json:"error"`
	}
	if json.Unmarshal(raw, &body) == nil {
		e.Kind = body.Error
		var s string
		var list []string
		switch {
		case json.Unmarshal(body.Message, &s) == nil:
			e.Message = s
		case json.Unmarshal(body.Message, &list) == nil:
			e.Message = strings.Join(list, "; ")
		}
	}
	if e.Message == "" && e.Kind == "" {
		e.Message = http.StatusText(status)
	}
	return e
}

func statusIs(err error, codes ...int) bool {
	var e *APIError
	return errors.As(err, &e) && slices.Contains(codes, e.Status)
}

type noRedirectTransport struct{ http.RoundTripper }

func (t noRedirectTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.RoundTripper.RoundTrip(req)
	if err != nil || resp == nil || resp.StatusCode < 300 || resp.StatusCode >= 400 {
		return resp, err
	}
	if resp.Body != nil {
		_ = resp.Body.Close()
	}
	return nil, &APIError{Status: resp.StatusCode, Message: "refusing redirect"}
}

func (d *Driver) client() *http.Client {
	client := d.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	c := *client
	if c.Transport == nil {
		c.Transport = http.DefaultTransport
	}
	c.Transport = noRedirectTransport{c.Transport}
	return &c
}

func (d *Driver) interval() time.Duration {
	if d.PollInterval <= 0 {
		return 2 * time.Second
	}
	return d.PollInterval
}

func (d *Driver) now() time.Time {
	if d.Clock == nil {
		return time.Now().UTC()
	}
	return d.Clock.Now()
}

func (d *Driver) do(ctx context.Context, t sandbox.Target, method, p string, body, out any) error {
	return d.call(ctx, t.APIKey, method, strings.TrimRight(t.Endpoint, "/")+p, body, out)
}

func (d *Driver) call(ctx context.Context, apiKey, method, u string, body, out any) error {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := d.client().Do(req)
	if err != nil {
		return fmt.Errorf("daytona: %s %s: %w", method, req.URL.Path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return fmt.Errorf("daytona: read response body: %w", err)
	}
	if resp.StatusCode >= 300 {
		e := parseAPIError(resp.StatusCode, raw)
		e.Message, e.Kind = sandbox.Redact(e.Message, apiKey), sandbox.Redact(e.Kind, apiKey)
		return e
	}
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("daytona: decode %s %s: %w", method, req.URL.Path, err)
		}
	}
	return nil
}

type apiKeyInfo struct {
	OrganizationID string     `json:"organizationId"`
	Permissions    []string   `json:"permissions"`
	ExpiresAt      *time.Time `json:"expiresAt"`
}

type organization struct {
	ID                          string  `json:"id"`
	SandboxLimitedNetworkEgress *bool   `json:"sandboxLimitedNetworkEgress"`
	Suspended                   bool    `json:"suspended"`
	SuspensionReason            string  `json:"suspensionReason"`
	MaxCPUPerSandbox            float64 `json:"maxCpuPerSandbox"`
	MaxMemoryPerSandbox         float64 `json:"maxMemoryPerSandbox"`
	MaxDiskPerSandbox           float64 `json:"maxDiskPerSandbox"`
	DefaultRegionID             string  `json:"defaultRegionId"`
}

type region struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func (d *Driver) Check(ctx context.Context, t sandbox.Target) provider.SandboxCheck {
	var key apiKeyInfo
	err := d.do(ctx, t, http.MethodGet, "/api-keys/current", nil, &key)
	var ae *APIError
	switch {
	case errors.As(err, &ae) && (ae.Status == http.StatusUnauthorized || ae.Status == http.StatusForbidden):
		return provider.SandboxCheck{Reachable: true, Error: "the API key was rejected"}
	case errors.As(err, &ae):
		return provider.SandboxCheck{Reachable: true, Error: ae.Error()}
	case err != nil:
		return provider.SandboxCheck{Error: err.Error()}
	}
	res := provider.SandboxCheck{Reachable: true, Authorized: true}
	if missing := missingPermissions(key.Permissions); len(missing) > 0 {
		res.Error = ReasonPermissions + ": the API key lacks " + strings.Join(missing, ", ")
		return res
	}
	if key.ExpiresAt != nil && key.ExpiresAt.Sub(d.now()) < keyExpiryWarning {
		res.Warnings = append(res.Warnings, WarningAPIKeyExpiring)
	}
	if !slices.Contains(key.Permissions, RegistryPermission) {
		res.Warnings = append(res.Warnings, WarningRegistryPermission)
	}
	var org organization
	err = errors.New("the API key has no organization")
	if key.OrganizationID != "" {
		err = d.do(ctx, t, http.MethodGet, "/organizations/"+url.PathEscape(key.OrganizationID), nil, &org)
	}
	switch {
	case err != nil && !statusIs(err, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound) && key.OrganizationID != "":
		res.Error = err.Error()
		return res
	case err != nil || org.SandboxLimitedNetworkEgress == nil:
		res.Warnings = append(res.Warnings, WarningNetworkTierUnknown)
	case *org.SandboxLimitedNetworkEgress:
		res.Error = ReasonNetworkTier + ": the Daytona organization's network restrictions (Tier 1 / 2) override sandbox settings, so instances cannot reach the platform; Tier 3 or above is required"
		return res
	}
	if org.Suspended {
		res.Error = ReasonSuspended + ": the Daytona organization is suspended"
		return res
	}
	if l := orgLimits(org); l != (provider.ResourceLimits{}) {
		res.Limits = &l
	}
	if want := t.Options[OptionRegion]; want != "" {
		var regions []region
		if err := d.do(ctx, t, http.MethodGet, "/regions", nil, &regions); err != nil {
			res.Error = err.Error()
			return res
		}
		ids := make([]string, 0, len(regions))
		for _, r := range regions {
			ids = append(ids, r.ID)
		}
		if !slices.Contains(ids, want) {
			sort.Strings(ids)
			res.Error = fmt.Sprintf("%s: region %q is not available to the organization (available: %s)", ReasonRegion, want, strings.Join(ids, ", "))
			return res
		}
	}
	return res
}

func missingPermissions(have []string) []string {
	var missing []string
	for _, p := range RequiredPermissions {
		if !slices.Contains(have, p) {
			missing = append(missing, p)
		}
	}
	return missing
}

func orgLimits(o organization) provider.ResourceLimits {
	return provider.ResourceLimits{
		MaxCPUMillis: int64(o.MaxCPUPerSandbox * 1000), MaxMemoryBytes: int64(o.MaxMemoryPerSandbox * (1 << 30)),
		MaxDiskBytes: int64(o.MaxDiskPerSandbox * (1 << 30)),
	}
}

type sandboxInfo struct {
	OrganizationID   string            `json:"organizationId"`
	ID               string            `json:"id"`
	Name             string            `json:"name"`
	Snapshot         string            `json:"snapshot"`
	State            string            `json:"state"`
	ErrorReason      string            `json:"errorReason"`
	Recoverable      bool              `json:"recoverable"`
	Labels           map[string]string `json:"labels"`
	NetworkBlockAll  bool              `json:"networkBlockAll"`
	NetworkAllowList string            `json:"networkAllowList"`
	DomainAllowList  string            `json:"domainAllowList"`
	AutoStopInterval float64           `json:"autoStopInterval"`
	AutoDestroyAt    string            `json:"autoDestroyAt"`
	ToolboxProxyURL  string            `json:"toolboxProxyUrl"`
}

const (
	stateStarted    = "started"
	stateStopped    = "stopped"
	stateArchived   = "archived"
	statePaused     = "paused"
	stateError      = "error"
	stateBuildFail  = "build_failed"
	stateDestroyed  = "destroyed"
	stateDestroying = "destroying"
)

var stable = []string{stateStarted, stateStopped, stateArchived, statePaused, stateError, stateBuildFail, stateDestroyed}

func SandboxName(instanceID string) string {
	return "og-" + strings.ToLower(strings.TrimPrefix(instanceID, "ins_"))
}

func (s *sandboxInfo) checkIdentity(t sandbox.Target, instanceID, expectedID string) error {
	name := SandboxName(instanceID)
	if !validResourceKey(s.ID) || (expectedID != "" && s.ID != expectedID) {
		return fmt.Errorf("daytona: cannot verify the original sandbox ID for %s", name)
	}
	if s.Name != name || s.Labels[LabelInstance] != instanceID || t.TenantID == "" || s.Labels[LabelTenant] != t.TenantID {
		return fmt.Errorf("daytona: sandbox %s is not labelled for instance %s; refusing to touch it", name, instanceID)
	}
	return nil
}

func (d *Driver) get(ctx context.Context, t sandbox.Target, instanceID, expectedID string) (*sandboxInfo, error) {
	var s sandboxInfo
	name := SandboxName(instanceID)
	err := d.do(ctx, t, http.MethodGet, "/sandbox/"+url.PathEscape(name), nil, &s)
	// external: Daytona resolves both names and IDs, and a name can disappear before its sandbox.
	byID := statusIs(err, http.StatusNotFound) && expectedID != "" && expectedID != name
	if byID {
		err = d.do(ctx, t, http.MethodGet, "/sandbox/"+url.PathEscape(expectedID), nil, &s)
	}
	if statusIs(err, http.StatusNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := s.checkIdentity(t, instanceID, expectedID); err != nil {
		return nil, err
	}
	if s.State == stateDestroyed {
		return nil, nil
	}
	if byID {
		return nil, fmt.Errorf("daytona: the original sandbox for %s is still present but its name is unavailable", name)
	}
	return &s, nil
}

func (d *Driver) waitStable(ctx context.Context, t sandbox.Target, instanceID, expectedID string, want ...string) (*sandboxInfo, error) {
	if len(want) == 0 {
		want = stable
	}
	for {
		s, err := d.get(ctx, t, instanceID, expectedID)
		if err != nil || s == nil || slices.Contains(want, s.State) {
			return s, err
		}
		expectedID = s.ID
		if !slices.Contains(want, stateError) && (s.State == stateError || s.State == stateBuildFail) {
			return s, fmt.Errorf("daytona: sandbox %s is %s: %s", s.Name, s.State, s.ErrorReason)
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("daytona: waiting for sandbox %s (%s): %w", SandboxName(instanceID), s.State, ctx.Err())
		case <-time.After(d.interval()):
		}
	}
}

func (d *Driver) Ensure(ctx context.Context, t sandbox.Target, r provider.EnsureRequest) error {
	return d.EnsureWithToken(ctx, t, r, "")
}

func (d *Driver) getByHandle(ctx context.Context, t sandbox.Target, instanceID, handle string) (*sandboxInfo, error) {
	if !validResourceKey(handle) {
		return nil, fmt.Errorf("daytona: invalid sandbox handle %q", handle)
	}
	var s sandboxInfo
	err := d.do(ctx, t, http.MethodGet, "/sandbox/"+url.PathEscape(handle), nil, &s)
	if statusIs(err, http.StatusNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := s.checkIdentity(t, instanceID, handle); err != nil {
		return nil, err
	}
	return &s, nil
}

func (d *Driver) ensureByHandle(ctx context.Context, t sandbox.Target, r provider.EnsureRequest, token, expectedHandle string) error {
	s, err := d.getByHandle(ctx, t, r.Instance.ID, expectedHandle)
	if err != nil {
		return err
	}
	if s == nil || s.State == stateDestroyed {
		return fmt.Errorf("%w: %s", ErrSandboxMissing, expectedHandle)
	}
	switch s.State {
	case stateStarted:
	case stateStopped, stateArchived, statePaused:
		if err := d.do(ctx, t, http.MethodPost, "/sandbox/"+url.PathEscape(expectedHandle)+"/start", nil, nil); err != nil && !statusIs(err, http.StatusConflict) {
			return err
		}
		after, err := d.getByHandle(ctx, t, r.Instance.ID, expectedHandle)
		if err != nil {
			return err
		}
		if after == nil || after.State != stateStarted {
			state := ""
			if after != nil {
				state = after.State
			}
			return fmt.Errorf("daytona: sandbox %s is not running after start (state=%q)", expectedHandle, state)
		}
		s = after
	default:
		return fmt.Errorf("daytona: sandbox %s is not running (state=%q)", expectedHandle, s.State)
	}
	if s.AutoDestroyAt != "" {
		return errors.New("daytona: sandbox has an enforced lifespan")
	}
	hasRuntimeSpec := r.Image != "" || len(r.Env) > 0 || token != ""
	if hasRuntimeSpec || len(d.Allow) > 0 {
		eg, err := d.platformEgress(ctx, sandbox.PlatformAddrs(r.Env, d.Allow))
		if err != nil {
			return err
		}
		var source *sandbox.Template
		if r.Image != "" {
			source, err = d.restartSource(ctx, t, r, s)
			if err != nil {
				return sandbox.ImagePrepareError(err)
			}
		}
		s, err = d.reconcile(ctx, t, s, eg)
		if err != nil {
			return err
		}
		if hasRuntimeSpec {
			if err := d.startInit(ctx, t, s, r.Env, eg, source); err != nil {
				return err
			}
			if token != "" {
				if err := d.deliverToken(ctx, t, r.Instance, token, s.ID, &eg, source); err != nil {
					return err
				}
			}
		}
	}
	if r.OnCreatedHandle != nil {
		r.OnCreatedHandle(s.ID)
	}
	return nil
}

func (d *Driver) EnsureWithToken(ctx context.Context, t sandbox.Target, r provider.EnsureRequest, token string) error {
	if r.Instance.TenantID == "" || r.Instance.TenantID != t.TenantID {
		return errors.New("daytona: sandbox tenant mismatch")
	}
	if expectedHandle := strings.TrimSpace(r.ExpectedProviderHandle); expectedHandle != "" {
		return d.ensureByHandle(ctx, t, r, token, expectedHandle)
	}
	eg, err := d.platformEgress(ctx, sandbox.PlatformAddrs(r.Env, d.Allow))
	if err != nil {
		return err
	}
	s, err := d.get(ctx, t, r.Instance.ID, "")
	if err != nil {
		return err
	}
	var source *sandbox.Template
	if s == nil {
		if !r.AllowCreateData {
			return fmt.Errorf("%w: %s", ErrSandboxMissing, SandboxName(r.Instance.ID))
		}
		source, err = d.snapshot(ctx, t, r.Image, r.Resources, r.RegistryAuth, true)
		if err != nil {
			return sandbox.ImagePrepareError(err)
		}
		s, err = d.create(ctx, t, r, eg, source)
	} else {
		source, err = d.restartSource(ctx, t, r, s)
		if err != nil {
			return sandbox.ImagePrepareError(err)
		}
		s, err = d.start(ctx, t, s, source)
	}
	if err != nil {
		return err
	}
	s, err = d.reconcile(ctx, t, s, eg)
	if err != nil {
		return err
	}
	if err := d.startInit(ctx, t, s, r.Env, eg, source); err != nil {
		return err
	}
	if token != "" {
		if err := d.deliverToken(ctx, t, r.Instance, token, s.ID, &eg, source); err != nil {
			return err
		}
	}
	if r.OnCreatedHandle != nil && s != nil && validResourceKey(s.ID) {
		r.OnCreatedHandle(s.ID)
	}
	return nil
}

func (d *Driver) create(ctx context.Context, t sandbox.Target, r provider.EnsureRequest, eg platformEgress, source *sandbox.Template) (*sandboxInfo, error) {
	if err := d.verifySource(ctx, t, source, nil); err != nil {
		return nil, err
	}
	var created sandboxInfo
	err := d.do(ctx, t, http.MethodPost, "/sandbox", d.createRequest(t, r, source, eg), &created)
	if err == nil {
		if created.Snapshot != "" && created.Snapshot != source.Name || created.OrganizationID != "" && accountDigest(created.OrganizationID) != source.ResourceAccount {
			return nil, sandbox.ImagePrepareError(sandbox.ErrTemplateIdentity)
		}
		if !validResourceKey(created.ID) {
			return nil, errors.New("daytona: invalid sandbox ID in create response")
		}
	} else if !statusIs(err, http.StatusConflict) {
		return nil, err
	}
	s, err := d.waitStable(ctx, t, r.Instance.ID, created.ID)
	if err != nil {
		return nil, err
	}
	if s == nil {
		return nil, fmt.Errorf("daytona: sandbox %s disappeared while starting", SandboxName(r.Instance.ID))
	}
	if err := d.verifySource(ctx, t, source, s); err != nil {
		return nil, err
	}
	switch {
	case s.State == stateError || s.State == stateBuildFail:
		err = fmt.Errorf("daytona: the new sandbox %s is %s: %s", s.Name, s.State, s.ErrorReason)
	case s.AutoDestroyAt != "":
		err = errors.New("daytona: the organization enforces a maximum sandbox lifespan (ttl), so Daytona would destroy the instance and its data; remove the lifespan limit for the region")
	case !networkMatches(s, eg):
		err = ErrNetworkNotApplied
	}
	if err != nil {
		if created.ID != "" {
			err = d.discard(ctx, t, s, err)
		}
		return nil, err
	}
	if s.State != stateStarted {
		return d.start(ctx, t, s, source)
	}
	return s, nil
}

func (d *Driver) discard(ctx context.Context, t sandbox.Target, s *sandboxInfo, cause error) error {
	if err := d.do(ctx, t, http.MethodDelete, "/sandbox/"+url.PathEscape(s.ID), nil, nil); err != nil && !statusIs(err, http.StatusNotFound) {
		return fmt.Errorf("%w (deleting the new sandbox %s also failed: %v)", cause, s.Name, err)
	}
	return cause
}

// external: Daytona treats an empty network allow list as unrestricted and persists creation-time env vars in its API.
// 不在创建体传 env：Daytona 会持久化并在接口返回创建期环境变量。
func (d *Driver) createRequest(t sandbox.Target, r provider.EnsureRequest, source *sandbox.Template, eg platformEgress) map[string]any {
	autoDelete := -1
	if r.Instance.IsEphemeral() {
		autoDelete = 0
	}
	body := map[string]any{
		"name":     SandboxName(r.Instance.ID),
		"snapshot": source.Name,
		// external: Daytona user field is metadata-only; the container still runs as the image root user.
		"labels": map[string]string{LabelInstance: r.Instance.ID, LabelTenant: r.Instance.TenantID, labelSnapshot: sourceLabel(source)},
		"public": false,
		// external: Daytona auto-stop only counts Toolbox, preview, and SSH activity, ignoring background processes and tunnel traffic.
		"autoStopInterval":    0,
		"autoArchiveInterval": autoArchiveMinutes,
		"autoDeleteInterval":  autoDelete,
	}
	if len(eg.allow) == 0 {
		body["networkBlockAll"] = true
	} else {
		body["networkAllowList"] = strings.Join(eg.allow, ",")
	}
	if region := t.Options[OptionRegion]; region != "" {
		body["target"] = region
	}
	return body
}

func networkMatches(s *sandboxInfo, eg platformEgress) bool {
	if strings.TrimSpace(s.DomainAllowList) != "" {
		return false
	}
	if len(eg.allow) == 0 {
		return s.NetworkBlockAll
	}
	return !s.NetworkBlockAll && slices.Equal(normalizeCIDRs(s.NetworkAllowList), normalizeCIDRs(strings.Join(eg.allow, ",")))
}

func normalizeCIDRs(list string) []string {
	var out []string
	for _, c := range strings.Split(list, ",") {
		if c = strings.TrimSpace(c); c != "" {
			out = append(out, c)
		}
	}
	sort.Strings(out)
	return slices.Compact(out)
}

func (d *Driver) start(ctx context.Context, t sandbox.Target, s *sandboxInfo, source *sandbox.Template) (*sandboxInfo, error) {
	id := s.Labels[LabelInstance]
	if s.State != stateDestroying && !slices.Contains(stable, s.State) {
		next, err := d.waitStable(ctx, t, id, s.ID)
		if err != nil {
			return nil, err
		}
		if next == nil {
			return nil, fmt.Errorf("daytona: sandbox %s disappeared while starting", s.Name)
		}
		s = next
	}
	if s.State != stateStarted && s.State != stateDestroying {
		current, err := d.get(ctx, t, id, s.ID)
		if err != nil {
			return nil, err
		}
		if current == nil || !matchesSource(source, current) {
			return nil, sandbox.ImagePrepareError(sandbox.ErrTemplateIdentity)
		}
		if current.State != s.State && current.State != stateStarted {
			return nil, fmt.Errorf("daytona: sandbox %s changed state before start", s.Name)
		}
		s = current
	}
	if err := d.verifySource(ctx, t, source, s); err != nil {
		return nil, err
	}
	switch s.State {
	case stateStarted:
		return s, nil
	case stateDestroying:
		return nil, fmt.Errorf("daytona: sandbox %s is being deleted", s.Name)
	case stateError, stateBuildFail:
		if !s.Recoverable {
			return nil, fmt.Errorf("daytona: sandbox %s is %s and not recoverable: %s", s.Name, s.State, s.ErrorReason)
		}
		if err := d.do(ctx, t, http.MethodPost, "/sandbox/"+url.PathEscape(s.ID)+"/recover", nil, nil); err != nil && !statusIs(err, http.StatusConflict) {
			return nil, err
		}
	default:
		if err := d.do(ctx, t, http.MethodPost, "/sandbox/"+url.PathEscape(s.ID)+"/start", nil, nil); err != nil && !statusIs(err, http.StatusConflict) {
			return nil, err
		}
	}
	next, err := d.waitStable(ctx, t, id, s.ID, stateStarted, stateError, stateBuildFail)
	if err != nil {
		return nil, err
	}
	if next == nil {
		return nil, fmt.Errorf("daytona: sandbox %s disappeared while starting", s.Name)
	}
	if err := d.verifySource(ctx, t, source, next); err != nil {
		return nil, err
	}
	if next.State != stateStarted {
		return nil, fmt.Errorf("daytona: sandbox %s did not start: %s %s", s.Name, next.State, next.ErrorReason)
	}
	return next, nil
}

func (d *Driver) reconcile(ctx context.Context, t sandbox.Target, s *sandboxInfo, eg platformEgress) (*sandboxInfo, error) {
	if s.AutoDestroyAt != "" {
		return nil, errors.New("daytona: sandbox has an enforced lifespan")
	}
	if !networkMatches(s, eg) {
		body := map[string]any{"networkAllowList": strings.Join(eg.allow, ","), "domainAllowList": ""}
		if len(eg.allow) == 0 {
			body = map[string]any{"networkBlockAll": true, "domainAllowList": ""}
		}
		updated := new(sandboxInfo)
		if err := d.do(ctx, t, http.MethodPost, "/sandbox/"+url.PathEscape(s.ID)+"/network-settings", body, updated); err != nil {
			return nil, fmt.Errorf("daytona: update the network allow list of %s: %w", s.Name, err)
		}
		if updated.ID != "" {
			if err := updated.checkIdentity(t, s.Labels[LabelInstance], s.ID); err != nil {
				return nil, err
			}
			if updated.State != stateStarted || !networkMatches(updated, eg) {
				return nil, ErrNetworkNotApplied
			}
		}
		updated, err := d.get(ctx, t, s.Labels[LabelInstance], s.ID)
		if err != nil {
			return nil, err
		}
		if updated == nil || updated.State != stateStarted || updated.AutoDestroyAt != "" || !networkMatches(updated, eg) {
			return nil, ErrNetworkNotApplied
		}
		updated.ToolboxProxyURL = cmp.Or(updated.ToolboxProxyURL, s.ToolboxProxyURL)
		s = updated
	}
	if s.AutoStopInterval != 0 {
		if err := d.do(ctx, t, http.MethodPost, "/sandbox/"+url.PathEscape(s.ID)+"/autostop/0", nil, nil); err != nil {
			return nil, fmt.Errorf("daytona: disable auto-stop of %s: %w", s.Name, err)
		}
		return d.runningSandbox(ctx, t, s.Labels[LabelInstance], s.ID, &eg)
	}
	return s, nil
}

func (d *Driver) Stop(ctx context.Context, t sandbox.Target, r provider.StopRequest) error {
	key := ""
	if r.AttemptID != "" {
		key = t.ID + "\x00" + r.Instance.ID + "\x00" + r.AttemptID
	}
	return d.stopGate.Do(ctx, key, func() error {
		return d.stopOnce(ctx, t, r)
	})
}

func (d *Driver) stopOnce(ctx context.Context, t sandbox.Target, r provider.StopRequest) error {
	var (
		s   *sandboxInfo
		err error
	)
	if handle := strings.TrimSpace(r.ProviderHandle); handle != "" {
		s, err = d.getByHandle(ctx, t, r.Instance.ID, handle)
		if err == nil && s != nil && s.State == stateDestroyed {
			s = nil
		}
	} else {
		s, err = d.get(ctx, t, r.Instance.ID, "")
	}
	if err != nil {
		return fmt.Errorf("%w: %w", provider.ErrStopNotDispatched, err)
	}
	if s == nil {
		if r.AllowAbsent {
			return nil
		}
		return fmt.Errorf("%w: %w (%s)", provider.ErrStopNotDispatched, ErrSandboxMissing, r.Instance.ID)
	}
	if s.State != stateDestroying && !slices.Contains(stable, s.State) {
		if s, err = d.waitStable(ctx, t, r.Instance.ID, s.ID); err != nil {
			return fmt.Errorf("%w: %w", provider.ErrStopNotDispatched, err)
		}
		if s == nil {
			if r.AllowAbsent {
				return nil
			}
			return fmt.Errorf("%w: %w (%s)", provider.ErrStopNotDispatched, ErrSandboxMissing, r.Instance.ID)
		}
	}
	if s.State != stateStarted && s.State != statePaused {
		if s.State == stateStopped || s.State == stateArchived {
			return nil
		}
		return fmt.Errorf("%w: daytona: stop state %s is unconfirmed for sandbox %s", provider.ErrStopNotDispatched, s.State, s.Name)
	}
	if r.AllowStop != nil {
		allow, ferr := r.AllowStop(ctx)
		if ferr != nil {
			return fmt.Errorf("%w: %w", provider.ErrStopNotDispatched, ferr)
		}
		if !allow {
			return provider.ErrStaleStop
		}
	}
	if err := d.do(ctx, t, http.MethodPost, "/sandbox/"+url.PathEscape(s.ID)+"/stop", nil, nil); err != nil && !statusIs(err, http.StatusConflict) {
		var ae *APIError
		if errors.As(err, &ae) && ae.Status >= 400 && ae.Status < 500 && ae.Status != http.StatusRequestTimeout && ae.Status != http.StatusTooManyRequests {
			return fmt.Errorf("%w: %w", provider.ErrStopNotDispatched, err)
		}
		return err
	}
	s, err = d.waitStable(ctx, t, r.Instance.ID, s.ID, stateStopped, stateArchived, stateDestroyed)
	if err != nil {
		return err
	}
	if s == nil {
		if r.AllowAbsent {
			return nil
		}
		return fmt.Errorf("%w (%s)", ErrSandboxMissing, r.Instance.ID)
	}
	return nil
}

func (d *Driver) IsStopped(ctx context.Context, t sandbox.Target, inst provider.Instance) (stopped, known bool, err error) {
	s, err := d.get(ctx, t, inst.ID, "")
	if err != nil {
		return false, false, err
	}
	if s == nil {
		return false, false, nil
	}
	switch s.State {
	case stateStopped, stateArchived:
		return true, true, nil
	case stateStarted:
		return false, true, nil
	default:
		return false, false, nil
	}
}

func (d *Driver) Delete(ctx context.Context, t sandbox.Target, r provider.DeleteRequest) error {
	if r.KeepData {
		return provider.ErrDataNotProtected
	}
	if handle := strings.TrimSpace(r.ProviderHandle); handle != "" {
		s, err := d.getByHandle(ctx, t, r.Instance.ID, handle)
		if err != nil || s == nil || s.State == stateDestroyed || s.State == stateDestroying {
			return err
		}
		if err := d.do(ctx, t, http.MethodDelete, "/sandbox/"+url.PathEscape(handle), nil, nil); err != nil && !statusIs(err, http.StatusNotFound) {
			return err
		}
		return nil
	}
	s, err := d.get(ctx, t, r.Instance.ID, "")
	if err != nil || s == nil {
		return err
	}
	if r.OnDiscoveredHandle != nil {
		r.OnDiscoveredHandle(s.ID)
		return fmt.Errorf("%w: %s", provider.ErrDiscoveredHandleRequiresPersist, s.ID)
	}
	if s.State != stateDestroying && !slices.Contains(stable, s.State) {
		if s, err = d.waitStable(ctx, t, r.Instance.ID, s.ID, append(slices.Clone(stable), stateDestroying)...); err != nil || s == nil {
			return err
		}
	}
	if s.State != stateDestroying {
		if err := d.do(ctx, t, http.MethodDelete, "/sandbox/"+url.PathEscape(s.ID), nil, nil); err != nil && !statusIs(err, http.StatusNotFound) {
			return err
		}
	}
	expectedID := s.ID
	for {
		s, err := d.get(ctx, t, r.Instance.ID, expectedID)
		if err != nil || s == nil {
			return err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("daytona: waiting for sandbox %s to be deleted (%s): %w", s.Name, s.State, ctx.Err())
		case <-time.After(d.interval()):
		}
	}
}

func (d *Driver) VerifyEphemeralAbsent(ctx context.Context, t sandbox.Target, inst provider.Instance, providerHandle string) (bool, error) {
	if inst.TenantID == "" || t.TenantID != inst.TenantID {
		return false, errors.New("daytona: sandbox handle ownership could not be verified")
	}
	if providerHandle != "" && providerHandle != SandboxName(inst.ID) {
		if !validResourceKey(providerHandle) {
			return false, errors.New("daytona: sandbox handle ownership could not be verified")
		}
		var s sandboxInfo
		err := d.do(ctx, t, http.MethodGet, "/sandbox/"+url.PathEscape(providerHandle), nil, &s)
		if err == nil {
			if err := s.checkIdentity(t, inst.ID, providerHandle); err != nil {
				return false, err
			}
			if s.State != stateDestroyed {
				return false, nil
			}
		}
		if err != nil && !statusIs(err, http.StatusNotFound) {
			return false, err
		}
	}
	s, err := d.get(ctx, t, inst.ID, "")
	if err != nil {
		return false, err
	}
	return s == nil, nil
}

func (d *Driver) DiscoverHandle(ctx context.Context, t sandbox.Target, inst provider.Instance) (string, bool, error) {
	s, err := d.get(ctx, t, inst.ID, "")
	if err != nil || s == nil {
		return "", false, err
	}
	return s.ID, true, nil
}

func (d *Driver) InspectHandleState(ctx context.Context, t sandbox.Target, inst provider.Instance, providerHandle string) (sandbox.HandleState, error) {
	handle := strings.TrimSpace(providerHandle)
	if handle == "" {
		return sandbox.HandleStateUnknown, errors.New("daytona: provider handle is required to inspect state")
	}
	s, err := d.getByHandle(ctx, t, inst.ID, handle)
	if err != nil {
		return sandbox.HandleStateUnknown, err
	}
	if s == nil {
		return sandbox.HandleStateAbsent, nil
	}
	switch s.State {
	case stateStarted:
		return sandbox.HandleStateRunning, nil
	case stateStopped, stateArchived, statePaused:
		return sandbox.HandleStateStopped, nil
	case stateDestroyed:
		return sandbox.HandleStateAbsent, nil
	case stateError, stateBuildFail:
		return sandbox.HandleStateFailed, nil
	case stateDestroying, "starting", "stopping", "creating", "archiving", "restoring", "resizing", "pulling_snapshot", "pending_build", "building_snapshot":
		return sandbox.HandleStateTransitioning, nil
	default:
		return sandbox.HandleStateUnknown, nil
	}
}

type platformEgress struct {
	// external: Daytona networkAllowList only accepts IPv4 CIDRs and allows at most 10 entries.
	allow []string
	pins  []string
}

var hostnameRE = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]{0,252})$`)

const maxAllowList = 10

func (d *Driver) platformEgress(ctx context.Context, addrs []string) (platformEgress, error) {
	var eg platformEgress
	add := func(list *[]string, v string) {
		if !slices.Contains(*list, v) {
			*list = append(*list, v)
		}
	}
	for _, a := range addrs {
		host, _, err := net.SplitHostPort(a)
		if err != nil {
			return platformEgress{}, fmt.Errorf("daytona: invalid platform address %q", a)
		}
		var ip netip.Addr
		if parsed, err := netip.ParseAddr(host); err == nil {
			ip = parsed.Unmap()
		} else {
			if !hostnameRE.MatchString(host) {
				return platformEgress{}, fmt.Errorf("daytona: invalid platform host %q", host)
			}
			ips, err := d.resolve(ctx, host)
			if err != nil || len(ips) == 0 {
				return platformEgress{}, fmt.Errorf("daytona: the platform host %s has no IPv4 address; Daytona sandboxes only allow platform addresses by IPv4: %v", host, err)
			}
			ip = ips[0]
			add(&eg.pins, ip.String()+" "+host)
		}
		if err := allowable(ip); err != nil {
			return platformEgress{}, err
		}
		add(&eg.allow, ip.String()+"/32")
	}
	if len(eg.allow) > maxAllowList {
		return platformEgress{}, fmt.Errorf("daytona: %d platform addresses exceed Daytona's network allow list limit of %d", len(eg.allow), maxAllowList)
	}
	return eg, nil
}

func allowable(ip netip.Addr) error {
	switch {
	case !ip.Is4():
		return fmt.Errorf("daytona: the platform address %s is not IPv4; Daytona's network allow list only accepts IPv4", ip)
	case ip.IsLoopback(), egress.ForbiddenAddr(ip):
		return fmt.Errorf("daytona: the platform address %s cannot be allowed (loopback, link-local or reserved)", ip)
	}
	return nil
}

func (d *Driver) resolve(ctx context.Context, host string) ([]netip.Addr, error) {
	rctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var ips []netip.Addr
	var err error
	if d.Resolve != nil {
		ips, err = d.Resolve(rctx, host)
	} else {
		ips, err = net.DefaultResolver.LookupNetIP(rctx, "ip4", host)
	}
	out := ips[:0:0]
	for _, ip := range ips {
		if ip = ip.Unmap(); ip.Is4() {
			out = append(out, ip)
		}
	}
	return out, err
}

// external: Daytona /run is not tmpfs and persists files into 7-day archive storage, so mount tmpfs for keys and verify PID cmdline.
// 私钥目录挂 tmpfs 防停止/7天归档时落盘至 Daytona 对象存储（冷启动用新令牌重注册），setsid 脱离 Toolbox 会话。
const startScript = `{
  if [ -f /etc/hosts ]; then
    grep -v ' # opengent-platform$' /etc/hosts 2>/dev/null
    rc=$?
    if [ "$rc" -gt 1 ]; then exit 1; fi
  fi
  for l in "$@"; do printf '%s # opengent-platform\n' "$l"; done
} >/etc/hosts.opengent || exit 1
cat /etc/hosts.opengent >/etc/hosts || exit 1
rm -f /etc/hosts.opengent
og_mount_tmpfs() {
  d="$1"; opts="$2"; label="$3"; uid="$4"; gid="$5"
  case "$d" in
    /var/lib/opengent-runtime)
      for p in /var /var/lib "$d"; do [ ! -L "$p" ] || exit 1; done ;;
    /run/opengent/*)
      for p in /run /run/opengent "$d"; do [ ! -L "$p" ] || exit 1; done ;;
    *)
      [ ! -L "$d" ] || exit 1 ;;
  esac
  if ! grep -qs " $d tmpfs " /proc/mounts; then
    mkdir -p "$d" || exit 1
    [ ! -L "$d" ] || exit 1
    mount -t tmpfs -o "$opts" "$label" "$d" || exit 1
  fi
  grep -Fqs " $d tmpfs " /proc/mounts || exit 1
  opts_seen=$(awk -v d="$d" '$2==d && $3=="tmpfs" {print $4; count++} index($2,d"/")==1 {count++} END {if (count!=1) exit 1}' /proc/mounts) || exit 1
  for required in nosuid nodev noexec; do case ",$opts_seen," in *,"$required",*) ;; *) exit 1;; esac; done
  case ",$opts_seen," in *,ro,*) exit 1;; esac
  chmod 0700 "$d" && chown "$uid:$gid" "$d" || exit 1
  [ "$(stat -c %a "$d")" = 700 ] && [ "$(stat -c %u "$d")" = "$uid" ] && [ "$(stat -c %g "$d")" = "$gid" ] || exit 1
  df -Pk "$d" | awk 'END {if ($2 < 1 || $2 > 16384) exit 1}' || exit 1
}
og_mount_tmpfs /var/lib/opengent-runtime mode=0700,uid=10002,gid=10002,size=16m,nosuid,nodev,noexec og-runtime 10002 10002
og_mount_tmpfs /run/opengent/secrets mode=0700,uid=10001,gid=10001,size=16m,nosuid,nodev,noexec og-secrets 10001 10001
og_mount_tmpfs /run/opengent/t3-ephemeral mode=0700,uid=10001,gid=10001,size=16m,nosuid,nodev,noexec og-t3-ephemeral 10001 10001
p=/run/opengent-init.pid
if [ -f "$p" ]; then
  pid=$(cat "$p")
  if [ -n "$pid" ] && kill -0 "$pid" 2>/dev/null && grep -q og-init "/proc/$pid/cmdline" 2>/dev/null; then exit 0; fi
fi
init=/opt/opengent/runtime/og-init
if command -v tini >/dev/null 2>&1; then set -- tini -s -- "$init"; else set -- "$init"; fi
setsid "$@" </dev/null >>/var/log/opengent-init.log 2>&1 &
echo $! >"$p"`

const tokenEnv = e2bwire.TokenDeliveryEnv //nolint:gosec // 环境变量名，不是凭据

var tokenScript = fmt.Sprintf(`r=%s
d=%s
f=%s
t="$d/.bootstrap-token.tmp"
for p in /var /var/lib "$r" "$d" "$f" "$t"; do
  [ ! -L "$p" ] || exit 2
done
grep -qs " $r tmpfs " /proc/mounts || exit 3
opts_seen=$(awk -v d="$r" '$2==d && $3=="tmpfs" {print $4; count++} index($2,d"/")==1 {count++} END {if (count!=1) exit 1}' /proc/mounts) || exit 3
case ",$opts_seen," in *,nosuid,*) ;; *) exit 3;; esac
case ",$opts_seen," in *,nodev,*) ;; *) exit 3;; esac
case ",$opts_seen," in *,noexec,*) ;; *) exit 3;; esac
case ",$opts_seen," in *,ro,*) exit 3;; esac
df -Pk "$r" | awk 'END {if ($2 < 1 || $2 > 16384) exit 1}' || exit 3
if [ -s "$d/instance.pem" ] && [ ! -e "$d/.needs-token" ]; then exit 0; fi
umask 077
[ -d "$d" ] || install -d -m 0700 -o og-runtime -g og-runtime "$d" || exit 1
chmod 0700 "$d" && chown 10002:10002 "$d" || exit 1
[ "$(stat -c %%a "$d")" = 700 ] && [ "$(stat -c %%u "$d")" = 10002 ] && [ "$(stat -c %%g "$d")" = 10002 ] || exit 1
for p in /var /var/lib "$r" "$d" "$f" "$t"; do
  [ ! -L "$p" ] || exit 2
done
rm -f "$t" || exit 1
printf %%s "$%s" >"$t" && chown 10002:10002 "$t" && chmod 0600 "$t" && mv -f "$t" "$f"`,
	path.Dir(path.Dir(sandbox.TokenFile)), path.Dir(sandbox.TokenFile), sandbox.TokenFile, tokenEnv)

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func InitCommand(pins []string) string {
	var b strings.Builder
	b.WriteString("set --")
	for _, p := range pins {
		b.WriteString(" " + shellQuote(p))
	}
	b.WriteString("\n" + startScript)
	return b.String()
}

func (d *Driver) startInit(ctx context.Context, t sandbox.Target, s *sandboxInfo, env map[string]string, eg platformEgress, source *sandbox.Template) error {
	clean := maps.Clone(env)
	if clean == nil {
		clean = map[string]string{}
	}
	delete(clean, sandbox.TokenEnv)
	clean["OPENGENT_TUNNEL_TOKEN_DELIVERY"] = "file"
	clean["OPENGENT_IDENTITY_DIR"] = "/var/lib/opengent-runtime/identity"
	clean["OPENGENT_AGENT_UID"], clean["OPENGENT_AGENT_GID"] = "10001", "10001"
	clean["OPENGENT_RUNTIME_UID"], clean["OPENGENT_RUNTIME_GID"] = "10002", "10002"
	if err := d.exec(ctx, t, s, InitCommand(eg.pins), clean, &eg, source); err != nil {
		return fmt.Errorf("daytona: start og-init in %s: %w", s.Name, err)
	}
	return nil
}

func (d *Driver) DeliverToken(ctx context.Context, t sandbox.Target, inst provider.Instance, token string) error {
	return d.deliverToken(ctx, t, inst, token, "", nil, nil)
}

func (d *Driver) runningSandbox(ctx context.Context, t sandbox.Target, instanceID, expectedID string, eg *platformEgress) (*sandboxInfo, error) {
	s, err := d.get(ctx, t, instanceID, expectedID)
	if err != nil {
		return nil, err
	}
	if s == nil || s.State != stateStarted {
		return nil, fmt.Errorf("daytona: the sandbox of %s is not running", instanceID)
	}
	if s.AutoDestroyAt != "" || s.AutoStopInterval != 0 {
		return nil, errors.New("daytona: automatic stop or destruction is enabled")
	}
	if eg != nil && !networkMatches(s, *eg) {
		return nil, ErrNetworkNotApplied
	}
	return s, nil
}

func (d *Driver) deliverToken(ctx context.Context, t sandbox.Target, inst provider.Instance, token, expectedID string, eg *platformEgress, source *sandbox.Template) error {
	if inst.TenantID != "" && inst.TenantID != t.TenantID {
		return errors.New("daytona: sandbox tenant mismatch")
	}
	s, err := d.runningSandbox(ctx, t, inst.ID, expectedID, eg)
	if err != nil {
		return err
	}
	if source == nil {
		if _, err := d.toolboxBase(ctx, t, s); err != nil {
			return err
		}
		source, err = d.deliverySource(ctx, t, s)
		if err != nil {
			return sandbox.ImagePrepareError(err)
		}
	}
	return sandbox.RedactError(d.exec(ctx, t, s, tokenScript, map[string]string{tokenEnv: token}, eg, source), token)
}

type execResult struct {
	ExitCode int    `json:"exitCode"`
	Result   string `json:"result"`
}

func (d *Driver) exec(ctx context.Context, t sandbox.Target, s *sandboxInfo, command string, env map[string]string, eg *platformEgress, source *sandbox.Template) error {
	body := map[string]any{"command": command, "cwd": "/", "timeout": execTimeout}
	if len(env) > 0 {
		body["envs"] = env
	}
	var last error
	for attempt := range 10 {
		if attempt > 0 {
			current, err := d.runningSandbox(ctx, t, s.Labels[LabelInstance], s.ID, eg)
			if err != nil {
				return err
			}
			s = current
		}
		base, err := d.toolboxBase(ctx, t, s)
		if err != nil {
			return err
		}
		if source != nil {
			if !matchesSource(source, s) {
				return sandbox.ImagePrepareError(sandbox.ErrTemplateIdentity)
			}
			current, err := d.runningSandbox(ctx, t, s.Labels[LabelInstance], s.ID, eg)
			if err != nil {
				return err
			}
			if err := d.verifySource(ctx, t, source, current); err != nil {
				return err
			}
		}
		var res execResult
		err = d.call(ctx, t.APIKey, http.MethodPost, base+"/process/execute", body, &res)
		if err == nil {
			if res.ExitCode != 0 {
				return fmt.Errorf("exit code %d: %s", res.ExitCode, strings.TrimSpace(res.Result[:min(len(res.Result), 500)]))
			}
			return nil
		}
		var ae *APIError
		if errors.As(err, &ae) && ae.Status != http.StatusNotFound && ae.Status < 500 {
			return err
		}
		last = err
		if attempt == 9 {
			break
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%w (last error: %v)", ctx.Err(), last)
		case <-time.After(max(d.interval(), 10*time.Millisecond)):
		}
	}
	return last
}

func (d *Driver) toolboxBase(ctx context.Context, t sandbox.Target, s *sandboxInfo) (string, error) {
	return d.ToolboxBaseURL(ctx, t, s.ID, s.ToolboxProxyURL)
}

func (d *Driver) ToolboxBaseURL(ctx context.Context, t sandbox.Target, sandboxID, proxyURL string) (string, error) {
	if !validResourceKey(sandboxID) {
		return "", errors.New("daytona: invalid sandbox ID for toolbox")
	}
	ep, ok := parseBaseURL(t.Endpoint)
	if !ok {
		return "", errors.New("daytona: invalid control endpoint")
	}
	if proxyURL == "" {
		var u struct {
			URL string `json:"url"`
		}
		if err := d.do(ctx, t, http.MethodGet, "/sandbox/"+sandboxID+"/toolbox-proxy-url", nil, &u); err != nil && !statusIs(err, http.StatusNotFound) {
			return "", err
		}
		proxyURL = cmp.Or(u.URL, defaultToolbox)
	}
	u, ok := parseBaseURL(proxyURL)
	if !ok {
		return "", errors.New("daytona: invalid toolbox URL")
	}
	if u.Scheme != ep.Scheme || u.Host != ep.Host {
		if u.Scheme != "https" {
			return "", errors.New("daytona: refusing to send the API key to a non-https toolbox URL")
		}
		if ep.Scheme+"://"+ep.Host != cloudOrigin || u.String() != defaultToolbox {
			return "", errors.New("daytona: refusing to send the API key to an untrusted toolbox URL")
		}
	}
	return u.String() + "/" + sandboxID, nil
}

func parseBaseURL(raw string) (*url.URL, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || strings.ContainsAny(raw, "?#") || strings.HasSuffix(u.Host, ":") {
		return nil, false
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return nil, false
	}
	u.Path = strings.TrimRight(u.Path, "/")
	if u.RawPath != "" || strings.ContainsAny(u.Path, "\\%") || (u.Path != "" && path.Clean(u.Path) != u.Path) {
		return nil, false
	}
	u.Host = strings.ToLower(u.Host)
	if u.Scheme == "https" {
		u.Host = strings.TrimSuffix(u.Host, ":443")
	} else {
		u.Host = strings.TrimSuffix(u.Host, ":80")
	}
	return u, true
}

type snapshotInfo struct {
	CPU         int64  `json:"cpu"`
	Memory      int64  `json:"mem"`
	Disk        int64  `json:"disk"`
	ImageName   string `json:"imageName"`
	ID          string `json:"id"`
	Name        string `json:"name"`
	State       string `json:"state"`
	ErrorReason string `json:"errorReason"`
}

// external: Daytona snapshot names are org-unique but region-scoped and determine sandbox resources.
func SnapshotName(image, region string, res provider.Resources) (name string, cpus, memGiB, diskGiB int64) {
	cpus = max((res.CPUMillis+999)/1000, 1)
	memGiB = max((res.MemoryBytes+(1<<30)-1)>>30, 1)
	diskGiB = (res.DiskBytes + (1 << 30) - 1) >> 30
	if diskGiB <= 0 {
		diskGiB = sandboxLimits.MaxDiskBytes >> 30
	}
	sum := sha256.Sum256([]byte(image + "\x00" + region))
	return fmt.Sprintf("opengent-%s-c%d-m%d-d%d", hex.EncodeToString(sum[:6]), cpus, memGiB, diskGiB), cpus, memGiB, diskGiB
}

func validImage(image string) error {
	if strings.Contains(image, "@sha256:") {
		return nil
	}
	last := image[strings.LastIndex(image, "/")+1:]
	_, tag, ok := strings.Cut(last, ":")
	if !ok || tag == "" {
		return fmt.Errorf("daytona: the image %s needs a version tag or digest", image)
	}
	if tag == "latest" || tag == "lts" || tag == "stable" {
		return fmt.Errorf("daytona: the image tag %q is not accepted by Daytona; use a version tag or digest", tag)
	}
	return nil
}

func (d *Driver) Prepare(ctx context.Context, t sandbox.Target, image string, res provider.Resources) error {
	if exceedsLimits(res) {
		return nil
	}
	_, err := d.snapshot(ctx, t, image, res, nil, false)
	return err
}

func exceedsLimits(res provider.Resources) bool {
	return res.CPUMillis > sandboxLimits.MaxCPUMillis || res.MemoryBytes > sandboxLimits.MaxMemoryBytes || res.DiskBytes > sandboxLimits.MaxDiskBytes
}

func (d *Driver) snapshotAccount(ctx context.Context, t sandbox.Target) (string, error) {
	var key apiKeyInfo
	if err := d.do(ctx, t, http.MethodGet, "/api-keys/current", nil, &key); err != nil {
		return "", sandbox.RedactError(err, t.APIKey)
	}
	if !validResourceKey(key.OrganizationID) {
		return "", sandbox.ErrTemplateIdentity
	}
	return accountDigest(key.OrganizationID), nil
}

func (d *Driver) observeSnapshot(ctx context.Context, t sandbox.Target, rec *sandbox.Template) error {
	if err := sandbox.ObserveTemplate(ctx, d.Templates, t, rec); err != nil {
		return err
	}
	prior := rec.Prior
	if prior == nil || !prior.Bound {
		return nil
	}
	account, err := d.snapshotAccount(ctx, t)
	if err != nil {
		return err
	}
	rec.ResourceAccount = account
	if prior.CredentialChanged {
		if err := sandbox.ObserveTemplate(ctx, d.Templates, t, rec); err != nil {
			return err
		}
		if rec.Prior.Version != prior.Version || (prior.ResourceID != "" && rec.Prior.ResourceID != prior.ResourceID) {
			return sandbox.ErrTemplateIdentity
		}
	}
	if !rec.Prior.Bound || !validResourceKey(rec.Prior.ResourceID) || rec.Prior.ResourceAccount != account {
		return sandbox.ErrTemplateIdentity
	}
	return nil
}

func accountDigest(org string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(org))) }

// external: Daytona may accept a create request and lose its reply. Retain the source across retries.
func sourceLabel(source *sandbox.Template) string {
	bound := source.Prior != nil && source.Prior.Bound
	identity := fmt.Sprintf("%s\x00%s\x00%s\x00%t", source.Name, source.ResourceID, source.ResourceAccount, bound)
	return fmt.Sprintf("%x", sha256.Sum256([]byte(identity)))
}

func matchesSource(source *sandbox.Template, s *sandboxInfo) bool {
	label, present := s.Labels[labelSnapshot]
	return s.Snapshot == source.Name && validResourceKey(s.OrganizationID) && accountDigest(s.OrganizationID) == source.ResourceAccount && (!present || label == sourceLabel(source))
}

func (d *Driver) restartSource(ctx context.Context, t sandbox.Target, r provider.EnsureRequest, s *sandboxInfo) (*sandbox.Template, error) {
	name, cpus, memGiB, _ := SnapshotName(r.Image, t.Options[OptionRegion], r.Resources)
	if s.Snapshot != name {
		return nil, sandbox.ErrTemplateIdentity
	}
	rec := sandbox.Template{Name: name, Image: r.Image, CPUCount: cpus, MemoryMB: memGiB << 10}
	if err := d.observeSnapshot(ctx, t, &rec); err != nil {
		return nil, err
	}
	if rec.Prior != nil && rec.Prior.Bound {
		if rec.Prior.Status == "failed" {
			return nil, sandbox.ErrTemplateIdentity
		}
		rec.ResourceID = rec.Prior.ResourceID
	} else {
		if rec.Prior != nil && r.RegistryAuth.Robot() {
			return nil, sandbox.ErrTemplateIdentity
		}
		account, err := d.snapshotAccount(ctx, t)
		if err != nil {
			return nil, err
		}
		rec.ResourceAccount = account
	}
	current, err := d.getSnapshot(ctx, t, name, r.Image)
	if err != nil {
		return nil, err
	}
	if current == nil || current.failed() || current.State == "removing" || rec.ResourceID != "" && current.ID != rec.ResourceID {
		return nil, sandbox.ErrTemplateIdentity
	}
	rec.ResourceID = current.ID
	if !matchesSource(&rec, s) {
		return nil, sandbox.ErrTemplateIdentity
	}
	return &rec, nil
}

func (d *Driver) deliverySource(ctx context.Context, t sandbox.Target, s *sandboxInfo) (*sandbox.Template, error) {
	if !validResourceKey(s.Snapshot) {
		return nil, sandbox.ErrTemplateIdentity
	}
	var snap snapshotInfo
	if err := d.do(ctx, t, http.MethodGet, "/snapshots/"+url.PathEscape(s.Snapshot), nil, &snap); err != nil {
		if statusIs(err, http.StatusNotFound) {
			return nil, sandbox.ErrTemplateIdentity
		}
		return nil, err
	}
	if snap.ImageName == "" || !snap.matches(s.Snapshot, snap.ImageName) {
		return nil, sandbox.ErrTemplateIdentity
	}
	req := provider.EnsureRequest{Image: snap.ImageName, Resources: provider.Resources{CPUMillis: snap.CPU * 1000, MemoryBytes: snap.Memory << 30, DiskBytes: snap.Disk << 30}}
	source, err := d.restartSource(ctx, t, req, s)
	if err != nil {
		return nil, err
	}
	if source.ResourceID != snap.ID {
		return nil, sandbox.ErrTemplateIdentity
	}
	return source, nil
}

// external: Daytona may deactivate a snapshot after sandbox creation.
func (d *Driver) verifySource(ctx context.Context, t sandbox.Target, source *sandbox.Template, s *sandboxInfo) error {
	if s != nil && !matchesSource(source, s) {
		return sandbox.ImagePrepareError(sandbox.ErrTemplateIdentity)
	}
	account, err := d.snapshotAccount(ctx, t)
	if err != nil {
		return sandbox.ImagePrepareError(err)
	}
	if account != source.ResourceAccount {
		return sandbox.ImagePrepareError(sandbox.ErrTemplateIdentity)
	}
	current, err := d.getSnapshot(ctx, t, source.Name, source.Image)
	if err != nil {
		return sandbox.ImagePrepareError(err)
	}
	if current == nil || current.ID != source.ResourceID || current.failed() || current.State == "removing" || s == nil && current.State != "active" {
		return sandbox.ImagePrepareError(sandbox.ErrTemplateIdentity)
	}
	check := *source
	if err := sandbox.ObserveTemplate(ctx, d.Templates, t, &check); err != nil {
		return sandbox.ImagePrepareError(err)
	}
	if (check.Prior == nil) != (source.Prior == nil) || check.Prior != nil && *check.Prior != *source.Prior {
		return sandbox.ImagePrepareError(sandbox.ErrTemplateIdentity)
	}
	return nil
}

func (d *Driver) snapshot(ctx context.Context, t sandbox.Target, image string, res provider.Resources, auth *provider.RegistryAuth, forCreate bool) (*sandbox.Template, error) {
	if exceedsLimits(res) {
		return nil, errors.New("daytona: the instance class exceeds Daytona's per-sandbox limits (4 vCPU / 8 GiB / 10 GiB)")
	}
	if err := validImage(image); err != nil {
		return nil, err
	}
	name, cpus, memGiB, diskGiB := SnapshotName(image, t.Options[OptionRegion], res)
	rec := sandbox.Template{Name: name, Image: image, CPUCount: cpus, MemoryMB: memGiB << 10}
	if err := d.observeSnapshot(ctx, t, &rec); err != nil {
		return nil, err
	}
	if forCreate && rec.ResourceAccount == "" {
		account, err := d.snapshotAccount(ctx, t)
		if err != nil {
			return nil, err
		}
		rec.ResourceAccount = account
	}
	var secrets []string
	if auth != nil {
		secrets = []string{auth.Password, auth.Token}
	}
	s, err := d.getSnapshot(ctx, t, name, image)
	if err != nil {
		return nil, err
	}
	prior := rec.Prior
	if prior != nil && prior.Bound {
		if s == nil {
			if err := d.confirmSnapshotAbsent(ctx, t, prior.ResourceID); err != nil {
				return nil, err
			}
		} else if s.ID != prior.ResourceID {
			return nil, sandbox.ErrTemplateIdentity
		}
	}
	if s != nil && s.State == "removing" {
		if err := d.waitSnapshotGone(ctx, t, s); err != nil {
			return nil, err
		}
		s = nil
	}
	if s != nil && prior != nil && prior.Bound && prior.Status == "failed" {
		if s.ID != prior.ResourceID || !s.failed() {
			return nil, sandbox.ErrTemplateIdentity
		}
		failed := rec
		failed.ResourceID, failed.Status = prior.ResourceID, prior.Status
		if err := d.RemoveTemplate(ctx, t, failed); err != nil {
			return nil, sandbox.RedactError(err, secrets...)
		}
		s = nil
	}
	if rec.ResourceAccount == "" && (auth.Robot() || (s == nil && rec.Prior != nil)) {
		rec.ResourceAccount, err = d.snapshotAccount(ctx, t)
		if err != nil {
			return nil, err
		}
	}
	if auth.Robot() {
		if rec.Prior != nil && !rec.Prior.Bound && (rec.Prior.Version != "" || s != nil) {
			return nil, sandbox.ErrTemplateIdentity
		}
		if err := d.ensureRegistry(ctx, t, auth); err != nil {
			return nil, err
		}
	}
	if s == nil {
		body := map[string]any{
			"name": name, "imageName": image, "entrypoint": snapshotEntrypoint, "cpu": cpus, "memory": memGiB, "disk": diskGiB,
		}
		if region := t.Options[OptionRegion]; region != "" {
			body["regionId"] = region
		}
		var created snapshotInfo
		err := d.do(ctx, t, http.MethodPost, "/snapshots", body, &created)
		if err == nil {
			if !created.matches(name, image) {
				return nil, sandbox.ErrTemplateIdentity
			}
			rec.ResourceID = created.ID
			rec.Status = "building"
			if err := sandbox.RecordTemplate(ctx, d.Templates, t, rec); err != nil {
				return nil, err
			}
		} else if !statusIs(err, http.StatusConflict) {
			return nil, d.recordFailure(ctx, t, rec, err, secrets...)
		} else if auth.Robot() && rec.Prior != nil && !rec.Prior.Bound {
			return nil, sandbox.ErrTemplateIdentity
		}
	}
	if err := d.waitSnapshot(ctx, t, &rec, s, secrets...); err != nil {
		return nil, err
	}
	if forCreate && rec.Status == "ready" && rec.Prior != nil {
		if err := sandbox.ObserveTemplate(ctx, d.Templates, t, &rec); err != nil {
			return nil, err
		}
		prior := rec.Prior
		if !prior.Bound || prior.ResourceID != rec.ResourceID || prior.ResourceAccount != rec.ResourceAccount || prior.Status != "ready" {
			return nil, sandbox.ErrTemplateIdentity
		}
	}
	return &rec, nil
}

func validResourceKey(key string) bool {
	return key != "" && key != "." && key != ".." && url.PathEscape(key) == key
}

func (s snapshotInfo) matches(name, image string) bool {
	return s.Name == name && validResourceKey(s.ID) && (s.ImageName == "" || s.ImageName == image)
}

func (s snapshotInfo) failed() bool {
	return s.State == "error" || s.State == "build_failed"
}

func (d *Driver) getSnapshot(ctx context.Context, t sandbox.Target, name, image string) (*snapshotInfo, error) {
	var s snapshotInfo
	err := d.do(ctx, t, http.MethodGet, "/snapshots/"+url.PathEscape(name), nil, &s)
	if statusIs(err, http.StatusNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !s.matches(name, image) {
		return nil, sandbox.ErrTemplateIdentity
	}
	return &s, nil
}

func (d *Driver) activate(ctx context.Context, t sandbox.Target, s *snapshotInfo) error {
	err := d.do(ctx, t, http.MethodPost, "/snapshots/"+url.PathEscape(s.ID)+"/activate", nil, nil)
	if statusIs(err, http.StatusBadRequest, http.StatusConflict) {
		return nil
	}
	return err
}

func (d *Driver) removeSnapshot(ctx context.Context, t sandbox.Target, s *snapshotInfo) error {
	if err := d.do(ctx, t, http.MethodDelete, "/snapshots/"+url.PathEscape(s.ID), nil, nil); err != nil && !statusIs(err, http.StatusNotFound) {
		return err
	}
	return d.waitSnapshotGone(ctx, t, s)
}

// external: Daytona can resolve a snapshot by ID while its name is unavailable.
func (d *Driver) confirmSnapshotAbsent(ctx context.Context, t sandbox.Target, id string) error {
	if !validResourceKey(id) {
		return sandbox.ErrTemplateIdentity
	}
	err := d.do(ctx, t, http.MethodGet, "/snapshots/"+url.PathEscape(id), nil, nil)
	if statusIs(err, http.StatusNotFound) {
		return nil
	}
	if err == nil {
		return sandbox.ErrTemplateIdentity
	}
	return err
}

func (d *Driver) waitSnapshotGone(ctx context.Context, t sandbox.Target, original *snapshotInfo) error {
	name := original.Name
	for {
		s, err := d.getSnapshot(ctx, t, name, original.ImageName)
		if err != nil {
			return err
		}
		if s == nil {
			return d.confirmSnapshotAbsent(ctx, t, original.ID)
		}
		if s.ID != original.ID {
			return sandbox.ErrTemplateIdentity
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("daytona: waiting for snapshot %s to be removed: %w", name, ctx.Err())
		case <-time.After(d.interval()):
		}
	}
}

func (d *Driver) waitSnapshot(ctx context.Context, t sandbox.Target, rec *sandbox.Template, s *snapshotInfo, secrets ...string) error {
	expectedID := rec.ResourceID
	// external: Daytona's 409 response omits the snapshot ID.
	if prior := rec.Prior; expectedID == "" && prior != nil && prior.Bound {
		if prior.Status == "failed" || !validResourceKey(prior.ResourceID) {
			return sandbox.ErrTemplateIdentity
		}
		expectedID = prior.ResourceID
		if prior.Status == "building" && expectedID != "" {
			rec.ResourceID, rec.BuildID, rec.Status = expectedID, prior.BuildID, prior.Status
		}
	}
	for {
		if s == nil {
			var err error
			s, err = d.getSnapshot(ctx, t, rec.Name, rec.Image)
			if err != nil {
				return err
			}
		}
		if s == nil || (expectedID != "" && expectedID != s.ID) {
			return sandbox.ErrTemplateIdentity
		}
		if expectedID == "" {
			expectedID = s.ID
		}
		switch s.State {
		case "active":
			if rec.ResourceID == "" {
				rec.ResourceID = s.ID
				return nil
			}
			rec.Status = "ready"
			return sandbox.RecordTemplate(ctx, d.Templates, t, *rec)
		case "error", "build_failed":
			if rec.ResourceID == "" {
				return sandbox.ErrTemplateIdentity
			}
			cause := fmt.Errorf("daytona: snapshot %s is %s: %s", rec.Name, s.State, cmp.Or(s.ErrorReason, "no reason given"))
			return d.recordFailure(ctx, t, *rec, cause, secrets...)
		case "inactive":
			if rec.ResourceID == "" && rec.Prior != nil && (!rec.Prior.Bound || rec.Prior.ResourceID != s.ID) {
				return sandbox.ErrTemplateIdentity
			}
			if err := d.activate(ctx, t, s); err != nil {
				return sandbox.RedactError(err, append([]string{t.APIKey}, secrets...)...)
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("daytona: waiting for snapshot %s (%s): %w", rec.Name, s.State, ctx.Err())
		case <-time.After(d.interval()):
			s = nil
		}
	}
}

func (d *Driver) recordFailure(ctx context.Context, t sandbox.Target, rec sandbox.Template, err error, secrets ...string) error {
	err = sandbox.RedactError(err, append([]string{t.APIKey}, secrets...)...)
	if rec.ResourceID == "" {
		return err
	}
	wasBuilding := rec.Status == "building"
	rec.Status, rec.Error = "failed", err.Error()
	if writeErr := sandbox.RecordTemplate(ctx, d.Templates, t, rec); writeErr != nil {
		return errors.Join(err, writeErr)
	}
	if wasBuilding {
		cleanupErr := d.RemoveTemplate(ctx, t, rec)
		return errors.Join(err, sandbox.RedactError(cleanupErr, secrets...))
	}
	return err
}
