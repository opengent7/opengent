package handler

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// ListDesktopReleases 列出已登记的桌面端版本。
func (a *API) ListDesktopReleases(ctx context.Context, req gen.ListDesktopReleasesRequestObject) (gen.ListDesktopReleasesResponseObject, error) {
	page, err := a.Platform.ListDesktopReleases(ctx, string(deref(req.Params.Channel)), deref(req.Params.PageSize), deref(req.Params.PageToken))
	if err != nil {
		return nil, err
	}
	out := gen.ListDesktopReleases200JSONResponse{Items: make([]gen.DesktopRelease, 0, len(page.Items))}
	for _, row := range page.Items {
		r, err := desktopReleaseDTO(row)
		if err != nil {
			return nil, err
		}
		out.Items = append(out.Items, r)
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
	row, err := a.Platform.CreateDesktopRelease(ctx, in)
	if err != nil {
		return nil, err
	}
	out, err := desktopReleaseDTO(row)
	return gen.CreateDesktopRelease201JSONResponse(out), err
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

func desktopReleaseDTO(row sqlc.DesktopRelease) (gen.DesktopRelease, error) {
	var files []gen.DesktopReleaseFile
	if err := json.Unmarshal(row.Files, &files); err != nil {
		return gen.DesktopRelease{}, fmt.Errorf("decode desktop release files: %w", err)
	}
	return gen.DesktopRelease{
		Id: row.ID, Version: row.Version, Channel: gen.DesktopChannel(row.Channel), Platform: gen.DesktopReleasePlatform(row.Platform),
		Arch: row.Arch, Files: files, Sha256: row.Sha256, StagingPercentage: int(row.StagingPercentage), CreatedBy: row.CreatedBy,
		CreatedAt: row.CreatedAt.Time.UTC(), UpdatedAt: row.UpdatedAt.Time.UTC(),
	}, nil
}

func desktopPolicyDTO(row service.DesktopPolicyView) gen.DesktopChannelPolicy {
	return gen.DesktopChannelPolicy{
		Channel: gen.DesktopChannel(row.Channel), RecommendedVersion: row.RecommendedVersion, MinimumVersion: row.MinimumVersion, UpdateUrl: row.UpdateURL,
	}
}
