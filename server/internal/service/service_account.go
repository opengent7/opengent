package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// 服务账号（需求文档 §6.2、§10.2.16，P1；M5 A2）。
const (
	// ServiceAccountKeyPrefix 是服务账号 API Key 的前缀，与个人 API Token（ogt_）区分，便于密钥扫描识别。
	ServiceAccountKeyPrefix  = "ogsa_"
	maxServiceAccounts       = 100
	maxServiceAccountKeys    = 10
	maxServiceAccountProject = 100
	defaultKeyOverlap        = 24 * time.Hour
	maxKeyOverlapHours       = 168
	serviceAccountEmailHost  = "service-accounts.opengent.invalid"
)

// 服务账号的角色。
const (
	// SARoleTenantAdmin 允许服务账号管理整个租户，不限定项目范围。
	SARoleTenantAdmin = "tenant_admin"
	// SARoleProjectAdmin 允许服务账号管理指定的项目。
	SARoleProjectAdmin = "project_admin"
	// SARoleProjectMember 允许服务账号以成员身份使用指定的项目。
	SARoleProjectMember = "project_member"
)

var errHumanRequired = errs.New(errs.CodePermissionDenied, "service accounts can only be managed from a signed-in session")

// SAService 管理租户的服务账号与其 API Key（租户管理员）。
type SAService struct {
	store *store.Store
	audit *audit.Recorder
	clock clock.Clock
}

// NewSAService 创建 SAService。
func NewSAService(s *store.Store, a *audit.Recorder, c clock.Clock) *SAService {
	return &SAService{store: s, audit: a, clock: c}
}

// SAInput 是创建与修改服务账号的参数；修改时 nil 字段保持不变。
type SAInput struct {
	Name        *string
	Description *string
	Role        *string
	ProjectIDs  *[]string
	Scopes      *[]string
	Status      *string
}

// SAKeyInput 是生成 API Key 的参数。
type SAKeyInput struct {
	Name          string
	ExpiresInDays int
	RotateFrom    string
	OverlapHours  *int
}

// manage 校验调用者是租户管理员后在租户作用域的事务中执行 fn；write 为真时还要求以登录会话调用。
func (s *SAService) manage(ctx context.Context, write bool, fn func(q *sqlc.Queries, sc tenantScope) error) error {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return err
	}
	if err := authz.CanTenant(p, authz.ServiceAccountManage); err != nil {
		return err
	}
	if id, ok := auth.FromContext(ctx); write && (!ok || id.TokenID != "") {
		return errHumanRequired
	}
	if err := s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		return fn(q, tenantScope{tenantID: sc.TenantID, userID: p.UserID})
	}); err != nil {
		return fmt.Errorf("service account: %w", err)
	}
	return nil
}

// List 返回租户的全部服务账号。
func (s *SAService) List(ctx context.Context) ([]SAView, error) {
	var out []SAView
	err := s.manage(ctx, false, func(q *sqlc.Queries, sc tenantScope) error {
		rows, err := q.ListServiceAccounts(ctx, sqlc.ListServiceAccountsParams{Now: ts(s.clock.Now()), TenantID: sc.tenantID})
		if err != nil {
			return err
		}
		out = make([]SAView, 0, len(rows))
		for _, r := range rows {
			out = append(out, newSAView(r))
		}
		return nil
	})
	return out, err
}

// Get 返回一个服务账号；不存在或不属于当前租户时 NOT_FOUND。
func (s *SAService) Get(ctx context.Context, id string) (SAView, error) {
	var out SAView
	err := s.manage(ctx, false, func(q *sqlc.Queries, sc tenantScope) error {
		var err error
		out, err = s.view(ctx, q, sc.tenantID, id)
		return err
	})
	return out, err
}

func (s *SAService) view(ctx context.Context, q *sqlc.Queries, tenantID, id string) (SAView, error) {
	rows, err := q.ListServiceAccounts(ctx, sqlc.ListServiceAccountsParams{Now: ts(s.clock.Now()), TenantID: tenantID, ID: text(id)})
	if err != nil {
		return SAView{}, err
	}
	if len(rows) == 0 {
		return SAView{}, errs.NotFound("service account")
	}
	return newSAView(rows[0]), nil
}

// normalized 是校验后的服务账号配置。
type normalized struct {
	name, description, role, status string
	projectIDs, scopes              []string
}

func normalizeServiceAccount(cur normalized, in SAInput) (normalized, error) {
	out := cur
	if in.Name != nil {
		out.name = strings.TrimSpace(*in.Name)
	}
	if out.name == "" || utf8.RuneCountInString(out.name) > 100 {
		return out, invalidArgument("name", errors.New("name must be 1-100 characters"))
	}
	if in.Description != nil {
		out.description = strings.TrimSpace(*in.Description)
	}
	if utf8.RuneCountInString(out.description) > 500 {
		return out, invalidArgument("description", errors.New("description must be at most 500 characters"))
	}
	if in.Role != nil {
		out.role = *in.Role
	}
	if in.ProjectIDs != nil {
		out.projectIDs = []string{}
		for _, id := range *in.ProjectIDs {
			if !slices.Contains(out.projectIDs, id) {
				out.projectIDs = append(out.projectIDs, id)
			}
		}
	}
	switch out.role {
	case SARoleTenantAdmin:
		if in.ProjectIDs != nil && len(out.projectIDs) > 0 {
			return out, invalidArgument("project_ids", errors.New("a tenant_admin service account cannot be limited to projects"))
		}
		out.projectIDs = []string{}
	case SARoleProjectAdmin, SARoleProjectMember:
		if len(out.projectIDs) == 0 {
			return out, invalidArgument("project_ids", errors.New("project roles require at least one project"))
		}
		if len(out.projectIDs) > maxServiceAccountProject {
			return out, invalidArgument("project_ids", fmt.Errorf("at most %d projects", maxServiceAccountProject))
		}
	default:
		return out, invalidArgument("role", errors.New("role must be tenant_admin, project_admin or project_member"))
	}
	if in.Scopes != nil {
		scopes, err := normalizeScopes(*in.Scopes)
		if err != nil {
			return out, err
		}
		out.scopes = scopes
	}
	if in.Status != nil {
		out.status = *in.Status
	}
	if out.status != "active" && out.status != "disabled" {
		return out, invalidArgument("status", errors.New("status must be active or disabled"))
	}
	return out, nil
}

func normalizeScopes(in []string) ([]string, error) {
	scopes := []string{}
	for _, sc := range in {
		if sc != ScopeRead && sc != ScopeWrite {
			return nil, invalidArgument("scopes", errors.New("scopes must be read or write"))
		}
		if !slices.Contains(scopes, sc) {
			scopes = append(scopes, sc)
		}
	}
	if len(scopes) == 0 {
		return nil, invalidArgument("scopes", errors.New("at least one scope is required"))
	}
	return scopes, nil
}

// membershipRole 把服务账号角色映射为租户成员角色与项目角色。
func membershipRole(role string) (tenantRole, projectRole string) {
	if role == SARoleTenantAdmin {
		return authz.TenantAdmin, ""
	}
	return authz.Member, role
}

// Create 创建服务账号：一条 kind=service_account 的用户记录、租户成员关系与项目成员关系。
func (s *SAService) Create(ctx context.Context, in SAInput) (SAView, error) {
	cfg, err := normalizeServiceAccount(normalized{status: "active"}, in)
	if err != nil {
		return SAView{}, err
	}
	if in.Scopes == nil {
		return SAView{}, invalidArgument("scopes", errors.New("at least one scope is required"))
	}
	var out SAView
	err = s.manage(ctx, true, func(q *sqlc.Queries, sc tenantScope) error {
		n, err := q.CountServiceAccounts(ctx, sc.tenantID)
		if err != nil {
			return err
		}
		if n >= maxServiceAccounts {
			return errs.New(errs.CodeQuotaExceeded, "too many service accounts").
				WithDetails(map[string]any{"limit": maxServiceAccounts, "quota": "service_accounts", "scope": "tenant"})
		}
		if err := checkProjects(ctx, q, sc.tenantID, cfg.projectIDs); err != nil {
			return err
		}
		id := ids.New(ids.ServiceAccount)
		if err := q.CreateServiceAccountUser(ctx, sqlc.CreateServiceAccountUserParams{
			ID: id, Email: id + "@" + serviceAccountEmailHost, Name: cfg.name,
		}); err != nil {
			return err
		}
		if _, err := q.CreateServiceAccount(ctx, sqlc.CreateServiceAccountParams{
			ID: id, TenantID: sc.tenantID, Name: cfg.name, Description: cfg.description, Role: cfg.role,
			Scopes: cfg.scopes, CreatedBy: text(sc.userID),
		}); err != nil {
			if isUniqueViolation(err) {
				return errs.New(errs.CodeConflict, "a service account with this name already exists").WithDetails(map[string]any{"field": "name"})
			}
			return err
		}
		tenantRole, projectRole := membershipRole(cfg.role)
		if _, err := q.CreateMembership(ctx, sqlc.CreateMembershipParams{TenantID: sc.tenantID, UserID: id, Role: tenantRole}); err != nil {
			return err
		}
		if err := setProjects(ctx, q, sc, id, projectRole, cfg.projectIDs); err != nil {
			return err
		}
		if out, err = s.view(ctx, q, sc.tenantID, id); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "createServiceAccount", ResourceType: "service_account", ResourceID: id,
			Params: map[string]any{"name": cfg.name, "role": cfg.role, "project_ids": cfg.projectIDs, "scopes": cfg.scopes},
		})
	})
	return out, err
}

// Update 修改服务账号；角色、项目与 scope 对已有 Key 立即生效，停用后 Key 立即失效。
func (s *SAService) Update(ctx context.Context, id string, in SAInput) (SAView, error) {
	var out SAView
	err := s.manage(ctx, true, func(q *sqlc.Queries, sc tenantScope) error {
		// Serialize the read/modify/write with key creation: a key must either be
		// included in this scope update or read the scopes committed by it.
		if _, err := q.LockServiceAccount(ctx, sqlc.LockServiceAccountParams{TenantID: sc.tenantID, ID: id}); err != nil {
			return notFoundIfNoRows(err)
		}
		cur, err := s.view(ctx, q, sc.tenantID, id)
		if err != nil {
			return err
		}
		cfg, err := normalizeServiceAccount(normalized{
			name: cur.Name, description: cur.Description, role: cur.Role, status: cur.Status,
			projectIDs: cur.ProjectIDs, scopes: cur.Scopes,
		}, in)
		if err != nil {
			return err
		}
		if err := checkProjects(ctx, q, sc.tenantID, cfg.projectIDs); err != nil {
			return err
		}
		if _, err := q.UpdateServiceAccount(ctx, sqlc.UpdateServiceAccountParams{
			Name: cfg.name, Description: cfg.description, Role: cfg.role, Scopes: cfg.scopes, Status: cfg.status,
			TenantID: sc.tenantID, ID: id,
		}); err != nil {
			if isUniqueViolation(err) {
				return errs.New(errs.CodeConflict, "a service account with this name already exists").WithDetails(map[string]any{"field": "name"})
			}
			return err
		}
		if err := q.SetServiceAccountUser(ctx, sqlc.SetServiceAccountUserParams{Name: cfg.name, Status: cfg.status, ID: id}); err != nil {
			return err
		}
		tenantRole, projectRole := membershipRole(cfg.role)
		if err := q.UpdateMembership(ctx, sqlc.UpdateMembershipParams{TenantID: sc.tenantID, UserID: id, Role: tenantRole, Status: "active"}); err != nil {
			return err
		}
		if err := q.RemoveUserProjectMemberships(ctx, sqlc.RemoveUserProjectMembershipsParams{TenantID: sc.tenantID, UserID: id}); err != nil {
			return err
		}
		if err := setProjects(ctx, q, sc, id, projectRole, cfg.projectIDs); err != nil {
			return err
		}
		if !slices.Equal(cfg.scopes, cur.Scopes) {
			if err := q.SetApiTokenScopes(ctx, sqlc.SetApiTokenScopesParams{Scopes: cfg.scopes, UserID: id}); err != nil {
				return err
			}
		}
		keys, err := revokeServiceAccountModelKeys(ctx, q, sc, id, cur, cfg)
		if err != nil {
			return err
		}
		if out, err = s.view(ctx, q, sc.tenantID, id); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "updateServiceAccount", ResourceType: "service_account", ResourceID: id,
			Params: map[string]any{
				"name": cfg.name, "role": cfg.role, "project_ids": cfg.projectIDs, "scopes": cfg.scopes, "status": cfg.status,
				"model_keys_revoked": keys,
			},
		})
	})
	return out, err
}

// revokeServiceAccountModelKeys 吊销服务账号失去资格的模型网关虚拟 Key（与成员相同，永久吊销）：停用时全部吊销；收窄 scope
// （失去任一 scope）时全部吊销；移出的项目（包括改为租户管理员角色而没有项目）中的 Key 吊销。在本事务修改了成员关系、项目
// 成员与服务账号之后执行，与并发签发的行锁串行（lockIssuer），不会漏掉。返回吊销的数量。
func revokeServiceAccountModelKeys(ctx context.Context, q *sqlc.Queries, sc tenantScope, id string, cur SAView, cfg normalized) (int, error) {
	reason := ""
	switch {
	case cfg.status != "active" && cur.Status == "active":
		reason = domain.VirtualKeyRevokedMemberDisabled
	case slices.ContainsFunc(cur.Scopes, func(s string) bool { return !slices.Contains(cfg.scopes, s) }):
		reason = domain.VirtualKeyRevokedScopeReduced
	}
	if reason != "" {
		return RevokeModelVirtualKeysFor(ctx, q, sc.tenantID, "", id, reason, sc.userID)
	}
	total := 0
	for _, p := range cur.ProjectIDs {
		if slices.Contains(cfg.projectIDs, p) {
			continue
		}
		n, err := RevokeModelVirtualKeysFor(ctx, q, sc.tenantID, p, id, domain.VirtualKeyRevokedProjectRemoval, sc.userID)
		if err != nil {
			return 0, err
		}
		total += n
	}
	return total, nil
}

func checkProjects(ctx context.Context, q *sqlc.Queries, tenantID string, projectIDs []string) error {
	if len(projectIDs) == 0 {
		return nil
	}
	n, err := q.CountProjectsByIDs(ctx, sqlc.CountProjectsByIDsParams{TenantID: tenantID, Ids: projectIDs})
	if err != nil {
		return err
	}
	if int(n) != len(projectIDs) {
		return errs.NotFound("project")
	}
	return nil
}

func setProjects(ctx context.Context, q *sqlc.Queries, sc tenantScope, userID, role string, projectIDs []string) error {
	for _, pid := range projectIDs {
		if _, err := q.AddProjectMember(ctx, sqlc.AddProjectMemberParams{
			ProjectID: pid, TenantID: sc.tenantID, UserID: userID, Role: role, AddedBy: text(sc.userID),
		}); err != nil {
			return err
		}
	}
	return nil
}

// ListKeys 返回服务账号有效的 API Key。
func (s *SAService) ListKeys(ctx context.Context, id string) ([]APITokenView, error) {
	var out []APITokenView
	err := s.manage(ctx, false, func(q *sqlc.Queries, sc tenantScope) error {
		if _, err := q.GetServiceAccount(ctx, sqlc.GetServiceAccountParams{TenantID: sc.tenantID, ID: id}); err != nil {
			return notFoundIfNoRows(err)
		}
		rows, err := q.ListUserApiTokens(ctx, sqlc.ListUserApiTokensParams{UserID: id, Now: ts(s.clock.Now())})
		if err != nil {
			return err
		}
		out = newAPITokenViews(rows)
		return nil
	})
	return out, err
}

// CreateKey 生成 API Key（只在返回值中出现一次）；RotateFrom 非空时旧 Key 在重叠期后失效。
func (s *SAService) CreateKey(ctx context.Context, id string, in SAKeyInput) (APITokenView, string, error) {
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || utf8.RuneCountInString(in.Name) > 100 {
		return APITokenView{}, "", invalidArgument("name", errors.New("name must be 1-100 characters"))
	}
	if in.ExpiresInDays < 1 || in.ExpiresInDays > maxAPITokenDays {
		return APITokenView{}, "", invalidArgument("expires_in_days", fmt.Errorf("expires_in_days must be between 1 and %d", maxAPITokenDays))
	}
	overlap := defaultKeyOverlap
	if in.OverlapHours != nil {
		if *in.OverlapHours < 0 || *in.OverlapHours > maxKeyOverlapHours {
			return APITokenView{}, "", invalidArgument("overlap_hours", fmt.Errorf("overlap_hours must be between 0 and %d", maxKeyOverlapHours))
		}
		overlap = time.Duration(*in.OverlapHours) * time.Hour
	}
	token, hash, err := auth.NewOpaqueToken(ServiceAccountKeyPrefix)
	if err != nil {
		return APITokenView{}, "", err
	}
	now := s.clock.Now()
	var rec sqlc.ApiToken
	err = s.manage(ctx, true, func(q *sqlc.Queries, sc tenantScope) error {
		sa, err := q.LockServiceAccount(ctx, sqlc.LockServiceAccountParams{TenantID: sc.tenantID, ID: id})
		if err != nil {
			return notFoundIfNoRows(err)
		}
		if sa.Status != "active" {
			return errs.New(errs.CodeInvalidState, "the service account is disabled")
		}
		if in.RotateFrom != "" {
			n, err := q.ExpireApiTokenAt(ctx, sqlc.ExpireApiTokenAtParams{At: ts(now.Add(overlap)), UserID: id, ID: in.RotateFrom, Now: ts(now)})
			if err != nil {
				return err
			}
			if n == 0 {
				return errs.NotFound("service account key")
			}
		}
		n, err := q.CountUserApiTokens(ctx, sqlc.CountUserApiTokensParams{UserID: id, Now: ts(now)})
		if err != nil {
			return err
		}
		if n >= maxServiceAccountKeys {
			return errs.New(errs.CodeQuotaExceeded, "too many keys for this service account").
				WithDetails(map[string]any{"limit": maxServiceAccountKeys, "quota": "service_account_keys", "scope": "service_account"})
		}
		if rec, err = q.CreateApiToken(ctx, sqlc.CreateApiTokenParams{
			ID: ids.New(ids.APIToken), UserID: id, Name: in.Name, TokenHash: hash,
			Prefix: token[:len(ServiceAccountKeyPrefix)+4], Last4: token[len(token)-4:], Scopes: sa.Scopes,
			ExpiresAt: ts(now.Add(time.Duration(in.ExpiresInDays) * 24 * time.Hour)),
		}); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "createServiceAccountKey", ResourceType: "service_account", ResourceID: id,
			Params: map[string]any{"key_id": rec.ID, "name": in.Name, "expires_at": rec.ExpiresAt.Time, "rotate_from": in.RotateFrom},
		})
	})
	if err != nil {
		return APITokenView{}, "", err
	}
	return newAPITokenView(rec), token, nil
}

// RevokeKey 立即吊销服务账号的一个 API Key。
func (s *SAService) RevokeKey(ctx context.Context, id, keyID string) error {
	return s.manage(ctx, true, func(q *sqlc.Queries, sc tenantScope) error {
		if _, err := q.GetServiceAccount(ctx, sqlc.GetServiceAccountParams{TenantID: sc.tenantID, ID: id}); err != nil {
			return notFoundIfNoRows(err)
		}
		n, err := q.RevokeApiToken(ctx, sqlc.RevokeApiTokenParams{UserID: id, ID: keyID})
		if err != nil {
			return err
		}
		if n == 0 {
			return errs.NotFound("service account key")
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "revokeServiceAccountKey", ResourceType: "service_account", ResourceID: id,
			Params: map[string]any{"key_id": keyID},
		})
	})
}

func notFoundIfNoRows(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return errs.NotFound("service account")
	}
	return err
}
