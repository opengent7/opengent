package handler

import (
	"context"

	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
)

func (a *API) VerifyRuntime(ctx context.Context, req gen.VerifyRuntimeRequestObject) (gen.VerifyRuntimeResponseObject, error) {
	v, err := a.RuntimeVerifications.Create(ctx, req.RuntimeVersion)
	if err != nil {
		return nil, err
	}
	return gen.VerifyRuntime202JSONResponse(runtimeVerificationDTO(v)), nil
}

func (a *API) ListRuntimeVerifications(ctx context.Context, req gen.ListRuntimeVerificationsRequestObject) (gen.ListRuntimeVerificationsResponseObject, error) {
	size, token := pageParams(req.Params.PageSize, req.Params.PageToken)
	page, err := a.RuntimeVerifications.List(ctx, req.RuntimeVersion, size, token)
	if err != nil {
		return nil, err
	}
	return gen.ListRuntimeVerifications200JSONResponse{Items: mapSlice(page.Items, runtimeVerificationDTO), NextPageToken: optStr(page.NextPageToken)}, nil
}

func runtimeVerificationDTO(v service.RuntimeVerificationView) gen.RuntimeVerification {
	out := gen.RuntimeVerification{
		MetadataRevision: ptr(v.MetadataRevision),
		Id:               v.ID, RuntimeVersionId: v.RuntimeVersionID, Status: gen.RuntimeVerificationStatus(v.Status), TenantId: v.TenantID,
		InstanceId: optStr(v.InstanceID), Error: v.Error, CreatedBy: v.CreatedBy,
		CreatedAt: v.CreatedAt, UpdatedAt: v.UpdatedAt, FinishedAt: v.FinishedAt,
		Report: gen.RuntimeVerificationReport{StartedAt: v.Report.StartedAt, DurationMs: v.Report.DurationMS},
	}
	out.Report.Checks = make([]gen.RuntimeVerificationCheck, len(v.Report.Checks))
	for i, c := range v.Report.Checks {
		out.Report.Checks[i] = gen.RuntimeVerificationCheck{Name: c.Name, Status: gen.RuntimeVerificationCheckStatus(c.Status), Detail: c.Detail}
	}
	if v.Report.Coverage != nil {
		out.Report.Coverage = &gen.RuntimeVerificationCoverage{
			Selfcheck: gen.RuntimeVerificationCoverageSelfcheck(v.Report.Coverage.SelfCheck),
			GateB:     gen.RuntimeVerificationCoverageGateB(v.Report.Coverage.GateB),
		}
	}
	return out
}
