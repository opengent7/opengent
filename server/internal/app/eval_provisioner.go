package app

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/eval"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tenant"
)

type evalTrialProvisioner struct {
	instances *service.InstanceService
}

func (p evalTrialProvisioner) ProvisionTrialInstance(ctx context.Context, q *sqlc.Queries, tx pgx.Tx, req eval.TrialInstanceRequest) (string, error) {
	principal, ok := tenant.Principal(ctx)
	if !ok || principal.UserID != req.OwnerID {
		return "", errors.New("eval trial provisioning requires the claiming principal in context")
	}
	if _, err := q.GetProjectMemberRole(ctx, sqlc.GetProjectMemberRoleParams{
		TenantID: req.TenantID, ProjectID: req.ProjectID, UserID: req.OwnerID,
	}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", errs.New(errs.CodeInvalidState, "the claiming admin must be a member of the eval suite project to own trial sandboxes").
				WithDetails(map[string]any{"field": "project_id"})
		}
		return "", err
	}
	var forkSnap string
	if req.SeedKind == eval.SeedKindForkSnapshotRO {
		forkSnap = req.SeedRef
	}
	op, err := p.instances.CreateEphemeralInTx(ctx, q, tx, principal, service.EphemeralInstanceInput{
		TenantID:       req.TenantID,
		ProjectID:      req.ProjectID,
		OwnerID:        req.OwnerID,
		Name:           "eval-" + req.TrialID,
		InstanceClass:  req.InstanceClass,
		TargetID:       req.TargetID,
		OwnerKind:      domain.EphemeralOwnerAgentEval,
		OwnerRefID:     req.TrialID,
		MaxLifetime:    req.MaxLifetime,
		AgentVersions:  req.AgentVersions,
		ForkSnapshotID: forkSnap,
	}, lifecycle.Actor{UserID: req.OwnerID})
	if err != nil {
		return "", err
	}
	return op.Instance.ID, nil
}

func (p evalTrialProvisioner) ReleaseTrialInstance(ctx context.Context, q *sqlc.Queries, tx pgx.Tx, tenantID, instanceID, trialID string) (bool, error) {
	return p.instances.ReleaseEphemeralInTx(ctx, q, tx, tenantID, instanceID, domain.EphemeralOwnerAgentEval, trialID)
}
