package service

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// InstanceClassService 管理租户的实例规格（需求文档 §6.6、§10.2.6；M1b 任务 G1）。
type InstanceClassService struct {
	store Store
	audit *audit.Recorder
}

// NewInstanceClassService 创建 InstanceClassService。
func NewInstanceClassService(s Store, rec *audit.Recorder) *InstanceClassService {
	return &InstanceClassService{store: s, audit: rec}
}

// seedInstanceClasses 为租户写入默认规格（新租户初始化，或已有租户第一次读取规格时补齐）。幂等，可并发调用。
func seedInstanceClasses(ctx context.Context, q *sqlc.Queries, tenantID string) error {
	n, err := q.CountInstanceClasses(ctx, tenantID)
	if err != nil || n > 0 {
		return err
	}
	for _, c := range domain.DefaultInstanceClasses() {
		if err := q.SeedInstanceClass(ctx, sqlc.SeedInstanceClassParams{
			ID: ids.New(ids.InstanceClass), TenantID: tenantID, Key: c.Key, Name: c.Name,
			CpuMillis: c.CPUMillis, MemoryBytes: c.MemoryBytes, DiskBytes: c.DiskBytes, IsDefault: c.Default,
		}); err != nil {
			return err
		}
	}
	return nil
}

// resolveInstanceClass 返回项目中可用的规格：key 为空时为租户默认规格；规格不存在或未对该项目开放时 INVALID_ARGUMENT。
func resolveInstanceClass(ctx context.Context, q *sqlc.Queries, tenantID, projectID, key string) (sqlc.InstanceClass, error) {
	if err := seedInstanceClasses(ctx, q, tenantID); err != nil {
		return sqlc.InstanceClass{}, err
	}
	var (
		c   sqlc.InstanceClass
		err error
	)
	if key == "" {
		c, err = q.GetDefaultInstanceClass(ctx, tenantID)
	} else {
		c, err = q.GetInstanceClassByKey(ctx, sqlc.GetInstanceClassByKeyParams{TenantID: tenantID, Key: key})
	}
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && len(c.AllowedProjectIds) > 0 && !slices.Contains(c.AllowedProjectIds, projectID)) {
		return c, invalidArgument("instance_class", domain.ErrUnknownInstanceClass)
	}
	return c, err
}

func classResources(c sqlc.InstanceClass) domain.InstanceClass {
	return domain.InstanceClass{Key: c.Key, CPUMillis: c.CpuMillis, MemoryBytes: c.MemoryBytes, DiskBytes: c.DiskBytes}
}

// List 返回租户的实例规格；projectID 非空时只返回该项目可用的规格（调用者须能看到该项目）。
// 租户管理员可以看到全部规格；其他成员必须指定项目。
func (s *InstanceClassService) List(ctx context.Context, projectID string) ([]sqlc.InstanceClass, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	if err := authz.CanTenant(p, authz.TenantRead); err != nil {
		return nil, err
	}
	var out []sqlc.InstanceClass
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		if err := seedInstanceClasses(ctx, q, sc.TenantID); err != nil {
			return err
		}
		if projectID == "" {
			if authz.CanTenant(p, authz.InstanceClassManage) != nil {
				return invalidArgument("project_id", errors.New("project_id is required"))
			}
			out, err = q.ListInstanceClasses(ctx, sc.TenantID)
			return err
		}
		if err := projectVisible(ctx, q, sc.TenantID, projectID, p); err != nil {
			return err
		}
		out, err = q.ListInstanceClassesForProject(ctx, sqlc.ListInstanceClassesForProjectParams{TenantID: sc.TenantID, ProjectID: projectID})
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("list instance classes: %w", err)
	}
	return out, nil
}

// InstanceClassInput 是新建或修改规格的参数。
type InstanceClassInput struct {
	Key                string
	Name               string
	CPUMillis          int64
	MemoryBytes        int64
	DiskBytes          int64
	SandboxLevel       string
	AllowedTargetTypes []string
	AllowedProjectIDs  []string
	Default            bool
	// AllowMemberSSHTargets 允许本规格的实例放到所有者自托管的 SSH 机器上，不受 AllowedTargetTypes 限制（第 382 项）。
	AllowMemberSSHTargets bool
}

func (in *InstanceClassInput) normalize() error {
	name, err := domain.NormalizeName(in.Name)
	if err != nil {
		return invalidArgument("name", err)
	}
	in.Name = name
	if in.SandboxLevel == "" {
		in.SandboxLevel = "standard"
	}
	if len(in.AllowedTargetTypes) == 0 {
		in.AllowedTargetTypes = []string{"docker"}
	}
	in.AllowedTargetTypes = dedupe(in.AllowedTargetTypes)
	in.AllowedProjectIDs = dedupe(in.AllowedProjectIDs)
	if in.AllowedProjectIDs == nil {
		in.AllowedProjectIDs = []string{}
	}
	return nil
}

// manage 校验 InstanceClassManage 后在租户作用域的事务中执行 fn。
func (s *InstanceClassService) manage(ctx context.Context, fn func(q *sqlc.Queries, tenantID string) error) error {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return err
	}
	if err := authz.CanTenant(p, authz.InstanceClassManage); err != nil {
		return err
	}
	if err := s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		if err := seedInstanceClasses(ctx, q, sc.TenantID); err != nil {
			return err
		}
		return fn(q, sc.TenantID)
	}); err != nil {
		return fmt.Errorf("instance class: %w", err)
	}
	return nil
}

// validateClass 校验规格内容与可用项目；租户最低沙箱等级来自租户安全策略。
func validateClass(ctx context.Context, q *sqlc.Queries, tenantID string, in InstanceClassInput) error {
	minLevel, err := tenantMinSandboxLevel(ctx, q, tenantID)
	if err != nil {
		return err
	}
	res := domain.InstanceClass{CPUMillis: in.CPUMillis, MemoryBytes: in.MemoryBytes, DiskBytes: in.DiskBytes}
	if err := domain.ValidateInstanceClass(in.Key, res, in.SandboxLevel, in.AllowedTargetTypes, minLevel); err != nil {
		var field string
		switch {
		case errors.Is(err, domain.ErrInvalidClassKey):
			field = "key"
		case errors.Is(err, domain.ErrInvalidClassResources):
			field = "resources"
		case errors.Is(err, domain.ErrInvalidTargetTypes):
			field = "allowed_target_types"
		default:
			field = "sandbox_level"
		}
		return invalidArgument(field, err)
	}
	// 成员 SSH 机器只提供标准隔离（与 SSH 目标相同）：更高等级的规格开启该开关也不会被调度，直接拒绝。
	if in.AllowMemberSSHTargets && in.SandboxLevel != "standard" {
		return invalidArgument("allow_member_ssh_targets", domain.ErrSandboxNotSupported)
	}
	if len(in.AllowedProjectIDs) > 0 {
		n, err := q.CountProjectsByIDs(ctx, sqlc.CountProjectsByIDsParams{TenantID: tenantID, Ids: in.AllowedProjectIDs})
		if err != nil {
			return err
		}
		if n != int64(len(in.AllowedProjectIDs)) {
			return errs.NotFound("project")
		}
	}
	return nil
}

// Create 新建规格（租户管理员）。
func (s *InstanceClassService) Create(ctx context.Context, in InstanceClassInput) (sqlc.InstanceClass, error) {
	if err := in.normalize(); err != nil {
		return sqlc.InstanceClass{}, err
	}
	var out sqlc.InstanceClass
	err := s.manage(ctx, func(q *sqlc.Queries, tenantID string) error {
		if err := validateClass(ctx, q, tenantID, in); err != nil {
			return err
		}
		if in.Default && len(in.AllowedProjectIDs) > 0 {
			return invalidArgument("allowed_project_ids", errors.New("the default instance class must be available to all projects"))
		}
		if in.Default {
			if err := q.ClearDefaultInstanceClass(ctx, tenantID); err != nil {
				return err
			}
		}
		c, err := q.CreateInstanceClass(ctx, sqlc.CreateInstanceClassParams{
			ID: ids.New(ids.InstanceClass), TenantID: tenantID, Key: in.Key, Name: in.Name,
			CpuMillis: in.CPUMillis, MemoryBytes: in.MemoryBytes, DiskBytes: in.DiskBytes, SandboxLevel: in.SandboxLevel,
			AllowedTargetTypes: in.AllowedTargetTypes, AllowedProjectIds: in.AllowedProjectIDs, IsDefault: in.Default,
			AllowMemberSshTargets: in.AllowMemberSSHTargets,
		})
		if isUniqueViolation(err) {
			return errs.New(errs.CodeConflict, "an instance class with this key already exists").WithDetails(map[string]any{"field": "key"})
		}
		if err != nil {
			return err
		}
		out = c
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "createInstanceClass", ResourceType: "instance_class", ResourceID: c.ID,
			Params: map[string]any{
				"key": c.Key, "cpu_millis": c.CpuMillis, "memory_bytes": c.MemoryBytes, "disk_bytes": c.DiskBytes,
				"sandbox_level": c.SandboxLevel, "default": c.IsDefault, "allow_member_ssh_targets": c.AllowMemberSshTargets,
			},
		})
	})
	return out, err
}

// Update 修改规格（租户管理员）。key 不能修改；已有实例保留创建时的资源。Default 为 true 时设为租户默认规格。
func (s *InstanceClassService) Update(ctx context.Context, id string, in InstanceClassInput) (sqlc.InstanceClass, error) {
	if err := in.normalize(); err != nil {
		return sqlc.InstanceClass{}, err
	}
	var out sqlc.InstanceClass
	err := s.manage(ctx, func(q *sqlc.Queries, tenantID string) error {
		cur, err := q.GetInstanceClass(ctx, sqlc.GetInstanceClassParams{TenantID: tenantID, ID: id})
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("instance_class")
		}
		if err != nil {
			return err
		}
		in.Key = cur.Key
		if err := validateClass(ctx, q, tenantID, in); err != nil {
			return err
		}
		if cur.IsDefault && len(in.AllowedProjectIDs) > 0 {
			return invalidArgument("allowed_project_ids", errors.New("the default instance class must be available to all projects"))
		}
		if out, err = q.UpdateInstanceClass(ctx, sqlc.UpdateInstanceClassParams{
			TenantID: tenantID, ID: id, Name: in.Name, CpuMillis: in.CPUMillis, MemoryBytes: in.MemoryBytes,
			DiskBytes: in.DiskBytes, SandboxLevel: in.SandboxLevel, AllowedTargetTypes: in.AllowedTargetTypes,
			AllowedProjectIds: in.AllowedProjectIDs, AllowMemberSshTargets: in.AllowMemberSSHTargets,
		}); err != nil {
			return err
		}
		if in.Default && !cur.IsDefault {
			if len(out.AllowedProjectIds) > 0 {
				return invalidArgument("default", errors.New("the default instance class must be available to all projects"))
			}
			if err := q.ClearDefaultInstanceClass(ctx, tenantID); err != nil {
				return err
			}
			if _, err := q.SetDefaultInstanceClass(ctx, sqlc.SetDefaultInstanceClassParams{TenantID: tenantID, ID: id}); err != nil {
				return err
			}
			out.IsDefault = true
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "updateInstanceClass", ResourceType: "instance_class", ResourceID: id,
			Params: map[string]any{
				"cpu_millis": out.CpuMillis, "memory_bytes": out.MemoryBytes, "disk_bytes": out.DiskBytes,
				"sandbox_level": out.SandboxLevel, "allowed_project_ids": out.AllowedProjectIds, "default": out.IsDefault,
				"allow_member_ssh_targets": out.AllowMemberSshTargets,
			},
		})
	})
	return out, err
}

// Delete 删除规格（租户管理员）。默认规格不能删除；已有实例保留创建时的资源。
func (s *InstanceClassService) Delete(ctx context.Context, id string) error {
	return s.manage(ctx, func(q *sqlc.Queries, tenantID string) error {
		cur, err := q.GetInstanceClass(ctx, sqlc.GetInstanceClassParams{TenantID: tenantID, ID: id})
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("instance_class")
		}
		if err != nil {
			return err
		}
		if cur.IsDefault {
			return errs.New(errs.CodeInvalidState, "the default instance class cannot be deleted; make another class the default first")
		}
		if _, err := q.DeleteInstanceClass(ctx, sqlc.DeleteInstanceClassParams{TenantID: tenantID, ID: id}); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "deleteInstanceClass", ResourceType: "instance_class", ResourceID: id, Params: map[string]any{"key": cur.Key},
		})
	})
}

// tenantMinSandboxLevel 返回租户安全策略中的最低沙箱等级。
func tenantMinSandboxLevel(ctx context.Context, q *sqlc.Queries, tenantID string) (string, error) {
	raw, err := q.GetTenantSecurityPolicy(ctx, tenantID)
	if err != nil {
		return "", fmt.Errorf("load security policy of %s: %w", tenantID, err)
	}
	p, err := domain.ParseSecurityPolicy(raw)
	if err != nil {
		return "", err
	}
	return p.MinSandboxLevel, nil
}
