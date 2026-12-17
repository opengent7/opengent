package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// 令牌仅在签发/轮换响应返回一次，库内只存哈希，审计与事件严禁含令牌或哈希。
type ModelVirtualKeyService struct {
	store          Store
	audit          *audit.Recorder
	clock          clock.Clock
	publicURL      string
	gatewayEnabled bool
}

func NewModelVirtualKeyService(s Store, rec *audit.Recorder, c clock.Clock, gatewayEnabled bool, publicURL string) *ModelVirtualKeyService {
	return &ModelVirtualKeyService{store: s, audit: rec, clock: c, gatewayEnabled: gatewayEnabled, publicURL: publicURL}
}

type ModelVirtualKeyPolicy struct {
	Enabled          bool
	MaxTTLDays       int
	DefaultTTLDays   int
	MemberLimit      int
	Issuers          string
	GatewayAvailable bool
	Endpoints        *ModelGatewayEndpoints
}

type ModelGatewayEndpoints struct {
	Anthropic, Chat, Responses, Gemini string
}

type ModelVirtualKeyPage struct {
	Items         []ModelVirtualKeyView
	NextPageToken string
	Policy        ModelVirtualKeyPolicy
}

type IssuedModelVirtualKey struct {
	ModelVirtualKeyView
	Token     string
	Endpoints *ModelGatewayEndpoints
}

type CreateModelVirtualKeyInput struct {
	ProjectID         string
	Name              string
	TTLDays           *int
	InstanceID        string
	RouteGroupIDs     []string
	ModelPatterns     []string
	BudgetUSDDaily    *float64
	BudgetUSDMonthly  *float64
	BudgetTokensDaily *int64
	MaxConcurrency    *int32
}

type ModelVirtualKeyFilter struct {
	ProjectID string
	UserID    string
}

func (s *ModelVirtualKeyService) endpoints() *ModelGatewayEndpoints {
	if !s.gatewayEnabled || s.publicURL == "" {
		return nil
	}
	return &ModelGatewayEndpoints{
		Anthropic: config.ModelGatewayEndpoint(s.publicURL, "/m/anthropic"),
		Chat:      config.ModelGatewayEndpoint(s.publicURL, "/m/chat/v1"),
		Responses: config.ModelGatewayEndpoint(s.publicURL, "/m/responses/v1"),
		Gemini:    config.ModelGatewayEndpoint(s.publicURL, "/m/gemini"),
	}
}

func (s *ModelVirtualKeyService) policyView(p domain.SecurityPolicy) ModelVirtualKeyPolicy {
	def, _ := domain.VirtualKeyTTLDays(nil, p.ModelVirtualKeyMaxTTLDays)
	ep := s.endpoints()
	return ModelVirtualKeyPolicy{
		Enabled: p.AllowModelVirtualKeys, MaxTTLDays: p.ModelVirtualKeyMaxTTLDays, DefaultTTLDays: def,
		MemberLimit: p.ModelVirtualKeyMemberLimit, Issuers: p.ModelVirtualKeyIssuers,
		GatewayAvailable: ep != nil, Endpoints: ep,
	}
}

// 个人 API Token 默认禁止写操作（防止长期令牌派生或篡改模型凭据），须平台开启 personal_tokens_manage_model_keys 才放行。
func (s *ModelVirtualKeyService) checkPersonalTokenWrite(ctx context.Context, tenantID, userID string) error {
	if id, _ := auth.FromContext(ctx); id.TokenID != "" && !id.IsServiceAccount() {
		var settings domain.ModelGatewaySettings
		var loadErr error
		if err := s.store.WithScope(ctx, store.Scope{TenantID: tenantID, UserID: userID, ReadOnly: true}, func(q *sqlc.Queries) error {
			settings, loadErr = modelGatewaySettings(ctx, q)
			return loadErr
		}); err != nil {
			return fmt.Errorf("load model gateway settings: %w", err)
		}
		if !settings.PersonalTokensManageModelKeys {
			return errs.New(errs.CodePermissionDenied, "personal API tokens cannot manage model API keys").
				WithDetails(map[string]any{"reason": "personal_token"})
		}
	}
	return nil
}

func (s *ModelVirtualKeyService) caller(ctx context.Context, write bool) (string, string, error) {
	sc, p, err := tenantAuth(ctx, authz.TenantRead)
	if err != nil {
		return "", "", err
	}
	if write {
		if err := s.checkPersonalTokenWrite(ctx, sc.TenantID, p.UserID); err != nil {
			return "", "", err
		}
	}
	return sc.TenantID, p.UserID, nil
}

func loadSecurityPolicy(ctx context.Context, q *sqlc.Queries, tenantID string) (domain.SecurityPolicy, error) {
	raw, err := q.GetTenantSecurityPolicy(ctx, tenantID)
	if err != nil {
		return domain.SecurityPolicy{}, fmt.Errorf("load security policy of %s: %w", tenantID, err)
	}
	policy, err := domain.ParseSecurityPolicy(raw)
	if err != nil {
		return policy, fmt.Errorf("decode security policy of %s: %w", tenantID, err)
	}
	return policy, nil
}

func (s *ModelVirtualKeyService) ListMine(ctx context.Context, pageSize int, pageToken string) (*ModelVirtualKeyPage, error) {
	tenantID, userID, err := s.caller(ctx, false)
	if err != nil {
		return nil, err
	}
	return s.list(ctx, tenantID, userID, ModelVirtualKeyFilter{UserID: userID}, pageSize, pageToken)
}

type ModelKeyModel struct {
	Protocol     string
	Slug         string
	Name         string
	RouteGroupID string
}

func (s *ModelVirtualKeyService) ListMineModels(ctx context.Context, projectID string) ([]ModelKeyModel, error) {
	tenantID, userID, err := s.caller(ctx, false)
	if err != nil {
		return nil, err
	}
	if projectID == "" {
		return nil, invalidArgument("project_id", errors.New("project_id is required"))
	}
	var out []ModelKeyModel
	err = s.store.WithScope(ctx, store.Scope{TenantID: tenantID, UserID: userID, ReadOnly: true}, func(q *sqlc.Queries) error {
		role, err := projectRole(ctx, q, tenantID, projectID, userID)
		if err != nil {
			return err
		}
		if role == "" {
			return errs.NotFound("project")
		}
		routes, err := listProjectGatewayRoutesForProtocols(ctx, q, tenantID, projectID, virtualKeyGatewayProtocols)
		if err != nil {
			return err
		}
		for _, proto := range virtualKeyGatewayProtocols {
			for _, m := range routes.Models[proto] {
				out = append(out, ModelKeyModel{
					Protocol: proto, Slug: m.Slug, Name: m.Name,
					RouteGroupID: routes.RouteGroupBySlug[m.Slug],
				})
			}
		}
		return nil
	})
	return out, err
}

func (s *ModelVirtualKeyService) ListTenant(ctx context.Context, f ModelVirtualKeyFilter, pageSize int, pageToken string) (*ModelVirtualKeyPage, error) {
	sc, _, err := tenantAuth(ctx, authz.ModelVirtualKeyManage)
	if err != nil {
		return nil, err
	}
	return s.list(ctx, sc.TenantID, sc.UserID, f, pageSize, pageToken)
}

func (s *ModelVirtualKeyService) list(ctx context.Context, tenantID, userID string, f ModelVirtualKeyFilter, pageSize int, pageToken string) (*ModelVirtualKeyPage, error) {
	at, before, size, err := pageArgs(pageToken, pageSize)
	if err != nil {
		return nil, err
	}
	out := &ModelVirtualKeyPage{}
	now := s.clock.Now()
	err = s.store.WithScope(ctx, store.Scope{TenantID: tenantID, UserID: userID}, func(q *sqlc.Queries) error {
		policy, err := loadSecurityPolicy(ctx, q, tenantID)
		if err != nil {
			return err
		}
		out.Policy = s.policyView(policy)
		rows, err := q.ListModelVirtualKeys(ctx, sqlc.ListModelVirtualKeysParams{
			TenantID: tenantID, UserID: optText(f.UserID), ProjectID: optText(f.ProjectID),
			BeforeCreatedAt: at, BeforeID: before, PageLimit: pageLimit(size),
		})
		if err != nil {
			return err
		}
		p := buildPage(rows, size,
			func(r sqlc.ListModelVirtualKeysRow) (time.Time, string) { return r.CreatedAt.Time, r.ID },
			func(r sqlc.ListModelVirtualKeysRow) ModelVirtualKeyView { return keyView(r, now) },
		)
		if len(p.Items) > 0 {
			ids := make([]string, len(p.Items))
			for i, it := range p.Items {
				ids[i] = it.ID
			}
			dayStart, monthStart := utcBudgetWindowStarts(now)
			usageRows, uerr := q.ListVirtualKeysLLMUsageBudgetWindows(ctx, sqlc.ListVirtualKeysLLMUsageBudgetWindowsParams{
				DayStart:      dayStart,
				MonthStart:    monthStart,
				TenantID:      tenantID,
				VirtualKeyIds: ids,
			})
			if uerr != nil {
				return uerr
			}
			byID := make(map[string]sqlc.ListVirtualKeysLLMUsageBudgetWindowsRow, len(usageRows))
			for _, u := range usageRows {
				byID[u.VirtualKeyID] = u
			}
			for i := range p.Items {
				u := byID[p.Items[i].ID]
				usdDaily := u.UsdDaily
				usdMonthly := u.UsdMonthly
				tokDaily := u.TokensDaily
				p.Items[i].UsageUSDDaily = &usdDaily
				p.Items[i].UsageUSDMonthly = &usdMonthly
				p.Items[i].UsageTokensDaily = &tokDaily
			}
		}
		out.Items, out.NextPageToken = p.Items, p.NextPageToken
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list model virtual keys: %w", err)
	}
	return out, nil
}

func getKeyView(ctx context.Context, q *sqlc.Queries, tenantID, id string, now time.Time) (ModelVirtualKeyView, error) {
	r, err := q.GetModelVirtualKeyView(ctx, sqlc.GetModelVirtualKeyViewParams{TenantID: tenantID, ID: id})
	if err != nil {
		return ModelVirtualKeyView{}, err
	}
	v := keyView(sqlc.ListModelVirtualKeysRow(r), now)
	dayStart, monthStart := utcBudgetWindowStarts(now)
	u, uerr := q.GetVirtualKeyLLMUsageBudgetWindow(ctx, sqlc.GetVirtualKeyLLMUsageBudgetWindowParams{
		DayStart:     dayStart,
		MonthStart:   monthStart,
		TenantID:     tenantID,
		VirtualKeyID: optText(id),
	})
	if uerr != nil {
		return ModelVirtualKeyView{}, uerr
	}
	usdDaily := u.UsdDaily
	usdMonthly := u.UsdMonthly
	tokDaily := u.TokensDaily
	v.UsageUSDDaily = &usdDaily
	v.UsageUSDMonthly = &usdMonthly
	v.UsageTokensDaily = &tokDaily
	return v, nil
}

func (s *ModelVirtualKeyService) requireIssuable(policy domain.SecurityPolicy) error {
	if s.endpoints() == nil {
		return errs.New(errs.CodeUnavailable, "the model gateway entry for model API keys is not enabled on this deployment")
	}
	if !policy.AllowModelVirtualKeys {
		return errs.New(errs.CodePermissionDenied, "model API keys are disabled for this tenant").
			WithDetails(map[string]any{"reason": "model_virtual_keys_disabled"})
	}
	return nil
}

// FOR SHARE 锁与停用/移出/归档串行，确保不留漏网 Key；服务账号不受 project_admins 限制，非成员 404。
func lockIssuer(ctx context.Context, q *sqlc.Queries, tenantID, projectID, userID, tenantIssuers string) error {
	row, err := q.LockModelKeyIssuer(ctx, sqlc.LockModelKeyIssuerParams{TenantID: tenantID, ProjectID: projectID, UserID: userID})
	if err != nil {
		return notFoundOr(err, "project")
	}
	if row.MembershipStatus != "active" || row.UserStatus != "active" {
		return errs.New(errs.CodePermissionDenied, "the account is disabled")
	}
	role, err := q.LockModelKeyProjectMember(ctx, sqlc.LockModelKeyProjectMemberParams{
		TenantID: tenantID, ProjectID: projectID, UserID: userID,
	})
	if err != nil {
		return notFoundOr(err, "project")
	}
	if row.ProjectStatus != domain.ProjectActive {
		return errs.New(errs.CodeInvalidState, "project is "+row.ProjectStatus).WithDetails(map[string]any{"status": row.ProjectStatus})
	}
	issuers := domain.EffectiveModelKeyIssuers(tenantIssuers, row.ModelKeyIssuers)
	if !domain.CanIssueModelKey(issuers, domain.ModelKeyIssuer{
		ProjectRole: role, TenantAdmin: row.TenantRole == authz.TenantAdmin, ServiceAccount: ids.IsServiceAccount(userID),
	}) {
		return errs.New(errs.CodePermissionDenied, "only project admins can issue model API keys in this project").
			WithDetails(map[string]any{"reason": "project_admins_only"})
	}
	if ids.IsServiceAccount(userID) {
		sa, err := q.LockModelKeyServiceAccount(ctx, sqlc.LockModelKeyServiceAccountParams{TenantID: tenantID, ID: userID})
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && (sa.Status != "active" || !slices.Contains(sa.Scopes, ScopeWrite))) {
			return errs.New(errs.CodePermissionDenied, "the service account is disabled or lacks the write scope")
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *ModelVirtualKeyService) event(ctx context.Context, q *sqlc.Queries, tenantID, keyID, action, actorID, reason string) error {
	return q.InsertModelVirtualKeyEvent(ctx, sqlc.InsertModelVirtualKeyEventParams{
		ID: ids.New(ids.ModelVirtualKeyEvent), TenantID: tenantID, VirtualKeyID: keyID, Action: action,
		ActorID: optText(actorID), Reason: reason, CreatedAt: ts(s.clock.Now()),
	})
}

func checkModelVirtualKeyQuota(ctx context.Context, q *sqlc.Queries, tenantID, userID string, now time.Time, limit int) error {
	n, err := q.CountActiveModelVirtualKeys(ctx, sqlc.CountActiveModelVirtualKeysParams{TenantID: tenantID, UserID: userID, Now: ts(now)})
	if err != nil {
		return err
	}
	if n >= int64(limit) {
		return errs.New(errs.CodeQuotaExceeded, "too many model API keys").
			WithDetails(map[string]any{"limit": limit, "quota": "model_virtual_keys", "scope": "user"})
	}
	return nil
}

func (s *ModelVirtualKeyService) CreateMine(ctx context.Context, in CreateModelVirtualKeyInput) (*IssuedModelVirtualKey, error) {
	tenantID, userID, err := s.caller(ctx, true)
	if err != nil {
		return nil, err
	}
	name, err := domain.NormalizeVirtualKeyName(in.Name)
	if err != nil {
		return nil, invalidArgument("name", err)
	}
	patterns, err := domain.NormalizeModelPatterns(in.ModelPatterns)
	if err != nil {
		return nil, invalidArgument("model_patterns", err)
	}
	groups, err := domain.NormalizeRouteGroupIDs(in.RouteGroupIDs)
	if err != nil {
		return nil, invalidArgument("route_group_ids", err)
	}
	if in.ProjectID == "" {
		return nil, invalidArgument("project_id", errors.New("project_id is required"))
	}
	if err := validateBudgetUSDBounded("budget_usd_daily", in.BudgetUSDDaily, maxBudgetUSDDaily); err != nil {
		return nil, err
	}
	if err := validateBudgetUSDBounded("budget_usd_monthly", in.BudgetUSDMonthly, maxBudgetUSDMonthly); err != nil {
		return nil, err
	}
	if err := validateBudgetTokens("budget_tokens_daily", in.BudgetTokensDaily); err != nil {
		return nil, err
	}
	if err := validateMaxConcurrency("max_concurrency", in.MaxConcurrency); err != nil {
		return nil, err
	}
	budgetDailyNum, err := float64OptNumeric(in.BudgetUSDDaily)
	if err != nil {
		return nil, invalidArgument("budget_usd_daily", err)
	}
	budgetMonthlyNum, err := float64OptNumeric(in.BudgetUSDMonthly)
	if err != nil {
		return nil, invalidArgument("budget_usd_monthly", err)
	}
	budgetTokensDaily := optInt8Positive(in.BudgetTokensDaily)
	maxConc := optInt4Positive(in.MaxConcurrency)
	keyID := ids.New(ids.ModelVirtualKey)
	token, hash, last4, err := auth.NewVirtualKeyToken(keyID)
	if err != nil {
		return nil, err
	}
	out := &IssuedModelVirtualKey{Token: token, Endpoints: s.endpoints()}
	err = s.store.WithScope(ctx, store.Scope{TenantID: tenantID, UserID: userID}, func(q *sqlc.Queries) error {
		// 配额锁先于身份行锁，避免并发签发在共享锁下同时通过数量检查。
		if err := q.LockModelVirtualKeyQuota(ctx, sqlc.LockModelVirtualKeyQuotaParams{TenantID: tenantID, UserID: userID}); err != nil {
			return err
		}
		now := s.clock.Now()
		policy, err := loadSecurityPolicy(ctx, q, tenantID)
		if err != nil {
			return err
		}
		if err := s.requireIssuable(policy); err != nil {
			return err
		}
		days, err := domain.VirtualKeyTTLDays(in.TTLDays, policy.ModelVirtualKeyMaxTTLDays)
		if err != nil {
			return errs.Wrap(errs.CodeInvalidArgument, err.Error(), err).WithDetails(map[string]any{"field": "ttl_days", "max": policy.ModelVirtualKeyMaxTTLDays})
		}
		if err := lockIssuer(ctx, q, tenantID, in.ProjectID, userID, policy.ModelVirtualKeyIssuers); err != nil {
			return err
		}
		if in.InstanceID != "" {
			inst, err := q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: tenantID, ID: in.InstanceID})
			if errors.Is(err, pgx.ErrNoRows) || (err == nil && (inst.OwnerID != userID || inst.ProjectID != in.ProjectID)) {
				return errs.NotFound("instance")
			}
			if err != nil {
				return err
			}
		}
		if len(groups) > 0 {
			n, err := q.CountTenantRouteGroups(ctx, sqlc.CountTenantRouteGroupsParams{TenantID: tenantID, Ids: groups})
			if err != nil {
				return err
			}
			if int(n) != len(groups) {
				return invalidArgument("route_group_ids", errors.New("unknown route group"))
			}
		}
		if err := checkModelVirtualKeyQuota(ctx, q, tenantID, userID, now, policy.ModelVirtualKeyMemberLimit); err != nil {
			return err
		}
		rec, err := q.CreateModelVirtualKey(ctx, sqlc.CreateModelVirtualKeyParams{
			ID: keyID, TenantID: tenantID, UserID: userID, ProjectID: in.ProjectID, InstanceID: optText(in.InstanceID),
			Name: name, RouteGroupIds: groups, ModelPatterns: patterns, SecretHash: hash, Last4: last4,
			ExpiresAt: ts(now.Add(time.Duration(days) * 24 * time.Hour)), CreatedBy: optText(userID), Now: ts(now),
			BudgetUsdDaily: budgetDailyNum, BudgetUsdMonthly: budgetMonthlyNum, BudgetTokensDaily: budgetTokensDaily, MaxConcurrency: maxConc,
		})
		if err != nil {
			return err
		}
		if err := s.event(ctx, q, tenantID, rec.ID, "issue", userID, ""); err != nil {
			return err
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: "createMyModelKey", ResourceType: "model_virtual_key", ResourceID: rec.ID,
			Params: map[string]any{
				"project_id": in.ProjectID, "instance_id": in.InstanceID, "name": name, "ttl_days": days,
				"route_group_ids": groups, "model_patterns": patterns, "expires_at": rec.ExpiresAt.Time,
				"budget_usd_daily": numericOptFloat64(budgetDailyNum), "budget_usd_monthly": numericOptFloat64(budgetMonthlyNum),
				"budget_tokens_daily": int8OptPtr(budgetTokensDaily), "max_concurrency": int4OptPtr(maxConc),
			},
		}); err != nil {
			return err
		}
		out.ModelVirtualKeyView, err = getKeyView(ctx, q, tenantID, rec.ID, now)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("create model virtual key: %w", err)
	}
	return out, nil
}

func (s *ModelVirtualKeyService) RotateMine(ctx context.Context, keyID string, ttlDays *int) (*IssuedModelVirtualKey, error) {
	tenantID, userID, err := s.caller(ctx, true)
	if err != nil {
		return nil, err
	}
	if !ids.Valid(ids.ModelVirtualKey, keyID) {
		return nil, errs.NotFound("model virtual key")
	}
	token, hash, last4, err := auth.NewVirtualKeyToken(keyID)
	if err != nil {
		return nil, err
	}
	out := &IssuedModelVirtualKey{Token: token, Endpoints: s.endpoints()}
	err = s.store.WithScope(ctx, store.Scope{TenantID: tenantID, UserID: userID}, func(q *sqlc.Queries) error {
		if err := q.LockModelVirtualKeyQuota(ctx, sqlc.LockModelVirtualKeyQuotaParams{TenantID: tenantID, UserID: userID}); err != nil {
			return err
		}
		now := s.clock.Now()
		k, err := q.GetModelVirtualKeyForUpdate(ctx, sqlc.GetModelVirtualKeyForUpdateParams{TenantID: tenantID, ID: keyID})
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && k.UserID != userID) {
			return errs.NotFound("model virtual key")
		}
		if err != nil {
			return err
		}
		if k.RevokedAt.Valid {
			return errs.New(errs.CodeInvalidState, "the model API key is revoked").WithDetails(map[string]any{"status": domain.VirtualKeyRevoked})
		}
		policy, err := loadSecurityPolicy(ctx, q, tenantID)
		if err != nil {
			return err
		}
		if err := s.requireIssuable(policy); err != nil {
			return err
		}
		days, err := domain.VirtualKeyTTLDays(ttlDays, policy.ModelVirtualKeyMaxTTLDays)
		if err != nil {
			return errs.Wrap(errs.CodeInvalidArgument, err.Error(), err).WithDetails(map[string]any{"field": "ttl_days", "max": policy.ModelVirtualKeyMaxTTLDays})
		}
		if err := lockIssuer(ctx, q, tenantID, k.ProjectID, userID, policy.ModelVirtualKeyIssuers); err != nil {
			return err
		}
		// 已有效的 Key 原地轮换不新增名额，过期 Key 恢复有效则与签发共用配额。
		if !k.ExpiresAt.Time.After(now) {
			if err := checkModelVirtualKeyQuota(ctx, q, tenantID, userID, now, policy.ModelVirtualKeyMemberLimit); err != nil {
				return err
			}
		}
		rec, err := q.RotateModelVirtualKey(ctx, sqlc.RotateModelVirtualKeyParams{
			TenantID: tenantID, ID: keyID, SecretHash: hash, Last4: last4,
			ExpiresAt: ts(now.Add(time.Duration(days) * 24 * time.Hour)), Now: ts(now),
		})
		if err != nil {
			return err
		}
		if err := s.event(ctx, q, tenantID, keyID, "rotate", userID, ""); err != nil {
			return err
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: "rotateMyModelKey", ResourceType: "model_virtual_key", ResourceID: keyID,
			Params: map[string]any{"ttl_days": days, "expires_at": rec.ExpiresAt.Time},
		}); err != nil {
			return err
		}
		out.ModelVirtualKeyView, err = getKeyView(ctx, q, tenantID, keyID, now)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("rotate model virtual key %s: %w", keyID, err)
	}
	return out, nil
}

type UpdateModelVirtualKeyInput struct {
	Name              *string
	InstanceID        *string
	RouteGroupIDs     *[]string
	ModelPatterns     *[]string
	BudgetUSDDaily    *float64
	BudgetUSDMonthly  *float64
	BudgetTokensDaily *int64
	MaxConcurrency    *int32
}

func (s *ModelVirtualKeyService) UpdateMine(ctx context.Context, keyID string, in UpdateModelVirtualKeyInput) (ModelVirtualKeyView, error) {
	tenantID, userID, err := s.caller(ctx, true)
	if err != nil {
		return ModelVirtualKeyView{}, err
	}
	return s.update(ctx, tenantID, userID, keyID, true, "updateMyModelKey", in)
}

func (s *ModelVirtualKeyService) UpdateTenant(ctx context.Context, keyID string, in UpdateModelVirtualKeyInput) (ModelVirtualKeyView, error) {
	sc, p, err := tenantAuth(ctx, authz.ModelVirtualKeyManage)
	if err != nil {
		return ModelVirtualKeyView{}, err
	}
	if err := s.checkPersonalTokenWrite(ctx, sc.TenantID, p.UserID); err != nil {
		return ModelVirtualKeyView{}, err
	}
	return s.update(ctx, sc.TenantID, p.UserID, keyID, false, "updateModelVirtualKey", in)
}

func (s *ModelVirtualKeyService) update(ctx context.Context, tenantID, actorID, keyID string, own bool, action string, in UpdateModelVirtualKeyInput) (ModelVirtualKeyView, error) {
	if !ids.Valid(ids.ModelVirtualKey, keyID) {
		return ModelVirtualKeyView{}, errs.NotFound("model virtual key")
	}
	var newName *string
	if in.Name != nil {
		n, err := domain.NormalizeVirtualKeyName(*in.Name)
		if err != nil {
			return ModelVirtualKeyView{}, invalidArgument("name", err)
		}
		newName = &n
	}
	var newPatterns *[]string
	if in.ModelPatterns != nil {
		p, err := domain.NormalizeModelPatterns(*in.ModelPatterns)
		if err != nil {
			return ModelVirtualKeyView{}, invalidArgument("model_patterns", err)
		}
		newPatterns = &p
	}
	var newGroups *[]string
	if in.RouteGroupIDs != nil {
		g, err := domain.NormalizeRouteGroupIDs(*in.RouteGroupIDs)
		if err != nil {
			return ModelVirtualKeyView{}, invalidArgument("route_group_ids", err)
		}
		newGroups = &g
	}
	if in.BudgetUSDDaily != nil && *in.BudgetUSDDaily != 0 {
		if err := validateBudgetUSDBounded("budget_usd_daily", in.BudgetUSDDaily, maxBudgetUSDDaily); err != nil {
			return ModelVirtualKeyView{}, err
		}
	}
	if in.BudgetUSDMonthly != nil && *in.BudgetUSDMonthly != 0 {
		if err := validateBudgetUSDBounded("budget_usd_monthly", in.BudgetUSDMonthly, maxBudgetUSDMonthly); err != nil {
			return ModelVirtualKeyView{}, err
		}
	}
	if in.BudgetTokensDaily != nil && *in.BudgetTokensDaily != 0 {
		if err := validateBudgetTokens("budget_tokens_daily", in.BudgetTokensDaily); err != nil {
			return ModelVirtualKeyView{}, err
		}
	}
	if in.MaxConcurrency != nil && *in.MaxConcurrency != 0 {
		if err := validateMaxConcurrency("max_concurrency", in.MaxConcurrency); err != nil {
			return ModelVirtualKeyView{}, err
		}
	}

	now := s.clock.Now()
	var out ModelVirtualKeyView
	err := s.store.WithScopeTx(ctx, store.Scope{TenantID: tenantID, UserID: actorID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		k, err := q.GetModelVirtualKeyForUpdate(ctx, sqlc.GetModelVirtualKeyForUpdateParams{TenantID: tenantID, ID: keyID})
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && own && k.UserID != actorID) {
			return errs.NotFound("model virtual key")
		}
		if err != nil {
			return err
		}
		if k.RevokedAt.Valid {
			return errs.New(errs.CodeInvalidState, "revoked model virtual key cannot be updated")
		}
		if own {
			policy, err := loadSecurityPolicy(ctx, q, tenantID)
			if err != nil {
				return err
			}
			if err := s.requireIssuable(policy); err != nil {
				return err
			}
			if err := lockIssuer(ctx, q, tenantID, k.ProjectID, actorID, policy.ModelVirtualKeyIssuers); err != nil {
				return err
			}
		}
		nameVal := k.Name
		if newName != nil {
			nameVal = *newName
		}
		instanceVal := k.InstanceID
		if in.InstanceID != nil {
			instID := strings.TrimSpace(*in.InstanceID)
			if instID == "" {
				instanceVal = pgtype.Text{}
			} else {
				inst, err := q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: tenantID, ID: instID})
				if errors.Is(err, pgx.ErrNoRows) || (err == nil && (inst.OwnerID != k.UserID || inst.ProjectID != k.ProjectID)) {
					return errs.NotFound("instance")
				}
				if err != nil {
					return err
				}
				instanceVal = optText(instID)
			}
		}
		groupsVal := k.RouteGroupIds
		if newGroups != nil {
			if len(*newGroups) > 0 {
				n, err := q.CountTenantRouteGroups(ctx, sqlc.CountTenantRouteGroupsParams{TenantID: tenantID, Ids: *newGroups})
				if err != nil {
					return err
				}
				if int(n) != len(*newGroups) {
					return invalidArgument("route_group_ids", errors.New("unknown route group"))
				}
			}
			groupsVal = *newGroups
		}
		patternsVal := k.ModelPatterns
		if newPatterns != nil {
			patternsVal = *newPatterns
		}
		budgetDailyVal := k.BudgetUsdDaily
		if in.BudgetUSDDaily != nil {
			if *in.BudgetUSDDaily == 0 {
				budgetDailyVal = pgtype.Numeric{}
			} else {
				budgetDailyVal, err = float64OptNumeric(in.BudgetUSDDaily)
				if err != nil {
					return invalidArgument("budget_usd_daily", err)
				}
			}
		}
		budgetMonthlyVal := k.BudgetUsdMonthly
		if in.BudgetUSDMonthly != nil {
			if *in.BudgetUSDMonthly == 0 {
				budgetMonthlyVal = pgtype.Numeric{}
			} else {
				budgetMonthlyVal, err = float64OptNumeric(in.BudgetUSDMonthly)
				if err != nil {
					return invalidArgument("budget_usd_monthly", err)
				}
			}
		}
		budgetTokensVal := k.BudgetTokensDaily
		if in.BudgetTokensDaily != nil {
			if *in.BudgetTokensDaily == 0 {
				budgetTokensVal = pgtype.Int8{}
			} else {
				budgetTokensVal = optInt8Positive(in.BudgetTokensDaily)
			}
		}
		maxConcVal := k.MaxConcurrency
		if in.MaxConcurrency != nil {
			if *in.MaxConcurrency == 0 {
				maxConcVal = pgtype.Int4{}
			} else {
				maxConcVal = optInt4Positive(in.MaxConcurrency)
			}
		}
		if _, err := q.UpdateModelVirtualKey(ctx, sqlc.UpdateModelVirtualKeyParams{
			TenantID: tenantID, ID: keyID, Name: nameVal, InstanceID: instanceVal,
			RouteGroupIds: groupsVal, ModelPatterns: patternsVal,
			BudgetUsdDaily: budgetDailyVal, BudgetUsdMonthly: budgetMonthlyVal,
			BudgetTokensDaily: budgetTokensVal, MaxConcurrency: maxConcVal, Now: ts(now),
		}); err != nil {
			return err
		}
		if err := s.event(ctx, q, tenantID, keyID, "update", actorID, ""); err != nil {
			return err
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: action, ResourceType: "model_virtual_key", ResourceID: keyID,
			Params: map[string]any{
				"user_id": k.UserID, "project_id": k.ProjectID,
				"name": nameVal, "route_group_ids": groupsVal, "model_patterns": patternsVal,
			},
		}); err != nil {
			return err
		}
		out, err = getKeyView(ctx, q, tenantID, keyID, now)
		return err
	})
	if err != nil {
		return ModelVirtualKeyView{}, fmt.Errorf("update model virtual key %s: %w", keyID, err)
	}
	return out, nil
}

func (s *ModelVirtualKeyService) RevokeMine(ctx context.Context, keyID string) (ModelVirtualKeyView, error) {
	tenantID, userID, err := s.caller(ctx, true)
	if err != nil {
		return ModelVirtualKeyView{}, err
	}
	return s.revoke(ctx, tenantID, userID, keyID, true, domain.VirtualKeyRevokedByOwner, "revokeMyModelKey")
}

func (s *ModelVirtualKeyService) RevokeTenant(ctx context.Context, keyID string) (ModelVirtualKeyView, error) {
	sc, p, err := tenantAuth(ctx, authz.ModelVirtualKeyManage)
	if err != nil {
		return ModelVirtualKeyView{}, err
	}
	if err := s.checkPersonalTokenWrite(ctx, sc.TenantID, p.UserID); err != nil {
		return ModelVirtualKeyView{}, err
	}
	return s.revoke(ctx, sc.TenantID, p.UserID, keyID, false, domain.VirtualKeyRevokedByTenantAdmin, "revokeModelVirtualKey")
}

func (s *ModelVirtualKeyService) revoke(ctx context.Context, tenantID, userID, keyID string, own bool, reason, action string) (ModelVirtualKeyView, error) {
	if !ids.Valid(ids.ModelVirtualKey, keyID) {
		return ModelVirtualKeyView{}, errs.NotFound("model virtual key")
	}
	now := s.clock.Now()
	var out ModelVirtualKeyView
	err := s.store.WithScope(ctx, store.Scope{TenantID: tenantID, UserID: userID}, func(q *sqlc.Queries) error {
		k, err := q.GetModelVirtualKeyForUpdate(ctx, sqlc.GetModelVirtualKeyForUpdateParams{TenantID: tenantID, ID: keyID})
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && own && k.UserID != userID) {
			return errs.NotFound("model virtual key")
		}
		if err != nil {
			return err
		}
		changed := !k.RevokedAt.Valid
		if changed {
			if _, err := q.RevokeModelVirtualKey(ctx, sqlc.RevokeModelVirtualKeyParams{
				TenantID: tenantID, ID: keyID, Now: ts(now), Reason: text(reason), RevokedBy: optText(userID),
			}); err != nil {
				return err
			}
			if err := s.event(ctx, q, tenantID, keyID, "revoke", userID, reason); err != nil {
				return err
			}
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: action, ResourceType: "model_virtual_key", ResourceID: keyID,
			Params: map[string]any{"user_id": k.UserID, "project_id": k.ProjectID, "changed": changed},
		}); err != nil {
			return err
		}
		out, err = getKeyView(ctx, q, tenantID, keyID, now)
		return err
	})
	if err != nil {
		return ModelVirtualKeyView{}, fmt.Errorf("revoke model virtual key %s: %w", keyID, err)
	}
	return out, nil
}

func RevokeModelVirtualKeysFor(ctx context.Context, q *sqlc.Queries, tenantID, projectID, userID, reason, actorID string) (int, error) {
	revoked, err := q.RevokeModelVirtualKeysFor(ctx, sqlc.RevokeModelVirtualKeysForParams{
		TenantID: tenantID, ProjectID: optText(projectID), UserID: optText(userID), Reason: text(reason), RevokedBy: optText(actorID),
	})
	if err != nil {
		return 0, fmt.Errorf("revoke model virtual keys: %w", err)
	}
	for _, id := range revoked {
		if err := q.InsertModelVirtualKeyEvent(ctx, sqlc.InsertModelVirtualKeyEventParams{
			ID: ids.New(ids.ModelVirtualKeyEvent), TenantID: tenantID, VirtualKeyID: id, Action: "revoke",
			ActorID: optText(actorID), Reason: reason,
		}); err != nil {
			return 0, fmt.Errorf("record model virtual key event: %w", err)
		}
	}
	return len(revoked), nil
}

type ModelVirtualKeyAuthService struct {
	store      Store
	clock      clock.Clock
	logger     *slog.Logger
	audit      *audit.Recorder
	touchEvery time.Duration

	mu sync.Mutex
	// 限制拒绝事件/日志写入频率（Key+原因），防刷写事件表。
	denied map[string]time.Time
	// 仅负缓存未知 Key ID（绝不缓存成功认证，不影响即时吊销；新签发为新 ULID 不会命中）。
	unknown map[string]time.Time
}

const (
	unknownKeyTTL  = 30 * time.Second
	maxUnknownKeys = 10_000
)

func NewModelVirtualKeyAuthService(s Store, c clock.Clock, logger *slog.Logger) *ModelVirtualKeyAuthService {
	return &ModelVirtualKeyAuthService{
		store: s, clock: c, logger: logger, touchEvery: time.Minute, denied: map[string]time.Time{}, unknown: map[string]time.Time{},
	}
}

func (s *ModelVirtualKeyAuthService) WithAudit(rec *audit.Recorder) *ModelVirtualKeyAuthService {
	s.audit = rec
	return s
}

var _ gateway.VirtualKeyAuthenticator = (*ModelVirtualKeyAuthService)(nil)

const denyEventEvery = time.Minute

// 两段式 RLS 鉴权：先平台作用域仅按 Key ID 定位 tenant_id，再切租户作用域恒定时间比对哈希并核验全状态。
// 鉴权失败统一返回 ErrVirtualKeyDenied；DB 或审计错误原样返回触发 503。
func (s *ModelVirtualKeyAuthService) AuthenticateVirtualKey(ctx context.Context, token string) (gateway.ModelCaller, error) {
	keyID, ok := auth.ParseVirtualKeyToken(token)
	if !ok {
		return gateway.ModelCaller{}, gateway.ErrVirtualKeyDenied
	}
	if s.knownAbsent(keyID) {
		return gateway.ModelCaller{}, gateway.ErrVirtualKeyDenied
	}
	var loc sqlc.LocateModelVirtualKeyRow
	err := s.store.WithScope(ctx, store.Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
		var err error
		loc, err = q.LocateModelVirtualKey(ctx, keyID)
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		s.rememberAbsent(keyID)
		s.logger.DebugContext(ctx, "model virtual key denied", "virtual_key_id", keyID, "reason", domain.VirtualKeyDenyMalformedOrAbsent)
		return gateway.ModelCaller{}, gateway.ErrVirtualKeyDenied
	}
	if err != nil {
		return gateway.ModelCaller{}, fmt.Errorf("locate model virtual key: %w", err)
	}
	return s.verify(ctx, loc.TenantID, keyID, token)
}

func (s *ModelVirtualKeyAuthService) verify(ctx context.Context, tenantID, keyID, token string) (gateway.ModelCaller, error) {
	var (
		row      sqlc.GetModelVirtualKeyAuthRow
		settings domain.ModelGatewaySettings
	)
	err := s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		var err error
		if row, err = q.GetModelVirtualKeyAuth(ctx, sqlc.GetModelVirtualKeyAuthParams{TenantID: tenantID, ID: keyID}); err != nil {
			return err
		}
		if s.audit != nil {
			settings, err = modelGatewaySettings(ctx, q)
		}
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		s.logger.DebugContext(ctx, "model virtual key denied", "tenant_id", tenantID, "virtual_key_id", keyID, "reason", domain.VirtualKeyDenyMalformedOrAbsent)
		return gateway.ModelCaller{}, gateway.ErrVirtualKeyDenied
	}
	if err != nil {
		return gateway.ModelCaller{}, fmt.Errorf("load model virtual key: %w", err)
	}
	policy, err := domain.ParseSecurityPolicy(row.SecurityPolicy)
	if err != nil {
		// a corrupt stored policy is a server-side problem: the caller still gets the uniform denial
		s.logger.ErrorContext(ctx, "parse tenant security policy for a model virtual key", "tenant_id", tenantID,
			"virtual_key_id", keyID, "error", err)
		return gateway.ModelCaller{}, gateway.ErrVirtualKeyDenied
	}
	state := domain.VirtualKeyAuthState{
		SecretMatches: auth.VirtualKeyMatches(token, row.SecretHash), Revoked: row.RevokedAt.Valid, ExpiresAt: row.ExpiresAt.Time,
		PolicyEnabled: policy.AllowModelVirtualKeys, TenantStatus: row.TenantStatus, ProjectStatus: row.ProjectStatus,
		UserStatus: row.UserStatus, MembershipStatus: row.MembershipStatus, InProject: row.InProject,
		InstanceID: row.InstanceID, InstanceFound: row.InstanceFound, InstanceState: row.InstanceState,
		InstanceOwnerID: row.InstanceOwnerID, InstanceProjectID: row.InstanceProjectID, UserID: row.UserID, ProjectID: row.ProjectID,
	}
	if reason := state.DenyReason(s.clock.Now()); reason != "" {
		s.recordDeny(ctx, tenantID, keyID, reason)
		return gateway.ModelCaller{}, gateway.ErrVirtualKeyDenied
	}
	if settings.AuditVirtualKeyRequests {
		if err := s.auditRequest(ctx, row); err != nil {
			// every request must be audited while the setting is on: an unaudited request is not served
			return gateway.ModelCaller{}, err
		}
	}
	return gateway.ModelCaller{
		Upstream: gateway.Upstream{
			TenantID: row.TenantID, ProjectID: row.ProjectID, UserID: row.UserID, TargetScope: domain.LLMTargetTenant,
		},
		InstanceID: row.InstanceID, VirtualKeyID: row.ID, RouteGroupIDs: row.RouteGroupIds, ModelPatterns: row.ModelPatterns,
		BudgetUSDDaily:    numericOptFloat64(row.BudgetUsdDaily),
		BudgetUSDMonthly:  numericOptFloat64(row.BudgetUsdMonthly),
		BudgetTokensDaily: int8OptPtr(row.BudgetTokensDaily),
		MaxConcurrency:    int4OptPtr(row.MaxConcurrency),
	}, nil
}

// 审计仅含项目与绑定实例（不含令牌、哈希、正文与模型名）；写入失败返回错误以拒绝服务。
func (s *ModelVirtualKeyAuthService) auditRequest(ctx context.Context, row sqlc.GetModelVirtualKeyAuthRow) error {
	actor := audit.ActorUser
	if ids.IsServiceAccount(row.UserID) {
		actor = audit.ActorServiceAccount
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	err := s.store.WithScope(ctx, store.Scope{TenantID: row.TenantID}, func(q *sqlc.Queries) error {
		return s.audit.Record(ctx, q, audit.Entry{
			TenantID: row.TenantID, ActorType: actor, ActorID: row.UserID, Action: "modelVirtualKeyRequest",
			ResourceType: "model_virtual_key", ResourceID: row.ID,
			Params: map[string]any{"project_id": row.ProjectID, "instance_id": row.InstanceID},
		})
	})
	if err != nil {
		return fmt.Errorf("audit model virtual key request: %w", err)
	}
	return nil
}

func (s *ModelVirtualKeyAuthService) knownAbsent(keyID string) bool {
	now := s.clock.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	until, ok := s.unknown[keyID]
	if ok && now.After(until) {
		delete(s.unknown, keyID)
		return false
	}
	return ok
}

func (s *ModelVirtualKeyAuthService) rememberAbsent(keyID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.unknown) >= maxUnknownKeys {
		s.unknown = map[string]time.Time{}
	}
	s.unknown[keyID] = s.clock.Now().Add(unknownKeyTTL)
}

func (s *ModelVirtualKeyAuthService) recordDeny(ctx context.Context, tenantID, keyID, reason string) {
	now := s.clock.Now()
	k := keyID + "|" + reason
	s.mu.Lock()
	if len(s.denied) > 100_000 {
		s.denied = map[string]time.Time{}
	}
	if last, ok := s.denied[k]; ok && now.Sub(last) < denyEventEvery {
		s.mu.Unlock()
		return
	}
	s.denied[k] = now
	s.mu.Unlock()
	s.logger.InfoContext(ctx, "model virtual key denied", "tenant_id", tenantID, "virtual_key_id", keyID, "reason", reason)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	err := s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		return q.InsertModelVirtualKeyEvent(ctx, sqlc.InsertModelVirtualKeyEventParams{
			ID: ids.New(ids.ModelVirtualKeyEvent), TenantID: tenantID, VirtualKeyID: keyID, Action: "deny", Reason: reason,
			CreatedAt: ts(now),
		})
	})
	if err != nil {
		s.logger.WarnContext(ctx, "record model virtual key denial", "tenant_id", tenantID, "virtual_key_id", keyID, "error", err)
	}
}

func (s *ModelVirtualKeyAuthService) TouchVirtualKey(ctx context.Context, tenantID, keyID string, at time.Time) error {
	return s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		return q.TouchModelVirtualKey(ctx, sqlc.TouchModelVirtualKeyParams{
			TenantID: tenantID, ID: keyID, At: pgtype.Timestamptz{Time: at, Valid: true},
			IntervalSeconds: int32(s.touchEvery / time.Second), //nolint:gosec // one minute
		})
	})
}
