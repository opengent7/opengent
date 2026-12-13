package lifecycle

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// 保护原始恢复来源直至数据恢复完成；调用方须持有实例行锁，重试绝不覆盖已有来源。
// D-144: ephemeral 实例严禁写入 instance_recoveries。
func PinRecovery(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, snapshotID string, backupID pgtype.Text) error {
	if domain.IsEphemeral(inst.DataClass) {
		return fmt.Errorf("ephemeral instances do not support recovery pinning: %w", domain.ErrInvalidState)
	}
	if snapshotID == "" {
		return fmt.Errorf("recovery source is missing: %w", domain.ErrInvalidState)
	}
	for _, id := range []string{snapshotID, backupID.String} {
		if id == "" {
			continue
		}
		snap, err := q.GetSnapshot(ctx, sqlc.GetSnapshotParams{TenantID: inst.TenantID, InstanceID: inst.ID, ID: id})
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && snap.Status != "available") {
			return fmt.Errorf("recovery snapshot %s is unavailable: %w", id, domain.ErrInvalidState)
		}
		if err != nil {
			return fmt.Errorf("load recovery snapshot %s: %w", id, err)
		}
	}
	if _, err := q.PinInstanceRecovery(ctx, sqlc.PinInstanceRecoveryParams{
		TenantID: inst.TenantID, InstanceID: inst.ID, SnapshotID: snapshotID, BackupSnapshotID: backupID,
	}); err != nil {
		return fmt.Errorf("pin recovery of %s: %w", inst.ID, err)
	}
	recovery, err := q.GetInstanceRecovery(ctx, sqlc.GetInstanceRecoveryParams{TenantID: inst.TenantID, InstanceID: inst.ID})
	if err != nil {
		return fmt.Errorf("load pinned recovery of %s: %w", inst.ID, err)
	}
	if !recovery.SnapshotID.Valid || recovery.SnapshotID.String != snapshotID {
		return fmt.Errorf("the unfinished recovery requires its original source: %w", domain.ErrInvalidState)
	}
	return nil
}

func (c *Controller) protectRecovery(ctx context.Context, op sqlc.Operation, inst sqlc.AgentInstance) error {
	return c.tx(ctx, inst.TenantID, func(q *sqlc.Queries, _ pgx.Tx) error {
		if _, err := q.LockSnapshotInstance(ctx, sqlc.LockSnapshotInstanceParams{TenantID: inst.TenantID, ID: inst.ID}); err != nil {
			return err
		}
		return PinRecovery(ctx, q, inst, restoreSnapshotID(op), op.SnapshotID)
	})
}
