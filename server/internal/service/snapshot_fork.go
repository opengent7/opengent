package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

const (
	defaultRestoreGrantTTL = 15 * time.Minute
	minRestoreGrantTTL     = time.Minute
	maxRestoreGrantTTL     = time.Hour
)

// CrossInstanceRestoreGrantInput requests a single-use, TTL-bounded, audited restore
// key grant (D-144) allowing destInstance to restore from sourceSnapshot without ever
// copying the parent's snapshot_key or sharing snapshot_packs across instances (D-058).
type CrossInstanceRestoreGrantInput struct {
	TenantID         string
	OwnerID          string
	SourceSnapshotID string
	DestInstanceID   string
	OperationID      string
	ReadOnly         bool
	TTL              time.Duration
	ActorType        string
	ActorID          string
}

type SnapshotForkService struct {
	store Store
	audit *audit.Recorder
	clock clock.Clock
}

func NewSnapshotForkService(st Store, rec *audit.Recorder, c clock.Clock) *SnapshotForkService {
	return &SnapshotForkService{store: st, audit: rec, clock: c}
}

// IssueRestoreGrant validates same-tenant and same-owner ownership, locks the source
// instance to serialize against snapshot deletion/GC, records a single-use grant row
// pinning sourceSnapshot until consumed or cancelled, and emits an audit event.
func (s *SnapshotForkService) IssueRestoreGrant(ctx context.Context, in CrossInstanceRestoreGrantInput) (sqlc.SnapshotRestoreGrant, error) {
	var grant sqlc.SnapshotRestoreGrant
	err := s.store.WithScopeTx(ctx, store.Scope{TenantID: in.TenantID, UserID: in.OwnerID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		var gerr error
		grant, gerr = issueRestoreGrantInTx(ctx, q, s.clock, s.audit, in)
		return gerr
	})
	if err != nil {
		return sqlc.SnapshotRestoreGrant{}, fmt.Errorf("issue cross-instance restore grant: %w", err)
	}
	return grant, nil
}

// issueRestoreGrantInTx runs the D-058/D-144 same-tenant, same-owner one-time restore grant
// creation inside an existing database transaction (used by both SnapshotForkService and
// ephemeral fork_snapshot_ro provisioning in InstanceService.createInTx).
func issueRestoreGrantInTx(
	ctx context.Context,
	q *sqlc.Queries,
	clk clock.Clock,
	rec *audit.Recorder,
	in CrossInstanceRestoreGrantInput,
) (sqlc.SnapshotRestoreGrant, error) {
	if in.TenantID == "" || in.OwnerID == "" || in.SourceSnapshotID == "" || in.DestInstanceID == "" || in.OperationID == "" {
		return sqlc.SnapshotRestoreGrant{}, errs.New(errs.CodeInvalidArgument, "tenant_id, owner_id, source_snapshot_id, dest_instance_id, and operation_id are required")
	}
	ttl := in.TTL
	if ttl == 0 {
		ttl = defaultRestoreGrantTTL
	}
	if ttl < minRestoreGrantTTL || ttl > maxRestoreGrantTTL {
		return sqlc.SnapshotRestoreGrant{}, errs.New(errs.CodeInvalidArgument, "restore grant ttl must be between 1m and 1h")
	}
	actorType := in.ActorType
	actorID := in.ActorID
	if actorType == "" {
		actorType = audit.ActorUser
	}
	if actorID == "" {
		actorID = in.OwnerID
	}

	snap, err := q.GetSnapshotByID(ctx, sqlc.GetSnapshotByIDParams{
		TenantID: in.TenantID, ID: in.SourceSnapshotID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return sqlc.SnapshotRestoreGrant{}, errs.NotFound("snapshot")
	}
	if err != nil {
		return sqlc.SnapshotRestoreGrant{}, err
	}
	if snap.InstanceID == in.DestInstanceID {
		return sqlc.SnapshotRestoreGrant{}, errs.New(errs.CodeInvalidArgument, "cross-instance restore grant requires distinct source and destination instances")
	}
	// Lock source instance first to follow the global lock order (instance -> snapshot -> pack)
	// and serialize with snapshot deletion and orphan pack GC.
	sourceInst, err := q.LockSnapshotInstance(ctx, sqlc.LockSnapshotInstanceParams{
		TenantID: in.TenantID, ID: snap.InstanceID,
	})
	if err != nil {
		return sqlc.SnapshotRestoreGrant{}, notFoundOr(err, "source instance")
	}
	destInst, err := q.GetInstanceAnyState(ctx, sqlc.GetInstanceAnyStateParams{
		TenantID: in.TenantID, ID: in.DestInstanceID,
	})
	if err != nil {
		return sqlc.SnapshotRestoreGrant{}, notFoundOr(err, "destination instance")
	}
	// D-144: cross-instance Fork is strictly restricted to the same tenant AND same owner.
	if sourceInst.OwnerID != in.OwnerID || destInst.OwnerID != in.OwnerID {
		return sqlc.SnapshotRestoreGrant{}, errs.New(errs.CodePermissionDenied, "cross-instance snapshot restore is restricted to the same owner within the same tenant")
	}
	snap, err = q.LockSnapshot(ctx, sqlc.LockSnapshotParams{
		TenantID: in.TenantID, InstanceID: sourceInst.ID, ID: snap.ID,
	})
	if err != nil {
		return sqlc.SnapshotRestoreGrant{}, notFoundOr(err, "snapshot")
	}
	if snap.Status != SnapshotAvailable {
		return sqlc.SnapshotRestoreGrant{}, errs.New(errs.CodeInvalidState, "source snapshot must be available to issue a restore grant").
			WithDetails(map[string]any{"snapshot_id": snap.ID, "status": snap.Status})
	}
	grant, err := q.CreateSnapshotRestoreGrant(ctx, sqlc.CreateSnapshotRestoreGrantParams{
		ID:               ids.New(ids.SnapshotRestoreGrant),
		TenantID:         in.TenantID,
		OwnerID:          in.OwnerID,
		SourceSnapshotID: snap.ID,
		SourceInstanceID: sourceInst.ID,
		DestInstanceID:   destInst.ID,
		OperationID:      in.OperationID,
		ReadOnly:         in.ReadOnly,
		ExpiresAt:        ts(clk.Now().UTC().Add(ttl)),
	})
	if err != nil {
		return sqlc.SnapshotRestoreGrant{}, err
	}
	if err := rec.Record(ctx, q, audit.Entry{
		TenantID:     in.TenantID,
		ActorType:    actorType,
		ActorID:      actorID,
		Action:       "issueSnapshotRestoreGrant",
		ResourceType: "snapshot",
		ResourceID:   snap.ID,
		Params: map[string]any{
			"grant_id":           grant.ID,
			"source_instance_id": sourceInst.ID,
			"dest_instance_id":   destInst.ID,
			"operation_id":       in.OperationID,
			"scope":              grant.Scope,
			"read_only":          in.ReadOnly,
			"expires_at":         grant.ExpiresAt.Time.UTC().Format(time.RFC3339),
		},
	}); err != nil {
		return sqlc.SnapshotRestoreGrant{}, err
	}
	return grant, nil
}
