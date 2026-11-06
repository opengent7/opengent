package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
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
	"github.com/opengent7/opengent/server/internal/pkg/pagination"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// ModelVirtualKeyService 管理模型网关虚拟 Key（P1，plan-model-gateway-plugins.md §5.3、§8）：成员与服务账号签发、轮换、
// 吊销自己的 Key，租户管理员查看与吊销本租户的全部 Key。令牌只在签发与轮换的结果中出现一次，数据库只保存哈希；审计参数与
// Key 事件都不含令牌与哈希。网关侧的认证见 ModelVirtualKeyAuthService。
type ModelVirtualKeyService struct {
	store Store
	audit *audit.Recorder
	clock clock.Clock
	// publicURL 是 Gateway 上的实例外推理入口（model_gateway.public_url）；gatewayEnabled 是部署开关。两者都有时才能签发。
	publicURL      string
	gatewayEnabled bool
}

// NewModelVirtualKeyService 创建 ModelVirtualKeyService。
func NewModelVirtualKeyService(s Store, rec *audit.Recorder, c clock.Clock, gatewayEnabled bool, publicURL string) *ModelVirtualKeyService {
	return &ModelVirtualKeyService{store: s, audit: rec, clock: c, gatewayEnabled: gatewayEnabled, publicURL: publicURL}
}

// ModelVirtualKeyView 是虚拟 Key 的视图（不含哈希）与在 now 时的状态。
type ModelVirtualKeyView struct {
	sqlc.ListModelVirtualKeysRow
	Status string
}

// ModelVirtualKeyPolicy 是签发策略与推理入口。
type ModelVirtualKeyPolicy struct {
	Enabled        bool
	MaxTTLDays     int
	DefaultTTLDays int
	// MemberLimit 是每个成员在租户内同时有效的 Key 数上限；Issuers 是租户默认的签发人范围（项目可以覆盖，D-084 第 151 项）。
	MemberLimit      int
	Issuers          string
	GatewayAvailable bool
	// Endpoints 为空表示部署没有开放推理入口。
	Endpoints *ModelGatewayEndpoints
}

// ModelGatewayEndpoints 是推理入口下各协议的 Base URL。
type ModelGatewayEndpoints struct {
	Anthropic, Chat, Responses string
}

// ModelVirtualKeyPage 是一页虚拟 Key 与签发策略。
type ModelVirtualKeyPage struct {
	Items         []ModelVirtualKeyView
	NextPageToken string
	Policy        ModelVirtualKeyPolicy
}

// IssuedModelVirtualKey 是签发或轮换的结果；Token 只出现这一次。
type IssuedModelVirtualKey struct {
	ModelVirtualKeyView
	Token     string
	Endpoints *ModelGatewayEndpoints
}

// CreateModelVirtualKeyInput 是签发的参数。
type CreateModelVirtualKeyInput struct {
	ProjectID     string
	Name          string
	TTLDays       *int
	InstanceID    string
	RouteGroupIDs []string
	ModelPatterns []string
}

// ModelVirtualKeyFilter 是租户管理员列表的筛选条件。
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

// caller 校验调用者能管理自己的虚拟 Key：租户成员（含服务账号）；个人 API Token 默认不能签发、轮换或吊销（避免长期令牌派生
// 模型凭据），平台设置 personal_tokens_manage_model_keys 开启后可以（D-084 第 150 项）；服务账号以自己的 API Key 调用即为
// 项目机器人 Key（D-066）。
func (s *ModelVirtualKeyService) caller(ctx context.Context, write bool) (string, string, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return "", "", err
	}
	if err := authz.CanTenant(p, authz.TenantRead); err != nil {
		return "", "", err
	}
	if id, _ := auth.FromContext(ctx); write && id.TokenID != "" && !id.IsServiceAccount() {
		var settings domain.ModelGatewaySettings
		if err := s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID, ReadOnly: true}, func(q *sqlc.Queries) error {
			settings, err = modelGatewaySettings(ctx, q)
			return err
		}); err != nil {
			return "", "", fmt.Errorf("load model gateway settings: %w", err)
		}
		if !settings.PersonalTokensManageModelKeys {
			return "", "", errs.New(errs.CodePermissionDenied, "personal API tokens cannot manage model API keys").
				WithDetails(map[string]any{"reason": "personal_token"})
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

// ListMine 返回调用者本人的虚拟 Key 与签发策略。
func (s *ModelVirtualKeyService) ListMine(ctx context.Context, pageSize int, pageToken string) (*ModelVirtualKeyPage, error) {
	tenantID, userID, err := s.caller(ctx, false)
	if err != nil {
		return nil, err
	}
	return s.list(ctx, tenantID, userID, ModelVirtualKeyFilter{UserID: userID}, pageSize, pageToken)
}

// ModelKeyModel 是经虚拟 Key 能使用的一个模型：客户端协议与路由组的对外模型名。
type ModelKeyModel struct {
	Protocol string
	Slug     string
	Name     string
}

// ListMineModels 返回调用者在项目中经虚拟 Key 能使用的模型（与实例经模型网关得到的列表相同规则，D-098）。调用者必须是项目成员。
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
		routes, err := listProjectGatewayRoutes(ctx, q, tenantID, projectID)
		if err != nil {
			return err
		}
		for _, proto := range instanceGatewayProtocols {
			for _, m := range routes.Models[proto] {
				out = append(out, ModelKeyModel{Protocol: proto, Slug: m.Slug, Name: m.Name})
			}
		}
		return nil
	})
	return out, err
}

// ListTenant 返回本租户的全部虚拟 Key（租户管理员）。
func (s *ModelVirtualKeyService) ListTenant(ctx context.Context, f ModelVirtualKeyFilter, pageSize int, pageToken string) (*ModelVirtualKeyPage, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	if err := authz.CanTenant(p, authz.ModelVirtualKeyManage); err != nil {
		return nil, err
	}
	return s.list(ctx, sc.TenantID, p.UserID, f, pageSize, pageToken)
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
			BeforeCreatedAt: at, BeforeID: before, PageLimit: int32(size + 1), //nolint:gosec // bounded by pagination.MaxPageSize
		})
		if err != nil {
			return err
		}
		if len(rows) > size {
			rows = rows[:size]
			last := rows[size-1]
			out.NextPageToken = pagination.Encode(pagination.Cursor{CreatedAt: last.CreatedAt.Time.UTC().Format(time.RFC3339Nano), ID: last.ID})
		}
		out.Items = make([]ModelVirtualKeyView, 0, len(rows))
		for _, r := range rows {
			out.Items = append(out.Items, keyView(r, now))
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list model virtual keys: %w", err)
	}
	return out, nil
}

func keyView(r sqlc.ListModelVirtualKeysRow, now time.Time) ModelVirtualKeyView {
	return ModelVirtualKeyView{ListModelVirtualKeysRow: r, Status: domain.VirtualKeyStatusAt(r.ExpiresAt.Time, r.RevokedAt.Valid, now)}
}

func getKeyView(ctx context.Context, q *sqlc.Queries, tenantID, id string, now time.Time) (ModelVirtualKeyView, error) {
	r, err := q.GetModelVirtualKeyView(ctx, sqlc.GetModelVirtualKeyViewParams{TenantID: tenantID, ID: id})
	if err != nil {
		return ModelVirtualKeyView{}, err
	}
	return keyView(sqlc.ListModelVirtualKeysRow(r), now), nil
}

// requireIssuable 校验签发与轮换的共同前提：部署开放了推理入口、租户策略开启。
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

// lockIssuer 在签发 / 轮换的事务中锁定并校验签发方（FOR SHARE）：成员关系与账号启用、仍是项目成员、项目未归档；服务账号
// 还要求自身启用且仍有 write scope。签发人范围（租户策略 tenantIssuers，项目可覆盖，D-084 第 151 项）为 project_admins 时
// 只有项目管理员与租户管理员可以（PERMISSION_DENIED，details.reason=project_admins_only），服务账号不受此限制。锁与成员停用、移出项目、项目归档、修改服务账号的写入串行：它们在写入之后才执行吊销，
// 因此要么本次签发看到它们的结果而失败，要么它们的吊销看到本次签发的 Key（不会留下漏网的 Key）。不在项目中与项目不存在
// 相同（NOT_FOUND）。
func lockIssuer(ctx context.Context, q *sqlc.Queries, tenantID, projectID, userID, tenantIssuers string) error {
	row, err := q.LockModelKeyIssuer(ctx, sqlc.LockModelKeyIssuerParams{TenantID: tenantID, ProjectID: projectID, UserID: userID})
	if errors.Is(err, pgx.ErrNoRows) {
		return errs.NotFound("project")
	}
	if err != nil {
		return err
	}
	if row.MembershipStatus != "active" || row.UserStatus != "active" {
		return errs.New(errs.CodePermissionDenied, "the account is disabled")
	}
	role, err := q.LockModelKeyProjectMember(ctx, sqlc.LockModelKeyProjectMemberParams{
		TenantID: tenantID, ProjectID: projectID, UserID: userID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return errs.NotFound("project")
	} else if err != nil {
		return err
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

// checkModelVirtualKeyQuota 在持有成员配额事务锁时检查新增有效 Key 的名额。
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

// CreateMine 为调用者本人签发虚拟 Key。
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

// RotateMine 为调用者本人的 Key 换新 secret（旧令牌在提交后立即失效）。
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

// RevokeMine 吊销调用者本人的 Key（幂等）。
func (s *ModelVirtualKeyService) RevokeMine(ctx context.Context, keyID string) (ModelVirtualKeyView, error) {
	tenantID, userID, err := s.caller(ctx, true)
	if err != nil {
		return ModelVirtualKeyView{}, err
	}
	return s.revoke(ctx, tenantID, userID, keyID, true, domain.VirtualKeyRevokedByOwner, "revokeMyModelKey")
}

// RevokeTenant 吊销本租户的任一 Key（租户管理员，幂等）。
func (s *ModelVirtualKeyService) RevokeTenant(ctx context.Context, keyID string) (ModelVirtualKeyView, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return ModelVirtualKeyView{}, err
	}
	if err := authz.CanTenant(p, authz.ModelVirtualKeyManage); err != nil {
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

// RevokeModelVirtualKeysFor 在调用方的事务中吊销某成员（userID）、某项目（projectID）或某项目中某成员的全部有效 Key，并为每个
// Key 写吊销事件；返回吊销的数量。成员停用、移出项目与项目归档时调用（plan §5.3）。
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

// ModelVirtualKeyAuthService 是 Gateway 上虚拟 Key 的认证（plan §5.3 的两段鉴权，实现 gateway.VirtualKeyAuthenticator）。
type ModelVirtualKeyAuthService struct {
	store  Store
	clock  clock.Clock
	logger *slog.Logger
	// audit 写推理请求的审计（平台设置 audit_virtual_key_requests，D-084 第 152 项）；为 nil 时不写。
	audit *audit.Recorder
	// touchEvery 是 last_used_at 的最小更新间隔。
	touchEvery time.Duration

	mu sync.Mutex
	// denied 限制拒绝事件与日志的写入频率（Key + 原因 → 上次写入时间），避免持有 Key ID 的一方刷写事件表与日志。
	denied map[string]time.Time
	// unknown 是最近定位不到的 Key ID（→ 到期时间）：短时间内重复的未知 ID 不再查库。只缓存"不存在"，从不缓存认证成功，
	// 因此不影响吊销与删除的生效时机；新签发的 Key ID 是新生成的 ULID，不会出现在这里。
	unknown map[string]time.Time
}

// unknownKeyTTL 是未知 Key ID 的负缓存时长；maxUnknownKeys 是负缓存的条目上限（满了整体清空）。
const (
	unknownKeyTTL  = 30 * time.Second
	maxUnknownKeys = 10_000
)

// NewModelVirtualKeyAuthService 创建 ModelVirtualKeyAuthService。
func NewModelVirtualKeyAuthService(s Store, c clock.Clock, logger *slog.Logger) *ModelVirtualKeyAuthService {
	return &ModelVirtualKeyAuthService{
		store: s, clock: c, logger: logger, touchEvery: time.Minute, denied: map[string]time.Time{}, unknown: map[string]time.Time{},
	}
}

// WithAudit 设置审计记录器：平台设置 audit_virtual_key_requests 开启时，每个认证成功的推理请求写一条审计。
func (s *ModelVirtualKeyAuthService) WithAudit(rec *audit.Recorder) *ModelVirtualKeyAuthService {
	s.audit = rec
	return s
}

var _ gateway.VirtualKeyAuthenticator = (*ModelVirtualKeyAuthService)(nil)

// denyEventEvery 是同一 Key 同一拒绝原因写入事件的最小间隔。
const denyEventEvery = time.Minute

// AuthenticateVirtualKey 实现 gateway.VirtualKeyAuthenticator：
//
//  1. 校验格式与长度后，在一次平台作用域的短事务中只按 Key ID 等值定位租户（LocateModelVirtualKey：只读 id 与 tenant_id，
//     不读哈希与其他资源）。事务结束即结束平台作用域；定位命中不代表认证成功。
//  2. 以定位到的租户进入新的租户作用域事务，按 tenant_id + id 重读 Key 与全部状态，恒定时间比较完整令牌的哈希，再检查
//     过期、吊销、策略、租户 / 项目 / 成员状态、项目成员关系与绑定实例。定位与重读之间被吊销或删除时由重读拒绝。
//
// 凭据与授权校验失败统一返回 ErrVirtualKeyDenied；数据库或审计失败保留错误链，由 Gateway 返回服务不可用。
// 能归属到租户的状态校验拒绝写一条 deny 事件（节流），未知 Key 只记 Debug 日志。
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

// verify 是鉴权第二段：只在 tenantID 的作用域内读取与校验。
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
		// revoked by deletion between locate and verify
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
	}, nil
}

// auditRequest 为一个认证成功的虚拟 Key 推理请求写审计 modelVirtualKeyRequest（D-084 第 152 项）：主体是 Key 的成员或服务账号，
// 资源是 Key，参数只有项目与绑定实例——不含令牌、哈希、请求正文与模型名。写不进去时返回错误（请求以 503 结束）。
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

// knownAbsent 报告 keyID 是否在未知 Key 的负缓存中（未到期）。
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

// recordDeny 写一条 deny 事件并记 Info 日志（同一 Key 同一原因每分钟最多一次）。日志与事件不含令牌与哈希。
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

// TouchVirtualKey 实现 gateway.VirtualKeyAuthenticator：在租户作用域内更新最近使用时间（数据库侧同样按间隔节流）。
func (s *ModelVirtualKeyAuthService) TouchVirtualKey(ctx context.Context, tenantID, keyID string, at time.Time) error {
	return s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		return q.TouchModelVirtualKey(ctx, sqlc.TouchModelVirtualKeyParams{
			TenantID: tenantID, ID: keyID, At: pgtype.Timestamptz{Time: at, Valid: true},
			IntervalSeconds: int32(s.touchEvery / time.Second), //nolint:gosec // one minute
		})
	})
}
