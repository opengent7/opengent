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

const DefaultTrialInstanceLifetime = 2 * time.Hour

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

type TrialInstanceProvisioner interface {
	ProvisionTrialInstance(ctx context.Context, q *sqlc.Queries, tx pgx.Tx, req TrialInstanceRequest) (instanceID string, err error)
	ReleaseTrialInstance(ctx context.Context, q *sqlc.Queries, tx pgx.Tx, tenantID, instanceID, trialID string) (released bool, err error)
}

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
