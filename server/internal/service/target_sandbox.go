package service

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math/rand/v2"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/computesdk"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

type SandboxDriver interface {
	Capabilities() provider.Capabilities
	Check(ctx context.Context, t sandbox.Target) provider.SandboxCheck
}

func (s *TargetService) SetSandboxDrivers(drivers map[string]SandboxDriver) {
	s.sandboxRegistry = nil
	s.sandboxDrivers = drivers
}

func (s *TargetService) SetSandboxRegistry(registry *sandbox.Registry) error {
	if err := registry.Validate(); err != nil {
		return err
	}
	drivers := make(map[string]SandboxDriver, len(registry.Keys()))
	for _, key := range registry.Keys() {
		registration, _ := registry.Lookup(key)
		drivers[key] = registration.Driver
	}
	s.sandboxRegistry = registry
	s.sandboxDrivers = drivers
	return nil
}

func (s *TargetService) sandboxDriver(driver string) (SandboxDriver, bool) {
	if s.sandboxRegistry != nil {
		registration, ok := s.sandboxRegistry.Lookup(driver)
		return registration.Driver, ok
	}
	d, ok := s.sandboxDrivers[driver]
	return d, ok
}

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
	Templates              []SandboxTemplateView
	RelayAvailable         bool
	InstancesOnOtherEntry  int64
	PlatformEntryEditable  bool
	RelaySelectable        bool
	Options                map[string]string
	ExtraOptions           map[string]string
	ConfigurationRevision  int64
	ConfigurationSchema    *domain.SandboxConfigurationSchema
	Capabilities           provider.Capabilities
	Limits                 provider.ResourceLimits
	EgressModes            []string
	EgressPending          int64
	Settings               domain.SandboxTargetSettings
	DriverOffered          bool
}

type SandboxDriverView struct {
	Driver              string
	DisplayName         string
	Hosting             []string
	Capabilities        provider.Capabilities
	Limits              provider.ResourceLimits
	EgressModes         []string
	ConfigurationSchema *domain.SandboxConfigurationSchema
}

func (s *TargetService) driverDescriptor(driver string) (domain.SandboxDriverDescriptor, bool) {
	if s.sandboxRegistry != nil {
		if registration, ok := s.sandboxRegistry.Lookup(driver); ok {
			return registration.Descriptor, true
		}
		return domain.SandboxDriverDescriptor{}, false
	}
	if dp, ok := s.sandboxDrivers[driver].(sandbox.DescriptorProvider); ok {
		return dp.Descriptor(), true
	}
	return domain.LookupSandboxDriverDescriptor(driver)
}

func (s *TargetService) driverCapabilities(driver string, t sandbox.Target) provider.Capabilities {
	registration, ok := s.sandboxRegistry.Lookup(driver)
	if !ok {
		registration.Driver = s.sandboxDriverFor(driver)
		registration.Descriptor, _ = s.driverDescriptor(driver)
	}
	caps := registration.CapabilitiesFor(t)
	if caps.Access == "" {
		return provider.Capabilities{
			Persistence: registration.Descriptor.Persistence,
			Hibernate:   registration.Descriptor.Hibernate,
			Egress:      provider.EgressNone,
		}
	}
	if len(caps.EgressProfiles) == 0 {
		modes := s.egressModes(driver)
		if slices.Contains(modes, provider.EgressPlatform) {
			caps.EgressProfiles = modes
		}
	}
	return caps
}

type unregisteredDriver struct{ sandbox.Driver }

func (unregisteredDriver) Capabilities() provider.Capabilities { return provider.Capabilities{} }

func (s *TargetService) sandboxDriverFor(driver string) sandbox.Driver {
	registered, exists := s.sandboxDriver(driver)
	if d, ok := registered.(sandbox.Driver); ok && exists {
		return d
	}
	if exists {
		return capsOnly{registered}
	}
	return unregisteredDriver{}
}

type capsOnly struct{ SandboxDriver }

func (c capsOnly) Ensure(context.Context, sandbox.Target, provider.EnsureRequest) error {
	return errors.ErrUnsupported
}

func (c capsOnly) Stop(context.Context, sandbox.Target, provider.StopRequest) error {
	return errors.ErrUnsupported
}

func (c capsOnly) Delete(context.Context, sandbox.Target, provider.DeleteRequest) error {
	return errors.ErrUnsupported
}

func (c capsOnly) Limits(t sandbox.Target) provider.ResourceLimits {
	if l, ok := c.SandboxDriver.(sandbox.Limits); ok {
		return l.Limits(t)
	}
	return provider.ResourceLimits{}
}

func (s *TargetService) SandboxCapabilities(ctx context.Context, q *sqlc.Queries, tenantID, targetID string) (caps provider.Capabilities, ok bool, err error) {
	cfg, err := q.GetTargetSandboxConfig(ctx, sqlc.GetTargetSandboxConfigParams{TenantID: tenantID, TargetID: targetID})
	if errors.Is(err, pgx.ErrNoRows) {
		return provider.Capabilities{}, false, nil
	}
	if err != nil {
		return provider.Capabilities{}, false, err
	}
	if _, registered := s.sandboxDriver(cfg.Driver); !registered {
		return provider.Capabilities{}, true, nil
	}
	return s.driverCapabilities(cfg.Driver, sandboxConfigTarget(cfg, "")), true, nil
}

func (s *TargetService) SandboxCapabilitiesByTargets(ctx context.Context, q *sqlc.Queries, tenantID string, targetIDs []string) (map[string]provider.Capabilities, error) {
	if len(targetIDs) == 0 {
		return nil, nil
	}
	rows, err := q.ListTargetSandboxConfigsByTargets(ctx, sqlc.ListTargetSandboxConfigsByTargetsParams{
		TenantID: tenantID, TargetIds: targetIDs,
	})
	if err != nil {
		return nil, err
	}
	out := make(map[string]provider.Capabilities, len(rows))
	for _, cfg := range rows {
		if _, registered := s.sandboxDriver(cfg.Driver); !registered {
			out[cfg.TargetID] = provider.Capabilities{}
			continue
		}
		out[cfg.TargetID] = s.driverCapabilities(cfg.Driver, sandboxConfigListTarget(cfg))
	}
	return out, nil
}

func (s *TargetService) SandboxWakeKind(ctx context.Context, q *sqlc.Queries, tenantID, targetID string) (string, error) {
	cfg, err := q.GetTargetSandboxConfig(ctx, sqlc.GetTargetSandboxConfigParams{TenantID: tenantID, TargetID: targetID})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if _, ok := s.sandboxDriver(cfg.Driver); !ok {
		return "", nil
	}
	return domain.WakeKind(s.driverCapabilities(cfg.Driver, sandboxConfigTarget(cfg, ""))), nil
}

func (s *TargetService) SandboxWakeKindsByTargets(ctx context.Context, q *sqlc.Queries, tenantID string, targetIDs []string) (map[string]string, error) {
	if len(targetIDs) == 0 {
		return nil, nil
	}
	rows, err := q.ListTargetSandboxConfigsByTargets(ctx, sqlc.ListTargetSandboxConfigsByTargetsParams{
		TenantID: tenantID, TargetIds: targetIDs,
	})
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(rows))
	for _, cfg := range rows {
		if _, ok := s.sandboxDriver(cfg.Driver); !ok {
			continue
		}
		if k := domain.WakeKind(s.driverCapabilities(cfg.Driver, sandboxConfigListTarget(cfg))); k != "" {
			out[cfg.TargetID] = k
		}
	}
	return out, nil
}

func sandboxConfigListRow(cfg sqlc.TargetSandboxConfig) sqlc.ListTargetSandboxConfigsByTargetsRow {
	return sqlc.ListTargetSandboxConfigsByTargetsRow{
		TargetID:                   cfg.TargetID,
		TenantID:                   cfg.TenantID,
		Driver:                     cfg.Driver,
		Hosting:                    cfg.Hosting,
		Endpoint:                   cfg.Endpoint,
		Region:                     cfg.Region,
		DataProcessor:              cfg.DataProcessor,
		MaxConcurrency:             cfg.MaxConcurrency,
		KeyLast4:                   cfg.KeyLast4,
		CheckResult:                cfg.CheckResult,
		CheckedAt:                  cfg.CheckedAt,
		Healthy:                    cfg.Healthy,
		CreatedBy:                  cfg.CreatedBy,
		CreatedAt:                  cfg.CreatedAt,
		UpdatedAt:                  cfg.UpdatedAt,
		SandboxUrl:                 cfg.SandboxUrl,
		EgressPolicy:               cfg.EgressPolicy,
		PlatformEntry:              cfg.PlatformEntry,
		Options:                    cfg.Options,
		EgressMode:                 cfg.EgressMode,
		PlatformEntryMigration:     cfg.PlatformEntryMigration,
		Settings:                   cfg.Settings,
		ExtraOptions:               cfg.ExtraOptions,
		ConfigurationRevision:      cfg.ConfigurationRevision,
		CredentialRevision:         cfg.CredentialRevision,
		CurrentCredentialVersionID: cfg.CurrentCredentialVersionID,
		CredentialChangedAt:        cfg.CredentialChangedAt,
		HasCredential:              len(cfg.CredentialEnc) > 0 || cfg.KeyLast4 != "",
	}
}

func sandboxConfigListTarget(cfg sqlc.ListTargetSandboxConfigsByTargetsRow) sandbox.Target {
	return sandbox.Target{
		ID: cfg.TargetID, TenantID: cfg.TenantID, Driver: cfg.Driver, Hosting: cfg.Hosting, Endpoint: cfg.Endpoint,
		ConfigurationRevision: cfg.ConfigurationRevision,
		CredentialVersionID:   cfg.CurrentCredentialVersionID.String,
		Options:               sandboxOptions(cfg.Options), ExtraOptions: sandboxOptions(cfg.ExtraOptions), SandboxURL: cfg.SandboxUrl,
		ClusterEgress: cfg.EgressPolicy == domain.SandboxEgressCluster,
		EgressMode:    cfg.EgressMode, Settings: sandbox.SettingsFrom(domain.ParseSandboxTargetSettings(cfg.Settings)),
	}
}

func sandboxConfigTarget(cfg sqlc.TargetSandboxConfig, apiKey string) sandbox.Target {
	return sandbox.Target{
		ID: cfg.TargetID, TenantID: cfg.TenantID, Driver: cfg.Driver, Hosting: cfg.Hosting, Endpoint: cfg.Endpoint, APIKey: apiKey,
		ConfigurationRevision: cfg.ConfigurationRevision,
		CredentialVersionID:   cfg.CurrentCredentialVersionID.String,
		Options:               sandboxOptions(cfg.Options), ExtraOptions: sandboxOptions(cfg.ExtraOptions), SandboxURL: cfg.SandboxUrl,
		ClusterEgress: cfg.EgressPolicy == domain.SandboxEgressCluster,
		EgressMode:    cfg.EgressMode, Settings: sandbox.SettingsFrom(domain.ParseSandboxTargetSettings(cfg.Settings)),
	}
}

func sandboxOptions(raw []byte) map[string]string {
	opts := map[string]string{}
	_ = json.Unmarshal(raw, &opts)
	return opts
}

func checkedLimits(raw []byte) *provider.ResourceLimits {
	var c provider.SandboxCheck
	if json.Unmarshal(raw, &c) != nil {
		return nil
	}
	return c.Limits
}

type SandboxCredentialView struct {
	KeyLast4  string
	Check     provider.SandboxCheck
	UpdatedAt time.Time
}

func sandboxCredentialPurpose(tenantID, targetID string) string {
	return "target_sandbox_credential:" + tenantID + ":" + targetID
}

type SandboxDriverListView struct {
	Drivers         []SandboxDriverView
	RelayAvailable  bool
	RelaySelectable bool
}

func (s *TargetService) sandboxDriverViews(saas bool, offering domain.SandboxDriverSettings) []SandboxDriverView {
	var out []SandboxDriverView
	names := make([]string, 0, len(s.sandboxDrivers))
	for name := range s.sandboxDrivers {
		if offering.Offered(name) {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	for _, name := range names {
		desc, registered := s.driverDescriptor(name)
		if !registered {
			continue
		}
		schema := desc.ConfigurationSchema()
		var hostings []string
		for _, h := range desc.Hostings {
			if h != domain.SandboxSaaS || saas {
				hostings = append(hostings, h)
			}
		}
		if _, builtin := domain.LookupSandboxDriverDescriptor(name); !builtin && len(hostings) == 0 {
			continue
		}
		d, t := s.sandboxDriverFor(name), sandbox.Target{Driver: name}
		out = append(out, SandboxDriverView{
			Driver:              name,
			DisplayName:         desc.DisplayName,
			Hosting:             hostings,
			Capabilities:        s.driverCapabilities(name, t),
			Limits:              sandbox.LimitsFor(d, t, nil),
			EgressModes:         s.egressModes(name),
			ConfigurationSchema: &schema,
		})
	}
	return out
}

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
		if offering.Invalid {
			return corruptDriverSettings()
		}
		out = s.sandboxDriverViews(saas, offering)
		return nil
	})
	return out, err
}

func (s *TargetService) ListSandboxDriversWithRelay(ctx context.Context) (SandboxDriverListView, error) {
	scope, p, err := s.manageScope(ctx)
	if err != nil {
		return SandboxDriverListView{}, err
	}
	scope.ReadOnly = true

	var (
		saas     bool
		offering domain.SandboxDriverSettings
		relayCfg domain.RelaySettings
	)
	if err := withScopeReadBatch(ctx, s.store, scope,
		func(q *sqlc.Queries) error {
			var qerr error
			saas, qerr = q.TenantAllowsSaaSSandbox(ctx, scope.TenantID)
			return qerr
		},
		func(q *sqlc.Queries) error {
			var qerr error
			offering, qerr = sandboxDriverSettings(ctx, q)
			if qerr != nil {
				return qerr
			}
			if offering.Invalid {
				return corruptDriverSettings()
			}
			return nil
		},
		func(q *sqlc.Queries) error {
			var qerr error
			relayCfg, qerr = relaySettings(ctx, q)
			return qerr
		},
	); err != nil {
		return SandboxDriverListView{}, fmt.Errorf("target: %w", err)
	}

	planAllows := false
	if relayCfg.PlatformEntryChooser == domain.PlatformEntryChooserByPlan && !p.SuperAdmin {
		if err := withScopeReadBatch(ctx, s.store, scope, func(q *sqlc.Queries) error {
			var qerr error
			planAllows, qerr = tenantAllowsRelay(ctx, q, scope.TenantID)
			return qerr
		}); err != nil {
			return SandboxDriverListView{}, fmt.Errorf("target: %w", err)
		}
	}

	relayAvailable := s.install.RelayAvailable()
	return SandboxDriverListView{
		Drivers:         s.sandboxDriverViews(saas, offering),
		RelayAvailable:  relayAvailable,
		RelaySelectable: relayAvailable && relayCfg.RelaySelectable(p.SuperAdmin, planAllows),
	}, nil
}

func (s *TargetService) SetProductionMode(production bool) { s.productionMode = production }

func (s *TargetService) checkDriverProductionPolicy(ctx context.Context, q *sqlc.Queries, driver string, extraOpts map[string]string) error {
	var quarantined []string
	if ps, err := q.GetMultiCloudRolloutSettings(ctx); err == nil {
		if len(ps.QuarantinedDrivers) > 0 {
			if uerr := json.Unmarshal(ps.QuarantinedDrivers, &quarantined); uerr != nil {
				return fmt.Errorf("decode quarantined_drivers: %w", uerr)
			}
		}
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if err := domain.CheckTargetDriverAdmission(driver, s.productionMode, quarantined, !s.productionMode); err != nil {
		return errs.New(errs.CodeConflict, err.Error())
	}
	if driver == domain.SandboxDriverComputeSDK {
		if err := domain.ValidateComputeSDKSubProvider(extraOpts[computesdk.OptionSubProvider], s.productionMode, quarantined); err != nil {
			return errs.New(errs.CodeInvalidArgument, err.Error())
		}
	}
	return nil
}

func decodeSandboxExtraOptions(raw []byte) (map[string]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var out map[string]string
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, errs.New(errs.CodeConflict, "invalid sandbox extra_options")
	}
	return out, nil
}

func (s *TargetService) verifySandboxCreationPolicy(ctx context.Context, q *sqlc.Queries, sc tenantScope, in domain.SandboxTarget) error {
	if err := checkDriverOffered(ctx, q, in.Driver); err != nil {
		return err
	}
	if err := s.checkDriverProductionPolicy(ctx, q, in.Driver, in.ExtraOptions); err != nil {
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
	return checkPlatformEntryChoice(ctx, q, sc.tenantID, "", in.PlatformEntry)
}

func (s *TargetService) syntheticSandboxConfig(tenantID string, in domain.SandboxTarget) (sqlc.TargetSandboxConfig, error) {
	opts := in.Options
	if opts == nil {
		opts = map[string]string{}
	}
	optsJSON, err := json.Marshal(opts)
	if err != nil {
		return sqlc.TargetSandboxConfig{}, err
	}
	extra := in.ExtraOptions
	if extra == nil {
		extra = map[string]string{}
	}
	extraJSON, err := json.Marshal(extra)
	if err != nil {
		return sqlc.TargetSandboxConfig{}, err
	}
	desc, ok := s.driverDescriptor(in.Driver)
	if !ok {
		return sqlc.TargetSandboxConfig{}, domain.ErrInvalidSandboxDriver
	}
	settingsJSON, err := json.Marshal(in.ResolvedSettingsWithDescriptor(desc))
	if err != nil {
		return sqlc.TargetSandboxConfig{}, err
	}
	return sqlc.TargetSandboxConfig{
		TenantID: tenantID, Driver: in.Driver, Hosting: in.Hosting, Endpoint: in.Endpoint,
		Region: in.Region, DataProcessor: in.DataProcessor, MaxConcurrency: in.MaxConcurrency,
		SandboxUrl: in.SandboxURL, EgressPolicy: cmp.Or(in.EgressPolicy, domain.SandboxEgressSandbox),
		EgressMode:    domain.SandboxEgressModeTunnel,
		PlatformEntry: cmp.Or(in.PlatformEntry, domain.PlatformEntryDirect),
		Options:       optsJSON, ExtraOptions: extraJSON, Settings: settingsJSON,
	}, nil
}

func (s *TargetService) CheckSandboxDriver(ctx context.Context, cfg domain.SandboxTarget, apiKey string) (*provider.SandboxCheck, error) {
	if strings.TrimSpace(apiKey) == "" || len(apiKey) > 4096 {
		return nil, invalidArgument("credential.api_key", errors.New("api_key is required"))
	}
	if err := s.validateSandboxInput(&cfg); err != nil {
		return nil, err
	}
	var synth sqlc.TargetSandboxConfig
	var tenantID string
	if err := s.manage(ctx, func(q *sqlc.Queries, sc tenantScope) error {
		if sc.tenantID == ids.PoolTenant {
			return invalidArgument("type", errors.New("platform pool targets do not support sandbox platforms"))
		}
		if err := s.verifySandboxCreationPolicy(ctx, q, sc, cfg); err != nil {
			return err
		}
		var err error
		synth, err = s.syntheticSandboxConfig(sc.tenantID, cfg)
		if err != nil {
			return err
		}
		tenantID = sc.tenantID
		return nil
	}); err != nil {
		return nil, err
	}
	raw, err := s.runSandboxProbe(ctx, tenantID, synth, apiKey)
	if err != nil {
		return nil, err
	}
	res := s.effectiveCheck(synth, raw)
	if err := s.recordProbeAudit(ctx, audit.Entry{
		Action: "checkSandboxDriver", ResourceType: "target",
		Params: map[string]any{
			"driver": cfg.Driver, "hosting": cfg.Hosting, "endpoint": sanitizeAuditURL(cfg.Endpoint),
			"extra_option_keys": slices.Sorted(maps.Keys(cfg.ExtraOptions)),
			"platform_entry":    cmp.Or(cfg.PlatformEntry, domain.PlatformEntryDirect),
			"check_ok":          res.OK(), "reachable": res.Reachable, "authorized": res.Authorized,
		},
	}); err != nil {
		return nil, err
	}
	return &res, nil
}

func (s *TargetService) createSandboxConfig(ctx context.Context, q *sqlc.Queries, sc tenantScope, targetID string, in domain.SandboxTarget) error {
	if err := s.verifySandboxCreationPolicy(ctx, q, sc, in); err != nil {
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
	extra := in.ExtraOptions
	if extra == nil {
		extra = map[string]string{}
	}
	extraJSON, err := json.Marshal(extra)
	if err != nil {
		return err
	}
	_, err = q.InsertTargetSandboxConfig(ctx, sqlc.InsertTargetSandboxConfigParams{
		TargetID: targetID, TenantID: sc.tenantID, Driver: in.Driver, Hosting: in.Hosting, Endpoint: in.Endpoint,
		Region: in.Region, DataProcessor: in.DataProcessor, MaxConcurrency: in.MaxConcurrency, CreatedBy: text(sc.userID),
		SandboxUrl: in.SandboxURL, EgressPolicy: cmp.Or(in.EgressPolicy, domain.SandboxEgressSandbox),
		PlatformEntry: cmp.Or(in.PlatformEntry, domain.PlatformEntryDirect), Options: optsJSON, ExtraOptions: extraJSON,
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
		desc, ok := s.driverDescriptor(in.Driver)
		if !ok {
			return domain.ErrInvalidSandboxDriver
		}
		body, err := json.Marshal(in.ResolvedSettingsWithDescriptor(desc))
		if err != nil {
			return err
		}
		_, err = q.SetTargetSandboxSettings(ctx, sqlc.SetTargetSandboxSettingsParams{TenantID: sc.tenantID, TargetID: targetID, Settings: body})
		return err
	}
	return nil
}

func (s *TargetService) SetSessionRestartWindow(d time.Duration) { s.sessionWindow = d }

func (s *TargetService) validateSandboxInput(in *domain.SandboxTarget) error {
	if in == nil {
		return invalidArgument("sandbox", errors.New("sandbox configuration is required for sandbox targets"))
	}
	var validationErr error
	if desc, ok := s.driverDescriptor(in.Driver); ok {
		validationErr = in.ValidateWithDescriptor(desc)
	} else {
		validationErr = domain.ErrInvalidSandboxDriver
	}
	if validationErr != nil {
		if errors.Is(validationErr, domain.ErrInvalidSandboxExtraOptions) {
			return invalidArgument("sandbox.extra_options", validationErr)
		}
		if errors.Is(validationErr, domain.ErrInvalidSandboxOptions) {
			return invalidArgument("sandbox.options", validationErr)
		}
		if errors.Is(validationErr, domain.ErrInvalidPlatformEntryMigration) {
			return invalidArgument("sandbox.platform_entry_migration", validationErr)
		}
		if errors.Is(validationErr, domain.ErrInvalidSandboxSettings) {
			return invalidArgument("sandbox.settings", validationErr)
		}
		if errors.Is(validationErr, domain.ErrSandboxRegionTooLong) {
			return invalidArgument("sandbox.region", validationErr)
		}
		if errors.Is(validationErr, domain.ErrSandboxProcessorTooLong) {
			return invalidArgument("sandbox.data_processor", validationErr)
		}
		if errors.Is(validationErr, domain.ErrSandboxEndpointForbidden) {
			return invalidArgument("sandbox.endpoint", validationErr)
		}
		if errors.Is(validationErr, domain.ErrSandboxURLForbidden) {
			return invalidArgument("sandbox.sandbox_url", validationErr)
		}
		return invalidArgument("sandbox", validationErr)
	}
	if v := in.Options[domain.SandboxOptionSessionCap]; v != "" {
		if c, _ := domain.ParseSandboxSessionCap(v); c > 0 && c <= s.sessionWindow {
			return invalidArgument("sandbox.options", fmt.Errorf("%w: option %s must be 0 (no cap) or longer than the planned restart window %s",
				domain.ErrInvalidSandboxOptions, domain.SandboxOptionSessionCap, s.sessionWindow))
		}
	}
	if _, ok := s.sandboxDriver(in.Driver); !ok {
		return invalidArgument("sandbox.driver", domain.ErrInvalidSandboxDriver)
	}
	return nil
}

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
	Options                   map[string]string
	ExtraOptions              *map[string]string
}

func validateSandboxConfigurationCAS(cfg sqlc.TargetSandboxConfig, expectedDriver *string, expectedRevision *int64) error {
	_, builtIn := domain.LookupSandboxDriverDescriptor(cfg.Driver)
	if !builtIn && (expectedDriver == nil || expectedRevision == nil) {
		return invalidArgument("expected_driver", errors.New("extension sandbox configuration changes require expected_driver and if_configuration_revision"))
	}
	if (expectedDriver == nil) != (expectedRevision == nil) {
		return invalidArgument("if_configuration_revision", errors.New("expected_driver and if_configuration_revision must be provided together"))
	}
	if expectedDriver != nil && (!domain.ValidSandboxDriverKey(*expectedDriver) || *expectedRevision < 0) {
		return invalidArgument("expected_driver", errors.New("invalid sandbox configuration condition"))
	}
	if expectedDriver != nil && (*expectedDriver != cfg.Driver || *expectedRevision != cfg.ConfigurationRevision) {
		return errs.New(errs.CodeConflict, "sandbox target configuration changed; please refresh and retry").WithDetails(map[string]any{
			"reason": "configuration_revision_mismatch", "configuration_revision": cfg.ConfigurationRevision,
		})
	}
	return nil
}

func (s *TargetService) checkSandboxWrite(cfg sqlc.TargetSandboxConfig, in *SandboxTargetUpdate, driver *string, revision *int64) error {
	if err := validateSandboxConfigurationCAS(cfg, driver, revision); err != nil {
		return err
	}
	if in != nil && in.Driver != nil && driver == nil {
		if _, builtin := domain.LookupSandboxDriverDescriptor(*in.Driver); !builtin {
			return invalidArgument("expected_driver", errors.New("switching to an extension requires both configuration conditions"))
		}
	}
	if _, ok := s.sandboxDriver(cfg.Driver); !ok {
		return invalidArgument("sandbox.driver", domain.ErrInvalidSandboxDriver)
	}
	return nil
}

func (s *TargetService) lockSandboxUpdate(ctx context.Context, q *sqlc.Queries, sc tenantScope, targetID string, in TargetUpdate, checked *precheckedSandboxUpdate) error {
	configChange := in.Sandbox != nil || in.PlatformEntry != nil || in.PlatformEntryMigration != nil || in.EgressMode != nil || in.SandboxSettings != nil
	if !configChange && in.ExpectedDriver == nil && in.IfConfigurationRevision == nil {
		return nil
	}
	t, err := q.LockTarget(ctx, sqlc.LockTargetParams{TenantID: sc.tenantID, ID: targetID})
	if err != nil {
		return notFoundOr(err, "target")
	}
	if t.Type != "sandbox" {
		return invalidArgument("sandbox", errors.New("sandbox configuration requires a sandbox target"))
	}
	cfg, err := q.GetTargetSandboxConfigForUpdate(ctx, sqlc.GetTargetSandboxConfigForUpdateParams{TenantID: sc.tenantID, TargetID: targetID})
	if err != nil {
		return err
	}
	if !configChange {
		return validateSandboxConfigurationCAS(cfg, in.ExpectedDriver, in.IfConfigurationRevision)
	}
	if err := s.checkSandboxWrite(cfg, in.Sandbox, in.ExpectedDriver, in.IfConfigurationRevision); err != nil {
		return err
	}
	if checked != nil && !sandboxPrecheckMatches(checked.origCfg, cfg) {
		return errs.New(errs.CodeConflict, "sandbox target changed while checking options; please retry")
	}
	return nil
}

func addressingOptionsChanged(prev, next map[string]string) bool {
	for _, k := range []string{"team_id", "project_id", "region"} {
		if prev[k] != next[k] {
			return true
		}
	}
	return false
}

func extraOptionsAddressingChanged(desc domain.SandboxDriverDescriptor, prev, next map[string]string) bool {
	for _, spec := range desc.ConfigurationSchema().OptionSpecs {
		if spec.Addressing && spec.Storage == domain.SandboxOptionStorageExtraOptions && prev[spec.Key] != next[spec.Key] {
			return true
		}
	}
	return false
}

func mergeSandboxExtraOptions(previous, patch map[string]string) map[string]string {
	merged := maps.Clone(previous)
	if merged == nil {
		merged = make(map[string]string, len(patch))
	}
	for key, value := range patch {
		if value == "" {
			delete(merged, key)
			continue
		}
		merged[key] = value
	}
	return merged
}

type precheckedSandboxUpdate struct {
	origCfg sqlc.TargetSandboxConfig
	probed  bool
	raw     provider.SandboxCheck
}

func (s *TargetService) precheckSandboxUpdate(ctx context.Context, targetID string, in SandboxTargetUpdate, expectedDriver *string, expectedRevision *int64) (*precheckedSandboxUpdate, error) {
	var (
		cfg      sqlc.TargetSandboxConfig
		hasCfg   bool
		tenantID string
		key      []byte
		probeCfg sqlc.TargetSandboxConfig
		need     bool
	)
	if err := s.manage(ctx, func(q *sqlc.Queries, sc tenantScope) error {
		t, err := q.GetTarget(ctx, sqlc.GetTargetParams{TenantID: sc.tenantID, ID: targetID})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil || t.Type != "sandbox" {
			return err
		}
		cfg, err = q.GetTargetSandboxConfig(ctx, sqlc.GetTargetSandboxConfigParams{TenantID: sc.tenantID, TargetID: t.ID})
		if err != nil {
			return err
		}
		hasCfg = true
		if err := s.checkSandboxWrite(cfg, &in, expectedDriver, expectedRevision); err != nil {
			return err
		}
		plan, err := s.sandboxUpdatePlan(ctx, q, sc, t, cfg, in)
		if err != nil {
			return err
		}
		if err := s.checkDriverProductionPolicy(ctx, q, plan.Driver, plan.ExtraOptions); err != nil {
			return err
		}
		if !plan.probe {
			return nil
		}
		if s.box == nil || !s.box.Configured() {
			return errs.New(errs.CodeUnavailable, "secret storage is not configured")
		}
		probeCfg = cfg
		probeCfg.Options, err = json.Marshal(plan.Options)
		if err != nil {
			return err
		}
		probeCfg.ExtraOptions, err = json.Marshal(plan.ExtraOptions)
		if err != nil {
			return err
		}
		key, err = s.box.Open(cfg.CredentialEnc, sandboxCredentialPurpose(sc.tenantID, t.ID))
		if err != nil {
			return fmt.Errorf("decrypt sandbox credential of %s: %w", t.ID, err)
		}
		tenantID = sc.tenantID
		need = true
		return nil
	}); err != nil {
		return nil, err
	}
	if !hasCfg {
		return nil, nil
	}
	if !need {
		return &precheckedSandboxUpdate{origCfg: cfg}, nil
	}
	defer clear(key)
	raw, err := s.runSandboxProbe(ctx, tenantID, probeCfg, string(key))
	if err != nil {
		return nil, err
	}
	return &precheckedSandboxUpdate{origCfg: cfg, probed: true, raw: raw}, nil
}

func sandboxPrecheckMatches(orig, cur sqlc.TargetSandboxConfig) bool {
	return bytes.Equal(orig.CredentialEnc, cur.CredentialEnc) &&
		orig.Driver == cur.Driver &&
		orig.Hosting == cur.Hosting &&
		orig.Endpoint == cur.Endpoint &&
		orig.SandboxUrl == cur.SandboxUrl &&
		orig.PlatformEntry == cur.PlatformEntry &&
		orig.EgressPolicy == cur.EgressPolicy &&
		orig.EgressMode == cur.EgressMode &&
		bytes.Equal(orig.Options, cur.Options) &&
		bytes.Equal(orig.ExtraOptions, cur.ExtraOptions) &&
		orig.ConfigurationRevision == cur.ConfigurationRevision &&
		bytes.Equal(orig.Settings, cur.Settings)
}

type sandboxConfigPlan struct {
	domain.SandboxTarget
	destinationChanged bool
	addressChanged     bool
	probe              bool
}

func (s *TargetService) sandboxUpdatePlan(ctx context.Context, q *sqlc.Queries, sc tenantScope, t sqlc.ExecutionTarget, cfg sqlc.TargetSandboxConfig, in SandboxTargetUpdate) (sandboxConfigPlan, error) {
	nextDriver := cfg.Driver
	if in.Driver != nil {
		nextDriver = *in.Driver
	}
	driverChanged := nextDriver != cfg.Driver
	if driverChanged {
		if err := checkDriverOffered(ctx, q, nextDriver); err != nil {
			return sandboxConfigPlan{}, err
		}
	}

	nextHosting := cfg.Hosting
	if in.Hosting != nil {
		nextHosting = *in.Hosting
	}
	hostingChanged := nextHosting != cfg.Hosting
	nextDesc, ok := s.driverDescriptor(nextDriver)
	if !ok {
		return sandboxConfigPlan{}, invalidArgument("sandbox.driver", domain.ErrInvalidSandboxDriver)
	}

	nextEndpoint := cfg.Endpoint
	if in.Endpoint != nil {
		nextEndpoint = strings.TrimSpace(*in.Endpoint)
	}

	nextSandboxURL := cfg.SandboxUrl
	if in.SandboxURL != nil {
		nextSandboxURL = strings.TrimSpace(*in.SandboxURL)
	} else if driverChanged && !nextDesc.UsesTrafficURL {
		nextSandboxURL = ""
	}

	nextEgressPolicy := cfg.EgressPolicy
	if in.EgressPolicy != nil {
		nextEgressPolicy = *in.EgressPolicy
	} else if driverChanged {
		if !nextDesc.AllowsClusterEgress || nextHosting != domain.SandboxSelfHosted {
			nextEgressPolicy = domain.SandboxEgressSandbox
		}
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
	prevExtra := sandboxOptions(cfg.ExtraOptions)
	nextExtra := prevExtra
	if driverChanged {
		nextExtra = map[string]string{}
	}
	if in.ExtraOptions != nil {
		for key, value := range *in.ExtraOptions {
			if value != "" {
				continue
			}
			if !slices.ContainsFunc(nextDesc.OptionSpecs, func(spec domain.SandboxDriverOptionSpec) bool {
				return spec.Storage == domain.SandboxOptionStorageExtraOptions && spec.Key == key && !spec.Required
			}) {
				return sandboxConfigPlan{}, invalidArgument("sandbox.extra_options", errors.New("only declared optional keys may be cleared"))
			}
		}
		nextExtra = mergeSandboxExtraOptions(nextExtra, *in.ExtraOptions)
	}

	needsAck := nextHosting == domain.SandboxSaaS &&
		(cfg.Hosting != domain.SandboxSaaS || driverChanged || nextRegion != cfg.Region || nextDataProcessor != cfg.DataProcessor)
	acknowledged := !needsAck || in.AcknowledgeDataProcessing
	if nextHosting == domain.SandboxSaaS && cfg.Hosting != domain.SandboxSaaS {
		allowed, err := q.TenantAllowsSaaSSandbox(ctx, sc.tenantID)
		if err != nil {
			return sandboxConfigPlan{}, err
		}
		if !allowed {
			return sandboxConfigPlan{}, errs.New(errs.CodeInvalidState, "the tenant's plan does not allow SaaS-hosted sandbox platforms").
				WithDetails(map[string]any{"reason": "saas_not_allowed"})
		}
	}

	destChanged := driverChanged || hostingChanged || nextEndpoint != cfg.Endpoint || nextSandboxURL != cfg.SandboxUrl
	addressChanged := destChanged || addressingOptionsChanged(prevOpts, nextOpts) || extraOptionsAddressingChanged(nextDesc, prevExtra, nextExtra)
	if addressChanged {
		n, err := q.CountTargetLiveInstances(ctx, sqlc.CountTargetLiveInstancesParams{TenantID: t.TenantID, TargetID: text(t.ID)})
		if err != nil {
			return sandboxConfigPlan{}, err
		}
		if n > 0 {
			return sandboxConfigPlan{}, errs.New(errs.CodeInvalidState, "cannot change sandbox driver, hosting, endpoint, or addressing options while the target still has instances").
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
		ExtraOptions:           nextExtra,
	}
	if err := s.validateSandboxInput(&candidate); err != nil {
		return sandboxConfigPlan{}, err
	}

	optionsChanged := !maps.Equal(prevOpts, nextOpts) || !maps.Equal(prevExtra, nextExtra)
	return sandboxConfigPlan{SandboxTarget: candidate, destinationChanged: destChanged, addressChanged: addressChanged, probe: !destChanged && optionsChanged && len(cfg.CredentialEnc) > 0}, nil
}

func (s *TargetService) updateSandboxConfig(ctx context.Context, q *sqlc.Queries, sc tenantScope, t sqlc.ExecutionTarget,
	in SandboxTargetUpdate, changed map[string]any, prechecked *precheckedSandboxUpdate,
) (bool, error) {
	if t.Type != "sandbox" {
		return false, errs.New(errs.CodeInvalidArgument, "sandbox is only for sandbox platform targets").
			WithDetails(map[string]any{"field": "sandbox", "type": t.Type})
	}
	cfg, err := q.GetTargetSandboxConfigForUpdate(ctx, sqlc.GetTargetSandboxConfigForUpdateParams{TenantID: t.TenantID, TargetID: t.ID})
	if err != nil {
		return false, err
	}
	if prechecked != nil && !sandboxPrecheckMatches(prechecked.origCfg, cfg) {
		return false, errs.New(errs.CodeConflict, "sandbox target changed while updating configuration; please retry")
	}

	plan, err := s.sandboxUpdatePlan(ctx, q, sc, t, cfg, in)
	if err != nil {
		return false, err
	}
	if err := s.checkDriverProductionPolicy(ctx, q, plan.Driver, plan.ExtraOptions); err != nil {
		return false, err
	}
	nextDriver, nextHosting, nextEndpoint := plan.Driver, plan.Hosting, plan.Endpoint
	driverChanged, hostingChanged := nextDriver != cfg.Driver, nextHosting != cfg.Hosting
	nextSandboxURL, nextEgressPolicy := plan.SandboxURL, plan.EgressPolicy
	nextRegion, nextDataProcessor, nextMaxConcurrency := plan.Region, plan.DataProcessor, plan.MaxConcurrency
	prevOpts, nextOpts := sandboxOptions(cfg.Options), plan.Options
	prevExtra, nextExtra := sandboxOptions(cfg.ExtraOptions), plan.ExtraOptions
	nextSettingsBytes := cfg.Settings
	if driverChanged {
		prevDesc, _ := s.driverDescriptor(cfg.Driver)
		nextDesc, _ := s.driverDescriptor(nextDriver)
		clearSnap := prevDesc.SupportsSnapshotSettings && !nextDesc.SupportsSnapshotSettings
		clearShape := prevDesc.SupportsResourceShape && !nextDesc.SupportsResourceShape
		if clearSnap || clearShape {
			st := domain.ParseSandboxTargetSettings(cfg.Settings)
			if clearSnap {
				st.SnapshotRetention = 0
				st.SnapshotExpirationDays = 0
			}
			if clearShape {
				st.ResourceShape = ""
			}
			nextSettingsBytes, err = json.Marshal(st)
			if err != nil {
				return false, err
			}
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
	extraJSON, err := json.Marshal(nextExtra)
	if err != nil {
		return false, err
	}
	updated, err := q.UpdateTargetSandboxConfig(ctx, sqlc.UpdateTargetSandboxConfigParams{
		TenantID: t.TenantID, TargetID: t.ID, Driver: nextDriver, Hosting: nextHosting, Endpoint: nextEndpoint,
		SandboxUrl: nextSandboxURL, EgressPolicy: nextEgressPolicy, Region: nextRegion, DataProcessor: nextDataProcessor,
		MaxConcurrency: nextMaxConcurrency, Options: optsJSON, Settings: nextSettingsBytes, EgressMode: nextEgressMode, ExtraOptions: extraJSON,
	})
	if err != nil {
		return false, err
	}

	if plan.addressChanged {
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
		sbAudit["endpoint"], sbAudit["previous_endpoint"] = sanitizeAuditURL(nextEndpoint), sanitizeAuditURL(cfg.Endpoint)
	}
	if nextSandboxURL != cfg.SandboxUrl {
		sbAudit["sandbox_url"], sbAudit["previous_sandbox_url"] = sanitizeAuditURL(nextSandboxURL), sanitizeAuditURL(cfg.SandboxUrl)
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
		sbAudit["option_keys"] = slices.Sorted(maps.Keys(nextOpts))
		sbAudit["previous_option_keys"] = slices.Sorted(maps.Keys(prevOpts))
	}
	if !maps.Equal(prevExtra, nextExtra) {
		sbAudit["extra_option_keys"] = slices.Sorted(maps.Keys(nextExtra))
		sbAudit["previous_extra_option_keys"] = slices.Sorted(maps.Keys(prevExtra))
	}

	prepareTemplate := false
	if plan.destinationChanged {
		if len(updated.CredentialEnc) > 0 || updated.KeyLast4 != "" || updated.Healthy || updated.CheckedAt.Valid {
			if _, err := q.SetTargetSandboxCredential(ctx, sqlc.SetTargetSandboxCredentialParams{
				TenantID: sc.tenantID, TargetID: t.ID, CredentialEnc: nil, KeyLast4: "",
				CheckResult: []byte("{}"), CheckedAt: pgtype.Timestamptz{}, Healthy: false,
			}); err != nil {
				return false, err
			}
			sbAudit["credential_cleared"] = true
		}
	} else if plan.probe {
		if prechecked == nil || !prechecked.probed || !sandboxPrecheckMatches(prechecked.origCfg, cfg) {
			return false, errs.New(errs.CodeConflict, "sandbox target changed while checking updated options; please retry")
		}
		raw := prechecked.raw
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

	sbAudit["previous_configuration_revision"] = cfg.ConfigurationRevision
	changed["sandbox"] = sbAudit
	return prepareTemplate, nil
}

func (s *TargetService) fillSandboxWithConfig(ctx context.Context, q *sqlc.Queries, tx pgx.Tx, v *TargetView, cfg sqlc.TargetSandboxConfig) error {
	var (
		running   int64
		templates []sqlc.SandboxTemplate
		other     int64
		pending   int64
		relayCfg  domain.RelaySettings
		offering  domain.SandboxDriverSettings
	)
	if err := store.Batch(ctx, tx, q,
		func(bq *sqlc.Queries) error {
			var err error
			running, err = bq.CountTargetInstances(ctx, sqlc.CountTargetInstancesParams{
				TenantID: v.row.TenantID, TargetID: text(v.ID), States: domain.RunningStates(),
			})
			return err
		},
		func(bq *sqlc.Queries) error {
			var err error
			templates, err = bq.ListSandboxTemplates(ctx, sqlc.ListSandboxTemplatesParams{
				TenantID: v.row.TenantID, TargetID: v.ID,
			})
			return err
		},
		func(bq *sqlc.Queries) error {
			var err error
			other, err = bq.CountTargetInstancesOnOtherEntry(ctx, sqlc.CountTargetInstancesOnOtherEntryParams{
				TenantID: v.row.TenantID, TargetID: text(v.ID), PlatformEntry: cfg.PlatformEntry,
			})
			return err
		},
		func(bq *sqlc.Queries) error {
			var err error
			pending, err = bq.CountTargetPlatformEgressPending(ctx, sqlc.CountTargetPlatformEgressPendingParams{
				TenantID: v.row.TenantID, TargetID: v.ID,
			})
			return err
		},
		func(bq *sqlc.Queries) error {
			var err error
			relayCfg, err = relaySettings(ctx, bq)
			return err
		},
		func(bq *sqlc.Queries) error {
			var err error
			offering, err = sandboxDriverSettings(ctx, bq)
			return err
		},
	); err != nil {
		return err
	}
	super := callerIsSuperAdmin(ctx)
	planAllows := false
	if relayCfg.PlatformEntryChooser == domain.PlatformEntryChooserByPlan && !super {
		var err error
		if planAllows, err = tenantAllowsRelay(ctx, q, v.row.TenantID); err != nil {
			return err
		}
	}
	editable := relayCfg.PlatformEntryEditable(super)
	selectable := s.install.RelayAvailable() && relayCfg.RelaySelectable(super, planAllows)
	s.applySandboxView(v, sandboxConfigListRow(cfg), running, templates, other, pending, editable, selectable, offering)
	return nil
}

func (s *TargetService) applySandboxView(
	v *TargetView,
	cfg sqlc.ListTargetSandboxConfigsByTargetsRow,
	running int64,
	templates []sqlc.SandboxTemplate,
	other int64,
	pending int64,
	editable bool,
	selectable bool,
	offering domain.SandboxDriverSettings,
) {
	d, st := s.sandboxDriverFor(cfg.Driver), sandboxConfigListTarget(cfg)
	sv := &SandboxTargetView{
		PlatformEntryEditable: editable, RelaySelectable: selectable,
		Driver: cfg.Driver, Hosting: cfg.Hosting, Endpoint: cfg.Endpoint, Region: cfg.Region, DataProcessor: cfg.DataProcessor,
		MaxConcurrency: cfg.MaxConcurrency, KeyLast4: cfg.KeyLast4, SandboxURL: cfg.SandboxUrl, EgressPolicy: cfg.EgressPolicy,
		EgressMode: cfg.EgressMode, PlatformEntry: cfg.PlatformEntry, PlatformEntryMigration: cfg.PlatformEntryMigration,
		RunningInstances: running, Templates: newSandboxTemplateViews(templates), RelayAvailable: s.install.RelayAvailable(),
		InstancesOnOtherEntry: other, Options: st.Options, Capabilities: s.driverCapabilities(cfg.Driver, st),
		Limits: sandbox.LimitsFor(d, st, checkedLimits(cfg.CheckResult)), EgressModes: s.egressModes(cfg.Driver), EgressPending: pending,
		Settings: domain.ParseSandboxTargetSettings(cfg.Settings), DriverOffered: offering.Offered(cfg.Driver),
		ExtraOptions: sandboxOptions(cfg.ExtraOptions), ConfigurationRevision: cfg.ConfigurationRevision,
	}
	if desc, ok := s.driverDescriptor(cfg.Driver); ok {
		schema := desc.ConfigurationSchema()
		sv.ConfigurationSchema = &schema
	}
	if cfg.CheckedAt.Valid {
		var c provider.SandboxCheck
		if json.Unmarshal(cfg.CheckResult, &c) == nil {
			c = s.effectiveCheckFor(cfg.Driver, cfg.Settings, displayedCheck(c, cfg.PlatformEntry))
			sv.Check = &c
		}
	}
	v.Sandbox = sv
	v.Status = domain.SandboxTargetStatus(cfg.HasCredential, cfg.Healthy)
	if _, registered := s.sandboxDriver(cfg.Driver); !registered {
		sv.Capabilities.Egress = provider.EgressNone
		sv.EgressModes = []string{}
		sv.DriverOffered = false
		sv.ConfigurationSchema = nil
		v.Status = domain.TargetNotReady
	}
}

func sandboxTarget(ctx context.Context, q *sqlc.Queries, tenantID, targetID string, lock bool) (sqlc.TargetSandboxConfig, error) {
	t, err := q.GetTarget(ctx, sqlc.GetTargetParams{TenantID: tenantID, ID: targetID})
	if err != nil {
		return sqlc.TargetSandboxConfig{}, notFoundOr(err, "target")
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

func (s *TargetService) validateStoredSandboxOptions(cfg sqlc.TargetSandboxConfig) error {
	desc, ok := s.driverDescriptor(cfg.Driver)
	if _, registered := s.sandboxDriver(cfg.Driver); !ok || !registered {
		return invalidArgument("sandbox.driver", domain.ErrInvalidSandboxDriver)
	}
	var options, extra map[string]string
	if len(cfg.Options) > 0 && (json.Unmarshal(cfg.Options, &options) != nil || options == nil) {
		return invalidArgument("sandbox.options", domain.ErrInvalidSandboxOptions)
	}
	if len(cfg.ExtraOptions) > 0 && (json.Unmarshal(cfg.ExtraOptions, &extra) != nil || extra == nil) {
		return invalidArgument("sandbox.extra_options", domain.ErrInvalidSandboxOptions)
	}
	if err := domain.ValidateSandboxOptionsWithDescriptor(desc, options); err != nil {
		return invalidArgument("sandbox.options", err)
	}
	if err := domain.ValidateSandboxExtraOptionsWithDescriptor(desc, extra); err != nil {
		return invalidArgument("sandbox.extra_options", err)
	}
	return nil
}

func (s *TargetService) checkSandbox(ctx context.Context, cfg sqlc.TargetSandboxConfig, apiKey string) provider.SandboxCheck {
	d, ok := s.sandboxDriver(cfg.Driver)
	if !ok {
		return provider.SandboxCheck{Error: "driver " + cfg.Driver + " is not available on this platform", CheckedAt: s.clock.Now()}
	}
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	res := d.Check(cctx, sandboxConfigTarget(cfg, apiKey))
	if apiKey != "" {
		res.Error = strings.ReplaceAll(res.Error, apiKey, "[redacted]")
		res.Warnings = slices.Clone(res.Warnings)
		for i, warning := range res.Warnings {
			res.Warnings[i] = strings.ReplaceAll(warning, apiKey, "[redacted]")
		}
	}
	res.CheckedAt = s.clock.Now()
	res.Warnings = append(res.Warnings, s.entryWarnings(cctx, cfg)...)
	return res
}

func (s *TargetService) SetSandboxCredentialWithRevision(ctx context.Context, targetID, apiKey string, expectedDriver *string, expectedRevision *int64) (*SandboxCredentialView, error) {
	if s.box == nil || !s.box.Configured() {
		return nil, errs.New(errs.CodeUnavailable, "secret storage is not configured")
	}
	if strings.TrimSpace(apiKey) == "" || len(apiKey) > 4096 {
		return nil, invalidArgument("api_key", errors.New("api_key is required"))
	}
	var cfg sqlc.TargetSandboxConfig
	var tenantID string
	if err := s.manage(ctx, func(q *sqlc.Queries, sc tenantScope) error {
		var err error
		cfg, err = sandboxTarget(ctx, q, sc.tenantID, targetID, false)
		if err != nil {
			return err
		}
		if err := s.checkSandboxWrite(cfg, nil, expectedDriver, expectedRevision); err != nil {
			return err
		}
		if err := s.validateStoredSandboxOptions(cfg); err != nil {
			return err
		}
		extraOpts, err := decodeSandboxExtraOptions(cfg.ExtraOptions)
		if err != nil {
			return err
		}
		if err := s.checkDriverProductionPolicy(ctx, q, cfg.Driver, extraOpts); err != nil {
			return err
		}
		tenantID = sc.tenantID
		return nil
	}); err != nil {
		return nil, err
	}
	raw, err := s.runSandboxProbe(ctx, tenantID, cfg, apiKey)
	if err != nil {
		return nil, err
	}
	var out *SandboxCredentialView
	err = s.manage(ctx, func(q *sqlc.Queries, sc tenantScope) error {
		cur, err := sandboxTarget(ctx, q, sc.tenantID, targetID, true)
		if err != nil {
			return err
		}
		if err := s.checkSandboxWrite(cur, nil, expectedDriver, expectedRevision); err != nil {
			return err
		}
		extraOpts, err := decodeSandboxExtraOptions(cur.ExtraOptions)
		if err != nil {
			return err
		}
		if err := s.checkDriverProductionPolicy(ctx, q, cur.Driver, extraOpts); err != nil {
			return err
		}
		if !sandboxPrecheckMatches(cfg, cur) {
			return errs.New(errs.CodeConflict, "sandbox target configuration changed while checking the API key; please retry")
		}
		res := s.effectiveCheck(cur, raw)
		if cur.Healthy && !res.OK() {
			return &SandboxCheckFailedError{
				Field:   "api_key",
				Message: "the new API key failed the check; the current key is kept",
				Check:   res,
			}
		}
		enc, err := s.box.Seal([]byte(apiKey), sandboxCredentialPurpose(sc.tenantID, targetID))
		if err != nil {
			return err
		}
		check, _ := json.Marshal(raw)
		row, err := q.SetTargetSandboxCredential(ctx, sqlc.SetTargetSandboxCredentialParams{
			TenantID: sc.tenantID, TargetID: targetID, CredentialEnc: enc, KeyLast4: secret.Last4(apiKey), CheckResult: check,
			CheckedAt: ts(res.CheckedAt), Healthy: res.OK(),
		})
		if err != nil {
			return err
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: "setTargetSandboxCredential", ResourceType: "target", ResourceID: targetID,
			Params: map[string]any{"driver": cur.Driver, "check_ok": res.OK(), "configuration_revision": row.ConfigurationRevision},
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

func (s *TargetService) GetSandboxCredential(ctx context.Context, targetID string) (*SandboxCredentialView, error) {
	var out *SandboxCredentialView
	err := s.manage(ctx, func(q *sqlc.Queries, sc tenantScope) error {
		cfg, err := sandboxTarget(ctx, q, sc.tenantID, targetID, false)
		if err != nil {
			return err
		}
		if len(cfg.CredentialEnc) == 0 {
			return errs.NotFound("sandbox credential")
		}
		var c provider.SandboxCheck
		_ = json.Unmarshal(cfg.CheckResult, &c)
		out = &SandboxCredentialView{KeyLast4: cfg.KeyLast4, Check: s.effectiveCheck(cfg, displayedCheck(c, cfg.PlatformEntry)), UpdatedAt: cfg.UpdatedAt.Time}
		return s.audit.Record(ctx, q, audit.Entry{Action: "getTargetSandboxCredential", ResourceType: "target", ResourceID: targetID, Params: map[string]any{"driver": cfg.Driver, "configuration_revision": cfg.ConfigurationRevision}})
	})
	return out, err
}

func (s *TargetService) VerifySandboxCredential(ctx context.Context, targetID string) (*SandboxCredentialView, error) {
	var (
		cfg      sqlc.TargetSandboxConfig
		tenantID string
		key      []byte
		origEnc  []byte
	)
	if err := s.manage(ctx, func(q *sqlc.Queries, sc tenantScope) error {
		var err error
		cfg, err = sandboxTarget(ctx, q, sc.tenantID, targetID, false)
		if err != nil {
			return err
		}
		if len(cfg.CredentialEnc) == 0 {
			return errs.NotFound("sandbox credential")
		}
		if err := s.validateStoredSandboxOptions(cfg); err != nil {
			return err
		}
		extraOpts, err := decodeSandboxExtraOptions(cfg.ExtraOptions)
		if err != nil {
			return err
		}
		if err := s.checkDriverProductionPolicy(ctx, q, cfg.Driver, extraOpts); err != nil {
			return err
		}
		if s.box == nil || !s.box.Configured() {
			return errs.New(errs.CodeUnavailable, "secret storage is not configured")
		}
		key, err = s.box.Open(cfg.CredentialEnc, sandboxCredentialPurpose(sc.tenantID, targetID))
		if err != nil {
			return fmt.Errorf("decrypt sandbox credential of %s: %w", targetID, err)
		}
		origEnc = bytes.Clone(cfg.CredentialEnc)
		tenantID = sc.tenantID
		return nil
	}); err != nil {
		return nil, err
	}
	defer clear(key)

	raw, err := s.runSandboxProbe(ctx, tenantID, cfg, string(key))
	if err != nil {
		return nil, err
	}
	clear(key)

	var out *SandboxCredentialView
	var prepareTemplate bool
	var credentialCleared bool
	err = s.manage(ctx, func(q *sqlc.Queries, sc tenantScope) error {
		res := s.effectiveCheck(cfg, raw)
		check, _ := json.Marshal(raw)
		row, err := q.SetTargetSandboxCheckIfCredentialMatches(ctx, sqlc.SetTargetSandboxCheckIfCredentialMatchesParams{
			TenantID: sc.tenantID, TargetID: targetID, CheckResult: check, CheckedAt: ts(res.CheckedAt), Healthy: res.OK(),
			CredentialEnc: origEnc, Driver: cfg.Driver, Hosting: cfg.Hosting, Endpoint: cfg.Endpoint,
			SandboxUrl: cfg.SandboxUrl, PlatformEntry: cfg.PlatformEntry, Options: cfg.Options, Settings: cfg.Settings,
			ConfigurationRevision: cfg.ConfigurationRevision,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			cur, curErr := sandboxTarget(ctx, q, sc.tenantID, targetID, false)
			if curErr != nil {
				return curErr
			}
			if len(cur.CredentialEnc) == 0 {
				credentialCleared = true
				return errs.NotFound("sandbox credential")
			}
			if err := s.audit.Record(ctx, q, audit.Entry{
				Action: "verifyTargetSandboxCredential", ResourceType: "target", ResourceID: targetID,
				Params: map[string]any{"check_ok": res.OK(), "stale_credential": true},
			}); err != nil {
				return err
			}
			var c provider.SandboxCheck
			_ = json.Unmarshal(cur.CheckResult, &c)
			out = &SandboxCredentialView{KeyLast4: cur.KeyLast4, Check: s.effectiveCheck(cur, displayedCheck(c, cur.PlatformEntry)), UpdatedAt: cur.UpdatedAt.Time}
			return nil
		}
		if err != nil {
			return err
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: "verifyTargetSandboxCredential", ResourceType: "target", ResourceID: targetID, Params: map[string]any{"check_ok": res.OK()},
		}); err != nil {
			return err
		}
		out = &SandboxCredentialView{KeyLast4: row.KeyLast4, Check: s.effectiveCheck(row, raw), UpdatedAt: row.UpdatedAt.Time}
		prepareTemplate = res.OK()
		return nil
	})
	if credentialCleared {
		if auditErr := s.recordProbeAudit(ctx, audit.Entry{
			Action: "verifyTargetSandboxCredential", ResourceType: "target", ResourceID: targetID,
			Params: map[string]any{"check_ok": s.effectiveCheck(cfg, raw).OK(), "stale_credential": true, "credential_cleared": true},
		}); auditErr != nil {
			s.log().WarnContext(ctx, "record stale sandbox verify audit", "target_id", targetID, "error", auditErr)
		}
	}
	if err == nil && prepareTemplate {
		s.prepareSandboxTemplate(ctx, targetID)
	}
	return out, err
}

const (
	sandboxPrepareTimeout            = 30 * time.Minute
	sandboxPublishPrepareConcurrency = 4
	sandboxPublishPrepareMaxTargets  = 64
	sandboxPublishTenantBatch        = 200
)

type sandboxPrepareKey struct {
	svc       *TargetService
	tenantID  string
	targetID  string
	revision  int64
	imageRef  string
	cpuMillis int64
	memBytes  int64
	diskBytes int64
}

var (
	sandboxPrepareFlightMu sync.Mutex
	sandboxPrepareInFlight = map[sandboxPrepareKey]struct{}{}
)

func (s *TargetService) acquireSandboxPrepareFlight(tenantID, targetID string, revision int64, imageRef string, res provider.Resources) (func(), bool) {
	key := sandboxPrepareKey{
		svc:       s,
		tenantID:  tenantID,
		targetID:  targetID,
		revision:  revision,
		imageRef:  imageRef,
		cpuMillis: res.CPUMillis,
		memBytes:  res.MemoryBytes,
		diskBytes: res.DiskBytes,
	}
	sandboxPrepareFlightMu.Lock()
	if _, exists := sandboxPrepareInFlight[key]; exists {
		sandboxPrepareFlightMu.Unlock()
		return nil, false
	}
	sandboxPrepareInFlight[key] = struct{}{}
	sandboxPrepareFlightMu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			sandboxPrepareFlightMu.Lock()
			delete(sandboxPrepareInFlight, key)
			sandboxPrepareFlightMu.Unlock()
		})
	}, true
}

func (s *TargetService) prepareSandboxTemplateOnce(ctx context.Context, p sandbox.TemplatePreparer, t sandbox.Target, image string, res provider.Resources) error {
	if strings.TrimSpace(image) == "" {
		return nil
	}
	release, acquired := s.acquireSandboxPrepareFlight(t.TenantID, t.ID, t.ConfigurationRevision, image, res)
	if !acquired {
		return nil
	}
	defer release()
	return p.Prepare(ctx, t, image, res)
}

func scheduleSandboxPreparation(timeout time.Duration, prepare func(context.Context)) {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		prepare(ctx)
	}()
}

func (s *TargetService) prepareSandboxTemplate(ctx context.Context, targetID string) {
	sc, ok := tenant.FromContext(ctx)
	if !ok {
		return
	}
	tenantID := sc.TenantID
	scheduleSandboxPreparation(sandboxPrepareTimeout, func(ctx context.Context) {
		if err := s.PrepareSandboxTemplate(ctx, tenantID, targetID); err != nil {
			s.log().WarnContext(ctx, "prepare sandbox template", "tenant_id", tenantID, "target_id", targetID, "error", err)
		}
	})
}

func (s *TargetService) PrepareSandboxTemplate(ctx context.Context, tenantID, targetID string) error {
	t, err := s.SandboxTarget(ctx, tenantID, targetID)
	if err != nil {
		return err
	}
	driver, _ := s.sandboxDriver(t.Driver)
	p, ok := driver.(sandbox.TemplatePreparer)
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
	if err := s.prepareSandboxTemplateOnce(ctx, p, t, image, res); err != nil {
		return sandbox.RedactError(err, t.APIKey)
	}
	return nil
}

type sandboxPrewarmTarget struct {
	tenantID string
	targetID string
}

func (s *TargetService) canPrepareDefaultRuntime(rv sqlc.RuntimeVersion) bool {
	if s == nil || s.store == nil || s.box == nil || !s.box.Configured() {
		return false
	}
	if strings.TrimSpace(rv.ImageRef) == "" || rv.Status != domain.RuntimePublished || !rv.IsDefault {
		return false
	}
	for _, d := range s.sandboxDrivers {
		if _, ok := d.(sandbox.TemplatePreparer); ok {
			return true
		}
	}
	return false
}

func (s *TargetService) hasOfferedTemplatePreparer(offering domain.SandboxDriverSettings) bool {
	for name, d := range s.sandboxDrivers {
		if !offering.Offered(name) {
			continue
		}
		if _, ok := d.(sandbox.TemplatePreparer); ok {
			return true
		}
	}
	return false
}

func (s *TargetService) PrepareDefaultRuntimeTemplates(_ context.Context, rv sqlc.RuntimeVersion) {
	if !s.canPrepareDefaultRuntime(rv) {
		return
	}
	const batches = (sandboxPublishPrepareMaxTargets + sandboxPublishPrepareConcurrency - 1) / sandboxPublishPrepareConcurrency
	scheduleSandboxPreparation(batches*sandboxPrepareTimeout, func(ctx context.Context) {
		s.prepareDefaultRuntimeTemplates(ctx, rv)
	})
}

func (s *TargetService) prepareDefaultRuntimeTemplates(ctx context.Context, rv sqlc.RuntimeVersion) int {
	if !s.canPrepareDefaultRuntime(rv) {
		return 0
	}
	targets := s.loadDefaultRuntimePrepareTargets(ctx, rv)
	if len(targets) == 0 {
		return 0
	}
	sem := make(chan struct{}, sandboxPublishPrepareConcurrency)
	var (
		wg       sync.WaitGroup
		prepared atomic.Int64
		budget   atomic.Int64
	)
	budget.Store(sandboxPublishPrepareMaxTargets)
loop:
	for _, ref := range targets {
		if budget.Load() <= 0 {
			break
		}
		select {
		case <-ctx.Done():
			break loop
		case sem <- struct{}{}:
		}
		if budget.Load() <= 0 {
			<-sem
			break
		}
		wg.Add(1)
		go func(ref sandboxPrewarmTarget) {
			defer wg.Done()
			defer func() { <-sem }()
			if s.runDefaultRuntimeTemplatePrepare(ctx, rv, ref, &budget) {
				prepared.Add(1)
			}
		}(ref)
	}
	wg.Wait()
	count := int(prepared.Load())
	if count > 0 {
		s.log().InfoContext(ctx, "prepared sandbox templates for default runtime",
			"runtime_version_id", rv.ID, "image_ref", rv.ImageRef, "prepared", count, "candidates", len(targets))
	}
	return count
}

func (s *TargetService) loadDefaultRuntimePrepareTargets(ctx context.Context, rv sqlc.RuntimeVersion) []sandboxPrewarmTarget {
	var (
		offering        domain.SandboxDriverSettings
		targetsByTenant map[string][]string
		activeTenants   []string
	)
	err := s.store.WithScope(ctx, store.Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
		rawSettings, err := q.GetSandboxDriverSettings(ctx)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("load sandbox driver settings: %w", err)
		}
		if err == nil {
			offering = domain.StoredSandboxDriverSettings(rawSettings)
		}
		if !s.hasOfferedTemplatePreparer(offering) {
			return nil
		}
		activeTenants, targetsByTenant, err = discoverActiveTenantSandboxTargets(ctx, q, "sandbox template preparation", func(row sqlc.ListPlatformTargetHealthRowsRow) bool {
			return domain.SandboxTargetStatus(row.SandboxKeyLast4 != "", row.SandboxHealthy) == domain.TargetReady
		})
		return err
	})
	if err != nil {
		s.log().WarnContext(ctx, "discover sandbox targets for default runtime template preparation",
			"runtime_version_id", rv.ID, "image_ref", rv.ImageRef, "error", err)
		return nil
	}
	if len(activeTenants) == 0 {
		return nil
	}
	rand.Shuffle(len(activeTenants), func(i, j int) { activeTenants[i], activeTenants[j] = activeTenants[j], activeTenants[i] }) //nolint:gosec // 非安全场景，仅用于公平抽样避免租户饥饿
	total := 0
	for _, tenantID := range activeTenants {
		ids := targetsByTenant[tenantID]
		rand.Shuffle(len(ids), func(i, j int) { ids[i], ids[j] = ids[j], ids[i] }) //nolint:gosec // 非安全场景，仅用于公平抽样避免目标饥饿
		total += len(ids)
	}
	out := make([]sandboxPrewarmTarget, 0, total)
	for round := 0; len(out) < total; round++ {
		progressed := false
		for _, tenantID := range activeTenants {
			ids := targetsByTenant[tenantID]
			if round >= len(ids) {
				continue
			}
			progressed = true
			out = append(out, sandboxPrewarmTarget{tenantID: tenantID, targetID: ids[round]})
		}
		if !progressed {
			break
		}
	}
	return out
}

func (s *TargetService) runDefaultRuntimeTemplatePrepare(ctx context.Context, rv sqlc.RuntimeVersion, ref sandboxPrewarmTarget, budget *atomic.Int64) bool {
	var (
		offering domain.SandboxDriverSettings
		liveOK   bool
	)
	err := s.store.WithScope(ctx, store.Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
		curRV, err := q.GetDefaultRuntimeVersion(ctx)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("reload default runtime version: %w", err)
		}
		if curRV.ID != rv.ID || curRV.Status != domain.RuntimePublished || !curRV.IsDefault || curRV.ImageRef != rv.ImageRef {
			return nil
		}
		rawSettings, err := q.GetSandboxDriverSettings(ctx)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("load sandbox driver settings: %w", err)
		}
		if err == nil {
			offering = domain.StoredSandboxDriverSettings(rawSettings)
		}
		tenants, err := q.ListTenants(ctx, sqlc.ListTenantsParams{
			Status:    text(domain.TenantActive),
			Ids:       []string{ref.tenantID},
			PageLimit: 1,
		})
		if err != nil {
			return fmt.Errorf("check active tenant: %w", err)
		}
		for _, tn := range tenants {
			if tn.ID == ref.tenantID && tn.Status == domain.TenantActive {
				liveOK = true
				break
			}
		}
		return nil
	})
	if err != nil {
		s.log().WarnContext(ctx, "verify live state before default runtime template preparation",
			"runtime_version_id", rv.ID, "tenant_id", ref.tenantID, "target_id", ref.targetID, "error", err)
		return false
	}
	if !liveOK {
		return false
	}

	var (
		cfg      sqlc.TargetSandboxConfig
		preparer sandbox.TemplatePreparer
		res      provider.Resources
		eligible bool
	)
	err = s.store.WithScope(ctx, store.Scope{TenantID: ref.tenantID}, func(q *sqlc.Queries) error {
		got, err := q.GetTargetSandboxConfig(ctx, sqlc.GetTargetSandboxConfigParams{
			TenantID: ref.tenantID,
			TargetID: ref.targetID,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("load target sandbox config: %w", err)
		}
		if len(got.CredentialEnc) == 0 || domain.SandboxTargetStatus(true, got.Healthy) != domain.TargetReady {
			return nil
		}
		if !offering.Offered(got.Driver) {
			return nil
		}
		driver, _ := s.sandboxDriver(got.Driver)
		p, ok := driver.(sandbox.TemplatePreparer)
		if !ok {
			return nil
		}
		if err := seedInstanceClasses(ctx, q, ref.tenantID); err != nil {
			return fmt.Errorf("seed instance classes: %w", err)
		}
		cls, err := q.GetDefaultInstanceClass(ctx, ref.tenantID)
		if err != nil {
			return fmt.Errorf("default instance class: %w", err)
		}
		cfg, preparer = got, p
		res = provider.Resources{CPUMillis: cls.CpuMillis, MemoryBytes: cls.MemoryBytes, DiskBytes: cls.DiskBytes}
		eligible = true
		return nil
	})
	if err != nil {
		s.log().WarnContext(ctx, "load tenant sandbox target for default runtime template preparation",
			"runtime_version_id", rv.ID, "tenant_id", ref.tenantID, "target_id", ref.targetID, "error", err)
		return false
	}
	if !eligible {
		return false
	}

	release, acquired := s.acquireSandboxPrepareFlight(cfg.TenantID, cfg.TargetID, cfg.ConfigurationRevision, rv.ImageRef, res)
	if !acquired {
		return false
	}
	defer release()
	if budget != nil && budget.Add(-1) < 0 {
		return false
	}

	if err := s.validateStoredSandboxOptions(cfg); err != nil {
		return false
	}
	key, err := s.box.Open(cfg.CredentialEnc, sandboxCredentialPurpose(cfg.TenantID, cfg.TargetID))
	if err != nil {
		s.log().WarnContext(ctx, "decrypt sandbox credential for default runtime template preparation",
			"runtime_version_id", rv.ID, "tenant_id", cfg.TenantID, "target_id", cfg.TargetID, "driver", cfg.Driver, "error", err)
		return false
	}
	t := sandboxConfigTarget(cfg, string(key))
	clear(key)

	tctx, cancel := context.WithTimeout(ctx, sandboxPrepareTimeout)
	defer cancel()
	prepErr := preparer.Prepare(tctx, t, rv.ImageRef, res)
	outcome := "succeeded"
	auditResult := audit.ResultSuccess
	if prepErr != nil {
		outcome = "failed"
		auditResult = audit.ResultFailure
		prepErr = sandbox.RedactError(prepErr, t.APIKey)
		s.log().WarnContext(ctx, "prepare sandbox template for default runtime",
			"runtime_version_id", rv.ID, "tenant_id", cfg.TenantID, "target_id", cfg.TargetID,
			"driver", cfg.Driver, "image_ref", rv.ImageRef, "error", prepErr)
	}
	if s.audit != nil {
		if aerr := s.store.WithScope(ctx, store.Scope{TenantID: cfg.TenantID}, func(q *sqlc.Queries) error {
			return s.audit.Record(ctx, q, audit.Entry{
				TenantID: cfg.TenantID, ActorType: audit.ActorSystem, ActorID: "runtime-prewarm",
				Action: "prewarmSandboxTemplate", ResourceType: "target", ResourceID: cfg.TargetID,
				Result: auditResult,
				Params: map[string]any{
					"runtime_version_id": rv.ID,
					"image_ref":          rv.ImageRef,
					"driver":             cfg.Driver,
					"outcome":            outcome,
				},
			})
		}); aerr != nil {
			s.log().WarnContext(ctx, "audit sandbox template prewarm",
				"runtime_version_id", rv.ID, "tenant_id", cfg.TenantID, "target_id", cfg.TargetID, "error", aerr)
		}
	}
	return prepErr == nil
}

func lockCurrentTemplateConfiguration(ctx context.Context, q *sqlc.Queries, t sandbox.Target) (sqlc.TargetSandboxConfig, error) {
	if _, err := q.LockTarget(ctx, sqlc.LockTargetParams{TenantID: t.TenantID, ID: t.ID}); err != nil {
		return sqlc.TargetSandboxConfig{}, err
	}
	return q.GetTargetSandboxConfigForUpdate(ctx, sqlc.GetTargetSandboxConfigForUpdateParams{TenantID: t.TenantID, TargetID: t.ID})
}

func lockTemplateConfiguration(ctx context.Context, q *sqlc.Queries, t sandbox.Target) (sqlc.TargetSandboxConfig, error) {
	current, err := lockCurrentTemplateConfiguration(ctx, q, t)
	if err != nil {
		return sqlc.TargetSandboxConfig{}, err
	}
	if current.Driver != t.Driver || current.ConfigurationRevision != t.ConfigurationRevision {
		return sqlc.TargetSandboxConfig{}, errs.New(errs.CodeConflict, "sandbox configuration changed during template operation")
	}
	return current, nil
}

func (s *TargetService) templateScope(t sandbox.Target, name, image string) []byte {
	desc, ok := s.driverDescriptor(t.Driver)
	if !ok {
		return nil
	}
	scope := map[string]string{
		"name": name, "image": image,
		"tenant": t.TenantID, "target": t.ID, "driver": t.Driver, "hosting": t.Hosting,
		"endpoint": t.Endpoint, "sandbox_url": t.SandboxURL,
	}
	for _, spec := range desc.ConfigurationSchema().OptionSpecs {
		if !spec.Addressing {
			continue
		}
		options := t.Options
		if spec.Storage == domain.SandboxOptionStorageExtraOptions {
			options = t.ExtraOptions
		}
		scope[spec.Storage+"."+spec.Key] = options[spec.Key]
	}
	data, _ := json.Marshal(scope)
	digest := sha256.Sum256(data)
	return digest[:]
}

func (s *TargetService) log() *slog.Logger {
	if s.logger != nil {
		return s.logger
	}
	return slog.Default()
}

func (s *TargetService) SandboxTarget(ctx context.Context, tenantID, targetID string) (sandbox.Target, error) {
	var cfg sqlc.TargetSandboxConfig
	err := withScopeReadBatch(ctx, s.store, store.Scope{TenantID: tenantID, ReadOnly: true}, func(q *sqlc.Queries) error {
		var err error
		cfg, err = q.GetTargetSandboxConfig(ctx, sqlc.GetTargetSandboxConfigParams{TenantID: tenantID, TargetID: targetID})
		return err
	})
	if err != nil {
		return sandbox.Target{}, err
	}
	return s.openSandboxTarget(cfg)
}

func (s *TargetService) decryptSandboxTarget(cfg sqlc.TargetSandboxConfig) (sandbox.Target, error) {
	if cfg.CredentialEnc == nil || s.box == nil {
		return sandbox.Target{}, errors.New("the sandbox target has no API key")
	}
	key, err := s.box.Open(cfg.CredentialEnc, sandboxCredentialPurpose(cfg.TenantID, cfg.TargetID))
	if err != nil {
		return sandbox.Target{}, fmt.Errorf("decrypt sandbox credential of %s: %w", cfg.TargetID, err)
	}
	out := sandboxConfigTarget(cfg, string(key))
	clear(key)
	return out, nil
}

func (s *TargetService) openSandboxTarget(cfg sqlc.TargetSandboxConfig) (sandbox.Target, error) {
	if err := s.validateStoredSandboxOptions(cfg); err != nil {
		return sandbox.Target{}, err
	}
	return s.decryptSandboxTarget(cfg)
}

const sandboxTemplateCleanupRetry = 24 * time.Hour

const sandboxTemplateCleanupBatch = 50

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

func lockPrunedTemplate(ctx context.Context, q *sqlc.Queries, row sqlc.ListPrunedSandboxTemplatesRow) (sqlc.TargetSandboxConfig, error) {
	cfg, err := lockTemplateConfiguration(ctx, q, sandbox.Target{
		ID: row.TargetID, TenantID: row.TenantID, Driver: row.Driver, ConfigurationRevision: row.ConfigurationRevision,
	})
	if err != nil {
		return sqlc.TargetSandboxConfig{}, err
	}
	_, err = q.LockPrunedSandboxTemplate(ctx, sqlc.LockPrunedSandboxTemplateParams{
		TenantID: row.TenantID, TargetID: row.TargetID, Name: row.Name, TemplateVersion: row.TemplateVersion,
	})
	return cfg, err
}

func (s *TargetService) removeRegisteredTemplate(ctx context.Context, cfg sqlc.TargetSandboxConfig, row sqlc.ListPrunedSandboxTemplatesRow) error {
	t, err := s.openSandboxTarget(cfg)
	if err != nil {
		return err
	}
	if row.ResourceID == "" || len(row.ResourceScope) == 0 || !bytes.Equal(row.ResourceScope, s.templateScope(t, row.Name, row.Image)) {
		return sandbox.ErrTemplateIdentity
	}
	driver, _ := s.sandboxDriver(t.Driver)
	rm, ok := driver.(sandbox.TemplateRemover)
	if !ok {
		return errors.New("the sandbox driver does not support template cleanup")
	}
	tpl := sandbox.Template{
		Name: row.Name, Image: row.Image, CPUCount: int64(row.CpuCount), MemoryMB: int64(row.MemoryMb),
		ResourceID: row.ResourceID, BuildID: row.BuildID, ResourceAccount: row.ResourceAccount,
		ConfigurationChanged: templateCredentialChanged(cfg, row.RegisteredRevision),
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	return sandbox.RedactError(rm.RemoveTemplate(cctx, t, tpl), t.APIKey)
}

func (s *TargetService) removeSandboxTemplate(ctx context.Context, row sqlc.ListPrunedSandboxTemplatesRow) error {
	scope := store.Scope{TenantID: row.TenantID}
	var cfg sqlc.TargetSandboxConfig
	err := s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		var err error
		cfg, err = lockPrunedTemplate(ctx, q, row)
		return err
	})
	if err != nil {
		return err
	}
	cause := s.removeRegisteredTemplate(ctx, cfg, row)
	err = s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		if _, err := lockPrunedTemplate(ctx, q, row); err != nil {
			return err
		}
		entry := audit.Entry{
			TenantID: row.TenantID, Action: "removeSandboxTemplate", ResourceType: "target", ResourceID: row.TargetID,
			Params: map[string]any{"template": row.Name, "image": row.Image, "removed_on_platform": cause == nil},
		}
		if cause != nil {
			entry.Result = audit.ResultFailure
			msg := "cleanup: " + cause.Error()
			if errors.Is(cause, sandbox.ErrTemplateInUse) {
				msg = "cleanup: still used by sandboxes on the platform; retrying later"
			}
			if err := q.MarkSandboxTemplateCleanupFailed(ctx, sqlc.MarkSandboxTemplateCleanupFailedParams{
				TenantID: row.TenantID, TargetID: row.TargetID, Name: row.Name, Error: truncate(msg, 2000),
			}); err != nil {
				return err
			}
		} else {
			n, err := q.DeleteSandboxTemplate(ctx, sqlc.DeleteSandboxTemplateParams{TenantID: row.TenantID, TargetID: row.TargetID, Name: row.Name})
			if err != nil || n == 0 {
				return err
			}
		}
		return s.audit.Record(ctx, q, entry)
	})
	return errors.Join(cause, err)
}
