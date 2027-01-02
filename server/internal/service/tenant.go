package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/egress"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/notify"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

type PasswordHasher interface {
	Hash(password string) (string, error)
	HashContext(ctx context.Context, password string) (string, error)
}

type TenantService struct {
	store      Store
	audit      *audit.Recorder
	hasher     PasswordHasher
	stops      InstanceStopper
	notifier   *notify.Notifier
	capSync    CapabilitySyncer
	autoGroups AutoGroupReconciler
	logger     *slog.Logger
}

func (s *TenantService) SetCapabilitySyncer(syncer CapabilitySyncer) { s.capSync = syncer }

func (s *TenantService) SetAutoGroupReconciler(r AutoGroupReconciler) { s.autoGroups = r }

func (s *TenantService) SetNotifier(n *notify.Notifier, logger *slog.Logger) {
	s.notifier, s.logger = n, logger
}

type InstanceStopper interface {
	RequestStop(ctx context.Context, q *sqlc.Queries, tx pgx.Tx, f lifecycle.StopFilter, actor lifecycle.Actor) (int, error)
}

func NewTenantService(s Store, rec *audit.Recorder, h PasswordHasher, stops InstanceStopper) *TenantService {
	return &TenantService{store: s, audit: rec, hasher: h, stops: stops}
}

func loadView(ctx context.Context, q *sqlc.Queries, tenantID string) (*TenantView, error) {
	t, err := q.GetTenant(ctx, tenantID)
	if err != nil {
		return nil, fmt.Errorf("load tenant %s: %w", tenantID, err)
	}
	plan, err := q.GetPlan(ctx, t.PlanID)
	if err != nil {
		return nil, fmt.Errorf("load tenant %s plan %s: %w", tenantID, t.PlanID, err)
	}
	return newTenantView(t, plan)
}

type scopeReadBatcher interface {
	WithScopeReadBatch(ctx context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error
}

func withScopeReadBatch(ctx context.Context, st Store, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
	scope.ReadOnly = true
	if b, ok := st.(scopeReadBatcher); ok && b != nil {
		return b.WithScopeReadBatch(ctx, scope, steps...)
	}
	return st.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		for _, step := range steps {
			if err := step(q); err != nil {
				return err
			}
		}
		return nil
	})
}

func buildResolvedTenantScope(id auth.Identity, tenantID, slug, status, role, membershipStatus string, serviceAccountFound bool) (tenant.Scope, error) {
	if membershipStatus != "active" {
		role = ""
	}
	if (role == "" && !id.IsSuperAdmin) || (id.IsServiceAccount() && !serviceAccountFound) {
		return tenant.Scope{}, errs.NotFound("tenant")
	}
	if !id.IsSuperAdmin && status != domain.TenantActive && (status != domain.TenantDeleting || role != authz.TenantAdmin) {
		return tenant.Scope{}, errs.New(errs.CodeTenantSuspended, "tenant is suspended")
	}
	return tenant.Scope{TenantID: tenantID, Slug: slug, Status: status, Role: role, SuperAdmin: id.IsSuperAdmin}, nil
}

func (s *TenantService) Resolve(ctx context.Context, id auth.Identity, ref string) (tenant.Scope, error) {
	isID := ids.Valid(ids.Tenant, ref)
	if id.IsServiceAccount() && isID {
		var row sqlc.ResolveServiceAccountTenantByIDRow
		err := withScopeReadBatch(ctx, s.store, store.Scope{TenantID: ref, UserID: id.UserID, ReadOnly: true}, func(q *sqlc.Queries) error {
			var err error
			row, err = q.ResolveServiceAccountTenantByID(ctx, sqlc.ResolveServiceAccountTenantByIDParams{ID: ref, UserID: id.UserID})
			return err
		})
		if err != nil {
			return tenant.Scope{}, notFoundOrWrap(err, "tenant", fmt.Sprintf("resolve tenant %q", ref))
		}
		return buildResolvedTenantScope(id, row.ID, row.Slug, row.Status, row.Role, row.MembershipStatus, row.ServiceAccountFound)
	}

	scope := store.Scope{UserID: id.UserID, ReadOnly: true}
	if id.IsSuperAdmin {
		scope = store.Scope{Platform: true, ReadOnly: true}
	}
	var (
		tenantID         string
		slug             string
		status           string
		role             string
		membershipStatus string
	)
	err := withScopeReadBatch(ctx, s.store, scope, func(q *sqlc.Queries) error {
		if isID {
			row, err := q.ResolveTenantByID(ctx, sqlc.ResolveTenantByIDParams{ID: ref, UserID: id.UserID})
			if err != nil {
				return err
			}
			tenantID, slug, status, role, membershipStatus = row.ID, row.Slug, row.Status, row.Role, row.MembershipStatus
			return nil
		}
		row, err := q.ResolveTenantBySlug(ctx, sqlc.ResolveTenantBySlugParams{Slug: ref, UserID: id.UserID})
		if err != nil {
			return err
		}
		tenantID, slug, status, role, membershipStatus = row.ID, row.Slug, row.Status, row.Role, row.MembershipStatus
		return nil
	})
	if err != nil {
		return tenant.Scope{}, notFoundOrWrap(err, "tenant", fmt.Sprintf("resolve tenant %q", ref))
	}
	if membershipStatus != "active" {
		role = ""
	}
	if role == "" && !id.IsSuperAdmin {
		return tenant.Scope{}, errs.NotFound("tenant")
	}
	serviceAccountFound := false
	if id.IsServiceAccount() {
		err := withScopeReadBatch(ctx, s.store, store.Scope{TenantID: tenantID, UserID: id.UserID, ReadOnly: true}, func(q *sqlc.Queries) error {
			_, err := q.GetServiceAccount(ctx, sqlc.GetServiceAccountParams{TenantID: tenantID, ID: id.UserID})
			return err
		})
		if err != nil {
			return tenant.Scope{}, notFoundOrWrap(err, "tenant", fmt.Sprintf("resolve service account tenant %q", ref))
		}
		serviceAccountFound = true
	}
	return buildResolvedTenantScope(id, tenantID, slug, status, role, membershipStatus, serviceAccountFound)
}

func (s *TenantService) Get(ctx context.Context) (*TenantView, error) {
	sc, _, err := tenantAuth(ctx, authz.TenantRead)
	if err != nil {
		return nil, err
	}
	sc.ReadOnly = true
	var (
		v          *TenantView
		mgSettings *domain.ModelGatewaySettings
	)
	err = withScopeReadBatch(ctx, s.store, sc,
		func(q *sqlc.Queries) error {
			row, qerr := q.GetTenantWithPlan(ctx, sc.TenantID)
			if qerr != nil {
				return fmt.Errorf("load tenant %s: %w", sc.TenantID, qerr)
			}
			v, qerr = newTenantView(row.Tenant, row.Plan)
			return qerr
		},
		func(q *sqlc.Queries) error {
			if got, qerr := modelGatewaySettings(ctx, q); qerr == nil {
				mgSettings = &got
			}
			return nil
		},
	)
	if err != nil {
		return nil, fmt.Errorf("get tenant %s: %w", sc.TenantID, err)
	}
	v.PlatformModelGatewayD129 = mgSettings
	return v, nil
}

type TenantUpdate struct {
	Name                 *string
	DefaultLocale        *string
	DefaultTimezone      *string
	MaintenanceWindow    []byte
	DefaultCustomImageID *string
}

func (s *TenantService) Update(ctx context.Context, in TenantUpdate) (*TenantView, error) {
	sc, _, err := tenantAuth(ctx, authz.TenantUpdate)
	if err != nil {
		return nil, err
	}
	arg := sqlc.UpdateTenantParams{ID: sc.TenantID}
	changed := map[string]any{}
	if in.Name != nil {
		name, err := domain.NormalizeName(*in.Name)
		if err != nil {
			return nil, invalidArgument("name", err)
		}
		arg.Name, changed["name"] = text(name), name
	}
	if in.DefaultLocale != nil {
		if err := domain.ValidateLocale(*in.DefaultLocale); err != nil {
			return nil, invalidArgument("default_locale", err)
		}
		arg.DefaultLocale, changed["default_locale"] = text(*in.DefaultLocale), *in.DefaultLocale
	}
	if in.DefaultTimezone != nil {
		if err := domain.ValidateTimezone(*in.DefaultTimezone); err != nil {
			return nil, invalidArgument("default_timezone", err)
		}
		arg.DefaultTimezone, changed["default_timezone"] = text(*in.DefaultTimezone), *in.DefaultTimezone
	}
	if len(in.MaintenanceWindow) > 0 {
		window, err := domain.ParseMaintenanceWindow(in.MaintenanceWindow)
		if err != nil {
			return nil, invalidArgument("maintenance_window", err)
		}
		changed["maintenance_window"] = window
	}
	var v *TenantView
	err = s.store.WithScope(ctx, sc, func(q *sqlc.Queries) error {
		if len(in.MaintenanceWindow) > 0 {
			raw := in.MaintenanceWindow
			if string(raw) == "null" {
				raw = nil
			}
			if err := q.SetTenantMaintenanceWindow(ctx, sqlc.SetTenantMaintenanceWindowParams{ID: sc.TenantID, MaintenanceWindow: raw}); err != nil {
				return err
			}
		}
		if _, err := q.UpdateTenant(ctx, arg); err != nil {
			return err
		}
		if in.DefaultCustomImageID != nil {
			id := *in.DefaultCustomImageID
			if id != "" {
				if err := checkDefaultImage(ctx, q, sc.TenantID, "", id, "default_custom_image_id"); err != nil {
					return err
				}
			}
			if err := q.SetTenantDefaultCustomImage(ctx, sqlc.SetTenantDefaultCustomImageParams{ID: sc.TenantID, CustomImageID: optText(id)}); err != nil {
				return err
			}
			changed["default_custom_image_id"] = id
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: "updateTenant", ResourceType: "tenant", ResourceID: sc.TenantID, Params: changed,
		}); err != nil {
			return err
		}
		v, err = loadView(ctx, q, sc.TenantID)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("update tenant %s: %w", sc.TenantID, err)
	}
	return v, nil
}

func (s *TenantService) ChangeStatus(ctx context.Context, op, reason string) (*TenantView, error) {
	sc, p, err := tenantAuth(ctx, authz.TenantChangeStatus)
	if err != nil {
		return nil, err
	}
	if len([]rune(reason)) > 500 {
		return nil, invalidArgument("reason", errors.New("reason must be at most 500 characters"))
	}
	var v *TenantView
	err = s.store.WithScopeTx(ctx, sc, func(q *sqlc.Queries, tx pgx.Tx) error {
		t, err := q.GetTenant(ctx, sc.TenantID)
		if err != nil {
			return err
		}
		next, err := domain.NextTenantStatus(t.Status, op)
		if err != nil {
			return errs.Wrap(errs.CodeInvalidState, "tenant is "+t.Status, err).
				WithDetails(map[string]any{"status": t.Status})
		}
		if _, err := q.UpdateTenantStatus(ctx, sqlc.UpdateTenantStatusParams{ID: t.ID, Status: next}); err != nil {
			return err
		}
		stopped := 0
		if op == "suspend" {
			if stopped, err = s.stops.RequestStop(ctx, q, tx, lifecycle.StopFilter{TenantID: t.ID}, lifecycle.Actor{UserID: p.UserID}); err != nil {
				return err
			}
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: op + "Tenant", ResourceType: "tenant", ResourceID: t.ID,
			Params: map[string]any{"from": t.Status, "to": next, "reason": reason, "instances_stopping": stopped},
		}); err != nil {
			return err
		}
		v, err = loadView(ctx, q, t.ID)
		if err != nil {
			return err
		}
		return notifyModelGatewayConfigChangedTx(ctx, tx, t.ID)
	})
	if err != nil {
		return nil, fmt.Errorf("%s tenant %s: %w", op, sc.TenantID, err)
	}
	invalidateModelGatewayCache(sc.TenantID)
	return v, nil
}

func (s *TenantService) SetPlan(ctx context.Context, planID string, overrides domain.Quotas) (*TenantView, error) {
	sc, _, err := tenantAuth(ctx, authz.TenantSetPlan)
	if err != nil {
		return nil, err
	}
	if err := overrides.Validate(); err != nil {
		return nil, invalidArgument("quota_overrides", err)
	}
	var v *TenantView
	err = s.store.WithScope(ctx, sc, func(q *sqlc.Queries) error {
		if err := q.LockTenantInstances(ctx, sc.TenantID); err != nil {
			return err
		}
		if _, err := q.GetPlan(ctx, planID); err != nil {
			return notFoundOr(err, "plan")
		}
		if _, err := q.UpdateTenantPlan(ctx, sqlc.UpdateTenantPlanParams{
			ID: sc.TenantID, PlanID: planID, QuotaOverrides: overrides.JSON(),
		}); err != nil {
			return err
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: "setTenantPlan", ResourceType: "tenant", ResourceID: sc.TenantID,
			Params: map[string]any{"plan_id": planID, "quota_overrides": overrides},
		}); err != nil {
			return err
		}
		v, err = loadView(ctx, q, sc.TenantID)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("set plan for tenant %s: %w", sc.TenantID, err)
	}
	return v, nil
}

func (s *TenantService) ListPlans(ctx context.Context) ([]PlanView, error) {
	if err := s.platform(ctx, authz.PlatformListPlans); err != nil {
		return nil, err
	}
	plans, err := s.store.Queries().ListPlans(ctx)
	if err != nil {
		return nil, fmt.Errorf("list plans: %w", err)
	}
	return newPlanViews(plans)
}

type TenantPage struct {
	Items         []*TenantView
	NextPageToken string
	Total         *int64
}

type TenantListInput struct {
	Query        string
	Status       string
	PlanID       string
	IDs          []string
	IncludeTotal bool
	PageSize     int
	PageToken    string
}

func (s *TenantService) List(ctx context.Context, in TenantListInput) (*TenantPage, error) {
	if err := s.platform(ctx, authz.PlatformListTenants); err != nil {
		return nil, err
	}
	afterAt, afterID, size, err := pageArgs(in.PageToken, in.PageSize)
	if err != nil {
		return nil, err
	}
	page := &TenantPage{}
	qText, status, planID := optText(likeEscape(in.Query)), optText(in.Status), optText(in.PlanID)
	var (
		rows  []sqlc.Tenant
		total int64
		plans []sqlc.Plan
	)
	steps := make([]func(q *sqlc.Queries) error, 0, 3)
	steps = append(steps, func(q *sqlc.Queries) error {
		var qerr error
		rows, qerr = q.ListTenants(ctx, sqlc.ListTenantsParams{
			Q: qText, Status: status, PlanID: planID, Ids: in.IDs, AfterCreatedAt: afterAt, AfterID: afterID, PageLimit: pageLimit(size),
		})
		return qerr
	})
	if in.IncludeTotal {
		steps = append(steps, func(q *sqlc.Queries) error {
			var qerr error
			total, qerr = q.CountTenants(ctx, sqlc.CountTenantsParams{Q: qText, Status: status, PlanID: planID, Ids: in.IDs})
			return qerr
		})
	}
	steps = append(steps, func(q *sqlc.Queries) error {
		var qerr error
		plans, qerr = q.ListPlans(ctx)
		return qerr
	})
	if err := withScopeReadBatch(ctx, s.store, store.Scope{Platform: true, ReadOnly: true}, steps...); err != nil {
		return nil, fmt.Errorf("list tenants: %w", err)
	}
	if in.IncludeTotal {
		page.Total = &total
	}
	byID := make(map[string]sqlc.Plan, len(plans))
	for _, pl := range plans {
		byID[pl.ID] = pl
	}
	p, err := buildPageErr(rows, size,
		func(t sqlc.Tenant) (time.Time, string) { return t.CreatedAt.Time, t.ID },
		func(t sqlc.Tenant) (*TenantView, error) { return newTenantView(t, byID[t.PlanID]) },
	)
	if err != nil {
		return nil, fmt.Errorf("list tenants: %w", err)
	}
	page.Items, page.NextPageToken = p.Items, p.NextPageToken
	return page, nil
}

type CreateTenantInput struct {
	Name            string
	Slug            string
	PlanID          string
	DefaultLocale   string
	DefaultTimezone string
	AdminEmail      string
	AdminName       string
}

type CreateTenantResult struct {
	Tenant               *TenantView
	AdminUserID          string
	AdminEmail           string
	AdminCreated         bool
	AdminInitialPassword string
	DefaultProjectID     string
}

func (s *TenantService) Create(ctx context.Context, in CreateTenantInput) (*CreateTenantResult, error) {
	if err := requireHumanSession(ctx); err != nil {
		return nil, err
	}
	if err := s.platform(ctx, authz.PlatformCreateTenant); err != nil {
		return nil, err
	}
	actor, _ := auth.FromContext(ctx)
	name, err := domain.NormalizeName(in.Name)
	if err != nil {
		return nil, invalidArgument("name", err)
	}
	if err := domain.ValidateTenantSlug(in.Slug); err != nil {
		return nil, invalidArgument("slug", err)
	}
	if in.DefaultLocale == "" {
		in.DefaultLocale = "zh-CN"
	}
	if err := domain.ValidateLocale(in.DefaultLocale); err != nil {
		return nil, invalidArgument("default_locale", err)
	}
	if in.DefaultTimezone == "" {
		in.DefaultTimezone = "Asia/Shanghai"
	}
	if err := domain.ValidateTimezone(in.DefaultTimezone); err != nil {
		return nil, invalidArgument("default_timezone", err)
	}
	email := domain.NormalizeEmail(in.AdminEmail)
	if !validEmail(email) {
		return nil, invalidArgument("admin.email", errors.New("invalid email address"))
	}
	adminName := strings.TrimSpace(in.AdminName)
	if adminName == "" {
		adminName = email[:strings.IndexByte(email, '@')]
	}
	if adminName, err = domain.NormalizeName(adminName); err != nil {
		return nil, invalidArgument("admin.name", err)
	}
	password, err := randomPassword()
	if err != nil {
		return nil, fmt.Errorf("generate tenant admin initial password: %w", err)
	}
	hash, err := s.hasher.HashContext(ctx, password)
	if err != nil {
		return nil, passwordHashError("hash tenant admin initial password", err)
	}

	res := &CreateTenantResult{AdminEmail: email}
	tenantID := ids.New(ids.Tenant)
	err = s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		var plan sqlc.Plan
		var err error
		if in.PlanID == "" {
			plan, err = q.GetDefaultPlan(ctx)
		} else {
			plan, err = q.GetPlan(ctx, in.PlanID)
		}
		if err != nil {
			return notFoundOr(err, "plan")
		}
		vkeys, err := insertTenant(ctx, q, tenantID, name, in.Slug, plan.ID, in.DefaultLocale, in.DefaultTimezone)
		if err != nil {
			return err
		}
		user, err := q.GetUserByEmail(ctx, email)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			user, err = q.CreateUser(ctx, sqlc.CreateUserParams{
				ID: ids.New(ids.User), Email: email, Name: adminName,
				PasswordHash: pgtype.Text{String: hash, Valid: true}, MustChangePassword: true,
			})
			if err != nil {
				return fmt.Errorf("create admin user: %w", err)
			}
			res.AdminCreated, res.AdminInitialPassword = true, password
		case err != nil:
			return err
		}
		res.AdminUserID = user.ID
		if res.DefaultProjectID, err = setupTenant(ctx, q, tenantID, user.ID, actor.UserID); err != nil {
			return err
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			TenantID: tenantID, Action: "createTenant", ResourceType: "tenant", ResourceID: tenantID,
			Params: map[string]any{
				"slug": in.Slug, "plan_id": plan.ID, "admin_user_id": user.ID,
				"admin_email": email, "admin_created": res.AdminCreated, "allow_model_virtual_keys": vkeys,
			},
		}); err != nil {
			return err
		}
		res.Tenant, err = loadView(ctx, q, tenantID)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("create tenant %q: %w", in.Slug, err)
	}
	return res, nil
}

func insertTenant(ctx context.Context, q *sqlc.Queries, id, name, slug, planID, locale, timezone string) (bool, error) {
	if _, err := q.CreateTenant(ctx, sqlc.CreateTenantParams{
		ID: id, Name: name, Slug: slug, PlanID: planID, DefaultLocale: locale, DefaultTimezone: timezone,
	}); err != nil {
		if isUniqueViolation(err) {
			return false, errs.New(errs.CodeConflict, "slug is already taken").WithDetails(map[string]any{"field": "slug"})
		}
		return false, err
	}
	settings, err := modelGatewaySettings(ctx, q)
	if err != nil || !settings.NewTenantAllowModelVirtualKeys {
		return false, err
	}
	if err := q.SetTenantSecurityPolicy(ctx, sqlc.SetTenantSecurityPolicyParams{
		ID: id, SecurityPolicy: []byte(`{"allow_model_virtual_keys":true}`),
	}); err != nil {
		return false, err
	}
	return true, nil
}

func setupTenant(ctx context.Context, q *sqlc.Queries, tenantID, adminUserID, actorUserID string) (string, error) {
	if _, err := q.CreateMembership(ctx, sqlc.CreateMembershipParams{
		TenantID: tenantID, UserID: adminUserID, Role: authz.TenantAdmin,
	}); err != nil {
		return "", err
	}
	if err := seedInstanceClasses(ctx, q, tenantID); err != nil {
		return "", err
	}
	projectID := ids.New(ids.Project)
	if _, err := q.CreateProject(ctx, sqlc.CreateProjectParams{
		ID: projectID, TenantID: tenantID, Name: "default", Slug: "default",
		CreatedBy: pgtype.Text{String: actorUserID, Valid: actorUserID != ""},
	}); err != nil {
		return "", err
	}
	if _, err := q.AddProjectMember(ctx, sqlc.AddProjectMemberParams{
		ProjectID: projectID, TenantID: tenantID, UserID: adminUserID, Role: authz.ProjectAdmin,
	}); err != nil {
		return "", err
	}
	return projectID, nil
}

func (s *TenantService) platform(ctx context.Context, a authz.PlatformAction) error {
	id, ok := auth.FromContext(ctx)
	if !ok {
		return errs.New(errs.CodeUnauthenticated, "authentication required")
	}
	return authz.CanPlatform(authz.Principal{UserID: id.UserID, SuperAdmin: id.IsSuperAdmin}, a)
}

func scopeAndPrincipal(ctx context.Context) (tenant.Scope, authz.Principal, error) {
	sc, ok := tenant.FromContext(ctx)
	p, ok2 := tenant.Principal(ctx)
	if !ok || !ok2 {
		return tenant.Scope{}, authz.Principal{}, errors.New("tenant scope missing from context")
	}
	return sc, p, nil
}

func validEmail(email string) bool {
	local, domainPart, ok := strings.Cut(email, "@")
	return ok && local != "" && strings.Contains(domainPart, ".") && !strings.ContainsAny(domainPart, "@ ") &&
		!strings.ContainsAny(local, " ") && len(email) <= 254
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

func invalidArgument(field string, err error) error {
	if errors.Is(err, egress.ErrForbiddenDestination) {
		return errs.Wrap(errs.CodeAddressNotAllowed, err.Error(), err).WithDetails(map[string]any{"field": field})
	}
	return errs.Wrap(errs.CodeInvalidArgument, err.Error(), err).WithDetails(map[string]any{"field": field})
}

func text(s string) pgtype.Text { return pgtype.Text{String: s, Valid: true} }
