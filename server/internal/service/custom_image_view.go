package service

import (
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// 本文件是自定义镜像返回给 HTTP 层的视图（AGENTS.md §3.2：handler 不依赖 store 的行类型）。时间为 UTC；可空的 ID 以空字符串
// 表示没有。

// CustomImageView 是镜像与其修订摘要。ProjectID 为空表示租户级镜像；PublishedRevision 为 nil 表示没有发布的修订。
type CustomImageView struct {
	ID                string
	ProjectID         string
	Key               string
	Name              string
	Description       string
	Status            string
	PublishedRevision *int32
	AutoRebuild       bool
	AllowedProjectIDs []string
	CreatedBy         string
	CreatedAt         time.Time
	UpdatedAt         time.Time
	LatestRevision    int32
	PendingRevisions  int32
	Verify            CustomImageVerification
}

func newCustomImageView(r sqlc.CustomImage, latest, pending int32) CustomImageView {
	v := CustomImageView{
		ID: r.ID, ProjectID: r.ProjectID.String, Key: r.Key, Name: r.Name, Description: r.Description, Status: r.Status,
		AutoRebuild: r.AutoRebuild, AllowedProjectIDs: r.AllowedProjectIds, CreatedBy: r.CreatedBy.String,
		CreatedAt: r.CreatedAt.Time.UTC(), UpdatedAt: r.UpdatedAt.Time.UTC(), LatestRevision: latest, PendingRevisions: pending,
	}
	if r.PublishedRevision.Valid {
		n := r.PublishedRevision.Int32
		v.PublishedRevision = &n
	}
	return v
}

// CustomImageRevisionView 是修订与解析后的规范。
type CustomImageRevisionView struct {
	CustomImageID  string
	Revision       int32
	SpecDoc        domain.CustomImageSpec
	SpecHash       string
	Dockerfile     string
	ApprovalStatus string
	ReviewedBy     string
	ReviewedAt     *time.Time
	RejectReason   string
	CreatedBy      string
	CreatedAt      time.Time
}

func newCustomImageRevisionView(r sqlc.CustomImageRevision, spec domain.CustomImageSpec) CustomImageRevisionView {
	return CustomImageRevisionView{
		CustomImageID: r.CustomImageID, Revision: r.Revision, SpecDoc: spec, SpecHash: r.SpecHash, Dockerfile: r.Dockerfile,
		ApprovalStatus: r.ApprovalStatus, ReviewedBy: r.ReviewedBy.String, ReviewedAt: utcTimePtr(r.ReviewedAt),
		RejectReason: r.RejectReason, CreatedBy: r.CreatedBy.String, CreatedAt: r.CreatedAt.Time.UTC(),
	}
}

// CustomImageBuildView 是构建记录与解析后的扫描摘要、去除的文件。不含构建机与内部调度字段。
type CustomImageBuildView struct {
	ID                 string
	CustomImageID      string
	ProjectID          string
	Revision           int32
	RuntimeVersionID   string
	BaseImageRef       string
	Platform           string
	Trigger            string
	Status             string
	ErrorCode          string
	Error              string
	ImageRef           string
	ImageTag           string
	AddedBytes         int64
	ScanStatus         string
	ScanDbVersion      string
	ScannedAt          *time.Time
	VerificationStatus string
	VerificationID     string
	SourceBuildID      string
	LogBytes           int64
	LogTruncated       bool
	BuildSeconds       int32
	StartedAt          *time.Time
	FinishedAt         *time.Time
	CreatedBy          string
	CreatedAt          time.Time
	UpdatedAt          time.Time

	Summary  map[string]any
	Stripped []string
	Waiver   *CustomImageScanWaiver
}

// newCustomImageBuildView 只转换列；扫描摘要与去除的文件由 imageBuildView 解析（这里为空）。
func newCustomImageBuildView(b sqlc.CustomImageBuild) CustomImageBuildView {
	return CustomImageBuildView{
		ID: b.ID, CustomImageID: b.CustomImageID, ProjectID: b.ProjectID.String, Revision: b.Revision,
		RuntimeVersionID: b.RuntimeVersionID, BaseImageRef: b.BaseImageRef, Platform: b.Platform, Trigger: b.Trigger,
		Status: b.Status, ErrorCode: b.ErrorCode, Error: b.Error, ImageRef: b.ImageRef, ImageTag: b.ImageTag,
		AddedBytes: b.AddedBytes, ScanStatus: b.ScanStatus, ScanDbVersion: b.ScanDbVersion, ScannedAt: utcTimePtr(b.ScannedAt),
		VerificationStatus: b.VerificationStatus, VerificationID: b.VerificationID.String, SourceBuildID: b.SourceBuildID.String,
		LogBytes: b.LogBytes, LogTruncated: b.LogTruncated, BuildSeconds: b.BuildSeconds,
		StartedAt: utcTimePtr(b.StartedAt), FinishedAt: utcTimePtr(b.FinishedAt), CreatedBy: b.CreatedBy.String,
		CreatedAt: b.CreatedAt.Time.UTC(), UpdatedAt: b.UpdatedAt.Time.UTC(),
		Summary: map[string]any{}, Stripped: []string{}, Waiver: scanWaiver(b.ScanWaiver),
	}
}

// ProjectImageView 是项目中可选的镜像。ProjectID 为空表示租户级镜像。
type ProjectImageView struct {
	ID                string
	ProjectID         string
	Key               string
	Name              string
	Description       string
	PublishedRevision int32
}

func newProjectImageView(r sqlc.CustomImage) ProjectImageView {
	return ProjectImageView{
		ID: r.ID, ProjectID: r.ProjectID.String, Key: r.Key, Name: r.Name, Description: r.Description,
		PublishedRevision: r.PublishedRevision.Int32,
	}
}
