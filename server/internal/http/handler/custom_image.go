package handler

import (
	"context"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
)

func specFromDTO(s gen.CustomImageSpec) domain.CustomImageSpec {
	out := domain.CustomImageSpec{
		Version: s.Version, Apt: deref(s.Apt), Npm: deref(s.Npm), Pip: deref(s.Pip),
		Env: deref(s.Env), PathPrepend: deref(s.PathPrepend), Run: deref(s.Run),
	}
	if s.Providers != nil {
		providers := make([]string, len(*s.Providers))
		for i, p := range *s.Providers {
			providers[i] = string(p)
		}
		out.Providers = &providers
	}
	if s.Files != nil {
		out.Files = mapSlice(*s.Files, func(f gen.CustomImageFile) domain.CustomImageFile {
			return domain.CustomImageFile{Path: f.Path, Mode: deref(f.Mode), Content: f.Content}
		})
	}
	return out
}

func specDTO(s domain.CustomImageSpec) gen.CustomImageSpec {
	out := gen.CustomImageSpec{
		Version: s.Version, Apt: optSlice(s.Apt), Npm: optSlice(s.Npm), Pip: optSlice(s.Pip),
		PathPrepend: optSlice(s.PathPrepend), Run: optSlice(s.Run),
		Files: optSlice(mapSlice(s.Files, func(f domain.CustomImageFile) gen.CustomImageFile {
			return gen.CustomImageFile{Path: f.Path, Mode: optStr(f.Mode), Content: f.Content}
		})),
	}
	if s.Providers != nil {
		providers := make([]gen.CustomImageSpecProviders, len(*s.Providers))
		for i, p := range *s.Providers {
			providers[i] = gen.CustomImageSpecProviders(p)
		}
		out.Providers = &providers
	}
	if len(s.Env) > 0 {
		out.Env = ptr(s.Env)
	}
	return out
}

func customImageDTO(v service.CustomImageView) gen.CustomImage {
	scope := gen.CustomImageScope("tenant")
	if v.ProjectID != "" {
		scope = "project"
	}
	out := gen.CustomImage{
		Id: v.ID, Key: v.Key, Name: v.Name, Description: v.Description, Scope: scope, ProjectId: optStr(v.ProjectID),
		Status: gen.CustomImageStatus(v.Status), LatestRevision: int(v.LatestRevision), PendingRevisions: int(v.PendingRevisions),
		AutoRebuild: v.AutoRebuild, AllowedProjectIds: nonNil(v.AllowedProjectIDs), CreatedBy: optStr(v.CreatedBy),
		CreatedAt: v.CreatedAt, UpdatedAt: v.UpdatedAt,
		Verification: gen.CustomImageVerification{
			ProjectId: optStr(v.Verify.ProjectID), OwnerId: optStr(v.Verify.OwnerID), InstanceClass: optStr(v.Verify.InstanceClass),
		},
	}
	if v.PublishedRevision != nil {
		out.PublishedRevision = ptr(int(*v.PublishedRevision))
	}
	return out
}

func customImageRevisionDTO(v service.CustomImageRevisionView) gen.CustomImageRevision {
	return gen.CustomImageRevision{
		CustomImageId: v.CustomImageID, Revision: int(v.Revision), Spec: specDTO(v.SpecDoc), SpecHash: v.SpecHash,
		Dockerfile: v.Dockerfile, ApprovalStatus: gen.CustomImageRevisionApprovalStatus(v.ApprovalStatus),
		ReviewedBy: optStr(v.ReviewedBy), ReviewedAt: v.ReviewedAt, RejectReason: v.RejectReason,
		CreatedBy: optStr(v.CreatedBy), CreatedAt: v.CreatedAt,
	}
}

func customImageBuildDTO(v service.CustomImageBuildView) gen.CustomImageBuild {
	return gen.CustomImageBuild{
		Id: v.ID, CustomImageId: v.CustomImageID, ProjectId: optStr(v.ProjectID), Revision: int(v.Revision),
		RuntimeVersionId: v.RuntimeVersionID, BaseImageRef: v.BaseImageRef, Platform: gen.CustomImageBuildPlatform(v.Platform),
		Trigger: gen.CustomImageBuildTrigger(v.Trigger), Status: gen.CustomImageBuildStatus(v.Status),
		ErrorCode: v.ErrorCode, Error: v.Error, ImageRef: v.ImageRef, AddedBytes: v.AddedBytes,
		ScanStatus: gen.CustomImageBuildScanStatus(v.ScanStatus), ScanSummary: v.Summary,
		VerificationStatus: gen.CustomImageBuildVerificationStatus(v.VerificationStatus), StrippedFiles: v.Stripped,
		LogBytes: v.LogBytes, LogTruncated: v.LogTruncated, BuildSeconds: ptr(int(v.BuildSeconds)), StartedAt: v.StartedAt, FinishedAt: v.FinishedAt,
		CreatedBy: optStr(v.CreatedBy), CreatedAt: v.CreatedAt, UpdatedAt: v.UpdatedAt,
		ScanDbVersion: optStr(v.ScanDbVersion), ScannedAt: v.ScannedAt, ScanWaiver: scanWaiverDTO(v.Waiver),
		VerificationId: optStr(v.VerificationID), SourceBuildId: optStr(v.SourceBuildID), ImageTag: optStr(v.ImageTag),
	}
}

func (a *API) RenderCustomImageSpec(ctx context.Context, req gen.RenderCustomImageSpecRequestObject) (gen.RenderCustomImageSpecResponseObject, error) {
	r, err := requireBody(req.Body, func(b *gen.RenderCustomImageSpecRequest) (service.RenderResult, error) {
		return a.CustomImages.Render(ctx, specFromDTO(b.Spec))
	})
	if err != nil {
		return nil, err
	}
	return gen.RenderCustomImageSpec200JSONResponse{
		Valid: r.Valid, Dockerfile: r.Dockerfile, ProfileScript: r.ProfileScript, SpecHash: r.SpecHash,
		Violations: mapSlice(r.Violations, func(v domain.SpecViolation) gen.CustomImageSpecViolation {
			return gen.CustomImageSpecViolation{Field: v.Field, Message: v.Message}
		}),
	}, nil
}

func (a *API) ListCustomImages(ctx context.Context, req gen.ListCustomImagesRequestObject) (gen.ListCustomImagesResponseObject, error) {
	vs, err := a.CustomImages.List(ctx, deref(req.Params.ProjectId))
	if err != nil {
		return nil, err
	}
	return gen.ListCustomImages200JSONResponse{Items: mapSlice(vs, customImageDTO)}, nil
}

func (a *API) CreateCustomImage(ctx context.Context, req gen.CreateCustomImageRequestObject) (gen.CreateCustomImageResponseObject, error) {
	v, err := requireBody(req.Body, func(b *gen.CreateCustomImageRequest) (service.CustomImageView, error) {
		return a.CustomImages.Create(ctx, service.CreateCustomImageInput{
			Key: b.Key, Name: b.Name, Description: deref(b.Description), ProjectID: deref(b.ProjectId),
			AllowedProjectIDs: deref(b.AllowedProjectIds), AutoRebuild: b.AutoRebuild, Spec: specFromDTO(b.Spec),
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.CreateCustomImage201JSONResponse(customImageDTO(v)), nil
}

func (a *API) GetCustomImage(ctx context.Context, req gen.GetCustomImageRequestObject) (gen.GetCustomImageResponseObject, error) {
	v, err := a.CustomImages.Get(ctx, req.CustomImage)
	if err != nil {
		return nil, err
	}
	return gen.GetCustomImage200JSONResponse(customImageDTO(v)), nil
}

func (a *API) UpdateCustomImage(ctx context.Context, req gen.UpdateCustomImageRequestObject) (gen.UpdateCustomImageResponseObject, error) {
	v, err := requireBody(req.Body, func(b *gen.UpdateCustomImageRequest) (service.CustomImageView, error) {
		in := service.UpdateCustomImageInput{Name: b.Name, Description: b.Description, AllowedProjectIDs: b.AllowedProjectIds, AutoRebuild: b.AutoRebuild}
		if b.Verification != nil {
			in.Verification = &service.CustomImageVerification{
				ProjectID: deref(b.Verification.ProjectId), OwnerID: deref(b.Verification.OwnerId), InstanceClass: deref(b.Verification.InstanceClass),
			}
		}
		return a.CustomImages.Update(ctx, req.CustomImage, in)
	})
	if err != nil {
		return nil, err
	}
	return gen.UpdateCustomImage200JSONResponse(customImageDTO(v)), nil
}

func (a *API) DeleteCustomImage(ctx context.Context, req gen.DeleteCustomImageRequestObject) (gen.DeleteCustomImageResponseObject, error) {
	if err := a.CustomImages.Delete(ctx, req.CustomImage); err != nil {
		return nil, err
	}
	return gen.DeleteCustomImage204Response{}, nil
}

func (a *API) ListCustomImageRevisions(ctx context.Context, req gen.ListCustomImageRevisionsRequestObject) (gen.ListCustomImageRevisionsResponseObject, error) {
	vs, err := a.CustomImages.ListRevisions(ctx, req.CustomImage)
	if err != nil {
		return nil, err
	}
	return gen.ListCustomImageRevisions200JSONResponse{Items: mapSlice(vs, customImageRevisionDTO)}, nil
}

func (a *API) CreateCustomImageRevision(ctx context.Context, req gen.CreateCustomImageRevisionRequestObject) (gen.CreateCustomImageRevisionResponseObject, error) {
	v, err := requireBody(req.Body, func(b *gen.CreateCustomImageRevisionRequest) (service.CustomImageRevisionView, error) {
		return a.CustomImages.CreateRevision(ctx, req.CustomImage, specFromDTO(b.Spec))
	})
	if err != nil {
		return nil, err
	}
	return gen.CreateCustomImageRevision201JSONResponse(customImageRevisionDTO(v)), nil
}

func (a *API) GetCustomImageRevision(ctx context.Context, req gen.GetCustomImageRevisionRequestObject) (gen.GetCustomImageRevisionResponseObject, error) {
	v, err := a.CustomImages.GetRevision(ctx, req.CustomImage, revisionNumber(req.Revision))
	if err != nil {
		return nil, err
	}
	return gen.GetCustomImageRevision200JSONResponse(customImageRevisionDTO(v)), nil
}

func (a *API) ApproveCustomImageRevision(ctx context.Context, req gen.ApproveCustomImageRevisionRequestObject) (gen.ApproveCustomImageRevisionResponseObject, error) {
	v, err := a.CustomImages.ReviewRevision(ctx, req.CustomImage, revisionNumber(req.Revision), true, "")
	if err != nil {
		return nil, err
	}
	return gen.ApproveCustomImageRevision200JSONResponse(customImageRevisionDTO(v)), nil
}

func (a *API) RejectCustomImageRevision(ctx context.Context, req gen.RejectCustomImageRevisionRequestObject) (gen.RejectCustomImageRevisionResponseObject, error) {
	v, err := requireBody(req.Body, func(b *gen.RejectCustomImageRevisionJSONRequestBody) (service.CustomImageRevisionView, error) {
		return a.CustomImages.ReviewRevision(ctx, req.CustomImage, revisionNumber(req.Revision), false, b.Reason)
	})
	if err != nil {
		return nil, err
	}
	return gen.RejectCustomImageRevision200JSONResponse(customImageRevisionDTO(v)), nil
}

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

func (a *API) ListCustomImageBuilds(ctx context.Context, req gen.ListCustomImageBuildsRequestObject) (gen.ListCustomImageBuildsResponseObject, error) {
	size, token := pageParams(req.Params.PageSize, req.Params.PageToken)
	page, err := a.CustomImages.ListBuilds(ctx, req.CustomImage, size, token)
	if err != nil {
		return nil, err
	}
	return gen.ListCustomImageBuilds200JSONResponse{Items: mapSlice(page.Items, customImageBuildDTO), NextPageToken: optStr(page.NextPageToken)}, nil
}

func (a *API) GetCustomImageBuild(ctx context.Context, req gen.GetCustomImageBuildRequestObject) (gen.GetCustomImageBuildResponseObject, error) {
	v, err := a.CustomImages.GetBuild(ctx, req.Build)
	if err != nil {
		return nil, err
	}
	return gen.GetCustomImageBuild200JSONResponse(customImageBuildDTO(v)), nil
}

func revisionNumber(n int) int32 {
	if n <= 0 || n > 1<<30 {
		return 0
	}
	return int32(n)
}
