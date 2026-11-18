package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/objectstore"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/pagination"
	"github.com/opengent7/opengent/server/internal/snapshot"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// 快照状态（需求文档 §5.3.7；与 snapshots.status 的 CHECK 约束一致）。
const (
	// SnapshotPending 表示快照已登记，等待实例开始上传。
	SnapshotPending = "pending"
	// SnapshotUploading 表示实例正在上传快照密文。
	SnapshotUploading = "uploading"
	// SnapshotAvailable 表示快照已完成，可以用于恢复。
	SnapshotAvailable = "available"
	// SnapshotFailed 表示快照创建失败，可能仍需清理已上传的对象。
	SnapshotFailed = "failed"
	// SnapshotDeleting 表示快照正在删除，失败后可以从此状态重试。
	SnapshotDeleting = "deleting"
)

// SnapshotObjects 删除快照在对象存储中的密文（*objectstore.Store 满足该接口）。
type SnapshotObjects interface {
	List(ctx context.Context, scope objectstore.Scope, prefix string) ([]objectstore.ObjectInfo, error)
	Delete(ctx context.Context, scope objectstore.Scope, key string) error
}

// SnapshotService 管理实例快照的记录（需求文档 §5.3.7；M2 S2）。快照的创建与恢复是实例生命周期操作（S4）；这里提供
// 列表、详情与删除。权限与实例生命周期相同：实例所有者、所在项目的项目管理员或租户管理员，其他人 NOT_FOUND。
type SnapshotService struct {
	store   Store
	audit   *audit.Recorder
	objects SnapshotObjects
}

// NewSnapshotService 创建 SnapshotService。objects 为 nil 表示未配置对象存储：此时不会有带对象的快照。
func NewSnapshotService(st Store, rec *audit.Recorder, objects SnapshotObjects) *SnapshotService {
	return &SnapshotService{store: st, audit: rec, objects: objects}
}

// SnapshotPage 是一页快照。
type SnapshotPage struct {
	Items         []SnapshotView
	NextPageToken string
}

// List 返回实例的快照，最新的在前。
func (s *SnapshotService) List(ctx context.Context, instanceID string, pageSize int, pageToken string) (*SnapshotPage, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	cur, err := pagination.Decode(pageToken)
	if err != nil {
		return nil, errs.Wrap(errs.CodeInvalidArgument, "invalid page_token", err)
	}
	beforeAt, beforeID, err := cursorArgs(cur)
	if err != nil {
		return nil, err
	}
	size := pagination.PageSize(pageSize)
	page := &SnapshotPage{}
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		if _, err := s.instance(ctx, q, sc.TenantID, instanceID); err != nil {
			return err
		}
		params := sqlc.ListInstanceSnapshotsPageParams{
			TenantID: sc.TenantID, InstanceID: instanceID, BeforeCreatedAt: beforeAt, BeforeID: beforeID,
			PageLimit: int32(size + 1), //nolint:gosec // size <= pagination.MaxPageSize
		}
		rows, err := q.ListInstanceSnapshotsPage(ctx, params)
		if err != nil {
			return err
		}
		if len(rows) > size {
			last := rows[size-1]
			rows = rows[:size]
			page.NextPageToken = pagination.Encode(pagination.Cursor{CreatedAt: last.CreatedAt.Time.UTC().Format(time.RFC3339Nano), ID: last.ID})
		}
		page.Items = make([]SnapshotView, 0, len(rows))
		for _, r := range rows {
			page.Items = append(page.Items, newSnapshotView(r))
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list snapshots of %s: %w", instanceID, err)
	}
	return page, nil
}

// Get 返回快照详情。
func (s *SnapshotService) Get(ctx context.Context, instanceID, snapshotID string) (SnapshotView, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return SnapshotView{}, err
	}
	var row sqlc.Snapshot
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		if _, err := s.instance(ctx, q, sc.TenantID, instanceID); err != nil {
			return err
		}
		row, err = q.GetSnapshot(ctx, sqlc.GetSnapshotParams{TenantID: sc.TenantID, InstanceID: instanceID, ID: snapshotID})
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("snapshot")
		}
		return err
	})
	if err != nil {
		return SnapshotView{}, fmt.Errorf("get snapshot %s: %w", snapshotID, err)
	}
	return newSnapshotView(row), nil
}

// Delete 删除快照的密文与记录，释放存储配额。先把状态改为 deleting 并提交，再删除对象，最后删除记录：对象删除失败时
// 记录保持 deleting，再次调用会重试（对象删除是幂等的）。
func (s *SnapshotService) Delete(ctx context.Context, instanceID, snapshotID string) error {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return err
	}
	scope := store.Scope{TenantID: sc.TenantID, UserID: p.UserID}
	var snap sqlc.Snapshot
	err = s.store.WithScopeTx(ctx, scope, func(q *sqlc.Queries, _ pgx.Tx) error {
		inst, err := q.LockSnapshotInstance(ctx, sqlc.LockSnapshotInstanceParams{TenantID: sc.TenantID, ID: instanceID})
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("instance")
		}
		if err != nil {
			return err
		}
		if _, err := instanceAccess(ctx, q, inst, p); err != nil {
			return err
		}
		snap, err = q.LockSnapshot(ctx, sqlc.LockSnapshotParams{TenantID: sc.TenantID, InstanceID: instanceID, ID: snapshotID})
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("snapshot")
		}
		if err != nil {
			return err
		}
		switch snap.Status {
		case SnapshotPending, SnapshotUploading:
			return errs.New(errs.CodeInvalidState, "the snapshot is still being created").
				WithDetails(map[string]any{"status": snap.Status})
		}
		if err := requireSnapshotDeletionIdle(ctx, q, snap); err != nil {
			return err
		}
		if snap.Status == SnapshotDeleting {
			return nil
		}
		snap, err = q.SetSnapshotStatus(ctx, sqlc.SetSnapshotStatusParams{TenantID: sc.TenantID, ID: snap.ID, Status: SnapshotDeleting, Error: snap.Error})
		return err
	})
	if err != nil {
		return fmt.Errorf("delete snapshot %s: %w", snapshotID, err)
	}
	return s.remove(ctx, scope, snap, audit.Entry{
		Action: "deleteInstanceSnapshot", ResourceType: "snapshot", ResourceID: snap.ID,
		Params: map[string]any{"instance_id": instanceID, "type": snap.Type, "size_bytes": snap.SizeBytes},
	})
}

// RemoveSystem 由系统删除快照（归档保留期到期、实例清除后的回收快照，M4 R4）：先标记 deleting，再删除对象与记录。
// 对象存储暂时不可用时返回错误，下次检查重试。
func (s *SnapshotService) RemoveSystem(ctx context.Context, tenantID, snapshotID, reason string) error {
	scope := store.Scope{TenantID: tenantID}
	var snap sqlc.Snapshot
	err := s.store.WithScopeTx(ctx, scope, func(q *sqlc.Queries, _ pgx.Tx) error {
		var err error
		snap, err = q.GetSnapshotByID(ctx, sqlc.GetSnapshotByIDParams{TenantID: tenantID, ID: snapshotID})
		if err != nil {
			return err
		}
		// 与 Restore/Rebuild 的入口共用实例锁；不能在只持快照锁时反向锁实例。
		if _, err := q.LockSnapshotInstance(ctx, sqlc.LockSnapshotInstanceParams{TenantID: tenantID, ID: snap.InstanceID}); err != nil {
			return err
		}
		snap, err = q.LockSnapshot(ctx, sqlc.LockSnapshotParams{TenantID: tenantID, InstanceID: snap.InstanceID, ID: snapshotID})
		if err != nil {
			return err
		}
		if err := requireSnapshotDeletionIdle(ctx, q, snap); err != nil {
			return err
		}
		if snap.Status == SnapshotDeleting {
			return nil
		}
		snap, err = q.SetSnapshotStatus(ctx, sqlc.SetSnapshotStatusParams{TenantID: tenantID, ID: snap.ID, Status: SnapshotDeleting, Error: snap.Error})
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("delete snapshot %s: %w", snapshotID, err)
	}
	return s.remove(ctx, scope, snap, audit.Entry{
		TenantID: tenantID, ActorType: audit.ActorSystem, ActorID: "system",
		Action: "deleteInstanceSnapshot", ResourceType: "snapshot", ResourceID: snap.ID,
		Params: map[string]any{"instance_id": snap.InstanceID, "type": snap.Type, "size_bytes": snap.SizeBytes, "reason": reason},
	})
}

// remove 删除已标记为 deleting 的快照的对象与记录，并回收不再被引用的 pack。
func (s *SnapshotService) remove(ctx context.Context, scope store.Scope, snap sqlc.Snapshot, entry audit.Entry) error {
	if snap.ObjectKey != "" {
		if s.objects == nil {
			return errs.New(errs.CodeUnavailable, "object storage is not configured")
		}
		os, err := objectstore.TenantScope(snap.TenantID)
		if err != nil {
			return err
		}
		// 对象键是前缀，其下是各段（含上传失败留下的部分段）。
		objs, err := s.objects.List(ctx, os, snap.ObjectKey)
		if err != nil {
			return errs.Wrap(errs.CodeUnavailable, "could not delete the snapshot from object storage; try again", err)
		}
		for _, o := range objs {
			if err := s.objects.Delete(ctx, os, o.Key); err != nil {
				return errs.Wrap(errs.CodeUnavailable, "could not delete the snapshot from object storage; try again", err)
			}
		}
		if snap.FormatVersion == snapshot.FormatV2 {
			// 格式 v2：未完成的快照可能留下以快照 ID 命名、尚未登记的 pack；已登记的由引用回收处理。
			if err := s.deleteUnregisteredPacks(ctx, os, scope, snap); err != nil {
				return errs.Wrap(errs.CodeUnavailable, "could not delete the snapshot from object storage; try again", err)
			}
		}
	}
	if snap.FormatVersion == snapshot.FormatV2 {
		// 保留 deleting 快照作为重试入口，直到共享 pack 的清理也成功。
		if err := s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
			return q.DeleteSnapshotPackRefs(ctx, sqlc.DeleteSnapshotPackRefsParams{TenantID: snap.TenantID, SnapshotID: snap.ID})
		}); err != nil {
			return fmt.Errorf("release snapshot pack references: %w", err)
		}
		if err := s.collectPacks(ctx, scope, snap.InstanceID); err != nil {
			return errs.Wrap(errs.CodeUnavailable, "could not collect snapshot packs; try again", err)
		}
	}
	err := s.store.WithScopeTx(ctx, scope, func(q *sqlc.Queries, _ pgx.Tx) error {
		if err := q.DeleteSnapshot(ctx, sqlc.DeleteSnapshotParams{TenantID: snap.TenantID, ID: snap.ID}); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, entry)
	})
	if err != nil {
		return fmt.Errorf("delete snapshot %s: %w", snap.ID, err)
	}
	return nil
}

// deleteUnregisteredPacks 删除以快照 ID 命名、没有登记的 pack 对象（快照上传中途失败留下的）。
func (s *SnapshotService) deleteUnregisteredPacks(ctx context.Context, os objectstore.Scope, scope store.Scope, snap sqlc.Snapshot) error {
	registered := map[string]bool{}
	err := s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		packs, err := q.ListInstanceSnapshotPacks(ctx, sqlc.ListInstanceSnapshotPacksParams{TenantID: snap.TenantID, InstanceID: snap.InstanceID})
		for _, p := range packs {
			registered[p.ID] = true
		}
		return err
	})
	if err != nil {
		return err
	}
	prefix, err := os.Key("instances", snap.InstanceID, "packs")
	if err != nil {
		return err
	}
	objs, err := s.objects.List(ctx, os, prefix)
	if err != nil {
		return err
	}
	for _, o := range objs {
		name := strings.TrimPrefix(o.Key, prefix+"/")
		if strings.HasPrefix(name, snap.ID+"-") && !registered[name] {
			if err := s.objects.Delete(ctx, os, o.Key); err != nil {
				return err
			}
		}
	}
	return nil
}

// requireSnapshotDeletionIdle 在实例锁内检查整个快照操作的保护期。增量上传还未登记引用时也不能删除基线。
func requireSnapshotDeletionIdle(ctx context.Context, q *sqlc.Queries, snap sqlc.Snapshot) error {
	pinned, err := q.SnapshotRecoveryReferenced(ctx, sqlc.SnapshotRecoveryReferencedParams{
		TenantID: snap.TenantID, InstanceID: snap.InstanceID, SnapshotID: text(snap.ID),
	})
	if err != nil {
		return err
	}
	if pinned {
		return errs.New(errs.CodeInvalidState, "the snapshot is required by an unfinished recovery").
			WithDetails(map[string]any{"snapshot_id": snap.ID})
	}
	busy, err := q.SnapshotOperationInProgress(ctx, sqlc.SnapshotOperationInProgressParams{TenantID: snap.TenantID, InstanceID: snap.InstanceID})
	if err != nil {
		return err
	}
	if busy {
		return errs.New(errs.CodeInvalidState, "snapshots cannot be deleted while a snapshot or restore operation is in progress").
			WithDetails(map[string]any{"snapshot_id": snap.ID})
	}
	return nil
}

// collectPacks 在实例锁内认领孤立 pack，事务提交后再删除对象。认领持久化后不能再被引用，删除失败可安全重试。
func (s *SnapshotService) collectPacks(ctx context.Context, scope store.Scope, instanceID string) error {
	var orphans []sqlc.SnapshotPack
	if err := s.store.WithScopeTx(ctx, scope, func(q *sqlc.Queries, _ pgx.Tx) error {
		if _, err := q.LockSnapshotInstance(ctx, sqlc.LockSnapshotInstanceParams{TenantID: scope.TenantID, ID: instanceID}); err != nil {
			return err
		}
		busy, err := q.SnapshotOperationInProgress(ctx, sqlc.SnapshotOperationInProgressParams{TenantID: scope.TenantID, InstanceID: instanceID})
		if err != nil {
			return err
		}
		if busy {
			return errors.New("snapshot operation is in progress; retry pack collection after it completes")
		}
		recovery, err := q.GetInstanceRecovery(ctx, sqlc.GetInstanceRecoveryParams{TenantID: scope.TenantID, InstanceID: instanceID})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if err == nil && !recovery.SnapshotID.Valid {
			return errors.New("the unfinished recovery source must be repaired before collecting snapshot packs")
		}
		if _, err := q.LockSnapshotPacksForGC(ctx, sqlc.LockSnapshotPacksForGCParams{TenantID: scope.TenantID, InstanceID: instanceID}); err != nil {
			return err
		}
		orphans, err = q.ClaimOrphanSnapshotPacks(ctx, sqlc.ClaimOrphanSnapshotPacksParams{TenantID: scope.TenantID, InstanceID: instanceID})
		return err
	}); err != nil || len(orphans) == 0 {
		return err
	}
	if s.objects == nil {
		return errs.New(errs.CodeUnavailable, "object storage is not configured")
	}
	os, err := objectstore.TenantScope(scope.TenantID)
	if err != nil {
		return err
	}
	for _, p := range orphans {
		if err := s.objects.Delete(ctx, os, p.ObjectKey); err != nil {
			return err
		}
		if err := s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
			return q.DeleteSnapshotPack(ctx, sqlc.DeleteSnapshotPackParams{TenantID: scope.TenantID, ID: p.ID})
		}); err != nil {
			return err
		}
	}
	return nil
}

// instance 读取实例并校验调用者的访问（已清除的实例也可以查看与删除它留下的快照）。
func (s *SnapshotService) instance(ctx context.Context, q *sqlc.Queries, tenantID, instanceID string) (sqlc.AgentInstance, error) {
	_, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return sqlc.AgentInstance{}, err
	}
	inst, err := q.GetInstanceAnyState(ctx, sqlc.GetInstanceAnyStateParams{TenantID: tenantID, ID: instanceID})
	if errors.Is(err, pgx.ErrNoRows) {
		return inst, errs.NotFound("instance")
	}
	if err != nil {
		return inst, err
	}
	if _, err := instanceAccess(ctx, q, inst, p); err != nil {
		return inst, err
	}
	return inst, nil
}
