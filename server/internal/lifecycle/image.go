package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

const WarningCustomImageUnavailable = domain.WarningCustomImageUnavailable

func LoadImageBuilds(ctx context.Context, q *sqlc.Queries, tenantID, imageID string, revision int32) ([]domain.ImageBuildCandidate, error) {
	rows, err := q.ListResolvableImageBuilds(ctx, sqlc.ListResolvableImageBuildsParams{TenantID: tenantID, CustomImageID: imageID, Revision: revision})
	if err != nil {
		return nil, fmt.Errorf("list builds of %s/%d: %w", imageID, revision, err)
	}
	out := make([]domain.ImageBuildCandidate, 0, len(rows))
	for _, r := range rows {
		out = append(out, domain.ImageBuildCandidate{
			BuildID: r.ID, RuntimeVersionID: r.RuntimeVersionID, Platform: r.Platform, ImageRef: r.ImageRef,
			RuntimeStatus: r.RuntimeStatus, RuntimeCreatedAt: r.RuntimeCreatedAt.Time, FinishedAt: r.FinishedAt.Time,
		})
	}
	return out, nil
}

func ImageBuildPlatforms(ctx context.Context, q *sqlc.Queries) ([]string, error) {
	ps, err := q.GetPlatformSettings(ctx)
	if err != nil {
		return nil, err
	}
	s, err := domain.ParseImageBuildSettings(ps.ImageBuild)
	if err != nil {
		return nil, err
	}
	return s.Platforms, nil
}

func InstanceImagePlatforms(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance) ([]string, error) {
	configured, err := ImageBuildPlatforms(ctx, q)
	if err != nil {
		return nil, err
	}
	var currentArch string
	if inst.CustomImageBuildID.Valid {
		p, err := q.GetImageBuildPlatform(ctx, sqlc.GetImageBuildPlatformParams{TenantID: inst.TenantID, ID: inst.CustomImageBuildID.String})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
		currentArch = domain.PlatformArch(p)
	}
	if inst.NodeID.Valid {
		row, err := q.GetNodeArchAndCluster(ctx, sqlc.GetNodeArchAndClusterParams{TenantID: inst.TenantID, ID: inst.NodeID.String})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
		arches, complete := NodeArchesKnown(row.Arch, row.Cluster)
		if !complete {
			arches = CandidateArches(row.Arch, row.Cluster)
		}
		if len(arches) > 0 {
			if currentArch != "" && slices.Contains(arches, currentArch) {
				out := domain.InstancePlatforms(configured, []string{currentArch})
				if !complete {
					for _, p := range domain.InstancePlatforms(configured, arches) {
						if !slices.Contains(out, p) {
							out = append(out, p)
						}
					}
				}
				return out, nil
			}
			return domain.InstancePlatforms(configured, arches), nil
		}
	} else if inst.TargetID.Valid {
		targetType, err := q.GetTargetType(ctx, sqlc.GetTargetTypeParams{TenantID: inst.TenantID, ID: inst.TargetID.String})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
		var (
			arches        []string
			anyIncomplete bool
		)
		if err == nil {
			if targetType == "sandbox" {
				arches = []string{domain.SandboxImageArch}
			} else {
				rows, err := q.ListTargetNodesArchAndCluster(ctx, sqlc.ListTargetNodesArchAndClusterParams{TenantID: inst.TenantID, TargetID: inst.TargetID.String})
				if err != nil {
					return nil, err
				}
				for _, r := range rows {
					nodeArches, complete := NodeArchesKnown(r.Arch, r.Cluster)
					if !complete {
						anyIncomplete = true
						nodeArches = CandidateArches(r.Arch, r.Cluster)
					}
					for _, a := range nodeArches {
						if !slices.Contains(arches, a) {
							arches = append(arches, a)
						}
					}
				}
			}
		}
		if len(arches) > 0 {
			if currentArch != "" && slices.Contains(arches, currentArch) {
				out := domain.InstancePlatforms(configured, []string{currentArch})
				if anyIncomplete {
					for _, p := range domain.InstancePlatforms(configured, arches) {
						if !slices.Contains(out, p) {
							out = append(out, p)
						}
					}
				}
				return out, nil
			}
			return domain.InstancePlatforms(configured, arches), nil
		}
	}
	if currentArch != "" {
		out := domain.InstancePlatforms(configured, []string{currentArch})
		for _, p := range configured {
			if !slices.Contains(out, p) {
				out = append(out, p)
			}
		}
		return out, nil
	}
	return configured, nil
}

func ImageBuildFor(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, img sqlc.CustomImage, runtimeID string,
) (build domain.ImageBuildCandidate, platform string, ok bool, err error) {
	platforms, err := InstanceImagePlatforms(ctx, q, inst)
	if err != nil {
		return build, "", false, err
	}
	if len(platforms) > 0 {
		platform = platforms[0]
	}
	if !img.PublishedRevision.Valid {
		return build, platform, false, nil
	}
	cands, err := LoadImageBuilds(ctx, q, img.TenantID, img.ID, img.PublishedRevision.Int32)
	if err != nil {
		return build, platform, false, err
	}
	build, ok = domain.PickImageBuild(cands, runtimeID, platforms)
	return build, platform, ok, nil
}

type PendingResult struct {
	Applied            bool
	Waiting            bool
	Incompatible       bool
	IncompatibleReason string
}

func checkPendingRuntimeMigrationCompatibility(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, targetRV sqlc.RuntimeVersion) (domain.T3MigrationCompatResult, error) {
	if effectiveRuntimeVersionID(inst) == targetRV.ID {
		return domain.T3MigrationCompatResult{Compatible: true}, nil
	}
	recorded, err := domain.ParseT3RecordedMigrations(inst.T3RecordedMigrations)
	if err != nil {
		return domain.T3MigrationCompatResult{}, err
	}
	targetKnown, err := domain.ParseRuntimeT3V2Migrations(targetRV.T3V2Migrations)
	if err != nil {
		return domain.T3MigrationCompatResult{}, err
	}
	var (
		unverifiedKnown []int
		unverifiedNewer bool
	)
	if inst.T3MigrationUnverifiedRuntimeID != "" && inst.T3MigrationUnverifiedRuntimeID != targetRV.ID {
		if unverifiedRV, uerr := q.GetRuntimeVersionByID(ctx, inst.T3MigrationUnverifiedRuntimeID); uerr == nil {
			unverifiedKnown, err = domain.ParseRuntimeT3V2Migrations(unverifiedRV.T3V2Migrations)
			if err != nil {
				return domain.T3MigrationCompatResult{}, err
			}
			unverifiedNewer = targetRV.CreatedAt.Valid && unverifiedRV.CreatedAt.Valid && targetRV.CreatedAt.Time.Before(unverifiedRV.CreatedAt.Time)
		} else if !errors.Is(uerr, pgx.ErrNoRows) {
			return domain.T3MigrationCompatResult{}, fmt.Errorf("load unverified runtime %s: %w", inst.T3MigrationUnverifiedRuntimeID, uerr)
		}
	}
	return domain.EvaluateT3MigrationCompatibility(recorded, targetKnown, inst.T3MigrationUnverifiedRuntimeID, unverifiedKnown, unverifiedNewer, targetRV.ID), nil
}

func ApplyPending(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance) (sqlc.AgentInstance, PendingResult, error) {
	pending, err := domain.ParsePendingImage(inst.PendingImage)
	if err != nil {
		return inst, PendingResult{}, err
	}
	if !inst.PendingRuntimeVersionID.Valid && pending == nil {
		return inst, PendingResult{}, nil
	}
	usable := false
	if inst.PendingRuntimeVersionID.Valid {
		rv, err := q.GetRuntimeVersion(ctx, inst.PendingRuntimeVersionID.String)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return inst, PendingResult{}, err
		}
		usable = err == nil && (rv.Status == domain.RuntimePublished || rv.Status == domain.RuntimeDeprecated)
	}
	plan := domain.PlanPendingApply(inst.RuntimeVersionID, inst.PendingRuntimeVersionID.String, usable, inst.CustomImageID.String, pending)
	if !plan.RuntimeChanged && !plan.ImageChanged {
		cur, err := q.SetPendingRuntime(ctx, sqlc.SetPendingRuntimeParams{TenantID: inst.TenantID, ID: inst.ID})
		return cur, PendingResult{Applied: true}, err
	}
	rv, err := q.GetRuntimeVersion(ctx, plan.RuntimeID)
	if err != nil {
		return inst, PendingResult{}, fmt.Errorf("load runtime %s: %w", plan.RuntimeID, err)
	}
	if plan.RuntimeChanged && rv.ID != effectiveRuntimeVersionID(inst) {
		compat, cerr := checkPendingRuntimeMigrationCompatibility(ctx, q, inst, rv)
		if cerr != nil {
			return inst, PendingResult{}, cerr
		}
		if !compat.Compatible {
			cur, err := q.SetPendingRuntime(ctx, sqlc.SetPendingRuntimeParams{TenantID: inst.TenantID, ID: inst.ID})
			if err != nil {
				return inst, PendingResult{}, err
			}
			if pending != nil {
				cur, err = q.SetPendingImage(ctx, sqlc.SetPendingImageParams{TenantID: inst.TenantID, ID: inst.ID})
				if err != nil {
					return inst, PendingResult{}, err
				}
			}
			return cur, PendingResult{Incompatible: true, IncompatibleReason: compat.Reason}, nil
		}
	}
	set := sqlc.SetInstanceImageParams{TenantID: inst.TenantID, ID: inst.ID, RuntimeVersionID: rv.ID, Image: rv.ImageRef}
	if plan.ImageID != "" {
		img, err := q.GetCustomImage(ctx, sqlc.GetCustomImageParams{TenantID: inst.TenantID, ID: plan.ImageID})
		if errors.Is(err, pgx.ErrNoRows) {
			return inst, PendingResult{Waiting: true}, nil
		}
		if err != nil {
			return inst, PendingResult{}, err
		}
		if pending != nil && pending.CustomImageBuildID != "" {
			b, err := q.GetCustomImageBuild(ctx, sqlc.GetCustomImageBuildParams{TenantID: inst.TenantID, ID: pending.CustomImageBuildID})
			if errors.Is(err, pgx.ErrNoRows) {
				return inst, PendingResult{Waiting: true}, nil
			}
			if err != nil {
				return inst, PendingResult{}, err
			}
			if b.Status != domain.BuildSucceeded || b.CustomImageID != img.ID || b.RuntimeVersionID != rv.ID || b.ImageRef == "" {
				return inst, PendingResult{Waiting: true}, nil
			}
			set.Image, set.CustomImageID, set.CustomImageBuildID = b.ImageRef, text(img.ID), text(b.ID)
		} else {
			build, _, ok, err := ImageBuildFor(ctx, q, inst, img, rv.ID)
			if err != nil {
				return inst, PendingResult{}, err
			}
			if !ok {
				return inst, PendingResult{Waiting: true}, nil
			}
			set.Image, set.CustomImageID, set.CustomImageBuildID = build.ImageRef, text(img.ID), text(build.BuildID)
		}
	}
	if pending == nil && inst.PendingRuntimeVersionID.Valid && inst.LastRuntimeRolloutID != "" {
		cur, err := q.ApplyRolloutInstanceRuntimeImage(ctx, sqlc.ApplyRolloutInstanceRuntimeImageParams(set))
		if err != nil {
			return inst, PendingResult{}, err
		}
		return cur, PendingResult{Applied: true}, nil
	}
	cur, err := q.SetInstanceImage(ctx, set)
	if err != nil {
		return inst, PendingResult{}, err
	}
	return cur, PendingResult{Applied: true}, nil
}

func EffectiveEnsureInstance(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance) (sqlc.AgentInstance, string, error) {
	eff := inst
	pending, err := domain.ParsePendingImage(inst.PendingImage)
	if err != nil {
		return inst, "", err
	}
	if inst.PendingRuntimeVersionID.Valid || pending != nil {
		usable := false
		if inst.PendingRuntimeVersionID.Valid {
			rv, err := q.GetRuntimeVersion(ctx, inst.PendingRuntimeVersionID.String)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return inst, "", err
			}
			usable = err == nil && (rv.Status == domain.RuntimePublished || rv.Status == domain.RuntimeDeprecated)
		}
		plan := domain.PlanPendingApply(inst.RuntimeVersionID, inst.PendingRuntimeVersionID.String, usable, inst.CustomImageID.String, pending)
		if plan.RuntimeChanged || plan.ImageChanged {
			rv, err := q.GetRuntimeVersion(ctx, plan.RuntimeID)
			if err != nil {
				return inst, "", fmt.Errorf("load runtime %s: %w", plan.RuntimeID, err)
			}
			if plan.ImageID == "" {
				eff.RuntimeVersionID = rv.ID
				eff.Image = rv.ImageRef
				eff.CustomImageID = pgtype.Text{}
				eff.CustomImageBuildID = pgtype.Text{}
			} else {
				img, err := q.GetCustomImage(ctx, sqlc.GetCustomImageParams{TenantID: inst.TenantID, ID: plan.ImageID})
				if err != nil && !errors.Is(err, pgx.ErrNoRows) {
					return inst, "", err
				}
				if err == nil {
					if pending != nil && pending.CustomImageBuildID != "" {
						b, berr := q.GetCustomImageBuild(ctx, sqlc.GetCustomImageBuildParams{TenantID: inst.TenantID, ID: pending.CustomImageBuildID})
						if berr != nil && !errors.Is(berr, pgx.ErrNoRows) {
							return inst, "", berr
						}
						if berr == nil && b.Status == domain.BuildSucceeded && b.CustomImageID == img.ID && b.RuntimeVersionID == rv.ID && b.ImageRef != "" {
							eff.RuntimeVersionID = rv.ID
							eff.Image = b.ImageRef
							eff.CustomImageID = text(img.ID)
							eff.CustomImageBuildID = text(b.ID)
							return eff, domain.PlatformArch(b.Platform), nil
						}
					} else {
						build, _, ok, err := ImageBuildFor(ctx, q, inst, img, rv.ID)
						if err != nil {
							return inst, "", err
						}
						if ok {
							eff.RuntimeVersionID = rv.ID
							eff.Image = build.ImageRef
							eff.CustomImageID = text(img.ID)
							eff.CustomImageBuildID = text(build.BuildID)
							return eff, domain.PlatformArch(build.Platform), nil
						}
					}
				}
			}
		}
	}
	imageArch := ""
	if eff.CustomImageBuildID.Valid {
		platform, err := q.GetImageBuildPlatform(ctx, sqlc.GetImageBuildPlatformParams{TenantID: eff.TenantID, ID: eff.CustomImageBuildID.String})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return eff, "", err
		}
		imageArch = domain.PlatformArch(platform)
	}
	return eff, imageArch, nil
}

func ResolveInstanceArchBuild(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, platforms []string) (domain.ImageBuildCandidate, bool, error) {
	if inst.NodeID.Valid || !inst.CustomImageID.Valid || len(platforms) == 0 {
		return domain.ImageBuildCandidate{}, false, nil
	}
	var currentRevision int32
	hasCurrentRevision := false
	if inst.CustomImageBuildID.Valid {
		curBuild, err := q.GetCustomImageBuild(ctx, sqlc.GetCustomImageBuildParams{TenantID: inst.TenantID, ID: inst.CustomImageBuildID.String})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return domain.ImageBuildCandidate{}, false, err
		}
		if err == nil {
			if curBuild.Status == domain.BuildVerifying {
				return domain.ImageBuildCandidate{}, false, nil
			}
			if curBuild.Platform != "" && slices.Contains(platforms, curBuild.Platform) {
				return domain.ImageBuildCandidate{
					BuildID: curBuild.ID, RuntimeVersionID: curBuild.RuntimeVersionID, Platform: curBuild.Platform, ImageRef: curBuild.ImageRef,
				}, true, nil
			}
			currentRevision = curBuild.Revision
			hasCurrentRevision = true
		}
	}
	img, err := q.GetCustomImage(ctx, sqlc.GetCustomImageParams{TenantID: inst.TenantID, ID: inst.CustomImageID.String})
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ImageBuildCandidate{}, false, nil
	}
	if err != nil {
		return domain.ImageBuildCandidate{}, false, err
	}
	if hasCurrentRevision {
		cands, err := LoadImageBuilds(ctx, q, img.TenantID, img.ID, currentRevision)
		if err != nil {
			return domain.ImageBuildCandidate{}, false, err
		}
		if chosen, ok := domain.PickImageBuild(cands, inst.RuntimeVersionID, platforms); ok {
			return chosen, true, nil
		}
	}
	if img.PublishedRevision.Valid && (!hasCurrentRevision || img.PublishedRevision.Int32 != currentRevision) {
		cands, err := LoadImageBuilds(ctx, q, img.TenantID, img.ID, img.PublishedRevision.Int32)
		if err != nil {
			return domain.ImageBuildCandidate{}, false, err
		}
		if chosen, ok := domain.PickImageBuild(cands, inst.RuntimeVersionID, platforms); ok {
			return chosen, true, nil
		}
	}
	return domain.ImageBuildCandidate{}, false, nil
}

func ResolveTargetImage(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance) (sqlc.AgentInstance, error) {
	if inst.NodeID.Valid {
		return inst, nil
	}
	if inst.CustomImageBuildID.Valid {
		curBuild, err := q.GetCustomImageBuild(ctx, sqlc.GetCustomImageBuildParams{TenantID: inst.TenantID, ID: inst.CustomImageBuildID.String})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return inst, err
		}
		if err == nil && curBuild.Status == domain.BuildVerifying {
			return inst, nil
		}
	}
	if inst.PendingRuntimeVersionID.Valid || len(inst.PendingImage) > 0 {
		cur, _, err := ApplyPending(ctx, q, inst)
		if err != nil {
			return inst, err
		}
		inst = cur
	}
	if !inst.CustomImageID.Valid || !inst.TargetID.Valid {
		return inst, nil
	}
	platforms, err := InstanceImagePlatforms(ctx, q, inst)
	if err != nil || len(platforms) == 0 {
		return inst, err
	}
	chosen, ok, err := ResolveInstanceArchBuild(ctx, q, inst, platforms)
	if err != nil || !ok || chosen.BuildID == inst.CustomImageBuildID.String {
		return inst, err
	}
	return q.SetInstanceImageBuild(ctx, sqlc.SetInstanceImageBuildParams{
		TenantID: inst.TenantID, ID: inst.ID, Image: chosen.ImageRef, CustomImageBuildID: text(chosen.BuildID),
	})
}
