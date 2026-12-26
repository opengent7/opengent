package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type scopeLimits struct {
	tenant, project, member domain.Limits
}

func loadLimits(ctx context.Context, q *sqlc.Queries, project sqlc.Project, ownerID string) (scopeLimits, error) {
	view, err := loadView(ctx, q, project.TenantID)
	if err != nil {
		return scopeLimits{}, err
	}
	project, err = q.GetProject(ctx, sqlc.GetProjectParams{TenantID: project.TenantID, ID: project.ID})
	if err != nil {
		return scopeLimits{}, notFoundOr(err, "project")
	}
	projectLimits, err := domain.ParseLimits(project.QuotaOverrides)
	if err != nil {
		return scopeLimits{}, fmt.Errorf("project %s quota: %w", project.ID, err)
	}
	member, err := memberLimits(ctx, q, view, ownerID)
	if err != nil {
		return scopeLimits{}, err
	}
	return scopeLimits{tenant: view.Quotas.TenantLimits(), project: projectLimits, member: member}, nil
}

func memberLimits(ctx context.Context, q *sqlc.Queries, view *TenantView, userID string) (domain.Limits, error) {
	defaults, err := domain.ParseLimits(view.row.MemberQuotaDefaults)
	if err != nil {
		return domain.Limits{}, fmt.Errorf("tenant %s member defaults: %w", view.ID, err)
	}
	raw, err := q.GetMembershipQuota(ctx, sqlc.GetMembershipQuotaParams{TenantID: view.ID, UserID: userID})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return domain.Limits{}, err
	}
	own, err := domain.ParseLimits(raw)
	if err != nil {
		return domain.Limits{}, fmt.Errorf("member %s quota: %w", userID, err)
	}
	return domain.EffectiveMemberLimits(view.Quotas, defaults, own), nil
}

func instanceUsage(ctx context.Context, q *sqlc.Queries, tenantID, projectID, ownerID string) (domain.InstanceUsage, error) {
	u, err := q.InstanceUsage(ctx, sqlc.InstanceUsageParams{
		TenantID: tenantID, ProjectID: projectID, OwnerID: ownerID,
		CountedStates: QuotaCountedStates(), RunningStates: domain.RunningStates(),
	})
	if err != nil {
		return domain.InstanceUsage{}, err
	}
	snap, err := q.SnapshotUsage(ctx, sqlc.SnapshotUsageParams{TenantID: tenantID, ProjectID: projectID, OwnerID: ownerID})
	if err != nil {
		return domain.InstanceUsage{}, err
	}
	return domain.InstanceUsage{
		Tenant: domain.ScopeUsage{
			Instances: u.TenantInstances, Running: u.TenantRunning, CPUMillis: u.TenantCpuMillis,
			MemoryBytes: u.TenantMemoryBytes, DiskBytes: u.TenantDiskBytes + snap.TenantBytes,
		},
		Project: domain.ScopeUsage{
			Instances: u.ProjectInstances, Running: u.ProjectRunning, CPUMillis: u.ProjectCpuMillis,
			MemoryBytes: u.ProjectMemoryBytes, DiskBytes: u.ProjectDiskBytes + snap.ProjectBytes,
		},
		Member: domain.ScopeUsage{
			Instances: u.MemberInstances, Running: u.MemberRunning, CPUMillis: u.MemberCpuMillis,
			MemoryBytes: u.MemberMemoryBytes, DiskBytes: u.MemberDiskBytes + snap.MemberBytes,
		},
	}, nil
}

type QuotaService struct {
	store Store
	audit *audit.Recorder
	clock clock.Clock
}

func NewQuotaService(s Store, rec *audit.Recorder) *QuotaService {
	return &QuotaService{store: s, audit: rec, clock: clock.Real{}}
}

func (s *QuotaService) SetClock(c clock.Clock) { s.clock = c }

type ScopeQuota struct {
	Limits       domain.Limits
	Usage        domain.ScopeUsage
	CustomImages int64
}

type TenantQuota struct {
	Tenant              ScopeQuota
	MemberDefaults      domain.Limits
	AdminMemberDefaults domain.Limits
	Images              TenantImageQuota
}

type TenantImageQuota struct {
	CustomImages      int64
	CustomImagesLimit *int64
	StorageBytes      int64
	StorageLimitGiB   *int64
	BuildSeconds      int64
	BuildMinutesLimit *int64
	BuildPeriodStart  time.Time
}

type MemberQuota struct {
	Override  domain.Limits
	Effective domain.Limits
	Usage     domain.ScopeUsage
}

func QuotaCountedStates() []string {
	states := domain.CountedStates()
	return append(states, string(domain.StateDeleting))
}

func (s *QuotaService) tenantScope(ctx context.Context, action authz.TenantAction, fn func(q *sqlc.Queries, tenantID string, p authz.Principal) error) error {
	sc, p, err := tenantAuth(ctx, action)
	if err != nil {
		return err
	}
	if err := s.store.WithScope(ctx, sc, func(q *sqlc.Queries) error {
		return fn(q, sc.TenantID, p)
	}); err != nil {
		return fmt.Errorf("quota: %w", err)
	}
	return nil
}

func lockQuotaUpdate(ctx context.Context, q *sqlc.Queries, tenantID string, desired domain.Limits, read func() ([]byte, error)) error {
	before, err := read()
	if err != nil {
		return err
	}
	if err := q.LockTenantInstances(ctx, tenantID); err != nil {
		return err
	}
	current, err := read()
	if err != nil {
		return err
	}
	if bytes.Equal(before, current) {
		return nil
	}
	limits, err := domain.ParseLimits(current)
	if err != nil {
		return err
	}
	if !bytes.Equal(limits.JSON(), desired.JSON()) {
		return errs.New(errs.CodeConflict, "quota changed during update, refresh and retry")
	}
	return nil
}

func (s *QuotaService) Tenant(ctx context.Context) (*TenantQuota, error) {
	sc, _, err := tenantAuth(ctx, authz.QuotaManage)
	if err != nil {
		return nil, err
	}
	sc.ReadOnly = true
	sc.RepeatableRead = true

	monthStart := domain.QuotaMonthStart(s.clock.Now())
	countedStates := QuotaCountedStates()
	runningStates := domain.RunningStates()

	var (
		view         *TenantView
		admin        domain.Limits
		instUsage    sqlc.InstanceUsageRow
		snapUsage    sqlc.SnapshotUsageRow
		customImages int64
		storageBytes int64
		buildSeconds int64
	)
	if err := withScopeReadBatch(ctx, s.store, sc,
		func(q *sqlc.Queries) error {
			row, err := q.GetTenantWithPlan(ctx, sc.TenantID)
			if err != nil {
				return fmt.Errorf("load tenant %s: %w", sc.TenantID, err)
			}
			view, err = newTenantView(row.Tenant, row.Plan)
			if err != nil {
				return err
			}
			admin, err = domain.ParseLimits(view.row.MemberQuotaDefaults)
			return err
		},
		func(q *sqlc.Queries) error {
			var err error
			instUsage, err = q.InstanceUsage(ctx, sqlc.InstanceUsageParams{
				TenantID: sc.TenantID, ProjectID: "", OwnerID: "",
				CountedStates: countedStates, RunningStates: runningStates,
			})
			return err
		},
		func(q *sqlc.Queries) error {
			var err error
			snapUsage, err = q.SnapshotUsage(ctx, sqlc.SnapshotUsageParams{
				TenantID: sc.TenantID, ProjectID: "", OwnerID: "",
			})
			return err
		},
		func(q *sqlc.Queries) error {
			var err error
			customImages, err = q.CountCustomImages(ctx, sc.TenantID)
			return err
		},
		func(q *sqlc.Queries) error {
			var err error
			storageBytes, err = q.TenantImageStorageBytes(ctx, sc.TenantID)
			return err
		},
		func(q *sqlc.Queries) error {
			var err error
			buildSeconds, err = q.TenantImageBuildSeconds(ctx, sqlc.TenantImageBuildSecondsParams{
				TenantID: sc.TenantID, Since: ts(monthStart),
			})
			return err
		},
	); err != nil {
		return nil, fmt.Errorf("quota: %w", err)
	}

	images := TenantImageQuota{
		CustomImages:      customImages,
		CustomImagesLimit: view.Quotas.CustomImages,
		StorageBytes:      storageBytes,
		StorageLimitGiB:   view.Quotas.ImageStorageGiB,
		BuildSeconds:      buildSeconds,
		BuildMinutesLimit: view.Quotas.ImageBuildMinutes,
		BuildPeriodStart:  monthStart,
	}
	usage := domain.ScopeUsage{
		Instances:   instUsage.TenantInstances,
		Running:     instUsage.TenantRunning,
		CPUMillis:   instUsage.TenantCpuMillis,
		MemoryBytes: instUsage.TenantMemoryBytes,
		DiskBytes:   instUsage.TenantDiskBytes + snapUsage.TenantBytes,
	}
	return &TenantQuota{
		Tenant:              ScopeQuota{Limits: view.Quotas.TenantLimits(), Usage: usage, CustomImages: images.CustomImages},
		MemberDefaults:      view.Quotas.MemberDefaults().Overlay(admin),
		AdminMemberDefaults: admin,
		Images:              images,
	}, nil
}

func (s *QuotaService) tenantQuota(ctx context.Context, update *domain.Limits) (*TenantQuota, error) {
	var out *TenantQuota
	err := s.tenantScope(ctx, authz.QuotaManage, func(q *sqlc.Queries, tenantID string, _ authz.Principal) error {
		if update != nil {
			if err := lockQuotaUpdate(ctx, q, tenantID, *update, func() ([]byte, error) {
				row, err := q.GetTenant(ctx, tenantID)
				if err != nil {
					return nil, notFoundOr(err, "tenant")
				}
				return row.MemberQuotaDefaults, nil
			}); err != nil {
				return err
			}
			if err := q.SetMemberQuotaDefaults(ctx, sqlc.SetMemberQuotaDefaultsParams{ID: tenantID, MemberQuotaDefaults: update.JSON()}); err != nil {
				return err
			}
			if err := s.audit.Record(ctx, q, audit.Entry{
				Action: "setMemberQuotaDefaults", ResourceType: "tenant", ResourceID: tenantID, Params: limitsParams(*update),
			}); err != nil {
				return err
			}
		}
		view, err := loadView(ctx, q, tenantID)
		if err != nil {
			return err
		}
		admin, err := domain.ParseLimits(view.row.MemberQuotaDefaults)
		if err != nil {
			return err
		}
		u, err := instanceUsage(ctx, q, tenantID, "", "")
		if err != nil {
			return err
		}
		images, err := s.tenantImageQuota(ctx, q, tenantID, view.Quotas)
		if err != nil {
			return err
		}
		out = &TenantQuota{
			Tenant:              ScopeQuota{Limits: view.Quotas.TenantLimits(), Usage: u.Tenant, CustomImages: images.CustomImages},
			MemberDefaults:      view.Quotas.MemberDefaults().Overlay(admin),
			AdminMemberDefaults: admin,
			Images:              images,
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (s *QuotaService) tenantImageQuota(ctx context.Context, q *sqlc.Queries, tenantID string, quotas domain.Quotas) (TenantImageQuota, error) {
	out := TenantImageQuota{
		CustomImagesLimit: quotas.CustomImages, StorageLimitGiB: quotas.ImageStorageGiB, BuildMinutesLimit: quotas.ImageBuildMinutes,
		BuildPeriodStart: domain.QuotaMonthStart(s.clock.Now()),
	}
	var err error
	if out.CustomImages, err = q.CountCustomImages(ctx, tenantID); err != nil {
		return out, err
	}
	if out.StorageBytes, err = q.TenantImageStorageBytes(ctx, tenantID); err != nil {
		return out, err
	}
	out.BuildSeconds, err = q.TenantImageBuildSeconds(ctx, sqlc.TenantImageBuildSecondsParams{TenantID: tenantID, Since: ts(out.BuildPeriodStart)})
	return out, err
}

func (s *QuotaService) SetMemberDefaults(ctx context.Context, l domain.Limits) (*TenantQuota, error) {
	if err := l.ValidateMember(); err != nil {
		return nil, invalidArgument("limits", err)
	}
	return s.tenantQuota(ctx, &l)
}

func (s *QuotaService) Project(ctx context.Context, projectID string) (*ScopeQuota, error) {
	sc, p, err := tenantAuth(ctx, authz.TenantRead)
	if err != nil {
		return nil, err
	}
	sc.ReadOnly = true
	sc.RepeatableRead = true

	countedStates := QuotaCountedStates()
	runningStates := domain.RunningStates()

	var out *ScopeQuota
	if err := s.store.WithScopeTx(ctx, sc, func(q *sqlc.Queries, tx pgx.Tx) error {
		var (
			project sqlc.Project
			role    string
		)
		if err := store.Batch(ctx, tx, q,
			func(bq *sqlc.Queries) error {
				row, err := bq.GetProject(ctx, sqlc.GetProjectParams{TenantID: sc.TenantID, ID: projectID})
				if err != nil {
					return notFoundOr(err, "project")
				}
				project = row
				return nil
			},
			func(bq *sqlc.Queries) error {
				r, err := bq.GetProjectMemberRole(ctx, sqlc.GetProjectMemberRoleParams{
					TenantID: sc.TenantID, ProjectID: projectID, UserID: p.UserID,
				})
				if err != nil {
					if errors.Is(err, pgx.ErrNoRows) {
						role = ""
						return nil
					}
					return err
				}
				role = r
				return nil
			},
		); err != nil {
			return err
		}
		if err := authz.CanProject(p, role, authz.ProjectRead); err != nil {
			return err
		}
		limits, err := domain.ParseLimits(project.QuotaOverrides)
		if err != nil {
			return err
		}

		var (
			instUsage sqlc.InstanceUsageRow
			snapUsage sqlc.SnapshotUsageRow
			images    int64
		)
		if err := store.Batch(ctx, tx, q,
			func(bq *sqlc.Queries) error {
				var err error
				instUsage, err = bq.InstanceUsage(ctx, sqlc.InstanceUsageParams{
					TenantID: sc.TenantID, ProjectID: projectID, OwnerID: "",
					CountedStates: countedStates, RunningStates: runningStates,
				})
				return err
			},
			func(bq *sqlc.Queries) error {
				var err error
				snapUsage, err = bq.SnapshotUsage(ctx, sqlc.SnapshotUsageParams{
					TenantID: sc.TenantID, ProjectID: projectID, OwnerID: "",
				})
				return err
			},
			func(bq *sqlc.Queries) error {
				var err error
				images, err = bq.CountProjectCustomImages(ctx, sqlc.CountProjectCustomImagesParams{
					TenantID: sc.TenantID, ProjectID: projectID,
				})
				return err
			},
		); err != nil {
			return err
		}

		out = &ScopeQuota{
			Limits: limits,
			Usage: domain.ScopeUsage{
				Instances:   instUsage.ProjectInstances,
				Running:     instUsage.ProjectRunning,
				CPUMillis:   instUsage.ProjectCpuMillis,
				MemoryBytes: instUsage.ProjectMemoryBytes,
				DiskBytes:   instUsage.ProjectDiskBytes + snapUsage.ProjectBytes,
			},
			CustomImages: images,
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("quota: %w", err)
	}
	return out, nil
}

func (s *QuotaService) projectQuota(ctx context.Context, projectID string, update *domain.Limits) (*ScopeQuota, error) {
	var out *ScopeQuota
	action := authz.TenantRead
	if update != nil {
		action = authz.QuotaManage
	}
	err := s.tenantScope(ctx, action, func(q *sqlc.Queries, tenantID string, p authz.Principal) error {
		if update != nil {
			if err := lockQuotaUpdate(ctx, q, tenantID, *update, func() ([]byte, error) {
				row, err := q.GetProject(ctx, sqlc.GetProjectParams{TenantID: tenantID, ID: projectID})
				if err != nil {
					return nil, notFoundOr(err, "project")
				}
				return row.QuotaOverrides, nil
			}); err != nil {
				return err
			}
			n, err := q.SetProjectQuota(ctx, sqlc.SetProjectQuotaParams{TenantID: tenantID, ID: projectID, QuotaOverrides: update.JSON()})
			if err != nil {
				return err
			}
			if n == 0 {
				return errs.NotFound("project")
			}
			if err := s.audit.Record(ctx, q, audit.Entry{
				Action: "setProjectQuota", ResourceType: "project", ResourceID: projectID, Params: limitsParams(*update),
			}); err != nil {
				return err
			}
		}
		if err := projectVisible(ctx, q, tenantID, projectID, p); err != nil {
			return err
		}
		project, err := q.GetProject(ctx, sqlc.GetProjectParams{TenantID: tenantID, ID: projectID})
		if err != nil {
			return err
		}
		l, err := domain.ParseLimits(project.QuotaOverrides)
		if err != nil {
			return err
		}
		u, err := instanceUsage(ctx, q, tenantID, projectID, "")
		if err != nil {
			return err
		}
		images, err := q.CountProjectCustomImages(ctx, sqlc.CountProjectCustomImagesParams{TenantID: tenantID, ProjectID: projectID})
		if err != nil {
			return err
		}
		out = &ScopeQuota{Limits: l, Usage: u.Project, CustomImages: images}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (s *QuotaService) SetProject(ctx context.Context, projectID string, l domain.Limits) (*ScopeQuota, error) {
	if err := l.Validate(); err != nil {
		return nil, invalidArgument("limits", err)
	}
	return s.projectQuota(ctx, projectID, &l)
}

func (s *QuotaService) Member(ctx context.Context, userID string) (*MemberQuota, error) {
	sc, p, err := tenantAuth(ctx, authz.TenantRead)
	if err != nil {
		return nil, err
	}
	if p.UserID != userID && authz.CanTenant(p, authz.QuotaManage) != nil {
		return nil, errs.New(errs.CodePermissionDenied, "permission denied").WithDetails(map[string]any{"action": string(authz.QuotaManage)})
	}
	sc.ReadOnly = true
	sc.RepeatableRead = true

	countedStates := QuotaCountedStates()
	runningStates := domain.RunningStates()

	var (
		own       domain.Limits
		view      *TenantView
		defaults  domain.Limits
		instUsage sqlc.InstanceUsageRow
		snapUsage sqlc.SnapshotUsageRow
	)
	if err := withScopeReadBatch(ctx, s.store, sc,
		func(q *sqlc.Queries) error {
			raw, err := q.GetMembershipQuota(ctx, sqlc.GetMembershipQuotaParams{TenantID: sc.TenantID, UserID: userID})
			if err != nil {
				return notFoundOr(err, "member")
			}
			own, err = domain.ParseLimits(raw)
			return err
		},
		func(q *sqlc.Queries) error {
			row, err := q.GetTenantWithPlan(ctx, sc.TenantID)
			if err != nil {
				return fmt.Errorf("load tenant %s: %w", sc.TenantID, err)
			}
			view, err = newTenantView(row.Tenant, row.Plan)
			if err != nil {
				return err
			}
			defaults, err = domain.ParseLimits(view.row.MemberQuotaDefaults)
			if err != nil {
				return fmt.Errorf("tenant %s member defaults: %w", view.ID, err)
			}
			return nil
		},
		func(q *sqlc.Queries) error {
			var err error
			instUsage, err = q.InstanceUsage(ctx, sqlc.InstanceUsageParams{
				TenantID: sc.TenantID, ProjectID: "", OwnerID: userID,
				CountedStates: countedStates, RunningStates: runningStates,
			})
			return err
		},
		func(q *sqlc.Queries) error {
			var err error
			snapUsage, err = q.SnapshotUsage(ctx, sqlc.SnapshotUsageParams{
				TenantID: sc.TenantID, ProjectID: "", OwnerID: userID,
			})
			return err
		},
	); err != nil {
		return nil, fmt.Errorf("quota: %w", err)
	}

	effective := domain.EffectiveMemberLimits(view.Quotas, defaults, own)
	usage := domain.ScopeUsage{
		Instances:   instUsage.MemberInstances,
		Running:     instUsage.MemberRunning,
		CPUMillis:   instUsage.MemberCpuMillis,
		MemoryBytes: instUsage.MemberMemoryBytes,
		DiskBytes:   instUsage.MemberDiskBytes + snapUsage.MemberBytes,
	}
	return &MemberQuota{Override: own, Effective: effective, Usage: usage}, nil
}

func (s *QuotaService) memberQuota(ctx context.Context, userID string, update *domain.Limits) (*MemberQuota, error) {
	var out *MemberQuota
	action := authz.TenantRead
	if update != nil {
		action = authz.QuotaManage
	}
	err := s.tenantScope(ctx, action, func(q *sqlc.Queries, tenantID string, p authz.Principal) error {
		if update != nil {
			if err := lockQuotaUpdate(ctx, q, tenantID, *update, func() ([]byte, error) {
				row, err := q.GetMembershipQuota(ctx, sqlc.GetMembershipQuotaParams{TenantID: tenantID, UserID: userID})
				if err != nil {
					return nil, notFoundOr(err, "member")
				}
				return row, nil
			}); err != nil {
				return err
			}
			n, err := q.SetMembershipQuota(ctx, sqlc.SetMembershipQuotaParams{TenantID: tenantID, UserID: userID, QuotaOverrides: update.JSON()})
			if err != nil {
				return err
			}
			if n == 0 {
				return errs.NotFound("member")
			}
			if err := s.audit.Record(ctx, q, audit.Entry{
				Action: "setMemberQuota", ResourceType: "user", ResourceID: userID, Params: limitsParams(*update),
			}); err != nil {
				return err
			}
		}
		if p.UserID != userID && authz.CanTenant(p, authz.QuotaManage) != nil {
			return errs.New(errs.CodePermissionDenied, "permission denied").WithDetails(map[string]any{"action": string(authz.QuotaManage)})
		}
		raw, err := q.GetMembershipQuota(ctx, sqlc.GetMembershipQuotaParams{TenantID: tenantID, UserID: userID})
		if err != nil {
			return notFoundOr(err, "member")
		}
		own, err := domain.ParseLimits(raw)
		if err != nil {
			return err
		}
		view, err := loadView(ctx, q, tenantID)
		if err != nil {
			return err
		}
		effective, err := memberLimits(ctx, q, view, userID)
		if err != nil {
			return err
		}
		u, err := instanceUsage(ctx, q, tenantID, "", userID)
		if err != nil {
			return err
		}
		out = &MemberQuota{Override: own, Effective: effective, Usage: u.Member}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (s *QuotaService) SetMember(ctx context.Context, userID string, l domain.Limits) (*MemberQuota, error) {
	if err := l.ValidateMember(); err != nil {
		return nil, invalidArgument("limits", err)
	}
	return s.memberQuota(ctx, userID, &l)
}

func limitsParams(l domain.Limits) map[string]any {
	out := map[string]any{}
	for k, v := range map[string]*int64{
		"instances": l.Instances, "running_instances": l.RunningInstances, "cpu_cores": l.CPUCores,
		"memory_gib": l.MemoryGiB, "storage_gib": l.StorageGiB, "custom_images": l.CustomImages,
	} {
		if v != nil {
			out[k] = *v
		}
	}
	return out
}
