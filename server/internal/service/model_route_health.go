package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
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
	RecentRPM      int32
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

// ResetRouteCooldownInput 是手动重置路由组冷却的可选筛选参数。
type ResetRouteCooldownInput struct {
	ProviderID   string
	AccountID    string
	BackendModel string
	ResetDrain   bool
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
	usableIdx := 0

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

		// 与 buildModelRoute 对齐计算成员是否参与实际路由，确定可用序号（供 drain 游标对齐）与停用原因。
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
		memberUsableIdx := -1
		if mv.DisabledReason == "" {
			memberUsableIdx = usableIdx
			usableIdx++
		}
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
				UsableIndex:       memberUsableIdx,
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
				if isActive {
					queryCands = append(queryCands, gateway.RouteHealthCandidateQuery{
						UsableIndex:    memberUsableIdx,
						ProviderID:     m.ProviderID,
						AccountID:      ac.ID,
						BackendModel:   m.BackendModel,
						Protocol:       m.Protocol,
						MaxConcurrency: int4Ptr(ac.MaxConcurrency),
						MaxRPM:         int4Ptr(ac.MaxRpm),
					})
					refs = append(refs, acctRef{memberIdx: i, acctIdx: acctIdx, active: true})
				}
			}
		}

		outMembers[i] = mv
	}

	gatewayReachable := false
	checkedAt := now
	if s.healthClient != nil {
		gwResp, gwErr := s.healthClient.RouteGroupHealth(ctx, gateway.RouteHealthRequest{
			TenantID:   sc.TenantID,
			RevisionID: rev.ID,
			Strategy:   strategy.Strategy,
			Candidates: queryCands,
		})
		if gwErr == nil && len(gwResp.Candidates) == len(refs) {
			gatewayReachable = true
			if !gwResp.CheckedAt.IsZero() {
				checkedAt = gwResp.CheckedAt.UTC()
			}
			for i, ref := range refs {
				sn := gwResp.Candidates[i]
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
				switch {
				case ac.Cooldown != nil:
					ac.Status = "cooling"
				case (ac.MaxConcurrency > 0 && ac.Inflight >= ac.MaxConcurrency) ||
					(ac.MaxRPM > 0 && ac.RecentRPM >= ac.MaxRPM) ||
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
		case coolingCount > 0 || busyCount > 0:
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
		Strategy:         strategy.Strategy,
		GatewayReachable: gatewayReachable,
		CheckedAt:        checkedAt,
		Members:          outMembers,
	}, nil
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

	in.ProviderID = strings.TrimSpace(in.ProviderID)
	in.AccountID = strings.TrimSpace(in.AccountID)
	in.BackendModel = strings.TrimSpace(in.BackendModel)
	if in.AccountID != "" && in.ProviderID == "" {
		return nil, errs.New(errs.CodeInvalidArgument, "provider_id is required when account_id is specified").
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

	type targetKey struct {
		providerID, accountID, backendModel, protocol string
	}
	seen := map[targetKey]bool{}
	var targets []gateway.RouteResetCooldownTarget
	addTarget := func(t gateway.RouteResetCooldownTarget) {
		k := targetKey{t.ProviderID, t.AccountID, t.BackendModel, t.Protocol}
		if seen[k] {
			return
		}
		seen[k] = true
		targets = append(targets, t)
	}

	for _, m := range members {
		if in.ProviderID != "" && m.ProviderID != in.ProviderID {
			continue
		}
		if in.BackendModel != "" && m.BackendModel != in.BackendModel {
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

	hasFilter := in.ProviderID != "" || in.AccountID != "" || in.BackendModel != ""
	if hasFilter && len(targets) == 0 {
		return nil, errs.NotFound("route group target")
	}

	if s.healthClient == nil {
		return nil, errGatewayTestUnavailable
	}

	var gwResp gateway.RouteResetCooldownResponse
	if len(targets) > 0 || in.ResetDrain {
		var gwErr error
		gwResp, gwErr = s.healthClient.ResetRouteGroupCooldown(ctx, gateway.RouteResetCooldownRequest{
			TenantID:   sc.TenantID,
			RevisionID: rev.ID,
			Targets:    targets,
			ResetDrain: in.ResetDrain,
		})
		if err := gatewayCallError(gwErr); err != nil {
			return nil, fmt.Errorf("reset model route group cooldown: %w", err)
		}
	} else {
		gwResp.ResetAt = s.clock.Now().UTC()
	}

	params := map[string]any{
		"revision_id":         rev.ID,
		"reset_drain":         in.ResetDrain,
		"targets":             len(targets),
		"cleared_cooldowns":   gwResp.ClearedCooldowns,
		"cleared_sunk":        gwResp.ClearedSunk,
		"cleared_slow_starts": gwResp.ClearedSlowStarts,
		"drain_reset":         gwResp.DrainReset,
	}
	if in.ProviderID != "" {
		params["provider_id"] = in.ProviderID
	}
	if in.AccountID != "" {
		params["account_id"] = in.AccountID
	}
	if in.BackendModel != "" {
		params["backend_model"] = in.BackendModel
	}
	if err := s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		return s.audit.Record(ctx, q, audit.Entry{
			Action:       "resetModelRouteGroupCooldown",
			ResourceType: "model_route_group",
			ResourceID:   group.ID,
			Params:       params,
		})
	}); err != nil {
		return nil, fmt.Errorf("reset model route group cooldown: %w", err)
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
