package service

import (
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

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

func customImageBuildFromPageRow(r sqlc.ListCustomImageBuildsPageRow) sqlc.CustomImageBuild {
	return sqlc.CustomImageBuild{
		ID: r.ID, ProjectID: r.ProjectID, CustomImageID: r.CustomImageID, Revision: r.Revision,
		RuntimeVersionID: r.RuntimeVersionID, BaseImageRef: r.BaseImageRef, Platform: r.Platform, Trigger: r.Trigger,
		Status: r.Status, ErrorCode: r.ErrorCode, Error: r.Error, ImageRef: r.ImageRef, ImageTag: r.ImageTag,
		AddedBytes: r.AddedBytes, ScanStatus: r.ScanStatus, ScanSummary: r.ScanSummary, ScanDbVersion: r.ScanDbVersion,
		ScanWaiver: r.ScanWaiver, ScannedAt: r.ScannedAt, VerificationStatus: r.VerificationStatus,
		VerificationID: r.VerificationID, SourceBuildID: r.SourceBuildID, StrippedFiles: r.StrippedFiles,
		LogBytes: r.LogBytes, LogTruncated: r.LogTruncated, BuildSeconds: r.BuildSeconds,
		StartedAt: r.StartedAt, FinishedAt: r.FinishedAt, CreatedBy: r.CreatedBy,
		CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
	}
}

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
