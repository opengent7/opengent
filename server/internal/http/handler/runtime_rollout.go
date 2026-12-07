package handler

import (
	"context"

	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
)

func (a *API) CreateRuntimeRollout(ctx context.Context, req gen.CreateRuntimeRolloutRequestObject) (gen.CreateRuntimeRolloutResponseObject, error) {
	v, err := requireBody(req.Body, func(b *gen.CreateRuntimeRolloutRequest) (service.RuntimeRolloutView, error) {
		return a.RuntimeRollouts.Create(ctx, service.CreateRuntimeRolloutInput{
			Force: deref(b.Force), Reason: deref(b.Reason), RuntimeVersionID: b.RuntimeVersionId,
			Strategy: string(b.Strategy), CanaryPercent: b.CanaryPercent, FailureThresholdPercent: b.FailureThresholdPercent,
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.CreateRuntimeRollout201JSONResponse(runtimeRolloutDTO(v)), nil
}

func (a *API) ListRuntimeRollouts(ctx context.Context, req gen.ListRuntimeRolloutsRequestObject) (gen.ListRuntimeRolloutsResponseObject, error) {
	size, token := pageParams(req.Params.PageSize, req.Params.PageToken)
	page, err := a.RuntimeRollouts.List(ctx, size, token)
	if err != nil {
		return nil, err
	}
	return gen.ListRuntimeRollouts200JSONResponse{Items: mapSlice(page.Items, runtimeRolloutDTO), NextPageToken: optStr(page.NextPageToken)}, nil
}

func (a *API) GetRuntimeRollout(ctx context.Context, req gen.GetRuntimeRolloutRequestObject) (gen.GetRuntimeRolloutResponseObject, error) {
	v, err := a.RuntimeRollouts.Get(ctx, req.Rollout)
	if err != nil {
		return nil, err
	}
	return gen.GetRuntimeRollout200JSONResponse(runtimeRolloutDTO(v)), nil
}

func (a *API) PauseRuntimeRollout(ctx context.Context, req gen.PauseRuntimeRolloutRequestObject) (gen.PauseRuntimeRolloutResponseObject, error) {
	v, err := a.RuntimeRollouts.Change(ctx, req.Rollout, "pause", 0)
	if err != nil {
		return nil, err
	}
	return gen.PauseRuntimeRollout200JSONResponse(runtimeRolloutDTO(v)), nil
}

func (a *API) ResumeRuntimeRollout(ctx context.Context, req gen.ResumeRuntimeRolloutRequestObject) (gen.ResumeRuntimeRolloutResponseObject, error) {
	v, err := a.RuntimeRollouts.Change(ctx, req.Rollout, "resume", 0)
	if err != nil {
		return nil, err
	}
	return gen.ResumeRuntimeRollout200JSONResponse(runtimeRolloutDTO(v)), nil
}

func (a *API) CancelRuntimeRollout(ctx context.Context, req gen.CancelRuntimeRolloutRequestObject) (gen.CancelRuntimeRolloutResponseObject, error) {
	v, err := a.RuntimeRollouts.Change(ctx, req.Rollout, "cancel", 0)
	if err != nil {
		return nil, err
	}
	return gen.CancelRuntimeRollout200JSONResponse(runtimeRolloutDTO(v)), nil
}

func (a *API) PromoteRuntimeRollout(ctx context.Context, req gen.PromoteRuntimeRolloutRequestObject) (gen.PromoteRuntimeRolloutResponseObject, error) {
	v, err := requireBody(req.Body, func(b *gen.PromoteRuntimeRolloutRequest) (service.RuntimeRolloutView, error) {
		return a.RuntimeRollouts.Change(ctx, req.Rollout, "promote", b.CanaryPercent)
	})
	if err != nil {
		return nil, err
	}
	return gen.PromoteRuntimeRollout200JSONResponse(runtimeRolloutDTO(v)), nil
}

func runtimeRolloutDTO(v service.RuntimeRolloutView) gen.RuntimeRollout {
	p := v.Progress
	return gen.RuntimeRollout{
		Id: v.ID, RuntimeVersionId: v.RuntimeVersionID, Strategy: gen.RuntimeRolloutStrategy(v.Strategy), CanaryPercent: v.CanaryPercent, FailureThresholdPercent: v.FailureThresholdPercent, Status: gen.RuntimeRolloutStatus(v.Status), PauseReason: v.PauseReason, CreatedBy: v.CreatedBy, CreatedAt: v.CreatedAt, UpdatedAt: v.UpdatedAt,
		Progress: gen.RuntimeRolloutProgress{Pending: p.Pending, WaitingImage: &p.WaitingImage, Upgrading: p.Upgrading, Applied: p.Applied, Failed: p.Failed, RemainingEligible: v.RemainingEligible},
	}
}
