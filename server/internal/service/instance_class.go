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

type InstanceClassService struct {
	store Store
	audit *audit.Recorder
}

func NewInstanceClassService(s Store, rec *audit.Recorder) *InstanceClassService {
	return &InstanceClassService{store: s, audit: rec}
}

func seedInstanceClasses(ctx context.Context, q *sqlc.Queries, tenantID string) error {
	n, err := q.CountInstanceClasses(ctx, tenantID)
	if err != nil || n > 0 {
		return err
	}
	allowed := domain.DefaultAllowedTargetTypes()
	for _, c := range domain.DefaultInstanceClasses() {
		if err := q.SeedInstanceClass(ctx, sqlc.SeedInstanceClassParams{
			ID: ids.New(ids.InstanceClass), TenantID: tenantID, Key: c.Key, Name: c.Name,
			CpuMillis: c.CPUMillis, MemoryBytes: c.MemoryBytes, DiskBytes: c.DiskBytes,
			AllowedTargetTypes: allowed, IsDefault: c.Default,
		}); err != nil {
			return err
		}
	}
	return nil
}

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

func (s *InstanceClassService) List(ctx context.Context, projectID string) ([]InstanceClassView, error) {
	sc, p, err := tenantAuth(ctx, authz.TenantRead)
	if err != nil {
		return nil, err
	}
	if projectID == "" && authz.CanTenant(p, authz.InstanceClassManage) != nil {
		return nil, fmt.Errorf("list instance classes: %w", invalidArgument("project_id", errors.New("project_id is required")))
	}

	readScope := store.Scope{TenantID: sc.TenantID, UserID: p.UserID, ReadOnly: true, RepeatableRead: true}
	var (
		count       int64
		countLoaded bool
		rows        []sqlc.InstanceClass
	)
	steps := make([]func(q *sqlc.Queries) error, 0, 4)
	steps = append(steps, func(q *sqlc.Queries) error {
		n, err := q.CountInstanceClasses(ctx, sc.TenantID)
		if err != nil {
			return err
		}
		count = n
		countLoaded = true
		return nil
	})
	if projectID == "" {
		steps = append(steps, func(q *sqlc.Queries) error {
			r, err := q.ListInstanceClasses(ctx, sc.TenantID)
			if err != nil {
				return err
			}
			rows = r
			return nil
		})
	} else {
		steps = append(steps, func(q *sqlc.Queries) error {
			_, err := q.GetProject(ctx, sqlc.GetProjectParams{TenantID: sc.TenantID, ID: projectID})
			return notFoundOr(err, "project")
		})
		if authz.CanProject(p, "", authz.ProjectRead) != nil {
			steps = append(steps, func(q *sqlc.Queries) error {
				role, err := q.GetProjectMemberRole(ctx, sqlc.GetProjectMemberRoleParams{
					TenantID: sc.TenantID, ProjectID: projectID, UserID: p.UserID,
				})
				if err != nil {
					if errors.Is(err, pgx.ErrNoRows) {
						return authz.CanProject(p, "", authz.ProjectRead)
					}
					return err
				}
				return authz.CanProject(p, role, authz.ProjectRead)
			})
		}
		steps = append(steps, func(q *sqlc.Queries) error {
			r, err := q.ListInstanceClassesForProject(ctx, sqlc.ListInstanceClassesForProjectParams{
				TenantID: sc.TenantID, ProjectID: projectID,
			})
			if err != nil {
				return err
			}
			rows = r
			return nil
		})
	}

	err = withScopeReadBatch(ctx, s.store, readScope, steps...)
	if countLoaded && count == 0 {
		rows = nil
		err = s.store.WithScope(ctx, sc, func(q *sqlc.Queries) error {
			if err := seedInstanceClasses(ctx, q, sc.TenantID); err != nil {
				return err
			}
			if projectID == "" {
				if authz.CanTenant(p, authz.InstanceClassManage) != nil {
					return invalidArgument("project_id", errors.New("project_id is required"))
				}
				var listErr error
				rows, listErr = q.ListInstanceClasses(ctx, sc.TenantID)
				return listErr
			}
			if err := projectVisible(ctx, q, sc.TenantID, projectID, p); err != nil {
				return err
			}
			var listErr error
			rows, listErr = q.ListInstanceClassesForProject(ctx, sqlc.ListInstanceClassesForProjectParams{
				TenantID: sc.TenantID, ProjectID: projectID,
			})
			return listErr
		})
	}
	if err != nil {
		return nil, fmt.Errorf("list instance classes: %w", err)
	}
	return newInstanceClassViews(rows), nil
}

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

func (s *InstanceClassService) manage(ctx context.Context, fn func(q *sqlc.Queries, tenantID string) error) error {
	sc, _, err := tenantAuth(ctx, authz.InstanceClassManage)
	if err != nil {
		return err
	}
	if err := s.store.WithScope(ctx, sc, func(q *sqlc.Queries) error {
		if err := seedInstanceClasses(ctx, q, sc.TenantID); err != nil {
			return err
		}
		return fn(q, sc.TenantID)
	}); err != nil {
		return fmt.Errorf("instance class: %w", err)
	}
	return nil
}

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

func (s *InstanceClassService) Create(ctx context.Context, in InstanceClassInput) (InstanceClassView, error) {
	if err := in.normalize(); err != nil {
		return InstanceClassView{}, err
	}
	var out InstanceClassView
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
		})
		if err != nil {
			return conflictOr(err, "an instance class with this key already exists", "key")
		}
		out = newInstanceClassView(c)
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "createInstanceClass", ResourceType: "instance_class", ResourceID: c.ID,
			Params: map[string]any{
				"key": c.Key, "cpu_millis": c.CpuMillis, "memory_bytes": c.MemoryBytes, "disk_bytes": c.DiskBytes,
				"sandbox_level": c.SandboxLevel, "default": c.IsDefault,
			},
		})
	})
	return out, err
}

func (s *InstanceClassService) Update(ctx context.Context, id string, in InstanceClassInput) (InstanceClassView, error) {
	if err := in.normalize(); err != nil {
		return InstanceClassView{}, err
	}
	var out InstanceClassView
	err := s.manage(ctx, func(q *sqlc.Queries, tenantID string) error {
		cur, err := q.GetInstanceClass(ctx, sqlc.GetInstanceClassParams{TenantID: tenantID, ID: id})
		if err != nil {
			return notFoundOr(err, "instance_class")
		}
		in.Key = cur.Key
		if err := validateClass(ctx, q, tenantID, in); err != nil {
			return err
		}
		if cur.IsDefault && len(in.AllowedProjectIDs) > 0 {
			return invalidArgument("allowed_project_ids", errors.New("the default instance class must be available to all projects"))
		}
		row, err := q.UpdateInstanceClass(ctx, sqlc.UpdateInstanceClassParams{
			TenantID: tenantID, ID: id, Name: in.Name, CpuMillis: in.CPUMillis, MemoryBytes: in.MemoryBytes,
			DiskBytes: in.DiskBytes, SandboxLevel: in.SandboxLevel, AllowedTargetTypes: in.AllowedTargetTypes,
			AllowedProjectIds: in.AllowedProjectIDs,
		})
		if err != nil {
			return err
		}
		if in.Default && !cur.IsDefault {
			if len(row.AllowedProjectIds) > 0 {
				return invalidArgument("default", errors.New("the default instance class must be available to all projects"))
			}
			if err := q.ClearDefaultInstanceClass(ctx, tenantID); err != nil {
				return err
			}
			if _, err := q.SetDefaultInstanceClass(ctx, sqlc.SetDefaultInstanceClassParams{TenantID: tenantID, ID: id}); err != nil {
				return err
			}
			row.IsDefault = true
		}
		out = newInstanceClassView(row)
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "updateInstanceClass", ResourceType: "instance_class", ResourceID: id,
			Params: map[string]any{
				"cpu_millis": row.CpuMillis, "memory_bytes": row.MemoryBytes, "disk_bytes": row.DiskBytes,
				"sandbox_level": row.SandboxLevel, "allowed_project_ids": row.AllowedProjectIds, "default": row.IsDefault,
			},
		})
	})
	return out, err
}

func (s *InstanceClassService) Delete(ctx context.Context, id string) error {
	return s.manage(ctx, func(q *sqlc.Queries, tenantID string) error {
		cur, err := q.GetInstanceClass(ctx, sqlc.GetInstanceClassParams{TenantID: tenantID, ID: id})
		if err != nil {
			return notFoundOr(err, "instance_class")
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
