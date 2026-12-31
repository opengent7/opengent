package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/registry"
	"github.com/opengent7/opengent/server/internal/service/variantretry"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tunnel"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

const (
	imageBuildDispatchBatch  = 50
	imageBuildLostAfter      = 3 * time.Minute
	imageBuildCancelGrace    = 2 * time.Minute
	imageBuildLogBatch       = 1000
	imageBuildTagSweepBudget = 2 * time.Minute
	maxBuildLogPage          = 64
	maxVariantSynthAttempts  = 5
)

type ImageBuildConfig struct {
	RequireSandbox                             bool
	AllowTenantBuilders                        bool
	ScanDBRepositories, ScanJavaDBRepositories []string
}

type BuildEgressSource interface {
	BuildEgressRules(ctx context.Context, tenantID, projectID string, now time.Time) (*tunnelv1.EgressRules, error)
}

type ImageBuildService struct {
	store          Store
	audit          *audit.Recorder
	clk            clock.Clock
	cfg            ImageBuildConfig
	nodes          tunnel.NodeControl
	registry       *RegistryService
	variants       *RuntimeVariantResolver
	egress         BuildEgressSource
	logger         *slog.Logger
	tagMu          sync.Mutex
	tagSpans       []tagSpan
	tagCycleTop    tagCursor
	tagPreferTail  bool
	dupAfter       dupTagCursor
	variantRetries variantretry.Tracker
}

func NewImageBuildService(s Store, rec *audit.Recorder, clk clock.Clock, cfg ImageBuildConfig, nodes tunnel.NodeControl,
	registry *RegistryService, egress BuildEgressSource, logger *slog.Logger,
) *ImageBuildService {
	if clk == nil {
		clk = clock.Real{}
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &ImageBuildService{
		store: s, audit: rec, clk: clk, cfg: cfg, nodes: nodes, registry: registry, egress: egress, logger: logger,
	}
}

func (s *ImageBuildService) SetRuntimeVariantResolver(r *RuntimeVariantResolver) {
	s.variants = r
}

func (s *ImageBuildService) CanSynthesizeVariants() bool {
	return s != nil && s.variants != nil
}

func imageBuildSettings(ctx context.Context, q *sqlc.Queries) (domain.ImageBuildSettings, error) {
	ps, err := q.GetPlatformSettings(ctx)
	if err != nil {
		return domain.ImageBuildSettings{}, fmt.Errorf("get platform image build settings: %w", err)
	}
	settings, err := domain.ParseImageBuildSettings(ps.ImageBuild)
	if err != nil {
		return settings, fmt.Errorf("decode platform image build settings: %w", err)
	}
	return settings, nil
}

const imageBuildSweepAdvisoryKey = "opengent.image_build_sweep"

type tryAdvisoryLockStore interface {
	TryWithAdvisoryLock(ctx context.Context, lockKey string, fn func() error) (bool, error)
}

func (s *ImageBuildService) SweepImageBuilds(ctx context.Context, now time.Time) error {
	_, err := s.TrySweepImageBuilds(ctx, now, nil)
	return err
}

func (s *ImageBuildService) TrySweepImageBuilds(ctx context.Context, now time.Time, onLocked func(context.Context) error) (bool, error) {
	run := func() error {
		if onLocked != nil {
			if err := onLocked(ctx); err != nil {
				return err
			}
		}
		return s.sweepImageBuildsLocked(ctx, now)
	}
	if ls, ok := s.store.(tryAdvisoryLockStore); ok {
		return ls.TryWithAdvisoryLock(ctx, imageBuildSweepAdvisoryKey, run)
	}
	return true, run()
}

func (s *ImageBuildService) sweepImageBuildsLocked(ctx context.Context, now time.Time) error {
	s.pruneVariantFails(ctx, now)
	var (
		settings domain.ImageBuildSettings
		overdue  []sqlc.CustomImageBuild
	)
	if err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		var err error
		if settings, err = imageBuildSettings(ctx, q); err != nil {
			return err
		}
		overdue, err = q.ListOverdueImageBuilds(ctx, sqlc.ListOverdueImageBuildsParams{
			Now: ts(now), CancelBefore: ts(now.Add(-imageBuildCancelGrace)), LostBefore: ts(now.Add(-imageBuildLostAfter)),
		})
		return err
	}); err != nil {
		return fmt.Errorf("list overdue image builds: %w", err)
	}
	for _, b := range overdue {
		if err := s.expire(ctx, b, now); err != nil {
			s.logger.WarnContext(ctx, "expire image build", "tenant_id", b.TenantID, "build_id", b.ID, "error", err)
		}
	}
	if err := s.dispatch(ctx, settings, now); err != nil {
		return err
	}
	if err := s.purgeLogs(ctx, settings.LogRetentionCutoff(now)); err != nil {
		return err
	}
	s.reconcileImageTags(ctx)
	return nil
}

type tagCursor struct {
	sortAt pgtype.Timestamptz
	id     pgtype.Text
}

type tagSpan struct {
	before tagCursor
	stopAt tagCursor
}

type dupTagCursor struct {
	tenantID      pgtype.Text
	customImageID pgtype.Text
	imageTag      pgtype.Text
}

type imageTagSlot struct {
	tenantID      string
	customImageID string
	tag           string
}

type imageTagWinner struct {
	sortAt time.Time
	id     string
}

func (s *ImageBuildService) reconcileImageTags(ctx context.Context) {
	if !s.registry.CanTag() || ctx.Err() != nil {
		return
	}
	budget := imageBuildTagSweepBudget
	if dl, ok := ctx.Deadline(); ok {
		rem := time.Until(dl)
		if rem <= 0 {
			return
		}
		if capped := rem - rem/4; capped < budget {
			budget = capped
		}
	}
	tagCtx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()

	s.repairDuplicateTags(ctx, tagCtx, budget)
	if tagCtx.Err() != nil {
		return
	}

	const (
		batchSize = 50
		maxSpans  = 64
	)
	s.tagMu.Lock()
	spans := slices.Clone(s.tagSpans)
	cycleTop := s.tagCycleTop
	preferTail := s.tagPreferTail
	s.tagMu.Unlock()

	saveState := func(nextSpans []tagSpan, nextTop tagCursor, nextPreferTail bool) {
		s.tagMu.Lock()
		s.tagSpans = slices.Clone(nextSpans)
		s.tagCycleTop = nextTop
		s.tagPreferTail = nextPreferTail
		s.tagMu.Unlock()
	}
	resetState := func() {
		saveState(nil, tagCursor{}, false)
	}

	if len(spans) == 0 || !cycleTop.sortAt.Valid {
		spans = []tagSpan{{}}
		cycleTop = tagCursor{}
		preferTail = false
	} else {
		newestRows, ok := s.queryUntaggedBatch(tagCtx, pgtype.Timestamptz{}, pgtype.Text{}, 1)
		if !ok {
			return
		}
		if len(newestRows) == 0 {
			resetState()
			return
		}
		newest := tagCursor{sortAt: newestRows[0].SortAt, id: text(newestRows[0].ID)}
		if tagCursorBefore(cycleTop.sortAt.Time, cycleTop.id.String, newest.sortAt.Time, newest.id.String) {
			switch {
			case !spans[0].before.sortAt.Valid:
				cycleTop = newest
			case len(spans) >= maxSpans:
				spans[0].before = tagCursor{}
				cycleTop = newest
			default:
				spans = append([]tagSpan{{stopAt: cycleTop}}, spans...)
				cycleTop = newest
			}
		}
	}
	startedFromTop := len(spans) == 1 && !spans[0].before.sortAt.Valid && !spans[0].stopAt.sortAt.Valid
	pickTail := preferTail && len(spans) > 1
	nextPreferTail := !pickTail
	if len(spans) <= 1 {
		nextPreferTail = true
	}

	finishSpan := func(idx int) bool {
		spans = slices.Delete(spans, idx, idx+1)
		pickTail = !pickTail
		if len(spans) == 0 {
			if startedFromTop {
				resetState()
				return true
			}
			spans = []tagSpan{{}}
			cycleTop = tagCursor{}
			startedFromTop = true
		}
		return false
	}

	taggedSlots := make(map[imageTagSlot]imageTagWinner)
	for range 4 {
		if len(spans) == 0 {
			resetState()
			return
		}
		if tagCtx.Err() != nil {
			saveState(spans, cycleTop, nextPreferTail)
			return
		}
		idx := 0
		if pickTail && len(spans) > 1 {
			idx = len(spans) - 1
		}
		cur := spans[idx]
		rows, ok := s.queryUntaggedBatch(tagCtx, cur.before.sortAt, cur.before.id, batchSize)
		if !ok {
			saveState(spans, cycleTop, nextPreferTail)
			return
		}
		if !cur.before.sortAt.Valid && len(rows) > 0 {
			top := tagCursor{sortAt: rows[0].SortAt, id: text(rows[0].ID)}
			if !cycleTop.sortAt.Valid || tagCursorBefore(cycleTop.sortAt.Time, cycleTop.id.String, top.sortAt.Time, top.id.String) {
				cycleTop = top
			}
		}
		limit := len(rows)
		if cur.stopAt.sortAt.Valid {
			for i, r := range rows {
				if !tagCursorBefore(cur.stopAt.sortAt.Time, cur.stopAt.id.String, r.SortAt.Time, r.ID) {
					limit = i
					break
				}
			}
		}
		reachedEnd := limit < len(rows) || len(rows) < batchSize
		window := rows[:limit]
		if len(window) == 0 {
			if finishSpan(idx) {
				return
			}
			continue
		}
		attempted, completed := s.tagBatchRows(ctx, tagCtx, window, taggedSlots)
		if attempted > 0 {
			last := window[attempted-1]
			spans[idx].before = tagCursor{sortAt: last.SortAt, id: text(last.ID)}
		}
		if !completed {
			if attempted == len(window) && reachedEnd {
				spans = slices.Delete(spans, idx, idx+1)
				if len(spans) == 0 {
					resetState()
					return
				}
			}
			saveState(spans, cycleTop, nextPreferTail)
			return
		}
		if reachedEnd {
			if finishSpan(idx) {
				return
			}
		}
	}
	saveState(spans, cycleTop, nextPreferTail)
}

func (s *ImageBuildService) repairDuplicateTags(logCtx, tagCtx context.Context, budget time.Duration) {
	const dupBatchSize = 25
	dupCtx, cancel := context.WithTimeout(tagCtx, max(budget/2, time.Millisecond))
	defer cancel()

	s.tagMu.Lock()
	cur := s.dupAfter
	s.tagMu.Unlock()
	saveDup := func(next dupTagCursor) {
		s.tagMu.Lock()
		s.dupAfter = next
		s.tagMu.Unlock()
	}

	queryWinners := func(after dupTagCursor) ([]sqlc.ListDuplicateImageBuildTagWinnersRow, bool) {
		var rows []sqlc.ListDuplicateImageBuildTagWinnersRow
		params := sqlc.ListDuplicateImageBuildTagWinnersParams{
			AfterTenantID:      after.tenantID,
			AfterCustomImageID: after.customImageID,
			AfterImageTag:      after.imageTag,
			MaxRows:            dupBatchSize,
		}
		err := withScopeReadBatch(dupCtx, s.store, store.Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
			got, qErr := q.ListDuplicateImageBuildTagWinners(dupCtx, params)
			if qErr != nil {
				return qErr
			}
			rows = got
			return nil
		})
		if err != nil {
			if dupCtx.Err() == nil {
				s.logger.WarnContext(logCtx, "list duplicate image build tags", "error", err)
			}
			return nil, false
		}
		return rows, true
	}

	winners, ok := queryWinners(cur)
	if !ok {
		return
	}
	if len(winners) == 0 && cur.tenantID.Valid {
		cur = dupTagCursor{}
		winners, ok = queryWinners(cur)
		if !ok {
			saveDup(cur)
			return
		}
	}
	if len(winners) == 0 {
		saveDup(dupTagCursor{})
		return
	}
	for _, w := range winners {
		if dupCtx.Err() != nil {
			saveDup(cur)
			return
		}
		cur = dupTagCursor{
			tenantID:      text(w.TenantID),
			customImageID: text(w.CustomImageID),
			imageTag:      text(w.ImageTag),
		}
		reqCtx, reqCancel := context.WithTimeout(dupCtx, 5*time.Second)
		err := s.registry.TagImage(reqCtx, w.TenantID, w.ImageRef, w.ImageTag)
		reqCancel()
		if err != nil {
			s.logger.WarnContext(logCtx, "repair custom image tag", "tenant_id", w.TenantID, "build_id", w.ID, "error", err)
			if dupCtx.Err() != nil {
				saveDup(cur)
				return
			}
			continue
		}
		dbCtx, dbCancel := context.WithTimeout(dupCtx, 5*time.Second)
		err = s.store.WithScope(dbCtx, store.Scope{TenantID: w.TenantID}, func(q *sqlc.Queries) error {
			return q.ClearDuplicateImageBuildTagsForWinner(dbCtx, sqlc.ClearDuplicateImageBuildTagsForWinnerParams{
				TenantID: w.TenantID, ID: w.ID, ImageTag: w.ImageTag,
			})
		})
		dbCancel()
		if err != nil {
			s.logger.WarnContext(logCtx, "clear superseded duplicate image build tag", "build_id", w.ID, "error", err)
			if dupCtx.Err() != nil {
				saveDup(cur)
				return
			}
		}
	}
	if len(winners) < dupBatchSize {
		saveDup(dupTagCursor{})
		return
	}
	saveDup(cur)
}

func tagCursorBefore(aTime time.Time, aID string, bTime time.Time, bID string) bool {
	if !aTime.Equal(bTime) {
		return aTime.Before(bTime)
	}
	return aID < bID
}

func (s *ImageBuildService) queryUntaggedBatch(ctx context.Context, beforeSort pgtype.Timestamptz, beforeID pgtype.Text, batchSize int32) ([]sqlc.ListUntaggedImageBuildsRow, bool) {
	var rows []sqlc.ListUntaggedImageBuildsRow
	params := sqlc.ListUntaggedImageBuildsParams{
		BeforeSortAt: beforeSort, BeforeID: beforeID, MaxRows: batchSize,
	}
	if err := withScopeReadBatch(ctx, s.store, store.Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
		got, err := q.ListUntaggedImageBuilds(ctx, params)
		if err != nil {
			return err
		}
		rows = got
		return nil
	}); err != nil {
		if ctx.Err() == nil {
			s.logger.WarnContext(ctx, "list untagged image builds", "error", err)
		}
		return nil, false
	}
	return rows, true
}

func (s *ImageBuildService) tagBatchRows(logCtx, tagCtx context.Context, rows []sqlc.ListUntaggedImageBuildsRow, taggedSlots map[imageTagSlot]imageTagWinner) (int, bool) {
	for i, r := range rows {
		if tagCtx.Err() != nil {
			return i, false
		}
		tag := domain.ImageTag(r.Revision, r.RuntimeVersion, r.Platform)
		slot := imageTagSlot{
			tenantID:      r.TenantID,
			customImageID: r.CustomImageID,
			tag:           tag,
		}
		if w, exists := taggedSlots[slot]; exists && tagCursorBefore(r.SortAt.Time, r.ID, w.sortAt, w.id) {
			continue
		}
		attempted := i + 1
		reqCtx, cancel := context.WithTimeout(tagCtx, 5*time.Second)
		err := s.registry.TagImage(reqCtx, r.TenantID, r.ImageRef, tag)
		cancel()
		if err != nil {
			s.logger.WarnContext(logCtx, "tag custom image build", "tenant_id", r.TenantID, "build_id", r.ID, "error", err)
			if tagCtx.Err() != nil {
				return attempted, false
			}
			continue
		}
		var updated int64
		dbCtx, dbCancel := context.WithTimeout(tagCtx, 5*time.Second)
		err = s.store.WithScopeTx(dbCtx, store.Scope{TenantID: r.TenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
			var txErr error
			updated, txErr = q.SetImageBuildTag(dbCtx, sqlc.SetImageBuildTagParams{ImageTag: tag, TenantID: r.TenantID, ID: r.ID})
			if txErr != nil || updated == 0 {
				return txErr
			}
			return q.ClearSupersededImageBuildTags(dbCtx, sqlc.ClearSupersededImageBuildTagsParams{
				TenantID: r.TenantID, ID: r.ID, ImageTag: tag,
			})
		})
		dbCancel()
		if err != nil {
			s.logger.WarnContext(logCtx, "record custom image tag", "build_id", r.ID, "error", err)
			if tagCtx.Err() != nil {
				return attempted, false
			}
			continue
		}
		if updated > 0 {
			taggedSlots[slot] = imageTagWinner{sortAt: r.SortAt.Time, id: r.ID}
		}
	}
	return len(rows), true
}

func (s *ImageBuildService) expire(ctx context.Context, b sqlc.CustomImageBuild, now time.Time) error {
	status, code, msg, reason := domain.BuildFailed, domain.BuildErrBuilderLost, "the build machine stopped reporting this build", "cancelled"
	switch {
	case b.DeadlineAt.Valid && b.DeadlineAt.Time.Before(now):
		code, msg, reason = domain.BuildErrTimeout, "the build exceeded its time limit", "timeout"
	case b.CancelRequestedAt.Valid:
		status, code, msg = domain.BuildCancelled, "", ""
	}
	if b.BuilderNodeID.Valid {
		s.sendCancel(ctx, b.BuilderNodeID.String, b.ID, reason)
	}
	if err := s.store.WithScope(ctx, store.Scope{TenantID: b.TenantID}, func(q *sqlc.Queries) error {
		_, err := finishImageBuild(ctx, q, s.audit, b, buildResult{Status: status, Code: code, Message: msg}, now)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	}); err != nil {
		return err
	}
	s.clearVariantFail(b.ID)
	return nil
}

func (s *ImageBuildService) sendCancel(ctx context.Context, nodeID, buildID, reason string) {
	if s.nodes == nil {
		return
	}
	sctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	err := s.nodes.Send(sctx, nodeID, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_CancelImageBuild{
		CancelImageBuild: &tunnelv1.CancelImageBuild{BuildId: buildID, Reason: reason},
	}})
	if err != nil {
		s.logger.DebugContext(ctx, "cancel not delivered to build machine", "build_id", buildID, "node_id", nodeID, "error", err)
	}
}

func (s *ImageBuildService) dispatch(ctx context.Context, settings domain.ImageBuildSettings, now time.Time) error {
	var rows []sqlc.ListImageBuilderNodesRow
	heartbeatAfter := ts(now.Add(-nodeHeartbeatGrace))
	if err := withScopeReadBatch(ctx, s.store, store.Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
		got, err := q.ListImageBuilderNodes(ctx, heartbeatAfter)
		if err != nil {
			return err
		}
		rows = got
		return nil
	}); err != nil {
		return fmt.Errorf("load image builders: %w", err)
	}
	if len(rows) == 0 {
		return nil
	}
	var active []sqlc.CountActiveImageBuildsByTenantRow
	if err := withScopeReadBatch(ctx, s.store, store.Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
		got, err := q.CountActiveImageBuildsByTenant(ctx)
		if err != nil {
			return err
		}
		active = got
		return nil
	}); err != nil {
		return fmt.Errorf("load image builders: %w", err)
	}
	perTenant := map[string]int{}
	for _, a := range active {
		perTenant[a.TenantID] = int(a.Active)
	}
	nodes := make([]domain.BuilderNode, 0, len(rows))
	for _, r := range rows {
		var capacity resourceJSON
		_ = json.Unmarshal(r.Capacity, &capacity)
		nodes = append(nodes, domain.BuilderNode{
			ID: r.ID, TenantID: r.TenantID, TargetID: r.TargetID, TargetType: r.TargetType,
			Arch: strings.Join(lifecycle.CandidateArches(r.Arch, r.Cluster), ","), SandboxRuntimes: r.SandboxRuntimes,
			CPUMillis: capacity.CPUMillis, MemoryBytes: capacity.MemoryBytes,
			Members: lifecycle.ClusterBuilderMembers(r.Cluster),
			Role:    r.Role, BuildEnabled: r.BuildEnabled, ActiveBuilds: int(r.ActiveBuilds),
			ActiveByPlatform: map[string]int{
				domain.PlatformAMD64: int(r.ActiveAmd64Builds),
				domain.PlatformARM64: int(r.ActiveArm64Builds),
			},
		})
	}
	cpuMillis := int64(settings.CPUCores) * 1000
	memoryBytes := int64(settings.MemoryGiB) << 30
	availablePlatforms := func() []string {
		var out []string
		for _, p := range []string{domain.PlatformAMD64, domain.PlatformARM64} {
			if domain.BuilderPlatformHasSlot(nodes, p, ids.PoolTenant, cpuMillis, memoryBytes, s.cfg.RequireSandbox, s.cfg.AllowTenantBuilders) {
				out = append(out, p)
			}
		}
		return out
	}
	saturatedTenants := func() []string {
		out := []string{}
		for tenantID, n := range perTenant {
			if n >= settings.MaxConcurrentPerTenant {
				out = append(out, tenantID)
			}
		}
		slices.Sort(out)
		return out
	}

	var (
		afterCreatedAt pgtype.Timestamptz
		afterID        pgtype.Text
	)
	for {
		platforms := availablePlatforms()
		if len(platforms) == 0 {
			return nil
		}
		excluded := saturatedTenants()
		var queued []sqlc.CustomImageBuild
		params := sqlc.ListQueuedImageBuildsParams{
			Platforms:       platforms,
			ExcludedTenants: excluded,
			AfterCreatedAt:  afterCreatedAt,
			AfterID:         afterID,
			MaxRows:         imageBuildDispatchBatch,
		}
		if err := withScopeReadBatch(ctx, s.store, store.Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
			got, err := q.ListQueuedImageBuilds(ctx, params)
			if err != nil {
				return err
			}
			queued = got
			return nil
		}); err != nil {
			return fmt.Errorf("load image build queue: %w", err)
		}
		if len(queued) == 0 {
			return nil
		}
		for _, b := range queued {
			afterCreatedAt = b.CreatedAt
			afterID = text(b.ID)
			if perTenant[b.TenantID] >= settings.MaxConcurrentPerTenant {
				continue
			}
			req := domain.BuilderRequirements{
				TenantID: b.TenantID, PoolTenantID: ids.PoolTenant, Platform: b.Platform,
				CPUMillis: cpuMillis, MemoryBytes: memoryBytes,
				RequireSandbox: s.cfg.RequireSandbox, AllowTenantBuilders: s.cfg.AllowTenantBuilders,
			}
			candidates := slices.Clone(nodes)
			if _, _, ok := domain.SelectBuilder(candidates, req); !ok {
				continue
			}
			resolvedBaseRef, ready, rerr := s.resolveBuildVariantBase(ctx, b, settings)
			if rerr != nil {
				s.logger.WarnContext(ctx, "resolve runtime variant base", "tenant_id", b.TenantID, "build_id", b.ID, "error", rerr)
				continue
			}
			if !ready {
				continue
			}
			dispatchNow := s.clk.Now()
			var (
				node    domain.BuilderNode
				started bool
			)
			for range len(nodes) {
				var (
					runtime string
					ok      bool
					err     error
				)
				if node, runtime, ok = domain.SelectBuilder(candidates, req); !ok {
					break
				}
				if started, err = s.start(ctx, b, resolvedBaseRef, node, runtime, settings, dispatchNow); err == nil {
					break
				}
				s.logger.WarnContext(ctx, "dispatch image build", "tenant_id", b.TenantID, "build_id", b.ID, "node_id", node.ID, "error", err)
				candidates = slices.DeleteFunc(candidates, func(n domain.BuilderNode) bool { return n.ID == node.ID })
			}
			if started {
				perTenant[b.TenantID]++
				for i := range nodes {
					if nodes[i].ID == node.ID {
						nodes[i].ActiveBuilds++
						if nodes[i].ActiveByPlatform == nil {
							nodes[i].ActiveByPlatform = map[string]int{}
						}
						nodes[i].ActiveByPlatform[b.Platform]++
					}
				}
				if len(availablePlatforms()) == 0 {
					return nil
				}
			}
		}
		if len(queued) < imageBuildDispatchBatch {
			return nil
		}
	}
}

func isPermanentVariantSynthesisError(err error) bool {
	return errors.Is(err, registry.ErrRuntimeVariantsUnsupported) ||
		errors.Is(err, domain.ErrInvalidRuntimeManifest) ||
		errors.Is(err, domain.ErrUnsupportedRuntimeManifestSchema) ||
		errors.Is(err, domain.ErrInvalidRuntimeCLIKey) ||
		errors.Is(err, domain.ErrInvalidImageRef) ||
		errors.Is(err, domain.ErrInvalidCustomImageSpec)
}

func (s *ImageBuildService) resolveBuildVariantBase(ctx context.Context, b sqlc.CustomImageBuild, settings domain.ImageBuildSettings) (baseRef string, ready bool, err error) {
	if b.Trigger == domain.BuildTriggerRescan {
		return "", true, nil
	}
	checkNow := s.clk.Now()
	fs, hasFail := s.variantRetries.Lookup(b.ID)
	if hasFail && checkNow.Before(fs.NextRetry) {
		return "", false, nil
	}

	var (
		revSpec []byte
		rv      sqlc.RuntimeVersion
	)
	if err := s.store.WithScope(ctx, store.Scope{TenantID: b.TenantID}, func(q *sqlc.Queries) error {
		rev, err := q.GetCustomImageRevision(ctx, sqlc.GetCustomImageRevisionParams{TenantID: b.TenantID, CustomImageID: b.CustomImageID, Revision: b.Revision})
		if err != nil {
			return err
		}
		revSpec = rev.Spec
		rv, err = q.GetRuntimeVersionByID(ctx, b.RuntimeVersionID)
		return err
	}); err != nil {
		return "", false, err
	}
	spec, err := domain.ParseCustomImageSpec(revSpec)
	if err != nil {
		return "", false, err
	}
	sel, custom, selErr := spec.SelectedProviders()
	if selErr != nil {
		if ferr := s.failVariantBuild(ctx, b, "the revision has an invalid runtime provider selection", s.clk.Now()); ferr != nil {
			return "", false, fmt.Errorf("fail invalid variant build %s: %w", b.ID, ferr)
		}
		return "", false, nil
	}
	if !custom {
		return "", true, nil
	}
	variantKey := domain.RuntimeVariantKey(sel)
	if variantKey == domain.RuntimeVariantFull || b.BaseImageRef != rv.ImageRef {
		return "", true, nil
	}
	var (
		attemptToken variantretry.Token
		verr         error
	)
	if s.variants == nil {
		verr = fmt.Errorf("%w: runtime variant resolver is not configured", registry.ErrRuntimeVariantsUnsupported)
	} else {
		attemptToken = s.variantRetries.Begin(b.ID)
		defer s.variantRetries.End(b.ID, attemptToken)
		baseRef, verr = s.variants.ResolveOrSynthesize(ctx, rv, sel, b.Platform)
	}
	if verr == nil {
		s.clearVariantFail(b.ID)
		return baseRef, true, nil
	}
	failNow := s.clk.Now()
	if isPermanentVariantSynthesisError(verr) {
		if ferr := s.failVariantBuild(ctx, b, "the selected runtime version does not support modular provider variants", failNow); ferr != nil {
			return "", false, fmt.Errorf("fail permanent variant build %s: %w", b.ID, ferr)
		}
		return "", false, nil
	}
	firstAttempt := fs.FirstAttempt
	if firstAttempt.IsZero() {
		firstAttempt = failNow
	}
	attempt := fs.Attempts + 1
	maxAge := time.Duration(settings.TotalTimeoutMinutes) * time.Minute
	if attempt >= maxVariantSynthAttempts || failNow.Sub(firstAttempt) >= maxAge {
		if ferr := s.failVariantBuild(ctx, b, "failed to prepare modular runtime variant base image after repeated attempts", failNow); ferr != nil {
			return "", false, fmt.Errorf("fail exhausted variant build %s: %w", b.ID, ferr)
		}
		return "", false, nil
	}
	nextState := variantretry.State{
		TenantID:     b.TenantID,
		Attempts:     attempt,
		FirstAttempt: firstAttempt,
		NextRetry:    failNow.Add(variantretry.Backoff(attempt)),
	}
	if s.recordVariantFailIfQueued(ctx, b, attemptToken, nextState, failNow) == variantretry.OutcomeCancelled {
		return "", false, nil
	}
	return "", false, verr
}

func (s *ImageBuildService) recordVariantFailIfQueued(ctx context.Context, b sqlc.CustomImageBuild, attemptToken variantretry.Token, st variantretry.State, now time.Time) variantretry.RecordOutcome {
	status := variantretry.QueueStillQueued
	if s.store != nil {
		status = s.queryBuildQueueStatus(ctx, b.TenantID, b.ID)
	}
	return s.variantRetries.ObserveFailure(b.ID, attemptToken, status, st, now)
}

func (s *ImageBuildService) queryBuildQueueStatus(ctx context.Context, tenantID, buildID string) variantretry.QueueStatus {
	if s == nil || s.store == nil || tenantID == "" || buildID == "" {
		return variantretry.QueueUnknown
	}
	status := variantretry.QueueUnknown
	if err := s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		if q == nil {
			return nil
		}
		cur, err := q.GetCustomImageBuild(ctx, sqlc.GetCustomImageBuildParams{TenantID: tenantID, ID: buildID})
		if errors.Is(err, pgx.ErrNoRows) {
			status = variantretry.QueueNotQueued
			return nil
		}
		if err != nil {
			return err
		}
		if cur.Status == domain.BuildQueued {
			status = variantretry.QueueStillQueued
		} else {
			status = variantretry.QueueNotQueued
		}
		return nil
	}); err != nil {
		return variantretry.QueueUnknown
	}
	return status
}

func (s *ImageBuildService) pruneVariantFails(ctx context.Context, now time.Time) {
	if s == nil {
		return
	}
	for _, ref := range s.variantRetries.ExpireAndListIdle(now) {
		if s.queryBuildQueueStatus(ctx, ref.TenantID, ref.BuildID) == variantretry.QueueNotQueued {
			s.clearVariantFail(ref.BuildID)
		}
	}
}

func (s *ImageBuildService) clearVariantFail(buildID string) {
	if s == nil {
		return
	}
	s.variantRetries.Cancel(buildID)
}

func (s *ImageBuildService) failVariantBuild(ctx context.Context, b sqlc.CustomImageBuild, msg string, now time.Time) error {
	if err := s.store.WithScope(ctx, store.Scope{TenantID: b.TenantID}, func(q *sqlc.Queries) error {
		_, ferr := finishImageBuild(ctx, q, s.audit, b, buildResult{
			Status: domain.BuildFailed, Code: domain.BuildErrPrepareFailed, Message: msg,
		}, now)
		if errors.Is(ferr, pgx.ErrNoRows) {
			return nil
		}
		return ferr
	}); err != nil {
		return err
	}
	s.clearVariantFail(b.ID)
	return nil
}

func (s *ImageBuildService) start(ctx context.Context, b sqlc.CustomImageBuild, resolvedBaseRef string, node domain.BuilderNode, runtime string,
	settings domain.ImageBuildSettings, now time.Time,
) (bool, error) {
	var msg *tunnelv1.RunImageBuild
	err := s.store.WithScope(ctx, store.Scope{TenantID: b.TenantID}, func(q *sqlc.Queries) error {
		used, limit, err := buildMinutesUsed(ctx, q, b.TenantID, now)
		if err != nil {
			return err
		}
		if domain.BuildCountsTowardQuota(b.Trigger) && domain.BuildMinutesExceeded(used, limit) {
			_, err := finishImageBuild(ctx, q, s.audit, b, buildResult{
				Status: domain.BuildFailed, Code: domain.BuildErrQuotaExceeded, Message: "the monthly build minutes quota is used up",
			}, now)
			return err
		}
		img, err := q.GetCustomImage(ctx, sqlc.GetCustomImageParams{TenantID: b.TenantID, ID: b.CustomImageID})
		if err != nil {
			return err
		}
		rev, err := q.GetCustomImageRevision(ctx, sqlc.GetCustomImageRevisionParams{TenantID: b.TenantID, CustomImageID: b.CustomImageID, Revision: b.Revision})
		if err != nil {
			return err
		}
		repo, err := s.registry.Repository(b.TenantID, img.Key)
		if err != nil {
			return err
		}
		claimed, err := q.ClaimImageBuild(ctx, sqlc.ClaimImageBuildParams{
			BuilderTargetID: text(node.TargetID), BuilderNodeID: text(node.ID), Now: ts(now),
			DeadlineAt: ts(settings.BuildDeadline(now)), ImageRepository: repo,
			BaseImageRef: pgtype.Text{String: resolvedBaseRef, Valid: resolvedBaseRef != ""},
			TenantID:     b.TenantID, ID: b.ID,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		ttl := time.Duration(settings.TotalTimeoutMinutes)*time.Minute + imageBuildCancelGrace
		baseToken, err := s.registry.BuildPullToken(b.TenantID, claimed.BaseImageRef, b.ID, ttl)
		if err != nil {
			return err
		}
		sum := sha256.Sum256([]byte(rev.Dockerfile))
		msg = &tunnelv1.RunImageBuild{
			BuildId: claimed.ID, TenantId: claimed.TenantID, Spec: rev.Spec, DockerfileSha256: hex.EncodeToString(sum[:]),
			BaseImage: claimed.BaseImageRef, Platform: claimed.Platform,
			Limits:         &tunnelv1.Resources{CpuMillis: int64(settings.CPUCores) * 1000, MemoryBytes: int64(settings.MemoryGiB) << 30, DiskBytes: int64(settings.DiskGiB) << 30},
			TimeoutSeconds: int32(settings.BuildStepTimeout() / time.Second), //nolint:gosec // 平台设置，分钟数有限
			LogLimitBytes:  settings.LogLimitBytes(), SandboxRuntime: runtime,
			MaxAddedBytes: int64(settings.MaxAddedGiB) << 30,
			Scan:          &tunnelv1.ImageScanConfig{DbRepositories: s.cfg.ScanDBRepositories, JavaDbRepositories: s.cfg.ScanJavaDBRepositories},
		}
		if baseToken != "" {
			msg.BaseAuth = &tunnelv1.RegistryAuth{Server: s.registry.Host(), Token: baseToken}
		}
		if dbToken, err := s.registry.ScanDBPullToken(append(slices.Clone(s.cfg.ScanDBRepositories), s.cfg.ScanJavaDBRepositories...), b.ID, ttl); err != nil {
			return err
		} else if dbToken != "" {
			msg.Scan.DbAuth = &tunnelv1.RegistryAuth{Server: s.registry.Host(), Token: dbToken}
		}
		if claimed.Trigger == domain.BuildTriggerRescan {
			tok, err := s.registry.BuildPullToken(b.TenantID, claimed.ImageRef, b.ID, ttl)
			if err != nil {
				return err
			}
			msg.RescanImage, msg.RescanAuth = claimed.ImageRef, &tunnelv1.RegistryAuth{Server: s.registry.Host(), Token: tok}
		} else {
			push, _, err := s.registry.IssuePushToken(b.TenantID, img.Key, b.ID, ttl)
			if err != nil {
				return err
			}
			msg.PushRepository, msg.PushTag, msg.PushToken = repo, domain.StagingTag(claimed.ID), push
			if limited, remaining, stored, err := imageStorageHeadroom(ctx, q, b.TenantID); err != nil {
				return err
			} else if limited {
				msg.StorageLimited, msg.StorageRemainingBytes, msg.StoredLayers = true, remaining, stored
			}
		}
		return s.audit.Record(ctx, q, audit.Entry{
			TenantID: b.TenantID, ActorType: audit.ActorSystem, ActorID: "image-build", Action: "dispatchCustomImageBuild",
			ResourceType: "custom_image_build", ResourceID: b.ID,
			Params: map[string]any{"builder_target_id": node.TargetID, "builder_node_id": node.ID, "sandbox_runtime": runtime},
		})
	})
	if err != nil || msg == nil {
		return false, err
	}
	if s.egress != nil {
		projectID := ""
		if b.ProjectID.Valid {
			projectID = b.ProjectID.String
		}
		if msg.Egress, err = s.egress.BuildEgressRules(ctx, b.TenantID, projectID, now); err != nil {
			s.requeue(ctx, b, node.ID)
			return false, err
		}
	}
	sctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := s.nodes.Send(sctx, node.ID, &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_RunImageBuild{RunImageBuild: msg}}); err != nil {
		s.requeue(ctx, b, node.ID)
		return false, fmt.Errorf("send build to %s: %w", node.ID, err)
	}
	s.logger.InfoContext(ctx, "image build dispatched", "tenant_id", b.TenantID, "build_id", b.ID, "node_id", node.ID, "sandbox_runtime", runtime)
	return true, nil
}

func (s *ImageBuildService) requeue(ctx context.Context, b sqlc.CustomImageBuild, nodeID string) {
	err := s.store.WithScope(ctx, store.Scope{TenantID: b.TenantID}, func(q *sqlc.Queries) error {
		_, err := q.RequeueImageBuild(ctx, sqlc.RequeueImageBuildParams{TenantID: b.TenantID, ID: b.ID, BuilderNodeID: text(nodeID)})
		return err
	})
	if err != nil {
		s.logger.WarnContext(ctx, "requeue image build", "build_id", b.ID, "error", err)
	}
}

func (s *ImageBuildService) purgeLogs(ctx context.Context, cutoff time.Time) error {
	for range 10 {
		var n int64
		if err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
			var err error
			n, err = q.DeleteExpiredImageBuildLogs(ctx, sqlc.DeleteExpiredImageBuildLogsParams{Cutoff: ts(cutoff), MaxRows: imageBuildLogBatch})
			return err
		}); err != nil {
			return fmt.Errorf("delete expired image build logs: %w", err)
		}
		if n < imageBuildLogBatch {
			return nil
		}
	}
	return nil
}

func (s *ImageBuildService) Cancel(ctx context.Context, nodeID, buildID string) {
	if s == nil {
		return
	}
	s.clearVariantFail(buildID)
	s.sendCancel(ctx, nodeID, buildID, "cancelled")
}

func buildMinutesUsed(ctx context.Context, q *sqlc.Queries, tenantID string, now time.Time) (int64, *int64, error) {
	view, err := loadView(ctx, q, tenantID)
	if err != nil {
		return 0, nil, err
	}
	limit := view.Quotas.ImageBuildMinutes
	if limit == nil {
		return 0, nil, nil
	}
	used, err := q.TenantImageBuildSeconds(ctx, sqlc.TenantImageBuildSecondsParams{TenantID: tenantID, Since: ts(domain.QuotaMonthStart(now))})
	return used, limit, err
}

type buildResult struct {
	Status, Code, Message string
	ImageRef              string
	AddedBytes            int64
	Layers                []byteLayer
}

type byteLayer struct {
	Digest string `json:"digest"`
	Size   int64  `json:"size"`
	Base   bool   `json:"base"`
}

func finishImageBuild(ctx context.Context, q *sqlc.Queries, rec *audit.Recorder, b sqlc.CustomImageBuild, r buildResult, now time.Time) (sqlc.CustomImageBuild, error) {
	layers := r.Layers
	if layers == nil {
		layers = []byteLayer{}
	}
	raw, err := json.Marshal(layers)
	if err != nil {
		return b, err
	}
	out, err := q.FinishImageBuild(ctx, sqlc.FinishImageBuildParams{
		Status: r.Status, ErrorCode: r.Code, Error: r.Message, ImageRef: r.ImageRef, AddedBytes: r.AddedBytes, Layers: raw,
		Now: ts(now), TenantID: b.TenantID, ID: b.ID,
	})
	if err != nil {
		return b, err
	}
	if out.StartedAt.Valid && out.BuildSeconds > 0 {
		settings, err := imageBuildSettings(ctx, q)
		if err != nil {
			return out, err
		}
		project, user, target := "", "", ""
		if out.ProjectID.Valid {
			project = out.ProjectID.String
		}
		if out.CreatedBy.Valid {
			user = out.CreatedBy.String
		}
		if out.BuilderTargetID.Valid {
			target = out.BuilderTargetID.String
		}
		if err := q.InsertImageBuildUsage(ctx, sqlc.InsertImageBuildUsageParams{
			TenantID: out.TenantID, ProjectID: project, UserID: user, BuildID: out.ID, TargetID: target,
			StartedAt: out.StartedAt, CpuMillis: int64(settings.CPUCores) * 1000, MemoryBytes: int64(settings.MemoryGiB) << 30,
			Seconds: float64(out.BuildSeconds),
		}); err != nil {
			return out, err
		}
	}
	params := map[string]any{"status": out.Status, "build_seconds": out.BuildSeconds}
	if r.Code != "" {
		params["error_code"] = r.Code
	}
	if r.ImageRef != "" {
		params["image_ref"] = r.ImageRef
	}
	return out, rec.Record(ctx, q, audit.Entry{
		TenantID: out.TenantID, ActorType: audit.ActorSystem, ActorID: "image-build", Action: "finishCustomImageBuild",
		ResourceType: "custom_image_build", ResourceID: out.ID, Params: params,
	})
}

var digestPattern = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

func recordImageBuildStatus(ctx context.Context, st Store, rec *audit.Recorder, now time.Time, nodeID string, m *tunnelv1.ImageBuildStatus) (bool, error) {
	if !ids.Valid(ids.Tenant, m.GetTenantId()) || !ids.Valid(ids.CustomImageBuild, m.GetBuildId()) {
		return false, nil
	}
	var finished bool
	err := st.WithScope(ctx, store.Scope{TenantID: m.GetTenantId()}, func(q *sqlc.Queries) error {
		b, err := q.GetImageBuildOfNode(ctx, sqlc.GetImageBuildOfNodeParams{TenantID: m.GetTenantId(), ID: m.GetBuildId(), BuilderNodeID: text(nodeID)})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		next, err := domain.NextBuildStatus(b.Status, m.GetPhase())
		if err != nil {
			return nil
		}
		if !domain.BuildFinished(next) {
			_, err := q.AdvanceImageBuild(ctx, sqlc.AdvanceImageBuildParams{Status: next, TenantID: b.TenantID, ID: b.ID})
			return err
		}
		r := buildResult{Status: next, Code: truncate(m.GetErrorCode(), 64), Message: truncate(m.GetMessage(), 500)}
		if next == domain.BuildBuilt {
			ref := b.ImageRepository + "@" + m.GetImageDigest()
			switch {
			case !digestPattern.MatchString(m.GetImageDigest()) || b.ImageRepository == "":
				r = buildResult{Status: domain.BuildFailed, Code: domain.BuildErrPublishFailed, Message: "the build machine reported an invalid image digest"}
			case b.Trigger == domain.BuildTriggerRescan && ref != b.ImageRef:
				r = buildResult{Status: domain.BuildFailed, Code: domain.BuildErrPublishFailed, Message: "the build machine scanned a different image"}
			default:
				r.ImageRef, r.AddedBytes = ref, max(m.GetAddedBytes(), 0)
				for i, l := range m.GetLayers() {
					if i >= 512 || !digestPattern.MatchString(l.GetDigest()) {
						break
					}
					r.Layers = append(r.Layers, byteLayer{Digest: l.GetDigest(), Size: max(l.GetSize(), 0), Base: l.GetBase()})
				}
			}
		}
		if next == domain.BuildCancelled && !b.CancelRequestedAt.Valid {
			r = buildResult{Status: domain.BuildFailed, Code: domain.BuildErrBuilderLost, Message: "the build was interrupted on the build machine"}
		}
		out, err := finishImageBuild(ctx, q, rec, b, r, now)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		finished = true
		if out.Status != domain.BuildBuilt {
			return nil
		}
		return gateBuiltImage(ctx, q, rec, out, scanResultFromProto(m.GetScan()), m.GetStrippedFiles(), now)
	})
	return finished, err
}

func appendImageBuildLog(ctx context.Context, st Store, nodeID string, m *tunnelv1.ImageBuildLog) error {
	if !ids.Valid(ids.Tenant, m.GetTenantId()) || !ids.Valid(ids.CustomImageBuild, m.GetBuildId()) || m.GetSeq() < 0 ||
		len(m.GetData()) > domain.MaxBuildLogChunk {
		return nil
	}
	return st.WithScope(ctx, store.Scope{TenantID: m.GetTenantId()}, func(q *sqlc.Queries) error {
		b, err := q.GetImageBuildOfNode(ctx, sqlc.GetImageBuildOfNodeParams{TenantID: m.GetTenantId(), ID: m.GetBuildId(), BuilderNodeID: text(nodeID)})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		settings, err := imageBuildSettings(ctx, q)
		if err != nil {
			return err
		}
		size := int64(len(m.GetData()))
		if size == 0 || b.LogBytes+size > settings.LogLimitBytes() {
			if m.GetTruncated() || size > 0 {
				return q.RecordImageBuildLogBytes(ctx, sqlc.RecordImageBuildLogBytesParams{Bytes: 0, Truncated: true, TenantID: b.TenantID, ID: b.ID})
			}
			return nil
		}
		_, err = q.AppendImageBuildLogChunk(ctx, sqlc.AppendImageBuildLogChunkParams{
			TenantID:  b.TenantID,
			BuildID:   b.ID,
			Seq:       m.GetSeq(),
			Chunk:     m.GetData(),
			Bytes:     size,
			Truncated: m.GetTruncated(),
		})
		return err
	})
}

func touchImageBuilds(ctx context.Context, st Store, now time.Time, nodeID string, buildIDs []string) error {
	valid := make([]string, 0, len(buildIDs))
	for _, id := range buildIDs {
		if ids.Valid(ids.CustomImageBuild, id) && len(valid) < 256 {
			valid = append(valid, id)
		}
	}
	if len(valid) == 0 {
		return nil
	}
	return st.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		_, err := q.TouchImageBuildsOfNode(ctx, sqlc.TouchImageBuildsOfNodeParams{Now: ts(now), BuilderNodeID: text(nodeID), Ids: valid})
		return err
	})
}

func (s *CustomImageService) SetBuilds(b *ImageBuildService, enqueue func(context.Context) error) {
	s.builds, s.enqueueBuild = b, enqueue
}

func (s *CustomImageService) now() time.Time {
	if s.builds != nil {
		return s.builds.clk.Now()
	}
	return clock.Real{}.Now()
}

func (s *CustomImageService) loadManagedBuild(ctx context.Context, q *sqlc.Queries, a imageAccess, buildID string) (sqlc.CustomImageBuild, error) {
	b, err := q.GetCustomImageBuild(ctx, sqlc.GetCustomImageBuildParams{TenantID: a.tenantID, ID: buildID})
	if err != nil {
		return b, notFoundOr(err, "custom image build")
	}
	img, err := s.loadImage(ctx, q, a, b.CustomImageID, false)
	if err != nil {
		if errs.From(err).Code == errs.CodeNotFound {
			return b, errs.NotFound("custom image build")
		}
		return b, err
	}
	return b, a.canManage(img)
}

func (s *CustomImageService) CancelBuild(ctx context.Context, buildID string) (CustomImageBuildView, error) {
	var (
		out    CustomImageBuildView
		notify string
	)
	now := s.now()
	err := s.withWrite(ctx, func(q *sqlc.Queries, a imageAccess) error {
		b, err := s.loadManagedBuild(ctx, q, a, buildID)
		if err != nil {
			return err
		}
		switch {
		case b.Status == domain.BuildQueued:
			b, err = finishImageBuild(ctx, q, s.audit, b, buildResult{Status: domain.BuildCancelled}, now)
		case domain.BuildDispatched(b.Status):
			b, err = q.RequestImageBuildCancel(ctx, sqlc.RequestImageBuildCancelParams{Now: ts(now), TenantID: b.TenantID, ID: b.ID})
			notify = b.BuilderNodeID.String
		default:
			return errs.New(errs.CodeInvalidState, "the build has already finished").WithDetails(map[string]any{"status": b.Status})
		}
		if err != nil {
			return notFoundOrCode(err, errs.CodeInvalidState, "the build has already finished")
		}
		if out, err = imageBuildView(b); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "cancelCustomImageBuild", ResourceType: "custom_image_build", ResourceID: b.ID,
			Params: map[string]any{"custom_image_id": b.CustomImageID, "status": b.Status},
		})
	})
	if err != nil {
		return CustomImageBuildView{}, fmt.Errorf("cancel build %s: %w", buildID, err)
	}
	if notify != "" {
		s.builds.Cancel(ctx, notify, buildID)
	} else {
		s.builds.clearVariantFail(buildID)
	}
	return out, nil
}

type BuildLogChunk struct {
	Seq  int32
	Data []byte
}

type BuildLogPage struct {
	Items     []BuildLogChunk
	NextSeq   int32
	Complete  bool
	Truncated bool
	Status    string
}

type BuildLogReader struct {
	store             Store
	tenantID, buildID string
	identity          auth.Identity
	hasIdentity       bool
	now               func() time.Time
}

func (r *BuildLogReader) currentTime() time.Time {
	if r.now != nil {
		return r.now()
	}
	return time.Now()
}

func (s *CustomImageService) OpenBuildLogs(ctx context.Context, buildID string, follow bool) (*BuildLogReader, error) {
	var r *BuildLogReader
	err := s.withAccess(ctx, func(q *sqlc.Queries, a imageAccess) error {
		identity, ok := auth.FromContext(ctx)
		if !ok || identity.UserID != a.p.UserID {
			return errs.New(errs.CodeUnauthenticated, "build log identity is unavailable")
		}
		b, err := s.loadManagedBuild(ctx, q, a, buildID)
		if err != nil {
			return err
		}
		r = &BuildLogReader{store: s.store, tenantID: a.tenantID, buildID: b.ID, identity: identity, hasIdentity: true}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "getCustomImageBuildLogs", ResourceType: "custom_image_build", ResourceID: b.ID,
			Params: map[string]any{"custom_image_id": b.CustomImageID, "follow": follow},
		})
	})
	if err != nil {
		return nil, fmt.Errorf("open logs of %s: %w", buildID, err)
	}
	return r, nil
}

func (r *BuildLogReader) Read(ctx context.Context, afterSeq int32, limit int) (BuildLogPage, error) {
	if limit <= 0 || limit > maxBuildLogPage {
		limit = maxBuildLogPage
	}
	page := BuildLogPage{Items: []BuildLogChunk{}, NextSeq: afterSeq}
	if !r.hasIdentity {
		return page, errs.New(errs.CodeUnauthenticated, "build log authorization cannot be revalidated")
	}
	if current, ok := auth.FromContext(ctx); !ok || current.UserID != r.identity.UserID || current.SessionID != r.identity.SessionID || current.TokenID != r.identity.TokenID {
		return page, errs.New(errs.CodeUnauthenticated, "build log authorization changed")
	}
	sc, p, err := tenantAuth(ctx, authz.TenantRead)
	if err != nil {
		return page, fmt.Errorf("read logs of build %s: %w", r.buildID, err)
	}
	if sc.TenantID != r.tenantID {
		return page, fmt.Errorf("read logs of build %s: %w", r.buildID, errs.NotFound("custom image build"))
	}
	if r.identity.TokenID == "" && r.identity.SessionID == "" {
		return page, fmt.Errorf("read logs of build %s: %w", r.buildID, errors.New("stream session identity is missing"))
	}
	sc.ReadOnly = true
	tenantAdmin := authz.CanTenant(p, authz.CustomImageManage) == nil
	err = r.store.WithScopeTx(ctx, sc, func(q *sqlc.Queries, tx pgx.Tx) error {
		queryNow := r.currentTime()
		var (
			user         sqlc.User
			build        sqlc.CustomImageBuild
			projectRoles []sqlc.ListProjectRolesOfUserRow
			rolesLoaded  bool
		)
		phase1 := make([]func(q *sqlc.Queries) error, 0, 4)
		if !tenantAdmin {
			phase1 = append(phase1, func(bq *sqlc.Queries) error {
				rows, qErr := bq.ListProjectRolesOfUser(ctx, sqlc.ListProjectRolesOfUserParams{TenantID: r.tenantID, UserID: p.UserID})
				if qErr != nil {
					return qErr
				}
				projectRoles, rolesLoaded = rows, true
				return nil
			})
		}
		phase1 = append(phase1, streamIdentityBatchSteps(ctx, r.identity, queryNow, r.currentTime, &user, true)...)
		phase1 = append(phase1, func(bq *sqlc.Queries) error {
			b, qErr := bq.GetCustomImageBuild(ctx, sqlc.GetCustomImageBuildParams{TenantID: r.tenantID, ID: r.buildID})
			if qErr != nil {
				return notFoundOr(qErr, "custom image build")
			}
			build = b
			return nil
		})
		if err := store.Batch(ctx, tx, q, phase1...); err != nil {
			return err
		}

		access := imageAccessFromRoles(sc.TenantID, p, tenantAdmin, projectRoles)

		var (
			img         sqlc.CustomImage
			tenantRow   sqlc.Tenant
			tenantFound bool
			memberRow   sqlc.Membership
			memberFound bool
		)
		phase2 := make([]func(q *sqlc.Queries) error, 0, 3)
		phase2 = append(phase2, func(bq *sqlc.Queries) error {
			loaded, qErr := bq.GetCustomImage(ctx, sqlc.GetCustomImageParams{TenantID: r.tenantID, ID: build.CustomImageID})
			if qErr != nil {
				if errors.Is(qErr, pgx.ErrNoRows) {
					return errs.NotFound("custom image build")
				}
				return qErr
			}
			if !access.visible(loaded) {
				return errs.NotFound("custom image build")
			}
			img = loaded
			return nil
		})
		phase2 = append(phase2, func(bq *sqlc.Queries) error {
			t, qErr := bq.GetTenant(ctx, r.tenantID)
			if errors.Is(qErr, pgx.ErrNoRows) {
				return nil
			}
			if qErr != nil {
				return qErr
			}
			tenantRow, tenantFound = t, true
			return nil
		})
		if !user.IsSuperAdmin {
			phase2 = append(phase2, func(bq *sqlc.Queries) error {
				m, qErr := bq.GetMembership(ctx, sqlc.GetMembershipParams{TenantID: r.tenantID, UserID: r.identity.UserID})
				if errors.Is(qErr, pgx.ErrNoRows) {
					return nil
				}
				if qErr != nil {
					return qErr
				}
				memberRow, memberFound = m, true
				return nil
			})
		}
		if err := store.Batch(ctx, tx, q, phase2...); err != nil {
			return err
		}

		if !rolesLoaded && !user.IsSuperAdmin && tenantFound && tenantRow.Status == domain.TenantActive &&
			memberFound && memberRow.Status == "active" && memberRow.Role != authz.TenantAdmin {
			rows, qErr := q.ListProjectRolesOfUser(ctx, sqlc.ListProjectRolesOfUserParams{TenantID: r.tenantID, UserID: r.identity.UserID})
			if qErr != nil {
				return qErr
			}
			projectRoles = rows
		}

		filter := buildEventFilter(r.tenantID, r.identity.UserID, "tenant", user, tenantRow, tenantFound, memberRow, memberFound, projectRoles)
		if !filter.active || !canManageImageWithFilter(filter, img) {
			return errs.NotFound("custom image build")
		}

		rows, err := q.ListImageBuildLogs(ctx, sqlc.ListImageBuildLogsParams{TenantID: r.tenantID, BuildID: r.buildID, AfterSeq: afterSeq, MaxRows: int32(limit)}) //nolint:gosec // limit <= 64
		if err != nil {
			return err
		}
		for _, row := range rows {
			page.Items = append(page.Items, BuildLogChunk{Seq: row.Seq, Data: row.Chunk})
			page.NextSeq = row.Seq
		}
		page.Status, page.Truncated = build.Status, build.LogTruncated
		page.Complete = !domain.BuildInProgress(build.Status) && len(rows) < limit
		return nil
	})
	if err != nil {
		return page, fmt.Errorf("read logs of build %s: %w", r.buildID, err)
	}
	return page, nil
}

func canManageImageWithFilter(filter eventFilter, img sqlc.CustomImage) bool {
	if filter.superAdmin || filter.all {
		return true
	}
	if img.ProjectID.Valid {
		return filter.projects[img.ProjectID.String]
	}
	for projectID := range filter.projects {
		if availableTo(img, projectID) {
			return true
		}
	}
	return false
}
