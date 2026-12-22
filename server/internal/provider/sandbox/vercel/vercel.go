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
	PlatformEgress   bool
	Now              func() time.Time

	syncs        singleflight.Group
	amd64Digests sync.Map
	stopGate     sandbox.AttemptGate
}

var (
	_ sandbox.Driver                   = (*Driver)(nil)
	_ sandbox.DescriptorProvider       = (*Driver)(nil)
	_ sandbox.EphemeralAbsenceVerifier = (*Driver)(nil)
	_ sandbox.StopStateInspector       = (*Driver)(nil)
	_ sandbox.TokenDeliverer           = (*Driver)(nil)
	_ sandbox.TemplatePreparer         = (*Driver)(nil)
	_ sandbox.Renewer                  = (*Driver)(nil)
	_ sandbox.Limits                   = (*Driver)(nil)
	_ sandbox.EgressApplier            = (*Driver)(nil)
	_ sandbox.SessionLimiter           = (*Driver)(nil)
	_ sandbox.TemplateRemover          = (*Driver)(nil)
	_ sandbox.AccountChecker           = (*Driver)(nil)
	_ sandbox.ShapeFitter              = (*Driver)(nil)
)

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
	if err := d.do(ctx, t, http.MethodGet, "/v9/projects/"+url.PathEscape(t.Options[OptionProjectID]), nil, nil, nil); err != nil {
		res.Error = "read project " + t.Options[OptionProjectID] + ": " + err.Error()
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

func (d *Driver) get(ctx context.Context, t sandbox.Target, name string) (*sandboxResponse, error) {
	var res sandboxResponse
	err := d.do(ctx, t, http.MethodGet, "/v2/sandboxes/"+url.PathEscape(name), url.Values{"projectId": {t.Options[OptionProjectID]}}, nil, &res)
	if isNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &res, nil
}

func (d *Driver) Ensure(ctx context.Context, t sandbox.Target, r provider.EnsureRequest) error {
	name := SandboxName(r.Instance.ID)
	pol, err := d.policy(r.Egress, r.Env)
	if err != nil {
		return err
	}
	s, err := d.get(ctx, t, name)
	if err != nil {
		return err
	}
	if s == nil {
		if !r.AllowCreateData {
			return fmt.Errorf("%w (%s)", ErrSandboxMissing, name)
		}
		if s, err = d.create(ctx, t, name, r, pol); err != nil {
			return err
		}
	} else if s, err = d.resume(ctx, t, name, s, pol); err != nil {
		return err
	}
	if !r.Instance.IsEphemeral() {
		if err := d.keepRetention(ctx, t, name, s); err != nil {
			return err
		}
	}
	if s.Session == nil || s.Session.ID == "" {
		return fmt.Errorf("vercel: sandbox %s has no current session", name)
	}
	if err := d.applySessionPolicy(ctx, t, s.Session, pol); err != nil {
		return err
	}
	return d.startInit(ctx, t, s.Session.ID, r.Env)
}

// external: Vercel fixes memory at 2048 MB/vCPU and only accepts 1 or even vCPU counts.
func vcpus(res provider.Resources) (cpus, memMB int64) {
	cpus = max((res.CPUMillis+999)/1000, (res.MemoryBytes+(2<<30)-1)/(2<<30), 1)
	if cpus > 1 && cpus%2 == 1 {
		cpus++
	}
	return cpus, cpus * 2048
}

func (d *Driver) create(ctx context.Context, t sandbox.Target, name string, r provider.EnsureRequest, pol networkPolicy) (*sandboxResponse, error) {
	image, err := d.syncImage(ctx, t, r.Image, r.RegistryAuth)
	if err != nil {
		return nil, sandbox.ImagePrepareError(err)
	}
	cpus, mem := vcpus(r.Resources)
	body := map[string]any{
		"name": name, "projectId": t.Options[OptionProjectID], "image": image,
		"resources": map[string]any{"vcpus": cpus, "memory": mem},
		"timeout":   d.ttl().Milliseconds(), "persistent": !r.Instance.IsEphemeral(),
		"networkPolicy": pol,
		"tags":          map[string]string{tagInstance: r.Instance.ID, tagTenant: r.Instance.TenantID},
	}
	if !r.Instance.IsEphemeral() {
		body["snapshotExpiration"] = t.Settings.SnapshotExpiration.Milliseconds()
		body["keepLastSnapshots"] = keepLastBody(t.Settings)
	}
	if region := t.Options[OptionRegion]; region != "" {
		body["region"] = region
	}
	for {
		var res sandboxResponse
		err := d.do(ctx, t, http.MethodPost, "/v3/sandboxes", nil, body, &res)
		switch {
		case err == nil:
			return &res, nil
		case isNameTaken(err):
			s, gerr := d.get(ctx, t, name)
			if gerr != nil || s == nil {
				return nil, errors.Join(err, gerr)
			}
			return d.resume(ctx, t, name, s, pol)
		case isImageNotReady(err):
			if err := d.sleep(ctx, "waiting for the image to be prepared"); err != nil {
				return nil, err
			}
		default:
			return nil, fmt.Errorf("vercel: create sandbox %s: %w", name, err)
		}
	}
}

func (d *Driver) resume(ctx context.Context, t sandbox.Target, name string, s *sandboxResponse, pol networkPolicy) (*sandboxResponse, error) {
	for {
		switch {
		case s.Sandbox.Status == "running" && s.Session != nil && s.Session.Status == "running":
			return s, d.savePolicy(ctx, t, name, s, pol)
		case s.Sandbox.Status == "stopped":
			if err := d.savePolicy(ctx, t, name, s, pol); err != nil {
				return nil, err
			}
			var res sandboxResponse
			q := url.Values{"projectId": {t.Options[OptionProjectID]}, "resume": {"true"}}
			err := d.do(ctx, t, http.MethodGet, "/v2/sandboxes/"+url.PathEscape(name), q, nil, &res)
			switch {
			case isSnapshotLost(err):
				return nil, fmt.Errorf("%w (%s): %w", ErrSnapshotLost, name, err)
			case isBusy(err):
			case err != nil:
				return nil, fmt.Errorf("vercel: resume sandbox %s: %w", name, err)
			default:
				s = &res
				continue
			}
		}
		if err := d.sleep(ctx, "waiting for sandbox "+name); err != nil {
			return nil, err
		}
		next, err := d.get(ctx, t, name)
		if err != nil {
			return nil, err
		}
		if next == nil {
			return nil, fmt.Errorf("vercel: sandbox %s disappeared", name)
		}
		s = next
	}
}

func (d *Driver) keepRetention(ctx context.Context, t sandbox.Target, name string, s *sandboxResponse) error {
	sb := s.Sandbox
	exp := t.Settings.SnapshotExpiration.Milliseconds()
	drift := (sb.Persistent != nil && !*sb.Persistent) || (sb.SnapshotExpiration != nil && *sb.SnapshotExpiration != exp) ||
		(sb.KeepLastSnapshots != nil && (sb.KeepLastSnapshots.Count != t.Settings.Retention() ||
			(sb.KeepLastSnapshots.Expiration != nil && *sb.KeepLastSnapshots.Expiration != exp)))
	if !drift {
		return nil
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
	key := ""
	if r.AttemptID != "" {
		key = t.ID + "\x00" + r.Instance.ID + "\x00" + r.AttemptID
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
	name := SandboxName(r.Instance.ID)
	targetSession := r.ExpectedRunID
	stopDispatched := false
	for {
		s, err := d.get(ctx, t, name)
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
			return nil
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
			if !stopDispatched && r.AllowStop != nil {
				allow, ferr := r.AllowStop(ctx)
				if ferr != nil {
					return fmt.Errorf("%w: %w", provider.ErrStopNotDispatched, ferr)
				}
				if !allow {
					return provider.ErrStaleStop
				}
			}
			err := d.do(ctx, t, http.MethodPost, "/v2/sandboxes/sessions/"+url.PathEscape(targetSession)+"/stop", nil, map[string]any{}, nil)
			switch {
			case err == nil:
				stopDispatched = true
			case isGone(err) || isNotFound(err) || isBusy(err):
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

func (d *Driver) CurrentRunID(ctx context.Context, t sandbox.Target, inst provider.Instance) (runID string, ok bool, err error) {
	s, err := d.get(ctx, t, SandboxName(inst.ID))
	if err != nil {
		return "", false, err
	}
	if s == nil || s.Sandbox.Status != "running" || s.Sandbox.CurrentSessionID == "" {
		return "", false, nil
	}
	return s.Sandbox.CurrentSessionID, true, nil
}

func (d *Driver) IsStopped(ctx context.Context, t sandbox.Target, inst provider.Instance) (stopped, known bool, err error) {
	s, err := d.get(ctx, t, SandboxName(inst.ID))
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

func (d *Driver) Delete(ctx context.Context, t sandbox.Target, r provider.DeleteRequest) error {
	if r.KeepData {
		return provider.ErrDataNotProtected
	}
	name := SandboxName(r.Instance.ID)
	q := url.Values{"projectId": {t.Options[OptionProjectID]}, "deleteOrphanSnapshots": {"true"}}
	wait := d.PurgeWait
	if wait <= 0 {
		wait = time.Minute
	}
	deadline := time.Now().Add(wait)
	sandboxDeleted, snapshotDeleted := false, map[string]bool{}
	for {
		s, err := d.get(ctx, t, name)
		if err != nil {
			return err
		}
		if s != nil && !sandboxDeleted {
			if err := d.do(ctx, t, http.MethodDelete, "/v2/sandboxes/"+url.PathEscape(name), q, nil, nil); err != nil && !isNotFound(err) && !isBusy(err) && !isConflict(err) {
				return fmt.Errorf("vercel: delete sandbox %s: %w", name, err)
			}
			sandboxDeleted = true
		}
		snaps, err := d.snapshots(ctx, t, name)
		if err != nil {
			return err
		}
		if s == nil && len(snaps) == 0 {
			return nil
		}
		for _, id := range snaps {
			if snapshotDeleted[id] {
				continue
			}
			if err := d.do(ctx, t, http.MethodDelete, "/v2/sandboxes/snapshots/"+url.PathEscape(id), nil, nil, nil); err != nil && !isNotFound(err) && !isBusy(err) && !isConflict(err) {
				return fmt.Errorf("%w (%s: delete snapshot %s: %w)", ErrDataCleanupRequired, name, id, err)
			}
			snapshotDeleted[id] = true
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%w (%s: sandbox present %t, %d snapshots)", ErrDataCleanupRequired, name, s != nil, len(snaps))
		}
		if err := d.sleep(ctx, "waiting for sandbox "+name+" to be deleted"); err != nil {
			return err
		}
	}
}

func (d *Driver) snapshots(ctx context.Context, t sandbox.Target, name string) ([]string, error) {
	var ids []string
	cursor := ""
	for range 100 {
		q := url.Values{"project": {t.Options[OptionProjectID]}, "name": {name}, "limit": {"50"}}
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		var res struct {
			Snapshots []struct {
				ID     string `json:"id"`
				Status string `json:"status"`
			} `json:"snapshots"`
			Pagination struct {
				Next any `json:"next"`
			} `json:"pagination"`
		}
		if err := d.do(ctx, t, http.MethodGet, "/v2/sandboxes/snapshots", q, nil, &res); err != nil {
			return nil, fmt.Errorf("vercel: list snapshots of sandbox %s: %w", name, err)
		}
		for _, s := range res.Snapshots {
			if s.Status != "deleted" && s.ID != "" {
				ids = append(ids, s.ID)
			}
		}
		next := ""
		switch v := res.Pagination.Next.(type) {
		case string:
			next = v
		case float64:
			next = fmt.Sprintf("%.0f", v)
		}
		if next == "" || next == cursor {
			return ids, nil
		}
		cursor = next
	}
	return ids, nil
}

func (d *Driver) VerifyEphemeralAbsent(ctx context.Context, t sandbox.Target, inst provider.Instance, providerHandle string) (bool, error) {
	names := []string{SandboxName(inst.ID)}
	if providerHandle != "" && providerHandle != names[0] && !strings.HasPrefix(providerHandle, "sbx_") {
		names = append(names, providerHandle)
	}
	for _, name := range names {
		s, err := d.get(ctx, t, name)
		if err != nil {
			return false, err
		}
		if s != nil {
			if s.Sandbox.Status != "stopped" || (s.Session != nil && s.Session.Status != "stopped") || s.Sandbox.CurrentSnapshotID != "" {
				return false, nil
			}
		}
		snaps, err := d.snapshots(ctx, t, name)
		if err != nil {
			return false, err
		}
		if len(snaps) > 0 {
			return false, nil
		}
	}
	return true, nil
}

func (d *Driver) Renew(ctx context.Context, t sandbox.Target, inst provider.Instance) error {
	if inst.IsEphemeral() {
		return nil
	}
	s, err := d.get(ctx, t, SandboxName(inst.ID))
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
	err = d.do(ctx, t, http.MethodPost, "/v2/sandboxes/sessions/"+url.PathEscape(s.Session.ID)+"/extend-timeout", nil,
		map[string]any{"duration": extend.Milliseconds()}, nil)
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
	s, err := d.get(ctx, t, SandboxName(inst.ID))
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

func (d *Driver) startInit(ctx context.Context, t sandbox.Target, sessionID string, env map[string]string) error {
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
	cmd := map[string]any{"command": "/bin/sh", "args": []string{"-c", initScript}, "env": maps.Clone(env)}
	if err := d.do(ctx, t, http.MethodPost, "/v2/sandboxes/sessions/"+url.PathEscape(sessionID)+"/cmd", nil, cmd, &started); err != nil {
		return fmt.Errorf("vercel: start og-init: %w", err)
	}
	if started.Command.ID == "" {
		return nil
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
	if st.Command.ExitCode != nil {
		return fmt.Errorf("vercel: og-init exited with code %d", *st.Command.ExitCode)
	}
	return nil
}

func (d *Driver) DeliverToken(ctx context.Context, t sandbox.Target, inst provider.Instance, token string) error {
	s, err := d.get(ctx, t, SandboxName(inst.ID))
	if err != nil {
		return err
	}
	if s == nil || s.Sandbox.Status != "running" || s.Sandbox.CurrentSessionID == "" {
		return sandbox.ErrNoRunningSandbox
	}
	res, err := d.runWait(ctx, t, s.Sandbox.CurrentSessionID, map[string]any{
		"command": "/bin/sh", "args": []string{"-c", tokenScript}, "env": map[string]string{"OG_TOKEN": token},
	})
	if err != nil {
		return fmt.Errorf("vercel: deliver the bootstrap token: %w", err)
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

func (d *Driver) savePolicy(ctx context.Context, t sandbox.Target, name string, s *sandboxResponse, pol networkPolicy) error {
	if pol.matches(s.Sandbox.NetworkPolicy) {
		return nil
	}
	if err := d.do(ctx, t, http.MethodPatch, "/v2/sandboxes/"+url.PathEscape(name), url.Values{"projectId": {t.Options[OptionProjectID]}},
		map[string]any{"networkPolicy": pol}, nil); err != nil {
		return fmt.Errorf("vercel: save the network policy of sandbox %s: %w", name, err)
	}
	s.Sandbox.NetworkPolicy = pol.view()
	return nil
}

func (d *Driver) applySessionPolicy(ctx context.Context, t sandbox.Target, sess *apiSession, pol networkPolicy) error {
	if pol.matches(sess.NetworkPolicy) {
		return nil
	}
	if err := d.do(ctx, t, http.MethodPost, "/v2/sandboxes/sessions/"+url.PathEscape(sess.ID)+"/network-policy", nil, pol, nil); err != nil {
		return fmt.Errorf("vercel: update the network policy of session %s: %w", sess.ID, err)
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
	name := SandboxName(inst.ID)
	pol, err := d.toPolicy(policy, d.ServerName)
	if err != nil {
		return err
	}
	s, err := d.get(ctx, t, name)
	if err != nil {
		return err
	}
	if s == nil || s.Sandbox.Status != "running" || s.Session == nil || s.Session.Status != "running" {
		return sandbox.ErrNoRunningSandbox
	}
	if err := d.applySessionPolicy(ctx, t, s.Session, pol); err != nil {
		if isGone(err) {
			return sandbox.ErrNoRunningSandbox
		}
		return err
	}
	return d.savePolicy(ctx, t, name, s, pol)
}
