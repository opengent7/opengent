package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type DeploymentInfo struct {
	PublicURL      string
	EnvDomain      string
	RelayAvailable bool
	SandboxDrivers []string
}

type PlatformService struct {
	store      Store
	audit      *audit.Recorder
	deploy     DeploymentInfo
	components PlatformComponentConfig
}

func NewPlatformService(s Store, rec *audit.Recorder, deploy DeploymentInfo) *PlatformService {
	return &PlatformService{store: s, audit: rec, deploy: deploy}
}

func (s *PlatformService) SetComponentStatus(cfg PlatformComponentConfig) *PlatformService {
	s.components = cfg
	return s
}

type SystemSettings struct {
	Verification    *VerificationSettings
	Branding        domain.Branding
	DefaultLocale   string
	DefaultTimezone string
	Deployment      DeploymentInfo
	UpdatedAt       time.Time
}

func (s *PlatformService) platformSession(ctx context.Context, a authz.PlatformAction, fn func(q *sqlc.Queries, userID string) error) error {
	if err := requireHumanSession(ctx); err != nil {
		return err
	}
	return s.platform(ctx, a, fn)
}

func (s *PlatformService) platformSessionTx(ctx context.Context, a authz.PlatformAction, fn func(q *sqlc.Queries, tx pgx.Tx, userID string) error) error {
	if err := requireHumanSession(ctx); err != nil {
		return err
	}
	return s.platformTx(ctx, a, fn)
}

func (s *PlatformService) platform(ctx context.Context, a authz.PlatformAction, fn func(q *sqlc.Queries, userID string) error) error {
	id, ok := auth.FromContext(ctx)
	if !ok {
		return errs.New(errs.CodeUnauthenticated, "authentication required")
	}
	if err := authz.CanPlatform(authz.Principal{UserID: id.UserID, SuperAdmin: id.IsSuperAdmin}, a); err != nil {
		return err
	}
	return s.store.WithScope(ctx, store.Scope{Platform: true, UserID: id.UserID}, func(q *sqlc.Queries) error {
		return fn(q, id.UserID)
	})
}

func (s *PlatformService) platformTx(ctx context.Context, a authz.PlatformAction, fn func(q *sqlc.Queries, tx pgx.Tx, userID string) error) error {
	id, ok := auth.FromContext(ctx)
	if !ok {
		return errs.New(errs.CodeUnauthenticated, "authentication required")
	}
	if err := authz.CanPlatform(authz.Principal{UserID: id.UserID, SuperAdmin: id.IsSuperAdmin}, a); err != nil {
		return err
	}
	return s.store.WithScopeTx(ctx, store.Scope{Platform: true, UserID: id.UserID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		return fn(q, tx, id.UserID)
	})
}

func (s *PlatformService) settingsView(row sqlc.PlatformSetting) (*SystemSettings, error) {
	b, err := domain.ParseBranding(row.Branding)
	if err != nil {
		return nil, fmt.Errorf("parse platform branding: %w", err)
	}
	v, err := parseVerificationSettings(row.Verification)
	if err != nil {
		return nil, fmt.Errorf("parse platform verification settings: %w", err)
	}
	return &SystemSettings{
		Verification: v,
		Branding:     b, DefaultLocale: row.DefaultLocale, DefaultTimezone: row.DefaultTimezone,
		Deployment: s.deploy, UpdatedAt: row.UpdatedAt.Time.UTC(),
	}, nil
}

func (s *PlatformService) Settings(ctx context.Context) (*SystemSettings, error) {
	var out *SystemSettings
	err := s.platform(ctx, authz.PlatformManageSettings, func(q *sqlc.Queries, _ string) error {
		row, err := q.GetPlatformSettings(ctx)
		if err != nil {
			return err
		}
		out, err = s.settingsView(row)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("get system settings: %w", err)
	}
	return out, nil
}

type SystemSettingsUpdate struct {
	Verification    *VerificationSettings
	Branding        domain.Branding
	DefaultLocale   string
	DefaultTimezone string
}

func (s *PlatformService) UpdateSettings(ctx context.Context, in SystemSettingsUpdate) (*SystemSettings, error) {
	b, err := in.Branding.Normalize()
	if err != nil {
		return nil, invalidArgument("branding", err)
	}
	if err := domain.ValidateLocale(in.DefaultLocale); err != nil {
		return nil, invalidArgument("default_locale", err)
	}
	if err := domain.ValidateTimezone(in.DefaultTimezone); err != nil {
		return nil, invalidArgument("default_timezone", err)
	}
	var out *SystemSettings
	err = s.platformSession(ctx, authz.PlatformManageSettings, func(q *sqlc.Queries, _ string) error {
		for _, id := range b.AssetIDs() {
			_, err := q.GetPlatformBrandAssetMeta(ctx, id)
			if errors.Is(err, pgx.ErrNoRows) {
				return invalidArgument("logo_asset_id", fmt.Errorf("unknown platform brand asset %s", id))
			}
			if err != nil {
				return err
			}
		}
		var verification []byte
		if in.Verification != nil {
			if err := validateVerificationSettings(ctx, q, *in.Verification); err != nil {
				return err
			}
			verification, err = json.Marshal(in.Verification)
			if err != nil {
				return err
			}
		}
		row, err := q.UpdatePlatformSettings(ctx, sqlc.UpdatePlatformSettingsParams{
			Branding: b.JSON(), DefaultLocale: in.DefaultLocale, DefaultTimezone: in.DefaultTimezone, Verification: verification,
		})
		if err != nil {
			return err
		}
		params := brandingParams(b)
		if in.Verification != nil {
			params["verification"] = in.Verification
		}
		params["default_locale"], params["default_timezone"] = in.DefaultLocale, in.DefaultTimezone
		if err := s.audit.Record(ctx, q, audit.Entry{
			ActorRole: "super_admin", Action: "updateSystemSettings", ResourceType: "system_settings", ResourceID: "default", Params: params,
		}); err != nil {
			return err
		}
		out, err = s.settingsView(row)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("update system settings: %w", err)
	}
	return out, nil
}

func (s *PlatformService) UpdateRuntimeVerificationSettings(ctx context.Context, v *VerificationSettings) (*SystemSettings, error) {
	var out *SystemSettings
	err := s.platformSession(ctx, authz.PlatformManageSettings, func(q *sqlc.Queries, _ string) error {
		raw := []byte("{}")
		if v != nil {
			if err := validateVerificationSettings(ctx, q, *v); err != nil {
				return err
			}
			var err error
			raw, err = json.Marshal(v)
			if err != nil {
				return err
			}
		}
		row, err := q.SetRuntimeVerificationSettings(ctx, raw)
		if err != nil {
			return err
		}
		params := map[string]any{"configured": v != nil}
		if v != nil {
			params["verification"] = v
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			ActorRole: "super_admin", Action: "updateRuntimeVerificationSettings", ResourceType: "platform_settings", ResourceID: "runtime_verification", Params: params,
		}); err != nil {
			return err
		}
		out, err = s.settingsView(row)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("update runtime verification settings: %w", err)
	}
	return out, nil
}

func (s *PlatformService) PublicBranding(ctx context.Context) (domain.Branding, string, error) {
	row, err := s.store.Queries().GetPlatformSettings(ctx)
	if err != nil {
		return domain.Branding{}, "", fmt.Errorf("get platform branding: %w", err)
	}
	b, err := domain.ParseBranding(row.Branding)
	return b, row.DefaultLocale, err
}

func (s *PlatformService) CreateBrandAsset(ctx context.Context, contentType string, data []byte) (*BrandAsset, error) {
	if err := validateBrandImage(contentType, data); err != nil {
		return nil, invalidArgument("data", err)
	}
	var out *BrandAsset
	err := s.platform(ctx, authz.PlatformManageSettings, func(q *sqlc.Queries, userID string) error {
		var err error
		out, err = insertBrandAsset(ctx, q, s.audit, pgtype.Text{}, userID, contentType, data, "createPlatformBrandAsset")
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("create platform brand asset: %w", err)
	}
	return out, nil
}

type PlanUpdate struct {
	Name             *string
	DefaultQuotas    *domain.Quotas
	MaxProjects      *int32
	AllowSaaSSandbox *bool
	SelfService      *bool
	AllowRelay       *bool
}

func (s *PlatformService) UpdatePlan(ctx context.Context, planID string, in PlanUpdate) (PlanView, error) {
	arg := sqlc.UpdatePlanParams{ID: planID}
	changed := map[string]any{}
	if in.Name != nil {
		name, err := domain.NormalizeName(*in.Name)
		if err != nil {
			return PlanView{}, invalidArgument("name", err)
		}
		arg.Name, changed["name"] = text(name), name
	}
	if in.DefaultQuotas != nil {
		if err := in.DefaultQuotas.Validate(); err != nil {
			return PlanView{}, invalidArgument("default_quotas", err)
		}
		arg.DefaultQuotas, arg.ImageQuotas = in.DefaultQuotas.PlanColumns()
		changed["default_quotas"] = json.RawMessage(in.DefaultQuotas.JSON())
	}
	if in.MaxProjects != nil {
		if *in.MaxProjects < 0 {
			return PlanView{}, invalidArgument("max_projects", errors.New("max_projects must not be negative"))
		}
		arg.MaxProjects, changed["max_projects"] = pgtype.Int4{Int32: *in.MaxProjects, Valid: true}, *in.MaxProjects
	}
	if in.AllowSaaSSandbox != nil {
		arg.AllowSaasSandbox, changed["allow_saas_sandbox"] = pgtype.Bool{Bool: *in.AllowSaaSSandbox, Valid: true}, *in.AllowSaaSSandbox
	}
	if in.SelfService != nil {
		arg.SelfService, changed["self_service"] = pgtype.Bool{Bool: *in.SelfService, Valid: true}, *in.SelfService
	}
	if in.AllowRelay != nil {
		arg.AllowRelay, changed["allow_relay"] = pgtype.Bool{Bool: *in.AllowRelay, Valid: true}, *in.AllowRelay
	}
	var out sqlc.Plan
	err := s.platformSession(ctx, authz.PlatformManagePlans, func(q *sqlc.Queries, _ string) error {
		var err error
		out, err = q.UpdatePlan(ctx, arg)
		if err != nil {
			return notFoundOr(err, "plan")
		}
		return s.audit.Record(ctx, q, audit.Entry{
			ActorRole: "super_admin", Action: "updatePlan", ResourceType: "plan", ResourceID: planID, Params: changed,
		})
	})
	if err != nil {
		return PlanView{}, fmt.Errorf("update plan %s: %w", planID, err)
	}
	return newPlanView(out)
}

type PlatformProjectPage = Page[PlatformProjectView]

func (s *PlatformService) ListProjects(ctx context.Context, tenantID, status, query string, pageSize int, pageToken string) (*PlatformProjectPage, error) {
	afterAt, afterID, size, err := pageArgs(pageToken, pageSize)
	if err != nil {
		return nil, err
	}
	var page PlatformProjectPage
	err = s.platform(ctx, authz.PlatformListAll, func(q *sqlc.Queries, _ string) error {
		rows, err := q.ListPlatformProjects(ctx, sqlc.ListPlatformProjectsParams{
			TenantID: optText(tenantID), Status: optText(status), Q: optText(likeEscape(query)), AfterCreatedAt: afterAt, AfterID: afterID, PageLimit: pageLimit(size),
		})
		if err != nil {
			return err
		}
		page = buildPage(rows, size,
			func(r sqlc.ListPlatformProjectsRow) (time.Time, string) { return r.CreatedAt.Time, r.ID },
			newPlatformProjectView,
		)
		return s.audit.Record(ctx, q, audit.Entry{
			ActorRole: "super_admin", Action: "listPlatformProjects", ResourceType: "project",
			Params: map[string]any{"tenant_id": tenantID, "status": status, "q": query},
		})
	})
	if err != nil {
		return nil, fmt.Errorf("list platform projects: %w", err)
	}
	return &page, nil
}

type PlatformUser struct {
	ID           string
	Email        string
	Name         string
	Status       string
	IsSuperAdmin bool
	LastLoginAt  *time.Time
	CreatedAt    time.Time
	Memberships  []PlatformUserTenant
}

type PlatformUserTenant struct {
	ID   string `json:"id"`
	Slug string `json:"slug"`
	Role string `json:"role"`
}

type PlatformUserPage = Page[PlatformUser]

func (s *PlatformService) ListUsers(ctx context.Context, query, status string, isSuperAdmin *bool, pageSize int, pageToken string) (*PlatformUserPage, error) {
	afterAt, afterID, size, err := pageArgs(pageToken, pageSize)
	if err != nil {
		return nil, err
	}
	var page PlatformUserPage
	err = s.platform(ctx, authz.PlatformListAll, func(q *sqlc.Queries, _ string) error {
		rows, err := q.ListPlatformUsers(ctx, sqlc.ListPlatformUsersParams{
			Q: optText(likeEscape(query)), Status: optText(status), IsSuperAdmin: optBool(isSuperAdmin), AfterCreatedAt: afterAt, AfterID: afterID, PageLimit: pageLimit(size),
		})
		if err != nil {
			return err
		}
		if page, err = buildPageErr(rows, size,
			func(r sqlc.ListPlatformUsersRow) (time.Time, string) { return r.CreatedAt.Time, r.ID },
			newPlatformUser,
		); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			ActorRole: "super_admin", Action: "listPlatformUsers", ResourceType: "user",
			Params: map[string]any{"q": query, "status": status, "is_super_admin": isSuperAdmin},
		})
	})
	if err != nil {
		return nil, fmt.Errorf("list platform users: %w", err)
	}
	return &page, nil
}

type PlatformImageBuildFilter struct {
	Statuses        []string
	TenantID        string
	BuilderTargetID string
}

type PlatformImageBuildPage = Page[PlatformImageBuildView]

func (s *PlatformService) ListImageBuilds(ctx context.Context, f PlatformImageBuildFilter, pageSize int, pageToken string) (*PlatformImageBuildPage, error) {
	for _, st := range f.Statuses {
		if !domain.ValidBuildStatus(st) {
			return nil, errs.New(errs.CodeInvalidArgument, "invalid status").WithDetails(map[string]any{"field": "status"})
		}
	}
	beforeAt, beforeID, size, err := pageArgs(pageToken, pageSize)
	if err != nil {
		return nil, err
	}
	arg := sqlc.ListPlatformImageBuildsParams{
		TenantID: optText(f.TenantID), BuilderTargetID: optText(f.BuilderTargetID), BeforeCreatedAt: beforeAt, BeforeID: beforeID, PageLimit: pageLimit(size),
	}
	if len(f.Statuses) > 0 {
		arg.Statuses = f.Statuses
	}
	var page PlatformImageBuildPage
	err = s.platform(ctx, authz.PlatformListAll, func(q *sqlc.Queries, _ string) error {
		rows, err := q.ListPlatformImageBuilds(ctx, arg)
		if err != nil {
			return err
		}
		page = buildPage(rows, size,
			func(r sqlc.ListPlatformImageBuildsRow) (time.Time, string) { return r.CreatedAt.Time, r.ID },
			newPlatformImageBuildView,
		)
		return s.audit.Record(ctx, q, audit.Entry{
			ActorRole: "super_admin", Action: "listPlatformImageBuilds", ResourceType: "custom_image_build",
			Params: map[string]any{"status": f.Statuses, "tenant_id": f.TenantID, "builder_target_id": f.BuilderTargetID},
		})
	})
	if err != nil {
		return nil, fmt.Errorf("list platform image builds: %w", err)
	}
	return &page, nil
}

func (s *PlatformService) EnterTenantView(ctx context.Context) error {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return err
	}
	if err := authz.CanPlatform(p, authz.PlatformEnterTenantView); err != nil {
		return err
	}
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		return s.audit.Record(ctx, q, audit.Entry{
			ActorRole: "super_admin", Action: "enterTenantView", ResourceType: "tenant", ResourceID: sc.TenantID,
		})
	})
	if err != nil {
		return fmt.Errorf("enter tenant view %s: %w", sc.TenantID, err)
	}
	return nil
}

func likeEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(strings.TrimSpace(s))
}
