package service

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/egress"
	"github.com/opengent7/opengent/server/internal/i18n"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

const (
	PlatformEgressTightenDeadline = 60 * time.Second
	PlatformEgressRetryInterval   = 10 * time.Second
	platformEgressCallTimeout     = 20 * time.Second
	platformEgressLeaseTTL        = platformEgressCallTimeout + 15*time.Second
)

const (
	WarningEgressPolicyFallback   = "egress_policy_fallback"
	WarningEgressPolicyUnenforced = "egress_policy_unenforced"
)

var errPlatformEgressLeaseLost = errors.New("platform egress sync lease lost")

func newPlatformEgressLeaseOwner() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return "egl_" + hex.EncodeToString(b[:])
}

type PlatformEgressDriver interface {
	EgressSpecOf(driver string) (provider.EgressSpec, bool)
	ApplyEgress(ctx context.Context, inst provider.Instance, policy provider.NativeEgress) error
}

func (s *EgressService) SetPlatformEgress(d PlatformEgressDriver, addrs func(entry string) (PlatformAddrs, error)) {
	s.platformDriver, s.platformAddrs = d, addrs
}

func (a PlatformAddrs) List() []string {
	var out []string
	for _, v := range []string{a.Enroll, a.Hub, a.Credential} {
		if v != "" && !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return out
}

func (s *EgressService) instanceEgressRules(ctx context.Context, q *sqlc.Queries, tenantID, projectID string, now time.Time) ([]egress.Rule, error) {
	projects := []string{}
	if projectID != "" {
		projects = append(projects, projectID)
	}
	rows, err := q.ListEgressRulesForProjects(ctx, sqlc.ListEgressRulesForProjectsParams{TenantID: tenantID, ProjectIds: projects})
	if err != nil {
		return nil, err
	}
	presets, err := s.presetDomains(ctx, q, tenantID)
	if err != nil {
		return nil, err
	}
	var domains []string
	for _, p := range presets {
		if p.Enabled {
			domains = append(domains, p.Domains...)
		}
	}
	var rules []domain.EgressRule
	for _, r := range rows {
		if !r.ProjectID.Valid || r.ProjectID.String == projectID {
			rules = append(rules, ruleFromRow(r))
		}
	}
	return domain.BuildEgressPolicy(rules, domains, now).Rules, nil
}

type PlatformEgressTranslation struct {
	Spec      provider.EgressSpec
	Supported bool
	Policy    provider.NativeEgress
	Losses    []domain.EgressLoss
	Err       error
}

func (s *EgressService) TranslateForTarget(ctx context.Context, q *sqlc.Queries, tenantID, projectID, driver, entry string) (PlatformEgressTranslation, error) {
	var out PlatformEgressTranslation
	if s.platformDriver == nil {
		return out, nil
	}
	spec, ok := s.platformDriver.EgressSpecOf(driver)
	if !ok {
		return out, nil
	}
	out.Spec, out.Supported = spec, true
	addrs, err := s.platformAddrList(entry)
	if err != nil {
		return out, err
	}
	rules, err := s.instanceEgressRules(ctx, q, tenantID, projectID, s.clock.Now())
	if err != nil {
		return out, err
	}
	out.Policy, out.Losses, out.Err = domain.TranslatePlatformEgress(rules, addrs, spec)
	return out, nil
}

func (s *EgressService) platformAddrList(entry string) ([]string, error) {
	if s.platformAddrs == nil {
		return nil, nil
	}
	a, err := s.platformAddrs(entry)
	if err != nil {
		return nil, err
	}
	return a.List(), nil
}

func (s *EgressService) PlatformEgressFor(ctx context.Context, inst provider.Instance, t sandbox.Target, spec provider.EgressSpec, addrs []string) (*provider.NativeEgress, error) {
	if t.EgressMode != domain.SandboxEgressModePlatform {
		var found bool
		params := sqlc.GetInstancePlatformEgressParams{TenantID: inst.TenantID, InstanceID: inst.ID}
		if err := withScopeReadBatch(ctx, s.store, store.Scope{TenantID: inst.TenantID, ReadOnly: true}, func(q *sqlc.Queries) error {
			_, err := q.GetInstancePlatformEgress(ctx, params)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			found = true
			return nil
		}); err != nil {
			return nil, fmt.Errorf("platform egress policy for %s: %w", inst.ID, err)
		}
		if !found {
			return nil, nil
		}
		m := domain.MinimalPlatformEgress(addrs, spec)
		return &m, nil
	}
	var out *provider.NativeEgress
	err := s.store.WithScope(ctx, store.Scope{TenantID: inst.TenantID}, func(q *sqlc.Queries) error {
		rules, err := s.instanceEgressRules(ctx, q, inst.TenantID, inst.ProjectID, s.clock.Now())
		if err != nil {
			return err
		}
		pol, _, err := domain.TranslatePlatformEgress(rules, addrs, spec)
		if err != nil {
			return err
		}
		out = &pol
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("platform egress policy for %s: %w", inst.ID, err)
	}
	return out, nil
}

func (s *EgressService) RecordPlatformEgress(ctx context.Context, inst provider.Instance, t sandbox.Target, pol provider.NativeEgress) error {
	if err := s.store.WithScope(ctx, store.Scope{TenantID: inst.TenantID}, func(q *sqlc.Queries) error {
		return s.recordApplied(ctx, q, inst, t.EgressMode, pol)
	}); err != nil {
		return fmt.Errorf("record platform egress policy for %s: %w", inst.ID, err)
	}
	return nil
}

func (s *EgressService) recordApplied(ctx context.Context, q *sqlc.Queries, inst provider.Instance, mode string, pol provider.NativeEgress) error {
	if err := q.ClearInstanceEgressWarning(ctx, sqlc.ClearInstanceEgressWarningParams{TenantID: inst.TenantID, ID: inst.ID}); err != nil {
		return err
	}
	if mode != domain.SandboxEgressModePlatform && pol.Minimal {
		return q.DeleteInstancePlatformEgress(ctx, sqlc.DeleteInstancePlatformEgressParams{TenantID: inst.TenantID, InstanceID: inst.ID})
	}
	raw, err := json.Marshal(pol)
	if err != nil {
		return err
	}
	return q.RecordInstancePlatformEgressApplied(ctx, sqlc.RecordInstancePlatformEgressAppliedParams{
		InstanceID: inst.ID, TenantID: inst.TenantID, ProjectID: inst.ProjectID, TargetID: inst.TargetID,
		AppliedPolicy: raw, AppliedDigest: pol.Digest(), AppliedAt: ts(s.clock.Now()),
	})
}

func (s *EgressService) recordAppliedFenced(ctx context.Context, q *sqlc.Queries, inst provider.Instance, mode string, pol provider.NativeEgress, leaseOwner string, leaseVersion int64) (bool, error) {
	if mode != domain.SandboxEgressModePlatform && pol.Minimal {
		n, err := q.DeleteInstancePlatformEgressFenced(ctx, sqlc.DeleteInstancePlatformEgressFencedParams{
			TenantID: inst.TenantID, InstanceID: inst.ID, LeaseOwner: text(leaseOwner), LeaseVersion: leaseVersion,
		})
		if err != nil || n == 0 {
			return false, err
		}
		if err := q.ClearInstanceEgressWarning(ctx, sqlc.ClearInstanceEgressWarningParams{TenantID: inst.TenantID, ID: inst.ID}); err != nil {
			return false, err
		}
		return true, nil
	}
	raw, err := json.Marshal(pol)
	if err != nil {
		return false, err
	}
	n, err := q.RecordInstancePlatformEgressAppliedFenced(ctx, sqlc.RecordInstancePlatformEgressAppliedFencedParams{
		InstanceID: inst.ID, TenantID: inst.TenantID, TargetID: inst.TargetID,
		AppliedPolicy: raw, AppliedDigest: pol.Digest(), AppliedAt: ts(s.clock.Now()),
		LeaseOwner: text(leaseOwner), LeaseVersion: leaseVersion,
	})
	if err != nil || n == 0 {
		return false, err
	}
	if err := q.ClearInstanceEgressWarning(ctx, sqlc.ClearInstanceEgressWarningParams{TenantID: inst.TenantID, ID: inst.ID}); err != nil {
		return false, err
	}
	return true, nil
}

func (s *EgressService) invalidateOnLeaseLoss(ctx context.Context, inst provider.Instance, digest string, now time.Time, reason string) error {
	ictx, icancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer icancel()
	return s.withTenant(ictx, inst.TenantID, func(q *sqlc.Queries) error {
		return q.InvalidateInstancePlatformEgressOnLeaseLoss(ictx, sqlc.InvalidateInstancePlatformEgressOnLeaseLossParams{
			TenantID: inst.TenantID, InstanceID: inst.ID, TargetID: inst.TargetID,
			PendingDigest: digest, Now: ts(now), LastError: truncate(reason, 1000),
		})
	})
}

func (s *EgressService) instanceEgressRulesReadBatch(ctx context.Context, tenantID, projectID string, now time.Time) ([]egress.Rule, error) {
	projects := []string{}
	if projectID != "" {
		projects = append(projects, projectID)
	}
	var (
		rows            []sqlc.EgressRule
		settings        []sqlc.EgressPresetSetting
		modelProviders  []sqlc.ListModelProviderEndpointsRow
		overrides       []sqlc.RuntimeCliOverride
		rawPkgSettings  []byte
		rawTenantPolicy []byte
		agents          []sqlc.AgentDefinition
		tenantAgents    []sqlc.TenantAgent
		versions        []sqlc.AgentVersion
		tenantProviders []sqlc.TenantProvider
		runtimes        []sqlc.ListEgressPackageRuntimesRow
		targets         []sqlc.ListEgressPackageTargetsRow
	)
	if err := withScopeReadBatch(ctx, s.store, store.Scope{TenantID: tenantID, ReadOnly: true},
		func(q *sqlc.Queries) error {
			var qerr error
			rows, qerr = q.ListEgressRulesForProjects(ctx, sqlc.ListEgressRulesForProjectsParams{TenantID: tenantID, ProjectIds: projects})
			return qerr
		},
		func(q *sqlc.Queries) error {
			var qerr error
			settings, qerr = q.ListEgressPresetSettings(ctx, tenantID)
			return qerr
		},
		func(q *sqlc.Queries) error {
			var qerr error
			modelProviders, qerr = q.ListModelProviderEndpoints(ctx, tenantID)
			return qerr
		},
		func(q *sqlc.Queries) error {
			var qerr error
			overrides, qerr = q.ListRuntimeCLIOverrides(ctx)
			if qerr != nil {
				return qerr
			}
			if overrides == nil {
				overrides = []sqlc.RuntimeCliOverride{}
			}
			return nil
		},
		func(q *sqlc.Queries) error {
			var qerr error
			rawPkgSettings, qerr = q.GetAgentPackageSettings(ctx)
			return qerr
		},
		func(q *sqlc.Queries) error {
			var qerr error
			rawTenantPolicy, qerr = q.GetTenantAgentPackagePolicy(ctx, tenantID)
			return qerr
		},
		func(q *sqlc.Queries) error {
			var qerr error
			agents, qerr = q.ListAgentDefinitions(ctx)
			return qerr
		},
		func(q *sqlc.Queries) error {
			var qerr error
			tenantAgents, qerr = q.ListTenantAgents(ctx, tenantID)
			return qerr
		},
		func(q *sqlc.Queries) error {
			var qerr error
			versions, qerr = q.ListAllAgentVersions(ctx)
			return qerr
		},
		func(q *sqlc.Queries) error {
			var qerr error
			tenantProviders, qerr = q.ListTenantProviders(ctx, tenantID)
			return qerr
		},
		func(q *sqlc.Queries) error {
			var qerr error
			runtimes, qerr = q.ListEgressPackageRuntimes(ctx, tenantID)
			return qerr
		},
		func(q *sqlc.Queries) error {
			var qerr error
			targets, qerr = q.ListEgressPackageTargets(ctx, tenantID)
			return qerr
		},
	); err != nil {
		return nil, err
	}
	enabled := make(map[string]bool, len(settings))
	for _, st := range settings {
		enabled[st.Preset] = st.Enabled
	}
	var domains []string
	for _, preset := range domain.EgressPresets {
		isEnabled := true
		if e, ok := enabled[preset.Key]; ok {
			isEnabled = e
		}
		if !isEnabled {
			continue
		}
		presetDomains := slices.Clone(preset.Domains)
		if preset.Key == domain.PresetModelProviders {
			for _, provider := range modelProviders {
				if !domain.ModelProviderReachedDirectly(provider.CredentialMode, s.substitution) {
					continue
				}
				if d := domain.ModelProviderDomain(provider.Type, provider.BaseUrl); d != "" && !slices.Contains(presetDomains, d) {
					presetDomains = append(presetDomains, d)
				}
			}
		}
		if preset.Key == domain.PresetAgentPackages {
			pkgSettings, err := domain.ParseAgentPackageSettings(rawPkgSettings)
			if err != nil {
				return nil, err
			}
			tenantPolicy, err := domain.ParseTenantAgentPackagePolicy(rawTenantPolicy)
			if err != nil {
				return nil, err
			}
			registry := s.npmRegistry
			if registry == "" {
				registry = DefaultNPMRegistry
			}
			managed := domain.EffectiveAgentCLISource(pkgSettings, tenantPolicy) == domain.AgentCLISourceManaged
			catalog := buildAgentDeliveryCatalog(agents, tenantAgents, versions, overrides)
			hosts, err := deliveryPackageDomainsFromData(registry, overrides, catalog, managed, tenantProviders, runtimes, targets)
			if err != nil {
				return nil, err
			}
			for _, host := range hosts {
				if !slices.Contains(presetDomains, host) {
					presetDomains = append(presetDomains, host)
				}
			}
		}
		domains = append(domains, presetDomains...)
	}
	var rules []domain.EgressRule
	for _, r := range rows {
		if !r.ProjectID.Valid || r.ProjectID.String == projectID {
			rules = append(rules, ruleFromRow(r))
		}
	}
	return domain.BuildEgressPolicy(rules, domains, now).Rules, nil
}

func desiredPlatformEgress(mode string, rules []egress.Rule, addrs []string, spec provider.EgressSpec) (provider.NativeEgress, string, error) {
	desired := domain.MinimalPlatformEgress(addrs, spec)
	var translateErr error
	if mode == domain.SandboxEgressModePlatform {
		pol, _, terr := domain.TranslatePlatformEgress(rules, addrs, spec)
		if terr == nil {
			desired = pol
		} else {
			translateErr = terr
		}
	}
	return desired, desired.Digest(), translateErr
}

func (s *EgressService) filterPlatformEgressRows(ctx context.Context, rows []sqlc.ListPlatformEgressInstancesRow, now time.Time, cache *egressSweepCache) []sqlc.ListPlatformEgressInstancesRow {
	if len(rows) == 0 {
		return nil
	}
	type rowCheck struct {
		candidate bool
		spec      provider.EgressSpec
		addrs     []string
	}
	checks := make([]rowCheck, len(rows))
	addrCache := map[string][]string{}
	addrErrCache := map[string]bool{}
	specCache := map[string]provider.EgressSpec{}
	specMissCache := map[string]bool{}
	tenantProjects := map[string][]string{}
	tenantProjectSet := map[string]map[string]struct{}{}
	candidates := 0

	for i, r := range rows {
		if r.EgressMode != domain.SandboxEgressModePlatform || !r.HasState || r.AppliedDigest == "" || r.PendingDigest != "" || r.Driver == "" {
			continue
		}
		spec, ok := specCache[r.Driver]
		if !ok {
			if specMissCache[r.Driver] {
				continue
			}
			spec, ok = s.platformDriver.EgressSpecOf(r.Driver)
			if !ok {
				specMissCache[r.Driver] = true
				continue
			}
			specCache[r.Driver] = spec
		}
		addrs, ok := addrCache[r.PlatformEntry]
		if !ok {
			if addrErrCache[r.PlatformEntry] {
				continue
			}
			var err error
			addrs, err = s.platformAddrList(r.PlatformEntry)
			if err != nil {
				addrErrCache[r.PlatformEntry] = true
				continue
			}
			addrCache[r.PlatformEntry] = addrs
		}
		checks[i] = rowCheck{candidate: true, spec: spec, addrs: addrs}
		candidates++
		set := tenantProjectSet[r.TenantID]
		if set == nil {
			set = map[string]struct{}{}
			tenantProjectSet[r.TenantID] = set
		}
		if _, exists := set[r.ProjectID]; !exists {
			set[r.ProjectID] = struct{}{}
			tenantProjects[r.TenantID] = append(tenantProjects[r.TenantID], r.ProjectID)
		}
	}
	if candidates == 0 {
		return rows
	}
	if cache == nil {
		cache = newEgressSweepCache(s, now)
	}
	cache.preloadTenants(ctx, tenantProjects)

	type digestKey struct {
		tenantID      string
		projectID     string
		driver        string
		platformEntry string
	}
	type digestResult struct {
		digest string
		ok     bool
	}
	digests := make(map[digestKey]digestResult, len(tenantProjects))
	out := make([]sqlc.ListPlatformEgressInstancesRow, 0, len(rows)-candidates)
	for i, r := range rows {
		if !checks[i].candidate {
			out = append(out, r)
			continue
		}
		key := digestKey{
			tenantID:      r.TenantID,
			projectID:     r.ProjectID,
			driver:        r.Driver,
			platformEntry: r.PlatformEntry,
		}
		res, cached := digests[key]
		if !cached {
			rules, err := cache.platformEgressRules(r.TenantID, r.ProjectID)
			if err == nil {
				_, dig, translateErr := desiredPlatformEgress(r.EgressMode, rules, checks[i].addrs, checks[i].spec)
				if translateErr == nil {
					res = digestResult{digest: dig, ok: true}
				}
			}
			digests[key] = res
		}
		if res.ok && r.AppliedDigest == res.digest {
			continue
		}
		out = append(out, r)
	}
	return out
}

func (s *EgressService) SyncEgressRetry(ctx context.Context, now time.Time) (time.Duration, error) {
	cache := newEgressSweepCache(s, now)
	err := s.syncEgress(ctx, now, cache)
	retry, perr := s.syncPlatformEgressWithCache(ctx, now, cache)
	var retryAfter time.Duration
	if retry {
		retryAfter = PlatformEgressRetryInterval
	}
	return retryAfter, errors.Join(err, perr)
}

func (s *EgressService) SyncPlatformEgress(ctx context.Context, now time.Time) (time.Duration, error) {
	retry, err := s.syncPlatformEgressWithCache(ctx, now, nil)
	if retry {
		return PlatformEgressRetryInterval, err
	}
	return 0, err
}

func (s *EgressService) ListPlatformEgressTargets(ctx context.Context) ([]lifecycle.PlatformEgressTarget, error) {
	if s.platformDriver == nil {
		return nil, nil
	}
	var rows []sqlc.ListPlatformEgressInstancesRow
	if err := withScopeReadBatch(ctx, s.store, store.Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
		r, err := q.ListPlatformEgressInstances(ctx)
		if err != nil {
			return err
		}
		rows = r
		return nil
	}); err != nil {
		return nil, fmt.Errorf("list platform egress instances: %w", err)
	}
	if len(rows) == 0 {
		return []lifecycle.PlatformEgressTarget{}, nil
	}
	now := time.Now()
	if s.clock != nil {
		now = s.clock.Now()
	}
	rows = s.filterPlatformEgressRows(ctx, rows, now, nil)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	targets := make([]lifecycle.PlatformEgressTarget, 0, len(rows))
	for _, r := range rows {
		targets = append(targets, lifecycle.PlatformEgressTarget{TenantID: r.TenantID, InstanceID: r.ID})
	}
	return targets, nil
}

func (s *EgressService) SyncPlatformEgressInstance(ctx context.Context, tenantID, instanceID string, now time.Time, force bool) (time.Duration, error) {
	if s.platformDriver == nil {
		return 0, nil
	}
	var (
		row   sqlc.ListPlatformEgressInstancesRow
		found bool
	)
	var loadStep func(q *sqlc.Queries) error
	if force {
		params := sqlc.GetPlatformEgressInstanceForceParams{TenantID: tenantID, ID: instanceID}
		loadStep = func(q *sqlc.Queries) error {
			r, err := q.GetPlatformEgressInstanceForce(ctx, params)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			row = sqlc.ListPlatformEgressInstancesRow{
				ID: r.ID, TenantID: r.TenantID, ProjectID: r.ProjectID,
				TargetID: r.TargetID, PlatformEntry: r.PlatformEntry, EgressMode: r.EgressMode,
			}
			found = true
			return nil
		}
	} else {
		params := sqlc.GetPlatformEgressInstanceParams{TenantID: tenantID, ID: instanceID}
		loadStep = func(q *sqlc.Queries) error {
			r, err := q.GetPlatformEgressInstance(ctx, params)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			row = sqlc.ListPlatformEgressInstancesRow{
				ID: r.ID, TenantID: r.TenantID, ProjectID: r.ProjectID,
				TargetID: r.TargetID, PlatformEntry: r.PlatformEntry, EgressMode: r.EgressMode,
			}
			found = true
			return nil
		}
	}
	if err := withScopeReadBatch(ctx, s.store, store.Scope{TenantID: tenantID, ReadOnly: true}, loadStep); err != nil {
		return 0, fmt.Errorf("load platform egress instance %s: %w", instanceID, err)
	}
	if !found {
		return 0, nil
	}
	again, err := s.syncPlatformInstance(ctx, row, now, force)
	if err != nil {
		s.logger.WarnContext(ctx, "platform egress sync failed", "tenant_id", row.TenantID, "instance_id", row.ID, "error", err)
		return 0, err
	}
	if again {
		return PlatformEgressRetryInterval, nil
	}
	return 0, nil
}

func (s *EgressService) syncPlatformEgress(ctx context.Context, now time.Time) (bool, error) {
	return s.syncPlatformEgressWithCache(ctx, now, nil)
}

func (s *EgressService) syncPlatformEgressWithCache(ctx context.Context, now time.Time, cache *egressSweepCache) (bool, error) {
	if s.platformDriver == nil {
		return false, nil
	}
	var rows []sqlc.ListPlatformEgressInstancesRow
	if err := withScopeReadBatch(ctx, s.store, store.Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
		r, err := q.ListPlatformEgressInstances(ctx)
		if err != nil {
			return err
		}
		rows = r
		return nil
	}); err != nil {
		return false, fmt.Errorf("list platform egress instances: %w", err)
	}
	rows = s.filterPlatformEgressRows(ctx, rows, now, cache)
	if len(rows) == 0 {
		return false, nil
	}
	const maxPlatformSyncConcurrency = 8
	var (
		wg    sync.WaitGroup
		sem   = make(chan struct{}, maxPlatformSyncConcurrency)
		retry atomic.Bool
	)
loop:
	for _, r := range rows {
		if ctx.Err() != nil {
			break
		}
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			break loop
		}
		wg.Add(1)
		go func(row sqlc.ListPlatformEgressInstancesRow) {
			defer wg.Done()
			defer func() { <-sem }()
			again, err := s.syncPlatformInstance(ctx, row, now, false)
			if err != nil {
				s.logger.WarnContext(ctx, "platform egress sync failed", "tenant_id", row.TenantID, "instance_id", row.ID, "error", err)
			}
			if again {
				retry.Store(true)
			}
		}(r)
	}
	wg.Wait()
	return retry.Load(), nil
}

func (s *EgressService) syncPlatformInstance(ctx context.Context, r sqlc.ListPlatformEgressInstancesRow, now time.Time, force bool) (bool, error) {
	muAny, _ := s.platformSyncLocks.LoadOrStore(r.ID, &sync.Mutex{})
	mu := muAny.(*sync.Mutex)
	if !mu.TryLock() {
		return true, nil
	}
	defer mu.Unlock()

	inst := provider.Instance{ID: r.ID, TenantID: r.TenantID, ProjectID: r.ProjectID, TargetID: r.TargetID}
	leaseOwner := newPlatformEgressLeaseOwner()
	leaseNowFn := func() time.Time {
		t := s.clock.Now()
		if t.Before(now) {
			return now
		}
		return t
	}
	var (
		leaseVer int64
		acquired bool
	)
	if err := s.withTenant(ctx, r.TenantID, func(q *sqlc.Queries) error {
		v, err := q.AcquireInstancePlatformEgressLease(ctx, sqlc.AcquireInstancePlatformEgressLeaseParams{
			InstanceID: inst.ID, TenantID: inst.TenantID, ProjectID: inst.ProjectID, TargetID: inst.TargetID,
			LeaseOwner: text(leaseOwner), LeaseUntil: ts(now.Add(platformEgressLeaseTTL)), Now: ts(now),
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		leaseVer, acquired = v, true
		return nil
	}); err != nil {
		return false, err
	}
	if !acquired {
		return true, nil
	}
	defer func() {
		rctx, rcancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer rcancel()
		_ = s.withTenant(rctx, r.TenantID, func(q *sqlc.Queries) error {
			return q.ReleaseInstancePlatformEgressLease(rctx, sqlc.ReleaseInstancePlatformEgressLeaseParams{
				TenantID: inst.TenantID, InstanceID: inst.ID, LeaseOwner: text(leaseOwner),
			})
		})
	}()

	const maxDriftAttempts = 2
	forceApply := force
	for attempt := range maxDriftAttempts {
		if attempt > 0 {
			ln := leaseNowFn()
			var renewed bool
			if err := s.withTenant(ctx, r.TenantID, func(q *sqlc.Queries) error {
				v, err := q.AcquireInstancePlatformEgressLease(ctx, sqlc.AcquireInstancePlatformEgressLeaseParams{
					InstanceID: inst.ID, TenantID: inst.TenantID, ProjectID: inst.ProjectID, TargetID: inst.TargetID,
					LeaseOwner: text(leaseOwner), LeaseUntil: ts(ln.Add(platformEgressLeaseTTL)), Now: ts(ln),
				})
				if errors.Is(err, pgx.ErrNoRows) {
					return nil
				}
				if err != nil {
					return err
				}
				leaseVer, renewed = v, true
				return nil
			}); err != nil {
				return false, err
			}
			if !renewed {
				return true, nil
			}
		}
		var (
			driver        string
			state         *sqlc.InstancePlatformEgress
			rules         []egress.Rule
			applied       provider.NativeEgress
			haveState     bool
			pendingDigest string
			err           error
		)
		if r.EgressMode != domain.SandboxEgressModePlatform {
			cfgParams := sqlc.GetTargetSandboxConfigParams{TenantID: r.TenantID, TargetID: r.TargetID}
			egressParams := sqlc.GetInstancePlatformEgressParams{TenantID: r.TenantID, InstanceID: r.ID}
			err = withScopeReadBatch(ctx, s.store, store.Scope{TenantID: r.TenantID, ReadOnly: true},
				func(q *sqlc.Queries) error {
					cfg, err := q.GetTargetSandboxConfig(ctx, cfgParams)
					if err != nil {
						return err
					}
					driver = cfg.Driver
					return nil
				},
				func(q *sqlc.Queries) error {
					st, err := q.GetInstancePlatformEgress(ctx, egressParams)
					if err != nil {
						return err
					}
					state = &st
					return nil
				},
			)
			if err == nil && state != nil {
				pendingDigest = state.PendingDigest
				if state.AppliedDigest != "" {
					haveState = true
					_ = json.Unmarshal(state.AppliedPolicy, &applied)
				}
			}
		} else {
			err = s.store.WithScope(ctx, store.Scope{TenantID: r.TenantID}, func(q *sqlc.Queries) error {
				cfg, err := q.GetTargetSandboxConfig(ctx, sqlc.GetTargetSandboxConfigParams{TenantID: r.TenantID, TargetID: r.TargetID})
				if err != nil {
					return err
				}
				driver = cfg.Driver
				st, err := q.GetInstancePlatformEgress(ctx, sqlc.GetInstancePlatformEgressParams{TenantID: r.TenantID, InstanceID: r.ID})
				switch {
				case err == nil:
					state = &st
					pendingDigest = st.PendingDigest
					if st.AppliedDigest != "" {
						haveState = true
						_ = json.Unmarshal(st.AppliedPolicy, &applied)
					}
				case !errors.Is(err, pgx.ErrNoRows):
					return err
				}
				rules, err = s.instanceEgressRules(ctx, q, r.TenantID, r.ProjectID, now)
				return err
			})
		}
		if err != nil {
			return false, err
		}
		spec, ok := s.platformDriver.EgressSpecOf(driver)
		if !ok {
			return false, fmt.Errorf("sandbox driver %s cannot apply a platform egress policy", driver)
		}
		addrs, err := s.platformAddrList(r.PlatformEntry)
		if err != nil {
			return false, err
		}
		desired, digest, translateErr := desiredPlatformEgress(r.EgressMode, rules, addrs, spec)
		if !forceApply && haveState && state.AppliedDigest == digest && pendingDigest == "" {
			if r.EgressMode != domain.SandboxEgressModePlatform && desired.Minimal {
				return false, s.withTenant(ctx, r.TenantID, func(q *sqlc.Queries) error {
					_, err := s.recordAppliedFenced(ctx, q, inst, r.EgressMode, desired, leaseOwner, leaseVer)
					return err
				})
			}
			return false, nil
		}
		if !haveState {
			applied = domain.MinimalPlatformEgress(addrs, spec)
		}
		tightening := forceApply || translateErr != nil || pendingDigest != "" || desired.Tightens(applied)
		ln := leaseNowFn()
		var marked bool
		if err := s.withTenant(ctx, r.TenantID, func(q *sqlc.Queries) error {
			v, err := q.MarkInstancePlatformEgressInFlight(ctx, sqlc.MarkInstancePlatformEgressInFlightParams{
				TenantID: inst.TenantID, InstanceID: inst.ID, PendingDigest: digest,
				Now: ts(ln), LeaseUntil: ts(ln.Add(platformEgressLeaseTTL)), LeaseOwner: text(leaseOwner), LeaseVersion: leaseVer,
			})
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			leaseVer, marked = v, true
			return nil
		}); err != nil {
			return false, err
		}
		if !marked {
			return true, nil
		}
		applyErr := s.applyPlatformEgress(ctx, inst, desired)
		switch {
		case applyErr == nil:
			if translateErr != nil {
				s.logger.WarnContext(ctx, "platform egress policy cannot be applied; only platform addresses are allowed",
					"instance_id", inst.ID, "error", translateErr)
			}
			var appliedOK bool
			commitCtx, commitCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			recErr := s.withTenant(commitCtx, r.TenantID, func(q *sqlc.Queries) error {
				var err error
				appliedOK, err = s.recordAppliedFenced(commitCtx, q, inst, r.EgressMode, desired, leaseOwner, leaseVer)
				return err
			})
			commitCancel()
			if recErr != nil {
				invErr := s.invalidateOnLeaseLoss(ctx, inst, digest, leaseNowFn(), "platform egress apply commit failed")
				return true, errors.Join(recErr, invErr)
			}
			if !appliedOK {
				if invErr := s.invalidateOnLeaseLoss(ctx, inst, digest, leaseNowFn(), "platform egress sync lease lost during apply"); invErr != nil {
					return true, invErr
				}
				return true, nil
			}
			leaseVer++
			var drifted bool
			if r.EgressMode == domain.SandboxEgressModePlatform {
				latestRules, checkErr := s.instanceEgressRulesReadBatch(ctx, r.TenantID, r.ProjectID, now)
				if checkErr != nil {
					return false, checkErr
				}
				if _, latestDigest, _ := desiredPlatformEgress(r.EgressMode, latestRules, addrs, spec); latestDigest != digest {
					drifted = true
				}
			}
			if drifted {
				forceApply = true
				if attempt+1 < maxDriftAttempts {
					continue
				}
				return true, nil
			}
			return false, nil
		case errors.Is(applyErr, sandbox.ErrNoRunningSandbox):
			return false, nil
		}
		since := now
		if state != nil && state.PendingDigest == digest && state.PendingSince.Valid {
			since = state.PendingSince.Time
		}
		var failRecorded int64
		failCtx, failCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		failErr := s.withTenant(failCtx, r.TenantID, func(q *sqlc.Queries) error {
			var err error
			failRecorded, err = q.RecordInstancePlatformEgressFailureFenced(failCtx, sqlc.RecordInstancePlatformEgressFailureFencedParams{
				InstanceID: inst.ID, TenantID: inst.TenantID, PendingDigest: digest, FailedAt: ts(now),
				LastError: truncate(applyErr.Error(), 1000), LeaseOwner: text(leaseOwner), LeaseVersion: leaseVer,
			})
			return err
		})
		failCancel()
		if failErr != nil {
			invErr := s.invalidateOnLeaseLoss(ctx, inst, digest, leaseNowFn(), "platform egress failure record commit failed")
			return true, errors.Join(failErr, invErr)
		}
		if failRecorded == 0 {
			if invErr := s.invalidateOnLeaseLoss(ctx, inst, digest, leaseNowFn(), "platform egress sync lease lost during failed apply"); invErr != nil {
				return true, invErr
			}
			return true, nil
		}
		if !tightening {
			s.logger.WarnContext(ctx, "platform egress policy update failed; retrying", "instance_id", inst.ID, "error", applyErr)
			return false, nil
		}
		if now.Sub(since) < PlatformEgressTightenDeadline {
			s.logger.WarnContext(ctx, "tightening the platform egress policy failed; retrying", "instance_id", inst.ID,
				"pending_since", since, "error", applyErr)
			return true, nil
		}
		if desired.Minimal {
			err := s.stopUnenforcedFenced(ctx, inst, applyErr, now, leaseOwner, leaseVer)
			if errors.Is(err, errPlatformEgressLeaseLost) {
				if invErr := s.invalidateOnLeaseLoss(ctx, inst, digest, leaseNowFn(), "platform egress sync lease lost during minimal stop"); invErr != nil {
					return true, invErr
				}
				return true, nil
			}
			return false, err
		}
		minimal := domain.MinimalPlatformEgress(addrs, spec)
		fln := leaseNowFn()
		var fallbackMarked bool
		if err := s.withTenant(ctx, r.TenantID, func(q *sqlc.Queries) error {
			v, err := q.MarkInstancePlatformEgressInFlight(ctx, sqlc.MarkInstancePlatformEgressInFlightParams{
				TenantID: inst.TenantID, InstanceID: inst.ID, PendingDigest: minimal.Digest(),
				Now: ts(fln), LeaseUntil: ts(fln.Add(platformEgressLeaseTTL)), LeaseOwner: text(leaseOwner), LeaseVersion: leaseVer,
			})
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			leaseVer, fallbackMarked = v, true
			return nil
		}); err != nil {
			return false, err
		}
		if !fallbackMarked {
			return true, nil
		}
		if err := s.applyPlatformEgress(ctx, inst, minimal); err != nil {
			if errors.Is(err, sandbox.ErrNoRunningSandbox) {
				return false, nil
			}
			serr := s.stopUnenforcedFenced(ctx, inst, err, now, leaseOwner, leaseVer)
			if errors.Is(serr, errPlatformEgressLeaseLost) {
				if invErr := s.invalidateOnLeaseLoss(ctx, inst, minimal.Digest(), leaseNowFn(), "platform egress sync lease lost during fallback failure"); invErr != nil {
					return true, invErr
				}
				return true, nil
			}
			return false, serr
		}
		fbCtx, fbCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		ferr := s.fallBackFenced(fbCtx, inst, r.EgressMode, minimal, applyErr, now, leaseOwner, leaseVer)
		fbCancel()
		if ferr != nil {
			invErr := s.invalidateOnLeaseLoss(ctx, inst, minimal.Digest(), leaseNowFn(), "platform egress fallback commit uncertain or lease lost")
			if errors.Is(ferr, errPlatformEgressLeaseLost) {
				return true, invErr
			}
			return true, errors.Join(ferr, invErr)
		}
		return false, nil
	}
	return true, nil
}

func (s *EgressService) withTenant(ctx context.Context, tenantID string, fn func(q *sqlc.Queries) error) error {
	return s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, fn)
}

func (s *EgressService) applyPlatformEgress(ctx context.Context, inst provider.Instance, pol provider.NativeEgress) error {
	cctx, cancel := context.WithTimeout(ctx, platformEgressCallTimeout)
	defer cancel()
	return s.platformDriver.ApplyEgress(cctx, inst, pol)
}

func (s *EgressService) fallBackFenced(ctx context.Context, inst provider.Instance, mode string, minimal provider.NativeEgress, cause error, now time.Time, leaseOwner string, leaseVersion int64) error {
	s.logger.WarnContext(ctx, "platform egress policy fell back to platform addresses only", "instance_id", inst.ID, "error", cause)
	return s.store.WithScopeTx(ctx, store.Scope{TenantID: inst.TenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		cur, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: inst.TenantID, ID: inst.ID})
		if err != nil {
			return err
		}
		raw, err := json.Marshal(minimal)
		if err != nil {
			return err
		}
		n, err := q.RecordInstancePlatformEgressAppliedFenced(ctx, sqlc.RecordInstancePlatformEgressAppliedFencedParams{
			InstanceID: inst.ID, TenantID: inst.TenantID, TargetID: inst.TargetID,
			AppliedPolicy: raw, AppliedDigest: minimal.Digest(), AppliedAt: ts(now),
			LeaseOwner: text(leaseOwner), LeaseVersion: leaseVersion,
		})
		if err != nil {
			return err
		}
		if n == 0 {
			return errPlatformEgressLeaseLost
		}
		if err := s.warnEgress(ctx, q, cur, WarningEgressPolicyFallback, domain.EgressWarningReasonTightenTimeout, now); err != nil {
			return err
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			TenantID: inst.TenantID, ActorType: audit.ActorSystem, ActorID: "system", Action: "fallbackPlatformEgress",
			ResourceType: "instance", ResourceID: inst.ID, Params: map[string]any{"target_id": inst.TargetID, "egress_mode": mode, "reason": "tighten_timeout"},
		}); err != nil {
			return err
		}
		return s.notifyEgress(ctx, q, cur, "egress_policy_fallback", false, now)
	})
}

func (s *EgressService) stopUnenforcedFenced(ctx context.Context, inst provider.Instance, cause error, now time.Time, leaseOwner string, leaseVersion int64) error {
	s.logger.ErrorContext(ctx, "platform egress policy cannot be enforced; stopping the instance", "instance_id", inst.ID, "error", cause)
	return s.store.WithScopeTx(ctx, store.Scope{TenantID: inst.TenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		cur, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: inst.TenantID, ID: inst.ID})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		leaseNow := s.clock.Now()
		if leaseNow.Before(now) {
			leaseNow = now
		}
		n, err := q.VerifyInstancePlatformEgressLease(ctx, sqlc.VerifyInstancePlatformEgressLeaseParams{
			TenantID: inst.TenantID, InstanceID: inst.ID, LeaseOwner: text(leaseOwner),
			LeaseVersion: leaseVersion, Now: ts(leaseNow),
		})
		if err != nil {
			return err
		}
		if n == 0 {
			return errPlatformEgressLeaseLost
		}
		if cur.State != string(domain.StateRunning) {
			return nil
		}
		op, _, err := lifecycle.BeginStop(ctx, q, tx, s.queue, cur, lifecycle.Actor{System: true}, "")
		if errors.Is(err, domain.ErrOperationInProgress) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := s.warnEgress(ctx, q, cur, WarningEgressPolicyUnenforced, domain.EgressWarningReasonMinimalFailed, now); err != nil {
			return err
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			TenantID: inst.TenantID, ActorType: audit.ActorSystem, ActorID: "system", Action: "stopInstance",
			ResourceType: "instance", ResourceID: inst.ID,
			Params: map[string]any{"reason": WarningEgressPolicyUnenforced, "operation_id": op.ID, "target_id": inst.TargetID},
		}); err != nil {
			return err
		}
		return s.notifyEgress(ctx, q, cur, "egress_policy_unenforced", true, now)
	})
}

func (s *EgressService) warnEgress(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, code, reason string, now time.Time) error {
	if err := q.SetInstanceEgressWarning(ctx, sqlc.SetInstanceEgressWarningParams{
		TenantID: inst.TenantID, ID: inst.ID, EgressWarning: domain.MarshalEgressWarning(domain.InstanceEgressWarning{
			Code: code, Reason: reason, TargetID: inst.TargetID.String, OccurredAt: now,
		}),
	}); err != nil {
		return err
	}
	return lifecycle.EmitInstanceWarning(ctx, q, inst, map[string]any{"code": code, "reason": reason, "target_id": inst.TargetID.String})
}

func (s *EgressService) notifyEgress(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, key string, owner bool, now time.Time) error {
	if s.notifier == nil {
		return nil
	}
	type recipient struct{ id, locale string }
	var to []recipient
	admins, err := q.ListTenantAdminContacts(ctx, inst.TenantID)
	if err != nil {
		return err
	}
	for _, a := range admins {
		to = append(to, recipient{id: a.ID, locale: a.Locale.String})
	}
	if owner && !slices.ContainsFunc(to, func(r recipient) bool { return r.id == inst.OwnerID }) {
		u, err := q.GetUser(ctx, inst.OwnerID)
		if err != nil {
			return err
		}
		to = append(to, recipient{id: u.ID, locale: u.Locale.String})
	}
	ref, err := json.Marshal(map[string]string{"instance_id": inst.ID, "target_id": inst.TargetID.String})
	if err != nil {
		return err
	}
	for _, r := range to {
		title, body, err := s.notifier.Render(key, i18n.Resolve(r.locale), map[string]any{"Instance": inst.Name})
		if err != nil {
			return err
		}
		if err := q.CreateNotification(ctx, sqlc.CreateNotificationParams{
			ID: ids.New(ids.Notification), UserID: r.id, TenantID: text(inst.TenantID), Type: "instance." + key,
			Title: title, Body: body, Data: ref, CreatedAt: ts(now),
		}); err != nil {
			return err
		}
	}
	return nil
}
