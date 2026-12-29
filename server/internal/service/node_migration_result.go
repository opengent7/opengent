package service

import (
	"context"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

func migrationLeaseRoleDB(r tunnelv1.MigrationLeaseRole) string {
	switch r {
	case tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_CANDIDATE_RESTORE_ONLY:
		return "CANDIDATE_RESTORE_ONLY"
	case tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_CANDIDATE_ACTIVATE:
		return "CANDIDATE_ACTIVATE"
	case tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_SOURCE_TEMP_CAPTURE:
		return "SOURCE_TEMP_CAPTURE"
	case tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_SOURCE_CUTOVER_SEAL_VERIFY:
		return "SOURCE_CUTOVER_SEAL_VERIFY"
	case tunnelv1.MigrationLeaseRole_MIGRATION_LEASE_ROLE_RETIRED_SOURCE_CLEANUP:
		return "RETIRED_SOURCE_CLEANUP"
	default:
		return ""
	}
}

func (s *NodeService) migrationResult(ctx context.Context, nodeID string, r *tunnelv1.OperationResult) error {
	migID := strings.TrimSpace(r.GetMigrationId())
	role := migrationLeaseRoleDB(r.GetMigrationLeaseRole())
	fenceSeq := r.GetMigrationFenceSeq()
	if migID == "" || role == "" || fenceSeq == 0 {
		return nil
	}
	return s.store.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
		var (
			leaseID, tenantID, curState, targetType   string
			expectedCRUID, expectedDigest             string
			ensureRunOpID, deleteAttemptID, stopAttID string
			curFence                                  int64
		)
		err := tx.QueryRow(ctx, `
			SELECT l.id, l.tenant_id, l.state, l.fence_seq, l.expected_source_cr_uid, l.expected_volume_digest,
			       l.ensure_run_op_id, l.delete_attempt_id, l.stop_attempt_id, coalesce(et.type, '')
			FROM node_migration_leases l
			LEFT JOIN execution_targets et ON et.id = l.target_id
			WHERE l.migration_id = $1 AND l.node_id = $2 AND l.role = $3 AND l.fence_seq = $4 AND l.finished_at IS NULL
			ORDER BY l.id ASC
			LIMIT 1
			FOR UPDATE OF l`, migID, nodeID, role, int64(fenceSeq)).Scan( //nolint:gosec // fence_seq validated positive
			&leaseID, &tenantID, &curState, &curFence, &expectedCRUID, &expectedDigest,
			&ensureRunOpID, &deleteAttemptID, &stopAttID, &targetType,
		)
		if err != nil {
			if err == pgx.ErrNoRows {
				return nil
			}
			return err
		}
		if int64(fenceSeq) != curFence { //nolint:gosec // fence_seq matches curFence
			return nil
		}
		if curState == "quarantined_post_cutover_modified" {
			return nil
		}
		opID := strings.TrimSpace(r.GetOperationId())
		if opID == "" {
			return nil
		}
		switch role {
		case "CANDIDATE_RESTORE_ONLY", "CANDIDATE_ACTIVATE":
			if ensureRunOpID == "" || opID != ensureRunOpID {
				return nil
			}
		case "RETIRED_SOURCE_CLEANUP":
			if deleteAttemptID == "" || opID != deleteAttemptID {
				return nil
			}
		case "SOURCE_TEMP_CAPTURE", "SOURCE_CUTOVER_SEAL_VERIFY":
			if stopAttID == "" || opID != stopAttID {
				return nil
			}
		default:
			return nil
		}

		errCode := strings.TrimSpace(r.GetErrorCode())
		incomingCRUID := strings.TrimSpace(r.GetSealedCrUid())
		incomingDigest := strings.TrimSpace(r.GetVolumeTreeDigest())
		crMismatch := expectedCRUID != "" && incomingCRUID != "" && incomingCRUID != expectedCRUID
		digestMismatch := role == "SOURCE_CUTOVER_SEAL_VERIFY" && expectedDigest != "" && incomingDigest != "" && incomingDigest != expectedDigest
		if crMismatch || digestMismatch || (!r.GetOk() && (errCode == "SOURCE_VOLUME_MODIFIED_POST_CUTOVER" || errCode == "SOURCE_IDENTITY_MISMATCH")) {
			quarantineReason := errCode
			if crMismatch {
				quarantineReason = "SOURCE_IDENTITY_MISMATCH"
			} else if digestMismatch {
				quarantineReason = "SOURCE_VOLUME_MODIFIED_POST_CUTOVER"
			}
			_, err = q.UpdateNodeMigrationLeaseState(ctx, sqlc.UpdateNodeMigrationLeaseStateParams{
				TenantID:        tenantID,
				ID:              leaseID,
				State:           "quarantined_post_cutover_modified",
				Role:            role,
				ComputeReleased: false,
				LastError:       truncate(quarantineReason+": "+strings.TrimSpace(r.GetMessage()), 500),
			})
			return err
		}

		nextState := curState
		computeReleased := false
		var finished pgtype.Timestamptz
		persistCRUID := ""
		persistDigest := ""
		if r.GetOk() {
			if expectedCRUID != "" && incomingCRUID == "" {
				return nil
			}
			switch role {
			case "CANDIDATE_RESTORE_ONLY":
				if curState != "provisioning" && curState != "active_restore" {
					return nil
				}
				nextState = "active_restore"
			case "CANDIDATE_ACTIVATE":
				if curState != "active_restore" && curState != "active_running" {
					return nil
				}
				nextState = "active_running"
			case "SOURCE_TEMP_CAPTURE":
				if curState != "provisioning" && curState != "active_running" && curState != "stopping_reconcile" {
					return nil
				}
			case "SOURCE_CUTOVER_SEAL_VERIFY":
				if curState == "stopping_reconcile" {
					if targetType == "kubernetes" && incomingCRUID == "" {
						return nil
					}
					nextState = "seal_released_terminal"
					computeReleased = true
					finished = ts(s.clock.Now())
					break
				}
				if curState != "provisioning" && curState != "sealed_active" && curState != "sealed_with_digest" {
					return nil
				}
				if !r.GetSourceVolumeReadOnlySealed() {
					return nil
				}
				if targetType == "kubernetes" && incomingCRUID == "" {
					return nil
				}
				if expectedDigest != "" {
					if incomingDigest == "" || incomingDigest != expectedDigest {
						return nil
					}
					nextState = "sealed_with_digest"
				} else if incomingDigest != "" {
					nextState = "sealed_with_digest"
					persistDigest = incomingDigest
				} else {
					nextState = "sealed_active"
				}
				if expectedCRUID == "" && incomingCRUID != "" {
					persistCRUID = incomingCRUID
				}
			case "RETIRED_SOURCE_CLEANUP":
				if curState != "deleting" && curState != "stopping_reconcile" {
					return nil
				}
				if r.GetStorageAbsentVerified() {
					nextState = "deleted_verified"
					computeReleased = true
					finished = ts(s.clock.Now())
				}
			}
		}
		lastErr := ""
		if !r.GetOk() {
			lastErr = truncate(strings.TrimSpace(errCode+": "+r.GetMessage()), 500)
		}
		_, err = q.UpdateNodeMigrationLeaseState(ctx, sqlc.UpdateNodeMigrationLeaseStateParams{
			TenantID:             tenantID,
			ID:                   leaseID,
			State:                nextState,
			Role:                 role,
			ComputeReleased:      computeReleased,
			ExpectedSourceCrUid:  persistCRUID,
			ExpectedVolumeDigest: persistDigest,
			LastError:            lastErr,
			FinishedAt:           finished,
		})
		return err
	})
}

func parseSyncMigrationLeaseRequestID(reqID string) (leaseID string, fenceSeq int64, revoke bool, ok bool) {
	parts := strings.Split(strings.TrimSpace(reqID), "|")
	if len(parts) != 5 || parts[0] != "sync" || parts[1] == "" || parts[4] == "" {
		return "", 0, false, false
	}
	fence, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil || fence <= 0 || strconv.FormatInt(fence, 10) != parts[2] {
		return "", 0, false, false
	}
	switch parts[3] {
	case "true":
		revoke = true
	case "false":
		revoke = false
	default:
		return "", 0, false, false
	}
	return parts[1], fence, revoke, true
}

func (s *NodeService) syncMigrationLeaseResult(ctx context.Context, nodeID string, r *tunnelv1.SyncMigrationLeaseResult) error {
	if r == nil {
		return nil
	}
	reqID := strings.TrimSpace(r.GetRequestId())
	leaseID, fenceSeq, revoke, ok := parseSyncMigrationLeaseRequestID(reqID)
	if !ok {
		return nil
	}
	pendingNote := "sync_pending:" + reqID
	note := "sync_ack:" + reqID
	if !r.GetOk() {
		errDetail := strings.TrimSpace(strings.TrimSpace(r.GetErrorCode()) + ": " + strings.TrimSpace(r.GetMessage()))
		note = truncate("sync_err:"+reqID+":"+errDetail, 500)
	}
	markDrained := r.GetOk() && revoke
	return s.store.WithScopeTx(ctx, store.Scope{Platform: true}, func(_ *sqlc.Queries, tx pgx.Tx) error {
		var (
			curFence int64
			curState string
			curNote  string
		)
		err := tx.QueryRow(ctx, `
			SELECT fence_seq, state, resolution_note
			FROM node_migration_leases
			WHERE id = $1 AND node_id = $2
			FOR UPDATE`, leaseID, nodeID).Scan(&curFence, &curState, &curNote)
		if err != nil {
			if err == pgx.ErrNoRows {
				return nil
			}
			return err
		}
		if fenceSeq != curFence || curState == "quarantined_resolved_terminal" || curNote != pendingNote {
			return nil
		}
		_, err = tx.Exec(ctx, `
			UPDATE node_migration_leases
			SET resolution_note = $3,
				provision_barrier_drained = CASE
					WHEN $4 THEN true
					ELSE provision_barrier_drained
				END,
				updated_at = now()
			WHERE id = $1 AND node_id = $2 AND fence_seq = $5
			  AND state <> 'quarantined_resolved_terminal'
			  AND resolution_note = $6`,
			leaseID, nodeID, note, markDrained, curFence, pendingNote)
		return err
	})
}
