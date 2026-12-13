package sandbox

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"slices"
	"strings"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/provider"
)

type Target struct {
	ID            string
	TenantID      string
	Driver        string
	Hosting       string
	Endpoint      string
	APIKey        string
	Options       map[string]string
	SandboxURL    string
	ClusterEgress bool
	EgressMode    string
	Settings      Settings
}

// 零值须保持默认行为，新增配置项不可破坏未加载设置的调用方。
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

// 冷启动/重建容器导致原证书与创建期 env 令牌失效时，驱动写入新令牌供 Runtime Agent 优先读取。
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

// EphemeralAbsenceVerifier is implemented by sandbox drivers that can positively verify
// both compute and ephemeral volume deletion (D-144).
type EphemeralAbsenceVerifier interface {
	VerifyEphemeralAbsent(ctx context.Context, t Target, inst provider.Instance, providerHandle string) (bool, error)
}

// 只读确认暂停/停止终态；列表暂缺或过渡态须返 known=false，绝不误判已停导致重复建沙箱。
type StopStateInspector interface {
	IsStopped(ctx context.Context, t Target, inst provider.Instance) (stopped, known bool, err error)
}

// 只读返回平台原生运行轮次标识，随 ExpectedRunID 传入 Stop 防跨副本误停新运行。
type RunInspector interface {
	CurrentRunID(ctx context.Context, t Target, inst provider.Instance) (runID string, ok bool, err error)
}

// 服务端按不可变代次/会话隔离 Stop 的驱动实现（如 Vercel）；
// 未实现时平台按复用 ID 停机，首笔 Stop 未决前绝不叠加第二笔 Stop 或 Ensure。
type StopGenerationFencer interface {
	StopGenerationFenced() bool
}

type Limits interface {
	Limits(t Target) provider.ResourceLimits
}

// 单次运行上限随目标配置变化时实现；若同时实现 SessionLimiter 须用同一上限。
type RunLimiter interface {
	MaxRunFor(t Target) time.Duration
}

// Hibernate=stop 驱动必须实现（否则启动失败），每次 Ensure 成功后投递新令牌至 TokenFile。
type TokenDeliverer interface {
	DeliverToken(ctx context.Context, t Target, inst provider.Instance, token string) error
}

// 支持 egress=platform 的驱动须创建即带策略、恢复后先下发再启 og-init；未运行返 ErrNoRunningSandbox。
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

type Template struct {
	Name     string
	Image    string
	CPUCount int64
	MemoryMB int64
	Status   string
	Error    string
}

type TemplateRecorder interface {
	RecordSandboxTemplate(ctx context.Context, t Target, tpl Template) error
}

type TemplatePreparer interface {
	Prepare(ctx context.Context, t Target, image string, res provider.Resources) error
}

type TemplateRemover interface {
	RemoveTemplate(ctx context.Context, t Target, tpl Template) error
}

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

// 只读返回运行中会话硬上限，绝不可唤醒已暂停/停止沙箱。
type SessionLimiter interface {
	SessionDeadline(ctx context.Context, t Target, inst provider.Instance) (deadline time.Time, ok bool, err error)
}

type DataKeeper interface {
	KeepsData() bool
}

type Router struct {
	Drivers map[string]Driver
	Lookup  func(ctx context.Context, tenantID, targetID string) (Target, error)
	Report  func(ctx context.Context, attemptID string, err error) error
	Dialer  interface {
		Dial(ctx context.Context, inst provider.Instance, port uint32) (net.Conn, error)
	}
	Timeout       time.Duration
	Logger        *slog.Logger
	Egress        func(ctx context.Context, inst provider.Instance, t Target, spec provider.EgressSpec, platformAddrs []string) (*provider.NativeEgress, error)
	EgressApplied func(ctx context.Context, inst provider.Instance, t Target, policy provider.NativeEgress) error
	// 后台发 /pause 或 /stop 前查库确认 attemptID 仍处活跃 await_stop，否则返 ErrStaleStop。
	VerifyStopAttempt func(ctx context.Context, inst provider.Instance, attemptID string) (bool, error)

	stopGate AttemptGate
}

func (r *Router) Capabilities() provider.Capabilities {
	return provider.Capabilities{
		Persistence: provider.PersistencePause, Hibernate: provider.HibernatePause, Access: provider.AccessInstanceTunnel,
		Egress: provider.EgressTunnel, Isolation: provider.IsolationProviderManaged, UserIsolation: true, Nodes: false,
		CustomImage: false, Ephemeral: true, Fork: true, EgressProfiles: []string{"default", "hermetic"},
	}
}

// VerifyEphemeralAbsent delegates positive absence verification to the target driver (D-144).
func (r *Router) VerifyEphemeralAbsent(ctx context.Context, inst provider.Instance, providerHandle string) (bool, error) {
	if inst.TargetID == "" {
		return false, fmt.Errorf("instance %s is not placed on a sandbox target", inst.ID)
	}
	t, err := r.Lookup(ctx, inst.TenantID, inst.TargetID)
	if err != nil {
		return false, fmt.Errorf("load sandbox target %s: %w", inst.TargetID, err)
	}
	d, ok := r.Drivers[t.Driver]
	if !ok {
		return false, fmt.Errorf("sandbox driver %s is not available", t.Driver)
	}
	v, ok := d.(EphemeralAbsenceVerifier)
	if !ok {
		return false, fmt.Errorf("sandbox driver %s does not implement positive ephemeral absence verification", t.Driver)
	}
	return v.VerifyEphemeralAbsent(ctx, t, inst, providerHandle)
}

// SupportsEphemeralAbsenceVerification reports whether the target sandbox driver implements
// positive compute + volume absence verification (D-144).
func (r *Router) SupportsEphemeralAbsenceVerification(ctx context.Context, inst provider.Instance) bool {
	if r == nil || inst.TargetID == "" || r.Lookup == nil {
		return false
	}
	t, err := r.Lookup(ctx, inst.TenantID, inst.TargetID)
	if err != nil {
		return false
	}
	d, ok := r.Drivers[t.Driver]
	if !ok {
		return false
	}
	_, ok = d.(EphemeralAbsenceVerifier)
	return ok
}

// DeleteEphemeralSync synchronously deletes an ephemeral sandbox with secret redaction and
// stopGate serialization, without invoking async operation result reporting (D-144).
func (r *Router) DeleteEphemeralSync(ctx context.Context, req provider.DeleteRequest) error {
	if req.Instance.TargetID == "" {
		return fmt.Errorf("instance %s is not placed on a sandbox target", req.Instance.ID)
	}
	t, err := r.Lookup(ctx, req.Instance.TenantID, req.Instance.TargetID)
	if err != nil {
		return fmt.Errorf("load sandbox target %s: %w", req.Instance.TargetID, err)
	}
	d, ok := r.Drivers[t.Driver]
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
	d, ok := r.Drivers[t.Driver]
	if !ok {
		return provider.Capabilities{}, fmt.Errorf("sandbox driver %s is not available", t.Driver)
	}
	return CapabilitiesFor(d, t), nil
}

func (r *Router) ShapeMismatch(t Target, res provider.Resources) (string, bool) {
	sf, ok := r.Drivers[t.Driver].(ShapeFitter)
	if !ok {
		return "", false
	}
	return sf.ShapeMismatch(t, res)
}

func (r *Router) LimitsFor(t Target, checked *provider.ResourceLimits) provider.ResourceLimits {
	d, ok := r.Drivers[t.Driver]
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
				// 记录失败只让同步任务多下发一次（摘要不同即重新下发），不影响启动。
				r.Logger.WarnContext(ctx, "record the applied egress policy", "instance_id", req.Instance.ID, "error", err)
			}
		}
		return nil
	}, requestSecrets(req)...)
}

func (r *Router) EgressSpecOf(driver string) (provider.EgressSpec, bool) {
	ea, ok := AsEgressApplier(r.Drivers[driver])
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
	ea, ok := AsEgressApplier(r.Drivers[t.Driver])
	if !ok {
		return fmt.Errorf("sandbox driver %s cannot apply a platform egress policy", t.Driver)
	}
	return RedactError(ea.ApplyEgress(ctx, t, inst, policy), t.APIKey)
}

func ensureAndDeliver(ctx context.Context, d Driver, t Target, req provider.EnsureRequest) error {
	if CapabilitiesFor(d, t).Hibernate != provider.HibernateStop {
		return d.Ensure(ctx, t, req)
	}
	td, ok := d.(TokenDeliverer)
	if !ok {
		return fmt.Errorf("sandbox driver %s hibernates by stopping but cannot deliver bootstrap tokens", t.Driver)
	}
	if err := d.Ensure(ctx, t, req); err != nil {
		return err
	}
	token := req.Env[TokenEnv]
	if token == "" {
		return nil
	}
	if err := td.DeliverToken(ctx, t, req.Instance, token); err != nil {
		return fmt.Errorf("deliver the bootstrap token to %s: %w", req.Instance.ID, err)
	}
	return nil
}

// dispatch 启动后台协程前的同步错误确定未发单，标记 ErrStopNotDispatched。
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
		return d.Delete(ctx, t, req)
	})
}

func (r *Router) Renew(ctx context.Context, inst provider.Instance) error {
	t, err := r.Lookup(ctx, inst.TenantID, inst.TargetID)
	if err != nil {
		return fmt.Errorf("load sandbox target %s: %w", inst.TargetID, err)
	}
	rn, ok := r.Drivers[t.Driver].(Renewer)
	if !ok {
		return nil
	}
	return RedactError(rn.Renew(ctx, t, inst), t.APIKey)
}

func (r *Router) SessionDrivers() []string {
	var out []string
	for name, d := range r.Drivers {
		if _, ok := d.(SessionLimiter); ok {
			out = append(out, name)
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
	sl, ok := r.Drivers[t.Driver].(SessionLimiter)
	if !ok {
		return time.Time{}, false, nil
	}
	return sl.SessionDeadline(ctx, t, inst)
}

func (r *Router) KeepsData(ctx context.Context, inst provider.Instance) bool {
	if inst.TargetID == "" {
		return false
	}
	t, err := r.Lookup(ctx, inst.TenantID, inst.TargetID)
	if err != nil {
		r.Logger.WarnContext(ctx, "load sandbox target", "target_id", inst.TargetID, "error", err)
		return false
	}
	k, ok := r.Drivers[t.Driver].(DataKeeper)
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
	ins, ok := r.Drivers[t.Driver].(StopStateInspector)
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
	ri, has := r.Drivers[t.Driver].(RunInspector)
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
	sf, ok := r.Drivers[t.Driver].(StopGenerationFencer)
	return ok && sf.StopGenerationFenced()
}

// 将错误/日志中的凭据替换为 [redacted]；短于 8 字符的值不替换，避免误伤普通文本。
func Redact(s string, secrets ...string) string {
	for _, sec := range secrets {
		if len(sec) >= 8 {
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

// 仅用于 errors.Is/As，直接输出原始 cause 可能泄露凭据。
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

// 须严格短于控制面默认 StopTimeout（3m），防迟到 /pause、/stop 或 /delete 跨过超时影响后续 Ensure/重建。
const (
	defaultStopDispatchTimeout   = 50 * time.Second
	defaultDeleteDispatchTimeout = 2 * time.Minute
)

// 后台执行驱动调用；secrets 与目标 API Key 均在记日志与回报前脱敏。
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
	d, ok := r.Drivers[t.Driver]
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
			r.Logger.WarnContext(cctx, "sandbox platform call failed", "action", action, "instance_id", inst.ID, "target_id", t.ID, "driver", t.Driver, "error", err)
		}
		rctx, rcancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer rcancel()
		if rerr := r.Report(rctx, attemptID, err); rerr != nil {
			r.Logger.WarnContext(rctx, "record sandbox result", "attempt_id", attemptID, "error", rerr)
		}
	}()
	return nil
}
