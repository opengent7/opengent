package service

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/objectstore"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

const (
	SnapshotManual     = "manual"
	SnapshotPreRebuild = "pre_rebuild"
)

func (s *InstanceService) EnableSnapshots() { s.snapshots = true }

func (s *InstanceService) requireSnapshots() error {
	if !s.snapshots {
		return errs.New(errs.CodeUnavailable, "snapshots require object storage and secrets.master_key to be configured")
	}
	return nil
}

func newSnapshot(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, typ, opID, userID string) (sqlc.Snapshot, error) {
	scope, err := objectstore.TenantScope(inst.TenantID)
	if err != nil {
		return sqlc.Snapshot{}, err
	}
	id := ids.New(ids.Snapshot)
	key, err := scope.Key("instances", inst.ID, "snapshots", id)
	if err != nil {
		return sqlc.Snapshot{}, err
	}
	return q.CreateSnapshot(ctx, sqlc.CreateSnapshotParams{
		ID: id, TenantID: inst.TenantID, ProjectID: inst.ProjectID, InstanceID: inst.ID, OwnerID: inst.OwnerID, Type: typ,
		ObjectKey: key, RuntimeVersionID: text(inst.RuntimeVersionID), OperationID: text(opID), CreatedBy: optText(userID),
	})
}

func checkSnapshotQuota(ctx context.Context, q *sqlc.Queries, project sqlc.Project, ownerID string) error {
	if err := q.LockTenantInstances(ctx, project.TenantID); err != nil {
		return err
	}
	limits, err := loadLimits(ctx, q, project, ownerID)
	if err != nil {
		return err
	}
	u, err := instanceUsage(ctx, q, project.TenantID, project.ID, ownerID)
	if err != nil {
		return err
	}
	err = domain.CheckSnapshotQuota(limits.tenant, limits.project, limits.member, u)
	var qe *domain.QuotaExceededError
	if errors.As(err, &qe) {
		return errs.New(errs.CodeQuotaExceeded, qe.Error()).
			WithDetails(map[string]any{"scope": qe.Scope, "quota": qe.Quota, "limit": qe.Limit})
	}
	return err
}

func (s *InstanceService) lockForAction(ctx context.Context, q *sqlc.Queries, tenantID, instanceID string, action domain.InstanceAction) (sqlc.AgentInstance, error) {
	_, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return sqlc.AgentInstance{}, err
	}
	inst, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: tenantID, ID: instanceID})
	if err != nil {
		return inst, notFoundOr(err, "instance")
	}
	admin, err := instanceAccess(ctx, q, inst, p)
	if err != nil {
		return inst, err
	}
	if domain.IsEphemeral(inst.DataClass) && domain.EphemeralDisallowsAction(action) {
		return inst, errs.New(errs.CodeEphemeralActionNotAllowed, "this action is not allowed on ephemeral instances").
			WithDetails(map[string]any{"action": string(action), "data_class": inst.DataClass})
	}
	if err := domain.CheckAction(domain.InstanceState(inst.State), action, admin); err != nil {
		return inst, stateErr(err, inst.State)
	}
	return inst, nil
}

func (s *InstanceService) Snapshot(ctx context.Context, instanceID, idempotencyKey string) (*InstanceOp, error) {
	if err := validIdempotencyKey(idempotencyKey); err != nil {
		return nil, err
	}
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	fingerprint := idempotencyFingerprint(struct {
		InstanceID string
		Action     domain.InstanceAction
	}{instanceID, domain.ActionSnapshot})
	var out *InstanceOp
	err = s.store.WithScopeTx(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if out, err = s.replay(ctx, q, sc.TenantID, p.UserID, idempotencyKey, fingerprint); out != nil || err != nil {
			if err != nil {
				return err
			}
			return s.auditReplay(ctx, q, "snapshotInstance", out)
		}
		inst, err := s.lockForAction(ctx, q, sc.TenantID, instanceID, domain.ActionSnapshot)
		if err != nil {
			return err
		}
		if err := s.requireSnapshots(); err != nil {
			return err
		}
		placed, err := instancePlaced(ctx, q, inst)
		if err != nil {
			return err
		}
		if !placed {
			return errs.New(errs.CodeInvalidState, "the instance has no node or sandbox holding its data").
				WithDetails(map[string]any{"state": inst.State})
		}
		project, err := q.GetProject(ctx, sqlc.GetProjectParams{TenantID: inst.TenantID, ID: inst.ProjectID})
		if err != nil {
			return err
		}
		if err := checkSnapshotQuota(ctx, q, project, inst.OwnerID); err != nil {
			return err
		}
		resume := inst.State
		op, inst, err := lifecycle.Begin(ctx, q, tx, s.queue, inst, lifecycle.OpSnapshot, domain.StateSnapshotting,
			lifecycle.Actor{UserID: p.UserID}, idempotencyKey)
		if err != nil {
			return err
		}
		snap, err := newSnapshot(ctx, q, inst, SnapshotManual, op.ID, p.UserID)
		if err != nil {
			return err
		}
		if op, err = q.SetOperationSnapshotParams(ctx, sqlc.SetOperationSnapshotParamsParams{
			TenantID: op.TenantID, ID: op.ID, SnapshotID: text(snap.ID), ResumeState: resume,
		}); err != nil {
			return err
		}
		if err := s.bindIdempotency(ctx, q, op, fingerprint); err != nil {
			return err
		}
		out = &InstanceOp{Instance: newInstanceView(inst), Operation: newOperationView(op)}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "snapshotInstance", ResourceType: "instance", ResourceID: inst.ID,
			Params: map[string]any{"operation_id": op.ID, "snapshot_id": snap.ID},
		})
	})
	if err != nil {
		return nil, fmt.Errorf("snapshot instance %s: %w", instanceID, instanceErr(err))
	}
	return out, nil
}

const reasonDataNotProtected = "data_not_protected"

type RebuildInput struct {
	SnapshotID                       string
	TargetID                         string
	RuntimeVersionID                 string
	SkipSnapshot                     bool
	IdempotencyKey                   string
	ConfirmSnapshotFallback          bool `json:",omitempty"`
	AbandonFailedMigrationActivation bool `json:",omitempty"`
}

func (s *InstanceService) Rebuild(ctx context.Context, instanceID string, in RebuildInput) (*InstanceOp, error) {
	if err := validIdempotencyKey(in.IdempotencyKey); err != nil {
		return nil, err
	}
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	fingerprint := idempotencyFingerprint(struct {
		InstanceID string
		Action     domain.InstanceAction
		Input      RebuildInput
	}{instanceID, domain.ActionRebuild, RebuildInput{
		SnapshotID: in.SnapshotID, TargetID: in.TargetID, RuntimeVersionID: in.RuntimeVersionID, SkipSnapshot: in.SkipSnapshot,
		ConfirmSnapshotFallback: in.ConfirmSnapshotFallback, AbandonFailedMigrationActivation: in.AbandonFailedMigrationActivation,
	}})
	var out *InstanceOp
	err = s.store.WithScopeTx(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if out, err = s.replay(ctx, q, sc.TenantID, p.UserID, in.IdempotencyKey, fingerprint); out != nil || err != nil {
			if err != nil {
				return err
			}
			return s.auditReplay(ctx, q, "rebuildInstance", out)
		}
		inst, err := s.lockForAction(ctx, q, sc.TenantID, instanceID, domain.ActionRebuild)
		if err != nil {
			return err
		}
		if inst.ActiveMigrationID.Valid && inst.ActiveMigrationID.String != "" {
			if !in.AbandonFailedMigrationActivation {
				return errs.New(errs.CodeConflict, "ACTIVE_MIGRATION_REQUIRES_ABANDON_FLAG")
			}
			mig, merr := q.LockInstanceTargetMigration(ctx, sqlc.LockInstanceTargetMigrationParams{
				TenantID: inst.TenantID,
				ID:       inst.ActiveMigrationID.String,
			})
			if merr != nil {
				return merr
			}
			if domain.MigrationPhase(mig.Phase) != domain.MigrationPhaseActivationFailed {
				return errs.New(errs.CodeConflict, "MIGRATION_NOT_IN_ACTIVATION_FAILED")
			}
			if _, uerr := tx.Exec(ctx, `
				UPDATE agent_instances
				SET active_migration_id = NULL, updated_at = now()
				WHERE tenant_id = $1 AND id = $2`, inst.TenantID, inst.ID); uerr != nil {
				return uerr
			}
			inst.ActiveMigrationID = pgtype.Text{}
			if _, uerr := q.UpdateInstanceTargetMigrationPhase(ctx, sqlc.UpdateInstanceTargetMigrationPhaseParams{
				TenantID:         inst.TenantID,
				ID:               mig.ID,
				Phase:            string(domain.MigrationPhaseAbandonedToRebuild),
				LastErrorCode:    "ABANDONED_TO_REBUILD",
				LastErrorMessage: "abandoned via rebuild",
				CompletedAt:      ts(s.clock.Now()),
			}); uerr != nil {
				return uerr
			}
			if aerr := s.audit.Record(ctx, q, audit.Entry{
				Action:       "abandonInstanceMigrationActivation",
				ResourceType: "instance",
				ResourceID:   inst.ID,
				Params: map[string]any{
					"migration_id": mig.ID,
					"operation_id": mig.OperationID,
				},
			}); aerr != nil {
				return aerr
			}
		} else if in.AbandonFailedMigrationActivation {
			return errs.New(errs.CodeInvalidState, "NO_FAILED_MIGRATION_TO_ABANDON")
		}
		if err := s.requireSnapshots(); err != nil {
			return err
		}
		project, err := q.GetProject(ctx, sqlc.GetProjectParams{TenantID: inst.TenantID, ID: inst.ProjectID})
		if err != nil {
			return err
		}
		if err := projectActive(project); err != nil {
			return err
		}
		var targetID pgtype.Text
		if in.TargetID != "" {
			if targetID, err = s.rebuildTarget(ctx, q, inst, in.TargetID); err != nil {
				return err
			}
		}
		placed, err := instancePlaced(ctx, q, inst)
		if err != nil {
			return err
		}
		takeSnapshot := !in.SkipSnapshot && placed && inst.State != string(domain.StateUnavailable)
		recovery, recoveryErr := q.GetInstanceRecovery(ctx, sqlc.GetInstanceRecoveryParams{TenantID: inst.TenantID, InstanceID: inst.ID})
		if recoveryErr != nil && !errors.Is(recoveryErr, pgx.ErrNoRows) {
			return recoveryErr
		}
		if in.RuntimeVersionID != "" && recoveryErr != nil {
			return errs.New(errs.CodeInvalidState, "changing the recovery runtime requires an unfinished protected recovery")
		}
		if recoveryErr != nil && in.SkipSnapshot && placed && inst.State != string(domain.StateUnavailable) {
			return errs.New(errs.CodeInvalidState, "rebuilding an instance with existing data requires a pre-rebuild snapshot").
				WithDetails(map[string]any{"reason": reasonDataNotProtected})
		}
		var restore pgtype.Text
		if recoveryErr == nil {
			if !recovery.SnapshotID.Valid {
				return errs.New(errs.CodeInvalidState, "the unfinished recovery has lost its source; preserve the existing volumes and repair the recovery reference")
			}
			if in.SnapshotID != "" && in.SnapshotID != recovery.SnapshotID.String {
				return errs.New(errs.CodeInvalidState, "an unfinished recovery must use its original snapshot").
					WithDetails(map[string]any{"snapshot_id": recovery.SnapshotID.String})
			}
			takeSnapshot = false
			restore = recovery.SnapshotID
		}
		switch {
		case restore.Valid:
			snap, err := q.GetSnapshot(ctx, sqlc.GetSnapshotParams{TenantID: inst.TenantID, InstanceID: inst.ID, ID: restore.String})
			if err != nil {
				return err
			}
			if snap.Status != SnapshotAvailable {
				return errs.New(errs.CodeInvalidState, "the original recovery snapshot is not available")
			}
		case in.SnapshotID != "":
			snap, err := q.GetSnapshot(ctx, sqlc.GetSnapshotParams{TenantID: inst.TenantID, InstanceID: inst.ID, ID: in.SnapshotID})
			if err != nil {
				return notFoundOr(err, "snapshot")
			}
			if snap.Status != SnapshotAvailable {
				return errs.New(errs.CodeInvalidState, "the snapshot is not available").
					WithDetails(map[string]any{"snapshot_id": snap.ID, "status": snap.Status})
			}
			restore = text(snap.ID)
		case !takeSnapshot:
			snap, err := q.LatestAvailableSnapshot(ctx, sqlc.LatestAvailableSnapshotParams{TenantID: inst.TenantID, InstanceID: inst.ID})
			if errors.Is(err, pgx.ErrNoRows) {
				return errs.New(errs.CodeInvalidState, "the instance has no available snapshot to rebuild from").
					WithDetails(map[string]any{"state": inst.State, "reason": reasonDataNotProtected})
			}
			if err != nil {
				return err
			}
			restore = text(snap.ID)
		}
		if takeSnapshot {
			if err := checkSnapshotQuota(ctx, q, project, inst.OwnerID); err != nil {
				return err
			}
		}
		if !domain.InstanceState(inst.State).CountsAsRunning() {
			class := domain.InstanceClass{CPUMillis: inst.CpuMillis, MemoryBytes: inst.MemoryBytes, DiskBytes: inst.DiskBytes}
			if err := s.checkQuota(ctx, tx, q, project, inst.OwnerID, class, false); err != nil {
				return err
			}
		}
		previousRuntime := inst.RuntimeVersionID
		if in.RuntimeVersionID != "" {
			rv, err := q.GetRuntimeVersion(ctx, in.RuntimeVersionID)
			if errors.Is(err, pgx.ErrNoRows) || (err == nil && rv.ID != in.RuntimeVersionID) {
				return errs.NotFound("runtime version")
			}
			if err != nil {
				return err
			}
			if rv.Status != domain.RuntimePublished {
				return errs.New(errs.CodeInvalidState, "the recovery runtime version must be published")
			}
			image := rv.ImageRef
			var build domain.ImageBuildCandidate
			if inst.CustomImageID.Valid {
				img, err := q.GetCustomImage(ctx, sqlc.GetCustomImageParams{TenantID: inst.TenantID, ID: inst.CustomImageID.String})
				if err != nil {
					return err
				}
				instForBuild := inst
				if targetID.Valid {
					instForBuild.TargetID = targetID
				}
				instForBuild.NodeID = pgtype.Text{}
				b, platform, ok, err := lifecycle.ImageBuildFor(ctx, q, instForBuild, img, rv.ID)
				if err != nil {
					return err
				}
				if !ok {
					return imageNotReady(ctx, q, img, rv.ID, platform)
				}
				if err := lockRecoveryImageBuild(ctx, q, inst.ProjectID, img, b); err != nil {
					return err
				}
				image, build = b.ImageRef, b
			}
			inst, err = q.SetInstanceRecoveryRuntime(ctx, sqlc.SetInstanceRecoveryRuntimeParams{
				TenantID: inst.TenantID, ID: inst.ID, RuntimeVersionID: rv.ID, Image: image,
			})
			if err != nil {
				return err
			}
			if build.BuildID != "" {
				if inst, err = q.SetInstanceImage(ctx, sqlc.SetInstanceImageParams{
					TenantID: inst.TenantID, ID: inst.ID, RuntimeVersionID: rv.ID, Image: image,
					CustomImageID: inst.CustomImageID, CustomImageBuildID: text(build.BuildID),
				}); err != nil {
					return err
				}
			}
		}
		if err := q.SetInstanceDesiredState(ctx, sqlc.SetInstanceDesiredStateParams{TenantID: inst.TenantID, ID: inst.ID, DesiredState: "running"}); err != nil {
			return err
		}
		resume := inst.State
		op, inst, err := lifecycle.Begin(ctx, q, tx, s.queue, inst, lifecycle.OpRebuild, domain.StateRebuilding,
			lifecycle.Actor{UserID: p.UserID}, in.IdempotencyKey)
		if err != nil {
			return err
		}
		var pre pgtype.Text
		if takeSnapshot {
			snap, err := newSnapshot(ctx, q, inst, SnapshotPreRebuild, op.ID, p.UserID)
			if err != nil {
				return err
			}
			pre = text(snap.ID)
		}
		if op, err = q.SetOperationSnapshotParams(ctx, sqlc.SetOperationSnapshotParamsParams{
			TenantID: op.TenantID, ID: op.ID, SnapshotID: pre, RestoreSnapshotID: restore, ResumeState: resume,
			RebuildTargetID: targetID,
		}); err != nil {
			return err
		}
		fallbackAllowed, err := rebuildFallbackAllowed(ctx, q, inst.TenantID, in.ConfirmSnapshotFallback)
		if err != nil {
			return err
		}
		if !fallbackAllowed {
			if err := q.SetOperationRebuildFallbackAllowed(ctx, sqlc.SetOperationRebuildFallbackAllowedParams{
				TenantID: op.TenantID, ID: op.ID, Allowed: false,
			}); err != nil {
				return err
			}
			op.RebuildFallbackAllowed = false
		}
		if !takeSnapshot {
			if err := lifecycle.PinRecovery(ctx, q, inst, restore.String, pgtype.Text{}); err != nil {
				return err
			}
		}
		if err := s.bindIdempotency(ctx, q, op, fingerprint); err != nil {
			return err
		}
		out = &InstanceOp{Instance: newInstanceView(inst), Operation: newOperationView(op)}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "rebuildInstance", ResourceType: "instance", ResourceID: inst.ID,
			Params: map[string]any{
				"operation_id": op.ID, "snapshot_id": pre.String, "restore_snapshot_id": restore.String,
				"target_id": in.TargetID, "skip_snapshot": in.SkipSnapshot, "from_state": resume,
				"from_runtime_version_id": previousRuntime, "runtime_version_id": inst.RuntimeVersionID,
				"confirm_snapshot_fallback": in.ConfirmSnapshotFallback, "snapshot_fallback_allowed": fallbackAllowed,
			},
		})
	})
	if err != nil {
		return nil, fmt.Errorf("rebuild instance %s: %w", instanceID, instanceErr(err))
	}
	return out, nil
}

func rebuildFallbackAllowed(ctx context.Context, q *sqlc.Queries, tenantID string, confirmed bool) (bool, error) {
	raw, err := q.GetTenantSecurityPolicy(ctx, tenantID)
	if err != nil {
		return false, err
	}
	policy, err := domain.ParseSecurityPolicy(raw)
	if err != nil {
		return false, err
	}
	return policy.SnapshotFallbackAllowed(confirmed), nil
}

func (s *InstanceService) rebuildTarget(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, targetID string) (pgtype.Text, error) {
	targets, err := q.ListVisibleTargets(ctx, sqlc.ListVisibleTargetsParams{
		TenantID: inst.TenantID, ProjectIds: []string{inst.ProjectID}, TargetID: text(targetID),
	})
	if err != nil {
		return pgtype.Text{}, err
	}
	if len(targets) == 0 {
		return pgtype.Text{}, errs.NotFound("target")
	}
	class, err := q.GetInstanceClassByKey(ctx, sqlc.GetInstanceClassByKeyParams{TenantID: inst.TenantID, Key: inst.InstanceClass})
	if errors.Is(err, pgx.ErrNoRows) {
		return pgtype.Text{}, invalidArgument("target_id", errors.New("the instance class was deleted; the instance can only be rebuilt on its current target"))
	}
	if err != nil {
		return pgtype.Text{}, err
	}
	if !domain.TargetTypeAllowed(class.AllowedTargetTypes, targets[0].Type) {
		return pgtype.Text{}, invalidArgument("target_id", domain.ErrTargetTypeNotAllowed)
	}
	pending, _ := domain.ParsePendingImage(inst.PendingImage)
	usesCustomImage := inst.CustomImageID.Valid
	if pending != nil {
		usesCustomImage = pending.CustomImageID != nil && *pending.CustomImageID != ""
	}
	if usesCustomImage {
		ok, err := s.targetRunsCustomImages(ctx, q, inst.TenantID, targetID, targets[0].Type)
		if err != nil {
			return pgtype.Text{}, err
		}
		if !ok {
			return pgtype.Text{}, errCustomImageUnsupported("target_id")
		}
	}
	return text(targetID), nil
}

type SnapshotPresigner interface {
	PresignPutFor(ctx context.Context, scope objectstore.Scope, key string, ttl time.Duration) (*url.URL, error)
	PresignGetFor(ctx context.Context, scope objectstore.Scope, key string, ttl time.Duration) (*url.URL, error)
	List(ctx context.Context, scope objectstore.Scope, prefix string) ([]objectstore.ObjectInfo, error)
	Delete(ctx context.Context, scope objectstore.Scope, key string) error
}

type SnapshotStorage struct {
	objects SnapshotPresigner
	box     *secret.Box
}

func NewSnapshotStorage(objects SnapshotPresigner, box *secret.Box) *SnapshotStorage {
	return &SnapshotStorage{objects: objects, box: box}
}

func SegmentKey(objectKey string, i int) string { return fmt.Sprintf("%s/%05d", objectKey, i) }

func (s *SnapshotStorage) urls(ctx context.Context, tenantID, objectKey string, count int, ttl time.Duration,
	sign func(context.Context, objectstore.Scope, string, time.Duration) (*url.URL, error),
) ([]string, error) {
	scope, err := objectstore.TenantScope(tenantID)
	if err != nil {
		return nil, err
	}
	out := make([]string, count)
	for i := range count {
		u, err := sign(ctx, scope, SegmentKey(objectKey, i), ttl)
		if err != nil {
			return nil, err
		}
		out[i] = u.String()
	}
	return out, nil
}

func (s *SnapshotStorage) UploadURLs(ctx context.Context, tenantID, objectKey string, count int, ttl time.Duration) ([]string, error) {
	return s.urls(ctx, tenantID, objectKey, count, ttl, s.objects.PresignPutFor)
}

func (s *SnapshotStorage) DownloadURLs(ctx context.Context, tenantID, objectKey string, count int, ttl time.Duration) ([]string, error) {
	return s.urls(ctx, tenantID, objectKey, count, ttl, s.objects.PresignGetFor)
}

func (s *SnapshotStorage) PresignKeys(ctx context.Context, tenantID string, keys []string, put bool, ttl time.Duration) ([]string, error) {
	scope, err := objectstore.TenantScope(tenantID)
	if err != nil {
		return nil, err
	}
	sign := s.objects.PresignGetFor
	if put {
		sign = s.objects.PresignPutFor
	}
	out := make([]string, len(keys))
	for i, k := range keys {
		u, err := sign(ctx, scope, k, ttl)
		if err != nil {
			return nil, err
		}
		out[i] = u.String()
	}
	return out, nil
}

func (s *SnapshotStorage) DeleteKeys(ctx context.Context, tenantID string, keys []string) error {
	scope, err := objectstore.TenantScope(tenantID)
	if err != nil {
		return err
	}
	return deleteObjectsBatch(ctx, s.objects, scope, keys)
}

func (s *SnapshotStorage) ListKeys(ctx context.Context, tenantID, prefix string) ([]string, error) {
	scope, err := objectstore.TenantScope(tenantID)
	if err != nil {
		return nil, err
	}
	objs, err := s.objects.List(ctx, scope, prefix)
	if err != nil {
		return nil, err
	}
	out := make([]string, len(objs))
	for i, o := range objs {
		out[i] = o.Key
	}
	return out, nil
}

func (s *SnapshotStorage) ListKeyPrefix(ctx context.Context, tenantID, keyPrefix string) ([]string, error) {
	scope, err := objectstore.TenantScope(tenantID)
	if err != nil {
		return nil, err
	}
	var objs []objectstore.ObjectInfo
	if lister, ok := s.objects.(keyPrefixLister); ok {
		objs, err = lister.ListKeyPrefix(ctx, scope, keyPrefix)
	} else {
		dirPrefix := keyPrefix
		if idx := strings.LastIndex(keyPrefix, "/"); idx > 0 {
			dirPrefix = keyPrefix[:idx]
		}
		objs, err = s.objects.List(ctx, scope, dirPrefix)
	}
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(objs))
	for _, o := range objs {
		if strings.HasPrefix(o.Key, keyPrefix) {
			out = append(out, o.Key)
		}
	}
	return out, nil
}

func snapshotKeyPurpose(tenantID, snapshotID string) string {
	return "snapshot:" + tenantID + ":" + snapshotID
}

func (s *SnapshotStorage) WrapKey(tenantID, snapshotID string, key []byte) ([]byte, error) {
	return s.box.Seal(key, snapshotKeyPurpose(tenantID, snapshotID))
}

func (s *SnapshotStorage) UnwrapKey(tenantID, snapshotID string, wrapped []byte) ([]byte, error) {
	return s.box.Open(wrapped, snapshotKeyPurpose(tenantID, snapshotID))
}

func instancePlaced(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance) (bool, error) {
	if inst.NodeID.Valid {
		return true, nil
	}
	if !inst.TargetID.Valid {
		return false, nil
	}
	typ, err := q.GetTargetType(ctx, sqlc.GetTargetTypeParams{TenantID: inst.TenantID, ID: inst.TargetID.String})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return typ == "sandbox", nil
}

type RestoreInput struct {
	TargetID       string
	IdempotencyKey string
}

func (s *InstanceService) Restore(ctx context.Context, instanceID string, in RestoreInput) (*InstanceOp, error) {
	if err := validIdempotencyKey(in.IdempotencyKey); err != nil {
		return nil, err
	}
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	fingerprint := idempotencyFingerprint(struct {
		InstanceID string
		Action     domain.InstanceAction
		TargetID   string
	}{instanceID, domain.ActionRestore, in.TargetID})
	var out *InstanceOp
	err = s.store.WithScopeTx(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if out, err = s.replay(ctx, q, sc.TenantID, p.UserID, in.IdempotencyKey, fingerprint); out != nil || err != nil {
			if err != nil {
				return err
			}
			return s.auditReplay(ctx, q, "restoreInstance", out)
		}
		inst, err := s.lockForAction(ctx, q, sc.TenantID, instanceID, domain.ActionRestore)
		if err != nil {
			return err
		}
		if err := s.requireSnapshots(); err != nil {
			return err
		}
		project, err := q.GetProject(ctx, sqlc.GetProjectParams{TenantID: inst.TenantID, ID: inst.ProjectID})
		if err != nil {
			return err
		}
		if err := projectActive(project); err != nil {
			return err
		}
		var targetID pgtype.Text
		if in.TargetID != "" {
			if targetID, err = s.rebuildTarget(ctx, q, inst, in.TargetID); err != nil {
				return err
			}
		}
		if !inst.ArchiveSnapshotID.Valid {
			return errs.New(errs.CodeInvalidState, "the archived instance has no reclaim snapshot").WithDetails(map[string]any{"state": inst.State})
		}
		snap, err := q.GetSnapshot(ctx, sqlc.GetSnapshotParams{TenantID: inst.TenantID, InstanceID: inst.ID, ID: inst.ArchiveSnapshotID.String})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if errors.Is(err, pgx.ErrNoRows) || snap.Status != SnapshotAvailable {
			return errs.New(errs.CodeInvalidState, "the reclaim snapshot is not available").
				WithDetails(map[string]any{"snapshot_id": inst.ArchiveSnapshotID.String})
		}
		class := domain.InstanceClass{CPUMillis: inst.CpuMillis, MemoryBytes: inst.MemoryBytes, DiskBytes: inst.DiskBytes}
		if err := s.checkQuota(ctx, tx, q, project, inst.OwnerID, class, true); err != nil {
			return err
		}
		if err := q.SetInstanceDesiredState(ctx, sqlc.SetInstanceDesiredStateParams{TenantID: inst.TenantID, ID: inst.ID, DesiredState: "running"}); err != nil {
			return err
		}
		if err := lifecycle.PinRecovery(ctx, q, inst, snap.ID, pgtype.Text{}); err != nil {
			return err
		}
		if err := q.ClearInstanceArchive(ctx, sqlc.ClearInstanceArchiveParams{TenantID: inst.TenantID, ID: inst.ID}); err != nil {
			return err
		}
		refreshImage := inst.CustomImageID.Valid && len(inst.PendingImage) == 0
		if refreshImage && inst.LastRuntimeRolloutID != "" {
			owned, err := q.RolloutOwnsImageChange(ctx, sqlc.RolloutOwnsImageChangeParams{TenantID: inst.TenantID, InstanceID: inst.ID})
			if err != nil {
				return err
			}
			refreshImage = !owned
		}
		if refreshImage {
			if inst, err = q.SetPendingImage(ctx, sqlc.SetPendingImageParams{
				TenantID: inst.TenantID, ID: inst.ID, PendingImage: domain.MarshalPendingImage(inst.CustomImageID.String),
			}); err != nil {
				return err
			}
		}
		op, inst, err := lifecycle.Begin(ctx, q, tx, s.queue, inst, lifecycle.OpRestore, domain.StateProvisioning,
			lifecycle.Actor{UserID: p.UserID}, in.IdempotencyKey)
		if err != nil {
			return err
		}
		if op, err = q.SetOperationSnapshotParams(ctx, sqlc.SetOperationSnapshotParamsParams{
			TenantID: op.TenantID, ID: op.ID, RestoreSnapshotID: text(snap.ID), ResumeState: string(domain.StateArchived),
			RebuildTargetID: targetID,
		}); err != nil {
			return err
		}
		if err := s.bindIdempotency(ctx, q, op, fingerprint); err != nil {
			return err
		}
		inst.ArchiveSnapshotID, inst.ArchiveExpiresAt = pgtype.Text{}, pgtype.Timestamptz{}
		out = &InstanceOp{Instance: newInstanceView(inst), Operation: newOperationView(op)}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "restoreInstance", ResourceType: "instance", ResourceID: inst.ID,
			Params: map[string]any{"operation_id": op.ID, "snapshot_id": snap.ID, "target_id": in.TargetID},
		})
	})
	if err != nil {
		return nil, fmt.Errorf("restore instance %s: %w", instanceID, instanceErr(err))
	}
	return out, nil
}
