package lifecycle

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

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
	ErrMigrationNodeCleanupUnsupported      = errors.New("MIGRATION_NODE_CLEANUP_UNSUPPORTED")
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
	if t == nil || t.c == nil || t.c.o.Nodes == nil {
		return errors.New("tunnel node control is not configured")
	}
	if lease.FenceSeq <= 0 {
		return errors.New("migration lease fence_seq must be positive")
	}
	fenceSeq := uint64(lease.FenceSeq)
	msg := &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_SyncMigrationLease{
			SyncMigrationLease: &tunnelv1.SyncMigrationLease{
				RequestId:          fmt.Sprintf("sync_%s_%d_%t", lease.ID, lease.FenceSeq, revoke),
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
	return t.c.SendControl(ctx, nodeID, msg)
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
		if cur.State == "quarantined_post_cutover_modified" {
			return errors.New("cannot release quarantined source seal lease")
		}
		if cur.FenceSeq <= 0 {
			return errors.New("migration lease fence_seq must be positive")
		}
		tag, err := tx.Exec(ctx, `
			UPDATE node_migration_leases
			SET state = 'stopping_reconcile', stop_attempt_id = $3, last_error = '', updated_at = now()
			WHERE tenant_id = $1 AND id = $2 AND finished_at IS NULL AND state <> 'quarantined_post_cutover_modified'`,
			mig.TenantID, cur.ID, opID)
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
		return nil
	}); err != nil {
		return err
	}
	if alreadyTerminal {
		return nil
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
				  AND ensure_dispatched_at IS NULL AND ensure_run_op_id = '' AND state = 'provisioning'`,
				mig.TenantID, cur.ID)
			if err != nil {
				return err
			}
			if tag.RowsAffected() != 1 {
				return errors.New("candidate node lease changed concurrently while marking aborted_terminal")
			}
			return nil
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
}

func NewDefaultMigrationDriver(c *Controller, sandboxes *sandbox.Router, nodeControl MigrationNodeControl) *DefaultMigrationDriver {
	return &DefaultMigrationDriver{
		c:           c,
		sandboxes:   sandboxes,
		nodeControl: nodeControl,
	}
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

func (d *DefaultMigrationDriver) setSourceTempCaptureState(ctx context.Context, mig sqlc.InstanceTargetMigration, state string, markStoppedAt bool) error {
	return d.c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: mig.TenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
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
		return err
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
		if err := d.setSourceTempCaptureState(ctx, mig, "stopping_reconcile", false); err != nil {
			return MigrationCaptureResult{}, err
		}
		fenceSeq := max(srcPlm.FenceSeq, 1)
		attemptID := fmt.Sprintf("%s.freeze.%d", mig.OperationID, fenceSeq)
		if err := d.sandboxes.ExecutePlacementAction(ctx, sandbox.PlacementDispatch{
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
		}, sandbox.PlacementActionRequest{
			Stop: &provider.StopRequest{
				Instance:       provider.Instance{ID: mig.InstanceID, TenantID: mig.TenantID, ProjectID: mig.ProjectID.String, TargetID: mig.SourceTargetID},
				AttemptID:      attemptID,
				FenceSeq:       uint64(fenceSeq), //nolint:gosec // max(srcPlm.FenceSeq, 1) >= 1
				ProviderHandle: strings.TrimSpace(srcPlm.ProviderHandle),
			},
		}, func(vctx context.Context, disp sandbox.PlacementDispatch) error {
			return d.verifyMigrationPlacementDispatch(vctx, disp, dispatchVerifyExpectation{
				AllowedPhases:         []string{string(domain.MigrationPhasePending), string(domain.MigrationPhaseFreezeAndCapture)},
				ExpectedRole:          "active",
				ExpectedGen:           mig.SourceGeneration,
				ExpectedDriver:        srcTarget.SandboxDriver,
				ExpectedConfigRev:     srcTarget.ConfigurationRevision,
				ExpectedCredVersionID: srcTarget.CurrentCredentialVersionID.String,
				RequireRunning:        true,
			})
		}); err != nil {
			return MigrationCaptureResult{}, err
		}
		if err := d.setSourceTempCaptureState(ctx, mig, "stopped_verified", true); err != nil {
			return MigrationCaptureResult{}, err
		}
	} else {
		if d.nodeControl == nil {
			return MigrationCaptureResult{}, errors.New("node control is required to freeze node source before capture")
		}
		if err := d.setSourceTempCaptureState(ctx, mig, "stopping_reconcile", false); err != nil {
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
		if err := d.setSourceTempCaptureState(ctx, mig, "stopped_verified", true); err != nil {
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
			fenceSeq       int64 = 1
			configRev      int64
			credVersionID  string
		)
		fp := domain.SandboxDestinationFingerprint(dstTarget.SandboxDriver, dstTarget.SandboxHosting, dstTarget.SandboxEndpoint, "", nil, nil)
		if err := d.c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: mig.TenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
			ps, err := q.LockPlatformSettingsForShare(ctx)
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
					DataClass:              domain.DataClassDurable,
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
				SET candidate_placement_id = $3, updated_at = now()
				WHERE tenant_id = $1 AND id = $2 AND phase = 'provision_candidate' AND completed_at IS NULL`,
				mig.TenantID, mig.ID, plmID)
			if err != nil {
				return err
			}
			if tag.RowsAffected() != 1 {
				return errors.New("failed to bind candidate placement to active migration")
			}
			return nil
		}); err != nil {
			return MigrationCandidateProvisionResult{}, err
		}
		if alreadyCreated {
			return MigrationCandidateProvisionResult{DestinationPlacementID: plmID}, nil
		}
		attemptID := fmt.Sprintf("%s.cand.%d", mig.OperationID, fenceSeq)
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
				},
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
		if err := d.c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: mig.TenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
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
			return nil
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
		return nil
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
			lease, err = q.LockNodeMigrationLeaseByID(ctx, sqlc.LockNodeMigrationLeaseByIDParams{
				TenantID: mig.TenantID,
				ID:       mig.CandidateNodeLeaseID.String,
			})
			return err
		}); err != nil {
			return err
		}
		if lease.FinishedAt.Valid || lease.Role != "CANDIDATE_RESTORE_ONLY" ||
			lease.InstanceID != mig.InstanceID || lease.TargetID != mig.DestinationTargetID ||
			!mig.DestinationNodeID.Valid || lease.NodeID != mig.DestinationNodeID.String {
			return errors.New("candidate node lease is missing or not eligible for restore")
		}
		if lease.State == "active_restore" && strings.TrimSpace(lockedMig.VerifiedRestoreJobID) != "" && lockedMig.CandidateRestoreSeq > 0 {
			return nil
		}
		if d.candidateRestorer == nil {
			return fmt.Errorf("%w: node candidate restore requires a configured snapshot restorer", ErrMigrationCandidateRestoreUnsupported)
		}
		proof, err := d.candidateRestorer.RestoreCandidateSnapshot(ctx, mig, snapID)
		if err != nil {
			return err
		}
		jobID := strings.TrimSpace(proof.RestoreJobID)
		if jobID == "" || strings.TrimSpace(proof.SnapshotID) != snapID ||
			proof.DataGeneration != mig.DestinationGeneration ||
			strings.TrimSpace(proof.NodeLeaseID) != lease.ID {
			return errors.New("candidate node restore proof is incomplete or mismatched")
		}
		return d.c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: mig.TenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
			curLease, lerr := q.LockNodeMigrationLeaseByID(ctx, sqlc.LockNodeMigrationLeaseByIDParams{
				TenantID: mig.TenantID,
				ID:       lease.ID,
			})
			if lerr != nil {
				return lerr
			}
			if curLease.FinishedAt.Valid || curLease.State != "active_restore" {
				return fmt.Errorf("candidate node lease state = %q after restore, want active_restore", curLease.State)
			}
			tag, uerr := tx.Exec(ctx, `
				UPDATE instance_target_migrations
				SET verified_restore_job_id = $3,
				    candidate_restore_seq = candidate_restore_seq + 1,
				    updated_at = now()
				WHERE tenant_id = $1 AND id = $2 AND phase = 'restore_candidate' AND completed_at IS NULL`,
				mig.TenantID, mig.ID, jobID)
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
			plm, err = q.LockSandboxPlacementByID(ctx, sqlc.LockSandboxPlacementByIDParams{
				TenantID: mig.TenantID,
				ID:       mig.CandidatePlacementID.String,
			})
			return err
		}); err != nil {
			return err
		}
		expectedHandle := strings.TrimSpace(plm.ProviderHandle)
		if plm.FinishedAt.Valid || plm.Role != "migration_candidate" ||
			plm.TargetID != mig.DestinationTargetID || plm.DataGeneration != mig.DestinationGeneration ||
			plm.CreateOutcomeState != "created_verified" || expectedHandle == "" {
			return errors.New("candidate sandbox placement is not verified for restore")
		}
		if strings.TrimSpace(lockedMig.VerifiedRestoreJobID) != "" && lockedMig.CandidateRestoreSeq > 0 {
			return nil
		}
		if d.candidateRestorer == nil {
			return fmt.Errorf("%w: sandbox candidate restore requires a configured snapshot restorer", ErrMigrationCandidateRestoreUnsupported)
		}
		proof, err := d.candidateRestorer.RestoreCandidateSnapshot(ctx, mig, snapID)
		if err != nil {
			return err
		}
		jobID := strings.TrimSpace(proof.RestoreJobID)
		if jobID == "" || strings.TrimSpace(proof.SnapshotID) != snapID ||
			proof.DataGeneration != mig.DestinationGeneration ||
			strings.TrimSpace(proof.PlacementID) != plm.ID ||
			strings.TrimSpace(proof.ProviderHandle) != expectedHandle {
			return errors.New("candidate sandbox restore proof is incomplete or mismatched")
		}
		return d.c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: mig.TenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			tag, uerr := tx.Exec(ctx, `
				UPDATE instance_target_migrations
				SET verified_restore_job_id = $3,
				    candidate_restore_seq = candidate_restore_seq + 1,
				    updated_at = now()
				WHERE tenant_id = $1 AND id = $2 AND phase = 'restore_candidate' AND completed_at IS NULL`,
				mig.TenantID, mig.ID, jobID)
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
			plm       sqlc.SandboxInstancePlacement
			dstTarget sqlc.GetExecutionTargetWithSandboxConfigRow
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
			return err
		}); err != nil {
			return err
		}
		expectedHandle := strings.TrimSpace(plm.ProviderHandle)
		if plm.FinishedAt.Valid || plm.Role != "active" || plm.TargetID != mig.DestinationTargetID || expectedHandle == "" {
			return errors.New("destination placement is missing active status or persisted provider_handle")
		}
		if !d.sandboxes.DriverSupportsMigrationHandles(dstTarget.SandboxDriver) {
			return fmt.Errorf("%w: destination sandbox driver %q does not support authenticated migration handles",
				ErrMigrationDriverHandleUnsupported, dstTarget.SandboxDriver)
		}
		fenceSeq := max(plm.FenceSeq, 1)
		attemptID := fmt.Sprintf("%s.act.%d", mig.OperationID, fenceSeq)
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
			return err
		}); err != nil {
			return err
		}
		if lease.FinishedAt.Valid || lease.Role != "CANDIDATE_ACTIVATE" {
			return errors.New("destination node lease is not promoted to CANDIDATE_ACTIVATE")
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
			return err
		}); err != nil {
			return domain.CleanBootWatermark{}, err
		}
		fenceSeq := max(plm.FenceSeq, 1)
		attemptID := fmt.Sprintf("%s.park.%d", mig.OperationID, fenceSeq)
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
			return err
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
			if err := d.c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: mig.TenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
				_, uerr := tx.Exec(ctx, `
					UPDATE sandbox_instance_placements
					SET cleanup_state = 'deleted_verified',
					    compute_absent_verified_at = now(),
					    finished_at = now(),
					    updated_at = now()
					WHERE tenant_id = $1 AND id = $2 AND role = 'migration_candidate'
					  AND create_outcome_state = 'not_dispatched' AND create_dispatched_at IS NULL
					  AND provider_handle = '' AND finished_at IS NULL`,
					mig.TenantID, plm.ID)
				return uerr
			}); err != nil {
				return err
			}
			continue
		}
		if d.sandboxes == nil {
			return errors.New("sandbox router not configured for candidate placement cleanup")
		}
		if err := d.c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: mig.TenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, uerr := tx.Exec(ctx, `
				UPDATE sandbox_instance_placements
				SET cleanup_state = 'destroying', updated_at = now()
				WHERE tenant_id = $1 AND id = $2 AND role = 'migration_candidate' AND finished_at IS NULL`,
				mig.TenantID, plm.ID)
			return uerr
		}); err != nil {
			return err
		}
		dstTarget, err := d.loadTargetRow(ctx, mig.TenantID, plm.TargetID)
		if err != nil {
			return err
		}
		fenceSeq := max(plm.FenceSeq, 1)
		attemptID := fmt.Sprintf("%s.cleanup.%d", mig.OperationID, fenceSeq)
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
		if err := d.sandboxes.ExecutePlacementAction(ctx, disp, sandbox.PlacementActionRequest{
			Delete: &provider.DeleteRequest{
				Instance:       instRef,
				AttemptID:      attemptID,
				FenceSeq:       uint64(fenceSeq), //nolint:gosec // max(plm.FenceSeq, 1) >= 1
				Rebuild:        true,
				ProviderHandle: providerHandle,
			},
		}, verifyFn); err != nil {
			return err
		}
		absent, err := d.sandboxes.VerifyPlacementActionAbsent(ctx, disp, instRef, providerHandle, verifyFn)
		if err != nil {
			return err
		}
		if !absent {
			return fmt.Errorf("candidate sandbox %s (handle=%q) is still present after delete; awaiting verified absence", plm.ID, providerHandle)
		}
		if err := d.c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: mig.TenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, uerr := tx.Exec(ctx, `
				UPDATE sandbox_instance_placements
				SET cleanup_state = 'deleted_verified',
				    compute_absent_verified_at = now(),
				    finished_at = now(),
				    updated_at = now()
				WHERE tenant_id = $1 AND id = $2 AND role = 'migration_candidate' AND finished_at IS NULL`,
				mig.TenantID, plm.ID)
			return uerr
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
			if l.FinishedAt.Valid {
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
		if l.FinishedAt.Valid || l.State == "quarantined_post_cutover_modified" {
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
		return MigrationRollbackResult{VerifiedState: domain.StateStopped}, nil
	}

	if d.sandboxes == nil {
		return MigrationRollbackResult{VerifiedState: domain.StateStopped}, nil
	}
	srcInst := provider.Instance{
		ID:        lockedMig.InstanceID,
		TenantID:  lockedMig.TenantID,
		ProjectID: lockedMig.ProjectID.String,
		TargetID:  lockedMig.SourceTargetID,
	}
	if !sourceWasFrozen {
		stopped, known, serr := d.sandboxes.IsStopped(ctx, srcInst)
		if serr != nil {
			return MigrationRollbackResult{}, serr
		}
		if known && !stopped {
			return MigrationRollbackResult{VerifiedState: domain.StateRunning}, nil
		}
		if known && stopped {
			if err := d.tryRestartSourceSandboxOnRollback(ctx, lockedMig, srcTarget); err == nil {
				return MigrationRollbackResult{VerifiedState: domain.StateRunning}, nil
			}
			return MigrationRollbackResult{VerifiedState: domain.StateStopped}, nil
		}
		if err := d.tryRestartSourceSandboxOnRollback(ctx, lockedMig, srcTarget); err == nil {
			return MigrationRollbackResult{VerifiedState: domain.StateRunning}, nil
		}
		return MigrationRollbackResult{VerifiedState: domain.StateStopped}, nil
	}

	err = d.tryRestartSourceSandboxOnRollback(ctx, lockedMig, srcTarget)
	if err == nil {
		return MigrationRollbackResult{VerifiedState: domain.StateRunning}, nil
	}
	stopped, known, serr := d.sandboxes.IsStopped(ctx, srcInst)
	if serr == nil && known && stopped {
		return MigrationRollbackResult{VerifiedState: domain.StateStopped}, nil
	}
	return MigrationRollbackResult{}, err
}

func (d *DefaultMigrationDriver) tryRestartSourceSandboxOnRollback(
	ctx context.Context,
	mig sqlc.InstanceTargetMigration,
	srcTarget sqlc.GetExecutionTargetWithSandboxConfigRow,
) error {
	srcPlm, err := d.findActiveSourcePlacement(ctx, mig)
	if err != nil {
		return err
	}
	expectedHandle := strings.TrimSpace(srcPlm.ProviderHandle)
	if expectedHandle == "" {
		return errors.New("source placement missing provider_handle for rollback restart")
	}
	if !d.sandboxes.DriverSupportsMigrationHandles(srcTarget.SandboxDriver) {
		return fmt.Errorf("%w: source sandbox driver %q does not support handle-bound rollback restart",
			ErrMigrationDriverHandleUnsupported, srcTarget.SandboxDriver)
	}
	fenceSeq := max(srcPlm.FenceSeq, 1)
	attemptID := fmt.Sprintf("%s.restore.%d", mig.OperationID, fenceSeq)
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
		if exp.CheckAdmission {
			if aerr := d.checkLiveSandboxDestinationAdmission(ctx, q, tgt, ps.QuarantinedDrivers); aerr != nil {
				return aerr
			}
		}
		return nil
	})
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
	if mig.CandidateNodeLeaseID.Valid && mig.CandidateNodeLeaseID.String != "" {
		return d.c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: mig.TenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
			lockedMig, err := q.LockInstanceTargetMigration(ctx, sqlc.LockInstanceTargetMigrationParams{
				TenantID: mig.TenantID,
				ID:       mig.ID,
			})
			if err != nil {
				return err
			}
			if strings.TrimSpace(lockedMig.VerifiedRestoreJobID) == "" || lockedMig.CandidateRestoreSeq <= 0 {
				return errors.New("candidate node restore proof is missing prior to cutover")
			}
			lease, err := q.LockNodeMigrationLeaseByID(ctx, sqlc.LockNodeMigrationLeaseByIDParams{
				TenantID: mig.TenantID,
				ID:       mig.CandidateNodeLeaseID.String,
			})
			if err != nil {
				return err
			}
			if lease.FinishedAt.Valid || lease.Role != "CANDIDATE_RESTORE_ONLY" || lease.State != "active_restore" ||
				lease.TargetID != mig.DestinationTargetID || !mig.DestinationNodeID.Valid || lease.NodeID != mig.DestinationNodeID.String {
				return errors.New("candidate node lease is not in verified active_restore state")
			}
			return nil
		})
	}
	if mig.CandidatePlacementID.Valid && mig.CandidatePlacementID.String != "" {
		return d.c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: mig.TenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
			lockedMig, err := q.LockInstanceTargetMigration(ctx, sqlc.LockInstanceTargetMigrationParams{
				TenantID: mig.TenantID,
				ID:       mig.ID,
			})
			if err != nil {
				return err
			}
			if strings.TrimSpace(lockedMig.VerifiedRestoreJobID) == "" || lockedMig.CandidateRestoreSeq <= 0 {
				return errors.New("candidate sandbox restore proof is missing prior to cutover")
			}
			plm, err := q.LockSandboxPlacementByID(ctx, sqlc.LockSandboxPlacementByIDParams{
				TenantID: mig.TenantID,
				ID:       mig.CandidatePlacementID.String,
			})
			if err != nil {
				return err
			}
			if plm.FinishedAt.Valid || plm.Role != "migration_candidate" || plm.TargetID != mig.DestinationTargetID ||
				plm.DataGeneration != mig.DestinationGeneration || plm.CreateOutcomeState != "created_verified" || strings.TrimSpace(plm.ProviderHandle) == "" {
				return errors.New("candidate sandbox placement is not ready for cutover")
			}
			return nil
		})
	}
	return errors.New("candidate reference missing for cutover verification")
}
