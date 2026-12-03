package domain

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// 实例使用的镜像（自定义镜像 CI5，plan-custom-images.md 3.2、3.3）：创建实例时按"成员选择 → 项目默认 → 租户默认 →
// 平台标准镜像"选择镜像，再按"已发布修订 × Runtime 版本 × 架构"选择构建；升级、发布计划与 Runtime 拉黑时判断构建是否
// 就绪、是否需要排队构建或回退到标准镜像。

// 实例镜像的来源（审计参数 image_source）。
const (
	// ImageSourceMember 表示镜像来自成员的显式选择。
	ImageSourceMember = "member"
	// ImageSourceProject 表示镜像来自项目默认配置。
	ImageSourceProject = "project_default"
	// ImageSourceTenant 表示镜像来自租户默认配置。
	ImageSourceTenant = "tenant_default"
	// ImageSourceStandard 表示使用平台标准镜像。
	ImageSourceStandard = "standard"
	// ImageSourceMemberStandard：显式选择平台标准镜像，不使用项目 / 租户默认镜像（第 77 项）。
	ImageSourceMemberStandard = "member_standard"
)

// 镜像不能被选择的原因（INVALID_ARGUMENT 的 details.reason，以及被跳过的默认镜像）。
const (
	// ImageNotPublished 表示镜像尚无可选用的已发布构建。
	ImageNotPublished = "not_published"
	// ImageIsDeprecated 表示镜像已废弃，不能被新选择。
	ImageIsDeprecated = "deprecated"
	// ImageNotAvailable 表示镜像对当前项目不可见。
	ImageNotAvailable = "not_available_to_project"
	// ImageChoiceBlocked 表示项目不允许成员自行选择镜像。
	ImageChoiceBlocked = "member_image_choice_disabled"
)

// ImageOption 是一个自定义镜像相对于某个项目的状态。
type ImageOption struct {
	ID string
	// Published 表示镜像有已发布的修订；Active 表示未弃用；Available 表示对该项目可用（租户公用镜像按可用项目，
	// 项目自用镜像只属于自己的项目）。
	Published, Active, Available bool
}

// Unselectable 返回镜像不能被新选择的原因；可以选择时为空（plan 3.2：已发布且未弃用、对项目可用）。
func (o ImageOption) Unselectable() string {
	switch {
	case !o.Available:
		return ImageNotAvailable
	case !o.Published:
		return ImageNotPublished
	case !o.Active:
		return ImageIsDeprecated
	}
	return ""
}

// ErrImageChoiceDisabled 表示项目不允许成员选择镜像（项目管理员与租户管理员不受限制）。
var ErrImageChoiceDisabled = errors.New("the project does not allow members to choose an image")

// ErrStandardImageChoiceDisabled 表示项目不允许成员显式选择平台标准镜像（第 77 项；项目管理员与租户管理员不受限制）。
var ErrStandardImageChoiceDisabled = errors.New("the project does not allow members to choose the standard image")

// ImageNotSelectableError 表示显式选择的镜像不能使用。
type ImageNotSelectableError struct {
	ImageID, Reason string
}

// Error 描述被拒绝的镜像及原因，供调用方定位显式选择失败。
func (e *ImageNotSelectableError) Error() string {
	return fmt.Sprintf("custom image %s cannot be selected: %s", e.ImageID, e.Reason)
}

// ImageRequest 是选择实例镜像的输入。nil 表示没有该项。
type ImageRequest struct {
	// Explicit 是请求中的 custom_image_id（成员选择）。
	Explicit *ImageOption
	// ChoiceAllowed：项目允许成员选择，或调用者是项目管理员 / 租户管理员。
	ChoiceAllowed  bool
	ProjectDefault *ImageOption
	TenantDefault  *ImageOption
	// Standard 表示请求显式选择平台标准镜像（use_standard_image，第 77 项）；StandardAllowed：项目允许成员选择标准镜像，
	// 或调用者是项目管理员 / 租户管理员。
	Standard        bool
	StandardAllowed bool
}

// SkippedImage 是解析时被跳过的默认镜像（写入审计，便于解释为什么用了下一级）。
type SkippedImage struct {
	Source, ImageID, Reason string
}

// ImageSelection 是选择结果；ImageID 为空表示平台标准镜像。
type ImageSelection struct {
	ImageID string
	Source  string
	Skipped []SkippedImage
}

// SelectInstanceImage 按 plan 3.2 的顺序选择镜像：显式选择（必须可选，且项目允许成员选择）→ 项目默认 → 租户默认 →
// 标准镜像。默认镜像不可选时（弃用、取消发布、不再对项目可用）跳过并记录原因，不让成员因管理员的设置无法创建实例。
func SelectInstanceImage(r ImageRequest) (ImageSelection, error) {
	if r.Standard {
		// 显式选择标准镜像：没有可用的默认镜像时与不选择相同（总是允许）；有默认镜像时要求允许选择标准镜像（第 77 项）。
		def, err := SelectInstanceImage(ImageRequest{ProjectDefault: r.ProjectDefault, TenantDefault: r.TenantDefault})
		if err != nil || def.ImageID == "" {
			return def, err
		}
		if !r.StandardAllowed {
			return ImageSelection{}, ErrStandardImageChoiceDisabled
		}
		return ImageSelection{Source: ImageSourceMemberStandard}, nil
	}
	if r.Explicit != nil {
		if !r.ChoiceAllowed {
			return ImageSelection{}, ErrImageChoiceDisabled
		}
		if reason := r.Explicit.Unselectable(); reason != "" {
			return ImageSelection{}, &ImageNotSelectableError{ImageID: r.Explicit.ID, Reason: reason}
		}
		return ImageSelection{ImageID: r.Explicit.ID, Source: ImageSourceMember}, nil
	}
	var out ImageSelection
	for _, d := range []struct {
		source string
		opt    *ImageOption
	}{{ImageSourceProject, r.ProjectDefault}, {ImageSourceTenant, r.TenantDefault}} {
		if d.opt == nil {
			continue
		}
		if reason := d.opt.Unselectable(); reason != "" {
			out.Skipped = append(out.Skipped, SkippedImage{Source: d.source, ImageID: d.opt.ID, Reason: reason})
			continue
		}
		out.ImageID, out.Source = d.opt.ID, d.source
		return out, nil
	}
	out.Source = ImageSourceStandard
	return out, nil
}

// ImageBuildCandidate 是已发布修订的一个成功构建及其 Runtime 版本。
type ImageBuildCandidate struct {
	BuildID, RuntimeVersionID, Platform, ImageRef string
	// RuntimeStatus 是构建所用 Runtime 版本的状态（published / deprecated / blocked / testing）。
	RuntimeStatus    string
	RuntimeCreatedAt time.Time
	FinishedAt       time.Time
}

// PlatformArch 把 linux/amd64 转为节点上报的 GOARCH（amd64）。
func PlatformArch(platform string) string { return archOf(platform) }

// PlatformForArch 返回节点架构对应的构建平台；未知架构返回空串。
func PlatformForArch(arch string) string {
	switch arch {
	case "amd64":
		return PlatformAMD64
	case "arm64":
		return PlatformARM64
	}
	return ""
}

// SandboxImageArch 是沙箱平台目标统一运行的镜像架构（M7-8：Vercel、Daytona、E2B、OpenSandbox、CubeSandbox）。
const SandboxImageArch = "amd64"

// AllInstanceArches 返回平台支持的实例与自定义镜像架构全集（按值返回定长数组，不暴露可变全局切片）。
func AllInstanceArches() [2]string {
	return [2]string{"amd64", "arm64"}
}

// SplitArches 拆分节点上报的架构字符串（单节点如 "amd64"，混合架构 K8s 集群如 "amd64,arm64"），去重并保序。
func SplitArches(arch string) []string {
	if arch == "" {
		return nil
	}
	var out []string
	for part := range strings.SplitSeq(arch, ",") {
		a := strings.TrimSpace(part)
		if a != "" && !slices.Contains(out, a) {
			out = append(out, a)
		}
	}
	return out
}

// NodeSupportsArch 判断上报架构为 nodeArch 的节点是否支持运行 targetArch 架构的镜像；任一方为空时不做架构淘汰。
func NodeSupportsArch(nodeArch, targetArch string) bool {
	if targetArch == "" || nodeArch == "" {
		return true
	}
	return slices.Contains(SplitArches(nodeArch), targetArch)
}

// InstancePlatforms 返回实例可以使用的构建平台（按偏好）：实例已在某个架构的节点上时只能用该架构；指定机器时限于该
// 机器节点的架构；否则按平台设置的顺序。
func InstancePlatforms(configured []string, nodeArches []string) []string {
	var arches []string
	for _, raw := range nodeArches {
		for _, a := range SplitArches(raw) {
			if !slices.Contains(arches, a) {
				arches = append(arches, a)
			}
		}
	}
	if len(arches) == 0 {
		return slices.Clone(configured)
	}
	var out []string
	for _, p := range configured {
		if slices.Contains(arches, archOf(p)) {
			out = append(out, p)
		}
	}
	// 节点的架构不在平台设置中（例如只有 arm64 构建）：仍按节点架构查找已有的构建。
	for _, a := range arches {
		if p := PlatformForArch(a); p != "" && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}

// runtimeUsable 报告构建的 Runtime 是否还能被实例使用：新建实例只用 published，已有实例升级时 deprecated 也可以
// （与 lifecycle.ApplyPending 一致）。
func runtimeUsable(status string, existing bool) bool {
	return status == RuntimePublished || (existing && status == RuntimeDeprecated)
}

// PickImageBuild 在给定 Runtime 版本上按平台偏好选择最近完成的构建（升级与发布计划：Runtime 已确定）。
func PickImageBuild(cands []ImageBuildCandidate, runtimeID string, platforms []string) (ImageBuildCandidate, bool) {
	for _, p := range platforms {
		var best ImageBuildCandidate
		found := false
		for _, c := range cands {
			if c.RuntimeVersionID != runtimeID || c.Platform != p || !runtimeUsable(c.RuntimeStatus, true) {
				continue
			}
			if !found || c.FinishedAt.After(best.FinishedAt) || (c.FinishedAt.Equal(best.FinishedAt) && c.BuildID > best.BuildID) {
				best, found = c, true
			}
		}
		if found {
			return best, true
		}
	}
	return ImageBuildCandidate{}, false
}

// PickNewInstanceBuild 为新建实例选择构建（plan 3.3"新建实例"）：先取平台默认 Runtime 版本上的构建；没有时取最新一个
// 仍为 published、且有可用构建的 Runtime 版本。都没有时返回 false（IMAGE_NOT_READY）。
func PickNewInstanceBuild(cands []ImageBuildCandidate, defaultRuntimeID string, platforms []string) (ImageBuildCandidate, bool) {
	var published []ImageBuildCandidate
	for _, c := range cands {
		if runtimeUsable(c.RuntimeStatus, false) {
			published = append(published, c)
		}
	}
	if defaultRuntimeID != "" {
		if b, ok := PickImageBuild(published, defaultRuntimeID, platforms); ok {
			return b, true
		}
	}
	runtimes := map[string]time.Time{}
	for _, c := range published {
		runtimes[c.RuntimeVersionID] = c.RuntimeCreatedAt
	}
	order := make([]string, 0, len(runtimes))
	for id := range runtimes {
		order = append(order, id)
	}
	slices.SortFunc(order, func(a, b string) int {
		if c := runtimes[b].Compare(runtimes[a]); c != 0 {
			return c
		}
		return compareStrings(b, a)
	})
	for _, id := range order {
		if b, ok := PickImageBuild(published, id, platforms); ok {
			return b, true
		}
	}
	return ImageBuildCandidate{}, false
}

func compareStrings(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// 待生效的镜像变更

// PendingImage 是 agent_instances.pending_image：CustomImageID 为 nil 表示换回平台标准镜像。
type PendingImage struct {
	CustomImageID *string `json:"custom_image_id"`
	// WhenIdle 表示运行中的实例在构建就绪且空闲时由平台重启生效（修订发布的 when_idle，第 78 项）；否则下次启动生效。
	WhenIdle bool `json:"when_idle,omitempty"`
}

// ParsePendingImage 解析 pending_image；为空或 JSON null 时返回 nil（没有待生效的镜像变更）。
func ParsePendingImage(raw []byte) (*PendingImage, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var p PendingImage
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, fmt.Errorf("parse pending_image: %w", err)
	}
	if p.CustomImageID != nil && *p.CustomImageID == "" {
		p.CustomImageID = nil
	}
	return &p, nil
}

// MarshalPendingImage 返回 pending_image 的 JSON；imageID 为空表示换回标准镜像。
func MarshalPendingImage(imageID string) []byte {
	p := PendingImage{}
	if imageID != "" {
		p.CustomImageID = &imageID
	}
	b, _ := json.Marshal(p)
	return b
}

// WarningCustomImageUnavailable 是实例警告 custom_image_unavailable 的代码（instance.warning 的 data.code 与实例的
// image_warning.code）：自定义镜像在推荐的 Runtime 上无法及时就绪，下次启动换回标准镜像。
const WarningCustomImageUnavailable = "custom_image_unavailable"

// InstanceImageWarning 是保存在实例上的最近一次镜像警告（agent_instances.image_warning，待确认第 83 项）：离线的客户端与
// 不能读审计的角色也能看到回退原因。
type InstanceImageWarning struct {
	Code             string    `json:"code"`
	CustomImageID    string    `json:"custom_image_id"`
	RuntimeVersionID string    `json:"runtime_version_id,omitempty"`
	Reason           string    `json:"reason"`
	OccurredAt       time.Time `json:"occurred_at"`
}

// MarshalImageWarning 返回 image_warning 的 JSON（时间为 UTC）。
func MarshalImageWarning(w InstanceImageWarning) []byte {
	w.OccurredAt = w.OccurredAt.UTC()
	b, _ := json.Marshal(w) // 只含字符串与时间，不会失败
	return b
}

// ParseImageWarning 解析 image_warning；为空时返回 nil。
func ParseImageWarning(raw []byte) (*InstanceImageWarning, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var w InstanceImageWarning
	if err := json.Unmarshal(raw, &w); err != nil {
		return nil, fmt.Errorf("parse image_warning: %w", err)
	}
	if w.Code == "" {
		return nil, nil
	}
	return &w, nil
}

// PendingApply 是控制器在启动前应用待生效变更的目标。
type PendingApply struct {
	// RuntimeID 是目标 Runtime 版本；ImageID 是目标自定义镜像（空表示标准镜像）。
	RuntimeID string
	ImageID   string
	// RuntimeChanged / ImageChanged 表示有待生效的变更需要应用。
	RuntimeChanged, ImageChanged bool
}

// PlanPendingApply 合并待生效的 Runtime 版本与镜像变更。pendingRuntimeUsable 为假（版本已不可用）时保留当前版本，
// 只清除待生效版本（原 ApplyPendingRuntime 查询的行为）。
func PlanPendingApply(currentRuntime, pendingRuntime string, pendingRuntimeUsable bool, currentImage string, pending *PendingImage) PendingApply {
	out := PendingApply{RuntimeID: currentRuntime, ImageID: currentImage}
	if pendingRuntime != "" && pendingRuntimeUsable {
		out.RuntimeID, out.RuntimeChanged = pendingRuntime, pendingRuntime != currentRuntime
	}
	if pending != nil {
		out.ImageChanged = true
		out.ImageID = ""
		if pending.CustomImageID != nil {
			out.ImageID = *pending.CustomImageID
		}
	}
	return out
}

// 构建就绪判断（升级、发布计划与拉黑回退）

// BlockedImageFallbackAfter 是 Runtime 被拉黑后等待自定义镜像在推荐版本上重建的默认时长；超过后回退到标准镜像（第 41 项，
// 租户可以在平台上限内修改，见 BlockedImagePolicy）。
const BlockedImageFallbackAfter = 24 * time.Hour

// 自定义镜像在目标 Runtime 上的就绪判断结果。
const (
	// ImageActionReady：有可用构建，可以继续升级。
	ImageActionReady = "ready"
	// ImageActionQueue：还没有构建（或已回收），排队一次构建后等待。
	ImageActionQueue = "queue"
	// ImageActionWait：构建在进行中，或已失败而只能等待管理员处理（发布计划不重复排队失败的构建）。
	ImageActionWait = "wait"
	// ImageActionFallback：Runtime 被拉黑而镜像无法及时就绪，回退到推荐版本的标准镜像。
	ImageActionFallback = "fallback"
)

// 回退到标准镜像的原因（实例警告 custom_image_unavailable 的 data.reason）。
const (
	// FallbackBuildFailed 表示因自定义镜像构建失败而回退。
	FallbackBuildFailed = "build_failed"
	// FallbackBuildTimeout 表示因等待自定义镜像构建超时而回退。
	FallbackBuildTimeout = "build_timeout"
	// FallbackBuildUnavailable 表示因构建服务不可用而回退。
	FallbackBuildUnavailable = "build_service_unavailable"
)

// ImageBuildState 是镜像（已发布修订）在目标 Runtime 与架构上的构建状态。
type ImageBuildState struct {
	// Ready 表示有成功的构建。
	Ready bool
	// LatestStatus 是最近一次构建的状态；没有构建时为空。
	LatestStatus string
}

// DecideImageUpgrade 判断使用自定义镜像的实例能否升级到目标 Runtime（plan 3.3）：就绪则继续；构建进行中则等待；没有
// 构建时排队（构建服务关闭时无法构建）；构建失败时普通发布计划等待（已通知租户管理员）。blocked 为真表示当前 Runtime
// 已被拉黑（强制升级）：构建失败、构建服务不可用或等待超过 policy.Grace（默认 BlockedImageFallbackAfter）时回退到标准
// 镜像；租户选择 stay（第 41 项，平台允许时）时这些情况都改为等待，直到镜像在推荐版本上有可用构建。
func DecideImageUpgrade(st ImageBuildState, buildService, blocked bool, policy BlockedImagePolicy, waitingSince, now time.Time) (action, reason string) {
	action, reason = decideImageUpgrade(st, buildService, blocked, policy.Grace, waitingSince, now)
	if action == ImageActionFallback && policy.Stay {
		return ImageActionWait, ""
	}
	return action, reason
}

func decideImageUpgrade(st ImageBuildState, buildService, blocked bool, grace time.Duration, waitingSince, now time.Time) (action, reason string) {
	if st.Ready {
		return ImageActionReady, ""
	}
	if grace <= 0 {
		grace = BlockedImageFallbackAfter
	}
	timedOut := blocked && !waitingSince.IsZero() && now.Sub(waitingSince) >= grace
	switch {
	case BuildInProgress(st.LatestStatus):
		if timedOut {
			return ImageActionFallback, FallbackBuildTimeout
		}
		return ImageActionWait, ""
	case st.LatestStatus == BuildFailed || st.LatestStatus == BuildRejected || st.LatestStatus == BuildCancelled ||
		st.LatestStatus == BuildBuilt:
		if blocked {
			return ImageActionFallback, FallbackBuildFailed
		}
		return ImageActionWait, ""
	}
	// 没有构建，或只有已回收的构建。
	if !buildService {
		if blocked {
			return ImageActionFallback, FallbackBuildUnavailable
		}
		return ImageActionWait, ""
	}
	if timedOut {
		return ImageActionFallback, FallbackBuildTimeout
	}
	return ImageActionQueue, ""
}
