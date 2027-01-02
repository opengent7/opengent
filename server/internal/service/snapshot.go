package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/objectstore"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/snapshot"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

const (
	SnapshotPending   = "pending"
	SnapshotUploading = "uploading"
	SnapshotAvailable = "available"
	SnapshotFailed    = "failed"
	SnapshotDeleting  = "deleting"
)

type SnapshotObjects interface {
	List(ctx context.Context, scope objectstore.Scope, prefix string) ([]objectstore.ObjectInfo, error)
	Delete(ctx context.Context, scope objectstore.Scope, key string) error
}

type objectDeleter interface {
	Delete(ctx context.Context, scope objectstore.Scope, key string) error
}

type batchObjectDeleter interface {
	DeleteBatch(ctx context.Context, scope objectstore.Scope, keys []string) error
}

type keyPrefixLister interface {
	ListKeyPrefix(ctx context.Context, scope objectstore.Scope, keyPrefix string) ([]objectstore.ObjectInfo, error)
}

const fallbackObjectDeleteConcurrency = 16

func deleteObjectsBatch(ctx context.Context, objects objectDeleter, scope objectstore.Scope, keys []string) error {
	if len(keys) == 0 {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if b, ok := objects.(batchObjectDeleter); ok {
		return b.DeleteBatch(ctx, scope, keys)
	}
	if len(keys) == 1 {
		return objects.Delete(ctx, scope, keys[0])
	}
	unique := dedupObjectKeys(keys)
	if len(unique) == 1 {
		return objects.Delete(ctx, scope, unique[0])
	}
	eg, gctx := errgroup.WithContext(ctx)
	eg.SetLimit(fallbackObjectDeleteConcurrency)
	for _, k := range unique {
		if gctx.Err() != nil {
			break
		}
		key := k
		eg.Go(func() error {
			if err := gctx.Err(); err != nil {
				return err
			}
			return objects.Delete(gctx, scope, key)
		})
	}
	return eg.Wait()
}

func deleteObjectsBatchPartial(ctx context.Context, objects objectDeleter, scope objectstore.Scope, keys []string) (map[string]error, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if b, ok := objects.(batchObjectDeleter); ok {
		err := b.DeleteBatch(ctx, scope, keys)
		if err == nil {
			return nil, nil
		}
		var batchErr *objectstore.DeleteBatchError
		if errors.As(err, &batchErr) && hasAnyFailedKey(batchErr.Failed, keys) {
			return batchErr.Failed, nil
		}
		return nil, err
	}
	if len(keys) == 1 {
		if err := objects.Delete(ctx, scope, keys[0]); err != nil {
			return map[string]error{keys[0]: err}, nil
		}
		return nil, nil
	}
	unique := dedupObjectKeys(keys)
	if len(unique) == 1 {
		if err := objects.Delete(ctx, scope, unique[0]); err != nil {
			return map[string]error{unique[0]: err}, nil
		}
		return nil, nil
	}
	var (
		mu     sync.Mutex
		failed map[string]error
		eg     errgroup.Group
	)
	recordFailed := func(k string, err error) {
		mu.Lock()
		if failed == nil {
			failed = make(map[string]error)
		}
		failed[k] = err
		mu.Unlock()
	}
	eg.SetLimit(fallbackObjectDeleteConcurrency)
	for _, k := range unique {
		key := k
		if err := ctx.Err(); err != nil {
			recordFailed(key, err)
			continue
		}
		eg.Go(func() error {
			if err := ctx.Err(); err != nil {
				recordFailed(key, err)
				return nil
			}
			if err := objects.Delete(ctx, scope, key); err != nil {
				recordFailed(key, err)
			}
			return nil
		})
	}
	_ = eg.Wait()
	return failed, nil
}

func dedupObjectKeys(keys []string) []string {
	seen := make(map[string]struct{}, len(keys))
	unique := make([]string, 0, len(keys))
	for _, k := range keys {
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = struct{}{}
		unique = append(unique, k)
	}
	return unique
}

func hasAnyFailedKey(failed map[string]error, keys []string) bool {
	if len(failed) == 0 {
		return false
	}
	for _, k := range keys {
		if failed[k] != nil {
			return true
		}
	}
	return false
}

type SnapshotService struct {
	store   Store
	audit   *audit.Recorder
	objects SnapshotObjects
}

func NewSnapshotService(st Store, rec *audit.Recorder, objects SnapshotObjects) *SnapshotService {
	return &SnapshotService{store: st, audit: rec, objects: objects}
}

type SnapshotPage = Page[SnapshotView]

func (s *SnapshotService) List(ctx context.Context, instanceID string, pageSize int, pageToken string) (*SnapshotPage, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	beforeAt, beforeID, size, err := pageArgs(pageToken, pageSize)
	if err != nil {
		return nil, err
	}
	readScope := store.Scope{TenantID: sc.TenantID, UserID: p.UserID, ReadOnly: true}
	if err := s.authorizeInstanceRead(ctx, readScope, sc.TenantID, instanceID, p); err != nil {
		return nil, fmt.Errorf("list snapshots of %s: %w", instanceID, err)
	}
	limit := pageLimit(size)
	var rows []sqlc.Snapshot
	err = withScopeReadBatch(ctx, s.store, readScope, func(q *sqlc.Queries) error {
		r, qerr := q.ListInstanceSnapshotsPage(ctx, sqlc.ListInstanceSnapshotsPageParams{
			TenantID: sc.TenantID, InstanceID: instanceID, BeforeCreatedAt: beforeAt, BeforeID: beforeID, PageLimit: limit,
		})
		if qerr != nil {
			return qerr
		}
		rows = r
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list snapshots of %s: %w", instanceID, err)
	}
	page := buildPage(rows, size, func(r sqlc.Snapshot) (time.Time, string) { return r.CreatedAt.Time, r.ID }, newSnapshotView)
	return &page, nil
}

func (s *SnapshotService) Get(ctx context.Context, instanceID, snapshotID string) (SnapshotView, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return SnapshotView{}, err
	}
	readScope := store.Scope{TenantID: sc.TenantID, UserID: p.UserID, ReadOnly: true}
	if err := s.authorizeInstanceRead(ctx, readScope, sc.TenantID, instanceID, p); err != nil {
		return SnapshotView{}, fmt.Errorf("get snapshot %s: %w", snapshotID, err)
	}
	var row sqlc.Snapshot
	err = withScopeReadBatch(ctx, s.store, readScope, func(q *sqlc.Queries) error {
		r, qerr := q.GetSnapshot(ctx, sqlc.GetSnapshotParams{TenantID: sc.TenantID, InstanceID: instanceID, ID: snapshotID})
		if qerr != nil {
			return notFoundOr(qerr, "snapshot")
		}
		row = r
		return nil
	})
	if err != nil {
		return SnapshotView{}, fmt.Errorf("get snapshot %s: %w", snapshotID, err)
	}
	return newSnapshotView(row), nil
}

func (s *SnapshotService) Delete(ctx context.Context, instanceID, snapshotID string) error {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return err
	}
	scope := store.Scope{TenantID: sc.TenantID, UserID: p.UserID}
	var snap sqlc.Snapshot
	var deferred bool
	err = s.store.WithScopeTx(ctx, scope, func(q *sqlc.Queries, tx pgx.Tx) error {
		inst, err := q.LockSnapshotInstance(ctx, sqlc.LockSnapshotInstanceParams{TenantID: sc.TenantID, ID: instanceID})
		if err != nil {
			return notFoundOr(err, "instance")
		}
		if _, err := instanceAccess(ctx, q, inst, p); err != nil {
			return err
		}
		snap, err = q.LockSnapshot(ctx, sqlc.LockSnapshotParams{TenantID: sc.TenantID, InstanceID: instanceID, ID: snapshotID})
		if err != nil {
			return notFoundOr(err, "snapshot")
		}
		switch snap.Status {
		case SnapshotPending, SnapshotUploading:
			return errs.New(errs.CodeInvalidState, "the snapshot is still being created").
				WithDetails(map[string]any{"status": snap.Status})
		}
		if err := requireSnapshotDeletionIdle(ctx, q, inst, snap); err != nil {
			return err
		}
		if pinned, perr := q.HasActiveCopyProofPin(ctx, sqlc.HasActiveCopyProofPinParams{
			TenantID:   sc.TenantID,
			SnapshotID: text(snap.ID),
		}); perr != nil {
			return perr
		} else if pinned {
			return errs.New(errs.CodeInvalidState, "SNAPSHOT_PINNED_BY_RECOVERY_OR_MIGRATION")
		}
		if snap.Status == SnapshotDeleting {
			return nil
		}
		if snap.Status == SnapshotFailed && snap.ObjectCleanupPending {
			if snap.ObjectKey == "" && snap.PresignState != "presigned" && !snap.MaxUploadUrlExpiresAt.Valid {
				if _, qerr := q.MarkSnapshotObjectCleanupQuiesced(ctx, sqlc.MarkSnapshotObjectCleanupQuiescedParams{
					TenantID: sc.TenantID, ID: snap.ID,
				}); qerr != nil {
					return qerr
				}
			} else {
				if _, derr := tx.Exec(ctx, `UPDATE snapshots SET delete_after_cleanup = true, updated_at = now() WHERE tenant_id = $1 AND id = $2`,
					sc.TenantID, snap.ID); derr != nil {
					return derr
				}
				deferred = true
				return s.audit.Record(ctx, q, audit.Entry{
					Action: "deleteInstanceSnapshot", ResourceType: "snapshot", ResourceID: snap.ID,
					Params: map[string]any{"instance_id": instanceID, "type": snap.Type, "size_bytes": snap.SizeBytes, "deferred": true},
				})
			}
		}
		snap, err = q.SetSnapshotStatus(ctx, sqlc.SetSnapshotStatusParams{TenantID: sc.TenantID, ID: snap.ID, Status: SnapshotDeleting, Error: snap.Error})
		return err
	})
	if err != nil {
		return fmt.Errorf("delete snapshot %s: %w", snapshotID, err)
	}
	if deferred {
		return nil
	}
	return s.remove(ctx, scope, snap, audit.Entry{
		Action: "deleteInstanceSnapshot", ResourceType: "snapshot", ResourceID: snap.ID,
		Params: map[string]any{"instance_id": instanceID, "type": snap.Type, "size_bytes": snap.SizeBytes},
	})
}

func (s *SnapshotService) RemoveSystem(ctx context.Context, tenantID, snapshotID, reason string) error {
	scope := store.Scope{TenantID: tenantID}
	var snap sqlc.Snapshot
	var deferred bool
	err := s.store.WithScopeTx(ctx, scope, func(q *sqlc.Queries, tx pgx.Tx) error {
		var err error
		snap, err = q.GetSnapshotByID(ctx, sqlc.GetSnapshotByIDParams{TenantID: tenantID, ID: snapshotID})
		if err != nil {
			return err
		}
		inst, err := q.LockSnapshotInstance(ctx, sqlc.LockSnapshotInstanceParams{TenantID: tenantID, ID: snap.InstanceID})
		if err != nil {
			return err
		}
		snap, err = q.LockSnapshot(ctx, sqlc.LockSnapshotParams{TenantID: tenantID, InstanceID: snap.InstanceID, ID: snapshotID})
		if err != nil {
			return err
		}
		if err := requireSnapshotDeletionIdle(ctx, q, inst, snap); err != nil {
			return err
		}
		if pinned, perr := q.HasActiveCopyProofPin(ctx, sqlc.HasActiveCopyProofPinParams{
			TenantID:   tenantID,
			SnapshotID: text(snap.ID),
		}); perr != nil {
			return perr
		} else if pinned {
			return errs.New(errs.CodeInvalidState, "SNAPSHOT_PINNED_BY_RECOVERY_OR_MIGRATION")
		}
		if snap.Status == SnapshotDeleting {
			return nil
		}
		if snap.Status == SnapshotFailed && snap.ObjectCleanupPending {
			if snap.ObjectKey == "" && snap.PresignState != "presigned" && !snap.MaxUploadUrlExpiresAt.Valid {
				if _, qerr := q.MarkSnapshotObjectCleanupQuiesced(ctx, sqlc.MarkSnapshotObjectCleanupQuiescedParams{
					TenantID: tenantID, ID: snap.ID,
				}); qerr != nil {
					return qerr
				}
			} else {
				if _, derr := tx.Exec(ctx, `UPDATE snapshots SET delete_after_cleanup = true, updated_at = now() WHERE tenant_id = $1 AND id = $2`,
					tenantID, snap.ID); derr != nil {
					return derr
				}
				deferred = true
				return s.audit.Record(ctx, q, audit.Entry{
					TenantID: tenantID, ActorType: audit.ActorSystem, ActorID: "system",
					Action: "deleteInstanceSnapshot", ResourceType: "snapshot", ResourceID: snap.ID,
					Params: map[string]any{"instance_id": snap.InstanceID, "type": snap.Type, "size_bytes": snap.SizeBytes, "reason": reason, "deferred": true},
				})
			}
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
	if deferred {
		return nil
	}
	return s.remove(ctx, scope, snap, audit.Entry{
		TenantID: tenantID, ActorType: audit.ActorSystem, ActorID: "system",
		Action: "deleteInstanceSnapshot", ResourceType: "snapshot", ResourceID: snap.ID,
		Params: map[string]any{"instance_id": snap.InstanceID, "type": snap.Type, "size_bytes": snap.SizeBytes, "reason": reason},
	})
}

const snapshotRemoveBatchConcurrency = 8

func (s *SnapshotService) RemoveSystemBatch(ctx context.Context, tenantID string, snapIDs []string, reason string) error {
	_, err := s.removeSystemBatch(ctx, tenantID, snapIDs, reason)
	return err
}

func (s *SnapshotService) removeSystemBatch(ctx context.Context, tenantID string, snapIDs []string, reason string) (map[string]struct{}, error) {
	if len(snapIDs) == 0 {
		return nil, nil
	}
	uniqueIDs := dedupObjectKeys(snapIDs)
	if len(uniqueIDs) == 0 {
		return nil, nil
	}
	scope := store.Scope{TenantID: tenantID}
	readScope := store.Scope{TenantID: tenantID, ReadOnly: true}
	var byInstance map[string][]string
	if err := s.store.WithScopeTx(ctx, readScope, func(q *sqlc.Queries, tx pgx.Tx) error {
		byInstance = make(map[string][]string)
		if tx != nil {
			rows, err := tx.Query(ctx,
				`SELECT id, instance_id FROM snapshots WHERE tenant_id = $1 AND id = ANY($2::text[]) ORDER BY instance_id ASC, id ASC`,
				tenantID, uniqueIDs,
			)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var id, instID string
				if err := rows.Scan(&id, &instID); err != nil {
					return err
				}
				byInstance[instID] = append(byInstance[instID], id)
			}
			return rows.Err()
		}
		for _, id := range uniqueIDs {
			snap, err := q.GetSnapshotByID(ctx, sqlc.GetSnapshotByIDParams{TenantID: tenantID, ID: id})
			if errors.Is(err, pgx.ErrNoRows) {
				continue
			}
			if err != nil {
				return err
			}
			byInstance[snap.InstanceID] = append(byInstance[snap.InstanceID], snap.ID)
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("load snapshots for batch delete: %w", err)
	}
	if len(byInstance) == 0 {
		return nil, nil
	}
	instanceIDs := make([]string, 0, len(byInstance))
	for instID, ids := range byInstance {
		slices.Sort(ids)
		byInstance[instID] = ids
		instanceIDs = append(instanceIDs, instID)
	}
	slices.Sort(instanceIDs)

	if len(instanceIDs) == 1 {
		instID := instanceIDs[0]
		didCollect, err := s.removeSystemInstanceBatch(ctx, scope, instID, byInstance[instID], reason)
		if err != nil {
			return nil, err
		}
		if didCollect {
			return map[string]struct{}{instID: {}}, nil
		}
		return nil, nil
	}

	eg, gctx := errgroup.WithContext(ctx)
	eg.SetLimit(snapshotRemoveBatchConcurrency)
	var (
		mu        sync.Mutex
		collected = make(map[string]struct{}, len(instanceIDs))
	)
	for _, instID := range instanceIDs {
		id := instID
		snaps := byInstance[id]
		eg.Go(func() error {
			if err := gctx.Err(); err != nil {
				return err
			}
			didCollect, err := s.removeSystemInstanceBatch(gctx, scope, id, snaps, reason)
			if err != nil {
				return err
			}
			if didCollect {
				mu.Lock()
				collected[id] = struct{}{}
				mu.Unlock()
			}
			return nil
		})
	}
	if err := eg.Wait(); err != nil {
		return nil, err
	}
	return collected, nil
}

func (s *SnapshotService) removeSystemInstanceBatch(ctx context.Context, scope store.Scope, instanceID string, snapIDs []string, reason string) (bool, error) {
	var toRemove []sqlc.Snapshot
	err := s.store.WithScopeTx(ctx, scope, func(q *sqlc.Queries, tx pgx.Tx) error {
		toRemove = nil
		inst, err := q.LockSnapshotInstance(ctx, sqlc.LockSnapshotInstanceParams{TenantID: scope.TenantID, ID: instanceID})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		var locked []sqlc.Snapshot
		if tx != nil {
			rows, qerr := tx.Query(ctx, `
SELECT id, tenant_id, instance_id, type, status, object_key, size_bytes, error,
       format_version, presign_state, max_upload_url_expires_at, object_cleanup_pending
FROM snapshots
WHERE tenant_id = $1 AND instance_id = $2 AND id = ANY($3::text[])
ORDER BY id ASC
FOR UPDATE`, scope.TenantID, instanceID, snapIDs)
			if qerr != nil {
				return qerr
			}
			defer rows.Close()
			for rows.Next() {
				var snap sqlc.Snapshot
				if serr := rows.Scan(
					&snap.ID, &snap.TenantID, &snap.InstanceID, &snap.Type, &snap.Status, &snap.ObjectKey,
					&snap.SizeBytes, &snap.Error, &snap.FormatVersion, &snap.PresignState,
					&snap.MaxUploadUrlExpiresAt, &snap.ObjectCleanupPending,
				); serr != nil {
					return serr
				}
				locked = append(locked, snap)
			}
			if rerr := rows.Err(); rerr != nil {
				return rerr
			}
		} else {
			for _, id := range snapIDs {
				snap, lerr := q.LockSnapshot(ctx, sqlc.LockSnapshotParams{TenantID: scope.TenantID, InstanceID: instanceID, ID: id})
				if errors.Is(lerr, pgx.ErrNoRows) {
					continue
				}
				if lerr != nil {
					return lerr
				}
				locked = append(locked, snap)
			}
		}
		if len(locked) == 0 {
			return nil
		}

		lockedIDs := make([]string, len(locked))
		for i, snap := range locked {
			lockedIDs[i] = snap.ID
		}
		if err := requireSnapshotBatchDeletionIdle(ctx, q, tx, inst, locked, lockedIDs); err != nil {
			return err
		}
		pinnedCopyProof, err := q.ListTenantActiveCopyProofPinnedSnapshotIDs(ctx, sqlc.ListTenantActiveCopyProofPinnedSnapshotIDsParams{
			TenantID:    scope.TenantID,
			SnapshotIds: lockedIDs,
		})
		if err != nil {
			return err
		}
		if len(pinnedCopyProof) > 0 {
			slices.Sort(pinnedCopyProof)
			return fmt.Errorf("delete snapshot %s: %w", pinnedCopyProof[0],
				errs.New(errs.CodeInvalidState, "SNAPSHOT_PINNED_BY_RECOVERY_OR_MIGRATION"))
		}

		var (
			toQuiesceIDs   []string
			toDeferIDs     []string
			deferredAudits []audit.Entry
			toMarkDeleting []sqlc.Snapshot
			markDeleteIDs  []string
		)
		toRemove = make([]sqlc.Snapshot, 0, len(locked))
		for _, snap := range locked {
			if snap.Status == SnapshotDeleting {
				toRemove = append(toRemove, snap)
				continue
			}
			if snap.Status == SnapshotFailed && snap.ObjectCleanupPending {
				if snap.ObjectKey == "" && snap.PresignState != "presigned" && !snap.MaxUploadUrlExpiresAt.Valid {
					toQuiesceIDs = append(toQuiesceIDs, snap.ID)
					snap.ObjectCleanupPending = false
				} else {
					toDeferIDs = append(toDeferIDs, snap.ID)
					deferredAudits = append(deferredAudits, audit.Entry{
						TenantID: scope.TenantID, ActorType: audit.ActorSystem, ActorID: "system",
						Action: "deleteInstanceSnapshot", ResourceType: "snapshot", ResourceID: snap.ID,
						Params: map[string]any{"instance_id": snap.InstanceID, "type": snap.Type, "size_bytes": snap.SizeBytes, "reason": reason, "deferred": true},
					})
					continue
				}
			}
			toMarkDeleting = append(toMarkDeleting, snap)
			markDeleteIDs = append(markDeleteIDs, snap.ID)
		}

		if len(toQuiesceIDs) > 0 {
			if _, err := q.MarkSnapshotObjectCleanupQuiescedBatch(ctx, sqlc.MarkSnapshotObjectCleanupQuiescedBatchParams{
				TenantID: scope.TenantID,
				Ids:      toQuiesceIDs,
			}); err != nil {
				return err
			}
		}
		if len(toDeferIDs) > 0 {
			if tx == nil {
				return errors.New("deferred snapshot cleanup requires transaction")
			}
			if _, err := tx.Exec(ctx,
				`UPDATE snapshots SET delete_after_cleanup = true, updated_at = now() WHERE tenant_id = $1 AND id = ANY($2::text[])`,
				scope.TenantID, toDeferIDs,
			); err != nil {
				return err
			}
			if s.audit != nil {
				if err := s.audit.RecordBatch(ctx, q, deferredAudits); err != nil {
					return err
				}
			}
		}
		if len(markDeleteIDs) > 0 {
			if tx != nil {
				if _, err := tx.Exec(ctx,
					`UPDATE snapshots SET status = $2, updated_at = now() WHERE tenant_id = $1 AND id = ANY($3::text[])`,
					scope.TenantID, SnapshotDeleting, markDeleteIDs,
				); err != nil {
					return err
				}
				for _, snap := range toMarkDeleting {
					snap.Status = SnapshotDeleting
					toRemove = append(toRemove, snap)
				}
			} else {
				for _, snap := range toMarkDeleting {
					updated, err := q.SetSnapshotStatus(ctx, sqlc.SetSnapshotStatusParams{
						TenantID: scope.TenantID, ID: snap.ID, Status: SnapshotDeleting, Error: snap.Error,
					})
					if err != nil {
						return err
					}
					toRemove = append(toRemove, updated)
				}
			}
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	if len(toRemove) == 0 {
		return false, nil
	}

	var (
		withObjKey   []sqlc.Snapshot
		v2WithObjKey []sqlc.Snapshot
		v2IDs        []string
	)
	for _, snap := range toRemove {
		if snap.ObjectKey != "" {
			withObjKey = append(withObjKey, snap)
			if snap.FormatVersion == snapshot.FormatV2 {
				v2WithObjKey = append(v2WithObjKey, snap)
			}
		}
		if snap.FormatVersion == snapshot.FormatV2 {
			v2IDs = append(v2IDs, snap.ID)
		}
	}

	if len(withObjKey) > 0 {
		if s.objects == nil {
			return false, errs.New(errs.CodeUnavailable, "object storage is not configured")
		}
		osScope, err := objectstore.TenantScope(scope.TenantID)
		if err != nil {
			return false, err
		}
		keysToDelete, err := s.collectSnapshotObjectKeysToDelete(ctx, osScope, instanceID, withObjKey)
		if err != nil {
			return false, errs.Wrap(errs.CodeUnavailable, "could not delete the snapshot from object storage; try again", err)
		}
		if len(v2WithObjKey) > 0 {
			unregKeys, err := s.collectUnregisteredPackKeysBatch(ctx, osScope, scope, instanceID, v2WithObjKey)
			if err != nil {
				return false, errs.Wrap(errs.CodeUnavailable, "could not delete the snapshot from object storage; try again", err)
			}
			keysToDelete = append(keysToDelete, unregKeys...)
		}
		if err := deleteObjectsBatch(ctx, s.objects, osScope, keysToDelete); err != nil {
			return false, errs.Wrap(errs.CodeUnavailable, "could not delete the snapshot from object storage; try again", err)
		}
	}

	collected := false
	if len(v2IDs) > 0 {
		if err := s.store.WithScopeTx(ctx, scope, func(q *sqlc.Queries, tx pgx.Tx) error {
			if tx != nil {
				_, err := tx.Exec(ctx,
					`DELETE FROM snapshot_pack_refs WHERE tenant_id = $1 AND snapshot_id = ANY($2::text[])`,
					scope.TenantID, v2IDs,
				)
				return err
			}
			for _, id := range v2IDs {
				if err := q.DeleteSnapshotPackRefs(ctx, sqlc.DeleteSnapshotPackRefsParams{
					TenantID: scope.TenantID, SnapshotID: id,
				}); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return false, fmt.Errorf("release snapshot pack references: %w", err)
		}
		if err := s.collectPacks(ctx, scope, instanceID); err != nil {
			return false, errs.Wrap(errs.CodeUnavailable, "could not collect snapshot packs; try again", err)
		}
		collected = true
	}

	removeIDs := make([]string, len(toRemove))
	auditEntries := make([]audit.Entry, len(toRemove))
	for i, snap := range toRemove {
		removeIDs[i] = snap.ID
		auditEntries[i] = audit.Entry{
			TenantID: scope.TenantID, ActorType: audit.ActorSystem, ActorID: "system",
			Action: "deleteInstanceSnapshot", ResourceType: "snapshot", ResourceID: snap.ID,
			Params: map[string]any{"instance_id": snap.InstanceID, "type": snap.Type, "size_bytes": snap.SizeBytes, "reason": reason},
		}
	}
	if err := s.store.WithScopeTx(ctx, scope, func(q *sqlc.Queries, tx pgx.Tx) error {
		if tx != nil && len(removeIDs) > 1 {
			if _, err := q.LockSnapshotInstance(ctx, sqlc.LockSnapshotInstanceParams{TenantID: scope.TenantID, ID: instanceID}); err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return nil
				}
				return err
			}
			if _, err := q.LockOperationsReferencingSnapshots(ctx, sqlc.LockOperationsReferencingSnapshotsParams{
				TenantID: scope.TenantID, SnapshotIds: removeIDs,
			}); err != nil {
				return err
			}
		}
		if len(removeIDs) == 1 {
			if _, err := q.DeleteSnapshot(ctx, sqlc.DeleteSnapshotParams{TenantID: scope.TenantID, ID: removeIDs[0]}); err != nil {
				return err
			}
		} else {
			if _, err := q.DeleteSnapshotsBatch(ctx, sqlc.DeleteSnapshotsBatchParams{TenantID: scope.TenantID, Ids: removeIDs}); err != nil {
				return err
			}
		}
		if s.audit != nil {
			return s.audit.RecordBatch(ctx, q, auditEntries)
		}
		return nil
	}); err != nil {
		return collected, fmt.Errorf("delete snapshots of %s: %w", instanceID, err)
	}
	return collected, nil
}

func requireSnapshotBatchDeletionIdle(ctx context.Context, q *sqlc.Queries, tx pgx.Tx, inst sqlc.AgentInstance, locked []sqlc.Snapshot, lockedIDs []string) error {
	if inst.State == string(domain.StateArchived) && inst.ArchiveSnapshotID.Valid {
		for _, snap := range locked {
			if inst.ArchiveSnapshotID.String == snap.ID {
				return fmt.Errorf("delete snapshot %s: %w", snap.ID,
					errs.New(errs.CodeInvalidState, "the snapshot is required to restore the archived instance").
						WithDetails(map[string]any{"snapshot_id": snap.ID}))
			}
		}
	}
	rec, err := q.GetInstanceRecovery(ctx, sqlc.GetInstanceRecoveryParams{TenantID: inst.TenantID, InstanceID: inst.ID})
	if err == nil {
		for _, snap := range locked {
			if !rec.SnapshotID.Valid || rec.SnapshotID.String == snap.ID || (rec.BackupSnapshotID.Valid && rec.BackupSnapshotID.String == snap.ID) {
				return fmt.Errorf("delete snapshot %s: %w", snap.ID,
					errs.New(errs.CodeInvalidState, "the snapshot is required by an unfinished recovery").
						WithDetails(map[string]any{"snapshot_id": snap.ID}))
			}
		}
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if tx != nil {
		var pinnedSnapID string
		err := tx.QueryRow(ctx, `
SELECT source_snapshot_id
FROM snapshot_restore_grants
WHERE tenant_id = $1 AND source_snapshot_id = ANY($2::text[])
  AND consumed_at IS NULL AND cancelled_at IS NULL
ORDER BY source_snapshot_id ASC
LIMIT 1`, inst.TenantID, lockedIDs).Scan(&pinnedSnapID)
		if err == nil {
			return fmt.Errorf("delete snapshot %s: %w", pinnedSnapID,
				errs.New(errs.CodeInvalidState, "the snapshot is pinned by an active cross-instance restore grant").
					WithDetails(map[string]any{"snapshot_id": pinnedSnapID}))
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
	} else {
		for _, snap := range locked {
			grantPinned, gerr := q.SnapshotRestoreGrantReferenced(ctx, sqlc.SnapshotRestoreGrantReferencedParams{
				TenantID: snap.TenantID, SourceSnapshotID: snap.ID,
			})
			if gerr != nil {
				return gerr
			}
			if grantPinned {
				return fmt.Errorf("delete snapshot %s: %w", snap.ID,
					errs.New(errs.CodeInvalidState, "the snapshot is pinned by an active cross-instance restore grant").
						WithDetails(map[string]any{"snapshot_id": snap.ID}))
			}
		}
	}
	busy, err := q.SnapshotOperationInProgress(ctx, sqlc.SnapshotOperationInProgressParams{TenantID: inst.TenantID, InstanceID: inst.ID})
	if err != nil {
		return err
	}
	if busy {
		return fmt.Errorf("delete snapshot %s: %w", locked[0].ID,
			errs.New(errs.CodeInvalidState, "snapshots cannot be deleted while a snapshot or restore operation is in progress").
				WithDetails(map[string]any{"snapshot_id": locked[0].ID}))
	}
	return nil
}

func (s *SnapshotService) collectSnapshotObjectKeysToDelete(ctx context.Context, osScope objectstore.Scope, instanceID string, snaps []sqlc.Snapshot) ([]string, error) {
	var (
		canonical     []sqlc.Snapshot
		canonicalSegs map[string]struct{}
		other         []sqlc.Snapshot
	)
	snapshotsDir, dirErr := osScope.Key("instances", instanceID, "snapshots")
	if dirErr == nil {
		dirPrefix := snapshotsDir + "/"
		canonicalSegs = make(map[string]struct{}, len(snaps))
		for _, snap := range snaps {
			if rest, ok := strings.CutPrefix(snap.ObjectKey, dirPrefix); ok && rest != "" && !strings.Contains(rest, "/") {
				canonical = append(canonical, snap)
				canonicalSegs[rest] = struct{}{}
				continue
			}
			other = append(other, snap)
		}
	} else {
		other = snaps
	}

	var keys []string
	if len(canonical) > 1 {
		objs, err := s.objects.List(ctx, osScope, snapshotsDir)
		if err != nil {
			return nil, err
		}
		dirPrefix := snapshotsDir + "/"
		for _, o := range objs {
			rest, ok := strings.CutPrefix(o.Key, dirPrefix)
			if !ok {
				continue
			}
			seg, _, _ := strings.Cut(rest, "/")
			if _, match := canonicalSegs[seg]; match {
				keys = append(keys, o.Key)
			}
		}
	} else if len(canonical) == 1 {
		other = append(other, canonical[0])
	}

	for _, snap := range other {
		objs, err := s.objects.List(ctx, osScope, snap.ObjectKey)
		if err != nil {
			return nil, err
		}
		for _, o := range objs {
			keys = append(keys, o.Key)
		}
	}
	return keys, nil
}

func (s *SnapshotService) collectUnregisteredPackKeysBatch(ctx context.Context, osScope objectstore.Scope, scope store.Scope, instanceID string, v2Snaps []sqlc.Snapshot) ([]string, error) {
	packsDir, err := osScope.Key("instances", instanceID, "packs")
	if err != nil {
		return nil, err
	}
	dirPrefix := packsDir + "/"
	var objs []objectstore.ObjectInfo
	if len(v2Snaps) == 1 {
		if lister, ok := s.objects.(keyPrefixLister); ok {
			packPrefix, err := osScope.Key("instances", instanceID, "packs", v2Snaps[0].ID+"-")
			if err != nil {
				return nil, err
			}
			objs, err = lister.ListKeyPrefix(ctx, osScope, packPrefix)
			if err != nil {
				return nil, err
			}
		} else {
			objs, err = s.objects.List(ctx, osScope, packsDir)
			if err != nil {
				return nil, err
			}
		}
	} else {
		objs, err = s.objects.List(ctx, osScope, packsDir)
		if err != nil {
			return nil, err
		}
	}

	hasHyphenID := false
	idSet := make(map[string]struct{}, len(v2Snaps))
	for _, snap := range v2Snaps {
		idSet[snap.ID] = struct{}{}
		if strings.Contains(snap.ID, "-") {
			hasHyphenID = true
		}
	}

	var matched []objectstore.ObjectInfo
	for _, o := range objs {
		name, ok := strings.CutPrefix(o.Key, dirPrefix)
		if !ok {
			continue
		}
		if !hasHyphenID {
			prefix, _, hasDash := strings.Cut(name, "-")
			if hasDash {
				if _, match := idSet[prefix]; match {
					matched = append(matched, o)
				}
			}
			continue
		}
		for _, snap := range v2Snaps {
			if strings.HasPrefix(name, snap.ID+"-") {
				matched = append(matched, o)
				break
			}
		}
	}
	if len(matched) == 0 {
		return nil, nil
	}

	registered := make(map[string]bool)
	if err := s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		packs, err := q.ListInstanceSnapshotPacks(ctx, sqlc.ListInstanceSnapshotPacksParams{
			TenantID: scope.TenantID, InstanceID: instanceID,
		})
		for _, p := range packs {
			registered[p.ID] = true
		}
		return err
	}); err != nil {
		return nil, err
	}

	var keys []string
	for _, o := range matched {
		name := strings.TrimPrefix(o.Key, dirPrefix)
		packID := strings.TrimSuffix(name, ".pack")
		if !registered[name] && !registered[packID] {
			keys = append(keys, o.Key)
		}
	}
	return keys, nil
}

func (s *SnapshotService) remove(ctx context.Context, scope store.Scope, snap sqlc.Snapshot, entry audit.Entry) error {
	if snap.ObjectKey != "" {
		if s.objects == nil {
			return errs.New(errs.CodeUnavailable, "object storage is not configured")
		}
		os, err := objectstore.TenantScope(snap.TenantID)
		if err != nil {
			return err
		}
		objs, err := s.objects.List(ctx, os, snap.ObjectKey)
		if err != nil {
			return errs.Wrap(errs.CodeUnavailable, "could not delete the snapshot from object storage; try again", err)
		}
		keys := make([]string, len(objs))
		for i, o := range objs {
			keys[i] = o.Key
		}
		if err := deleteObjectsBatch(ctx, s.objects, os, keys); err != nil {
			return errs.Wrap(errs.CodeUnavailable, "could not delete the snapshot from object storage; try again", err)
		}
		if snap.FormatVersion == snapshot.FormatV2 {
			if err := s.deleteUnregisteredPacks(ctx, os, scope, snap); err != nil {
				return errs.Wrap(errs.CodeUnavailable, "could not delete the snapshot from object storage; try again", err)
			}
		}
	}
	if snap.FormatVersion == snapshot.FormatV2 {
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
		if _, err := q.DeleteSnapshot(ctx, sqlc.DeleteSnapshotParams{TenantID: snap.TenantID, ID: snap.ID}); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, entry)
	})
	if err != nil {
		return fmt.Errorf("delete snapshot %s: %w", snap.ID, err)
	}
	return nil
}

func (s *SnapshotService) deleteUnregisteredPacks(ctx context.Context, os objectstore.Scope, scope store.Scope, snap sqlc.Snapshot) error {
	packsDir, err := os.Key("instances", snap.InstanceID, "packs")
	if err != nil {
		return err
	}
	var objs []objectstore.ObjectInfo
	if lister, ok := s.objects.(keyPrefixLister); ok {
		packPrefix, err := os.Key("instances", snap.InstanceID, "packs", snap.ID+"-")
		if err != nil {
			return err
		}
		objs, err = lister.ListKeyPrefix(ctx, os, packPrefix)
		if err != nil {
			return err
		}
	} else {
		objs, err = s.objects.List(ctx, os, packsDir)
		if err != nil {
			return err
		}
	}
	dirPrefix := packsDir + "/"
	namePrefix := snap.ID + "-"
	var matched []objectstore.ObjectInfo
	for _, o := range objs {
		if !strings.HasPrefix(o.Key, dirPrefix) {
			continue
		}
		name := strings.TrimPrefix(o.Key, dirPrefix)
		if strings.HasPrefix(name, namePrefix) {
			matched = append(matched, o)
		}
	}
	if len(matched) == 0 {
		return nil
	}
	registered := map[string]bool{}
	err = s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		packs, err := q.ListInstanceSnapshotPacks(ctx, sqlc.ListInstanceSnapshotPacksParams{TenantID: snap.TenantID, InstanceID: snap.InstanceID})
		for _, p := range packs {
			registered[p.ID] = true
		}
		return err
	})
	if err != nil {
		return err
	}
	var keys []string
	for _, o := range matched {
		name := strings.TrimPrefix(o.Key, dirPrefix)
		packID := strings.TrimSuffix(name, ".pack")
		if !registered[name] && !registered[packID] {
			keys = append(keys, o.Key)
		}
	}
	return deleteObjectsBatch(ctx, s.objects, os, keys)
}

func requireSnapshotDeletionIdle(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, snap sqlc.Snapshot) error {
	if inst.State == string(domain.StateArchived) && inst.ArchiveSnapshotID.Valid && inst.ArchiveSnapshotID.String == snap.ID {
		return errs.New(errs.CodeInvalidState, "the snapshot is required to restore the archived instance").
			WithDetails(map[string]any{"snapshot_id": snap.ID})
	}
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
	grantPinned, err := q.SnapshotRestoreGrantReferenced(ctx, sqlc.SnapshotRestoreGrantReferencedParams{
		TenantID: snap.TenantID, SourceSnapshotID: snap.ID,
	})
	if err != nil {
		return err
	}
	if grantPinned {
		return errs.New(errs.CodeInvalidState, "the snapshot is pinned by an active cross-instance restore grant").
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

func (s *SnapshotService) CollectInstancePacks(ctx context.Context, tenantID, instanceID string) error {
	err := s.collectPacks(ctx, store.Scope{TenantID: tenantID}, instanceID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		var e *errs.Error
		if errors.As(err, &e) {
			return err
		}
		return errs.Wrap(errs.CodeUnavailable, "could not collect snapshot packs; try again", err)
	}
	return nil
}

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
		grantPinned, err := q.InstanceSnapshotRestoreGrantReferenced(ctx, sqlc.InstanceSnapshotRestoreGrantReferencedParams{
			TenantID: scope.TenantID, SourceInstanceID: instanceID,
		})
		if err != nil {
			return err
		}
		if grantPinned {
			return errors.New("a cross-instance restore grant is pinning snapshots of this instance; retry pack collection after it completes")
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
	keys := make([]string, len(orphans))
	for i, p := range orphans {
		keys[i] = p.ObjectKey
	}
	failed, fatalErr := deleteObjectsBatchPartial(ctx, s.objects, os, keys)
	if fatalErr != nil {
		return fatalErr
	}
	succeededIDs := make([]string, 0, len(orphans))
	var firstErr error
	for _, p := range orphans {
		if delErr, isFailed := failed[p.ObjectKey]; isFailed {
			if firstErr == nil {
				firstErr = delErr
			}
			continue
		}
		succeededIDs = append(succeededIDs, p.ID)
	}
	if len(succeededIDs) > 0 {
		if err := s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
			return q.DeleteSnapshotPacksBatch(ctx, sqlc.DeleteSnapshotPacksBatchParams{
				TenantID: scope.TenantID,
				Ids:      succeededIDs,
			})
		}); err != nil {
			return err
		}
	}
	return firstErr
}

func (s *SnapshotService) authorizeInstanceRead(
	ctx context.Context,
	readScope store.Scope,
	tenantID, instanceID string,
	p authz.Principal,
) error {
	var inst sqlc.AgentInstance
	err := withScopeReadBatch(ctx, s.store, readScope, func(q *sqlc.Queries) error {
		i, qerr := q.GetInstanceAnyState(ctx, sqlc.GetInstanceAnyStateParams{TenantID: tenantID, ID: instanceID})
		if qerr != nil {
			return notFoundOr(qerr, "instance")
		}
		inst = i
		return nil
	})
	if err != nil {
		return err
	}
	if p.SuperAdmin || p.TenantRole == authz.TenantAdmin || p.TenantRole == "" {
		_, err = authz.CanInstance(p, "", inst.OwnerID == p.UserID)
		return err
	}
	return withScopeReadBatch(ctx, s.store, readScope, func(q *sqlc.Queries) error {
		role, qerr := q.GetProjectMemberRole(ctx, sqlc.GetProjectMemberRoleParams{
			TenantID: inst.TenantID, ProjectID: inst.ProjectID, UserID: p.UserID,
		})
		if qerr != nil && !errors.Is(qerr, pgx.ErrNoRows) {
			return qerr
		}
		_, qerr = authz.CanInstance(p, role, inst.OwnerID == p.UserID)
		return qerr
	})
}
