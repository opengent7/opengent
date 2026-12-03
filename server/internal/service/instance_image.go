package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// 实例接入自定义镜像（CI5，plan-custom-images.md 3.2、3.3）：创建实例时的解析顺序、项目 / 租户默认镜像、成员选择、
// :upgrade 换镜像，以及系统触发的构建（Runtime 发布、发布计划等待、Runtime 拉黑）。

// imageActor 是系统触发构建在审计中的主体。
const imageActor = "image-build"

// imageOption 返回镜像相对于项目的状态。
func imageOption(img sqlc.CustomImage, projectID string) domain.ImageOption {
	return domain.ImageOption{
		ID: img.ID, Published: img.PublishedRevision.Valid, Active: img.Status == domain.CustomImageActive,
		Available: availableTo(img, projectID),
	}
}

// imageNotSelectable 把不可选的原因映射为 INVALID_ARGUMENT。
func imageNotSelectable(field, imageID, reason string) error {
	return errs.New(errs.CodeInvalidArgument, "the custom image cannot be selected for this project").
		WithDetails(map[string]any{"field": field, "custom_image_id": imageID, "reason": reason})
}

// imageNotReady 是 409 IMAGE_NOT_READY：镜像在目标 Runtime 版本（与架构）上还没有可用构建。
func imageNotReady(ctx context.Context, q *sqlc.Queries, img sqlc.CustomImage, runtimeID, platform string) error {
	details := map[string]any{"custom_image_id": img.ID, "runtime_version_id": runtimeID, "build_status": ""}
	if img.PublishedRevision.Valid && platform != "" {
		b, err := q.GetLatestImageBuildFor(ctx, sqlc.GetLatestImageBuildForParams{
			TenantID: img.TenantID, CustomImageID: img.ID, Revision: img.PublishedRevision.Int32, RuntimeVersionID: runtimeID, Platform: platform,
		})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if err == nil {
			details["build_status"], details["build_id"] = b.Status, b.ID
		}
	}
	return errs.New(errs.CodeImageNotReady, "the custom image has no usable build for this runtime version yet").WithDetails(details)
}

// loadSelectableImage 读取请求中显式选择的镜像：本租户中不存在或调用者看不到的返回 404；不能被该项目使用的返回
// INVALID_ARGUMENT（details.reason）。
func loadSelectableImage(ctx context.Context, q *sqlc.Queries, p authz.Principal, tenantID, projectID, imageID, field string) (sqlc.CustomImage, error) {
	img, err := q.GetCustomImage(ctx, sqlc.GetCustomImageParams{TenantID: tenantID, ID: imageID})
	if errors.Is(err, pgx.ErrNoRows) {
		return img, errs.NotFound("custom image")
	}
	if err != nil {
		return img, err
	}
	a, err := newImageAccess(ctx, q, tenantID, p)
	if err != nil {
		return img, err
	}
	if !a.visible(img) {
		return img, errs.NotFound("custom image")
	}
	if reason := imageOption(img, projectID).Unselectable(); reason != "" {
		return img, imageNotSelectable(field, img.ID, reason)
	}
	return img, nil
}

// optionalImage 读取默认镜像（不存在时视为未设置）。
func optionalImage(ctx context.Context, q *sqlc.Queries, tenantID string, id pgtype.Text, projectID string) (*domain.ImageOption, error) {
	if !id.Valid || id.String == "" {
		return nil, nil
	}
	img, err := q.GetCustomImage(ctx, sqlc.GetCustomImageParams{TenantID: tenantID, ID: id.String})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	o := imageOption(img, projectID)
	return &o, nil
}

// createImageResult 是创建实例时解析出的镜像。
type createImageResult struct {
	image     *instanceCustomImage
	runtimeID string
	selection domain.ImageSelection
}

// resolveCreateImage 按 plan 3.2 的顺序选择镜像，并按 3.3"新建实例"选择构建：平台默认 Runtime 版本上的构建优先，否则取
// 最新一个仍为 published 且有构建的版本；都没有时 409 IMAGE_NOT_READY。架构按指定机器的架构（沙箱目标为 amd64，节点型目标按节点）或平台设置。
func resolveCreateImage(ctx context.Context, q *sqlc.Queries, p authz.Principal, role string, project sqlc.Project,
	requested string, standard bool, targetID, targetType string, defaultRuntime sqlc.RuntimeVersion, checkTarget func() error,
) (createImageResult, error) {
	out := createImageResult{runtimeID: defaultRuntime.ID}
	defaults, err := q.ListTenantImageDefaults(ctx, sqlc.ListTenantImageDefaultsParams{TenantID: project.TenantID, ProjectID: project.ID})
	if err != nil {
		return out, err
	}
	req := domain.ImageRequest{ChoiceAllowed: true, Standard: standard}
	if standard {
		req.StandardAllowed = authz.CanChooseStandardImage(p, role, defaults.MemberImageChoice, defaults.StandardImageChoice) == nil
	}
	if requested != "" {
		if err := authz.CanChooseCustomImage(p, role, defaults.MemberImageChoice); err != nil {
			return out, err
		}
		img, err := loadSelectableImage(ctx, q, p, project.TenantID, project.ID, requested, "custom_image_id")
		if err != nil {
			return out, err
		}
		o := imageOption(img, project.ID)
		req.Explicit = &o
	}
	if req.ProjectDefault, err = optionalImage(ctx, q, project.TenantID, defaults.ProjectDefault, project.ID); err != nil {
		return out, err
	}
	if req.TenantDefault, err = optionalImage(ctx, q, project.TenantID, defaults.TenantDefault, project.ID); err != nil {
		return out, err
	}
	sel, err := domain.SelectInstanceImage(req)
	var nse *domain.ImageNotSelectableError
	switch {
	case errors.As(err, &nse):
		return out, imageNotSelectable("custom_image_id", nse.ImageID, nse.Reason)
	case errors.Is(err, domain.ErrImageChoiceDisabled):
		return out, authz.CanChooseCustomImage(p, role, false)
	case errors.Is(err, domain.ErrStandardImageChoiceDisabled):
		return out, authz.CanChooseStandardImage(p, role, defaults.MemberImageChoice, defaults.StandardImageChoice)
	case err != nil:
		return out, err
	}
	out.selection = sel
	if sel.ImageID == "" {
		return out, nil
	}
	if checkTarget != nil {
		if err := checkTarget(); err != nil {
			return out, err
		}
	}
	img, err := q.GetCustomImage(ctx, sqlc.GetCustomImageParams{TenantID: project.TenantID, ID: sel.ImageID})
	if err != nil {
		return out, err
	}
	configured, err := lifecycle.ImageBuildPlatforms(ctx, q)
	if err != nil {
		return out, err
	}
	var arches []string
	if targetID != "" {
		if targetType == "sandbox" {
			arches = []string{domain.SandboxImageArch}
		} else {
			rows, err := q.ListTargetNodesArchAndCluster(ctx, sqlc.ListTargetNodesArchAndClusterParams{TenantID: project.TenantID, TargetID: targetID})
			if err != nil {
				return out, err
			}
			for _, r := range rows {
				for _, a := range lifecycle.CandidateArches(r.Arch, r.Cluster) {
					if !slices.Contains(arches, a) {
						arches = append(arches, a)
					}
				}
			}
		}
	}
	platforms := domain.InstancePlatforms(configured, arches)
	cands, err := lifecycle.LoadImageBuilds(ctx, q, img.TenantID, img.ID, img.PublishedRevision.Int32)
	if err != nil {
		return out, err
	}
	build, ok := domain.PickNewInstanceBuild(cands, defaultRuntime.ID, platforms)
	if !ok {
		first := ""
		if len(platforms) > 0 {
			first = platforms[0]
		}
		return out, imageNotReady(ctx, q, img, defaultRuntime.ID, first)
	}
	out.image = &instanceCustomImage{ImageRef: build.ImageRef, CustomImageID: img.ID, BuildID: build.BuildID}
	out.runtimeID = build.RuntimeVersionID
	return out, nil
}

// skippedParams 是审计中被跳过的默认镜像。
func skippedParams(s []domain.SkippedImage) []map[string]string {
	out := make([]map[string]string, 0, len(s))
	for _, k := range s {
		out = append(out, map[string]string{"source": k.Source, "custom_image_id": k.ImageID, "reason": k.Reason})
	}
	return out
}

// 系统触发的构建

// queueSystemBuild 为镜像已发布修订在 rv 与 platform 上排队一次构建（trigger 为 runtime_published / runtime_blocked）；
// 已有进行中的构建时不重复排队，返回 nil。
func queueSystemBuild(ctx context.Context, q *sqlc.Queries, rec *audit.Recorder, img sqlc.CustomImage, rv sqlc.RuntimeVersion, platform, trigger string,
) (*sqlc.CustomImageBuild, error) {
	if !img.PublishedRevision.Valid || platform == "" {
		return nil, nil
	}
	b, err := q.QueueImageBuild(ctx, sqlc.QueueImageBuildParams{
		ID: ids.New(ids.CustomImageBuild), TenantID: img.TenantID, ProjectID: img.ProjectID, CustomImageID: img.ID,
		Revision: img.PublishedRevision.Int32, RuntimeVersionID: rv.ID, BaseImageRef: rv.ImageRef, Platform: platform, Trigger: trigger,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &b, rec.Record(ctx, q, audit.Entry{
		TenantID: img.TenantID, ActorType: audit.ActorSystem, ActorID: imageActor, Action: "rebuildCustomImage",
		ResourceType: "custom_image", ResourceID: img.ID,
		Params: map[string]any{"build_id": b.ID, "revision": b.Revision, "runtime_version_id": rv.ID, "platform": platform, "trigger": trigger},
	})
}

// imageBuildState 返回镜像已发布修订在 runtimeID 与 platform 上最近一次构建的状态。ready 由调用方按可用构建判断。
func imageBuildState(ctx context.Context, q *sqlc.Queries, img sqlc.CustomImage, runtimeID, platform string, ready bool) (domain.ImageBuildState, error) {
	st := domain.ImageBuildState{Ready: ready}
	if ready || !img.PublishedRevision.Valid || platform == "" {
		return st, nil
	}
	b, err := q.GetLatestImageBuildFor(ctx, sqlc.GetLatestImageBuildForParams{
		TenantID: img.TenantID, CustomImageID: img.ID, Revision: img.PublishedRevision.Int32, RuntimeVersionID: runtimeID, Platform: platform,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	st.LatestStatus = b.Status
	return st, nil
}

// QueueRuntimeRebuilds 在 Runtime 版本发布后为所有自动重建的镜像排队构建（plan 3.3，trigger = runtime_published）：
// 平台设置中的每个架构一个，已有成功或进行中构建的跳过。构建按创建顺序、每租户并发上限派发（租户间轮转）。
func (s *RuntimeRolloutService) QueueRuntimeRebuilds(ctx context.Context, rv sqlc.RuntimeVersion) (int, error) {
	if !s.buildEnabled || rv.Status != domain.RuntimePublished {
		return 0, nil
	}
	queued := 0
	err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		platforms, err := lifecycle.ImageBuildPlatforms(ctx, q)
		if err != nil {
			return err
		}
		imgs, err := q.ListAutoRebuildImages(ctx)
		if err != nil {
			return err
		}
		for _, img := range imgs {
			cands, err := lifecycle.LoadImageBuilds(ctx, q, img.TenantID, img.ID, img.PublishedRevision.Int32)
			if err != nil {
				return err
			}
			for _, p := range platforms {
				if _, ok := domain.PickImageBuild(cands, rv.ID, []string{p}); ok {
					continue
				}
				b, err := queueSystemBuild(ctx, q, s.audit, img, rv, p, domain.BuildTriggerRuntimePublished)
				if err != nil {
					return err
				}
				if b != nil {
					queued++
				}
			}
		}
		return nil
	})
	if err != nil {
		return queued, fmt.Errorf("queue rebuilds for runtime %s: %w", rv.ID, err)
	}
	if queued > 0 && s.enqueueBuild != nil {
		_ = s.enqueueBuild(ctx) // 派发失败不影响已排队的构建：周期清扫任务会再次派发
	}
	return queued, nil
}

// :upgrade 换镜像

// UpgradeInput 是 :upgrade 的参数。SetImage 为真时 CustomImageID 是新的镜像（空串表示换回平台标准镜像）；为假时不换镜像。
type UpgradeInput struct {
	RuntimeVersionID string
	SetImage         bool
	CustomImageID    string
}

// upgradeTarget 是 :upgrade 解析出的目标镜像。
type upgradeTarget struct {
	// imageID 是目标镜像（空为标准镜像）；same 表示与当前完全相同（同一 Runtime 与构建）。
	imageID string
	same    bool
	// ready 为假表示自定义镜像在目标 Runtime 版本上还没有可用构建（img 与 platform 用于报错或排队构建）。
	ready    bool
	img      sqlc.CustomImage
	platform string
}

// upgradeImage 校验 :upgrade 的目标镜像并解析构建。自定义镜像在目标 Runtime 版本上没有可用构建时 ready 为假，由调用方按
// 租户策略 upgrade_when_image_not_ready（第 76 项）返回 IMAGE_NOT_READY 或记为待生效并排队构建。
func upgradeImage(ctx context.Context, q *sqlc.Queries, p authz.Principal, inst sqlc.AgentInstance, in UpgradeInput, rv sqlc.RuntimeVersion) (upgradeTarget, error) {
	target := inst.CustomImageID.String
	if in.SetImage {
		target = in.CustomImageID
		if target != "" && target != inst.CustomImageID.String {
			role, err := q.GetProjectMemberRole(ctx, sqlc.GetProjectMemberRoleParams{TenantID: inst.TenantID, ProjectID: inst.ProjectID, UserID: p.UserID})
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return upgradeTarget{}, err
			}
			project, err := q.GetProject(ctx, sqlc.GetProjectParams{TenantID: inst.TenantID, ID: inst.ProjectID})
			if err != nil {
				return upgradeTarget{}, err
			}
			if err := authz.CanChooseCustomImage(p, role, project.MemberImageChoice); err != nil {
				// 所有者能操作自己的实例，但项目不允许成员选择时只有管理员能换到其他镜像。
				if errs.From(err).Code == errs.CodeNotFound {
					return upgradeTarget{}, errs.New(errs.CodePermissionDenied, "the project does not allow members to choose an image").
						WithDetails(map[string]any{"field": "custom_image_id", "reason": domain.ImageChoiceBlocked})
				}
				return upgradeTarget{}, err
			}
			if _, err := loadSelectableImage(ctx, q, p, inst.TenantID, inst.ProjectID, target, "custom_image_id"); err != nil {
				return upgradeTarget{}, err
			}
		}
	}
	if target == "" {
		return upgradeTarget{same: !inst.CustomImageID.Valid && rv.ID == inst.RuntimeVersionID, ready: true}, nil
	}
	img, err := q.GetCustomImage(ctx, sqlc.GetCustomImageParams{TenantID: inst.TenantID, ID: target})
	if err != nil {
		return upgradeTarget{}, err
	}
	build, platform, ok, err := lifecycle.ImageBuildFor(ctx, q, inst, img, rv.ID)
	if err != nil {
		return upgradeTarget{}, err
	}
	out := upgradeTarget{imageID: target, ready: ok, img: img, platform: platform}
	if ok {
		out.same = rv.ID == inst.RuntimeVersionID && inst.CustomImageBuildID.Valid && inst.CustomImageBuildID.String == build.BuildID
	}
	return out, nil
}

// 成员可选的镜像

// ProjectImages 是 GET /projects/{project}/images 的结果。
type ProjectImages struct {
	Items []ProjectImageView
	// ProjectDefault / TenantDefault 是配置的默认镜像（可能已不可选）；EffectiveDefault 是不显式选择时实际使用的镜像
	// （空为平台标准镜像），EffectiveSource 是其来源。
	ProjectDefault, TenantDefault     string
	EffectiveDefault, EffectiveSource string
	MemberImageChoice                 bool
	// CanChoose 表示调用者能在创建实例时显式选择镜像。
	CanChoose bool
	// StandardImageChoice 是项目是否允许成员显式选择平台标准镜像；CanChooseStandard 表示调用者能否这样选择（第 77 项）。
	StandardImageChoice, CanChooseStandard bool
}

// ListProjectImages 返回项目中可选的镜像（已发布、未弃用、对项目可用）与默认镜像（plan 第八节 listProjectImages）。
// 项目成员可见；看不到项目时 404。
func (s *CustomImageService) ListProjectImages(ctx context.Context, projectID string) (ProjectImages, error) {
	var out ProjectImages
	err := s.withAccess(ctx, func(q *sqlc.Queries, a imageAccess) error {
		project, err := q.GetProject(ctx, sqlc.GetProjectParams{TenantID: a.tenantID, ID: projectID})
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("project")
		}
		if err != nil {
			return err
		}
		if err := authz.CanProject(a.p, a.roles[project.ID], authz.ProjectRead); err != nil {
			return err
		}
		rows, err := q.ListCustomImages(ctx, a.tenantID)
		if err != nil {
			return err
		}
		out.Items = []ProjectImageView{}
		for _, r := range rows {
			if imageOption(r, project.ID).Unselectable() == "" {
				out.Items = append(out.Items, newProjectImageView(r))
			}
		}
		defaults, err := q.ListTenantImageDefaults(ctx, sqlc.ListTenantImageDefaultsParams{TenantID: a.tenantID, ProjectID: project.ID})
		if err != nil {
			return err
		}
		out.ProjectDefault, out.TenantDefault, out.MemberImageChoice = defaults.ProjectDefault.String, defaults.TenantDefault.String, defaults.MemberImageChoice
		req := domain.ImageRequest{}
		if req.ProjectDefault, err = optionalImage(ctx, q, a.tenantID, defaults.ProjectDefault, project.ID); err != nil {
			return err
		}
		if req.TenantDefault, err = optionalImage(ctx, q, a.tenantID, defaults.TenantDefault, project.ID); err != nil {
			return err
		}
		sel, err := domain.SelectInstanceImage(req)
		if err != nil {
			return err
		}
		out.EffectiveDefault, out.EffectiveSource = sel.ImageID, sel.Source
		out.CanChoose = authz.CanChooseCustomImage(a.p, a.roles[project.ID], defaults.MemberImageChoice) == nil
		out.StandardImageChoice = defaults.StandardImageChoice
		out.CanChooseStandard = authz.CanChooseStandardImage(a.p, a.roles[project.ID], defaults.MemberImageChoice, defaults.StandardImageChoice) == nil
		return nil
	})
	if err != nil {
		return ProjectImages{}, fmt.Errorf("list images of project %s: %w", projectID, err)
	}
	return out, nil
}

// 项目与租户的默认镜像

// checkDefaultImage 校验默认镜像：本租户的镜像（否则 404）、可被选择（已发布、未弃用、对项目可用；否则 INVALID_ARGUMENT）。
// projectID 为空表示租户默认镜像：只能是租户公用镜像。
func checkDefaultImage(ctx context.Context, q *sqlc.Queries, tenantID, projectID, imageID, field string) error {
	img, err := q.GetCustomImage(ctx, sqlc.GetCustomImageParams{TenantID: tenantID, ID: imageID})
	if errors.Is(err, pgx.ErrNoRows) {
		return errs.NotFound("custom image")
	}
	if err != nil {
		return err
	}
	if projectID == "" {
		if img.ProjectID.Valid {
			return imageNotSelectable(field, img.ID, domain.ImageNotAvailable)
		}
		o := imageOption(img, "")
		o.Available = true
		if reason := o.Unselectable(); reason != "" {
			return imageNotSelectable(field, img.ID, reason)
		}
		return nil
	}
	if reason := imageOption(img, projectID).Unselectable(); reason != "" {
		return imageNotSelectable(field, img.ID, reason)
	}
	return nil
}

// 发布计划与拉黑升级

// imageDecision 判断使用自定义镜像的实例能否升级到 runtimeID（domain.DecideImageUpgrade）；需要时排队构建
// （trigger：拉黑为 runtime_blocked，否则 runtime_published）。构建由周期派发任务执行。
func (s *RuntimeRolloutService) imageDecision(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, runtimeID string,
	blocked bool, waitingSince, now time.Time,
) (action, reason string, err error) {
	img, err := q.GetCustomImage(ctx, sqlc.GetCustomImageParams{TenantID: inst.TenantID, ID: inst.CustomImageID.String})
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ImageActionWait, "", nil
	}
	if err != nil {
		return "", "", err
	}
	_, platform, ok, err := lifecycle.ImageBuildFor(ctx, q, inst, img, runtimeID)
	if err != nil {
		return "", "", err
	}
	st, err := imageBuildState(ctx, q, img, runtimeID, platform, ok)
	if err != nil {
		return "", "", err
	}
	if !img.PublishedRevision.Valid && !ok {
		// 没有已发布修订的镜像（例如镜像验证实例）不能重建：只能等待（拉黑时回退）。
		st.LatestStatus = domain.BuildFailed
	}
	var policy domain.BlockedImagePolicy
	if blocked {
		// Runtime 被拉黑时的处理与等待时长是租户开关（第 41 项，叠加平台限制）。
		_, switches, err := tenantImageSwitches(ctx, q, inst.TenantID)
		if err != nil {
			return "", "", err
		}
		policy = switches.BlockedPolicy()
	}
	action, reason = domain.DecideImageUpgrade(st, s.buildEnabled, blocked, policy, waitingSince, now)
	if action == domain.ImageActionQueue {
		rv, err := q.GetRuntimeVersion(ctx, runtimeID)
		if err != nil {
			return "", "", err
		}
		trigger := domain.BuildTriggerRuntimePublished
		if blocked {
			trigger = domain.BuildTriggerRuntimeBlocked
		}
		if _, err := queueSystemBuild(ctx, q, s.audit, img, rv, platform, trigger); err != nil {
			return "", "", err
		}
		action = domain.ImageActionWait
	}
	return action, reason, nil
}

// imageReady 报告实例的自定义镜像在 runtimeID 上是否有可用构建（发布计划，非拉黑）。
func (s *RuntimeRolloutService) imageReady(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, runtimeID string,
	blocked bool, since, now time.Time,
) (bool, error) {
	action, _, err := s.imageDecision(ctx, q, inst, runtimeID, blocked, since, now)
	return action == domain.ImageActionReady, err
}
