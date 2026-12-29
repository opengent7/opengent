package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

const (
	OpCreate    = "create"
	OpStart     = "start"
	OpStop      = "stop"
	OpDelete    = "delete"
	OpPurge     = "purge"
	OpUndelete  = "undelete"
	OpRetry     = "retry"
	OpHibernate = "hibernate"
	OpWake      = "wake"
	OpRestart   = "restart"
	OpKeepAwake = "keep_awake"
	OpSnapshot  = "snapshot"
	OpRebuild   = "rebuild"
	OpReclaim   = "reclaim"
	OpRestore   = "restore"
)

const (
	OpStatusPending   = "pending"
	OpStatusRunning   = "running"
	OpStatusSucceeded = "succeeded"
	OpStatusFailed    = "failed"
)

type Actor struct {
	UserID string
	System bool
}

func (a Actor) params() (string, pgtype.Text) {
	if a.System {
		return "system", pgtype.Text{}
	}
	return "user", pgtype.Text{String: a.UserID, Valid: true}
}

func isVirtualKeyInvalidatingInstanceState(state domain.InstanceState) bool {
	switch state {
	case domain.StateDeletePending, domain.StateDeleting, domain.StatePurged:
		return true
	}
	return false
}

func Begin(ctx context.Context, q *sqlc.Queries, tx pgx.Tx, queue *Queue, inst sqlc.AgentInstance, opType string,
	to domain.InstanceState, actor Actor, idempotencyKey string,
) (sqlc.Operation, sqlc.AgentInstance, error) {
	op, updated, err := beginWithEnqueue(ctx, q, inst, opType, to, actor, idempotencyKey, func(tenantID, opID string) error {
		return queue.EnqueueOperation(ctx, tx, tenantID, opID)
	})
	if err != nil {
		return op, updated, err
	}
	if isVirtualKeyInvalidatingInstanceState(to) && tx != nil {
		if _, nerr := tx.Exec(ctx, "SELECT pg_notify($1, $2)", "og_model_gateway_cache", updated.TenantID); nerr != nil {
			return op, updated, fmt.Errorf("notify model gateway cache: %w", nerr)
		}
	}
	return op, updated, nil
}

func BeginCapabilityAutoRestart(ctx context.Context, q *sqlc.Queries, tx pgx.Tx, queue *Queue, inst sqlc.AgentInstance,
	actor Actor,
) (sqlc.Operation, sqlc.AgentInstance, error) {
	return beginWithEnqueue(ctx, q, inst, OpRestart, domain.StateRestarting, actor, "", func(tenantID, opID string) error {
		return queue.EnqueueCapabilityAutoRestartOperation(ctx, tx, tenantID, opID)
	})
}

const IdentityRepairIdempotencyPrefix = "identity-repair:"

func BeginIdentityRepair(ctx context.Context, q *sqlc.Queries, tx pgx.Tx, queue *Queue, inst sqlc.AgentInstance,
	actor Actor, idempotencyKey string,
) (sqlc.Operation, sqlc.AgentInstance, error) {
	if idempotencyKey == "" || !strings.HasPrefix(idempotencyKey, IdentityRepairIdempotencyPrefix) {
		idempotencyKey = IdentityRepairIdempotencyPrefix + ids.New(ids.Operation)
	}
	targetState := domain.StateRunning
	if inst.SessionRevokeVersion > 0 {
		targetState = domain.StateRestarting
	}
	return Begin(ctx, q, tx, queue, inst, OpStart, targetState, actor, idempotencyKey)
}

func IsSystemInPlaceIdentityRepair(op sqlc.Operation) bool {
	return op.Type == OpStart && op.ActorType == "system" &&
		op.IdempotencyKey.Valid && strings.HasPrefix(op.IdempotencyKey.String, IdentityRepairIdempotencyPrefix)
}

func beginWithEnqueue(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, opType string,
	to domain.InstanceState, actor Actor, idempotencyKey string, enqueue func(tenantID, opID string) error,
) (sqlc.Operation, sqlc.AgentInstance, error) {
	if opType != OpRebuild && opType != OpRestore && opType != OpStop && opType != OpDelete && opType != OpUndelete {
		_, err := q.GetInstanceRecovery(ctx, sqlc.GetInstanceRecoveryParams{TenantID: inst.TenantID, InstanceID: inst.ID})
		if err == nil {
			return sqlc.Operation{}, inst, fmt.Errorf("complete the unfinished recovery with rebuild before %s: %w", opType, domain.ErrInvalidState)
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return sqlc.Operation{}, inst, err
		}
	}
	from := domain.InstanceState(inst.State)
	if from != to && !domain.CanTransition(from, to) {
		return sqlc.Operation{}, inst, fmt.Errorf("%s → %s: %w", from, to, domain.ErrInvalidState)
	}
	op, err := insertOperation(ctx, q, inst, opType, OpStatusPending, actor, idempotencyKey)
	if err != nil {
		return op, inst, err
	}
	if opType == OpRebuild {
		if err := q.ClearInstanceRebuildWarning(ctx, sqlc.ClearInstanceRebuildWarningParams{TenantID: inst.TenantID, ID: inst.ID}); err != nil {
			return op, inst, err
		}
		inst.RebuildWarning = nil
	}
	if from != to {
		if inst, err = q.UpdateInstanceState(ctx, sqlc.UpdateInstanceStateParams{
			TenantID: inst.TenantID, ID: inst.ID, State: string(to),
		}); err != nil {
			return op, inst, err
		}
	}
	if err := enqueue(op.TenantID, op.ID); err != nil {
		return op, inst, err
	}
	return op, inst, nil
}

func BeginStop(ctx context.Context, q *sqlc.Queries, tx pgx.Tx, queue *Queue, inst sqlc.AgentInstance, actor Actor,
	idempotencyKey string,
) (sqlc.Operation, sqlc.AgentInstance, error) {
	if inst.State == string(domain.StateHibernated) {
		return Complete(ctx, q, inst, OpStop, domain.StateStopped, actor, idempotencyKey)
	}
	return Begin(ctx, q, tx, queue, inst, OpStop, domain.StateStopping, actor, idempotencyKey)
}

func Complete(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, opType string, to domain.InstanceState,
	actor Actor, idempotencyKey string,
) (sqlc.Operation, sqlc.AgentInstance, error) {
	if !domain.CanTransition(domain.InstanceState(inst.State), to) {
		return sqlc.Operation{}, inst, fmt.Errorf("%s → %s: %w", inst.State, to, domain.ErrInvalidState)
	}
	op, err := insertOperation(ctx, q, inst, opType, OpStatusSucceeded, actor, idempotencyKey)
	if err != nil {
		return op, inst, err
	}
	inst, err = q.UpdateInstanceState(ctx, sqlc.UpdateInstanceStateParams{TenantID: inst.TenantID, ID: inst.ID, State: string(to)})
	if err != nil {
		return op, inst, err
	}
	if isVirtualKeyInvalidatingInstanceState(to) {
		if nerr := q.NotifyModelGatewayCache(ctx, inst.TenantID); nerr != nil {
			return op, inst, fmt.Errorf("notify model gateway cache: %w", nerr)
		}
	}
	return op, inst, nil
}

func Note(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, opType string, actor Actor, idempotencyKey string) (sqlc.Operation, error) {
	return insertOperation(ctx, q, inst, opType, OpStatusSucceeded, actor, idempotencyKey)
}

func insertOperation(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance, opType, status string, actor Actor,
	idempotencyKey string,
) (sqlc.Operation, error) {
	actorType, requestedBy := actor.params()
	arg := sqlc.CreateOperationParams{
		ID: ids.New(ids.Operation), TenantID: inst.TenantID, ProjectID: inst.ProjectID, InstanceID: inst.ID,
		Type: opType, Status: status, ActorType: actorType, RequestedBy: requestedBy,
	}
	if idempotencyKey != "" {
		arg.IdempotencyKey = pgtype.Text{String: idempotencyKey, Valid: true}
	}
	if opType == OpWake && inst.TargetID.Valid {
		arg.TargetID = inst.TargetID
	}
	if status == OpStatusSucceeded {
		now := pgtype.Timestamptz{Time: timeNow(), Valid: true}
		arg.StartedAt, arg.FinishedAt = now, now
	}
	op, err := q.CreateOperation(ctx, arg)
	if errors.Is(err, pgx.ErrNoRows) {
		return op, domain.ErrOperationInProgress
	}
	return op, err
}

type StopFilter struct {
	TenantID  string
	ProjectID string
	OwnerID   string
}

func RequestStop(ctx context.Context, q *sqlc.Queries, tx pgx.Tx, queue *Queue, f StopFilter, actor Actor) (int, error) {
	arg := sqlc.ListInstancesToStopParams{TenantID: f.TenantID}
	if f.ProjectID != "" {
		arg.ProjectID = pgtype.Text{String: f.ProjectID, Valid: true}
	}
	if f.OwnerID != "" {
		arg.OwnerID = pgtype.Text{String: f.OwnerID, Valid: true}
	}
	if err := q.MarkInstanceSessionsForRevocation(ctx, sqlc.MarkInstanceSessionsForRevocationParams{
		TenantID: f.TenantID, ProjectID: arg.ProjectID, OwnerID: arg.OwnerID,
	}); err != nil {
		return 0, err
	}
	insts, err := q.ListInstancesToStop(ctx, arg)
	if err != nil {
		return 0, err
	}
	started := 0
	for _, inst := range insts {
		if err := q.SetInstanceDesiredState(ctx, sqlc.SetInstanceDesiredStateParams{
			TenantID: inst.TenantID, ID: inst.ID, DesiredState: "stopped",
		}); err != nil {
			return started, err
		}
		if domain.CheckAction(domain.InstanceState(inst.State), domain.ActionStop, true) != nil {
			continue
		}
		if _, _, err := BeginStop(ctx, q, tx, queue, inst, actor, ""); err != nil {
			if errors.Is(err, domain.ErrOperationInProgress) {
				continue
			}
			return started, err
		}
		started++
	}
	return started, nil
}

func (q *Queue) RequestStop(ctx context.Context, qs *sqlc.Queries, tx pgx.Tx, f StopFilter, actor Actor) (int, error) {
	return RequestStop(ctx, qs, tx, q, f, actor)
}
