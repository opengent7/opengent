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

const (
	ImageSourceMember         = "member"
	ImageSourceProject        = "project_default"
	ImageSourceTenant         = "tenant_default"
	ImageSourceStandard       = "standard"
	ImageSourceMemberStandard = "member_standard"
)

const (
	ImageNotPublished  = "not_published"
	ImageIsDeprecated  = "deprecated"
	ImageNotAvailable  = "not_available_to_project"
	ImageChoiceBlocked = "member_image_choice_disabled"
)

type ImageOption struct {
	ID                           string
	Published, Active, Available bool
}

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

var ErrImageChoiceDisabled = errors.New("the project does not allow members to choose an image")

var ErrStandardImageChoiceDisabled = errors.New("the project does not allow members to choose the standard image")

type ImageNotSelectableError struct {
	ImageID, Reason string
}

func (e *ImageNotSelectableError) Error() string {
	return fmt.Sprintf("custom image %s cannot be selected: %s", e.ImageID, e.Reason)
}

type ImageRequest struct {
	Explicit        *ImageOption
	ChoiceAllowed   bool
	ProjectDefault  *ImageOption
	TenantDefault   *ImageOption
	Standard        bool
	StandardAllowed bool
}

type SkippedImage struct {
	Source, ImageID, Reason string
}

type ImageSelection struct {
	ImageID string
	Source  string
	Skipped []SkippedImage
}

// 按显式→项目默认→租户默认→标准镜像解析；不可用默认镜像跳过并记录原因，不阻塞创建。
func SelectInstanceImage(r ImageRequest) (ImageSelection, error) {
	if r.Standard {
		// 无可用默认镜像时显式选标准镜像等同默认行为，总是允许。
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

type ImageBuildCandidate struct {
	BuildID, RuntimeVersionID, Platform, ImageRef string
	RuntimeStatus                                 string
	RuntimeCreatedAt                              time.Time
	FinishedAt                                    time.Time
}

func PlatformArch(platform string) string { return archOf(platform) }

func PlatformForArch(arch string) string {
	switch arch {
	case "amd64":
		return PlatformAMD64
	case "arm64":
		return PlatformARM64
	}
	return ""
}

const SandboxImageArch = "amd64"

func AllInstanceArches() [2]string {
	return [2]string{"amd64", "arm64"}
}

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

func NodeSupportsArch(nodeArch, targetArch string) bool {
	if targetArch == "" || nodeArch == "" {
		return true
	}
	return slices.Contains(SplitArches(nodeArch), targetArch)
}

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
	// 节点架构不在平台设置中时仍按节点架构查找已有构建。
	for _, a := range arches {
		if p := PlatformForArch(a); p != "" && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}

// 新建仅用 published，升级允许 deprecated（须与 lifecycle.ApplyPending 一致）。
func runtimeUsable(status string, existing bool) bool {
	return status == RuntimePublished || (existing && status == RuntimeDeprecated)
}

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

// CustomImageID 为 nil 表示切回平台标准镜像（区别于整个 PendingImage 为 nil）。
type PendingImage struct {
	CustomImageID *string `json:"custom_image_id"`
	WhenIdle      bool    `json:"when_idle,omitempty"`
}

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

func MarshalPendingImage(imageID string) []byte {
	p := PendingImage{}
	if imageID != "" {
		p.CustomImageID = &imageID
	}
	b, _ := json.Marshal(p)
	return b
}

const WarningCustomImageUnavailable = "custom_image_unavailable"

type InstanceImageWarning struct {
	Code             string    `json:"code"`
	CustomImageID    string    `json:"custom_image_id"`
	RuntimeVersionID string    `json:"runtime_version_id,omitempty"`
	Reason           string    `json:"reason"`
	OccurredAt       time.Time `json:"occurred_at"`
}

func MarshalImageWarning(w InstanceImageWarning) []byte {
	w.OccurredAt = w.OccurredAt.UTC()
	b, _ := json.Marshal(w)
	return b
}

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

type PendingApply struct {
	RuntimeID                    string
	ImageID                      string
	RuntimeChanged, ImageChanged bool
}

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

const BlockedImageFallbackAfter = 24 * time.Hour

const (
	ImageActionReady = "ready"
	ImageActionQueue = "queue"
	// 构建进行中或失败待人工处理（发布计划不自动重试失败构建）。
	ImageActionWait     = "wait"
	ImageActionFallback = "fallback"
)

const (
	FallbackBuildFailed      = "build_failed"
	FallbackBuildTimeout     = "build_timeout"
	FallbackBuildUnavailable = "build_service_unavailable"
)

type ImageBuildState struct {
	Ready        bool
	LatestStatus string
}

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
