package service

import (
	"time"

	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// SnapshotView 是 SnapshotService 返回给 HTTP 层的快照。不包含对象键与被封装的数据密钥（只在控制面与实例之间使用）。
// 时间为 UTC；可空的 ID 以空字符串表示没有。
type SnapshotView struct {
	ID               string
	InstanceID       string
	ProjectID        string
	OwnerID          string
	Type             string
	Status           string
	SizeBytes        int64
	FormatVersion    int32
	ReferencedBytes  int64
	Error            string
	RuntimeVersionID string
	OperationID      string
	CreatedBy        string
	CreatedAt        time.Time
	CompletedAt      *time.Time
	ExpiresAt        *time.Time
}

func newSnapshotView(s sqlc.Snapshot) SnapshotView {
	return SnapshotView{
		ID: s.ID, InstanceID: s.InstanceID, ProjectID: s.ProjectID, OwnerID: s.OwnerID,
		Type: s.Type, Status: s.Status, SizeBytes: s.SizeBytes,
		FormatVersion: s.FormatVersion, ReferencedBytes: s.ReferencedBytes, Error: s.Error,
		RuntimeVersionID: s.RuntimeVersionID.String, OperationID: s.OperationID.String, CreatedBy: s.CreatedBy.String,
		CreatedAt: s.CreatedAt.Time.UTC(), CompletedAt: utcTimePtr(s.CompletedAt), ExpiresAt: utcTimePtr(s.ExpiresAt),
	}
}
