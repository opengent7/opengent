package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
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

func ImageAvailableTo(img sqlc.CustomImage, projectID string) bool {
	if img.ProjectID.Valid {
		return img.ProjectID.String == projectID
	}
	return len(img.AllowedProjectIds) == 0 || slices.Contains(img.AllowedProjectIds, projectID)
}

func retainsCustomImage(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, imageID string) (bool, error) {
	if inst.CustomImageID.String != imageID || !inst.CustomImageBuildID.Valid {
		return false, nil
	}
	current, err := q.GetCustomImageBuild(ctx, sqlc.GetCustomImageBuildParams{TenantID: inst.TenantID, ID: inst.CustomImageBuildID.String})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return current.CustomImageID == imageID && current.ImageRef == inst.Image && current.RuntimeVersionID == inst.RuntimeVersionID &&
		(!current.ProjectID.Valid || current.ProjectID.String == inst.ProjectID), nil
}

func pendingImageBuild(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, plan domain.PendingApply, pending *domain.PendingImage, lock bool) (sqlc.CustomImageBuild, bool, error) {
	var empty sqlc.CustomImageBuild
	params := sqlc.GetCustomImageParams{TenantID: inst.TenantID, ID: plan.ImageID}
	var buildID string
	if pending != nil {
		buildID = pending.CustomImageBuildID
	}
	pinned := buildID != ""
	if !pinned {
		img, err := q.GetCustomImage(ctx, params)
		if errors.Is(err, pgx.ErrNoRows) {
			return empty, false, nil
		}
		if err != nil {
			return empty, false, err
		}
		candidate, _, ok, err := ImageBuildFor(ctx, q, inst, img, plan.RuntimeID)
		if err != nil || !ok {
			return empty, false, err
		}
		buildID = candidate.BuildID
	}
	var build sqlc.CustomImageBuild
	var err error
	if lock {
		build, err = LockUsableImageBuild(ctx, q, inst.TenantID, buildID)
	} else {
		build, err = q.GetUsableCustomImageBuild(ctx, sqlc.GetUsableCustomImageBuildParams{TenantID: inst.TenantID, ID: buildID})
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return empty, false, nil
	}
	if err != nil {
		return empty, false, err
	}
	img, err := q.GetCustomImage(ctx, params)
	if errors.Is(err, pgx.ErrNoRows) {
		return empty, false, nil
	}
	if err != nil {
		return empty, false, err
	}
	if img.ProjectID.Valid && img.ProjectID.String != inst.ProjectID {
		return empty, false, nil
	}
	rollback := pinned && inst.PendingRuntimeVersionID.Valid && inst.LastRuntimeRolloutID != ""
	if !rollback && (img.Status != domain.CustomImageActive || !ImageAvailableTo(img, inst.ProjectID)) {
		retained, err := retainsCustomImage(ctx, q, inst, img.ID)
		if err != nil || !retained {
			return empty, false, err
		}
	}
	if !pinned && (!img.PublishedRevision.Valid || img.PublishedRevision.Int32 != build.Revision) {
		return empty, false, nil
	}
	if build.Status != domain.BuildSucceeded || build.CustomImageID != img.ID || build.RuntimeVersionID != plan.RuntimeID ||
		(build.ProjectID.Valid && build.ProjectID.String != inst.ProjectID) || domain.ValidateImageRef(build.ImageRef) != nil {
		return empty, false, nil
	}
	return build, true, nil
}

type PendingResult struct {
	Applied            bool
	Waiting            bool
	RolloutBusy        bool
	retryRollout       *sqlc.RuntimeRolloutInstance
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

func resolvePending(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, lock bool) (sqlc.SetInstanceImageParams, PendingResult, error) {
	var empty sqlc.SetInstanceImageParams
	pending, err := domain.ParsePendingImage(inst.PendingImage)
	if err != nil || (!inst.PendingRuntimeVersionID.Valid && pending == nil) {
		return empty, PendingResult{}, err
	}
	loadRuntime := q.GetRuntimeVersionByID
	if lock {
		loadRuntime = q.GetRuntimeVersionForShare
	}
	var rv sqlc.RuntimeVersion
	usable := false
	if inst.PendingRuntimeVersionID.Valid {
		rv, err = loadRuntime(ctx, inst.PendingRuntimeVersionID.String)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return empty, PendingResult{}, err
		}
		usable = err == nil && (rv.Status == domain.RuntimePublished || rv.Status == domain.RuntimeDeprecated)
		if !usable && inst.LastRuntimeRolloutID != "" {
			return empty, PendingResult{Waiting: true}, nil
		}
	}
	plan := domain.PlanPendingApply(inst.RuntimeVersionID, inst.PendingRuntimeVersionID.String, usable, inst.CustomImageID.String, pending)
	if (plan.RuntimeChanged || plan.ImageChanged) && rv.ID != plan.RuntimeID {
		rv, err = loadRuntime(ctx, plan.RuntimeID)
		if err != nil {
			return empty, PendingResult{}, fmt.Errorf("load runtime %s: %w", plan.RuntimeID, err)
		}
	}
	set, result, err := pendingTarget(ctx, q, inst, rv, plan, pending, lock)
	if err != nil || result.Waiting || !inst.PendingRuntimeVersionID.Valid || inst.LastRuntimeRolloutID == "" {
		return set, result, err
	}
	allowed, err := rolloutPendingAllowed(ctx, q, inst, rv, lock, &result)
	if errors.Is(err, errRolloutBusy) {
		return empty, PendingResult{Waiting: true, RolloutBusy: true}, nil
	}
	if err != nil || !allowed {
		return empty, PendingResult{Waiting: true}, err
	}
	return set, result, nil
}

func pendingTarget(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, rv sqlc.RuntimeVersion,
	plan domain.PendingApply, pending *domain.PendingImage, lock bool,
) (sqlc.SetInstanceImageParams, PendingResult, error) {
	var empty sqlc.SetInstanceImageParams
	if !plan.RuntimeChanged && !plan.ImageChanged {
		return empty, PendingResult{}, nil
	}
	if plan.RuntimeChanged && rv.ID != effectiveRuntimeVersionID(inst) {
		compat, err := checkPendingRuntimeMigrationCompatibility(ctx, q, inst, rv)
		if err != nil {
			return empty, PendingResult{}, err
		}
		if !compat.Compatible {
			return empty, PendingResult{Incompatible: true, IncompatibleReason: compat.Reason}, nil
		}
	}
	set := sqlc.SetInstanceImageParams{TenantID: inst.TenantID, ID: inst.ID, RuntimeVersionID: rv.ID, Image: rv.ImageRef}
	if plan.ImageID != "" {
		build, ok, err := pendingImageBuild(ctx, q, inst, plan, pending, lock)
		if err != nil || !ok {
			return empty, PendingResult{Waiting: err == nil}, err
		}
		set.Image, set.CustomImageID, set.CustomImageBuildID = build.ImageRef, text(build.CustomImageID), text(build.ID)
	}
	return set, PendingResult{}, nil
}

func ApplyPending(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance) (sqlc.AgentInstance, PendingResult, error) {
	return applyPending(ctx, q, inst, "")
}

func applyPending(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, operationID string) (sqlc.AgentInstance, PendingResult, error) {
	set, result, err := resolvePending(ctx, q, inst, true)
	if err != nil || result.Waiting {
		return inst, result, err
	}
	if set.RuntimeVersionID == "" {
		if !inst.PendingRuntimeVersionID.Valid {
			return inst, result, nil
		}
		cur, err := q.SetPendingRuntime(ctx, sqlc.SetPendingRuntimeParams{TenantID: inst.TenantID, ID: inst.ID})
		if err != nil {
			return inst, PendingResult{}, err
		}
		if result.Incompatible && len(inst.PendingImage) > 0 {
			cur, err = q.SetPendingImage(ctx, sqlc.SetPendingImageParams{TenantID: inst.TenantID, ID: inst.ID})
			if err != nil {
				return inst, PendingResult{}, err
			}
		}
		result.Applied = !result.Incompatible
		return cur, result, nil
	}
	var cur sqlc.AgentInstance
	if inst.PendingRuntimeVersionID.Valid && inst.LastRuntimeRolloutID != "" {
		if tr := result.retryRollout; tr != nil {
			rec := audit.NewRecorder(clock.Real{})
			if err := UpdateForwardRolloutProgress(ctx, q, rec, tr, "pending", "pending_apply_retry", pgtype.Text{}, pgtype.Text{}); err != nil {
				return inst, PendingResult{}, err
			}
		}
		if operationID != "" {
			n, err := q.BindRolloutOperation(ctx, sqlc.BindRolloutOperationParams{
				TenantID: inst.TenantID, InstanceID: inst.ID, OperationID: operationID,
				RolloutID: inst.LastRuntimeRolloutID, MutationSeq: inst.RuntimeVersionMutationSeq,
			})
			if err != nil {
				return inst, PendingResult{}, err
			}
			if n != 1 {
				return inst, PendingResult{}, domain.ErrInvalidState
			}
		}
		cur, err = q.ApplyRolloutInstanceRuntimeImage(ctx, sqlc.ApplyRolloutInstanceRuntimeImageParams(set))
	} else {
		cur, err = q.SetInstanceImage(ctx, set)
	}
	if err != nil {
		return inst, PendingResult{}, err
	}
	return cur, PendingResult{Applied: true}, nil
}

func PreviewPending(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance) (sqlc.AgentInstance, bool, error) {
	set, _, err := resolvePending(ctx, q, inst, false)
	if err != nil || set.RuntimeVersionID == "" {
		return inst, false, err
	}
	inst.RuntimeVersionID, inst.Image = set.RuntimeVersionID, set.Image
	inst.CustomImageID, inst.CustomImageBuildID = set.CustomImageID, set.CustomImageBuildID
	return inst, true, nil
}

func EffectiveEnsureInstance(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance) (sqlc.AgentInstance, string, error) {
	eff, _, err := PreviewPending(ctx, q, inst)
	if err != nil {
		return inst, "", err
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
			if curBuild.CustomImageID != inst.CustomImageID.String || curBuild.RuntimeVersionID != inst.RuntimeVersionID {
				return domain.ImageBuildCandidate{}, false, nil
			}
			if curBuild.Platform != "" && slices.Contains(platforms, curBuild.Platform) {
				build, err := q.GetUsableCustomImageBuild(ctx, sqlc.GetUsableCustomImageBuildParams{TenantID: inst.TenantID, ID: curBuild.ID})
				if err == nil {
					return domain.ImageBuildCandidate{
						BuildID: build.ID, RuntimeVersionID: build.RuntimeVersionID, Platform: build.Platform, ImageRef: build.ImageRef,
					}, true, nil
				}
				if !errors.Is(err, pgx.ErrNoRows) {
					return domain.ImageBuildCandidate{}, false, err
				}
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
	return resolveTargetImage(ctx, q, inst, "")
}

func resolveTargetImage(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, operationID string) (sqlc.AgentInstance, error) {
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
		cur, result, err := applyPending(ctx, q, inst, operationID)
		if result.RolloutBusy {
			return inst, errRolloutBusy
		}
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
	cur, _, err := bindInstanceArchBuild(ctx, q, inst, chosen)
	return cur, err
}

func bindInstanceArchBuild(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, chosen domain.ImageBuildCandidate) (sqlc.AgentInstance, bool, error) {
	if inst.NodeID.Valid || !inst.CustomImageID.Valid || inst.RuntimeVersionID != chosen.RuntimeVersionID {
		return inst, false, nil
	}
	ok, err := LockImageBuildForBinding(ctx, q, inst.TenantID, inst.ProjectID, inst.CustomImageID.String, chosen)
	if err != nil || !ok {
		return inst, false, err
	}
	cur, err := q.SetInstanceImageBuild(ctx, sqlc.SetInstanceImageBuildParams{
		TenantID: inst.TenantID, ID: inst.ID, Image: chosen.ImageRef, CustomImageBuildID: text(chosen.BuildID),
	})
	return cur, err == nil, err
}
