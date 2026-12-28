package lifecycle

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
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

type MigrationNodeControl interface {
	SyncNodeMigrationLease(ctx context.Context, nodeID string, lease sqlc.NodeMigrationLease, revoke bool) error
	VerifyNodeSourceVolumeSeal(ctx context.Context, nodeID string, mig sqlc.InstanceTargetMigration, lease sqlc.NodeMigrationLease) (MigrationVerifyResult, error)
	ReleaseNodeSourceVolumeSeal(ctx context.Context, nodeID string, mig sqlc.InstanceTargetMigration, lease sqlc.NodeMigrationLease) error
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
	if lease.FenceSeq <= 0 {
		return MigrationVerifyResult{}, errors.New("migration lease fence_seq must be positive")
	}
	opID := mig.OperationID + ".seal." + ids.New(ids.Operation)
	if err := t.c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: mig.TenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			UPDATE node_migration_leases
			SET stop_attempt_id = $3, last_error = '', updated_at = now()
			WHERE tenant_id = $1 AND id = $2 AND finished_at IS NULL AND state <> 'quarantined_post_cutover_modified'`,
			mig.TenantID, lease.ID, opID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return errors.New("source seal lease is finished or quarantined")
		}
		return nil
	}); err != nil {
		return MigrationVerifyResult{}, err
	}
	if err := t.SyncNodeMigrationLease(ctx, nodeID, lease, false); err != nil {
		return MigrationVerifyResult{}, err
	}
	action := tunnelv1.SourceSealAction_SOURCE_SEAL_ACTION_ACQUIRE
	if lease.ExpectedVolumeDigest != "" {
		action = tunnelv1.SourceSealAction_SOURCE_SEAL_ACTION_VERIFY_DIGEST
	}
	fenceSeq := uint64(lease.FenceSeq)
	msg := &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_VerifySourceVolumeSeal{
			VerifySourceVolumeSeal: &tunnelv1.VerifySourceVolumeSeal{
				OperationId:            opID,
				InstanceId:             mig.InstanceID,
				TenantId:               mig.TenantID,
				ProjectId:              mig.ProjectID.String,
				FenceSeq:               fenceSeq,
				MigrationId:            mig.ID,
				MigrationLeaseId:       lease.ID,
				MigrationLeaseRole:     migrationLeaseRoleToProto(lease.Role),
				MigrationFenceSeq:      fenceSeq,
				ExpectedDataGeneration: mig.SourceGeneration,
				ExpectedVolumeDigest:   lease.ExpectedVolumeDigest,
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
		)
		if err := t.c.o.Store.WithScopeTx(waitCtx, store.Scope{TenantID: mig.TenantID, ReadOnly: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			return tx.QueryRow(waitCtx, `
				SELECT state, expected_volume_digest, last_error
				FROM node_migration_leases
				WHERE tenant_id = $1 AND id = $2`,
				mig.TenantID, lease.ID).Scan(&state, &expectedDigest, &lastErr)
		}); err != nil {
			return MigrationVerifyResult{}, err
		}
		if state == "quarantined_post_cutover_modified" {
			if strings.Contains(lastErr, "SOURCE_IDENTITY_MISMATCH") {
				return MigrationVerifyResult{SourceIdentityMismatch: true}, nil
			}
			return MigrationVerifyResult{SourceModifiedPostSeal: true}, nil
		}
		if state == "sealed_with_digest" && expectedDigest != "" {
			return MigrationVerifyResult{
				SourceSealDigest: expectedDigest,
				VerifyDeadline:   time.Now().UTC().Add(MigrationVerifyMaxWindow),
			}, nil
		}
		if lastErr != "" {
			return MigrationVerifyResult{}, fmt.Errorf("source volume seal failed: %s", lastErr)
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
	if t == nil || t.c == nil || t.c.o.Nodes == nil {
		return errors.New("tunnel node control is not configured")
	}
	if lease.FenceSeq <= 0 {
		return errors.New("migration lease fence_seq must be positive")
	}
	fenceSeq := uint64(lease.FenceSeq)
	msg := &tunnelv1.ControlMessage{
		Payload: &tunnelv1.ControlMessage_VerifySourceVolumeSeal{
			VerifySourceVolumeSeal: &tunnelv1.VerifySourceVolumeSeal{
				OperationId:            mig.OperationID + ".release",
				InstanceId:             mig.InstanceID,
				TenantId:               mig.TenantID,
				ProjectId:              mig.ProjectID.String,
				FenceSeq:               fenceSeq,
				MigrationId:            mig.ID,
				MigrationLeaseId:       lease.ID,
				MigrationLeaseRole:     migrationLeaseRoleToProto(lease.Role),
				MigrationFenceSeq:      fenceSeq,
				ExpectedDataGeneration: mig.SourceGeneration,
				ExpectedVolumeDigest:   lease.ExpectedVolumeDigest,
				Action:                 tunnelv1.SourceSealAction_SOURCE_SEAL_ACTION_RELEASE,
			},
		},
	}
	if err := t.c.SendControl(ctx, nodeID, msg); err != nil {
		return err
	}
	return t.SyncNodeMigrationLease(ctx, nodeID, lease, true)
}

type DefaultMigrationDriver struct {
	c           *Controller
	sandboxes   *sandbox.Router
	nodeControl MigrationNodeControl
}

func NewDefaultMigrationDriver(c *Controller, sandboxes *sandbox.Router, nodeControl MigrationNodeControl) *DefaultMigrationDriver {
	return &DefaultMigrationDriver{
		c:           c,
		sandboxes:   sandboxes,
		nodeControl: nodeControl,
	}
}

var _ MigrationDriver = (*DefaultMigrationDriver)(nil)

func (d *DefaultMigrationDriver) FreezeAndCaptureSource(ctx context.Context, mig sqlc.InstanceTargetMigration) (MigrationCaptureResult, error) {
	if d == nil || d.c == nil || d.c.o.Store == nil {
		return MigrationCaptureResult{}, ErrMigrationDriverNotConfigured
	}
	if mig.SourceCleanSnapshotID.Valid && mig.SourceCleanSnapshotID.String != "" {
		return MigrationCaptureResult{
			SnapshotID:      mig.SourceCleanSnapshotID.String,
			CleanProofValid: mig.SourceCleanProofValid || domain.MigrationRPOMode(mig.RpoMode) == domain.MigrationRPOExplicitSnapshot,
		}, nil
	}
	if domain.MigrationRPOMode(mig.RpoMode) == domain.MigrationRPOExplicitSnapshot {
		return MigrationCaptureResult{}, errors.New("explicit_snapshot migration requires a pinned source_clean_snapshot_id")
	}
	var snapID string
	err := d.c.o.Store.WithScope(ctx, store.Scope{TenantID: mig.TenantID, ReadOnly: true}, func(q *sqlc.Queries) error {
		snaps, err := q.ListInstanceSnapshotsPage(ctx, sqlc.ListInstanceSnapshotsPageParams{
			TenantID:   mig.TenantID,
			InstanceID: mig.InstanceID,
			PageLimit:  20,
		})
		if err != nil {
			return err
		}
		for _, s := range snaps {
			if s.Status == "available" {
				snapID = s.ID
				return nil
			}
		}
		return errors.New("no available source snapshot found for migration capture")
	})
	if err != nil {
		return MigrationCaptureResult{}, err
	}
	return MigrationCaptureResult{SnapshotID: snapID, CleanProofValid: true}, nil
}

func (d *DefaultMigrationDriver) ProvisionCandidate(ctx context.Context, mig sqlc.InstanceTargetMigration) (MigrationCandidateProvisionResult, error) {
	if d == nil || d.c == nil || d.c.o.Store == nil {
		return MigrationCandidateProvisionResult{}, ErrMigrationDriverNotConfigured
	}
	var dstTarget sqlc.GetExecutionTargetWithSandboxConfigRow
	if err := d.c.o.Store.WithScope(ctx, store.Scope{TenantID: mig.TenantID, ReadOnly: true}, func(q *sqlc.Queries) error {
		var err error
		dstTarget, err = q.GetExecutionTargetWithSandboxConfig(ctx, sqlc.GetExecutionTargetWithSandboxConfigParams{
			TenantID: mig.TenantID,
			TargetID: mig.DestinationTargetID,
		})
		return err
	}); err != nil {
		return MigrationCandidateProvisionResult{}, err
	}

	if dstTarget.Type == "sandbox" {
		if d.sandboxes == nil {
			return MigrationCandidateProvisionResult{}, errors.New("sandbox router not configured for migration candidate provisioning")
		}
		var (
			plmID          string
			alreadyCreated bool
			fenceSeq       int64 = 1
		)
		fp := domain.SandboxDestinationFingerprint(dstTarget.SandboxDriver, dstTarget.SandboxHosting, dstTarget.SandboxEndpoint, "", nil, nil)
		if err := d.c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: mig.TenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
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
					if p.CreateOutcomeState == "created_verified" {
						alreadyCreated = true
						return nil
					}
					fenceSeq = p.FenceSeq + 1
					_, uerr := tx.Exec(ctx, `
						UPDATE sandbox_instance_placements
						SET fence_seq = $3, updated_at = now()
						WHERE tenant_id = $1 AND id = $2`,
						mig.TenantID, plmID, fenceSeq)
					return uerr
				}
			}
			plmID = ids.New(ids.Placement)
			_, err = q.CreateSandboxInstancePlacement(ctx, sqlc.CreateSandboxInstancePlacementParams{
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
			})
			return err
		}); err != nil {
			return MigrationCandidateProvisionResult{}, err
		}
		if alreadyCreated {
			return MigrationCandidateProvisionResult{DestinationPlacementID: plmID}, nil
		}
		var handle string
		err := d.sandboxes.ExecutePlacementAction(ctx, sandbox.PlacementDispatch{
			Action:      sandbox.PlacementActionCandidateProvision,
			TenantID:    mig.TenantID,
			TargetID:    mig.DestinationTargetID,
			InstanceID:  mig.InstanceID,
			PlacementID: plmID,
			OperationID: mig.OperationID,
			MigrationID: mig.ID,
			AttemptID:   fmt.Sprintf("%s.cand.%d", mig.OperationID, fenceSeq),
			FenceSeq:    max(fenceSeq, 1),
		}, sandbox.PlacementActionRequest{
			Ensure: &provider.EnsureRequest{
				Instance:        provider.Instance{ID: mig.InstanceID, TenantID: mig.TenantID, TargetID: mig.DestinationTargetID},
				AllowCreateData: true,
				OnCreatedHandle: func(h string) { handle = h },
			},
		}, func(vctx context.Context, disp sandbox.PlacementDispatch) error {
			return d.verifyActivePlacementDispatch(vctx, disp)
		})
		if err != nil {
			return MigrationCandidateProvisionResult{}, err
		}
		if err := d.c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: mig.TenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			_, uerr := tx.Exec(ctx, `
				UPDATE sandbox_instance_placements
				SET provider_handle = $3, create_outcome_state = 'created_verified', updated_at = now()
				WHERE tenant_id = $1 AND id = $2`,
				mig.TenantID, plmID, handle)
			return uerr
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
	if err := d.c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: mig.TenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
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
				return nil
			}
		}
		return nil
	}); err != nil {
		return MigrationCandidateProvisionResult{}, err
	}
	if !foundLease {
		if err := d.c.o.Store.WithScope(ctx, store.Scope{TenantID: mig.TenantID, ReadOnly: true}, func(q *sqlc.Queries) error {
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
			return nil
		}); err != nil {
			return MigrationCandidateProvisionResult{}, err
		}
		leaseID := ids.New(ids.NodeMigrationLease)
		if err := d.c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: mig.TenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
			var err error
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
			return err
		}); err != nil {
			return MigrationCandidateProvisionResult{}, err
		}
	}
	if d.nodeControl != nil {
		if err := d.nodeControl.SyncNodeMigrationLease(ctx, destNodeID, lease, false); err != nil {
			return MigrationCandidateProvisionResult{}, err
		}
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
	if mig.CandidateNodeLeaseID.Valid && mig.CandidateNodeLeaseID.String != "" {
		return d.c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: mig.TenantID}, func(_ *sqlc.Queries, tx pgx.Tx) error {
			tag, err := tx.Exec(ctx, `
				UPDATE node_migration_leases
				SET state = 'active_restore', updated_at = now()
				WHERE tenant_id = $1 AND id = $2 AND role = 'CANDIDATE_RESTORE_ONLY' AND finished_at IS NULL`,
				mig.TenantID, mig.CandidateNodeLeaseID.String)
			if err != nil {
				return err
			}
			if tag.RowsAffected() != 1 {
				return errors.New("candidate node lease is missing or not eligible for restore")
			}
			return nil
		})
	}
	if mig.CandidatePlacementID.Valid && mig.CandidatePlacementID.String != "" {
		return d.verifyActivePlacementDispatch(ctx, sandbox.PlacementDispatch{
			TenantID:    mig.TenantID,
			TargetID:    mig.DestinationTargetID,
			InstanceID:  mig.InstanceID,
			PlacementID: mig.CandidatePlacementID.String,
		})
	}
	return errors.New("candidate reference is missing for restore")
}

func (d *DefaultMigrationDriver) VerifyCandidateAndSourceSeal(ctx context.Context, mig sqlc.InstanceTargetMigration) (MigrationVerifyResult, error) {
	if d == nil || d.c == nil || d.c.o.Store == nil {
		return MigrationVerifyResult{}, ErrMigrationDriverNotConfigured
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
	var srcPlmID string
	if err := d.c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: mig.TenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		plms, err := q.LockSandboxPlacementsForInstance(ctx, sqlc.LockSandboxPlacementsForInstanceParams{
			TenantID:   mig.TenantID,
			InstanceID: mig.InstanceID,
		})
		if err != nil {
			return err
		}
		for _, p := range plms {
			if !p.FinishedAt.Valid && p.Role == "active" && p.TargetID == mig.SourceTargetID {
				srcPlmID = p.ID
				return nil
			}
		}
		return nil
	}); err != nil {
		return MigrationVerifyResult{}, err
	}
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s:%s:%s:%d:%s", mig.ID, srcPlmID, mig.SourceTargetID, mig.SourceGeneration, mig.SourceCleanSnapshotID.String)))
	return MigrationVerifyResult{
		SourceSealDigest: "sha256:" + hex.EncodeToString(sum[:]),
		VerifyDeadline:   time.Now().UTC().Add(MigrationVerifyMaxWindow),
	}, nil
}

func (d *DefaultMigrationDriver) ActivateDestination(ctx context.Context, mig sqlc.InstanceTargetMigration) error {
	if d == nil || d.c == nil || d.c.o.Store == nil {
		return ErrMigrationDriverNotConfigured
	}
	if mig.CandidatePlacementID.Valid && mig.CandidatePlacementID.String != "" && d.sandboxes != nil {
		return d.sandboxes.ExecutePlacementAction(ctx, sandbox.PlacementDispatch{
			Action:      sandbox.PlacementActionActivateOrWake,
			TenantID:    mig.TenantID,
			TargetID:    mig.DestinationTargetID,
			InstanceID:  mig.InstanceID,
			PlacementID: mig.CandidatePlacementID.String,
			OperationID: mig.OperationID,
			MigrationID: mig.ID,
			AttemptID:   mig.OperationID + ".act",
			FenceSeq:    1,
		}, sandbox.PlacementActionRequest{
			Ensure: &provider.EnsureRequest{
				Instance: provider.Instance{ID: mig.InstanceID, TenantID: mig.TenantID, TargetID: mig.DestinationTargetID},
			},
		}, func(vctx context.Context, disp sandbox.PlacementDispatch) error {
			return d.verifyActivePlacementDispatch(vctx, disp)
		})
	}
	if mig.CandidateNodeLeaseID.Valid && mig.CandidateNodeLeaseID.String != "" && mig.DestinationNodeID.Valid && mig.DestinationNodeID.String != "" && d.nodeControl != nil {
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
		return d.nodeControl.SyncNodeMigrationLease(ctx, mig.DestinationNodeID.String, lease, false)
	}
	return nil
}

func (d *DefaultMigrationDriver) ParkDestinationOffline(ctx context.Context, mig sqlc.InstanceTargetMigration) (domain.CleanBootWatermark, error) {
	if d == nil || d.c == nil || d.c.o.Store == nil {
		return domain.CleanBootWatermark{}, ErrMigrationDriverNotConfigured
	}
	if mig.CandidatePlacementID.Valid && mig.CandidatePlacementID.String != "" && d.sandboxes != nil {
		if err := d.sandboxes.ExecutePlacementAction(ctx, sandbox.PlacementDispatch{
			Action:      sandbox.PlacementActionStopOrDeallocate,
			TenantID:    mig.TenantID,
			TargetID:    mig.DestinationTargetID,
			InstanceID:  mig.InstanceID,
			PlacementID: mig.CandidatePlacementID.String,
			OperationID: mig.OperationID,
			MigrationID: mig.ID,
			AttemptID:   mig.OperationID + ".park",
			FenceSeq:    1,
		}, sandbox.PlacementActionRequest{
			Stop: &provider.StopRequest{
				Instance: provider.Instance{ID: mig.InstanceID, TenantID: mig.TenantID, TargetID: mig.DestinationTargetID},
			},
		}, func(vctx context.Context, disp sandbox.PlacementDispatch) error {
			return d.verifyActivePlacementDispatch(vctx, disp)
		}); err != nil {
			return domain.CleanBootWatermark{}, err
		}
	}
	return domain.CleanBootWatermark{
		ComputeObjectID:  mig.InstanceID,
		MonotonicBootSeq: int64(mig.DestinationGeneration),
		LastStartedAt:    time.Now().UTC().Truncate(time.Millisecond),
	}, nil
}

func (d *DefaultMigrationDriver) CleanupCandidate(ctx context.Context, mig sqlc.InstanceTargetMigration) error {
	if d == nil || d.c == nil || d.c.o.Store == nil {
		return nil
	}
	if mig.CandidatePlacementID.Valid && mig.CandidatePlacementID.String != "" && d.sandboxes != nil {
		if err := d.sandboxes.ExecutePlacementAction(ctx, sandbox.PlacementDispatch{
			Action:      sandbox.PlacementActionDeleteOrPurge,
			TenantID:    mig.TenantID,
			TargetID:    mig.DestinationTargetID,
			InstanceID:  mig.InstanceID,
			PlacementID: mig.CandidatePlacementID.String,
			OperationID: mig.OperationID,
			MigrationID: mig.ID,
			AttemptID:   mig.OperationID + ".cleanup",
			FenceSeq:    1,
		}, sandbox.PlacementActionRequest{
			Delete: &provider.DeleteRequest{
				Instance: provider.Instance{ID: mig.InstanceID, TenantID: mig.TenantID, TargetID: mig.DestinationTargetID},
			},
		}, func(vctx context.Context, disp sandbox.PlacementDispatch) error {
			return d.verifyActivePlacementDispatch(vctx, disp)
		}); err != nil {
			return err
		}
	}
	if mig.CandidateNodeLeaseID.Valid && mig.CandidateNodeLeaseID.String != "" && d.nodeControl != nil && mig.DestinationNodeID.Valid && mig.DestinationNodeID.String != "" {
		var lease sqlc.NodeMigrationLease
		if err := d.c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: mig.TenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
			var err error
			lease, err = q.LockNodeMigrationLeaseByID(ctx, sqlc.LockNodeMigrationLeaseByIDParams{
				TenantID: mig.TenantID,
				ID:       mig.CandidateNodeLeaseID.String,
			})
			return err
		}); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			return err
		}
		if err := d.nodeControl.SyncNodeMigrationLease(ctx, mig.DestinationNodeID.String, lease, true); err != nil {
			return err
		}
	}
	return nil
}

func (d *DefaultMigrationDriver) RestoreSourceAfterRollback(ctx context.Context, mig sqlc.InstanceTargetMigration) error {
	if d == nil || d.c == nil || d.c.o.Store == nil || d.nodeControl == nil || !mig.SourceNodeID.Valid || mig.SourceNodeID.String == "" {
		return nil
	}
	var leases []sqlc.NodeMigrationLease
	if err := d.c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: mig.TenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		var err error
		leases, err = q.LockNodeMigrationLeasesForMigration(ctx, sqlc.LockNodeMigrationLeasesForMigrationParams{
			TenantID:    mig.TenantID,
			MigrationID: mig.ID,
		})
		return err
	}); err != nil {
		return err
	}
	for _, l := range leases {
		if l.FinishedAt.Valid || l.State == "quarantined_post_cutover_modified" {
			continue
		}
		if l.Role == "SOURCE_CUTOVER_SEAL_VERIFY" && l.NodeID == mig.SourceNodeID.String {
			if err := d.nodeControl.ReleaseNodeSourceVolumeSeal(ctx, mig.SourceNodeID.String, mig, l); err != nil {
				return err
			}
		}
	}
	return nil
}

func (d *DefaultMigrationDriver) verifyActivePlacementDispatch(ctx context.Context, disp sandbox.PlacementDispatch) error {
	if disp.PlacementID == "" {
		return errors.New("placement_id is required for migration dispatch")
	}
	return d.c.o.Store.WithScopeTx(ctx, store.Scope{TenantID: disp.TenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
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
		return nil
	})
}
