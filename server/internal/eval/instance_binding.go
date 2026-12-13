package eval

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// DefaultTrialInstanceLifetime caps how long a trial's ephemeral sandbox may live before the
// EphemeralLeaseSweeper reclaims it, even if the trial is never completed.
const DefaultTrialInstanceLifetime = 2 * time.Hour

// TrialInstanceRequest describes the ephemeral sandbox provisioned for one AgentEval trial.
type TrialInstanceRequest struct {
	TenantID      string
	ProjectID     string
	OwnerID       string
	TrialID       string
	TargetID      string
	InstanceClass string
	SeedKind      string
	SeedRef       string
	AgentVersions map[string]string
	MaxLifetime   time.Duration
}

// TrialInstanceProvisioner creates and releases per-trial ephemeral instances inside the caller's
// transaction. Implementations must reuse existing tenant targets, instance classes and quotas only
// (never Compute Fleet provisioning, PRD §18.2 #28-#30) and pin the immutable lease to
// (owner_kind=agent_eval, owner_ref_id=TrialID) atomically with the instance row (D-144).
type TrialInstanceProvisioner interface {
	ProvisionTrialInstance(ctx context.Context, q *sqlc.Queries, tx pgx.Tx, req TrialInstanceRequest) (instanceID string, err error)
	// ReleaseTrialInstance force-deletes the trial's ephemeral instance. It returns released=false
	// (without error) when the instance is already gone or busy; the lease sweeper is the backstop.
	ReleaseTrialInstance(ctx context.Context, q *sqlc.Queries, tx pgx.Tx, tenantID, instanceID, trialID string) (released bool, err error)
}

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

// loadTrialInstanceState returns the live agent_instances.state for a trial's instance, or "" if absent.
func loadTrialInstanceState(ctx context.Context, q *sqlc.Queries, tenantID, instanceID string) (string, error) {
	if instanceID == "" {
		return "", nil
	}
	inst, err := q.GetInstanceAnyState(ctx, sqlc.GetInstanceAnyStateParams{TenantID: tenantID, ID: instanceID})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return inst.State, nil
}
