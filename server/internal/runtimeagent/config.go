package runtimeagent

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter/claudecode"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter/codex"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter/opencode"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter/pi"
	"github.com/opengent7/opengent/server/internal/runtimeagent/adapter/qwencode"
	"github.com/opengent7/opengent/server/internal/runtimeagent/capsync"
)

const T3SettingsPath = oginit.T3SettingsFile

const T3EnvironmentIDPath = oginit.EnvironmentIDFilePath

const EnvEnvironmentLabel = "T3CODE_ENVIRONMENT_LABEL"

const EnvModelProxyURL = "OPENGENT_MODEL_PROXY_URL"

func EnvironmentIDFile(environmentID string) oginit.File {
	return oginit.File{Path: T3EnvironmentIDPath, Content: environmentID + "\n", Mode: 0o600}
}

type Expanded struct {
	Env                          map[string]string
	Files                        []oginit.File
	Plan                         capsync.Plan
	ManagedPolicy                json.RawMessage
	CanonicalManagedPolicyDigest string
	PersonalLoginDrivers         []string
	Warnings                     []string
	ACPAgents                    []string
	BaseEnv                      map[string]string
	CapEnvKeys                   map[string]struct{}
	ProtectedEnvKeys             map[string]struct{}
	ManagedProjection            *domain.ManagedProjection
	LegacyUnsupportedMCPs        []string
}

func (e Expanded) ManagedPolicyDigest() string {
	if e.CanonicalManagedPolicyDigest != "" {
		return e.CanonicalManagedPolicyDigest
	}
	return domain.ManagedPolicyDigest(e.ManagedPolicy)
}

type modelSources map[string]adapter.ModelProvider

func resolveModelSources(providers []adapter.ModelProvider, gatewayOnly bool) (modelSources, error) {
	legacy, gateway := modelSources{}, modelSources{}
	types := map[string]bool{}
	for _, p := range providers {
		if gatewayOnly && p.Gateway == "" {
			continue
		}
		if p.Gateway != "" {
			if t := adapter.GatewayType(p.Gateway); t == "" || t != p.Type {
				return nil, fmt.Errorf("unsupported model gateway entry %q of type %q", p.Gateway, p.Type)
			}
			if _, dup := gateway[p.Gateway]; dup {
				return nil, fmt.Errorf("duplicate model gateway entry %q", p.Gateway)
			}
			gateway[p.Gateway] = p
			continue
		}
		if types[p.Type] {
			return nil, fmt.Errorf("duplicate model provider type %q", p.Type)
		}
		types[p.Type] = true
		switch p.Type {
		case "anthropic":
			legacy[adapter.GatewayAnthropic] = p
		case "openai":
			legacy[adapter.GatewayResponses], legacy[adapter.GatewayChat] = p, p
		default:
			return nil, fmt.Errorf("unsupported model provider type %q", p.Type)
		}
	}
	maps.Copy(legacy, gateway)
	return legacy, nil
}

func resolveMultiProtocolSource(sources modelSources, preferred string, fallbacks ...string) (string, adapter.ModelProvider, bool) {
	if preferred != "" {
		if p, ok := sources[preferred]; ok {
			return preferred, p, true
		}
		return "", adapter.ModelProvider{}, false
	}
	for _, proto := range fallbacks {
		if p, ok := sources[proto]; ok {
			return proto, p, true
		}
	}
	return "", adapter.ModelProvider{}, false
}

func protectModelEnv(protected map[string]bool, p adapter.ModelProvider, env map[string]string, names []string) {
	if !p.Managed() {
		return
	}
	for k := range env {
		protected[k] = true
	}
	for _, k := range names {
		protected[k] = true
	}
}

func isSensitiveModelEnv(name string) bool {
	upper := strings.ToUpper(name)
	return strings.HasSuffix(upper, "_API_KEY") || strings.HasSuffix(upper, "_AUTH_TOKEN") || strings.HasSuffix(upper, "_TOKEN")
}

func toProviderEnvList(env map[string]string) []map[string]any {
	if len(env) == 0 {
		return nil
	}
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]map[string]any, 0, len(keys))
	for _, k := range keys {
		out = append(out, map[string]any{
			"name":      k,
			"value":     env[k],
			"sensitive": isSensitiveModelEnv(k),
		})
	}
	return out
}

func protectManagedModelTypeEnv(protected map[string]bool, modelType string) {
	switch modelType {
	case "anthropic":
		for _, k := range claudecode.EnvNames {
			protected[k] = true
		}
	case "openai":
		for _, k := range codex.EnvNames {
			protected[k] = true
		}
	}
}

func protectAllGatewayModelEnv(protected map[string]bool) {
	for _, names := range [][]string{
		claudecode.EnvNames,
		codex.EnvNames,
		opencode.EnvNames,
		pi.EnvNames,
	} {
		for _, k := range names {
			protected[k] = true
		}
	}
	for _, def := range domain.ACPCatalog() {
		for _, k := range def.EnvNames() {
			protected[k] = true
		}
	}
}

func configureACPFromDefinition(def domain.ACPDefinition, a adapter.ACPAgent, p adapter.ModelProvider) adapter.ACPOutput {
	if def.Key == qwencode.Key {
		return qwencode.Configure(a, p)
	}
	env := map[string]string{}
	if def.EnvBaseURL != "" && p.BaseURL != "" {
		env[def.EnvBaseURL] = p.BaseURL
	}
	if def.EnvAPIKey != "" && p.APIKey != "" {
		env[def.EnvAPIKey] = p.APIKey
	}
	models := []string{}
	if len(p.Models) > 0 && p.Models[0].Slug != "" {
		if def.EnvModel != "" {
			env[def.EnvModel] = p.Models[0].Slug
		}
		models = append(models, def.ModelID(p.Models[0].Slug))
	}
	name := a.DisplayName
	if name == "" {
		name = def.DisplayName
	}
	authMethod := a.AuthMethodID
	if authMethod == "" {
		authMethod = def.AuthMethodID
	}
	args := slices.Clone(a.Args)
	if len(args) == 0 {
		args = slices.Clone(def.Args)
	}
	cmdPath := def.Wrapper
	if cmdPath == "" {
		cmdPath = a.Wrapper
	}
	return adapter.ACPOutput{
		Env:        env,
		InstanceID: def.Key,
		Models:     models,
		Instance: map[string]any{
			"driver":      domain.ProviderDriverACPRegistry,
			"enabled":     true,
			"displayName": name,
			"config": map[string]any{
				"source":       "local",
				"commandPath":  cmdPath,
				"commandArgs":  args,
				"authMethodId": authMethod,
				"customModels": models,
			},
		},
	}
}

func expandACPAgents(req ConfigRequest, sources modelSources, instances map[string]any, modelLists map[string][]string, protected map[string]bool, out *Expanded) {
	for _, a := range req.ACPAgents {
		p, ok := sources[domain.ACPGatewayProtocol(a.ModelProviderType)]
		if !ok {
			out.Warnings = append(out.Warnings, fmt.Sprintf("acp agent %s skipped: no %s model provider", a.Key, a.ModelProviderType))
			continue
		}
		def, ok := domain.LookupACPDefinition(a.Key)
		if !ok {
			out.Warnings = append(out.Warnings, fmt.Sprintf("acp agent %s skipped: this runtime has no adapter for it", a.Key))
			continue
		}
		o := configureACPFromDefinition(def, a, p)
		if _, dup := instances[o.InstanceID]; dup {
			out.Warnings = append(out.Warnings, fmt.Sprintf("acp agent %s skipped: duplicate provider instance %s", a.Key, o.InstanceID))
			continue
		}
		inst := maps.Clone(o.Instance)
		if out.ManagedProjection != nil {
			models := make([]domain.ProjectedModel, 0, len(o.Models))
			for _, slug := range o.Models {
				models = append(models, domain.ProjectedModel{Slug: slug})
			}
			projectedEnv := map[string]string{}
			if req.EntryModelEnv && p.Gateway != "" {
				projectedEnv = o.Env
			}
			addProjectedProvider(out.ManagedProjection, o.InstanceID, domain.ProviderDriverACPRegistry, models, projectedEnv)
		}
		if req.EntryModelEnv && p.Gateway != "" {
			if envList := toProviderEnvList(o.Env); len(envList) > 0 {
				inst["environment"] = envList
			}
		} else {
			maps.Copy(out.Env, o.Env)
		}
		protectModelEnv(protected, p, o.Env, nil)
		out.Files = append(out.Files, o.Files...)
		instances[o.InstanceID] = inst
		modelLists[o.InstanceID] = o.Models
		out.ACPAgents = append(out.ACPAgents, a.Key)
	}
}

func availablePersonalLoginDrivers(drivers []string, installed map[string]bool) []string {
	return slices.DeleteFunc(domain.CanonicalPersonalLoginDriversLenient(drivers), func(driver string) bool {
		def, _ := domain.LookupProviderDefinition(driver)
		ready, requested := installed[def.AgentKey]
		return def.AgentKey != "" && requested && !ready
	})
}

func Expand(req ConfigRequest) (Expanded, error) {
	out := Expanded{Env: maps.Clone(req.Env)}
	if out.Env == nil {
		out.Env = map[string]string{}
	}
	delete(out.Env, domain.ManagedProjectionEnv)
	if req.PolicyGeneration < 0 || req.ConfigSeq < 0 {
		return Expanded{}, errors.New("invalid managed policy generation")
	}
	if req.ManagedPolicy && req.PolicyGeneration > 0 {
		if req.RunOpID == "" || req.ConfigSeq == 0 {
			return Expanded{}, errors.New("managed projection requires a run and configuration sequence")
		}
		out.ManagedProjection = &domain.ManagedProjection{Version: domain.ManagedProjectionVersion, RunOpID: req.RunOpID, ConfigSeq: req.ConfigSeq, PolicyGeneration: req.PolicyGeneration, CapabilityRevision: capabilityRevision(req.Capabilities), Providers: []domain.ProjectedProvider{}, MCP: domain.ProjectedMCP{Rules: []domain.ProjectedMCPRule{}}}
	}
	delete(out.Env, domain.EnvPersonalLoginDrivers)
	personalLoginDrivers := availablePersonalLoginDrivers(req.PersonalLoginDrivers, req.InstalledCLIs)
	out.PersonalLoginDrivers = personalLoginDrivers
	out.Files = append([]oginit.File(nil), req.Files...)
	sources, err := resolveModelSources(req.ModelProviders, req.ModelGatewayOnly)
	if err != nil {
		return Expanded{}, err
	}
	instances := map[string]any{}
	modelLists := map[string][]string{}
	protected := map[string]bool{
		domain.EnvPersonalLoginDrivers: true,
		EnvEnvironmentLabel:            true,
		EnvModelProxyURL:               true,
	}
	if req.EntryModelEnv && req.ModelBaseURL != "" && domain.SafeManagedPolicyLoopbackURL(req.ModelBaseURL) {
		out.Env[EnvModelProxyURL] = req.ModelBaseURL
	}
	if req.EntryModelEnv && req.ModelGatewayOnly && !req.AllowUnroutedMemberModelEnv {
		protectAllGatewayModelEnv(protected)
	}
	for _, modelType := range req.ManagedModelTypes {
		protectManagedModelTypeEnv(protected, modelType)
	}
	for _, p := range sources {
		if !p.Managed() {
			continue
		}
		protectManagedModelTypeEnv(protected, p.Type)
	}
	var enabledDrivers []string
	var allowedInstalledDrivers []string
	managedDriverEnv := map[string][]domain.ManagedProviderEnvVar{}
	builtin := func(p adapter.ModelProvider, o adapter.Output, names []string) {
		for _, k := range o.DropEnv {
			if _, ok := out.Env[k]; ok {
				delete(out.Env, k)
				out.Warnings = append(out.Warnings, fmt.Sprintf("environment variable %s dropped: it is reserved by the platform %s configuration", k, o.T3Driver))
			}
		}
		if out.ManagedProjection != nil {
			models := make([]domain.ProjectedModel, 0, len(o.CustomModels))
			for _, model := range o.CustomModels {
				models = append(models, domain.ProjectedModel{Slug: model["slug"], Name: model["name"]})
			}
			projectedEnv := map[string]string{}
			if req.EntryModelEnv && p.Gateway != "" {
				projectedEnv = maps.Clone(o.Env)
				if o.T3Driver == domain.ProviderDriverCodex {
					projectedEnv["OPENAI_BASE_URL"] = p.BaseURL
				}
				if cfg := projectedEnv[domain.OpenCodeConfigEnv]; cfg != "" {
					out.Env[domain.OpenCodeConfigEnv] = cfg
					delete(projectedEnv, domain.OpenCodeConfigEnv)
				}
			}
			addProjectedProvider(out.ManagedProjection, o.T3Driver, o.T3Driver, models, projectedEnv)
		}
		inst := map[string]any{"driver": o.T3Driver, "usageAccess": "allowed"}
		if req.EntryModelEnv && p.Gateway != "" {
			if envList := toProviderEnvList(o.Env); len(envList) > 0 {
				inst["environment"] = envList
			}
		} else {
			maps.Copy(out.Env, o.Env)
		}
		protectModelEnv(protected, p, o.Env, names)
		out.Files = append(out.Files, o.Files...)
		config := map[string]any{"customModels": o.CustomModels}
		maps.Copy(config, o.T3Config)
		inst["config"] = config
		instances[o.T3Driver] = inst
		modelLists[o.T3Driver] = adapter.CustomModelSlugs(o.CustomModels)
		enabledDrivers = append(enabledDrivers, o.T3Driver)
	}
	policies := req.DriverPolicies
	if !req.DriverPolicyEnforced {
		policies = []adapter.DriverPolicy{
			{Driver: domain.ProviderDriverClaudeAgent, Protocol: adapter.GatewayAnthropic},
			{Driver: domain.ProviderDriverCodex, Protocol: adapter.GatewayResponses},
		}
	}
	cliInstalled := func(driver string) (bool, string) {
		if req.InstalledCLIs == nil {
			return true, ""
		}
		def, ok := domain.LookupProviderDefinition(driver)
		if !ok || def.AgentKey == "" {
			return true, ""
		}
		return req.InstalledCLIs[def.AgentKey], def.AgentKey
	}
	warnedMissingCLI := map[string]bool{}
	var policyFallbackDrivers []string
	seenDrivers := map[string]bool{}
	for _, dp := range policies {
		if seenDrivers[dp.Driver] {
			continue
		}
		seenDrivers[dp.Driver] = true
		if ok, key := cliInstalled(dp.Driver); !ok {
			if _, failed := req.InstalledCLIs[key]; !failed && !slices.Contains(policyFallbackDrivers, dp.Driver) {
				policyFallbackDrivers = append(policyFallbackDrivers, dp.Driver)
			}
			if !warnedMissingCLI[dp.Driver] {
				warnedMissingCLI[dp.Driver] = true
				out.Warnings = append(out.Warnings, fmt.Sprintf("provider %s skipped: CLI %s is not installed in this runtime image", dp.Driver, key))
			}
			continue
		}
		if !slices.Contains(allowedInstalledDrivers, dp.Driver) {
			allowedInstalledDrivers = append(allowedInstalledDrivers, dp.Driver)
		}
		switch dp.Driver {
		case domain.ProviderDriverClaudeAgent:
			proto := dp.Protocol
			if proto == "" {
				proto = adapter.GatewayAnthropic
			}
			if p, ok := sources[proto]; ok {
				p.Models = adapter.ReorderModels(p.Models, dp.DefaultModel)
				builtin(p, claudecode.Configure(p), claudecode.EnvNames)
				if domain.SafeManagedPolicyLoopbackURL(p.BaseURL) {
					managedDriverEnv[domain.ProviderDriverClaudeAgent] = []domain.ManagedProviderEnvVar{
						{Name: "ANTHROPIC_BASE_URL", Value: p.BaseURL},
					}
				}
			} else if req.EntryModelEnv && req.ModelBaseURL != "" {
				if u := req.ModelBaseURL + "/m/anthropic"; domain.SafeManagedPolicyLoopbackURL(u) {
					managedDriverEnv[domain.ProviderDriverClaudeAgent] = []domain.ManagedProviderEnvVar{
						{Name: "ANTHROPIC_BASE_URL", Value: u},
					}
				}
			}
		case domain.ProviderDriverCodex:
			proto := dp.Protocol
			if proto == "" {
				proto = adapter.GatewayResponses
			}
			if p, ok := sources[proto]; ok {
				p.Models = adapter.ReorderModels(p.Models, dp.DefaultModel)
				builtin(p, codex.Configure(p), codex.EnvNames)
				out.Plan.CodexProvider = codex.Provider(p)
			}
		case domain.ProviderDriverOpenCode:
			proto, p, ok := resolveMultiProtocolSource(sources, dp.Protocol, adapter.GatewayAnthropic, adapter.GatewayChat)
			if ok {
				p.Models = adapter.ReorderModels(p.Models, dp.DefaultModel)
				builtin(p, opencode.Configure(p, proto), opencode.EnvNames)
			}
		case domain.ProviderDriverPi:
			proto, p, ok := resolveMultiProtocolSource(sources, dp.Protocol, adapter.GatewayAnthropic, adapter.GatewayChat)
			if ok {
				p.Models = adapter.ReorderModels(p.Models, dp.DefaultModel)
				builtin(p, pi.Configure(p, proto), pi.EnvNames)
			}
		}
	}
	expandACPAgents(req, sources, instances, modelLists, protected, &out)
	if len(personalLoginDrivers) > 0 {
		csv := domain.FormatPersonalLoginDriversEnv(personalLoginDrivers)
		out.Env[domain.EnvPersonalLoginDrivers] = csv
		for _, drv := range personalLoginDrivers {
			if ok, key := cliInstalled(drv); !ok {
				if !slices.Contains(policyFallbackDrivers, drv) {
					policyFallbackDrivers = append(policyFallbackDrivers, drv)
				}
				if !warnedMissingCLI[drv] {
					warnedMissingCLI[drv] = true
					out.Warnings = append(out.Warnings, fmt.Sprintf("provider %s skipped: CLI %s is not installed in this runtime image", drv, key))
				}
				continue
			}
			if !slices.Contains(enabledDrivers, drv) {
				enabledDrivers = append(enabledDrivers, drv)
			}
			if _, exists := instances[drv]; !exists {
				if out.ManagedProjection != nil {
					addProjectedProvider(out.ManagedProjection, drv, drv, []domain.ProjectedModel{}, nil)
				}
				instances[drv] = map[string]any{"driver": drv, "usageAccess": "allowed", "config": map[string]any{}}
			}
		}
		for _, drv := range enabledDrivers {
			managedDriverEnv[drv] = append(managedDriverEnv[drv], domain.ManagedProviderEnvVar{
				Name:  domain.EnvPersonalLoginDrivers,
				Value: csv,
			})
		}
	}
	if out.ManagedProjection != nil {
		if err := finalizeManagedProjection(req, out.ManagedProjection); err != nil {
			return Expanded{}, fmt.Errorf("build managed projection: %w", err)
		}
	} else {
		settings, err := json.MarshalIndent(map[string]any{"providerInstances": instances}, "", "  ")
		if err != nil {
			return Expanded{}, err
		}
		file := oginit.File{Path: T3SettingsPath, Content: string(settings) + "\n", Mode: 0o600, MergeJSON: true}
		if len(modelLists) > 0 {
			file.ModelLists = modelLists
		}
		out.Files = append(out.Files, file)
	}
	if hasGatewayProxyMCP(req.Capabilities) {
		protected[MCPGatewayAuthEnv] = true
	}
	if len(protected) > 0 {
		out.ProtectedEnvKeys = make(map[string]struct{}, len(protected))
		for k, on := range protected {
			if on {
				out.ProtectedEnvKeys[k] = struct{}{}
			}
		}
	}
	for _, s := range req.Secrets {
		switch {
		case s.EnvName == "":
		case protected[s.EnvName]:
			out.Warnings = append(out.Warnings, fmt.Sprintf("secret %s not injected as %s: the variable is managed by the platform model configuration", s.FileName, s.EnvName))
		case domain.ValidEnvNameAllowing(s.EnvName, domain.BindableT3EnvCandidates) != nil:
			out.Warnings = append(out.Warnings, fmt.Sprintf("secret %s not injected as %s: the environment variable is reserved by the platform", s.FileName, s.EnvName))
		case s.EnvName == codex.LaunchArgsEnv && codex.TokenSharingLaunchArgs(s.Value):
			out.Warnings = append(out.Warnings, fmt.Sprintf("secret %s not injected as %s: personal subscription launch arguments are not allowed", s.FileName, s.EnvName))
		default:
			out.Env[s.EnvName] = s.Value
		}
	}
	if len(req.Secrets) > 0 {
		out.Env["OPENGENT_SECRETS_DIR"] = oginit.SecretsDir
	}
	out.BaseEnv = maps.Clone(out.Env)
	if req.Capabilities != nil {
		out.LegacyUnsupportedMCPs = slices.Clone(req.Capabilities.LegacyUnsupportedMCPs)
		capabilities := authorizedCapabilities(req.Capabilities, out.ManagedProjection)
		var conflict bool
		plan, capKeys := capabilityPlan(capabilities, out.Env, protected, func(format string, args ...any) {
			out.Warnings = append(out.Warnings, fmt.Sprintf(format, args...))
			conflict = true
		})
		if out.ManagedProjection != nil {
			if conflict {
				return Expanded{}, errors.New("managed capability environment conflict")
			}
			plan.MCP = nil
		}
		plan.CodexProvider = out.Plan.CodexProvider
		out.Plan = plan
		out.CapEnvKeys = capKeys
	}
	var (
		effectiveT3Policy domain.EffectiveT3Policy
		hasEffectiveT3Pol bool
	)
	if len(bytes.TrimSpace(req.TenantT3Policy)) > 0 {
		parsed, perr := domain.ParseEffectiveT3Policy(req.TenantT3Policy)
		if perr != nil {
			return Expanded{}, fmt.Errorf("tenant t3 policy: %w", perr)
		}
		effectiveT3Policy = parsed
		hasEffectiveT3Pol = true
	}
	if req.ManagedPolicy {
		policyDrivers := enabledDrivers
		if req.EntryModelEnv {
			for _, drv := range allowedInstalledDrivers {
				if !slices.Contains(policyDrivers, drv) {
					policyDrivers = append(policyDrivers, drv)
				}
			}
		}
		if len(policyDrivers) == 0 && len(out.ACPAgents) == 0 && len(policyFallbackDrivers) > 0 {
			// external: Upstream T3 treats an omitted allowedDrivers field as allowing all built-in drivers, so emit an explicit empty list.
			policyDrivers = policyFallbackDrivers
		}
		org := ""
		if hasEffectiveT3Pol {
			org = effectiveT3Policy.Organization
		}
		policyInput := domain.ManagedPolicyInput{
			Organization:   org,
			EnabledDrivers: policyDrivers,
			HasACPAgents:   len(out.ACPAgents) > 0 || req.EntryModelEnv,
			DriverEnv:      managedDriverEnv,
		}
		managedOnly := req.Capabilities != nil && req.Capabilities.ManagedOnly
		applyPolicyDoc := func(input domain.ManagedPolicyInput, mcps []domain.ManagedPolicyMCP) (json.RawMessage, error) {
			doc := domain.BuildManagedPolicyDocument(input)
			if hasEffectiveT3Pol {
				doc = domain.ApplyEffectiveT3PolicyToDocument(doc, effectiveT3Policy, mcps, managedOnly)
			} else if managedOnly || len(mcps) > 0 {
				doc = domain.ApplyManagedPolicyMCPLocks(doc, mcps, managedOnly)
			}
			return domain.MarshalManagedPolicy(doc)
		}
		globalMCPs := func(base string, canonical bool) []domain.ManagedPolicyMCP {
			items := managedPolicyMCPsFromCapabilities(req.Capabilities, base, canonical)
			var legacyUnsupported []string
			if req.Capabilities != nil {
				legacyUnsupported = req.Capabilities.LegacyUnsupportedMCPs
			}
			blocked := make(map[string]bool, len(legacyUnsupported))
			for _, name := range legacyUnsupported {
				blocked[name] = true
			}
			if out.ManagedProjection == nil {
				return slices.DeleteFunc(items, func(item domain.ManagedPolicyMCP) bool { return item.Enabled && blocked[item.Name] })
			}
			global := make(map[string]bool, len(out.ManagedProjection.MCP.Rules))
			for _, rule := range out.ManagedProjection.MCP.Rules {
				global[rule.Name] = rule.Source == "t3"
			}
			return slices.DeleteFunc(items, func(item domain.ManagedPolicyMCP) bool {
				return !global[item.Name] || blocked[item.Name]
			})
		}
		managedMCPs := globalMCPs(req.ModelBaseURL, false)
		raw, err := applyPolicyDoc(policyInput, managedMCPs)
		if err != nil {
			return Expanded{}, fmt.Errorf("build managed policy: %w", err)
		}
		out.ManagedPolicy = raw
		if base := strings.TrimRight(strings.TrimSpace(req.ModelBaseURL), "/"); base != "" && base != domain.DefaultModelProxyBaseURL {
			canonicalMCPs := globalMCPs(domain.DefaultModelProxyBaseURL, true)
			canonicalRaw, cerr := applyPolicyDoc(domain.CanonicalPolicyInput(policyInput, base), canonicalMCPs)
			if cerr != nil {
				return Expanded{}, fmt.Errorf("build canonical managed policy: %w", cerr)
			}
			out.CanonicalManagedPolicyDigest = domain.ManagedPolicyDigest(canonicalRaw)
		} else {
			out.CanonicalManagedPolicyDigest = domain.ManagedPolicyDigest(raw)
		}
	}
	return out, nil
}

func rewriteGatewayMCPURL(rawURL, modelBaseURL string) string {
	base := strings.TrimRight(strings.TrimSpace(modelBaseURL), "/")
	if base == "" || base == domain.DefaultModelProxyBaseURL {
		return rawURL
	}
	prefix := domain.DefaultModelProxyBaseURL + "/mcp/"
	if strings.HasPrefix(rawURL, prefix) {
		return base + "/mcp/" + strings.TrimPrefix(rawURL, prefix)
	}
	return rawURL
}

func managedPolicyMCPsFromCapabilities(caps *Capabilities, modelBaseURL string, canonical bool) []domain.ManagedPolicyMCP {
	if caps == nil {
		return nil
	}
	if len(caps.PolicyMCPs) > 0 {
		out := make([]domain.ManagedPolicyMCP, len(caps.PolicyMCPs))
		for i, m := range caps.PolicyMCPs {
			m.Args = slices.Clone(m.Args)
			m.Env = slices.Clone(m.Env)
			m.Headers = slices.Clone(m.Headers)
			if m.Kind == "remote" && !canonical {
				m.URL = rewriteGatewayMCPURL(m.URL, modelBaseURL)
			}
			out[i] = m
		}
		return out
	}
	if len(caps.MCP) == 0 {
		return nil
	}
	out := make([]domain.ManagedPolicyMCP, 0, len(caps.MCP))
	for _, m := range caps.MCP {
		mcpURL := m.URL
		if m.Kind == "remote" && m.GatewayProxy {
			if canonical {
				mcpURL = domain.DefaultModelProxyBaseURL + "/mcp/" + m.ID
			} else {
				mcpURL = rewriteGatewayMCPURL(mcpURL, modelBaseURL)
			}
		}
		entry := domain.ManagedPolicyMCP{
			Name:      m.Name,
			Kind:      m.Kind,
			Command:   m.Command,
			Args:      slices.Clone(m.Args),
			URL:       mcpURL,
			Transport: m.Transport,
			Enabled:   true,
		}
		switch m.Kind {
		case "stdio":
			for _, v := range m.Env {
				val := v.Value
				if v.Secret {
					val = "${" + v.Name + "}"
				}
				entry.Env = append(entry.Env, domain.ManagedPolicyMCPVar{Name: v.Name, Value: val})
			}
		case "remote":
			if m.GatewayProxy {
				entry.Headers = []domain.ManagedPolicyMCPVar{{Name: "Authorization", Value: "${" + domain.MCPGatewayAuthEnv + "}"}}
			} else {
				for _, h := range m.Headers {
					val := h.Value
					if h.Secret {
						val = "${" + domain.MCPHeaderEnvKey(m.Name, h.Name) + "}"
					}
					entry.Headers = append(entry.Headers, domain.ManagedPolicyMCPVar{Name: h.Name, Value: val})
				}
			}
		}
		out = append(out, entry)
	}
	return out
}
