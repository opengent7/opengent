package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// SecretService 管理三作用域密钥与实例绑定（需求文档 §6.5；M1b G4，D-032）。值信封加密，只写不读：
// 接口只返回元数据与末 4 位；明文只在下发实例配置时解密（InstanceSecrets），并写审计。
type SecretService struct {
	store Store
	audit *audit.Recorder
	box   *secret.Box
}

// NewSecretService 创建 SecretService。
func NewSecretService(s Store, rec *audit.Recorder, box *secret.Box) *SecretService {
	return &SecretService{store: s, audit: rec, box: box}
}

// secretPurpose 是信封加密的用途绑定：密文只能以同一租户、同一密钥 ID 解开。
func secretPurpose(tenantID, id string) string { return "secret:" + tenantID + ":" + id }

func sealSecret(box *secret.Box, tenantID, id, value string) ([]byte, error) {
	enc, err := box.Seal([]byte(value), secretPurpose(tenantID, id))
	if errors.Is(err, secret.ErrNotConfigured) {
		return nil, errs.Wrap(errs.CodeUnavailable, "secret storage is not configured", err)
	}
	return enc, err
}

// SecretView 是密钥的元数据（不含密文）。
func SecretView(s sqlc.Secret) sqlc.Secret {
	s.ValueEnc = nil
	return s
}

// SecretInput 是新建或修改密钥的参数；修改时 nil 表示不修改，作用域、项目与类型只在新建时使用。
type SecretInput struct {
	Scope, ProjectID, Type string
	Name, EnvName          *string
	FileName, Description  *string
	Value                  *string
	AllowedProjectIDs      *[]string
}

// secretAccess 是调用者对租户内密钥的可见与可写范围。
type secretAccess struct {
	tenantID    string
	p           authz.Principal
	tenantAdmin bool
	roles       map[string]string // 项目 ID → 调用者在项目中的角色
}

func (s *SecretService) access(ctx context.Context, q *sqlc.Queries, tenantID string, p authz.Principal) (secretAccess, error) {
	a := secretAccess{tenantID: tenantID, p: p, tenantAdmin: authz.CanTenant(p, authz.SecretManage) == nil, roles: map[string]string{}}
	rows, err := q.ListProjectRolesOfUser(ctx, sqlc.ListProjectRolesOfUserParams{TenantID: tenantID, UserID: p.UserID})
	if err != nil {
		return a, err
	}
	for _, r := range rows {
		a.roles[r.ProjectID] = r.Role
	}
	return a, nil
}

// visible 判定调用者能否看到密钥的元数据：成员级只有本人；租户管理员看到租户级与项目级；其他人看到自己所在项目
// 可用的租户级密钥（api_key 除外）与这些项目的项目级密钥。
func (a secretAccess) visible(s sqlc.Secret) bool {
	if !domain.SecretSelectable(s.Purpose) {
		// 模型网关用途的密钥只经模型网关接口维护（plan-model-gateway-plugins.md §5.1）。
		return false
	}
	switch s.Scope {
	case domain.SecretScopeUser:
		return s.OwnerID == a.p.UserID
	case domain.SecretScopeProject:
		return a.tenantAdmin || a.roles[s.ProjectID] != ""
	case domain.SecretScopeTenant:
		if a.tenantAdmin {
			return true
		}
		if s.Type == domain.SecretTypeAPIKey {
			return false
		}
		for project := range a.roles {
			if domain.ProjectAllowed(s.AllowedProjectIds, project) {
				return true
			}
		}
	}
	return false
}

// canWrite 判定调用者能否新建、修改或撤销某个作用域的密钥。
func (a secretAccess) canWrite(scope, projectID, ownerID string) error {
	switch scope {
	case domain.SecretScopeTenant:
		return authz.CanTenant(a.p, authz.SecretManage)
	case domain.SecretScopeProject:
		return authz.CanProject(a.p, a.roles[projectID], authz.ProjectManageSecrets)
	case domain.SecretScopeUser:
		if ownerID != a.p.UserID {
			return errs.NotFound("secret")
		}
		return authz.CanTenant(a.p, authz.TenantRead)
	}
	return invalidArgument("scope", errors.New("must be tenant, project or user"))
}

// withAccess 在租户作用域的事务中计算调用者的访问范围后执行 fn。
func (s *SecretService) withAccess(ctx context.Context, fn func(q *sqlc.Queries, a secretAccess) error) error {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return err
	}
	if err := authz.CanTenant(p, authz.TenantRead); err != nil {
		return err
	}
	return s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		a, err := s.access(ctx, q, sc.TenantID, p)
		if err != nil {
			return err
		}
		return fn(q, a)
	})
}

// List 返回调用者可见的密钥，可按作用域与项目（该项目可用的密钥）筛选。
func (s *SecretService) List(ctx context.Context, scope, projectID string) ([]sqlc.Secret, error) {
	if scope != "" && scope != domain.SecretScopeTenant && scope != domain.SecretScopeProject && scope != domain.SecretScopeUser {
		return nil, invalidArgument("scope", errors.New("must be tenant, project or user"))
	}
	var out []sqlc.Secret
	err := s.withAccess(ctx, func(q *sqlc.Queries, a secretAccess) error {
		if projectID != "" {
			if err := projectVisible(ctx, q, a.tenantID, projectID, a.p); err != nil {
				return err
			}
		}
		rows, err := q.ListTenantSecrets(ctx, sqlc.ListTenantSecretsParams{TenantID: a.tenantID, UserID: a.p.UserID})
		if err != nil {
			return err
		}
		for _, r := range rows {
			if !a.visible(r) || (scope != "" && r.Scope != scope) {
				continue
			}
			if projectID != "" && !availableInProject(r, projectID) {
				continue
			}
			out = append(out, SecretView(r))
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list secrets: %w", err)
	}
	return out, nil
}

// availableInProject 判定密钥在项目中是否可用（不考虑成员级密钥的所有者，所有者已在可见性中判定）。
func availableInProject(s sqlc.Secret, projectID string) bool {
	switch s.Scope {
	case domain.SecretScopeTenant:
		return domain.ProjectAllowed(s.AllowedProjectIds, projectID)
	case domain.SecretScopeProject:
		return s.ProjectID == projectID
	}
	return true
}

// Get 返回调用者可见的密钥元数据。
func (s *SecretService) Get(ctx context.Context, id string) (sqlc.Secret, error) {
	var out sqlc.Secret
	err := s.withAccess(ctx, func(q *sqlc.Queries, a secretAccess) error {
		r, err := q.GetSecret(ctx, sqlc.GetSecretParams{TenantID: a.tenantID, ID: id})
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && !a.visible(r)) {
			return errs.NotFound("secret")
		}
		out = SecretView(r)
		return err
	})
	if err != nil {
		return sqlc.Secret{}, fmt.Errorf("get secret: %w", err)
	}
	return out, nil
}

func validValue(v string) error {
	if v == "" || len(v) > domain.MaxSecretValueBytes || !utf8.ValidString(v) {
		return invalidArgument("value", fmt.Errorf("must be 1 to %d bytes of UTF-8 text", domain.MaxSecretValueBytes))
	}
	return nil
}

func validDescription(d *string) (string, error) {
	if d == nil {
		return "", nil
	}
	if utf8.RuneCountInString(*d) > 500 {
		return "", invalidArgument("description", errors.New("must be at most 500 characters"))
	}
	return *d, nil
}

// checkAllowedProjects 校验租户级密钥（或模型供应商）限定的项目都存在于本租户，并去重排序。
func checkAllowedProjects(ctx context.Context, q *sqlc.Queries, tenantID string, projects []string) ([]string, error) {
	out := slices.Clone(projects)
	slices.Sort(out)
	out = slices.Compact(out)
	if len(out) > 200 {
		return nil, invalidArgument("allowed_project_ids", errors.New("at most 200 projects"))
	}
	for _, id := range out {
		if _, err := q.GetProject(ctx, sqlc.GetProjectParams{TenantID: tenantID, ID: id}); errors.Is(err, pgx.ErrNoRows) {
			return nil, invalidArgument("allowed_project_ids", fmt.Errorf("project %s does not exist", id))
		} else if err != nil {
			return nil, err
		}
	}
	if out == nil {
		out = []string{}
	}
	return out, nil
}

func secretFieldErr(err error) error {
	var fe *domain.SecretFieldError
	if errors.As(err, &fe) {
		return invalidArgument(fe.Field, errors.New(fe.Msg))
	}
	return err
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// Create 新建密钥。
func (s *SecretService) Create(ctx context.Context, in SecretInput) (sqlc.Secret, error) {
	allowedT3, err := s.bindableT3Env(ctx, deref(in.EnvName))
	if err != nil {
		return sqlc.Secret{}, err
	}
	spec, err := domain.SecretSpec{
		Scope: in.Scope, Type: in.Type, Name: deref(in.Name), EnvName: deref(in.EnvName), FileName: deref(in.FileName),
	}.NormalizeAllowing(allowedT3)
	if err != nil {
		return sqlc.Secret{}, secretFieldErr(err)
	}
	if in.Value == nil {
		return sqlc.Secret{}, invalidArgument("value", errors.New("is required"))
	}
	if err := validValue(*in.Value); err != nil {
		return sqlc.Secret{}, err
	}
	desc, err := validDescription(in.Description)
	if err != nil {
		return sqlc.Secret{}, err
	}
	switch {
	case spec.Scope == domain.SecretScopeProject && in.ProjectID == "":
		return sqlc.Secret{}, invalidArgument("project_id", errors.New("is required for project secrets"))
	case spec.Scope != domain.SecretScopeProject && in.ProjectID != "":
		return sqlc.Secret{}, invalidArgument("project_id", errors.New("is only for project secrets"))
	case spec.Scope != domain.SecretScopeTenant && in.AllowedProjectIDs != nil && len(*in.AllowedProjectIDs) > 0:
		return sqlc.Secret{}, invalidArgument("allowed_project_ids", errors.New("is only for tenant secrets"))
	}
	var out sqlc.Secret
	err = s.withAccess(ctx, func(q *sqlc.Queries, a secretAccess) error {
		owner := ""
		if spec.Scope == domain.SecretScopeUser {
			owner = a.p.UserID
		}
		if spec.Scope == domain.SecretScopeProject {
			if err := projectVisible(ctx, q, a.tenantID, in.ProjectID, a.p); err != nil {
				return err
			}
		}
		if err := a.canWrite(spec.Scope, in.ProjectID, owner); err != nil {
			return err
		}
		allowed := []string{}
		if in.AllowedProjectIDs != nil {
			var err error
			if allowed, err = checkAllowedProjects(ctx, q, a.tenantID, *in.AllowedProjectIDs); err != nil {
				return err
			}
		}
		r, err := createSecretRow(ctx, q, s.box, a.tenantID, spec, in.ProjectID, owner, desc, *in.Value, allowed, a.p.UserID)
		if err != nil {
			return err
		}
		out = SecretView(r)
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "createSecret", ResourceType: "secret", ResourceID: r.ID, Params: secretParams(r),
		})
	})
	if err != nil {
		return sqlc.Secret{}, fmt.Errorf("create secret: %w", err)
	}
	return out, nil
}

// bindableT3Env 返回平台放行给 env 密钥的 T3CODE_ 变量名（待确认第 46 项）；变量名不使用该前缀时不读取。
func (s *SecretService) bindableT3Env(ctx context.Context, envName string) ([]string, error) {
	if !strings.HasPrefix(envName, "T3CODE_") {
		return nil, nil
	}
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	var out []string
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		set, err := secretEnvSettings(ctx, q)
		out = set.BindableT3CodeEnvNames
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("load secret env settings: %w", err)
	}
	return out, nil
}

// createSecretRow 加密并写入密钥（模型供应商自动创建 api_key 密钥时也使用）。
func createSecretRow(ctx context.Context, q *sqlc.Queries, box *secret.Box, tenantID string, spec domain.SecretSpec,
	projectID, ownerID, desc, value string, allowed []string, createdBy string,
) (sqlc.Secret, error) {
	id := ids.New(ids.Secret)
	enc, err := sealSecret(box, tenantID, id, value)
	if err != nil {
		return sqlc.Secret{}, err
	}
	r, err := q.CreateSecret(ctx, sqlc.CreateSecretParams{
		ID: id, TenantID: tenantID, Scope: spec.Scope, ProjectID: projectID, OwnerID: ownerID, Name: spec.Name,
		Type: spec.Type, EnvName: spec.EnvName, FileName: spec.FileName, Description: desc, ValueEnc: enc,
		Last4: secret.Last4(value), AllowedProjectIds: allowed,
		CreatedBy: pgtype.Text{String: createdBy, Valid: createdBy != ""},
	})
	if isUniqueViolation(err) {
		return sqlc.Secret{}, errs.New(errs.CodeConflict, "a secret with this name already exists").WithDetails(map[string]any{"field": "name"})
	}
	return r, err
}

func secretParams(r sqlc.Secret) map[string]any {
	m := map[string]any{"scope": r.Scope, "type": r.Type, "name": r.Name}
	if r.ProjectID != "" {
		m["project_id"] = r.ProjectID
	}
	if r.EnvName != "" {
		m["env_name"] = r.EnvName
	}
	if len(r.AllowedProjectIds) > 0 {
		m["allowed_project_ids"] = r.AllowedProjectIds
	}
	return m
}

// Update 修改或轮换密钥（提供 value 即轮换）。
func (s *SecretService) Update(ctx context.Context, id string, in SecretInput) (sqlc.Secret, error) {
	if in.Value != nil {
		if err := validValue(*in.Value); err != nil {
			return sqlc.Secret{}, err
		}
	}
	desc, err := validDescription(in.Description)
	if err != nil {
		return sqlc.Secret{}, err
	}
	var out sqlc.Secret
	err = s.withAccess(ctx, func(q *sqlc.Queries, a secretAccess) error {
		cur, err := q.GetSecretForUpdate(ctx, sqlc.GetSecretForUpdateParams{TenantID: a.tenantID, ID: id})
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && !a.visible(cur)) {
			return errs.NotFound("secret")
		}
		if err != nil {
			return err
		}
		if err := a.canWrite(cur.Scope, cur.ProjectID, cur.OwnerID); err != nil {
			return err
		}
		spec := domain.SecretSpec{Scope: cur.Scope, Type: cur.Type, Name: cur.Name, EnvName: cur.EnvName, FileName: cur.FileName}
		if in.Name != nil {
			spec.Name = *in.Name
		}
		if in.EnvName != nil {
			spec.EnvName = *in.EnvName
		}
		if in.FileName != nil {
			spec.FileName = *in.FileName
		}
		var allowedT3 []string
		if strings.HasPrefix(spec.EnvName, "T3CODE_") {
			set, err := secretEnvSettings(ctx, q)
			if err != nil {
				return err
			}
			// 撤销放行后，已有的密钥仍可以修改名称与描述（变量名不变），只是不能再绑定与注入。
			allowedT3 = set.BindableT3CodeEnvNames
			if spec.EnvName == cur.EnvName {
				allowedT3 = append(allowedT3, cur.EnvName)
			}
		}
		if spec, err = spec.NormalizeAllowing(allowedT3); err != nil {
			return secretFieldErr(err)
		}
		if spec.EnvName != cur.EnvName || spec.FileName != cur.FileName {
			bound, err := q.SecretHasBindings(ctx, sqlc.SecretHasBindingsParams{TenantID: a.tenantID, SecretID: id})
			if err != nil {
				return err
			}
			if bound {
				return errs.New(errs.CodeConflict, "cannot change injection names while the secret is bound to an instance")
			}
		}
		arg := sqlc.UpdateSecretParams{
			TenantID: a.tenantID, ID: id, Name: text(spec.Name), EnvName: text(spec.EnvName), FileName: text(spec.FileName),
		}
		changed := map[string]any{"name": spec.Name}
		if in.Description != nil {
			arg.Description = text(desc)
		}
		if in.AllowedProjectIDs != nil {
			if cur.Scope != domain.SecretScopeTenant && len(*in.AllowedProjectIDs) > 0 {
				return invalidArgument("allowed_project_ids", errors.New("is only for tenant secrets"))
			}
			allowed, err := checkAllowedProjects(ctx, q, a.tenantID, *in.AllowedProjectIDs)
			if err != nil {
				return err
			}
			if len(allowed) > 0 {
				used, err := q.SecretUsedByAgentPlugin(ctx, sqlc.SecretUsedByAgentPluginParams{TenantID: a.tenantID, SecretID: id})
				if err != nil {
					return err
				}
				if used {
					return errs.New(errs.CodeConflict, "agent plugin secrets must be available to all tenant projects")
				}
			}
			arg.AllowedProjectIds, changed["allowed_project_ids"] = allowed, allowed
		}
		if in.Value != nil {
			enc, err := sealSecret(s.box, a.tenantID, id, *in.Value)
			if err != nil {
				return err
			}
			arg.ValueEnc, arg.Last4, changed["value_rotated"] = enc, text(secret.Last4(*in.Value)), true
		}
		r, err := q.UpdateSecret(ctx, arg)
		if isUniqueViolation(err) {
			return errs.New(errs.CodeConflict, "a secret with this name already exists").WithDetails(map[string]any{"field": "name"})
		}
		if err != nil {
			return err
		}
		if in.Value != nil {
			if err := syncLegacyProviderKeys(ctx, q, s.box, a.tenantID, id, []byte(*in.Value)); err != nil {
				return err
			}
		}
		out = SecretView(r)
		return s.audit.Record(ctx, q, audit.Entry{Action: "updateSecret", ResourceType: "secret", ResourceID: id, Params: changed})
	})
	if err != nil {
		return sqlc.Secret{}, fmt.Errorf("update secret: %w", err)
	}
	return out, nil
}

// Delete 撤销密钥；实例上的绑定随之解除。被模型供应商引用的密钥不能撤销。
func (s *SecretService) Delete(ctx context.Context, id string) error {
	err := s.withAccess(ctx, func(q *sqlc.Queries, a secretAccess) error {
		cur, err := q.GetSecretForUpdate(ctx, sqlc.GetSecretForUpdateParams{TenantID: a.tenantID, ID: id})
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && !a.visible(cur)) {
			return errs.NotFound("secret")
		}
		if err != nil {
			return err
		}
		if err := a.canWrite(cur.Scope, cur.ProjectID, cur.OwnerID); err != nil {
			return err
		}
		if n, err := q.CountProvidersUsingSecret(ctx, sqlc.CountProvidersUsingSecretParams{TenantID: a.tenantID, SecretID: text(id)}); err != nil {
			return err
		} else if n > 0 {
			return errs.New(errs.CodeConflict, "the secret is used by a model provider")
		}
		if n, err := q.CountCapabilitiesUsingSecret(ctx, sqlc.CountCapabilitiesUsingSecretParams{TenantID: a.tenantID, SecretID: id}); err != nil {
			return err
		} else if n > 0 {
			return errs.New(errs.CodeConflict, "the secret is used by an MCP server or agent plugin")
		}
		if _, err := q.DeleteSecret(ctx, sqlc.DeleteSecretParams{TenantID: a.tenantID, ID: id}); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{Action: "deleteSecret", ResourceType: "secret", ResourceID: id, Params: secretParams(cur)})
	})
	if err != nil {
		return fmt.Errorf("delete secret: %w", err)
	}
	return nil
}

// SecretBinding 是实例绑定的一个密钥。
type SecretBinding struct {
	Secret sqlc.Secret
	Usable bool
}

// ownerOfInstance 加载实例并要求调用者是所有者：管理员看得到实例但不能管理其密钥（403），其他人 404。
func ownerOfInstance(ctx context.Context, q *sqlc.Queries, tenantID, instanceID string, p authz.Principal) (sqlc.AgentInstance, error) {
	inst, err := q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: tenantID, ID: instanceID})
	if errors.Is(err, pgx.ErrNoRows) {
		return inst, errs.NotFound("instance")
	}
	if err != nil {
		return inst, err
	}
	role, err := projectRole(ctx, q, tenantID, inst.ProjectID, p.UserID)
	if err != nil {
		return inst, err
	}
	owner := inst.OwnerID == p.UserID
	if _, err := authz.CanInstance(p, role, owner); err != nil {
		return inst, err
	}
	if !owner {
		return inst, errs.New(errs.CodePermissionDenied, "only the owner can manage the secrets of an instance").
			WithDetails(map[string]any{"action": "instance.manage_secrets"})
	}
	return inst, nil
}

// usableFor 判定密钥能否注入实例（含所有者仍是项目成员的检查）。
func usableFor(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, s sqlc.Secret) (bool, error) {
	role, err := projectRole(ctx, q, inst.TenantID, inst.ProjectID, inst.OwnerID)
	if err != nil {
		return false, err
	}
	return domain.SecretUsable(domain.SecretUse{
		Scope: s.Scope, Type: s.Type, ProjectID: s.ProjectID, OwnerID: s.OwnerID, AllowedProjectIDs: s.AllowedProjectIds,
		InstanceProject: inst.ProjectID, InstanceOwner: inst.OwnerID, OwnerIsProjectMember: role != "",
	}), nil
}

// ListBindings 返回实例绑定的密钥（实例所有者）。
func (s *SecretService) ListBindings(ctx context.Context, instanceID string) ([]SecretBinding, error) {
	var out []SecretBinding
	err := s.withAccess(ctx, func(q *sqlc.Queries, a secretAccess) error {
		inst, err := ownerOfInstance(ctx, q, a.tenantID, instanceID, a.p)
		if err != nil {
			return err
		}
		out, err = instanceBindings(ctx, q, inst)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("list secret bindings: %w", err)
	}
	return out, nil
}

func instanceBindings(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance) ([]SecretBinding, error) {
	rows, err := q.ListInstanceSecretBindings(ctx, sqlc.ListInstanceSecretBindingsParams{TenantID: inst.TenantID, InstanceID: inst.ID})
	if err != nil {
		return nil, err
	}
	out := make([]SecretBinding, 0, len(rows))
	for _, r := range rows {
		ok, err := usableFor(ctx, q, inst, r)
		if err != nil {
			return nil, err
		}
		out = append(out, SecretBinding{Secret: SecretView(r), Usable: ok})
	}
	return out, nil
}

// SetBindings 整体替换实例绑定的密钥（实例所有者），重启后生效。
func (s *SecretService) SetBindings(ctx context.Context, instanceID string, secretIDs []string) ([]SecretBinding, error) {
	var out []SecretBinding
	err := s.withAccess(ctx, func(q *sqlc.Queries, a secretAccess) error {
		inst, err := ownerOfInstance(ctx, q, a.tenantID, instanceID, a.p)
		if err != nil {
			return err
		}
		if err := bindInstanceSecrets(ctx, q, inst, secretIDs, true); err != nil {
			return err
		}
		if out, err = instanceBindings(ctx, q, inst); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "setInstanceSecretBindings", ResourceType: "instance", ResourceID: inst.ID,
			Params: map[string]any{"secret_ids": secretIDs},
		})
	})
	if err != nil {
		return nil, fmt.Errorf("set secret bindings: %w", err)
	}
	return out, nil
}

// bindInstanceSecrets 校验并整体替换实例的密钥绑定（新建实例时也使用）。不可用或不存在的密钥一律 INVALID_ARGUMENT，
// 不区分"不存在"与"无权使用"；同一环境变量名或文件名不能重复。
// allowPersonal 为假时不能绑定成员个人密钥：服务账号代成员创建实例时不能动用成员的个人密钥（M5 A2）。
// 平台托管实例的模型时（凭据代换或模型网关），模型地址、认证与默认模型变量的 env 密钥不能绑定（domain.ValidBindingEnvName，
// INVALID_ARGUMENT，details.field=secret_ids、details.reason=managed_model_env）。
func bindInstanceSecrets(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, secretIDs []string, allowPersonal bool) error {
	ids := slices.Clone(secretIDs)
	slices.Sort(ids)
	ids = slices.Compact(ids)
	if len(ids) > 50 {
		return invalidArgument("secret_ids", errors.New("at most 50 secrets"))
	}
	var managed, allowedT3 []string
	if len(ids) > 0 {
		var err error
		if managed, err = managedModelTypes(ctx, q, inst); err != nil {
			return err
		}
		set, err := secretEnvSettings(ctx, q)
		if err != nil {
			return err
		}
		allowedT3 = set.BindableT3CodeEnvNames
	}
	envs, files := map[string]bool{}, map[string]bool{}
	for _, id := range ids {
		r, err := q.GetSecretForUpdate(ctx, sqlc.GetSecretForUpdateParams{TenantID: inst.TenantID, ID: id})
		if errors.Is(err, pgx.ErrNoRows) {
			return invalidArgument("secret_ids", fmt.Errorf("secret %s is not available to this instance", id))
		}
		if err != nil {
			return err
		}
		ok, err := usableFor(ctx, q, inst, r)
		if err != nil {
			return err
		}
		if !ok || (!allowPersonal && r.Scope == "user") {
			return invalidArgument("secret_ids", fmt.Errorf("secret %s is not available to this instance", id))
		}
		if r.Type == domain.SecretTypeEnv {
			if domain.ReservedT3EnvName(r.EnvName, allowedT3) {
				// 平台撤销了放行（待确认第 46 项）：已有的密钥不能再绑定。
				return errs.New(errs.CodeInvalidArgument, fmt.Sprintf("secret %s sets %s, which the platform does not allow members to set", id, r.EnvName)).
					WithDetails(map[string]any{"field": "secret_ids", "reason": "reserved_env_name", "env_name": r.EnvName})
			}
			if err := domain.ValidBindingEnvName(r.EnvName, managed); err != nil {
				return errs.New(errs.CodeInvalidArgument, fmt.Sprintf("secret %s sets %s, which the platform manages for this instance's agents", id, r.EnvName)).
					WithDetails(map[string]any{"field": "secret_ids", "reason": "managed_model_env", "env_name": r.EnvName})
			}
		}
		if (r.EnvName != "" && envs[r.EnvName]) || files[r.FileName] {
			return invalidArgument("secret_ids", fmt.Errorf("secret %s uses an environment variable or file name that is already bound", id))
		}
		envs[r.EnvName], files[r.FileName] = r.EnvName != "", true
	}
	if err := q.DeleteInstanceSecretBindings(ctx, sqlc.DeleteInstanceSecretBindingsParams{TenantID: inst.TenantID, InstanceID: inst.ID}); err != nil {
		return err
	}
	for _, id := range ids {
		if err := q.AddInstanceSecretBinding(ctx, sqlc.AddInstanceSecretBindingParams{TenantID: inst.TenantID, InstanceID: inst.ID, SecretID: id}); err != nil {
			return err
		}
	}
	return nil
}

// instanceSecrets 解密实例绑定且仍然可用的密钥（下发实例配置时使用）。返回注入的密钥与跳过的密钥 ID。
func instanceSecrets(ctx context.Context, q *sqlc.Queries, box *secret.Box, inst sqlc.AgentInstance) (out []runtimeagent.Secret, used, skipped []string, err error) {
	rows, err := q.ListInstanceSecretBindings(ctx, sqlc.ListInstanceSecretBindingsParams{TenantID: inst.TenantID, InstanceID: inst.ID})
	if err != nil {
		return nil, nil, nil, err
	}
	var allowedT3 []string
	if len(rows) > 0 {
		set, err := secretEnvSettings(ctx, q)
		if err != nil {
			return nil, nil, nil, err
		}
		allowedT3 = set.BindableT3CodeEnvNames
	}
	for _, r := range rows {
		ok, err := usableFor(ctx, q, inst, r)
		if err != nil {
			return nil, nil, nil, err
		}
		// 平台撤销了 T3CODE_ 变量名的放行（待确认第 46 项）：跳过，不注入也不写密钥文件。
		if !ok || (r.Type == domain.SecretTypeEnv && domain.ReservedT3EnvName(r.EnvName, allowedT3)) {
			skipped = append(skipped, r.ID)
			continue
		}
		value, err := box.Open(r.ValueEnc, secretPurpose(r.TenantID, r.ID))
		if err != nil {
			return nil, nil, nil, fmt.Errorf("decrypt secret %s: %w", r.ID, err)
		}
		out = append(out, runtimeagent.Secret{FileName: r.FileName, EnvName: r.EnvName, Value: string(value)})
		used = append(used, r.ID)
	}
	return out, used, skipped, nil
}
