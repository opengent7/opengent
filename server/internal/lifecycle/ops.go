package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/riverqueue/river"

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
	if len(insts) == 0 {
		return 0, nil
	}
	if tx == nil {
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

	now := timeNow()
	allIDs := make([]string, len(insts))
	for i, inst := range insts {
		allIDs[i] = inst.ID
	}

	opIDs := make([]string, 0, len(insts))
	projectIDs := make([]string, 0, len(insts))
	instanceIDs := make([]string, 0, len(insts))
	statuses := make([]string, 0, len(insts))
	startedAts := make([]pgtype.Timestamptz, 0, len(insts))
	finishedAts := make([]pgtype.Timestamptz, 0, len(insts))
	targetStates := make(map[string]string, len(insts))
	nowTS := pgtype.Timestamptz{Time: now, Valid: true}

	for _, inst := range insts {
		from := domain.InstanceState(inst.State)
		if domain.CheckAction(from, domain.ActionStop, true) != nil {
			continue
		}
		var (
			status string
			to     domain.InstanceState
			stAt   pgtype.Timestamptz
			finAt  pgtype.Timestamptz
		)
		if from == domain.StateHibernated {
			to = domain.StateStopped
			if !domain.CanTransition(from, to) {
				return 0, fmt.Errorf("%s → %s: %w", from, to, domain.ErrInvalidState)
			}
			status = OpStatusSucceeded
			stAt = nowTS
			finAt = nowTS
		} else {
			to = domain.StateStopping
			if from != to && !domain.CanTransition(from, to) {
				return 0, fmt.Errorf("%s → %s: %w", from, to, domain.ErrInvalidState)
			}
			status = OpStatusPending
		}
		opIDs = append(opIDs, ids.New(ids.Operation))
		projectIDs = append(projectIDs, inst.ProjectID)
		instanceIDs = append(instanceIDs, inst.ID)
		statuses = append(statuses, status)
		startedAts = append(startedAts, stAt)
		finishedAts = append(finishedAts, finAt)
		targetStates[inst.ID] = string(to)
	}
	if len(opIDs) == 0 {
		if _, err := tx.Exec(ctx,
			`UPDATE agent_instances SET desired_state = 'stopped', updated_at = $2 WHERE tenant_id = $1 AND id = ANY($3::text[])`,
			f.TenantID, now, allIDs,
		); err != nil {
			return 0, err
		}
		return 0, nil
	}

	actorType, requestedBy := actor.params()
	rows, err := tx.Query(ctx, `
INSERT INTO operations (
	id, tenant_id, project_id, instance_id, type, status, phase,
	actor_type, requested_by, idempotency_key, started_at, finished_at,
	target_id, worker_version, created_at, phase_started_at, updated_at
)
SELECT u.id, $1, u.project_id, u.instance_id, $2, u.status, '',
       $3, $4, NULL, u.started_at, u.finished_at,
       NULL, 2,
       coalesce(u.started_at, statement_timestamp()),
       coalesce(u.started_at, statement_timestamp()),
       statement_timestamp()
FROM unnest($5::text[], $6::text[], $7::text[], $8::text[], $9::timestamptz[], $10::timestamptz[])
     AS u(id, project_id, instance_id, status, started_at, finished_at)
ON CONFLICT (instance_id) WHERE status IN ('pending', 'running') DO NOTHING
RETURNING id, instance_id, status`,
		f.TenantID, OpStop, actorType, requestedBy,
		opIDs, projectIDs, instanceIDs, statuses, startedAts, finishedAts,
	)
	if err != nil {
		return 0, err
	}
	updatedStateByID := make(map[string]string, len(opIDs))
	enqueueParams := make([]river.InsertManyParams, 0, len(opIDs))
	for rows.Next() {
		var opID, instID, status string
		if err := rows.Scan(&opID, &instID, &status); err != nil {
			rows.Close()
			return 0, err
		}
		updatedStateByID[instID] = targetStates[instID]
		if status == OpStatusPending {
			enqueueParams = append(enqueueParams, river.InsertManyParams{
				Args: OperationArgs{TenantID: f.TenantID, OperationID: opID},
			})
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, err
	}
	rows.Close()

	newStates := make([]pgtype.Text, len(insts))
	for i, id := range allIDs {
		if st, ok := updatedStateByID[id]; ok {
			newStates[i] = pgtype.Text{String: st, Valid: true}
		}
	}
	if _, err := tx.Exec(ctx, `
UPDATE agent_instances AS a
SET desired_state = 'stopped',
    state = coalesce(u.new_state, a.state),
    status_reason = CASE WHEN u.new_state IS NOT NULL THEN '' ELSE a.status_reason END,
    status_message = CASE WHEN u.new_state IS NOT NULL THEN '' ELSE a.status_message END,
    state_changed_at = CASE WHEN u.new_state IS NOT NULL THEN now() ELSE a.state_changed_at END,
    updated_at = $2
FROM unnest($3::text[], $4::text[]) AS u(id, new_state)
WHERE a.tenant_id = $1 AND a.id = u.id`,
		f.TenantID, now, allIDs, newStates,
	); err != nil {
		return 0, err
	}
	if len(enqueueParams) > 0 {
		if err := queue.insertManyTx(ctx, tx, enqueueParams, "enqueue stop operations"); err != nil {
			return 0, err
		}
	}
	return len(updatedStateByID), nil
}

func (q *Queue) RequestStop(ctx context.Context, qs *sqlc.Queries, tx pgx.Tx, f StopFilter, actor Actor) (int, error) {
	return RequestStop(ctx, qs, tx, q, f, actor)
}

func (q *Queue) EnqueueOperationsTx(ctx context.Context, tx pgx.Tx, tenantID string, opIDs []string) error {
	if len(opIDs) == 0 {
		return nil
	}
	params := make([]river.InsertManyParams, len(opIDs))
	for i, opID := range opIDs {
		params[i] = river.InsertManyParams{
			Args: OperationArgs{TenantID: tenantID, OperationID: opID},
		}
	}
	return q.insertManyTx(ctx, tx, params, "enqueue operations")
}
