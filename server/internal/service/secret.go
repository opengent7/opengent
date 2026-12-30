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

type SecretService struct {
	store        Store
	audit        *audit.Recorder
	box          *secret.Box
	instanceSync CapabilitySyncer
}

func NewSecretService(s Store, rec *audit.Recorder, box *secret.Box) *SecretService {
	return &SecretService{store: s, audit: rec, box: box}
}

func (s *SecretService) SetInstanceSyncer(syncer CapabilitySyncer) { s.instanceSync = syncer }

func secretPurpose(tenantID, id string) string { return "secret:" + tenantID + ":" + id }

func secretPurposeBound(tenantID, id, boundDest string) string {
	return "secret:" + tenantID + ":" + id + ":dest:" + boundDest
}

func sealSecret(box *secret.Box, tenantID, id, value string) ([]byte, error) {
	enc, err := box.Seal([]byte(value), secretPurpose(tenantID, id))
	if errors.Is(err, secret.ErrNotConfigured) {
		return nil, errs.Wrap(errs.CodeUnavailable, "secret storage is not configured", err)
	}
	return enc, err
}

func sealSecretForDestination(box *secret.Box, tenantID, id, value, boundDest string) ([]byte, int16, error) {
	boundDest = strings.TrimSpace(boundDest)
	if boundDest == "" || (box != nil && box.LegacyAADWrite()) {
		enc, err := sealSecret(box, tenantID, id, value)
		return enc, 0, err
	}
	enc, err := box.Seal([]byte(value), secretPurposeBound(tenantID, id, boundDest))
	if errors.Is(err, secret.ErrNotConfigured) {
		return nil, 0, errs.Wrap(errs.CodeUnavailable, "secret storage is not configured", err)
	}
	return enc, 1, err
}

func openSecretValue(box *secret.Box, tenantID, id string, valueEnc []byte, boundDest string, aadVersion int16) ([]byte, error) {
	switch aadVersion {
	case 0:
		return box.Open(valueEnc, secretPurpose(tenantID, id))
	case 1:
		boundDest = strings.TrimSpace(boundDest)
		if boundDest == "" {
			return nil, fmt.Errorf("secret %s has aad_version=1 without bound_destination", id)
		}
		return box.Open(valueEnc, secretPurposeBound(tenantID, id, boundDest))
	default:
		return nil, fmt.Errorf("secret %s has unsupported aad_version %d", id, aadVersion)
	}
}

type SecretInput struct {
	Scope, ProjectID, Type string
	Name, EnvName          *string
	FileName, Description  *string
	Value                  *string
	AllowedProjectIDs      *[]string
}

type secretAccess struct {
	tenantID    string
	p           authz.Principal
	tenantAdmin bool
	roles       map[string]string
}

func newSecretAccess(tenantID string, p authz.Principal, rows []sqlc.ListProjectRolesOfUserRow) secretAccess {
	a := secretAccess{
		tenantID:    tenantID,
		p:           p,
		tenantAdmin: authz.CanTenant(p, authz.SecretManage) == nil,
		roles:       make(map[string]string, len(rows)),
	}
	for _, r := range rows {
		a.roles[r.ProjectID] = r.Role
	}
	return a
}

func (s *SecretService) access(ctx context.Context, q *sqlc.Queries, tenantID string, p authz.Principal) (secretAccess, error) {
	rows, err := q.ListProjectRolesOfUser(ctx, sqlc.ListProjectRolesOfUserParams{TenantID: tenantID, UserID: p.UserID})
	if err != nil {
		return newSecretAccess(tenantID, p, nil), err
	}
	return newSecretAccess(tenantID, p, rows), nil
}

func (a secretAccess) visible(s sqlc.Secret) bool {
	if !domain.SecretSelectable(s.Purpose) {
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
		if err := authz.CanTenant(a.p, authz.TenantRead); err != nil {
			return err
		}
		if !a.p.SuperAdmin && a.p.TenantRole == authz.Auditor {
			return errs.New(errs.CodePermissionDenied, "auditors cannot manage secrets")
		}
		return nil
	}
	return invalidArgument("scope", errors.New("must be tenant, project or user"))
}

func (s *SecretService) withAccess(ctx context.Context, fn func(q *sqlc.Queries, a secretAccess) error) error {
	sc, p, err := tenantAuth(ctx, authz.TenantRead)
	if err != nil {
		return err
	}
	return s.store.WithScope(ctx, sc, func(q *sqlc.Queries) error {
		a, err := s.access(ctx, q, sc.TenantID, p)
		if err != nil {
			return err
		}
		return fn(q, a)
	})
}

func (s *SecretService) withAccessTx(ctx context.Context, fn func(q *sqlc.Queries, tx pgx.Tx, a secretAccess) error) error {
	sc, p, err := tenantAuth(ctx, authz.TenantRead)
	if err != nil {
		return err
	}
	return s.store.WithScopeTx(ctx, sc, func(q *sqlc.Queries, tx pgx.Tx) error {
		a, err := s.access(ctx, q, sc.TenantID, p)
		if err != nil {
			return err
		}
		return fn(q, tx, a)
	})
}

func (a secretAccess) visibleWithGateway(s sqlc.Secret, gwSecrets map[string]bool) bool {
	if !a.visible(s) {
		return false
	}
	if !gwSecrets[s.ID] {
		return true
	}
	if a.tenantAdmin {
		return true
	}
	return s.Scope == domain.SecretScopeProject && a.roles[s.ProjectID] == authz.ProjectAdmin
}

func (s *SecretService) List(ctx context.Context, scope, projectID string) ([]SecretView, error) {
	if scope != "" && scope != domain.SecretScopeTenant && scope != domain.SecretScopeProject && scope != domain.SecretScopeUser {
		return nil, invalidArgument("scope", errors.New("must be tenant, project or user"))
	}
	sc, p, err := tenantAuth(ctx, authz.TenantRead)
	if err != nil {
		return nil, fmt.Errorf("list secrets: %w", err)
	}
	sc.ReadOnly = true

	var (
		roleRows []sqlc.ListProjectRolesOfUserRow
		rows     []sqlc.Secret
	)
	stage1 := make([]func(q *sqlc.Queries) error, 0, 4)
	stage1 = append(stage1, func(q *sqlc.Queries) error {
		r, err := q.ListProjectRolesOfUser(ctx, sqlc.ListProjectRolesOfUserParams{TenantID: sc.TenantID, UserID: p.UserID})
		if err != nil {
			return err
		}
		roleRows = r
		return nil
	})
	if projectID != "" {
		stage1 = append(stage1,
			func(q *sqlc.Queries) error {
				if _, err := q.GetProject(ctx, sqlc.GetProjectParams{TenantID: sc.TenantID, ID: projectID}); err != nil {
					return notFoundOr(err, "project")
				}
				return nil
			},
			func(q *sqlc.Queries) error {
				role, err := q.GetProjectMemberRole(ctx, sqlc.GetProjectMemberRoleParams{
					TenantID: sc.TenantID, ProjectID: projectID, UserID: p.UserID,
				})
				if err != nil && !errors.Is(err, pgx.ErrNoRows) {
					return err
				}
				return authz.CanProject(p, role, authz.ProjectRead)
			},
		)
	}
	stage1 = append(stage1, func(q *sqlc.Queries) error {
		r, err := q.ListTenantSecrets(ctx, sqlc.ListTenantSecretsParams{TenantID: sc.TenantID, UserID: p.UserID})
		if err != nil {
			return err
		}
		rows = r
		return nil
	})
	if err := withScopeReadBatch(ctx, s.store, sc, stage1...); err != nil {
		return nil, fmt.Errorf("list secrets: %w", err)
	}

	a := newSecretAccess(sc.TenantID, p, roleRows)
	var gwSecrets map[string]bool
	if !a.tenantAdmin && len(rows) > 0 {
		if err := withScopeReadBatch(ctx, s.store, sc, func(q *sqlc.Queries) error {
			gw, err := gatewayMcpSecretSet(ctx, q, a.tenantID)
			if err != nil {
				return err
			}
			gwSecrets = gw
			return nil
		}); err != nil {
			return nil, fmt.Errorf("list secrets: %w", err)
		}
	}

	var out []SecretView
	for _, r := range rows {
		if !a.visibleWithGateway(r, gwSecrets) || (scope != "" && r.Scope != scope) {
			continue
		}
		if projectID != "" && !availableInProject(r, projectID) {
			continue
		}
		out = append(out, newSecretView(r))
	}
	return out, nil
}

func availableInProject(s sqlc.Secret, projectID string) bool {
	switch s.Scope {
	case domain.SecretScopeTenant:
		return domain.ProjectAllowed(s.AllowedProjectIds, projectID)
	case domain.SecretScopeProject:
		return s.ProjectID == projectID
	}
	return true
}

func loadVisibleSecret(ctx context.Context, q *sqlc.Queries, a secretAccess, id string, forUpdate bool) (sqlc.Secret, error) {
	var (
		r   sqlc.Secret
		err error
	)
	if forUpdate {
		r, err = q.GetSecretForUpdate(ctx, sqlc.GetSecretForUpdateParams{TenantID: a.tenantID, ID: id})
	} else {
		r, err = q.GetSecret(ctx, sqlc.GetSecretParams{TenantID: a.tenantID, ID: id})
	}
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !a.visible(r)) {
		return sqlc.Secret{}, errs.NotFound("secret")
	}
	if err != nil {
		return sqlc.Secret{}, err
	}
	if !a.tenantAdmin {
		gwSecrets, err := gatewayMcpSecretSet(ctx, q, a.tenantID)
		if err != nil {
			return sqlc.Secret{}, err
		}
		if !a.visibleWithGateway(r, gwSecrets) {
			return sqlc.Secret{}, errs.NotFound("secret")
		}
	}
	return r, nil
}

func (s *SecretService) Get(ctx context.Context, id string) (SecretView, error) {
	sc, p, err := tenantAuth(ctx, authz.TenantRead)
	if err != nil {
		return SecretView{}, fmt.Errorf("get secret: %w", err)
	}
	sc.ReadOnly = true

	var (
		roleRows []sqlc.ListProjectRolesOfUserRow
		row      sqlc.Secret
	)
	if err := withScopeReadBatch(ctx, s.store, sc,
		func(q *sqlc.Queries) error {
			r, err := q.ListProjectRolesOfUser(ctx, sqlc.ListProjectRolesOfUserParams{TenantID: sc.TenantID, UserID: p.UserID})
			if err != nil {
				return err
			}
			roleRows = r
			return nil
		},
		func(q *sqlc.Queries) error {
			r, err := q.GetSecret(ctx, sqlc.GetSecretParams{TenantID: sc.TenantID, ID: id})
			if err != nil {
				return notFoundOr(err, "secret")
			}
			row = r
			return nil
		},
	); err != nil {
		return SecretView{}, fmt.Errorf("get secret: %w", err)
	}

	a := newSecretAccess(sc.TenantID, p, roleRows)
	if !a.visible(row) {
		return SecretView{}, fmt.Errorf("get secret: %w", errs.NotFound("secret"))
	}
	if !a.tenantAdmin {
		var gwSecrets map[string]bool
		if err := withScopeReadBatch(ctx, s.store, sc, func(q *sqlc.Queries) error {
			gw, err := gatewayMcpSecretSet(ctx, q, a.tenantID)
			if err != nil {
				return err
			}
			gwSecrets = gw
			return nil
		}); err != nil {
			return SecretView{}, fmt.Errorf("get secret: %w", err)
		}
		if !a.visibleWithGateway(row, gwSecrets) {
			return SecretView{}, fmt.Errorf("get secret: %w", errs.NotFound("secret"))
		}
	}
	return newSecretView(row), nil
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

func checkAllowedProjects(ctx context.Context, q *sqlc.Queries, tenantID string, projects []string) ([]string, error) {
	out := slices.Clone(projects)
	slices.Sort(out)
	out = slices.Compact(out)
	if len(out) > 200 {
		return nil, invalidArgument("allowed_project_ids", errors.New("at most 200 projects"))
	}
	if len(out) == 0 {
		return []string{}, nil
	}
	n, err := q.CountProjectsByIDs(ctx, sqlc.CountProjectsByIDsParams{TenantID: tenantID, Ids: out})
	if err != nil {
		return nil, err
	}
	if n == int64(len(out)) {
		return out, nil
	}
	for _, id := range out {
		if _, err := q.GetProject(ctx, sqlc.GetProjectParams{TenantID: tenantID, ID: id}); errors.Is(err, pgx.ErrNoRows) {
			return nil, invalidArgument("allowed_project_ids", fmt.Errorf("project %s does not exist", id))
		} else if err != nil {
			return nil, err
		}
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

func (s *SecretService) Create(ctx context.Context, in SecretInput) (SecretView, error) {
	allowedT3, err := s.bindableT3Env(ctx, deref(in.EnvName))
	if err != nil {
		return SecretView{}, err
	}
	spec, err := domain.SecretSpec{
		Scope: in.Scope, Type: in.Type, Name: deref(in.Name), EnvName: deref(in.EnvName), FileName: deref(in.FileName),
	}.NormalizeAllowing(allowedT3)
	if err != nil {
		return SecretView{}, secretFieldErr(err)
	}
	if in.Value == nil {
		return SecretView{}, invalidArgument("value", errors.New("is required"))
	}
	if err := validValue(*in.Value); err != nil {
		return SecretView{}, err
	}
	desc, err := validDescription(in.Description)
	if err != nil {
		return SecretView{}, err
	}
	switch {
	case spec.Scope == domain.SecretScopeProject && in.ProjectID == "":
		return SecretView{}, invalidArgument("project_id", errors.New("is required for project secrets"))
	case spec.Scope != domain.SecretScopeProject && in.ProjectID != "":
		return SecretView{}, invalidArgument("project_id", errors.New("is only for project secrets"))
	case spec.Scope != domain.SecretScopeTenant && in.AllowedProjectIDs != nil && len(*in.AllowedProjectIDs) > 0:
		return SecretView{}, invalidArgument("allowed_project_ids", errors.New("is only for tenant secrets"))
	}
	var out SecretView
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
		out = newSecretView(r)
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "createSecret", ResourceType: "secret", ResourceID: r.ID, Params: secretParams(r),
		})
	})
	if err != nil {
		return SecretView{}, fmt.Errorf("create secret: %w", err)
	}
	return out, nil
}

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

func (s *SecretService) Update(ctx context.Context, id string, in SecretInput) (SecretView, error) {
	if in.Value != nil {
		if err := validValue(*in.Value); err != nil {
			return SecretView{}, err
		}
	}
	desc, err := validDescription(in.Description)
	if err != nil {
		return SecretView{}, err
	}
	var (
		out             SecretView
		updatedTenantID string
	)
	err = s.withAccessTx(ctx, func(q *sqlc.Queries, tx pgx.Tx, a secretAccess) error {
		updatedTenantID = a.tenantID
		cur, err := loadVisibleSecret(ctx, q, a, id, true)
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
			enc, aadVer, err := sealSecretForDestination(s.box, a.tenantID, id, *in.Value, cur.BoundDestination)
			if err != nil {
				return err
			}
			arg.ValueEnc, arg.Last4, arg.AadVersion, changed["value_rotated"] = enc, text(secret.Last4(*in.Value)), pgtype.Int2{Int16: aadVer, Valid: true}, true
		}
		r, err := q.UpdateSecret(ctx, arg)
		if err != nil {
			return conflictOr(err, "a secret with this name already exists", "name")
		}
		syncRequired := false
		if in.Value != nil {
			syncRequired, err = syncLegacyProviderKeys(ctx, q, s.box, a.tenantID, id, []byte(*in.Value))
			if err != nil {
				return err
			}
		}
		if in.Value != nil || in.AllowedProjectIDs != nil {
			used, err := syncCapabilitySecret(ctx, q, cur, r, in.Value != nil)
			if err != nil {
				return err
			}
			syncRequired = syncRequired || used
		}
		if syncRequired && s.instanceSync != nil {
			if err := s.instanceSync.EnqueueCapabilitySync(ctx, tx, a.tenantID, ""); err != nil {
				return err
			}
		}
		out = newSecretView(r)
		if err := s.audit.Record(ctx, q, audit.Entry{Action: "updateSecret", ResourceType: "secret", ResourceID: id, Params: changed}); err != nil {
			return err
		}
		return notifyModelGatewayConfigChangedTx(ctx, tx, a.tenantID)
	})
	if err != nil {
		return SecretView{}, fmt.Errorf("update secret: %w", err)
	}
	if updatedTenantID != "" {
		invalidateModelGatewayCache(updatedTenantID)
	}
	return out, nil
}

func syncCapabilitySecret(ctx context.Context, q *sqlc.Queries, before, after sqlc.Secret, rotated bool) (bool, error) {
	if !rotated && slices.Equal(before.AllowedProjectIds, after.AllowedProjectIds) {
		return false, nil
	}
	n, err := q.CountCapabilitiesUsingSecret(ctx, sqlc.CountCapabilitiesUsingSecretParams{TenantID: before.TenantID, SecretID: before.ID})
	if err != nil || n == 0 {
		return false, err
	}
	revoke := sqlc.RevokeCapabilityGrantsParams{
		TenantID: before.TenantID, ProjectID: before.ProjectID, Keys: []string{capKey("secret", before.ID)},
	}
	narrowed := len(after.AllowedProjectIds) > 0 &&
		(len(before.AllowedProjectIds) == 0 || losesCapabilityItems(before.AllowedProjectIds, after.AllowedProjectIds))
	if !rotated {
		if !narrowed {
			return true, nil
		}
		revoke.RetainedProjects = after.AllowedProjectIds
	}
	_, direct, err := loadMCPSecretUsage(ctx, q, before.TenantID, "")
	if err != nil {
		return false, err
	}
	if direct[before.ID] {
		revoke.LegacyKeys = revoke.Keys
		revoke.AllowNativeSync = rotated && !narrowed
	}
	_, err = q.RevokeCapabilityGrants(ctx, revoke)
	return true, err
}

func (s *SecretService) Delete(ctx context.Context, id string) error {
	var deletedTenantID string
	err := s.withAccessTx(ctx, func(q *sqlc.Queries, tx pgx.Tx, a secretAccess) error {
		deletedTenantID = a.tenantID
		cur, err := loadVisibleSecret(ctx, q, a, id, true)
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
		if err := s.audit.Record(ctx, q, audit.Entry{Action: "deleteSecret", ResourceType: "secret", ResourceID: id, Params: secretParams(cur)}); err != nil {
			return err
		}
		return notifyModelGatewayConfigChangedTx(ctx, tx, a.tenantID)
	})
	if err != nil {
		return fmt.Errorf("delete secret: %w", err)
	}
	if deletedTenantID != "" {
		invalidateModelGatewayCache(deletedTenantID)
	}
	return nil
}

type SecretBinding struct {
	Secret SecretView
	Usable bool
}

func checkOwnerOfInstance(p authz.Principal, inst sqlc.AgentInstance, role string) error {
	owner := inst.OwnerID == p.UserID
	if _, err := authz.CanInstance(p, role, owner); err != nil {
		return err
	}
	if !owner {
		return errs.New(errs.CodePermissionDenied, "only the owner can manage the secrets of an instance").
			WithDetails(map[string]any{"action": "instance.manage_secrets"})
	}
	if role == "" {
		return errs.New(errs.CodePermissionDenied, "access to this instance has been revoked")
	}
	return nil
}

func ownerOfInstance(ctx context.Context, q *sqlc.Queries, tenantID, instanceID string, p authz.Principal) (sqlc.AgentInstance, error) {
	inst, err := q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: tenantID, ID: instanceID})
	if err != nil {
		return inst, notFoundOr(err, "instance")
	}
	role, err := projectRole(ctx, q, tenantID, inst.ProjectID, p.UserID)
	if err != nil {
		return inst, err
	}
	if err := checkOwnerOfInstance(p, inst, role); err != nil {
		return inst, err
	}
	return inst, nil
}

func secretUsableWithGateway(
	inst sqlc.AgentInstance,
	id, purpose, scope, typ, projectID, ownerID string,
	allowedProjectIDs []string,
	gwSecrets map[string]bool,
	ownerIsProjectMember bool,
) bool {
	if !domain.SecretSelectable(purpose) || gwSecrets[id] {
		return false
	}
	return domain.SecretUsable(domain.SecretUse{
		Scope: scope, Type: typ, ProjectID: projectID, OwnerID: ownerID, AllowedProjectIDs: allowedProjectIDs,
		InstanceProject: inst.ProjectID, InstanceOwner: inst.OwnerID, OwnerIsProjectMember: ownerIsProjectMember,
	})
}

func usableForWithGateway(inst sqlc.AgentInstance, s sqlc.Secret, gwSecrets map[string]bool, ownerIsProjectMember bool) bool {
	return secretUsableWithGateway(inst, s.ID, s.Purpose, s.Scope, s.Type, s.ProjectID, s.OwnerID, s.AllowedProjectIds, gwSecrets, ownerIsProjectMember)
}

func bindingUsableWithGateway(inst sqlc.AgentInstance, s sqlc.ListInstanceSecretBindingViewsRow, gwSecrets map[string]bool, ownerIsProjectMember bool) bool {
	return secretUsableWithGateway(inst, s.ID, s.Purpose, s.Scope, s.Type, s.ProjectID, s.OwnerID, s.AllowedProjectIds, gwSecrets, ownerIsProjectMember)
}

func (s *SecretService) ListBindings(ctx context.Context, instanceID string) ([]SecretBinding, error) {
	sc, p, err := tenantAuth(ctx, authz.TenantRead)
	if err != nil {
		return nil, fmt.Errorf("list secret bindings: %w", err)
	}
	sc.ReadOnly = true

	var inst sqlc.AgentInstance
	if err := withScopeReadBatch(ctx, s.store, sc,
		func(q *sqlc.Queries) error {
			_, err := q.ListProjectRolesOfUser(ctx, sqlc.ListProjectRolesOfUserParams{TenantID: sc.TenantID, UserID: p.UserID})
			return err
		},
		func(q *sqlc.Queries) error {
			r, err := q.GetInstance(ctx, sqlc.GetInstanceParams{TenantID: sc.TenantID, ID: instanceID})
			if err != nil {
				return notFoundOr(err, "instance")
			}
			inst = r
			return nil
		},
	); err != nil {
		return nil, fmt.Errorf("list secret bindings: %w", err)
	}

	var rows []sqlc.ListInstanceSecretBindingViewsRow
	if err := withScopeReadBatch(ctx, s.store, sc,
		func(q *sqlc.Queries) error {
			role, err := projectRole(ctx, q, sc.TenantID, inst.ProjectID, p.UserID)
			if err != nil {
				return err
			}
			return checkOwnerOfInstance(p, inst, role)
		},
		func(q *sqlc.Queries) error {
			r, err := q.ListInstanceSecretBindingViews(ctx, sqlc.ListInstanceSecretBindingViewsParams{TenantID: inst.TenantID, InstanceID: inst.ID})
			if err != nil {
				return err
			}
			rows = r
			return nil
		},
	); err != nil {
		return nil, fmt.Errorf("list secret bindings: %w", err)
	}
	if len(rows) == 0 {
		return []SecretBinding{}, nil
	}

	var (
		gwSecrets            map[string]bool
		ownerIsProjectMember bool
	)
	if err := withScopeReadBatch(ctx, s.store, sc,
		func(q *sqlc.Queries) error {
			gw, err := gatewayMcpSecretSet(ctx, q, inst.TenantID)
			if err != nil {
				return err
			}
			gwSecrets = gw
			return nil
		},
		func(q *sqlc.Queries) error {
			role, err := projectRole(ctx, q, inst.TenantID, inst.ProjectID, inst.OwnerID)
			if err != nil {
				return err
			}
			ownerIsProjectMember = role != ""
			return nil
		},
	); err != nil {
		return nil, fmt.Errorf("list secret bindings: %w", err)
	}

	out := make([]SecretBinding, 0, len(rows))
	for _, r := range rows {
		out = append(out, SecretBinding{
			Secret: newSecretBindingView(r),
			Usable: bindingUsableWithGateway(inst, r, gwSecrets, ownerIsProjectMember),
		})
	}
	return out, nil
}

func instanceBindings(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance) ([]SecretBinding, error) {
	rows, err := q.ListInstanceSecretBindingViews(ctx, sqlc.ListInstanceSecretBindingViewsParams{TenantID: inst.TenantID, InstanceID: inst.ID})
	if err != nil {
		return nil, err
	}
	var (
		gwSecrets            map[string]bool
		ownerIsProjectMember bool
	)
	if len(rows) > 0 {
		if gwSecrets, err = gatewayMcpSecretSet(ctx, q, inst.TenantID); err != nil {
			return nil, err
		}
		role, err := projectRole(ctx, q, inst.TenantID, inst.ProjectID, inst.OwnerID)
		if err != nil {
			return nil, err
		}
		ownerIsProjectMember = role != ""
	}
	out := make([]SecretBinding, 0, len(rows))
	for _, r := range rows {
		out = append(out, SecretBinding{
			Secret: newSecretBindingView(r),
			Usable: bindingUsableWithGateway(inst, r, gwSecrets, ownerIsProjectMember),
		})
	}
	return out, nil
}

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

func bindInstanceSecrets(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, secretIDs []string, allowPersonal bool) error {
	ids := slices.Clone(secretIDs)
	slices.Sort(ids)
	ids = slices.Compact(ids)
	if len(ids) > 50 {
		return invalidArgument("secret_ids", errors.New("at most 50 secrets"))
	}
	if len(ids) > 0 {
		managed, err := managedModelTypes(ctx, q, inst)
		if err != nil {
			return err
		}
		set, err := secretEnvSettings(ctx, q)
		if err != nil {
			return err
		}
		allowedT3 := set.BindableT3CodeEnvNames

		locked, err := q.GetSecretsForUpdateByIDs(ctx, sqlc.GetSecretsForUpdateByIDsParams{
			TenantID: inst.TenantID, Ids: ids,
		})
		if err != nil {
			return err
		}
		if len(locked) != len(ids) {
			present := make(map[string]struct{}, len(locked))
			for _, r := range locked {
				present[r.ID] = struct{}{}
			}
			for _, id := range ids {
				if _, ok := present[id]; !ok {
					return invalidArgument("secret_ids", fmt.Errorf("secret %s is not available to this instance", id))
				}
			}
		}
		gwSecrets, err := gatewayMcpSecretSet(ctx, q, inst.TenantID)
		if err != nil {
			return err
		}
		ownerRole, err := projectRole(ctx, q, inst.TenantID, inst.ProjectID, inst.OwnerID)
		if err != nil {
			return err
		}
		ownerIsProjectMember := ownerRole != ""

		envs, files := map[string]bool{}, map[string]bool{}
		for _, r := range locked {
			id := r.ID
			ok := usableForWithGateway(inst, r, gwSecrets, ownerIsProjectMember)
			if !ok || (!allowPersonal && r.Scope == "user") {
				return invalidArgument("secret_ids", fmt.Errorf("secret %s is not available to this instance", id))
			}
			if r.Type == domain.SecretTypeEnv {
				if domain.ValidEnvNameAllowing(r.EnvName, allowedT3) != nil {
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
	}
	if err := q.DeleteInstanceSecretBindings(ctx, sqlc.DeleteInstanceSecretBindingsParams{TenantID: inst.TenantID, InstanceID: inst.ID}); err != nil {
		return err
	}
	if len(ids) > 0 {
		if err := q.AddInstanceSecretBindings(ctx, sqlc.AddInstanceSecretBindingsParams{
			TenantID: inst.TenantID, InstanceID: inst.ID, SecretIds: ids,
		}); err != nil {
			return err
		}
	}
	return nil
}

func instanceSecrets(ctx context.Context, q *sqlc.Queries, box *secret.Box, inst sqlc.AgentInstance, readiness domain.SecretDeliveryReadiness) (out []runtimeagent.Secret, used, skipped []string, err error) {
	rows, err := q.ListInstanceSecretBindings(ctx, sqlc.ListInstanceSecretBindingsParams{TenantID: inst.TenantID, InstanceID: inst.ID})
	if err != nil {
		return nil, nil, nil, err
	}
	if !readiness.CanDeliverInstanceSecrets() {
		for _, r := range rows {
			skipped = append(skipped, r.ID)
		}
		return nil, nil, skipped, nil
	}
	var (
		allowedT3            []string
		gwSecrets            map[string]bool
		ownerIsProjectMember bool
	)
	if len(rows) > 0 {
		set, err := secretEnvSettings(ctx, q)
		if err != nil {
			return nil, nil, nil, err
		}
		allowedT3 = set.BindableT3CodeEnvNames
		if gwSecrets, err = gatewayMcpSecretSet(ctx, q, inst.TenantID); err != nil {
			return nil, nil, nil, err
		}
		role, err := projectRole(ctx, q, inst.TenantID, inst.ProjectID, inst.OwnerID)
		if err != nil {
			return nil, nil, nil, err
		}
		ownerIsProjectMember = role != ""
	}
	for _, r := range rows {
		if !usableForWithGateway(inst, r, gwSecrets, ownerIsProjectMember) || (r.Type == domain.SecretTypeEnv && domain.ValidEnvNameAllowing(r.EnvName, allowedT3) != nil) {
			skipped = append(skipped, r.ID)
			continue
		}
		value, err := openSecretValue(box, r.TenantID, r.ID, r.ValueEnc, r.BoundDestination, r.AadVersion)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("decrypt secret %s: %w", r.ID, err)
		}
		out = append(out, runtimeagent.Secret{FileName: r.FileName, EnvName: r.EnvName, Value: string(value)})
		clear(value)
		used = append(used, r.ID)
	}
	return out, used, skipped, nil
}
