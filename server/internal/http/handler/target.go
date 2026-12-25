package handler

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"regexp"
	"strings"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/pkg/clientinfo"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/service"
)

func targetResp(v *service.TargetView, err error) (gen.Target, error) {
	if err != nil {
		return gen.Target{}, err
	}
	return targetDTO(v)
}

func (a *API) ListTargets(ctx context.Context, req gen.ListTargetsRequestObject) (gen.ListTargetsResponseObject, error) {
	vs, err := a.Targets.List(ctx, deref(req.Params.ProjectId))
	if err != nil {
		return nil, err
	}
	items, err := mapSliceErr(vs, targetDTO)
	if err != nil {
		return nil, err
	}
	return gen.ListTargets200JSONResponse{Items: items}, nil
}

func sandboxTargetInputFromDTO(sb *gen.SandboxTargetInput) *domain.SandboxTarget {
	if sb == nil {
		return nil
	}
	return &domain.SandboxTarget{
		Driver: string(sb.Driver), Hosting: string(sb.Hosting), Endpoint: sb.Endpoint, Region: deref(sb.Region),
		DataProcessor: deref(sb.DataProcessor), MaxConcurrency: int32(min(max(sb.MaxConcurrency, 0), 1<<20)), //nolint:gosec // 已截断
		Acknowledged: deref(sb.AcknowledgeDataProcessing), SandboxURL: deref(sb.SandboxUrl),
		EgressPolicy: enumStr(sb.EgressPolicy), PlatformEntry: enumStr(sb.PlatformEntry),
		PlatformEntryMigration: enumStr(sb.PlatformEntryMigration),
		Options:                sandboxOptionsIn(sb.Options), ExtraOptions: mapStringMap(sb.ExtraOptions), Settings: sandboxSettingsIn(sb.Settings),
	}
}

func mapStringMap(in *map[string]string) map[string]string {
	if in == nil {
		return nil
	}
	return maps.Clone(*in)
}

func sandboxConfigurationSchemaDTO(s *domain.SandboxConfigurationSchema) *gen.SandboxConfigurationSchema {
	if s == nil {
		return nil
	}
	options := make([]gen.SandboxDriverOption, 0, len(s.OptionSpecs))
	for _, spec := range s.OptionSpecs {
		options = append(options, gen.SandboxDriverOption{
			Key: spec.Key, Label: spec.Label, Storage: gen.SandboxDriverOptionStorage(spec.Storage),
			Required: spec.Required, Addressing: spec.Addressing, MaxLength: spec.MaxLength,
			Format: gen.SandboxDriverOptionFormat(spec.Format),
		})
	}
	return &gen.SandboxConfigurationSchema{
		UsesTrafficUrl: s.UsesTrafficURL, AllowsClusterEgress: s.AllowsClusterEgress,
		PrivateHttpAllowed: s.PrivateHTTPAllowed, SaasRequiresHttps: s.SaaSRequiresHTTPS,
		SupportsTemplates: s.SupportsTemplates, SupportsSessionCap: s.SupportsSessionCap,
		SupportsSnapshotSettings: s.SupportsSnapshotSettings, SupportsResourceShape: s.SupportsResourceShape,
		RequiresPublicEntry: s.RequiresPublicEntry, OptionSpecs: options,
	}
}

func k8sCredentialInputFromDTO(b *gen.K8sCredentialInput) service.K8sCredentialInput {
	return service.K8sCredentialInput{
		Kind: string(b.Kind), Kubeconfig: deref(b.Kubeconfig), APIServer: deref(b.ApiServer), CAPEM: deref(b.CaPem),
		Token: deref(b.Token), Insecure: deref(b.InsecureSkipTlsVerify),
	}
}

func (a *API) mapTargetCheckError(ctx context.Context, err error) error {
	var sbErr *service.SandboxCheckFailedError
	if errors.As(err, &sbErr) {
		return errs.New(errs.CodeInvalidArgument, "sandbox connection check failed").
			WithDetails(map[string]any{"field": sbErr.FieldName(), "check": sandboxCheckDTO(sbErr.Check)})
	}
	var k8sErr *service.K8sCheckFailedError
	if errors.As(err, &k8sErr) {
		return errs.New(errs.CodeInvalidArgument, "kubernetes credential check failed").
			WithDetails(map[string]any{"field": k8sErr.FieldName(), "check": a.k8sCheckDTO(ctx, k8sErr.Check)})
	}
	return err
}

func (a *API) CreateTarget(ctx context.Context, req gen.CreateTargetRequestObject) (gen.CreateTargetResponseObject, error) {
	dto, err := requireBody(req.Body, func(b *gen.CreateTargetRequest) (gen.Target, error) {
		in := service.CreateTargetInput{
			Name: b.Name, Type: string(b.Type), Labels: deref(b.Labels),
			AccessMode: enumStr(b.AccessMode), MinSandboxLevel: enumStr(b.MinSandboxLevel),
			Sandbox: sandboxTargetInputFromDTO(b.Sandbox),
		}
		if b.Visibility != nil {
			in.Visibility = &service.TargetVisibilityInput{
				Mode: string(b.Visibility.Mode), ProjectIDs: deref(b.Visibility.ProjectIds),
			}
		}
		if b.SandboxCredential != nil {
			if b.SandboxCredential.ExpectedDriver != nil || b.SandboxCredential.IfConfigurationRevision != nil {
				return gen.Target{}, errs.New(errs.CodeInvalidArgument, "configuration conditions are not allowed on create")
			}
			key := deref(b.SandboxCredential.ApiKey)
			in.SandboxCredential = &key
		}
		if b.K8sCredential != nil {
			k := k8sCredentialInputFromDTO(b.K8sCredential)
			in.K8sCredential = &k
		}
		v, err := a.Targets.Create(requestContext(ctx), in)
		if err != nil {
			return gen.Target{}, a.mapTargetCheckError(ctx, err)
		}
		return targetDTO(v)
	})
	if err != nil {
		return nil, err
	}
	return gen.CreateTarget201JSONResponse(dto), nil
}

func (a *API) GetTarget(ctx context.Context, req gen.GetTargetRequestObject) (gen.GetTargetResponseObject, error) {
	dto, err := targetResp(a.Targets.Get(ctx, req.Target))
	if err != nil {
		return nil, err
	}
	return gen.GetTarget200JSONResponse(dto), nil
}

func (a *API) UpdateTarget(ctx context.Context, req gen.UpdateTargetRequestObject) (gen.UpdateTargetResponseObject, error) {
	dto, err := requireBody(req.Body, func(b *gen.UpdateTargetRequest) (gen.Target, error) {
		in := service.TargetUpdate{
			Name: b.Name, MinSandboxLevel: strPtr(b.MinSandboxLevel), Labels: deref(b.Labels),
			PlatformEntry: strPtr(b.PlatformEntry), PlatformEntryMigration: strPtr(b.PlatformEntryMigration),
			EgressMode: strPtr(b.EgressMode), AcknowledgeEgressLosses: deref(b.AcknowledgeEgressLosses),
			Role: strPtr(b.Role), BuildEnabled: b.BuildEnabled,
			ExpectedDriver: b.ExpectedDriver, IfConfigurationRevision: b.IfConfigurationRevision,
		}
		if b.SandboxSettings != nil {
			in.SandboxSettings = ptr(sandboxSettingsIn(b.SandboxSettings))
		}
		if sb := b.Sandbox; sb != nil {
			u := &service.SandboxTargetUpdate{
				Endpoint: sb.Endpoint, SandboxURL: sb.SandboxUrl, Region: sb.Region, DataProcessor: sb.DataProcessor,
				AcknowledgeDataProcessing: deref(sb.AcknowledgeDataProcessing),
				Driver:                    strPtr(sb.Driver), Hosting: strPtr(sb.Hosting), EgressPolicy: strPtr(sb.EgressPolicy),
			}
			if sb.MaxConcurrency != nil {
				u.MaxConcurrency = ptr(int32(min(max(*sb.MaxConcurrency, 0), 1<<20))) //nolint:gosec // 已截断
			}
			if sb.Options != nil {
				u.Options = sandboxOptionsIn(sb.Options)
			}
			if sb.ExtraOptions != nil {
				u.ExtraOptions = ptr(mapStringMap(sb.ExtraOptions))
			}
			in.Sandbox = u
		}
		return targetResp(a.Targets.Update(requestContext(ctx), req.Target, in))
	})
	if err != nil {
		return nil, err
	}
	return gen.UpdateTarget200JSONResponse(dto), nil
}

func (a *API) DeleteTarget(ctx context.Context, req gen.DeleteTargetRequestObject) (gen.DeleteTargetResponseObject, error) {
	if err := a.Targets.Delete(ctx, req.Target); err != nil {
		return nil, err
	}
	return gen.DeleteTarget204Response{}, nil
}

func (a *API) SetTargetVisibility(ctx context.Context, req gen.SetTargetVisibilityRequestObject) (gen.SetTargetVisibilityResponseObject, error) {
	dto, err := requireBody(req.Body, func(b *gen.SetTargetVisibilityRequest) (gen.Target, error) {
		return targetResp(a.Targets.SetVisibility(ctx, req.Target, string(b.Mode), deref(b.ProjectIds)))
	})
	if err != nil {
		return nil, err
	}
	return gen.SetTargetVisibility200JSONResponse(dto), nil
}

func (a *API) CreateSSHInstall(ctx context.Context, req gen.CreateSSHInstallRequestObject) (gen.CreateSSHInstallResponseObject, error) {
	rec, err := requireBody(req.Body, func(b *gen.CreateSSHInstallJSONRequestBody) (service.SSHInstallView, error) {
		return a.Targets.StartSSHInstall(requestContext(ctx), req.Target, service.SSHInstallInput{
			Host: b.Host, Port: deref(b.Port), Username: b.Username, PrivateKey: deref(b.PrivateKey), Password: deref(b.Password),
			HostKeyFingerprint: deref(b.HostKeyFingerprint), KeepCredential: deref(b.KeepCredential),
		})
	})
	if err != nil {
		return nil, err
	}
	return gen.CreateSSHInstall202JSONResponse(sshInstallDTO(rec)), nil
}

func (a *API) GetSSHInstall(ctx context.Context, req gen.GetSSHInstallRequestObject) (gen.GetSSHInstallResponseObject, error) {
	rec, err := a.Targets.GetSSHInstall(ctx, req.Target, req.Install)
	if err != nil {
		return nil, err
	}
	return gen.GetSSHInstall200JSONResponse(sshInstallDTO(rec)), nil
}

func sshInstallDTO(r service.SSHInstallView) gen.SSHInstall {
	return gen.SSHInstall{
		Id: r.ID, TargetId: r.TargetID, Host: r.Host, Port: int(r.Port), Username: r.Username,
		AuthMethod: gen.SSHInstallAuthMethod(r.AuthMethod), Status: gen.SSHInstallStatus(r.Status),
		HostKeyFingerprint: r.HostKeyFingerprint, KeepCredential: r.KeepCredential, Error: r.Error, Output: r.Output,
		CreatedAt: r.CreatedAt, FinishedAt: r.FinishedAt,
	}
}

func (a *API) CreateRegistrationToken(ctx context.Context, req gen.CreateRegistrationTokenRequestObject) (gen.CreateRegistrationTokenResponseObject, error) {
	t, err := a.Targets.CreateRegistrationToken(ctx, req.Target)
	if err != nil {
		return nil, err
	}
	return gen.CreateRegistrationToken201JSONResponse{Token: t.Token, ExpiresAt: t.ExpiresAt, InstallCommand: t.InstallCommand}, nil
}

func (a *API) ListTargetNodes(ctx context.Context, req gen.ListTargetNodesRequestObject) (gen.ListTargetNodesResponseObject, error) {
	nodes, err := a.Targets.ListNodes(ctx, req.Target)
	if err != nil {
		return nil, err
	}
	items, err := mapSliceErr(nodes, nodeDTO)
	if err != nil {
		return nil, err
	}
	return gen.ListTargetNodes200JSONResponse{Items: items}, nil
}

func (a *API) DeleteTargetNode(ctx context.Context, req gen.DeleteTargetNodeRequestObject) (gen.DeleteTargetNodeResponseObject, error) {
	if err := a.Targets.DeleteNode(ctx, req.Target, req.Node); err != nil {
		return nil, err
	}
	return gen.DeleteTargetNode204Response{}, nil
}

func (a *API) CordonNode(ctx context.Context, req gen.CordonNodeRequestObject) (gen.CordonNodeResponseObject, error) {
	dto, err := a.nodeOp(ctx, req.Target, req.Node, "cordon")
	if err != nil {
		return nil, err
	}
	return gen.CordonNode200JSONResponse(dto), nil
}

func (a *API) UncordonNode(ctx context.Context, req gen.UncordonNodeRequestObject) (gen.UncordonNodeResponseObject, error) {
	dto, err := a.nodeOp(ctx, req.Target, req.Node, "uncordon")
	if err != nil {
		return nil, err
	}
	return gen.UncordonNode200JSONResponse(dto), nil
}

func (a *API) DrainNode(ctx context.Context, req gen.DrainNodeRequestObject) (gen.DrainNodeResponseObject, error) {
	dto, err := a.nodeOp(ctx, req.Target, req.Node, "drain")
	if err != nil {
		return nil, err
	}
	return gen.DrainNode200JSONResponse(dto), nil
}

func (a *API) nodeOp(ctx context.Context, target, node, op string) (gen.Node, error) {
	n, err := a.Targets.SetNodeScheduling(ctx, target, node, op)
	if err != nil {
		return gen.Node{}, err
	}
	return nodeDTO(*n)
}

func targetDTO(v *service.TargetView) (gen.Target, error) {
	ready := 0
	for _, n := range v.Nodes {
		if n.Status == domain.NodeReady {
			ready++
		}
	}
	out := gen.Target{
		Id: v.ID, Name: v.Name, Type: gen.TargetType(v.Type), AccessMode: gen.TargetAccessMode(v.AccessMode), Visibility: gen.TargetVisibility(v.Visibility),
		ProjectIds: v.ProjectIDs, MinSandboxLevel: gen.TargetMinSandboxLevel(v.MinSandboxLevel), Labels: v.Labels,
		Status: gen.TargetStatus(v.Status), NodesTotal: len(v.Nodes), NodesReady: ready, Pool: v.Pool, CreatedAt: v.CreatedAt,
		Role: ptr(gen.TargetRole(v.Role)), BuildEnabled: &v.BuildEnabled,
	}
	if sb := v.Sandbox; sb != nil {
		cfg := &gen.SandboxTargetConfig{
			Driver: gen.SandboxTargetConfigDriver(sb.Driver), Hosting: gen.SandboxTargetConfigHosting(sb.Hosting), Endpoint: sb.Endpoint,
			Region: sb.Region, DataProcessor: sb.DataProcessor, MaxConcurrency: int(sb.MaxConcurrency),
			RunningInstances: int(sb.RunningInstances), KeyLast4: sb.KeyLast4, EgressPolicy: gen.SandboxTargetConfigEgressPolicy(sb.EgressPolicy),
			PlatformEntry: gen.SandboxPlatformEntry(sb.PlatformEntry), RelayAvailable: sb.RelayAvailable,
			InstancesOnOtherEntry: int(sb.InstancesOnOtherEntry), Options: sandboxOptionsDTO(sb.Options),
			PlatformEntryMigration: gen.SandboxPlatformEntryMigration(sb.PlatformEntryMigration),
			PlatformEntryEditable:  sb.PlatformEntryEditable, RelaySelectable: sb.RelaySelectable,
			Capabilities: sandboxCapabilitiesDTO(sb.Capabilities), Limits: sandboxLimitsDTO(sb.Limits),
			EgressMode: gen.SandboxEgressMode(sb.EgressMode), EgressModes: typed[gen.SandboxEgressMode](sb.EgressModes),
			EgressPending: int(sb.EgressPending), Settings: sandboxSettingsDTO(sb.ConfigurationSchema, sb.Settings), DriverOffered: sb.DriverOffered,
			SandboxUrl: optStr(sb.SandboxURL), ConfigurationRevision: &sb.ConfigurationRevision,
			ConfigurationSchema: sandboxConfigurationSchemaDTO(sb.ConfigurationSchema),
			Templates: optSlice(mapSlice(sb.Templates, func(tp service.SandboxTemplateView) gen.SandboxTemplate {
				return gen.SandboxTemplate{
					Name: tp.Name, Image: tp.Image, CpuCount: int(tp.CPUCount), MemoryMb: int(tp.MemoryMB),
					Status: gen.SandboxTemplateStatus(tp.Status), Error: tp.Error, UpdatedAt: tp.UpdatedAt,
				}
			})),
		}
		if sb.ExtraOptions != nil {
			cfg.ExtraOptions = &sb.ExtraOptions
		}
		if sb.Check != nil {
			cfg.Check = ptr(sandboxCheckDTO(*sb.Check))
		}
		if _, builtIn := domain.LookupSandboxDriverDescriptor(sb.Driver); builtIn {
			out.Sandbox = cfg
		} else {
			out.ExtensionSandbox = cfg
		}
	}
	return out, nil
}

var safeSandboxCheckReasons = map[string]string{
	"daytona_network_tier":           "daytona_network_tier: the Daytona organization requires Tier 3 or above for platform connectivity",
	"daytona_api_key_permissions":    "daytona_api_key_permissions: the API key lacks required sandbox permissions",
	"daytona_organization_suspended": "daytona_organization_suspended: the Daytona organization is suspended",
	"daytona_region":                 "daytona_region: the requested region is not available to the organization",
	"daytona_network_tier_unknown":   "daytona_network_tier_unknown: strict account checks require confirming Daytona network tier",
	"daytona_registry_permission":    "daytona_registry_permission: strict account checks require Daytona registry permission",
	"vercel_plan_hobby":              "vercel_plan_hobby: Vercel Pro or Enterprise plan is required",
	"vercel_project_not_found":       "vercel_project_not_found: the configured Vercel project was not found or is inaccessible",
	"vercel_plan_unknown":            "vercel_plan_unknown: strict account checks require confirming the Vercel team plan",
}

var safeK8sCheckErrorPattern = regexp.MustCompile(
	`^(?:invalid kubernetes client configuration|cannot reach the API server(?:: (?:redirects are not allowed|destination address is not allowed|authentication failed|access forbidden|rate limited by cluster|connection timed out|TLS certificate verification failed|API server returned HTTP [45]\d\d))?|permission check failed \([a-z0-9./:-]{1,80}\): (?:redirects are not allowed|destination address is not allowed|authentication failed|access forbidden|rate limited by cluster|connection timed out|TLS certificate verification failed|API server returned HTTP [45]\d\d|request failed))$`,
)

func sanitizeSandboxCheckError(c provider.SandboxCheck) string {
	if c.Error == "" {
		return ""
	}
	if code, _, ok := strings.Cut(c.Error, ":"); ok {
		if msg, known := safeSandboxCheckReasons[code]; known {
			return msg
		}
	}
	if !c.Reachable {
		return "cannot reach the sandbox endpoint"
	}
	if !c.Authorized {
		return "sandbox credential was rejected"
	}
	return "sandbox connection check failed"
}

func sanitizeK8sCheckError(c service.K8sCheckResult) string {
	if c.Error == "" {
		return ""
	}
	if safeK8sCheckErrorPattern.MatchString(c.Error) {
		return c.Error
	}
	if !c.Reachable {
		return "cannot reach the API server"
	}
	return "kubernetes credential check failed"
}

func sandboxCheckDTO(c provider.SandboxCheck) gen.SandboxCheck {
	out := gen.SandboxCheck{
		Ok: c.OK(), Reachable: c.Reachable, Authorized: c.Authorized, CheckedAt: c.CheckedAt,
		Error: optStr(sanitizeSandboxCheckError(c)),
	}
	var warnings []gen.SandboxCheckWarnings
	for _, raw := range c.Warnings {
		if warning := gen.SandboxCheckWarnings(raw); warning.Valid() {
			warnings = append(warnings, warning)
		}
	}
	out.Warnings = optSlice(warnings)
	if c.Limits != nil {
		out.Limits = ptr(sandboxLimitsDTO(*c.Limits))
	}
	return out
}

func sandboxOptionsIn(o *gen.SandboxTargetOptions) map[string]string {
	out := map[string]string{}
	if o == nil {
		return out
	}
	for k, v := range map[string]*string{"team_id": o.TeamId, "project_id": o.ProjectId, "region": o.Region, "session_cap": o.SessionCap} {
		if v != nil && *v != "" {
			out[k] = *v
		}
	}
	return out
}

func sandboxOptionsDTO(opts map[string]string) gen.SandboxTargetOptions {
	get := func(k string) *string {
		if v, ok := opts[k]; ok {
			return &v
		}
		return nil
	}
	return gen.SandboxTargetOptions{TeamId: get("team_id"), ProjectId: get("project_id"), Region: get("region"), SessionCap: get("session_cap")}
}

func sandboxCapabilitiesDTO(c provider.Capabilities) gen.SandboxCapabilities {
	ephemeral := c.Ephemeral
	fork := c.Fork
	warmPool := c.WarmPool
	egressProfiles := len(c.EgressProfiles) > 0 || c.Egress == provider.EgressPlatform
	execCap := c.Exec
	portPreview := c.PortPreview
	return gen.SandboxCapabilities{
		Persistence:    gen.SandboxCapabilitiesPersistence(c.Persistence),
		Hibernate:      gen.SandboxCapabilitiesHibernate(c.Hibernate),
		Egress:         gen.SandboxCapabilitiesEgress(c.Egress),
		Hosting:        c.Hosting,
		UserIsolation:  c.UserIsolation,
		CustomImage:    c.CustomImage,
		MaxRunSeconds:  int64(c.MaxRun / time.Second),
		Ephemeral:      &ephemeral,
		Fork:           &fork,
		WarmPool:       &warmPool,
		EgressProfiles: &egressProfiles,
		Exec:           &execCap,
		PortPreview:    &portPreview,
	}
}

func sandboxLimitsDTO(l provider.ResourceLimits) gen.SandboxResourceLimits {
	return gen.SandboxResourceLimits{MaxCpuMillis: l.MaxCPUMillis, MaxMemoryBytes: l.MaxMemoryBytes, MaxDiskBytes: l.MaxDiskBytes}
}

func sandboxCredentialDTO(v *service.SandboxCredentialView) gen.SandboxCredential {
	return gen.SandboxCredential{KeyLast4: v.KeyLast4, Check: sandboxCheckDTO(v.Check), UpdatedAt: v.UpdatedAt}
}

func (a *API) CheckSandboxDriver(ctx context.Context, req gen.CheckSandboxDriverRequestObject) (gen.CheckSandboxDriverResponseObject, error) {
	dto, err := requireBody(req.Body, func(b *gen.CheckSandboxDriverRequest) (gen.SandboxCheck, error) {
		if b.Credential.ExpectedDriver != nil || b.Credential.IfConfigurationRevision != nil {
			return gen.SandboxCheck{}, errs.New(errs.CodeInvalidArgument, "configuration conditions are not allowed on driver checks")
		}
		sb := sandboxTargetInputFromDTO(&b.Sandbox)
		c, err := a.Targets.CheckSandboxDriver(requestContext(ctx), *sb, deref(b.Credential.ApiKey))
		if err != nil {
			return gen.SandboxCheck{}, err
		}
		return sandboxCheckDTO(*c), nil
	})
	if err != nil {
		return nil, err
	}
	return gen.CheckSandboxDriver200JSONResponse(dto), nil
}

func (a *API) GetK8sRbacManifest(ctx context.Context, _ gen.GetK8sRbacManifestRequestObject) (gen.GetK8sRbacManifestResponseObject, error) {
	m, err := a.Targets.K8sRBACManifestDefault(ctx)
	if err != nil {
		return nil, err
	}
	return gen.GetK8sRbacManifest200JSONResponse{Manifest: m}, nil
}

func (a *API) CheckK8sCredential(ctx context.Context, req gen.CheckK8sCredentialRequestObject) (gen.CheckK8sCredentialResponseObject, error) {
	dto, err := requireBody(req.Body, func(b *gen.K8sCredentialInput) (gen.K8sCredentialCheck, error) {
		c, err := a.Targets.CheckK8sCredential(requestContext(ctx), k8sCredentialInputFromDTO(b))
		if err != nil {
			return gen.K8sCredentialCheck{}, err
		}
		return a.k8sCheckDTO(ctx, *c), nil
	})
	if err != nil {
		return nil, err
	}
	return gen.CheckK8sCredential200JSONResponse(dto), nil
}

func (a *API) ListSandboxDrivers(ctx context.Context, _ gen.ListSandboxDriversRequestObject) (gen.ListSandboxDriversResponseObject, error) {
	drivers, err := a.Targets.ListSandboxDrivers(ctx)
	if err != nil {
		return nil, err
	}
	selectable, err := a.Targets.RelaySelectable(ctx)
	if err != nil {
		return nil, err
	}
	return sandboxDriverListDTO(drivers, a.Targets.RelayAvailable(), selectable), nil
}

func sandboxDriverListDTO(drivers []service.SandboxDriverView, available, selectable bool) gen.ListSandboxDrivers200JSONResponse {
	out := gen.ListSandboxDrivers200JSONResponse{RelayAvailable: available, RelaySelectable: selectable, Items: []gen.SandboxDriver{}}
	var extensions []gen.SandboxDriver
	for _, d := range drivers {
		dto := gen.SandboxDriver{
			Driver: gen.SandboxDriverDriver(d.Driver), DisplayName: optStr(d.DisplayName),
			Hosting: typed[gen.SandboxDriverHosting](d.Hosting), Capabilities: sandboxCapabilitiesDTO(d.Capabilities),
			Limits: sandboxLimitsDTO(d.Limits), EgressModes: typed[gen.SandboxEgressMode](d.EgressModes),
			ConfigurationSchema: sandboxConfigurationSchemaDTO(d.ConfigurationSchema),
		}
		if _, builtIn := domain.LookupSandboxDriverDescriptor(d.Driver); builtIn {
			out.Items = append(out.Items, dto)
		} else {
			extensions = append(extensions, dto)
		}
	}
	out.ExtensionItems = optSlice(extensions)
	return out
}

func (a *API) GetTargetEgressTranslation(ctx context.Context, req gen.GetTargetEgressTranslationRequestObject) (gen.GetTargetEgressTranslationResponseObject, error) {
	v, err := a.Targets.EgressTranslation(ctx, req.Target, deref(req.Params.ProjectId))
	if err != nil {
		return nil, err
	}
	return gen.GetTargetEgressTranslation200JSONResponse{
		EgressMode: gen.SandboxEgressMode(v.EgressMode), Supported: v.Supported, PlatformAddresses: nonNil(v.Policy.Platform),
		AllowDomains: nonNil(v.Policy.AllowDomains), DenyCidrs: nonNil(v.Policy.DenyCIDRs), DenyDomains: nonNil(v.Policy.DenyDomains),
		MaxRules: v.MaxRules, Error: optEnum[gen.EgressTranslationError](v.Error),
		Losses: mapSlice(v.Losses, func(l domain.EgressLoss) gen.EgressTranslationLoss {
			return gen.EgressTranslationLoss{Code: gen.EgressTranslationLossCode(l.Code), Dropped: l.Dropped, Rules: nonNil(l.Rules)}
		}),
	}, nil
}

func (a *API) SetTargetSandboxCredential(ctx context.Context, req gen.SetTargetSandboxCredentialRequestObject) (gen.SetTargetSandboxCredentialResponseObject, error) {
	v, err := requireBody(req.Body, func(b *gen.SandboxCredentialInput) (*service.SandboxCredentialView, error) {
		return a.Targets.SetSandboxCredentialWithRevision(requestContext(ctx), req.Target, deref(b.ApiKey), b.ExpectedDriver, b.IfConfigurationRevision)
	})
	if err != nil {
		return nil, a.mapTargetCheckError(ctx, err)
	}
	return gen.SetTargetSandboxCredential200JSONResponse(sandboxCredentialDTO(v)), nil
}

func (a *API) GetTargetSandboxCredential(ctx context.Context, req gen.GetTargetSandboxCredentialRequestObject) (gen.GetTargetSandboxCredentialResponseObject, error) {
	v, err := a.Targets.GetSandboxCredential(ctx, req.Target)
	if err != nil {
		return nil, err
	}
	return gen.GetTargetSandboxCredential200JSONResponse(sandboxCredentialDTO(v)), nil
}

func (a *API) VerifyTargetSandboxCredential(ctx context.Context, req gen.VerifyTargetSandboxCredentialRequestObject) (gen.VerifyTargetSandboxCredentialResponseObject, error) {
	v, err := a.Targets.VerifySandboxCredential(requestContext(ctx), req.Target)
	if err != nil {
		return nil, err
	}
	return gen.VerifyTargetSandboxCredential200JSONResponse(sandboxCredentialDTO(v)), nil
}

func nodeDTO(n service.NodeInfo) (gen.Node, error) {
	var capacity, used gen.NodeResources
	if err := json.Unmarshal(n.Capacity, &capacity); err != nil && len(n.Capacity) > 2 {
		return gen.Node{}, err
	}
	if err := json.Unmarshal(n.Used, &used); err != nil && len(n.Used) > 2 {
		return gen.Node{}, err
	}
	out := gen.Node{
		Id: n.ID, Hostname: n.Hostname, Status: gen.NodeStatus(n.Status), AgentVersion: n.AgentVersion,
		Os: n.OS, Arch: n.Arch, Kernel: n.Kernel, FormFactor: n.FormFactor, Kvm: n.KVM, SandboxRuntimes: n.SandboxRuntimes,
		CgroupVersion: n.CgroupVersion, Capacity: capacity, Used: used, RunningInstances: int(n.RunningInstances),
		Cordoned: n.Cordoned, Draining: n.Draining, CreatedAt: n.CreatedAt, LastHeartbeatAt: n.LastHeartbeatAt,
		FirewallHealthy: n.FirewallHealthy, FirewallStatus: gen.NodeFirewallStatus(n.FirewallStatus),
	}
	if len(n.External) > 2 {
		var external gen.NodeResources
		if err := json.Unmarshal(n.External, &external); err != nil {
			return gen.Node{}, err
		}
		out.External = &external
	}
	if len(n.Cluster) > 2 {
		var cluster gen.ClusterInfo
		if err := json.Unmarshal(n.Cluster, &cluster); err != nil {
			return gen.Node{}, err
		}
		if cluster.NodesTruncated == nil && cluster.Nodes != nil && len(*cluster.Nodes) >= 500 {
			cluster.NodesTruncated = ptr(true)
		}
		if !deref(cluster.NodesTruncated) && cluster.Nodes != nil {
			if cluster.NodeCount == nil {
				cluster.NodeCount = ptr(len(*cluster.Nodes))
			}
			if cluster.ReadyNodeCount == nil {
				ready := 0
				for _, cn := range *cluster.Nodes {
					if cn.Ready {
						ready++
					}
				}
				cluster.ReadyNodeCount = &ready
			}
		}
		out.Cluster = &cluster
	}
	return out, nil
}

func (a *API) SetTargetK8sCredential(ctx context.Context, req gen.SetTargetK8sCredentialRequestObject) (gen.SetTargetK8sCredentialResponseObject, error) {
	v, err := requireBody(req.Body, func(b *gen.K8sCredentialInput) (*service.K8sCredentialView, error) {
		return a.Targets.SetK8sCredential(requestContext(ctx), req.Target, k8sCredentialInputFromDTO(b))
	})
	if err != nil {
		return nil, a.mapTargetCheckError(ctx, err)
	}
	return gen.SetTargetK8sCredential200JSONResponse(a.k8sCredentialDTO(ctx, v)), nil
}

func (a *API) GetTargetK8sCredential(ctx context.Context, req gen.GetTargetK8sCredentialRequestObject) (gen.GetTargetK8sCredentialResponseObject, error) {
	v, err := a.Targets.GetK8sCredential(ctx, req.Target)
	if err != nil {
		return nil, err
	}
	return gen.GetTargetK8sCredential200JSONResponse(a.k8sCredentialDTO(ctx, v)), nil
}

func (a *API) VerifyTargetK8sCredential(ctx context.Context, req gen.VerifyTargetK8sCredentialRequestObject) (gen.VerifyTargetK8sCredentialResponseObject, error) {
	v, err := a.Targets.VerifyK8sCredential(requestContext(ctx), req.Target)
	if err != nil {
		return nil, err
	}
	return gen.VerifyTargetK8sCredential200JSONResponse(a.k8sCredentialDTO(ctx, v)), nil
}

func (a *API) GetTargetK8sRbac(ctx context.Context, req gen.GetTargetK8sRbacRequestObject) (gen.GetTargetK8sRbacResponseObject, error) {
	m, err := a.Targets.K8sRBACManifest(ctx, req.Target)
	if err != nil {
		return nil, err
	}
	return gen.GetTargetK8sRbac200JSONResponse{Manifest: m}, nil
}

func (a *API) k8sCheckDTO(ctx context.Context, c service.K8sCheckResult) gen.K8sCredentialCheck {
	return gen.K8sCredentialCheck{
		Ok: c.OK(), Reachable: c.Reachable, Missing: nonNil(c.Missing), StorageClasses: nonNil(c.StorageClasses),
		RuntimeClasses: nonNil(c.RuntimeClasses), Warnings: a.k8sWarnings(ctx, c.Warnings), CheckedAt: c.CheckedAt.UTC(),
		Version: optStr(c.Version), Error: optStr(sanitizeK8sCheckError(c)),
	}
}

func (a *API) k8sCredentialDTO(ctx context.Context, v *service.K8sCredentialView) gen.K8sCredential {
	return gen.K8sCredential{
		Kind: gen.K8sCredentialKind(v.Kind), ApiServer: v.APIServer, TokenLast4: v.TokenLast4, InsecureSkipTlsVerify: v.Insecure,
		UpdatedAt: v.UpdatedAt,
		Check:     a.k8sCheckDTO(ctx, v.Check),
	}
}

func (a *API) k8sWarnings(ctx context.Context, ws []service.K8sCheckWarning) []gen.K8sCredentialWarning {
	lang := clientinfo.From(ctx).AcceptLanguage
	return mapSlice(ws, func(w service.K8sCheckWarning) gen.K8sCredentialWarning {
		item := gen.K8sCredentialWarning{Code: w.Code, Message: w.Message}
		if msg, ok := a.translator().T("k8s_warning."+w.Code, nil, lang); ok {
			item.Message, item.Detail = msg, optStr(w.Message)
		}
		return item
	})
}
