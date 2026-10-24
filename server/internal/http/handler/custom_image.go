package handler

import (
	"context"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
)

// CustomImageService 是自定义镜像接口依赖的用例（*service.CustomImageService 满足该接口）。
type CustomImageService interface {
	Render(ctx context.Context, spec domain.CustomImageSpec) (service.RenderResult, error)
	List(ctx context.Context, projectID string) ([]service.CustomImageView, error)
	Get(ctx context.Context, id string) (service.CustomImageView, error)
	Create(ctx context.Context, in service.CreateCustomImageInput) (service.CustomImageView, error)
	Update(ctx context.Context, id string, in service.UpdateCustomImageInput) (service.CustomImageView, error)
	Delete(ctx context.Context, id string) error
	ListRevisions(ctx context.Context, id string) ([]service.CustomImageRevisionView, error)
	GetRevision(ctx context.Context, id string, revision int32) (service.CustomImageRevisionView, error)
	CreateRevision(ctx context.Context, id string, spec domain.CustomImageSpec) (service.CustomImageRevisionView, error)
	ReviewRevision(ctx context.Context, id string, revision int32, approve bool, reason string) (service.CustomImageRevisionView, error)
	Build(ctx context.Context, id string, in service.BuildInput) (service.CustomImageBuildView, error)
	ListBuilds(ctx context.Context, id string, pageSize int, pageToken string) (*service.CustomImageBuildPage, error)
	GetBuild(ctx context.Context, buildID string) (service.CustomImageBuildView, error)
	CancelBuild(ctx context.Context, buildID string) (service.CustomImageBuildView, error)
	OpenBuildLogs(ctx context.Context, buildID string, follow bool) (*service.BuildLogReader, error)
	Publish(ctx context.Context, id string, revision int32, rollout string) (service.CustomImageView, error)
	Deprecate(ctx context.Context, id string) (service.CustomImageView, error)
	GetScan(ctx context.Context, buildID, severity, layer string) (service.CustomImageScanReport, error)
	WaiveScan(ctx context.Context, buildID, reason string) (service.CustomImageBuildView, error)
	Rescan(ctx context.Context, buildID string) (service.CustomImageBuildView, error)
	GetImagePolicy(ctx context.Context) (service.TenantImagePolicyView, error)
	SetImagePolicy(ctx context.Context, apply func(*domain.ImagePolicy)) (service.TenantImagePolicyView, error)
	ListProjectImages(ctx context.Context, projectID string) (service.ProjectImages, error)
}

func specFromDTO(s gen.CustomImageSpec) domain.CustomImageSpec {
	out := domain.CustomImageSpec{
		Version: s.Version, Apt: deref(s.Apt), Npm: deref(s.Npm), Pip: deref(s.Pip),
		Env: deref(s.Env), PathPrepend: deref(s.PathPrepend), Run: deref(s.Run),
	}
	for _, f := range deref(s.Files) {
		out.Files = append(out.Files, domain.CustomImageFile{Path: f.Path, Mode: deref(f.Mode), Content: f.Content})
	}
	return out
}

func optSlice[T any](s []T) *[]T {
	if len(s) == 0 {
		return nil
	}
	return &s
}

func specDTO(s domain.CustomImageSpec) gen.CustomImageSpec {
	out := gen.CustomImageSpec{
		Version: s.Version, Apt: optSlice(s.Apt), Npm: optSlice(s.Npm), Pip: optSlice(s.Pip),
		PathPrepend: optSlice(s.PathPrepend), Run: optSlice(s.Run),
	}
	if len(s.Env) > 0 {
		env := s.Env
		out.Env = &env
	}
	if len(s.Files) > 0 {
		files := make([]gen.CustomImageFile, 0, len(s.Files))
		for _, f := range s.Files {
			files = append(files, gen.CustomImageFile{Path: f.Path, Mode: optString(f.Mode), Content: f.Content})
		}
		out.Files = &files
	}
	return out
}

func customImageDTO(v service.CustomImageView) gen.CustomImage {
	scope := gen.CustomImageScope("tenant")
	if v.ProjectID.Valid {
		scope = "project"
	}
	out := gen.CustomImage{
		Id: v.ID, Key: v.Key, Name: v.Name, Description: v.Description, Scope: scope, ProjectId: textPtr(v.ProjectID),
		Status: gen.CustomImageStatus(v.Status), LatestRevision: int(v.LatestRevision), PendingRevisions: int(v.PendingRevisions),
		AutoRebuild: v.AutoRebuild, AllowedProjectIds: v.AllowedProjectIds, CreatedBy: textPtr(v.CreatedBy),
		CreatedAt: v.CreatedAt.Time.UTC(), UpdatedAt: v.UpdatedAt.Time.UTC(),
		Verification: gen.CustomImageVerification{
			ProjectId: optString(v.Verify.ProjectID), OwnerId: optString(v.Verify.OwnerID), InstanceClass: optString(v.Verify.InstanceClass),
		},
	}
	if out.AllowedProjectIds == nil {
		out.AllowedProjectIds = []string{}
	}
	if v.PublishedRevision.Valid {
		n := int(v.PublishedRevision.Int32)
		out.PublishedRevision = &n
	}
	return out
}

func customImageRevisionDTO(v service.CustomImageRevisionView) gen.CustomImageRevision {
	return gen.CustomImageRevision{
		CustomImageId: v.CustomImageID, Revision: int(v.Revision), Spec: specDTO(v.SpecDoc), SpecHash: v.SpecHash,
		Dockerfile: v.Dockerfile, ApprovalStatus: gen.CustomImageRevisionApprovalStatus(v.ApprovalStatus),
		ReviewedBy: textPtr(v.ReviewedBy), ReviewedAt: timePtr(v.ReviewedAt), RejectReason: v.RejectReason,
		CreatedBy: textPtr(v.CreatedBy), CreatedAt: v.CreatedAt.Time.UTC(),
	}
}

func customImageBuildDTO(v service.CustomImageBuildView) gen.CustomImageBuild {
	return gen.CustomImageBuild{
		Id: v.ID, CustomImageId: v.CustomImageID, ProjectId: textPtr(v.ProjectID), Revision: int(v.Revision),
		RuntimeVersionId: v.RuntimeVersionID, BaseImageRef: v.BaseImageRef, Platform: gen.CustomImageBuildPlatform(v.Platform),
		Trigger: gen.CustomImageBuildTrigger(v.Trigger), Status: gen.CustomImageBuildStatus(v.Status),
		ErrorCode: v.ErrorCode, Error: v.Error, ImageRef: v.ImageRef, AddedBytes: v.AddedBytes,
		ScanStatus: gen.CustomImageBuildScanStatus(v.ScanStatus), ScanSummary: v.Summary,
		VerificationStatus: gen.CustomImageBuildVerificationStatus(v.VerificationStatus), StrippedFiles: v.Stripped,
		LogBytes: v.LogBytes, LogTruncated: v.LogTruncated, BuildSeconds: intPtr(int(v.BuildSeconds)), StartedAt: timePtr(v.StartedAt), FinishedAt: timePtr(v.FinishedAt),
		CreatedBy: textPtr(v.CreatedBy), CreatedAt: v.CreatedAt.Time.UTC(), UpdatedAt: v.UpdatedAt.Time.UTC(),
		ScanDbVersion: optString(v.ScanDbVersion), ScannedAt: timePtr(v.ScannedAt), ScanWaiver: scanWaiverDTO(v.Waiver),
		VerificationId: textPtr(v.VerificationID), SourceBuildId: textPtr(v.SourceBuildID), ImageTag: optString(v.ImageTag),
	}
}

// RenderCustomImageSpec 校验并预览规范。
func (a *API) RenderCustomImageSpec(ctx context.Context, req gen.RenderCustomImageSpecRequestObject) (gen.RenderCustomImageSpecResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	r, err := a.CustomImages.Render(ctx, specFromDTO(req.Body.Spec))
	if err != nil {
		return nil, err
	}
	out := gen.RenderCustomImageSpec200JSONResponse{
		Valid: r.Valid, Dockerfile: r.Dockerfile, ProfileScript: r.ProfileScript, SpecHash: r.SpecHash,
		Violations: make([]gen.CustomImageSpecViolation, 0, len(r.Violations)),
	}
	for _, v := range r.Violations {
		out.Violations = append(out.Violations, gen.CustomImageSpecViolation{Field: v.Field, Message: v.Message})
	}
	return out, nil
}

// ListCustomImages 返回自定义镜像。
func (a *API) ListCustomImages(ctx context.Context, req gen.ListCustomImagesRequestObject) (gen.ListCustomImagesResponseObject, error) {
	vs, err := a.CustomImages.List(ctx, deref(req.Params.ProjectId))
	if err != nil {
		return nil, err
	}
	out := gen.ListCustomImages200JSONResponse{Items: make([]gen.CustomImage, 0, len(vs))}
	for _, v := range vs {
		out.Items = append(out.Items, customImageDTO(v))
	}
	return out, nil
}

// CreateCustomImage 新建自定义镜像。
func (a *API) CreateCustomImage(ctx context.Context, req gen.CreateCustomImageRequestObject) (gen.CreateCustomImageResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	b := req.Body
	v, err := a.CustomImages.Create(ctx, service.CreateCustomImageInput{
		Key: b.Key, Name: b.Name, Description: deref(b.Description), ProjectID: deref(b.ProjectId),
		AllowedProjectIDs: deref(b.AllowedProjectIds), AutoRebuild: b.AutoRebuild, Spec: specFromDTO(b.Spec),
	})
	if err != nil {
		return nil, err
	}
	return gen.CreateCustomImage201JSONResponse(customImageDTO(v)), nil
}

// GetCustomImage 返回自定义镜像。
func (a *API) GetCustomImage(ctx context.Context, req gen.GetCustomImageRequestObject) (gen.GetCustomImageResponseObject, error) {
	v, err := a.CustomImages.Get(ctx, req.CustomImage)
	if err != nil {
		return nil, err
	}
	return gen.GetCustomImage200JSONResponse(customImageDTO(v)), nil
}

// UpdateCustomImage 修改自定义镜像。
func (a *API) UpdateCustomImage(ctx context.Context, req gen.UpdateCustomImageRequestObject) (gen.UpdateCustomImageResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	b := req.Body
	in := service.UpdateCustomImageInput{Name: b.Name, Description: b.Description, AllowedProjectIDs: b.AllowedProjectIds, AutoRebuild: b.AutoRebuild}
	if b.Verification != nil {
		in.Verification = &service.CustomImageVerification{
			ProjectID: deref(b.Verification.ProjectId), OwnerID: deref(b.Verification.OwnerId), InstanceClass: deref(b.Verification.InstanceClass),
		}
	}
	v, err := a.CustomImages.Update(ctx, req.CustomImage, in)
	if err != nil {
		return nil, err
	}
	return gen.UpdateCustomImage200JSONResponse(customImageDTO(v)), nil
}

// DeleteCustomImage 删除自定义镜像。
func (a *API) DeleteCustomImage(ctx context.Context, req gen.DeleteCustomImageRequestObject) (gen.DeleteCustomImageResponseObject, error) {
	if err := a.CustomImages.Delete(ctx, req.CustomImage); err != nil {
		return nil, err
	}
	return gen.DeleteCustomImage204Response{}, nil
}

// ListCustomImageRevisions 返回镜像的修订。
func (a *API) ListCustomImageRevisions(ctx context.Context, req gen.ListCustomImageRevisionsRequestObject) (gen.ListCustomImageRevisionsResponseObject, error) {
	vs, err := a.CustomImages.ListRevisions(ctx, req.CustomImage)
	if err != nil {
		return nil, err
	}
	out := gen.ListCustomImageRevisions200JSONResponse{Items: make([]gen.CustomImageRevision, 0, len(vs))}
	for _, v := range vs {
		out.Items = append(out.Items, customImageRevisionDTO(v))
	}
	return out, nil
}

// CreateCustomImageRevision 新建修订。
func (a *API) CreateCustomImageRevision(ctx context.Context, req gen.CreateCustomImageRevisionRequestObject) (gen.CreateCustomImageRevisionResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	v, err := a.CustomImages.CreateRevision(ctx, req.CustomImage, specFromDTO(req.Body.Spec))
	if err != nil {
		return nil, err
	}
	return gen.CreateCustomImageRevision201JSONResponse(customImageRevisionDTO(v)), nil
}

// GetCustomImageRevision 返回修订。
func (a *API) GetCustomImageRevision(ctx context.Context, req gen.GetCustomImageRevisionRequestObject) (gen.GetCustomImageRevisionResponseObject, error) {
	v, err := a.CustomImages.GetRevision(ctx, req.CustomImage, revisionNumber(req.Revision))
	if err != nil {
		return nil, err
	}
	return gen.GetCustomImageRevision200JSONResponse(customImageRevisionDTO(v)), nil
}

// ApproveCustomImageRevision 批准修订。
func (a *API) ApproveCustomImageRevision(ctx context.Context, req gen.ApproveCustomImageRevisionRequestObject) (gen.ApproveCustomImageRevisionResponseObject, error) {
	v, err := a.CustomImages.ReviewRevision(ctx, req.CustomImage, revisionNumber(req.Revision), true, "")
	if err != nil {
		return nil, err
	}
	return gen.ApproveCustomImageRevision200JSONResponse(customImageRevisionDTO(v)), nil
}

// RejectCustomImageRevision 驳回修订。
func (a *API) RejectCustomImageRevision(ctx context.Context, req gen.RejectCustomImageRevisionRequestObject) (gen.RejectCustomImageRevisionResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	v, err := a.CustomImages.ReviewRevision(ctx, req.CustomImage, revisionNumber(req.Revision), false, req.Body.Reason)
	if err != nil {
		return nil, err
	}
	return gen.RejectCustomImageRevision200JSONResponse(customImageRevisionDTO(v)), nil
}

// BuildCustomImage 排队一次构建。
func (a *API) BuildCustomImage(ctx context.Context, req gen.BuildCustomImageRequestObject) (gen.BuildCustomImageResponseObject, error) {
	var in service.BuildInput
	if req.Body != nil {
		in.Revision = revisionNumber(deref(req.Body.Revision))
		in.RuntimeVersionID = deref(req.Body.RuntimeVersionId)
	}
	v, err := a.CustomImages.Build(ctx, req.CustomImage, in)
	if err != nil {
		return nil, err
	}
	return gen.BuildCustomImage202JSONResponse(customImageBuildDTO(v)), nil
}

// ListCustomImageBuilds 返回镜像的构建。
func (a *API) ListCustomImageBuilds(ctx context.Context, req gen.ListCustomImageBuildsRequestObject) (gen.ListCustomImageBuildsResponseObject, error) {
	page, err := a.CustomImages.ListBuilds(ctx, req.CustomImage, deref(req.Params.PageSize), deref(req.Params.PageToken))
	if err != nil {
		return nil, err
	}
	out := gen.ListCustomImageBuilds200JSONResponse{Items: make([]gen.CustomImageBuild, 0, len(page.Items)), NextPageToken: optString(page.NextPageToken)}
	for _, v := range page.Items {
		out.Items = append(out.Items, customImageBuildDTO(v))
	}
	return out, nil
}

// GetCustomImageBuild 返回构建详情。
func (a *API) GetCustomImageBuild(ctx context.Context, req gen.GetCustomImageBuildRequestObject) (gen.GetCustomImageBuildResponseObject, error) {
	v, err := a.CustomImages.GetBuild(ctx, req.Build)
	if err != nil {
		return nil, err
	}
	return gen.GetCustomImageBuild200JSONResponse(customImageBuildDTO(v)), nil
}

// revisionNumber 把路径中的修订号收窄为 int32；越界时返回 0（服务层按不存在处理）。
func revisionNumber(n int) int32 {
	if n <= 0 || n > 1<<30 {
		return 0
	}
	return int32(n)
}
