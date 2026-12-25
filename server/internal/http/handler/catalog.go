package handler

import (
	"context"
	"slices"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
)

func (a *API) ListAgents(ctx context.Context, _ gen.ListAgentsRequestObject) (gen.ListAgentsResponseObject, error) {
	agents, err := a.Catalog.ListAgents(ctx)
	if err != nil {
		return nil, err
	}
	return gen.ListAgents200JSONResponse{Items: mapSlice(agents, agentDTO)}, nil
}

func (a *API) GetAgent(ctx context.Context, req gen.GetAgentRequestObject) (gen.GetAgentResponseObject, error) {
	ag, err := a.Catalog.GetAgent(ctx, req.Agent)
	if err != nil {
		return nil, err
	}
	return gen.GetAgent200JSONResponse(agentDTO(ag)), nil
}

func (a *API) UpdateAgent(ctx context.Context, req gen.UpdateAgentRequestObject) (gen.UpdateAgentResponseObject, error) {
	ag, err := requireBody(req.Body, func(b *gen.UpdateAgentRequest) (service.AgentView, error) {
		var vp *domain.AgentVersionPolicyUpdate
		if b.VersionPolicy != nil {
			vp = &domain.AgentVersionPolicyUpdate{
				Range:         b.VersionPolicy.Range,
				AutoDiscover:  b.VersionPolicy.AutoDiscover,
				AutoPublish:   strPtr(b.VersionPolicy.AutoPublish),
				CooldownHours: b.VersionPolicy.CooldownHours,
			}
		}
		return a.Catalog.UpdateAgent(ctx, req.Agent, service.AgentUpdate{
			DisplayName:      b.DisplayName,
			EnabledByDefault: b.EnabledByDefault,
			VersionPolicy:    vp,
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.UpdateAgent200JSONResponse(agentDTO(ag)), nil
}

func (a *API) PreviewAgentVersionResolution(ctx context.Context, req gen.PreviewAgentVersionResolutionRequestObject) (gen.PreviewAgentVersionResolutionResponseObject, error) {
	p, err := a.Catalog.PreviewAgentVersionResolution(ctx, req.Agent, req.Params.Range, deref(strPtr(req.Params.Channel)))
	if err != nil {
		return nil, err
	}
	outcomeDTO := func(o service.AgentVersionResolutionOutcome) gen.AgentVersionResolutionOutcome {
		return gen.AgentVersionResolutionOutcome{
			Version: optStr(o.Version),
			Source:  gen.AgentVersionResolutionOutcomeSource(o.Source),
			Warning: optStr(o.Warning),
		}
	}
	return gen.PreviewAgentVersionResolution200JSONResponse{
		AgentKey:        p.AgentKey,
		RuntimeVersion:  p.RuntimeVersion,
		ImageVersion:    optStr(p.ImageVersion),
		PlatformRange:   p.PlatformRange,
		OverrideVersion: optStr(p.OverrideVersion),
		DefaultStable:   outcomeDTO(p.DefaultStable),
		DefaultBeta:     outcomeDTO(p.DefaultBeta),
		Tenants: mapSlice(p.Tenants, func(t service.AgentTenantResolutionPreview) gen.AgentTenantResolutionPreview {
			return gen.AgentTenantResolutionPreview{
				TenantId:        t.TenantID,
				TenantSlug:      t.TenantSlug,
				TenantName:      t.TenantName,
				Channel:         gen.AgentTenantResolutionPreviewChannel(t.Channel),
				VersionRange:    t.VersionRange,
				PinnedVersion:   optStr(t.PinnedVersion),
				UpgradePolicy:   gen.AgentTenantResolutionPreviewUpgradePolicy(t.UpgradePolicy),
				ResolvedVersion: optStr(t.ResolvedVersion),
				Source:          gen.AgentTenantResolutionPreviewSource(t.Source),
				Warning:         optStr(t.Warning),
			}
		}),
	}, nil
}

func (a *API) SyncAgentUpstreamVersions(ctx context.Context, req gen.SyncAgentUpstreamVersionsRequestObject) (gen.SyncAgentUpstreamVersionsResponseObject, error) {
	res, err := a.Catalog.SyncAgentUpstreamVersions(requestContext(ctx), req.Agent)
	if err != nil {
		return nil, err
	}
	return gen.SyncAgentUpstreamVersions200JSONResponse{
		AgentKey:       res.AgentKey,
		NpmPackage:     res.NPMPackage,
		UpstreamSource: optStr(res.UpstreamSource),
		Discovered:     res.Discovered,
		Published:      res.Published,
		SkippedCount:   res.SkippedCount,
		CheckedAt:      res.CheckedAt,
	}, nil
}

func (a *API) ListAgentVersions(ctx context.Context, req gen.ListAgentVersionsRequestObject) (gen.ListAgentVersionsResponseObject, error) {
	vs, err := a.Catalog.ListAgentVersions(ctx, req.Agent)
	if err != nil {
		return nil, err
	}
	return gen.ListAgentVersions200JSONResponse{Items: mapSlice(vs, agentVersionDTO)}, nil
}

func (a *API) CreateAgentVersion(ctx context.Context, req gen.CreateAgentVersionRequestObject) (gen.CreateAgentVersionResponseObject, error) {
	v, err := requireBody(req.Body, func(b *gen.CreateAgentVersionRequest) (*service.AgentVersionView, error) {
		return a.Catalog.CreateAgentVersion(ctx, req.Agent, service.CreateAgentVersionInput{
			Version: b.Version, CompatibleRuntime: deref(b.CompatibleRuntime), Packages: packagesFromDTO(b.Packages),
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.CreateAgentVersion201JSONResponse(agentVersionDTO(*v)), nil
}

func (a *API) ListTenantAgents(ctx context.Context, _ gen.ListTenantAgentsRequestObject) (gen.ListTenantAgentsResponseObject, error) {
	vs, err := a.Catalog.ListTenantAgents(ctx)
	if err != nil {
		return nil, err
	}
	return gen.ListTenantAgents200JSONResponse{Items: mapSlice(vs, tenantAgentDTO)}, nil
}

func (a *API) UpdateTenantAgent(ctx context.Context, req gen.UpdateTenantAgentRequestObject) (gen.UpdateTenantAgentResponseObject, error) {
	v, err := requireBody(req.Body, func(b *gen.UpdateTenantAgentRequest) (service.TenantAgentView, error) {
		return a.Catalog.UpdateTenantAgent(ctx, req.Agent, service.TenantAgentUpdate{
			Enabled: b.Enabled, PinnedVersion: b.PinnedVersion, Channel: strPtr(b.Channel),
			VersionRange: b.VersionRange, UpgradePolicy: strPtr(b.UpgradePolicy),
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.UpdateTenantAgent200JSONResponse(tenantAgentDTO(v)), nil
}

func (a *API) UpgradeTenantAgentInstances(ctx context.Context, req gen.UpgradeTenantAgentInstancesRequestObject) (gen.UpgradeTenantAgentInstancesResponseObject, error) {
	res, err := a.Catalog.UpgradeTenantAgentInstances(ctx, req.Agent)
	if err != nil {
		return nil, err
	}
	return gen.UpgradeTenantAgentInstances200JSONResponse{
		AgentKey:          res.AgentKey,
		AffectedInstances: res.AffectedInstances,
	}, nil
}

func (a *API) VerifyAgentVersion(ctx context.Context, req gen.VerifyAgentVersionRequestObject) (gen.VerifyAgentVersionResponseObject, error) {
	v, err := a.Catalog.ChangeAgentVersion(ctx, req.Agent, req.Version, service.AgentVersionOp{Op: "verify"})
	if err != nil {
		return nil, err
	}
	return gen.VerifyAgentVersion200JSONResponse(agentVersionDTO(*v)), nil
}

func (a *API) PublishAgentVersion(ctx context.Context, req gen.PublishAgentVersionRequestObject) (gen.PublishAgentVersionResponseObject, error) {
	v, err := requireBody(req.Body, func(b *gen.PublishAgentVersionRequest) (*service.AgentVersionView, error) {
		return a.Catalog.ChangeAgentVersion(ctx, req.Agent, req.Version, service.AgentVersionOp{Op: "publish", Channel: string(b.Channel)})
	})
	if err != nil {
		return nil, err
	}
	return gen.PublishAgentVersion200JSONResponse(agentVersionDTO(*v)), nil
}

func (a *API) DeprecateAgentVersion(ctx context.Context, req gen.DeprecateAgentVersionRequestObject) (gen.DeprecateAgentVersionResponseObject, error) {
	v, err := a.Catalog.ChangeAgentVersion(ctx, req.Agent, req.Version, service.AgentVersionOp{Op: "deprecate"})
	if err != nil {
		return nil, err
	}
	return gen.DeprecateAgentVersion200JSONResponse(agentVersionDTO(*v)), nil
}

func (a *API) BlockAgentVersion(ctx context.Context, req gen.BlockAgentVersionRequestObject) (gen.BlockAgentVersionResponseObject, error) {
	v, err := requireBody(req.Body, func(b *gen.BlockAgentVersionJSONRequestBody) (*service.AgentVersionView, error) {
		return a.Catalog.ChangeAgentVersion(ctx, req.Agent, req.Version, service.AgentVersionOp{Op: "block", Reason: b.Reason})
	})
	if err != nil {
		return nil, err
	}
	return gen.BlockAgentVersion200JSONResponse(agentVersionDTO(*v)), nil
}

func (a *API) ListRuntimes(ctx context.Context, _ gen.ListRuntimesRequestObject) (gen.ListRuntimesResponseObject, error) {
	rs, err := a.Catalog.ListRuntimes(ctx)
	if err != nil {
		return nil, err
	}
	return gen.ListRuntimes200JSONResponse{Items: mapSlice(rs, runtimeDTO)}, nil
}

func (a *API) CreateRuntime(ctx context.Context, req gen.CreateRuntimeRequestObject) (gen.CreateRuntimeResponseObject, error) {
	r, err := requireBody(req.Body, func(b *gen.CreateRuntimeRequest) (service.RuntimeVersionView, error) {
		return a.Catalog.CreateRuntime(ctx, service.CreateRuntimeInput{
			Version: b.Version, Image: b.Image, T3Version: b.T3Version,
			RuntimeAgentVersion: deref(b.RuntimeAgentVersion), MinClientVersion: deref(b.MinClientVersion),
			SettingsDefaultsDigest:  deref(b.SettingsDefaultsDigest),
			T3V2Migrations:          deref(b.T3V2Migrations),
			ControlledAccessV2:      deref(b.ControlledAccessV2),
			ControlledAccessV2Known: b.ControlledAccessV2 != nil,
			AgentConstraints:        deref(b.AgentConstraints), Features: deref(strsPtr(b.Features)),
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.CreateRuntime201JSONResponse(runtimeDTO(r)), nil
}

func (a *API) RegisterRuntimeFromImage(ctx context.Context, req gen.RegisterRuntimeFromImageRequestObject) (gen.RegisterRuntimeFromImageResponseObject, error) {
	res, err := requireBody(req.Body, func(b *gen.RegisterRuntimeFromImageRequest) (service.RegisterRuntimeResult, error) {
		var manifest *domain.RuntimeManifest
		if b.Manifest != nil {
			m := domain.RuntimeManifest{
				Schema:                      int(b.Manifest.Schema),
				Version:                     b.Manifest.Version,
				T3Version:                   b.Manifest.T3Version,
				RuntimeAgentVersion:         deref(b.Manifest.RuntimeAgentVersion),
				MinClientVersion:            deref(b.Manifest.MinClientVersion),
				SettingsDefaultsDigest:      deref(b.Manifest.SettingsDefaultsDigest),
				T3V2Migrations:              deref(b.Manifest.T3V2Migrations),
				ControlledAccessV2:          deref(b.Manifest.ControlledAccessV2),
				ControlledAccessV2Known:     b.Manifest.ControlledAccessV2 != nil,
				RuntimeAgentVersionKnown:    b.Manifest.RuntimeAgentVersion != nil,
				MinClientVersionKnown:       b.Manifest.MinClientVersion != nil,
				SettingsDefaultsDigestKnown: b.Manifest.SettingsDefaultsDigest != nil,
				VariantKnown:                b.Manifest.Variant != nil,
				Variant:                     deref(b.Manifest.Variant),
				CLIOrder:                    deref(b.Manifest.CliOrder),
				Features:                    strs(b.Manifest.Features),
				CLIs:                        deref(b.Manifest.Clis),
				CLIsKnown:                   deref(b.Manifest.ClisKnown),
			}
			manifest = &m
		}
		return a.Catalog.RegisterRuntimeFromImage(requestContext(ctx), service.RegisterRuntimeFromImageInput{
			Image:            b.Image,
			Manifest:         manifest,
			VersionOverride:  deref(b.Version),
			AgentConstraints: deref(b.AgentConstraints),
			AutoVerify:       b.AutoVerify,
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.RegisterRuntimeFromImage200JSONResponse{
		Runtime:        runtimeDTO(res.Runtime),
		Created:        res.Created,
		VerificationId: optStr(res.VerificationID),
	}, nil
}

func (a *API) GetRuntimeRegistrationSettings(ctx context.Context, _ gen.GetRuntimeRegistrationSettingsRequestObject) (gen.GetRuntimeRegistrationSettingsResponseObject, error) {
	s, err := a.Catalog.GetRuntimeRegistrationSettings(ctx)
	if err != nil {
		return nil, err
	}
	return gen.GetRuntimeRegistrationSettings200JSONResponse(runtimeRegistrationSettingsDTO(s)), nil
}

func (a *API) UpdateRuntimeRegistrationSettings(ctx context.Context, req gen.UpdateRuntimeRegistrationSettingsRequestObject) (gen.UpdateRuntimeRegistrationSettingsResponseObject, error) {
	s, err := requireBody(req.Body, func(b *gen.UpdateRuntimeRegistrationSettingsRequest) (domain.RuntimeRegistrationSettings, error) {
		var reqGates *[]string
		if b.PromotionRequires != nil {
			gates := make([]string, len(*b.PromotionRequires))
			for i, g := range *b.PromotionRequires {
				gates[i] = string(g)
			}
			reqGates = &gates
		}
		return a.Catalog.UpdateRuntimeRegistrationSettings(ctx, domain.RuntimeRegistrationSettingsUpdate{
			AutoVerifyOnRegister: b.AutoVerifyOnRegister,
			AutoPromote:          strPtr(b.AutoPromote),
			PromotionRequires:    reqGates,
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.UpdateRuntimeRegistrationSettings200JSONResponse(runtimeRegistrationSettingsDTO(s)), nil
}

func runtimeRegistrationSettingsDTO(s domain.RuntimeRegistrationSettings) gen.RuntimeRegistrationSettings {
	eff := s.EffectivePromotionRequires()
	gates := make([]gen.RuntimeRegistrationSettingsPromotionRequires, len(eff))
	for i, g := range eff {
		gates[i] = gen.RuntimeRegistrationSettingsPromotionRequires(g)
	}
	return gen.RuntimeRegistrationSettings{
		AutoVerifyOnRegister: s.AutoVerifyOnRegister,
		AutoPromote:          gen.RuntimeRegistrationSettingsAutoPromote(s.AutoPromote),
		PromotionRequires:    &gates,
	}
}

func (a *API) PublishRuntime(ctx context.Context, req gen.PublishRuntimeRequestObject) (gen.PublishRuntimeResponseObject, error) {
	dto, err := a.changeRuntime(ctx, req.RuntimeVersion, "publish", "")
	if err != nil {
		return nil, err
	}
	return gen.PublishRuntime200JSONResponse(dto), nil
}

func (a *API) SetDefaultRuntime(ctx context.Context, req gen.SetDefaultRuntimeRequestObject) (gen.SetDefaultRuntimeResponseObject, error) {
	override := deref(req.Body)
	dto, err := a.changeRuntime(ctx, req.RuntimeVersion, "set-default", deref(override.Reason), deref(override.Force))
	if err != nil {
		return nil, err
	}
	return gen.SetDefaultRuntime200JSONResponse(dto), nil
}

func (a *API) DeprecateRuntime(ctx context.Context, req gen.DeprecateRuntimeRequestObject) (gen.DeprecateRuntimeResponseObject, error) {
	dto, err := a.changeRuntime(ctx, req.RuntimeVersion, "deprecate", "")
	if err != nil {
		return nil, err
	}
	return gen.DeprecateRuntime200JSONResponse(dto), nil
}

func (a *API) BlockRuntime(ctx context.Context, req gen.BlockRuntimeRequestObject) (gen.BlockRuntimeResponseObject, error) {
	dto, err := requireBody(req.Body, func(b *gen.BlockRuntimeJSONRequestBody) (gen.RuntimeVersion, error) {
		return a.changeRuntime(ctx, req.RuntimeVersion, "block", b.Reason)
	})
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
	return runtimeDTO(r), nil
}

func agentDTO(a service.AgentView) gen.AgentDefinition {
	vp := a.VersionPolicy
	out := gen.AgentDefinition{
		Id: a.ID, Key: a.Key, Kind: gen.AgentDefinitionKind(a.Kind), DisplayName: a.DisplayName, T3Provider: a.T3Provider,
		Executable: a.Executable, EnvRequirements: a.EnvRequirements, AuthMethods: a.AuthMethods, EnabledByDefault: a.EnabledByDefault,
		NpmPackage: optStr(a.NPMPackage), UpstreamSyncSupported: ptr(a.UpstreamSyncSupported),
		InvalidPolicyFields: optSlice(a.InvalidPolicyFields),
		VersionPolicy: &gen.AgentVersionPolicy{
			Range:         &vp.Range,
			AutoDiscover:  &vp.AutoDiscover,
			AutoPublish:   ptr(gen.AgentVersionPolicyAutoPublish(vp.AutoPublish)),
			CooldownHours: &vp.CooldownHours,
		},
	}
	if spec := a.ACP; spec != nil {
		out.Acp = &gen.AgentACPSpec{
			RegistryId: spec.RegistryID, NpmPackage: optStr(spec.NPMPackage), Args: append([]string{}, spec.Args...),
			AuthMethodId: spec.AuthMethodID, ModelProviderType: spec.ModelProviderType, Wrapper: spec.Wrapper,
		}
	}
	return out
}

func tenantAgentDTO(v service.TenantAgentView) gen.TenantAgent {
	return gen.TenantAgent{
		AgentKey: v.Agent.Key, Kind: gen.TenantAgentKind(v.Agent.Kind), DisplayName: v.Agent.DisplayName, Enabled: v.Enabled,
		PinnedVersion: optStr(v.PinnedVersion), EffectiveVersion: optStr(v.EffectiveVersion),
		EffectiveSource:      optEnum[gen.TenantAgentEffectiveSource](v.EffectiveSource),
		VersionRange:         optStr(v.VersionRange),
		UpgradePolicy:        optEnum[gen.TenantAgentUpgradePolicy](v.UpgradePolicy),
		PlatformRange:        optStr(v.PlatformRange),
		ImageVersion:         optStr(v.ImageVersion),
		RequiredProviderType: optStr(v.RequiredProviderType), ProviderAvailable: v.ProviderAvailable,
		Channel: optEnum[gen.TenantAgentChannel](v.Channel), UpdatedAt: v.UpdatedAt,
	}
}

func (a *API) GetAgentPackageSettings(ctx context.Context, _ gen.GetAgentPackageSettingsRequestObject) (gen.GetAgentPackageSettingsResponseObject, error) {
	s, err := a.Catalog.GetAgentPackageSettings(ctx)
	if err != nil {
		return nil, err
	}
	return gen.GetAgentPackageSettings200JSONResponse(agentPackageSettingsDTO(s)), nil
}

func (a *API) UpdateAgentPackageSettings(ctx context.Context, req gen.UpdateAgentPackageSettingsRequestObject) (gen.UpdateAgentPackageSettingsResponseObject, error) {
	s, err := requireBody(req.Body, func(b *gen.AgentPackageSettings) (service.AgentPackageSettingsView, error) {
		return a.Catalog.UpdateAgentPackageSettings(ctx, domain.AgentPackageSettingsUpdate{
			CLISource: string(b.CliSource), AutoFetchOnPublish: b.AutoFetchOnPublish,
			AllowTenantOverride: b.AllowTenantOverride, StartWait: strPtr(b.StartWait), StartWaitSeconds: b.StartWaitSeconds,
			CompatibleFallback: b.CompatibleFallback, GCUnreferencedObjects: b.GcUnreferencedObjects,
			FetchVerifiedOnly: b.FetchVerifiedOnly, FailOnNoncompliantImage: b.FailOnNoncompliantImage,
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.UpdateAgentPackageSettings200JSONResponse(agentPackageSettingsDTO(s)), nil
}

func agentPackageSettingsDTO(s service.AgentPackageSettingsView) gen.AgentPackageSettings {
	return gen.AgentPackageSettings{
		CliSource: gen.AgentPackageSettingsCliSource(s.CLISource), AutoFetchOnPublish: s.AutoFetchOnPublish, Effective: &s.Effective,
		AllowTenantOverride: &s.AllowTenantOverride, StartWait: ptr(gen.AgentPackageSettingsStartWait(s.StartWait)),
		StartWaitSeconds: &s.StartWaitSeconds, CompatibleFallback: &s.CompatibleFallback, GcUnreferencedObjects: &s.GCUnreferencedObjects,
		FetchVerifiedOnly: &s.FetchVerifiedOnly, FailOnNoncompliantImage: &s.FailOnNoncompliantImage,
		IneffectiveReason: optEnum[gen.AgentPackageSettingsIneffectiveReason](s.IneffectiveReason),
	}
}

func packagesFromDTO(in *gen.AgentPackages) domain.AgentPackages {
	if in == nil {
		return domain.AgentPackages{}
	}
	out := domain.AgentPackages{NPM: deref(in.Npm), Integrity: deref(in.Integrity)}
	if in.PlatformPackages != nil && len(*in.PlatformPackages) > 0 {
		out.PlatformPackages = make(map[string][]domain.PlatformNPMPackage, len(*in.PlatformPackages))
		for platform, list := range *in.PlatformPackages {
			for _, item := range list {
				out.PlatformPackages[platform] = append(out.PlatformPackages[platform], domain.PlatformNPMPackage{
					NPM:       item.Npm,
					Integrity: item.Integrity,
				})
			}
		}
	}
	if in.Binary != nil && len(*in.Binary) > 0 {
		out.Binary = make(map[string]domain.BinaryPackage, len(*in.Binary))
		for platform, b := range *in.Binary {
			out.Binary[platform] = domain.BinaryPackage{URL: b.Url, SHA256: deref(b.Sha256), SHA512: deref(b.Sha512), Command: b.Command}
		}
	}
	return out
}

func packagesDTO(p domain.AgentPackages) *gen.AgentPackages {
	if p.Empty() {
		return nil
	}
	out := &gen.AgentPackages{Npm: optStr(p.NPM), Integrity: optStr(p.Integrity)}
	if len(p.PlatformPackages) > 0 {
		pp := make(map[string][]gen.AgentPlatformNpmPackage, len(p.PlatformPackages))
		for platform, list := range p.PlatformPackages {
			for _, item := range list {
				pp[platform] = append(pp[platform], gen.AgentPlatformNpmPackage{
					Npm:       item.NPM,
					Integrity: item.Integrity,
				})
			}
		}
		out.PlatformPackages = &pp
	}
	if len(p.Binary) > 0 {
		bin := make(map[string]gen.AgentBinaryPackage, len(p.Binary))
		for platform, b := range p.Binary {
			bin[platform] = gen.AgentBinaryPackage{Url: b.URL, Sha256: optStr(b.SHA256), Sha512: optStr(b.SHA512), Command: b.Command}
		}
		out.Binary = &bin
	}
	return out
}

func agentVersionDTO(v service.AgentVersionView) gen.AgentVersion {
	return gen.AgentVersion{
		Id: v.ID, AgentKey: v.AgentKey, Version: v.Version, Status: gen.AgentVersionStatus(v.Status),
		CompatibleRuntime: v.CompatibleRuntime, BlockedReason: v.BlockedReason, CreatedAt: v.CreatedAt,
		Packages: packagesDTO(v.Packages), ReleasedAt: v.ReleasedAt,
		UpstreamPublishedAt: v.UpstreamPublishedAt, SemverValid: &v.SemverValid,
		Channel: optEnum[gen.AgentVersionChannel](v.Channel), Artifacts: optSlice(mapSlice(v.Artifacts, agentArtifactDTO)),
	}
}

func agentArtifactDTO(a service.AgentArtifactView) gen.AgentArtifact {
	return gen.AgentArtifact{
		Platform: gen.AgentArtifactPlatform(a.Platform), Status: gen.AgentArtifactStatus(a.Status), Source: gen.AgentArtifactSource(a.Source),
		Sha256: a.Sha256, SizeBytes: a.SizeBytes, Error: a.Error, UpdatedAt: a.UpdatedAt, ReadyAt: a.ReadyAt,
	}
}

func (a *API) FetchAgentArtifacts(ctx context.Context, req gen.FetchAgentArtifactsRequestObject) (gen.FetchAgentArtifactsResponseObject, error) {
	var platforms []string
	force := false
	if req.Body != nil {
		if req.Body.Platforms != nil {
			platforms = strs(*req.Body.Platforms)
		}
		force = deref(req.Body.Force)
	}
	v, err := a.Catalog.FetchAgentArtifacts(requestContext(ctx), req.Agent, req.Version, platforms, force)
	if err != nil {
		return nil, err
	}
	return gen.FetchAgentArtifacts202JSONResponse(agentVersionDTO(*v)), nil
}

func (a *API) UploadAgentArtifact(ctx context.Context, req gen.UploadAgentArtifactRequestObject) (gen.UploadAgentArtifactResponseObject, error) {
	if req.Body == nil {
		return nil, errInvalidBody
	}
	// external: The object store HTTP transport may finish reading the context after Gin reuses it.
	art, err := a.Catalog.UploadAgentArtifact(requestContext(ctx), req.Agent, req.Version, req.Platform, req.Body)
	if err != nil {
		return nil, err
	}
	return gen.UploadAgentArtifact200JSONResponse(agentArtifactDTO(*art)), nil
}

func runtimeDTO(r service.RuntimeVersionView) gen.RuntimeVersion {
	out := gen.RuntimeVersion{
		MetadataRevision: ptr(r.MetadataRevision), ManifestVersion: optStr(r.ManifestVersion), ControlledAccessV2Known: ptr(r.ControlledAccessV2Known),
		Id: r.ID, Version: r.Version, Image: r.ImageRef, T3Version: r.T3Version,
		RuntimeAgentVersion: r.RuntimeAgentVersion, MinClientVersion: r.MinClientVersion,
		SettingsDefaultsDigest: optStr(r.SettingsDefaultsDigest),

		ControlledAccessV2: ptr(r.ControlledAccessV2),
		AgentConstraints:   r.AgentConstraints,
		Status:             gen.RuntimeVersionStatus(r.Status), IsDefault: r.IsDefault, BlockedReason: r.BlockedReason, CreatedAt: r.CreatedAt,
		Features:       typed[gen.RuntimeFeature](r.Features),
		ManifestSource: optEnum[gen.RuntimeVersionManifestSource](r.ManifestSource),
	}
	if len(r.InstalledCLIs) > 0 {
		clis := make(map[string]string, len(r.InstalledCLIs))
		for k, v := range r.InstalledCLIs {
			clis[k] = v
		}
		out.InstalledClis = &clis
	}
	if r.T3V2Migrations != nil {
		out.T3V2Migrations = ptr(slices.Clone(r.T3V2Migrations))
	}
	if v := r.LatestVerification; v != nil {
		out.LatestVerification = &gen.RuntimeVerificationSummary{Id: v.ID, Status: gen.RuntimeVerificationSummaryStatus(v.Status), FinishedAt: v.FinishedAt}
	}
	return out
}

func (a *API) GetTenantAgentPackagePolicy(ctx context.Context, _ gen.GetTenantAgentPackagePolicyRequestObject) (gen.GetTenantAgentPackagePolicyResponseObject, error) {
	p, err := a.Catalog.GetTenantAgentPackagePolicy(ctx)
	if err != nil {
		return nil, err
	}
	return gen.GetTenantAgentPackagePolicy200JSONResponse(tenantAgentPackagePolicyDTO(p)), nil
}

func (a *API) UpdateTenantAgentPackagePolicy(ctx context.Context, req gen.UpdateTenantAgentPackagePolicyRequestObject) (gen.UpdateTenantAgentPackagePolicyResponseObject, error) {
	p, err := requireBody(req.Body, func(b *gen.UpdateTenantAgentPackagePolicyRequest) (service.TenantAgentPackagePolicyView, error) {
		return a.Catalog.UpdateTenantAgentPackagePolicy(ctx, domain.TenantAgentPackagePolicyUpdate{
			MemberVersionChoice: b.MemberVersionChoice, CLISource: strPtr(b.CliSource), CompatibleFallback: strPtr(b.CompatibleFallback),
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.UpdateTenantAgentPackagePolicy200JSONResponse(tenantAgentPackagePolicyDTO(p)), nil
}

func tenantAgentPackagePolicyDTO(p service.TenantAgentPackagePolicyView) gen.TenantAgentPackagePolicy {
	return gen.TenantAgentPackagePolicy{
		CliSource: gen.TenantAgentPackagePolicyCliSource(p.CLISource), MemberVersionChoice: p.MemberVersionChoice,
		CompatibleFallback:          gen.TenantAgentPackagePolicyCompatibleFallback(p.CompatibleFallback),
		PlatformCliSource:           ptr(gen.TenantAgentPackagePolicyPlatformCliSource(p.PlatformCLISource)),
		TenantOverrideAllowed:       &p.TenantOverrideAllowed,
		EffectiveCliSource:          ptr(gen.TenantAgentPackagePolicyEffectiveCliSource(p.EffectiveCLISource)),
		EffectiveCompatibleFallback: &p.EffectiveCompatibleFallback, Effective: &p.Effective,
	}
}
