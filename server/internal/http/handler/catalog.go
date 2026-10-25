package handler

import (
	"context"
	"encoding/json"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// ListAgents 返回 Agent 目录。
func (a *API) ListAgents(ctx context.Context, _ gen.ListAgentsRequestObject) (gen.ListAgentsResponseObject, error) {
	agents, err := a.Catalog.ListAgents(ctx)
	if err != nil {
		return nil, err
	}
	resp := gen.ListAgents200JSONResponse{Items: make([]gen.AgentDefinition, 0, len(agents))}
	for _, ag := range agents {
		resp.Items = append(resp.Items, agentDTO(ag))
	}
	return resp, nil
}

// GetAgent 返回 Agent 定义。
func (a *API) GetAgent(ctx context.Context, req gen.GetAgentRequestObject) (gen.GetAgentResponseObject, error) {
	ag, err := a.Catalog.GetAgent(ctx, req.Agent)
	if err != nil {
		return nil, err
	}
	return gen.GetAgent200JSONResponse(agentDTO(ag)), nil
}

// UpdateAgent 修改 Agent 定义。
func (a *API) UpdateAgent(ctx context.Context, req gen.UpdateAgentRequestObject) (gen.UpdateAgentResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	ag, err := a.Catalog.UpdateAgent(ctx, req.Agent, service.AgentUpdate{
		DisplayName: req.Body.DisplayName, EnabledByDefault: req.Body.EnabledByDefault,
	})
	if err != nil {
		return nil, err
	}
	return gen.UpdateAgent200JSONResponse(agentDTO(ag)), nil
}

// ListAgentVersions 返回 Agent 版本。
func (a *API) ListAgentVersions(ctx context.Context, req gen.ListAgentVersionsRequestObject) (gen.ListAgentVersionsResponseObject, error) {
	vs, err := a.Catalog.ListAgentVersions(ctx, req.Agent)
	if err != nil {
		return nil, err
	}
	resp := gen.ListAgentVersions200JSONResponse{Items: make([]gen.AgentVersion, 0, len(vs))}
	for _, v := range vs {
		dto, err := agentVersionDTO(v)
		if err != nil {
			return nil, err
		}
		resp.Items = append(resp.Items, dto)
	}
	return resp, nil
}

// CreateAgentVersion 登记 Agent 版本。
func (a *API) CreateAgentVersion(ctx context.Context, req gen.CreateAgentVersionRequestObject) (gen.CreateAgentVersionResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	v, err := a.Catalog.CreateAgentVersion(ctx, req.Agent, service.CreateAgentVersionInput{
		Version: req.Body.Version, CompatibleRuntime: deref(req.Body.CompatibleRuntime), Packages: packagesFromDTO(req.Body.Packages),
	})
	if err != nil {
		return nil, err
	}
	dto, err := agentVersionDTO(*v)
	if err != nil {
		return nil, err
	}
	return gen.CreateAgentVersion201JSONResponse(dto), nil
}

// ListTenantAgents 返回租户的 Agent 启用与固定版本。
func (a *API) ListTenantAgents(ctx context.Context, _ gen.ListTenantAgentsRequestObject) (gen.ListTenantAgentsResponseObject, error) {
	vs, err := a.Catalog.ListTenantAgents(ctx)
	if err != nil {
		return nil, err
	}
	resp := gen.ListTenantAgents200JSONResponse{Items: make([]gen.TenantAgent, 0, len(vs))}
	for _, v := range vs {
		resp.Items = append(resp.Items, tenantAgentDTO(v))
	}
	return resp, nil
}

// UpdateTenantAgent 启用 / 停用 ACP Agent、固定版本或选择内置 Agent 的通道。
func (a *API) UpdateTenantAgent(ctx context.Context, req gen.UpdateTenantAgentRequestObject) (gen.UpdateTenantAgentResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	in := service.TenantAgentUpdate{Enabled: req.Body.Enabled, PinnedVersion: req.Body.PinnedVersion}
	if req.Body.Channel != nil {
		ch := string(*req.Body.Channel)
		in.Channel = &ch
	}
	v, err := a.Catalog.UpdateTenantAgent(ctx, req.Agent, in)
	if err != nil {
		return nil, err
	}
	return gen.UpdateTenantAgent200JSONResponse(tenantAgentDTO(v)), nil
}

// VerifyAgentVersion 标记为已验证。
func (a *API) VerifyAgentVersion(ctx context.Context, req gen.VerifyAgentVersionRequestObject) (gen.VerifyAgentVersionResponseObject, error) {
	v, err := a.Catalog.ChangeAgentVersion(ctx, req.Agent, req.Version, service.AgentVersionOp{Op: "verify"})
	if err != nil {
		return nil, err
	}
	dto, err := agentVersionDTO(*v)
	if err != nil {
		return nil, err
	}
	return gen.VerifyAgentVersion200JSONResponse(dto), nil
}

// PublishAgentVersion 发布到通道。
func (a *API) PublishAgentVersion(ctx context.Context, req gen.PublishAgentVersionRequestObject) (gen.PublishAgentVersionResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	v, err := a.Catalog.ChangeAgentVersion(ctx, req.Agent, req.Version, service.AgentVersionOp{Op: "publish", Channel: string(req.Body.Channel)})
	if err != nil {
		return nil, err
	}
	dto, err := agentVersionDTO(*v)
	if err != nil {
		return nil, err
	}
	return gen.PublishAgentVersion200JSONResponse(dto), nil
}

// DeprecateAgentVersion 弃用版本。
func (a *API) DeprecateAgentVersion(ctx context.Context, req gen.DeprecateAgentVersionRequestObject) (gen.DeprecateAgentVersionResponseObject, error) {
	v, err := a.Catalog.ChangeAgentVersion(ctx, req.Agent, req.Version, service.AgentVersionOp{Op: "deprecate"})
	if err != nil {
		return nil, err
	}
	dto, err := agentVersionDTO(*v)
	if err != nil {
		return nil, err
	}
	return gen.DeprecateAgentVersion200JSONResponse(dto), nil
}

// BlockAgentVersion 拉黑版本。
func (a *API) BlockAgentVersion(ctx context.Context, req gen.BlockAgentVersionRequestObject) (gen.BlockAgentVersionResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	v, err := a.Catalog.ChangeAgentVersion(ctx, req.Agent, req.Version, service.AgentVersionOp{Op: "block", Reason: req.Body.Reason})
	if err != nil {
		return nil, err
	}
	dto, err := agentVersionDTO(*v)
	if err != nil {
		return nil, err
	}
	return gen.BlockAgentVersion200JSONResponse(dto), nil
}

// ListRuntimes 返回 Runtime 版本。
func (a *API) ListRuntimes(ctx context.Context, _ gen.ListRuntimesRequestObject) (gen.ListRuntimesResponseObject, error) {
	rs, err := a.Catalog.ListRuntimes(ctx)
	if err != nil {
		return nil, err
	}
	resp := gen.ListRuntimes200JSONResponse{Items: make([]gen.RuntimeVersion, 0, len(rs))}
	for _, r := range rs {
		dto, err := runtimeDTO(r)
		if err != nil {
			return nil, err
		}
		resp.Items = append(resp.Items, dto)
	}
	return resp, nil
}

// CreateRuntime 登记 Runtime 版本。
func (a *API) CreateRuntime(ctx context.Context, req gen.CreateRuntimeRequestObject) (gen.CreateRuntimeResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	b := req.Body
	r, err := a.Catalog.CreateRuntime(ctx, service.CreateRuntimeInput{
		Version: b.Version, Image: b.Image, T3Version: b.T3Version,
		RuntimeAgentVersion: deref(b.RuntimeAgentVersion), MinClientVersion: deref(b.MinClientVersion),
		AgentConstraints: deref(b.AgentConstraints), Features: runtimeFeatures(b.Features),
	})
	if err != nil {
		return nil, err
	}
	dto, err := runtimeDTO(r)
	if err != nil {
		return nil, err
	}
	return gen.CreateRuntime201JSONResponse(dto), nil
}

// PublishRuntime 发布 Runtime 版本。
func (a *API) PublishRuntime(ctx context.Context, req gen.PublishRuntimeRequestObject) (gen.PublishRuntimeResponseObject, error) {
	dto, err := a.changeRuntime(ctx, req.RuntimeVersion, "publish", "")
	if err != nil {
		return nil, err
	}
	return gen.PublishRuntime200JSONResponse(dto), nil
}

// SetDefaultRuntime 设为默认版本。
func (a *API) SetDefaultRuntime(ctx context.Context, req gen.SetDefaultRuntimeRequestObject) (gen.SetDefaultRuntimeResponseObject, error) {
	override := gen.RuntimeVerificationOverride{}
	if req.Body != nil {
		override = *req.Body
	}
	dto, err := a.changeRuntime(ctx, req.RuntimeVersion, "set-default", deref(override.Reason), deref(override.Force))
	if err != nil {
		return nil, err
	}
	return gen.SetDefaultRuntime200JSONResponse(dto), nil
}

// DeprecateRuntime 弃用 Runtime 版本。
func (a *API) DeprecateRuntime(ctx context.Context, req gen.DeprecateRuntimeRequestObject) (gen.DeprecateRuntimeResponseObject, error) {
	dto, err := a.changeRuntime(ctx, req.RuntimeVersion, "deprecate", "")
	if err != nil {
		return nil, err
	}
	return gen.DeprecateRuntime200JSONResponse(dto), nil
}

// BlockRuntime 拉黑 Runtime 版本。
func (a *API) BlockRuntime(ctx context.Context, req gen.BlockRuntimeRequestObject) (gen.BlockRuntimeResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	dto, err := a.changeRuntime(ctx, req.RuntimeVersion, "block", req.Body.Reason)
	if err != nil {
		return nil, err
	}
	return gen.BlockRuntime200JSONResponse(dto), nil
}

func (a *API) changeRuntime(ctx context.Context, ref, op, reason string, force ...bool) (gen.RuntimeVersion, error) {
	r, err := a.Catalog.ChangeRuntime(ctx, ref, op, reason, force...)
	if err != nil {
		return gen.RuntimeVersion{}, err
	}
	return runtimeDTO(r)
}

func agentDTO(a sqlc.AgentDefinition) gen.AgentDefinition {
	out := gen.AgentDefinition{
		Id: a.ID, Key: a.Key, Kind: gen.AgentDefinitionKind(a.Kind), DisplayName: a.DisplayName, T3Provider: a.T3Provider,
		Executable: a.Executable, EnvRequirements: a.EnvRequirements, AuthMethods: a.AuthMethods, EnabledByDefault: a.EnabledByDefault,
	}
	// acp 列由迁移预置，解析失败时不输出（只影响展示），不让整个目录接口失败。
	if spec, err := service.ACPSpecOf(a); err == nil && spec != nil {
		out.Acp = &gen.AgentACPSpec{
			RegistryId: spec.RegistryID, NpmPackage: optionalString(spec.NPMPackage), Args: append([]string{}, spec.Args...),
			AuthMethodId: spec.AuthMethodID, ModelProviderType: spec.ModelProviderType, Wrapper: spec.Wrapper,
		}
	}
	return out
}

func tenantAgentDTO(v service.TenantAgentView) gen.TenantAgent {
	out := gen.TenantAgent{
		AgentKey: v.Agent.Key, Kind: gen.TenantAgentKind(v.Agent.Kind), DisplayName: v.Agent.DisplayName, Enabled: v.Enabled,
		PinnedVersion: optionalString(v.PinnedVersion), EffectiveVersion: optionalString(v.EffectiveVersion),
		RequiredProviderType: optionalString(v.RequiredProviderType), ProviderAvailable: v.ProviderAvailable,
		UpdatedAt: timePtr(v.UpdatedAt),
	}
	if v.Channel != "" {
		ch := gen.TenantAgentChannel(v.Channel)
		out.Channel = &ch
	}
	return out
}

// GetAgentPackageSettings 返回 Agent 制品的平台设置（需求文档 §9.7）。
func (a *API) GetAgentPackageSettings(ctx context.Context, _ gen.GetAgentPackageSettingsRequestObject) (gen.GetAgentPackageSettingsResponseObject, error) {
	s, err := a.Catalog.GetAgentPackageSettings(ctx)
	if err != nil {
		return nil, err
	}
	return gen.GetAgentPackageSettings200JSONResponse(agentPackageSettingsDTO(s)), nil
}

// UpdateAgentPackageSettings 修改 Agent 制品的平台设置。
func (a *API) UpdateAgentPackageSettings(ctx context.Context, req gen.UpdateAgentPackageSettingsRequestObject) (gen.UpdateAgentPackageSettingsResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	b := req.Body
	in := domain.AgentPackageSettingsUpdate{
		CLISource: string(b.CliSource), AutoFetchOnPublish: b.AutoFetchOnPublish,
		AllowTenantOverride: b.AllowTenantOverride, StartWaitSeconds: b.StartWaitSeconds, CompatibleFallback: b.CompatibleFallback,
		GCUnreferencedObjects: b.GcUnreferencedObjects, FetchVerifiedOnly: b.FetchVerifiedOnly, FailOnNoncompliantImage: b.FailOnNoncompliantImage,
	}
	if b.StartWait != nil {
		w := string(*b.StartWait)
		in.StartWait = &w
	}
	s, err := a.Catalog.UpdateAgentPackageSettings(ctx, in)
	if err != nil {
		return nil, err
	}
	return gen.UpdateAgentPackageSettings200JSONResponse(agentPackageSettingsDTO(s)), nil
}

func agentPackageSettingsDTO(s service.AgentPackageSettingsView) gen.AgentPackageSettings {
	wait := gen.AgentPackageSettingsStartWait(s.StartWait)
	out := gen.AgentPackageSettings{
		CliSource: gen.AgentPackageSettingsCliSource(s.CLISource), AutoFetchOnPublish: s.AutoFetchOnPublish, Effective: &s.Effective,
		AllowTenantOverride: &s.AllowTenantOverride, StartWait: &wait, StartWaitSeconds: &s.StartWaitSeconds,
		CompatibleFallback: &s.CompatibleFallback, GcUnreferencedObjects: &s.GCUnreferencedObjects,
		FetchVerifiedOnly: &s.FetchVerifiedOnly, FailOnNoncompliantImage: &s.FailOnNoncompliantImage,
	}
	if s.IneffectiveReason != "" {
		r := gen.AgentPackageSettingsIneffectiveReason(s.IneffectiveReason)
		out.IneffectiveReason = &r
	}
	return out
}

func optionalString(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func packagesFromDTO(in *gen.AgentPackages) domain.AgentPackages {
	if in == nil {
		return domain.AgentPackages{}
	}
	out := domain.AgentPackages{NPM: deref(in.Npm), Integrity: deref(in.Integrity)}
	if in.Binary != nil && len(*in.Binary) > 0 {
		out.Binary = map[string]domain.BinaryPackage{}
		for platform, b := range *in.Binary {
			out.Binary[platform] = domain.BinaryPackage{URL: b.Url, SHA256: b.Sha256, Command: b.Command}
		}
	}
	return out
}

func packagesDTO(p domain.AgentPackages) *gen.AgentPackages {
	if p.Empty() {
		return nil
	}
	out := &gen.AgentPackages{Npm: optionalString(p.NPM), Integrity: optionalString(p.Integrity)}
	if len(p.Binary) > 0 {
		bin := map[string]gen.AgentBinaryPackage{}
		for platform, b := range p.Binary {
			bin[platform] = gen.AgentBinaryPackage{Url: b.URL, Sha256: b.SHA256, Command: b.Command}
		}
		out.Binary = &bin
	}
	return out
}

func agentVersionDTO(v service.AgentVersionView) (gen.AgentVersion, error) {
	pkgs, err := service.PackagesOf(v.AgentVersion)
	if err != nil {
		return gen.AgentVersion{}, err
	}
	out := gen.AgentVersion{
		Id: v.ID, AgentKey: v.AgentKey, Version: v.Version, Status: gen.AgentVersionStatus(v.Status),
		CompatibleRuntime: v.CompatibleRuntime, BlockedReason: v.BlockedReason, CreatedAt: v.CreatedAt.Time,
		Packages: packagesDTO(pkgs),
	}
	if v.Channel.Valid {
		ch := gen.AgentVersionChannel(v.Channel.String)
		out.Channel = &ch
	}
	if v.ReleasedAt.Valid {
		out.ReleasedAt = &v.ReleasedAt.Time
	}
	if len(v.Artifacts) > 0 {
		items := make([]gen.AgentArtifact, 0, len(v.Artifacts))
		for _, it := range v.Artifacts {
			items = append(items, agentArtifactDTO(it))
		}
		out.Artifacts = &items
	}
	return out, nil
}

func agentArtifactDTO(a sqlc.AgentArtifact) gen.AgentArtifact {
	out := gen.AgentArtifact{
		Platform: gen.AgentArtifactPlatform(a.Platform), Status: gen.AgentArtifactStatus(a.Status), Source: gen.AgentArtifactSource(a.Source),
		Sha256: a.Sha256, SizeBytes: a.SizeBytes, Error: a.Error, UpdatedAt: a.UpdatedAt.Time.UTC(),
	}
	if a.ReadyAt.Valid {
		t := a.ReadyAt.Time.UTC()
		out.ReadyAt = &t
	}
	return out
}

// FetchAgentArtifacts 拉取制品（需求文档 §9.3）。
func (a *API) FetchAgentArtifacts(ctx context.Context, req gen.FetchAgentArtifactsRequestObject) (gen.FetchAgentArtifactsResponseObject, error) {
	var platforms []string
	force := false
	if req.Body != nil {
		if req.Body.Platforms != nil {
			for _, p := range *req.Body.Platforms {
				platforms = append(platforms, string(p))
			}
		}
		force = deref(req.Body.Force)
	}
	v, err := a.Catalog.FetchAgentArtifacts(ctx, req.Agent, req.Version, platforms, force)
	if err != nil {
		return nil, err
	}
	dto, err := agentVersionDTO(*v)
	if err != nil {
		return nil, err
	}
	return gen.FetchAgentArtifacts202JSONResponse(dto), nil
}

// UploadAgentArtifact 上传制品（需求文档 §9.3"内网环境支持手动上传"）。
func (a *API) UploadAgentArtifact(ctx context.Context, req gen.UploadAgentArtifactRequestObject) (gen.UploadAgentArtifactResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	art, err := a.Catalog.UploadAgentArtifact(ctx, req.Agent, req.Version, req.Platform, req.Body)
	if err != nil {
		return nil, err
	}
	return gen.UploadAgentArtifact200JSONResponse(agentArtifactDTO(*art)), nil
}

func runtimeDTO(r service.RuntimeVersionView) (gen.RuntimeVersion, error) {
	constraints := map[string]string{}
	if err := json.Unmarshal(r.AgentConstraints, &constraints); err != nil {
		return gen.RuntimeVersion{}, err
	}
	out := gen.RuntimeVersion{
		Id: r.ID, Version: r.Version, Image: r.ImageRef, T3Version: r.T3Version,
		RuntimeAgentVersion: r.RuntimeAgentVersion, MinClientVersion: r.MinClientVersion, AgentConstraints: constraints,
		Status: gen.RuntimeVersionStatus(r.Status), IsDefault: r.IsDefault, BlockedReason: r.BlockedReason, CreatedAt: r.CreatedAt.Time,
		Features: make([]gen.RuntimeFeature, 0, len(r.Features)),
	}
	for _, f := range r.Features {
		out.Features = append(out.Features, gen.RuntimeFeature(f))
	}
	if v := r.LatestVerification; v != nil {
		out.LatestVerification = &gen.RuntimeVerificationSummary{Id: v.ID, Status: gen.RuntimeVerificationSummaryStatus(v.Status), FinishedAt: timePtr(v.FinishedAt)}
	}
	return out, nil
}

func runtimeFeatures(in *[]gen.RuntimeFeature) []string {
	out := []string{}
	if in != nil {
		for _, f := range *in {
			out = append(out, string(f))
		}
	}
	return out
}

// GetTenantAgentPackagePolicy 返回租户的 Agent 制品策略（第 243、249、250 项）。
func (a *API) GetTenantAgentPackagePolicy(ctx context.Context, _ gen.GetTenantAgentPackagePolicyRequestObject) (gen.GetTenantAgentPackagePolicyResponseObject, error) {
	p, err := a.Catalog.GetTenantAgentPackagePolicy(ctx)
	if err != nil {
		return nil, err
	}
	return gen.GetTenantAgentPackagePolicy200JSONResponse(tenantAgentPackagePolicyDTO(p)), nil
}

// UpdateTenantAgentPackagePolicy 修改租户的 Agent 制品策略。
func (a *API) UpdateTenantAgentPackagePolicy(ctx context.Context, req gen.UpdateTenantAgentPackagePolicyRequestObject) (gen.UpdateTenantAgentPackagePolicyResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	in := domain.TenantAgentPackagePolicyUpdate{MemberVersionChoice: req.Body.MemberVersionChoice}
	if v := req.Body.CliSource; v != nil {
		s := string(*v)
		in.CLISource = &s
	}
	if v := req.Body.CompatibleFallback; v != nil {
		s := string(*v)
		in.CompatibleFallback = &s
	}
	p, err := a.Catalog.UpdateTenantAgentPackagePolicy(ctx, in)
	if err != nil {
		return nil, err
	}
	return gen.UpdateTenantAgentPackagePolicy200JSONResponse(tenantAgentPackagePolicyDTO(p)), nil
}

func tenantAgentPackagePolicyDTO(p service.TenantAgentPackagePolicyView) gen.TenantAgentPackagePolicy {
	platform := gen.TenantAgentPackagePolicyPlatformCliSource(p.PlatformCLISource)
	effective := gen.TenantAgentPackagePolicyEffectiveCliSource(p.EffectiveCLISource)
	return gen.TenantAgentPackagePolicy{
		CliSource: gen.TenantAgentPackagePolicyCliSource(p.CLISource), MemberVersionChoice: p.MemberVersionChoice,
		CompatibleFallback: gen.TenantAgentPackagePolicyCompatibleFallback(p.CompatibleFallback),
		PlatformCliSource:  &platform, TenantOverrideAllowed: &p.TenantOverrideAllowed, EffectiveCliSource: &effective,
		EffectiveCompatibleFallback: &p.EffectiveCompatibleFallback, Effective: &p.Effective,
	}
}
