package handler

import (
	"context"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
)

type fakeDesktopPlatformService struct {
	PlatformService
	gotRelease domain.DesktopRelease
	gotChannel string
	gotPolicy  domain.DesktopChannelPolicy
}

func (f *fakeDesktopPlatformService) CreateDesktopRelease(_ context.Context, in domain.DesktopRelease) (service.DesktopReleaseView, error) {
	f.gotRelease = in
	return service.DesktopReleaseView{
		ID:                "drl_1",
		Version:           in.Version,
		Channel:           in.Channel,
		Platform:          in.Platform,
		Arch:              in.Arch,
		Files:             in.Files,
		SHA256:            in.SHA256,
		StagingPercentage: 100,
		CreatedBy:         "usr_admin",
		CreatedAt:         time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC),
		UpdatedAt:         time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC),
	}, nil
}

func (f *fakeDesktopPlatformService) UpdateDesktopReleasePolicy(_ context.Context, channel string, in domain.DesktopChannelPolicy) (service.DesktopPolicyView, error) {
	f.gotChannel = channel
	f.gotPolicy = in
	return service.DesktopPolicyView{
		DesktopChannelPolicy: in,
		Channel:              channel,
		UpdateURL:            "https://updates.example.com/" + channel,
	}, nil
}

func TestDesktopReleaseHandlersAndDTOs(t *testing.T) {
	svc := &fakeDesktopPlatformService{}
	api := &API{Platform: svc}

	if _, err := api.CreateDesktopRelease(context.Background(), gen.CreateDesktopReleaseRequestObject{}); err == nil {
		t.Fatal("CreateDesktopRelease with nil body must error")
	}
	if _, err := api.UpdateDesktopReleasePolicy(context.Background(), gen.UpdateDesktopReleasePolicyRequestObject{Channel: gen.DesktopChannelStable}); err == nil {
		t.Fatal("UpdateDesktopReleasePolicy with nil body must error")
	}

	resp, err := api.CreateDesktopRelease(context.Background(), gen.CreateDesktopReleaseRequestObject{
		Body: &gen.CreateDesktopReleaseRequest{
			Version:  "1.2.0",
			Channel:  gen.DesktopChannelStable,
			Platform: gen.CreateDesktopReleaseRequestPlatformMac,
			Arch:     "arm64",
			Sha256:   "0123456789abcdef",
			Files:    []gen.DesktopReleaseFile{{Name: "OpenGent.dmg", Size: 1024, Sha512: "abc"}},
		},
	})
	if err != nil {
		t.Fatalf("CreateDesktopRelease: %v", err)
	}
	if svc.gotRelease.StagingPercentage != 100 {
		t.Fatalf("default staging percentage = %d, want 100", svc.gotRelease.StagingPercentage)
	}
	created := resp.(gen.CreateDesktopRelease201JSONResponse)
	if created.Id != "drl_1" || created.Version != "1.2.0" || len(created.Files) != 1 {
		t.Fatalf("created desktop release DTO = %+v", created)
	}

	polResp, err := api.UpdateDesktopReleasePolicy(context.Background(), gen.UpdateDesktopReleasePolicyRequestObject{
		Channel: gen.DesktopChannelStable,
		Body:    &gen.UpdateDesktopReleasePolicyJSONRequestBody{RecommendedVersion: "1.2.0", MinimumVersion: "1.1.0"},
	})
	if err != nil {
		t.Fatalf("UpdateDesktopReleasePolicy: %v", err)
	}
	pol := polResp.(gen.UpdateDesktopReleasePolicy200JSONResponse)
	if svc.gotChannel != "stable" || pol.MinimumVersion != "1.1.0" || pol.RecommendedVersion != "1.2.0" {
		t.Fatalf("desktop policy DTO = %+v", pol)
	}
}
