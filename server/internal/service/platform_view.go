package service

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// 平台（超级管理员）列表、中继证书续期、桌面端版本与资源池分配返回给 HTTP 层的视图（AGENTS.md §3.2）。
// 时间为 UTC；可空的 ID 以空字符串表示没有，可空的时间为 nil。

// PlatformProjectView 是跨租户项目列表中的一项。
type PlatformProjectView struct {
	ID            string
	TenantID      string
	TenantSlug    string
	TenantName    string
	Slug          string
	Name          string
	Status        string
	MemberCount   int64
	InstanceCount int64
	CreatedAt     time.Time
}

func newPlatformProjectView(r sqlc.ListPlatformProjectsRow) PlatformProjectView {
	return PlatformProjectView{
		ID: r.ID, TenantID: r.TenantID, TenantSlug: r.TenantSlug, TenantName: r.TenantName, Slug: r.Slug, Name: r.Name,
		Status: r.Status, MemberCount: r.MemberCount, InstanceCount: r.InstanceCount, CreatedAt: r.CreatedAt.Time.UTC(),
	}
}

// newPlatformUser 解析用户所属租户的 JSON 列。
func newPlatformUser(r sqlc.ListPlatformUsersRow) (PlatformUser, error) {
	u := PlatformUser{
		ID: r.ID, Email: r.Email, Name: r.Name, Status: r.Status, IsSuperAdmin: r.IsSuperAdmin,
		LastLoginAt: utcTimePtr(r.LastLoginAt), CreatedAt: r.CreatedAt.Time.UTC(),
	}
	if err := json.Unmarshal(r.Tenants, &u.Memberships); err != nil {
		return PlatformUser{}, fmt.Errorf("decode memberships of %s: %w", r.ID, err)
	}
	return u, nil
}

// PlatformImageBuildView 是跨租户构建队列中的一项（只含元数据）。
type PlatformImageBuildView struct {
	ID                 string
	TenantID           string
	TenantSlug         string
	TenantName         string
	ProjectID          string
	CustomImageID      string
	CustomImageKey     string
	CustomImageName    string
	Revision           int32
	RuntimeVersionID   string
	RuntimeVersion     string
	Platform           string
	Trigger            string
	Status             string
	ErrorCode          string
	ScanStatus         string
	VerificationStatus string
	BuilderTargetID    string
	BuilderTargetName  string
	BuilderNodeID      string
	AddedBytes         int64
	BuildSeconds       int32
	StartedAt          *time.Time
	FinishedAt         *time.Time
	CreatedAt          time.Time
	UpdatedAt          time.Time
}

func newPlatformImageBuildView(r sqlc.ListPlatformImageBuildsRow) PlatformImageBuildView {
	return PlatformImageBuildView{
		ID: r.ID, TenantID: r.TenantID, TenantSlug: r.TenantSlug, TenantName: r.TenantName, ProjectID: r.ProjectID.String,
		CustomImageID: r.CustomImageID, CustomImageKey: r.CustomImageKey, CustomImageName: r.CustomImageName, Revision: r.Revision,
		RuntimeVersionID: r.RuntimeVersionID, RuntimeVersion: r.RuntimeVersion, Platform: r.Platform, Trigger: r.Trigger,
		Status: r.Status, ErrorCode: r.ErrorCode, ScanStatus: r.ScanStatus, VerificationStatus: r.VerificationStatus,
		BuilderTargetID: r.BuilderTargetID.String, BuilderTargetName: r.BuilderTargetName, BuilderNodeID: r.BuilderNodeID.String,
		AddedBytes: r.AddedBytes, BuildSeconds: r.BuildSeconds, StartedAt: utcTimePtr(r.StartedAt), FinishedAt: utcTimePtr(r.FinishedAt),
		CreatedAt: r.CreatedAt.Time.UTC(), UpdatedAt: r.UpdatedAt.Time.UTC(),
	}
}

// RelayCertRenewalView 是一条中继证书续期申请。
type RelayCertRenewalView struct {
	ID              string
	RelayName       string
	SpkiSha256      string
	Status          string
	RequestCount    int32
	RequestedBy     string
	DecidedBy       string
	IssuedSerial    string
	CurrentNotAfter *time.Time
	LastRequestedAt time.Time
	DecidedAt       *time.Time
	IssuedNotAfter  *time.Time
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

func newRelayCertRenewalView(r sqlc.RelayCertRenewal) RelayCertRenewalView {
	return RelayCertRenewalView{
		ID: r.ID, RelayName: r.RelayName, SpkiSha256: r.SpkiSha256, Status: r.Status, RequestCount: r.RequestCount,
		RequestedBy: r.RequestedBy, DecidedBy: r.DecidedBy.String, IssuedSerial: r.IssuedSerial,
		CurrentNotAfter: utcTimePtr(r.CurrentNotAfter), LastRequestedAt: r.LastRequestedAt.Time.UTC(),
		DecidedAt: utcTimePtr(r.DecidedAt), IssuedNotAfter: utcTimePtr(r.IssuedNotAfter),
		CreatedAt: r.CreatedAt.Time.UTC(), UpdatedAt: r.UpdatedAt.Time.UTC(),
	}
}

// DesktopReleaseView 是一个已登记的桌面端版本；Files 已从 JSON 列解析。
type DesktopReleaseView struct {
	ID                string
	Version           string
	Channel           string
	Platform          string
	Arch              string
	Files             []domain.DesktopReleaseFile
	SHA256            string
	StagingPercentage int32
	CreatedBy         string
	CreatedAt         time.Time
	UpdatedAt         time.Time
}

func newDesktopReleaseView(r sqlc.DesktopRelease) (DesktopReleaseView, error) {
	var files []domain.DesktopReleaseFile
	if err := json.Unmarshal(r.Files, &files); err != nil {
		return DesktopReleaseView{}, fmt.Errorf("decode desktop release files: %w", err)
	}
	return DesktopReleaseView{
		ID: r.ID, Version: r.Version, Channel: r.Channel, Platform: r.Platform, Arch: r.Arch, Files: files,
		SHA256: r.Sha256, StagingPercentage: r.StagingPercentage, CreatedBy: r.CreatedBy,
		CreatedAt: r.CreatedAt.Time.UTC(), UpdatedAt: r.UpdatedAt.Time.UTC(),
	}, nil
}

// PoolGrant 是平台资源池机器的一条分配（M6 R）。TenantID 与 PlanID 只有一个非空，对应的名称随之给出。
type PoolGrant struct {
	ID         string
	TargetID   string
	TargetName string
	TenantID   string
	TenantName string
	PlanID     string
	PlanName   string
	CreatedAt  time.Time
}

func newPoolGrant(r sqlc.ListPoolGrantsRow) PoolGrant {
	g := PoolGrant{ID: r.ID, TargetID: r.TargetID, TargetName: r.TargetName, CreatedAt: r.CreatedAt.Time.UTC()}
	if r.TenantID.Valid {
		g.TenantID, g.TenantName = r.TenantID.String, r.TenantName
	}
	if r.PlanID.Valid {
		g.PlanID, g.PlanName = r.PlanID.String, r.PlanName
	}
	return g
}
