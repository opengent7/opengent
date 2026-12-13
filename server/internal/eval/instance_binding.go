package eval

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// checkTrialInstanceBindable rejects binding a trial to anything other than an ephemeral instance in
// the suite's project that is not owned by RuntimeVerification. Durable (member-private) instances can
// never become Eval targets: tenant admins must not execute verify recipes or read ledgers on member
// instances outside audited Break-glass (AGENTS.md red line, D-144).
func checkTrialInstanceBindable(ctx context.Context, q *sqlc.Queries, tenantID, projectID, instanceID string) error {
	inst, err := q.GetInstanceAnyState(ctx, sqlc.GetInstanceAnyStateParams{TenantID: tenantID, ID: instanceID})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("instance")
		}
		return err
	}
	if !domain.IsEphemeral(inst.DataClass) || inst.ProjectID != projectID {
		return errs.New(errs.CodeInvalidArgument, "eval trials may only bind ephemeral AgentEval instances in the suite project").
			WithDetails(map[string]any{"field": "instance_id"})
	}
	lease, err := q.GetEphemeralLeaseByInstance(ctx, sqlc.GetEphemeralLeaseByInstanceParams{TenantID: tenantID, InstanceID: instanceID})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if err == nil && lease.OwnerKind != domain.EphemeralOwnerAgentEval {
		return errs.New(errs.CodeInvalidArgument, "instance is leased to a non-AgentEval owner").
			WithDetails(map[string]any{"field": "instance_id"})
	}
	return nil
}

// trialInstanceLeaseBound reports whether the instance's immutable ephemeral lease proves it is this
// trial's AgentEval sandbox (owner_kind=agent_eval AND owner_ref_id=trial_id).
func trialInstanceLeaseBound(ctx context.Context, q *sqlc.Queries, tenantID, instanceID, trialID string) (bool, error) {
	lease, err := q.GetEphemeralLeaseByInstance(ctx, sqlc.GetEphemeralLeaseByInstanceParams{TenantID: tenantID, InstanceID: instanceID})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return lease.OwnerKind == domain.EphemeralOwnerAgentEval && lease.OwnerRefID == trialID, nil
}
