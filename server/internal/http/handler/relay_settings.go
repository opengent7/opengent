package handler

import (
	"context"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// 公网中继的平台开关与证书续期申请（确认事项 34/53、49）。

func relaySettingsDTO(v service.RelaySettingsView) gen.RelaySettings {
	available := v.RelayAvailable
	return gen.RelaySettings{
		PlatformEntryChooser: gen.RelaySettingsPlatformEntryChooser(v.PlatformEntryChooser),
		CertRenewal:          gen.RelaySettingsCertRenewal(v.CertRenewal), RelayAvailable: &available,
	}
}

// GetRelaySettings 返回平台的中继设置。
func (a *API) GetRelaySettings(ctx context.Context, _ gen.GetRelaySettingsRequestObject) (gen.GetRelaySettingsResponseObject, error) {
	v, err := a.Platform.GetRelaySettings(ctx)
	if err != nil {
		return nil, err
	}
	return gen.GetRelaySettings200JSONResponse(relaySettingsDTO(v)), nil
}

// UpdateRelaySettings 修改平台的中继设置。
func (a *API) UpdateRelaySettings(ctx context.Context, req gen.UpdateRelaySettingsRequestObject) (gen.UpdateRelaySettingsResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	v, err := a.Platform.UpdateRelaySettings(ctx, domain.RelaySettings{
		PlatformEntryChooser: string(req.Body.PlatformEntryChooser), CertRenewal: string(req.Body.CertRenewal),
	})
	if err != nil {
		return nil, err
	}
	return gen.UpdateRelaySettings200JSONResponse(relaySettingsDTO(v)), nil
}

func relayCertRenewalDTO(r sqlc.RelayCertRenewal) gen.RelayCertRenewal {
	out := gen.RelayCertRenewal{
		Id: r.ID, RelayName: r.RelayName, SpkiSha256: r.SpkiSha256, Status: gen.RelayCertRenewalStatus(r.Status),
		CurrentNotAfter: timePtr(r.CurrentNotAfter), RequestCount: int(r.RequestCount), LastRequestedAt: r.LastRequestedAt.Time,
		RequestedBy: r.RequestedBy, DecidedAt: timePtr(r.DecidedAt), IssuedSerial: r.IssuedSerial,
		IssuedNotAfter: timePtr(r.IssuedNotAfter), CreatedAt: r.CreatedAt.Time, UpdatedAt: r.UpdatedAt.Time,
	}
	if r.DecidedBy.Valid {
		out.DecidedBy = &r.DecidedBy.String
	}
	return out
}

// ListRelayCertRenewals 列出中继证书续期申请。
func (a *API) ListRelayCertRenewals(ctx context.Context, req gen.ListRelayCertRenewalsRequestObject) (gen.ListRelayCertRenewalsResponseObject, error) {
	page, err := a.Platform.ListRelayCertRenewals(ctx, deref(req.Params.OpenOnly), deref(req.Params.PageSize), deref(req.Params.PageToken))
	if err != nil {
		return nil, err
	}
	out := gen.RelayCertRenewalList{Items: make([]gen.RelayCertRenewal, 0, len(page.Items))}
	for _, r := range page.Items {
		out.Items = append(out.Items, relayCertRenewalDTO(r))
	}
	if page.NextPageToken != "" {
		out.NextPageToken = &page.NextPageToken
	}
	return gen.ListRelayCertRenewals200JSONResponse(out), nil
}

// ApproveRelayCertRenewal 批准中继证书续期。
func (a *API) ApproveRelayCertRenewal(ctx context.Context, req gen.ApproveRelayCertRenewalRequestObject) (gen.ApproveRelayCertRenewalResponseObject, error) {
	r, err := a.Platform.DecideRelayCertRenewal(ctx, req.Renewal, true)
	if err != nil {
		return nil, err
	}
	return gen.ApproveRelayCertRenewal200JSONResponse(relayCertRenewalDTO(r)), nil
}

// RejectRelayCertRenewal 驳回中继证书续期。
func (a *API) RejectRelayCertRenewal(ctx context.Context, req gen.RejectRelayCertRenewalRequestObject) (gen.RejectRelayCertRenewalResponseObject, error) {
	r, err := a.Platform.DecideRelayCertRenewal(ctx, req.Renewal, false)
	if err != nil {
		return nil, err
	}
	return gen.RejectRelayCertRenewal200JSONResponse(relayCertRenewalDTO(r)), nil
}
