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
	// maxRouteHealthBatchSize 是控制面单次向 Gateway 发送健康查询或冷却重置的候选数分片上限（与 Gateway maxRouteHealthCandidates 对齐，D-125）。
	maxRouteHealthBatchSize = 2000
	// maxRouteHealthBatchBytes 是单个分片编码为 JSON 后的体积上限（1.5 MiB，低于 Gateway 2 MiB 解码上限，避免超长模型名超限，D-125）。
	maxRouteHealthBatchBytes = 1536 << 10
	// routeHealthBatchEnvelopeBytes 为每批请求的固定外层 JSON 字段（tenant_id、revision_id、actor_user_id 等）预留字节。
	routeHealthBatchEnvelopeBytes = 512
	// resetCooldownPrepareTimeout 限制获取会话级 advisory lock 与执行派发前校验及预派发审计的总时限，
	// 避免发布方停滞时等待方长期占用共享数据库连接池（D-125）。
	resetCooldownPrepareTimeout = 10 * time.Second
	// resetCooldownDispatchTimeout 是派发前审计提交后调用 Gateway 执行清理的有界超时（脱离客户端断连取消，避免已完成变更却误记失败审计，D-125）。
	resetCooldownDispatchTimeout = 15 * time.Second
	// resetCooldownAuditTimeout 是 Gateway 变更后追记终态审计的独立超时（脱离客户端取消，防止断连丢结果审计，D-125）。
	resetCooldownAuditTimeout = 5 * time.Second
	// OpenAPI 声明的重置筛选字段长度上限（server/api/openapi.yaml ResetModelRouteGroupCooldownRequest）。
	maxResetFilterIDLength    = 64
	maxResetFilterModelLength = 256
	maxResetFilterProtoLength = 32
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

// ResetRouteCooldownInput 是手动重置路由组冷却或 Drain 游标的可选筛选参数。
// 筛选字段使用指针保留“未提供”与“显式提供空白”的区分，防止空白筛选误扩展为整组重置（D-125）。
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
		// 须在构造 Gateway 候选之前先完成所有停用判定（含项目可见交集与路由组停用），避免停用成员或无交集供应商命中/回退为 drain_active。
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
			if _, served := catalogServes(entries, m); !served {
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
	gatewayInstanceID := ""
	checkedAt := now
	if s.healthClient != nil {
		snaps, drainActiveKey, gwInstanceID, gwCheckedAt, batchCount, gwOK := s.fetchHealthSnapshots(ctx, sc.TenantID, rev.ID, strategy.Strategy, queryCands)
		if gwOK && len(snaps) == len(refs) {
			gatewayReachable = true
			gatewayInstanceID = gwInstanceID
			if !gwCheckedAt.IsZero() {
				checkedAt = gwCheckedAt.UTC()
			}
			// 无论因候选数还是 JSON 字节体积触发分片（batchCount > 1），在 drain 策略下跨分片统一计算唯一的 DrainActive 候选。
			if batchCount > 1 && strategy.Strategy == domain.RouteStrategyDrain {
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
	}, nil
}

func (s *ModelRouteGroupService) fetchHealthSnapshots(
	ctx context.Context,
	tenantID, revisionID, execStrategy string,
	queryCands []gateway.RouteHealthCandidateQuery,
) ([]gateway.RouteHealthCandidateResult, string, string, time.Time, int, bool) {
	if len(queryCands) == 0 {
		gwResp, gwErr := s.healthClient.RouteGroupHealth(ctx, gateway.RouteHealthRequest{
			TenantID:   tenantID,
			RevisionID: revisionID,
			Strategy:   execStrategy,
			Candidates: nil,
		})
		if gwErr != nil {
			return nil, "", "", time.Time{}, 0, false
		}
		return []gateway.RouteHealthCandidateResult{}, gwResp.DrainActiveKey, gwResp.GatewayInstanceID, gwResp.CheckedAt, 1, true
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
			return nil, "", "", time.Time{}, 0, false
		}
		if multiBatch {
			// 多批次读取必须每批都返回非空且一致的 gateway_instance_id，防止滚动升级期间把旧版与新版或不同副本快照混拼。
			if gwResp.GatewayInstanceID == "" {
				slog.WarnContext(ctx, "multi-batch route group health response missing gateway_instance_id; refusing to splice unidentified replicas",
					"tenant_id", tenantID, "revision_id", revisionID, "batch", i)
				return nil, "", "", time.Time{}, 0, false
			}
			if firstInstanceID == "" {
				firstInstanceID = gwResp.GatewayInstanceID
			} else if gwResp.GatewayInstanceID != firstInstanceID {
				slog.WarnContext(ctx, "route group health batch hit different gateway replica; refusing to splice mixed snapshots",
					"tenant_id", tenantID, "revision_id", revisionID, "batch", i,
					"first_gateway_instance_id", firstInstanceID, "gateway_instance_id", gwResp.GatewayInstanceID)
				return nil, "", "", time.Time{}, 0, false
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
	return all, drainKey, firstInstanceID, checkedAt, len(chunks), true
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
		itemBytes := len(raw) + 1 // comma separator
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
	// Gateway 明确返回 4xx 拒绝时在校验阶段即中止，未施加内存副作用；其余（超时、连接中断、5xx 等）视为结果不确定。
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

// WithResetPrepareTimeout 覆盖冷却重置的锁等待与派发前校验时限（≤ 0 时使用默认值 resetCooldownPrepareTimeout）。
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

	// 单连接会话级 advisory lock 跨越“版本校验+预派发审计事务 → Gateway 派发（无未提交事务）→ 终态审计事务”：
	// 1. 获取锁与派发前数据库校验受独立的 prepareCtx 服务时限约束，防止发布方停滞时等待方长期占用共享连接池；
	// 2. 与并发 Publish / Update / Delete 串行化，同时 Gateway 侧在施加内存清理的瞬间加 FOR SHARE 校验当前已发布版本作为终极护栏；
	// 3. 两次短事务复用同一物理连接顺序提交，即使 max_conns=1 也绝不自锁；终态审计固定 ULID，断连补记幂等无重复（D-125）。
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

		// 事务 1：校验已发布版本、expected_revision_id、筛选目标，并在实际派发到 Gateway 之前提交派发前审计（fail-closed）。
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
			if errors.Is(loadErr, pgx.ErrNoRows) {
				return errs.New(errs.CodeInvalidState, "route group has no published revision")
			}
			if loadErr != nil {
				return loadErr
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
			var (
				pids      []string
				providers []sqlc.ListModelRouteProvidersRow
				accounts  []sqlc.ListModelRouteAccountsForHealthRow
			)
			for _, m := range members {
				if !slices.Contains(pids, m.ProviderID) {
					pids = append(pids, m.ProviderID)
				}
			}
			if len(pids) > 0 {
				providers, loadErr = q.ListModelRouteProviders(prepareCtx, sqlc.ListModelRouteProvidersParams{TenantID: sc.TenantID, ProviderIds: pids})
				if loadErr != nil {
					return loadErr
				}
				accounts, loadErr = q.ListModelRouteAccountsForHealth(prepareCtx, sqlc.ListModelRouteAccountsForHealthParams{TenantID: sc.TenantID, ProviderIds: pids})
				if loadErr != nil {
					return loadErr
				}
			}

			providerByID := make(map[string]sqlc.ListModelRouteProvidersRow, len(providers))
			for _, pr := range providers {
				providerByID[pr.ID] = pr
			}
			acctsByProvider := make(map[string][]sqlc.ListModelRouteAccountsForHealthRow, len(providers))
			for _, ac := range accounts {
				acctsByProvider[ac.ProviderID] = append(acctsByProvider[ac.ProviderID], ac)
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
			// 派发前审计随事务 1 提交：若数据库不可用或请求已取消则直接回滚，绝不向 Gateway 施加内存副作用（D-125）。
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

		// 事务 1 已提交且仍持有会话级 advisory lock（无未提交事务）：脱离客户端断连取消、使用独立有界超时执行 Gateway 变更（D-125）。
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
					// 持锁连接可能在 Gateway RPC 期间异常断开：留待锁连接关闭释放后按同一审计 ID 幂等补记一次终态审计。
					deferredAudit = &entry
				}
				return mapped
			}
		} else {
			// 零目标已发布组（例如尚未添加账户）：仍探测 Gateway 可达性，保证 Gateway 离线时一致返回 503 UNAVAILABLE（D-125）。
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
		// 事务 2：仍在同一条物理连接上提交终态成功审计，确保执行结果与派发记录可关联闭环（D-125）。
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
		// 此时 advisory lock 连接已释放（若断连已关闭），在连接池空闲后按同一 ID 幂等补记一次终态审计（ON CONFLICT DO NOTHING）。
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
			// 第 0 批已施加变更后，后续批次遇到任何失败（如命中旧版副本返回 403、其他副本返回 409 或网络错误）
			// 均归类为跨副本/中途失败（ErrGatewayReplicaMismatch -> 503 + outcome_unknown=true + 保留已清部分计数）。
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
