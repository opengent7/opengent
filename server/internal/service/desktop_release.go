package service

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type DesktopReleasePage = Page[DesktopReleaseView]

func (s *PlatformService) ListDesktopReleases(ctx context.Context, channel string, pageSize int, pageToken string) (*DesktopReleasePage, error) {
	var page DesktopReleasePage
	err := s.platform(ctx, authz.PlatformManageSettings, func(q *sqlc.Queries, _ string) error {
		if channel != "" {
			if err := domain.ValidateDesktopChannel(channel); err != nil {
				return invalidArgument("channel", err)
			}
		}
		afterAt, afterID, size, err := pageArgs(pageToken, pageSize)
		if err != nil {
			return err
		}
		rows, err := q.ListDesktopReleases(ctx, sqlc.ListDesktopReleasesParams{
			Channel: optText(channel), AfterCreatedAt: afterAt, AfterID: afterID, PageLimit: pageLimit(size),
		})
		if err != nil {
			return err
		}
		page, err = buildPageErr(rows, size,
			func(r sqlc.DesktopRelease) (time.Time, string) { return r.CreatedAt.Time, r.ID },
			newDesktopReleaseView,
		)
		return err
	})
	return &page, err
}

func (s *PlatformService) CreateDesktopRelease(ctx context.Context, in domain.DesktopRelease) (DesktopReleaseView, error) {
	var out sqlc.DesktopRelease
	err := s.platform(ctx, authz.PlatformManageSettings, func(q *sqlc.Queries, userID string) error {
		if err := in.Validate(); err != nil {
			return invalidArgument("release", err)
		}
		files, err := json.Marshal(in.Files)
		if err != nil {
			return fmt.Errorf("encode desktop release files: %w", err)
		}
		out, err = q.CreateDesktopRelease(ctx, sqlc.CreateDesktopReleaseParams{
			ID: ids.New(ids.DesktopRelease), Version: in.Version, Channel: in.Channel, Platform: in.Platform,
			Arch: in.Arch, Files: files, Sha256: strings.ToLower(in.SHA256),
			StagingPercentage: int32(in.StagingPercentage), CreatedBy: userID, //nolint:gosec // validated 0..100
		})
		if err != nil {
			return conflictOr(err, "desktop release already exists")
		}
		return s.audit.Record(ctx, q, audit.Entry{
			ActorRole: "super_admin", Action: "createDesktopRelease", ResourceType: "desktop_release", ResourceID: out.ID,
			Params: map[string]any{"version": in.Version, "channel": in.Channel, "platform": in.Platform, "arch": in.Arch, "staging_percentage": in.StagingPercentage},
		})
	})
	if err != nil {
		return DesktopReleaseView{}, err
	}
	return newDesktopReleaseView(out)
}

type DesktopPolicyView struct {
	domain.DesktopChannelPolicy
	Channel   string
	UpdateURL string
}

func (s *PlatformService) desktopPolicyView(row sqlc.DesktopChannelPolicy) DesktopPolicyView {
	return DesktopPolicyView{
		DesktopChannelPolicy: domain.DesktopChannelPolicy{RecommendedVersion: row.RecommendedVersion, MinimumVersion: row.MinimumVersion},
		Channel:              row.Channel, UpdateURL: strings.TrimRight(s.deploy.PublicURL, "/") + "/downloads/desktop/" + row.Channel + "/",
	}
}

func (s *PlatformService) DesktopReleasePolicy(ctx context.Context) ([]DesktopPolicyView, error) {
	rows, err := s.store.Queries().ListDesktopChannelPolicies(ctx)
	if err != nil {
		return nil, fmt.Errorf("list desktop channel policies: %w", err)
	}
	return mapRows(rows, s.desktopPolicyView), nil
}

func (s *PlatformService) UpdateDesktopReleasePolicy(ctx context.Context, channel string, in domain.DesktopChannelPolicy) (DesktopPolicyView, error) {
	var out DesktopPolicyView
	err := s.platformSession(ctx, authz.PlatformManageSettings, func(q *sqlc.Queries, userID string) error {
		if err := domain.ValidateDesktopChannel(channel); err != nil {
			return invalidArgument("channel", err)
		}
		if err := in.Validate(); err != nil {
			return invalidArgument("policy", err)
		}
		row, err := q.UpdateDesktopChannelPolicy(ctx, sqlc.UpdateDesktopChannelPolicyParams{
			Channel: channel, RecommendedVersion: in.RecommendedVersion, MinimumVersion: in.MinimumVersion, UpdatedBy: userID,
		})
		if err != nil {
			return err
		}
		out = s.desktopPolicyView(row)
		return s.audit.Record(ctx, q, audit.Entry{
			ActorRole: "super_admin", Action: "updateDesktopReleasePolicy", ResourceType: "desktop_channel_policy", ResourceID: channel,
			Params: map[string]any{"recommended_version": in.RecommendedVersion, "minimum_version": in.MinimumVersion},
		})
	})
	return out, err
}
