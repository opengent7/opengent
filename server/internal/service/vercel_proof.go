package service

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

func (s *TargetService) withVercelProof(ctx context.Context, tenantID, targetID, instanceID, action string, use func(*sqlc.Queries, []byte) error) error {
	sc, scoped := tenant.FromContext(ctx)
	id, identified := auth.FromContext(ctx)
	if scoped != identified || scoped && (sc.TenantID != tenantID || id.UserID == "") {
		return pgx.ErrNoRows
	}
	return s.store.WithScope(ctx, store.Scope{TenantID: tenantID, UserID: id.UserID}, func(q *sqlc.Queries) error {
		entry := audit.Entry{TenantID: tenantID, Action: action, ResourceType: "instance", ResourceID: instanceID}
		if identified {
			if _, err := q.GetMembershipForShare(ctx, sqlc.GetMembershipForShareParams{TenantID: tenantID, UserID: id.UserID}); err != nil {
				return err
			}
			if _, err := ownedInstance(ctx, q, tenantID, instanceID, sc.Principal(id.UserID)); err != nil {
				return err
			}
			user, err := q.GetUser(ctx, id.UserID)
			if err := validateSessionUser(user, err, ""); err != nil {
				return err
			}
		} else {
			entry.ActorType, entry.ActorID = audit.ActorSystem, "sandbox-vercel"
		}
		raw, err := q.LoadVercelResourceProof(ctx, sqlc.LoadVercelResourceProofParams{
			TenantID: tenantID, TargetID: targetID, InstanceID: instanceID,
		})
		if err != nil {
			return err
		}
		if err := use(q, raw); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, entry)
	})
}

func (s *TargetService) LoadVercelProof(ctx context.Context, tenantID, targetID, instanceID string) ([]byte, error) {
	var proof []byte
	err := s.withVercelProof(ctx, tenantID, targetID, instanceID, "readVercelResourceProof", func(_ *sqlc.Queries, raw []byte) error {
		proof = raw
		return nil
	})
	if err != nil {
		return nil, err
	}
	return proof, nil
}

func (s *TargetService) SaveVercelProof(ctx context.Context, tenantID, targetID, instanceID string, previous, next []byte) error {
	if previous == nil && next == nil || previous != nil && len(previous) == 0 || next != nil && len(next) == 0 {
		return errors.New("empty Vercel ownership proof transition")
	}
	return s.withVercelProof(ctx, tenantID, targetID, instanceID, "updateVercelResourceProof", func(q *sqlc.Queries, _ []byte) error {
		var changed int64
		var err error
		switch {
		case previous == nil:
			changed, err = q.CreateVercelResourceProof(ctx, sqlc.CreateVercelResourceProofParams{
				TenantID: tenantID, TargetID: targetID, InstanceID: instanceID, Proof: next,
			})
		case next == nil:
			changed, err = q.DeleteVercelResourceProof(ctx, sqlc.DeleteVercelResourceProofParams{
				TenantID: tenantID, TargetID: targetID, InstanceID: instanceID, Proof: previous,
			})
		default:
			changed, err = q.ReplaceVercelResourceProof(ctx, sqlc.ReplaceVercelResourceProofParams{
				TenantID: tenantID, TargetID: targetID, InstanceID: instanceID, PreviousProof: previous, NextProof: next,
			})
		}
		if err != nil {
			return err
		}
		if changed != 1 {
			return errors.New("sandbox ownership proof changed concurrently")
		}
		return nil
	})
}
