package lifecycle

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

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

// InstanceImagePlatforms 返回已有实例可以使用的构建平台：已放置到节点时只能是该节点的架构（换镜像不能跨架构）；
// 否则当前构建的架构优先，其次按平台设置。
func InstanceImagePlatforms(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance) ([]string, error) {
	configured, err := ImageBuildPlatforms(ctx, q)
	if err != nil {
		return nil, err
	}
	if inst.NodeID.Valid {
		arch, err := q.GetNodeArch(ctx, sqlc.GetNodeArchParams{TenantID: inst.TenantID, ID: inst.NodeID.String})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
		if arch != "" {
			return domain.InstancePlatforms(configured, []string{arch}), nil
		}
	}
	if inst.CustomImageBuildID.Valid {
		p, err := q.GetImageBuildPlatform(ctx, sqlc.GetImageBuildPlatformParams{TenantID: inst.TenantID, ID: inst.CustomImageBuildID.String})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
		if p != "" {
			return domain.InstancePlatforms(configured, []string{domain.PlatformArch(p)}), nil
		}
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
