package handler

import (
	"bytes"
	"context"
	"fmt"
	"io"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/service"
)

// GetTenant 返回租户详情。租户由租户中间件按路径参数解析，handler 不再读取 req.Tenant。
func (a *API) GetTenant(ctx context.Context, _ gen.GetTenantRequestObject) (gen.GetTenantResponseObject, error) {
	v, err := a.Tenants.Get(ctx)
	if err != nil {
		return nil, err
	}
	return gen.GetTenant200JSONResponse(tenantDTO(v)), nil
}

// UpdateTenant 修改租户。
func (a *API) UpdateTenant(ctx context.Context, req gen.UpdateTenantRequestObject) (gen.UpdateTenantResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	in := service.TenantUpdate{Name: req.Body.Name, DefaultTimezone: req.Body.DefaultTimezone, MaintenanceWindow: req.Body.MaintenanceWindow}
	var err error
	if in.DefaultCustomImageID, err = nullableID(req.Body.DefaultCustomImageId, "default_custom_image_id"); err != nil {
		return nil, err
	}
	if req.Body.DefaultLocale != nil {
		l := string(*req.Body.DefaultLocale)
		in.DefaultLocale = &l
	}
	v, err := a.Tenants.Update(ctx, in)
	if err != nil {
		return nil, err
	}
	return gen.UpdateTenant200JSONResponse(tenantDTO(v)), nil
}

// ListTenants 跨租户列出租户（超级管理员）。
func (a *API) ListTenants(ctx context.Context, req gen.ListTenantsRequestObject) (gen.ListTenantsResponseObject, error) {
	ids := deref(req.Params.Id)
	if len(ids) > 200 {
		return nil, errs.New(errs.CodeInvalidArgument, "at most 200 id values are allowed").WithDetails(map[string]any{"field": "id"})
	}
	in := service.TenantListInput{
		Query: deref(req.Params.Q), IDs: ids, IncludeTotal: deref(req.Params.IncludeTotal),
		PageSize: deref(req.Params.PageSize), PageToken: deref(req.Params.PageToken),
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
	resp := gen.ListTenants200JSONResponse{Items: make([]gen.Tenant, 0, len(page.Items)), Total: page.Total}
	for _, v := range page.Items {
		resp.Items = append(resp.Items, tenantDTO(v))
	}
	if page.NextPageToken != "" {
		resp.NextPageToken = &page.NextPageToken
	}
	return resp, nil
}

// CreateTenant 创建租户（超级管理员）。
func (a *API) CreateTenant(ctx context.Context, req gen.CreateTenantRequestObject) (gen.CreateTenantResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	b := req.Body
	in := service.CreateTenantInput{
		Name: b.Name, Slug: b.Slug, PlanID: deref(b.PlanId), DefaultTimezone: deref(b.DefaultTimezone),
		AdminEmail: b.Admin.Email, AdminName: deref(b.Admin.Name),
	}
	if b.DefaultLocale != nil {
		in.DefaultLocale = string(*b.DefaultLocale)
	}
	res, err := a.Tenants.Create(ctx, in)
	if err != nil {
		return nil, err
	}
	resp := gen.CreateTenant201JSONResponse{Tenant: tenantDTO(res.Tenant), DefaultProjectId: res.DefaultProjectID}
	resp.Admin.UserId, resp.Admin.Email, resp.Admin.Created = res.AdminUserID, res.AdminEmail, res.AdminCreated
	if res.AdminInitialPassword != "" {
		resp.Admin.InitialPassword = &res.AdminInitialPassword
	}
	return resp, nil
}

// SuspendTenant 停用租户（超级管理员）。
func (a *API) SuspendTenant(ctx context.Context, req gen.SuspendTenantRequestObject) (gen.SuspendTenantResponseObject, error) {
	v, err := a.Tenants.ChangeStatus(ctx, "suspend", statusReason(req.Body))
	if err != nil {
		return nil, err
	}
	return gen.SuspendTenant200JSONResponse(tenantDTO(v)), nil
}

// ResumeTenant 恢复租户（超级管理员）。
func (a *API) ResumeTenant(ctx context.Context, req gen.ResumeTenantRequestObject) (gen.ResumeTenantResponseObject, error) {
	v, err := a.Tenants.ChangeStatus(ctx, "resume", statusReason(req.Body))
	if err != nil {
		return nil, err
	}
	return gen.ResumeTenant200JSONResponse(tenantDTO(v)), nil
}

// SetTenantPlan 绑定套餐与配额覆盖（超级管理员）。
func (a *API) SetTenantPlan(ctx context.Context, req gen.SetTenantPlanRequestObject) (gen.SetTenantPlanResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	v, err := a.Tenants.SetPlan(ctx, req.Body.PlanId, quotasFromDTO(req.Body.QuotaOverrides))
	if err != nil {
		return nil, err
	}
	return gen.SetTenantPlan200JSONResponse(tenantDTO(v)), nil
}

// ListPlans 返回套餐（超级管理员）。
func (a *API) ListPlans(ctx context.Context, _ gen.ListPlansRequestObject) (gen.ListPlansResponseObject, error) {
	plans, err := a.Tenants.ListPlans(ctx)
	if err != nil {
		return nil, err
	}
	resp := gen.ListPlans200JSONResponse{Items: make([]gen.Plan, 0, len(plans))}
	for _, p := range plans {
		resp.Items = append(resp.Items, planDTO(p))
	}
	return resp, nil
}

func planDTO(p service.PlanView) gen.Plan {
	item := gen.Plan{Id: p.ID, Key: p.Key, Name: p.Name, DefaultQuotas: quotasDTO(p.DefaultQuotas), IsDefault: p.IsDefault, AllowSaasSandbox: &p.AllowSaaSSandbox, SelfService: &p.SelfService, AllowRelay: &p.AllowRelay}
	if p.MaxProjects != nil {
		n := int(*p.MaxProjects)
		item.MaxProjects = &n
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
	return gen.Tenant{
		MaintenanceWindow: window,
		Id:                v.ID, Slug: v.Slug, Name: v.Name, Status: gen.TenantStatus(v.Status), PlanId: v.PlanID,
		DefaultLocale: gen.TenantDefaultLocale(v.DefaultLocale), DefaultTimezone: v.DefaultTimezone,
		QuotaOverrides: quotasDTO(v.Overrides), Quotas: quotasDTO(v.Quotas), CreatedAt: v.CreatedAt,
		Branding: brandingDTO(v.Branding),
		SecurityPolicy: withBackendCostSwitches(withVisibilitySwitches(withRestartSwitches(withContinuationSwitches(withModelKeySwitches(withRuntimeSwitches(gen.TenantSecurityPolicy{
			MinSandboxLevel:                gen.TenantSecurityPolicyMinSandboxLevel(v.SecurityPolicy.MinSandboxLevel),
			AllowMemberCapabilities:        v.SecurityPolicy.AllowMemberCapabilities,
			AllowDirectModelKeys:           &v.SecurityPolicy.AllowDirectModelKeys,
			BreakGlassApproval:             (*gen.TenantSecurityPolicyBreakGlassApproval)(&v.SecurityPolicy.BreakGlassApproval),
			AllowMcpEndpoint:               &v.SecurityPolicy.AllowMCPEndpoint,
			InstanceModelGateway:           &v.SecurityPolicy.InstanceModelGateway,
			AllowModelVirtualKeys:          &v.SecurityPolicy.AllowModelVirtualKeys,
			ModelVirtualKeyMaxTtlDays:      &v.SecurityPolicy.ModelVirtualKeyMaxTTLDays,
			ModelGatewayLoopGuard:          &v.SecurityPolicy.ModelGatewayLoopGuard,
			ModelGatewayStreamContinuation: &v.SecurityPolicy.ModelGatewayStreamContinuation,
			ModelGatewayPiiMasking:         &v.SecurityPolicy.ModelGatewayPIIMasking,
			ModelGatewayContentRouting:     &v.SecurityPolicy.ModelGatewayContentRouting,
		}, v.SecurityPolicy.RuntimeSwitches, v.SecurityPolicy.SandboxSwitches), v.SecurityPolicy.ModelKeySwitches),
			v.SecurityPolicy.ModelContinuationSwitches), v.SecurityPolicy.ModelRestartSwitches), v.SecurityPolicy.VisibilitySwitches),
			v.SecurityPolicy.BackendCostSwitches),
		DeleteAfter: v.DeleteAfter, DefaultCustomImageId: optString(v.DefaultCustomImageID),
	}
}

// TenantDeletionService 是租户删除（M5 T1）。
type TenantDeletionService interface {
	RequestDeletion(ctx context.Context, confirmSlug, reason string) (*service.TenantView, error)
	Restore(ctx context.Context) (*service.TenantView, error)
}

// DeleteTenant 让租户进入删除宽限期。
func (a *API) DeleteTenant(ctx context.Context, req gen.DeleteTenantRequestObject) (gen.DeleteTenantResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	v, err := a.TenantDeletion.RequestDeletion(ctx, req.Body.ConfirmSlug, deref(req.Body.Reason))
	if err != nil {
		return nil, err
	}
	return gen.DeleteTenant200JSONResponse(tenantDTO(v)), nil
}

// RestoreTenant 取消删除租户（租户管理员或超级管理员，宽限期内）。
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

// deref 返回指针指向的值；nil 时返回零值。
func deref[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}

// TenantExportService 是租户数据导出（M5 T2）。
type TenantExportService interface {
	Export(ctx context.Context, in service.TenantExportInput, w io.Writer) (*service.ExportManifest, error)
}

// ExportTenantData 以 ZIP 导出租户数据。
func (a *API) ExportTenantData(ctx context.Context, req gen.ExportTenantDataRequestObject) (gen.ExportTenantDataResponseObject, error) {
	in := service.TenantExportInput{From: deref(req.Params.From), To: deref(req.Params.To)}
	var buf bytes.Buffer
	m, err := a.TenantExport.Export(ctx, in, &buf)
	if err != nil {
		return nil, err
	}
	name := fmt.Sprintf(`attachment; filename="opengent-%s-%s.zip"`, m.Slug, m.ExportedAt.Format("20060102-150405"))
	return gen.ExportTenantData200ApplicationzipResponse{
		Body: bytes.NewReader(buf.Bytes()), ContentLength: int64(buf.Len()),
		Headers: gen.ExportTenantData200ResponseHeaders{ContentDisposition: &name},
	}, nil
}
