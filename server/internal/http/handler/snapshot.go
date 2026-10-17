package handler

import (
	"context"

	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// SnapshotService 是实例快照接口依赖的用例（*service.SnapshotService 满足该接口）。
type SnapshotService interface {
	List(ctx context.Context, instanceID string, pageSize int, pageToken string) (*service.SnapshotPage, error)
	Get(ctx context.Context, instanceID, snapshotID string) (sqlc.Snapshot, error)
	Delete(ctx context.Context, instanceID, snapshotID string) error
}

// ListInstanceSnapshots 返回实例的快照。
func (a *API) ListInstanceSnapshots(ctx context.Context, req gen.ListInstanceSnapshotsRequestObject) (gen.ListInstanceSnapshotsResponseObject, error) {
	page, err := a.Snapshots.List(ctx, req.Instance, deref(req.Params.PageSize), deref(req.Params.PageToken))
	if err != nil {
		return nil, err
	}
	resp := gen.ListInstanceSnapshots200JSONResponse{Items: make([]gen.Snapshot, 0, len(page.Items))}
	for _, s := range page.Items {
		resp.Items = append(resp.Items, snapshotDTO(s))
	}
	if page.NextPageToken != "" {
		resp.NextPageToken = &page.NextPageToken
	}
	return resp, nil
}

// GetInstanceSnapshot 返回快照详情。
func (a *API) GetInstanceSnapshot(ctx context.Context, req gen.GetInstanceSnapshotRequestObject) (gen.GetInstanceSnapshotResponseObject, error) {
	s, err := a.Snapshots.Get(ctx, req.Instance, req.Snapshot)
	if err != nil {
		return nil, err
	}
	return gen.GetInstanceSnapshot200JSONResponse(snapshotDTO(s)), nil
}

// DeleteInstanceSnapshot 删除快照。
func (a *API) DeleteInstanceSnapshot(ctx context.Context, req gen.DeleteInstanceSnapshotRequestObject) (gen.DeleteInstanceSnapshotResponseObject, error) {
	if err := a.Snapshots.Delete(ctx, req.Instance, req.Snapshot); err != nil {
		return nil, err
	}
	return gen.DeleteInstanceSnapshot204Response{}, nil
}

// snapshotDTO 不包含对象键与被封装的数据密钥（只在控制面与实例之间使用）。
func snapshotDTO(s sqlc.Snapshot) gen.Snapshot {
	out := gen.Snapshot{
		Id: s.ID, InstanceId: s.InstanceID, ProjectId: s.ProjectID, OwnerId: s.OwnerID,
		Type: gen.SnapshotType(s.Type), Status: gen.SnapshotStatus(s.Status), SizeBytes: s.SizeBytes,
		FormatVersion: gen.SnapshotFormatVersion(s.FormatVersion), ReferencedBytes: s.ReferencedBytes,
		CreatedAt: s.CreatedAt.Time.UTC(),
	}
	if s.Error != "" {
		out.Error = &s.Error
	}
	if s.RuntimeVersionID.Valid {
		out.RuntimeVersionId = &s.RuntimeVersionID.String
	}
	if s.OperationID.Valid {
		out.OperationId = &s.OperationID.String
	}
	if s.CreatedBy.Valid {
		out.CreatedBy = &s.CreatedBy.String
	}
	if s.CompletedAt.Valid {
		t := s.CompletedAt.Time.UTC()
		out.CompletedAt = &t
	}
	if s.ExpiresAt.Valid {
		t := s.ExpiresAt.Time.UTC()
		out.ExpiresAt = &t
	}
	return out
}
