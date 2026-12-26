package handler

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/service"
)

func (a *API) GetTenant(ctx context.Context, _ gen.GetTenantRequestObject) (gen.GetTenantResponseObject, error) {
	v, err := a.Tenants.Get(ctx)
	if err != nil {
		return nil, err
	}
	return gen.GetTenant200JSONResponse(tenantDTO(v)), nil
}

func (a *API) UpdateTenant(ctx context.Context, req gen.UpdateTenantRequestObject) (gen.UpdateTenantResponseObject, error) {
	v, err := requireBody(req.Body, func(b *gen.UpdateTenantJSONRequestBody) (*service.TenantView, error) {
		in := service.TenantUpdate{
			Name: b.Name, DefaultTimezone: b.DefaultTimezone, MaintenanceWindow: b.MaintenanceWindow, DefaultLocale: strPtr(b.DefaultLocale),
		}
		var err error
		if in.DefaultCustomImageID, err = nullableID(b.DefaultCustomImageId, "default_custom_image_id"); err != nil {
			return nil, err
		}
		return a.Tenants.Update(ctx, in)
	})
	if err != nil {
		return nil, err
	}
	return gen.UpdateTenant200JSONResponse(tenantDTO(v)), nil
}

func (a *API) ListTenants(ctx context.Context, req gen.ListTenantsRequestObject) (gen.ListTenantsResponseObject, error) {
	ids := deref(req.Params.Id)
	if len(ids) > 200 {
		return nil, errs.New(errs.CodeInvalidArgument, "at most 200 id values are allowed").WithDetails(map[string]any{"field": "id"})
	}
	size, token := pageParams(req.Params.PageSize, req.Params.PageToken)
	in := service.TenantListInput{
		Query: deref(req.Params.Q), PlanID: deref(req.Params.PlanId), IDs: ids, IncludeTotal: deref(req.Params.IncludeTotal),
		PageSize: size, PageToken: token,
	}
	if st := req.Params.Status; st != nil {
		if !st.Valid() {
			return nil, errs.New(errs.CodeInvalidArgument, "invalid status").WithDetails(map[string]any{"field": "status"})
		}
		in.Status = string(*st)
	}
	page, err := a.Tenants.List(ctx, in)
	if err != nil {
		return nil, err
	}
	return gen.ListTenants200JSONResponse{Items: mapSlice(page.Items, tenantDTO), Total: page.Total, NextPageToken: optStr(page.NextPageToken)}, nil
}

func (a *API) CreateTenant(ctx context.Context, req gen.CreateTenantRequestObject) (gen.CreateTenantResponseObject, error) {
	res, err := requireBody(req.Body, func(b *gen.CreateTenantRequest) (*service.CreateTenantResult, error) {
		return a.Tenants.Create(ctx, service.CreateTenantInput{
			Name: b.Name, Slug: b.Slug, PlanID: deref(b.PlanId), DefaultTimezone: deref(b.DefaultTimezone),
			DefaultLocale: enumStr(b.DefaultLocale), AdminEmail: b.Admin.Email, AdminName: deref(b.Admin.Name),
		})
	})
	if err != nil {
		return nil, err
	}
	resp := gen.CreateTenant201JSONResponse{Tenant: tenantDTO(res.Tenant), DefaultProjectId: res.DefaultProjectID}
	resp.Admin.UserId, resp.Admin.Email, resp.Admin.Created, resp.Admin.InitialPassword = res.AdminUserID, res.AdminEmail, res.AdminCreated, optStr(res.AdminInitialPassword)
	return resp, nil
}

func (a *API) SuspendTenant(ctx context.Context, req gen.SuspendTenantRequestObject) (gen.SuspendTenantResponseObject, error) {
	v, err := a.Tenants.ChangeStatus(ctx, "suspend", statusReason(req.Body))
	if err != nil {
		return nil, err
	}
	return gen.SuspendTenant200JSONResponse(tenantDTO(v)), nil
}

func (a *API) ResumeTenant(ctx context.Context, req gen.ResumeTenantRequestObject) (gen.ResumeTenantResponseObject, error) {
	v, err := a.Tenants.ChangeStatus(ctx, "resume", statusReason(req.Body))
	if err != nil {
		return nil, err
	}
	return gen.ResumeTenant200JSONResponse(tenantDTO(v)), nil
}

func (a *API) SetTenantPlan(ctx context.Context, req gen.SetTenantPlanRequestObject) (gen.SetTenantPlanResponseObject, error) {
	v, err := requireBody(req.Body, func(b *gen.SetTenantPlanRequest) (*service.TenantView, error) {
		return a.Tenants.SetPlan(ctx, b.PlanId, quotasFromDTO(b.QuotaOverrides))
	})
	if err != nil {
		return nil, err
	}
	return gen.SetTenantPlan200JSONResponse(tenantDTO(v)), nil
}

func (a *API) ListPlans(ctx context.Context, _ gen.ListPlansRequestObject) (gen.ListPlansResponseObject, error) {
	plans, err := a.Tenants.ListPlans(ctx)
	if err != nil {
		return nil, err
	}
	return gen.ListPlans200JSONResponse{Items: mapSlice(plans, planDTO)}, nil
}

func planDTO(p service.PlanView) gen.Plan {
	item := gen.Plan{Id: p.ID, Key: p.Key, Name: p.Name, DefaultQuotas: quotasDTO(p.DefaultQuotas), IsDefault: p.IsDefault, AllowSaasSandbox: &p.AllowSaaSSandbox, SelfService: &p.SelfService, AllowRelay: &p.AllowRelay}
	if p.MaxProjects != nil {
		item.MaxProjects = ptr(int(*p.MaxProjects))
	}
	return item
}

func statusReason(b *gen.TenantStatusChange) string {
	if b == nil {
		return ""
	}
	return deref(b.Reason)
}

func tenantDTO(v *service.TenantView) gen.Tenant {
	var window *gen.MaintenanceWindow
	if w := v.MaintenanceWindow; w != nil {
		window = &gen.MaintenanceWindow{Days: w.Days, Start: w.Start, DurationMinutes: w.DurationMinutes}
	}
	sp := v.SecurityPolicy
	spDTO := applySecurityPolicySwitches(gen.TenantSecurityPolicy{
		MinSandboxLevel:                gen.TenantSecurityPolicyMinSandboxLevel(sp.MinSandboxLevel),
		AllowMemberCapabilities:        sp.AllowMemberCapabilities,
		AllowDirectModelKeys:           &sp.AllowDirectModelKeys,
		BreakGlassApproval:             (*gen.TenantSecurityPolicyBreakGlassApproval)(&sp.BreakGlassApproval),
		AllowMcpEndpoint:               &sp.AllowMCPEndpoint,
		InstanceModelGateway:           &sp.InstanceModelGateway,
		AllowModelVirtualKeys:          &sp.AllowModelVirtualKeys,
		ModelVirtualKeyMaxTtlDays:      &sp.ModelVirtualKeyMaxTTLDays,
		ModelGatewayLoopGuard:          &sp.ModelGatewayLoopGuard,
		ModelGatewayStreamContinuation: &sp.ModelGatewayStreamContinuation,
		ModelGatewayPiiMasking:         &sp.ModelGatewayPIIMasking,
		ModelGatewayContentRouting:     &sp.ModelGatewayContentRouting,
	}, sp)
	if plat := v.PlatformModelGatewayD129; plat != nil {
		allowedSpecs := nonNil(plat.ProviderPluginAllowedSpecs)
		spDTO.PlatformModelGatewayD129 = &gen.ModelGatewayD129Gates{
			AllowBodyCapture:                      plat.AllowBodyCapture,
			AllowOtlpBodyExport:                   &plat.AllowOTLPBodyExport,
			AllowPiiAuditRecords:                  plat.AllowPIIAuditRecords,
			AllowUpstreamErrorEcho:                plat.AllowUpstreamErrorEcho,
			AllowPolicySystemPrompt:               plat.AllowPolicySystemPrompt,
			AllowPolicyRegex:                      plat.AllowPolicyRegex,
			AllowProviderPlugins:                  plat.AllowProviderPlugins,
			AllowSubscriptionProviders:            &plat.AllowSubscriptionProviders,
			AllowTenantSubscriptionPluginApproval: &plat.AllowTenantSubscriptionPluginApproval,
			ProviderPluginAllowedSpecs:            &allowedSpecs,
			BodyCaptureMaxBytes:                   plat.EffectiveBodyCaptureMaxBytes(),
			BodyCaptureRetentionDays:              plat.EffectiveBodyCaptureRetentionDays(),
		}
	}
	return gen.Tenant{
		MaintenanceWindow: window, Id: v.ID, Slug: v.Slug, Name: v.Name, Status: gen.TenantStatus(v.Status), PlanId: v.PlanID,
		DefaultLocale: gen.TenantDefaultLocale(v.DefaultLocale), DefaultTimezone: v.DefaultTimezone,
		QuotaOverrides: quotasDTO(v.Overrides), Quotas: quotasDTO(v.Quotas), CreatedAt: v.CreatedAt,
		Branding:       brandingDTO(v.Branding),
		SecurityPolicy: spDTO,
		DeleteAfter:    v.DeleteAfter, DefaultCustomImageId: optStr(v.DefaultCustomImageID),
	}
}

func (a *API) DeleteTenant(ctx context.Context, req gen.DeleteTenantRequestObject) (gen.DeleteTenantResponseObject, error) {
	v, err := requireBody(req.Body, func(b *gen.DeleteTenantRequest) (*service.TenantView, error) {
		return a.TenantDeletion.RequestDeletion(ctx, b.ConfirmSlug, deref(b.Reason))
	})
	if err != nil {
		return nil, err
	}
	return gen.DeleteTenant200JSONResponse(tenantDTO(v)), nil
}

func (a *API) RestoreTenant(ctx context.Context, _ gen.RestoreTenantRequestObject) (gen.RestoreTenantResponseObject, error) {
	v, err := a.TenantDeletion.Restore(ctx)
	if err != nil {
		return nil, err
	}
	return gen.RestoreTenant200JSONResponse(tenantDTO(v)), nil
}

func quotasDTO(q domain.Quotas) gen.Quotas {
	return gen.Quotas{
		Instances: q.Instances, RunningInstances: q.RunningInstances, CpuCores: q.CPUCores,
		MemoryGib: q.MemoryGiB, StorageGib: q.StorageGiB,
		MemberInstances: q.MemberInstances, MemberRunningInstances: q.MemberRunningInstances,
		CustomImages: q.CustomImages, ImageStorageGib: q.ImageStorageGiB, ImageBuildMinutes: q.ImageBuildMinutes,
	}
}

func quotasFromDTO(q gen.Quotas) domain.Quotas {
	return domain.Quotas{
		Instances: q.Instances, RunningInstances: q.RunningInstances, CPUCores: q.CpuCores,
		MemoryGiB: q.MemoryGib, StorageGiB: q.StorageGib,
		MemberInstances: q.MemberInstances, MemberRunningInstances: q.MemberRunningInstances,
		CustomImages: q.CustomImages, ImageStorageGiB: q.ImageStorageGib, ImageBuildMinutes: q.ImageBuildMinutes,
	}
}

type httpResponseFlushWriter struct {
	io.Writer
	flush func() error
}

func (fw httpResponseFlushWriter) FlushError() error {
	if fw.flush == nil {
		return nil
	}
	return fw.flush()
}

type exportTenantDataStreamResponse struct {
	disposition string
	stream      func(io.Writer) error
}

func (r exportTenantDataStreamResponse) VisitExportTenantDataResponse(w http.ResponseWriter) error {
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Disposition", r.disposition)
	w.WriteHeader(http.StatusOK)
	rc := http.NewResponseController(w)
	return r.stream(httpResponseFlushWriter{
		Writer: w,
		flush: func() error {
			err := rc.Flush()
			if errors.Is(err, http.ErrNotSupported) {
				return nil
			}
			return err
		},
	})
}

func (a *API) ExportTenantData(ctx context.Context, req gen.ExportTenantDataRequestObject) (gen.ExportTenantDataResponseObject, error) {
	reqCtx := requestContext(ctx)
	prep, err := a.TenantExport.PrepareExport(reqCtx, service.TenantExportInput{From: deref(req.Params.From), To: deref(req.Params.To)})
	if err != nil {
		return nil, err
	}
	name := fmt.Sprintf(`attachment; filename="opengent-%s-%s.zip"`, prep.Slug, prep.ExportedAt.Format("20060102-150405"))
	return exportTenantDataStreamResponse{
		disposition: name,
		stream: func(w io.Writer) error {
			_, err := a.TenantExport.StreamExport(reqCtx, prep, w)
			return err
		},
	}, nil
}
