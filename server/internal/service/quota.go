package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// scopeLimits 是一次配额检查使用的三级配额。
type scopeLimits struct {
	tenant, project, member domain.Limits
}

// loadLimits 读取租户上限（套餐 + 超级管理员覆盖）、项目配额与成员的生效配额。
func loadLimits(ctx context.Context, q *sqlc.Queries, project sqlc.Project, ownerID string) (scopeLimits, error) {
	view, err := loadView(ctx, q, project.TenantID)
	if err != nil {
		return scopeLimits{}, err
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

// memberLimits 返回成员的生效配额：套餐默认值 < 租户管理员设置的成员默认值 < 该成员的单独配额。
func memberLimits(ctx context.Context, q *sqlc.Queries, view *TenantView, userID string) (domain.Limits, error) {
	defaults, err := domain.ParseLimits(view.Tenant.MemberQuotaDefaults)
	if err != nil {
		return domain.Limits{}, fmt.Errorf("tenant %s member defaults: %w", view.Tenant.ID, err)
	}
	raw, err := q.GetMembershipQuota(ctx, sqlc.GetMembershipQuotaParams{TenantID: view.Tenant.ID, UserID: userID})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return domain.Limits{}, err
	}
	own, err := domain.ParseLimits(raw)
	if err != nil {
		return domain.Limits{}, fmt.Errorf("member %s quota: %w", userID, err)
	}
	return domain.EffectiveMemberLimits(view.Quotas, defaults, own), nil
}

// instanceUsage 读取三级用量；projectID / ownerID 为空时对应一级的用量为零。
func instanceUsage(ctx context.Context, q *sqlc.Queries, tenantID, projectID, ownerID string) (domain.InstanceUsage, error) {
	u, err := q.InstanceUsage(ctx, sqlc.InstanceUsageParams{
		TenantID: tenantID, ProjectID: projectID, OwnerID: ownerID,
		CountedStates: domain.CountedStates(), RunningStates: domain.RunningStates(),
	})
	if err != nil {
		return domain.InstanceUsage{}, err
	}
	// 快照占用的存储计入同一项存储配额（需求文档 §5.3.7）。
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

// QuotaService 管理三级配额（需求文档 §6.6、§10.2.8；M1b 任务 G3）。租户上限只由超级管理员通过套餐与覆盖修改
// （PUT /tenants/{tenant}/plan）；租户管理员维护成员默认配额、项目配额与单个成员的配额。
type QuotaService struct {
	store Store
	audit *audit.Recorder
}

// NewQuotaService 创建 QuotaService。
func NewQuotaService(s Store, rec *audit.Recorder) *QuotaService {
	return &QuotaService{store: s, audit: rec}
}

// ScopeQuota 是一级的配额与当前用量。
type ScopeQuota struct {
	Limits domain.Limits
	Usage  domain.ScopeUsage
}

// TenantQuota 是租户的配额概览。
type TenantQuota struct {
	Tenant ScopeQuota
	// MemberDefaults 是成员的默认配额（套餐默认值叠加租户管理员的设置）；AdminMemberDefaults 是租户管理员设置的部分。
	MemberDefaults      domain.Limits
	AdminMemberDefaults domain.Limits
}

// MemberQuota 是成员的配额：单独设置的部分与生效值。
type MemberQuota struct {
	Override  domain.Limits
	Effective domain.Limits
	Usage     domain.ScopeUsage
}

func (s *QuotaService) tenantScope(ctx context.Context, action authz.TenantAction, fn func(q *sqlc.Queries, tenantID string, p authz.Principal) error) error {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return err
	}
	if err := authz.CanTenant(p, action); err != nil {
		return err
	}
	if err := s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		return fn(q, sc.TenantID, p)
	}); err != nil {
		return fmt.Errorf("quota: %w", err)
	}
	return nil
}

// Tenant 返回租户的配额概览（租户管理员）。
func (s *QuotaService) Tenant(ctx context.Context) (*TenantQuota, error) {
	var out *TenantQuota
	err := s.tenantScope(ctx, authz.QuotaManage, func(q *sqlc.Queries, tenantID string, _ authz.Principal) error {
		view, err := loadView(ctx, q, tenantID)
		if err != nil {
			return err
		}
		admin, err := domain.ParseLimits(view.Tenant.MemberQuotaDefaults)
		if err != nil {
			return err
		}
		u, err := instanceUsage(ctx, q, tenantID, "", "")
		if err != nil {
			return err
		}
		out = &TenantQuota{
			Tenant:              ScopeQuota{Limits: view.Quotas.TenantLimits(), Usage: u.Tenant},
			MemberDefaults:      view.Quotas.MemberDefaults().Overlay(admin),
			AdminMemberDefaults: admin,
		}
		return nil
	})
	return out, err
}

// SetMemberDefaults 整体替换租户管理员设置的成员默认配额（未设置的项沿用套餐默认值）。
func (s *QuotaService) SetMemberDefaults(ctx context.Context, l domain.Limits) (*TenantQuota, error) {
	if err := l.Validate(); err != nil {
		return nil, invalidArgument("limits", err)
	}
	err := s.tenantScope(ctx, authz.QuotaManage, func(q *sqlc.Queries, tenantID string, _ authz.Principal) error {
		if err := q.SetMemberQuotaDefaults(ctx, sqlc.SetMemberQuotaDefaultsParams{ID: tenantID, MemberQuotaDefaults: l.JSON()}); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "setMemberQuotaDefaults", ResourceType: "tenant", ResourceID: tenantID, Params: limitsParams(l),
		})
	})
	if err != nil {
		return nil, err
	}
	return s.Tenant(ctx)
}

// Project 返回项目的配额与用量（项目成员可以查看，租户管理员管理）。
func (s *QuotaService) Project(ctx context.Context, projectID string) (*ScopeQuota, error) {
	var out *ScopeQuota
	err := s.tenantScope(ctx, authz.TenantRead, func(q *sqlc.Queries, tenantID string, p authz.Principal) error {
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
		out = &ScopeQuota{Limits: l, Usage: u.Project}
		return nil
	})
	return out, err
}

// SetProject 整体替换项目配额（租户管理员）。项目配额之和可以超过租户上限，实际以租户上限为准（需求文档 §6.6）。
func (s *QuotaService) SetProject(ctx context.Context, projectID string, l domain.Limits) (*ScopeQuota, error) {
	if err := l.Validate(); err != nil {
		return nil, invalidArgument("limits", err)
	}
	err := s.tenantScope(ctx, authz.QuotaManage, func(q *sqlc.Queries, tenantID string, _ authz.Principal) error {
		n, err := q.SetProjectQuota(ctx, sqlc.SetProjectQuotaParams{TenantID: tenantID, ID: projectID, QuotaOverrides: l.JSON()})
		if err != nil {
			return err
		}
		if n == 0 {
			return errs.NotFound("project")
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "setProjectQuota", ResourceType: "project", ResourceID: projectID, Params: limitsParams(l),
		})
	})
	if err != nil {
		return nil, err
	}
	return s.Project(ctx, projectID)
}

// Member 返回成员的配额（租户管理员，或成员本人）。
func (s *QuotaService) Member(ctx context.Context, userID string) (*MemberQuota, error) {
	var out *MemberQuota
	err := s.tenantScope(ctx, authz.TenantRead, func(q *sqlc.Queries, tenantID string, p authz.Principal) error {
		if p.UserID != userID && authz.CanTenant(p, authz.QuotaManage) != nil {
			return errs.New(errs.CodePermissionDenied, "permission denied").WithDetails(map[string]any{"action": string(authz.QuotaManage)})
		}
		raw, err := q.GetMembershipQuota(ctx, sqlc.GetMembershipQuotaParams{TenantID: tenantID, UserID: userID})
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("member")
		}
		if err != nil {
			return err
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
	return out, err
}

// SetMember 整体替换单个成员的配额（租户管理员）；未设置的项使用成员默认配额。
func (s *QuotaService) SetMember(ctx context.Context, userID string, l domain.Limits) (*MemberQuota, error) {
	if err := l.Validate(); err != nil {
		return nil, invalidArgument("limits", err)
	}
	err := s.tenantScope(ctx, authz.QuotaManage, func(q *sqlc.Queries, tenantID string, _ authz.Principal) error {
		n, err := q.SetMembershipQuota(ctx, sqlc.SetMembershipQuotaParams{TenantID: tenantID, UserID: userID, QuotaOverrides: l.JSON()})
		if err != nil {
			return err
		}
		if n == 0 {
			return errs.NotFound("member")
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "setMemberQuota", ResourceType: "user", ResourceID: userID, Params: limitsParams(l),
		})
	})
	if err != nil {
		return nil, err
	}
	return s.Member(ctx, userID)
}

func limitsParams(l domain.Limits) map[string]any {
	out := map[string]any{}
	for k, v := range map[string]*int64{
		"instances": l.Instances, "running_instances": l.RunningInstances, "cpu_cores": l.CPUCores,
		"memory_gib": l.MemoryGiB, "storage_gib": l.StorageGiB,
	} {
		if v != nil {
			out[k] = *v
		}
	}
	return out
}
