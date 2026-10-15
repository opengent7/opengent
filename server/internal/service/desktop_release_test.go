package service

import (
	"context"
	"testing"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type desktopValidationStore struct{ Store }

func (desktopValidationStore) WithScope(_ context.Context, scope store.Scope, fn func(*sqlc.Queries) error) error {
	if !scope.Platform || scope.UserID != "usr_super" {
		panic("desktop releases require platform scope")
	}
	return fn(nil)
}

func TestDesktopReleaseServiceValidationAndAuthorization(t *testing.T) {
	s := NewPlatformService(desktopValidationStore{}, nil, DeploymentInfo{})
	super := auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_super", IsSuperAdmin: true})
	if _, err := s.CreateDesktopRelease(super, domain.DesktopRelease{Version: "bad"}); errs.From(err).Code != errs.CodeInvalidArgument {
		t.Fatalf("release validation: %v", err)
	}
	for _, tc := range []struct{ channel, recommended, minimum string }{
		{"other", "", ""}, {"stable", "1.0", ""}, {"beta", "1.0.0", "2.0.0"},
	} {
		_, err := s.UpdateDesktopReleasePolicy(super, tc.channel, domain.DesktopChannelPolicy{RecommendedVersion: tc.recommended, MinimumVersion: tc.minimum})
		if errs.From(err).Code != errs.CodeInvalidArgument {
			t.Fatalf("policy validation: %v", err)
		}
	}
	member := auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_member"})
	for _, ctx := range []context.Context{context.Background(), member} {
		want := errs.CodeUnauthenticated
		if _, ok := auth.FromContext(ctx); ok {
			want = errs.CodePermissionDenied
		}
		_, listErr := s.ListDesktopReleases(ctx, "", 0, "")
		_, createErr := s.CreateDesktopRelease(ctx, domain.DesktopRelease{})
		_, policyErr := s.UpdateDesktopReleasePolicy(ctx, "stable", domain.DesktopChannelPolicy{})
		for _, err := range []error{listErr, createErr, policyErr} {
			if err == nil || errs.From(err).Code != want {
				t.Fatalf("authorization: got %v, want %s", err, want)
			}
		}
	}
}

func TestDesktopPolicyUpdateURL(t *testing.T) {
	for _, base := range []string{"", "https://console.example.com", "https://console.example.com/"} {
		s := NewPlatformService(nil, nil, DeploymentInfo{PublicURL: base})
		for _, channel := range []string{"stable", "beta"} {
			view := s.desktopPolicyView(sqlc.DesktopChannelPolicy{Channel: channel})
			want := "/downloads/desktop/" + channel + "/"
			if base != "" {
				want = "https://console.example.com" + want
			}
			if view.UpdateURL != want {
				t.Fatalf("update URL = %q, want %q", view.UpdateURL, want)
			}
		}
	}
}
