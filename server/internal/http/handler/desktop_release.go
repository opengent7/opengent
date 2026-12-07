package handler

import (
	"context"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
)

func (a *API) ListDesktopReleases(ctx context.Context, req gen.ListDesktopReleasesRequestObject) (gen.ListDesktopReleasesResponseObject, error) {
	size, token := pageParams(req.Params.PageSize, req.Params.PageToken)
	page, err := a.Platform.ListDesktopReleases(ctx, enumStr(req.Params.Channel), size, token)
	if err != nil {
		return nil, err
	}
	return gen.ListDesktopReleases200JSONResponse{Items: mapSlice(page.Items, desktopReleaseDTO), NextPageToken: optStr(page.NextPageToken)}, nil
}

func (a *API) CreateDesktopRelease(ctx context.Context, req gen.CreateDesktopReleaseRequestObject) (gen.CreateDesktopReleaseResponseObject, error) {
	r, err := requireBody(req.Body, func(b *gen.CreateDesktopReleaseRequest) (service.DesktopReleaseView, error) {
		percentage := 100
		if b.StagingPercentage != nil {
			percentage = *b.StagingPercentage
		}
		return a.Platform.CreateDesktopRelease(ctx, domain.DesktopRelease{
			Version: b.Version, Channel: string(b.Channel), Platform: string(b.Platform), Arch: b.Arch,
			SHA256: b.Sha256, StagingPercentage: percentage,
			Files: mapSlice(b.Files, func(f gen.DesktopReleaseFile) domain.DesktopReleaseFile {
				return domain.DesktopReleaseFile{Name: f.Name, Size: f.Size, SHA512: f.Sha512}
			}),
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.CreateDesktopRelease201JSONResponse(desktopReleaseDTO(r)), nil
}

func (a *API) GetDesktopReleasePolicy(ctx context.Context, _ gen.GetDesktopReleasePolicyRequestObject) (gen.GetDesktopReleasePolicyResponseObject, error) {
	rows, err := a.Platform.DesktopReleasePolicy(ctx)
	if err != nil {
		return nil, err
	}
	return gen.GetDesktopReleasePolicy200JSONResponse{Items: mapSlice(rows, desktopPolicyDTO)}, nil
}

func (a *API) UpdateDesktopReleasePolicy(ctx context.Context, req gen.UpdateDesktopReleasePolicyRequestObject) (gen.UpdateDesktopReleasePolicyResponseObject, error) {
	row, err := requireBody(req.Body, func(b *gen.UpdateDesktopReleasePolicyJSONRequestBody) (service.DesktopPolicyView, error) {
		return a.Platform.UpdateDesktopReleasePolicy(ctx, string(req.Channel), domain.DesktopChannelPolicy{
			RecommendedVersion: b.RecommendedVersion, MinimumVersion: b.MinimumVersion,
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.UpdateDesktopReleasePolicy200JSONResponse(desktopPolicyDTO(row)), nil
}

func desktopReleaseDTO(r service.DesktopReleaseView) gen.DesktopRelease {
	var files []gen.DesktopReleaseFile
	if r.Files != nil {
		files = mapSlice(r.Files, func(f domain.DesktopReleaseFile) gen.DesktopReleaseFile {
			return gen.DesktopReleaseFile{Name: f.Name, Size: f.Size, Sha512: f.SHA512}
		})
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
