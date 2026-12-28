package handler

import (
	"context"
	"math"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/service"
)

func (a *API) requireMultiCloud() (*service.MultiCloudService, error) {
	if a.MultiCloud == nil {
		return nil, errs.New(errs.CodeUnavailable, "multi-cloud service is not configured")
	}
	return a.MultiCloud, nil
}

func (a *API) MigrateInstanceTarget(ctx context.Context, req gen.MigrateInstanceTargetRequestObject) (gen.MigrateInstanceTargetResponseObject, error) {
	svc, err := a.requireMultiCloud()
	if err != nil {
		return nil, err
	}
	res, err := requireBody(req.Body, func(b *gen.MigrateInstanceTargetRequest) (service.TargetMigrationSummaryView, error) {
		return svc.MigrateInstanceTargetFromAPI(ctx, req.Instance, service.MigrateInstanceTargetAPIInput{
			DestinationTargetID:  b.DestinationTargetId,
			ActivationMode:       domain.MigrationActivationMode(enumStr(b.ActivationMode)),
			SourceSnapshotID:     deref(b.SourceSnapshotId),
			AllowPointInTimeSnap: deref(b.AllowPointInTimeSnapshot),
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.MigrateInstanceTarget202JSONResponse{
		MigrationId:         res.MigrationID,
		OperationId:         res.OperationID,
		InstanceId:          res.InstanceID,
		SourceTargetId:      res.SourceTargetID,
		DestinationTargetId: res.DestinationTargetID,
		ActivationMode:      gen.MigrateInstanceTargetResponseActivationMode(res.ActivationMode),
		RpoMode:             gen.MigrateInstanceTargetResponseRpoMode(res.RPOMode),
		Phase:               string(res.Phase),
	}, nil
}

func (a *API) ListTargetReclaimablePlacements(ctx context.Context, req gen.ListTargetReclaimablePlacementsRequestObject) (gen.ListTargetReclaimablePlacementsResponseObject, error) {
	svc, err := a.requireMultiCloud()
	if err != nil {
		return nil, err
	}
	items, err := svc.ListReclaimableResourcesFromAPI(ctx, req.Target)
	if err != nil {
		return nil, err
	}
	return gen.ListTargetReclaimablePlacements200JSONResponse{
		Items: mapSlice(items, func(it service.ReclaimableResourceItem) gen.ReclaimablePlacementItem {
			return gen.ReclaimablePlacementItem{
				ResourceKind:      gen.ReclaimablePlacementItemResourceKind(it.ResourceKind),
				ResourceId:        it.ResourceID,
				InstanceId:        it.InstanceID,
				TargetId:          it.TargetID,
				OriginalProjectId: it.OriginalProjectID,
				ReclaimKind:       gen.ReclaimablePlacementItemReclaimKind(it.ReclaimKind),
				State:             it.State,
				DataGeneration:    int(it.DataGeneration),
				ProviderHandle:    optStr(it.ProviderHandle),
				DispatchRevision:  optPos(it.DispatchRevision),
				CreatedAt:         it.CreatedAt.UTC(),
			}
		}),
	}, nil
}

func (a *API) DestroyTargetReclaimablePlacement(ctx context.Context, req gen.DestroyTargetReclaimablePlacementRequestObject) (gen.DestroyTargetReclaimablePlacementResponseObject, error) {
	svc, err := a.requireMultiCloud()
	if err != nil {
		return nil, err
	}
	err = requireBodyErr(req.Body, func(b *gen.DestroyTargetReclaimablePlacementRequest) error {
		return svc.DestroyReclaimableResourceFromAPI(ctx, req.Target, req.Resource, service.DestroyReclaimableResourceAPIInput{
			ResourceKind:             domain.ReclaimResourceKind(b.ResourceKind),
			RequestedReclaimKind:     domain.ReclaimKind(b.ReclaimKind),
			VerificationConclusion:   deref(b.VerificationConclusion),
			VerificationNote:         deref(b.VerificationNote),
			Reason:                   deref(b.Reason),
			ExpectedDispatchRevision: deref(b.ExpectedDispatchRevision),
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.DestroyTargetReclaimablePlacement204Response{}, nil
}

func multiCloudRolloutStatusDTO(v service.MultiCloudRolloutStatusView) gen.MultiCloudRolloutStatus {
	return gen.MultiCloudRolloutStatus{
		Rollout:                     gen.MultiCloudRolloutStatusRollout(v.State.Rollout),
		QuarantinedDrivers:          nonNil(v.State.QuarantinedDrivers),
		TransitionLedgerInstalledAt: v.State.TransitionLedgerInstalled.UTC(),
		Blockers: gen.MultiCloudRolloutBlockers{
			OpenIntents:               v.Blockers.OpenIntents,
			OpenPlacements:            v.Blockers.OpenPlacements,
			OpenOrphanCleanups:        v.Blockers.OpenOrphanCleanups,
			OpenMigrations:            v.Blockers.OpenMigrations,
			OpenNodeLeases:            v.Blockers.OpenNodeLeases,
			UnreconciledTransitions:   v.Blockers.UnreconciledTransitions,
			PendingSnapshotCleanups:   v.Blockers.PendingSnapshotCleanups,
			OpenUnboundN1Tokens:       v.Blockers.OpenUnboundN1Tokens,
			OpenBoundOrRevokedNTokens: v.Blockers.OpenBoundOrRevokedNTokens,
		},
	}
}

func (a *API) GetMultiCloudRollout(ctx context.Context, _ gen.GetMultiCloudRolloutRequestObject) (gen.GetMultiCloudRolloutResponseObject, error) {
	svc, err := a.requireMultiCloud()
	if err != nil {
		return nil, err
	}
	out, err := svc.GetMultiCloudRolloutStatus(ctx)
	if err != nil {
		return nil, err
	}
	return gen.GetMultiCloudRollout200JSONResponse(multiCloudRolloutStatusDTO(out)), nil
}

func (a *API) UpdateMultiCloudRollout(ctx context.Context, req gen.UpdateMultiCloudRolloutRequestObject) (gen.UpdateMultiCloudRolloutResponseObject, error) {
	svc, err := a.requireMultiCloud()
	if err != nil {
		return nil, err
	}
	out, err := requireBody(req.Body, func(b *gen.UpdateMultiCloudRolloutRequest) (service.MultiCloudRolloutStatusView, error) {
		var rollout *domain.MultiCloudRollout
		if b.Rollout != nil {
			r := domain.MultiCloudRollout(*b.Rollout)
			rollout = &r
		}
		return svc.UpdateMultiCloudRolloutFromAPI(ctx, service.UpdateMultiCloudRolloutAPIInput{
			Rollout:            rollout,
			QuarantinedDrivers: b.QuarantinedDrivers,
			Reason:             deref(b.Reason),
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.UpdateMultiCloudRollout200JSONResponse(multiCloudRolloutStatusDTO(out)), nil
}

func (a *API) ResolveMultiCloudTransition(ctx context.Context, req gen.ResolveMultiCloudTransitionRequestObject) (gen.ResolveMultiCloudTransitionResponseObject, error) {
	svc, err := a.requireMultiCloud()
	if err != nil {
		return nil, err
	}
	err = requireBodyErr(req.Body, func(b *gen.ResolveMultiCloudTransitionRequest) error {
		return svc.ResolveTransitionFromAPI(ctx, service.ResolveTransitionAPIInput{
			TenantID:                 b.TenantId,
			TransitionID:             b.TransitionId,
			ExpectedDispatchRevision: b.ExpectedDispatchRevision,
			VerificationConclusion:   b.VerificationConclusion,
			VerificationNote:         b.VerificationNote,
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.ResolveMultiCloudTransition204Response{}, nil
}

func (a *API) ClearMultiCloudFreshCreateGrant(ctx context.Context, req gen.ClearMultiCloudFreshCreateGrantRequestObject) (gen.ClearMultiCloudFreshCreateGrantResponseObject, error) {
	svc, err := a.requireMultiCloud()
	if err != nil {
		return nil, err
	}
	err = requireBodyErr(req.Body, func(b *gen.ClearMultiCloudFreshCreateGrantRequest) error {
		if b.ExpectedGeneration < 0 || b.ExpectedGeneration > math.MaxInt32 {
			return errs.New(errs.CodeInvalidArgument, "expected_generation out of range")
		}
		return svc.ClearFreshCreateGrantFromAPI(ctx, service.ClearFreshCreateGrantAPIInput{
			TenantID:           b.TenantId,
			InstanceID:         b.InstanceId,
			ExpectedGeneration: int32(b.ExpectedGeneration),
			Reason:             b.Reason,
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.ClearMultiCloudFreshCreateGrant204Response{}, nil
}
