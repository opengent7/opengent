package handler

import (
	"context"

	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
)

func (a *API) ListInstanceSnapshots(ctx context.Context, req gen.ListInstanceSnapshotsRequestObject) (gen.ListInstanceSnapshotsResponseObject, error) {
	size, token := pageParams(req.Params.PageSize, req.Params.PageToken)
	page, err := a.Snapshots.List(ctx, req.Instance, size, token)
	if err != nil {
		return nil, err
	}
	return gen.ListInstanceSnapshots200JSONResponse{Items: mapSlice(page.Items, snapshotDTO), NextPageToken: optStr(page.NextPageToken)}, nil
}

func (a *API) GetInstanceSnapshot(ctx context.Context, req gen.GetInstanceSnapshotRequestObject) (gen.GetInstanceSnapshotResponseObject, error) {
	s, err := a.Snapshots.Get(ctx, req.Instance, req.Snapshot)
	if err != nil {
		return nil, err
	}
	return gen.GetInstanceSnapshot200JSONResponse(snapshotDTO(s)), nil
}

func (a *API) DeleteInstanceSnapshot(ctx context.Context, req gen.DeleteInstanceSnapshotRequestObject) (gen.DeleteInstanceSnapshotResponseObject, error) {
	if err := a.Snapshots.Delete(ctx, req.Instance, req.Snapshot); err != nil {
		return nil, err
	}
	return gen.DeleteInstanceSnapshot204Response{}, nil
}

// 严禁对外暴露对象键与封装数据密钥。
func snapshotDTO(s service.SnapshotView) gen.Snapshot {
	return gen.Snapshot{
		Id: s.ID, InstanceId: s.InstanceID, ProjectId: s.ProjectID, OwnerId: s.OwnerID,
		Type: gen.SnapshotType(s.Type), Status: gen.SnapshotStatus(s.Status), SizeBytes: s.SizeBytes,
		FormatVersion: gen.SnapshotFormatVersion(s.FormatVersion), ReferencedBytes: s.ReferencedBytes,
		CreatedAt: s.CreatedAt, CompletedAt: s.CompletedAt, ExpiresAt: s.ExpiresAt,
		Error: optStr(s.Error), RuntimeVersionId: optStr(s.RuntimeVersionID),
		OperationId: optStr(s.OperationID), CreatedBy: optStr(s.CreatedBy),
	}
}
