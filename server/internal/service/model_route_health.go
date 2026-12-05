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
	"time"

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
	// maxRouteHealthBatchSize 是控制面单次向 Gateway 发送健康查询或冷却重置的候选分片上限（与 Gateway maxRouteHealthCandidates 对齐，D-125）。
	maxRouteHealthBatchSize = 2000
	// resetCooldownAuditTimeout 是 Gateway 变更后追记终态审计的独立超时（脱离客户端取消，防止断连丢结果审计，D-125）。
	resetCooldownAuditTimeout = 5 * time.Second
)

// ModelRouteHealthClient 经 Gateway mTLS 通道读取与清理路由组的内存运行态（*gateway.ConnectionTestClient 满足，D-125）。
type ModelRouteHealthClient interface {
	RouteGroupHealth(ctx context.Context, req gateway.RouteHealthRequest) (gateway.RouteHealthResponse, error)
	ResetRouteGroupCooldown(ctx context.Context, req gateway.RouteResetCooldownRequest) (gateway.RouteResetCooldownResponse, error)
}

// RouteCooldownView 是账户当前生效的内存冷却视图（仅固定枚举与时间计数，D-076 / D-125）。
type RouteCooldownView struct {
	Scope            string
	Reason           string
	By               string
	Protocol         string
	Until            time.Time
	RemainingSeconds int64
	Failures         int32
}

// RouteAccountHealthView 是路由成员下单个账户（或外部连接级推理凭据）的运行态视图。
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

// RouteMemberHealthView 是已发布路由组单个成员的健康状态与账户明细。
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

// RouteGroupHealthView 是路由组实时健康快照。
type RouteGroupHealthView struct {
	RouteGroupID     string
	Published        bool
	RouteGroupStatus string
	RevisionID       string
	RevisionNo       *int32
	Strategy         string
	GatewayReachable bool
	CheckedAt        time.Time
	Members          []RouteMemberHealthView
}

// ResetRouteCooldownInput 是手动重置路由组冷却或 Drain 游标的可选筛选参数。
type ResetRouteCooldownInput struct {
	MemberID     string
	ProviderID   string
	AccountID    string
	BackendModel string
	Protocol     string
	ResetDrain   bool
	DrainOnly    bool
}

// ResetRouteCooldownView 是重置路由组冷却的结果。
type ResetRouteCooldownView struct {
	RouteGroupID      string
	RevisionID        string
	ClearedCooldowns  int32
	ClearedSunk       int32
	ClearedSlowStarts int32
	DrainReset        bool
	ResetAt           time.Time
}

// WithHealthClient 注入用于查询与清理路由组运行态的 Gateway mTLS 客户端。
func (s *ModelRouteGroupService) WithHealthClient(c ModelRouteHealthClient) *ModelRouteGroupService {
	s.healthClient = c
	return s
}

// WithPluginIntegrityFailures 设置本进程摘要校验失败而停用的插件列表，供成员健康诊断准确标记 plugin_disabled。
func (s *ModelRouteGroupService) WithPluginIntegrityFailures(keys []string) *ModelRouteGroupService {
	s.failedPlugins = slices.Clone(keys)
	return s
}

// GetHealth 返回路由组当前发布版本的成员与账户实时运行态（租户管理员，D-125）。
// 未发布路由组返回 published=false 与空成员列表；Gateway 未启用或不可达时返回 gateway_reachable=false 并保留静态配置与停用诊断。
func (s *ModelRouteGroupService) GetHealth(ctx context.Context, id string) (*RouteGroupHealthView, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, fmt.Errorf("model route group health: %w", err)
	}
	if err := authz.CanTenant(p, authz.RouteGroupManage); err != nil {
		return nil, fmt.Errorf("model route group health: %w", err)
	}

	var (
		group     sqlc.ModelRouteGroup
		rev       sqlc.ModelRouteRevision
		hasRev    bool
		strategy  domain.RouteStrategySnapshot
		members   []domain.RouteMember
		providers []sqlc.ListModelRouteProvidersRow
		entries   []sqlc.ListModelRouteCatalogEntriesRow
		accounts  []sqlc.ListModelRouteAccountsForHealthRow
		plugins   map[string]string
	)
	if err := s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		var loadErr error
		group, loadErr = loadRouteGroup(ctx, q, sc.TenantID, id, false)
		if loadErr != nil {
			return loadErr
		}
		if !group.PublishedRevisionID.Valid || group.PublishedRevisionID.String == "" {
			return nil
		}
		rev, loadErr = q.GetModelRouteRevision(ctx, sqlc.GetModelRouteRevisionParams{
			TenantID: sc.TenantID, RouteGroupID: group.ID, ID: group.PublishedRevisionID.String,
		})
		if errors.Is(loadErr, pgx.ErrNoRows) {
			return nil
		}
		if loadErr != nil {
			return fmt.Errorf("load published revision %s: %w", group.PublishedRevisionID.String, loadErr)
		}
		hasRev = true
		if err := json.Unmarshal(rev.StrategySnapshot, &strategy); err != nil {
			return fmt.Errorf("decode strategy of %s: %w", rev.ID, err)
		}
		if err := json.Unmarshal(rev.MembersSnapshot, &members); err != nil {
			return fmt.Errorf("decode members of %s: %w", rev.ID, err)
		}
		var pids []string
		for _, m := range members {
			if !slices.Contains(pids, m.ProviderID) {
				pids = append(pids, m.ProviderID)
			}
		}
		if len(pids) == 0 {
			return nil
		}
		providers, loadErr = q.ListModelRouteProviders(ctx, sqlc.ListModelRouteProvidersParams{TenantID: sc.TenantID, ProviderIds: pids})
		if loadErr != nil {
			return loadErr
		}
		entries, loadErr = q.ListModelRouteCatalogEntries(ctx, sqlc.ListModelRouteCatalogEntriesParams{TenantID: sc.TenantID, ProviderIds: pids})
		if loadErr != nil {
			return loadErr
		}
		accounts, loadErr = q.ListModelRouteAccountsForHealth(ctx, sqlc.ListModelRouteAccountsForHealthParams{TenantID: sc.TenantID, ProviderIds: pids})
		if loadErr != nil {
			return loadErr
		}
		plugins, loadErr = gatewayPluginStates(ctx, q, sc.TenantID, s.failedPlugins)
		return loadErr
	}); err != nil {
		return nil, fmt.Errorf("model route group health: %w", err)
	}

	now := s.clock.Now().UTC()
	if !hasRev {
		return &RouteGroupHealthView{
			RouteGroupID:     group.ID,
			Published:        false,
			RouteGroupStatus: group.Status,
			Strategy:         group.Strategy,
			GatewayReachable: s.healthClient != nil,
			CheckedAt:        now,
			Members:          []RouteMemberHealthView{},
		}, nil
	}

	providerByID := make(map[string]sqlc.ListModelRouteProvidersRow, len(providers))
	for _, pr := range providers {
		providerByID[pr.ID] = pr
	}
	acctsByProvider := make(map[string][]sqlc.ListModelRouteAccountsForHealthRow, len(providers))
	for _, ac := range accounts {
		acctsByProvider[ac.ProviderID] = append(acctsByProvider[ac.ProviderID], ac)
	}

	type acctRef struct {
		memberIdx int
		acctIdx   int
		active    bool
	}
	var (
		queryCands []gateway.RouteHealthCandidateQuery
		refs       []acctRef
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

		// 与 buildModelRoute 对齐计算成员是否参与实际路由及停用原因；SnapshotIndex 始终使用发布快照下标 i，
		// 即使其他成员因项目可见范围被过滤，drain 游标键仍与运行时 Candidate.key() 一一对应（D-125）。
		switch {
		case !m.IsEnabled():
			mv.DisabledReason = "member_disabled"
		case !foundProvider:
			mv.DisabledReason = "provider_missing"
		case pr.Status != domain.GatewayStatusActive:
			mv.DisabledReason = "provider_disabled"
		case gatewayPluginReason(plugins, pr.PluginKey) != "":
			mv.DisabledReason = "plugin_disabled"
		default:
			if _, served := catalogServes(entries, m); !served {
				mv.DisabledReason = "catalog_disabled"
			}
		}
		memberUsable := mv.DisabledReason == ""
		if mv.DisabledReason == "" && group.Status == domain.RouteGroupDisabled {
			mv.DisabledReason = "route_group_disabled"
		}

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
			refs = append(refs, acctRef{memberIdx: i, acctIdx: 0, active: true})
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
				// 停用或无凭据账户也向 Gateway 查询内存状态，使仍在生效的冷却与沉底在界面可见并可手动清理（D-125）；
				// Usable 置为 false，防止参与 drain 活动位匹配或成员活跃路由汇总。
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
				refs = append(refs, acctRef{memberIdx: i, acctIdx: acctIdx, active: isActive})
			}
		}

		outMembers[i] = mv
	}

	gatewayReachable := false
	checkedAt := now
	if s.healthClient != nil {
		snaps, drainActiveKey, gwCheckedAt, gwOK := s.fetchHealthSnapshots(ctx, sc.TenantID, rev.ID, strategy.Strategy, queryCands)
		if gwOK && len(snaps) == len(refs) {
			gatewayReachable = true
			if !gwCheckedAt.IsZero() {
				checkedAt = gwCheckedAt.UTC()
			}
			// 若发生分片查询（> 2000 候选）且策略为 drain，跨分片统一计算唯一的 DrainActive 候选，避免多分片重复回退。
			if len(queryCands) > maxRouteHealthBatchSize && strategy.Strategy == domain.RouteStrategyDrain {
				reconcileBatchedDrainActive(queryCands, snaps, drainActiveKey)
			}
			for i, ref := range refs {
				sn := snaps[i]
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
	}

	// 汇总每个成员的状态、测速与冷却截止时间。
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
		RouteGroupID:     group.ID,
		Published:        true,
		RouteGroupStatus: group.Status,
		RevisionID:       rev.ID,
		RevisionNo:       &revNo,
		Strategy:         strategy.EffectiveStrategy(),
		GatewayReachable: gatewayReachable,
		CheckedAt:        checkedAt,
		Members:          outMembers,
	}, nil
}

func (s *ModelRouteGroupService) fetchHealthSnapshots(
	ctx context.Context,
	tenantID, revisionID, execStrategy string,
	queryCands []gateway.RouteHealthCandidateQuery,
) ([]gateway.RouteHealthCandidateResult, string, time.Time, bool) {
	if len(queryCands) == 0 {
		gwResp, gwErr := s.healthClient.RouteGroupHealth(ctx, gateway.RouteHealthRequest{
			TenantID:   tenantID,
			RevisionID: revisionID,
			Strategy:   execStrategy,
			Candidates: nil,
		})
		if gwErr != nil {
			return nil, "", time.Time{}, false
		}
		return []gateway.RouteHealthCandidateResult{}, gwResp.DrainActiveKey, gwResp.CheckedAt, true
	}
	all := make([]gateway.RouteHealthCandidateResult, 0, len(queryCands))
	var (
		drainKey  string
		checkedAt time.Time
	)
	for start := 0; start < len(queryCands); start += maxRouteHealthBatchSize {
		end := min(start+maxRouteHealthBatchSize, len(queryCands))
		chunk := queryCands[start:end]
		gwResp, gwErr := s.healthClient.RouteGroupHealth(ctx, gateway.RouteHealthRequest{
			TenantID:   tenantID,
			RevisionID: revisionID,
			Strategy:   execStrategy,
			Candidates: chunk,
		})
		if gwErr != nil || len(gwResp.Candidates) != len(chunk) {
			return nil, "", time.Time{}, false
		}
		if start == 0 {
			drainKey = gwResp.DrainActiveKey
		}
		if !gwResp.CheckedAt.IsZero() {
			checkedAt = gwResp.CheckedAt
		}
		all = append(all, gwResp.Candidates...)
	}
	return all, drainKey, checkedAt, true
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

// ResetCooldown 手动清除路由组当前发布版本中成员与账户的内存冷却、慢启动与沉底状态（租户管理员，写审计，D-125）。
// 筛选条件必须命中当前路由组已发布版本的成员与账户，禁止借道清理未引用连接或其他租户的运行态。
func (s *ModelRouteGroupService) ResetCooldown(ctx context.Context, id string, in ResetRouteCooldownInput) (*ResetRouteCooldownView, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, fmt.Errorf("reset model route group cooldown: %w", err)
	}
	if err := authz.CanTenant(p, authz.RouteGroupManage); err != nil {
		return nil, fmt.Errorf("reset model route group cooldown: %w", err)
	}

	in.MemberID = strings.TrimSpace(in.MemberID)
	in.ProviderID = strings.TrimSpace(in.ProviderID)
	in.AccountID = strings.TrimSpace(in.AccountID)
	in.BackendModel = strings.TrimSpace(in.BackendModel)
	in.Protocol = strings.TrimSpace(in.Protocol)
	if in.Protocol != "" {
		if _, ok := wire.ParseProtocol(in.Protocol); !ok {
			return nil, errs.New(errs.CodeInvalidArgument, "invalid protocol").
				WithDetails(map[string]any{"field": "protocol"})
		}
	}
	hasFilter := in.MemberID != "" || in.ProviderID != "" || in.AccountID != "" || in.BackendModel != "" || in.Protocol != ""
	if in.DrainOnly {
		if hasFilter {
			return nil, errs.New(errs.CodeInvalidArgument, "drain_only cannot be combined with member or account filters").
				WithDetails(map[string]any{"field": "drain_only"})
		}
		in.ResetDrain = true
	} else if in.AccountID != "" && in.ProviderID == "" && in.MemberID == "" {
		return nil, errs.New(errs.CodeInvalidArgument, "provider_id or member_id is required when account_id is specified").
			WithDetails(map[string]any{"field": "provider_id"})
	}

	var (
		group     sqlc.ModelRouteGroup
		rev       sqlc.ModelRouteRevision
		members   []domain.RouteMember
		providers []sqlc.ListModelRouteProvidersRow
		accounts  []sqlc.ListModelRouteAccountsForHealthRow
	)
	if err := s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		var loadErr error
		group, loadErr = loadRouteGroup(ctx, q, sc.TenantID, id, false)
		if loadErr != nil {
			return loadErr
		}
		if !group.PublishedRevisionID.Valid || group.PublishedRevisionID.String == "" {
			return errs.New(errs.CodeInvalidState, "route group has no published revision")
		}
		rev, loadErr = q.GetModelRouteRevision(ctx, sqlc.GetModelRouteRevisionParams{
			TenantID: sc.TenantID, RouteGroupID: group.ID, ID: group.PublishedRevisionID.String,
		})
		if errors.Is(loadErr, pgx.ErrNoRows) {
			return errs.New(errs.CodeInvalidState, "route group has no published revision")
		}
		if loadErr != nil {
			return loadErr
		}
		if err := json.Unmarshal(rev.MembersSnapshot, &members); err != nil {
			return fmt.Errorf("decode members of %s: %w", rev.ID, err)
		}
		var pids []string
		for _, m := range members {
			if !slices.Contains(pids, m.ProviderID) {
				pids = append(pids, m.ProviderID)
			}
		}
		if len(pids) == 0 {
			return nil
		}
		providers, loadErr = q.ListModelRouteProviders(ctx, sqlc.ListModelRouteProvidersParams{TenantID: sc.TenantID, ProviderIds: pids})
		if loadErr != nil {
			return loadErr
		}
		accounts, loadErr = q.ListModelRouteAccountsForHealth(ctx, sqlc.ListModelRouteAccountsForHealthParams{TenantID: sc.TenantID, ProviderIds: pids})
		return loadErr
	}); err != nil {
		return nil, fmt.Errorf("reset model route group cooldown: %w", err)
	}

	providerByID := make(map[string]sqlc.ListModelRouteProvidersRow, len(providers))
	for _, pr := range providers {
		providerByID[pr.ID] = pr
	}
	acctsByProvider := make(map[string][]sqlc.ListModelRouteAccountsForHealthRow, len(providers))
	for _, ac := range accounts {
		acctsByProvider[ac.ProviderID] = append(acctsByProvider[ac.ProviderID], ac)
	}

	var targets []gateway.RouteResetCooldownTarget
	if !in.DrainOnly {
		type targetKey struct {
			providerID, accountID, backendModel, protocol string
		}
		seen := map[targetKey]bool{}
		addTarget := func(t gateway.RouteResetCooldownTarget) {
			k := targetKey{t.ProviderID, t.AccountID, t.BackendModel, t.Protocol}
			if seen[k] {
				return
			}
			seen[k] = true
			targets = append(targets, t)
		}

		for _, m := range members {
			if in.MemberID != "" && m.ID != in.MemberID {
				continue
			}
			if in.ProviderID != "" && m.ProviderID != in.ProviderID {
				continue
			}
			if in.BackendModel != "" && m.BackendModel != in.BackendModel {
				continue
			}
			if in.Protocol != "" && m.Protocol != in.Protocol {
				continue
			}
			pr, found := providerByID[m.ProviderID]
			if !found {
				continue
			}
			if pr.ProviderKind == domain.GatewayKindExternal {
				if in.AccountID != "" {
					continue
				}
				addTarget(gateway.RouteResetCooldownTarget{
					ProviderID:        m.ProviderID,
					AccountID:         "",
					BackendModel:      m.BackendModel,
					Protocol:          m.Protocol,
					ExternalConnector: true,
					Conversion:        pr.Conversion,
				})
				continue
			}
			for _, ac := range acctsByProvider[m.ProviderID] {
				if in.AccountID != "" && ac.ID != in.AccountID {
					continue
				}
				addTarget(gateway.RouteResetCooldownTarget{
					ProviderID:   m.ProviderID,
					AccountID:    ac.ID,
					BackendModel: m.BackendModel,
					Protocol:     m.Protocol,
				})
			}
		}

		if hasFilter && len(targets) == 0 {
			return nil, errs.NotFound("route group target")
		}
	}

	if s.healthClient == nil {
		return nil, errGatewayTestUnavailable
	}

	correlationID := ids.New(ids.AuditLog)
	baseAuditParams := func() map[string]any {
		pMap := map[string]any{
			"correlation_id": correlationID,
			"revision_id":    rev.ID,
			"drain_only":     in.DrainOnly,
			"reset_drain":    in.ResetDrain,
			"targets":        len(targets),
		}
		if in.MemberID != "" {
			pMap["member_id"] = in.MemberID
		}
		if in.ProviderID != "" {
			pMap["provider_id"] = in.ProviderID
		}
		if in.AccountID != "" {
			pMap["account_id"] = in.AccountID
		}
		if in.BackendModel != "" {
			pMap["backend_model"] = in.BackendModel
		}
		if in.Protocol != "" {
			pMap["protocol"] = in.Protocol
		}
		return pMap
	}

	var gwResp gateway.RouteResetCooldownResponse
	if len(targets) > 0 || in.ResetDrain {
		// 先持久化派发前审计（fail-closed）：数据库不可用或请求已取消时绝不向 Gateway 施加内存副作用（D-125）。
		if err := s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
			return s.audit.Record(ctx, q, audit.Entry{
				Action:       "resetModelRouteGroupCooldownDispatch",
				ResourceType: "model_route_group",
				ResourceID:   group.ID,
				Result:       audit.ResultSuccess,
				Params:       baseAuditParams(),
			})
		}); err != nil {
			return nil, fmt.Errorf("reset model route group cooldown dispatch audit: %w", err)
		}

		var gwErr error
		gwResp, gwErr = s.dispatchResetCooldown(ctx, sc.TenantID, rev.ID, p.UserID, correlationID, targets, in.ResetDrain)
		if mapped := gatewayCallError(gwErr); mapped != nil {
			failParams := baseAuditParams()
			failParams["code"] = errs.From(mapped).Code
			failParams["cleared_cooldowns"] = gwResp.ClearedCooldowns
			failParams["cleared_sunk"] = gwResp.ClearedSunk
			failParams["cleared_slow_starts"] = gwResp.ClearedSlowStarts
			failParams["drain_reset"] = gwResp.DrainReset
			auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), resetCooldownAuditTimeout)
			if aErr := s.store.WithScope(auditCtx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
				return s.audit.Record(auditCtx, q, audit.Entry{
					Action:       "resetModelRouteGroupCooldown",
					ResourceType: "model_route_group",
					ResourceID:   group.ID,
					Result:       audit.ResultFailure,
					Params:       failParams,
				})
			}); aErr != nil {
				slog.ErrorContext(auditCtx, "record failed route cooldown reset audit",
					"correlation_id", correlationID, "route_group_id", group.ID, "error", aErr)
			}
			cancel()
			return nil, fmt.Errorf("reset model route group cooldown: %w", mapped)
		}
	} else {
		gwResp.ResetAt = s.clock.Now().UTC()
	}

	params := baseAuditParams()
	params["cleared_cooldowns"] = gwResp.ClearedCooldowns
	params["cleared_sunk"] = gwResp.ClearedSunk
	params["cleared_slow_starts"] = gwResp.ClearedSlowStarts
	params["drain_reset"] = gwResp.DrainReset
	// Gateway 已完成内存变更：脱离客户端断连取消追记终态成功审计，确保执行结果与派发记录可关联闭环（D-125）。
	auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), resetCooldownAuditTimeout)
	auditErr := s.store.WithScope(auditCtx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		return s.audit.Record(auditCtx, q, audit.Entry{
			Action:       "resetModelRouteGroupCooldown",
			ResourceType: "model_route_group",
			ResourceID:   group.ID,
			Result:       audit.ResultSuccess,
			Params:       params,
		})
	})
	cancel()
	if auditErr != nil {
		slog.ErrorContext(auditCtx, "record succeeded route cooldown reset audit",
			"correlation_id", correlationID, "route_group_id", group.ID, "error", auditErr)
		return nil, fmt.Errorf("reset model route group cooldown: %w", auditErr)
	}

	resetAt := gwResp.ResetAt.UTC()
	if resetAt.IsZero() {
		resetAt = s.clock.Now().UTC()
	}
	return &ResetRouteCooldownView{
		RouteGroupID:      group.ID,
		RevisionID:        rev.ID,
		ClearedCooldowns:  gwResp.ClearedCooldowns,
		ClearedSunk:       gwResp.ClearedSunk,
		ClearedSlowStarts: gwResp.ClearedSlowStarts,
		DrainReset:        gwResp.DrainReset,
		ResetAt:           resetAt,
	}, nil
}

func (s *ModelRouteGroupService) dispatchResetCooldown(
	ctx context.Context,
	tenantID, revisionID, actorUserID, correlationID string,
	targets []gateway.RouteResetCooldownTarget,
	resetDrain bool,
) (gateway.RouteResetCooldownResponse, error) {
	if len(targets) == 0 {
		return s.healthClient.ResetRouteGroupCooldown(ctx, gateway.RouteResetCooldownRequest{
			TenantID:      tenantID,
			RevisionID:    revisionID,
			ActorUserID:   actorUserID,
			CorrelationID: correlationID,
			Targets:       nil,
			ResetDrain:    resetDrain,
		})
	}
	var total gateway.RouteResetCooldownResponse
	for start := 0; start < len(targets); start += maxRouteHealthBatchSize {
		end := min(start+maxRouteHealthBatchSize, len(targets))
		resp, err := s.healthClient.ResetRouteGroupCooldown(ctx, gateway.RouteResetCooldownRequest{
			TenantID:      tenantID,
			RevisionID:    revisionID,
			ActorUserID:   actorUserID,
			CorrelationID: correlationID,
			Targets:       targets[start:end],
			ResetDrain:    resetDrain && start == 0,
		})
		if err != nil {
			return total, err
		}
		total.ClearedCooldowns += resp.ClearedCooldowns
		total.ClearedSunk += resp.ClearedSunk
		total.ClearedSlowStarts += resp.ClearedSlowStarts
		total.DrainReset = total.DrainReset || resp.DrainReset
		if !resp.ResetAt.IsZero() {
			total.ResetAt = resp.ResetAt
		}
	}
	return total, nil
}
