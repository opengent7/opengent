package handler

import (
	"context"

	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
)

// RuntimeRolloutService is the platform release API consumed by the handlers.
type RuntimeRolloutService interface {
	Create(context.Context, service.CreateRuntimeRolloutInput) (service.RuntimeRolloutView, error)
	Get(context.Context, string) (service.RuntimeRolloutView, error)
	List(context.Context, int, string) (service.RuntimeRolloutPage, error)
	Change(context.Context, string, string, int) (service.RuntimeRolloutView, error)
}

// CreateRuntimeRollout creates a platform release and switches the default version.
func (a *API) CreateRuntimeRollout(ctx context.Context, req gen.CreateRuntimeRolloutRequestObject) (gen.CreateRuntimeRolloutResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	b := req.Body
	v, err := a.RuntimeRollouts.Create(ctx, service.CreateRuntimeRolloutInput{Force: deref(b.Force), Reason: deref(b.Reason), RuntimeVersionID: b.RuntimeVersionId, Strategy: string(b.Strategy), CanaryPercent: b.CanaryPercent, FailureThresholdPercent: b.FailureThresholdPercent})
	if err != nil {
		return nil, err
	}
	return gen.CreateRuntimeRollout201JSONResponse(runtimeRolloutDTO(v)), nil
}

// ListRuntimeRollouts returns a page of platform releases.
func (a *API) ListRuntimeRollouts(ctx context.Context, req gen.ListRuntimeRolloutsRequestObject) (gen.ListRuntimeRolloutsResponseObject, error) {
	page, err := a.RuntimeRollouts.List(ctx, deref(req.Params.PageSize), deref(req.Params.PageToken))
	if err != nil {
		return nil, err
	}
	out := gen.RuntimeRolloutList{Items: []gen.RuntimeRollout{}}
	for _, v := range page.Items {
		out.Items = append(out.Items, runtimeRolloutDTO(v))
	}
	if page.NextPageToken != "" {
		out.NextPageToken = &page.NextPageToken
	}
	return gen.ListRuntimeRollouts200JSONResponse(out), nil
}

// GetRuntimeRollout returns progress for a platform release.
func (a *API) GetRuntimeRollout(ctx context.Context, req gen.GetRuntimeRolloutRequestObject) (gen.GetRuntimeRolloutResponseObject, error) {
	v, err := a.RuntimeRollouts.Get(ctx, req.Rollout)
	if err != nil {
		return nil, err
	}
	return gen.GetRuntimeRollout200JSONResponse(runtimeRolloutDTO(v)), nil
}

// PauseRuntimeRollout stops scheduling additional instances.
func (a *API) PauseRuntimeRollout(ctx context.Context, req gen.PauseRuntimeRolloutRequestObject) (gen.PauseRuntimeRolloutResponseObject, error) {
	v, err := a.RuntimeRollouts.Change(ctx, req.Rollout, "pause", 0)
	if err != nil {
		return nil, err
	}
	return gen.PauseRuntimeRollout200JSONResponse(runtimeRolloutDTO(v)), nil
}

// ResumeRuntimeRollout resumes a paused release.
func (a *API) ResumeRuntimeRollout(ctx context.Context, req gen.ResumeRuntimeRolloutRequestObject) (gen.ResumeRuntimeRolloutResponseObject, error) {
	v, err := a.RuntimeRollouts.Change(ctx, req.Rollout, "resume", 0)
	if err != nil {
		return nil, err
	}
	return gen.ResumeRuntimeRollout200JSONResponse(runtimeRolloutDTO(v)), nil
}

// CancelRuntimeRollout ends a release without reverting previously assigned versions.
func (a *API) CancelRuntimeRollout(ctx context.Context, req gen.CancelRuntimeRolloutRequestObject) (gen.CancelRuntimeRolloutResponseObject, error) {
	v, err := a.RuntimeRollouts.Change(ctx, req.Rollout, "cancel", 0)
	if err != nil {
		return nil, err
	}
	return gen.CancelRuntimeRollout200JSONResponse(runtimeRolloutDTO(v)), nil
}

// PromoteRuntimeRollout increases the stable canary population.
func (a *API) PromoteRuntimeRollout(ctx context.Context, req gen.PromoteRuntimeRolloutRequestObject) (gen.PromoteRuntimeRolloutResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	v, err := a.RuntimeRollouts.Change(ctx, req.Rollout, "promote", req.Body.CanaryPercent)
	if err != nil {
		return nil, err
	}
	return gen.PromoteRuntimeRollout200JSONResponse(runtimeRolloutDTO(v)), nil
}

func runtimeRolloutDTO(v service.RuntimeRolloutView) gen.RuntimeRollout {
	r, p := v.Rollout, v.Progress
	return gen.RuntimeRollout{
		Id: r.ID, RuntimeVersionId: r.RuntimeVersionID, Strategy: gen.RuntimeRolloutStrategy(r.Strategy), CanaryPercent: int(r.CanaryPercent), FailureThresholdPercent: int(r.FailureThresholdPercent), Status: gen.RuntimeRolloutStatus(r.Status), PauseReason: r.PauseReason, CreatedBy: r.CreatedBy, CreatedAt: r.CreatedAt.Time, UpdatedAt: r.UpdatedAt.Time,
		Progress: gen.RuntimeRolloutProgress{Pending: p.Pending, WaitingImage: &p.WaitingImage, Upgrading: p.Upgrading, Applied: p.Applied, Failed: p.Failed, RemainingEligible: v.RemainingEligible},
	}
}
