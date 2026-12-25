package handler

import (
	"context"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
)

func alertChannelDTO(v service.AlertChannelView) gen.AlertChannel {
	return gen.AlertChannel{
		Id:          v.ID,
		Name:        v.Name,
		ChannelType: gen.AlertChannelType(v.ChannelType),
		Enabled:     v.Enabled,
		Events:      typed[gen.AlertEventType](v.Events),
		UrlHost:     optStr(v.URLHost),
		HasSecret:   v.HasSecret,
		HeaderNames: nonNil(v.HeaderNames),
		Recipients:  nonNil(v.Recipients),
		CreatedBy:   v.CreatedBy,
		CreatedAt:   v.CreatedAt,
		UpdatedAt:   v.UpdatedAt,
	}
}

func alertConfigFromDTO(c *gen.AlertChannelConfigInput) *domain.AlertChannelConfig {
	if c == nil {
		return nil
	}
	out := &domain.AlertChannelConfig{
		URL:         deref(c.Url),
		Secret:      deref(c.Secret),
		ClearSecret: deref(c.ClearSecret),
	}
	if c.Headers != nil {
		out.Headers = *c.Headers
	}
	if c.Recipients != nil {
		out.Recipients = *c.Recipients
	}
	return out
}

func (a *API) ListAlertChannels(ctx context.Context, _ gen.ListAlertChannelsRequestObject) (gen.ListAlertChannelsResponseObject, error) {
	items, err := a.Alerts.ListChannels(ctx)
	if err != nil {
		return nil, err
	}
	return gen.ListAlertChannels200JSONResponse{Items: mapSlice(items, alertChannelDTO)}, nil
}

func (a *API) CreateAlertChannel(ctx context.Context, req gen.CreateAlertChannelRequestObject) (gen.CreateAlertChannelResponseObject, error) {
	v, err := requireBody(req.Body, func(b *gen.CreateAlertChannelRequest) (service.AlertChannelView, error) {
		return a.Alerts.CreateChannel(ctx, service.AlertChannelInput{
			Name:        ptr(b.Name),
			ChannelType: string(b.ChannelType),
			Enabled:     b.Enabled,
			Events:      strsPtr(b.Events),
			Config:      alertConfigFromDTO(&b.Config),
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.CreateAlertChannel201JSONResponse(alertChannelDTO(v)), nil
}

func (a *API) GetAlertChannel(ctx context.Context, req gen.GetAlertChannelRequestObject) (gen.GetAlertChannelResponseObject, error) {
	v, err := a.Alerts.GetChannel(ctx, req.Channel)
	if err != nil {
		return nil, err
	}
	return gen.GetAlertChannel200JSONResponse(alertChannelDTO(v)), nil
}

func (a *API) UpdateAlertChannel(ctx context.Context, req gen.UpdateAlertChannelRequestObject) (gen.UpdateAlertChannelResponseObject, error) {
	v, err := requireBody(req.Body, func(b *gen.UpdateAlertChannelRequest) (service.AlertChannelView, error) {
		return a.Alerts.UpdateChannel(ctx, req.Channel, service.AlertChannelInput{
			Name:    b.Name,
			Enabled: b.Enabled,
			Events:  strsPtr(b.Events),
			Config:  alertConfigFromDTO(b.Config),
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.UpdateAlertChannel200JSONResponse(alertChannelDTO(v)), nil
}

func (a *API) DeleteAlertChannel(ctx context.Context, req gen.DeleteAlertChannelRequestObject) (gen.DeleteAlertChannelResponseObject, error) {
	if err := a.Alerts.DeleteChannel(ctx, req.Channel); err != nil {
		return nil, err
	}
	return gen.DeleteAlertChannel204Response{}, nil
}

func (a *API) TestAlertChannel(ctx context.Context, req gen.TestAlertChannelRequestObject) (gen.TestAlertChannelResponseObject, error) {
	res, err := a.Alerts.TestChannel(requestContext(ctx), req.Channel)
	if err != nil {
		return nil, err
	}
	return gen.TestAlertChannel200JSONResponse{
		Ok:         res.OK,
		StatusCode: optPos(res.StatusCode),
		ErrorClass: optStr(res.ErrorClass),
		LatencyMs:  res.LatencyMS,
	}, nil
}

func (a *API) ListAlertDeliveries(ctx context.Context, req gen.ListAlertDeliveriesRequestObject) (gen.ListAlertDeliveriesResponseObject, error) {
	items, err := a.Alerts.ListDeliveries(ctx, deref(req.Params.ChannelId), deref(req.Params.Limit))
	if err != nil {
		return nil, err
	}
	return gen.ListAlertDeliveries200JSONResponse{
		Items: mapSlice(items, func(d service.AlertDeliveryView) gen.AlertDelivery {
			return gen.AlertDelivery{
				Id:           d.ID,
				ChannelId:    d.ChannelID,
				EventType:    d.EventType,
				Status:       gen.AlertDeliveryStatus(d.Status),
				StatusCode:   int(d.StatusCode),
				ErrorClass:   optStr(d.ErrorClass),
				AttemptCount: int(d.AttemptCount),
				CreatedAt:    d.CreatedAt,
				DeliveredAt:  d.DeliveredAt,
			}
		}),
	}, nil
}

func otlpExporterDTO(v service.TenantOTLPExporterView) gen.TenantOtlpExporter {
	return gen.TenantOtlpExporter{
		Id:            v.ID,
		Name:          v.Name,
		Endpoint:      v.Endpoint,
		Protocol:      gen.TenantOtlpExporterProtocol(v.Protocol),
		Enabled:       v.Enabled,
		HeaderNames:   nonNil(v.HeaderNames),
		ExportTraces:  v.ExportTraces,
		ExportMetrics: v.ExportMetrics,
		IncludeBodies: v.IncludeBodies,
		CreatedBy:     v.CreatedBy,
		CreatedAt:     v.CreatedAt,
		UpdatedAt:     v.UpdatedAt,
	}
}

func (a *API) ListTenantOtlpExporters(ctx context.Context, _ gen.ListTenantOtlpExportersRequestObject) (gen.ListTenantOtlpExportersResponseObject, error) {
	items, err := a.OTLPExporters.List(ctx)
	if err != nil {
		return nil, err
	}
	return gen.ListTenantOtlpExporters200JSONResponse{Items: mapSlice(items, otlpExporterDTO)}, nil
}

func (a *API) CreateTenantOtlpExporter(ctx context.Context, req gen.CreateTenantOtlpExporterRequestObject) (gen.CreateTenantOtlpExporterResponseObject, error) {
	v, err := requireBody(req.Body, func(b *gen.CreateTenantOtlpExporterRequest) (service.TenantOTLPExporterView, error) {
		return a.OTLPExporters.Create(ctx, service.TenantOTLPExporterInput{
			Name:          ptr(b.Name),
			Endpoint:      ptr(b.Endpoint),
			Enabled:       b.Enabled,
			Headers:       b.Headers,
			ExportTraces:  b.ExportTraces,
			ExportMetrics: b.ExportMetrics,
			IncludeBodies: b.IncludeBodies,
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.CreateTenantOtlpExporter201JSONResponse(otlpExporterDTO(v)), nil
}

func (a *API) GetTenantOtlpExporter(ctx context.Context, req gen.GetTenantOtlpExporterRequestObject) (gen.GetTenantOtlpExporterResponseObject, error) {
	v, err := a.OTLPExporters.Get(ctx, req.Exporter)
	if err != nil {
		return nil, err
	}
	return gen.GetTenantOtlpExporter200JSONResponse(otlpExporterDTO(v)), nil
}

func (a *API) UpdateTenantOtlpExporter(ctx context.Context, req gen.UpdateTenantOtlpExporterRequestObject) (gen.UpdateTenantOtlpExporterResponseObject, error) {
	v, err := requireBody(req.Body, func(b *gen.UpdateTenantOtlpExporterRequest) (service.TenantOTLPExporterView, error) {
		return a.OTLPExporters.Update(ctx, req.Exporter, service.TenantOTLPExporterInput{
			Name:          b.Name,
			Endpoint:      b.Endpoint,
			Enabled:       b.Enabled,
			Headers:       b.Headers,
			ExportTraces:  b.ExportTraces,
			ExportMetrics: b.ExportMetrics,
			IncludeBodies: b.IncludeBodies,
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.UpdateTenantOtlpExporter200JSONResponse(otlpExporterDTO(v)), nil
}

func (a *API) DeleteTenantOtlpExporter(ctx context.Context, req gen.DeleteTenantOtlpExporterRequestObject) (gen.DeleteTenantOtlpExporterResponseObject, error) {
	if err := a.OTLPExporters.Delete(ctx, req.Exporter); err != nil {
		return nil, err
	}
	return gen.DeleteTenantOtlpExporter204Response{}, nil
}

func (a *API) TestTenantOtlpExporter(ctx context.Context, req gen.TestTenantOtlpExporterRequestObject) (gen.TestTenantOtlpExporterResponseObject, error) {
	res, err := a.OTLPExporters.Test(requestContext(ctx), req.Exporter)
	if err != nil {
		return nil, err
	}
	return gen.TestTenantOtlpExporter200JSONResponse{
		Ok:         res.OK,
		StatusCode: optPos(res.StatusCode),
		ErrorClass: optStr(res.ErrorClass),
		LatencyMs:  res.LatencyMS,
	}, nil
}
