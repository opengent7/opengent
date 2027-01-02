package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type CustomImageService struct {
	store        Store
	audit        *audit.Recorder
	buildEnabled bool
	builds       *ImageBuildService
	enqueueBuild func(context.Context) error
}

func NewCustomImageService(s Store, rec *audit.Recorder, buildEnabled bool) *CustomImageService {
	return &CustomImageService{store: s, audit: rec, buildEnabled: buildEnabled}
}

type CustomImageVerification struct {
	ProjectID     string `json:"project_id,omitempty"`
	OwnerID       string `json:"owner_id,omitempty"`
	InstanceClass string `json:"instance_class,omitempty"`
}

type CustomImageBuildPage = Page[CustomImageBuildView]

type RenderResult struct {
	Valid         bool
	Violations    []domain.SpecViolation
	Dockerfile    string
	ProfileScript string
	SpecHash      string
}

type imageAccess struct {
	tenantID    string
	p           authz.Principal
	tenantAdmin bool
	roles       map[string]string
}

func (s *CustomImageService) withAccess(ctx context.Context, fn func(q *sqlc.Queries, a imageAccess) error) error {
	sc, p, err := tenantAuth(ctx, authz.TenantRead)
	if err != nil {
		return err
	}
	return s.store.WithScope(ctx, sc, func(q *sqlc.Queries) error {
		a, err := newImageAccess(ctx, q, sc.TenantID, p)
		if err != nil {
			return err
		}
		return fn(q, a)
	})
}

func imageAccessFromRoles(tenantID string, p authz.Principal, tenantAdmin bool, rows []sqlc.ListProjectRolesOfUserRow) imageAccess {
	roles := make(map[string]string, len(rows))
	for _, r := range rows {
		roles[r.ProjectID] = r.Role
	}
	return imageAccess{tenantID: tenantID, p: p, tenantAdmin: tenantAdmin, roles: roles}
}

func newImageAccess(ctx context.Context, q *sqlc.Queries, tenantID string, p authz.Principal) (imageAccess, error) {
	tenantAdmin := authz.CanTenant(p, authz.CustomImageManage) == nil
	rows, err := q.ListProjectRolesOfUser(ctx, sqlc.ListProjectRolesOfUserParams{TenantID: tenantID, UserID: p.UserID})
	if err != nil {
		return imageAccess{tenantID: tenantID, p: p, tenantAdmin: tenantAdmin, roles: map[string]string{}}, err
	}
	return imageAccessFromRoles(tenantID, p, tenantAdmin, rows), nil
}

func availableTo(img sqlc.CustomImage, projectID string) bool {
	return lifecycle.ImageAvailableTo(img, projectID)
}

func (a imageAccess) adminOf(img sqlc.CustomImage) bool {
	if a.tenantAdmin {
		return true
	}
	for pid, role := range a.roles {
		if role == authz.ProjectAdmin && availableTo(img, pid) {
			return true
		}
	}
	return false
}

func (a imageAccess) visible(img sqlc.CustomImage) bool {
	if a.adminOf(img) {
		return true
	}
	if !img.PublishedRevision.Valid || img.Status != domain.CustomImageActive {
		return false
	}
	for pid := range a.roles {
		if availableTo(img, pid) {
			return true
		}
	}
	return false
}

func (a imageAccess) canManage(img sqlc.CustomImage) error {
	if !img.ProjectID.Valid {
		return authz.CanTenant(a.p, authz.CustomImageManage)
	}
	return authz.CanProject(a.p, a.roles[img.ProjectID.String], authz.ProjectManageCustomImages)
}

func (a imageAccess) anyProjectAdmin() bool {
	for _, role := range a.roles {
		if role == authz.ProjectAdmin {
			return true
		}
	}
	return false
}

func (a imageAccess) canReadRevisions(img sqlc.CustomImage) error {
	if !a.visible(img) {
		return errs.NotFound("custom image")
	}
	if !a.adminOf(img) {
		return a.canManage(img)
	}
	return nil
}

func listProjectRolesStep(ctx context.Context, tenantID, userID string, dst *[]sqlc.ListProjectRolesOfUserRow) func(q *sqlc.Queries) error {
	return func(q *sqlc.Queries) error {
		r, err := q.ListProjectRolesOfUser(ctx, sqlc.ListProjectRolesOfUserParams{
			TenantID: tenantID, UserID: userID,
		})
		if err != nil {
			return err
		}
		*dst = r
		return nil
	}
}

func (s *CustomImageService) loadImage(ctx context.Context, q *sqlc.Queries, a imageAccess, id string, forUpdate bool) (sqlc.CustomImage, error) {
	var img sqlc.CustomImage
	var err error
	if forUpdate {
		img, err = q.GetCustomImageForUpdate(ctx, sqlc.GetCustomImageForUpdateParams{TenantID: a.tenantID, ID: id})
	} else {
		img, err = q.GetCustomImage(ctx, sqlc.GetCustomImageParams{TenantID: a.tenantID, ID: id})
	}
	if err != nil {
		return img, notFoundOr(err, "custom image")
	}
	if !a.visible(img) {
		return img, errs.NotFound("custom image")
	}
	return img, nil
}

func buildImageView(r sqlc.CustomImage, latest, pending int32) (CustomImageView, error) {
	v := newCustomImageView(r, latest, pending)
	if len(r.Verification) > 0 {
		if err := json.Unmarshal(r.Verification, &v.Verify); err != nil {
			return CustomImageView{}, fmt.Errorf("decode verification of %s: %w", r.ID, err)
		}
	}
	return v, nil
}

func buildImageViews(rows []sqlc.CustomImage, sums []sqlc.CustomImageRevisionSummariesRow) ([]CustomImageView, error) {
	byID := make(map[string]sqlc.CustomImageRevisionSummariesRow, len(sums))
	for _, r := range sums {
		byID[r.CustomImageID] = r
	}
	out := make([]CustomImageView, 0, len(rows))
	for _, r := range rows {
		v, err := buildImageView(r, byID[r.ID].LatestRevision, byID[r.ID].PendingRevisions)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}

func imageView(ctx context.Context, q *sqlc.Queries, img sqlc.CustomImage) (CustomImageView, error) {
	sum, err := q.GetCustomImageRevisionSummary(ctx, sqlc.GetCustomImageRevisionSummaryParams{
		TenantID:      img.TenantID,
		CustomImageID: img.ID,
	})
	if err != nil {
		return CustomImageView{}, err
	}
	return buildImageView(img, sum.LatestRevision, sum.PendingRevisions)
}

func imageRevisionView(r sqlc.CustomImageRevision) (CustomImageRevisionView, error) {
	spec, err := domain.ParseCustomImageSpec(r.Spec)
	if err != nil {
		return CustomImageRevisionView{}, fmt.Errorf("decode spec of %s/%d: %w", r.CustomImageID, r.Revision, err)
	}
	return newCustomImageRevisionView(r, spec), nil
}

func imageBuildView(b sqlc.CustomImageBuild) (CustomImageBuildView, error) {
	v := newCustomImageBuildView(b)
	if err := json.Unmarshal(b.ScanSummary, &v.Summary); err != nil {
		return v, fmt.Errorf("decode scan summary of %s: %w", b.ID, err)
	}
	if err := json.Unmarshal(b.StrippedFiles, &v.Stripped); err != nil {
		return v, fmt.Errorf("decode stripped files of %s: %w", b.ID, err)
	}
	return v, nil
}

func imageBuildPageView(r sqlc.ListCustomImageBuildsPageRow) (CustomImageBuildView, error) {
	return imageBuildView(customImageBuildFromPageRow(r))
}

func renderSpec(spec domain.CustomImageSpec, secretScope string) (domain.RenderedImage, error) {
	r, violations, err := domain.RenderCustomImageWith(spec, secretScope)
	if errors.Is(err, domain.ErrSpecViolations) {
		return r, errs.New(errs.CodeImageSpecInvalid, "custom image spec is invalid").WithDetails(map[string]any{"violations": violations})
	}
	return r, err
}

func (s *CustomImageService) Render(ctx context.Context, spec domain.CustomImageSpec) (RenderResult, error) {
	sc, p, err := tenantAuth(ctx, authz.TenantRead)
	if err != nil {
		return RenderResult{}, fmt.Errorf("render custom image spec: %w", err)
	}
	readScope := store.Scope{TenantID: sc.TenantID, UserID: p.UserID, ReadOnly: true}
	tenantAdmin := authz.CanTenant(p, authz.CustomImageManage) == nil
	if !tenantAdmin {
		var roleRows []sqlc.ListProjectRolesOfUserRow
		if err := withScopeReadBatch(ctx, s.store, readScope, listProjectRolesStep(ctx, sc.TenantID, p.UserID, &roleRows)); err != nil {
			return RenderResult{}, fmt.Errorf("render custom image spec: %w", err)
		}
		a := imageAccessFromRoles(sc.TenantID, p, false, roleRows)
		if !a.anyProjectAdmin() {
			return RenderResult{}, fmt.Errorf("render custom image spec: %w", authz.CanTenant(p, authz.CustomImageManage))
		}
	}
	policy, _, err := loadTenantImageSwitches(ctx, s.store, readScope)
	if err != nil {
		return RenderResult{}, fmt.Errorf("render custom image spec: %w", err)
	}
	out := RenderResult{SpecHash: spec.Hash()}
	r, violations, err := domain.RenderCustomImageWith(spec, policy.SecretScanScope)
	switch {
	case errors.Is(err, domain.ErrSpecViolations):
		out.Violations = violations
	case err != nil:
		return RenderResult{}, fmt.Errorf("render custom image spec: %w", err)
	default:
		out.Valid, out.Dockerfile, out.ProfileScript = true, r.Dockerfile, r.ProfileScript
	}
	if out.Violations == nil {
		out.Violations = []domain.SpecViolation{}
	}
	return out, nil
}

func (s *CustomImageService) List(ctx context.Context, projectID string) ([]CustomImageView, error) {
	sc, p, err := tenantAuth(ctx, authz.TenantRead)
	if err != nil {
		return nil, fmt.Errorf("list custom images: %w", err)
	}
	readScope := store.Scope{TenantID: sc.TenantID, UserID: p.UserID, ReadOnly: true, RepeatableRead: true}
	tenantAdmin := authz.CanTenant(p, authz.CustomImageManage) == nil

	var (
		roleRows []sqlc.ListProjectRolesOfUserRow
		rows     []sqlc.CustomImage
		sums     []sqlc.CustomImageRevisionSummariesRow
	)
	steps := make([]func(q *sqlc.Queries) error, 0, 5)
	if !tenantAdmin {
		steps = append(steps, func(q *sqlc.Queries) error {
			r, err := q.ListProjectRolesOfUser(ctx, sqlc.ListProjectRolesOfUserParams{
				TenantID: sc.TenantID, UserID: p.UserID,
			})
			if err != nil {
				return err
			}
			roleRows = r
			return nil
		})
	}
	if projectID != "" {
		steps = append(steps,
			func(q *sqlc.Queries) error {
				_, err := q.GetProject(ctx, sqlc.GetProjectParams{TenantID: sc.TenantID, ID: projectID})
				return notFoundOr(err, "project")
			},
			func(q *sqlc.Queries) error {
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
			},
		)
	}
	steps = append(steps,
		func(q *sqlc.Queries) error {
			r, err := q.ListCustomImages(ctx, sc.TenantID)
			if err != nil {
				return err
			}
			rows = r
			return nil
		},
		func(q *sqlc.Queries) error {
			r, err := q.CustomImageRevisionSummaries(ctx, sc.TenantID)
			if err != nil {
				return err
			}
			sums = r
			return nil
		},
	)
	if err := withScopeReadBatch(ctx, s.store, readScope, steps...); err != nil {
		return nil, fmt.Errorf("list custom images: %w", err)
	}

	a := imageAccessFromRoles(sc.TenantID, p, tenantAdmin, roleRows)
	var keep []sqlc.CustomImage
	for _, r := range rows {
		if a.visible(r) && (projectID == "" || availableTo(r, projectID)) {
			keep = append(keep, r)
		}
	}
	out, err := buildImageViews(keep, sums)
	if err != nil {
		return nil, fmt.Errorf("list custom images: %w", err)
	}
	return out, nil
}

func (s *CustomImageService) Get(ctx context.Context, id string) (CustomImageView, error) {
	sc, p, err := tenantAuth(ctx, authz.TenantRead)
	if err != nil {
		return CustomImageView{}, fmt.Errorf("get custom image %s: %w", id, err)
	}
	readScope := store.Scope{TenantID: sc.TenantID, UserID: p.UserID, ReadOnly: true, RepeatableRead: true}
	tenantAdmin := authz.CanTenant(p, authz.CustomImageManage) == nil

	var (
		roleRows []sqlc.ListProjectRolesOfUserRow
		img      sqlc.CustomImage
		sum      sqlc.GetCustomImageRevisionSummaryRow
	)
	steps := make([]func(q *sqlc.Queries) error, 0, 3)
	if !tenantAdmin {
		steps = append(steps, func(q *sqlc.Queries) error {
			r, err := q.ListProjectRolesOfUser(ctx, sqlc.ListProjectRolesOfUserParams{
				TenantID: sc.TenantID, UserID: p.UserID,
			})
			if err != nil {
				return err
			}
			roleRows = r
			return nil
		})
	}
	steps = append(steps,
		func(q *sqlc.Queries) error {
			r, err := q.GetCustomImage(ctx, sqlc.GetCustomImageParams{TenantID: sc.TenantID, ID: id})
			if err != nil {
				return notFoundOr(err, "custom image")
			}
			a := imageAccessFromRoles(sc.TenantID, p, tenantAdmin, roleRows)
			if !a.visible(r) {
				return errs.NotFound("custom image")
			}
			img = r
			return nil
		},
		func(q *sqlc.Queries) error {
			r, err := q.GetCustomImageRevisionSummary(ctx, sqlc.GetCustomImageRevisionSummaryParams{
				TenantID:      sc.TenantID,
				CustomImageID: id,
			})
			if err != nil {
				return err
			}
			sum = r
			return nil
		},
	)
	if err := withScopeReadBatch(ctx, s.store, readScope, steps...); err != nil {
		return CustomImageView{}, fmt.Errorf("get custom image %s: %w", id, err)
	}

	view, err := buildImageView(img, sum.LatestRevision, sum.PendingRevisions)
	if err != nil {
		return CustomImageView{}, fmt.Errorf("get custom image %s: %w", id, err)
	}
	return view, nil
}

type CreateCustomImageInput struct {
	Key, Name, Description string
	ProjectID              string
	AllowedProjectIDs      []string
	AutoRebuild            *bool
	Spec                   domain.CustomImageSpec
}

func checkImageText(name, description *string) error {
	if name != nil && (*name == "" || utf8.RuneCountInString(*name) > 100) {
		return invalidArgument("name", errors.New("must be 1-100 characters"))
	}
	if description != nil && utf8.RuneCountInString(*description) > 500 {
		return invalidArgument("description", errors.New("must be at most 500 characters"))
	}
	return nil
}

func normalizeProjects(ctx context.Context, q *sqlc.Queries, tenantID string, projectIDs []string) ([]string, error) {
	out := slices.Clone(projectIDs)
	slices.Sort(out)
	out = slices.Compact(out)
	if out == nil {
		return []string{}, nil
	}
	n, err := q.CountTenantProjects(ctx, sqlc.CountTenantProjectsParams{TenantID: tenantID, ProjectIds: out})
	if err != nil {
		return nil, err
	}
	if n != int64(len(out)) {
		return nil, invalidArgument("allowed_project_ids", errors.New("unknown project"))
	}
	return out, nil
}

func (s *CustomImageService) newRevision(ctx context.Context, q *sqlc.Queries, a imageAccess, img sqlc.CustomImage, number int32,
	spec domain.CustomImageSpec, rendered domain.RenderedImage,
) (sqlc.CustomImageRevision, error) {
	view, err := loadView(ctx, q, a.tenantID)
	if err != nil {
		return sqlc.CustomImageRevision{}, err
	}
	policy, err := domain.ParseImagePolicy(view.row.ImagePolicy)
	if err != nil {
		return sqlc.CustomImageRevision{}, err
	}
	approval := domain.InitialRevisionApproval(img.ProjectID.Valid, policy.RequireProjectApproval, authz.CanTenant(a.p, authz.CustomImageApprove) == nil)
	arg := sqlc.CreateCustomImageRevisionParams{
		TenantID: a.tenantID, ProjectID: img.ProjectID, CustomImageID: img.ID, Revision: number,
		Spec: spec.CanonicalJSON(), SpecHash: spec.Hash(), Dockerfile: rendered.Dockerfile, ApprovalStatus: approval,
		CreatedBy: text(a.p.UserID),
	}
	if approval == domain.ApprovalApproved {
		arg.ReviewedBy, arg.ReviewedAt = text(a.p.UserID), pgtype.Timestamptz{Time: time.Now().UTC(), Valid: true}
	}
	return q.CreateCustomImageRevision(ctx, arg)
}

func (s *CustomImageService) Create(ctx context.Context, in CreateCustomImageInput) (CustomImageView, error) {
	if !domain.ValidCustomImageKey(in.Key) {
		return CustomImageView{}, invalidArgument("key", errors.New("must be lowercase letters, digits and hyphens (at most 63)"))
	}
	if err := checkImageText(&in.Name, &in.Description); err != nil {
		return CustomImageView{}, err
	}
	if in.ProjectID != "" && len(in.AllowedProjectIDs) > 0 {
		return CustomImageView{}, invalidArgument("allowed_project_ids", errors.New("only tenant-wide images have allowed projects"))
	}
	var out CustomImageView
	err := s.withWrite(ctx, func(q *sqlc.Queries, a imageAccess) error {
		scope, err := tenantSecretScanScope(ctx, q, a.tenantID)
		if err != nil {
			return err
		}
		rendered, err := renderSpec(in.Spec, scope)
		if err != nil {
			return err
		}
		if in.ProjectID == "" {
			if err := authz.CanTenant(a.p, authz.CustomImageManage); err != nil {
				return err
			}
		} else {
			if err := projectVisible(ctx, q, a.tenantID, in.ProjectID, a.p); err != nil {
				return err
			}
			if err := authz.CanProject(a.p, a.roles[in.ProjectID], authz.ProjectManageCustomImages); err != nil {
				return err
			}
		}
		allowed, err := normalizeProjects(ctx, q, a.tenantID, in.AllowedProjectIDs)
		if err != nil {
			return err
		}
		view, err := loadView(ctx, q, a.tenantID)
		if err != nil {
			return err
		}
		if err := checkCustomImageQuota(ctx, q, a.tenantID, in.ProjectID, view.Quotas.CustomImages); err != nil {
			return err
		}
		autoRebuild := true
		if in.AutoRebuild != nil {
			autoRebuild = *in.AutoRebuild
		}
		arg := sqlc.CreateCustomImageParams{
			ID: ids.New(ids.CustomImage), TenantID: a.tenantID, Key: in.Key, Name: in.Name, Description: in.Description,
			AutoRebuild: autoRebuild, AllowedProjectIds: allowed, CreatedBy: text(a.p.UserID),
		}
		if in.ProjectID != "" {
			arg.ProjectID = text(in.ProjectID)
		}
		img, err := q.CreateCustomImage(ctx, arg)
		if err != nil {
			return conflictOr(err, "a custom image with this key already exists", "key")
		}
		rev, err := s.newRevision(ctx, q, a, img, 1, in.Spec, rendered)
		if err != nil {
			return err
		}
		if out, err = imageView(ctx, q, img); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "createCustomImage", ResourceType: "custom_image", ResourceID: img.ID,
			Params: map[string]any{
				"key": img.Key, "name": img.Name, "project_id": in.ProjectID, "allowed_project_ids": allowed,
				"revision": rev.Revision, "spec_hash": rev.SpecHash, "approval_status": rev.ApprovalStatus,
			},
		})
	})
	if err != nil {
		return CustomImageView{}, fmt.Errorf("create custom image: %w", err)
	}
	return out, nil
}

type UpdateCustomImageInput struct {
	Name, Description *string
	AllowedProjectIDs *[]string
	AutoRebuild       *bool
	Verification      *CustomImageVerification
}

func (s *CustomImageService) Update(ctx context.Context, id string, in UpdateCustomImageInput) (CustomImageView, error) {
	if err := checkImageText(in.Name, in.Description); err != nil {
		return CustomImageView{}, err
	}
	var out CustomImageView
	err := s.withWrite(ctx, func(q *sqlc.Queries, a imageAccess) error {
		img, err := s.loadImage(ctx, q, a, id, true)
		if err != nil {
			return err
		}
		if err := a.canManage(img); err != nil {
			return err
		}
		arg := sqlc.UpdateCustomImageParams{TenantID: a.tenantID, ID: id}
		changed := map[string]any{}
		if in.Name != nil {
			arg.Name, changed["name"] = text(*in.Name), *in.Name
		}
		if in.Description != nil {
			arg.Description, changed["description"] = text(*in.Description), true
		}
		if in.AutoRebuild != nil {
			arg.AutoRebuild, changed["auto_rebuild"] = pgtype.Bool{Bool: *in.AutoRebuild, Valid: true}, *in.AutoRebuild
		}
		checkImg := img
		if in.AllowedProjectIDs != nil {
			if img.ProjectID.Valid && len(*in.AllowedProjectIDs) > 0 {
				return invalidArgument("allowed_project_ids", errors.New("only tenant-wide images have allowed projects"))
			}
			allowed, err := normalizeProjects(ctx, q, a.tenantID, *in.AllowedProjectIDs)
			if err != nil {
				return err
			}
			arg.AllowedProjectIds, changed["allowed_project_ids"] = allowed, allowed
			checkImg.AllowedProjectIds = allowed
		}
		if in.Verification != nil {
			if err := checkVerification(ctx, q, a.tenantID, checkImg, *in.Verification); err != nil {
				return err
			}
			if arg.Verification, err = json.Marshal(in.Verification); err != nil {
				return err
			}
			changed["verification"] = *in.Verification
		} else if in.AllowedProjectIDs != nil && len(img.Verification) > 0 {
			var existing CustomImageVerification
			if err := json.Unmarshal(img.Verification, &existing); err == nil && existing.ProjectID != "" && !availableTo(checkImg, existing.ProjectID) {
				return invalidArgument("verification.project_id", errors.New("existing verification project is no longer allowed; update or clear verification"))
			}
		}
		img, err = q.UpdateCustomImage(ctx, arg)
		if err != nil {
			return err
		}
		if out, err = imageView(ctx, q, img); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{Action: "updateCustomImage", ResourceType: "custom_image", ResourceID: id, Params: changed})
	})
	if err != nil {
		return CustomImageView{}, fmt.Errorf("update custom image %s: %w", id, err)
	}
	return out, nil
}

func checkVerification(ctx context.Context, q *sqlc.Queries, tenantID string, img sqlc.CustomImage, v CustomImageVerification) error {
	if v.ProjectID == "" && v.OwnerID == "" {
		if v.InstanceClass != "" {
			if img.ProjectID.Valid && img.ProjectID.String != "" {
				_, err := resolveInstanceClass(ctx, q, tenantID, img.ProjectID.String, v.InstanceClass)
				return err
			}
			return invalidArgument("verification", errors.New("instance_class requires project_id and owner_id"))
		}
		return nil
	}
	if v.ProjectID == "" || v.OwnerID == "" {
		return invalidArgument("verification", errors.New("project_id and owner_id must be set together"))
	}
	if !availableTo(img, v.ProjectID) {
		return invalidArgument("verification.project_id", errors.New("the image is not available to this project"))
	}
	if _, err := q.GetProject(ctx, sqlc.GetProjectParams{TenantID: tenantID, ID: v.ProjectID}); errors.Is(err, pgx.ErrNoRows) {
		return invalidArgument("verification.project_id", errors.New("unknown project"))
	} else if err != nil {
		return err
	}
	_, err := q.GetProjectMemberRole(ctx, sqlc.GetProjectMemberRoleParams{TenantID: tenantID, ProjectID: v.ProjectID, UserID: v.OwnerID})
	if errors.Is(err, pgx.ErrNoRows) {
		return invalidArgument("verification.owner_id", errors.New("the owner must be a member of the project"))
	}
	if err != nil || v.InstanceClass == "" {
		return err
	}
	_, err = resolveInstanceClass(ctx, q, tenantID, v.ProjectID, v.InstanceClass)
	return err
}

func (s *CustomImageService) Delete(ctx context.Context, id string) error {
	err := s.withWrite(ctx, func(q *sqlc.Queries, a imageAccess) error {
		img, err := s.loadImage(ctx, q, a, id, true)
		if err != nil {
			return err
		}
		if err := a.canManage(img); err != nil {
			return err
		}
		n, err := q.CountCustomImageInstances(ctx, sqlc.CountCustomImageInstancesParams{TenantID: a.tenantID, CustomImageID: id})
		if err != nil {
			return err
		}
		if n > 0 {
			return errs.New(errs.CodeImageInUse, "the custom image is used by instances").WithDetails(map[string]any{"instances": n})
		}
		if err := q.ClearPurgedCustomImageRefs(ctx, sqlc.ClearPurgedCustomImageRefsParams{TenantID: a.tenantID, CustomImageID: id}); err != nil {
			return err
		}
		if _, err := q.DeleteCustomImage(ctx, sqlc.DeleteCustomImageParams{TenantID: a.tenantID, ID: id}); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "deleteCustomImage", ResourceType: "custom_image", ResourceID: id,
			Params: map[string]any{"key": img.Key, "project_id": img.ProjectID.String},
		})
	})
	if err != nil {
		return fmt.Errorf("delete custom image %s: %w", id, err)
	}
	return nil
}

func (s *CustomImageService) ListRevisions(ctx context.Context, id string) ([]CustomImageRevisionView, error) {
	sc, p, err := tenantAuth(ctx, authz.TenantRead)
	if err != nil {
		return nil, fmt.Errorf("list revisions of %s: %w", id, err)
	}
	readScope := store.Scope{TenantID: sc.TenantID, UserID: p.UserID, ReadOnly: true, RepeatableRead: true}
	tenantAdmin := authz.CanTenant(p, authz.CustomImageManage) == nil

	var (
		roleRows []sqlc.ListProjectRolesOfUserRow
		rows     []sqlc.CustomImageRevision
	)
	steps := make([]func(q *sqlc.Queries) error, 0, 3)
	if !tenantAdmin {
		steps = append(steps, listProjectRolesStep(ctx, sc.TenantID, p.UserID, &roleRows))
	}
	steps = append(steps,
		func(q *sqlc.Queries) error {
			img, err := q.GetCustomImage(ctx, sqlc.GetCustomImageParams{TenantID: sc.TenantID, ID: id})
			if err != nil {
				return notFoundOr(err, "custom image")
			}
			a := imageAccessFromRoles(sc.TenantID, p, tenantAdmin, roleRows)
			return a.canReadRevisions(img)
		},
		func(q *sqlc.Queries) error {
			r, err := q.ListCustomImageRevisions(ctx, sqlc.ListCustomImageRevisionsParams{
				TenantID:      sc.TenantID,
				CustomImageID: id,
			})
			if err != nil {
				return err
			}
			rows = r
			return nil
		},
	)
	if err := withScopeReadBatch(ctx, s.store, readScope, steps...); err != nil {
		return nil, fmt.Errorf("list revisions of %s: %w", id, err)
	}

	out := make([]CustomImageRevisionView, 0, len(rows))
	for _, r := range rows {
		v, err := imageRevisionView(r)
		if err != nil {
			return nil, fmt.Errorf("list revisions of %s: %w", id, err)
		}
		out = append(out, v)
	}
	return out, nil
}

func getImageRevision(ctx context.Context, q *sqlc.Queries, tenantID, id string, revision int32, forUpdate bool) (sqlc.CustomImageRevision, error) {
	var r sqlc.CustomImageRevision
	var err error
	if forUpdate {
		r, err = q.GetCustomImageRevisionForUpdate(ctx, sqlc.GetCustomImageRevisionForUpdateParams{TenantID: tenantID, CustomImageID: id, Revision: revision})
	} else {
		r, err = q.GetCustomImageRevision(ctx, sqlc.GetCustomImageRevisionParams{TenantID: tenantID, CustomImageID: id, Revision: revision})
	}
	return r, notFoundOr(err, "custom image revision")
}

func (s *CustomImageService) GetRevision(ctx context.Context, id string, revision int32) (CustomImageRevisionView, error) {
	sc, p, err := tenantAuth(ctx, authz.TenantRead)
	if err != nil {
		return CustomImageRevisionView{}, fmt.Errorf("get revision %s/%d: %w", id, revision, err)
	}
	readScope := store.Scope{TenantID: sc.TenantID, UserID: p.UserID, ReadOnly: true, RepeatableRead: true}
	tenantAdmin := authz.CanTenant(p, authz.CustomImageManage) == nil

	var (
		roleRows    []sqlc.ListProjectRolesOfUserRow
		rev         sqlc.CustomImageRevision
		revNotFound bool
	)
	steps := make([]func(q *sqlc.Queries) error, 0, 3)
	if !tenantAdmin {
		steps = append(steps, listProjectRolesStep(ctx, sc.TenantID, p.UserID, &roleRows))
	}
	steps = append(steps,
		func(q *sqlc.Queries) error {
			img, err := q.GetCustomImage(ctx, sqlc.GetCustomImageParams{TenantID: sc.TenantID, ID: id})
			if err != nil {
				return notFoundOr(err, "custom image")
			}
			a := imageAccessFromRoles(sc.TenantID, p, tenantAdmin, roleRows)
			return a.canReadRevisions(img)
		},
		func(q *sqlc.Queries) error {
			r, err := q.GetCustomImageRevision(ctx, sqlc.GetCustomImageRevisionParams{
				TenantID:      sc.TenantID,
				CustomImageID: id,
				Revision:      revision,
			})
			if errors.Is(err, pgx.ErrNoRows) {
				revNotFound = true
				return nil
			}
			if err != nil {
				return err
			}
			rev = r
			return nil
		},
	)
	if err := withScopeReadBatch(ctx, s.store, readScope, steps...); err != nil {
		return CustomImageRevisionView{}, fmt.Errorf("get revision %s/%d: %w", id, revision, err)
	}
	if revNotFound {
		return CustomImageRevisionView{}, fmt.Errorf("get revision %s/%d: %w", id, revision, errs.NotFound("custom image revision"))
	}

	out, err := imageRevisionView(rev)
	if err != nil {
		return CustomImageRevisionView{}, fmt.Errorf("get revision %s/%d: %w", id, revision, err)
	}
	return out, nil
}

func (s *CustomImageService) CreateRevision(ctx context.Context, id string, spec domain.CustomImageSpec) (CustomImageRevisionView, error) {
	var out CustomImageRevisionView
	err := s.withWrite(ctx, func(q *sqlc.Queries, a imageAccess) error {
		img, err := s.loadImage(ctx, q, a, id, true)
		if err != nil {
			return err
		}
		if err := a.canManage(img); err != nil {
			return err
		}
		scope, err := tenantSecretScanScope(ctx, q, a.tenantID)
		if err != nil {
			return err
		}
		rendered, err := renderSpec(spec, scope)
		if err != nil {
			return err
		}
		latest, err := q.GetLatestCustomImageRevision(ctx, sqlc.GetLatestCustomImageRevisionParams{TenantID: a.tenantID, CustomImageID: id})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if err == nil && latest.SpecHash == spec.Hash() {
			return errs.New(errs.CodeConflict, "the spec is identical to the latest revision").
				WithDetails(map[string]any{"revision": latest.Revision})
		}
		number, err := q.NextCustomImageRevision(ctx, sqlc.NextCustomImageRevisionParams{TenantID: a.tenantID, CustomImageID: id})
		if err != nil {
			return err
		}
		rev, err := s.newRevision(ctx, q, a, img, number, spec, rendered)
		if err != nil {
			return err
		}
		if out, err = imageRevisionView(rev); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "createCustomImageRevision", ResourceType: "custom_image", ResourceID: id,
			Params: map[string]any{"revision": rev.Revision, "spec_hash": rev.SpecHash, "approval_status": rev.ApprovalStatus},
		})
	})
	if err != nil {
		return CustomImageRevisionView{}, fmt.Errorf("create revision of %s: %w", id, err)
	}
	return out, nil
}

func (s *CustomImageService) ReviewRevision(ctx context.Context, id string, revision int32, approve bool, reason string) (CustomImageRevisionView, error) {
	if !approve && (reason == "" || utf8.RuneCountInString(reason) > 500) {
		return CustomImageRevisionView{}, invalidArgument("reason", errors.New("must be 1-500 characters"))
	}
	action := "approveCustomImageRevision"
	if !approve {
		action = "rejectCustomImageRevision"
	}
	var out CustomImageRevisionView
	err := s.withWrite(ctx, func(q *sqlc.Queries, a imageAccess) error {
		if _, err := s.loadImage(ctx, q, a, id, true); err != nil {
			return err
		}
		if err := authz.CanTenant(a.p, authz.CustomImageApprove); err != nil {
			return err
		}
		cur, err := getImageRevision(ctx, q, a.tenantID, id, revision, true)
		if err != nil {
			return err
		}
		next, err := domain.ReviewRevision(cur.ApprovalStatus, approve)
		if errors.Is(err, domain.ErrRevisionNotPending) {
			return errs.New(errs.CodeInvalidState, "the revision is not pending approval").
				WithDetails(map[string]any{"approval_status": cur.ApprovalStatus})
		}
		if err != nil {
			return err
		}
		if approve {
			reason = ""
		}
		r, err := q.ReviewCustomImageRevision(ctx, sqlc.ReviewCustomImageRevisionParams{
			ApprovalStatus: next, ReviewedBy: text(a.p.UserID), RejectReason: reason,
			TenantID: a.tenantID, CustomImageID: id, Revision: revision,
		})
		if err != nil {
			return err
		}
		if out, err = imageRevisionView(r); err != nil {
			return err
		}
		params := map[string]any{"revision": revision, "spec_hash": r.SpecHash}
		if !approve {
			params["reason"] = reason
		}
		return s.audit.Record(ctx, q, audit.Entry{Action: action, ResourceType: "custom_image", ResourceID: id, Params: params})
	})
	if err != nil {
		return CustomImageRevisionView{}, fmt.Errorf("review revision %s/%d: %w", id, revision, err)
	}
	return out, nil
}

type BuildInput struct {
	Revision         int32
	RuntimeVersionID string
}

func (s *CustomImageService) Build(ctx context.Context, id string, in BuildInput) (CustomImageBuildView, error) {
	var out CustomImageBuildView
	err := s.withWrite(ctx, func(q *sqlc.Queries, a imageAccess) error {
		img, err := s.loadImage(ctx, q, a, id, true)
		if err != nil {
			return err
		}
		if err := a.canManage(img); err != nil {
			return err
		}
		if !s.buildEnabled {
			return errs.New(errs.CodeBuildServiceUnavailable, "the image build service is not enabled")
		}
		var rev sqlc.CustomImageRevision
		switch {
		case in.Revision > 0:
			rev, err = getImageRevision(ctx, q, a.tenantID, id, in.Revision, false)
		case img.PublishedRevision.Valid:
			rev, err = getImageRevision(ctx, q, a.tenantID, id, img.PublishedRevision.Int32, false)
		default:
			rev, err = q.GetLatestCustomImageRevision(ctx, sqlc.GetLatestCustomImageRevisionParams{TenantID: a.tenantID, CustomImageID: id})
		}
		if err != nil {
			return err
		}
		if !domain.RevisionBuildable(rev.ApprovalStatus) {
			return errs.New(errs.CodeInvalidState, "a rejected revision cannot be built").WithDetails(map[string]any{"revision": rev.Revision})
		}
		if err := checkBuildBeforeApproval(ctx, q, a.tenantID, rev); err != nil {
			return err
		}
		var rv sqlc.RuntimeVersion
		if in.RuntimeVersionID != "" {
			rv, err = q.GetPublishedRuntimeVersion(ctx, in.RuntimeVersionID)
			if errors.Is(err, pgx.ErrNoRows) {
				return invalidArgument("runtime_version_id", errors.New("must be a published runtime version"))
			}
		} else {
			rv, err = q.GetDefaultRuntimeVersion(ctx)
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNoDefaultRuntime
			}
		}
		if err != nil {
			return err
		}
		settings, err := imageBuildSettings(ctx, q)
		if err != nil {
			return err
		}
		used, limit, err := buildMinutesUsed(ctx, q, a.tenantID, s.now())
		if err != nil {
			return err
		}
		if domain.BuildMinutesExceeded(used, limit) {
			return errs.New(errs.CodeQuotaExceeded, "the monthly image build minutes quota is used up").WithDetails(map[string]any{
				"scope": "tenant", "quota": "image_build_minutes", "limit": *limit, "used_seconds": used,
			})
		}
		baseImageRef := rv.ImageRef
		spec, err := domain.ParseCustomImageSpec(rev.Spec)
		if err != nil {
			return err
		}
		sel, custom, err := spec.SelectedProviders()
		if err != nil {
			return errs.New(errs.CodeInvalidState, "the revision has invalid provider selection").
				WithDetails(map[string]any{"revision": rev.Revision})
		}
		if custom {
			variantKey := domain.RuntimeVariantKey(sel)
			if variantKey != domain.RuntimeVariantFull {
				v, verr := q.GetRuntimeVersionVariant(ctx, sqlc.GetRuntimeVersionVariantParams{
					RuntimeVersionID: rv.ID, VariantKey: variantKey, Platform: settings.Platforms[0],
				})
				switch {
				case verr == nil:
					baseImageRef = v.ImageRef
				case errors.Is(verr, pgx.ErrNoRows):
					missingProvider := len(rv.CliOrder) == 0
					for _, p := range sel {
						if !slices.Contains(rv.CliOrder, p) {
							missingProvider = true
							break
						}
					}
					if missingProvider {
						return errs.New(errs.CodeInvalidState, "the selected runtime version does not support modular provider variants").
							WithDetails(map[string]any{"reason": "runtime_variants_unsupported", "runtime_version_id": rv.ID, "variant": variantKey})
					}
					if !s.builds.CanSynthesizeVariants() {
						return errs.New(errs.CodeBuildServiceUnavailable, "modular runtime variant synthesis is not configured")
					}
				default:
					return verr
				}
			}
		}
		if latest, lerr := q.GetLatestImageBuildFor(ctx, sqlc.GetLatestImageBuildForParams{
			TenantID: a.tenantID, CustomImageID: id, Revision: rev.Revision, RuntimeVersionID: rv.ID, Platform: settings.Platforms[0],
		}); lerr == nil && domain.BuildInProgress(latest.Status) {
			return errs.New(errs.CodeConflict, "a build of this revision and runtime is already in progress").
				WithDetails(map[string]any{"build_id": latest.ID, "revision": rev.Revision, "runtime_version_id": rv.ID})
		} else if lerr != nil && !errors.Is(lerr, pgx.ErrNoRows) {
			return lerr
		}
		b, err := q.CreateCustomImageBuild(ctx, sqlc.CreateCustomImageBuildParams{
			ID: ids.New(ids.CustomImageBuild), TenantID: a.tenantID, ProjectID: img.ProjectID, CustomImageID: id,
			Revision: rev.Revision, RuntimeVersionID: rv.ID, BaseImageRef: baseImageRef, Platform: settings.Platforms[0],
			Trigger: domain.BuildTriggerManual, CreatedBy: text(a.p.UserID),
		})
		if isUniqueViolation(err) {
			return errs.New(errs.CodeConflict, "a build of this revision and runtime is already in progress").
				WithDetails(map[string]any{"revision": rev.Revision, "runtime_version_id": rv.ID})
		}
		if err != nil {
			return err
		}
		if out, err = imageBuildView(b); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "buildCustomImage", ResourceType: "custom_image", ResourceID: id,
			Params: map[string]any{"build_id": b.ID, "revision": b.Revision, "runtime_version_id": b.RuntimeVersionID, "platform": b.Platform},
		})
	})
	if err != nil {
		return CustomImageBuildView{}, fmt.Errorf("build custom image %s: %w", id, err)
	}
	if s.enqueueBuild != nil {
		_ = s.enqueueBuild(ctx)
	}
	return out, nil
}

func (s *CustomImageService) ListBuilds(ctx context.Context, id string, pageSize int, pageToken string) (*CustomImageBuildPage, error) {
	beforeAt, beforeID, size, err := pageArgs(pageToken, pageSize)
	if err != nil {
		return nil, err
	}
	sc, p, err := tenantAuth(ctx, authz.TenantRead)
	if err != nil {
		return nil, fmt.Errorf("list builds of %s: %w", id, err)
	}
	readScope := store.Scope{TenantID: sc.TenantID, UserID: p.UserID, ReadOnly: true, RepeatableRead: true}
	tenantAdmin := authz.CanTenant(p, authz.CustomImageManage) == nil

	var (
		roleRows []sqlc.ListProjectRolesOfUserRow
		rows     []sqlc.ListCustomImageBuildsPageRow
	)
	steps := make([]func(q *sqlc.Queries) error, 0, 3)
	if !tenantAdmin {
		steps = append(steps, listProjectRolesStep(ctx, sc.TenantID, p.UserID, &roleRows))
	}
	steps = append(steps,
		func(q *sqlc.Queries) error {
			img, err := q.GetCustomImage(ctx, sqlc.GetCustomImageParams{TenantID: sc.TenantID, ID: id})
			if err != nil {
				return notFoundOr(err, "custom image")
			}
			a := imageAccessFromRoles(sc.TenantID, p, tenantAdmin, roleRows)
			if !a.visible(img) {
				return errs.NotFound("custom image")
			}
			return a.canManage(img)
		},
		func(q *sqlc.Queries) error {
			r, err := q.ListCustomImageBuildsPage(ctx, sqlc.ListCustomImageBuildsPageParams{
				TenantID: sc.TenantID, CustomImageID: id, BeforeCreatedAt: beforeAt, BeforeID: beforeID, PageLimit: pageLimit(size),
			})
			if err != nil {
				return err
			}
			rows = r
			return nil
		},
	)
	if err := withScopeReadBatch(ctx, s.store, readScope, steps...); err != nil {
		return nil, fmt.Errorf("list builds of %s: %w", id, err)
	}
	page, err := buildPageErr(rows, size,
		func(r sqlc.ListCustomImageBuildsPageRow) (time.Time, string) { return r.CreatedAt.Time, r.ID },
		imageBuildPageView,
	)
	if err != nil {
		return nil, fmt.Errorf("list builds of %s: %w", id, err)
	}
	return &page, nil
}

func (s *CustomImageService) GetBuild(ctx context.Context, buildID string) (CustomImageBuildView, error) {
	sc, p, err := tenantAuth(ctx, authz.TenantRead)
	if err != nil {
		return CustomImageBuildView{}, fmt.Errorf("get build %s: %w", buildID, err)
	}
	readScope := store.Scope{TenantID: sc.TenantID, UserID: p.UserID, ReadOnly: true}
	tenantAdmin := authz.CanTenant(p, authz.CustomImageManage) == nil

	var (
		roleRows      []sqlc.ListProjectRolesOfUserRow
		b             sqlc.CustomImageBuild
		buildNotFound bool
	)
	stage1 := make([]func(q *sqlc.Queries) error, 0, 2)
	if !tenantAdmin {
		stage1 = append(stage1, listProjectRolesStep(ctx, sc.TenantID, p.UserID, &roleRows))
	}
	stage1 = append(stage1, func(q *sqlc.Queries) error {
		got, err := q.GetCustomImageBuild(ctx, sqlc.GetCustomImageBuildParams{TenantID: sc.TenantID, ID: buildID})
		if errors.Is(err, pgx.ErrNoRows) {
			buildNotFound = true
			return nil
		}
		if err != nil {
			return err
		}
		b = got
		return nil
	})
	if err := withScopeReadBatch(ctx, s.store, readScope, stage1...); err != nil {
		return CustomImageBuildView{}, fmt.Errorf("get build %s: %w", buildID, err)
	}
	if buildNotFound {
		return CustomImageBuildView{}, fmt.Errorf("get build %s: %w", buildID, errs.NotFound("custom image build"))
	}

	var (
		img         sqlc.CustomImage
		imgNotFound bool
	)
	if err := withScopeReadBatch(ctx, s.store, readScope, func(q *sqlc.Queries) error {
		got, err := q.GetCustomImage(ctx, sqlc.GetCustomImageParams{TenantID: sc.TenantID, ID: b.CustomImageID})
		if errors.Is(err, pgx.ErrNoRows) {
			imgNotFound = true
			return nil
		}
		if err != nil {
			return err
		}
		img = got
		return nil
	}); err != nil {
		return CustomImageBuildView{}, fmt.Errorf("get build %s: %w", buildID, err)
	}
	a := imageAccessFromRoles(sc.TenantID, p, tenantAdmin, roleRows)
	if imgNotFound || !a.visible(img) {
		return CustomImageBuildView{}, fmt.Errorf("get build %s: %w", buildID, errs.NotFound("custom image build"))
	}
	if err := a.canManage(img); err != nil {
		return CustomImageBuildView{}, fmt.Errorf("get build %s: %w", buildID, err)
	}
	out, err := imageBuildView(b)
	if err != nil {
		return CustomImageBuildView{}, fmt.Errorf("get build %s: %w", buildID, err)
	}
	return out, nil
}

func checkCustomImageQuota(ctx context.Context, q *sqlc.Queries, tenantID, projectID string, tenantLimit *int64) error {
	if tenantLimit != nil {
		n, err := q.CountCustomImages(ctx, tenantID)
		if err != nil {
			return err
		}
		if domain.CustomImageLimitExceeded(n, tenantLimit) {
			return errs.New(errs.CodeQuotaExceeded, "custom image limit reached").
				WithDetails(map[string]any{"scope": "tenant", "quota": "custom_images", "limit": *tenantLimit})
		}
	}
	if projectID == "" {
		return nil
	}
	project, err := q.GetProject(ctx, sqlc.GetProjectParams{TenantID: tenantID, ID: projectID})
	if err != nil {
		return err
	}
	limits, err := domain.ParseLimits(project.QuotaOverrides)
	if err != nil {
		return fmt.Errorf("project %s quota: %w", projectID, err)
	}
	if limits.CustomImages == nil {
		return nil
	}
	n, err := q.CountProjectCustomImages(ctx, sqlc.CountProjectCustomImagesParams{TenantID: tenantID, ProjectID: projectID})
	if err != nil {
		return err
	}
	if domain.CustomImageLimitExceeded(n, limits.CustomImages) {
		return errs.New(errs.CodeQuotaExceeded, "project custom image limit reached").
			WithDetails(map[string]any{"scope": "project", "project_id": projectID, "quota": "custom_images", "limit": *limits.CustomImages})
	}
	return nil
}
