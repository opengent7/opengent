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
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pkg/pagination"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// CustomImageService 管理自定义镜像（PRD §9.6，D-081，plan-custom-images.md CI1）：镜像定义、不可变修订与审批、
// 规范预览与构建记录。构建的执行、仓库与实例接入在后续 PR（CI2–CI5）。
//
// 权限（plan 3.1）：租户管理员管理租户公用镜像、审批项目自用镜像的修订；项目管理员管理本项目的项目自用镜像（修订需要
// 审批），只读查看对其项目可用的租户公用镜像；项目成员只看到已发布、未弃用且对所在项目可用的镜像。
type CustomImageService struct {
	store        Store
	audit        *audit.Recorder
	buildEnabled bool
	// builds 与 enqueueBuild 由 SetBuilds 注入（构建服务开启时）：取消时通知构建机、新构建立即触发派发。
	builds       *ImageBuildService
	enqueueBuild func(context.Context) error
}

// NewCustomImageService 创建 CustomImageService。buildEnabled 是部署配置 image_build.enabled。
func NewCustomImageService(s Store, rec *audit.Recorder, buildEnabled bool) *CustomImageService {
	return &CustomImageService{store: s, audit: rec, buildEnabled: buildEnabled}
}

// CustomImageVerification 是在线验证使用的项目、所有者与实例规格（CI4，plan 6.3）。
type CustomImageVerification struct {
	ProjectID     string `json:"project_id,omitempty"`
	OwnerID       string `json:"owner_id,omitempty"`
	InstanceClass string `json:"instance_class,omitempty"`
}

// CustomImageView 是镜像与其修订摘要。
type CustomImageView struct {
	sqlc.CustomImage
	LatestRevision   int32
	PendingRevisions int32
	Verify           CustomImageVerification
}

// CustomImageRevisionView 是修订与解析后的规范。
type CustomImageRevisionView struct {
	sqlc.CustomImageRevision
	SpecDoc domain.CustomImageSpec
}

// CustomImageBuildView 是构建记录与解析后的扫描摘要、去除的文件。
type CustomImageBuildView struct {
	sqlc.CustomImageBuild
	Summary  map[string]any
	Stripped []string
	Waiver   *CustomImageScanWaiver
}

// CustomImageBuildPage 是一页构建记录。
type CustomImageBuildPage struct {
	Items         []CustomImageBuildView
	NextPageToken string
}

// RenderResult 是规范的校验与渲染结果。
type RenderResult struct {
	Valid         bool
	Violations    []domain.SpecViolation
	Dockerfile    string
	ProfileScript string
	SpecHash      string
}

// imageAccess 是调用者在当前租户中的身份与项目角色。
type imageAccess struct {
	tenantID    string
	p           authz.Principal
	tenantAdmin bool
	roles       map[string]string
}

func (s *CustomImageService) withAccess(ctx context.Context, fn func(q *sqlc.Queries, a imageAccess) error) error {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return err
	}
	if err := authz.CanTenant(p, authz.TenantRead); err != nil {
		return err
	}
	return s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		a, err := newImageAccess(ctx, q, sc.TenantID, p)
		if err != nil {
			return err
		}
		return fn(q, a)
	})
}

// newImageAccess 读取调用者的项目角色。
func newImageAccess(ctx context.Context, q *sqlc.Queries, tenantID string, p authz.Principal) (imageAccess, error) {
	a := imageAccess{tenantID: tenantID, p: p, tenantAdmin: authz.CanTenant(p, authz.CustomImageManage) == nil, roles: map[string]string{}}
	rows, err := q.ListProjectRolesOfUser(ctx, sqlc.ListProjectRolesOfUserParams{TenantID: tenantID, UserID: p.UserID})
	if err != nil {
		return a, err
	}
	for _, r := range rows {
		a.roles[r.ProjectID] = r.Role
	}
	return a, nil
}

// availableTo 报告镜像能否被项目使用：项目自用镜像只属于自己的项目；租户公用镜像按可用项目（空表示全部）。
func availableTo(img sqlc.CustomImage, projectID string) bool {
	if img.ProjectID.Valid {
		return img.ProjectID.String == projectID
	}
	return len(img.AllowedProjectIds) == 0 || slices.Contains(img.AllowedProjectIds, projectID)
}

// adminOf 报告调用者是否是租户管理员，或是镜像可用的某个项目的项目管理员（能查看规范与修订）。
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

// visible 报告镜像元数据对调用者是否可见（plan 3.1）。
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

// canManage 判定调用者能否维护镜像：租户公用镜像由租户管理员，项目自用镜像由租户管理员或该项目的项目管理员。
func (a imageAccess) canManage(img sqlc.CustomImage) error {
	if !img.ProjectID.Valid {
		return authz.CanTenant(a.p, authz.CustomImageManage)
	}
	return authz.CanProject(a.p, a.roles[img.ProjectID.String], authz.ProjectManageCustomImages)
}

func (s *CustomImageService) loadImage(ctx context.Context, q *sqlc.Queries, a imageAccess, id string, forUpdate bool) (sqlc.CustomImage, error) {
	var img sqlc.CustomImage
	var err error
	if forUpdate {
		img, err = q.GetCustomImageForUpdate(ctx, sqlc.GetCustomImageForUpdateParams{TenantID: a.tenantID, ID: id})
	} else {
		img, err = q.GetCustomImage(ctx, sqlc.GetCustomImageParams{TenantID: a.tenantID, ID: id})
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return img, errs.NotFound("custom image")
	}
	if err != nil {
		return img, err
	}
	if !a.visible(img) {
		return img, errs.NotFound("custom image")
	}
	return img, nil
}

func imageViews(ctx context.Context, q *sqlc.Queries, tenantID string, rows []sqlc.CustomImage) ([]CustomImageView, error) {
	sums, err := q.CustomImageRevisionSummaries(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	byID := map[string]sqlc.CustomImageRevisionSummariesRow{}
	for _, r := range sums {
		byID[r.CustomImageID] = r
	}
	out := make([]CustomImageView, 0, len(rows))
	for _, r := range rows {
		v := CustomImageView{CustomImage: r, LatestRevision: byID[r.ID].LatestRevision, PendingRevisions: byID[r.ID].PendingRevisions}
		if len(r.Verification) > 0 {
			if err := json.Unmarshal(r.Verification, &v.Verify); err != nil {
				return nil, fmt.Errorf("decode verification of %s: %w", r.ID, err)
			}
		}
		out = append(out, v)
	}
	return out, nil
}

func imageView(ctx context.Context, q *sqlc.Queries, img sqlc.CustomImage) (CustomImageView, error) {
	views, err := imageViews(ctx, q, img.TenantID, []sqlc.CustomImage{img})
	if err != nil {
		return CustomImageView{}, err
	}
	return views[0], nil
}

func imageRevisionView(r sqlc.CustomImageRevision) (CustomImageRevisionView, error) {
	spec, err := domain.ParseCustomImageSpec(r.Spec)
	if err != nil {
		return CustomImageRevisionView{}, fmt.Errorf("decode spec of %s/%d: %w", r.CustomImageID, r.Revision, err)
	}
	return CustomImageRevisionView{CustomImageRevision: r, SpecDoc: spec}, nil
}

func imageBuildView(b sqlc.CustomImageBuild) (CustomImageBuildView, error) {
	v := CustomImageBuildView{CustomImageBuild: b, Summary: map[string]any{}, Stripped: []string{}, Waiver: scanWaiver(b.ScanWaiver)}
	if err := json.Unmarshal(b.ScanSummary, &v.Summary); err != nil {
		return v, fmt.Errorf("decode scan summary of %s: %w", b.ID, err)
	}
	if err := json.Unmarshal(b.StrippedFiles, &v.Stripped); err != nil {
		return v, fmt.Errorf("decode stripped files of %s: %w", b.ID, err)
	}
	return v, nil
}

// renderSpec 校验并渲染规范；违规时返回 IMAGE_SPEC_INVALID（details.violations）。secretScope 是租户的疑似密钥检测范围
// （第 52 项）。
func renderSpec(spec domain.CustomImageSpec, secretScope string) (domain.RenderedImage, error) {
	r, violations, err := domain.RenderCustomImageWith(spec, secretScope)
	if errors.Is(err, domain.ErrSpecViolations) {
		return r, errs.New(errs.CodeImageSpecInvalid, "custom image spec is invalid").WithDetails(map[string]any{"violations": violations})
	}
	return r, err
}

// Render 校验规范并返回渲染结果（不保存）。只有租户管理员与项目管理员可以调用（编辑镜像的人）。
func (s *CustomImageService) Render(ctx context.Context, spec domain.CustomImageSpec) (RenderResult, error) {
	var out RenderResult
	err := s.withAccess(ctx, func(q *sqlc.Queries, a imageAccess) error {
		if !a.tenantAdmin && !slices.Contains(mapValues(a.roles), authz.ProjectAdmin) {
			return authz.CanTenant(a.p, authz.CustomImageManage)
		}
		scope, err := tenantSecretScanScope(ctx, q, a.tenantID)
		if err != nil {
			return err
		}
		out.SpecHash = spec.Hash()
		r, violations, err := domain.RenderCustomImageWith(spec, scope)
		switch {
		case errors.Is(err, domain.ErrSpecViolations):
			out.Violations = violations
		case err != nil:
			return err
		default:
			out.Valid, out.Dockerfile, out.ProfileScript = true, r.Dockerfile, r.ProfileScript
		}
		return nil
	})
	if err != nil {
		return RenderResult{}, fmt.Errorf("render custom image spec: %w", err)
	}
	if out.Violations == nil {
		out.Violations = []domain.SpecViolation{}
	}
	return out, nil
}

func mapValues(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for _, v := range m {
		out = append(out, v)
	}
	return out
}

// List 返回调用者可见的镜像；projectID 非空时只返回该项目可用的镜像。
func (s *CustomImageService) List(ctx context.Context, projectID string) ([]CustomImageView, error) {
	var out []CustomImageView
	err := s.withAccess(ctx, func(q *sqlc.Queries, a imageAccess) error {
		if projectID != "" {
			if err := projectVisible(ctx, q, a.tenantID, projectID, a.p); err != nil {
				return err
			}
		}
		rows, err := q.ListCustomImages(ctx, a.tenantID)
		if err != nil {
			return err
		}
		var keep []sqlc.CustomImage
		for _, r := range rows {
			if a.visible(r) && (projectID == "" || availableTo(r, projectID)) {
				keep = append(keep, r)
			}
		}
		out, err = imageViews(ctx, q, a.tenantID, keep)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("list custom images: %w", err)
	}
	return out, nil
}

// Get 返回镜像。
func (s *CustomImageService) Get(ctx context.Context, id string) (CustomImageView, error) {
	var out CustomImageView
	err := s.withAccess(ctx, func(q *sqlc.Queries, a imageAccess) error {
		img, err := s.loadImage(ctx, q, a, id, false)
		if err != nil {
			return err
		}
		out, err = imageView(ctx, q, img)
		return err
	})
	if err != nil {
		return CustomImageView{}, fmt.Errorf("get custom image %s: %w", id, err)
	}
	return out, nil
}

// CreateCustomImageInput 是新建镜像的参数。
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

// normalizeProjects 去重排序并校验项目都属于本租户。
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

// newRevision 创建修订：渲染结果与审批状态在创建时确定。
func (s *CustomImageService) newRevision(ctx context.Context, q *sqlc.Queries, a imageAccess, img sqlc.CustomImage, number int32,
	spec domain.CustomImageSpec, rendered domain.RenderedImage,
) (sqlc.CustomImageRevision, error) {
	view, err := loadView(ctx, q, a.tenantID)
	if err != nil {
		return sqlc.CustomImageRevision{}, err
	}
	policy, err := domain.ParseImagePolicy(view.Tenant.ImagePolicy)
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

// Create 新建镜像与修订 1。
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
		if isUniqueViolation(err) {
			return errs.New(errs.CodeConflict, "a custom image with this key already exists").WithDetails(map[string]any{"field": "key"})
		}
		if err != nil {
			return err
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

// UpdateCustomImageInput 是修改镜像的参数；nil 表示不修改。
type UpdateCustomImageInput struct {
	Name, Description *string
	AllowedProjectIDs *[]string
	AutoRebuild       *bool
	Verification      *CustomImageVerification
}

// Update 修改镜像的名称、描述、可用项目、自动重建与验证设置。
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
		if in.AllowedProjectIDs != nil {
			if img.ProjectID.Valid && len(*in.AllowedProjectIDs) > 0 {
				return invalidArgument("allowed_project_ids", errors.New("only tenant-wide images have allowed projects"))
			}
			allowed, err := normalizeProjects(ctx, q, a.tenantID, *in.AllowedProjectIDs)
			if err != nil {
				return err
			}
			arg.AllowedProjectIds, changed["allowed_project_ids"] = allowed, allowed
		}
		if in.Verification != nil {
			if err := checkVerification(ctx, q, a.tenantID, img, *in.Verification); err != nil {
				return err
			}
			if arg.Verification, err = json.Marshal(in.Verification); err != nil {
				return err
			}
			changed["verification"] = *in.Verification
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

// checkVerification 校验验证设置：项目与所有者同时设置或同时为空；项目是镜像可用的项目，所有者是该项目的成员。
func checkVerification(ctx context.Context, q *sqlc.Queries, tenantID string, img sqlc.CustomImage, v CustomImageVerification) error {
	if v.ProjectID == "" && v.OwnerID == "" {
		if v.InstanceClass != "" {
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

// Delete 删除镜像；仍被实例使用或待切换时返回 IMAGE_IN_USE。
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

// revisionReader 校验调用者能查看镜像的修订（规范与 Dockerfile）：租户管理员与镜像可用项目的项目管理员。
func (s *CustomImageService) revisionReader(ctx context.Context, q *sqlc.Queries, a imageAccess, id string) (sqlc.CustomImage, error) {
	img, err := s.loadImage(ctx, q, a, id, false)
	if err != nil {
		return img, err
	}
	if !a.adminOf(img) {
		return img, a.canManage(img)
	}
	return img, nil
}

// ListRevisions 返回镜像的修订，新的在前。
func (s *CustomImageService) ListRevisions(ctx context.Context, id string) ([]CustomImageRevisionView, error) {
	var out []CustomImageRevisionView
	err := s.withAccess(ctx, func(q *sqlc.Queries, a imageAccess) error {
		if _, err := s.revisionReader(ctx, q, a, id); err != nil {
			return err
		}
		rows, err := q.ListCustomImageRevisions(ctx, sqlc.ListCustomImageRevisionsParams{TenantID: a.tenantID, CustomImageID: id})
		if err != nil {
			return err
		}
		out = make([]CustomImageRevisionView, 0, len(rows))
		for _, r := range rows {
			v, err := imageRevisionView(r)
			if err != nil {
				return err
			}
			out = append(out, v)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list revisions of %s: %w", id, err)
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
	if errors.Is(err, pgx.ErrNoRows) {
		return r, errs.NotFound("custom image revision")
	}
	return r, err
}

// GetRevision 返回修订。
func (s *CustomImageService) GetRevision(ctx context.Context, id string, revision int32) (CustomImageRevisionView, error) {
	var out CustomImageRevisionView
	err := s.withAccess(ctx, func(q *sqlc.Queries, a imageAccess) error {
		if _, err := s.revisionReader(ctx, q, a, id); err != nil {
			return err
		}
		r, err := getImageRevision(ctx, q, a.tenantID, id, revision, false)
		if err != nil {
			return err
		}
		out, err = imageRevisionView(r)
		return err
	})
	if err != nil {
		return CustomImageRevisionView{}, fmt.Errorf("get revision %s/%d: %w", id, revision, err)
	}
	return out, nil
}

// CreateRevision 以新规范创建修订；与最新修订的规范相同时返回 CONFLICT。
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

// ReviewRevision 批准或驳回项目自用镜像的待审批修订（租户管理员）。驳回必须填写原因。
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

// BuildInput 是手动构建的参数；零值表示取默认值。
type BuildInput struct {
	Revision         int32
	RuntimeVersionID string
}

// Build 为修订与 Runtime 版本排队一次构建（CI3 执行）。部署没有开启构建服务时返回 BUILD_SERVICE_UNAVAILABLE。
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
		// 构建分钟配额（第 45 项）：本月计入配额的构建耗时已达上限时拒绝排队。
		used, limit, err := buildMinutesUsed(ctx, q, a.tenantID, s.now())
		if err != nil {
			return err
		}
		if domain.BuildMinutesExceeded(used, limit) {
			return errs.New(errs.CodeQuotaExceeded, "the monthly image build minutes quota is used up").WithDetails(map[string]any{
				"scope": "tenant", "quota": "image_build_minutes", "limit": *limit, "used_seconds": used,
			})
		}
		b, err := q.CreateCustomImageBuild(ctx, sqlc.CreateCustomImageBuildParams{
			ID: ids.New(ids.CustomImageBuild), TenantID: a.tenantID, ProjectID: img.ProjectID, CustomImageID: id,
			Revision: rev.Revision, RuntimeVersionID: rv.ID, BaseImageRef: rv.ImageRef, Platform: settings.Platforms[0],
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
		// 派发失败不影响已排队的构建：周期清扫任务会再次派发。
		_ = s.enqueueBuild(ctx)
	}
	return out, nil
}

// ListBuilds 返回镜像的构建，最新的在前（能管理该镜像的角色）。
func (s *CustomImageService) ListBuilds(ctx context.Context, id string, pageSize int, pageToken string) (*CustomImageBuildPage, error) {
	cur, err := pagination.Decode(pageToken)
	if err != nil {
		return nil, errs.Wrap(errs.CodeInvalidArgument, "invalid page_token", err)
	}
	beforeAt, beforeID, err := cursorArgs(cur)
	if err != nil {
		return nil, err
	}
	size := pagination.PageSize(pageSize)
	page := &CustomImageBuildPage{Items: []CustomImageBuildView{}}
	err = s.withAccess(ctx, func(q *sqlc.Queries, a imageAccess) error {
		img, err := s.loadImage(ctx, q, a, id, false)
		if err != nil {
			return err
		}
		if err := a.canManage(img); err != nil {
			return err
		}
		rows, err := q.ListCustomImageBuildsPage(ctx, sqlc.ListCustomImageBuildsPageParams{
			TenantID: a.tenantID, CustomImageID: id, BeforeCreatedAt: beforeAt, BeforeID: beforeID,
			PageLimit: int32(size + 1), //nolint:gosec // size <= pagination.MaxPageSize
		})
		if err != nil {
			return err
		}
		if len(rows) > size {
			last := rows[size-1]
			rows = rows[:size]
			page.NextPageToken = pagination.Encode(pagination.Cursor{CreatedAt: last.CreatedAt.Time.UTC().Format(time.RFC3339Nano), ID: last.ID})
		}
		for _, r := range rows {
			v, err := imageBuildView(r)
			if err != nil {
				return err
			}
			page.Items = append(page.Items, v)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list builds of %s: %w", id, err)
	}
	return page, nil
}

// GetBuild 返回构建记录（能管理所属镜像的角色）。
func (s *CustomImageService) GetBuild(ctx context.Context, buildID string) (CustomImageBuildView, error) {
	var out CustomImageBuildView
	err := s.withAccess(ctx, func(q *sqlc.Queries, a imageAccess) error {
		b, err := q.GetCustomImageBuild(ctx, sqlc.GetCustomImageBuildParams{TenantID: a.tenantID, ID: buildID})
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("custom image build")
		}
		if err != nil {
			return err
		}
		img, err := s.loadImage(ctx, q, a, b.CustomImageID, false)
		if err != nil {
			if errs.From(err).Code == errs.CodeNotFound {
				return errs.NotFound("custom image build")
			}
			return err
		}
		if err := a.canManage(img); err != nil {
			return err
		}
		out, err = imageBuildView(b)
		return err
	})
	if err != nil {
		return CustomImageBuildView{}, fmt.Errorf("get build %s: %w", buildID, err)
	}
	return out, nil
}

// checkCustomImageQuota 校验能否再创建一个镜像：租户级上限（套餐，全部镜像）与项目级上限（项目配额 custom_images，只计
// 该项目的项目自用镜像；租户公用镜像不受项目配额限制）。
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
