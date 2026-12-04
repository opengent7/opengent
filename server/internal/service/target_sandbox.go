package service

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

// SandboxDriver 是沙箱平台驱动在目标管理中需要的能力（M2 U5；M7-1）：驱动的默认能力，以及用目标的 Endpoint、选项与
// 平台账号的 API Key 校验连通性、授权与账号条件。只有通过 Provider 一致性测试的驱动才注册（需求文档 §8.8.3 第 8 点）。
// 驱动可以另外实现 sandbox.Limits（单实例资源上限）。
type SandboxDriver interface {
	Capabilities() provider.Capabilities
	Check(ctx context.Context, t sandbox.Target) provider.SandboxCheck
}

// SetSandboxDrivers 注册可用的沙箱平台驱动（应用组装时注入；键为驱动名）。
func (s *TargetService) SetSandboxDrivers(drivers map[string]SandboxDriver) {
	s.sandboxDrivers = drivers
}

// SandboxTargetView 是沙箱目标的配置摘要（不含 API Key，只有末 4 位）。SandboxURL 为空表示驱动的默认地址。
type SandboxTargetView struct {
	Driver                 string
	Hosting                string
	Endpoint               string
	Region                 string
	DataProcessor          string
	MaxConcurrency         int32
	KeyLast4               string
	SandboxURL             string
	EgressPolicy           string
	EgressMode             string
	PlatformEntry          string
	PlatformEntryMigration string
	RunningInstances       int64
	Check                  *provider.SandboxCheck
	// Templates 是目标上的模板构建记录（需要模板的驱动，M2 U7）。
	Templates []SandboxTemplateView
	// RelayAvailable 表示部署配置了公网中继地址，目标可以选择 platform_entry=relay（D-080）。
	RelayAvailable bool
	// InstancesOnOtherEntry 是仍使用另一个入口创建的沙箱的实例数（修改入口后，重建之前沿用原入口）。
	InstancesOnOtherEntry int64
	// PlatformEntryEditable / RelaySelectable 是当前调用者能否修改入口、能否选择中继（中继设置 platform_entry_chooser）。
	PlatformEntryEditable bool
	RelaySelectable       bool
	// Options 是按驱动校验的非机密选项（M7-1）。
	Options map[string]string
	// Capabilities 是目标的能力（sandbox.CapabilitiesFor；驱动未注册时为沙箱家族的默认能力）。
	Capabilities provider.Capabilities
	// Limits 是目标上单个实例的资源上限（驱动声明与最近一次校验读到的账号上限中较严者；0 为不限）。
	Limits provider.ResourceLimits
	// EgressModes 是驱动支持的出站方式（M7-6）；EgressPending 是原生出站策略未能下发的运行中实例数。
	EgressModes   []string
	EgressPending int64
	// Settings 是目标创建后可以修改的设置（D-083，已补齐默认值）。
	Settings domain.SandboxTargetSettings
	// DriverOffered 为 false 表示超级管理员已不再提供该驱动（第 119 / 126 项）：不能再用它新建目标，这个目标照常工作。
	DriverOffered bool
}

// SandboxDriverView 是可用的驱动、当前租户可用的托管方式，以及驱动的默认能力与声明的资源上限（接入向导据此标注）。
type SandboxDriverView struct {
	Driver       string
	Hosting      []string
	Capabilities provider.Capabilities
	Limits       provider.ResourceLimits
	EgressModes  []string
}

// unregisteredDriver 代替未注册驱动计算能力（例如驱动被下线后的旧目标）：只有沙箱家族的默认能力。
type unregisteredDriver struct{ sandbox.Driver }

// Capabilities 不声明驱动特有能力，由调用方补齐沙箱家族的默认能力。
func (unregisteredDriver) Capabilities() provider.Capabilities { return provider.Capabilities{} }

// sandboxDriverFor 返回目标驱动在 sandbox 包中的形态，用于计算能力与上限。
func (s *TargetService) sandboxDriverFor(driver string) sandbox.Driver {
	if d, ok := s.sandboxDrivers[driver].(sandbox.Driver); ok {
		return d
	}
	if d, ok := s.sandboxDrivers[driver]; ok {
		return capsOnly{d}
	}
	return unregisteredDriver{}
}

// capsOnly 让只实现 SandboxDriver 的驱动（测试替身）参与能力计算；资源上限按 sandbox.Limits 判断。
type capsOnly struct{ SandboxDriver }

// Ensure 拒绝实例操作，因为此包装仅供目标能力计算使用。
func (c capsOnly) Ensure(context.Context, sandbox.Target, provider.EnsureRequest) error {
	return errors.ErrUnsupported
}

// Stop 拒绝实例操作，因为此包装仅供目标能力计算使用。
func (c capsOnly) Stop(context.Context, sandbox.Target, provider.StopRequest) error {
	return errors.ErrUnsupported
}

// Delete 拒绝实例操作，因为此包装仅供目标能力计算使用。
func (c capsOnly) Delete(context.Context, sandbox.Target, provider.DeleteRequest) error {
	return errors.ErrUnsupported
}

// Limits 转发到被包装驱动的 sandbox.Limits（没有时不限）。
func (c capsOnly) Limits(t sandbox.Target) provider.ResourceLimits {
	if l, ok := c.SandboxDriver.(sandbox.Limits); ok {
		return l.Limits(t)
	}
	return provider.ResourceLimits{}
}

// SandboxCapabilities 返回沙箱目标的能力（sandbox.CapabilitiesFor；驱动未注册时为沙箱家族的默认能力）。q 在调用方的租户
// 作用域中；目标不是本租户的沙箱目标时 ok 为 false（资源池目标只有 Docker 与 K8s，也读不到）。供实例服务判断自定义镜像
// （M7-8）与实例响应的唤醒方式（sandbox.wake）。
func (s *TargetService) SandboxCapabilities(ctx context.Context, q *sqlc.Queries, tenantID, targetID string) (caps provider.Capabilities, ok bool, err error) {
	cfg, err := q.GetTargetSandboxConfig(ctx, sqlc.GetTargetSandboxConfigParams{TenantID: tenantID, TargetID: targetID})
	if errors.Is(err, pgx.ErrNoRows) {
		return provider.Capabilities{}, false, nil
	}
	if err != nil {
		return provider.Capabilities{}, false, err
	}
	return sandbox.CapabilitiesFor(s.sandboxDriverFor(cfg.Driver), sandboxConfigTarget(cfg, "")), true, nil
}

// SandboxWakeKind 返回沙箱目标已核实的唤醒方式（domain.WakeKind，6.13 W2）：驱动已注册时按目标能力计算；驱动未注册
// 或目标不是本租户的沙箱目标时返回空串（不能确认唤醒方式，唤醒耗时估计跳过）。
func (s *TargetService) SandboxWakeKind(ctx context.Context, q *sqlc.Queries, tenantID, targetID string) (string, error) {
	cfg, err := q.GetTargetSandboxConfig(ctx, sqlc.GetTargetSandboxConfigParams{TenantID: tenantID, TargetID: targetID})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if _, ok := s.sandboxDrivers[cfg.Driver]; !ok {
		return "", nil
	}
	return domain.WakeKind(sandbox.CapabilitiesFor(s.sandboxDriverFor(cfg.Driver), sandboxConfigTarget(cfg, ""))), nil
}

// sandboxConfigTarget 把目标配置转换为驱动使用的 sandbox.Target（apiKey 可为空：只计算能力与上限时不需要）。
func sandboxConfigTarget(cfg sqlc.TargetSandboxConfig, apiKey string) sandbox.Target {
	return sandbox.Target{
		ID: cfg.TargetID, TenantID: cfg.TenantID, Driver: cfg.Driver, Hosting: cfg.Hosting, Endpoint: cfg.Endpoint, APIKey: apiKey,
		Options: sandboxOptions(cfg.Options), SandboxURL: cfg.SandboxUrl, ClusterEgress: cfg.EgressPolicy == domain.SandboxEgressCluster,
		EgressMode: cfg.EgressMode, Settings: sandbox.SettingsFrom(domain.ParseSandboxTargetSettings(cfg.Settings)),
	}
}

// sandboxOptions 解码保存的选项（无法解码时视为没有选项：写入前已按驱动校验）。
func sandboxOptions(raw []byte) map[string]string {
	opts := map[string]string{}
	_ = json.Unmarshal(raw, &opts)
	return opts
}

// checkedLimits 返回最近一次校验从平台账号读到的资源上限（没有时为 nil）。
func checkedLimits(raw []byte) *provider.ResourceLimits {
	var c provider.SandboxCheck
	if json.Unmarshal(raw, &c) != nil {
		return nil
	}
	return c.Limits
}

// SandboxCredentialView 是沙箱平台凭据摘要。
type SandboxCredentialView struct {
	KeyLast4  string
	Check     provider.SandboxCheck
	UpdatedAt time.Time
}

func sandboxCredentialPurpose(tenantID, targetID string) string {
	return "target_sandbox_credential:" + tenantID + ":" + targetID
}

// ListSandboxDrivers 返回已注册且平台提供的驱动（超级管理员隐藏的驱动不列出，第 119 / 126 项）；套餐未开放 SaaS 时不列出
// saas 托管方式（租户管理员）。
func (s *TargetService) ListSandboxDrivers(ctx context.Context) ([]SandboxDriverView, error) {
	var out []SandboxDriverView
	err := s.manage(ctx, func(q *sqlc.Queries, sc tenantScope) error {
		saas, err := q.TenantAllowsSaaSSandbox(ctx, sc.tenantID)
		if err != nil {
			return err
		}
		offering, err := sandboxDriverSettings(ctx, q)
		if err != nil {
			return err
		}
		names := make([]string, 0, len(s.sandboxDrivers))
		for name := range s.sandboxDrivers {
			if offering.Offered(name) {
				names = append(names, name)
			}
		}
		sort.Strings(names)
		for _, name := range names {
			var hostings []string
			for _, h := range domain.SandboxHostings(name) {
				if h != domain.SandboxSaaS || saas {
					hostings = append(hostings, h)
				}
			}
			d, t := s.sandboxDriverFor(name), sandbox.Target{Driver: name}
			out = append(out, SandboxDriverView{
				Driver: name, Hosting: hostings, Capabilities: sandbox.CapabilitiesFor(d, t), Limits: sandbox.LimitsFor(d, t, nil),
				EgressModes: s.egressModes(name),
			})
		}
		return nil
	})
	return out, err
}

// createSandboxConfig 在创建目标的事务中保存沙箱配置：驱动必须已注册；SaaS 托管需要套餐开放（§8.8.4）。
func (s *TargetService) createSandboxConfig(ctx context.Context, q *sqlc.Queries, sc tenantScope, targetID string, in domain.SandboxTarget) error {
	if err := checkDriverOffered(ctx, q, in.Driver); err != nil {
		return err
	}
	if in.Hosting == domain.SandboxSaaS {
		allowed, err := q.TenantAllowsSaaSSandbox(ctx, sc.tenantID)
		if err != nil {
			return err
		}
		if !allowed {
			return errs.New(errs.CodeInvalidState, "the tenant's plan does not allow SaaS-hosted sandbox platforms").
				WithDetails(map[string]any{"reason": "saas_not_allowed"})
		}
	}
	if in.PlatformEntry == domain.PlatformEntryRelay && !s.install.RelayAvailable() {
		return errRelayNotConfigured()
	}
	if err := checkPlatformEntryChoice(ctx, q, sc.tenantID, "", in.PlatformEntry); err != nil {
		return err
	}
	opts := in.Options
	if opts == nil {
		opts = map[string]string{}
	}
	optsJSON, err := json.Marshal(opts)
	if err != nil {
		return err
	}
	_, err = q.InsertTargetSandboxConfig(ctx, sqlc.InsertTargetSandboxConfigParams{
		TargetID: targetID, TenantID: sc.tenantID, Driver: in.Driver, Hosting: in.Hosting, Endpoint: in.Endpoint,
		Region: in.Region, DataProcessor: in.DataProcessor, MaxConcurrency: in.MaxConcurrency, CreatedBy: text(sc.userID),
		SandboxUrl: in.SandboxURL, EgressPolicy: cmp.Or(in.EgressPolicy, domain.SandboxEgressSandbox),
		PlatformEntry: cmp.Or(in.PlatformEntry, domain.PlatformEntryDirect), Options: optsJSON,
	})
	if err != nil {
		return err
	}
	if in.PlatformEntryMigration != "" && in.PlatformEntryMigration != domain.PlatformEntryKeepUntilRebuild {
		_, err = q.SetTargetSandboxPlatformEntryMigration(ctx, sqlc.SetTargetSandboxPlatformEntryMigrationParams{
			TenantID: sc.tenantID, TargetID: targetID, PlatformEntryMigration: in.PlatformEntryMigration,
		})
		if err != nil {
			return err
		}
	}
	if !in.Settings.Empty() {
		// 新目标还没有凭据（healthy 为 false），只保存设置。
		body, err := json.Marshal(in.ResolvedSettings())
		if err != nil {
			return err
		}
		_, err = q.SetTargetSandboxSettings(ctx, sqlc.SetTargetSandboxSettingsParams{TenantID: sc.tenantID, TargetID: targetID, Settings: body})
		return err
	}
	return nil
}

// SetSessionRestartWindow 设置计划内重启的窗口（部署配置 sandbox.session_restart_window，M7-5）：e2b 目标的 session_cap
// 非 0 时必须长于它，否则实例每次运行一开始就进入重启窗口。未设置时只做 domain 的格式校验。
func (s *TargetService) SetSessionRestartWindow(d time.Duration) { s.sessionWindow = d }

// validateSandboxInput 校验沙箱目标配置并确认驱动可用。
func (s *TargetService) validateSandboxInput(in *domain.SandboxTarget) error {
	return s.validateSandboxConfig(in, true)
}

// validateSandboxConfig 校验沙箱目标配置；requireDriver 为 true 时要求驱动已在当前部署注册。
func (s *TargetService) validateSandboxConfig(in *domain.SandboxTarget, requireDriver bool) error {
	if in == nil {
		return invalidArgument("sandbox", errors.New("sandbox configuration is required for sandbox targets"))
	}
	if err := in.Validate(); err != nil {
		if errors.Is(err, domain.ErrInvalidSandboxOptions) {
			return invalidArgument("sandbox.options", err)
		}
		if errors.Is(err, domain.ErrInvalidPlatformEntryMigration) {
			return invalidArgument("sandbox.platform_entry_migration", err)
		}
		if errors.Is(err, domain.ErrInvalidSandboxSettings) {
			return invalidArgument("sandbox.settings", err)
		}
		if errors.Is(err, domain.ErrSandboxRegionTooLong) {
			return invalidArgument("sandbox.region", err)
		}
		if errors.Is(err, domain.ErrSandboxProcessorTooLong) {
			return invalidArgument("sandbox.data_processor", err)
		}
		if errors.Is(err, domain.ErrSandboxEndpointForbidden) {
			return invalidArgument("sandbox.endpoint", err)
		}
		if errors.Is(err, domain.ErrSandboxURLForbidden) {
			return invalidArgument("sandbox.sandbox_url", err)
		}
		return invalidArgument("sandbox", err)
	}
	if v := in.Options[domain.SandboxOptionSessionCap]; v != "" {
		if c, _ := domain.ParseSandboxSessionCap(v); c > 0 && c <= s.sessionWindow {
			return invalidArgument("sandbox.options", fmt.Errorf("%w: option %s must be 0 (no cap) or longer than the planned restart window %s",
				domain.ErrInvalidSandboxOptions, domain.SandboxOptionSessionCap, s.sessionWindow))
		}
	}
	if requireDriver {
		if _, ok := s.sandboxDrivers[in.Driver]; !ok {
			return invalidArgument("sandbox.driver", fmt.Errorf("driver %s is not available on this platform", in.Driver))
		}
	}
	return nil
}

// SandboxTargetUpdate 是沙箱目标配置的部分修改；nil 字段表示保持不变。
type SandboxTargetUpdate struct {
	Driver                    *string
	Hosting                   *string
	Endpoint                  *string
	SandboxURL                *string
	EgressPolicy              *string
	Region                    *string
	DataProcessor             *string
	MaxConcurrency            *int32
	AcknowledgeDataProcessing bool
	// Options 非 nil 时替换驱动选项（空 map 表示清空）；nil 表示保持不变（切换驱动时若省略则重置为空）。
	Options map[string]string
}

func addressingOptionsChanged(prev, next map[string]string) bool {
	for _, k := range []string{"team_id", "project_id", "region"} {
		if prev[k] != next[k] {
			return true
		}
	}
	return false
}

// updateSandboxConfig 在修改目标的事务中更新沙箱目标配置（租户管理员）。修改驱动、托管方式或寻址选项要求目标上没有未清除的
// 实例；修改连接相关字段且已保存 API Key 时用已保存的 Key 重新校验并更新目标健康状态。
func (s *TargetService) updateSandboxConfig(ctx context.Context, q *sqlc.Queries, sc tenantScope, t sqlc.ExecutionTarget,
	in SandboxTargetUpdate, changed map[string]any,
) (bool, error) {
	if t.Type != "sandbox" {
		return false, errs.New(errs.CodeInvalidArgument, "sandbox is only for sandbox platform targets").
			WithDetails(map[string]any{"field": "sandbox", "type": t.Type})
	}
	cfg, err := q.GetTargetSandboxConfigForUpdate(ctx, sqlc.GetTargetSandboxConfigForUpdateParams{TenantID: t.TenantID, TargetID: t.ID})
	if err != nil {
		return false, err
	}

	nextDriver := cfg.Driver
	if in.Driver != nil {
		nextDriver = *in.Driver
	}
	driverChanged := nextDriver != cfg.Driver
	if driverChanged {
		if err := checkDriverOffered(ctx, q, nextDriver); err != nil {
			return false, err
		}
	}

	nextHosting := cfg.Hosting
	if in.Hosting != nil {
		nextHosting = *in.Hosting
	}
	hostingChanged := nextHosting != cfg.Hosting

	nextEndpoint := cfg.Endpoint
	if in.Endpoint != nil {
		nextEndpoint = strings.TrimSpace(*in.Endpoint)
	}

	nextSandboxURL := cfg.SandboxUrl
	if in.SandboxURL != nil {
		nextSandboxURL = strings.TrimSpace(*in.SandboxURL)
	} else if driverChanged && nextDriver != domain.SandboxDriverE2B {
		nextSandboxURL = ""
	}

	nextEgressPolicy := cfg.EgressPolicy
	if in.EgressPolicy != nil {
		nextEgressPolicy = *in.EgressPolicy
	} else if driverChanged && nextDriver != domain.SandboxDriverOpenSandbox {
		nextEgressPolicy = domain.SandboxEgressSandbox
	}

	nextRegion := cfg.Region
	if in.Region != nil {
		nextRegion = strings.TrimSpace(*in.Region)
	} else if hostingChanged && nextHosting == domain.SandboxSelfHosted {
		nextRegion = ""
	}

	nextDataProcessor := cfg.DataProcessor
	if in.DataProcessor != nil {
		nextDataProcessor = strings.TrimSpace(*in.DataProcessor)
	} else if hostingChanged && nextHosting == domain.SandboxSelfHosted {
		nextDataProcessor = ""
	}

	nextMaxConcurrency := cfg.MaxConcurrency
	if in.MaxConcurrency != nil {
		nextMaxConcurrency = *in.MaxConcurrency
	}

	prevOpts := sandboxOptions(cfg.Options)
	nextOpts := prevOpts
	if in.Options != nil {
		nextOpts = in.Options
	} else if driverChanged {
		nextOpts = map[string]string{}
	}

	acknowledged := cfg.Hosting == domain.SandboxSaaS || in.AcknowledgeDataProcessing
	if nextHosting == domain.SandboxSaaS && cfg.Hosting != domain.SandboxSaaS {
		allowed, err := q.TenantAllowsSaaSSandbox(ctx, sc.tenantID)
		if err != nil {
			return false, err
		}
		if !allowed {
			return false, errs.New(errs.CodeInvalidState, "the tenant's plan does not allow SaaS-hosted sandbox platforms").
				WithDetails(map[string]any{"reason": "saas_not_allowed"})
		}
	}

	if driverChanged || hostingChanged || addressingOptionsChanged(prevOpts, nextOpts) {
		n, err := q.CountTargetLiveInstances(ctx, sqlc.CountTargetLiveInstancesParams{TenantID: t.TenantID, TargetID: text(t.ID)})
		if err != nil {
			return false, err
		}
		if n > 0 {
			return false, errs.New(errs.CodeInvalidState, "cannot change sandbox driver, hosting, or addressing options while the target still has instances").
				WithDetails(map[string]any{"reason": "target_has_instances", "instances": n})
		}
	}

	candidate := domain.SandboxTarget{
		Driver:                 nextDriver,
		Hosting:                nextHosting,
		Endpoint:               nextEndpoint,
		Region:                 nextRegion,
		DataProcessor:          nextDataProcessor,
		MaxConcurrency:         nextMaxConcurrency,
		Acknowledged:           acknowledged,
		SandboxURL:             nextSandboxURL,
		EgressPolicy:           nextEgressPolicy,
		PlatformEntry:          cfg.PlatformEntry,
		PlatformEntryMigration: cfg.PlatformEntryMigration,
		Options:                nextOpts,
	}
	if err := s.validateSandboxConfig(&candidate, driverChanged); err != nil {
		return false, err
	}

	nextSettingsBytes := cfg.Settings
	if driverChanged && cfg.Driver == domain.SandboxDriverVercel && nextDriver != domain.SandboxDriverVercel {
		st := domain.ParseSandboxTargetSettings(cfg.Settings)
		st.SnapshotRetention = 0
		st.SnapshotExpirationDays = 0
		st.ResourceShape = ""
		nextSettingsBytes, err = json.Marshal(st)
		if err != nil {
			return false, err
		}
	}
	nextEgressMode := cfg.EgressMode
	if driverChanged && !slices.Contains(s.egressModes(nextDriver), nextEgressMode) {
		nextEgressMode = domain.SandboxEgressModeTunnel
	}

	optsJSON, err := json.Marshal(nextOpts)
	if err != nil {
		return false, err
	}
	updated, err := q.UpdateTargetSandboxConfig(ctx, sqlc.UpdateTargetSandboxConfigParams{
		TenantID: t.TenantID, TargetID: t.ID, Driver: nextDriver, Hosting: nextHosting, Endpoint: nextEndpoint,
		SandboxUrl: nextSandboxURL, EgressPolicy: nextEgressPolicy, Region: nextRegion, DataProcessor: nextDataProcessor,
		MaxConcurrency: nextMaxConcurrency, Options: optsJSON, Settings: nextSettingsBytes, EgressMode: nextEgressMode,
	})
	if err != nil {
		return false, err
	}

	if driverChanged || nextEndpoint != cfg.Endpoint {
		if err := q.DeleteTargetSandboxTemplates(ctx, sqlc.DeleteTargetSandboxTemplatesParams{TenantID: t.TenantID, TargetID: t.ID}); err != nil {
			return false, err
		}
	}

	sbAudit := map[string]any{}
	if driverChanged {
		sbAudit["driver"], sbAudit["previous_driver"] = nextDriver, cfg.Driver
	}
	if hostingChanged {
		sbAudit["hosting"], sbAudit["previous_hosting"] = nextHosting, cfg.Hosting
	}
	if nextEndpoint != cfg.Endpoint {
		sbAudit["endpoint"], sbAudit["previous_endpoint"] = nextEndpoint, cfg.Endpoint
	}
	if nextSandboxURL != cfg.SandboxUrl {
		sbAudit["sandbox_url"], sbAudit["previous_sandbox_url"] = nextSandboxURL, cfg.SandboxUrl
	}
	if nextEgressPolicy != cfg.EgressPolicy {
		sbAudit["egress_policy"] = nextEgressPolicy
	}
	if nextRegion != cfg.Region {
		sbAudit["region"] = nextRegion
	}
	if nextDataProcessor != cfg.DataProcessor {
		sbAudit["data_processor"] = nextDataProcessor
	}
	if nextMaxConcurrency != cfg.MaxConcurrency {
		sbAudit["max_concurrency"] = nextMaxConcurrency
	}
	if !maps.Equal(prevOpts, nextOpts) {
		sbAudit["options"] = nextOpts
	}

	prepareTemplate := false
	connChanged := driverChanged || hostingChanged || nextEndpoint != cfg.Endpoint || nextSandboxURL != cfg.SandboxUrl || !maps.Equal(prevOpts, nextOpts)
	if connChanged && updated.KeyLast4 != "" && updated.CredentialEnc != nil && s.box != nil && s.box.Configured() {
		key, err := s.box.Open(updated.CredentialEnc, sandboxCredentialPurpose(sc.tenantID, t.ID))
		if err != nil {
			return false, fmt.Errorf("decrypt sandbox credential of %s: %w", t.ID, err)
		}
		raw := s.checkSandbox(ctx, updated, string(key))
		res := s.effectiveCheck(updated, raw)
		check, _ := json.Marshal(raw)
		if _, err := q.SetTargetSandboxCheck(ctx, sqlc.SetTargetSandboxCheckParams{
			TenantID: sc.tenantID, TargetID: t.ID, CheckResult: check, CheckedAt: ts(res.CheckedAt), Healthy: res.OK(),
		}); err != nil {
			return false, err
		}
		sbAudit["check_ok"] = res.OK()
		prepareTemplate = res.OK()
	}

	if len(sbAudit) > 0 {
		changed["sandbox"] = sbAudit
	}
	return prepareTemplate, nil
}

// fillSandbox 为沙箱目标加载配置、并发占用与状态（没有节点，按凭据健康判断）。
func (s *TargetService) fillSandbox(ctx context.Context, q *sqlc.Queries, v *TargetView) error {
	cfg, err := q.GetTargetSandboxConfig(ctx, sqlc.GetTargetSandboxConfigParams{TenantID: v.row.TenantID, TargetID: v.ID})
	if errors.Is(err, pgx.ErrNoRows) {
		v.Status = domain.TargetNotReady
		return nil
	}
	if err != nil {
		return err
	}
	running, err := q.CountTargetInstances(ctx, sqlc.CountTargetInstancesParams{TenantID: v.row.TenantID, TargetID: text(v.ID), States: domain.RunningStates()})
	if err != nil {
		return err
	}
	templates, err := q.ListSandboxTemplates(ctx, sqlc.ListSandboxTemplatesParams{TenantID: v.row.TenantID, TargetID: v.ID})
	if err != nil {
		return err
	}
	other, err := q.CountTargetInstancesOnOtherEntry(ctx, sqlc.CountTargetInstancesOnOtherEntryParams{
		TenantID: v.row.TenantID, TargetID: text(v.ID), PlatformEntry: cfg.PlatformEntry,
	})
	if err != nil {
		return err
	}
	pending, err := q.CountTargetPlatformEgressPending(ctx, sqlc.CountTargetPlatformEgressPendingParams{TenantID: v.row.TenantID, TargetID: v.ID})
	if err != nil {
		return err
	}
	editable, selectable, err := s.entryChoices(ctx, q, v.row.TenantID)
	if err != nil {
		return err
	}
	offering, err := sandboxDriverSettings(ctx, q)
	if err != nil {
		return err
	}
	d, st := s.sandboxDriverFor(cfg.Driver), sandboxConfigTarget(cfg, "")
	sv := &SandboxTargetView{
		PlatformEntryEditable: editable, RelaySelectable: selectable,
		Driver: cfg.Driver, Hosting: cfg.Hosting, Endpoint: cfg.Endpoint, Region: cfg.Region, DataProcessor: cfg.DataProcessor,
		MaxConcurrency: cfg.MaxConcurrency, KeyLast4: cfg.KeyLast4, SandboxURL: cfg.SandboxUrl, EgressPolicy: cfg.EgressPolicy,
		EgressMode: cfg.EgressMode, PlatformEntry: cfg.PlatformEntry, PlatformEntryMigration: cfg.PlatformEntryMigration,
		RunningInstances: running, Templates: newSandboxTemplateViews(templates), RelayAvailable: s.install.RelayAvailable(),
		InstancesOnOtherEntry: other, Options: st.Options, Capabilities: sandbox.CapabilitiesFor(d, st),
		Limits: sandbox.LimitsFor(d, st, checkedLimits(cfg.CheckResult)), EgressModes: s.egressModes(cfg.Driver), EgressPending: pending,
		Settings: domain.ParseSandboxTargetSettings(cfg.Settings), DriverOffered: offering.Offered(cfg.Driver),
	}
	if cfg.CheckedAt.Valid {
		var c provider.SandboxCheck
		if json.Unmarshal(cfg.CheckResult, &c) == nil {
			c = s.effectiveCheck(cfg, displayedCheck(c, cfg.PlatformEntry))
			sv.Check = &c
		}
	}
	v.Sandbox = sv
	v.Status = domain.SandboxTargetStatus(cfg.KeyLast4 != "", cfg.Healthy)
	return nil
}

// sandboxTarget 读取沙箱目标的配置（目标不存在为 404，不是沙箱目标为 INVALID_STATE）。
func sandboxTarget(ctx context.Context, q *sqlc.Queries, tenantID, targetID string, lock bool) (sqlc.TargetSandboxConfig, error) {
	t, err := q.GetTarget(ctx, sqlc.GetTargetParams{TenantID: tenantID, ID: targetID})
	if errors.Is(err, pgx.ErrNoRows) {
		return sqlc.TargetSandboxConfig{}, errs.NotFound("target")
	}
	if err != nil {
		return sqlc.TargetSandboxConfig{}, err
	}
	if t.Type != "sandbox" {
		return sqlc.TargetSandboxConfig{}, errs.New(errs.CodeInvalidState, "the target is not a sandbox platform").WithDetails(map[string]any{"type": t.Type})
	}
	get := q.GetTargetSandboxConfig
	if lock {
		get = func(ctx context.Context, arg sqlc.GetTargetSandboxConfigParams) (sqlc.TargetSandboxConfig, error) {
			return q.GetTargetSandboxConfigForUpdate(ctx, sqlc.GetTargetSandboxConfigForUpdateParams(arg))
		}
	}
	return get(ctx, sqlc.GetTargetSandboxConfigParams{TenantID: tenantID, TargetID: targetID})
}

func (s *TargetService) checkSandbox(ctx context.Context, cfg sqlc.TargetSandboxConfig, apiKey string) provider.SandboxCheck {
	d, ok := s.sandboxDrivers[cfg.Driver]
	if !ok {
		return provider.SandboxCheck{Error: "driver " + cfg.Driver + " is not available on this platform", CheckedAt: s.clock.Now()}
	}
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	res := d.Check(cctx, sandboxConfigTarget(cfg, apiKey))
	res.CheckedAt = s.clock.Now()
	// 驱动报告的提示（例如 Daytona 读不到组织的网络分级）在前，入口提示在后。
	res.Warnings = append(res.Warnings, s.entryWarnings(ctx, cfg)...)
	return res
}

// SetSandboxCredential 保存（或更换）沙箱平台的 API Key 并立即校验（租户管理员）。首次保存时校验未通过也保存；
// 更换健康的 Key 时新 Key 必须通过校验（与 K8s 凭据的在线轮换一致）。
func (s *TargetService) SetSandboxCredential(ctx context.Context, targetID, apiKey string) (*SandboxCredentialView, error) {
	if s.box == nil || !s.box.Configured() {
		return nil, errs.New(errs.CodeUnavailable, "secret storage is not configured")
	}
	if apiKey == "" || len(apiKey) > 4096 {
		return nil, invalidArgument("api_key", errors.New("api_key is required"))
	}
	var out *SandboxCredentialView
	err := s.manage(ctx, func(q *sqlc.Queries, sc tenantScope) error {
		cfg, err := sandboxTarget(ctx, q, sc.tenantID, targetID, true)
		if err != nil {
			return err
		}
		raw := s.checkSandbox(ctx, cfg, apiKey)
		res := s.effectiveCheck(cfg, raw)
		if cfg.Healthy && !res.OK() {
			return errs.New(errs.CodeInvalidArgument, "the new API key failed the check; the current key is kept").
				WithDetails(map[string]any{"field": "api_key", "check": res})
		}
		enc, err := s.box.Seal([]byte(apiKey), sandboxCredentialPurpose(sc.tenantID, targetID))
		if err != nil {
			return err
		}
		// 保存驱动的原始结果（严格账号校验在读取时按当前设置判断，设置可以随时改回），healthy 按当前设置。
		check, _ := json.Marshal(raw)
		row, err := q.SetTargetSandboxCredential(ctx, sqlc.SetTargetSandboxCredentialParams{
			TenantID: sc.tenantID, TargetID: targetID, CredentialEnc: enc, KeyLast4: last4(apiKey), CheckResult: check,
			CheckedAt: ts(res.CheckedAt), Healthy: res.OK(),
		})
		if err != nil {
			return err
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: "setTargetSandboxCredential", ResourceType: "target", ResourceID: targetID,
			Params: map[string]any{"driver": cfg.Driver, "check_ok": res.OK()},
		}); err != nil {
			return err
		}
		out = &SandboxCredentialView{KeyLast4: row.KeyLast4, Check: res, UpdatedAt: row.UpdatedAt.Time}
		return nil
	})
	if err == nil && out.Check.OK() {
		s.prepareSandboxTemplate(ctx, targetID)
	}
	return out, err
}

// GetSandboxCredential 返回凭据摘要（租户管理员）。
func (s *TargetService) GetSandboxCredential(ctx context.Context, targetID string) (*SandboxCredentialView, error) {
	var out *SandboxCredentialView
	err := s.manage(ctx, func(q *sqlc.Queries, sc tenantScope) error {
		cfg, err := sandboxTarget(ctx, q, sc.tenantID, targetID, false)
		if err != nil {
			return err
		}
		if cfg.KeyLast4 == "" {
			return errs.NotFound("sandbox credential")
		}
		var c provider.SandboxCheck
		_ = json.Unmarshal(cfg.CheckResult, &c)
		out = &SandboxCredentialView{KeyLast4: cfg.KeyLast4, Check: s.effectiveCheck(cfg, displayedCheck(c, cfg.PlatformEntry)), UpdatedAt: cfg.UpdatedAt.Time}
		return nil
	})
	return out, err
}

// VerifySandboxCredential 用已保存的 API Key 重新校验（租户管理员）。
func (s *TargetService) VerifySandboxCredential(ctx context.Context, targetID string) (*SandboxCredentialView, error) {
	var out *SandboxCredentialView
	err := s.manage(ctx, func(q *sqlc.Queries, sc tenantScope) error {
		cfg, err := sandboxTarget(ctx, q, sc.tenantID, targetID, false)
		if err != nil {
			return err
		}
		if cfg.KeyLast4 == "" || cfg.CredentialEnc == nil {
			return errs.NotFound("sandbox credential")
		}
		key, err := s.box.Open(cfg.CredentialEnc, sandboxCredentialPurpose(sc.tenantID, targetID))
		if err != nil {
			return fmt.Errorf("decrypt sandbox credential of %s: %w", targetID, err)
		}
		raw := s.checkSandbox(ctx, cfg, string(key))
		res := s.effectiveCheck(cfg, raw)
		check, _ := json.Marshal(raw)
		row, err := q.SetTargetSandboxCheck(ctx, sqlc.SetTargetSandboxCheckParams{
			TenantID: sc.tenantID, TargetID: targetID, CheckResult: check, CheckedAt: ts(res.CheckedAt), Healthy: res.OK(),
		})
		if err != nil {
			return err
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: "verifyTargetSandboxCredential", ResourceType: "target", ResourceID: targetID, Params: map[string]any{"check_ok": res.OK()},
		}); err != nil {
			return err
		}
		out = &SandboxCredentialView{KeyLast4: row.KeyLast4, Check: res, UpdatedAt: row.UpdatedAt.Time}
		return nil
	})
	if err == nil && out.Check.OK() {
		s.prepareSandboxTemplate(ctx, targetID)
	}
	return out, err
}

// sandboxPrepareTimeout 是预先构建模板的上限（首次拉取 Runtime 镜像并转换为模板较慢）。
const sandboxPrepareTimeout = 30 * time.Minute

// prepareSandboxTemplate 在凭据校验通过后，后台为默认 Runtime 版本 × 租户默认规格构建模板（需要模板的驱动，M2 U7；
// 计划第六节第 8 项）。已就绪时驱动直接返回；失败只记录，实例首次启动时会再次构建。
func (s *TargetService) prepareSandboxTemplate(ctx context.Context, targetID string) {
	sc, ok := tenant.FromContext(ctx)
	if !ok {
		return
	}
	tenantID := sc.TenantID
	go func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sandboxPrepareTimeout)
		defer cancel()
		if err := s.PrepareSandboxTemplate(ctx, tenantID, targetID); err != nil {
			s.log().WarnContext(ctx, "prepare sandbox template", "tenant_id", tenantID, "target_id", targetID, "error", err)
		}
	}()
}

// PrepareSandboxTemplate 为默认 Runtime 版本 × 租户默认规格构建模板（驱动不需要模板时什么也不做）。同步执行。
func (s *TargetService) PrepareSandboxTemplate(ctx context.Context, tenantID, targetID string) error {
	t, err := s.SandboxTarget(ctx, tenantID, targetID)
	if err != nil {
		return err
	}
	p, ok := s.sandboxDrivers[t.Driver].(sandbox.TemplatePreparer)
	if !ok {
		return nil
	}
	var image string
	var res provider.Resources
	err = s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		rv, err := q.GetDefaultRuntimeVersion(ctx)
		if err != nil {
			return fmt.Errorf("default runtime version: %w", err)
		}
		if err := seedInstanceClasses(ctx, q, tenantID); err != nil {
			return err
		}
		cls, err := q.GetDefaultInstanceClass(ctx, tenantID)
		if err != nil {
			return fmt.Errorf("default instance class: %w", err)
		}
		image, res = rv.ImageRef, provider.Resources{CPUMillis: cls.CpuMillis, MemoryBytes: cls.MemoryBytes, DiskBytes: cls.DiskBytes}
		return nil
	})
	if err != nil {
		return err
	}
	return p.Prepare(ctx, t, image, res)
}

// RecordSandboxTemplate 实现 sandbox.TemplateRecorder：保存模板的构建状态（平台组件调用）。
func (s *TargetService) RecordSandboxTemplate(ctx context.Context, t sandbox.Target, tpl sandbox.Template) error {
	return s.store.WithScope(ctx, store.Scope{TenantID: t.TenantID}, func(q *sqlc.Queries) error {
		return q.UpsertSandboxTemplate(ctx, sqlc.UpsertSandboxTemplateParams{
			TargetID: t.ID, TenantID: t.TenantID, Name: tpl.Name, Image: tpl.Image, CpuCount: int32(min(tpl.CPUCount, 1<<20)), //nolint:gosec // 已截断
			MemoryMb: int32(min(tpl.MemoryMB, 1<<30)), Status: tpl.Status, Error: truncate(tpl.Error, 2000), //nolint:gosec // 已截断
		})
	})
}

func (s *TargetService) log() *slog.Logger {
	if s.logger != nil {
		return s.logger
	}
	return slog.Default()
}

func last4(s string) string {
	r := []rune(s)
	return string(r[max(0, len(r)-4):])
}

// SandboxTarget 读取沙箱目标的连接配置与解密后的 API Key（平台组件调用：API 型 Provider 每次调用平台前读取，不缓存 Key）。
func (s *TargetService) SandboxTarget(ctx context.Context, tenantID, targetID string) (sandbox.Target, error) {
	var cfg sqlc.TargetSandboxConfig
	err := s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		var err error
		cfg, err = q.GetTargetSandboxConfig(ctx, sqlc.GetTargetSandboxConfigParams{TenantID: tenantID, TargetID: targetID})
		return err
	})
	if err != nil {
		return sandbox.Target{}, err
	}
	if cfg.CredentialEnc == nil || s.box == nil {
		return sandbox.Target{}, errors.New("the sandbox target has no API key")
	}
	key, err := s.box.Open(cfg.CredentialEnc, sandboxCredentialPurpose(tenantID, targetID))
	if err != nil {
		return sandbox.Target{}, fmt.Errorf("decrypt sandbox credential of %s: %w", targetID, err)
	}
	return sandboxConfigTarget(cfg, string(key)), nil
}

// sandboxTemplateCleanupRetry 是删除沙箱平台上的模板失败（或模板仍被使用）后再次尝试的间隔。
const sandboxTemplateCleanupRetry = 24 * time.Hour

// sandboxTemplateCleanupBatch 是一次清理处理的模板数上限。
const sandboxTemplateCleanupBatch = 50

// SweepSandboxTemplates 删除自定义镜像的构建被回收（pruned）后仍留在沙箱目标上的模板 / snapshot / 镜像副本（M7-8，
// plan-custom-images 5.3"E2B 模板随构建回收删除"），由构建产物回收任务在每次回收后调用。驱动实现 sandbox.TemplateRemover
// 时经平台删除，成功后删除记录并写审计；驱动没有该能力、目标已没有凭据时只删除记录（平台上的副本由租户自行清理）。删除失败
// 或模板仍被沙箱使用时记录原因（机器详情显示），24 小时后重试。
func (s *TargetService) SweepSandboxTemplates(ctx context.Context, now time.Time) error {
	var rows []sqlc.ListPrunedSandboxTemplatesRow
	if err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		var err error
		rows, err = q.ListPrunedSandboxTemplates(ctx, sqlc.ListPrunedSandboxTemplatesParams{
			RetryBefore: pgtype.Timestamptz{Time: now.Add(-sandboxTemplateCleanupRetry), Valid: true}, MaxRows: sandboxTemplateCleanupBatch,
		})
		return err
	}); err != nil {
		return fmt.Errorf("list sandbox templates of pruned builds: %w", err)
	}
	for _, row := range rows {
		if err := s.removeSandboxTemplate(ctx, row); err != nil {
			s.log().WarnContext(ctx, "remove sandbox template", "tenant_id", row.TenantID, "target_id", row.TargetID, "template", row.Name, "error", err)
		}
	}
	return nil
}

func (s *TargetService) removeSandboxTemplate(ctx context.Context, row sqlc.ListPrunedSandboxTemplatesRow) error {
	tpl := sandbox.Template{Name: row.Name, Image: row.Image, CPUCount: int64(row.CpuCount), MemoryMB: int64(row.MemoryMb)}
	removed := false
	var cause error
	t, err := s.SandboxTarget(ctx, row.TenantID, row.TargetID)
	if err == nil {
		if rm, ok := s.sandboxDrivers[t.Driver].(sandbox.TemplateRemover); ok {
			cctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
			cause = rm.RemoveTemplate(cctx, t, tpl)
			cancel()
			removed = cause == nil
		}
	}
	if cause != nil {
		msg := "cleanup: " + cause.Error()
		if errors.Is(cause, sandbox.ErrTemplateInUse) {
			msg = "cleanup: still used by sandboxes on the platform; retrying later"
		}
		if err := s.store.WithScope(ctx, store.Scope{TenantID: row.TenantID}, func(q *sqlc.Queries) error {
			return q.MarkSandboxTemplateCleanupFailed(ctx, sqlc.MarkSandboxTemplateCleanupFailedParams{
				TenantID: row.TenantID, TargetID: row.TargetID, Name: row.Name, Error: truncate(msg, 2000),
			})
		}); err != nil {
			return errors.Join(cause, err)
		}
		return cause
	}
	return s.store.WithScope(ctx, store.Scope{TenantID: row.TenantID}, func(q *sqlc.Queries) error {
		n, err := q.DeleteSandboxTemplate(ctx, sqlc.DeleteSandboxTemplateParams{TenantID: row.TenantID, TargetID: row.TargetID, Name: row.Name})
		if err != nil || n == 0 {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			TenantID: row.TenantID, Action: "removeSandboxTemplate", ResourceType: "target", ResourceID: row.TargetID,
			Params: map[string]any{"template": row.Name, "image": row.Image, "removed_on_platform": removed},
		})
	})
}
