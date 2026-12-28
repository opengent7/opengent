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
	if migID == "" || role == "" {
		return nil
	}
	return s.store.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
		var leaseID, tenantID, curState string
		var curFence int64
		err := tx.QueryRow(ctx, `
			SELECT id, tenant_id, state, fence_seq
			FROM node_migration_leases
			WHERE migration_id = $1 AND node_id = $2 AND role = $3 AND finished_at IS NULL
			ORDER BY id ASC
			LIMIT 1
			FOR UPDATE`, migID, nodeID, role).Scan(&leaseID, &tenantID, &curState, &curFence)
		if err != nil {
			if err == pgx.ErrNoRows {
				return nil
			}
			return err
		}
		if r.GetMigrationFenceSeq() > 0 && int64(r.GetMigrationFenceSeq()) < curFence { //nolint:gosec // fence_seq fits int64
			return nil
		}
		if curState == "quarantined_post_cutover_modified" {
			return nil
		}
		errCode := strings.TrimSpace(r.GetErrorCode())
		if !r.GetOk() && (errCode == "SOURCE_VOLUME_MODIFIED_POST_CUTOVER" || errCode == "SOURCE_IDENTITY_MISMATCH") {
			_, err = q.UpdateNodeMigrationLeaseState(ctx, sqlc.UpdateNodeMigrationLeaseStateParams{
				TenantID:        tenantID,
				ID:              leaseID,
				State:           "quarantined_post_cutover_modified",
				Role:            role,
				ComputeReleased: false,
				LastError:       truncate(errCode+": "+strings.TrimSpace(r.GetMessage()), 500),
			})
			return err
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
			if r.GetOk() && r.GetVolumeTreeDigest() != "" {
				nextState = "sealed_with_digest"
			} else if r.GetOk() && r.GetSourceVolumeReadOnlySealed() {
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
		_, err = q.UpdateNodeMigrationLeaseState(ctx, sqlc.UpdateNodeMigrationLeaseStateParams{
			TenantID:             tenantID,
			ID:                   leaseID,
			State:                nextState,
			Role:                 role,
			ComputeReleased:      computeReleased,
			ExpectedSourceCrUid:  strings.TrimSpace(r.GetSealedCrUid()),
			ExpectedVolumeDigest: strings.TrimSpace(r.GetVolumeTreeDigest()),
			LastError:            lastErr,
			FinishedAt:           finished,
		})
		return err
	})
}
