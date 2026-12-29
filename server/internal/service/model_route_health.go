package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

const (
	maxRouteHealthBatchSize       = 2000
	maxRouteHealthBatchBytes      = 1536 << 10
	routeHealthBatchEnvelopeBytes = 512
	resetCooldownPrepareTimeout   = 10 * time.Second
	resetCooldownDispatchTimeout  = 15 * time.Second
	resetCooldownAuditTimeout     = 5 * time.Second
	maxResetFilterIDLength        = 64
	maxResetFilterModelLength     = 256
	maxResetFilterProtoLength     = 32
)

type ModelRouteHealthClient interface {
	RouteGroupHealth(ctx context.Context, req gateway.RouteHealthRequest) (gateway.RouteHealthResponse, error)
	ResetRouteGroupCooldown(ctx context.Context, req gateway.RouteResetCooldownRequest) (gateway.RouteResetCooldownResponse, error)
}

type ModelRouteHealthBatchClient interface {
	RouteGroupHealthBatch(ctx context.Context, req gateway.RouteHealthBatchRequest) (gateway.RouteHealthBatchResponse, error)
}

type RouteCooldownView struct {
	Scope            string
	Reason           string
	By               string
	Protocol         string
	Until            time.Time
	RemainingSeconds int64
	Failures         int32
}

type RouteAccountHealthView struct {
	AccountID      string
	AccountLabel   string
	AccountStatus  string
	Status         string
	Inflight       int32
	Queued         int32
	MaxConcurrency int32
	RecentRPM      *int32
	MaxRPM         int32
	DecayedTokens  int64
	Sunk           bool
	SlowStarts     int32
	DrainActive    bool
	TTFTMS         *int64
	TPS            *float64
	Cooldown       *RouteCooldownView
}

type RouteMemberHealthView struct {
	MemberIndex         int32
	MemberID            string
	ProviderID          string
	ProviderName        string
	ProviderKind        string
	ProviderStatus      string
	BackendModel        string
	Protocol            string
	Priority            int32
	Weight              int32
	Enabled             bool
	Status              string
	DisabledReason      string
	DrainActive         bool
	TTFTMS              *int64
	TPS                 *float64
	ActiveCooldownUntil *time.Time
	Accounts            []RouteAccountHealthView
}

type RouteGroupHealthView struct {
	RouteGroupID      string
	Published         bool
	RouteGroupStatus  string
	RevisionID        string
	RevisionNo        *int32
	Strategy          string
	GatewayReachable  bool
	GatewayInstanceID string
	CheckedAt         time.Time
	Members           []RouteMemberHealthView
}

type GlobalRouteHealthItem struct {
	RouteGroupID string
	Name         string
	ModelSlug    string
	Strategy     string
	Status       string
	ManagedMode  string
	Health       *RouteGroupHealthView
}

type GlobalRouteHealthView struct {
	CheckedAt         time.Time
	GatewayReachable  bool
	GatewayInstanceID string
	Items             []GlobalRouteHealthItem
}

const globalHealthConcurrencyLimit = 5

type ResetRouteCooldownInput struct {
	ExpectedRevisionID        *string
	ExpectedGatewayInstanceID *string
	MemberID                  *string
	MemberIndex               *int32
	ProviderID                *string
	AccountID                 *string
	BackendModel              *string
	Protocol                  *string
	ResetDrain                bool
	DrainOnly                 bool
}

type ResetRouteCooldownView struct {
	RouteGroupID      string
	RevisionID        string
	ClearedCooldowns  int32
	ClearedSunk       int32
	ClearedSlowStarts int32
	DrainReset        bool
	ResetAt           time.Time
}

func (s *ModelRouteGroupService) WithHealthClient(c ModelRouteHealthClient) *ModelRouteGroupService {
	s.healthClient = c
	return s
}

func (s *ModelRouteGroupService) WithPluginIntegrityFailures(keys []string) *ModelRouteGroupService {
	s.failedPlugins = slices.Clone(keys)
	return s
}

func collectRouteProviderIDs(members []domain.RouteMember) []string {
	if len(members) == 0 {
		return nil
	}
	pids := make([]string, 0, len(members))
	seen := make(map[string]struct{}, len(members))
	for _, m := range members {
		if _, ok := seen[m.ProviderID]; !ok {
			seen[m.ProviderID] = struct{}{}
			pids = append(pids, m.ProviderID)
		}
	}
	return pids
}

func loadRouteProvidersAndAccounts(
	ctx context.Context, q *sqlc.Queries, tenantID string, members []domain.RouteMember,
) ([]string, map[string]sqlc.ListModelRouteProvidersRow, map[string][]sqlc.ListModelRouteAccountsForHealthRow, error) {
	pids := collectRouteProviderIDs(members)
	providerByID := map[string]sqlc.ListModelRouteProvidersRow{}
	acctsByProvider := map[string][]sqlc.ListModelRouteAccountsForHealthRow{}
	if len(pids) == 0 {
		return nil, providerByID, acctsByProvider, nil
	}
	providers, err := q.ListModelRouteProviders(ctx, sqlc.ListModelRouteProvidersParams{TenantID: tenantID, ProviderIds: pids})
	if err != nil {
		return nil, nil, nil, err
	}
	accounts, err := q.ListModelRouteAccountsForHealth(ctx, sqlc.ListModelRouteAccountsForHealthParams{TenantID: tenantID, ProviderIds: pids})
	if err != nil {
		return nil, nil, nil, err
	}
	for _, pr := range providers {
		providerByID[pr.ID] = pr
	}
	for _, ac := range accounts {
		acctsByProvider[ac.ProviderID] = append(acctsByProvider[ac.ProviderID], ac)
	}
	return pids, providerByID, acctsByProvider, nil
}

type routeHealthDeps struct {
	providerByID    map[string]sqlc.ListModelRouteProvidersRow
	acctsByProvider map[string][]sqlc.ListModelRouteAccountsForHealthRow
	entries         []sqlc.ListModelRouteCatalogEntriesRow
	plugins         map[string]string
}

func (s *ModelRouteGroupService) loadRouteHealthDeps(ctx context.Context, sc store.Scope, pids []string) (routeHealthDeps, error) {
	deps := routeHealthDeps{
		providerByID:    map[string]sqlc.ListModelRouteProvidersRow{},
		acctsByProvider: map[string][]sqlc.ListModelRouteAccountsForHealthRow{},
	}
	if len(pids) == 0 {
		return deps, nil
	}
	var (
		providers []sqlc.ListModelRouteProvidersRow
		accounts  []sqlc.ListModelRouteAccountsForHealthRow
		entries   []sqlc.ListModelRouteCatalogEntriesRow
		plugins   map[string]string
	)
	if err := withScopeReadBatch(ctx, s.store, sc,
		func(q *sqlc.Queries) error {
			got, err := q.ListModelRouteProviders(ctx, sqlc.ListModelRouteProvidersParams{TenantID: sc.TenantID, ProviderIds: pids})
			if err == nil {
				providers = got
			}
			return err
		},
		func(q *sqlc.Queries) error {
			got, err := q.ListModelRouteAccountsForHealth(ctx, sqlc.ListModelRouteAccountsForHealthParams{TenantID: sc.TenantID, ProviderIds: pids})
			if err == nil {
				accounts = got
			}
			return err
		},
		func(q *sqlc.Queries) error {
			got, err := q.ListModelRouteCatalogEntries(ctx, sqlc.ListModelRouteCatalogEntriesParams{TenantID: sc.TenantID, ProviderIds: pids})
			if err == nil {
				entries = got
			}
			return err
		},
		func(q *sqlc.Queries) error {
			got, err := gatewayPluginStates(ctx, q, sc.TenantID, s.failedPlugins)
			if err == nil {
				plugins = got
			}
			return err
		},
	); err != nil {
		return routeHealthDeps{}, err
	}
	for _, pr := range providers {
		deps.providerByID[pr.ID] = pr
	}
	for _, ac := range accounts {
		deps.acctsByProvider[ac.ProviderID] = append(deps.acctsByProvider[ac.ProviderID], ac)
	}
	deps.entries = entries
	deps.plugins = plugins
	return deps, nil
}

func (s *ModelRouteGroupService) GetHealth(ctx context.Context, id string) (*RouteGroupHealthView, error) {
	sc, _, err := tenantAuth(ctx, authz.RouteGroupManage)
	if err != nil {
		return nil, fmt.Errorf("model route group health: %w", err)
	}
	sc.ReadOnly = true

	var row sqlc.GetModelRouteGroupWithPublishedRevisionRow
	if err := withScopeReadBatch(ctx, s.store, sc, func(q *sqlc.Queries) error {
		got, err := q.GetModelRouteGroupWithPublishedRevision(ctx, sqlc.GetModelRouteGroupWithPublishedRevisionParams{
			TenantID: sc.TenantID,
			ID:       id,
		})
		if err == nil {
			row = got
		}
		return err
	}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("model route group health: %w", errs.NotFound("model route group"))
		}
		if isLockNotAvailable(err) {
			return nil, fmt.Errorf("model route group health: %w", errs.Wrap(errs.CodeUnavailable, "route group is busy; retry shortly", err))
		}
		return nil, fmt.Errorf("model route group health: %w", err)
	}

	group := row.ModelRouteGroup
	var (
		rev      sqlc.ModelRouteRevision
		hasRev   bool
		strategy domain.RouteStrategySnapshot
		members  []domain.RouteMember
	)
	if group.PublishedRevisionID.Valid && group.PublishedRevisionID.String != "" && row.RevisionID.Valid && row.RevisionID.String != "" {
		hasRev = true
		rev = sqlc.ModelRouteRevision{
			ID:               row.RevisionID.String,
			TenantID:         group.TenantID,
			RouteGroupID:     group.ID,
			RevisionNo:       row.RevisionNo.Int32,
			StrategySnapshot: row.RevisionStrategySnapshot,
			MembersSnapshot:  row.RevisionMembersSnapshot,
		}
		if err := json.Unmarshal(rev.StrategySnapshot, &strategy); err != nil {
			return nil, fmt.Errorf("model route group health: decode strategy of %s: %w", rev.ID, err)
		}
		if err := json.Unmarshal(rev.MembersSnapshot, &members); err != nil {
			return nil, fmt.Errorf("model route group health: decode members of %s: %w", rev.ID, err)
		}
	}

	if !hasRev {
		now := s.clock.Now().UTC()
		gatewayReachable := false
		gatewayInstanceID := ""
		checkedAt := now
		if s.healthClient != nil {
			if gwResp, gwErr := s.healthClient.RouteGroupHealth(ctx, gateway.RouteHealthRequest{
				TenantID:   sc.TenantID,
				RevisionID: group.ID,
				Strategy:   group.Strategy,
				Candidates: nil,
			}); gwErr == nil {
				gatewayReachable = true
				gatewayInstanceID = gwResp.GatewayInstanceID
				if !gwResp.CheckedAt.IsZero() {
					checkedAt = gwResp.CheckedAt.UTC()
				}
			}
		}
		return &RouteGroupHealthView{
			RouteGroupID:      group.ID,
			Published:         false,
			RouteGroupStatus:  group.Status,
			Strategy:          group.Strategy,
			GatewayReachable:  gatewayReachable,
			GatewayInstanceID: gatewayInstanceID,
			CheckedAt:         checkedAt,
			Members:           []RouteMemberHealthView{},
		}, nil
	}

	deps, err := s.loadRouteHealthDeps(ctx, sc, collectRouteProviderIDs(members))
	if err != nil {
		return nil, fmt.Errorf("model route group health: %w", err)
	}

	now := s.clock.Now().UTC()
	catalog := newCatalogIndex(deps.entries)
	return s.buildPublishedGroupHealthView(ctx, sc.TenantID, group, rev, strategy, members, deps.providerByID, deps.acctsByProvider, catalog, deps.plugins, now), nil
}

func (s *ModelRouteGroupService) ListGlobalHealth(ctx context.Context) (*GlobalRouteHealthView, error) {
	sc, _, err := tenantAuth(ctx, authz.RouteGroupManage)
	if err != nil {
		return nil, fmt.Errorf("list global route health: %w", err)
	}
	sc.ReadOnly = true

	type groupData struct {
		group    sqlc.ModelRouteGroup
		rev      sqlc.ModelRouteRevision
		strategy domain.RouteStrategySnapshot
		members  []domain.RouteMember
	}
	var (
		groups []sqlc.ModelRouteGroup
		revs   []sqlc.ModelRouteRevision
	)
	if err := withScopeReadBatch(ctx, s.store, sc,
		func(q *sqlc.Queries) error {
			got, err := q.ListAllModelRouteGroups(ctx, sc.TenantID)
			if err == nil {
				groups = got
			}
			return err
		},
		func(q *sqlc.Queries) error {
			got, err := q.ListPublishedModelRouteRevisions(ctx, sc.TenantID)
			if err == nil {
				revs = got
			}
			return err
		},
	); err != nil {
		return nil, fmt.Errorf("list global route health: %w", err)
	}

	revByID := make(map[string]sqlc.ModelRouteRevision, len(revs))
	for _, r := range revs {
		revByID[r.ID] = r
	}
	var (
		items      []groupData
		allMembers []domain.RouteMember
	)
	for _, g := range groups {
		if g.Status != domain.RouteGroupPublished || !g.PublishedRevisionID.Valid || g.PublishedRevisionID.String == "" {
			continue
		}
		rev, ok := revByID[g.PublishedRevisionID.String]
		if !ok {
			continue
		}
		var strategySnap domain.RouteStrategySnapshot
		if err := json.Unmarshal(rev.StrategySnapshot, &strategySnap); err != nil {
			return nil, fmt.Errorf("list global route health: decode strategy of %s: %w", rev.ID, err)
		}
		var mems []domain.RouteMember
		if err := json.Unmarshal(rev.MembersSnapshot, &mems); err != nil {
			return nil, fmt.Errorf("list global route health: decode members of %s: %w", rev.ID, err)
		}
		allMembers = append(allMembers, mems...)
		items = append(items, groupData{group: g, rev: rev, strategy: strategySnap, members: mems})
	}

	deps, err := s.loadRouteHealthDeps(ctx, sc, collectRouteProviderIDs(allMembers))
	if err != nil {
		return nil, fmt.Errorf("list global route health: %w", err)
	}

	now := s.clock.Now().UTC()
	out := &GlobalRouteHealthView{
		CheckedAt: now,
		Items:     make([]GlobalRouteHealthItem, len(items)),
	}
	if len(items) == 0 {
		if s.healthClient != nil {
			if gwResp, gwErr := s.healthClient.RouteGroupHealth(ctx, gateway.RouteHealthRequest{
				TenantID: sc.TenantID, RevisionID: "global", Strategy: domain.RouteStrategyOrder,
			}); gwErr == nil {
				out.GatewayReachable = true
				out.GatewayInstanceID = gwResp.GatewayInstanceID
				if !gwResp.CheckedAt.IsZero() {
					out.CheckedAt = gwResp.CheckedAt.UTC()
				}
			}
		}
		return out, nil
	}

	catalog := newCatalogIndex(deps.entries)
	prepared := make([]preparedGroupHealth, len(items))
	queries := make([]globalHealthGroupQuery, len(items))
	for i, d := range items {
		prep := preparePublishedGroupHealth(d.group, d.members, deps.providerByID, deps.acctsByProvider, catalog, deps.plugins)
		prepared[i] = prep
		queries[i] = globalHealthGroupQuery{
			revisionID:   d.rev.ID,
			execStrategy: d.strategy.Strategy,
			queryCands:   prep.queryCands,
		}
	}

	fetchedList := s.fetchGlobalHealthSnapshots(ctx, sc.TenantID, queries)
	for i, d := range items {
		hv := finalizePublishedGroupHealth(d.group, d.rev, d.strategy, prepared[i], fetchedList[i], now)
		out.Items[i] = GlobalRouteHealthItem{
			RouteGroupID: d.group.ID,
			Name:         d.group.Name,
			ModelSlug:    d.group.ModelSlug,
			Strategy:     hv.Strategy,
			Status:       d.group.Status,
			ManagedMode:  d.group.ManagedMode,
			Health:       hv,
		}
	}

	for _, it := range out.Items {
		if it.Health != nil && it.Health.GatewayReachable {
			out.GatewayReachable = true
			if out.GatewayInstanceID == "" && it.Health.GatewayInstanceID != "" {
				out.GatewayInstanceID = it.Health.GatewayInstanceID
			}
			if it.Health.CheckedAt.After(out.CheckedAt) {
				out.CheckedAt = it.Health.CheckedAt
			}
		}
	}
	return out, nil
}

type routeAccountRef struct {
	memberIdx int
	acctIdx   int
	active    bool
}

type preparedGroupHealth struct {
	members    []RouteMemberHealthView
	queryCands []gateway.RouteHealthCandidateQuery
	refs       []routeAccountRef
}

type globalHealthGroupQuery struct {
	revisionID   string
	execStrategy string
	queryCands   []gateway.RouteHealthCandidateQuery
}

func (s *ModelRouteGroupService) buildPublishedGroupHealthView(
	ctx context.Context,
	tenantID string,
	group sqlc.ModelRouteGroup,
	rev sqlc.ModelRouteRevision,
	strategy domain.RouteStrategySnapshot,
	members []domain.RouteMember,
	providerByID map[string]sqlc.ListModelRouteProvidersRow,
	acctsByProvider map[string][]sqlc.ListModelRouteAccountsForHealthRow,
	catalog catalogIndex,
	plugins map[string]string,
	now time.Time,
) *RouteGroupHealthView {
	prep := preparePublishedGroupHealth(group, members, providerByID, acctsByProvider, catalog, plugins)
	var fetched healthSnapshotFetch
	if s.healthClient != nil {
		fetched = s.fetchHealthSnapshots(ctx, tenantID, rev.ID, strategy.Strategy, prep.queryCands)
	}
	return finalizePublishedGroupHealth(group, rev, strategy, prep, fetched, now)
}

func preparePublishedGroupHealth(
	group sqlc.ModelRouteGroup,
	members []domain.RouteMember,
	providerByID map[string]sqlc.ListModelRouteProvidersRow,
	acctsByProvider map[string][]sqlc.ListModelRouteAccountsForHealthRow,
	catalog catalogIndex,
	plugins map[string]string,
) preparedGroupHealth {
	var (
		queryCands []gateway.RouteHealthCandidateQuery
		refs       []routeAccountRef
	)
	outMembers := make([]RouteMemberHealthView, len(members))

	for i, m := range members {
		pr, foundProvider := providerByID[m.ProviderID]
		mv := RouteMemberHealthView{
			MemberIndex:    int32(i), //nolint:gosec // bounded by domain.MaxRouteMembers
			MemberID:       m.ID,
			ProviderID:     m.ProviderID,
			ProviderName:   m.ProviderID,
			ProviderKind:   domain.GatewayKindNative,
			ProviderStatus: "missing",
			BackendModel:   m.BackendModel,
			Protocol:       m.Protocol,
			Priority:       m.Priority,
			Weight:         m.Weight,
			Enabled:        m.IsEnabled(),
			Accounts:       []RouteAccountHealthView{},
		}
		if foundProvider {
			mv.ProviderName = pr.Name
			mv.ProviderKind = pr.ProviderKind
			mv.ProviderStatus = pr.Status
		}

		switch {
		case !m.IsEnabled():
			mv.DisabledReason = "member_disabled"
		case !foundProvider:
			mv.DisabledReason = "provider_missing"
		case pr.Status != domain.GatewayStatusActive:
			mv.DisabledReason = "provider_disabled"
		case !projectScopesOverlap(group.AllowedProjectIds, pr.AllowedProjectIds):
			mv.DisabledReason = "project_scope_mismatch"
		case gatewayPluginReason(plugins, pr.PluginKey) != "":
			mv.DisabledReason = "plugin_disabled"
		default:
			if _, served := catalog.serves(m); !served {
				mv.DisabledReason = "catalog_disabled"
			}
		}
		if mv.DisabledReason == "" && group.Status == domain.RouteGroupDisabled {
			mv.DisabledReason = "route_group_disabled"
		}
		memberUsable := mv.DisabledReason == ""

		if foundProvider && pr.ProviderKind == domain.GatewayKindExternal {
			acctView := RouteAccountHealthView{
				AccountID:     "",
				AccountLabel:  pr.Name,
				AccountStatus: "connection",
				Status:        "unknown",
			}
			mv.Accounts = append(mv.Accounts, acctView)
			queryCands = append(queryCands, gateway.RouteHealthCandidateQuery{
				SnapshotIndex:     i,
				Priority:          m.Priority,
				Usable:            memberUsable,
				ProviderID:        m.ProviderID,
				AccountID:         "",
				BackendModel:      m.BackendModel,
				Protocol:          m.Protocol,
				ExternalConnector: true,
				Conversion:        pr.Conversion,
			})
			refs = append(refs, routeAccountRef{memberIdx: i, acctIdx: 0, active: true})
		} else if foundProvider {
			for _, ac := range acctsByProvider[m.ProviderID] {
				acctStatus := ac.Status
				isActive := ac.Status == domain.AccountStatusActive && ac.HasCredential
				if ac.Status == domain.AccountStatusActive && !ac.HasCredential {
					acctStatus = "no_credential"
				}
				var maxConc, maxRPM int32
				if ac.MaxConcurrency.Valid {
					maxConc = ac.MaxConcurrency.Int32
				}
				if ac.MaxRpm.Valid {
					maxRPM = ac.MaxRpm.Int32
				}
				acctView := RouteAccountHealthView{
					AccountID:      ac.ID,
					AccountLabel:   ac.AccountLabel,
					AccountStatus:  acctStatus,
					Status:         "disabled",
					MaxConcurrency: maxConc,
					MaxRPM:         maxRPM,
				}
				if isActive {
					acctView.Status = "unknown"
				}
				acctIdx := len(mv.Accounts)
				mv.Accounts = append(mv.Accounts, acctView)
				queryCands = append(queryCands, gateway.RouteHealthCandidateQuery{
					SnapshotIndex:  i,
					Priority:       m.Priority,
					Usable:         memberUsable && isActive,
					ProviderID:     m.ProviderID,
					AccountID:      ac.ID,
					BackendModel:   m.BackendModel,
					Protocol:       m.Protocol,
					MaxConcurrency: int4Ptr(ac.MaxConcurrency),
					MaxRPM:         int4Ptr(ac.MaxRpm),
				})
				refs = append(refs, routeAccountRef{memberIdx: i, acctIdx: acctIdx, active: isActive})
			}
		}

		outMembers[i] = mv
	}

	return preparedGroupHealth{
		members:    outMembers,
		queryCands: queryCands,
		refs:       refs,
	}
}

func finalizePublishedGroupHealth(
	group sqlc.ModelRouteGroup,
	rev sqlc.ModelRouteRevision,
	strategy domain.RouteStrategySnapshot,
	prep preparedGroupHealth,
	fetched healthSnapshotFetch,
	now time.Time,
) *RouteGroupHealthView {
	outMembers := prep.members
	queryCands := prep.queryCands
	refs := prep.refs

	gatewayReachable := false
	gatewayInstanceID := ""
	checkedAt := now
	if fetched.Reachable && len(fetched.Candidates) == len(refs) {
		gatewayReachable = true
		gatewayInstanceID = fetched.GatewayInstanceID
		if !fetched.CheckedAt.IsZero() {
			checkedAt = fetched.CheckedAt.UTC()
		}
		if fetched.BatchCount > 1 && (strategy.Strategy == domain.RouteStrategyDrain || strategy.Strategy == domain.RouteStrategyPaceDrain) {
			reconcileBatchedDrainActive(queryCands, fetched.Candidates, fetched.DrainActiveKey)
		}
		for i, ref := range refs {
			sn := fetched.Candidates[i]
			ac := &outMembers[ref.memberIdx].Accounts[ref.acctIdx]
			ac.Inflight = sn.Inflight
			ac.Queued = sn.Queued
			ac.MaxConcurrency = sn.MaxConcurrency
			ac.RecentRPM = sn.RecentRPM
			ac.MaxRPM = sn.MaxRPM
			ac.DecayedTokens = sn.DecayedTokens
			ac.Sunk = sn.Sunk
			ac.SlowStarts = sn.SlowStarts
			ac.DrainActive = sn.DrainActive
			ac.TTFTMS = sn.TTFTMS
			ac.TPS = sn.TPS
			if sn.Cooldown != nil {
				ac.Cooldown = &RouteCooldownView{
					Scope:            sn.Cooldown.Scope,
					Reason:           sn.Cooldown.Reason,
					By:               sn.Cooldown.By,
					Protocol:         sn.Cooldown.Protocol,
					Until:            sn.Cooldown.Until.UTC(),
					RemainingSeconds: sn.Cooldown.RemainingSeconds,
					Failures:         sn.Cooldown.Failures,
				}
			}
			if !ref.active {
				ac.Status = "disabled"
				continue
			}
			switch {
			case ac.Cooldown != nil && sn.PartialCooldown:
				ac.Status = "degraded"
			case ac.Cooldown != nil:
				ac.Status = "cooling"
			case (ac.MaxConcurrency > 0 && ac.Inflight >= ac.MaxConcurrency) ||
				(ac.MaxRPM > 0 && ac.RecentRPM != nil && *ac.RecentRPM >= ac.MaxRPM) ||
				ac.Queued > 0:
				ac.Status = "busy"
			default:
				ac.Status = "healthy"
			}
		}
	}

	for i := range outMembers {
		mv := &outMembers[i]
		var (
			activeTotal   int
			coolingCount  int
			degradedCount int
			busyCount     int
			healthyCount  int
			ttftSum       int64
			ttftCount     int64
			tpsSum        float64
			tpsCount      int
			earliestUntil *time.Time
			latestUntil   *time.Time
		)
		for _, ac := range mv.Accounts {
			if ac.DrainActive {
				mv.DrainActive = true
			}
			if ac.AccountStatus != domain.AccountStatusActive && ac.AccountStatus != "connection" {
				continue
			}
			activeTotal++
			if ac.TTFTMS != nil {
				ttftSum += *ac.TTFTMS
				ttftCount++
			}
			if ac.TPS != nil {
				tpsSum += *ac.TPS
				tpsCount++
			}
			if ac.Cooldown != nil {
				u := ac.Cooldown.Until
				if earliestUntil == nil || u.Before(*earliestUntil) {
					cp := u
					earliestUntil = &cp
				}
				if latestUntil == nil || u.After(*latestUntil) {
					cp := u
					latestUntil = &cp
				}
			}
			switch ac.Status {
			case "cooling":
				coolingCount++
			case "degraded":
				degradedCount++
			case "busy":
				busyCount++
			case "healthy":
				healthyCount++
			}
		}
		if ttftCount > 0 {
			avg := ttftSum / ttftCount
			mv.TTFTMS = &avg
		}
		if tpsCount > 0 {
			avg := math.Round((tpsSum/float64(tpsCount))*10) / 10
			mv.TPS = &avg
		}

		switch {
		case mv.DisabledReason != "":
			mv.Status = "disabled"
		case activeTotal == 0:
			mv.Status = "no_accounts"
		case !gatewayReachable:
			mv.Status = "unknown"
		case coolingCount == activeTotal:
			mv.Status = "cooling"
			mv.ActiveCooldownUntil = earliestUntil
		case coolingCount > 0 || degradedCount > 0 || busyCount > 0:
			mv.Status = "degraded"
			mv.ActiveCooldownUntil = latestUntil
		case healthyCount == activeTotal:
			mv.Status = "healthy"
		default:
			mv.Status = "degraded"
		}
	}

	revNo := rev.RevisionNo
	return &RouteGroupHealthView{
		RouteGroupID:      group.ID,
		Published:         true,
		RouteGroupStatus:  group.Status,
		RevisionID:        rev.ID,
		RevisionNo:        &revNo,
		Strategy:          strategy.EffectiveStrategy(),
		GatewayReachable:  gatewayReachable,
		GatewayInstanceID: gatewayInstanceID,
		CheckedAt:         checkedAt,
		Members:           outMembers,
	}
}

type healthSnapshotFetch struct {
	Candidates        []gateway.RouteHealthCandidateResult
	DrainActiveKey    string
	GatewayInstanceID string
	CheckedAt         time.Time
	BatchCount        int
	Reachable         bool
}

func (s *ModelRouteGroupService) fetchGlobalHealthSnapshots(
	ctx context.Context,
	tenantID string,
	queries []globalHealthGroupQuery,
) []healthSnapshotFetch {
	results := make([]healthSnapshotFetch, len(queries))
	if s.healthClient == nil || len(queries) == 0 || ctx.Err() != nil {
		return results
	}
	batchClient, supportsBatch := s.healthClient.(ModelRouteHealthBatchClient)
	if !supportsBatch || len(queries) <= 1 {
		allIndices := make([]int, len(queries))
		for i := range queries {
			allIndices[i] = i
		}
		s.fetchGlobalHealthSingleParallel(ctx, tenantID, queries, allIndices, results)
		return results
	}

	type batchChunk struct {
		indices []int
		items   []gateway.RouteHealthBatchItem
	}

	maxSingleItemBytes := maxRouteHealthBatchBytes - routeHealthBatchEnvelopeBytes
	var (
		chunks           []batchChunk
		oversizedIndices []int
		curIndices       []int
		curItems         []gateway.RouteHealthBatchItem
		curCands         int
		curBytes         = routeHealthBatchEnvelopeBytes
	)
	flushChunk := func() {
		if len(curItems) == 0 {
			return
		}
		chunks = append(chunks, batchChunk{indices: curIndices, items: curItems})
		curIndices = nil
		curItems = nil
		curCands = 0
		curBytes = routeHealthBatchEnvelopeBytes
	}

	for i, q := range queries {
		if len(q.queryCands) > maxRouteHealthBatchSize {
			oversizedIndices = append(oversizedIndices, i)
			continue
		}
		item := gateway.RouteHealthBatchItem{
			RevisionID: q.revisionID,
			Strategy:   q.execStrategy,
			Candidates: q.queryCands,
		}
		itemBytes := estimateBatchItemJSONBytes(item)
		if itemBytes > maxSingleItemBytes || curBytes+itemBytes > maxRouteHealthBatchBytes {
			if raw, err := json.Marshal(item); err == nil {
				itemBytes = len(raw) + 1
			}
		}
		if itemBytes > maxSingleItemBytes {
			oversizedIndices = append(oversizedIndices, i)
			continue
		}
		if len(curItems) > 0 && (len(curItems) >= gateway.MaxRouteHealthBatchGroups ||
			curCands+len(item.Candidates) > gateway.MaxRouteHealthBatchCandidates ||
			curBytes+itemBytes > maxRouteHealthBatchBytes) {
			flushChunk()
		}
		curIndices = append(curIndices, i)
		curItems = append(curItems, item)
		curCands += len(item.Candidates)
		curBytes += itemBytes
	}
	flushChunk()

	if len(chunks) == 1 && len(chunks[0].indices) <= 1 {
		singleIndices := append(oversizedIndices, chunks[0].indices...)
		s.fetchGlobalHealthSingleParallel(ctx, tenantID, queries, singleIndices, results)
		return results
	}

	var fallbackIndices []int
	for chunkIdx, ch := range chunks {
		if ctx.Err() != nil {
			break
		}
		resp, err := batchClient.RouteGroupHealthBatch(ctx, gateway.RouteHealthBatchRequest{
			TenantID: tenantID,
			Items:    ch.items,
		})
		if err != nil {
			if errors.Is(err, gateway.ErrRouteHealthBatchUnsupported) {
				for _, rem := range chunks[chunkIdx:] {
					fallbackIndices = append(fallbackIndices, rem.indices...)
				}
				break
			}
			continue
		}
		if len(resp.Items) != len(ch.items) {
			continue
		}
		for j, itemResp := range resp.Items {
			if len(itemResp.Candidates) != len(ch.items[j].Candidates) {
				continue
			}
			results[ch.indices[j]] = healthSnapshotFetch{
				Candidates:        itemResp.Candidates,
				DrainActiveKey:    itemResp.DrainActiveKey,
				GatewayInstanceID: resp.GatewayInstanceID,
				CheckedAt:         resp.CheckedAt,
				BatchCount:        1,
				Reachable:         true,
			}
		}
	}

	if len(fallbackIndices) > 0 || len(oversizedIndices) > 0 {
		singleIndices := make([]int, 0, len(fallbackIndices)+len(oversizedIndices))
		singleIndices = append(singleIndices, fallbackIndices...)
		singleIndices = append(singleIndices, oversizedIndices...)
		s.fetchGlobalHealthSingleParallel(ctx, tenantID, queries, singleIndices, results)
	}
	return results
}

func (s *ModelRouteGroupService) fetchGlobalHealthSingleParallel(
	ctx context.Context,
	tenantID string,
	queries []globalHealthGroupQuery,
	indices []int,
	results []healthSnapshotFetch,
) {
	if len(indices) == 0 || ctx.Err() != nil {
		return
	}
	if len(indices) == 1 {
		idx := indices[0]
		q := queries[idx]
		results[idx] = s.fetchHealthSnapshots(ctx, tenantID, q.revisionID, q.execStrategy, q.queryCands)
		return
	}
	sem := make(chan struct{}, globalHealthConcurrencyLimit)
	var wg sync.WaitGroup
	for _, idx := range indices {
		if ctx.Err() != nil {
			break
		}
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			wg.Wait()
			return
		}
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			defer func() { <-sem }()
			q := queries[i]
			results[i] = s.fetchHealthSnapshots(ctx, tenantID, q.revisionID, q.execStrategy, q.queryCands)
		}(idx)
	}
	wg.Wait()
}

func estimateBatchItemJSONBytes(item gateway.RouteHealthBatchItem) int {
	n := 64 + estimateJSONStringBytes(item.RevisionID) + estimateJSONStringBytes(item.Strategy)
	for i := range item.Candidates {
		c := &item.Candidates[i]
		n += 220 +
			estimateJSONStringBytes(c.ProviderID) +
			estimateJSONStringBytes(c.AccountID) +
			estimateJSONStringBytes(c.BackendModel) +
			estimateJSONStringBytes(c.Protocol) +
			estimateJSONStringBytes(c.Conversion)
	}
	return n
}

func estimateJSONStringBytes(s string) int {
	n := 2 + len(s)
	for i := range len(s) {
		b := s[i]
		if b < 0x20 || b == '"' || b == '\\' || b == '<' || b == '>' || b == '&' || b >= 0x80 {
			n += 5
		}
	}
	return n
}

func (s *ModelRouteGroupService) fetchHealthSnapshots(
	ctx context.Context,
	tenantID, revisionID, execStrategy string,
	queryCands []gateway.RouteHealthCandidateQuery,
) healthSnapshotFetch {
	if len(queryCands) == 0 {
		gwResp, gwErr := s.healthClient.RouteGroupHealth(ctx, gateway.RouteHealthRequest{
			TenantID:   tenantID,
			RevisionID: revisionID,
			Strategy:   execStrategy,
			Candidates: nil,
		})
		if gwErr != nil {
			return healthSnapshotFetch{}
		}
		return healthSnapshotFetch{
			Candidates:        []gateway.RouteHealthCandidateResult{},
			DrainActiveKey:    gwResp.DrainActiveKey,
			GatewayInstanceID: gwResp.GatewayInstanceID,
			CheckedAt:         gwResp.CheckedAt,
			BatchCount:        1,
			Reachable:         true,
		}
	}
	chunks := splitByCountAndJSONBytes(queryCands, maxRouteHealthBatchSize, maxRouteHealthBatchBytes)
	all := make([]gateway.RouteHealthCandidateResult, 0, len(queryCands))
	var (
		drainKey        string
		checkedAt       time.Time
		firstInstanceID string
		multiBatch      = len(chunks) > 1
	)
	for i, chunk := range chunks {
		gwResp, gwErr := s.healthClient.RouteGroupHealth(ctx, gateway.RouteHealthRequest{
			TenantID:   tenantID,
			RevisionID: revisionID,
			Strategy:   execStrategy,
			Candidates: chunk,
		})
		if gwErr != nil || len(gwResp.Candidates) != len(chunk) {
			return healthSnapshotFetch{}
		}
		if multiBatch {
			if gwResp.GatewayInstanceID == "" {
				slog.WarnContext(ctx, "multi-batch route group health response missing gateway_instance_id; refusing to splice unidentified replicas",
					"tenant_id", tenantID, "revision_id", revisionID, "batch", i)
				return healthSnapshotFetch{}
			}
			if firstInstanceID == "" {
				firstInstanceID = gwResp.GatewayInstanceID
			} else if gwResp.GatewayInstanceID != firstInstanceID {
				slog.WarnContext(ctx, "route group health batch hit different gateway replica; refusing to splice mixed snapshots",
					"tenant_id", tenantID, "revision_id", revisionID, "batch", i,
					"first_gateway_instance_id", firstInstanceID, "gateway_instance_id", gwResp.GatewayInstanceID)
				return healthSnapshotFetch{}
			}
		} else if gwResp.GatewayInstanceID != "" {
			firstInstanceID = gwResp.GatewayInstanceID
		}
		if i == 0 {
			drainKey = gwResp.DrainActiveKey
		}
		if !gwResp.CheckedAt.IsZero() {
			checkedAt = gwResp.CheckedAt
		}
		all = append(all, gwResp.Candidates...)
	}
	return healthSnapshotFetch{
		Candidates:        all,
		DrainActiveKey:    drainKey,
		GatewayInstanceID: firstInstanceID,
		CheckedAt:         checkedAt,
		BatchCount:        len(chunks),
		Reachable:         true,
	}
}

func splitByCountAndJSONBytes[T any](items []T, maxCount, maxBytes int) [][]T {
	if len(items) == 0 {
		return nil
	}
	if maxCount < 1 {
		maxCount = 1
	}
	var (
		chunks     [][]T
		start      int
		chunkBytes = routeHealthBatchEnvelopeBytes
	)
	for i := range items {
		raw, err := json.Marshal(items[i])
		itemBytes := len(raw) + 1
		if err != nil {
			itemBytes = 256
		}
		if i > start && (i-start >= maxCount || chunkBytes+itemBytes > maxBytes) {
			chunks = append(chunks, items[start:i])
			start = i
			chunkBytes = routeHealthBatchEnvelopeBytes
		}
		chunkBytes += itemBytes
	}
	chunks = append(chunks, items[start:])
	return chunks
}

func parseOptionalFilter(field string, raw *string, maxLen int) (val string, provided bool, err error) {
	if raw == nil {
		return "", false, nil
	}
	if maxLen > 0 && utf8.RuneCountInString(*raw) > maxLen {
		return "", true, errs.New(errs.CodeInvalidArgument, fmt.Sprintf("%s must be at most %d characters", field, maxLen)).
			WithDetails(map[string]any{"field": field, "max_length": maxLen})
	}
	v := strings.TrimSpace(*raw)
	if v == "" {
		return "", true, errs.New(errs.CodeInvalidArgument, field+" must not be blank").
			WithDetails(map[string]any{"field": field})
	}
	return v, true, nil
}

func mapResetGatewayError(gwErr error, gwResp gateway.RouteResetCooldownResponse) (bool, error) {
	mapped := gatewayCallError(gwErr)
	if mapped == nil {
		return false, nil
	}
	unknown := isOutcomeUnknownGatewayErr(gwErr)
	if unknown {
		mapped = errs.Wrap(errs.CodeUnavailable, "cooldown reset outcome is unknown; refresh health view to verify", gwErr).
			WithDetails(map[string]any{
				"reason":              "outcome_unknown",
				"outcome_unknown":     true,
				"cleared_cooldowns":   gwResp.ClearedCooldowns,
				"cleared_sunk":        gwResp.ClearedSunk,
				"cleared_slow_starts": gwResp.ClearedSlowStarts,
				"drain_reset":         gwResp.DrainReset,
			})
	}
	return unknown, mapped
}

func isOutcomeUnknownGatewayErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, gateway.ErrGatewayReplicaMismatch) {
		return true
	}
	if errors.Is(err, gateway.ErrRouteRevisionConflict) || errors.Is(err, gateway.ErrGatewayInstanceConflict) {
		return false
	}
	return !strings.Contains(err.Error(), "gateway status 4")
}

func reconcileBatchedDrainActive(queryCands []gateway.RouteHealthCandidateQuery, snaps []gateway.RouteHealthCandidateResult, activeKey string) {
	for i := range snaps {
		snaps[i].DrainActive = false
	}
	if activeKey != "" {
		for i, q := range queryCands {
			if q.Usable && q.SnapshotIndex >= 0 && strconv.Itoa(q.SnapshotIndex)+"|"+q.ProviderID+"/"+q.AccountID == activeKey {
				snaps[i].DrainActive = true
				return
			}
		}
	}
	best := -1
	var bestPriority int32
	for i, q := range queryCands {
		if !q.Usable || q.SnapshotIndex < 0 {
			continue
		}
		if best < 0 || q.Priority < bestPriority {
			best = i
			bestPriority = q.Priority
		}
	}
	if best >= 0 && best < len(snaps) {
		snaps[best].DrainActive = true
	}
}

type advisoryLockStore interface {
	WithAdvisoryLock(ctx context.Context, lockKey string, fn func(runner store.SessionTxRunner) error) error
}

func (s *ModelRouteGroupService) withRouteGroupLock(ctx context.Context, lockKey string, fn func(runner store.SessionTxRunner) error) error {
	if ls, ok := s.store.(advisoryLockStore); ok {
		return ls.WithAdvisoryLock(ctx, lockKey, fn)
	}
	return fn(s.store)
}

func (s *ModelRouteGroupService) WithResetPrepareTimeout(d time.Duration) *ModelRouteGroupService {
	s.prepareTimeout = d
	return s
}

func (s *ModelRouteGroupService) resetPrepareTimeout() time.Duration {
	if s.prepareTimeout > 0 {
		return s.prepareTimeout
	}
	return resetCooldownPrepareTimeout
}

func (s *ModelRouteGroupService) ResetCooldown(ctx context.Context, id string, in ResetRouteCooldownInput) (*ResetRouteCooldownView, error) {
	sc, p, err := tenantAuth(ctx, authz.RouteGroupManage)
	if err != nil {
		return nil, fmt.Errorf("reset model route group cooldown: %w", err)
	}

	expectedRevID, _, err := parseOptionalFilter("expected_revision_id", in.ExpectedRevisionID, maxResetFilterIDLength)
	if err != nil {
		return nil, err
	}
	expectedGWInstanceID, _, err := parseOptionalFilter("expected_gateway_instance_id", in.ExpectedGatewayInstanceID, maxResetFilterIDLength)
	if err != nil {
		return nil, err
	}
	memberID, hasMemberID, err := parseOptionalFilter("member_id", in.MemberID, maxResetFilterIDLength)
	if err != nil {
		return nil, err
	}
	var memberIndex int32
	hasMemberIndex := in.MemberIndex != nil
	if hasMemberIndex {
		memberIndex = *in.MemberIndex
		if memberIndex < 0 {
			return nil, errs.New(errs.CodeInvalidArgument, "member_index must be >= 0").
				WithDetails(map[string]any{"field": "member_index"})
		}
	}
	providerID, hasProviderID, err := parseOptionalFilter("provider_id", in.ProviderID, maxResetFilterIDLength)
	if err != nil {
		return nil, err
	}
	accountID, hasAccountID, err := parseOptionalFilter("account_id", in.AccountID, maxResetFilterIDLength)
	if err != nil {
		return nil, err
	}
	backendModel, hasBackendModel, err := parseOptionalFilter("backend_model", in.BackendModel, maxResetFilterModelLength)
	if err != nil {
		return nil, err
	}
	protocol, hasProtocol, err := parseOptionalFilter("protocol", in.Protocol, maxResetFilterProtoLength)
	if err != nil {
		return nil, err
	}
	if hasProtocol {
		if _, ok := wire.ParseProtocol(protocol); !ok {
			return nil, errs.New(errs.CodeInvalidArgument, "invalid protocol").
				WithDetails(map[string]any{"field": "protocol"})
		}
	}
	hasFilter := hasMemberID || hasMemberIndex || hasProviderID || hasAccountID || hasBackendModel || hasProtocol
	if in.DrainOnly {
		if hasFilter {
			return nil, errs.New(errs.CodeInvalidArgument, "drain_only cannot be combined with member or account filters").
				WithDetails(map[string]any{"field": "drain_only"})
		}
		in.ResetDrain = true
	} else if hasAccountID && !hasProviderID && !hasMemberID && !hasMemberIndex {
		return nil, errs.New(errs.CodeInvalidArgument, "provider_id, member_id or member_index is required when account_id is specified").
			WithDetails(map[string]any{"field": "provider_id"})
	}

	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("reset model route group cooldown: %w", err)
	}

	prepareCtx, prepareCancel := context.WithTimeout(ctx, s.resetPrepareTimeout())
	defer prepareCancel()

	var (
		resultView       *ResetRouteCooldownView
		deferredAudit    *audit.Entry
		terminalAuditErr error
		prepared         bool
	)
	runErr := s.withRouteGroupLock(prepareCtx, routeGroupLockKey(sc.TenantID, id), func(runner store.SessionTxRunner) error {
		var (
			group           sqlc.ModelRouteGroup
			rev             sqlc.ModelRouteRevision
			targets         []gateway.RouteResetCooldownTarget
			needDispatch    bool
			correlationID   = ids.New(ids.AuditLog)
			terminalAuditID = ids.New(ids.AuditLog)
		)
		baseAuditParams := func() map[string]any {
			pMap := map[string]any{
				"correlation_id": correlationID,
				"revision_id":    rev.ID,
				"drain_only":     in.DrainOnly,
				"reset_drain":    in.ResetDrain,
				"targets":        len(targets),
			}
			if expectedRevID != "" {
				pMap["expected_revision_id"] = expectedRevID
			}
			if expectedGWInstanceID != "" {
				pMap["expected_gateway_instance_id"] = expectedGWInstanceID
			}
			if hasMemberID {
				pMap["member_id"] = memberID
			}
			if hasMemberIndex {
				pMap["member_index"] = memberIndex
			}
			if hasProviderID {
				pMap["provider_id"] = providerID
			}
			if hasAccountID {
				pMap["account_id"] = accountID
			}
			if hasBackendModel {
				pMap["backend_model"] = backendModel
			}
			if hasProtocol {
				pMap["protocol"] = protocol
			}
			return pMap
		}

		if err := runner.WithScope(prepareCtx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
			var loadErr error
			group, loadErr = loadRouteGroup(prepareCtx, q, sc.TenantID, id, false)
			if loadErr != nil {
				return loadErr
			}
			if !group.PublishedRevisionID.Valid || group.PublishedRevisionID.String == "" {
				return errs.New(errs.CodeInvalidState, "route group has no published revision")
			}
			rev, loadErr = q.GetModelRouteRevision(prepareCtx, sqlc.GetModelRouteRevisionParams{
				TenantID: sc.TenantID, RouteGroupID: group.ID, ID: group.PublishedRevisionID.String,
			})
			if loadErr != nil {
				return notFoundOrCode(loadErr, errs.CodeInvalidState, "route group has no published revision")
			}
			if expectedRevID != "" && rev.ID != expectedRevID {
				return errs.New(errs.CodeConflict, "published revision changed; refresh health view and retry").
					WithDetails(map[string]any{
						"reason":               "revision_changed",
						"expected_revision_id": expectedRevID,
						"current_revision_id":  rev.ID,
					})
			}
			var members []domain.RouteMember
			if err := json.Unmarshal(rev.MembersSnapshot, &members); err != nil {
				return fmt.Errorf("decode members of %s: %w", rev.ID, err)
			}
			_, providerByID, acctsByProvider, loadErr := loadRouteProvidersAndAccounts(prepareCtx, q, sc.TenantID, members)
			if loadErr != nil {
				return loadErr
			}

			if !in.DrainOnly {
				type targetKey struct {
					providerID, accountID, backendModel, protocol string
					protocolExplicit                              bool
				}
				seen := map[targetKey]bool{}
				addTarget := func(t gateway.RouteResetCooldownTarget) {
					k := targetKey{t.ProviderID, t.AccountID, t.BackendModel, t.Protocol, t.ProtocolExplicit}
					if seen[k] {
						return
					}
					seen[k] = true
					targets = append(targets, t)
				}

				for i, m := range members {
					if hasMemberIndex && i != int(memberIndex) {
						continue
					}
					if hasMemberID && m.ID != memberID {
						continue
					}
					if hasProviderID && m.ProviderID != providerID {
						continue
					}
					if hasBackendModel && m.BackendModel != backendModel {
						continue
					}
					pr, found := providerByID[m.ProviderID]
					if !found {
						continue
					}
					isBackendExt := pr.ProviderKind == domain.GatewayKindExternal && pr.Conversion == "backend"
					if hasProtocol && !isBackendExt && m.Protocol != protocol {
						continue
					}
					if pr.ProviderKind == domain.GatewayKindExternal {
						if hasAccountID {
							continue
						}
						targetProto := m.Protocol
						if hasProtocol && isBackendExt {
							targetProto = protocol
						}
						addTarget(gateway.RouteResetCooldownTarget{
							ProviderID:        m.ProviderID,
							AccountID:         "",
							BackendModel:      m.BackendModel,
							Protocol:          targetProto,
							ExternalConnector: true,
							Conversion:        pr.Conversion,
							ProtocolExplicit:  hasProtocol,
						})
						continue
					}
					for _, ac := range acctsByProvider[m.ProviderID] {
						if hasAccountID && ac.ID != accountID {
							continue
						}
						addTarget(gateway.RouteResetCooldownTarget{
							ProviderID:       m.ProviderID,
							AccountID:        ac.ID,
							BackendModel:     m.BackendModel,
							Protocol:         m.Protocol,
							ProtocolExplicit: hasProtocol,
						})
					}
				}

				if hasFilter && len(targets) == 0 {
					return errs.NotFound("route group target")
				}
			}

			if s.healthClient == nil {
				return errGatewayTestUnavailable
			}

			needDispatch = len(targets) > 0 || in.ResetDrain
			if !needDispatch {
				return nil
			}
			return s.audit.Record(prepareCtx, q, audit.Entry{
				Action:       "resetModelRouteGroupCooldownDispatch",
				ResourceType: "model_route_group",
				ResourceID:   group.ID,
				Result:       audit.ResultSuccess,
				Params:       baseAuditParams(),
			})
		}); err != nil {
			return err
		}
		prepared = true

		var gwResp gateway.RouteResetCooldownResponse
		if needDispatch {
			dispatchCtx, dispatchCancel := context.WithTimeout(context.WithoutCancel(ctx), resetCooldownDispatchTimeout)
			var gwErr error
			gwResp, gwErr = s.dispatchResetCooldown(dispatchCtx, sc.TenantID, group.ID, rev.ID, expectedGWInstanceID, p.UserID, correlationID, targets, in.ResetDrain)
			dispatchCancel()
			if unknown, mapped := mapResetGatewayError(gwErr, gwResp); mapped != nil {
				failParams := baseAuditParams()
				failParams["code"] = errs.From(mapped).Code
				failParams["outcome_unknown"] = unknown
				failParams["cleared_cooldowns"] = gwResp.ClearedCooldowns
				failParams["cleared_sunk"] = gwResp.ClearedSunk
				failParams["cleared_slow_starts"] = gwResp.ClearedSlowStarts
				failParams["drain_reset"] = gwResp.DrainReset
				entry := audit.Entry{
					ID:           terminalAuditID,
					Action:       "resetModelRouteGroupCooldown",
					ResourceType: "model_route_group",
					ResourceID:   group.ID,
					Result:       audit.ResultFailure,
					Params:       failParams,
				}
				auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), resetCooldownAuditTimeout)
				aErr := runner.WithScope(auditCtx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(aq *sqlc.Queries) error {
					return s.audit.Record(auditCtx, aq, entry)
				})
				cancel()
				if aErr != nil {
					deferredAudit = &entry
				}
				return mapped
			}
		} else {
			pingResp, pingErr := s.healthClient.RouteGroupHealth(ctx, gateway.RouteHealthRequest{
				TenantID:   sc.TenantID,
				RevisionID: rev.ID,
				Strategy:   domain.RouteStrategyOrder,
				Candidates: nil,
			})
			if mapped := gatewayCallError(pingErr); mapped != nil {
				return mapped
			}
			if expectedGWInstanceID != "" && pingResp.GatewayInstanceID != expectedGWInstanceID {
				return errs.New(errs.CodeConflict, "gateway replica changed; refresh health view and retry").
					WithDetails(map[string]any{"reason": "gateway_instance_changed"})
			}
			if !pingResp.CheckedAt.IsZero() {
				gwResp.ResetAt = pingResp.CheckedAt.UTC()
			} else {
				gwResp.ResetAt = s.clock.Now().UTC()
			}
		}

		params := baseAuditParams()
		params["cleared_cooldowns"] = gwResp.ClearedCooldowns
		params["cleared_sunk"] = gwResp.ClearedSunk
		params["cleared_slow_starts"] = gwResp.ClearedSlowStarts
		params["drain_reset"] = gwResp.DrainReset
		entry := audit.Entry{
			ID:           terminalAuditID,
			Action:       "resetModelRouteGroupCooldown",
			ResourceType: "model_route_group",
			ResourceID:   group.ID,
			Result:       audit.ResultSuccess,
			Params:       params,
		}
		auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), resetCooldownAuditTimeout)
		auditErr := runner.WithScope(auditCtx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(aq *sqlc.Queries) error {
			return s.audit.Record(auditCtx, aq, entry)
		})
		cancel()

		resetAt := gwResp.ResetAt.UTC()
		if resetAt.IsZero() {
			resetAt = s.clock.Now().UTC()
		}
		resultView = &ResetRouteCooldownView{
			RouteGroupID:      group.ID,
			RevisionID:        rev.ID,
			ClearedCooldowns:  gwResp.ClearedCooldowns,
			ClearedSunk:       gwResp.ClearedSunk,
			ClearedSlowStarts: gwResp.ClearedSlowStarts,
			DrainReset:        gwResp.DrainReset,
			ResetAt:           resetAt,
		}
		if auditErr != nil {
			deferredAudit = &entry
			terminalAuditErr = auditErr
			return auditErr
		}
		return nil
	})
	if deferredAudit != nil {
		auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), resetCooldownAuditTimeout)
		retryErr := s.store.WithScope(auditCtx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(aq *sqlc.Queries) error {
			return s.audit.Record(auditCtx, aq, *deferredAudit)
		})
		cancel()
		if retryErr != nil {
			slog.ErrorContext(ctx, "record route cooldown reset audit",
				"route_group_id", deferredAudit.ResourceID, "result", deferredAudit.Result, "error", retryErr)
		} else if terminalAuditErr != nil && errors.Is(runErr, terminalAuditErr) && resultView != nil {
			return resultView, nil
		}
	}
	if runErr != nil {
		if !prepared && ctx.Err() == nil && errors.Is(runErr, context.DeadlineExceeded) {
			return nil, fmt.Errorf("reset model route group cooldown: %w",
				errs.Wrap(errs.CodeUnavailable, "route group is busy; retry shortly", runErr))
		}
		return nil, fmt.Errorf("reset model route group cooldown: %w", runErr)
	}
	return resultView, nil
}

func (s *ModelRouteGroupService) dispatchResetCooldown(
	ctx context.Context,
	tenantID, routeGroupID, revisionID, expectedGWInstanceID, actorUserID, correlationID string,
	targets []gateway.RouteResetCooldownTarget,
	resetDrain bool,
) (gateway.RouteResetCooldownResponse, error) {
	if len(targets) == 0 {
		resp, err := s.healthClient.ResetRouteGroupCooldown(ctx, gateway.RouteResetCooldownRequest{
			TenantID:                  tenantID,
			RouteGroupID:              routeGroupID,
			RevisionID:                revisionID,
			ExpectedGatewayInstanceID: expectedGWInstanceID,
			ActorUserID:               actorUserID,
			CorrelationID:             correlationID,
			Targets:                   nil,
			ResetDrain:                resetDrain,
		})
		if err != nil {
			return resp, err
		}
		if expectedGWInstanceID != "" && resp.GatewayInstanceID != expectedGWInstanceID {
			return resp, fmt.Errorf("%w: drain-only reset expected %s, got %s",
				gateway.ErrGatewayReplicaMismatch, expectedGWInstanceID, resp.GatewayInstanceID)
		}
		return resp, nil
	}
	var (
		total           gateway.RouteResetCooldownResponse
		firstInstanceID = expectedGWInstanceID
		chunks          = splitByCountAndJSONBytes(targets, maxRouteHealthBatchSize, maxRouteHealthBatchBytes)
		multiBatch      = len(chunks) > 1
	)
	for i, chunk := range chunks {
		resp, err := s.healthClient.ResetRouteGroupCooldown(ctx, gateway.RouteResetCooldownRequest{
			TenantID:                  tenantID,
			RouteGroupID:              routeGroupID,
			RevisionID:                revisionID,
			ExpectedGatewayInstanceID: firstInstanceID,
			ActorUserID:               actorUserID,
			CorrelationID:             correlationID,
			Targets:                   chunk,
			ResetDrain:                resetDrain && i == 0,
		})
		if err != nil {
			if i > 0 {
				return total, fmt.Errorf("%w: batch %d failed after batch 0 succeeded: %w",
					gateway.ErrGatewayReplicaMismatch, i, err)
			}
			return total, err
		}
		total.ClearedCooldowns += resp.ClearedCooldowns
		total.ClearedSunk += resp.ClearedSunk
		total.ClearedSlowStarts += resp.ClearedSlowStarts
		total.DrainReset = total.DrainReset || resp.DrainReset
		if !resp.ResetAt.IsZero() {
			total.ResetAt = resp.ResetAt
		}
		if (multiBatch || firstInstanceID != "") && resp.GatewayInstanceID == "" {
			return total, fmt.Errorf("%w: batch %d missing gateway_instance_id", gateway.ErrGatewayReplicaMismatch, i)
		}
		if resp.GatewayInstanceID != "" {
			if firstInstanceID == "" {
				firstInstanceID = resp.GatewayInstanceID
			} else if resp.GatewayInstanceID != firstInstanceID {
				return total, fmt.Errorf("%w: batch 0 hit %s, batch %d hit %s",
					gateway.ErrGatewayReplicaMismatch, firstInstanceID, i, resp.GatewayInstanceID)
			}
		}
	}
	return total, nil
}
