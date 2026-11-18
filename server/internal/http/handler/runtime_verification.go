package handler

import (
	"context"

	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
)

// VerifyRuntime starts automatic verification in the configured project.
func (a *API) VerifyRuntime(ctx context.Context, req gen.VerifyRuntimeRequestObject) (gen.VerifyRuntimeResponseObject, error) {
	v, err := a.RuntimeVerifications.Create(ctx, req.RuntimeVersion)
	if err != nil {
		return nil, err
	}
	return gen.VerifyRuntime202JSONResponse(runtimeVerificationDTO(v)), nil
}

// ListRuntimeVerifications returns the latest reports first.
func (a *API) ListRuntimeVerifications(ctx context.Context, req gen.ListRuntimeVerificationsRequestObject) (gen.ListRuntimeVerificationsResponseObject, error) {
	page, err := a.RuntimeVerifications.List(ctx, req.RuntimeVersion, deref(req.Params.PageSize), deref(req.Params.PageToken))
	if err != nil {
		return nil, err
	}
	out := gen.ListRuntimeVerifications200JSONResponse{Items: make([]gen.RuntimeVerification, 0, len(page.Items)), NextPageToken: &page.NextPageToken}
	for _, v := range page.Items {
		out.Items = append(out.Items, runtimeVerificationDTO(v))
	}
	return out, nil
}

func runtimeVerificationDTO(v service.RuntimeVerificationView) gen.RuntimeVerification {
	out := gen.RuntimeVerification{
		Id: v.ID, RuntimeVersionId: v.RuntimeVersionID, Status: gen.RuntimeVerificationStatus(v.Status), TenantId: v.TenantID,
		InstanceId: optString(v.InstanceID), Error: v.Error, CreatedBy: v.CreatedBy,
		CreatedAt: v.CreatedAt, UpdatedAt: v.UpdatedAt, FinishedAt: v.FinishedAt,
		Report: gen.RuntimeVerificationReport{StartedAt: v.Report.StartedAt, DurationMs: v.Report.DurationMS},
	}
	// 报告中没有 checks 时保持输出 null（与直接解码报告时一致）。
	if v.Report.Checks != nil {
		out.Report.Checks = make([]gen.RuntimeVerificationCheck, 0, len(v.Report.Checks))
		for _, c := range v.Report.Checks {
			out.Report.Checks = append(out.Report.Checks, gen.RuntimeVerificationCheck{Name: c.Name, Status: gen.RuntimeVerificationCheckStatus(c.Status), Detail: c.Detail})
		}
	}
	return out
}
