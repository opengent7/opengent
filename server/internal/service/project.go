package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"golang.org/x/sync/errgroup"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type ProjectSnapshotCleaner interface {
	RemoveSystem(ctx context.Context, tenantID, snapshotID, reason string) error
	CollectInstancePacks(ctx context.Context, tenantID, instanceID string) error
}

type projectBatchSnapshotCleaner interface {
	removeSystemBatch(ctx context.Context, tenantID string, snapIDs []string, reason string) (map[string]struct{}, error)
}

type ProjectService struct {
	store     Store
	audit     *audit.Recorder
	stops     InstanceStopper
	snapshots ProjectSnapshotCleaner
}

func NewProjectService(s Store, rec *audit.Recorder, stops InstanceStopper, snapshots *SnapshotService) *ProjectService {
	p := &ProjectService{store: s, audit: rec, stops: stops}
	if snapshots != nil {
		p.snapshots = snapshots
	}
	return p
}

type ProjectPage struct {
	Items         []ProjectListItem
	Roles         map[string]string
	NextPageToken string
}

type ProjectListItem struct {
	Project       ProjectView
	MemberCount   int64
	InstanceCount int64
}

func (s *ProjectService) List(ctx context.Context, pageSize int, pageToken string) (*ProjectPage, error) {
	sc, p, err := tenantAuth(ctx, authz.TenantRead)
	if err != nil {
		return nil, err
	}
	afterAt, afterID, size, err := pageArgs(pageToken, pageSize)
	if err != nil {
		return nil, err
	}
	listAll := authz.CanTenant(p, authz.ProjectListAll) == nil
	var (
		mine         []sqlc.ListMyProjectRolesRow
		listedAll    []sqlc.ListProjectsPageRow
		listedMember []sqlc.ListProjectsForMemberPageRow
	)
	sc.ReadOnly = true
	err = withScopeReadBatch(ctx, s.store, sc,
		func(q *sqlc.Queries) error {
			var err error
			mine, err = q.ListMyProjectRoles(ctx, sqlc.ListMyProjectRolesParams{TenantID: sc.TenantID, UserID: p.UserID})
			return err
		},
		func(q *sqlc.Queries) error {
			var err error
			if listAll {
				listedAll, err = q.ListProjectsPage(ctx, sqlc.ListProjectsPageParams{
					TenantID: sc.TenantID, AfterCreatedAt: afterAt, AfterID: afterID, PageLimit: pageLimit(size),
				})
				return err
			}
			listedMember, err = q.ListProjectsForMemberPage(ctx, sqlc.ListProjectsForMemberPageParams{
				TenantID: sc.TenantID, UserID: p.UserID, AfterCreatedAt: afterAt, AfterID: afterID, PageLimit: pageLimit(size),
			})
			return err
		},
	)
	if err != nil {
		return nil, fmt.Errorf("list projects in %s: %w", sc.TenantID, err)
	}
	roles := make(map[string]string, len(mine))
	for _, r := range mine {
		roles[r.ProjectID] = r.Role
	}
	var rows []ProjectListItem
	if listAll {
		rows = make([]ProjectListItem, 0, len(listedAll))
		for _, r := range listedAll {
			rows = append(rows, ProjectListItem{Project: newProjectView(sqlc.Project{
				ID: r.ID, TenantID: r.TenantID, Name: r.Name, Slug: r.Slug, Description: r.Description,
				Status: r.Status, DefaultCustomImageID: r.DefaultCustomImageID,
				MemberImageChoice: r.MemberImageChoice, StandardImageChoice: r.StandardImageChoice,
				ModelGatewayDefaults: r.ModelGatewayDefaults, ModelKeyIssuers: r.ModelKeyIssuers,
				CreatedAt: r.CreatedAt,
			}), MemberCount: r.MemberCount, InstanceCount: r.InstanceCount})
		}
	} else {
		rows = make([]ProjectListItem, 0, len(listedMember))
		for _, r := range listedMember {
			rows = append(rows, ProjectListItem{Project: newProjectView(sqlc.Project{
				ID: r.ID, TenantID: r.TenantID, Name: r.Name, Slug: r.Slug, Description: r.Description,
				Status: r.Status, DefaultCustomImageID: r.DefaultCustomImageID,
				MemberImageChoice: r.MemberImageChoice, StandardImageChoice: r.StandardImageChoice,
				ModelGatewayDefaults: r.ModelGatewayDefaults, ModelKeyIssuers: r.ModelKeyIssuers,
				CreatedAt: r.CreatedAt,
			}), MemberCount: r.MemberCount, InstanceCount: r.InstanceCount})
		}
	}
	rows, next := paginate(rows, size, func(r ProjectListItem) (time.Time, string) { return r.Project.CreatedAt, r.Project.ID })
	return &ProjectPage{Items: rows, Roles: roles, NextPageToken: next}, nil
}

func (s *ProjectService) Stats(ctx context.Context, projectID string) (int64, int64, error) {
	var counts sqlc.GetProjectCountsRow
	err := s.withProjectReadBatch(ctx, projectID, false, nil, nil, func(q *sqlc.Queries, tenantID string) error {
		c, err := q.GetProjectCounts(ctx, sqlc.GetProjectCountsParams{
			MemberTenantID:    tenantID,
			MemberProjectID:   projectID,
			InstanceTenantID:  tenantID,
			InstanceProjectID: projectID,
		})
		if err != nil {
			return err
		}
		counts = c
		return nil
	})
	if err != nil {
		return 0, 0, err
	}
	return counts.MemberCount, counts.InstanceCount, nil
}

type ProjectWithStats struct {
	Project       ProjectView
	Role          string
	MemberCount   int64
	InstanceCount int64
}

func (s *ProjectService) GetWithStats(ctx context.Context, projectID string) (ProjectWithStats, error) {
	sc, principal, err := scopeAndPrincipal(ctx)
	if err != nil {
		return ProjectWithStats{}, err
	}
	var (
		project sqlc.Project
		role    string
		counts  sqlc.GetProjectCountsRow
	)
	err = withScopeReadBatch(ctx, s.store, store.Scope{TenantID: sc.TenantID, UserID: principal.UserID, ReadOnly: true},
		func(q *sqlc.Queries) error {
			p, err := q.GetProject(ctx, sqlc.GetProjectParams{TenantID: sc.TenantID, ID: projectID})
			if err != nil {
				return notFoundOr(err, "project")
			}
			project = p
			return nil
		},
		func(q *sqlc.Queries) error {
			r, err := q.GetProjectMemberRole(ctx, sqlc.GetProjectMemberRoleParams{
				TenantID: sc.TenantID, ProjectID: projectID, UserID: principal.UserID,
			})
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			if err := authz.CanProject(principal, r, authz.ProjectRead); err != nil {
				return err
			}
			role = r
			return nil
		},
		func(q *sqlc.Queries) error {
			c, err := q.GetProjectCounts(ctx, sqlc.GetProjectCountsParams{
				MemberTenantID:    sc.TenantID,
				MemberProjectID:   projectID,
				InstanceTenantID:  sc.TenantID,
				InstanceProjectID: projectID,
			})
			if err != nil {
				return err
			}
			counts = c
			return nil
		},
	)
	if err != nil {
		return ProjectWithStats{}, fmt.Errorf("project %s: %w", projectID, err)
	}
	return ProjectWithStats{
		Project:       newProjectView(project),
		Role:          role,
		MemberCount:   counts.MemberCount,
		InstanceCount: counts.InstanceCount,
	}, nil
}

func (s *ProjectService) Get(ctx context.Context, projectID string) (ProjectView, string, error) {
	var (
		project sqlc.Project
		role    string
	)
	if err := s.withProjectReadBatch(ctx, projectID, true, &project, &role); err != nil {
		return ProjectView{}, "", err
	}
	return newProjectView(project), role, nil
}

func (s *ProjectService) withProjectReadBatch(
	ctx context.Context,
	projectID string,
	needRole bool,
	projectOut *sqlc.Project,
	roleOut *string,
	extraSteps ...func(q *sqlc.Queries, tenantID string) error,
) error {
	sc, principal, err := scopeAndPrincipal(ctx)
	if err != nil {
		return err
	}
	preAuthorized := authz.CanProject(principal, "", authz.ProjectRead) == nil
	includeRole := needRole || !preAuthorized

	dependentSteps := make([]func(q *sqlc.Queries) error, 0, len(extraSteps))
	for _, step := range extraSteps {
		if step == nil {
			continue
		}
		fn := step
		dependentSteps = append(dependentSteps, func(q *sqlc.Queries) error {
			return fn(q, sc.TenantID)
		})
	}

	stage1Steps := make([]func(q *sqlc.Queries) error, 0, 2)
	stage1Steps = append(stage1Steps, func(q *sqlc.Queries) error {
		p, err := q.GetProject(ctx, sqlc.GetProjectParams{TenantID: sc.TenantID, ID: projectID})
		if err != nil {
			return notFoundOr(err, "project")
		}
		if projectOut != nil {
			*projectOut = p
		}
		return nil
	})
	if includeRole {
		stage1Steps = append(stage1Steps, func(q *sqlc.Queries) error {
			r, err := q.GetProjectMemberRole(ctx, sqlc.GetProjectMemberRoleParams{
				TenantID: sc.TenantID, ProjectID: projectID, UserID: principal.UserID,
			})
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			if err := authz.CanProject(principal, r, authz.ProjectRead); err != nil {
				return err
			}
			if roleOut != nil {
				*roleOut = r
			}
			return nil
		})
	}

	stage1Scope := store.Scope{
		TenantID:       sc.TenantID,
		UserID:         principal.UserID,
		ReadOnly:       true,
		RepeatableRead: len(stage1Steps) > 1,
	}
	if err := withScopeReadBatch(ctx, s.store, stage1Scope, stage1Steps...); err != nil {
		return fmt.Errorf("project %s: %w", projectID, err)
	}
	if len(dependentSteps) == 0 {
		return nil
	}

	stage2Scope := store.Scope{
		TenantID:       sc.TenantID,
		UserID:         principal.UserID,
		ReadOnly:       true,
		RepeatableRead: len(dependentSteps) > 1,
	}
	if err := withScopeReadBatch(ctx, s.store, stage2Scope, dependentSteps...); err != nil {
		return fmt.Errorf("project %s: %w", projectID, err)
	}
	return nil
}

type ProjectUpdate struct {
	Name                 *string
	Description          *string
	DefaultCustomImageID *string
	MemberImageChoice    *bool
	StandardImageChoice  *bool
	ModelKeyIssuers      *string
	ModelGatewayDefaults *domain.ModelGatewayDefaultModels
}

func (s *ProjectService) Update(ctx context.Context, projectID string, in ProjectUpdate) (ProjectView, error) {
	arg := sqlc.UpdateProjectParams{ID: projectID}
	changed := map[string]any{}
	if in.Name != nil {
		name, err := domain.NormalizeName(*in.Name)
		if err != nil {
			return ProjectView{}, invalidArgument("name", err)
		}
		arg.Name, changed["name"] = text(name), name
	}
	if in.Description != nil {
		if err := domain.ValidateDescription(*in.Description); err != nil {
			return ProjectView{}, invalidArgument("description", err)
		}
		arg.Description, changed["description_changed"] = text(*in.Description), true
	}
	var out sqlc.Project
	err := s.withProject(ctx, projectID, authz.ProjectUpdate, func(q *sqlc.Queries, p sqlc.Project) error {
		arg.TenantID = p.TenantID
		var err error
		if out, err = q.UpdateProject(ctx, arg); err != nil {
			return err
		}
		if in.DefaultCustomImageID != nil || in.MemberImageChoice != nil || in.StandardImageChoice != nil {
			set := sqlc.SetProjectImageSettingsParams{TenantID: p.TenantID, ID: p.ID}
			if in.DefaultCustomImageID != nil {
				set.SetDefault = true
				if id := *in.DefaultCustomImageID; id != "" {
					if err := checkDefaultImage(ctx, q, p.TenantID, p.ID, id, "default_custom_image_id"); err != nil {
						return err
					}
					set.DefaultCustomImageID = text(id)
				}
				changed["default_custom_image_id"] = *in.DefaultCustomImageID
			}
			if in.MemberImageChoice != nil {
				set.MemberImageChoice = pgtype.Bool{Bool: *in.MemberImageChoice, Valid: true}
				changed["member_image_choice"] = *in.MemberImageChoice
			}
			if in.StandardImageChoice != nil {
				set.StandardImageChoice = pgtype.Bool{Bool: *in.StandardImageChoice, Valid: true}
				changed["standard_image_choice"] = *in.StandardImageChoice
			}
			if out, err = q.SetProjectImageSettings(ctx, set); err != nil {
				return err
			}
		}
		if in.ModelKeyIssuers != nil {
			if err := s.checkModelKeyIssuers(ctx, q, p, *in.ModelKeyIssuers); err != nil {
				return err
			}
			if out, err = q.SetProjectModelKeyIssuers(ctx, sqlc.SetProjectModelKeyIssuersParams{
				TenantID: p.TenantID, ID: p.ID, ModelKeyIssuers: *in.ModelKeyIssuers,
			}); err != nil {
				return err
			}
			changed["model_key_issuers"] = *in.ModelKeyIssuers
		}
		if in.ModelGatewayDefaults != nil {
			norm, nerr := in.ModelGatewayDefaults.NormalizeAndValidate()
			if nerr != nil {
				return invalidArgument("model_gateway_defaults", nerr)
			}
			if out, err = q.SetProjectModelGatewayDefaults(ctx, sqlc.SetProjectModelGatewayDefaultsParams{
				TenantID: p.TenantID, ID: p.ID, ModelGatewayDefaults: norm.JSON(),
			}); err != nil {
				return err
			}
			changed["model_gateway_defaults"] = norm
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "updateProject", ResourceType: "project", ResourceID: p.ID, Params: changed,
		})
	})
	return newProjectView(out), err
}

func (s *ProjectService) checkModelKeyIssuers(ctx context.Context, q *sqlc.Queries, p sqlc.Project, v string) error {
	if !domain.ValidProjectModelKeyIssuers(v) {
		return invalidArgument("model_key_issuers", errors.New("model_key_issuers must be inherit, all_members or project_admins"))
	}
	if v != domain.ModelKeyIssuersAllMembers {
		return nil
	}
	_, principal, err := scopeAndPrincipal(ctx)
	if err != nil {
		return err
	}
	if authz.CanTenant(principal, authz.ModelVirtualKeyManage) == nil {
		return nil
	}
	policy, err := loadSecurityPolicy(ctx, q, p.TenantID)
	if err != nil {
		return err
	}
	if !domain.CanLoosenModelKeyIssuers(policy.ModelKeySwitches, false) {
		return errs.New(errs.CodePermissionDenied, "only tenant admins can let every member issue model API keys here").
			WithDetails(map[string]any{"reason": "tenant_admin_required", "field": "model_key_issuers"})
	}
	return nil
}

func (s *ProjectService) withProject(ctx context.Context, projectID string, action authz.ProjectAction,
	fn func(q *sqlc.Queries, p sqlc.Project) error,
) error {
	return s.withProjectTx(ctx, projectID, action, func(q *sqlc.Queries, _ pgx.Tx, p sqlc.Project) error { return fn(q, p) })
}

func (s *ProjectService) withProjectTx(ctx context.Context, projectID string, action authz.ProjectAction,
	fn func(q *sqlc.Queries, tx pgx.Tx, p sqlc.Project) error,
) error {
	sc, principal, err := scopeAndPrincipal(ctx)
	if err != nil {
		return err
	}
	err = s.store.WithScopeTx(ctx, store.Scope{TenantID: sc.TenantID, UserID: principal.UserID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		p, err := q.GetProject(ctx, sqlc.GetProjectParams{TenantID: sc.TenantID, ID: projectID})
		if err != nil {
			return notFoundOr(err, "project")
		}
		role, err := q.GetProjectMemberRole(ctx, sqlc.GetProjectMemberRoleParams{
			TenantID: sc.TenantID, ProjectID: p.ID, UserID: principal.UserID,
		})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if err := authz.CanProject(principal, role, action); err != nil {
			return err
		}
		return fn(q, tx, p)
	})
	if err != nil {
		return fmt.Errorf("project %s: %w", projectID, err)
	}
	return nil
}

type CreateProjectInput struct {
	Name        string
	Slug        string
	Description string
}

func (s *ProjectService) Create(ctx context.Context, in CreateProjectInput) (ProjectView, error) {
	sc, p, err := tenantAuth(ctx, authz.ProjectCreate)
	if err != nil {
		return ProjectView{}, err
	}
	name, err := domain.NormalizeName(in.Name)
	if err != nil {
		return ProjectView{}, invalidArgument("name", err)
	}
	if err := domain.ValidateProjectSlug(in.Slug); err != nil {
		return ProjectView{}, invalidArgument("slug", err)
	}
	if err := domain.ValidateDescription(in.Description); err != nil {
		return ProjectView{}, invalidArgument("description", err)
	}
	var out sqlc.Project
	err = s.store.WithScope(ctx, sc, func(q *sqlc.Queries) error {
		if err := q.LockTenantProjects(ctx, sc.TenantID); err != nil {
			return err
		}
		v, err := loadView(ctx, q, sc.TenantID)
		if err != nil {
			return err
		}
		plan, err := q.GetPlan(ctx, v.PlanID)
		if err != nil {
			return err
		}
		if plan.MaxProjects.Valid {
			n, err := q.CountProjects(ctx, sc.TenantID)
			if err != nil {
				return err
			}
			if n >= int64(plan.MaxProjects.Int32) {
				return errs.New(errs.CodeQuotaExceeded, "project limit reached").
					WithDetails(map[string]any{"limit": plan.MaxProjects.Int32, "resource": "projects"})
			}
		}
		out, err = q.CreateProject(ctx, sqlc.CreateProjectParams{
			ID: ids.New(ids.Project), TenantID: sc.TenantID, Name: name, Slug: in.Slug, Description: in.Description,
			CreatedBy: text(p.UserID),
		})
		if err != nil {
			return conflictOr(err, "slug is already taken", "slug")
		}
		if p.UserID != "" {
			m, merr := q.GetMembership(ctx, sqlc.GetMembershipParams{
				TenantID: sc.TenantID, UserID: p.UserID,
			})
			if merr == nil && m.Status == domain.MembershipActive {
				if _, err := q.AddProjectMember(ctx, sqlc.AddProjectMemberParams{
					TenantID: sc.TenantID, ProjectID: out.ID, UserID: p.UserID, Role: authz.ProjectAdmin,
				}); err != nil {
					return err
				}
			} else if merr != nil && !errors.Is(merr, pgx.ErrNoRows) {
				return merr
			}
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "createProject", ResourceType: "project", ResourceID: out.ID,
			Params: map[string]any{"slug": in.Slug},
		})
	})
	if err != nil {
		return ProjectView{}, fmt.Errorf("create project %q: %w", in.Slug, err)
	}
	return newProjectView(out), nil
}

func (s *ProjectService) ChangeStatus(ctx context.Context, projectID, op string) (ProjectView, error) {
	var out sqlc.Project
	err := s.withProjectTx(ctx, projectID, authz.ProjectArchive, func(q *sqlc.Queries, tx pgx.Tx, p sqlc.Project) error {
		next, err := domain.NextProjectStatus(p.Status, op)
		if err != nil {
			return errs.Wrap(errs.CodeInvalidState, "project is "+p.Status, err).WithDetails(map[string]any{"status": p.Status})
		}
		if out, err = q.UpdateProjectStatus(ctx, sqlc.UpdateProjectStatusParams{TenantID: p.TenantID, ID: p.ID, Status: next}); err != nil {
			return err
		}
		stopped, keys := 0, 0
		if next == domain.ProjectArchived {
			if stopped, err = s.stops.RequestStop(ctx, q, tx, lifecycle.StopFilter{TenantID: p.TenantID, ProjectID: p.ID},
				lifecycle.Actor{UserID: currentUserID(ctx)}); err != nil {
				return err
			}
			if keys, err = RevokeModelVirtualKeysFor(ctx, q, p.TenantID, p.ID, "", domain.VirtualKeyRevokedProjectArchive, currentUserID(ctx)); err != nil {
				return err
			}
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: op + "Project", ResourceType: "project", ResourceID: p.ID,
			Params: map[string]any{"from": p.Status, "to": next, "instances_stopping": stopped, "model_keys_revoked": keys},
		}); err != nil {
			return err
		}
		return notifyModelGatewayConfigChangedTx(ctx, tx, p.TenantID)
	})
	if err == nil {
		invalidateModelGatewayCache(out.TenantID)
	}
	return newProjectView(out), err
}

func (s *ProjectService) Delete(ctx context.Context, projectID string) error {
	var deletedTenantID string
	if s.snapshots != nil {
		var (
			tenantID string
			snapIDs  []string
			packInst []string
			deleted  bool
		)
		if err := s.withProjectTx(ctx, projectID, authz.ProjectDelete, func(q *sqlc.Queries, tx pgx.Tx, p sqlc.Project) error {
			if err := q.LockProject(ctx, sqlc.LockProjectParams{TenantID: p.TenantID, ID: p.ID}); err != nil {
				return err
			}
			n, err := q.CountProjectInstances(ctx, sqlc.CountProjectInstancesParams{TenantID: p.TenantID, ProjectID: p.ID})
			if err != nil {
				return err
			}
			if n > 0 {
				return errs.New(errs.CodeInvalidState, "delete all instances in the project first").WithDetails(map[string]any{"instances": n})
			}
			tenantID = p.TenantID
			if snapIDs, err = q.ListProjectSnapshotIDs(ctx, sqlc.ListProjectSnapshotIDsParams{TenantID: p.TenantID, ProjectID: p.ID}); err != nil {
				return err
			}
			if packInst, err = q.ListProjectSnapshotPackInstanceIDs(ctx, sqlc.ListProjectSnapshotPackInstanceIDsParams{TenantID: p.TenantID, ProjectID: p.ID}); err != nil {
				return err
			}
			if len(snapIDs) > 0 || len(packInst) > 0 {
				return nil
			}
			if err := s.deleteProjectRow(ctx, q, tx, p); err != nil {
				return err
			}
			deletedTenantID = p.TenantID
			deleted = true
			return nil
		}); err != nil {
			return err
		}
		if deleted {
			invalidateModelGatewayCache(deletedTenantID)
			return nil
		}
		var collected map[string]struct{}
		batchCleaner, hasBatch := s.snapshots.(projectBatchSnapshotCleaner)
		if len(snapIDs) > 0 {
			if hasBatch {
				var err error
				collected, err = batchCleaner.removeSystemBatch(ctx, tenantID, snapIDs, "project_deleted")
				if err != nil {
					return fmt.Errorf("project %s: %w", projectID, err)
				}
			} else {
				for _, snapID := range snapIDs {
					if err := s.snapshots.RemoveSystem(ctx, tenantID, snapID, "project_deleted"); err != nil {
						return fmt.Errorf("project %s: %w", projectID, err)
					}
				}
			}
		}
		remainingPackInst := make([]string, 0, len(packInst))
		for _, instID := range packInst {
			if _, done := collected[instID]; !done {
				remainingPackInst = append(remainingPackInst, instID)
			}
		}
		if len(remainingPackInst) == 1 || (!hasBatch && len(remainingPackInst) > 1) {
			for _, instID := range remainingPackInst {
				if err := s.snapshots.CollectInstancePacks(ctx, tenantID, instID); err != nil {
					return fmt.Errorf("project %s: %w", projectID, err)
				}
			}
		} else if len(remainingPackInst) > 1 {
			eg, gctx := errgroup.WithContext(ctx)
			eg.SetLimit(snapshotRemoveBatchConcurrency)
			for _, instID := range remainingPackInst {
				id := instID
				eg.Go(func() error {
					if err := gctx.Err(); err != nil {
						return err
					}
					return s.snapshots.CollectInstancePacks(gctx, tenantID, id)
				})
			}
			if err := eg.Wait(); err != nil {
				return fmt.Errorf("project %s: %w", projectID, err)
			}
		}
	}
	err := s.withProjectTx(ctx, projectID, authz.ProjectDelete, func(q *sqlc.Queries, tx pgx.Tx, p sqlc.Project) error {
		if err := q.LockProject(ctx, sqlc.LockProjectParams{TenantID: p.TenantID, ID: p.ID}); err != nil {
			return err
		}
		n, err := q.CountProjectInstances(ctx, sqlc.CountProjectInstancesParams{TenantID: p.TenantID, ProjectID: p.ID})
		if err != nil {
			return err
		}
		if n > 0 {
			return errs.New(errs.CodeInvalidState, "delete all instances in the project first").WithDetails(map[string]any{"instances": n})
		}
		deletedTenantID = p.TenantID
		return s.deleteProjectRow(ctx, q, tx, p)
	})
	if err == nil {
		invalidateModelGatewayCache(deletedTenantID)
	}
	return err
}

func (s *ProjectService) deleteProjectRow(ctx context.Context, q *sqlc.Queries, tx pgx.Tx, p sqlc.Project) error {
	if _, err := q.DeleteProject(ctx, sqlc.DeleteProjectParams{TenantID: p.TenantID, ID: p.ID}); err != nil {
		return err
	}
	if err := s.audit.Record(ctx, q, audit.Entry{
		Action: "deleteProject", ResourceType: "project", ResourceID: p.ID, Params: map[string]any{"slug": p.Slug},
	}); err != nil {
		return err
	}
	return notifyModelGatewayConfigChangedTx(ctx, tx, p.TenantID)
}

type ProjectMember struct {
	UserID  string
	Email   string
	Name    string
	Role    string
	AddedAt time.Time
}

type ProjectMemberPage = Page[ProjectMember]

func (s *ProjectService) ListMembers(ctx context.Context, projectID, query string, userIDs []string, pageSize int, pageToken string) (*ProjectMemberPage, error) {
	afterAt, afterID, size, err := pageArgs(pageToken, pageSize)
	if err != nil {
		return nil, err
	}
	if userIDs == nil {
		userIDs = []string{}
	}
	escapedQuery := optText(likeEscape(query))
	limit := pageLimit(size)
	var rows []sqlc.ListProjectMembersRow
	err = s.withProjectReadBatch(ctx, projectID, false, nil, nil, func(q *sqlc.Queries, tenantID string) error {
		r, err := q.ListProjectMembers(ctx, sqlc.ListProjectMembersParams{
			TenantID: tenantID, ProjectID: projectID, UserIds: userIDs, Q: escapedQuery,
			AfterCreatedAt: afterAt, AfterID: afterID, PageLimit: limit,
		})
		if err != nil {
			return err
		}
		rows = r
		return nil
	})
	if err != nil {
		return nil, err
	}
	page := buildPage(rows, size,
		func(r sqlc.ListProjectMembersRow) (time.Time, string) { return r.CreatedAt.Time, r.UserID },
		func(r sqlc.ListProjectMembersRow) ProjectMember {
			return ProjectMember{UserID: r.UserID, Email: r.Email, Name: r.Name, Role: r.Role, AddedAt: r.CreatedAt.Time}
		},
	)
	return &page, nil
}

func (s *ProjectService) AddMember(ctx context.Context, projectID, userID, role string) (*ProjectMember, error) {
	if err := domain.ValidateProjectRole(role); err != nil {
		return nil, invalidArgument("role", err)
	}
	var out *ProjectMember
	err := s.withProject(ctx, projectID, authz.ProjectManageMembers, func(q *sqlc.Queries, p sqlc.Project) error {
		m, err := q.GetMember(ctx, sqlc.GetMemberParams{TenantID: p.TenantID, UserID: userID})
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && m.Status != "active") {
			return errs.NotFound("user")
		}
		if err != nil {
			return err
		}
		pm, err := q.AddProjectMember(ctx, sqlc.AddProjectMemberParams{
			ProjectID: p.ID, TenantID: p.TenantID, UserID: userID, Role: role, AddedBy: text(currentUserID(ctx)),
		})
		if err != nil {
			return conflictOr(err, "user is already a project member")
		}
		out = &ProjectMember{UserID: userID, Email: m.Email, Name: m.Name, Role: pm.Role, AddedAt: pm.CreatedAt.Time}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "addProjectMember", ResourceType: "project", ResourceID: p.ID,
			Params: map[string]any{"user_id": userID, "role": role},
		})
	})
	return out, err
}

func (s *ProjectService) UpdateMemberRole(ctx context.Context, projectID, userID, role string) error {
	if err := domain.ValidateProjectRole(role); err != nil {
		return invalidArgument("role", err)
	}
	return s.withProject(ctx, projectID, authz.ProjectManageMembers, func(q *sqlc.Queries, p sqlc.Project) error {
		n, err := q.UpdateProjectMemberRole(ctx, sqlc.UpdateProjectMemberRoleParams{
			TenantID: p.TenantID, ProjectID: p.ID, UserID: userID, Role: role,
		})
		if err != nil {
			return err
		}
		if n == 0 {
			return errs.NotFound("project member")
		}
		revoked := 0
		if role != authz.ProjectAdmin {
			m, err := q.GetMember(ctx, sqlc.GetMemberParams{TenantID: p.TenantID, UserID: userID})
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			if errors.Is(err, pgx.ErrNoRows) || m.Role != authz.TenantAdmin || m.Status != "active" {
				if revoked, err = revokeBreakGlassGrantsFor(ctx, q, p.TenantID, p.ID, userID, domain.GrantKindBreakGlass, nil, false, time.Now(), currentUserID(ctx)); err != nil {
					return err
				}
			}
		}
		params := map[string]any{"user_id": userID, "role": role}
		if revoked > 0 {
			params["break_glass_revoked"] = revoked
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "updateProjectMember", ResourceType: "project", ResourceID: p.ID, Params: params,
		})
	})
}

func (s *ProjectService) RemoveMember(ctx context.Context, projectID, userID string) error {
	var tenantID string
	err := s.withProjectTx(ctx, projectID, authz.ProjectManageMembers, func(q *sqlc.Queries, tx pgx.Tx, p sqlc.Project) error {
		n, err := q.RemoveProjectMember(ctx, sqlc.RemoveProjectMemberParams{TenantID: p.TenantID, ProjectID: p.ID, UserID: userID})
		if err != nil {
			return err
		}
		if n == 0 {
			return errs.NotFound("project member")
		}
		stopped, err := s.stops.RequestStop(ctx, q, tx, lifecycle.StopFilter{TenantID: p.TenantID, ProjectID: p.ID, OwnerID: userID},
			lifecycle.Actor{UserID: currentUserID(ctx)})
		if err != nil {
			return err
		}
		keys, err := RevokeModelVirtualKeysFor(ctx, q, p.TenantID, p.ID, userID, domain.VirtualKeyRevokedProjectRemoval, currentUserID(ctx))
		if err != nil {
			return err
		}
		kindOnly := ""
		if m, err := q.GetMember(ctx, sqlc.GetMemberParams{TenantID: p.TenantID, UserID: userID}); err == nil && m.Role == authz.TenantAdmin && m.Status == "active" {
			kindOnly = domain.GrantKindShare
		} else if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		revoked, err := revokeBreakGlassGrantsFor(ctx, q, p.TenantID, p.ID, userID, kindOnly, nil, true, time.Now(), currentUserID(ctx))
		if err != nil {
			return err
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: "removeProjectMember", ResourceType: "project", ResourceID: p.ID,
			Params: map[string]any{"user_id": userID, "instances_stopping": stopped, "model_keys_revoked": keys, "break_glass_revoked": revoked},
		}); err != nil {
			return err
		}
		tenantID = p.TenantID
		return notifyModelGatewayConfigChangedTx(ctx, tx, p.TenantID)
	})
	if err == nil {
		invalidateModelGatewayCache(tenantID)
	}
	return err
}

func currentUserID(ctx context.Context) string {
	id, _ := auth.FromContext(ctx)
	return id.UserID
}
