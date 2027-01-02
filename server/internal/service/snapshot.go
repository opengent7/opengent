package service

import (
	"context"
	"errors"
	"fmt"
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
