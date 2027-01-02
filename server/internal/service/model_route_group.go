package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pkg/pagination"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type ModelRouteGroupService struct {
	store          Store
	audit          *audit.Recorder
	clock          clock.Clock
	instanceSync   CapabilitySyncer
	healthClient   ModelRouteHealthClient
	piiClient      PIITestClient
	prepareTimeout time.Duration
	failedPlugins  []string
}

func NewModelRouteGroupService(s Store, rec *audit.Recorder, c clock.Clock) *ModelRouteGroupService {
	return &ModelRouteGroupService{store: s, audit: rec, clock: c}
}

func applyActiveContinuationCounts(revs []*RouteRevision, rows []sqlc.CountActiveModelContinuationsByRevisionRow) {
	counts := make(map[string]int64, len(rows))
	for _, r := range rows {
		counts[r.RevisionID] = r.Active
	}
	for _, r := range revs {
		n := counts[r.ID]
		r.ActiveContinuations = &n
	}
}

type RouteGroupInput struct {
	Name, ModelSlug, Description, Strategy, Status *string
	ManagedMode                                    *string
	PIIMaskingOverride                             *string
	AffinityMode, SinkMode, ManualMemberRef        *string
	FirstTokenTimeoutSec, PatienceSec              *int32
	Members                                        *[]domain.RouteMember
	AllowedProjectIDs                              *[]string
	ContentRoutingSet                              bool
	ContentRouting                                 *domain.ContentRoutingPolicy
	ExpectedVersion                                *int64
	Publish                                        bool
}

func (s *ModelRouteGroupService) manage(ctx context.Context, fn func(q *sqlc.Queries, tenantID, userID string) error) error {
	if err := withGatewayAction(ctx, s.store, authz.RouteGroupManage, fn); err != nil {
		return fmt.Errorf("model route group: %w", err)
	}
	return nil
}

func (s *ModelRouteGroupService) manageReadBatch(ctx context.Context, steps ...func(q *sqlc.Queries, tenantID, userID string) error) error {
	if err := withGatewayReadBatch(ctx, s.store, authz.RouteGroupManage, steps...); err != nil {
		return fmt.Errorf("model route group: %w", err)
	}
	return nil
}

func (s *ModelRouteGroupService) change(ctx context.Context, fn func(q *sqlc.Queries, tenantID, userID string) error) error {
	if err := withGatewayChange(ctx, s.store, s.instanceSync, authz.RouteGroupManage, func(q *sqlc.Queries, tenantID, userID string) error {
		if err := q.LockTenantModelRouteAutoGroups(ctx, tenantID); err != nil {
			return err
		}
		return fn(q, tenantID, userID)
	}); err != nil {
		if isLockNotAvailable(err) {
			return fmt.Errorf("model route group: %w", errs.Wrap(errs.CodeUnavailable, "route group is busy; retry shortly", err))
		}
		return fmt.Errorf("model route group: %w", err)
	}
	return nil
}

func (s *ModelRouteGroupService) changeConditional(ctx context.Context, fn func(q *sqlc.Queries, tenantID, userID string) (bool, error)) error {
	var changedTenantID string
	if err := withTenantTx(ctx, s.store, authz.RouteGroupManage, func(q *sqlc.Queries, tx pgx.Tx, sc store.Scope, _ authz.Principal) error {
		if err := q.LockTenantModelRouteAutoGroups(ctx, sc.TenantID); err != nil {
			return err
		}
		needsSync, err := fn(q, sc.TenantID, sc.UserID)
		if err != nil {
			return err
		}
		changedTenantID = sc.TenantID
		if needsSync && s.instanceSync != nil {
			if err := s.instanceSync.EnqueueCapabilitySync(ctx, tx, sc.TenantID, ""); err != nil {
				return err
			}
		}
		return notifyModelGatewayConfigChangedTx(ctx, tx, sc.TenantID)
	}); err != nil {
		if isLockNotAvailable(err) {
			return fmt.Errorf("model route group: %w", errs.Wrap(errs.CodeUnavailable, "route group is busy; retry shortly", err))
		}
		return fmt.Errorf("model route group: %w", err)
	}
	if changedTenantID != "" {
		invalidateModelGatewayCache(changedTenantID)
	}
	return nil
}

func (s *ModelRouteGroupService) SetInstanceSyncer(syncer CapabilitySyncer) { s.instanceSync = syncer }

func routeGroupLockKey(tenantID, id string) string {
	return "opengent.model_route_group:" + tenantID + ":" + id
}

func isLockNotAvailable(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && (pgErr.Code == "55P03" || pgErr.Code == "40P01")
}

func routeGroupLockTimeoutMS(ctx context.Context, base time.Duration) int32 {
	d := base
	if d <= 0 {
		d = resetCooldownPrepareTimeout
	}
	if deadline, ok := ctx.Deadline(); ok {
		if rem := time.Until(deadline); rem < d {
			d = rem
		}
	}
	ms := max(d.Milliseconds(), 1)
	if ms > 50 {
		ms -= 10
	}
	if ms > 300_000 {
		ms = 300_000
	}
	return int32(ms) //nolint:gosec // bounded to [1, 300000]
}

func lockRouteGroupForUpdate(ctx context.Context, q *sqlc.Queries, tenantID, id string, baseTimeout time.Duration) (sqlc.ModelRouteGroup, error) {
	var g sqlc.ModelRouteGroup
	prevSetting, err := q.GetLocalLockTimeout(ctx)
	if err != nil {
		return g, err
	}
	prevMS := store.ParsePGLockTimeoutMS(prevSetting)
	wantMS := int64(routeGroupLockTimeoutMS(ctx, baseTimeout))
	changed := false
	if prevMS == 0 || wantMS < prevMS {
		if err := q.SetLocalLockTimeout(ctx, fmt.Sprintf("%dms", wantMS)); err != nil {
			return g, err
		}
		changed = true
	}
	if err := q.LockModelRouteGroup(ctx, sqlc.LockModelRouteGroupParams{TenantID: tenantID, ID: id}); err != nil {
		if isLockNotAvailable(err) {
			return g, errs.Wrap(errs.CodeUnavailable, "route group is busy; retry shortly", err)
		}
		return g, err
	}
	g, err = q.GetModelRouteGroupForUpdate(ctx, sqlc.GetModelRouteGroupForUpdateParams{TenantID: tenantID, ID: id})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return g, errs.NotFound("model route group")
		}
		if isLockNotAvailable(err) {
			return g, errs.Wrap(errs.CodeUnavailable, "route group is busy; retry shortly", err)
		}
		return g, err
	}
	if changed {
		if err := q.SetLocalLockTimeout(ctx, prevSetting); err != nil {
			return g, err
		}
	}
	return g, nil
}

func (s *ModelRouteGroupService) loadRouteGroupForUpdate(ctx context.Context, q *sqlc.Queries, tenantID, id string) (sqlc.ModelRouteGroup, error) {
	return lockRouteGroupForUpdate(ctx, q, tenantID, id, s.resetPrepareTimeout())
}

func lockRouteGroupsForUpdateBatch(
	ctx context.Context,
	q *sqlc.Queries,
	tenantID string,
	groupIDs []string,
	baseTimeout time.Duration,
) (map[string]sqlc.ModelRouteGroup, error) {
	out := make(map[string]sqlc.ModelRouteGroup, len(groupIDs))
	if len(groupIDs) == 0 {
		return out, nil
	}
	sortedIDs := slices.Clone(groupIDs)
	slices.Sort(sortedIDs)
	sortedIDs = slices.Compact(sortedIDs)

	prevSetting, err := q.GetLocalLockTimeout(ctx)
	if err != nil {
		return nil, err
	}
	prevMS := store.ParsePGLockTimeoutMS(prevSetting)
	wantMS := int64(routeGroupLockTimeoutMS(ctx, baseTimeout))
	changed := false
	if prevMS == 0 || wantMS < prevMS {
		if err := q.SetLocalLockTimeout(ctx, fmt.Sprintf("%dms", wantMS)); err != nil {
			return nil, err
		}
		changed = true
	}
	if len(sortedIDs) == 1 {
		err = q.LockModelRouteGroup(ctx, sqlc.LockModelRouteGroupParams{TenantID: tenantID, ID: sortedIDs[0]})
	} else {
		err = q.LockModelRouteGroupsBatch(ctx, sqlc.LockModelRouteGroupsBatchParams{TenantID: tenantID, Ids: sortedIDs})
	}
	if err != nil {
		if isLockNotAvailable(err) {
			return nil, errs.Wrap(errs.CodeUnavailable, "route group is busy; retry shortly", err)
		}
		return nil, err
	}
	rows, err := q.ListModelRouteGroupsForUpdateByIDs(ctx, sqlc.ListModelRouteGroupsForUpdateByIDsParams{
		TenantID: tenantID,
		Ids:      sortedIDs,
	})
	if err != nil {
		if isLockNotAvailable(err) {
			return nil, errs.Wrap(errs.CodeUnavailable, "route group is busy; retry shortly", err)
		}
		return nil, err
	}
	if changed {
		if err := q.SetLocalLockTimeout(ctx, prevSetting); err != nil {
			return nil, err
		}
	}
	for _, g := range rows {
		out[g.ID] = g
	}
	return out, nil
}

func loadRouteGroup(ctx context.Context, q *sqlc.Queries, tenantID, id string, forUpdate bool) (sqlc.ModelRouteGroup, error) {
	var g sqlc.ModelRouteGroup
	var err error
	if forUpdate {
		if err = q.LockModelRouteGroup(ctx, sqlc.LockModelRouteGroupParams{TenantID: tenantID, ID: id}); err != nil {
			if isLockNotAvailable(err) {
				return g, errs.Wrap(errs.CodeUnavailable, "route group is busy; retry shortly", err)
			}
			return g, err
		}
		g, err = q.GetModelRouteGroupForUpdate(ctx, sqlc.GetModelRouteGroupForUpdateParams{TenantID: tenantID, ID: id})
	} else {
		g, err = q.GetModelRouteGroup(ctx, sqlc.GetModelRouteGroupParams{TenantID: tenantID, ID: id})
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return g, errs.NotFound("model route group")
	}
	if isLockNotAvailable(err) {
		return g, errs.Wrap(errs.CodeUnavailable, "route group is busy; retry shortly", err)
	}
	return g, err
}

func routeGroupView(ctx context.Context, q *sqlc.Queries, g sqlc.ModelRouteGroup) (*RouteGroup, error) {
	rows, err := q.ListModelRouteMembers(ctx, sqlc.ListModelRouteMembersParams{TenantID: g.TenantID, RouteGroupID: g.ID})
	if err != nil {
		return nil, fmt.Errorf("load members of %s: %w", g.ID, err)
	}
	members := make([]domain.RouteMember, 0, len(rows))
	for _, r := range rows {
		enabled := r.Enabled
		members = append(members, domain.RouteMember{
			ID: r.ID, ProviderID: r.ProviderID, BackendModel: r.BackendModel, BackendRouteRef: r.BackendRouteRef, Protocol: r.Protocol,
			Priority: r.Priority, Weight: r.Weight, Enabled: &enabled, ReasoningEffort: r.ReasoningEffort,
		})
	}
	return newRouteGroup(g, members), nil
}

func revisionView(r sqlc.ModelRouteRevision) (*RouteRevision, error) {
	var strategy domain.RouteStrategySnapshot
	if err := json.Unmarshal(r.StrategySnapshot, &strategy); err != nil {
		return nil, fmt.Errorf("decode strategy of %s: %w", r.ID, err)
	}
	var members []domain.RouteMember
	if err := json.Unmarshal(r.MembersSnapshot, &members); err != nil {
		return nil, fmt.Errorf("decode members of %s: %w", r.ID, err)
	}
	return newRouteRevision(r, strategy, members), nil
}

func lookupCatalog(ctx context.Context, q *sqlc.Queries, tenantID string, m domain.RouteMember) (sqlc.ModelGatewayProvider, *sqlc.ModelCatalogEntry, error) {
	p, err := q.GetModelGatewayProviderForShare(ctx, sqlc.GetModelGatewayProviderForShareParams{TenantID: tenantID, ID: m.ProviderID})
	if errors.Is(err, pgx.ErrNoRows) {
		return p, nil, nil
	}
	if err != nil {
		return p, nil, err
	}
	e, err := q.FindModelCatalogEntryForShare(ctx, sqlc.FindModelCatalogEntryForShareParams{
		TenantID: tenantID, ProviderID: m.ProviderID, BackendModel: m.BackendModel, BackendRouteRef: m.BackendRouteRef,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return p, nil, nil
	}
	if err != nil {
		return p, nil, err
	}
	return p, &e, nil
}

type catalogMemberKey struct {
	providerID      string
	backendModel    string
	backendRouteRef string
}

func batchLookupCatalog(
	ctx context.Context,
	q *sqlc.Queries,
	tenantID string,
	members []domain.RouteMember,
	forShare bool,
) (map[string]sqlc.ModelGatewayProvider, map[catalogMemberKey]sqlc.ModelCatalogEntry, error) {
	providers := make(map[string]sqlc.ModelGatewayProvider)
	entries := make(map[catalogMemberKey]sqlc.ModelCatalogEntry)
	if len(members) == 0 {
		return providers, entries, nil
	}
	providerIDs := make([]string, 0, len(members))
	seenProv := make(map[string]struct{}, len(members))
	keyProvIDs := make([]string, 0, len(members))
	keyModels := make([]string, 0, len(members))
	keyRefs := make([]string, 0, len(members))
	seenKeys := make(map[catalogMemberKey]struct{}, len(members))
	for _, m := range members {
		if _, ok := seenProv[m.ProviderID]; !ok {
			seenProv[m.ProviderID] = struct{}{}
			providerIDs = append(providerIDs, m.ProviderID)
		}
		k := catalogMemberKey{providerID: m.ProviderID, backendModel: m.BackendModel, backendRouteRef: m.BackendRouteRef}
		if _, ok := seenKeys[k]; !ok {
			seenKeys[k] = struct{}{}
			keyProvIDs = append(keyProvIDs, m.ProviderID)
			keyModels = append(keyModels, m.BackendModel)
			keyRefs = append(keyRefs, m.BackendRouteRef)
		}
	}
	slices.Sort(providerIDs)
	var (
		pRows []sqlc.ModelGatewayProvider
		err   error
	)
	if forShare {
		pRows, err = q.ListModelGatewayProvidersForShareByIDs(ctx, sqlc.ListModelGatewayProvidersForShareByIDsParams{
			TenantID: tenantID,
			Ids:      providerIDs,
		})
	} else {
		pRows, err = q.ListModelGatewayProvidersByIDs(ctx, sqlc.ListModelGatewayProvidersByIDsParams{
			TenantID: tenantID,
			Ids:      providerIDs,
		})
	}
	if err != nil {
		return nil, nil, err
	}
	for _, p := range pRows {
		providers[p.ID] = p
	}
	if len(providers) == 0 {
		return providers, entries, nil
	}
	var eRows []sqlc.ModelCatalogEntry
	if forShare {
		eRows, err = q.ListModelCatalogEntriesForShareByKeys(ctx, sqlc.ListModelCatalogEntriesForShareByKeysParams{
			TenantID:         tenantID,
			ProviderIds:      keyProvIDs,
			BackendModels:    keyModels,
			BackendRouteRefs: keyRefs,
		})
	} else {
		eRows, err = q.ListModelCatalogEntriesByKeys(ctx, sqlc.ListModelCatalogEntriesByKeysParams{
			TenantID:         tenantID,
			ProviderIds:      keyProvIDs,
			BackendModels:    keyModels,
			BackendRouteRefs: keyRefs,
		})
	}
	if err != nil {
		return nil, nil, err
	}
	for _, e := range eRows {
		k := catalogMemberKey{providerID: e.ProviderID, backendModel: e.BackendModel, backendRouteRef: e.BackendRouteRef}
		entries[k] = e
	}
	return providers, entries, nil
}

func insertModelRouteMembersBatch(ctx context.Context, q *sqlc.Queries, tenantID, groupID string, members []domain.RouteMember) error {
	if len(members) == 0 {
		return nil
	}
	params := sqlc.CreateModelRouteMembersBatchParams{
		Ids:              make([]string, len(members)),
		TenantID:         tenantID,
		RouteGroupID:     groupID,
		ProviderIds:      make([]string, len(members)),
		BackendModels:    make([]string, len(members)),
		BackendRouteRefs: make([]string, len(members)),
		Protocols:        make([]string, len(members)),
		Priorities:       make([]int32, len(members)),
		Weights:          make([]int32, len(members)),
		Enableds:         make([]bool, len(members)),
		ReasoningEfforts: make([]string, len(members)),
	}
	for i, m := range members {
		params.Ids[i] = m.ID
		params.ProviderIds[i] = m.ProviderID
		params.BackendModels[i] = m.BackendModel
		params.BackendRouteRefs[i] = m.BackendRouteRef
		params.Protocols[i] = m.Protocol
		params.Priorities[i] = m.Priority
		params.Weights[i] = m.Weight
		params.Enableds[i] = m.IsEnabled()
		params.ReasoningEfforts[i] = m.ReasoningEffort
	}
	return q.CreateModelRouteMembersBatch(ctx, params)
}

type routeGroupMembersBatchItem struct {
	groupID string
	members []domain.RouteMember
}

func insertModelRouteMembersMultiGroupBatch(ctx context.Context, q *sqlc.Queries, tenantID string, items []routeGroupMembersBatchItem) error {
	total := 0
	nonEmptyCount := 0
	var single routeGroupMembersBatchItem
	for _, it := range items {
		if len(it.members) == 0 {
			continue
		}
		total += len(it.members)
		nonEmptyCount++
		single = it
	}
	if total == 0 {
		return nil
	}
	if nonEmptyCount == 1 {
		return insertModelRouteMembersBatch(ctx, q, tenantID, single.groupID, single.members)
	}
	params := sqlc.CreateModelRouteMembersMultiGroupBatchParams{
		Ids:              make([]string, 0, total),
		TenantID:         tenantID,
		RouteGroupIds:    make([]string, 0, total),
		ProviderIds:      make([]string, 0, total),
		BackendModels:    make([]string, 0, total),
		BackendRouteRefs: make([]string, 0, total),
		Protocols:        make([]string, 0, total),
		Priorities:       make([]int32, 0, total),
		Weights:          make([]int32, 0, total),
		Enableds:         make([]bool, 0, total),
		ReasoningEfforts: make([]string, 0, total),
	}
	for _, it := range items {
		for _, m := range it.members {
			params.Ids = append(params.Ids, m.ID)
			params.RouteGroupIds = append(params.RouteGroupIds, it.groupID)
			params.ProviderIds = append(params.ProviderIds, m.ProviderID)
			params.BackendModels = append(params.BackendModels, m.BackendModel)
			params.BackendRouteRefs = append(params.BackendRouteRefs, m.BackendRouteRef)
			params.Protocols = append(params.Protocols, m.Protocol)
			params.Priorities = append(params.Priorities, m.Priority)
			params.Weights = append(params.Weights, m.Weight)
			params.Enableds = append(params.Enableds, m.IsEnabled())
			params.ReasoningEfforts = append(params.ReasoningEfforts, m.ReasoningEffort)
		}
	}
	return q.CreateModelRouteMembersMultiGroupBatch(ctx, params)
}

func safeInt32(n int) int32 {
	if n > math.MaxInt32 {
		return math.MaxInt32
	}
	if n < math.MinInt32 {
		return math.MinInt32
	}
	return int32(n)
}

func marshalStringSliceJSON(xs []string) (string, error) {
	if len(xs) == 0 {
		return "[]", nil
	}
	raw, err := json.Marshal(xs)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

type routeGroupDraftUpdate struct {
	VersionDelta         int32
	SetStrategy          bool
	Strategy             string
	SetStatus            bool
	Status               string
	SetManualMemberRef   bool
	ManualMemberRef      string
	SetAllowedProjectIDs bool
	AllowedProjectIDs    []string
	SetContentRouting    bool
	ContentRouting       []byte
	KeepPublishedClean   bool
}

type routeGroupDraftBatchBuilder struct {
	params  sqlc.UpdateModelRouteGroupsDraftBatchParams
	seenIDs map[string]struct{}
}

func newRouteGroupDraftBatchBuilder(tenantID string, capacity int) *routeGroupDraftBatchBuilder {
	return &routeGroupDraftBatchBuilder{
		params: sqlc.UpdateModelRouteGroupsDraftBatchParams{
			TenantID:              tenantID,
			Ids:                   make([]string, 0, capacity),
			ExpectedVersions:      make([]int64, 0, capacity),
			VersionDeltas:         make([]int32, 0, capacity),
			SetStrategies:         make([]bool, 0, capacity),
			Strategies:            make([]string, 0, capacity),
			SetStatuses:           make([]bool, 0, capacity),
			Statuses:              make([]string, 0, capacity),
			SetManualMemberRefs:   make([]bool, 0, capacity),
			ManualMemberRefs:      make([]string, 0, capacity),
			SetAllowedProjectIds:  make([]bool, 0, capacity),
			AllowedProjectIdsJson: make([]string, 0, capacity),
			SetContentRoutings:    make([]bool, 0, capacity),
			ContentRoutings:       make([]string, 0, capacity),
			KeepPublishedCleans:   make([]bool, 0, capacity),
		},
		seenIDs: make(map[string]struct{}, capacity),
	}
}

func (b *routeGroupDraftBatchBuilder) add(id string, expectedVersion int64, upd routeGroupDraftUpdate) error {
	if _, dup := b.seenIDs[id]; dup {
		return invalidArgument("route_group_id", fmt.Errorf("duplicate route group %s in draft batch", id))
	}
	b.seenIDs[id] = struct{}{}
	delta := upd.VersionDelta
	if delta <= 0 {
		delta = 1
	}
	allowedJSON := "[]"
	if upd.SetAllowedProjectIDs {
		var err error
		if allowedJSON, err = marshalStringSliceJSON(upd.AllowedProjectIDs); err != nil {
			return err
		}
	}
	crJSON := "{}"
	if upd.SetContentRouting && len(upd.ContentRouting) > 0 {
		crJSON = string(upd.ContentRouting)
	}
	b.params.Ids = append(b.params.Ids, id)
	b.params.ExpectedVersions = append(b.params.ExpectedVersions, expectedVersion)
	b.params.VersionDeltas = append(b.params.VersionDeltas, delta)
	b.params.SetStrategies = append(b.params.SetStrategies, upd.SetStrategy)
	b.params.Strategies = append(b.params.Strategies, upd.Strategy)
	b.params.SetStatuses = append(b.params.SetStatuses, upd.SetStatus)
	b.params.Statuses = append(b.params.Statuses, upd.Status)
	b.params.SetManualMemberRefs = append(b.params.SetManualMemberRefs, upd.SetManualMemberRef)
	b.params.ManualMemberRefs = append(b.params.ManualMemberRefs, upd.ManualMemberRef)
	b.params.SetAllowedProjectIds = append(b.params.SetAllowedProjectIds, upd.SetAllowedProjectIDs)
	b.params.AllowedProjectIdsJson = append(b.params.AllowedProjectIdsJson, allowedJSON)
	b.params.SetContentRoutings = append(b.params.SetContentRoutings, upd.SetContentRouting)
	b.params.ContentRoutings = append(b.params.ContentRoutings, crJSON)
	b.params.KeepPublishedCleans = append(b.params.KeepPublishedCleans, upd.KeepPublishedClean)
	return nil
}

func (b *routeGroupDraftBatchBuilder) execute(ctx context.Context, q *sqlc.Queries) (map[string]sqlc.ModelRouteGroup, error) {
	out := make(map[string]sqlc.ModelRouteGroup, len(b.params.Ids))
	if len(b.params.Ids) == 0 {
		return out, nil
	}
	rows, err := q.UpdateModelRouteGroupsDraftBatch(ctx, b.params)
	if err != nil {
		return nil, err
	}
	for _, g := range rows {
		out[g.ID] = g
	}
	if len(out) != len(b.params.Ids) {
		for i, id := range b.params.Ids {
			if _, ok := out[id]; !ok {
				return nil, versionConflict(b.params.ExpectedVersions[i])
			}
		}
	}
	return out, nil
}

func validateMembersAgainstCatalog(
	members []domain.RouteMember,
	providersByID map[string]sqlc.ModelGatewayProvider,
	entriesByKey map[catalogMemberKey]sqlc.ModelCatalogEntry,
) error {
	for i, m := range members {
		field := fmt.Sprintf("members[%d]", i)
		p, ok := providersByID[m.ProviderID]
		if !ok || p.ID == "" {
			return invalidArgument(field+".provider_id", fmt.Errorf("provider %s does not exist", m.ProviderID))
		}
		e, hasEntry := entriesByKey[catalogMemberKey{providerID: m.ProviderID, backendModel: m.BackendModel, backendRouteRef: m.BackendRouteRef}]
		if !hasEntry {
			return invalidArgument(field+".backend_model", fmt.Errorf("model %s is not in the catalog of %s", m.BackendModel, m.ProviderID))
		}
		if !slices.Contains(e.Protocols, m.Protocol) {
			return invalidArgument(field+".protocol", fmt.Errorf("the catalog entry does not support protocol %s", m.Protocol))
		}
	}
	return nil
}

func groupRouteMembersByGroupID(rows []sqlc.ModelRouteMember) map[string][]domain.RouteMember {
	byGroup := make(map[string][]domain.RouteMember)
	for _, r := range rows {
		enabled := r.Enabled
		byGroup[r.RouteGroupID] = append(byGroup[r.RouteGroupID], domain.RouteMember{
			ID: r.ID, ProviderID: r.ProviderID, BackendModel: r.BackendModel, BackendRouteRef: r.BackendRouteRef,
			Protocol: r.Protocol, Priority: r.Priority, Weight: r.Weight, Enabled: &enabled, ReasoningEffort: r.ReasoningEffort,
		})
	}
	return byGroup
}

func replaceMembers(ctx context.Context, q *sqlc.Queries, tenantID, groupID string, members []domain.RouteMember) ([]domain.RouteMember, map[string]string, error) {
	existingRows, err := q.ListModelRouteMembers(ctx, sqlc.ListModelRouteMembersParams{TenantID: tenantID, RouteGroupID: groupID})
	if err != nil {
		return nil, nil, err
	}
	existingIDs := make(map[string]bool, len(existingRows))
	for _, r := range existingRows {
		existingIDs[r.ID] = true
	}
	providersByID, entriesByKey, err := batchLookupCatalog(ctx, q, tenantID, members, true)
	if err != nil {
		return nil, nil, err
	}
	if err := validateMembersAgainstCatalog(members, providersByID, entriesByKey); err != nil {
		return nil, nil, err
	}
	if err := q.DeleteModelRouteMembers(ctx, sqlc.DeleteModelRouteMembersParams{TenantID: tenantID, RouteGroupID: groupID}); err != nil {
		return nil, nil, err
	}
	out := make([]domain.RouteMember, len(members))
	idMap := make(map[string]string, len(members))
	usedIDs := make(map[string]bool, len(members))
	for i, m := range members {
		origID := m.ID
		id := origID
		if id == "" || !existingIDs[id] || usedIDs[id] {
			id = ids.New(ids.ModelRouteMember)
		}
		usedIDs[id] = true
		if origID != "" {
			if _, seen := idMap[origID]; !seen {
				idMap[origID] = id
			}
		}
		enabled := m.IsEnabled()
		m.ID = id
		m.Enabled = &enabled
		out[i] = m
	}
	if err := insertModelRouteMembersBatch(ctx, q, tenantID, groupID, out); err != nil {
		return nil, nil, err
	}
	return out, idMap, nil
}

type normalizedGroup struct {
	name, slug, description, strategy       string
	piiMaskingOverride                      string
	affinityMode, sinkMode, manualMemberRef string
	firstTokenTimeoutSec, patienceSec       int32
	members                                 []domain.RouteMember
	contentRouting                          *domain.ContentRoutingPolicy
}

func normalizeRouteGroup(in RouteGroupInput) (normalizedGroup, error) {
	var out normalizedGroup
	var err error
	if in.Name != nil {
		if out.name, err = domain.NormalizeName(*in.Name); err != nil {
			return out, invalidArgument("name", err)
		}
	}
	if in.ModelSlug != nil {
		if out.slug, err = domain.NormalizeModelSlug(*in.ModelSlug); err != nil {
			return out, gatewayFieldErr(err)
		}
	}
	if in.Description != nil {
		if err := domain.ValidateDescription(*in.Description); err != nil {
			return out, invalidArgument("description", err)
		}
		out.description = *in.Description
	}
	if in.Strategy != nil {
		if err := domain.ValidateRouteStrategy(*in.Strategy); err != nil {
			return out, gatewayFieldErr(err)
		}
		out.strategy = *in.Strategy
	}
	if in.AffinityMode != nil {
		if err := domain.ValidateRouteAffinity(*in.AffinityMode); err != nil {
			return out, gatewayFieldErr(err)
		}
		out.affinityMode = *in.AffinityMode
	}
	if in.SinkMode != nil {
		if err := domain.ValidateRouteSink(*in.SinkMode); err != nil {
			return out, gatewayFieldErr(err)
		}
		out.sinkMode = *in.SinkMode
	}
	if in.FirstTokenTimeoutSec != nil {
		if err := domain.ValidateFirstTokenTimeout(*in.FirstTokenTimeoutSec); err != nil {
			return out, gatewayFieldErr(err)
		}
		out.firstTokenTimeoutSec = *in.FirstTokenTimeoutSec
	}
	if in.PatienceSec != nil {
		if err := domain.ValidatePatience(*in.PatienceSec); err != nil {
			return out, gatewayFieldErr(err)
		}
		out.patienceSec = *in.PatienceSec
	}
	if in.ManualMemberRef != nil {
		ref := strings.TrimSpace(*in.ManualMemberRef)
		if len(ref) > 64 || strings.IndexFunc(ref, unicode.IsControl) >= 0 {
			return out, invalidArgument("manual_member_ref", errors.New("must be at most 64 characters without control characters"))
		}
		out.manualMemberRef = ref
	}
	if in.PIIMaskingOverride != nil {
		ov := domain.NormalizeRoutePIIOverride(*in.PIIMaskingOverride)
		if !domain.ValidRoutePIIOverride(ov) {
			return out, invalidArgument("pii_masking_override", errors.New("must be inherit, force_on or bypass"))
		}
		out.piiMaskingOverride = ov
	}
	if in.Members != nil {
		if out.members, err = domain.NormalizeRouteMembers(*in.Members); err != nil {
			return out, gatewayFieldErr(err)
		}
	}
	if in.ContentRoutingSet {
		memberCount := -1
		if in.Members != nil {
			memberCount = len(out.members)
		}
		if out.contentRouting, err = domain.NormalizeContentRouting(in.ContentRouting, memberCount); err != nil {
			return out, gatewayFieldErr(err)
		}
	}
	return out, nil
}

func routeGroupConflict(err error) error {
	if isUniqueViolation(err) {
		return errs.New(errs.CodeConflict, "a route group with this name or model slug already exists").
			WithDetails(map[string]any{"field": "name"})
	}
	return err
}

func (s *ModelRouteGroupService) List(ctx context.Context, pageSize int, pageToken string) (*Page[*RouteGroup], error) {
	at, after, size, err := pageArgs(pageToken, pageSize)
	if err != nil {
		return nil, err
	}
	limit := pageLimit(size)
	var (
		out  Page[*RouteGroup]
		rows []sqlc.ModelRouteGroup
	)
	if err := s.manageReadBatch(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		got, err := q.ListModelRouteGroups(ctx, sqlc.ListModelRouteGroupsParams{
			TenantID: tenantID, AfterCreatedAt: at, AfterID: after, PageLimit: limit,
		})
		if err != nil {
			return err
		}
		rows = got
		return nil
	}); err != nil {
		return &out, err
	}
	rows, nextToken := paginate(rows, size, func(r sqlc.ModelRouteGroup) (time.Time, string) { return r.CreatedAt.Time, r.ID })
	items := make([]*RouteGroup, len(rows))
	if len(rows) == 0 {
		out = Page[*RouteGroup]{Items: items, NextPageToken: nextToken}
		return &out, nil
	}
	groupIDs := make([]string, len(rows))
	for i, r := range rows {
		groupIDs[i] = r.ID
	}
	var memberRows []sqlc.ModelRouteMember
	if err := s.manageReadBatch(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		got, err := q.ListModelRouteMembersByGroups(ctx, sqlc.ListModelRouteMembersByGroupsParams{
			TenantID:      tenantID,
			RouteGroupIds: groupIDs,
		})
		if err != nil {
			return fmt.Errorf("load route members batch: %w", err)
		}
		memberRows = got
		return nil
	}); err != nil {
		return &out, err
	}
	byGroup := groupRouteMembersByGroupID(memberRows)
	for i, r := range rows {
		members := byGroup[r.ID]
		if members == nil {
			members = []domain.RouteMember{}
		}
		items[i] = newRouteGroup(r, members)
	}
	out = Page[*RouteGroup]{Items: items, NextPageToken: nextToken}
	return &out, nil
}

func (s *ModelRouteGroupService) Get(ctx context.Context, id string) (*RouteGroup, error) {
	var (
		g          sqlc.ModelRouteGroup
		memberRows []sqlc.ModelRouteMember
	)
	err := s.manageReadBatch(ctx,
		func(q *sqlc.Queries, tenantID, _ string) error {
			got, err := loadRouteGroup(ctx, q, tenantID, id, false)
			if err != nil {
				return err
			}
			g = got
			return nil
		},
		func(q *sqlc.Queries, tenantID, _ string) error {
			got, err := q.ListModelRouteMembers(ctx, sqlc.ListModelRouteMembersParams{
				TenantID:     tenantID,
				RouteGroupID: id,
			})
			if err != nil {
				return fmt.Errorf("load members of %s: %w", id, err)
			}
			memberRows = got
			return nil
		},
	)
	if err != nil {
		return nil, err
	}
	return newRouteGroup(g, rowsToRouteMembers(memberRows)), nil
}

func (s *ModelRouteGroupService) Create(ctx context.Context, in RouteGroupInput) (*RouteGroup, error) {
	if in.Name == nil || in.ModelSlug == nil {
		return nil, invalidArgument("name", errors.New("name and model_slug are required"))
	}
	if in.Strategy == nil {
		order := domain.RouteStrategyOrder
		in.Strategy = &order
	}
	if in.AffinityMode == nil {
		aff := domain.RouteAffinitySession
		in.AffinityMode = &aff
	}
	if in.SinkMode == nil {
		sink := domain.RouteSinkSink
		in.SinkMode = &sink
	}
	if in.Members == nil {
		in.Members = &[]domain.RouteMember{}
	}
	n, err := normalizeRouteGroup(in)
	if err != nil {
		return nil, err
	}
	var out *RouteGroup
	err = s.changeConditional(ctx, func(q *sqlc.Queries, tenantID, userID string) (bool, error) {
		allowed := []string{}
		if in.AllowedProjectIDs != nil {
			if allowed, err = checkAllowedProjects(ctx, q, tenantID, *in.AllowedProjectIDs); err != nil {
				return false, err
			}
		}
		if err := validateDecisionModelDraft(ctx, q, tenantID, n.contentRouting); err != nil {
			return false, err
		}
		piiOverride := n.piiMaskingOverride
		if piiOverride == "" {
			piiOverride = domain.RoutePIIInherit
		}
		g, err := q.CreateModelRouteGroup(ctx, sqlc.CreateModelRouteGroupParams{
			ID: ids.New(ids.ModelRouteGroup), TenantID: tenantID, Name: n.name, ModelSlug: n.slug, Description: n.description,
			Strategy: n.strategy, AffinityMode: n.affinityMode, SinkMode: n.sinkMode,
			FirstTokenTimeoutSec: n.firstTokenTimeoutSec, PatienceSec: n.patienceSec, ManualMemberRef: n.manualMemberRef,
			AllowedProjectIds: allowed, CreatedBy: text(userID),
			ContentRouting: domain.MarshalContentRouting(n.contentRouting), PiiMaskingOverride: piiOverride,
		})
		if err != nil {
			return false, routeGroupConflict(err)
		}
		savedMembers, idMap, err := replaceMembers(ctx, q, tenantID, g.ID, n.members)
		if err != nil {
			return false, err
		}
		resolvedManual, resolvedCR, err := domain.ResolveAndValidateMemberRefs(savedMembers, n.manualMemberRef, n.contentRouting, idMap)
		if err != nil {
			return false, gatewayFieldErr(err)
		}
		if resolvedManual != n.manualMemberRef || resolvedCR != n.contentRouting {
			g, err = q.UpdateModelRouteGroupDraft(ctx, sqlc.UpdateModelRouteGroupDraftParams{
				TenantID:        tenantID,
				ID:              g.ID,
				ManualMemberRef: text(resolvedManual),
				ContentRouting:  domain.MarshalContentRouting(resolvedCR),
			})
			if err != nil {
				return false, err
			}
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: "createModelRouteGroup", ResourceType: "model_route_group", ResourceID: g.ID,
			Params: map[string]any{
				"name": n.name, "model_slug": n.slug, "strategy": n.strategy, "affinity_mode": n.affinityMode,
				"sink_mode": n.sinkMode, "first_token_timeout_sec": n.firstTokenTimeoutSec, "patience_sec": n.patienceSec,
				"members": membersParam(savedMembers), "allowed_project_ids": allowed, "publish": in.Publish,
			},
		}); err != nil {
			return false, err
		}
		if in.Publish {
			pubGroup, _, err := s.publishTx(ctx, q, tenantID, userID, g, g.DraftVersion)
			if err != nil {
				return false, err
			}
			out = pubGroup
			return true, nil
		}
		out, err = routeGroupView(ctx, q, g)
		return false, err
	})
	return out, err
}

func membersParam(members []domain.RouteMember) []string {
	out := make([]string, 0, len(members))
	for _, m := range members {
		out = append(out, m.ProviderID+"/"+m.BackendModel+"/"+m.Protocol)
	}
	return out
}

func (s *ModelRouteGroupService) Update(ctx context.Context, id string, in RouteGroupInput) (*RouteGroup, error) {
	n, err := normalizeRouteGroup(in)
	if err != nil {
		return nil, err
	}
	var out *RouteGroup
	err = s.changeConditional(ctx, func(q *sqlc.Queries, tenantID, userID string) (bool, error) {
		cur, err := s.loadRouteGroupForUpdate(ctx, q, tenantID, id)
		if err != nil {
			return false, err
		}
		if in.ExpectedVersion != nil && *in.ExpectedVersion != cur.DraftVersion {
			return false, versionConflict(cur.DraftVersion)
		}
		var prevSurface []string
		if cur.PublishedRevisionID.Valid {
			if prevRev, rerr := q.GetModelRouteRevision(ctx, sqlc.GetModelRouteRevisionParams{
				TenantID: tenantID, RouteGroupID: id, ID: cur.PublishedRevisionID.String,
			}); rerr == nil {
				prevSurface = snapshotSurfaceSignature(prevRev.MembersSnapshot)
			}
		}
		arg := sqlc.UpdateModelRouteGroupDraftParams{TenantID: tenantID, ID: id}
		changed := map[string]any{}
		surfaceChanged := false
		draftContentChanged := false
		newStatus := cur.Status
		if in.Name != nil {
			if n.name != cur.Name {
				surfaceChanged = true
			}
			arg.Name, changed["name"] = text(n.name), n.name
		}
		if in.ModelSlug != nil {
			if n.slug != cur.ModelSlug {
				surfaceChanged = true
			}
			arg.ModelSlug, changed["model_slug"] = text(n.slug), n.slug
		}
		if in.Description != nil {
			arg.Description, changed["description_changed"] = text(n.description), true
		}
		if in.Strategy != nil {
			if n.strategy != cur.Strategy {
				draftContentChanged = true
			}
			arg.Strategy, changed["strategy"] = text(n.strategy), n.strategy
		}
		if in.AffinityMode != nil {
			if n.affinityMode != cur.AffinityMode {
				draftContentChanged = true
			}
			arg.AffinityMode, changed["affinity_mode"] = text(n.affinityMode), n.affinityMode
		}
		if in.SinkMode != nil {
			if n.sinkMode != cur.SinkMode {
				draftContentChanged = true
			}
			arg.SinkMode, changed["sink_mode"] = text(n.sinkMode), n.sinkMode
		}
		if in.FirstTokenTimeoutSec != nil {
			if n.firstTokenTimeoutSec != cur.FirstTokenTimeoutSec {
				draftContentChanged = true
			}
			arg.FirstTokenTimeoutSec = pgtype.Int4{Int32: n.firstTokenTimeoutSec, Valid: true}
			changed["first_token_timeout_sec"] = n.firstTokenTimeoutSec
		}
		if in.PatienceSec != nil {
			if n.patienceSec != cur.PatienceSec {
				draftContentChanged = true
			}
			arg.PatienceSec = pgtype.Int4{Int32: n.patienceSec, Valid: true}
			changed["patience_sec"] = n.patienceSec
		}
		if in.ManualMemberRef != nil {
			if n.manualMemberRef != cur.ManualMemberRef {
				draftContentChanged = true
			}
			arg.ManualMemberRef, changed["manual_member_ref"] = text(n.manualMemberRef), n.manualMemberRef
		}
		if in.PIIMaskingOverride != nil {
			curOv := domain.NormalizeRoutePIIOverride(cur.PiiMaskingOverride)
			if n.piiMaskingOverride != curOv {
				surfaceChanged = true
			}
			arg.PiiMaskingOverride, changed["pii_masking_override"] = text(n.piiMaskingOverride), n.piiMaskingOverride
		}
		if in.Status != nil {
			status, err := domain.RouteGroupStatusChange(*in.Status, cur.PublishedRevisionID.Valid)
			if err != nil {
				return false, gatewayFieldErr(err)
			}
			if status != cur.Status {
				surfaceChanged = true
			}
			newStatus = status
			arg.Status, changed["status"] = text(status), status
		}
		if in.AllowedProjectIDs != nil {
			allowed, err := checkAllowedProjects(ctx, q, tenantID, *in.AllowedProjectIDs)
			if err != nil {
				return false, err
			}
			if !slices.Equal(allowed, cur.AllowedProjectIds) {
				surfaceChanged = true
			}
			arg.AllowedProjectIds, changed["allowed_project_ids"] = allowed, allowed
		}
		if in.ContentRoutingSet {
			if err := validateDecisionModelDraft(ctx, q, tenantID, n.contentRouting); err != nil {
				return false, err
			}
			curCR, _ := domain.ParseContentRouting(cur.ContentRouting)
			nextCRBytes := domain.MarshalContentRouting(n.contentRouting)
			curCRBytes := domain.MarshalContentRouting(curCR)
			if string(nextCRBytes) != string(curCRBytes) {
				draftContentChanged = true
				arg.ContentRouting = nextCRBytes
				changed["content_routing_changed"] = true
			}
		}

		var effectiveMembers []domain.RouteMember
		var idMap map[string]string
		if in.Members != nil {
			existingRows, err := q.ListModelRouteMembers(ctx, sqlc.ListModelRouteMembersParams{TenantID: tenantID, RouteGroupID: id})
			if err != nil {
				return false, err
			}
			existingMembers := rowsToRouteMembers(existingRows)
			if !sameDraftMembers(existingMembers, n.members) {
				draftContentChanged = true
				savedMembers, mapped, err := replaceMembers(ctx, q, tenantID, id, n.members)
				if err != nil {
					return false, err
				}
				effectiveMembers, idMap = savedMembers, mapped
				changed["members"] = membersParam(savedMembers)
			} else {
				effectiveMembers = existingMembers
				idMap = make(map[string]string, len(existingMembers))
				for i, em := range existingMembers {
					if n.members[i].ID != "" {
						idMap[n.members[i].ID] = em.ID
					}
				}
			}
		} else if in.ManualMemberRef != nil || in.ContentRoutingSet {
			rows, err := q.ListModelRouteMembers(ctx, sqlc.ListModelRouteMembersParams{TenantID: tenantID, RouteGroupID: id})
			if err != nil {
				return false, err
			}
			effectiveMembers = rowsToRouteMembers(rows)
		}

		if in.Members != nil || in.ManualMemberRef != nil || in.ContentRoutingSet {
			manualToCheck := cur.ManualMemberRef
			if in.ManualMemberRef != nil {
				manualToCheck = n.manualMemberRef
			}
			var crToCheck *domain.ContentRoutingPolicy
			if in.ContentRoutingSet {
				crToCheck = n.contentRouting
			} else if len(cur.ContentRouting) > 0 {
				crToCheck, _ = domain.ParseContentRouting(cur.ContentRouting)
			}
			if in.ManualMemberRef == nil && manualToCheck != "" {
				mapped := manualToCheck
				if m, ok := idMap[manualToCheck]; ok {
					mapped = m
				}
				found := false
				for _, m := range effectiveMembers {
					if m.ID == mapped {
						found = true
						break
					}
				}
				if !found {
					manualToCheck = ""
					arg.ManualMemberRef = text("")
				}
			}
			resolvedManual, resolvedCR, err := domain.ResolveAndValidateMemberRefs(effectiveMembers, manualToCheck, crToCheck, idMap)
			if err != nil {
				return false, gatewayFieldErr(err)
			}
			if resolvedManual != cur.ManualMemberRef {
				draftContentChanged = true
			}
			if in.ManualMemberRef != nil || resolvedManual != cur.ManualMemberRef {
				arg.ManualMemberRef = text(resolvedManual)
			}
			resolvedCRBytes := domain.MarshalContentRouting(resolvedCR)
			var curCR *domain.ContentRoutingPolicy
			if len(cur.ContentRouting) > 0 {
				curCR, _ = domain.ParseContentRouting(cur.ContentRouting)
			}
			if string(resolvedCRBytes) != string(domain.MarshalContentRouting(curCR)) {
				draftContentChanged = true
			}
			if in.ContentRoutingSet || resolvedCR != crToCheck {
				arg.ContentRouting = resolvedCRBytes
			}
		}

		if in.ManagedMode != nil {
			mode := strings.TrimSpace(*in.ManagedMode)
			if !domain.ValidRouteManagedMode(mode) {
				return false, invalidArgument("managed_mode", domain.ErrInvalidRouteManagedMode)
			}
			if mode == domain.RouteGroupManagedAuto && cur.AutoModelKey == "" {
				return false, invalidArgument("managed_mode", errors.New("only route groups with an auto_model_key can return to auto management"))
			}
			arg.ManagedMode, changed["managed_mode"] = text(mode), mode
		} else if cur.ManagedMode == domain.RouteGroupManagedAuto && (draftContentChanged || surfaceChanged) {
			arg.ManagedMode, changed["managed_mode"] = text(domain.RouteGroupManagedManual), domain.RouteGroupManagedManual
		}

		arg.KeepPublishedClean = !draftContentChanged
		g, err := q.UpdateModelRouteGroupDraft(ctx, arg)
		if err != nil {
			return false, routeGroupConflict(err)
		}
		if in.ModelSlug != nil && n.slug != cur.ModelSlug {
			policiesRenamed, keysRenamed, rerr := renameRouteGroupSlugReferencesTx(ctx, q, s.audit, tenantID, cur.ModelSlug, n.slug)
			if rerr != nil {
				return false, rerr
			}
			if policiesRenamed > 0 {
				changed["policies_slug_updated"] = policiesRenamed
			}
			if keysRenamed > 0 {
				changed["virtual_keys_slug_updated"] = keysRenamed
			}
		}
		if in.Publish {
			changed["publish"] = true
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: "updateModelRouteGroup", ResourceType: "model_route_group", ResourceID: id, Params: changed,
		}); err != nil {
			return false, err
		}
		if in.Publish {
			pubGroup, pubRev, err := s.publishTx(ctx, q, tenantID, userID, g, g.DraftVersion)
			if err != nil {
				return false, err
			}
			out = pubGroup
			newSurface := memberSurfaceSignature(pubRev.Members)
			needsSync := surfaceChanged || cur.Status != domain.RouteGroupPublished || !slices.Equal(prevSurface, newSurface)
			return needsSync, nil
		}
		out, err = routeGroupView(ctx, q, g)
		return surfaceChanged && (cur.Status == domain.RouteGroupPublished || newStatus == domain.RouteGroupPublished), err
	})
	return out, err
}

func versionConflict(current int64) error {
	return errs.New(errs.CodeConflict, "the route group was modified; reload and try again").
		WithDetails(map[string]any{"field": "expected_version", "draft_version": current})
}

func (s *ModelRouteGroupService) Delete(ctx context.Context, id string) error {
	return s.change(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		cur, err := s.loadRouteGroupForUpdate(ctx, q, tenantID, id)
		if err != nil {
			return err
		}
		policiesCleaned, keysCleaned, err := cleanupReferencesForDeletedRouteGroupTx(ctx, q, s.audit, tenantID, id)
		if err != nil {
			return err
		}
		if _, err := q.DeleteModelRouteGroup(ctx, sqlc.DeleteModelRouteGroupParams{TenantID: tenantID, ID: id}); err != nil {
			return err
		}
		params := map[string]any{"name": cur.Name, "model_slug": cur.ModelSlug, "status": cur.Status}
		if policiesCleaned > 0 {
			params["policies_cleaned"] = policiesCleaned
		}
		if keysCleaned > 0 {
			params["virtual_keys_cleaned"] = keysCleaned
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "deleteModelRouteGroup", ResourceType: "model_route_group", ResourceID: id,
			Params: params,
		})
	})
}

func (s *ModelRouteGroupService) Publish(ctx context.Context, id string, expectedVersion int64) (*RouteGroup, *RouteRevision, error) {
	var out *RouteGroup
	var rev *RouteRevision
	err := s.changeConditional(ctx, func(q *sqlc.Queries, tenantID, userID string) (bool, error) {
		cur, err := s.loadRouteGroupForUpdate(ctx, q, tenantID, id)
		if err != nil {
			return false, err
		}
		var prevSurface []string
		if cur.PublishedRevisionID.Valid {
			if prevRev, rerr := q.GetModelRouteRevision(ctx, sqlc.GetModelRouteRevisionParams{
				TenantID: tenantID, RouteGroupID: id, ID: cur.PublishedRevisionID.String,
			}); rerr == nil {
				prevSurface = snapshotSurfaceSignature(prevRev.MembersSnapshot)
			}
		}
		out, rev, err = s.publishTx(ctx, q, tenantID, userID, cur, expectedVersion)
		if err != nil {
			return false, err
		}
		newSurface := memberSurfaceSignature(rev.Members)
		return cur.Status != domain.RouteGroupPublished || !slices.Equal(prevSurface, newSurface), nil
	})
	return out, rev, err
}

func (s *ModelRouteGroupService) publishTx(ctx context.Context, q *sqlc.Queries, tenantID, userID string, cur sqlc.ModelRouteGroup, expectedVersion int64) (*RouteGroup, *RouteRevision, error) {
	return publishRouteGroupTx(ctx, q, s.clock, s.audit, tenantID, userID, cur, expectedVersion)
}

func publishRouteGroupTx(ctx context.Context, q *sqlc.Queries, clk clock.Clock, rec *audit.Recorder, tenantID, userID string, cur sqlc.ModelRouteGroup, expectedVersion int64) (*RouteGroup, *RouteRevision, error) {
	if clk == nil {
		clk = clock.Real{}
	}
	if expectedVersion != cur.DraftVersion {
		return nil, nil, versionConflict(cur.DraftVersion)
	}
	draft, err := routeGroupView(ctx, q, cur)
	if err != nil {
		return nil, nil, err
	}
	pluginByProvider, normalizedCR, err := validateRouteGroupPublishCandidates(ctx, q, tenantID, cur, draft.Members, draft.ContentRouting)
	if err != nil {
		return nil, nil, err
	}
	stratSnap, snapMembers := domain.CompilePublishSnapshot(
		cur.Strategy, cur.AffinityMode, cur.SinkMode,
		cur.FirstTokenTimeoutSec, cur.PatienceSec, cur.ManualMemberRef,
		draft.Members, pluginByProvider, normalizedCR,
	)
	strategy, err := json.Marshal(stratSnap)
	if err != nil {
		return nil, nil, err
	}
	members, err := json.Marshal(snapMembers)
	if err != nil {
		return nil, nil, err
	}
	no, err := q.NextModelRouteRevisionNo(ctx, sqlc.NextModelRouteRevisionNoParams{TenantID: tenantID, RouteGroupID: cur.ID})
	if err != nil {
		return nil, nil, err
	}
	now := pgtype.Timestamptz{Time: clk.Now().UTC(), Valid: true}
	r, err := q.CreateModelRouteRevision(ctx, sqlc.CreateModelRouteRevisionParams{
		ID: ids.New(ids.ModelRouteRevision), TenantID: tenantID, RouteGroupID: cur.ID, RevisionNo: no,
		StrategySnapshot: strategy, MembersSnapshot: members, PublishedBy: text(userID), PublishedAt: now,
	})
	if err != nil {
		return nil, nil, err
	}
	g, err := q.PublishModelRouteGroup(ctx, sqlc.PublishModelRouteGroupParams{
		TenantID: tenantID, ID: cur.ID, ExpectedVersion: expectedVersion, RevisionID: text(r.ID), PublishedAt: now,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, versionConflict(cur.DraftVersion)
	}
	if err != nil {
		return nil, nil, err
	}
	if rec != nil {
		if err := rec.Record(ctx, q, audit.Entry{
			TenantID: tenantID,
			Action:   "publishModelRouteGroup", ResourceType: "model_route_group", ResourceID: cur.ID,
			Params: map[string]any{
				"revision_id": r.ID, "revision_no": r.RevisionNo, "strategy": cur.Strategy,
				"affinity_mode": cur.AffinityMode, "sink_mode": cur.SinkMode,
				"members": membersParam(snapMembers),
			},
		}); err != nil {
			return nil, nil, err
		}
	}
	rev, err := revisionView(r)
	if err != nil {
		return nil, nil, err
	}
	return newRouteGroup(g, draft.Members), rev, nil
}

type routeGroupPublishJob struct {
	group            sqlc.ModelRouteGroup
	expectedVersion  int64
	members          []domain.RouteMember
	pluginByProvider map[string]string
	normalizedCR     *domain.ContentRoutingPolicy
	isNewGroup       bool
}

func publishRouteGroupsBatchTx(
	ctx context.Context,
	q *sqlc.Queries,
	clk clock.Clock,
	tenantID, userID string,
	jobs []routeGroupPublishJob,
) (map[string]sqlc.ModelRouteGroup, map[string]audit.Entry, error) {
	publishedByID := make(map[string]sqlc.ModelRouteGroup, len(jobs))
	auditsByGroup := make(map[string]audit.Entry, len(jobs))
	if len(jobs) == 0 {
		return publishedByID, auditsByGroup, nil
	}
	if clk == nil {
		clk = clock.Real{}
	}
	existingIDs := make([]string, 0, len(jobs))
	seenJobIDs := make(map[string]struct{}, len(jobs))
	for _, job := range jobs {
		if _, dup := seenJobIDs[job.group.ID]; dup {
			return nil, nil, invalidArgument("route_group_id", fmt.Errorf("duplicate route group %s in publish batch", job.group.ID))
		}
		seenJobIDs[job.group.ID] = struct{}{}
		if job.expectedVersion != job.group.DraftVersion {
			return nil, nil, versionConflict(job.group.DraftVersion)
		}
		if !job.isNewGroup {
			existingIDs = append(existingIDs, job.group.ID)
		}
	}
	nextRevNo := make(map[string]int32, len(existingIDs))
	if len(existingIDs) > 0 {
		rows, err := q.NextModelRouteRevisionNosByGroups(ctx, sqlc.NextModelRouteRevisionNosByGroupsParams{
			TenantID:      tenantID,
			RouteGroupIds: existingIDs,
		})
		if err != nil {
			return nil, nil, err
		}
		for _, r := range rows {
			nextRevNo[r.RouteGroupID] = r.NextRevisionNo
		}
	}

	now := pgtype.Timestamptz{Time: clk.Now().UTC(), Valid: true}
	revParams := sqlc.CreateModelRouteRevisionsBatchParams{
		Ids:               make([]string, len(jobs)),
		TenantID:          tenantID,
		RouteGroupIds:     make([]string, len(jobs)),
		RevisionNos:       make([]int32, len(jobs)),
		StrategySnapshots: make([]string, len(jobs)),
		MembersSnapshots:  make([]string, len(jobs)),
		PublishedBy:       text(userID),
		PublishedAt:       now,
	}
	pubParams := sqlc.PublishModelRouteGroupsBatchParams{
		PublishedAt:      now,
		TenantID:         tenantID,
		Ids:              make([]string, len(jobs)),
		ExpectedVersions: make([]int64, len(jobs)),
		RevisionIds:      make([]string, len(jobs)),
	}
	for i, job := range jobs {
		g := job.group
		revNo := int32(1)
		if !job.isNewGroup {
			if n := nextRevNo[g.ID]; n > 0 {
				revNo = n
			}
		}
		stratSnap, snapMembers := domain.CompilePublishSnapshot(
			g.Strategy, g.AffinityMode, g.SinkMode,
			g.FirstTokenTimeoutSec, g.PatienceSec, g.ManualMemberRef,
			job.members, job.pluginByProvider, job.normalizedCR,
		)
		strategyRaw, err := json.Marshal(stratSnap)
		if err != nil {
			return nil, nil, err
		}
		membersRaw, err := json.Marshal(snapMembers)
		if err != nil {
			return nil, nil, err
		}
		revID := ids.New(ids.ModelRouteRevision)
		revParams.Ids[i] = revID
		revParams.RouteGroupIds[i] = g.ID
		revParams.RevisionNos[i] = revNo
		revParams.StrategySnapshots[i] = string(strategyRaw)
		revParams.MembersSnapshots[i] = string(membersRaw)

		pubParams.Ids[i] = g.ID
		pubParams.ExpectedVersions[i] = job.expectedVersion
		pubParams.RevisionIds[i] = revID

		auditsByGroup[g.ID] = audit.Entry{
			TenantID:     tenantID,
			Action:       "publishModelRouteGroup",
			ResourceType: "model_route_group",
			ResourceID:   g.ID,
			Params: map[string]any{
				"revision_id":   revID,
				"revision_no":   revNo,
				"strategy":      g.Strategy,
				"affinity_mode": g.AffinityMode,
				"sink_mode":     g.SinkMode,
				"members":       membersParam(snapMembers),
			},
		}
	}

	if err := q.CreateModelRouteRevisionsBatch(ctx, revParams); err != nil {
		return nil, nil, err
	}
	pubRows, err := q.PublishModelRouteGroupsBatch(ctx, pubParams)
	if err != nil {
		return nil, nil, err
	}
	for _, g := range pubRows {
		publishedByID[g.ID] = g
	}
	if len(publishedByID) != len(jobs) {
		for _, job := range jobs {
			if _, ok := publishedByID[job.group.ID]; !ok {
				return nil, nil, versionConflict(job.group.DraftVersion)
			}
		}
	}
	return publishedByID, auditsByGroup, nil
}

func providerHasProtocolURLCached(p sqlc.ModelGatewayProvider, proto string, cache map[string]domain.UpstreamCloudConfig) bool {
	if p.ProviderKind == domain.GatewayKindExternal {
		return strings.TrimSpace(p.InferenceBaseUrl) != ""
	}
	var cloudCfg domain.UpstreamCloudConfig
	if cache != nil {
		var ok bool
		if cloudCfg, ok = cache[p.ID]; !ok {
			cloudCfg, _ = domain.ParseUpstreamCloudConfig(p.UpstreamConfig)
			cache[p.ID] = cloudCfg
		}
	} else {
		cloudCfg, _ = domain.ParseUpstreamCloudConfig(p.UpstreamConfig)
	}
	_, ok := domain.ResolveNativeProviderURLWithGemini(
		p.UpstreamProvider, cloudCfg, p.UpstreamBaseUrl, p.ChatBaseUrl, p.ResponsesBaseUrl, p.AnthropicBaseUrl, p.GeminiBaseUrl, proto,
	)
	return ok
}

func snapshotSurfaceSignature(raw []byte) []string {
	var members []domain.RouteMember
	if json.Unmarshal(raw, &members) != nil {
		return nil
	}
	return memberSurfaceSignature(members)
}

func memberSurfaceSignature(members []domain.RouteMember) []string {
	out := make([]string, 0, len(members))
	for _, m := range members {
		if !m.IsEnabled() {
			continue
		}
		key := m.ProviderID + "|" + m.BackendModel + "|" + m.Protocol
		if !slices.Contains(out, key) {
			out = append(out, key)
		}
	}
	slices.Sort(out)
	return out
}

func rowsToRouteMembers(rows []sqlc.ModelRouteMember) []domain.RouteMember {
	out := make([]domain.RouteMember, len(rows))
	for i, r := range rows {
		en := r.Enabled
		out[i] = domain.RouteMember{
			ID: r.ID, ProviderID: r.ProviderID, BackendModel: r.BackendModel, BackendRouteRef: r.BackendRouteRef,
			Protocol: r.Protocol, Priority: r.Priority, Weight: r.Weight, Enabled: &en, ReasoningEffort: r.ReasoningEffort,
		}
	}
	return out
}

func sameDraftMembers(a, b []domain.RouteMember) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].ProviderID != b[i].ProviderID ||
			a[i].BackendModel != b[i].BackendModel ||
			a[i].BackendRouteRef != b[i].BackendRouteRef ||
			a[i].Protocol != b[i].Protocol ||
			a[i].Priority != b[i].Priority ||
			a[i].Weight != b[i].Weight ||
			a[i].IsEnabled() != b[i].IsEnabled() ||
			a[i].ReasoningEffort != b[i].ReasoningEffort {
			return false
		}
	}
	return true
}

func (s *ModelRouteGroupService) ListRevisions(ctx context.Context, id string, pageSize int, pageToken string) (*Page[*RouteRevision], error) {
	cur, err := pagination.Decode(pageToken)
	if err != nil {
		return nil, invalidArgument("page_token", err)
	}
	var before pgtype.Int4
	if cur != nil {
		n, err := strconv.ParseInt(cur.CreatedAt, 10, 32)
		if err != nil || n <= 0 {
			return nil, invalidArgument("page_token", errors.New("invalid page token"))
		}
		before = pgtype.Int4{Int32: int32(n), Valid: true}
	}
	size := pagination.PageSize(pageSize)
	limit := pageLimit(size)
	out := &Page[*RouteRevision]{}
	var rows []sqlc.ModelRouteRevision
	if err := s.manageReadBatch(ctx,
		func(q *sqlc.Queries, tenantID, _ string) error {
			_, err := loadRouteGroup(ctx, q, tenantID, id, false)
			return err
		},
		func(q *sqlc.Queries, tenantID, _ string) error {
			got, err := q.ListModelRouteRevisions(ctx, sqlc.ListModelRouteRevisionsParams{
				TenantID: tenantID, RouteGroupID: id, BeforeRevisionNo: before, PageLimit: limit,
			})
			if err != nil {
				return err
			}
			rows = got
			return nil
		},
	); err != nil {
		return out, err
	}
	if len(rows) > size {
		rows = rows[:size]
		last := rows[size-1]
		out.NextPageToken = pagination.Encode(pagination.Cursor{CreatedAt: strconv.Itoa(int(last.RevisionNo)), ID: last.ID})
	}
	items, err := mapRowsErr(rows, revisionView)
	if err != nil {
		return out, fmt.Errorf("model route group: %w", err)
	}
	out.Items = items
	if len(out.Items) == 0 {
		return out, nil
	}
	revisionIDs := make([]string, len(out.Items))
	for i, r := range out.Items {
		revisionIDs[i] = r.ID
	}
	now := pgtype.Timestamptz{Time: s.clock.Now().UTC(), Valid: true}
	var countRows []sqlc.CountActiveModelContinuationsByRevisionRow
	if err := s.manageReadBatch(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		got, err := q.CountActiveModelContinuationsByRevision(ctx, sqlc.CountActiveModelContinuationsByRevisionParams{
			TenantID: tenantID, RouteGroupID: id, RevisionIds: revisionIDs, Now: now,
		})
		if err != nil {
			return fmt.Errorf("count continuations of %s: %w", id, err)
		}
		countRows = got
		return nil
	}); err != nil {
		return out, err
	}
	applyActiveContinuationCounts(out.Items, countRows)
	return out, nil
}

func (s *ModelRouteGroupService) GetRevision(ctx context.Context, id, revisionID string) (*RouteRevision, error) {
	now := pgtype.Timestamptz{Time: s.clock.Now().UTC(), Valid: true}
	revisionIDs := []string{revisionID}
	var (
		out       *RouteRevision
		countRows []sqlc.CountActiveModelContinuationsByRevisionRow
	)
	err := s.manageReadBatch(ctx,
		func(q *sqlc.Queries, tenantID, _ string) error {
			r, err := q.GetModelRouteRevision(ctx, sqlc.GetModelRouteRevisionParams{TenantID: tenantID, RouteGroupID: id, ID: revisionID})
			if err != nil {
				return notFoundOr(err, "model route revision")
			}
			rev, err := revisionView(r)
			if err != nil {
				return err
			}
			out = rev
			return nil
		},
		func(q *sqlc.Queries, tenantID, _ string) error {
			got, err := q.CountActiveModelContinuationsByRevision(ctx, sqlc.CountActiveModelContinuationsByRevisionParams{
				TenantID: tenantID, RouteGroupID: id, RevisionIds: revisionIDs, Now: now,
			})
			if err != nil {
				return fmt.Errorf("count continuations of %s: %w", id, err)
			}
			countRows = got
			return nil
		},
	)
	if err != nil {
		return nil, err
	}
	applyActiveContinuationCounts([]*RouteRevision{out}, countRows)
	return out, nil
}

func validateDecisionModelDraft(ctx context.Context, q *sqlc.Queries, tenantID string, cr *domain.ContentRoutingPolicy) error {
	if cr == nil || cr.DecisionModel == nil {
		return nil
	}
	d := cr.DecisionModel
	p, e, err := lookupCatalog(ctx, q, tenantID, domain.RouteMember{
		ProviderID: d.ProviderID, BackendModel: d.BackendModel, Protocol: d.Protocol,
	})
	if err != nil {
		return err
	}
	if p.ID == "" {
		return invalidArgument("content_routing.decision_model.provider_id", fmt.Errorf("provider %s does not exist", d.ProviderID))
	}
	if p.ProviderKind != domain.GatewayKindNative || p.PluginKey != domain.GatewayPluginOpenGent {
		return invalidArgument("content_routing.decision_model.provider_id", errors.New("decision model must use a native provider connection, not an external backend"))
	}
	if e == nil {
		return invalidArgument("content_routing.decision_model.backend_model", fmt.Errorf("model %s is not in the catalog of %s", d.BackendModel, d.ProviderID))
	}
	if !slices.Contains(e.Protocols, d.Protocol) {
		return invalidArgument("content_routing.decision_model.protocol", fmt.Errorf("the catalog entry does not support protocol %s", d.Protocol))
	}
	return nil
}

func validateRouteGroupPublishCandidates(
	ctx context.Context,
	q *sqlc.Queries,
	tenantID string,
	cur sqlc.ModelRouteGroup,
	members []domain.RouteMember,
	contentRouting *domain.ContentRoutingPolicy,
) (map[string]string, *domain.ContentRoutingPolicy, error) {
	return validateRouteGroupPublishCandidatesWithMode(ctx, q, tenantID, cur, members, contentRouting, true)
}

func validateRouteGroupPublishCandidatesWithMode(
	ctx context.Context,
	q *sqlc.Queries,
	tenantID string,
	cur sqlc.ModelRouteGroup,
	members []domain.RouteMember,
	contentRouting *domain.ContentRoutingPolicy,
	forShare bool,
) (map[string]string, *domain.ContentRoutingPolicy, error) {
	lookupMembers := members
	checkCR := contentRouting.Active() && cur.Strategy != domain.RouteStrategyManual
	if checkCR {
		normalizedCR, err := domain.NormalizeContentRouting(contentRouting, len(members))
		if err != nil {
			return nil, nil, gatewayFieldErr(err)
		}
		if normalizedCR != nil && normalizedCR.DecisionModel != nil {
			d := normalizedCR.DecisionModel
			lookupMembers = make([]domain.RouteMember, len(members)+1)
			copy(lookupMembers, members)
			lookupMembers[len(members)] = domain.RouteMember{
				ProviderID: d.ProviderID, BackendModel: d.BackendModel, Protocol: d.Protocol,
			}
		}
	}
	providersByID, entriesByKey, err := batchLookupCatalog(ctx, q, tenantID, lookupMembers, forShare)
	if err != nil {
		return nil, nil, err
	}
	return validateRouteGroupPublishFromCatalog(cur, members, contentRouting, providersByID, entriesByKey, nil)
}

func validateRouteGroupPublishFromCatalog(
	cur sqlc.ModelRouteGroup,
	members []domain.RouteMember,
	contentRouting *domain.ContentRoutingPolicy,
	providersByID map[string]sqlc.ModelGatewayProvider,
	entriesByKey map[catalogMemberKey]sqlc.ModelCatalogEntry,
	cloudCfgCache map[string]domain.UpstreamCloudConfig,
) (map[string]string, *domain.ContentRoutingPolicy, error) {
	var normalizedCR *domain.ContentRoutingPolicy
	checkCR := contentRouting.Active() && cur.Strategy != domain.RouteStrategyManual
	if checkCR {
		var err error
		if normalizedCR, err = domain.NormalizeContentRouting(contentRouting, len(members)); err != nil {
			return nil, nil, gatewayFieldErr(err)
		}
	}
	cands := make([]domain.PublishCandidate, 0, len(members))
	pluginByProvider := make(map[string]string, len(members))
	for _, m := range members {
		p, hasProv := providersByID[m.ProviderID]
		c := domain.PublishCandidate{
			Member: m, ProviderFound: hasProv && p.ID != "", ProviderStatus: p.Status, ProviderAllowed: p.AllowedProjectIds,
			ProviderPluginKey: p.PluginKey,
		}
		if hasProv && p.ID != "" {
			hasURL := providerHasProtocolURLCached(p, m.Protocol, cloudCfgCache)
			c.ProviderHasURL = &hasURL
			pluginByProvider[p.ID] = p.PluginKey
			if e, hasEntry := entriesByKey[catalogMemberKey{providerID: m.ProviderID, backendModel: m.BackendModel, backendRouteRef: m.BackendRouteRef}]; hasEntry {
				c.EntryFound, c.EntryEnabled, c.EntryProtocols = true, e.Enabled, e.Protocols
			}
		}
		cands = append(cands, c)
	}
	if err := domain.ValidatePublishWithManual(cur.Status, cur.Strategy, cur.ManualMemberRef, cur.AllowedProjectIds, cands); err != nil {
		details := map[string]any{"status": cur.Status}
		var problem domain.PublishProblem
		if errors.As(err, &problem) {
			details["member_index"] = problem.Index
		}
		return nil, nil, errs.Wrap(errs.CodeInvalidState, err.Error(), err).WithDetails(details)
	}
	if checkCR && normalizedCR != nil && normalizedCR.DecisionModel != nil {
		d := normalizedCR.DecisionModel
		p, hasProv := providersByID[d.ProviderID]
		if !hasProv || p.ID == "" || p.Status != domain.GatewayStatusActive || p.ProviderKind != domain.GatewayKindNative || p.PluginKey != domain.GatewayPluginOpenGent {
			return nil, nil, errs.New(errs.CodeInvalidState, "decision model provider must be an active native connection")
		}
		e, hasEntry := entriesByKey[catalogMemberKey{providerID: d.ProviderID, backendModel: d.BackendModel}]
		if !hasEntry || !e.Enabled || !slices.Contains(e.Protocols, d.Protocol) {
			return nil, nil, errs.New(errs.CodeInvalidState, "decision model catalog entry must be enabled and support the configured protocol")
		}
	}
	return pluginByProvider, normalizedCR, nil
}
