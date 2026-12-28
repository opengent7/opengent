package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func (s *InstanceService) WakeForAccess(ctx context.Context, tenantID, instanceID, userID string) error {
	var state string
	err := s.store.WithScopeTx(ctx, store.Scope{TenantID: tenantID, UserID: userID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		inst, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: tenantID, ID: instanceID})
		if err != nil {
			return err
		}
		state = inst.State
		if inst.State != string(domain.StateHibernated) {
			return nil
		}
		if err := recheckAccessWake(ctx, q, inst, userID, s.clock.Now()); err != nil {
			return err
		}
		op, cur, err := s.beginRunning(ctx, q, tx, inst, lifecycle.OpWake, domain.StateWaking, lifecycle.Actor{UserID: userID}, "")
		if err != nil {
			return err
		}
		state = cur.State
		return s.audit.Record(ctx, q, audit.Entry{
			TenantID: tenantID, ActorType: audit.ActorUser, ActorID: userID,
			Action: "wakeInstance", ResourceType: "instance", ResourceID: instanceID,
			Params: map[string]any{"reason": "access", "operation_id": op.ID},
		})
	})
	if errors.Is(err, domain.ErrOperationInProgress) {
		err = nil
	}
	if err != nil {
		if code := wakeRejection(err); code != "" {
			return errs.Wrap(errs.CodeInstanceWakeFailed, "the instance could not be woken up", err).
				WithDetails(map[string]any{"instance_id": instanceID, "state": state, "reason": code})
		}
		return fmt.Errorf("wake %s: %w", instanceID, err)
	}
	return errs.New(errs.CodeInstanceWaking, "the instance is waking up").
		WithDetails(map[string]any{"instance_id": instanceID, "state": state})
}

func wakeRejection(err error) string {
	var e *errs.Error
	if errors.As(err, &e) {
		switch e.Code {
		case errs.CodeQuotaExceeded, errs.CodeInvalidState:
			return string(e.Code)
		}
	}
	var qe *domain.QuotaExceededError
	if errors.As(err, &qe) {
		return string(errs.CodeQuotaExceeded)
	}
	return ""
}

func wakeFailureFromOperation(inst sqlc.AgentInstance, op sqlc.Operation, err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("load latest operation of %s: %w", inst.ID, err)
	}
	if op.Type != lifecycle.OpWake || op.Status != lifecycle.OpStatusFailed {
		return nil
	}
	return errs.New(errs.CodeInstanceWakeFailed, "the instance could not be woken up").WithDetails(map[string]any{
		"instance_id": inst.ID, "state": inst.State, "reason": op.ErrorCode, "message": op.ErrorMessage,
	})
}

func wakeFailure(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance) error {
	if inst.State != string(domain.StateFailed) {
		return nil
	}
	op, err := q.GetLatestOperation(ctx, sqlc.GetLatestOperationParams{TenantID: inst.TenantID, InstanceID: inst.ID})
	return wakeFailureFromOperation(inst, op, err)
}

func (s *InstanceService) WakeForSchedule(ctx context.Context, tenantID, instanceID string) error {
	err := s.store.WithScopeTx(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		inst, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: tenantID, ID: instanceID})
		if err != nil {
			return err
		}
		if inst.State == string(domain.StateHibernated) {
			_, dec, err := loadAccessDecision(ctx, q, tenantID, instanceID, inst.OwnerID, s.clock.Now(), false)
			if err != nil {
				return err
			}
			if err := decisionError(dec); err != nil {
				return err
			}
			owner, err := q.GetUser(ctx, inst.OwnerID)
			if err != nil {
				return err
			}
			if owner.Status != "active" {
				return errAccountDisabled
			}
			if err := checkInstanceRemotePolicy(ctx, q, inst.TenantID, inst.PolicyRemotePending); err != nil {
				return err
			}
		}
		if err := q.SetInstanceNextScheduledRun(ctx, sqlc.SetInstanceNextScheduledRunParams{TenantID: tenantID, ID: instanceID}); err != nil {
			return err
		}
		if inst.State != string(domain.StateHibernated) {
			return nil
		}
		op, _, err := s.beginRunning(ctx, q, tx, inst, lifecycle.OpWake, domain.StateWaking, lifecycle.Actor{System: true}, "")
		if err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			TenantID: tenantID, ActorType: audit.ActorSystem, ActorID: "system",
			Action: "wakeInstance", ResourceType: "instance", ResourceID: instanceID,
			Params: map[string]any{"reason": "scheduled_task", "operation_id": op.ID, "next_run_at": inst.NextScheduledRunAt.Time},
		})
	})
	if errors.Is(err, domain.ErrOperationInProgress) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("scheduled wake %s: %w", instanceID, err)
	}
	return nil
}
