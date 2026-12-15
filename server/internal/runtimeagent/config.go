package runtimeagent

import (
	"encoding/json"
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

const T3SettingsPath = ".t3/userdata/settings.json"

const T3EnvironmentIDPath = oginit.EnvironmentIDFilePath

const EnvEnvironmentLabel = "T3CODE_ENVIRONMENT_LABEL"

// EnvModelProxyURL pins the instance's loopback model proxy origin in process env so T3's
// providerPolicy.ts can reject rogue loopback ports under EntryModelEnv (plan §6.6 / Step 9).
const EnvModelProxyURL = "OPENGENT_MODEL_PROXY_URL"

func EnvironmentIDFile(environmentID string) oginit.File {
	return oginit.File{Path: T3EnvironmentIDPath, Content: environmentID + "\n", Mode: 0o600}
}

type Expanded struct {
	Env                  map[string]string
	Files                []oginit.File
	Plan                 capsync.Plan
	ManagedPolicy        json.RawMessage
	PersonalLoginDrivers []string
	Warnings             []string
	ACPAgents            []string
	BaseEnv              map[string]string
	CapEnvKeys           map[string]struct{}
}

// 按客户端协议选出的模型来源：Claude 用 anthropic，Codex 用 responses，OpenAI ACP 用 chat。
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

func acpProtocol(providerType string) string {
	if providerType == "anthropic" {
		return adapter.GatewayAnthropic
	}
	return adapter.GatewayChat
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

func protectAllGatewayModelEnv(protected map[string]bool) {
	for _, names := range [][]string{
		claudecode.EnvNames,
		codex.EnvNames,
		opencode.EnvNames,
		pi.EnvNames,
		{qwencode.EnvBaseURL, qwencode.EnvAPIKey, qwencode.EnvModel},
	} {
		for _, k := range names {
			protected[k] = true
		}
	}
}

func expandACPAgents(req ConfigRequest, sources modelSources, instances map[string]any, modelLists map[string][]string, protected map[string]bool, out *Expanded) {
	for _, a := range req.ACPAgents {
		p, ok := sources[acpProtocol(a.ModelProviderType)]
		if !ok {
			out.Warnings = append(out.Warnings, fmt.Sprintf("acp agent %s skipped: no %s model provider", a.Key, a.ModelProviderType))
			continue
		}
		var o adapter.ACPOutput
		switch a.Key {
		case qwencode.Key:
			o = qwencode.Configure(a, p)
		default:
			out.Warnings = append(out.Warnings, fmt.Sprintf("acp agent %s skipped: this runtime has no adapter for it", a.Key))
			continue
		}
		if _, dup := instances[o.InstanceID]; dup {
			out.Warnings = append(out.Warnings, fmt.Sprintf("acp agent %s skipped: duplicate provider instance %s", a.Key, o.InstanceID))
			continue
		}
		inst := maps.Clone(o.Instance)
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

// 每次整体替换 providerInstances；env 密钥最后注入且不可覆盖托管模型变量，直注保留成员自带 Key。
func Expand(req ConfigRequest) (Expanded, error) {
	out := Expanded{Env: maps.Clone(req.Env)}
	if out.Env == nil {
		out.Env = map[string]string{}
	}
	// OPENGENT_PERSONAL_LOGIN_DRIVERS 始终由控制面权威下发，严禁外部 env 或成员密钥注入伪造。
	// Runtime 侧宽松解析以向前兼容未来控制面新增驱动，同时始终丢弃未知项与 acpRegistry（D-131 H2）。
	delete(out.Env, domain.EnvPersonalLoginDrivers)
	personalLoginDrivers := domain.CanonicalPersonalLoginDriversLenient(req.PersonalLoginDrivers)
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
	if req.EntryModelEnv && req.ModelGatewayOnly {
		protectAllGatewayModelEnv(protected)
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
		inst := map[string]any{"driver": o.T3Driver}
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
			if !slices.Contains(policyFallbackDrivers, dp.Driver) {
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
				// 预先锚定回环网关地址，确保热发布 anthropic 协议时 ManagedPolicy 摘要不变（plan §6.6）。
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
				instances[drv] = map[string]any{"driver": drv, "config": map[string]any{}}
			}
		}
		for _, drv := range enabledDrivers {
			managedDriverEnv[drv] = append(managedDriverEnv[drv], domain.ManagedProviderEnvVar{
				Name:  domain.EnvPersonalLoginDrivers,
				Value: csv,
			})
		}
	}
	settings, err := json.MarshalIndent(map[string]any{"providerInstances": instances}, "", "  ")
	if err != nil {
		return Expanded{}, err
	}
	file := oginit.File{Path: T3SettingsPath, Content: string(settings) + "\n", Mode: 0o600, MergeJSON: true}
	if len(modelLists) > 0 {
		file.ModelLists = modelLists
	}
	out.Files = append(out.Files, file)
	if hasGatewayProxyMCP(req.Capabilities) {
		protected[MCPGatewayAuthEnv] = true
	}
	for _, s := range req.Secrets {
		switch {
		case s.EnvName == "":
		case protected[s.EnvName]:
			out.Warnings = append(out.Warnings, fmt.Sprintf("secret %s not injected as %s: the variable is managed by the platform model configuration", s.FileName, s.EnvName))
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
		plan, capKeys := capabilityPlan(req.Capabilities, out.Env, func(format string, args ...any) {
			out.Warnings = append(out.Warnings, fmt.Sprintf(format, args...))
		})
		plan.CodexProvider = out.Plan.CodexProvider
		out.Plan = plan
		out.CapEnvKeys = capKeys
	}
	if req.ManagedPolicy {
		policyDrivers := enabledDrivers
		if req.EntryModelEnv {
			// 条目级热生效模式下，将租户策略已放行且已安装的驱动纳入 AllowedDrivers，
			// 使后续热增删网关协议路由组无需更改只读 policy.json 即可生效（禁用驱动仍会改变摘要触发重启）。
			for _, drv := range allowedInstalledDrivers {
				if !slices.Contains(policyDrivers, drv) {
					policyDrivers = append(policyDrivers, drv)
				}
			}
		}
		if len(policyDrivers) == 0 && len(out.ACPAgents) == 0 && len(policyFallbackDrivers) > 0 {
			// 交集为空时禁止省略 allowedDrivers（否则 T3 会按 undefined 放开所有内置驱动，包括 Cursor/Kiro 等，违反 R8）；
			// 回退到租户策略启用的驱动列表保持 fail-closed，缺失的二进制由包装脚本 127 与 R8 拦截兜底（D-143）。
			policyDrivers = policyFallbackDrivers
		}
		doc := domain.BuildManagedPolicyDocument(domain.ManagedPolicyInput{
			EnabledDrivers: policyDrivers,
			HasACPAgents:   len(out.ACPAgents) > 0,
			DriverEnv:      managedDriverEnv,
		})
		raw, err := domain.MarshalManagedPolicy(doc)
		if err != nil {
			return Expanded{}, fmt.Errorf("build managed policy: %w", err)
		}
		out.ManagedPolicy = raw
	}
	return out, nil
}
