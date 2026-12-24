package handler

import (
	"context"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/service"
)

func (a *API) requireProviderPlugins() error {
	if a.ProviderPlugins == nil {
		return errs.New(errs.CodeUnavailable, "magpie provider plugins service is not configured")
	}
	return nil
}

func (a *API) ListModelGatewayProviderPluginCatalog(ctx context.Context, req gen.ListModelGatewayProviderPluginCatalogRequestObject) (gen.ListModelGatewayProviderPluginCatalogResponseObject, error) {
	if err := a.requireProviderPlugins(); err != nil {
		return nil, err
	}
	res, err := a.ProviderPlugins.ListCatalog(requestContext(ctx), deref(req.Params.Q))
	if err != nil {
		return nil, err
	}
	return gen.ListModelGatewayProviderPluginCatalog200JSONResponse{
		Items: mapSlice(res.Items, func(it domain.MagpiePluginCatalogEntry) gen.ModelGatewayProviderPluginCatalogEntry {
			return gen.ModelGatewayProviderPluginCatalogEntry{
				Spec:        it.Spec,
				Package:     it.Package,
				Repo:        it.Repo,
				Name:        it.Name,
				Description: it.Description,
				ProviderId:  optStr(it.ProviderID),
				Stars:       optPos(it.Stars),
				Version:     optStr(it.Version),
				Website:     optStr(it.Website),
				Installed:   it.Installed,
				Allowed:     it.Allowed,
				PluginId:    optStr(it.PluginID),
			}
		}),
		RemoteLoaded:        res.RemoteLoaded,
		D129PlatformEnabled: res.D129Platform,
		D129TenantEnabled:   res.D129Tenant,
		D129Effective:       res.D129Effective,
	}, nil
}

func (a *API) ListModelGatewayProviderPlugins(ctx context.Context, _ gen.ListModelGatewayProviderPluginsRequestObject) (gen.ListModelGatewayProviderPluginsResponseObject, error) {
	if err := a.requireProviderPlugins(); err != nil {
		return nil, err
	}
	items, platOn, tenantOn, err := a.ProviderPlugins.ListInstalled(ctx)
	if err != nil {
		return nil, err
	}
	return gen.ListModelGatewayProviderPlugins200JSONResponse{
		Items:               mapSlice(items, providerPluginDTO),
		D129PlatformEnabled: platOn,
		D129TenantEnabled:   tenantOn,
		D129Effective:       platOn && tenantOn,
	}, nil
}

func (a *API) InstallModelGatewayProviderPlugin(ctx context.Context, req gen.InstallModelGatewayProviderPluginRequestObject) (gen.InstallModelGatewayProviderPluginResponseObject, error) {
	if err := a.requireProviderPlugins(); err != nil {
		return nil, err
	}
	p, err := requireBody(req.Body, func(b *gen.InstallModelGatewayProviderPluginRequest) (domain.MagpieProviderPlugin, error) {
		var opts map[string]bool
		if b.PluginOptions != nil {
			opts = *b.PluginOptions
		}
		return a.ProviderPlugins.Install(requestContext(ctx), service.InstallProviderPluginInput{
			Spec:    b.Spec,
			Options: opts,
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.InstallModelGatewayProviderPlugin201JSONResponse(providerPluginDTO(p)), nil
}

func (a *API) GetModelGatewayProviderPlugin(ctx context.Context, req gen.GetModelGatewayProviderPluginRequestObject) (gen.GetModelGatewayProviderPluginResponseObject, error) {
	if err := a.requireProviderPlugins(); err != nil {
		return nil, err
	}
	p, err := a.ProviderPlugins.GetInstalled(ctx, req.Plugin)
	if err != nil {
		return nil, err
	}
	return gen.GetModelGatewayProviderPlugin200JSONResponse(providerPluginDTO(p)), nil
}

func (a *API) UpdateModelGatewayProviderPlugin(ctx context.Context, req gen.UpdateModelGatewayProviderPluginRequestObject) (gen.UpdateModelGatewayProviderPluginResponseObject, error) {
	if err := a.requireProviderPlugins(); err != nil {
		return nil, err
	}
	p, err := requireBody(req.Body, func(b *gen.UpdateModelGatewayProviderPluginRequest) (domain.MagpieProviderPlugin, error) {
		return a.ProviderPlugins.Update(ctx, req.Plugin, service.UpdateProviderPluginInput{
			Enabled:       b.Enabled,
			PluginOptions: b.PluginOptions,
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.UpdateModelGatewayProviderPlugin200JSONResponse(providerPluginDTO(p)), nil
}

func (a *API) DeleteModelGatewayProviderPlugin(ctx context.Context, req gen.DeleteModelGatewayProviderPluginRequestObject) (gen.DeleteModelGatewayProviderPluginResponseObject, error) {
	if err := a.requireProviderPlugins(); err != nil {
		return nil, err
	}
	if err := a.ProviderPlugins.Delete(requestContext(ctx), req.Plugin); err != nil {
		return nil, err
	}
	return gen.DeleteModelGatewayProviderPlugin204Response{}, nil
}

func (a *API) SyncModelGatewayProviderPlugin(ctx context.Context, req gen.SyncModelGatewayProviderPluginRequestObject) (gen.SyncModelGatewayProviderPluginResponseObject, error) {
	if err := a.requireProviderPlugins(); err != nil {
		return nil, err
	}
	p, err := a.ProviderPlugins.Sync(requestContext(ctx), req.Plugin)
	if err != nil {
		return nil, err
	}
	return gen.SyncModelGatewayProviderPlugin200JSONResponse(providerPluginDTO(p)), nil
}

func (a *API) ApproveModelGatewayProviderPluginEval(ctx context.Context, req gen.ApproveModelGatewayProviderPluginEvalRequestObject) (gen.ApproveModelGatewayProviderPluginEvalResponseObject, error) {
	if err := a.requireProviderPlugins(); err != nil {
		return nil, err
	}
	appr, err := requireBody(req.Body, func(b *gen.ApproveModelGatewayProviderPluginEvalRequest) (domain.PluginEvalApproval, error) {
		return a.ProviderPlugins.ApproveEval(ctx, req.Plugin, b.TosAck)
	})
	if err != nil {
		return nil, err
	}
	return gen.ApproveModelGatewayProviderPluginEval201JSONResponse(pluginEvalApprovalDTO(appr)), nil
}

func (a *API) RevokeModelGatewayProviderPluginEval(ctx context.Context, req gen.RevokeModelGatewayProviderPluginEvalRequestObject) (gen.RevokeModelGatewayProviderPluginEvalResponseObject, error) {
	if err := a.requireProviderPlugins(); err != nil {
		return nil, err
	}
	reason := ""
	if req.Body != nil {
		reason = deref(req.Body.Reason)
	}
	res, err := a.ProviderPlugins.RevokeEval(ctx, req.Plugin, reason)
	if err != nil {
		return nil, err
	}
	return gen.RevokeModelGatewayProviderPluginEval200JSONResponse{
		RevokedApprovals: res.RevokedApprovals,
		BlockedTrials:    res.BlockedTrials,
	}, nil
}

func (a *API) CreateProviderFromMagpiePlugin(ctx context.Context, req gen.CreateProviderFromMagpiePluginRequestObject) (gen.CreateProviderFromMagpiePluginResponseObject, error) {
	if err := a.requireProviderPlugins(); err != nil {
		return nil, err
	}
	in := service.CreateProviderFromPluginInput{}
	if req.Body != nil {
		in.Name = deref(req.Body.Name)
		in.AllowedProjectIDs = req.Body.AllowedProjectIds
	}
	p, err := a.ProviderPlugins.CreateProviderFromPlugin(requestContext(ctx), req.Plugin, in)
	if err != nil {
		return nil, err
	}
	return gen.CreateProviderFromMagpiePlugin201JSONResponse(gatewayProviderDTO(p)), nil
}

func (a *API) StartModelGatewayProviderPluginOAuth(ctx context.Context, req gen.StartModelGatewayProviderPluginOAuthRequestObject) (gen.StartModelGatewayProviderPluginOAuthResponseObject, error) {
	if err := a.requireProviderPlugins(); err != nil {
		return nil, err
	}
	var in service.StartProviderPluginOAuthInput
	if req.Body != nil {
		in.MethodIndex = deref(req.Body.MethodIndex)
		if req.Body.Inputs != nil {
			in.Inputs = *req.Body.Inputs
		}
	}
	res, err := a.ProviderPlugins.StartOAuth(requestContext(ctx), req.Plugin, in)
	if err != nil {
		return nil, err
	}
	method := gen.StartProviderPluginOAuthResponseMethodAuto
	if res.Method == "code" {
		method = gen.StartProviderPluginOAuthResponseMethodCode
	}
	return gen.StartModelGatewayProviderPluginOAuth200JSONResponse{
		SessionId:    res.SessionID,
		Url:          res.URL,
		Instructions: res.Instructions,
		Method:       method,
		DeviceCode:   optStr(res.DeviceCode),
	}, nil
}

func (a *API) FinishModelGatewayProviderPluginOAuth(ctx context.Context, req gen.FinishModelGatewayProviderPluginOAuthRequestObject) (gen.FinishModelGatewayProviderPluginOAuthResponseObject, error) {
	if err := a.requireProviderPlugins(); err != nil {
		return nil, err
	}
	acc, err := requireBody(req.Body, func(b *gen.FinishProviderPluginOAuthRequest) (*service.GatewayAccount, error) {
		return a.ProviderPlugins.FinishOAuth(requestContext(ctx), req.Plugin, service.FinishProviderPluginOAuthInput{
			ProviderID:   b.ProviderId,
			SessionID:    b.SessionId,
			Code:         deref(b.Code),
			AccountLabel: deref(b.AccountLabel),
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.FinishModelGatewayProviderPluginOAuth201JSONResponse(gatewayAccountDTO(acc)), nil
}

func (a *API) AddModelGatewayProviderPluginAPIKey(ctx context.Context, req gen.AddModelGatewayProviderPluginAPIKeyRequestObject) (gen.AddModelGatewayProviderPluginAPIKeyResponseObject, error) {
	if err := a.requireProviderPlugins(); err != nil {
		return nil, err
	}
	acc, err := requireBody(req.Body, func(b *gen.AddProviderPluginAPIKeyRequest) (*service.GatewayAccount, error) {
		var inputs map[string]string
		if b.Inputs != nil {
			inputs = *b.Inputs
		}
		return a.ProviderPlugins.AddAPIKeyAccount(requestContext(ctx), req.Plugin, service.AddProviderPluginAPIKeyInput{
			ProviderID:   b.ProviderId,
			MethodIndex:  deref(b.MethodIndex),
			Inputs:       inputs,
			APIKey:       deref(b.ApiKey),
			AccountLabel: deref(b.AccountLabel),
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.AddModelGatewayProviderPluginAPIKey201JSONResponse(gatewayAccountDTO(acc)), nil
}

func pluginEvalApprovalDTO(appr domain.PluginEvalApproval) gen.PluginEvalApproval {
	return gen.PluginEvalApproval{
		Id:              appr.ID,
		TenantId:        appr.TenantID,
		PluginId:        appr.PluginID,
		Spec:            appr.Spec,
		Version:         appr.Version,
		IntegrityDigest: appr.IntegrityDigest,
		TosAckActor:     appr.TosAckActor,
		ApprovedBy:      appr.ApprovedBy,
		ApprovedAt:      appr.ApprovedAt,
		RevokedAt:       optUTC(appr.RevokedAt),
		RevokedBy:       appr.RevokedBy,
		RevokeReason:    appr.RevokeReason,
	}
}

func providerPluginDTO(p domain.MagpieProviderPlugin) gen.ModelGatewayProviderPlugin {
	opts := make(map[string]bool, len(p.PluginOptions))
	for k, v := range p.PluginOptions {
		opts[k] = v
	}
	var activeApproval *gen.PluginEvalApproval
	if p.ActiveEvalApproval != nil {
		dto := pluginEvalApprovalDTO(*p.ActiveEvalApproval)
		activeApproval = &dto
	}
	return gen.ModelGatewayProviderPlugin{
		Id:              p.ID,
		TenantId:        p.TenantID,
		Spec:            p.Spec,
		PackageName:     p.PackageName,
		ResolvedVersion: p.ResolvedVersion,
		PackageDigest:   p.PackageDigest,
		ProviderId:      p.ProviderID,
		DisplayName:     p.DisplayName,
		Website:         p.Website,
		DefaultNpm:      p.DefaultNPM,
		DefaultApiUrl:   p.DefaultAPIURL,
		Status:          gen.ModelGatewayProviderPluginStatus(p.Status),
		LastError:       p.LastError,
		AuthMethods: mapSlice(p.AuthMethods, func(m domain.PluginAuthMethod) gen.ModelGatewayProviderPluginAuthMethod {
			var labels *map[string]string
			if len(m.Labels) > 0 {
				cp := make(map[string]string, len(m.Labels))
				for k, v := range m.Labels {
					cp[k] = v
				}
				labels = &cp
			}
			var prompts *[]gen.ModelGatewayProviderPluginAuthPrompt
			if len(m.Prompts) > 0 {
				list := mapSlice(m.Prompts, func(pr domain.PluginAuthPrompt) gen.ModelGatewayProviderPluginAuthPrompt {
					return gen.ModelGatewayProviderPluginAuthPrompt{
						Type:        pr.Type,
						Key:         pr.Key,
						Message:     pr.Message,
						Placeholder: optStr(pr.Placeholder),
						Options:     optSliceClone(pr.Options),
					}
				})
				prompts = &list
			}
			return gen.ModelGatewayProviderPluginAuthMethod{
				Type:        gen.ModelGatewayProviderPluginAuthMethodType(m.Type),
				Label:       m.Label,
				Labels:      labels,
				Placeholder: optStr(m.Placeholder),
				Keyless:     optBool(m.Keyless),
				KeyAsked:    optBool(m.KeyAsked),
				Prompts:     prompts,
			}
		}),
		PluginOptionsSchema: mapSlice(p.PluginOptionsSchema, func(o domain.PluginOptionSchema) gen.ModelGatewayProviderPluginOptionSchema {
			optMap := func(m map[string]string) *map[string]string {
				if len(m) == 0 {
					return nil
				}
				cp := make(map[string]string, len(m))
				for k, v := range m {
					cp[k] = v
				}
				return &cp
			}
			return gen.ModelGatewayProviderPluginOptionSchema{
				Key:           o.Key,
				Label:         o.Label,
				Description:   optStr(o.Description),
				Default:       optBool(o.Default),
				Confirm:       optStr(o.Confirm),
				Labels:        optMap(o.Labels),
				Descriptions:  optMap(o.Descriptions),
				Confirms:      optMap(o.Confirms),
				FiltersModels: optBool(o.FiltersModels),
				Placement:     optStr(o.Placement),
			}
		}),
		PluginOptions: opts,
		DiscoveredModels: mapSlice(p.DiscoveredModels, func(m domain.PluginDiscoveredModel) gen.ModelGatewayProviderPluginModel {
			return gen.ModelGatewayProviderPluginModel{
				Id:        m.ID,
				Name:      optStr(m.Name),
				Npm:       optStr(m.NPM),
				Url:       optStr(m.URL),
				ApiId:     optStr(m.APIID),
				Context:   optPos(m.Context),
				Input:     optPos(m.Input),
				Output:    optPos(m.Output),
				Reasoning: optBool(m.Reasoning),
				Image:     optBool(m.Image),
				Free:      optBool(m.Free),
				Variants:  optSliceClone(m.Variants),
				Protocols: optSliceClone(m.Protocols),
			}
		}),
		Capabilities: gen.ModelGatewayProviderPluginCapabilities{
			Usage:          optBool(p.Capabilities.Usage),
			Checkin:        optBool(p.Capabilities.Checkin),
			Renews:         optBool(p.Capabilities.Renews),
			Rotating:       optBool(p.Capabilities.Rotating),
			Searches:       optBool(p.Capabilities.Searches),
			Passthrough:    optBool(p.Capabilities.Passthrough),
			MaxConcurrency: optPos(p.Capabilities.MaxConcurrency),
			MaxAccounts:    optPos(p.Capabilities.MaxAccounts),
		},
		InstalledAt:        p.InstalledAt,
		SyncedAt:           optUTC(p.SyncedAt),
		UpdatedAt:          p.UpdatedAt,
		ActiveEvalApproval: activeApproval,
	}
}
