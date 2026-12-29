package vercel

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/google/go-containerregistry/pkg/authn"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
)

const (
	OptionTeamID    = "team_id"
	OptionProjectID = "project_id"
	OptionRegion    = "region"
)

const (
	// external: Vercel Pro/Enterprise enforces a hard per-session limit (Hobby 45m is unsupported).
	SessionCap      = 24 * time.Hour
	serverNameEnv   = "OPENGENT_TUNNEL_SERVER_NAME"
	tagInstance     = "opengent-instance"
	tagTenant       = "opengent-tenant"
	runtimeStateDir = "/var/lib/opengent-runtime"
)

var (
	limitsPro        = provider.ResourceLimits{MaxCPUMillis: 8000, MaxMemoryBytes: 16 << 30, MaxDiskBytes: 64 << 30}
	limitsEnterprise = provider.ResourceLimits{MaxCPUMillis: 32000, MaxMemoryBytes: 64 << 30, MaxDiskBytes: 64 << 30}
)

const (
	WarningPlanUnknown   = "vercel_plan_unknown"
	WarningTokenNoExpiry = "vercel_token_no_expiry" //nolint:gosec // 提示代码，不是凭据
	WarningPlatformIP    = "vercel_platform_ip"
)

const (
	CheckPlanHobby       = "vercel_plan_hobby"
	CheckProjectNotFound = "vercel_project_not_found"
)

var ErrDataCleanupRequired = errors.New("vercel: DATA_CLEANUP_REQUIRED: snapshots of the sandbox may still hold user data")

var ErrSandboxMissing = errors.New("vercel: the instance's sandbox does not exist and creating an empty one is not allowed")

var ErrSnapshotLost = errors.New("vercel: the sandbox's snapshot is gone; restore the instance from an OpenGent snapshot")

type Driver struct {
	Allow            []string
	ServerName       string
	HTTP             *http.Client
	Registry         string
	RegistryInsecure bool
	SourceAuth       authn.Authenticator
	PollInterval     time.Duration
	retryBackoff     time.Duration
	TTL              time.Duration
	PurgeWait        time.Duration
	Templates        sandbox.TemplateRecorder
	Proofs           ProofStore
	PlatformEgress   bool
	Now              func() time.Time

	syncs        singleflight.Group
	amd64Digests digestCache
	resources    sync.Map
	stopGate     sandbox.AttemptGate
}

var (
	_ sandbox.Driver                    = (*Driver)(nil)
	_ sandbox.DescriptorProvider        = (*Driver)(nil)
	_ sandbox.EphemeralAbsenceVerifier  = (*Driver)(nil)
	_ sandbox.StopStateInspector        = (*Driver)(nil)
	_ sandbox.TokenDeliverer            = (*Driver)(nil)
	_ sandbox.EnsureTokenDriver         = (*Driver)(nil)
	_ sandbox.TemplatePreparer          = (*Driver)(nil)
	_ sandbox.Renewer                   = (*Driver)(nil)
	_ sandbox.Limits                    = (*Driver)(nil)
	_ sandbox.EgressApplier             = (*Driver)(nil)
	_ sandbox.SessionLimiter            = (*Driver)(nil)
	_ sandbox.TemplateRemover           = (*Driver)(nil)
	_ sandbox.AccountChecker            = (*Driver)(nil)
	_ sandbox.ShapeFitter               = (*Driver)(nil)
	_ sandbox.MigrationHandleDriver     = (*Driver)(nil)
	_ sandbox.HandleStateInspector      = (*Driver)(nil)
	_ sandbox.PlacementHandleDiscoverer = (*Driver)(nil)
)

func (*Driver) SupportsMigrationHandles() bool { return true }

func (d *Driver) Descriptor() domain.SandboxDriverDescriptor {
	desc, _ := domain.LookupSandboxDriverDescriptor(domain.SandboxDriverVercel)
	return desc
}

func (d *Driver) Capabilities() provider.Capabilities {
	return provider.Capabilities{
		Persistence: provider.PersistenceSnapshot, Hibernate: provider.HibernateStop, Access: provider.AccessInstanceTunnel,
		Egress: provider.EgressTunnel, Isolation: provider.IsolationProviderManaged, Hosting: provider.HostingSaaS,
		UserIsolation: true, MaxRun: SessionCap,
		CustomImage: true, Ephemeral: true, Fork: true,
		EgressProfiles: []string{"default", "hermetic"},
	}
}

func (d *Driver) Limits(sandbox.Target) provider.ResourceLimits { return limitsEnterprise }

func (d *Driver) PlatformEgressEnabled() bool { return d.PlatformEgress }

// external: Vercel subnets only accept IPv4 (IPv6 returns 400) and sandboxes have no IPv6 routing.
func (d *Driver) EgressSpec() provider.EgressSpec {
	return provider.EgressSpec{Domains: true, Wildcards: true, DenyCIDRs: true, DenyOverridesAllow: true}
}

func (d *Driver) interval() time.Duration {
	if d.PollInterval <= 0 {
		return 2 * time.Second
	}
	return d.PollInterval
}

func (d *Driver) ttl() time.Duration {
	if d.TTL <= 0 {
		return time.Hour
	}
	return min(d.TTL, SessionCap)
}

func (d *Driver) now() time.Time {
	if d.Now != nil {
		return d.Now()
	}
	return time.Now()
}

func (d *Driver) sleep(ctx context.Context, what string) error {
	return d.sleepFor(ctx, d.interval(), what)
}

func (d *Driver) sleepFor(ctx context.Context, dur time.Duration, what string) error {
	select {
	case <-ctx.Done():
		return fmt.Errorf("vercel: %s: %w", what, ctx.Err())
	case <-time.After(dur):
		return nil
	}
}

func SandboxName(instanceID string) string {
	return "og-" + strings.TrimPrefix(instanceID, "ins_")
}

func (d *Driver) Check(ctx context.Context, t sandbox.Target) provider.SandboxCheck {
	if t.Options[OptionTeamID] == "" || t.Options[OptionProjectID] == "" {
		return provider.SandboxCheck{Error: "vercel targets require the team_id and project_id options"}
	}
	var team struct {
		Billing *struct {
			Plan string `json:"plan"`
		} `json:"billing"`
	}
	err := d.do(ctx, t, http.MethodGet, "/v2/teams/"+url.PathEscape(t.Options[OptionTeamID]), nil, nil, &team)
	switch {
	case isAuth(err):
		return provider.SandboxCheck{Reachable: true, Error: "the access token was rejected or cannot access the team"}
	case isNotFound(err):
		return provider.SandboxCheck{Reachable: true, Error: "the team was not found or the access token cannot access it"}
	case err != nil:
		if _, ok := asAPI(err); ok {
			return provider.SandboxCheck{Reachable: true, Error: err.Error()}
		}
		return provider.SandboxCheck{Error: err.Error()}
	}
	res := provider.SandboxCheck{Reachable: true, Authorized: true}
	limits := limitsPro
	plan := ""
	if team.Billing != nil {
		plan = strings.ToLower(team.Billing.Plan)
	}
	switch plan {
	case "hobby":
		res.Error = CheckPlanHobby + ": Vercel Hobby teams are not supported (sessions are limited to 45 minutes); use a Pro or Enterprise team"
		return res
	case "enterprise":
		limits = limitsEnterprise
	case "pro":
	default:
		res.Warnings = append(res.Warnings, WarningPlanUnknown)
	}
	res.Limits = &limits
	if _, err := d.project(ctx, t); err != nil {
		res.Error = err.Error()
		if isNotFound(err) {
			res.Error = CheckProjectNotFound + ": " + res.Error
		}
		return res
	}
	q := url.Values{"project": {t.Options[OptionProjectID]}, "limit": {"1"}}
	if err := d.do(ctx, t, http.MethodGet, "/v2/sandboxes", q, nil, nil); err != nil {
		res.Error = "list sandboxes: " + err.Error()
		return res
	}
	var tok struct {
		Token *struct {
			ExpiresAt *int64 `json:"expiresAt"`
		} `json:"token"`
	}
	if err := d.do(ctx, t, http.MethodGet, "/v5/user/tokens/current", nil, nil, &tok); err == nil && tok.Token != nil && tok.Token.ExpiresAt == nil {
		res.Warnings = append(res.Warnings, WarningTokenNoExpiry)
	}
	for _, a := range d.Allow {
		if host, _, err := net.SplitHostPort(a); err == nil {
			if _, err := netip.ParseAddr(host); err == nil {
				res.Warnings = append(res.Warnings, WarningPlatformIP)
				break
			}
		}
	}
	return res
}

func (d *Driver) Ensure(ctx context.Context, t sandbox.Target, req provider.EnsureRequest) error {
	return d.EnsureWithToken(ctx, t, req, req.Env[sandbox.TokenEnv])
}

func (d *Driver) ensureByHandle(ctx context.Context, t sandbox.Target, req provider.EnsureRequest, token, expectedHandle string) error {
	r, release, err := d.acquire(ctx, t, req.Instance)
	if err != nil {
		return err
	}
	defer release()
	if r.proof.Deleting {
		return ErrDataCleanupRequired
	}
	s, err := r.get(ctx)
	if err != nil {
		return err
	}
	if s == nil {
		return fmt.Errorf("%w (%s)", ErrSandboxMissing, expectedHandle)
	}
	if s.Sandbox.Name != expectedHandle && s.Sandbox.CurrentSessionID != expectedHandle {
		return fmt.Errorf("vercel: sandbox handle mismatch: got name=%q session=%q, want %q", s.Sandbox.Name, s.Sandbox.CurrentSessionID, expectedHandle)
	}
	switch s.Sandbox.Status {
	case "running":
		if s.Session == nil || s.Session.Status != "running" {
			sessState := ""
			if s.Session != nil {
				sessState = s.Session.Status
			}
			return fmt.Errorf("vercel: sandbox %s session is not running (status=%q)", expectedHandle, sessState)
		}
		if err := r.bind(ctx, s, false); err != nil {
			return err
		}
		if err := r.saveBound(ctx, s); err != nil {
			return err
		}
	case "stopped":
		if err := r.bind(ctx, s, false); err != nil {
			return err
		}
		if err := r.saveBound(ctx, s); err != nil {
			return err
		}
		s, err = r.resume(ctx, s)
		if err != nil {
			return err
		}
		if s == nil || s.Sandbox.Status != "running" || s.Session == nil || s.Session.Status != "running" {
			return fmt.Errorf("vercel: sandbox %s is not confirmed running after resume", expectedHandle)
		}
	default:
		return fmt.Errorf("vercel: sandbox %s is not running (status=%q)", expectedHandle, s.Sandbox.Status)
	}
	if len(req.Env) > 0 || token != "" || req.Egress != nil {
		pol, err := d.policy(req.Egress, req.Env)
		if err != nil {
			return err
		}
		if err := r.savePolicy(ctx, s, pol); err != nil {
			return err
		}
		if !req.Instance.IsEphemeral() {
			if err := r.keepRetention(ctx, s); err != nil {
				return err
			}
		}
		if err := r.applySessionPolicy(ctx, s, pol); err != nil {
			return err
		}
		if err := r.startInit(ctx, s, req.Env); err != nil {
			return err
		}
		if token != "" {
			if err := r.deliverToken(ctx, s, token); err != nil {
				return err
			}
		}
	}
	if req.OnCreatedHandle != nil {
		reported := s.Sandbox.Name
		if expectedHandle == s.Sandbox.CurrentSessionID {
			reported = s.Sandbox.CurrentSessionID
		}
		req.OnCreatedHandle(reported)
	}
	return nil
}

func (d *Driver) EnsureWithToken(ctx context.Context, t sandbox.Target, req provider.EnsureRequest, token string) error {
	if expectedHandle := strings.TrimSpace(req.ExpectedProviderHandle); expectedHandle != "" {
		return d.ensureByHandle(ctx, t, req, token, expectedHandle)
	}
	pol, err := d.policy(req.Egress, req.Env)
	if err != nil {
		return err
	}
	r, release, err := d.acquire(ctx, t, req.Instance)
	if err != nil {
		return err
	}
	defer release()
	s, err := r.waitForSandbox(ctx, nil)
	if err != nil {
		return err
	}
	if s == nil {
		if !req.AllowCreateData || r.raw != nil {
			return fmt.Errorf("%w (%s)", ErrSandboxMissing, r.proof.Scope.Name)
		}
		s, err = r.create(ctx, req, pol)
		if err != nil {
			return err
		}
	}
	if err := r.saveBound(ctx, s); err != nil {
		return err
	}
	if err := r.savePolicy(ctx, s, pol); err != nil {
		return err
	}
	if s.Sandbox.Status == "stopped" {
		s, err = r.resume(ctx, s)
		if err != nil {
			return err
		}
	}
	if !req.Instance.IsEphemeral() {
		if err := r.keepRetention(ctx, s); err != nil {
			return err
		}
	}
	if err := r.applySessionPolicy(ctx, s, pol); err != nil {
		return err
	}
	if err := r.startInit(ctx, s, req.Env); err != nil {
		return err
	}
	if token != "" {
		if err := r.deliverToken(ctx, s, token); err != nil {
			return err
		}
	}
	if req.OnCreatedHandle != nil && s != nil && s.Sandbox.Name != "" {
		req.OnCreatedHandle(s.Sandbox.Name)
	}
	return nil
}

// external: Vercel fixes memory at 2048 MB/vCPU and only accepts 1 or even vCPU counts.
func vcpus(res provider.Resources) (cpus, memMB int64) {
	cpus = max((res.CPUMillis+999)/1000, (res.MemoryBytes+(2<<30)-1)/(2<<30), 1)
	if cpus > 1 && cpus%2 == 1 {
		cpus++
	}
	return cpus, cpus * 2048
}

func (r *resource) create(ctx context.Context, req provider.EnsureRequest, pol networkPolicy) (*sandboxResponse, error) {
	d, t, name := r.d, r.t, r.proof.Scope.Name
	image, err := d.syncImage(ctx, t, req.Image, req.RegistryAuth)
	if err != nil {
		return nil, sandbox.ImagePrepareError(err)
	}
	cpus, mem := vcpus(req.Resources)
	body := map[string]any{
		"name": name, "projectId": t.Options[OptionProjectID], "image": image,
		"resources": map[string]any{"vcpus": cpus, "memory": mem},
		"timeout":   d.ttl().Milliseconds(), "persistent": !req.Instance.IsEphemeral(),
		"networkPolicy": pol,
		"tags":          map[string]string{tagInstance: req.Instance.ID, tagTenant: req.Instance.TenantID},
	}
	if !req.Instance.IsEphemeral() {
		body["snapshotExpiration"] = t.Settings.SnapshotExpiration.Milliseconds()
		body["keepLastSnapshots"] = keepLastBody(t.Settings)
	}
	if region := t.Options[OptionRegion]; region != "" {
		body["region"] = region
	}
	for {
		if err := r.checkRevision(ctx); err != nil {
			return nil, err
		}
		if existing, err := r.get(ctx); err != nil || existing != nil {
			if err != nil {
				return nil, err
			}
			return nil, fmt.Errorf("%w: sandbox appeared during image preparation", ErrOwnership)
		}
		snaps, err := d.snapshots(ctx, t, name)
		if err != nil {
			return nil, err
		}
		if len(snaps) != 0 {
			return nil, fmt.Errorf("%w: snapshots predate sandbox creation", ErrOwnership)
		}
		var res sandboxResponse
		err = d.do(ctx, t, http.MethodPost, "/v3/sandboxes", nil, body, &res)
		switch {
		case err == nil:
			if err := r.proof.Scope.verify(&res); err != nil {
				return nil, err
			}
			if res.Sandbox.Status != "running" || res.Sandbox.CurrentSnapshotID != "" || res.Resumed {
				return nil, fmt.Errorf("%w: unexpected create response", ErrOwnership)
			}
			return r.waitForSandbox(ctx, &res)
		case isNameTaken(err):
			s, gerr := r.waitForSandbox(ctx, nil)
			if gerr != nil || s == nil {
				return nil, errors.Join(err, gerr)
			}
			return s, nil
		case isImageNotReady(err):
			if err := d.sleep(ctx, "waiting for the image to be prepared"); err != nil {
				return nil, err
			}
		default:
			return nil, fmt.Errorf("vercel: create sandbox %s: %w", name, err)
		}
	}
}

func (r *resource) resume(ctx context.Context, stopped *sandboxResponse) (*sandboxResponse, error) {
	name := r.proof.Scope.Name
	q := url.Values{"projectId": {r.proof.Scope.Project}, "resume": {"true"}}
	for attempt := 0; ; attempt++ {
		if err := r.recheck(ctx, stopped); err != nil {
			return nil, err
		}
		var res sandboxResponse
		err := r.d.do(ctx, r.t, http.MethodGet, "/v2/sandboxes/"+url.PathEscape(name), q, nil, &res)
		switch {
		case isSnapshotLost(err):
			return nil, fmt.Errorf("%w (%s): %w", ErrSnapshotLost, name, err)
		case (isBusy(err) || isConflict(err)) && attempt < 4:
			if err := r.d.sleep(ctx, "waiting for sandbox "+name); err != nil {
				return nil, err
			}
			continue
		case err != nil:
			return nil, fmt.Errorf("vercel: resume sandbox %s: %w", name, err)
		}
		if err := r.proof.Scope.verify(&res); err != nil {
			return nil, err
		}
		if !res.Resumed || res.Session.SourceSnapshotID != r.proof.Snapshot || res.Session.ID == r.proof.Session {
			return nil, fmt.Errorf("%w: unexpected resume response", ErrOwnership)
		}
		s, err := r.waitForSandbox(ctx, &res)
		if err != nil {
			return nil, err
		}
		return s, r.saveBound(ctx, s)
	}
}

func (r *resource) keepRetention(ctx context.Context, s *sandboxResponse) error {
	d, t, name := r.d, r.t, r.proof.Scope.Name
	sb := s.Sandbox
	exp := t.Settings.SnapshotExpiration.Milliseconds()
	drift := (sb.Persistent != nil && !*sb.Persistent) || (sb.SnapshotExpiration != nil && *sb.SnapshotExpiration != exp) ||
		(sb.KeepLastSnapshots != nil && (sb.KeepLastSnapshots.Count != t.Settings.Retention() ||
			(sb.KeepLastSnapshots.Expiration != nil && *sb.KeepLastSnapshots.Expiration != exp)))
	if !drift {
		return nil
	}
	if err := r.recheck(ctx, s); err != nil {
		return err
	}
	body := map[string]any{"persistent": true, "snapshotExpiration": exp, "keepLastSnapshots": keepLastBody(t.Settings)}
	if err := d.do(ctx, t, http.MethodPatch, "/v2/sandboxes/"+url.PathEscape(name), url.Values{"projectId": {t.Options[OptionProjectID]}}, body, nil); err != nil {
		return fmt.Errorf("vercel: restore the snapshot retention of sandbox %s: %w", name, err)
	}
	return nil
}

func keepLastBody(s sandbox.Settings) map[string]any {
	out := map[string]any{"count": s.Retention(), "deleteEvicted": true}
	if s.SnapshotExpiration > 0 {
		out["expiration"] = s.SnapshotExpiration.Milliseconds()
	}
	return out
}

func (d *Driver) AccountWarnings() map[string]string {
	return map[string]string{
		WarningPlanUnknown: "the Vercel team's plan could not be read, so it cannot be confirmed to be Pro or Enterprise",
	}
}

func (d *Driver) ShapeMismatch(t sandbox.Target, res provider.Resources) (string, bool) {
	if !t.Settings.RejectResourceShape {
		return "", false
	}
	cpus, mem := vcpus(res)
	if cpus*1000 == res.CPUMillis && mem<<20 == res.MemoryBytes {
		return "", false
	}
	return fmt.Sprintf("vercel requires 1 or an even number of vCPUs with 2 GB per vCPU; this class would round up to %d vCPU / %d GB", cpus, mem/1024), true
}

func (d *Driver) Stop(ctx context.Context, t sandbox.Target, r provider.StopRequest) error {
	if t.TenantID != r.Instance.TenantID || t.ID != r.Instance.TargetID {
		return fmt.Errorf("%w: %w", provider.ErrStopNotDispatched, ErrOwnership)
	}
	key := ""
	if r.AttemptID != "" {
		key = strings.Join([]string{t.TenantID, t.ID, r.Instance.ID, r.AttemptID}, "\x00")
	}
	return d.stopGate.Do(ctx, key, func() error {
		return d.stopOnce(ctx, t, r)
	})
}

var (
	_ sandbox.RunInspector         = (*Driver)(nil)
	_ sandbox.StopGenerationFencer = (*Driver)(nil)
)

var ErrStopSupersededSession = errors.New("vercel: sandbox moved to newer running session after stop dispatch")

func (*Driver) StopGenerationFenced() bool { return true }

func (d *Driver) stopOnce(ctx context.Context, t sandbox.Target, r provider.StopRequest) error {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	res, release, err := d.acquire(ctx, t, r.Instance)
	if err != nil {
		return fmt.Errorf("%w: %w", provider.ErrStopNotDispatched, err)
	}
	defer release()
	if res.proof.Deleting {
		return fmt.Errorf("%w: %w", provider.ErrStopNotDispatched, ErrDataCleanupRequired)
	}
	if handle := strings.TrimSpace(r.ProviderHandle); handle != "" && handle != res.proof.Scope.Name && (res.proof.Session == "" || handle != res.proof.Session) {
		return fmt.Errorf("%w: %w", provider.ErrStopNotDispatched, ErrOwnership)
	}
	name := SandboxName(r.Instance.ID)
	targetSession := r.ExpectedRunID
	stopDispatched := false
	for {
		s, err := res.get(ctx)
		if err != nil {
			if !stopDispatched {
				return fmt.Errorf("%w: %w", provider.ErrStopNotDispatched, err)
			}
			return err
		}
		if s == nil {
			if r.AllowAbsent {
				return nil
			}
			if !stopDispatched {
				return fmt.Errorf("%w: %w (%s)", provider.ErrStopNotDispatched, ErrSandboxMissing, r.Instance.ID)
			}
			return fmt.Errorf("%w (%s)", ErrSandboxMissing, r.Instance.ID)
		}
		if s.Sandbox.Status == "stopped" {
			if err := res.bind(ctx, s, false); err != nil {
				return err
			}
			return res.saveBound(ctx, s)
		}
		if s.Sandbox.Status == "running" && s.Sandbox.CurrentSessionID != "" {
			if targetSession == "" {
				targetSession = s.Sandbox.CurrentSessionID
			} else if s.Sandbox.CurrentSessionID != targetSession {
				if !stopDispatched {
					return fmt.Errorf("%w: vercel sandbox %s moved to session %s (expected %s)", provider.ErrStaleStop, name, s.Sandbox.CurrentSessionID, targetSession)
				}
				return fmt.Errorf("%w (%s: session %s replaced %s)", ErrStopSupersededSession, name, s.Sandbox.CurrentSessionID, targetSession)
			}
			if stopDispatched || s.Session.Status != "running" {
				if err := d.sleep(ctx, "waiting for session state"); err != nil {
					if !stopDispatched {
						return fmt.Errorf("%w: %w", provider.ErrStopNotDispatched, err)
					}
					return err
				}
				continue
			}
			if err := res.bind(ctx, s, false); err != nil {
				return fmt.Errorf("%w: %w", provider.ErrStopNotDispatched, err)
			}
			if err := res.saveBound(ctx, s); err != nil {
				return fmt.Errorf("%w: %w", provider.ErrStopNotDispatched, err)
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
			if err := res.recheck(ctx, s); err != nil {
				return fmt.Errorf("%w: %w", provider.ErrStopNotDispatched, err)
			}
			var ack sandboxResponse
			err := d.do(ctx, t, http.MethodPost, "/v2/sandboxes/sessions/"+url.PathEscape(targetSession)+"/stop", nil, map[string]any{}, &ack)
			switch {
			case err == nil:
				if ack.Session != nil && !res.proof.Scope.ownsSession(ack.Session, targetSession) {
					return fmt.Errorf("%w: unexpected stop acknowledgement", ErrOwnership)
				}
				if ack.Sandbox.Name != "" {
					if err := res.proof.Scope.verifySandbox(ack.Sandbox); err != nil {
						return err
					}
					if ack.Sandbox.CurrentSessionID != targetSession {
						return fmt.Errorf("%w: stop acknowledgement changed session", ErrOwnership)
					}
				}
				if ack.Snapshot != nil && (ack.Sandbox.CurrentSnapshotID != ack.Snapshot.ID || ack.Snapshot.SourceSessionID != targetSession ||
					!ack.Snapshot.matchesScope(t, name)) {
					return fmt.Errorf("%w: unexpected stop snapshot acknowledgement", ErrOwnership)
				}
				stopDispatched = true
			case isGone(err) || isNotFound(err) || isBusy(err) || isConflict(err):
			default:
				if !stopDispatched {
					if ae, ok := asAPI(err); ok && ae.Status >= 400 && ae.Status < 500 && ae.Status != http.StatusRequestTimeout && ae.Status != http.StatusTooManyRequests {
						return fmt.Errorf("%w: vercel: stop sandbox %s: %w", provider.ErrStopNotDispatched, name, err)
					}
				}
				return fmt.Errorf("vercel: stop sandbox %s: %w", name, err)
			}
		}
		if err := d.sleep(ctx, "waiting for sandbox "+name+" to stop"); err != nil {
			if !stopDispatched {
				return fmt.Errorf("%w: %w", provider.ErrStopNotDispatched, err)
			}
			return err
		}
	}
}

func (d *Driver) inspect(ctx context.Context, t sandbox.Target, inst provider.Instance) (*sandboxResponse, error) {
	r, err := d.resource(ctx, t, inst)
	if err != nil {
		return nil, err
	}
	return r.observe(ctx)
}

func (d *Driver) CurrentRunID(ctx context.Context, t sandbox.Target, inst provider.Instance) (runID string, ok bool, err error) {
	s, err := d.inspect(ctx, t, inst)
	if err != nil {
		return "", false, err
	}
	if s == nil || s.Sandbox.Status != "running" || s.Sandbox.CurrentSessionID == "" {
		return "", false, nil
	}
	return s.Sandbox.CurrentSessionID, true, nil
}

func (d *Driver) IsStopped(ctx context.Context, t sandbox.Target, inst provider.Instance) (stopped, known bool, err error) {
	s, err := d.inspect(ctx, t, inst)
	if err != nil {
		return false, false, err
	}
	if s == nil {
		return false, false, nil
	}
	switch s.Sandbox.Status {
	case "stopped":
		return true, true, nil
	case "running":
		return false, true, nil
	default:
		return false, false, nil
	}
}

func (d *Driver) DiscoverHandle(ctx context.Context, t sandbox.Target, inst provider.Instance) (string, bool, error) {
	r, err := d.resource(ctx, t, inst)
	if err != nil {
		return "", false, err
	}
	s, err := r.get(ctx)
	if err != nil || s == nil {
		return "", false, err
	}
	return s.Sandbox.Name, true, nil
}

func (d *Driver) InspectHandleState(ctx context.Context, t sandbox.Target, inst provider.Instance, providerHandle string) (sandbox.HandleState, error) {
	handle := strings.TrimSpace(providerHandle)
	if handle == "" {
		return sandbox.HandleStateUnknown, errors.New("vercel: provider handle is required to inspect state")
	}
	r, err := d.resource(ctx, t, inst)
	if err != nil {
		return sandbox.HandleStateUnknown, err
	}
	if handle != r.proof.Scope.Name && (r.proof.Session == "" || handle != r.proof.Session) {
		return sandbox.HandleStateUnknown, fmt.Errorf("%w: unknown provider handle", ErrOwnership)
	}
	s, err := r.get(ctx)
	if err != nil {
		return sandbox.HandleStateUnknown, err
	}
	if s == nil {
		return sandbox.HandleStateAbsent, nil
	}
	if s.Sandbox.Name != handle && s.Sandbox.CurrentSessionID != handle {
		return sandbox.HandleStateUnknown, fmt.Errorf("vercel: sandbox handle mismatch: got name=%q session=%q, want %q", s.Sandbox.Name, s.Sandbox.CurrentSessionID, handle)
	}
	switch s.Sandbox.Status {
	case "running":
		if s.Session != nil && s.Session.Status == "running" {
			return sandbox.HandleStateRunning, nil
		}
		return sandbox.HandleStateTransitioning, nil
	case "stopped":
		return sandbox.HandleStateStopped, nil
	case "failed":
		return sandbox.HandleStateFailed, nil
	case "starting", "stopping", "pending", "deleting", "snapshotting":
		return sandbox.HandleStateTransitioning, nil
	default:
		return sandbox.HandleStateUnknown, nil
	}
}

func (d *Driver) Renew(ctx context.Context, t sandbox.Target, inst provider.Instance) error {
	if inst.IsEphemeral() {
		return nil
	}
	r, release, err := d.acquire(ctx, t, inst)
	if err != nil {
		return err
	}
	defer release()
	s, err := r.observe(ctx)
	if err != nil || s == nil {
		return err
	}
	if s.Sandbox.Status != "running" || s.Session == nil || s.Session.Status != "running" {
		return sandbox.ErrSandboxPaused
	}
	start := sessionStart(s.Session)
	end := start.Add(time.Duration(s.Session.Timeout) * time.Millisecond)
	want := d.now().Add(d.ttl())
	if limit := start.Add(SessionCap); want.After(limit) {
		want = limit
	}
	extend := want.Sub(end).Truncate(time.Second)
	if extend < time.Minute {
		return nil
	}
	if err := r.saveBound(ctx, s); err != nil {
		return err
	}
	if err := r.recheck(ctx, s); err != nil {
		return err
	}
	var ack sandboxResponse
	err = d.do(ctx, t, http.MethodPost, "/v2/sandboxes/sessions/"+url.PathEscape(s.Session.ID)+"/extend-timeout", nil,
		map[string]any{"duration": extend.Milliseconds()}, &ack)
	if err == nil && ack.Session != nil && !r.proof.Scope.ownsSession(ack.Session, s.Session.ID) {
		return fmt.Errorf("%w: unexpected renewal acknowledgement", ErrOwnership)
	}
	if e, ok := asAPI(err); ok && e.Code == codeTimeoutInvalid {
		return nil
	}
	return err
}

func sessionStart(s *apiSession) time.Time {
	if s.StartedAt != nil && *s.StartedAt > 0 {
		return time.UnixMilli(*s.StartedAt)
	}
	return time.UnixMilli(s.RequestedAt)
}

func (d *Driver) SessionDeadline(ctx context.Context, t sandbox.Target, inst provider.Instance) (deadline time.Time, ok bool, err error) {
	s, err := d.inspect(ctx, t, inst)
	if err != nil || s == nil || s.Sandbox.Status != "running" || s.Session == nil {
		return time.Time{}, false, err
	}
	return sessionStart(s.Session).Add(SessionCap).UTC(), true, nil
}

const prepareScript = `# opengent:vercel-prepare
[ "$(id -u)" = 0 ] || { echo "commands run as uid $(id -u); the image must not set USER" >&2; exit 4; }
u=$(id -u og-runtime) && g=$(id -g og-runtime) || exit 1
au=$(id -u agent) && ag=$(id -g agent) || exit 1
og_mount_tmpfs() {
  d="$1"; opts="$2"; label="$3"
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
  grep -qs " $d tmpfs " /proc/mounts || exit 1
}
og_mount_tmpfs ` + runtimeStateDir + ` "mode=0700,uid=$u,gid=$g,size=16m,nosuid,nodev,noexec" og-runtime
og_mount_tmpfs /run/opengent/secrets "mode=0700,uid=$au,gid=$ag,size=16m,nosuid,nodev,noexec" og-secrets
og_mount_tmpfs /run/opengent/t3-ephemeral "mode=0700,uid=$au,gid=$ag,size=16m,nosuid,nodev,noexec" og-t3-ephemeral
if pgrep -x og-init >/dev/null 2>&1; then echo og-init-running; fi
exit 0`

const initScript = `# opengent:vercel-init
if command -v tini >/dev/null 2>&1; then exec tini -s -- /opt/opengent/runtime/og-init; fi
exec /opt/opengent/runtime/og-init`

const tokenScript = `# opengent:vercel-token
d=` + runtimeStateDir + `
id="$d/identity"
f="$id/bootstrap-token"
t="$f.tmp"
for p in /var /var/lib "$d" "$id" "$f" "$t"; do
  [ ! -L "$p" ] || exit 2
done
grep -qs " $d tmpfs " /proc/mounts || exit 3
if grep -qs " $id " /proc/mounts && ! grep -qs " $id tmpfs " /proc/mounts; then exit 3; fi
mkdir -p "$id" && chown og-runtime:og-runtime "$id" && chmod 0700 "$id" || exit 2
for p in /var /var/lib "$d" "$id" "$f" "$t"; do
  [ ! -L "$p" ] || exit 2
done
umask 077
rm -f "$t" || exit 2
printf %s "$OG_TOKEN" >"$t" && chown og-runtime:og-runtime "$t" && mv -f "$t" "$f"`

func (r *resource) startInit(ctx context.Context, s *sandboxResponse, env map[string]string) error {
	d, t, sessionID := r.d, r.t, s.Session.ID
	if err := r.recheck(ctx, s); err != nil {
		return err
	}
	res, err := d.runWait(ctx, t, sessionID, map[string]any{"command": "/bin/sh", "args": []string{"-c", prepareScript}})
	if err != nil {
		return fmt.Errorf("vercel: prepare og-init: %w", err)
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("vercel: prepare og-init: exit code %d: %s", res.ExitCode, strings.TrimSpace(res.Stderr))
	}
	if strings.Contains(res.Stdout, "og-init-running") {
		return nil
	}
	var started struct {
		Command commandRecord `json:"command"`
	}
	if err := r.recheck(ctx, s); err != nil {
		return err
	}
	cmd := map[string]any{"command": "/bin/sh", "args": []string{"-c", initScript}}
	if initEnv := maps.Clone(env); initEnv != nil {
		delete(initEnv, sandbox.TokenEnv)
		cmd["env"] = initEnv
	}
	if err := d.do(ctx, t, http.MethodPost, "/v2/sandboxes/sessions/"+url.PathEscape(sessionID)+"/cmd", nil, cmd, &started); err != nil {
		return fmt.Errorf("vercel: start og-init: %w", err)
	}
	if !validHandle(started.Command.ID) || started.Command.SessionID != sessionID {
		return fmt.Errorf("%w: unexpected og-init command", ErrOwnership)
	}
	if err := d.sleepFor(ctx, min(d.interval(), 200*time.Millisecond), "starting og-init"); err != nil {
		return err
	}
	var st struct {
		Command commandRecord `json:"command"`
	}
	path := "/v2/sandboxes/sessions/" + url.PathEscape(sessionID) + "/cmd/" + url.PathEscape(started.Command.ID)
	if err := d.do(ctx, t, http.MethodGet, path, nil, nil, &st); err != nil {
		return fmt.Errorf("vercel: read the og-init command: %w", err)
	}
	if st.Command.ID != started.Command.ID || st.Command.SessionID != sessionID {
		return fmt.Errorf("%w: og-init command changed", ErrOwnership)
	}
	if st.Command.ExitCode != nil {
		return fmt.Errorf("vercel: og-init exited with code %d", *st.Command.ExitCode)
	}
	return nil
}

func (d *Driver) DeliverToken(ctx context.Context, t sandbox.Target, inst provider.Instance, token string) error {
	r, release, err := d.acquire(ctx, t, inst)
	if err != nil {
		return err
	}
	defer release()
	s, err := r.observe(ctx)
	if err != nil {
		return err
	}
	if s == nil || s.Sandbox.Status != "running" || s.Sandbox.CurrentSessionID == "" {
		return sandbox.ErrNoRunningSandbox
	}
	if err := r.saveBound(ctx, s); err != nil {
		return err
	}
	return r.deliverToken(ctx, s, token)
}

func (r *resource) deliverToken(ctx context.Context, s *sandboxResponse, token string) error {
	if err := r.recheck(ctx, s); err != nil {
		return err
	}
	res, err := r.d.runWait(ctx, r.t, s.Session.ID, map[string]any{
		"command": "/bin/sh", "args": []string{"-c", tokenScript}, "env": map[string]string{"OG_TOKEN": token},
	})
	if err != nil {
		return fmt.Errorf("vercel: deliver the bootstrap token: %w", sandbox.RedactError(err, token, r.t.APIKey))
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("vercel: deliver the bootstrap token: exit code %d", res.ExitCode)
	}
	return nil
}

func (d *Driver) policy(native *provider.NativeEgress, env map[string]string) (networkPolicy, error) {
	if native == nil {
		m := domain.MinimalPlatformEgress(sandbox.PlatformAddrs(env, d.Allow), d.EgressSpec())
		native = &m
	}
	return d.toPolicy(*native, cmp.Or(env[serverNameEnv], d.ServerName))
}

func (d *Driver) toPolicy(native provider.NativeEgress, serverName string) (networkPolicy, error) {
	platform := native.Platform
	if len(platform) == 0 {
		platform = d.Allow
	}
	var allow []string
	add := func(v string) {
		v = strings.ToLower(strings.TrimSuffix(v, "."))
		if v != "" && !slices.Contains(allow, v) {
			allow = append(allow, v)
		}
	}
	for _, a := range platform {
		host, _, err := net.SplitHostPort(a)
		if err != nil {
			return networkPolicy{}, fmt.Errorf("vercel: invalid platform address %q", a)
		}
		if _, err := netip.ParseAddr(host); err == nil {
			return networkPolicy{}, fmt.Errorf("vercel: the platform address %s is an IP address; Vercel sandboxes can only allow platform addresses by domain name (a CIDR rule would leave DNS open)", a)
		}
		add(host)
	}
	if len(allow) == 0 {
		return networkPolicy{}, errors.New("vercel: no platform address to allow")
	}
	if serverName != "" {
		if _, err := netip.ParseAddr(serverName); err != nil {
			add(serverName)
		}
	}
	for _, dm := range native.AllowDomains {
		add(dm)
	}
	deny := slices.Clone(native.DenyCIDRs)
	if len(deny) == 0 {
		for _, p := range domain.RedLineDenyPrefixes() {
			if p.Addr().Is4() {
				deny = append(deny, p.String())
			}
		}
	}
	slices.Sort(deny)
	return networkPolicy{Allow: allow, Subnets: &subnets{Deny: slices.Compact(deny)}}, nil
}

func (r *resource) savePolicy(ctx context.Context, s *sandboxResponse, pol networkPolicy) error {
	d, t, name := r.d, r.t, r.proof.Scope.Name
	if pol.matches(s.Sandbox.NetworkPolicy) {
		return nil
	}
	if err := r.recheck(ctx, s); err != nil {
		return err
	}
	if err := d.do(ctx, t, http.MethodPatch, "/v2/sandboxes/"+url.PathEscape(name), url.Values{"projectId": {t.Options[OptionProjectID]}},
		map[string]any{"networkPolicy": pol}, nil); err != nil {
		return fmt.Errorf("vercel: save the network policy of sandbox %s: %w", name, err)
	}
	s.Sandbox.NetworkPolicy = pol.view()
	return nil
}

func (r *resource) applySessionPolicy(ctx context.Context, s *sandboxResponse, pol networkPolicy) error {
	d, t, sess := r.d, r.t, s.Session
	if pol.matches(sess.NetworkPolicy) {
		return nil
	}
	if err := r.recheck(ctx, s); err != nil {
		return err
	}
	var ack sandboxResponse
	if err := d.do(ctx, t, http.MethodPost, "/v2/sandboxes/sessions/"+url.PathEscape(sess.ID)+"/network-policy", nil, pol, &ack); err != nil {
		return fmt.Errorf("vercel: update the network policy of session %s: %w", sess.ID, err)
	}
	if ack.Session != nil && !r.proof.Scope.ownsSession(ack.Session, sess.ID) {
		return fmt.Errorf("%w: unexpected policy acknowledgement", ErrOwnership)
	}
	sess.NetworkPolicy = pol.view()
	return nil
}

func (p networkPolicy) view() *policyView {
	v := &policyView{Mode: "custom", AllowedDomains: slices.Clone(p.Allow)}
	if p.Subnets != nil {
		v.DeniedCIDRs = slices.Clone(p.Subnets.Deny)
	}
	return v
}

func (d *Driver) ApplyEgress(ctx context.Context, t sandbox.Target, inst provider.Instance, policy provider.NativeEgress) error {
	pol, err := d.toPolicy(policy, d.ServerName)
	if err != nil {
		return err
	}
	r, release, err := d.acquire(ctx, t, inst)
	if err != nil {
		return err
	}
	defer release()
	s, err := r.observe(ctx)
	if err != nil {
		return err
	}
	if s == nil || s.Sandbox.Status != "running" || s.Session == nil || s.Session.Status != "running" {
		return sandbox.ErrNoRunningSandbox
	}
	if err := r.saveBound(ctx, s); err != nil {
		return err
	}
	if err := r.applySessionPolicy(ctx, s, pol); err != nil {
		if isGone(err) {
			return sandbox.ErrNoRunningSandbox
		}
		return err
	}
	return r.savePolicy(ctx, s, pol)
}
