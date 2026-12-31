package lifecycle

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

var (
	ErrMigrationSourceCaptureUnsupported    = errors.New("MIGRATION_SOURCE_CAPTURE_UNSUPPORTED")
	ErrMigrationCandidateRestoreUnsupported = errors.New("MIGRATION_CANDIDATE_RESTORE_UNSUPPORTED")
	ErrMigrationSourceSealUnsupported       = errors.New("MIGRATION_SOURCE_SEAL_UNSUPPORTED")
	ErrMigrationOfflineParkProofUnsupported = errors.New("MIGRATION_OFFLINE_PARK_PROOF_UNSUPPORTED")
	ErrMigrationNodeActivationUnsupported   = errors.New("MIGRATION_NODE_ACTIVATION_UNSUPPORTED")
	ErrMigrationDriverHandleUnsupported     = errors.New("MIGRATION_DRIVER_HANDLE_UNSUPPORTED")
)

type MigrationRestoreProof struct {
	RestoreJobID   string
	SnapshotID     string
	PlacementID    string
	NodeLeaseID    string
	DataGeneration int32
	ProviderHandle string
}

type MigrationSourceCapturer interface {
	CaptureSourceSnapshot(ctx context.Context, mig sqlc.InstanceTargetMigration) (MigrationCaptureResult, error)
}

type MigrationCandidateRestorer interface {
	RestoreCandidateSnapshot(ctx context.Context, mig sqlc.InstanceTargetMigration, snapshotID string) (MigrationRestoreProof, error)
}

type MigrationSandboxSealer interface {
	VerifySandboxSourceSeal(ctx context.Context, mig sqlc.InstanceTargetMigration, srcPlm sqlc.SandboxInstancePlacement) (MigrationVerifyResult, error)
}

type MigrationOfflineParkObserver interface {
	ObserveOfflineParkWatermark(ctx context.Context, mig sqlc.InstanceTargetMigration) (domain.CleanBootWatermark, error)
}

type MigrationNodeControl interface {
	SyncNodeMigrationLease(ctx context.Context, nodeID string, lease sqlc.NodeMigrationLease, revoke bool) error
	VerifyNodeSourceVolumeSeal(ctx context.Context, nodeID string, mig sqlc.InstanceTargetMigration, lease sqlc.NodeMigrationLease) (MigrationVerifyResult, error)
	ReleaseNodeSourceVolumeSeal(ctx context.Context, nodeID string, mig sqlc.InstanceTargetMigration, lease sqlc.NodeMigrationLease) error
	ActivateNodeCandidate(ctx context.Context, nodeID string, mig sqlc.InstanceTargetMigration, lease sqlc.NodeMigrationLease) error
	ParkNodeCandidateOffline(ctx context.Context, nodeID string, mig sqlc.InstanceTargetMigration, lease sqlc.NodeMigrationLease) (domain.CleanBootWatermark, error)
	CleanupNodeCandidate(ctx context.Context, nodeID string, mig sqlc.InstanceTargetMigration, lease sqlc.NodeMigrationLease) error
}

type TunnelMigrationNodeControl struct {
	c            *Controller
	pollInterval time.Duration
	pollTimeout  time.Duration
}

func NewTunnelMigrationNodeControl(c *Controller) *TunnelMigrationNodeControl {
	return &TunnelMigrationNodeControl{
		c:            c,
		pollInterval: 100 * time.Millisecond,
		pollTimeout:  15 * time.Second,
	}
}

var _ MigrationNodeControl = (*TunnelMigrationNodeControl)(nil)

func migrationLeaseRoleToProto(role string) tunnelv1.MigrationLeaseRole {
	switch role {
	case "CANDIDATE_RESTORE_ONLY":
		return tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_CANDIDATE_RESTORE_ONLY
	case "CANDIDATE_ACTIVATE":
		return tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_CANDIDATE_ACTIVATE
	case "SOURCE_TEMP_CAPTURE":
		return tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_SOURCE_TEMP_CAPTURE
	case "SOURCE_CUTOVER_SEAL_VERIFY":
		return tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_SOURCE_CUTOVER_SEAL_VERIFY
	case "RETIRED_SOURCE_CLEANUP":
		return tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_RETIRED_SOURCE_CLEANUP
	default:
		return tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_UNSPECIFIED
	}
}

func (t *TunnelMigrationNodeControl) SyncNodeMigrationLease(ctx context.Context, nodeID string, lease sqlc.NodeMigrationLease, revoke bool) error {
	if t == nil || t.c == nil || t.c.o.Nodes == nil || t.c.o.Store == nil {
		return errors.New("tunnel node control is not configured")
	}
	if lease.FenceSeq <= 0 {
		return errors.New("migration lease fence_seq must be positive")
	}
	fenceSeq := uint64(lease.FenceSeq)
	reqID := fmt.Sprintf("sync|%s|%d|%t|%s", lease.ID, lease.FenceSeq, revoke, ids.New(ids.Operation))
	pendingNote := "sync_pending:" + reqID
	if err := t.c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: lease.TenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			UPDATE node_migration_leases
			SET resolution_note = $3, updated_at = now()
			WHERE tenant_id = $1 AND id = $2 AND node_id = $4 AND fence_seq = $5
			  AND state <> 'quarantined_resolved_terminal'`,
			lease.TenantID, lease.ID, pendingNote, nodeID, lease.FenceSeq)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return errors.New("migration lease missing, superseded, or quarantined_resolved_terminal before sync")
		}
		return nil
	}); err != nil {
		return err
	}
	msg := &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_SyncMigrationLease{
			SyncMigrationLease: &tunnelv1.SyncMigrationLease{
				RequestId:          reqID,
				InstanceId:         lease.InstanceID,
				MigrationId:        lease.MigrationID,
				MigrationLeaseId:   lease.ID,
				MigrationLeaseRole: migrationLeaseRoleToProto(lease.Role),
				MigrationFenceSeq:  fenceSeq,
				ExpectedCrUid:      lease.ExpectedSourceCrUid,
				Revoke:             revoke,
			},
		},
	}
	if err := t.c.SendControl(ctx, nodeID, msg); err != nil {
		return err
	}
	pollInterval := t.pollInterval
	if pollInterval <= 0 {
		pollInterval = 100 * time.Millisecond
	}
	pollTimeout := t.pollTimeout
	if pollTimeout <= 0 {
		pollTimeout = 15 * time.Second
	}
	waitCtx, cancel := context.WithTimeout(ctx, pollTimeout)
	defer cancel()
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()
	ackPrefix := "sync_ack:" + reqID
	errPrefix := "sync_err:" + reqID + ":"
	for {
		var (
			note     string
			state    string
			curFence int64
			drained  bool
		)
		if err := t.c.o.Store.WithScopeTx(waitCtx, store.Scope{TenantID: lease.TenantID, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(waitCtx, `
				SELECT resolution_note, state, fence_seq, provision_barrier_drained
				FROM node_migration_leases
				WHERE tenant_id = $1 AND id = $2`,
				lease.TenantID, lease.ID).Scan(&note, &state, &curFence, &drained)
		}); err != nil {
			return err
		}
		if curFence != lease.FenceSeq {
			return errors.New("migration lease fence_seq superseded while waiting for sync ACK")
		}
		if state == "quarantined_resolved_terminal" {
			return errors.New("migration lease entered quarantined_resolved_terminal while waiting for sync ACK")
		}
		if strings.HasPrefix(note, errPrefix) {
			return fmt.Errorf("node %s rejected migration lease sync (%s): %s", nodeID, lease.ID, strings.TrimPrefix(note, errPrefix))
		}
		if note == ackPrefix {
			if !revoke || drained {
				return nil
			}
			return fmt.Errorf("node %s acknowledged revoke (%s) without setting provision_barrier_drained", nodeID, lease.ID)
		}
		if note != pendingNote {
			return fmt.Errorf("migration lease sync request %s superseded by %q", reqID, note)
		}
		select {
		case <-waitCtx.Done():
			return fmt.Errorf("timed out waiting for migration lease sync ACK from node %s: %w", nodeID, waitCtx.Err())
		case <-ticker.C:
		}
	}
}

func (t *TunnelMigrationNodeControl) VerifyNodeSourceVolumeSeal(
	ctx context.Context,
	nodeID string,
	mig sqlc.InstanceTargetMigration,
	lease sqlc.NodeMigrationLease,
) (MigrationVerifyResult, error) {
	if t == nil || t.c == nil || t.c.o.Store == nil || t.c.o.Nodes == nil {
		return MigrationVerifyResult{}, errors.New("tunnel node control is not configured")
	}
	opID := mig.OperationID + ".seal." + ids.New(ids.Operation)
	var (
		lockedLease sqlc.NodeMigrationLease
		priorDigest string
	)
	if err := t.c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: mig.TenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		cur, err := q.LockNodeMigrationLeaseByID(ctx, sqlc.LockNodeMigrationLeaseByIDParams{
			TenantID: mig.TenantID,
			ID:       lease.ID,
		})
		if err != nil {
			return err
		}
		if cur.FinishedAt.Valid || cur.State == "quarantined_post_cutover_modified" || cur.Role != "SOURCE_CUTOVER_SEAL_VERIFY" || cur.NodeID != nodeID {
			return errors.New("source seal lease is finished, quarantined, or role mismatch")
		}
		if cur.FenceSeq <= 0 {
			return errors.New("migration lease fence_seq must be positive")
		}
		priorDigest = strings.TrimSpace(cur.ExpectedVolumeDigest)
		pendingState := "provisioning"
		if priorDigest != "" {
			pendingState = "sealed_active"
		}
		tag, err := tx.Exec(ctx, `
			UPDATE node_migration_leases
			SET state = $3, stop_attempt_id = $4, last_error = '', updated_at = now()
			WHERE tenant_id = $1 AND id = $2 AND finished_at IS NULL AND state <> 'quarantined_post_cutover_modified'`,
			mig.TenantID, cur.ID, pendingState, opID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return errors.New("source seal lease changed concurrently")
		}
		cur.State = pendingState
		cur.StopAttemptID = opID
		cur.LastError = ""
		lockedLease = cur
		return nil
	}); err != nil {
		return MigrationVerifyResult{}, err
	}
	if err := t.SyncNodeMigrationLease(ctx, nodeID, lockedLease, false); err != nil {
		return MigrationVerifyResult{}, err
	}
	action := tunnelv1.SourceSealAction_SOURCE_SEAL_ACTION_ACQUIRE
	if priorDigest != "" {
		action = tunnelv1.SourceSealAction_SOURCE_SEAL_ACTION_VERIFY_DIGEST
	}
	fenceSeq := uint64(lockedLease.FenceSeq) //nolint:gosec // validated positive above
	msg := &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_VerifySourceVolumeSeal{
			VerifySourceVolumeSeal: &tunnelv1.VerifySourceVolumeSeal{
				OperationId:            opID,
				InstanceId:             mig.InstanceID,
				TenantId:               mig.TenantID,
				ProjectId:              mig.ProjectID.String,
				FenceSeq:               fenceSeq,
				MigrationId:            mig.ID,
				MigrationLeaseId:       lockedLease.ID,
				MigrationLeaseRole:     migrationLeaseRoleToProto(lockedLease.Role),
				MigrationFenceSeq:      fenceSeq,
				ExpectedDataGeneration: mig.SourceGeneration,
				ExpectedVolumeDigest:   priorDigest,
				Action:                 action,
			},
		},
	}
	if err := t.c.SendControl(ctx, nodeID, msg); err != nil {
		return MigrationVerifyResult{}, err
	}
	pollInterval := t.pollInterval
	if pollInterval <= 0 {
		pollInterval = 100 * time.Millisecond
	}
	pollTimeout := t.pollTimeout
	if pollTimeout <= 0 {
		pollTimeout = 15 * time.Second
	}
	waitCtx, cancel := context.WithTimeout(ctx, pollTimeout)
	defer cancel()
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()
	for {
		var (
			state          string
			expectedDigest string
			lastErr        string
			curStopAttempt string
			curFence       int64
			finished       bool
		)
		if err := t.c.o.Store.WithScopeTx(waitCtx, store.Scope{TenantID: mig.TenantID, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(waitCtx, `
				SELECT state, expected_volume_digest, last_error, stop_attempt_id, fence_seq, (finished_at IS NOT NULL)
				FROM node_migration_leases
				WHERE tenant_id = $1 AND id = $2`,
				mig.TenantID, lockedLease.ID).Scan(&state, &expectedDigest, &lastErr, &curStopAttempt, &curFence, &finished)
		}); err != nil {
			return MigrationVerifyResult{}, err
		}
		if finished {
			return MigrationVerifyResult{}, errors.New("source seal lease finished before verification completed")
		}
		if curStopAttempt != opID || curFence != lockedLease.FenceSeq {
			return MigrationVerifyResult{}, errors.New("source seal verification attempt superseded")
		}
		if state == "quarantined_post_cutover_modified" {
			if strings.Contains(lastErr, "SOURCE_IDENTITY_MISMATCH") {
				return MigrationVerifyResult{SourceIdentityMismatch: true}, nil
			}
			return MigrationVerifyResult{SourceModifiedPostSeal: true}, nil
		}
		if lastErr != "" {
			return MigrationVerifyResult{}, fmt.Errorf("source volume seal failed: %s", lastErr)
		}
		if state == "sealed_with_digest" && expectedDigest != "" {
			if priorDigest != "" && expectedDigest != priorDigest {
				return MigrationVerifyResult{SourceModifiedPostSeal: true}, nil
			}
			return MigrationVerifyResult{
				SourceSealDigest: expectedDigest,
				VerifyDeadline:   time.Now().UTC().Add(MigrationVerifyMaxWindow),
			}, nil
		}
		select {
		case <-waitCtx.Done():
			return MigrationVerifyResult{}, fmt.Errorf("timed out waiting for node source volume seal verification: %w", waitCtx.Err())
		case <-ticker.C:
		}
	}
}

func (t *TunnelMigrationNodeControl) ReleaseNodeSourceVolumeSeal(
	ctx context.Context,
	nodeID string,
	mig sqlc.InstanceTargetMigration,
	lease sqlc.NodeMigrationLease,
) error {
	if t == nil || t.c == nil || t.c.o.Store == nil || t.c.o.Nodes == nil {
		return errors.New("tunnel node control is not configured")
	}
	opID := mig.OperationID + ".release." + ids.New(ids.Operation)
	var lockedLease sqlc.NodeMigrationLease
	if err := t.c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: mig.TenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		cur, err := q.LockNodeMigrationLeaseByID(ctx, sqlc.LockNodeMigrationLeaseByIDParams{
			TenantID: mig.TenantID,
			ID:       lease.ID,
		})
		if err != nil {
			return err
		}
		if cur.FinishedAt.Valid {
			return nil
		}
		if cur.Role != "SOURCE_CUTOVER_SEAL_VERIFY" {
			return errors.New("migration lease role does not match SOURCE_CUTOVER_SEAL_VERIFY")
		}
		if cur.NodeID != nodeID {
			return errors.New("migration lease node_id mismatch")
		}
		if cur.State == "quarantined_post_cutover_modified" {
			return errors.New("cannot release quarantined source seal lease")
		}
		if cur.FenceSeq <= 0 {
			return errors.New("migration lease fence_seq must be positive")
		}
		tag, err := tx.Exec(ctx, `
			UPDATE node_migration_leases
			SET state = 'stopping_reconcile', stop_attempt_id = $3, last_error = '', updated_at = now()
			WHERE tenant_id = $1 AND id = $2 AND node_id = $4 AND role = 'SOURCE_CUTOVER_SEAL_VERIFY'
			  AND finished_at IS NULL AND state <> 'quarantined_post_cutover_modified'`,
			mig.TenantID, cur.ID, opID, nodeID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return errors.New("source seal lease changed concurrently before release")
		}
		cur.State = "stopping_reconcile"
		cur.StopAttemptID = opID
		cur.LastError = ""
		lockedLease = cur
		return nil
	}); err != nil {
		return err
	}
	if lockedLease.ID == "" {
		return nil
	}
	if err := t.SyncNodeMigrationLease(ctx, nodeID, lockedLease, false); err != nil {
		return err
	}
	fenceSeq := uint64(lockedLease.FenceSeq) //nolint:gosec // validated positive above
	msg := &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_VerifySourceVolumeSeal{
			VerifySourceVolumeSeal: &tunnelv1.VerifySourceVolumeSeal{
				OperationId:            opID,
				InstanceId:             mig.InstanceID,
				TenantId:               mig.TenantID,
				ProjectId:              mig.ProjectID.String,
				FenceSeq:               fenceSeq,
				MigrationId:            mig.ID,
				MigrationLeaseId:       lockedLease.ID,
				MigrationLeaseRole:     migrationLeaseRoleToProto(lockedLease.Role),
				MigrationFenceSeq:      fenceSeq,
				ExpectedDataGeneration: mig.SourceGeneration,
				ExpectedVolumeDigest:   lockedLease.ExpectedVolumeDigest,
				Action:                 tunnelv1.SourceSealAction_SOURCE_SEAL_ACTION_RELEASE,
			},
		},
	}
	if err := t.c.SendControl(ctx, nodeID, msg); err != nil {
		return err
	}
	pollInterval := t.pollInterval
	if pollInterval <= 0 {
		pollInterval = 100 * time.Millisecond
	}
	pollTimeout := t.pollTimeout
	if pollTimeout <= 0 {
		pollTimeout = 15 * time.Second
	}
	waitCtx, cancel := context.WithTimeout(ctx, pollTimeout)
	defer cancel()
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()
	for {
		var (
			state          string
			lastErr        string
			curStopAttempt string
			curFence       int64
		)
		if err := t.c.o.Store.WithScopeTx(waitCtx, store.Scope{TenantID: mig.TenantID, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(waitCtx, `
				SELECT state, last_error, stop_attempt_id, fence_seq
				FROM node_migration_leases
				WHERE tenant_id = $1 AND id = $2`,
				mig.TenantID, lockedLease.ID).Scan(&state, &lastErr, &curStopAttempt, &curFence)
		}); err != nil {
			return err
		}
		if curStopAttempt != opID || curFence != lockedLease.FenceSeq {
			return errors.New("source seal release attempt superseded")
		}
		if state == "quarantined_post_cutover_modified" {
			return fmt.Errorf("source seal quarantined during release: %s", lastErr)
		}
		if lastErr != "" {
			return fmt.Errorf("source volume seal release failed: %s", lastErr)
		}
		if state == "seal_released_terminal" {
			return t.SyncNodeMigrationLease(ctx, nodeID, lockedLease, true)
		}
		select {
		case <-waitCtx.Done():
			return fmt.Errorf("timed out waiting for node source volume seal release: %w", waitCtx.Err())
		case <-ticker.C:
		}
	}
}

func (t *TunnelMigrationNodeControl) ActivateNodeCandidate(
	ctx context.Context,
	nodeID string,
	_ sqlc.InstanceTargetMigration,
	lease sqlc.NodeMigrationLease,
) error {
	if err := t.SyncNodeMigrationLease(ctx, nodeID, lease, false); err != nil {
		return err
	}
	if lease.State == "active_running" {
		return nil
	}
	return fmt.Errorf("%w: node %s lease %s is in state %q (awaiting runtime activation confirmation)",
		ErrMigrationNodeActivationUnsupported, nodeID, lease.ID, lease.State)
}

func (t *TunnelMigrationNodeControl) ParkNodeCandidateOffline(
	_ context.Context,
	nodeID string,
	_ sqlc.InstanceTargetMigration,
	lease sqlc.NodeMigrationLease,
) (domain.CleanBootWatermark, error) {
	return domain.CleanBootWatermark{}, fmt.Errorf("%w: node %s lease %s lacks observed offline stop and clean-boot watermark proof",
		ErrMigrationOfflineParkProofUnsupported, nodeID, lease.ID)
}

func (t *TunnelMigrationNodeControl) CleanupNodeCandidate(
	ctx context.Context,
	nodeID string,
	mig sqlc.InstanceTargetMigration,
	lease sqlc.NodeMigrationLease,
) error {
	if t == nil || t.c == nil || t.c.o.Store == nil || t.c.o.Nodes == nil {
		return errors.New("tunnel node control is not configured")
	}
	var (
		alreadyTerminal bool
		needsRevokeOnly bool
		neverDispatched bool
		lockedLease     sqlc.NodeMigrationLease
	)
	opID := mig.OperationID + ".cleanup." + ids.New(ids.Operation)
	if err := t.c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: mig.TenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		cur, err := q.LockNodeMigrationLeaseByID(ctx, sqlc.LockNodeMigrationLeaseByIDParams{
			TenantID: mig.TenantID,
			ID:       lease.ID,
		})
		if err != nil {
			return err
		}
		if cur.FinishedAt.Valid {
			if !cur.ProvisionBarrierDrained && cur.State != "quarantined_post_cutover_modified" {
				needsRevokeOnly = true
				lockedLease = cur
				return nil
			}
			alreadyTerminal = true
			return nil
		}
		if cur.State == "quarantined_post_cutover_modified" {
			return errors.New("cannot automatically clean up quarantined node migration lease")
		}
		if !cur.EnsureDispatchedAt.Valid && strings.TrimSpace(cur.EnsureRunOpID) == "" && cur.State == "provisioning" {
			neverDispatched = true
			lockedLease = cur
			return nil
		}
		nextFence := max(cur.FenceSeq, 0) + 1
		tag, err := tx.Exec(ctx, `
			UPDATE node_migration_leases
			SET role = 'RETIRED_SOURCE_CLEANUP',
			    state = 'deleting',
			    fence_seq = $3,
			    delete_attempt_id = $4,
			    last_error = '',
			    updated_at = now()
			WHERE tenant_id = $1 AND id = $2 AND finished_at IS NULL AND state <> 'quarantined_post_cutover_modified'`,
			mig.TenantID, cur.ID, nextFence, opID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return errors.New("candidate node lease changed concurrently before cleanup")
		}
		cur.Role = "RETIRED_SOURCE_CLEANUP"
		cur.State = "deleting"
		cur.FenceSeq = nextFence
		cur.DeleteAttemptID = opID
		cur.LastError = ""
		lockedLease = cur
		return t.c.recordCloudLifecycleAction(ctx, q, audit.CloudResourceLifecycleAction{
			TenantID:      mig.TenantID,
			ActionKind:    audit.CloudActionPurgeVolumes,
			TriggerSource: audit.TriggerMigrationWorker,
			ActorType:     audit.ActorSystem,
			ActorID:       "migration_worker",
			TargetID:      cur.TargetID,
			InstanceID:    mig.InstanceID,
			OperationID:   mig.OperationID,
			MigrationID:   mig.ID,
			AttemptID:     opID,
			FenceSeq:      nextFence,
			Outcome:       audit.OutcomeDispatched,
		})
	}); err != nil {
		return err
	}
	if alreadyTerminal {
		return nil
	}
	if needsRevokeOnly {
		return t.SyncNodeMigrationLease(ctx, nodeID, lockedLease, true)
	}
	if neverDispatched {
		if err := t.SyncNodeMigrationLease(ctx, nodeID, lockedLease, true); err != nil {
			return err
		}
		return t.c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: mig.TenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
			cur, err := q.LockNodeMigrationLeaseByID(ctx, sqlc.LockNodeMigrationLeaseByIDParams{
				TenantID: mig.TenantID,
				ID:       lockedLease.ID,
			})
			if err != nil {
				return err
			}
			if cur.FinishedAt.Valid {
				return nil
			}
			if !cur.ProvisionBarrierDrained {
				return errors.New("candidate node lease revoke was not acknowledged before abort")
			}
			if cur.EnsureDispatchedAt.Valid || strings.TrimSpace(cur.EnsureRunOpID) != "" || cur.State != "provisioning" {
				return errors.New("candidate node lease became dispatched concurrently during abort")
			}
			tag, err := tx.Exec(ctx, `
				UPDATE node_migration_leases
				SET state = 'aborted_terminal',
				    compute_released = true,
				    finished_at = now(),
				    updated_at = now()
				WHERE tenant_id = $1 AND id = $2 AND finished_at IS NULL
				  AND provision_barrier_drained = true
				  AND ensure_dispatched_at IS NULL AND ensure_run_op_id = '' AND state = 'provisioning'`,
				mig.TenantID, cur.ID)
			if err != nil {
				return err
			}
			if tag.RowsAffected() != 1 {
				return errors.New("candidate node lease changed concurrently while marking aborted_terminal")
			}
			return t.c.recordCloudLifecycleAction(ctx, q, audit.CloudResourceLifecycleAction{
				TenantID:          mig.TenantID,
				ActionKind:        audit.CloudActionDeleteCompute,
				TriggerSource:     audit.TriggerMigrationWorker,
				ActorType:         audit.ActorSystem,
				ActorID:           "migration_worker",
				TargetID:          cur.TargetID,
				InstanceID:        mig.InstanceID,
				OperationID:       mig.OperationID,
				MigrationID:       mig.ID,
				FenceSeq:          cur.FenceSeq,
				BillingState:      audit.BillingStateDeletedVerified,
				ReservedCompute:   audit.BoolPtr(false),
				ReservedDiskBytes: audit.Int64Ptr(0),
				Outcome:           audit.OutcomeRetryIdempotentNoop,
			})
		})
	}
	if err := t.SyncNodeMigrationLease(ctx, nodeID, lockedLease, false); err != nil {
		return err
	}
	fenceSeq := uint64(lockedLease.FenceSeq) //nolint:gosec // nextFence >= 1
	msg := &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_Delete{
			Delete: &tunnelv1.DeleteInstance{
				OperationId:        opID,
				InstanceId:         mig.InstanceID,
				KeepVolume:         false,
				FenceSeq:           fenceSeq,
				TenantId:           mig.TenantID,
				ProjectId:          mig.ProjectID.String,
				MigrationId:        mig.ID,
				MigrationLeaseId:   lockedLease.ID,
				MigrationLeaseRole: tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_RETIRED_SOURCE_CLEANUP,
				MigrationFenceSeq:  fenceSeq,
			},
		},
	}
	if err := t.c.SendControl(ctx, nodeID, msg); err != nil {
		return err
	}
	pollInterval := t.pollInterval
	if pollInterval <= 0 {
		pollInterval = 100 * time.Millisecond
	}
	pollTimeout := t.pollTimeout
	if pollTimeout <= 0 {
		pollTimeout = 15 * time.Second
	}
	waitCtx, cancel := context.WithTimeout(ctx, pollTimeout)
	defer cancel()
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()
	for {
		var (
			state            string
			lastErr          string
			curDeleteAttempt string
			curFence         int64
			finished         bool
		)
		if err := t.c.o.Store.WithScopeTx(waitCtx, store.Scope{TenantID: mig.TenantID, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(waitCtx, `
				SELECT state, last_error, delete_attempt_id, fence_seq, (finished_at IS NOT NULL)
				FROM node_migration_leases
				WHERE tenant_id = $1 AND id = $2`,
				mig.TenantID, lockedLease.ID).Scan(&state, &lastErr, &curDeleteAttempt, &curFence, &finished)
		}); err != nil {
			return err
		}
		if curDeleteAttempt != opID || curFence != lockedLease.FenceSeq {
			return errors.New("candidate node cleanup attempt superseded")
		}
		if state == "quarantined_post_cutover_modified" {
			return fmt.Errorf("candidate node lease quarantined during cleanup: %s", lastErr)
		}
		if lastErr != "" {
			return fmt.Errorf("candidate node cleanup failed: %s", lastErr)
		}
		if state == "deleted_verified" && finished {
			return t.SyncNodeMigrationLease(ctx, nodeID, lockedLease, true)
		}
		select {
		case <-waitCtx.Done():
			return fmt.Errorf("timed out waiting for node candidate cleanup absence verification: %w", waitCtx.Err())
		case <-ticker.C:
		}
	}
}

type DefaultMigrationDriver struct {
	c                 *Controller
	sandboxes         *sandbox.Router
	nodeControl       MigrationNodeControl
	sourceCapturer    MigrationSourceCapturer
	candidateRestorer MigrationCandidateRestorer
	sandboxSealer     MigrationSandboxSealer
	parkObserver      MigrationOfflineParkObserver
	stopPollInterval  time.Duration
	stopPollTimeout   time.Duration
}

func NewDefaultMigrationDriver(c *Controller, sandboxes *sandbox.Router, nodeControl MigrationNodeControl) *DefaultMigrationDriver {
	return &DefaultMigrationDriver{
		c:                c,
		sandboxes:        sandboxes,
		nodeControl:      nodeControl,
		stopPollInterval: 100 * time.Millisecond,
		stopPollTimeout:  15 * time.Second,
	}
}

func (d *DefaultMigrationDriver) WithStopPollConfig(interval, timeout time.Duration) *DefaultMigrationDriver {
	if interval > 0 {
		d.stopPollInterval = interval
	}
	if timeout > 0 {
		d.stopPollTimeout = timeout
	}
	return d
}

func (d *DefaultMigrationDriver) WithSourceCapturer(s MigrationSourceCapturer) *DefaultMigrationDriver {
	d.sourceCapturer = s
	return d
}

func (d *DefaultMigrationDriver) WithCandidateRestorer(r MigrationCandidateRestorer) *DefaultMigrationDriver {
	d.candidateRestorer = r
	return d
}

func (d *DefaultMigrationDriver) WithSandboxSealer(s MigrationSandboxSealer) *DefaultMigrationDriver {
	d.sandboxSealer = s
	return d
}

func (d *DefaultMigrationDriver) WithOfflineParkObserver(o MigrationOfflineParkObserver) *DefaultMigrationDriver {
	d.parkObserver = o
	return d
}

var _ MigrationDriver = (*DefaultMigrationDriver)(nil)

func (d *DefaultMigrationDriver) loadTargetRow(ctx context.Context, tenantID, targetID string) (sqlc.GetExecutionTargetWithSandboxConfigRow, error) {
	var row sqlc.GetExecutionTargetWithSandboxConfigRow
	err := d.c.o.Store.WithScope(ctx, store.Scope{TenantID: tenantID, ReadOnly: true}, func(q *sqlc.Queries) error {
		var qerr error
		row, qerr = q.GetExecutionTargetWithSandboxConfig(ctx, sqlc.GetExecutionTargetWithSandboxConfigParams{
			TenantID: tenantID,
			TargetID: targetID,
		})
		return qerr
	})
	return row, err
}

func (d *DefaultMigrationDriver) setSourceTempCaptureState(
	ctx context.Context,
	mig sqlc.InstanceTargetMigration,
	state string,
	markStoppedAt bool,
	action *audit.CloudResourceLifecycleAction,
) error {
	return d.c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: mig.TenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		var err error
		if markStoppedAt {
			_, err = tx.Exec(ctx, `
				UPDATE instance_target_migrations
				SET source_temp_capture_state = $3,
				    source_post_capture_stopped_at = now(),
				    updated_at = now()
				WHERE tenant_id = $1 AND id = $2 AND completed_at IS NULL`,
				mig.TenantID, mig.ID, state)
		} else {
			_, err = tx.Exec(ctx, `
				UPDATE instance_target_migrations
				SET source_temp_capture_state = $3,
				    updated_at = now()
				WHERE tenant_id = $1 AND id = $2 AND completed_at IS NULL`,
				mig.TenantID, mig.ID, state)
		}
		if err != nil {
			return err
		}
		if action != nil {
			return d.c.recordCloudLifecycleAction(ctx, q, *action)
		}
		return nil
	})
}

func (d *DefaultMigrationDriver) FreezeAndCaptureSource(ctx context.Context, mig sqlc.InstanceTargetMigration) (MigrationCaptureResult, error) {
	if d == nil || d.c == nil || d.c.o.Store == nil {
		return MigrationCaptureResult{}, ErrMigrationDriverNotConfigured
	}
	if domain.MigrationRPOMode(mig.RpoMode) == domain.MigrationRPOExplicitSnapshot {
		if !mig.SourceCleanSnapshotID.Valid || mig.SourceCleanSnapshotID.String == "" {
			return MigrationCaptureResult{}, errors.New("explicit_snapshot migration requires a pinned source_clean_snapshot_id")
		}
		if err := d.verifySnapshotAvailable(ctx, mig.TenantID, mig.InstanceID, mig.SourceCleanSnapshotID.String, time.Time{}); err != nil {
			return MigrationCaptureResult{}, err
		}
		return MigrationCaptureResult{SnapshotID: mig.SourceCleanSnapshotID.String, CleanProofValid: false}, nil
	}
	if mig.SourceCleanSnapshotID.Valid && mig.SourceCleanSnapshotID.String != "" && mig.SourceCleanProofValid {
		if err := d.verifySnapshotAvailable(ctx, mig.TenantID, mig.InstanceID, mig.SourceCleanSnapshotID.String, time.Time{}); err != nil {
			return MigrationCaptureResult{}, err
		}
		return MigrationCaptureResult{SnapshotID: mig.SourceCleanSnapshotID.String, CleanProofValid: true}, nil
	}
	if d.sourceCapturer == nil {
		return MigrationCaptureResult{}, fmt.Errorf("%w: fresh_capture requires a configured source freeze-and-capture executor", ErrMigrationSourceCaptureUnsupported)
	}
	srcTarget, err := d.loadTargetRow(ctx, mig.TenantID, mig.SourceTargetID)
	if err != nil {
		return MigrationCaptureResult{}, err
	}
	if srcTarget.Type == "sandbox" {
		if d.sandboxes == nil {
			return MigrationCaptureResult{}, errors.New("sandbox router is required to freeze sandbox source before capture")
		}
		srcPlm, err := d.findActiveSourcePlacement(ctx, mig)
		if err != nil {
			return MigrationCaptureResult{}, err
		}
		srcHandle := strings.TrimSpace(srcPlm.ProviderHandle)
		if srcHandle == "" {
			return MigrationCaptureResult{}, errors.New("source sandbox placement missing provider_handle for freeze")
		}
		fenceSeq := max(srcPlm.FenceSeq, 1)
		attemptID := fmt.Sprintf("%s.freeze.%d", mig.OperationID, fenceSeq)
		if err := d.setSourceTempCaptureState(ctx, mig, "stopping_reconcile", false, &audit.CloudResourceLifecycleAction{
			TenantID:       mig.TenantID,
			ActionKind:     audit.CloudActionStop,
			TriggerSource:  audit.TriggerMigrationWorker,
			ActorType:      audit.ActorSystem,
			ActorID:        "migration_worker",
			TargetID:       mig.SourceTargetID,
			InstanceID:     mig.InstanceID,
			PlacementID:    srcPlm.ID,
			OperationID:    mig.OperationID,
			MigrationID:    mig.ID,
			AttemptID:      attemptID,
			FenceSeq:       fenceSeq,
			ProviderHandle: srcHandle,
			Outcome:        audit.OutcomeDispatched,
		}); err != nil {
			return MigrationCaptureResult{}, err
		}
		srcInst := provider.Instance{ID: mig.InstanceID, TenantID: mig.TenantID, ProjectID: mig.ProjectID.String, TargetID: mig.SourceTargetID}
		stopDisp := sandbox.PlacementDispatch{
			Action:                 sandbox.PlacementActionStopOrDeallocate,
			TenantID:               mig.TenantID,
			TargetID:               mig.SourceTargetID,
			InstanceID:             mig.InstanceID,
			PlacementID:            srcPlm.ID,
			OperationID:            mig.OperationID,
			MigrationID:            mig.ID,
			AttemptID:              attemptID,
			FenceSeq:               fenceSeq,
			ExpectedDriver:         srcTarget.SandboxDriver,
			ExpectedConfigRevision: srcTarget.ConfigurationRevision,
			CredentialVersionID:    srcTarget.CurrentCredentialVersionID.String,
		}
		stopVerifyFn := func(vctx context.Context, disp sandbox.PlacementDispatch) error {
			return d.verifyMigrationPlacementDispatch(vctx, disp, dispatchVerifyExpectation{
				AllowedPhases:         []string{string(domain.MigrationPhasePending), string(domain.MigrationPhaseFreezeAndCapture)},
				ExpectedRole:          "active",
				ExpectedGen:           mig.SourceGeneration,
				ExpectedDriver:        srcTarget.SandboxDriver,
				ExpectedConfigRev:     srcTarget.ConfigurationRevision,
				ExpectedCredVersionID: srcTarget.CurrentCredentialVersionID.String,
				RequireRunning:        true,
			})
		}
		if err := d.sandboxes.ExecutePlacementAction(ctx, stopDisp, sandbox.PlacementActionRequest{
			Stop: &provider.StopRequest{
				Instance:       srcInst,
				AttemptID:      attemptID,
				FenceSeq:       uint64(fenceSeq), //nolint:gosec // max(srcPlm.FenceSeq, 1) >= 1
				ProviderHandle: srcHandle,
				AllowAbsent:    false,
			},
		}, stopVerifyFn); err != nil {
			return MigrationCaptureResult{}, err
		}
		if err := d.waitForSandboxHandleStopped(ctx, stopDisp, srcInst, srcHandle, stopVerifyFn); err != nil {
			return MigrationCaptureResult{}, err
		}
		stopBilling, stopReservedCompute := stoppedBillingStateForDriver(srcTarget.SandboxDriver)
		if err := d.setSourceTempCaptureState(ctx, mig, "stopped_verified", true, &audit.CloudResourceLifecycleAction{
			TenantID:          mig.TenantID,
			ActionKind:        audit.CloudActionStop,
			TriggerSource:     audit.TriggerMigrationWorker,
			ActorType:         audit.ActorSystem,
			ActorID:           "migration_worker",
			TargetID:          mig.SourceTargetID,
			InstanceID:        mig.InstanceID,
			PlacementID:       srcPlm.ID,
			OperationID:       mig.OperationID,
			MigrationID:       mig.ID,
			AttemptID:         attemptID,
			FenceSeq:          fenceSeq,
			ProviderHandle:    srcHandle,
			BillingState:      stopBilling,
			ReservedCompute:   audit.BoolPtr(stopReservedCompute),
			ReservedDiskBytes: optionalDiskBytesPtr(srcPlm.ReservedDiskBytes),
			Outcome:           audit.OutcomeSucceeded,
		}); err != nil {
			return MigrationCaptureResult{}, err
		}
	} else {
		if d.nodeControl == nil {
			return MigrationCaptureResult{}, errors.New("node control is required to freeze node source before capture")
		}
		if err := d.setSourceTempCaptureState(ctx, mig, "stopping_reconcile", false, &audit.CloudResourceLifecycleAction{
			TenantID:      mig.TenantID,
			ActionKind:    audit.CloudActionStop,
			TriggerSource: audit.TriggerMigrationWorker,
			ActorType:     audit.ActorSystem,
			ActorID:       "migration_worker",
			TargetID:      mig.SourceTargetID,
			InstanceID:    mig.InstanceID,
			OperationID:   mig.OperationID,
			MigrationID:   mig.ID,
			Outcome:       audit.OutcomeDispatched,
		}); err != nil {
			return MigrationCaptureResult{}, err
		}
	}
	res, err := d.sourceCapturer.CaptureSourceSnapshot(ctx, mig)
	if err != nil {
		return MigrationCaptureResult{}, err
	}
	if strings.TrimSpace(res.SnapshotID) == "" || !res.CleanProofValid {
		return MigrationCaptureResult{}, errors.New("source capture did not return a verified clean snapshot")
	}
	if err := d.verifySnapshotAvailable(ctx, mig.TenantID, mig.InstanceID, res.SnapshotID, mig.CreatedAt.Time); err != nil {
		return MigrationCaptureResult{}, err
	}
	if srcTarget.Type != "sandbox" {
		if err := d.setSourceTempCaptureState(ctx, mig, "stopped_verified", true, &audit.CloudResourceLifecycleAction{
			TenantID:        mig.TenantID,
			ActionKind:      audit.CloudActionStop,
			TriggerSource:   audit.TriggerMigrationWorker,
			ActorType:       audit.ActorSystem,
			ActorID:         "migration_worker",
			TargetID:        mig.SourceTargetID,
			InstanceID:      mig.InstanceID,
			OperationID:     mig.OperationID,
			MigrationID:     mig.ID,
			BillingState:    audit.BillingStateStoppedStorageOnly,
			ReservedCompute: audit.BoolPtr(false),
			Outcome:         audit.OutcomeSucceeded,
		}); err != nil {
			return MigrationCaptureResult{}, err
		}
	}
	return res, nil
}

func (d *DefaultMigrationDriver) ProvisionCandidate(ctx context.Context, mig sqlc.InstanceTargetMigration) (MigrationCandidateProvisionResult, error) {
	if d == nil || d.c == nil || d.c.o.Store == nil {
		return MigrationCandidateProvisionResult{}, ErrMigrationDriverNotConfigured
	}
	dstTarget, err := d.loadTargetRow(ctx, mig.TenantID, mig.DestinationTargetID)
	if err != nil {
		return MigrationCandidateProvisionResult{}, err
	}

	if dstTarget.Type == "sandbox" {
		if d.sandboxes == nil {
			return MigrationCandidateProvisionResult{}, errors.New("sandbox router not configured for migration candidate provisioning")
		}
		if !d.sandboxes.DriverSupportsMigrationHandles(dstTarget.SandboxDriver) {
			return MigrationCandidateProvisionResult{}, fmt.Errorf("%w: sandbox driver %q does not support authenticated migration handles",
				ErrMigrationDriverHandleUnsupported, dstTarget.SandboxDriver)
		}
		supported, serr := d.sandboxes.SupportsMigrationHandles(ctx, mig.TenantID, mig.DestinationTargetID)
		if serr != nil {
			return MigrationCandidateProvisionResult{}, serr
		}
		if !supported {
			return MigrationCandidateProvisionResult{}, fmt.Errorf("%w: sandbox target %s driver %q does not support authenticated migration handles",
				ErrMigrationDriverHandleUnsupported, mig.DestinationTargetID, dstTarget.SandboxDriver)
		}
		var (
			plmID          string
			alreadyCreated bool
			existingHandle string
			existingFence  int64
			fenceSeq       int64 = 1
			configRev      int64
			credVersionID  string
			instRow        sqlc.AgentInstance
		)
		fp := domain.SandboxDestinationFingerprint(dstTarget.SandboxDriver, dstTarget.SandboxHosting, dstTarget.SandboxEndpoint, "", nil, nil)
		if err := d.c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: mig.TenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
			ps, err := q.LockPlatformSettingsForShare(ctx)
			if err != nil {
				return err
			}
			instRow, err = q.LockInstance(ctx, sqlc.LockInstanceParams{
				TenantID: mig.TenantID,
				ID:       mig.InstanceID,
			})
			if err != nil {
				return err
			}
			liveDst, err := q.GetExecutionTargetWithSandboxConfig(ctx, sqlc.GetExecutionTargetWithSandboxConfigParams{
				TenantID: mig.TenantID,
				TargetID: mig.DestinationTargetID,
			})
			if err != nil {
				return err
			}
			if !d.sandboxes.DriverSupportsMigrationHandles(liveDst.SandboxDriver) {
				return fmt.Errorf("%w: sandbox driver %q does not support authenticated migration handles",
					ErrMigrationDriverHandleUnsupported, liveDst.SandboxDriver)
			}
			if err := d.checkLiveSandboxDestinationAdmission(ctx, q, liveDst, ps.QuarantinedDrivers); err != nil {
				return err
			}
			dstTarget = liveDst
			configRev = liveDst.ConfigurationRevision
			credVersionID = liveDst.CurrentCredentialVersionID.String
			lockedMig, err := q.LockInstanceTargetMigration(ctx, sqlc.LockInstanceTargetMigrationParams{
				TenantID: mig.TenantID,
				ID:       mig.ID,
			})
			if err != nil {
				return err
			}
			if lockedMig.CompletedAt.Valid || lockedMig.Phase != string(domain.MigrationPhaseProvisionCandidate) {
				return errors.New("migration is no longer in provision_candidate phase")
			}
			existing, err := q.LockSandboxPlacementsForInstance(ctx, sqlc.LockSandboxPlacementsForInstanceParams{
				TenantID:   mig.TenantID,
				InstanceID: mig.InstanceID,
			})
			if err != nil {
				return err
			}
			for _, p := range existing {
				if !p.FinishedAt.Valid && p.Role == "migration_candidate" &&
					p.TargetID == mig.DestinationTargetID && p.DataGeneration == mig.DestinationGeneration {
					plmID = p.ID
					if p.CreateOutcomeState == "created_verified" && strings.TrimSpace(p.ProviderHandle) != "" {
						alreadyCreated = true
						existingHandle = strings.TrimSpace(p.ProviderHandle)
						existingFence = p.FenceSeq
						break
					}
					fenceSeq = p.FenceSeq + 1
					if _, uerr := tx.Exec(ctx, `
						UPDATE sandbox_instance_placements
						SET fence_seq = $3,
						    create_outcome_state = 'dispatched_unknown',
						    create_dispatched_at = coalesce(create_dispatched_at, now()),
						    updated_at = now()
						WHERE tenant_id = $1 AND id = $2 AND finished_at IS NULL`,
						mig.TenantID, plmID, fenceSeq); uerr != nil {
						return uerr
					}
					break
				}
			}
			if plmID == "" {
				plmID = ids.New(ids.Placement)
				dataClass := instRow.DataClass
				if dataClass == "" {
					dataClass = domain.DataClassDurable
				}
				if _, err := q.CreateSandboxInstancePlacement(ctx, sqlc.CreateSandboxInstancePlacementParams{
					ID:                     plmID,
					TenantID:               mig.TenantID,
					OriginalProjectID:      mig.OriginalProjectID,
					ProjectID:              mig.ProjectID,
					InstanceID:             mig.InstanceID,
					TargetID:               mig.DestinationTargetID,
					Role:                   "migration_candidate",
					CleanupState:           "none",
					CreateOutcomeState:     "dispatched_unknown",
					DataClass:              dataClass,
					DataGeneration:         mig.DestinationGeneration,
					DestinationFingerprint: fp,
					CredentialVersionID:    dstTarget.CurrentCredentialVersionID,
					QuotaOwner:             true,
					ReservedCompute:        true,
					ReservedInstances:      1,
					FenceSeq:               fenceSeq,
				}); err != nil {
					return err
				}
				if _, uerr := tx.Exec(ctx, `
					UPDATE sandbox_instance_placements
					SET create_dispatched_at = now(), updated_at = now()
					WHERE tenant_id = $1 AND id = $2`,
					mig.TenantID, plmID); uerr != nil {
					return uerr
				}
			}
			tag, err := tx.Exec(ctx, `
				UPDATE instance_target_migrations
				SET candidate_placement_id = $3,
				    verified_restore_job_id = CASE WHEN candidate_placement_id IS DISTINCT FROM $3 THEN '' ELSE verified_restore_job_id END,
				    updated_at = now()
				WHERE tenant_id = $1 AND id = $2 AND phase = 'provision_candidate' AND completed_at IS NULL`,
				mig.TenantID, mig.ID, plmID)
			if err != nil {
				return err
			}
			if tag.RowsAffected() != 1 {
				return errors.New("failed to bind candidate placement to active migration")
			}
			if alreadyCreated {
				return d.c.recordCloudLifecycleAction(ctx, q, audit.CloudResourceLifecycleAction{
					TenantID:          mig.TenantID,
					ActionKind:        audit.CloudActionProvision,
					TriggerSource:     audit.TriggerMigrationWorker,
					ActorType:         audit.ActorSystem,
					ActorID:           "migration_worker",
					TargetID:          mig.DestinationTargetID,
					InstanceID:        mig.InstanceID,
					PlacementID:       plmID,
					OperationID:       mig.OperationID,
					MigrationID:       mig.ID,
					FenceSeq:          existingFence,
					ProviderHandle:    existingHandle,
					BillingState:      audit.BillingStateRunningBilled,
					ReservedCompute:   audit.BoolPtr(true),
					ReservedDiskBytes: optionalDiskBytesPtr(instRow.DiskBytes),
					Outcome:           audit.OutcomeRetryIdempotentNoop,
				})
			}
			return d.c.recordCloudLifecycleAction(ctx, q, audit.CloudResourceLifecycleAction{
				TenantID:          mig.TenantID,
				ActionKind:        audit.CloudActionProvision,
				TriggerSource:     audit.TriggerMigrationWorker,
				ActorType:         audit.ActorSystem,
				ActorID:           "migration_worker",
				TargetID:          mig.DestinationTargetID,
				InstanceID:        mig.InstanceID,
				PlacementID:       plmID,
				OperationID:       mig.OperationID,
				MigrationID:       mig.ID,
				AttemptID:         fmt.Sprintf("%s.cand.%d", mig.OperationID, fenceSeq),
				FenceSeq:          max(fenceSeq, 1),
				BillingState:      audit.BillingStateRunningBilled,
				ReservedCompute:   audit.BoolPtr(true),
				ReservedDiskBytes: optionalDiskBytesPtr(instRow.DiskBytes),
				Outcome:           audit.OutcomeDispatched,
			})
		}); err != nil {
			return MigrationCandidateProvisionResult{}, err
		}
		if alreadyCreated {
			return MigrationCandidateProvisionResult{DestinationPlacementID: plmID}, nil
		}
		attemptID := fmt.Sprintf("%s.cand.%d", mig.OperationID, fenceSeq)
		image := cmp.Or(strings.TrimSpace(instRow.SandboxImage.String), strings.TrimSpace(instRow.Image))
		dataClass := cmp.Or(strings.TrimSpace(instRow.DataClass), domain.DataClassDurable)
		var handle string
		err := d.sandboxes.ExecutePlacementAction(ctx, sandbox.PlacementDispatch{
			Action:                 sandbox.PlacementActionCandidateProvision,
			TenantID:               mig.TenantID,
			TargetID:               mig.DestinationTargetID,
			InstanceID:             mig.InstanceID,
			PlacementID:            plmID,
			OperationID:            mig.OperationID,
			MigrationID:            mig.ID,
			AttemptID:              attemptID,
			FenceSeq:               max(fenceSeq, 1),
			ExpectedDriver:         dstTarget.SandboxDriver,
			ExpectedConfigRevision: configRev,
			CredentialVersionID:    credVersionID,
		}, sandbox.PlacementActionRequest{
			Ensure: &provider.EnsureRequest{
				Instance: provider.Instance{
					ID:        mig.InstanceID,
					TenantID:  mig.TenantID,
					ProjectID: mig.ProjectID.String,
					TargetID:  mig.DestinationTargetID,
					DataClass: dataClass,
				},
				Image: image,
				Resources: provider.Resources{
					CPUMillis:   instRow.CpuMillis,
					MemoryBytes: instRow.MemoryBytes,
					DiskBytes:   instRow.DiskBytes,
				},
				SandboxRuntime:  instRow.SandboxRuntime,
				DataGeneration:  mig.DestinationGeneration,
				DataOwnerOpID:   mig.OperationID,
				DataProtection:  dataClass != domain.DataClassEphemeral,
				AllowCreateData: true,
				AttemptID:       attemptID,
				FenceSeq:        uint64(max(fenceSeq, 1)),
				OnCreatedHandle: func(h string) { handle = strings.TrimSpace(h) },
			},
		}, func(vctx context.Context, disp sandbox.PlacementDispatch) error {
			return d.verifyMigrationPlacementDispatch(vctx, disp, dispatchVerifyExpectation{
				AllowedPhases:         []string{string(domain.MigrationPhaseProvisionCandidate)},
				ExpectedRole:          "migration_candidate",
				ExpectedGen:           mig.DestinationGeneration,
				ExpectedDriver:        dstTarget.SandboxDriver,
				ExpectedConfigRev:     configRev,
				ExpectedCredVersionID: credVersionID,
				CheckAdmission:        true,
				RequireRunning:        true,
			})
		})
		if err != nil {
			return MigrationCandidateProvisionResult{}, err
		}
		if handle == "" {
			return MigrationCandidateProvisionResult{}, errors.New("candidate provider returned empty sandbox handle; outcome remains dispatched_unknown")
		}
		if err := d.c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: mig.TenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
			tag, uerr := tx.Exec(ctx, `
				UPDATE sandbox_instance_placements
				SET provider_handle = $3, create_outcome_state = 'created_verified', updated_at = now()
				WHERE tenant_id = $1 AND id = $2 AND role = 'migration_candidate' AND fence_seq = $4 AND finished_at IS NULL`,
				mig.TenantID, plmID, handle, fenceSeq)
			if uerr != nil {
				return uerr
			}
			if tag.RowsAffected() != 1 {
				return errors.New("candidate placement changed concurrently before handle commit")
			}
			if _, uerr = tx.Exec(ctx, `
				UPDATE instance_target_migrations
				SET verified_restore_job_id = '', updated_at = now()
				WHERE tenant_id = $1 AND id = $2 AND completed_at IS NULL`,
				mig.TenantID, mig.ID); uerr != nil {
				return uerr
			}
			return d.c.recordCloudLifecycleAction(ctx, q, audit.CloudResourceLifecycleAction{
				TenantID:          mig.TenantID,
				ActionKind:        audit.CloudActionProvision,
				TriggerSource:     audit.TriggerMigrationWorker,
				ActorType:         audit.ActorSystem,
				ActorID:           "migration_worker",
				TargetID:          mig.DestinationTargetID,
				InstanceID:        mig.InstanceID,
				PlacementID:       plmID,
				OperationID:       mig.OperationID,
				MigrationID:       mig.ID,
				AttemptID:         attemptID,
				FenceSeq:          max(fenceSeq, 1),
				ProviderHandle:    handle,
				BillingState:      audit.BillingStateRunningBilled,
				ReservedCompute:   audit.BoolPtr(true),
				ReservedDiskBytes: optionalDiskBytesPtr(instRow.DiskBytes),
				Outcome:           audit.OutcomeSucceeded,
			})
		}); err != nil {
			return MigrationCandidateProvisionResult{}, err
		}
		return MigrationCandidateProvisionResult{DestinationPlacementID: plmID}, nil
	}

	var (
		destNodeID string
		lease      sqlc.NodeMigrationLease
		foundLease bool
	)
	if err := d.c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: mig.TenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		lockedMig, err := q.LockInstanceTargetMigration(ctx, sqlc.LockInstanceTargetMigrationParams{
			TenantID: mig.TenantID,
			ID:       mig.ID,
		})
		if err != nil {
			return err
		}
		if lockedMig.CompletedAt.Valid || lockedMig.Phase != string(domain.MigrationPhaseProvisionCandidate) {
			return errors.New("migration is no longer in provision_candidate phase")
		}
		existing, err := q.LockNodeMigrationLeasesForMigration(ctx, sqlc.LockNodeMigrationLeasesForMigrationParams{
			TenantID:    mig.TenantID,
			MigrationID: mig.ID,
		})
		if err != nil {
			return err
		}
		for _, l := range existing {
			if !l.FinishedAt.Valid && l.Role == "CANDIDATE_RESTORE_ONLY" && l.TargetID == mig.DestinationTargetID {
				lease = l
				destNodeID = l.NodeID
				foundLease = true
				break
			}
		}
		if !foundLease {
			nodes, err := q.ListTargetNodeMachineIDs(ctx, sqlc.ListTargetNodeMachineIDsParams{
				TenantID: mig.TenantID,
				TargetID: mig.DestinationTargetID,
			})
			if err != nil {
				return err
			}
			if len(nodes) == 0 {
				return errors.New("destination target has no registered nodes")
			}
			destNodeID = nodes[0].ID
			leaseID := ids.New(ids.NodeMigrationLease)
			lease, err = q.CreateNodeMigrationLease(ctx, sqlc.CreateNodeMigrationLeaseParams{
				ID:                leaseID,
				TenantID:          mig.TenantID,
				OriginalProjectID: mig.OriginalProjectID,
				ProjectID:         mig.ProjectID,
				InstanceID:        mig.InstanceID,
				MigrationID:       mig.ID,
				TargetID:          mig.DestinationTargetID,
				NodeID:            destNodeID,
				Role:              "CANDIDATE_RESTORE_ONLY",
				State:             "provisioning",
				FenceSeq:          1,
				ComputeReleased:   false,
			})
			if err != nil {
				return err
			}
		}
		tag, err := tx.Exec(ctx, `
			UPDATE instance_target_migrations
			SET destination_node_id = $3, candidate_node_lease_id = $4, updated_at = now()
			WHERE tenant_id = $1 AND id = $2 AND phase = 'provision_candidate' AND completed_at IS NULL`,
			mig.TenantID, mig.ID, destNodeID, lease.ID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return errors.New("failed to bind candidate node lease to active migration")
		}
		outcome := audit.OutcomeDispatched
		if foundLease {
			outcome = audit.OutcomeRetryIdempotentNoop
		}
		return d.c.recordCloudLifecycleAction(ctx, q, audit.CloudResourceLifecycleAction{
			TenantID:        mig.TenantID,
			ActionKind:      audit.CloudActionProvision,
			TriggerSource:   audit.TriggerMigrationWorker,
			ActorType:       audit.ActorSystem,
			ActorID:         "migration_worker",
			TargetID:        mig.DestinationTargetID,
			InstanceID:      mig.InstanceID,
			OperationID:     mig.OperationID,
			MigrationID:     mig.ID,
			FenceSeq:        lease.FenceSeq,
			BillingState:    audit.BillingStateRunningBilled,
			ReservedCompute: audit.BoolPtr(true),
			Outcome:         outcome,
		})
	}); err != nil {
		return MigrationCandidateProvisionResult{}, err
	}
	if d.nodeControl == nil {
		return MigrationCandidateProvisionResult{}, errors.New("node control is required for node candidate provisioning")
	}
	if err := d.nodeControl.SyncNodeMigrationLease(ctx, destNodeID, lease, false); err != nil {
		return MigrationCandidateProvisionResult{}, err
	}
	return MigrationCandidateProvisionResult{
		DestinationNodeID:      destNodeID,
		DestinationNodeLeaseID: lease.ID,
	}, nil
}

func (d *DefaultMigrationDriver) RestoreCandidate(ctx context.Context, mig sqlc.InstanceTargetMigration) error {
	if d == nil || d.c == nil || d.c.o.Store == nil {
		return ErrMigrationDriverNotConfigured
	}
	if !mig.SourceCleanSnapshotID.Valid || mig.SourceCleanSnapshotID.String == "" {
		return errors.New("source_clean_snapshot_id is required to restore candidate")
	}
	snapID := mig.SourceCleanSnapshotID.String
	if err := d.verifySnapshotAvailable(ctx, mig.TenantID, mig.InstanceID, snapID, time.Time{}); err != nil {
		return err
	}
	if mig.CandidateNodeLeaseID.Valid && mig.CandidateNodeLeaseID.String != "" {
		var (
			lease     sqlc.NodeMigrationLease
			lockedMig sqlc.InstanceTargetMigration
		)
		if err := d.c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: mig.TenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
			var err error
			lockedMig, err = q.LockInstanceTargetMigration(ctx, sqlc.LockInstanceTargetMigrationParams{
				TenantID: mig.TenantID,
				ID:       mig.ID,
			})
			if err != nil {
				return err
			}
			if !lockedMig.CandidateNodeLeaseID.Valid || lockedMig.CandidateNodeLeaseID.String == "" {
				return errors.New("candidate node lease reference cleared on migration")
			}
			lease, err = q.LockNodeMigrationLeaseByID(ctx, sqlc.LockNodeMigrationLeaseByIDParams{
				TenantID: mig.TenantID,
				ID:       lockedMig.CandidateNodeLeaseID.String,
			})
			return err
		}); err != nil {
			return err
		}
		if lockedMig.CompletedAt.Valid || lockedMig.Phase != string(domain.MigrationPhaseRestoreCandidate) {
			return errors.New("migration is no longer in restore_candidate phase")
		}
		if lease.FinishedAt.Valid || lease.Role != "CANDIDATE_RESTORE_ONLY" ||
			lease.InstanceID != lockedMig.InstanceID || lease.TargetID != lockedMig.DestinationTargetID ||
			!lockedMig.DestinationNodeID.Valid || lease.NodeID != lockedMig.DestinationNodeID.String {
			return errors.New("candidate node lease is missing or not eligible for restore")
		}
		if lease.State == "active_restore" && lockedMig.CandidateRestoreSeq > 0 &&
			verifyBoundRestoreProof(lockedMig.VerifiedRestoreJobID, snapID, lease.ID, "", lockedMig.DestinationGeneration) {
			return nil
		}
		if d.candidateRestorer == nil {
			return fmt.Errorf("%w: node candidate restore requires a configured snapshot restorer", ErrMigrationCandidateRestoreUnsupported)
		}
		proof, err := d.candidateRestorer.RestoreCandidateSnapshot(ctx, lockedMig, snapID)
		if err != nil {
			return err
		}
		jobID := strings.TrimSpace(proof.RestoreJobID)
		if jobID == "" || strings.TrimSpace(proof.SnapshotID) != snapID ||
			proof.DataGeneration != lockedMig.DestinationGeneration ||
			strings.TrimSpace(proof.NodeLeaseID) != lease.ID {
			return errors.New("candidate node restore proof is incomplete or mismatched")
		}
		boundProof := formatBoundRestoreProof(jobID, snapID, lease.ID, "", lockedMig.DestinationGeneration)
		return d.c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: mig.TenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
			curMig, merr := q.LockInstanceTargetMigration(ctx, sqlc.LockInstanceTargetMigrationParams{
				TenantID: mig.TenantID,
				ID:       mig.ID,
			})
			if merr != nil {
				return merr
			}
			if curMig.CompletedAt.Valid || curMig.Phase != string(domain.MigrationPhaseRestoreCandidate) ||
				!curMig.CandidateNodeLeaseID.Valid || curMig.CandidateNodeLeaseID.String != lease.ID ||
				!curMig.SourceCleanSnapshotID.Valid || curMig.SourceCleanSnapshotID.String != snapID ||
				curMig.DestinationGeneration != lockedMig.DestinationGeneration {
				return errors.New("migration state or candidate lease changed concurrently before restore proof commit")
			}
			curLease, lerr := q.LockNodeMigrationLeaseByID(ctx, sqlc.LockNodeMigrationLeaseByIDParams{
				TenantID: mig.TenantID,
				ID:       lease.ID,
			})
			if lerr != nil {
				return lerr
			}
			if curLease.FinishedAt.Valid || curLease.Role != "CANDIDATE_RESTORE_ONLY" ||
				curLease.State != "active_restore" || curLease.FenceSeq != lease.FenceSeq ||
				curLease.TargetID != curMig.DestinationTargetID || !curMig.DestinationNodeID.Valid || curLease.NodeID != curMig.DestinationNodeID.String {
				return fmt.Errorf("candidate node lease state = %q (fence %d) after restore, want active_restore (fence %d)", curLease.State, curLease.FenceSeq, lease.FenceSeq)
			}
			tag, uerr := tx.Exec(ctx, `
				UPDATE instance_target_migrations
				SET verified_restore_job_id = $3,
				    candidate_restore_seq = candidate_restore_seq + 1,
				    updated_at = now()
				WHERE tenant_id = $1 AND id = $2 AND phase = 'restore_candidate' AND completed_at IS NULL`,
				mig.TenantID, mig.ID, boundProof)
			if uerr != nil {
				return uerr
			}
			if tag.RowsAffected() != 1 {
				return errors.New("migration left restore_candidate phase before restore proof commit")
			}
			return nil
		})
	}
	if mig.CandidatePlacementID.Valid && mig.CandidatePlacementID.String != "" {
		var (
			plm       sqlc.SandboxInstancePlacement
			lockedMig sqlc.InstanceTargetMigration
		)
		if err := d.c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: mig.TenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
			var err error
			lockedMig, err = q.LockInstanceTargetMigration(ctx, sqlc.LockInstanceTargetMigrationParams{
				TenantID: mig.TenantID,
				ID:       mig.ID,
			})
			if err != nil {
				return err
			}
			if !lockedMig.CandidatePlacementID.Valid || lockedMig.CandidatePlacementID.String == "" {
				return errors.New("candidate sandbox placement reference cleared on migration")
			}
			plm, err = q.LockSandboxPlacementByID(ctx, sqlc.LockSandboxPlacementByIDParams{
				TenantID: mig.TenantID,
				ID:       lockedMig.CandidatePlacementID.String,
			})
			return err
		}); err != nil {
			return err
		}
		if lockedMig.CompletedAt.Valid || lockedMig.Phase != string(domain.MigrationPhaseRestoreCandidate) {
			return errors.New("migration is no longer in restore_candidate phase")
		}
		expectedHandle := strings.TrimSpace(plm.ProviderHandle)
		if plm.FinishedAt.Valid || plm.Role != "migration_candidate" ||
			plm.TargetID != lockedMig.DestinationTargetID || plm.DataGeneration != lockedMig.DestinationGeneration ||
			plm.CreateOutcomeState != "created_verified" || expectedHandle == "" {
			return errors.New("candidate sandbox placement is not verified for restore")
		}
		if lockedMig.CandidateRestoreSeq > 0 &&
			verifyBoundRestoreProof(lockedMig.VerifiedRestoreJobID, snapID, plm.ID, expectedHandle, lockedMig.DestinationGeneration) {
			return nil
		}
		if d.candidateRestorer == nil {
			return fmt.Errorf("%w: sandbox candidate restore requires a configured snapshot restorer", ErrMigrationCandidateRestoreUnsupported)
		}
		proof, err := d.candidateRestorer.RestoreCandidateSnapshot(ctx, lockedMig, snapID)
		if err != nil {
			return err
		}
		jobID := strings.TrimSpace(proof.RestoreJobID)
		if jobID == "" || strings.TrimSpace(proof.SnapshotID) != snapID ||
			proof.DataGeneration != lockedMig.DestinationGeneration ||
			strings.TrimSpace(proof.PlacementID) != plm.ID ||
			strings.TrimSpace(proof.ProviderHandle) != expectedHandle {
			return errors.New("candidate sandbox restore proof is incomplete or mismatched")
		}
		boundProof := formatBoundRestoreProof(jobID, snapID, plm.ID, expectedHandle, lockedMig.DestinationGeneration)
		return d.c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: mig.TenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
			curMig, merr := q.LockInstanceTargetMigration(ctx, sqlc.LockInstanceTargetMigrationParams{
				TenantID: mig.TenantID,
				ID:       mig.ID,
			})
			if merr != nil {
				return merr
			}
			if curMig.CompletedAt.Valid || curMig.Phase != string(domain.MigrationPhaseRestoreCandidate) ||
				!curMig.CandidatePlacementID.Valid || curMig.CandidatePlacementID.String != plm.ID ||
				!curMig.SourceCleanSnapshotID.Valid || curMig.SourceCleanSnapshotID.String != snapID ||
				curMig.DestinationGeneration != lockedMig.DestinationGeneration {
				return errors.New("migration state or candidate placement changed concurrently before restore proof commit")
			}
			curPlm, perr := q.LockSandboxPlacementByID(ctx, sqlc.LockSandboxPlacementByIDParams{
				TenantID: mig.TenantID,
				ID:       plm.ID,
			})
			if perr != nil {
				return perr
			}
			if curPlm.FinishedAt.Valid || curPlm.Role != "migration_candidate" ||
				curPlm.TargetID != curMig.DestinationTargetID || curPlm.DataGeneration != curMig.DestinationGeneration ||
				curPlm.CreateOutcomeState != "created_verified" || strings.TrimSpace(curPlm.ProviderHandle) != expectedHandle {
				return errors.New("candidate sandbox placement handle or state mutated during restore")
			}
			tag, uerr := tx.Exec(ctx, `
				UPDATE instance_target_migrations
				SET verified_restore_job_id = $3,
				    candidate_restore_seq = candidate_restore_seq + 1,
				    updated_at = now()
				WHERE tenant_id = $1 AND id = $2 AND phase = 'restore_candidate' AND completed_at IS NULL`,
				mig.TenantID, mig.ID, boundProof)
			if uerr != nil {
				return uerr
			}
			if tag.RowsAffected() != 1 {
				return errors.New("migration left restore_candidate phase before restore proof commit")
			}
			return nil
		})
	}
	return errors.New("candidate reference is missing for restore")
}

func (d *DefaultMigrationDriver) VerifyCandidateAndSourceSeal(ctx context.Context, mig sqlc.InstanceTargetMigration) (MigrationVerifyResult, error) {
	if d == nil || d.c == nil || d.c.o.Store == nil {
		return MigrationVerifyResult{}, ErrMigrationDriverNotConfigured
	}
	if err := d.verifyCandidateReadyForCutover(ctx, mig); err != nil {
		return MigrationVerifyResult{}, err
	}
	if domain.MigrationRPOMode(mig.RpoMode) == domain.MigrationRPOExplicitSnapshot {
		return MigrationVerifyResult{
			VerifyDeadline: time.Now().UTC().Add(MigrationVerifyMaxWindow),
		}, nil
	}
	if mig.SourceNodeID.Valid && mig.SourceNodeID.String != "" {
		if d.nodeControl == nil {
			return MigrationVerifyResult{}, errors.New("node control is required for node source volume seal verification")
		}
		var sealLease sqlc.NodeMigrationLease
		if err := d.c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: mig.TenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
			leases, err := q.LockNodeMigrationLeasesForMigration(ctx, sqlc.LockNodeMigrationLeasesForMigrationParams{
				TenantID:    mig.TenantID,
				MigrationID: mig.ID,
			})
			if err != nil {
				return err
			}
			for _, l := range leases {
				if !l.FinishedAt.Valid && l.Role == "SOURCE_CUTOVER_SEAL_VERIFY" && l.NodeID == mig.SourceNodeID.String {
					sealLease = l
					return nil
				}
			}
			sealLease, err = q.CreateNodeMigrationLease(ctx, sqlc.CreateNodeMigrationLeaseParams{
				ID:                ids.New(ids.NodeMigrationLease),
				TenantID:          mig.TenantID,
				OriginalProjectID: mig.OriginalProjectID,
				ProjectID:         mig.ProjectID,
				InstanceID:        mig.InstanceID,
				MigrationID:       mig.ID,
				TargetID:          mig.SourceTargetID,
				NodeID:            mig.SourceNodeID.String,
				Role:              "SOURCE_CUTOVER_SEAL_VERIFY",
				State:             "provisioning",
				FenceSeq:          1,
				ComputeReleased:   false,
			})
			return err
		}); err != nil {
			return MigrationVerifyResult{}, err
		}
		return d.nodeControl.VerifyNodeSourceVolumeSeal(ctx, mig.SourceNodeID.String, mig, sealLease)
	}
	srcPlm, err := d.findActiveSourcePlacement(ctx, mig)
	if err != nil {
		return MigrationVerifyResult{}, err
	}
	if d.sandboxSealer == nil {
		return MigrationVerifyResult{}, fmt.Errorf("%w: sandbox source seal requires a real storage seal verifier", ErrMigrationSourceSealUnsupported)
	}
	res, err := d.sandboxSealer.VerifySandboxSourceSeal(ctx, mig, srcPlm)
	if err != nil {
		return MigrationVerifyResult{}, err
	}
	if !res.SourceModifiedPostSeal && !res.SourceIdentityMismatch && strings.TrimSpace(res.SourceSealDigest) == "" {
		return MigrationVerifyResult{}, errors.New("sandbox source seal verifier returned empty digest")
	}
	if res.VerifyDeadline.IsZero() {
		res.VerifyDeadline = time.Now().UTC().Add(MigrationVerifyMaxWindow)
	}
	return res, nil
}

func (d *DefaultMigrationDriver) ActivateDestination(ctx context.Context, mig sqlc.InstanceTargetMigration) error {
	if d == nil || d.c == nil || d.c.o.Store == nil {
		return ErrMigrationDriverNotConfigured
	}
	if mig.CandidatePlacementID.Valid && mig.CandidatePlacementID.String != "" {
		if d.sandboxes == nil {
			return errors.New("sandbox router not configured for destination activation")
		}
		var (
			plm            sqlc.SandboxInstancePlacement
			dstTarget      sqlc.GetExecutionTargetWithSandboxConfigRow
			expectedHandle string
			fenceSeq       int64
			attemptID      string
		)
		if err := d.c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: mig.TenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
			var err error
			plm, err = q.LockSandboxPlacementByID(ctx, sqlc.LockSandboxPlacementByIDParams{
				TenantID: mig.TenantID,
				ID:       mig.CandidatePlacementID.String,
			})
			if err != nil {
				return err
			}
			dstTarget, err = q.GetExecutionTargetWithSandboxConfig(ctx, sqlc.GetExecutionTargetWithSandboxConfigParams{
				TenantID: mig.TenantID,
				TargetID: mig.DestinationTargetID,
			})
			if err != nil {
				return err
			}
			expectedHandle = strings.TrimSpace(plm.ProviderHandle)
			if plm.FinishedAt.Valid || plm.Role != "active" || plm.TargetID != mig.DestinationTargetID || expectedHandle == "" {
				return errors.New("destination placement is missing active status or persisted provider_handle")
			}
			if !d.sandboxes.DriverSupportsMigrationHandles(dstTarget.SandboxDriver) {
				return fmt.Errorf("%w: destination sandbox driver %q does not support authenticated migration handles",
					ErrMigrationDriverHandleUnsupported, dstTarget.SandboxDriver)
			}
			fenceSeq = max(plm.FenceSeq, 1)
			attemptID = fmt.Sprintf("%s.act.%d", mig.OperationID, fenceSeq)
			return d.c.recordCloudLifecycleAction(ctx, q, audit.CloudResourceLifecycleAction{
				TenantID:          mig.TenantID,
				ActionKind:        audit.CloudActionStart,
				TriggerSource:     audit.TriggerMigrationWorker,
				ActorType:         audit.ActorSystem,
				ActorID:           "migration_worker",
				TargetID:          mig.DestinationTargetID,
				InstanceID:        mig.InstanceID,
				PlacementID:       plm.ID,
				OperationID:       mig.OperationID,
				MigrationID:       mig.ID,
				AttemptID:         attemptID,
				FenceSeq:          fenceSeq,
				ProviderHandle:    expectedHandle,
				BillingState:      audit.BillingStateRunningBilled,
				ReservedCompute:   audit.BoolPtr(true),
				ReservedDiskBytes: optionalDiskBytesPtr(plm.ReservedDiskBytes),
				Outcome:           audit.OutcomeDispatched,
			})
		}); err != nil {
			return err
		}
		var observedHandle string
		if err := d.sandboxes.ExecutePlacementAction(ctx, sandbox.PlacementDispatch{
			Action:                 sandbox.PlacementActionActivateOrWake,
			TenantID:               mig.TenantID,
			TargetID:               mig.DestinationTargetID,
			InstanceID:             mig.InstanceID,
			PlacementID:            mig.CandidatePlacementID.String,
			OperationID:            mig.OperationID,
			MigrationID:            mig.ID,
			AttemptID:              attemptID,
			FenceSeq:               fenceSeq,
			ExpectedDriver:         dstTarget.SandboxDriver,
			ExpectedConfigRevision: dstTarget.ConfigurationRevision,
			CredentialVersionID:    dstTarget.CurrentCredentialVersionID.String,
		}, sandbox.PlacementActionRequest{
			Ensure: &provider.EnsureRequest{
				Instance: provider.Instance{
					ID:        mig.InstanceID,
					TenantID:  mig.TenantID,
					ProjectID: mig.ProjectID.String,
					TargetID:  mig.DestinationTargetID,
				},
				AllowCreateData:        false,
				ExpectedProviderHandle: expectedHandle,
				AttemptID:              attemptID,
				FenceSeq:               uint64(fenceSeq), //nolint:gosec // max(plm.FenceSeq, 1) >= 1
				OnCreatedHandle:        func(h string) { observedHandle = strings.TrimSpace(h) },
			},
		}, func(vctx context.Context, disp sandbox.PlacementDispatch) error {
			return d.verifyMigrationPlacementDispatch(vctx, disp, dispatchVerifyExpectation{
				AllowedPhases:         []string{string(domain.MigrationPhaseActivatingDestination)},
				ExpectedRole:          "active",
				ExpectedGen:           mig.DestinationGeneration,
				ExpectedDriver:        dstTarget.SandboxDriver,
				ExpectedConfigRev:     dstTarget.ConfigurationRevision,
				ExpectedCredVersionID: dstTarget.CurrentCredentialVersionID.String,
				RequireRunning:        true,
			})
		}); err != nil {
			return err
		}
		if observedHandle != expectedHandle {
			return fmt.Errorf("destination activation handle mismatch: observed %q, expected %q", observedHandle, expectedHandle)
		}
		return nil
	}
	if mig.CandidateNodeLeaseID.Valid && mig.CandidateNodeLeaseID.String != "" && mig.DestinationNodeID.Valid && mig.DestinationNodeID.String != "" {
		if d.nodeControl == nil {
			return errors.New("node control is required for destination node activation")
		}
		var lease sqlc.NodeMigrationLease
		if err := d.c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: mig.TenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
			var err error
			lease, err = q.LockNodeMigrationLeaseByID(ctx, sqlc.LockNodeMigrationLeaseByIDParams{
				TenantID: mig.TenantID,
				ID:       mig.CandidateNodeLeaseID.String,
			})
			if err != nil {
				return err
			}
			if lease.FinishedAt.Valid || lease.Role != "CANDIDATE_ACTIVATE" {
				return errors.New("destination node lease is not promoted to CANDIDATE_ACTIVATE")
			}
			outcome := audit.OutcomeDispatched
			if lease.State == "active_running" {
				outcome = audit.OutcomeRetryIdempotentNoop
			}
			return d.c.recordCloudLifecycleAction(ctx, q, audit.CloudResourceLifecycleAction{
				TenantID:        mig.TenantID,
				ActionKind:      audit.CloudActionStart,
				TriggerSource:   audit.TriggerMigrationWorker,
				ActorType:       audit.ActorSystem,
				ActorID:         "migration_worker",
				TargetID:        mig.DestinationTargetID,
				InstanceID:      mig.InstanceID,
				OperationID:     mig.OperationID,
				MigrationID:     mig.ID,
				FenceSeq:        lease.FenceSeq,
				BillingState:    audit.BillingStateRunningBilled,
				ReservedCompute: audit.BoolPtr(true),
				Outcome:         outcome,
			})
		}); err != nil {
			return err
		}
		return d.nodeControl.ActivateNodeCandidate(ctx, mig.DestinationNodeID.String, mig, lease)
	}
	return errors.New("destination candidate reference is missing for activation")
}

func (d *DefaultMigrationDriver) ParkDestinationOffline(ctx context.Context, mig sqlc.InstanceTargetMigration) (domain.CleanBootWatermark, error) {
	if d == nil || d.c == nil || d.c.o.Store == nil {
		return domain.CleanBootWatermark{}, ErrMigrationDriverNotConfigured
	}
	if mig.CandidatePlacementID.Valid && mig.CandidatePlacementID.String != "" {
		if d.sandboxes == nil {
			return domain.CleanBootWatermark{}, errors.New("sandbox router not configured for offline parking")
		}
		var (
			plm       sqlc.SandboxInstancePlacement
			dstTarget sqlc.GetExecutionTargetWithSandboxConfigRow
			fenceSeq  int64
			attemptID string
		)
		if err := d.c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: mig.TenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
			var err error
			plm, err = q.LockSandboxPlacementByID(ctx, sqlc.LockSandboxPlacementByIDParams{
				TenantID: mig.TenantID,
				ID:       mig.CandidatePlacementID.String,
			})
			if err != nil {
				return err
			}
			dstTarget, err = q.GetExecutionTargetWithSandboxConfig(ctx, sqlc.GetExecutionTargetWithSandboxConfigParams{
				TenantID: mig.TenantID,
				TargetID: mig.DestinationTargetID,
			})
			if err != nil {
				return err
			}
			fenceSeq = max(plm.FenceSeq, 1)
			attemptID = fmt.Sprintf("%s.park.%d", mig.OperationID, fenceSeq)
			return d.c.recordCloudLifecycleAction(ctx, q, audit.CloudResourceLifecycleAction{
				TenantID:       mig.TenantID,
				ActionKind:     audit.CloudActionStop,
				TriggerSource:  audit.TriggerMigrationWorker,
				ActorType:      audit.ActorSystem,
				ActorID:        "migration_worker",
				TargetID:       mig.DestinationTargetID,
				InstanceID:     mig.InstanceID,
				PlacementID:    plm.ID,
				OperationID:    mig.OperationID,
				MigrationID:    mig.ID,
				AttemptID:      attemptID,
				FenceSeq:       fenceSeq,
				ProviderHandle: strings.TrimSpace(plm.ProviderHandle),
				Outcome:        audit.OutcomeDispatched,
			})
		}); err != nil {
			return domain.CleanBootWatermark{}, err
		}
		if err := d.sandboxes.ExecutePlacementAction(ctx, sandbox.PlacementDispatch{
			Action:                 sandbox.PlacementActionStopOrDeallocate,
			TenantID:               mig.TenantID,
			TargetID:               mig.DestinationTargetID,
			InstanceID:             mig.InstanceID,
			PlacementID:            mig.CandidatePlacementID.String,
			OperationID:            mig.OperationID,
			MigrationID:            mig.ID,
			AttemptID:              attemptID,
			FenceSeq:               fenceSeq,
			ExpectedDriver:         dstTarget.SandboxDriver,
			ExpectedConfigRevision: dstTarget.ConfigurationRevision,
			CredentialVersionID:    dstTarget.CurrentCredentialVersionID.String,
		}, sandbox.PlacementActionRequest{
			Stop: &provider.StopRequest{
				Instance: provider.Instance{
					ID:        mig.InstanceID,
					TenantID:  mig.TenantID,
					ProjectID: mig.ProjectID.String,
					TargetID:  mig.DestinationTargetID,
				},
				AttemptID:      attemptID,
				FenceSeq:       uint64(fenceSeq), //nolint:gosec // max(plm.FenceSeq, 1) >= 1
				ProviderHandle: strings.TrimSpace(plm.ProviderHandle),
			},
		}, func(vctx context.Context, disp sandbox.PlacementDispatch) error {
			return d.verifyMigrationPlacementDispatch(vctx, disp, dispatchVerifyExpectation{
				AllowedPhases:         []string{string(domain.MigrationPhaseParkingDestination)},
				ExpectedRole:          "active",
				ExpectedGen:           mig.DestinationGeneration,
				ExpectedDriver:        dstTarget.SandboxDriver,
				ExpectedConfigRev:     dstTarget.ConfigurationRevision,
				ExpectedCredVersionID: dstTarget.CurrentCredentialVersionID.String,
				RequireRunning:        true,
			})
		}); err != nil {
			return domain.CleanBootWatermark{}, err
		}
		if d.parkObserver == nil {
			return domain.CleanBootWatermark{}, fmt.Errorf("%w: offline parking requires an observed clean-boot watermark provider", ErrMigrationOfflineParkProofUnsupported)
		}
		wm, err := d.parkObserver.ObserveOfflineParkWatermark(ctx, mig)
		if err != nil {
			return domain.CleanBootWatermark{}, err
		}
		if strings.TrimSpace(wm.ComputeObjectID) == "" || wm.MonotonicBootSeq <= 0 || wm.LastStartedAt.IsZero() {
			return domain.CleanBootWatermark{}, errors.New("observed clean-boot watermark is incomplete")
		}
		return wm, nil
	}
	if mig.CandidateNodeLeaseID.Valid && mig.CandidateNodeLeaseID.String != "" && mig.DestinationNodeID.Valid && mig.DestinationNodeID.String != "" {
		if d.nodeControl == nil {
			return domain.CleanBootWatermark{}, errors.New("node control is required for node offline parking")
		}
		var lease sqlc.NodeMigrationLease
		if err := d.c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: mig.TenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
			var err error
			lease, err = q.LockNodeMigrationLeaseByID(ctx, sqlc.LockNodeMigrationLeaseByIDParams{
				TenantID: mig.TenantID,
				ID:       mig.CandidateNodeLeaseID.String,
			})
			if err != nil {
				return err
			}
			return d.c.recordCloudLifecycleAction(ctx, q, audit.CloudResourceLifecycleAction{
				TenantID:      mig.TenantID,
				ActionKind:    audit.CloudActionStop,
				TriggerSource: audit.TriggerMigrationWorker,
				ActorType:     audit.ActorSystem,
				ActorID:       "migration_worker",
				TargetID:      mig.DestinationTargetID,
				InstanceID:    mig.InstanceID,
				OperationID:   mig.OperationID,
				MigrationID:   mig.ID,
				FenceSeq:      lease.FenceSeq,
				Outcome:       audit.OutcomeDispatched,
			})
		}); err != nil {
			return domain.CleanBootWatermark{}, err
		}
		return d.nodeControl.ParkNodeCandidateOffline(ctx, mig.DestinationNodeID.String, mig, lease)
	}
	return domain.CleanBootWatermark{}, errors.New("destination candidate reference is missing for offline parking")
}

func (d *DefaultMigrationDriver) CleanupCandidate(ctx context.Context, mig sqlc.InstanceTargetMigration) error {
	if d == nil || d.c == nil || d.c.o.Store == nil {
		return nil
	}
	var candidatePlacements []sqlc.SandboxInstancePlacement
	if err := d.c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: mig.TenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		plms, err := q.LockSandboxPlacementsForInstance(ctx, sqlc.LockSandboxPlacementsForInstanceParams{
			TenantID:   mig.TenantID,
			InstanceID: mig.InstanceID,
		})
		if err != nil {
			return err
		}
		for _, p := range plms {
			if p.FinishedAt.Valid {
				continue
			}
			if (mig.CandidatePlacementID.Valid && p.ID == mig.CandidatePlacementID.String) ||
				(p.Role == "migration_candidate" && p.TargetID == mig.DestinationTargetID && p.DataGeneration == mig.DestinationGeneration) {
				candidatePlacements = append(candidatePlacements, p)
			}
		}
		return nil
	}); err != nil {
		return err
	}
	for _, plm := range candidatePlacements {
		providerHandle := strings.TrimSpace(plm.ProviderHandle)
		if plm.CreateOutcomeState == "not_dispatched" && !plm.CreateDispatchedAt.Valid && providerHandle == "" {
			if err := d.c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: mig.TenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
				tag, uerr := tx.Exec(ctx, `
					UPDATE sandbox_instance_placements
					SET cleanup_state = 'deleted_verified',
					    compute_absent_verified_at = now(),
					    finished_at = now(),
					    updated_at = now()
					WHERE tenant_id = $1 AND id = $2 AND role = 'migration_candidate'
					  AND create_outcome_state = 'not_dispatched' AND create_dispatched_at IS NULL
					  AND provider_handle = '' AND finished_at IS NULL`,
					mig.TenantID, plm.ID)
				if uerr != nil {
					return uerr
				}
				if tag.RowsAffected() != 1 {
					return nil
				}
				return d.c.recordCloudLifecycleAction(ctx, q, audit.CloudResourceLifecycleAction{
					TenantID:          mig.TenantID,
					ActionKind:        audit.CloudActionDeleteCompute,
					TriggerSource:     audit.TriggerMigrationWorker,
					ActorType:         audit.ActorSystem,
					ActorID:           "migration_worker",
					TargetID:          plm.TargetID,
					InstanceID:        mig.InstanceID,
					PlacementID:       plm.ID,
					OperationID:       mig.OperationID,
					MigrationID:       mig.ID,
					FenceSeq:          plm.FenceSeq,
					BillingState:      audit.BillingStateDeletedVerified,
					ReservedCompute:   audit.BoolPtr(false),
					ReservedDiskBytes: audit.Int64Ptr(0),
					Outcome:           audit.OutcomeRetryIdempotentNoop,
				})
			}); err != nil {
				return err
			}
			continue
		}
		if d.sandboxes == nil {
			return errors.New("sandbox router not configured for candidate placement cleanup")
		}
		fenceSeq := max(plm.FenceSeq, 1)
		attemptID := fmt.Sprintf("%s.cleanup.%d", mig.OperationID, fenceSeq)
		if err := d.c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: mig.TenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
			if _, uerr := tx.Exec(ctx, `
				UPDATE sandbox_instance_placements
				SET cleanup_state = 'destroying', updated_at = now()
				WHERE tenant_id = $1 AND id = $2 AND role = 'migration_candidate' AND finished_at IS NULL`,
				mig.TenantID, plm.ID); uerr != nil {
				return uerr
			}
			return d.c.recordCloudLifecycleAction(ctx, q, audit.CloudResourceLifecycleAction{
				TenantID:       mig.TenantID,
				ActionKind:     audit.CloudActionPurgeVolumes,
				TriggerSource:  audit.TriggerMigrationWorker,
				ActorType:      audit.ActorSystem,
				ActorID:        "migration_worker",
				TargetID:       plm.TargetID,
				InstanceID:     mig.InstanceID,
				PlacementID:    plm.ID,
				OperationID:    mig.OperationID,
				MigrationID:    mig.ID,
				AttemptID:      attemptID,
				FenceSeq:       fenceSeq,
				ProviderHandle: providerHandle,
				Outcome:        audit.OutcomeDispatched,
			})
		}); err != nil {
			return err
		}
		dstTarget, err := d.loadTargetRow(ctx, mig.TenantID, plm.TargetID)
		if err != nil {
			return err
		}
		instRef := provider.Instance{
			ID:        mig.InstanceID,
			TenantID:  mig.TenantID,
			ProjectID: mig.ProjectID.String,
			TargetID:  plm.TargetID,
		}
		disp := sandbox.PlacementDispatch{
			Action:                 sandbox.PlacementActionDeleteOrPurge,
			TenantID:               mig.TenantID,
			TargetID:               plm.TargetID,
			InstanceID:             mig.InstanceID,
			PlacementID:            plm.ID,
			OperationID:            mig.OperationID,
			MigrationID:            mig.ID,
			AttemptID:              attemptID,
			FenceSeq:               fenceSeq,
			ExpectedDriver:         dstTarget.SandboxDriver,
			ExpectedConfigRevision: dstTarget.ConfigurationRevision,
			CredentialVersionID:    dstTarget.CurrentCredentialVersionID.String,
		}
		verifyFn := func(vctx context.Context, curDisp sandbox.PlacementDispatch) error {
			return d.verifyMigrationPlacementDispatch(vctx, curDisp, dispatchVerifyExpectation{
				AllowedPhases:         []string{string(domain.MigrationPhaseRollbackSource)},
				ExpectedRole:          "migration_candidate",
				ExpectedGen:           mig.DestinationGeneration,
				ExpectedDriver:        dstTarget.SandboxDriver,
				ExpectedConfigRev:     dstTarget.ConfigurationRevision,
				ExpectedCredVersionID: dstTarget.CurrentCredentialVersionID.String,
			})
		}
		if providerHandle == "" {
			discovered, found, derr := d.sandboxes.DiscoverPlacementActionHandle(ctx, disp, instRef, verifyFn)
			if derr != nil {
				return derr
			}
			if found && strings.TrimSpace(discovered) != "" {
				providerHandle = strings.TrimSpace(discovered)
				if perr := d.persistDiscoveredCandidateHandleWithMigration(ctx, mig, plm.TargetID, plm.ID, fenceSeq, providerHandle); perr != nil {
					return perr
				}
			}
		}
		var discoveredInDelete string
		delErr := d.sandboxes.ExecutePlacementAction(ctx, disp, sandbox.PlacementActionRequest{
			Delete: &provider.DeleteRequest{
				Instance:       instRef,
				AttemptID:      attemptID,
				FenceSeq:       uint64(fenceSeq), //nolint:gosec // max(plm.FenceSeq, 1) >= 1
				Rebuild:        true,
				ProviderHandle: providerHandle,
				OnDiscoveredHandle: func(h string) {
					if trimmed := strings.TrimSpace(h); trimmed != "" {
						discoveredInDelete = trimmed
					}
				},
			},
		}, verifyFn)
		if errors.Is(delErr, provider.ErrDiscoveredHandleRequiresPersist) {
			if discoveredInDelete == "" {
				return delErr
			}
			if perr := d.persistDiscoveredCandidateHandleWithMigration(ctx, mig, plm.TargetID, plm.ID, fenceSeq, discoveredInDelete); perr != nil {
				return perr
			}
			providerHandle = discoveredInDelete
			delErr = d.sandboxes.ExecutePlacementAction(ctx, disp, sandbox.PlacementActionRequest{
				Delete: &provider.DeleteRequest{
					Instance:       instRef,
					AttemptID:      attemptID,
					FenceSeq:       uint64(fenceSeq), //nolint:gosec // max(plm.FenceSeq, 1) >= 1
					Rebuild:        true,
					ProviderHandle: providerHandle,
				},
			}, verifyFn)
		}
		if delErr != nil {
			return delErr
		}
		absent, err := d.sandboxes.VerifyPlacementActionAbsent(ctx, disp, instRef, providerHandle, verifyFn)
		if err != nil {
			return err
		}
		if !absent {
			return fmt.Errorf("candidate sandbox %s (handle=%q) is still present after delete; awaiting verified absence", plm.ID, providerHandle)
		}
		if err := d.c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: mig.TenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
			tag, uerr := tx.Exec(ctx, `
				UPDATE sandbox_instance_placements
				SET cleanup_state = 'deleted_verified',
				    compute_absent_verified_at = now(),
				    finished_at = now(),
				    updated_at = now()
				WHERE tenant_id = $1 AND id = $2 AND role = 'migration_candidate'
				  AND cleanup_state = 'destroying'
				  AND provider_handle = $3
				  AND fence_seq = $4
				  AND finished_at IS NULL`,
				mig.TenantID, plm.ID, providerHandle, plm.FenceSeq)
			if uerr != nil {
				return uerr
			}
			if tag.RowsAffected() != 1 {
				return fmt.Errorf("candidate placement %s mutated concurrently before deleted_verified commit", plm.ID)
			}
			actionKind := audit.CloudActionPurgeVolumes
			outcome := audit.OutcomeSucceeded
			if providerHandle == "" {
				actionKind = audit.CloudActionReconcileUnknown
				outcome = audit.OutcomeReconciledAbsent
			}
			return d.c.recordCloudLifecycleAction(ctx, q, audit.CloudResourceLifecycleAction{
				TenantID:          mig.TenantID,
				ActionKind:        actionKind,
				TriggerSource:     audit.TriggerMigrationWorker,
				ActorType:         audit.ActorSystem,
				ActorID:           "migration_worker",
				TargetID:          plm.TargetID,
				InstanceID:        mig.InstanceID,
				PlacementID:       plm.ID,
				OperationID:       mig.OperationID,
				MigrationID:       mig.ID,
				AttemptID:         attemptID,
				FenceSeq:          fenceSeq,
				ProviderHandle:    providerHandle,
				BillingState:      audit.BillingStateDeletedVerified,
				ReservedCompute:   audit.BoolPtr(false),
				ReservedDiskBytes: audit.Int64Ptr(0),
				Outcome:           outcome,
			})
		}); err != nil {
			return err
		}
	}

	var candidateLeases []sqlc.NodeMigrationLease
	if err := d.c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: mig.TenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		leases, err := q.LockNodeMigrationLeasesForMigration(ctx, sqlc.LockNodeMigrationLeasesForMigrationParams{
			TenantID:    mig.TenantID,
			MigrationID: mig.ID,
		})
		if err != nil {
			return err
		}
		for _, l := range leases {
			if l.FinishedAt.Valid && l.ProvisionBarrierDrained {
				continue
			}
			if (mig.CandidateNodeLeaseID.Valid && l.ID == mig.CandidateNodeLeaseID.String) ||
				l.Role == "CANDIDATE_RESTORE_ONLY" || l.Role == "CANDIDATE_ACTIVATE" ||
				(l.Role == "RETIRED_SOURCE_CLEANUP" && l.TargetID == mig.DestinationTargetID) {
				candidateLeases = append(candidateLeases, l)
			}
		}
		return nil
	}); err != nil {
		return err
	}
	for _, lease := range candidateLeases {
		if d.nodeControl == nil {
			return errors.New("node control is required for candidate node cleanup")
		}
		if err := d.nodeControl.CleanupNodeCandidate(ctx, lease.NodeID, mig, lease); err != nil {
			return err
		}
	}
	return nil
}

func (d *DefaultMigrationDriver) RestoreSourceAfterRollback(ctx context.Context, mig sqlc.InstanceTargetMigration) (MigrationRollbackResult, error) {
	if d == nil || d.c == nil || d.c.o.Store == nil {
		return MigrationRollbackResult{}, nil
	}
	var (
		lockedMig           sqlc.InstanceTargetMigration
		leases              []sqlc.NodeMigrationLease
		hasSourceFreezeInfo bool
	)
	if err := d.c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: mig.TenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		var err error
		lockedMig, err = q.LockInstanceTargetMigration(ctx, sqlc.LockInstanceTargetMigrationParams{
			TenantID: mig.TenantID,
			ID:       mig.ID,
		})
		if err != nil {
			return err
		}
		leases, err = q.LockNodeMigrationLeasesForMigration(ctx, sqlc.LockNodeMigrationLeasesForMigrationParams{
			TenantID:    mig.TenantID,
			MigrationID: mig.ID,
		})
		return err
	}); err != nil {
		return MigrationRollbackResult{}, err
	}

	for _, l := range leases {
		if l.Role == "SOURCE_CUTOVER_SEAL_VERIFY" || l.Role == "SOURCE_TEMP_CAPTURE" {
			hasSourceFreezeInfo = true
		}
		if l.State == "quarantined_post_cutover_modified" {
			continue
		}
		if l.FinishedAt.Valid {
			if l.Role == "SOURCE_CUTOVER_SEAL_VERIFY" && l.State == "seal_released_terminal" &&
				!l.ProvisionBarrierDrained && mig.SourceNodeID.Valid && l.NodeID == mig.SourceNodeID.String {
				if d.nodeControl == nil {
					return MigrationRollbackResult{}, errors.New("node control is required to complete source seal lease revoke on rollback")
				}
				if err := d.nodeControl.SyncNodeMigrationLease(ctx, mig.SourceNodeID.String, l, true); err != nil {
					return MigrationRollbackResult{}, err
				}
			}
			continue
		}
		if l.Role == "SOURCE_CUTOVER_SEAL_VERIFY" && mig.SourceNodeID.Valid && l.NodeID == mig.SourceNodeID.String {
			if d.nodeControl == nil {
				return MigrationRollbackResult{}, errors.New("node control is required to release source volume seal on rollback")
			}
			if err := d.nodeControl.ReleaseNodeSourceVolumeSeal(ctx, mig.SourceNodeID.String, lockedMig, l); err != nil {
				return MigrationRollbackResult{}, err
			}
		}
	}

	sourceWasFrozen := lockedMig.SourceTempCaptureState != "none" || lockedMig.SourcePostCaptureStoppedAt.Valid || hasSourceFreezeInfo
	priorState := domain.InstanceState(lockedMig.SourcePriorState)
	if priorState != domain.StateRunning {
		if priorState == domain.StateStopped || priorState == domain.StateHibernated {
			return MigrationRollbackResult{VerifiedState: priorState}, nil
		}
		return MigrationRollbackResult{VerifiedState: domain.StateStopped}, nil
	}

	srcTarget, err := d.loadTargetRow(ctx, lockedMig.TenantID, lockedMig.SourceTargetID)
	if err != nil {
		return MigrationRollbackResult{}, err
	}
	if srcTarget.Type != "sandbox" {
		if !sourceWasFrozen {
			return MigrationRollbackResult{VerifiedState: domain.StateRunning}, nil
		}
		if lockedMig.SourceTempCaptureState == "stopped_verified" || lockedMig.SourcePostCaptureStoppedAt.Valid {
			return MigrationRollbackResult{VerifiedState: domain.StateStopped}, nil
		}
		return MigrationRollbackResult{}, errors.New("source node state is unverified after interrupted freeze")
	}

	if d.sandboxes == nil {
		if !sourceWasFrozen {
			return MigrationRollbackResult{VerifiedState: domain.StateRunning}, nil
		}
		return MigrationRollbackResult{}, errors.New("sandbox router is required to verify or restore frozen sandbox source on rollback")
	}
	if !sourceWasFrozen {
		state, ierr := d.inspectSourceSandboxStateOnRollback(ctx, lockedMig, srcTarget)
		if ierr != nil {
			return MigrationRollbackResult{}, ierr
		}
		switch state {
		case sandbox.HandleStateRunning:
			return MigrationRollbackResult{VerifiedState: domain.StateRunning}, nil
		case sandbox.HandleStateStopped:
			restartErr := d.tryRestartSourceSandboxOnRollback(ctx, lockedMig, srcTarget)
			afterState, aerr := d.inspectSourceSandboxStateOnRollback(ctx, lockedMig, srcTarget)
			if aerr == nil {
				switch afterState {
				case sandbox.HandleStateRunning:
					return MigrationRollbackResult{VerifiedState: domain.StateRunning}, nil
				case sandbox.HandleStateStopped:
					return MigrationRollbackResult{VerifiedState: domain.StateStopped}, nil
				}
			}
			if restartErr != nil {
				return MigrationRollbackResult{}, restartErr
			}
			return MigrationRollbackResult{}, fmt.Errorf("source sandbox state unresolved after rollback restart (state=%q, inspectErr=%v)", afterState, aerr)
		default:
			return MigrationRollbackResult{}, fmt.Errorf("source sandbox handle state %q is not stably running or stopped on rollback", state)
		}
	}

	restartErr := d.tryRestartSourceSandboxOnRollback(ctx, lockedMig, srcTarget)
	afterState, ierr := d.inspectSourceSandboxStateOnRollback(ctx, lockedMig, srcTarget)
	if ierr == nil {
		switch afterState {
		case sandbox.HandleStateRunning:
			return MigrationRollbackResult{VerifiedState: domain.StateRunning}, nil
		case sandbox.HandleStateStopped:
			return MigrationRollbackResult{VerifiedState: domain.StateStopped}, nil
		}
	}
	if restartErr != nil {
		return MigrationRollbackResult{}, restartErr
	}
	return MigrationRollbackResult{}, fmt.Errorf("source sandbox state not confirmed running after rollback restart (state=%q, inspectErr=%v)", afterState, ierr)
}

func (d *DefaultMigrationDriver) inspectSourceSandboxStateOnRollback(
	ctx context.Context,
	mig sqlc.InstanceTargetMigration,
	srcTarget sqlc.GetExecutionTargetWithSandboxConfigRow,
) (sandbox.HandleState, error) {
	srcPlm, err := d.findActiveSourcePlacement(ctx, mig)
	if err != nil {
		return sandbox.HandleStateUnknown, err
	}
	srcHandle := strings.TrimSpace(srcPlm.ProviderHandle)
	if srcHandle == "" {
		return sandbox.HandleStateUnknown, errors.New("source placement missing provider_handle for rollback state inspection")
	}
	fenceSeq := max(srcPlm.FenceSeq, 1)
	attemptID := fmt.Sprintf("%s.restore.%d", mig.OperationID, fenceSeq)
	srcInst := provider.Instance{
		ID:        mig.InstanceID,
		TenantID:  mig.TenantID,
		ProjectID: mig.ProjectID.String,
		TargetID:  mig.SourceTargetID,
	}
	disp := sandbox.PlacementDispatch{
		Action:                 sandbox.PlacementActionStopOrDeallocate,
		TenantID:               mig.TenantID,
		TargetID:               mig.SourceTargetID,
		InstanceID:             mig.InstanceID,
		PlacementID:            srcPlm.ID,
		OperationID:            mig.OperationID,
		MigrationID:            mig.ID,
		AttemptID:              attemptID,
		FenceSeq:               fenceSeq,
		ExpectedDriver:         srcTarget.SandboxDriver,
		ExpectedConfigRevision: srcTarget.ConfigurationRevision,
		CredentialVersionID:    srcTarget.CurrentCredentialVersionID.String,
	}
	return d.sandboxes.InspectPlacementHandleState(ctx, disp, srcInst, srcHandle, func(vctx context.Context, curDisp sandbox.PlacementDispatch) error {
		return d.verifyMigrationPlacementDispatch(vctx, curDisp, dispatchVerifyExpectation{
			AllowedPhases:         []string{string(domain.MigrationPhaseRollbackSource)},
			ExpectedRole:          "active",
			ExpectedGen:           mig.SourceGeneration,
			ExpectedDriver:        srcTarget.SandboxDriver,
			ExpectedConfigRev:     srcTarget.ConfigurationRevision,
			ExpectedCredVersionID: srcTarget.CurrentCredentialVersionID.String,
		})
	})
}

func (d *DefaultMigrationDriver) tryRestartSourceSandboxOnRollback(
	ctx context.Context,
	mig sqlc.InstanceTargetMigration,
	srcTarget sqlc.GetExecutionTargetWithSandboxConfigRow,
) error {
	var (
		srcPlm         sqlc.SandboxInstancePlacement
		expectedHandle string
		fenceSeq       int64
		attemptID      string
	)
	if err := d.c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: mig.TenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		plms, err := q.LockSandboxPlacementsForInstance(ctx, sqlc.LockSandboxPlacementsForInstanceParams{
			TenantID:   mig.TenantID,
			InstanceID: mig.InstanceID,
		})
		if err != nil {
			return err
		}
		found := false
		for _, p := range plms {
			if !p.FinishedAt.Valid && p.Role == "active" && p.TargetID == mig.SourceTargetID &&
				p.DataGeneration == mig.SourceGeneration && strings.TrimSpace(p.ProviderHandle) != "" {
				srcPlm = p
				found = true
				break
			}
		}
		if !found {
			return errors.New("active source sandbox placement missing or generation mismatch")
		}
		expectedHandle = strings.TrimSpace(srcPlm.ProviderHandle)
		if expectedHandle == "" {
			return errors.New("source placement missing provider_handle for rollback restart")
		}
		if !d.sandboxes.DriverSupportsMigrationHandles(srcTarget.SandboxDriver) {
			return fmt.Errorf("%w: source sandbox driver %q does not support handle-bound rollback restart",
				ErrMigrationDriverHandleUnsupported, srcTarget.SandboxDriver)
		}
		fenceSeq = max(srcPlm.FenceSeq, 1)
		attemptID = fmt.Sprintf("%s.restore.%d", mig.OperationID, fenceSeq)
		return d.c.recordCloudLifecycleAction(ctx, q, audit.CloudResourceLifecycleAction{
			TenantID:          mig.TenantID,
			ActionKind:        audit.CloudActionStart,
			TriggerSource:     audit.TriggerMigrationWorker,
			ActorType:         audit.ActorSystem,
			ActorID:           "migration_worker",
			TargetID:          mig.SourceTargetID,
			InstanceID:        mig.InstanceID,
			PlacementID:       srcPlm.ID,
			OperationID:       mig.OperationID,
			MigrationID:       mig.ID,
			AttemptID:         attemptID,
			FenceSeq:          fenceSeq,
			ProviderHandle:    expectedHandle,
			BillingState:      audit.BillingStateRunningBilled,
			ReservedCompute:   audit.BoolPtr(true),
			ReservedDiskBytes: optionalDiskBytesPtr(srcPlm.ReservedDiskBytes),
			Outcome:           audit.OutcomeDispatched,
		})
	}); err != nil {
		return err
	}
	var observedHandle string
	if err := d.sandboxes.ExecutePlacementAction(ctx, sandbox.PlacementDispatch{
		Action:                 sandbox.PlacementActionActivateOrWake,
		TenantID:               mig.TenantID,
		TargetID:               mig.SourceTargetID,
		InstanceID:             mig.InstanceID,
		PlacementID:            srcPlm.ID,
		OperationID:            mig.OperationID,
		MigrationID:            mig.ID,
		AttemptID:              attemptID,
		FenceSeq:               fenceSeq,
		ExpectedDriver:         srcTarget.SandboxDriver,
		ExpectedConfigRevision: srcTarget.ConfigurationRevision,
		CredentialVersionID:    srcTarget.CurrentCredentialVersionID.String,
	}, sandbox.PlacementActionRequest{
		Ensure: &provider.EnsureRequest{
			Instance: provider.Instance{
				ID:        mig.InstanceID,
				TenantID:  mig.TenantID,
				ProjectID: mig.ProjectID.String,
				TargetID:  mig.SourceTargetID,
			},
			AllowCreateData:        false,
			ExpectedProviderHandle: expectedHandle,
			AttemptID:              attemptID,
			FenceSeq:               uint64(fenceSeq), //nolint:gosec // max(srcPlm.FenceSeq, 1) >= 1
			OnCreatedHandle:        func(h string) { observedHandle = strings.TrimSpace(h) },
		},
	}, func(vctx context.Context, disp sandbox.PlacementDispatch) error {
		return d.verifyMigrationPlacementDispatch(vctx, disp, dispatchVerifyExpectation{
			AllowedPhases:         []string{string(domain.MigrationPhaseRollbackSource)},
			ExpectedRole:          "active",
			ExpectedGen:           mig.SourceGeneration,
			ExpectedDriver:        srcTarget.SandboxDriver,
			ExpectedConfigRev:     srcTarget.ConfigurationRevision,
			ExpectedCredVersionID: srcTarget.CurrentCredentialVersionID.String,
		})
	}); err != nil {
		return err
	}
	if observedHandle != expectedHandle {
		return fmt.Errorf("rollback source restart handle mismatch: observed %q, expected %q", observedHandle, expectedHandle)
	}
	return nil
}

type dispatchVerifyExpectation struct {
	AllowedPhases         []string
	ExpectedRole          string
	ExpectedGen           int32
	ExpectedDriver        string
	ExpectedConfigRev     int64
	ExpectedCredVersionID string
	CheckAdmission        bool
	RequireRunning        bool
}

func (d *DefaultMigrationDriver) verifyMigrationPlacementDispatch(
	ctx context.Context,
	disp sandbox.PlacementDispatch,
	exp dispatchVerifyExpectation,
) error {
	if disp.PlacementID == "" || disp.MigrationID == "" || disp.OperationID == "" || disp.FenceSeq <= 0 {
		return errors.New("migration placement dispatch missing placement_id, migration_id, operation_id, or positive fence_seq")
	}
	return d.c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: disp.TenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		ps, err := q.LockPlatformSettingsForShare(ctx)
		if err != nil {
			return err
		}
		inst, err := q.LockInstance(ctx, sqlc.LockInstanceParams{
			TenantID: disp.TenantID,
			ID:       disp.InstanceID,
		})
		if err != nil {
			return err
		}
		if !inst.ActiveMigrationID.Valid || inst.ActiveMigrationID.String != disp.MigrationID {
			return errors.New("instance active_migration_id does not match dispatch migration")
		}
		mig, err := q.LockInstanceTargetMigration(ctx, sqlc.LockInstanceTargetMigrationParams{
			TenantID: disp.TenantID,
			ID:       disp.MigrationID,
		})
		if err != nil {
			return err
		}
		if mig.CompletedAt.Valid || mig.OperationID != disp.OperationID {
			return errors.New("migration is completed or operation mismatch")
		}
		if len(exp.AllowedPhases) > 0 && !slices.Contains(exp.AllowedPhases, mig.Phase) {
			return fmt.Errorf("migration phase %q not allowed for dispatch", mig.Phase)
		}
		op, err := q.LockOperation(ctx, sqlc.LockOperationParams{
			TenantID: disp.TenantID,
			ID:       disp.OperationID,
		})
		if err != nil {
			return err
		}
		if exp.RequireRunning && (op.Status != OpStatusRunning || op.CancelRequestedAt.Valid) {
			return errors.New("migration operation is no longer running or has been cancelled")
		}
		plm, err := q.LockSandboxPlacementByID(ctx, sqlc.LockSandboxPlacementByIDParams{
			TenantID: disp.TenantID,
			ID:       disp.PlacementID,
		})
		if err != nil {
			return err
		}
		if plm.FinishedAt.Valid || plm.InstanceID != disp.InstanceID || plm.TargetID != disp.TargetID {
			return errors.New("placement is no longer valid for dispatch")
		}
		if exp.ExpectedRole != "" && plm.Role != exp.ExpectedRole {
			return fmt.Errorf("placement role %q != expected %q", plm.Role, exp.ExpectedRole)
		}
		if exp.ExpectedGen > 0 && plm.DataGeneration != exp.ExpectedGen {
			return fmt.Errorf("placement generation %d != expected %d", plm.DataGeneration, exp.ExpectedGen)
		}
		if plm.FenceSeq != disp.FenceSeq {
			return fmt.Errorf("placement fence_seq %d != dispatch fence %d", plm.FenceSeq, disp.FenceSeq)
		}
		tgt, terr := q.GetExecutionTargetWithSandboxConfig(ctx, sqlc.GetExecutionTargetWithSandboxConfigParams{
			TenantID: disp.TenantID,
			TargetID: disp.TargetID,
		})
		if terr != nil {
			return terr
		}
		if disp.ResolvedDriver != tgt.SandboxDriver {
			return fmt.Errorf("resolved sandbox driver %q != live target driver %q", disp.ResolvedDriver, tgt.SandboxDriver)
		}
		if disp.ResolvedConfigRevision != tgt.ConfigurationRevision {
			return fmt.Errorf("resolved configuration_revision %d != live target configuration_revision %d", disp.ResolvedConfigRevision, tgt.ConfigurationRevision)
		}
		if tgt.CurrentCredentialVersionID.Valid && tgt.CurrentCredentialVersionID.String != "" &&
			disp.ResolvedCredentialVersionID != tgt.CurrentCredentialVersionID.String {
			return fmt.Errorf("resolved credential_version_id %q != live target credential_version_id %q",
				disp.ResolvedCredentialVersionID, tgt.CurrentCredentialVersionID.String)
		}
		if exp.ExpectedDriver != "" && tgt.SandboxDriver != exp.ExpectedDriver {
			return errors.New("destination sandbox driver changed before dispatch")
		}
		if exp.ExpectedConfigRev > 0 && tgt.ConfigurationRevision != exp.ExpectedConfigRev {
			return errors.New("destination sandbox configuration_revision changed before dispatch")
		}
		if exp.ExpectedCredVersionID != "" && tgt.CurrentCredentialVersionID.String != exp.ExpectedCredVersionID {
			return errors.New("destination sandbox credential_version_id changed before dispatch")
		}
		if exp.CheckAdmission || placementActionRequiresAdmission(disp.Action) {
			if aerr := d.checkLiveSandboxDestinationAdmission(ctx, q, tgt, ps.QuarantinedDrivers); aerr != nil {
				return aerr
			}
		}
		return nil
	})
}

func placementActionRequiresAdmission(action sandbox.PlacementAction) bool {
	switch action {
	case sandbox.PlacementActionCreateHop,
		sandbox.PlacementActionCandidateProvision,
		sandbox.PlacementActionActivateOrWake,
		sandbox.PlacementActionOfflineTempCapture,
		sandbox.PlacementActionDrainReleaseCleanFreeze:
		return true
	default:
		return false
	}
}

func (d *DefaultMigrationDriver) persistDiscoveredCandidateHandle(ctx context.Context, tenantID, plmID, discoveredHandle string) error {
	return d.persistDiscoveredCandidateHandleWithMigration(ctx, sqlc.InstanceTargetMigration{TenantID: tenantID}, "", plmID, 0, discoveredHandle)
}

func (d *DefaultMigrationDriver) persistDiscoveredCandidateHandleWithMigration(
	ctx context.Context,
	mig sqlc.InstanceTargetMigration,
	targetID, plmID string,
	fenceSeq int64,
	discoveredHandle string,
) error {
	handle := strings.TrimSpace(discoveredHandle)
	if handle == "" {
		return nil
	}
	return d.c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: mig.TenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			UPDATE sandbox_instance_placements
			SET provider_handle = $3, updated_at = now()
			WHERE tenant_id = $1 AND id = $2 AND role = 'migration_candidate'
			  AND provider_handle = '' AND finished_at IS NULL`,
			mig.TenantID, plmID, handle)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 1 {
			return d.c.recordCloudLifecycleAction(ctx, q, audit.CloudResourceLifecycleAction{
				TenantID:        mig.TenantID,
				ActionKind:      audit.CloudActionReconcileUnknown,
				TriggerSource:   audit.TriggerMigrationWorker,
				ActorType:       audit.ActorSystem,
				ActorID:         "migration_worker",
				TargetID:        targetID,
				InstanceID:      mig.InstanceID,
				PlacementID:     plmID,
				OperationID:     mig.OperationID,
				MigrationID:     mig.ID,
				FenceSeq:        fenceSeq,
				ProviderHandle:  handle,
				BillingState:    audit.BillingStateRunningBilled,
				ReservedCompute: audit.BoolPtr(true),
				Outcome:         audit.OutcomeReconciledLateArrival,
			})
		}
		cur, lerr := q.LockSandboxPlacementByID(ctx, sqlc.LockSandboxPlacementByIDParams{
			TenantID: mig.TenantID,
			ID:       plmID,
		})
		if lerr != nil {
			return lerr
		}
		if !cur.FinishedAt.Valid && cur.Role == "migration_candidate" && strings.TrimSpace(cur.ProviderHandle) == handle {
			return nil
		}
		return fmt.Errorf("candidate placement %s provider_handle conflict (live=%q, discovered=%q, finished=%v)",
			plmID, strings.TrimSpace(cur.ProviderHandle), handle, cur.FinishedAt.Valid)
	})
}

func (d *DefaultMigrationDriver) waitForSandboxHandleStopped(
	ctx context.Context,
	disp sandbox.PlacementDispatch,
	inst provider.Instance,
	providerHandle string,
	verify sandbox.PlacementDispatchVerifier,
) error {
	pollInterval := d.stopPollInterval
	if pollInterval <= 0 {
		pollInterval = 100 * time.Millisecond
	}
	pollTimeout := d.stopPollTimeout
	if pollTimeout <= 0 {
		pollTimeout = 15 * time.Second
	}
	waitCtx, cancel := context.WithTimeout(ctx, pollTimeout)
	defer cancel()
	for {
		state, err := d.sandboxes.InspectPlacementHandleState(waitCtx, disp, inst, providerHandle, verify)
		if err != nil {
			return err
		}
		switch state {
		case sandbox.HandleStateStopped:
			return nil
		case sandbox.HandleStateAbsent:
			return fmt.Errorf("source sandbox handle %s disappeared before stop was verified", providerHandle)
		case sandbox.HandleStateFailed:
			return fmt.Errorf("source sandbox handle %s entered failed state during stop", providerHandle)
		}
		select {
		case <-waitCtx.Done():
			return fmt.Errorf("timed out waiting for source sandbox handle %s to reach stopped state (last=%q): %w", providerHandle, state, waitCtx.Err())
		case <-time.After(pollInterval):
		}
	}
}

func formatBoundRestoreProof(jobID, snapshotID, candidateRefID, providerHandle string, generation int32) string {
	enc := func(s string) string {
		return base64.RawURLEncoding.EncodeToString([]byte(strings.TrimSpace(s)))
	}
	return fmt.Sprintf("v2|%s|%s|%s|%s|%d",
		enc(jobID),
		enc(snapshotID),
		enc(candidateRefID),
		enc(providerHandle),
		generation)
}

func verifyBoundRestoreProof(stored, snapshotID, candidateRefID, providerHandle string, generation int32) bool {
	stored = strings.TrimSpace(stored)
	if stored == "" {
		return false
	}
	parts := strings.Split(stored, "|")
	if len(parts) != 6 || parts[0] != "v2" {
		return false
	}
	dec := func(s string) (string, bool) {
		b, err := base64.RawURLEncoding.DecodeString(s)
		if err != nil {
			return "", false
		}
		return string(b), true
	}
	jobID, ok1 := dec(parts[1])
	snap, ok2 := dec(parts[2])
	refID, ok3 := dec(parts[3])
	handle, ok4 := dec(parts[4])
	gen, err := strconv.ParseInt(parts[5], 10, 32)
	if !ok1 || !ok2 || !ok3 || !ok4 || err != nil || strings.TrimSpace(jobID) == "" || int32(gen) != generation {
		return false
	}
	return snap == strings.TrimSpace(snapshotID) &&
		refID == strings.TrimSpace(candidateRefID) &&
		handle == strings.TrimSpace(providerHandle)
}

func (d *DefaultMigrationDriver) checkLiveSandboxDestinationAdmission(
	ctx context.Context,
	q *sqlc.Queries,
	tgt sqlc.GetExecutionTargetWithSandboxConfigRow,
	quarantinedRaw []byte,
) error {
	if tgt.Type != "sandbox" {
		return nil
	}
	if strings.TrimSpace(tgt.SandboxDriver) == "" {
		return errors.New("SANDBOX_CONFIG_MISSING")
	}
	var quarantined []string
	if len(quarantinedRaw) > 0 {
		if err := json.Unmarshal(quarantinedRaw, &quarantined); err != nil {
			return fmt.Errorf("decode quarantined_drivers: %w", err)
		}
	}
	if err := domain.CheckTargetDriverAdmission(tgt.SandboxDriver, d.c.productionMode, quarantined, !d.c.productionMode); err != nil {
		return err
	}
	if tgt.SandboxDriver == domain.SandboxDriverComputeSDK {
		cfg, err := q.GetTargetSandboxConfig(ctx, sqlc.GetTargetSandboxConfigParams{
			TenantID: tgt.TenantID,
			TargetID: tgt.ID,
		})
		if err != nil {
			return err
		}
		var extra map[string]string
		if len(cfg.ExtraOptions) > 0 {
			if err := json.Unmarshal(cfg.ExtraOptions, &extra); err != nil {
				return errors.New("invalid computesdk extra_options")
			}
		}
		if err := domain.ValidateComputeSDKSubProvider(extra["sub_provider"], d.c.productionMode, quarantined); err != nil {
			return err
		}
	}
	return nil
}

func (d *DefaultMigrationDriver) verifySnapshotAvailable(
	ctx context.Context,
	tenantID, instanceID, snapshotID string,
	minCreatedAt time.Time,
) error {
	return d.c.o.Store.WithScope(ctx, store.Scope{TenantID: tenantID, ReadOnly: true}, func(q *sqlc.Queries) error {
		snap, err := q.GetSnapshotByID(ctx, sqlc.GetSnapshotByIDParams{
			TenantID: tenantID,
			ID:       snapshotID,
		})
		if err != nil {
			return err
		}
		if snap.InstanceID != instanceID || snap.Status != "available" {
			return errors.New("snapshot is unavailable or belongs to another instance")
		}
		if !minCreatedAt.IsZero() && snap.CreatedAt.Valid && snap.CreatedAt.Time.Before(minCreatedAt) {
			return errors.New("fresh_capture snapshot predates migration creation")
		}
		return nil
	})
}

func (d *DefaultMigrationDriver) findActiveSourcePlacement(ctx context.Context, mig sqlc.InstanceTargetMigration) (sqlc.SandboxInstancePlacement, error) {
	var found sqlc.SandboxInstancePlacement
	err := d.c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: mig.TenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		plms, err := q.LockSandboxPlacementsForInstance(ctx, sqlc.LockSandboxPlacementsForInstanceParams{
			TenantID:   mig.TenantID,
			InstanceID: mig.InstanceID,
		})
		if err != nil {
			return err
		}
		for _, p := range plms {
			if !p.FinishedAt.Valid && p.Role == "active" && p.TargetID == mig.SourceTargetID &&
				p.DataGeneration == mig.SourceGeneration && strings.TrimSpace(p.ProviderHandle) != "" {
				found = p
				return nil
			}
		}
		return errors.New("active source sandbox placement missing or generation mismatch")
	})
	return found, err
}

func (d *DefaultMigrationDriver) verifyCandidateReadyForCutover(ctx context.Context, mig sqlc.InstanceTargetMigration) error {
	return d.c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: mig.TenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		lockedMig, err := q.LockInstanceTargetMigration(ctx, sqlc.LockInstanceTargetMigrationParams{
			TenantID: mig.TenantID,
			ID:       mig.ID,
		})
		if err != nil {
			return err
		}
		if lockedMig.CompletedAt.Valid {
			return errors.New("migration is already completed")
		}
		if !lockedMig.SourceCleanSnapshotID.Valid || lockedMig.SourceCleanSnapshotID.String == "" {
			return errors.New("source_clean_snapshot_id missing prior to cutover verification")
		}
		snapID := lockedMig.SourceCleanSnapshotID.String
		if lockedMig.CandidateNodeLeaseID.Valid && lockedMig.CandidateNodeLeaseID.String != "" {
			if strings.TrimSpace(lockedMig.VerifiedRestoreJobID) == "" || lockedMig.CandidateRestoreSeq <= 0 {
				return errors.New("candidate node restore proof is missing prior to cutover")
			}
			lease, err := q.LockNodeMigrationLeaseByID(ctx, sqlc.LockNodeMigrationLeaseByIDParams{
				TenantID: lockedMig.TenantID,
				ID:       lockedMig.CandidateNodeLeaseID.String,
			})
			if err != nil {
				return err
			}
			if lease.FinishedAt.Valid || lease.Role != "CANDIDATE_RESTORE_ONLY" || lease.State != "active_restore" ||
				lease.TargetID != lockedMig.DestinationTargetID || !lockedMig.DestinationNodeID.Valid || lease.NodeID != lockedMig.DestinationNodeID.String {
				return errors.New("candidate node lease is not in verified active_restore state")
			}
			if !verifyBoundRestoreProof(lockedMig.VerifiedRestoreJobID, snapID, lease.ID, "", lockedMig.DestinationGeneration) {
				return errors.New("candidate node restore proof does not match current candidate lease or generation")
			}
			return nil
		}
		if lockedMig.CandidatePlacementID.Valid && lockedMig.CandidatePlacementID.String != "" {
			if strings.TrimSpace(lockedMig.VerifiedRestoreJobID) == "" || lockedMig.CandidateRestoreSeq <= 0 {
				return errors.New("candidate sandbox restore proof is missing prior to cutover")
			}
			plm, err := q.LockSandboxPlacementByID(ctx, sqlc.LockSandboxPlacementByIDParams{
				TenantID: lockedMig.TenantID,
				ID:       lockedMig.CandidatePlacementID.String,
			})
			if err != nil {
				return err
			}
			handle := strings.TrimSpace(plm.ProviderHandle)
			if plm.FinishedAt.Valid || plm.Role != "migration_candidate" || plm.TargetID != lockedMig.DestinationTargetID ||
				plm.DataGeneration != lockedMig.DestinationGeneration || plm.CreateOutcomeState != "created_verified" || handle == "" {
				return errors.New("candidate sandbox placement is not ready for cutover")
			}
			if !verifyBoundRestoreProof(lockedMig.VerifiedRestoreJobID, snapID, plm.ID, handle, lockedMig.DestinationGeneration) {
				return errors.New("candidate sandbox restore proof does not match current placement handle or generation")
			}
			return nil
		}
		return errors.New("candidate reference missing for cutover verification")
	})
}
