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

func trialInstancesLeaseBoundBatch(
	ctx context.Context,
	q *sqlc.Queries,
	tenantID string,
	trials []Trial,
	openIndices []int,
) ([]bool, []string, error) {
	leaseBound := make([]bool, len(openIndices))
	instIDs := make([]string, 0, len(openIndices))
	seenInst := make(map[string]struct{}, len(openIndices))
	for _, idx := range openIndices {
		instID := trials[idx].InstanceID
		if instID == "" {
			continue
		}
		if _, dup := seenInst[instID]; dup {
			continue
		}
		seenInst[instID] = struct{}{}
		instIDs = append(instIDs, instID)
	}
	if len(instIDs) == 0 {
		return leaseBound, nil, nil
	}
	leases, err := q.ListEphemeralLeasesByInstances(ctx, sqlc.ListEphemeralLeasesByInstancesParams{
		TenantID:    tenantID,
		InstanceIds: instIDs,
	})
	if err != nil {
		return nil, nil, err
	}
	leaseByInst := make(map[string]sqlc.ListEphemeralLeasesByInstancesRow, len(leases))
	for _, l := range leases {
		leaseByInst[l.InstanceID] = l
	}
	boundInstIDs := make([]string, 0, len(leases))
	seenBound := make(map[string]struct{}, len(leases))
	for pos, idx := range openIndices {
		tr := trials[idx]
		if tr.InstanceID == "" {
			continue
		}
		lease, ok := leaseByInst[tr.InstanceID]
		if !ok || lease.OwnerKind != domain.EphemeralOwnerAgentEval || lease.OwnerRefID != tr.ID {
			continue
		}
		leaseBound[pos] = true
		if _, dup := seenBound[tr.InstanceID]; !dup {
			seenBound[tr.InstanceID] = struct{}{}
			boundInstIDs = append(boundInstIDs, tr.InstanceID)
		}
	}
	return leaseBound, boundInstIDs, nil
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
