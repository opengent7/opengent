package handler

import (
	"context"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
)

// ListDesktopReleases 列出已登记的桌面端版本。
func (a *API) ListDesktopReleases(ctx context.Context, req gen.ListDesktopReleasesRequestObject) (gen.ListDesktopReleasesResponseObject, error) {
	page, err := a.Platform.ListDesktopReleases(ctx, string(deref(req.Params.Channel)), deref(req.Params.PageSize), deref(req.Params.PageToken))
	if err != nil {
		return nil, err
	}
	out := gen.ListDesktopReleases200JSONResponse{Items: make([]gen.DesktopRelease, 0, len(page.Items))}
	for _, r := range page.Items {
		out.Items = append(out.Items, desktopReleaseDTO(r))
	}
	if page.NextPageToken != "" {
		out.NextPageToken = &page.NextPageToken
	}
	return out, nil
}

// CreateDesktopRelease 登记桌面端版本；文件由运维发布。
func (a *API) CreateDesktopRelease(ctx context.Context, req gen.CreateDesktopReleaseRequestObject) (gen.CreateDesktopReleaseResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	b := req.Body
	percentage := 100
	if b.StagingPercentage != nil {
		percentage = *b.StagingPercentage
	}
	in := domain.DesktopRelease{
		Version: b.Version, Channel: string(b.Channel), Platform: string(b.Platform), Arch: b.Arch,
		SHA256: b.Sha256, StagingPercentage: percentage,
	}
	for _, f := range b.Files {
		in.Files = append(in.Files, domain.DesktopReleaseFile{Name: f.Name, Size: f.Size, SHA512: f.Sha512})
	}
	r, err := a.Platform.CreateDesktopRelease(ctx, in)
	if err != nil {
		return nil, err
	}
	return gen.CreateDesktopRelease201JSONResponse(desktopReleaseDTO(r)), nil
}

// GetDesktopReleasePolicy 公开返回更新策略。
func (a *API) GetDesktopReleasePolicy(ctx context.Context, _ gen.GetDesktopReleasePolicyRequestObject) (gen.GetDesktopReleasePolicyResponseObject, error) {
	rows, err := a.Platform.DesktopReleasePolicy(ctx)
	if err != nil {
		return nil, err
	}
	out := gen.GetDesktopReleasePolicy200JSONResponse{Items: make([]gen.DesktopChannelPolicy, 0, len(rows))}
	for _, row := range rows {
		out.Items = append(out.Items, desktopPolicyDTO(row))
	}
	return out, nil
}

// UpdateDesktopReleasePolicy 设置通道推荐 / 最低版本。
func (a *API) UpdateDesktopReleasePolicy(ctx context.Context, req gen.UpdateDesktopReleasePolicyRequestObject) (gen.UpdateDesktopReleasePolicyResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	row, err := a.Platform.UpdateDesktopReleasePolicy(ctx, string(req.Channel), domain.DesktopChannelPolicy{
		RecommendedVersion: req.Body.RecommendedVersion, MinimumVersion: req.Body.MinimumVersion,
	})
	if err != nil {
		return nil, err
	}
	return gen.UpdateDesktopReleasePolicy200JSONResponse(desktopPolicyDTO(row)), nil
}

func desktopReleaseDTO(r service.DesktopReleaseView) gen.DesktopRelease {
	var files []gen.DesktopReleaseFile
	if r.Files != nil {
		files = make([]gen.DesktopReleaseFile, 0, len(r.Files))
		for _, f := range r.Files {
			files = append(files, gen.DesktopReleaseFile{Name: f.Name, Size: f.Size, Sha512: f.SHA512})
		}
	}
	return gen.DesktopRelease{
		Id: r.ID, Version: r.Version, Channel: gen.DesktopChannel(r.Channel), Platform: gen.DesktopReleasePlatform(r.Platform),
		Arch: r.Arch, Files: files, Sha256: r.SHA256, StagingPercentage: int(r.StagingPercentage), CreatedBy: r.CreatedBy,
		CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
	}
}

func desktopPolicyDTO(row service.DesktopPolicyView) gen.DesktopChannelPolicy {
	return gen.DesktopChannelPolicy{
		Channel: gen.DesktopChannel(row.Channel), RecommendedVersion: row.RecommendedVersion, MinimumVersion: row.MinimumVersion, UpdateUrl: row.UpdateURL,
	}
}
