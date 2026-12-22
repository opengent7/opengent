package service

import (
	"bytes"
	"cmp"
	"context"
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
	s.sandboxDrivers = drivers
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
	Capabilities           provider.Capabilities
	Limits                 provider.ResourceLimits
	EgressModes            []string
	EgressPending          int64
	Settings               domain.SandboxTargetSettings
	DriverOffered          bool
}

type SandboxDriverView struct {
	Driver       string
	DisplayName  string
	Hosting      []string
	Capabilities provider.Capabilities
	Limits       provider.ResourceLimits
	EgressModes  []string
}

func (s *TargetService) driverDescriptor(driver string) (domain.SandboxDriverDescriptor, bool) {
	if dp, ok := s.sandboxDrivers[driver].(sandbox.DescriptorProvider); ok {
		return dp.Descriptor(), true
	}
	return domain.LookupSandboxDriverDescriptor(driver)
}

func (s *TargetService) driverCapabilities(driver string, t sandbox.Target) provider.Capabilities {
	caps := sandbox.CapabilitiesFor(s.sandboxDriverFor(driver), t)
	if desc, ok := s.driverDescriptor(driver); ok {
		caps.Ephemeral = caps.Ephemeral || desc.SupportsEphemeral
		caps.Fork = caps.Fork || desc.SupportsFork
		caps.WarmPool = caps.WarmPool || desc.SupportsWarmPool
		caps.Exec = caps.Exec || desc.SupportsExec
		caps.PortPreview = caps.PortPreview || desc.SupportsPortPreview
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
	if d, ok := s.sandboxDrivers[driver].(sandbox.Driver); ok {
		return d
	}
	if d, ok := s.sandboxDrivers[driver]; ok {
		return capsOnly{d}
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
	return s.driverCapabilities(cfg.Driver, sandboxConfigTarget(cfg, "")), true, nil
}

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
	return domain.WakeKind(s.driverCapabilities(cfg.Driver, sandboxConfigTarget(cfg, ""))), nil
}

func sandboxConfigTarget(cfg sqlc.TargetSandboxConfig, apiKey string) sandbox.Target {
	return sandbox.Target{
		ID: cfg.TargetID, TenantID: cfg.TenantID, Driver: cfg.Driver, Hosting: cfg.Hosting, Endpoint: cfg.Endpoint, APIKey: apiKey,
		Options: sandboxOptions(cfg.Options), SandboxURL: cfg.SandboxUrl, ClusterEgress: cfg.EgressPolicy == domain.SandboxEgressCluster,
		EgressMode: cfg.EgressMode, Settings: sandbox.SettingsFrom(domain.ParseSandboxTargetSettings(cfg.Settings)),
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
			desc, _ := s.driverDescriptor(name)
			hostingsSrc := desc.Hostings
			if len(hostingsSrc) == 0 {
				hostingsSrc = domain.SandboxHostings(name)
			}
			var hostings []string
			for _, h := range hostingsSrc {
				if h != domain.SandboxSaaS || saas {
					hostings = append(hostings, h)
				}
			}
			d, t := s.sandboxDriverFor(name), sandbox.Target{Driver: name}
			out = append(out, SandboxDriverView{
				Driver:       name,
				DisplayName:  desc.DisplayName,
				Hosting:      hostings,
				Capabilities: s.driverCapabilities(name, t),
				Limits:       sandbox.LimitsFor(d, t, nil),
				EgressModes:  s.egressModes(name),
			})
		}
		return nil
	})
	return out, err
}

func (s *TargetService) verifySandboxCreationPolicy(ctx context.Context, q *sqlc.Queries, sc tenantScope, in domain.SandboxTarget) error {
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
	return checkPlatformEntryChoice(ctx, q, sc.tenantID, "", in.PlatformEntry)
}

func syntheticSandboxConfig(tenantID string, in domain.SandboxTarget) (sqlc.TargetSandboxConfig, error) {
	opts := in.Options
	if opts == nil {
		opts = map[string]string{}
	}
	optsJSON, err := json.Marshal(opts)
	if err != nil {
		return sqlc.TargetSandboxConfig{}, err
	}
	settingsJSON, err := json.Marshal(in.ResolvedSettings())
	if err != nil {
		return sqlc.TargetSandboxConfig{}, err
	}
	return sqlc.TargetSandboxConfig{
		TenantID: tenantID, Driver: in.Driver, Hosting: in.Hosting, Endpoint: in.Endpoint,
		Region: in.Region, DataProcessor: in.DataProcessor, MaxConcurrency: in.MaxConcurrency,
		SandboxUrl: in.SandboxURL, EgressPolicy: cmp.Or(in.EgressPolicy, domain.SandboxEgressSandbox),
		EgressMode:    domain.SandboxEgressModeTunnel,
		PlatformEntry: cmp.Or(in.PlatformEntry, domain.PlatformEntryDirect),
		Options:       optsJSON, Settings: settingsJSON,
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
		synth, err = syntheticSandboxConfig(sc.tenantID, cfg)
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
			"platform_entry": cmp.Or(cfg.PlatformEntry, domain.PlatformEntryDirect),
			"check_ok":       res.OK(), "reachable": res.Reachable, "authorized": res.Authorized,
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
		body, err := json.Marshal(in.ResolvedSettings())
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
	return s.validateSandboxConfig(in, true)
}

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
}

func addressingOptionsChanged(prev, next map[string]string) bool {
	for _, k := range []string{"team_id", "project_id", "region"} {
		if prev[k] != next[k] {
			return true
		}
	}
	return false
}

type precheckedSandboxUpdate struct {
	origCfg sqlc.TargetSandboxConfig
	probed  bool
	raw     provider.SandboxCheck
}

func (s *TargetService) precheckSandboxUpdate(ctx context.Context, targetID string, in SandboxTargetUpdate) (*precheckedSandboxUpdate, error) {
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
		if len(cfg.CredentialEnc) == 0 || s.box == nil || !s.box.Configured() {
			return nil
		}
		nextDriver := cfg.Driver
		if in.Driver != nil {
			nextDriver = *in.Driver
		}
		nextHosting := cfg.Hosting
		if in.Hosting != nil {
			nextHosting = *in.Hosting
		}
		nextEndpoint := cfg.Endpoint
		if in.Endpoint != nil {
			nextEndpoint = strings.TrimSpace(*in.Endpoint)
		}
		nextSandboxURL := cfg.SandboxUrl
		if in.SandboxURL != nil {
			nextSandboxURL = strings.TrimSpace(*in.SandboxURL)
		}
		destChanged := nextDriver != cfg.Driver || nextHosting != cfg.Hosting || nextEndpoint != cfg.Endpoint || nextSandboxURL != cfg.SandboxUrl
		prevOpts := sandboxOptions(cfg.Options)
		nextOpts := prevOpts
		if in.Options != nil {
			nextOpts = in.Options
		}
		if destChanged || maps.Equal(prevOpts, nextOpts) {
			return nil
		}
		if addressingOptionsChanged(prevOpts, nextOpts) {
			n, err := q.CountTargetLiveInstances(ctx, sqlc.CountTargetLiveInstancesParams{TenantID: t.TenantID, TargetID: text(t.ID)})
			if err != nil {
				return err
			}
			if n > 0 {
				return errs.New(errs.CodeInvalidState, "cannot change sandbox driver, hosting, endpoint, or addressing options while the target still has instances").
					WithDetails(map[string]any{"reason": "target_has_instances", "instances": n})
			}
		}
		if err := domain.ValidateSandboxOptions(nextDriver, nextOpts); err != nil {
			return invalidArgument("sandbox.options", err)
		}
		if v := nextOpts[domain.SandboxOptionSessionCap]; v != "" {
			if c, _ := domain.ParseSandboxSessionCap(v); c > 0 && c <= s.sessionWindow {
				return invalidArgument("sandbox.options", fmt.Errorf("%w: option %s must be 0 (no cap) or longer than the planned restart window %s",
					domain.ErrInvalidSandboxOptions, domain.SandboxOptionSessionCap, s.sessionWindow))
			}
		}
		optsJSON, err := json.Marshal(nextOpts)
		if err != nil {
			return err
		}
		key, err = s.box.Open(cfg.CredentialEnc, sandboxCredentialPurpose(sc.tenantID, t.ID))
		if err != nil {
			return fmt.Errorf("decrypt sandbox credential of %s: %w", t.ID, err)
		}
		probeCfg = cfg
		probeCfg.Options = optsJSON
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
		bytes.Equal(orig.Settings, cur.Settings)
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
	} else if driverChanged && !domain.SandboxUsesTrafficURL(nextDriver) {
		nextSandboxURL = ""
	}

	nextEgressPolicy := cfg.EgressPolicy
	if in.EgressPolicy != nil {
		nextEgressPolicy = *in.EgressPolicy
	} else if driverChanged {
		if desc, ok := s.driverDescriptor(nextDriver); !ok || !desc.AllowsClusterEgress {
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

	needsAck := nextHosting == domain.SandboxSaaS &&
		(cfg.Hosting != domain.SandboxSaaS || driverChanged || nextRegion != cfg.Region || nextDataProcessor != cfg.DataProcessor)
	acknowledged := !needsAck || in.AcknowledgeDataProcessing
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

	destChanged := driverChanged || hostingChanged || nextEndpoint != cfg.Endpoint || nextSandboxURL != cfg.SandboxUrl
	if destChanged || addressingOptionsChanged(prevOpts, nextOpts) {
		n, err := q.CountTargetLiveInstances(ctx, sqlc.CountTargetLiveInstancesParams{TenantID: t.TenantID, TargetID: text(t.ID)})
		if err != nil {
			return false, err
		}
		if n > 0 {
			return false, errs.New(errs.CodeInvalidState, "cannot change sandbox driver, hosting, endpoint, or addressing options while the target still has instances").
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
		sbAudit["options"] = nextOpts
	}

	prepareTemplate := false
	if destChanged {
		if len(updated.CredentialEnc) > 0 || updated.KeyLast4 != "" || updated.Healthy || updated.CheckedAt.Valid {
			if _, err := q.SetTargetSandboxCredential(ctx, sqlc.SetTargetSandboxCredentialParams{
				TenantID: sc.tenantID, TargetID: t.ID, CredentialEnc: nil, KeyLast4: "",
				CheckResult: []byte("{}"), CheckedAt: pgtype.Timestamptz{}, Healthy: false,
			}); err != nil {
				return false, err
			}
			sbAudit["credential_cleared"] = true
		}
	} else if !maps.Equal(prevOpts, nextOpts) && len(updated.CredentialEnc) > 0 && s.box != nil && s.box.Configured() {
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

	if len(sbAudit) > 0 {
		changed["sandbox"] = sbAudit
	}
	return prepareTemplate, nil
}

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
	s.applySandboxView(v, cfg, running, templates, other, pending, editable, selectable, offering)
	return nil
}

func (s *TargetService) applySandboxView(
	v *TargetView,
	cfg sqlc.TargetSandboxConfig,
	running int64,
	templates []sqlc.SandboxTemplate,
	other int64,
	pending int64,
	editable bool,
	selectable bool,
	offering domain.SandboxDriverSettings,
) {
	d, st := s.sandboxDriverFor(cfg.Driver), sandboxConfigTarget(cfg, "")
	sv := &SandboxTargetView{
		PlatformEntryEditable: editable, RelaySelectable: selectable,
		Driver: cfg.Driver, Hosting: cfg.Hosting, Endpoint: cfg.Endpoint, Region: cfg.Region, DataProcessor: cfg.DataProcessor,
		MaxConcurrency: cfg.MaxConcurrency, KeyLast4: cfg.KeyLast4, SandboxURL: cfg.SandboxUrl, EgressPolicy: cfg.EgressPolicy,
		EgressMode: cfg.EgressMode, PlatformEntry: cfg.PlatformEntry, PlatformEntryMigration: cfg.PlatformEntryMigration,
		RunningInstances: running, Templates: newSandboxTemplateViews(templates), RelayAvailable: s.install.RelayAvailable(),
		InstancesOnOtherEntry: other, Options: st.Options, Capabilities: s.driverCapabilities(cfg.Driver, st),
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
	v.Status = domain.SandboxTargetStatus(len(cfg.CredentialEnc) > 0 || cfg.KeyLast4 != "", cfg.Healthy)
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

func (s *TargetService) checkSandbox(ctx context.Context, cfg sqlc.TargetSandboxConfig, apiKey string) provider.SandboxCheck {
	d, ok := s.sandboxDrivers[cfg.Driver]
	if !ok {
		return provider.SandboxCheck{Error: "driver " + cfg.Driver + " is not available on this platform", CheckedAt: s.clock.Now()}
	}
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	res := d.Check(cctx, sandboxConfigTarget(cfg, apiKey))
	res.CheckedAt = s.clock.Now()
	res.Warnings = append(res.Warnings, s.entryWarnings(cctx, cfg)...)
	return res
}

func (s *TargetService) SetSandboxCredential(ctx context.Context, targetID, apiKey string) (*SandboxCredentialView, error) {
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
		if cur.Driver != cfg.Driver || cur.Hosting != cfg.Hosting || cur.Endpoint != cfg.Endpoint ||
			cur.SandboxUrl != cfg.SandboxUrl || cur.PlatformEntry != cfg.PlatformEntry || !bytes.Equal(cur.Options, cfg.Options) {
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
			Params: map[string]any{"driver": cur.Driver, "check_ok": res.OK()},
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
		return nil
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
	imageRef  string
	cpuMillis int64
	memBytes  int64
	diskBytes int64
}

var (
	sandboxPrepareFlightMu sync.Mutex
	sandboxPrepareInFlight = map[sandboxPrepareKey]struct{}{}
)

func (s *TargetService) acquireSandboxPrepareFlight(tenantID, targetID, imageRef string, res provider.Resources) (func(), bool) {
	key := sandboxPrepareKey{
		svc:       s,
		tenantID:  tenantID,
		targetID:  targetID,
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
	release, acquired := s.acquireSandboxPrepareFlight(t.TenantID, t.ID, image, res)
	if !acquired {
		return nil
	}
	defer release()
	return p.Prepare(ctx, t, image, res)
}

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

func (s *TargetService) PrepareDefaultRuntimeTemplates(ctx context.Context, rv sqlc.RuntimeVersion) {
	if !s.canPrepareDefaultRuntime(rv) {
		return
	}
	bgCtx := context.WithoutCancel(ctx)
	go func() {
		s.prepareDefaultRuntimeTemplates(bgCtx, rv)
	}()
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
			offering = domain.ParseSandboxDriverSettings(rawSettings)
		}
		if !s.hasOfferedTemplatePreparer(offering) {
			return nil
		}
		rows, err := q.ListPlatformTargetHealthRows(ctx)
		if err != nil {
			return fmt.Errorf("list platform target health rows: %w", err)
		}
		targetsByTenant = make(map[string][]string)
		for _, row := range rows {
			if row.Type != "sandbox" || !row.HasSandboxCfg || row.TenantID == "" || row.TenantID == ids.PoolTenant {
				continue
			}
			if domain.SandboxTargetStatus(row.SandboxKeyLast4 != "", row.SandboxHealthy) != domain.TargetReady {
				continue
			}
			targetsByTenant[row.TenantID] = append(targetsByTenant[row.TenantID], row.ID)
		}
		if len(targetsByTenant) == 0 {
			return nil
		}
		tenantIDs := make([]string, 0, len(targetsByTenant))
		for tenantID := range targetsByTenant {
			tenantIDs = append(tenantIDs, tenantID)
		}
		slices.Sort(tenantIDs)
		activeSet := make(map[string]struct{}, len(tenantIDs))
		for start := 0; start < len(tenantIDs); start += sandboxPublishTenantBatch {
			end := min(start+sandboxPublishTenantBatch, len(tenantIDs))
			batch := tenantIDs[start:end]
			tenants, err := q.ListTenants(ctx, sqlc.ListTenantsParams{
				Status:    text(domain.TenantActive),
				Ids:       batch,
				PageLimit: sandboxPublishTenantBatch,
			})
			if err != nil {
				return fmt.Errorf("list active tenants for sandbox template preparation: %w", err)
			}
			for _, tn := range tenants {
				if tn.Status == domain.TenantActive {
					activeSet[tn.ID] = struct{}{}
				}
			}
		}
		for _, tenantID := range tenantIDs {
			if _, ok := activeSet[tenantID]; ok {
				slices.Sort(targetsByTenant[tenantID])
				targetsByTenant[tenantID] = slices.Compact(targetsByTenant[tenantID])
				activeTenants = append(activeTenants, tenantID)
			}
		}
		return nil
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
			offering = domain.ParseSandboxDriverSettings(rawSettings)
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
		p, ok := s.sandboxDrivers[got.Driver].(sandbox.TemplatePreparer)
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

	release, acquired := s.acquireSandboxPrepareFlight(cfg.TenantID, cfg.TargetID, rv.ImageRef, res)
	if !acquired {
		return false
	}
	defer release()
	if budget != nil && budget.Add(-1) < 0 {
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
	out := sandboxConfigTarget(cfg, string(key))
	clear(key)
	return out, nil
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
