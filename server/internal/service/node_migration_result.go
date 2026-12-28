package service

import (
	"context"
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
			leaseID, tenantID, curState               string
			expectedCRUID, expectedDigest             string
			ensureRunOpID, deleteAttemptID, stopAttID string
			curFence                                  int64
		)
		err := tx.QueryRow(ctx, `
			SELECT id, tenant_id, state, fence_seq, expected_source_cr_uid, expected_volume_digest,
			       ensure_run_op_id, delete_attempt_id, stop_attempt_id
			FROM node_migration_leases
			WHERE migration_id = $1 AND node_id = $2 AND role = $3 AND fence_seq = $4 AND finished_at IS NULL
			ORDER BY id ASC
			LIMIT 1
			FOR UPDATE`, migID, nodeID, role, int64(fenceSeq)).Scan( //nolint:gosec // fence_seq validated positive
			&leaseID, &tenantID, &curState, &curFence, &expectedCRUID, &expectedDigest,
			&ensureRunOpID, &deleteAttemptID, &stopAttID,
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
		if r.GetOk() && expectedCRUID != "" && incomingCRUID == "" {
			return nil
		}
		if r.GetOk() && role == "SOURCE_CUTOVER_SEAL_VERIFY" && expectedDigest != "" && incomingDigest == "" {
			return nil
		}

		nextState := curState
		computeReleased := false
		var finished pgtype.Timestamptz
		switch role {
		case "CANDIDATE_RESTORE_ONLY":
			if r.GetOk() {
				nextState = "active_restore"
			}
		case "CANDIDATE_ACTIVATE":
			if r.GetOk() {
				nextState = "active_running"
			}
		case "SOURCE_CUTOVER_SEAL_VERIFY":
			if r.GetOk() && incomingDigest != "" {
				nextState = "sealed_with_digest"
			} else if r.GetOk() && expectedDigest == "" && r.GetSourceVolumeReadOnlySealed() {
				nextState = "sealed_active"
			}
		case "RETIRED_SOURCE_CLEANUP":
			if r.GetOk() && r.GetStorageAbsentVerified() {
				nextState = "deleted_verified"
				computeReleased = true
				finished = ts(s.clock.Now())
			}
		}
		lastErr := ""
		if !r.GetOk() {
			lastErr = truncate(strings.TrimSpace(errCode+": "+r.GetMessage()), 500)
		}
		persistCRUID := ""
		if expectedCRUID == "" {
			persistCRUID = incomingCRUID
		}
		persistDigest := ""
		if expectedDigest == "" {
			persistDigest = incomingDigest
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
