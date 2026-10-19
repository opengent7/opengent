package handler

import (
	"context"
	"encoding/json"

	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// VerifyRuntime starts automatic verification in the configured project.
func (a *API) VerifyRuntime(ctx context.Context, req gen.VerifyRuntimeRequestObject) (gen.VerifyRuntimeResponseObject, error) {
	v, err := a.RuntimeVerifications.Create(ctx, req.RuntimeVersion)
	if err != nil {
		return nil, err
	}
	dto, err := runtimeVerificationDTO(v)
	if err != nil {
		return nil, err
	}
	return gen.VerifyRuntime202JSONResponse(dto), nil
}

// ListRuntimeVerifications returns the latest reports first.
func (a *API) ListRuntimeVerifications(ctx context.Context, req gen.ListRuntimeVerificationsRequestObject) (gen.ListRuntimeVerificationsResponseObject, error) {
	page, err := a.RuntimeVerifications.List(ctx, req.RuntimeVersion, deref(req.Params.PageSize), deref(req.Params.PageToken))
	if err != nil {
		return nil, err
	}
	out := gen.ListRuntimeVerifications200JSONResponse{Items: make([]gen.RuntimeVerification, 0, len(page.Items)), NextPageToken: &page.NextPageToken}
	for _, v := range page.Items {
		dto, err := runtimeVerificationDTO(v)
		if err != nil {
			return nil, err
		}
		out.Items = append(out.Items, dto)
	}
	return out, nil
}

func runtimeVerificationDTO(v sqlc.RuntimeVerification) (gen.RuntimeVerification, error) {
	out := gen.RuntimeVerification{Id: v.ID, RuntimeVersionId: v.RuntimeVersionID, Status: gen.RuntimeVerificationStatus(v.Status), TenantId: v.TenantID, Error: v.Error, CreatedBy: v.CreatedBy, CreatedAt: v.CreatedAt.Time, UpdatedAt: v.UpdatedAt.Time, FinishedAt: timePtr(v.FinishedAt)}
	if v.InstanceID.Valid {
		out.InstanceId = &v.InstanceID.String
	}
	err := json.Unmarshal(v.Report, &out.Report)
	return out, err
}
