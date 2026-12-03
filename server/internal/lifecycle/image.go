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

// 实例的自定义镜像（CI5，plan-custom-images.md 3.2、3.3）：解析"已发布修订 × Runtime 版本 × 架构"的构建，并在启动前
// 应用待生效的 Runtime 版本与镜像变更。供生命周期控制器与 service（创建实例、:upgrade、发布计划、拉黑回退）共用。

// WarningCustomImageUnavailable 是实例警告代码：Runtime 被拉黑而自定义镜像无法在推荐版本上及时就绪，实例在下次启动时改用推荐版本的
// 标准镜像（data.custom_image_id、data.runtime_version_id、data.reason，见 domain.Fallback*）。
// 同时保存在实例的 image_warning 上（domain.InstanceImageWarning）。
const WarningCustomImageUnavailable = domain.WarningCustomImageUnavailable

// LoadImageBuilds 返回镜像某个修订的成功构建（Runtime 为 published 或 deprecated）。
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

// ImageBuildPlatforms 返回平台设置中的构建架构（platform_settings.image_build.platforms，默认 linux/amd64）。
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

// InstanceImagePlatforms 返回已有实例可以使用的构建平台：已放置到节点或指定机器时限于该目标的架构（换镜像不能跨架构，沙箱目标固定 amd64）；
// 否则当前构建的架构优先，其次按平台设置。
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

// ImageBuildFor 解析实例在指定 Runtime 版本上应使用的构建：镜像已发布修订的成功构建，架构按 InstanceImagePlatforms。
// 镜像没有已发布修订或没有可用构建时 ok 为假；platform 是首选架构（排队构建时使用）。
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

// PendingResult 是应用待生效变更的结果。
type PendingResult struct {
	// Applied 表示实例的 Runtime 版本或镜像已更新（或只是清除了已不可用的待生效版本）。
	Applied bool
	// Waiting 表示自定义镜像在目标 Runtime 上还没有可用构建：保留当前版本与镜像，待生效标记不清除（plan 3.3）。
	Waiting bool
}

// ApplyPending 在下发 Ensure 前应用待生效的 Runtime 版本（:upgrade、发布计划、拉黑升级）与镜像变更（:upgrade 换镜像、
// 修订发布、拉黑回退）。调用方持有实例行锁或处于实例的操作中。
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
		// 待生效版本已不可用（或与当前相同）：保留当前版本，只清除待生效版本。
		cur, err := q.SetPendingRuntime(ctx, sqlc.SetPendingRuntimeParams{TenantID: inst.TenantID, ID: inst.ID})
		return cur, PendingResult{Applied: true}, err
	}
	rv, err := q.GetRuntimeVersion(ctx, plan.RuntimeID)
	if err != nil {
		return inst, PendingResult{}, fmt.Errorf("load runtime %s: %w", plan.RuntimeID, err)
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
		build, _, ok, err := ImageBuildFor(ctx, q, inst, img, rv.ID)
		if err != nil {
			return inst, PendingResult{}, err
		}
		if !ok {
			return inst, PendingResult{Waiting: true}, nil
		}
		set.Image, set.CustomImageID, set.CustomImageBuildID = build.ImageRef, text(img.ID), text(build.BuildID)
	}
	cur, err := q.SetInstanceImage(ctx, set)
	if err != nil {
		return inst, PendingResult{}, err
	}
	return cur, PendingResult{Applied: true}, nil
}

// EffectiveEnsureInstance 在不修改数据库记录的前提下计算本次进入 phaseEnsure 时 ApplyPending 将实际采用的实例镜像与架构，
// 使 schedule 阶段按 Ensure 即将运行的镜像判断目标能力与节点架构，同时在容量等待取消时不提前抹除待生效标记。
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

// ResolveInstanceArchBuild 为未放置的自定义镜像实例按给定平台偏好选择同版本构建（优先当前构建所在修订，其次已发布修订）。
// 在线验证实例（CI4，verifying）固定验证指定构建，不跨架构切换。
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

// ResolveTargetImage 在未放置实例进入调度前对齐显式目标的自定义镜像构建（:restore 应用待生效镜像，以及跨架构/沙箱目标的
// :rebuild 切换到目标架构上的同版本构建），避免调度器仍按归档或原节点遗留的旧构建架构误拒显式目标。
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
