package sandbox

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/provider"
)

var flightKeySecret = []byte(rand.Text())

func FlightKey(operation string, revision int64, parts []string, options ...map[string]string) string {
	mac := hmac.New(sha256.New, flightKeySecret)
	_, _ = fmt.Fprintf(mac, "%q:%d:%q:%q", operation, revision, parts, options)
	return string(mac.Sum(nil))
}

type Target struct {
	ConfigurationRevision int64
	CredentialVersionID   string
	ID                    string
	TenantID              string
	Driver                string
	Hosting               string
	Endpoint              string
	APIKey                string
	Options               map[string]string
	ExtraOptions          map[string]string
	SandboxURL            string
	ClusterEgress         bool
	EgressMode            string
	Settings              Settings
}

type Settings struct {
	StrictAccountChecks bool
	CustomImagesOff     bool
	SnapshotRetention   int
	SnapshotExpiration  time.Duration
	RejectResourceShape bool
}

func SettingsFrom(s domain.SandboxTargetSettings) Settings {
	return Settings{
		StrictAccountChecks: s.StrictAccountChecks, CustomImagesOff: !s.CustomImages, SnapshotRetention: s.SnapshotRetention,
		SnapshotExpiration:  time.Duration(s.SnapshotExpirationDays) * 24 * time.Hour,
		RejectResourceShape: s.ResourceShape == domain.SandboxResourceShapeReject,
	}
}

func (s Settings) Retention() int { return max(s.SnapshotRetention, 1) }

type AccountChecker interface {
	AccountWarnings() map[string]string
}

func StrictCheck(d any, s Settings, c provider.SandboxCheck) provider.SandboxCheck {
	ac, ok := d.(AccountChecker)
	if !ok || !s.StrictAccountChecks || c.Error != "" {
		return c
	}
	msgs := ac.AccountWarnings()
	codes := make([]string, 0, len(msgs))
	for code := range msgs {
		if slices.Contains(c.Warnings, code) {
			codes = append(codes, code)
		}
	}
	if len(codes) == 0 {
		return c
	}
	slices.Sort(codes)
	c.Error = codes[0] + ": strict account checks are on: " + msgs[codes[0]]
	warnings := make([]string, 0, len(c.Warnings))
	for _, w := range c.Warnings {
		if w != codes[0] {
			warnings = append(warnings, w)
		}
	}
	c.Warnings = warnings
	return c
}

type ShapeFitter interface {
	ShapeMismatch(t Target, res provider.Resources) (reason string, mismatch bool)
}

const (
	TokenEnv  = "OPENGENT_TUNNEL_TOKEN"                              //nolint:gosec // 环境变量名，不是凭据
	TokenFile = "/var/lib/opengent-runtime/identity/bootstrap-token" //nolint:gosec // 文件路径，不是凭据
)

const (
	EnrollEnv     = "OPENGENT_TUNNEL_ENROLL"
	HubEnv        = "OPENGENT_TUNNEL_HUB"
	CredentialEnv = "OPENGENT_CREDENTIAL_ENDPOINT" //nolint:gosec // 环境变量名，不是凭据
)

func PlatformAddrs(env map[string]string, fallback []string) []string {
	var out []string
	for _, k := range []string{EnrollEnv, HubEnv, CredentialEnv} {
		if a := env[k]; a != "" && !slices.Contains(out, a) {
			out = append(out, a)
		}
	}
	if len(out) == 0 {
		return fallback
	}
	return out
}

type Driver interface {
	Capabilities() provider.Capabilities
	Check(ctx context.Context, t Target) provider.SandboxCheck
	Ensure(ctx context.Context, t Target, r provider.EnsureRequest) error
	Stop(ctx context.Context, t Target, r provider.StopRequest) error
	Delete(ctx context.Context, t Target, r provider.DeleteRequest) error
}

type EphemeralAbsenceVerifier interface {
	VerifyEphemeralAbsent(ctx context.Context, t Target, inst provider.Instance, providerHandle string) (bool, error)
}

type StopStateInspector interface {
	IsStopped(ctx context.Context, t Target, inst provider.Instance) (stopped, known bool, err error)
}

type RunInspector interface {
	CurrentRunID(ctx context.Context, t Target, inst provider.Instance) (runID string, ok bool, err error)
}

type StopGenerationFencer interface {
	StopGenerationFenced() bool
}

type DescriptorProvider interface {
	Descriptor() domain.SandboxDriverDescriptor
}

type EnsureTokenDriver interface {
	EnsureWithToken(context.Context, Target, provider.EnsureRequest, string) error
}

type MigrationHandleDriver interface {
	SupportsMigrationHandles() bool
}

type HandleState string

const (
	HandleStateRunning       HandleState = "running"
	HandleStateStopped       HandleState = "stopped"
	HandleStateAbsent        HandleState = "absent"
	HandleStateTransitioning HandleState = "transitioning"
	HandleStateFailed        HandleState = "failed"
	HandleStateUnknown       HandleState = "unknown"
)

type HandleStateInspector interface {
	InspectHandleState(ctx context.Context, t Target, inst provider.Instance, providerHandle string) (HandleState, error)
}

type PlacementHandleDiscoverer interface {
	DiscoverHandle(ctx context.Context, t Target, inst provider.Instance) (handle string, found bool, err error)
}

func ValidateDriver(name string, d Driver) error {
	if driverIsNil(d) {
		return fmt.Errorf("sandbox driver %q is nil", name)
	}
	caps := d.Capabilities()
	if dp, ok := d.(DescriptorProvider); ok {
		desc := dp.Descriptor()
		if name != "" && desc.Driver != name {
			return fmt.Errorf("sandbox driver %q descriptor mismatch: got %q", name, desc.Driver)
		}
		return validateDescriptor(desc, d, caps)
	}
	if caps.Ephemeral {
		if _, ok := d.(EphemeralAbsenceVerifier); !ok {
			return fmt.Errorf("sandbox driver %q declares Ephemeral capability but does not implement EphemeralAbsenceVerifier", name)
		}
	}
	if caps.Hibernate == provider.HibernateStop {
		_, isDeliverer := d.(TokenDeliverer)
		_, isEnsureToken := d.(EnsureTokenDriver)
		if !isDeliverer && !isEnsureToken {
			return fmt.Errorf("sandbox driver %q declares Hibernate=stop but implements neither TokenDeliverer nor EnsureTokenDriver", name)
		}
	}
	return nil
}

type Limits interface {
	Limits(t Target) provider.ResourceLimits
}

type RunLimiter interface {
	MaxRunFor(t Target) time.Duration
}

type TokenDeliverer interface {
	DeliverToken(ctx context.Context, t Target, inst provider.Instance, token string) error
}

type EgressApplier interface {
	PlatformEgressEnabled() bool
	EgressSpec() provider.EgressSpec
	ApplyEgress(ctx context.Context, t Target, inst provider.Instance, policy provider.NativeEgress) error
}

var ErrNoRunningSandbox = errors.New("the instance has no running sandbox")

func AsEgressApplier(d any) (EgressApplier, bool) {
	ea, ok := d.(EgressApplier)
	if !ok || !ea.PlatformEgressEnabled() {
		return nil, false
	}
	return ea, true
}

func EgressModes(d Driver) []string {
	if _, ok := AsEgressApplier(d); ok {
		return []string{provider.EgressTunnel, provider.EgressPlatform}
	}
	return []string{provider.EgressTunnel}
}

func CapabilitiesFor(d Driver, t Target) provider.Capabilities {
	c := d.Capabilities()
	c.Access, c.Nodes, c.Isolation, c.Egress = provider.AccessInstanceTunnel, false, provider.IsolationProviderManaged, provider.EgressTunnel
	if _, ok := AsEgressApplier(d); ok && t.EgressMode == provider.EgressPlatform {
		c.Egress = provider.EgressPlatform
	}
	if t.Hosting != "" {
		c.Hosting = t.Hosting
	}
	if rl, ok := d.(RunLimiter); ok {
		t.Hosting = c.Hosting
		c.MaxRun = max(rl.MaxRunFor(t), 0)
	}
	if c.Persistence == "" {
		c.Persistence = provider.PersistencePause
	}
	if c.Hibernate == "" {
		c.Hibernate = provider.HibernatePause
	}
	if t.Settings.CustomImagesOff {
		c.CustomImage = false
	}
	return c
}

func LimitsFor(d Driver, t Target, checked *provider.ResourceLimits) provider.ResourceLimits {
	var l provider.ResourceLimits
	if dl, ok := d.(Limits); ok {
		l = dl.Limits(t)
	}
	if checked != nil {
		l = l.Tighter(*checked)
	}
	return l
}

const TemplatePublicationTimeout = 10 * time.Minute

type Template struct {
	Republishing         bool
	ResourceID           string
	ResourceAccount      string
	BuildID              string
	Prior                *TemplateRegistration
	ConfirmedAbsentID    string
	ConfigurationChanged bool
	Name                 string
	Image                string
	CPUCount             int64
	MemoryMB             int64
	Status               string
	Error                string
}

type TemplateRecorder interface {
	RecordSandboxTemplate(ctx context.Context, t Target, tpl Template) error
}

type TemplateRegistration struct {
	Version           string
	Bound             bool
	Publishing        bool
	CredentialChanged bool
	ResourceAccount   string
	ResourceID        string
	BuildID           string
	Status            string
}

type TemplateRegistry interface {
	TemplateRecorder
	LookupSandboxTemplate(ctx context.Context, t Target, tpl Template) (TemplateRegistration, error)
	ClaimSandboxTemplateBuild(ctx context.Context, t Target, tpl Template) error
}

func ObserveTemplate(ctx context.Context, recorder TemplateRecorder, target Target, tpl *Template) error {
	registry, ok := recorder.(TemplateRegistry)
	if !ok {
		return nil
	}
	prior, err := registry.LookupSandboxTemplate(ctx, target, *tpl)
	if err != nil {
		return err
	}
	tpl.Prior = &prior
	tpl.ConfirmedAbsentID = ""
	return nil
}

func RecordTemplate(ctx context.Context, recorder TemplateRecorder, target Target, tpl Template) error {
	if recorder == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var err error
	for attempt := range 3 {
		if attempt > 0 {
			select {
			case <-ctx.Done():
			case <-time.After(time.Duration(attempt) * 50 * time.Millisecond):
			}
		}
		if ctx.Err() != nil {
			err = ctx.Err()
			break
		}
		err = recorder.RecordSandboxTemplate(ctx, target, tpl)
		if err == nil {
			return nil
		}
		if errors.Is(err, ErrTemplateIdentity) {
			break
		}
	}
	msg := fmt.Sprintf("sandbox template %q registration failed on target %s at revision %d (%s), reconciliation required", tpl.Name, target.ID, target.ConfigurationRevision, tpl.Status)
	return &redactedError{msg: Redact(msg, target.APIKey), cause: err}
}

type TemplatePreparer interface {
	Prepare(ctx context.Context, t Target, image string, res provider.Resources) error
}

type TemplateRemover interface {
	RemoveTemplate(ctx context.Context, t Target, tpl Template) error
}

var ErrTemplateIdentity = errors.New("cannot verify the registered sandbox template identity")

var ErrTemplateInUse = errors.New("the template is still used by sandboxes on the platform")

const ImageArch = domain.SandboxImageArch

func ImagePrepareError(err error) error {
	if err == nil || errors.Is(err, context.Canceled) {
		return err
	}
	return fmt.Errorf("%s: %w", provider.CodeImagePrepareFailed, err)
}

type Renewer interface {
	Renew(ctx context.Context, t Target, inst provider.Instance) error
}

var ErrSandboxPaused = errors.New("sandbox is paused on the platform")

type SessionLimiter interface {
	SessionDeadline(ctx context.Context, t Target, inst provider.Instance) (deadline time.Time, ok bool, err error)
}

type DataKeeper interface {
	KeepsData() bool
}

type Router struct {
	Drivers  map[string]Driver
	registry atomic.Pointer[Registry]
	Lookup   func(ctx context.Context, tenantID, targetID string) (Target, error)
	Report   func(ctx context.Context, attemptID string, err error) error
	Dialer   interface {
		Dial(ctx context.Context, inst provider.Instance, port uint32) (net.Conn, error)
	}
	Timeout                time.Duration
	EphemeralVerifyTimeout time.Duration
	Logger                 *slog.Logger
	Egress                 func(ctx context.Context, inst provider.Instance, t Target, spec provider.EgressSpec, platformAddrs []string) (*provider.NativeEgress, error)
	EgressApplied          func(ctx context.Context, inst provider.Instance, t Target, policy provider.NativeEgress) error
	VerifyStopAttempt      func(ctx context.Context, inst provider.Instance, attemptID string) (bool, error)

	stopGate AttemptGate
}

func (r *Router) SetRegistry(registry *Registry) error {
	if err := registry.Validate(); err != nil {
		return err
	}
	r.registry.Store(registry)
	return nil
}

func (r *Router) driver(name string) (Driver, bool) {
	if registry := r.registry.Load(); registry != nil {
		registration, ok := registry.lookupEntry(name)
		return registration.Driver, ok
	}
	driver, ok := r.Drivers[name]
	return driver, ok
}

func (r *Router) Register(name string, d Driver) error {
	if r.registry.Load() != nil {
		return errors.New("cannot register a driver after installing the sandbox registry")
	}
	if err := ValidateDriver(name, d); err != nil {
		return err
	}
	if r.Drivers == nil {
		r.Drivers = map[string]Driver{}
	}
	r.Drivers[name] = d
	return nil
}

func (r *Router) ValidateDrivers() error {
	if registry := r.registry.Load(); registry != nil {
		return registry.Validate()
	}
	for name, d := range r.Drivers {
		if err := ValidateDriver(name, d); err != nil {
			return err
		}
	}
	return nil
}

func (r *Router) Capabilities() provider.Capabilities {
	return provider.Capabilities{
		Persistence: provider.PersistencePause, Hibernate: provider.HibernatePause, Access: provider.AccessInstanceTunnel,
		Egress: provider.EgressTunnel, Isolation: provider.IsolationProviderManaged, UserIsolation: true, Nodes: false,
		CustomImage: false, Ephemeral: true, Fork: true, EgressProfiles: []string{"default", "hermetic"},
	}
}

func (r *Router) warn(ctx context.Context, msg string, args ...any) {
	if r.Logger != nil {
		r.Logger.WarnContext(ctx, msg, args...)
	}
}

func (r *Router) VerifyEphemeralAbsent(ctx context.Context, inst provider.Instance, providerHandle string) (bool, error) {
	if inst.TargetID == "" {
		return false, fmt.Errorf("instance %s is not placed on a sandbox target", inst.ID)
	}
	t, err := r.Lookup(ctx, inst.TenantID, inst.TargetID)
	if err != nil {
		return false, fmt.Errorf("load sandbox target %s: %w", inst.TargetID, err)
	}
	d, ok := r.driver(t.Driver)
	if !ok {
		return false, fmt.Errorf("sandbox driver %s is not available", t.Driver)
	}
	v, ok := d.(EphemeralAbsenceVerifier)
	if !ok {
		return false, fmt.Errorf("sandbox driver %s does not implement positive ephemeral absence verification", t.Driver)
	}
	absent, err := v.VerifyEphemeralAbsent(ctx, t, inst, providerHandle)
	return absent, RedactError(err, t.APIKey)
}

func (r *Router) SupportsEphemeralAbsenceVerification(ctx context.Context, inst provider.Instance) bool {
	if r == nil || inst.TargetID == "" || r.Lookup == nil {
		return false
	}
	t, err := r.Lookup(ctx, inst.TenantID, inst.TargetID)
	if err != nil {
		return false
	}
	d, ok := r.driver(t.Driver)
	if !ok {
		return false
	}
	_, ok = d.(EphemeralAbsenceVerifier)
	return ok
}

func (r *Router) DriverSupportsMigrationHandles(driverName string) bool {
	if r == nil || driverName == "" {
		return false
	}
	d, ok := r.driver(driverName)
	if !ok {
		return false
	}
	mh, ok := d.(MigrationHandleDriver)
	return ok && mh.SupportsMigrationHandles()
}

func (r *Router) SupportsMigrationHandles(ctx context.Context, tenantID, targetID string) (bool, error) {
	if r == nil || r.Lookup == nil || tenantID == "" || targetID == "" {
		return false, errors.New("sandbox target lookup is not configured")
	}
	t, err := r.Lookup(ctx, tenantID, targetID)
	if err != nil {
		return false, fmt.Errorf("load sandbox target %s: %w", targetID, err)
	}
	return r.DriverSupportsMigrationHandles(t.Driver), nil
}

func (r *Router) DeleteEphemeralSync(ctx context.Context, req provider.DeleteRequest) error {
	if req.Instance.TargetID == "" {
		return fmt.Errorf("instance %s is not placed on a sandbox target", req.Instance.ID)
	}
	t, err := r.Lookup(ctx, req.Instance.TenantID, req.Instance.TargetID)
	if err != nil {
		return fmt.Errorf("load sandbox target %s: %w", req.Instance.TargetID, err)
	}
	d, ok := r.driver(t.Driver)
	if !ok {
		return fmt.Errorf("sandbox driver %s is not available", t.Driver)
	}
	if k, has := d.(DataKeeper); req.KeepData && (!has || !k.KeepsData()) {
		return provider.ErrDataNotProtected
	}
	timeout := defaultDeleteDispatchTimeout
	if r.Timeout > 0 {
		timeout = min(r.Timeout, defaultDeleteDispatchTimeout)
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	key := ""
	if req.AttemptID != "" {
		key = "delete\x00" + t.ID + "\x00" + req.Instance.ID + "\x00" + req.AttemptID
	}
	return r.stopGate.Do(cctx, key, func() error {
		return RedactError(d.Delete(cctx, t, req), t.APIKey)
	})
}

func (r *Router) CapabilitiesOf(t Target) provider.Capabilities {
	if registry := r.registry.Load(); registry != nil {
		registration, ok := registry.lookupEntry(t.Driver)
		if !ok {
			return provider.Capabilities{}
		}
		return registration.capabilitiesForTrusted(t)
	}
	d, ok := r.Drivers[t.Driver]
	if !ok {
		return provider.Capabilities{}
	}
	return CapabilitiesFor(d, t)
}

func (r *Router) CapabilitiesFor(ctx context.Context, inst provider.Instance) (provider.Capabilities, error) {
	if inst.TargetID == "" {
		return provider.Capabilities{}, fmt.Errorf("instance %s is not placed on a sandbox target", inst.ID)
	}
	t, err := r.Lookup(ctx, inst.TenantID, inst.TargetID)
	if err != nil {
		return provider.Capabilities{}, fmt.Errorf("load sandbox target %s: %w", inst.TargetID, err)
	}
	caps := r.CapabilitiesOf(t)
	if caps.Access == "" {
		return provider.Capabilities{}, fmt.Errorf("sandbox driver %s is not available", t.Driver)
	}
	return caps, nil
}

func (r *Router) ShapeMismatch(t Target, res provider.Resources) (string, bool) {
	d, _ := r.driver(t.Driver)
	sf, ok := d.(ShapeFitter)
	if !ok {
		return "", false
	}
	return sf.ShapeMismatch(t, res)
}

func (r *Router) LimitsFor(t Target, checked *provider.ResourceLimits) provider.ResourceLimits {
	d, ok := r.driver(t.Driver)
	if !ok {
		return provider.ResourceLimits{}
	}
	return LimitsFor(d, t, checked)
}

func (r *Router) Ensure(ctx context.Context, req provider.EnsureRequest) error {
	return r.dispatch(ctx, req.Instance, req.AttemptID, "ensure", func(ctx context.Context, d Driver, t Target) error {
		ea, ok := AsEgressApplier(d)
		if !ok || r.Egress == nil {
			if t.EgressMode == provider.EgressPlatform {
				return fmt.Errorf("sandbox driver %s cannot apply a platform egress policy", t.Driver)
			}
			return ensureAndDeliver(ctx, d, t, req)
		}
		pol, err := r.Egress(ctx, req.Instance, t, ea.EgressSpec(), PlatformAddrs(req.Env, nil))
		if err != nil {
			return fmt.Errorf("egress policy for %s: %w", req.Instance.ID, err)
		}
		req.Egress = pol
		if err := ensureAndDeliver(ctx, d, t, req); err != nil {
			return err
		}
		if pol != nil && r.EgressApplied != nil {
			if err := r.EgressApplied(ctx, req.Instance, t, *pol); err != nil {
				r.warn(ctx, "record the applied egress policy", "instance_id", req.Instance.ID, "error", err)
			}
		}
		return nil
	}, requestSecrets(req)...)
}

func (r *Router) EgressSpecOf(driver string) (provider.EgressSpec, bool) {
	d, _ := r.driver(driver)
	ea, ok := AsEgressApplier(d)
	if !ok {
		return provider.EgressSpec{}, false
	}
	return ea.EgressSpec(), true
}

func (r *Router) ApplyEgress(ctx context.Context, inst provider.Instance, policy provider.NativeEgress) error {
	if inst.TargetID == "" {
		return fmt.Errorf("instance %s is not placed on a sandbox target", inst.ID)
	}
	t, err := r.Lookup(ctx, inst.TenantID, inst.TargetID)
	if err != nil {
		return fmt.Errorf("load sandbox target %s: %w", inst.TargetID, err)
	}
	d, _ := r.driver(t.Driver)
	ea, ok := AsEgressApplier(d)
	if !ok {
		return fmt.Errorf("sandbox driver %s cannot apply a platform egress policy", t.Driver)
	}
	return RedactError(ea.ApplyEgress(ctx, t, inst, policy), t.APIKey)
}

func ensureAndDeliver(ctx context.Context, d Driver, t Target, req provider.EnsureRequest) error {
	td, isDeliverer := d.(TokenDeliverer)
	tokenDriver, isEnsureToken := d.(EnsureTokenDriver)
	if CapabilitiesFor(d, t).Hibernate == provider.HibernateStop && !isDeliverer && !isEnsureToken {
		return fmt.Errorf("sandbox driver %s hibernates by stopping but cannot deliver bootstrap tokens", t.Driver)
	}
	if !isDeliverer && !isEnsureToken {
		return d.Ensure(ctx, t, req)
	}
	token := req.Env[TokenEnv]
	stripped := req
	if len(req.Env) > 0 {
		stripped.Env = maps.Clone(req.Env)
		delete(stripped.Env, TokenEnv)
	}
	if token != "" && isEnsureToken {
		return tokenDriver.EnsureWithToken(ctx, t, stripped, token)
	}
	if err := d.Ensure(ctx, t, stripped); err != nil {
		return err
	}
	if token == "" || !isDeliverer {
		return nil
	}
	if err := td.DeliverToken(ctx, t, req.Instance, token); err != nil {
		return fmt.Errorf("deliver the bootstrap token to %s: %w", req.Instance.ID, err)
	}
	return nil
}

func (r *Router) Stop(ctx context.Context, req provider.StopRequest) error {
	if req.AllowStop == nil && r.VerifyStopAttempt != nil && req.AttemptID != "" {
		verify := r.VerifyStopAttempt
		inst, attemptID := req.Instance, req.AttemptID
		req.AllowStop = func(fctx context.Context) (bool, error) {
			return verify(fctx, inst, attemptID)
		}
	}
	if err := r.dispatchWithTimeout(ctx, req.Instance, req.AttemptID, "stop", req.Timeout, func(ctx context.Context, d Driver, t Target) error {
		if req.AllowStop != nil {
			allow, ferr := req.AllowStop(ctx)
			if ferr != nil {
				return fmt.Errorf("%w: %w", provider.ErrStopNotDispatched, ferr)
			}
			if !allow {
				return provider.ErrStaleStop
			}
		}
		return d.Stop(ctx, t, req)
	}); err != nil {
		return fmt.Errorf("%w: %w", provider.ErrStopNotDispatched, err)
	}
	return nil
}

func (r *Router) Delete(ctx context.Context, req provider.DeleteRequest) error {
	return r.dispatch(ctx, req.Instance, req.AttemptID, "delete", func(ctx context.Context, d Driver, t Target) error {
		if k, ok := d.(DataKeeper); req.KeepData && (!ok || !k.KeepsData()) {
			return provider.ErrDataNotProtected
		}
		if err := d.Delete(ctx, t, req); err != nil {
			return err
		}
		if req.Instance.IsEphemeral() && !req.Rebuild && !req.KeepData {
			v, ok := d.(EphemeralAbsenceVerifier)
			if !ok {
				return fmt.Errorf("sandbox driver %s does not implement positive ephemeral absence verification", t.Driver)
			}
			verifyTimeout := defaultEphemeralVerifyTimeout
			if r.EphemeralVerifyTimeout > 0 {
				verifyTimeout = r.EphemeralVerifyTimeout
			}
			vctx, cancel := context.WithTimeout(ctx, verifyTimeout)
			defer cancel()
			absent, err := v.VerifyEphemeralAbsent(vctx, t, req.Instance, "")
			if err != nil {
				return fmt.Errorf("verify ephemeral absence for %s: %w", req.Instance.ID, err)
			}
			if !absent {
				return fmt.Errorf("ephemeral sandbox or storage still present for %s after delete", req.Instance.ID)
			}
		}
		return nil
	})
}

func (r *Router) Renew(ctx context.Context, inst provider.Instance) error {
	t, err := r.Lookup(ctx, inst.TenantID, inst.TargetID)
	if err != nil {
		return fmt.Errorf("load sandbox target %s: %w", inst.TargetID, err)
	}
	d, _ := r.driver(t.Driver)
	rn, ok := d.(Renewer)
	if !ok {
		return nil
	}
	return RedactError(rn.Renew(ctx, t, inst), t.APIKey)
}

func (r *Router) SessionDrivers() []string {
	var out []string
	if registry := r.registry.Load(); registry != nil {
		for name, registration := range registry.entries {
			if _, ok := registration.Driver.(SessionLimiter); ok {
				out = append(out, name)
			}
		}
	} else {
		for name, d := range r.Drivers {
			if _, ok := d.(SessionLimiter); ok {
				out = append(out, name)
			}
		}
	}
	slices.Sort(out)
	return out
}

func (r *Router) SessionDeadline(ctx context.Context, inst provider.Instance) (time.Time, bool, error) {
	if inst.TargetID == "" {
		return time.Time{}, false, fmt.Errorf("instance %s is not placed on a sandbox target", inst.ID)
	}
	t, err := r.Lookup(ctx, inst.TenantID, inst.TargetID)
	if err != nil {
		return time.Time{}, false, fmt.Errorf("load sandbox target %s: %w", inst.TargetID, err)
	}
	d, _ := r.driver(t.Driver)
	sl, ok := d.(SessionLimiter)
	if !ok {
		return time.Time{}, false, nil
	}
	deadline, ok, err := sl.SessionDeadline(ctx, t, inst)
	return deadline, ok, RedactError(err, t.APIKey)
}

func (r *Router) KeepsData(ctx context.Context, inst provider.Instance) bool {
	if inst.TargetID == "" {
		return false
	}
	t, err := r.Lookup(ctx, inst.TenantID, inst.TargetID)
	if err != nil {
		r.warn(ctx, "load sandbox target", "target_id", inst.TargetID, "error", err)
		return false
	}
	d, _ := r.driver(t.Driver)
	k, ok := d.(DataKeeper)
	return ok && k.KeepsData()
}

func (r *Router) Dial(ctx context.Context, inst provider.Instance, port uint32) (net.Conn, error) {
	return r.Dialer.Dial(ctx, inst, port)
}

func (r *Router) IsStopped(ctx context.Context, inst provider.Instance) (stopped, known bool, err error) {
	if inst.TargetID == "" {
		return false, false, fmt.Errorf("instance %s is not placed on a sandbox target", inst.ID)
	}
	t, err := r.Lookup(ctx, inst.TenantID, inst.TargetID)
	if err != nil {
		return false, false, fmt.Errorf("load sandbox target %s: %w", inst.TargetID, err)
	}
	d, _ := r.driver(t.Driver)
	ins, ok := d.(StopStateInspector)
	if !ok {
		return false, false, nil
	}
	stopped, known, err = ins.IsStopped(ctx, t, inst)
	if err != nil {
		return false, false, RedactError(err, t.APIKey)
	}
	return stopped, known, nil
}

func (r *Router) CurrentRunID(ctx context.Context, inst provider.Instance) (runID string, supported, ok bool, err error) {
	if inst.TargetID == "" {
		return "", false, false, fmt.Errorf("instance %s is not placed on a sandbox target", inst.ID)
	}
	t, err := r.Lookup(ctx, inst.TenantID, inst.TargetID)
	if err != nil {
		return "", false, false, fmt.Errorf("load sandbox target %s: %w", inst.TargetID, err)
	}
	d, _ := r.driver(t.Driver)
	ri, has := d.(RunInspector)
	if !has {
		return "", false, false, nil
	}
	runID, ok, err = ri.CurrentRunID(ctx, t, inst)
	if err != nil {
		return "", true, false, RedactError(err, t.APIKey)
	}
	return runID, true, ok, nil
}

func (r *Router) StopGenerationFenced(ctx context.Context, inst provider.Instance) bool {
	if inst.TargetID == "" {
		return false
	}
	t, err := r.Lookup(ctx, inst.TenantID, inst.TargetID)
	if err != nil {
		return false
	}
	d, _ := r.driver(t.Driver)
	sf, ok := d.(StopGenerationFencer)
	return ok && sf.StopGenerationFenced()
}

func Redact(s string, secrets ...string) string {
	for _, sec := range secrets {
		if sec != "" {
			s = strings.ReplaceAll(s, sec, "[redacted]")
		}
	}
	return s
}

type redactedError struct {
	msg   string
	cause error
}

func (e *redactedError) Error() string { return e.msg }

func (e *redactedError) Unwrap() error { return e.cause }

func RedactError(err error, secrets ...string) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	if red := Redact(msg, secrets...); red != msg {
		return &redactedError{msg: red, cause: err}
	}
	return err
}

func requestSecrets(req provider.EnsureRequest) []string {
	out := []string{req.Env[TokenEnv]}
	if a := req.RegistryAuth; a != nil {
		out = append(out, a.Token, a.Password)
	}
	return out
}

const (
	defaultStopDispatchTimeout    = 50 * time.Second
	defaultDeleteDispatchTimeout  = 2 * time.Minute
	defaultEphemeralVerifyTimeout = 30 * time.Second
)

func (r *Router) dispatch(ctx context.Context, inst provider.Instance, attemptID, action string, call func(context.Context, Driver, Target) error, secrets ...string) error {
	return r.dispatchWithTimeout(ctx, inst, attemptID, action, 0, call, secrets...)
}

func (r *Router) dispatchWithTimeout(ctx context.Context, inst provider.Instance, attemptID, action string, callTimeout time.Duration, call func(context.Context, Driver, Target) error, secrets ...string) error {
	if inst.TargetID == "" {
		return fmt.Errorf("instance %s is not placed on a sandbox target", inst.ID)
	}
	t, err := r.Lookup(ctx, inst.TenantID, inst.TargetID)
	if err != nil {
		return fmt.Errorf("load sandbox target %s: %w", inst.TargetID, err)
	}
	d, ok := r.driver(t.Driver)
	if !ok {
		return fmt.Errorf("sandbox driver %s is not available", t.Driver)
	}
	timeout := r.Timeout
	if timeout <= 0 {
		timeout = 10 * time.Minute
	}
	switch action {
	case "stop":
		if callTimeout > 0 {
			timeout = min(timeout, callTimeout)
		} else {
			timeout = min(timeout, defaultStopDispatchTimeout)
		}
	case "delete":
		if callTimeout > 0 {
			timeout = min(timeout, callTimeout)
		} else {
			timeout = min(timeout, defaultDeleteDispatchTimeout)
		}
	}
	go func() {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
		defer cancel()
		key := ""
		if (action == "stop" || action == "delete") && attemptID != "" {
			key = action + "\x00" + t.ID + "\x00" + inst.ID + "\x00" + attemptID
		}
		err := r.stopGate.Do(cctx, key, func() error {
			return RedactError(call(cctx, d, t), append(secrets, t.APIKey)...)
		})
		if err != nil {
			r.warn(cctx, "sandbox platform call failed", "action", action, "instance_id", inst.ID, "target_id", t.ID, "driver", t.Driver, "error", err)
		}
		rctx, rcancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer rcancel()
		if rerr := r.Report(rctx, attemptID, err); rerr != nil {
			r.warn(rctx, "record sandbox result", "attempt_id", attemptID, "error", rerr)
		}
	}()
	return nil
}
