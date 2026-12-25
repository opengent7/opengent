package domain

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"
)

const (
	T3RuntimeModeApprovalRequired = "approval-required"
	T3RuntimeModeAutoAcceptEdits  = "auto-accept-edits"
	T3RuntimeModeAuto             = "auto"
	T3RuntimeModeFullAccess       = "full-access"

	T3PolicyInherit = "inherit"

	T3PolicyClientDesktop      = "desktop"
	T3PolicyClientLocalBrowser = "local-browser"
	T3PolicyClientRemote       = "remote"

	T3PolicyToggleInherit  = "inherit"
	T3PolicyToggleEnabled  = "enabled"
	T3PolicyToggleDisabled = "disabled"

	DefaultModelProxyBaseURL = "http://127.0.0.1:7447"
)

var (
	AllowedT3SettingKeys = []string{
		"defaultRuntimeMode",
		"defaultThreadEnvMode",
		"pullRequestMergeMethod",
		"removeAgentCreditsOnMerge",
		"newWorktreesStartFromOrigin",
		"worktreeSubmodules",
		"branchNamingMode",
		"branchNamePrefix",
		"responseStreamingMode",
		"promptSuggestionsEnabled",
		"reviewGuidesEnabled",
		"workflowsEnabled",
		"threadGroupsEnabled",
	}

	canonicalT3ClientOrder = []string{
		T3PolicyClientDesktop,
		T3PolicyClientLocalBrowser,
		T3PolicyClientRemote,
	}

	t3RuntimeModeRanks = map[string]int{
		T3RuntimeModeApprovalRequired: 0,
		T3RuntimeModeAutoAcceptEdits:  1,
		T3RuntimeModeAuto:             2,
		T3RuntimeModeFullAccess:       3,
	}

	t3MCPServerNamePattern  = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,47}$`)
	t3ReservedMCPServerName = map[string]bool{
		"t3-code":        true,
		"t3-code-direct": true,
	}
)

var (
	ErrInvalidT3Policy                     = errors.New("invalid T3 policy")
	ErrInvalidT3PolicyOrganization         = errors.New("organization must be 1-128 printable characters")
	ErrInvalidT3PolicySupportURL           = errors.New("support_url must be a valid https URL")
	ErrInvalidT3RuntimeMode                = errors.New("unsupported max_runtime_mode")
	ErrInvalidT3PolicyClients              = errors.New("allowed_clients must contain valid client kinds")
	ErrInvalidT3PolicyToggle               = errors.New("policy toggle must be inherit, enabled, or disabled")
	ErrInvalidT3ManagedSettingKey          = errors.New("managed_settings contains a non-whitelisted key")
	ErrInvalidT3ManagedSettingValue        = errors.New("managed_settings contains an invalid value")
	ErrT3PolicyExceedsPlatformCeiling      = errors.New("tenant T3 policy cannot relax platform ceiling")
	ErrT3PolicyCannotUnlockPlatformSetting = errors.New("tenant T3 policy cannot unlock or modify a platform-locked setting")
)

type T3ManagedSettingRule struct {
	Value  any  `json:"value"`
	Locked bool `json:"locked"`
}

type PlatformT3Policy struct {
	Organization                string                          `json:"organization"`
	SupportURL                  string                          `json:"support_url"`
	MaxRuntimeModeCeiling       string                          `json:"max_runtime_mode_ceiling"`
	AllowedClients              []string                        `json:"allowed_clients"`
	AllowWebhookTasks           bool                            `json:"allow_webhook_tasks"`
	AllowPreviewTunnel          bool                            `json:"allow_preview_tunnel"`
	AllowWorktreeLayoutCommands bool                            `json:"allow_worktree_layout_commands"`
	AllowLinkedEnvironments     bool                            `json:"allow_linked_environments"`
	ManagedSettings             map[string]T3ManagedSettingRule `json:"managed_settings"`
}

type TenantT3Policy struct {
	Organization                string                          `json:"organization"`
	SupportURL                  string                          `json:"support_url"`
	MaxRuntimeMode              string                          `json:"max_runtime_mode"`
	AllowedClients              []string                        `json:"allowed_clients"`
	AllowWebhookTasks           string                          `json:"allow_webhook_tasks"`
	AllowPreviewTunnel          string                          `json:"allow_preview_tunnel"`
	AllowWorktreeLayoutCommands string                          `json:"allow_worktree_layout_commands"`
	AllowLinkedEnvironments     string                          `json:"allow_linked_environments"`
	ManagedSettings             map[string]T3ManagedSettingRule `json:"managed_settings"`
}

type EffectiveT3Policy struct {
	Organization           string                          `json:"organization"`
	SupportURL             string                          `json:"support_url,omitempty"`
	MaxRuntimeMode         string                          `json:"max_runtime_mode"`
	Clients                []string                        `json:"clients"`
	WebhookTasks           bool                            `json:"webhook_tasks"`
	PreviewTunnel          bool                            `json:"preview_tunnel"`
	WorktreeLayoutCommands bool                            `json:"worktree_layout_commands"`
	LinkedEnvironments     bool                            `json:"linked_environments"`
	Runnable               bool                            `json:"runnable"`
	Conflicts              []T3PolicyConflict              `json:"conflicts,omitempty"`
	ManagedSettings        map[string]T3ManagedSettingRule `json:"managed_settings,omitempty"`
}

type T3PolicyConflict struct {
	Field  string `json:"field"`
	Reason string `json:"reason"`
	Key    string `json:"key,omitempty"`
}

type ManagedPolicyMCPVar struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type ManagedPolicyMCP struct {
	Name      string                `json:"name"`
	Kind      string                `json:"kind"`
	Command   string                `json:"command,omitempty"`
	Args      []string              `json:"args,omitempty"`
	Env       []ManagedPolicyMCPVar `json:"env,omitempty"`
	URL       string                `json:"url,omitempty"`
	Transport string                `json:"transport,omitempty"`
	Headers   []ManagedPolicyMCPVar `json:"headers,omitempty"`
	Enabled   bool                  `json:"enabled"`
}

func AllowedT3SettingKeysSlice() []string {
	return slices.Clone(AllowedT3SettingKeys)
}

func IsAllowedT3SettingKey(key string) bool {
	return slices.Contains(AllowedT3SettingKeys, key)
}

func DefaultPlatformT3Policy() PlatformT3Policy {
	return PlatformT3Policy{
		Organization:                DefaultManagedPolicyOrganization,
		SupportURL:                  "",
		MaxRuntimeModeCeiling:       T3RuntimeModeFullAccess,
		AllowedClients:              slices.Clone(canonicalT3ClientOrder),
		AllowWebhookTasks:           false,
		AllowPreviewTunnel:          true,
		AllowWorktreeLayoutCommands: true,
		AllowLinkedEnvironments:     false,
		ManagedSettings:             map[string]T3ManagedSettingRule{},
	}
}

func DefaultTenantT3Policy() TenantT3Policy {
	return TenantT3Policy{
		Organization:                "",
		SupportURL:                  "",
		MaxRuntimeMode:              T3PolicyInherit,
		AllowedClients:              []string{},
		AllowWebhookTasks:           T3PolicyToggleInherit,
		AllowPreviewTunnel:          T3PolicyToggleInherit,
		AllowWorktreeLayoutCommands: T3PolicyToggleInherit,
		AllowLinkedEnvironments:     T3PolicyToggleInherit,
		ManagedSettings:             map[string]T3ManagedSettingRule{},
	}
}

func ParsePlatformT3Policy(raw []byte) (PlatformT3Policy, error) {
	policy, _, err := ParseStoredPlatformT3Policy(raw)
	return policy, err
}

func ParseStoredPlatformT3Policy(raw []byte) (policy PlatformT3Policy, legacyURL string, err error) {
	p := DefaultPlatformT3Policy()
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("{}")) || bytes.Equal(trimmed, []byte("null")) {
		return p, "", nil
	}
	if err := json.Unmarshal(trimmed, &p); err != nil {
		return DefaultPlatformT3Policy(), "", fmt.Errorf("%w: parse platform policy: %w", ErrInvalidT3Policy, err)
	}
	if p.ManagedSettings == nil {
		p.ManagedSettings = map[string]T3ManagedSettingRule{}
	}
	if strings.TrimSpace(p.Organization) == "" {
		p.Organization = DefaultManagedPolicyOrganization
	}
	if strings.TrimSpace(p.MaxRuntimeModeCeiling) == "" {
		p.MaxRuntimeModeCeiling = T3RuntimeModeFullAccess
	}
	policy, err = p.NormalizeAndValidate()
	if errors.Is(err, ErrInvalidT3PolicySupportURL) && legacyPlatformSupportURL(p.SupportURL) {
		legacyURL, p.SupportURL = p.SupportURL, ""
		policy, err = p.NormalizeAndValidate()
	}
	if err != nil {
		return DefaultPlatformT3Policy(), "", err
	}
	return policy, legacyURL, nil
}

func legacyPlatformSupportURL(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) > 512 || controlCharPattern.MatchString(raw) {
		return false
	}
	u, err := url.Parse(trimmed)
	return err == nil && u.Scheme == "https" && u.Host != "" && u.User == nil
}

func ParseTenantT3Policy(raw []byte) (TenantT3Policy, error) {
	t := DefaultTenantT3Policy()
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("{}")) || bytes.Equal(trimmed, []byte("null")) {
		return t, nil
	}
	if err := json.Unmarshal(trimmed, &t); err != nil {
		return DefaultTenantT3Policy(), fmt.Errorf("%w: parse tenant policy: %w", ErrInvalidT3Policy, err)
	}
	if t.ManagedSettings == nil {
		t.ManagedSettings = map[string]T3ManagedSettingRule{}
	}
	if t.AllowedClients == nil {
		t.AllowedClients = []string{}
	}
	if strings.TrimSpace(t.MaxRuntimeMode) == "" {
		t.MaxRuntimeMode = T3PolicyInherit
	}
	if strings.TrimSpace(t.AllowWebhookTasks) == "" {
		t.AllowWebhookTasks = T3PolicyToggleInherit
	}
	if strings.TrimSpace(t.AllowPreviewTunnel) == "" {
		t.AllowPreviewTunnel = T3PolicyToggleInherit
	}
	if strings.TrimSpace(t.AllowWorktreeLayoutCommands) == "" {
		t.AllowWorktreeLayoutCommands = T3PolicyToggleInherit
	}
	if strings.TrimSpace(t.AllowLinkedEnvironments) == "" {
		t.AllowLinkedEnvironments = T3PolicyToggleInherit
	}
	return t, nil
}

func ParseEffectiveT3Policy(raw []byte) (EffectiveT3Policy, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return EffectiveT3Policy{}, fmt.Errorf("%w: empty effective T3 policy", ErrInvalidT3Policy)
	}
	var eff EffectiveT3Policy
	if err := json.Unmarshal(trimmed, &eff); err != nil {
		return EffectiveT3Policy{}, fmt.Errorf("%w: parse effective T3 policy: %w", ErrInvalidT3Policy, err)
	}
	return eff.NormalizeAndValidate()
}

func (p PlatformT3Policy) NormalizeAndValidate() (PlatformT3Policy, error) {
	out := p
	out.Organization = strings.TrimSpace(out.Organization)
	if out.Organization == "" || utf8.RuneCountInString(out.Organization) > 128 || controlCharPattern.MatchString(out.Organization) {
		return PlatformT3Policy{}, ErrInvalidT3PolicyOrganization
	}
	out.SupportURL = trimSupportURL(out.SupportURL)
	if out.SupportURL != "" {
		if err := validateHTTPSPolicyURL(out.SupportURL); err != nil {
			return PlatformT3Policy{}, fmt.Errorf("%w: %v", ErrInvalidT3PolicySupportURL, err)
		}
	}
	out.MaxRuntimeModeCeiling = strings.TrimSpace(out.MaxRuntimeModeCeiling)
	if _, ok := t3RuntimeModeRanks[out.MaxRuntimeModeCeiling]; !ok {
		return PlatformT3Policy{}, fmt.Errorf("%w: %q", ErrInvalidT3RuntimeMode, out.MaxRuntimeModeCeiling)
	}
	clients, err := normalizeT3Clients(out.AllowedClients, false)
	if err != nil {
		return PlatformT3Policy{}, err
	}
	out.AllowedClients = clients
	settings, err := normalizeT3ManagedSettings(out.ManagedSettings, out.MaxRuntimeModeCeiling)
	if err != nil {
		return PlatformT3Policy{}, err
	}
	out.ManagedSettings = settings
	return out, nil
}

func (p PlatformT3Policy) Equal(other PlatformT3Policy) bool {
	return p.Organization == other.Organization &&
		p.SupportURL == other.SupportURL &&
		p.MaxRuntimeModeCeiling == other.MaxRuntimeModeCeiling &&
		slices.Equal(p.AllowedClients, other.AllowedClients) &&
		p.AllowWebhookTasks == other.AllowWebhookTasks &&
		p.AllowPreviewTunnel == other.AllowPreviewTunnel &&
		p.AllowWorktreeLayoutCommands == other.AllowWorktreeLayoutCommands &&
		p.AllowLinkedEnvironments == other.AllowLinkedEnvironments &&
		equalT3ManagedSettings(p.ManagedSettings, other.ManagedSettings)
}

func (p PlatformT3Policy) JSON() ([]byte, error) {
	norm, err := p.NormalizeAndValidate()
	if err != nil {
		return nil, err
	}
	return json.Marshal(norm)
}

func (t TenantT3Policy) NormalizeAndValidate(platform PlatformT3Policy) (TenantT3Policy, error) {
	plat, err := platform.NormalizeAndValidate()
	if err != nil {
		return TenantT3Policy{}, err
	}
	out := t
	out.Organization = strings.TrimSpace(out.Organization)
	if out.Organization != "" {
		if utf8.RuneCountInString(out.Organization) > 128 || controlCharPattern.MatchString(out.Organization) {
			return TenantT3Policy{}, ErrInvalidT3PolicyOrganization
		}
	}
	out.SupportURL = trimSupportURL(out.SupportURL)
	if out.SupportURL != "" {
		if err := validateHTTPSPolicyURL(out.SupportURL); err != nil {
			return TenantT3Policy{}, fmt.Errorf("%w: %v", ErrInvalidT3PolicySupportURL, err)
		}
	}
	out.MaxRuntimeMode = strings.TrimSpace(out.MaxRuntimeMode)
	if out.MaxRuntimeMode == "" {
		out.MaxRuntimeMode = T3PolicyInherit
	}
	effMaxMode := plat.MaxRuntimeModeCeiling
	if out.MaxRuntimeMode != T3PolicyInherit {
		rank, ok := t3RuntimeModeRanks[out.MaxRuntimeMode]
		if !ok {
			return TenantT3Policy{}, fmt.Errorf("%w: %q", ErrInvalidT3RuntimeMode, out.MaxRuntimeMode)
		}
		if rank > t3RuntimeModeRanks[plat.MaxRuntimeModeCeiling] {
			return TenantT3Policy{}, fmt.Errorf("%w: max_runtime_mode %q exceeds platform ceiling %q",
				ErrT3PolicyExceedsPlatformCeiling, out.MaxRuntimeMode, plat.MaxRuntimeModeCeiling)
		}
		effMaxMode = out.MaxRuntimeMode
	}
	clients, err := normalizeT3Clients(out.AllowedClients, true)
	if err != nil {
		return TenantT3Policy{}, err
	}
	for _, c := range clients {
		if !slices.Contains(plat.AllowedClients, c) {
			return TenantT3Policy{}, fmt.Errorf("%w: client %q is not allowed by platform policy",
				ErrT3PolicyExceedsPlatformCeiling, c)
		}
	}
	out.AllowedClients = clients

	if out.AllowWebhookTasks, err = validateTenantToggle("allow_webhook_tasks", out.AllowWebhookTasks, plat.AllowWebhookTasks); err != nil {
		return TenantT3Policy{}, err
	}
	if out.AllowPreviewTunnel, err = validateTenantToggle("allow_preview_tunnel", out.AllowPreviewTunnel, plat.AllowPreviewTunnel); err != nil {
		return TenantT3Policy{}, err
	}
	if out.AllowWorktreeLayoutCommands, err = validateTenantToggle("allow_worktree_layout_commands", out.AllowWorktreeLayoutCommands, plat.AllowWorktreeLayoutCommands); err != nil {
		return TenantT3Policy{}, err
	}
	if out.AllowLinkedEnvironments, err = validateTenantToggle("allow_linked_environments", out.AllowLinkedEnvironments, plat.AllowLinkedEnvironments); err != nil {
		return TenantT3Policy{}, err
	}

	settings, err := normalizeT3ManagedSettings(out.ManagedSettings, effMaxMode)
	if err != nil {
		return TenantT3Policy{}, err
	}
	for k, tRule := range settings {
		if pRule, ok := plat.ManagedSettings[k]; ok && pRule.Locked {
			if !tRule.Locked || !t3SettingValueEqual(tRule.Value, pRule.Value) {
				return TenantT3Policy{}, fmt.Errorf("%w: %q", ErrT3PolicyCannotUnlockPlatformSetting, k)
			}
		}
	}
	out.ManagedSettings = settings
	return out, nil
}

func (t TenantT3Policy) Equal(other TenantT3Policy) bool {
	return t.Organization == other.Organization &&
		t.SupportURL == other.SupportURL &&
		t.MaxRuntimeMode == other.MaxRuntimeMode &&
		slices.Equal(t.AllowedClients, other.AllowedClients) &&
		t.AllowWebhookTasks == other.AllowWebhookTasks &&
		t.AllowPreviewTunnel == other.AllowPreviewTunnel &&
		t.AllowWorktreeLayoutCommands == other.AllowWorktreeLayoutCommands &&
		t.AllowLinkedEnvironments == other.AllowLinkedEnvironments &&
		equalT3ManagedSettings(t.ManagedSettings, other.ManagedSettings)
}

func (t TenantT3Policy) JSON() ([]byte, error) {
	if t.AllowedClients == nil {
		t.AllowedClients = []string{}
	}
	if t.ManagedSettings == nil {
		t.ManagedSettings = map[string]T3ManagedSettingRule{}
	}
	return json.Marshal(t)
}

func ResolveEffectiveT3Policy(platform PlatformT3Policy, tenant TenantT3Policy) EffectiveT3Policy {
	plat, err := platform.NormalizeAndValidate()
	platformValid := err == nil
	if err != nil {
		plat = DefaultPlatformT3Policy()
	}
	org := strings.TrimSpace(tenant.Organization)
	if org == "" || utf8.RuneCountInString(org) > 128 || controlCharPattern.MatchString(org) {
		org = plat.Organization
	}
	supportURL := trimSupportURL(tenant.SupportURL)
	if supportURL == "" || validateHTTPSPolicyURL(supportURL) != nil {
		supportURL = plat.SupportURL
	}
	maxMode := plat.MaxRuntimeModeCeiling
	if tRank, ok := t3RuntimeModeRanks[strings.TrimSpace(tenant.MaxRuntimeMode)]; ok {
		if tRank < t3RuntimeModeRanks[maxMode] {
			maxMode = strings.TrimSpace(tenant.MaxRuntimeMode)
		}
	}
	var clients []string
	var conflicts []T3PolicyConflict
	if !platformValid {
		conflicts = append(conflicts, T3PolicyConflict{Field: "platform_policy", Reason: "invalid_platform_policy"})
	}
	if len(tenant.AllowedClients) == 0 {
		clients = slices.Clone(plat.AllowedClients)
	} else {
		for _, c := range plat.AllowedClients {
			if slices.Contains(tenant.AllowedClients, c) {
				clients = append(clients, c)
			}
		}
		if len(clients) == 0 {
			conflicts = append(conflicts, T3PolicyConflict{Field: "allowed_clients", Reason: "empty_intersection"})
		}
	}
	if !slices.Contains(clients, T3PolicyClientLocalBrowser) {
		conflicts = append(conflicts, T3PolicyConflict{Field: "allowed_clients", Reason: "local_browser_required"})
	}
	if rank, ok := t3RuntimeModeRanks[strings.TrimSpace(tenant.MaxRuntimeMode)]; ok && rank > t3RuntimeModeRanks[plat.MaxRuntimeModeCeiling] {
		conflicts = append(conflicts, T3PolicyConflict{Field: "max_runtime_mode", Reason: "platform_ceiling"})
	} else if raw := strings.TrimSpace(tenant.MaxRuntimeMode); raw != "" && raw != T3PolicyInherit {
		if _, ok := t3RuntimeModeRanks[raw]; !ok {
			conflicts = append(conflicts, T3PolicyConflict{Field: "max_runtime_mode", Reason: "invalid_value"})
		}
	}
	for _, client := range tenant.AllowedClients {
		if !slices.Contains(canonicalT3ClientOrder, client) {
			conflicts = append(conflicts, T3PolicyConflict{Field: "allowed_clients", Reason: "invalid_value", Key: client})
		} else if len(tenant.AllowedClients) > 0 && !slices.Contains(plat.AllowedClients, client) {
			conflicts = append(conflicts, T3PolicyConflict{Field: "allowed_clients", Reason: "platform_restricted", Key: client})
		}
	}
	for _, toggle := range []struct {
		field string
		value string
		cap   bool
	}{{"allow_webhook_tasks", tenant.AllowWebhookTasks, plat.AllowWebhookTasks}, {"allow_preview_tunnel", tenant.AllowPreviewTunnel, plat.AllowPreviewTunnel}, {"allow_worktree_layout_commands", tenant.AllowWorktreeLayoutCommands, plat.AllowWorktreeLayoutCommands}, {"allow_linked_environments", tenant.AllowLinkedEnvironments, plat.AllowLinkedEnvironments}} {
		if strings.TrimSpace(toggle.value) == T3PolicyToggleEnabled && !toggle.cap {
			conflicts = append(conflicts, T3PolicyConflict{Field: toggle.field, Reason: "platform_disabled"})
		} else if v := strings.TrimSpace(toggle.value); v != "" && v != T3PolicyToggleInherit && v != T3PolicyToggleEnabled && v != T3PolicyToggleDisabled {
			conflicts = append(conflicts, T3PolicyConflict{Field: toggle.field, Reason: "invalid_value"})
		}
	}
	for key, tRule := range tenant.ManagedSettings {
		if !IsAllowedT3SettingKey(key) {
			conflicts = append(conflicts, T3PolicyConflict{Field: "managed_settings", Reason: "invalid_key", Key: key})
		} else if _, ok := normalizeT3SettingValue(key, tRule.Value); !ok {
			conflicts = append(conflicts, T3PolicyConflict{Field: "managed_settings", Reason: "invalid_value", Key: key})
		}
	}
	for key, pRule := range plat.ManagedSettings {
		if tRule, ok := tenant.ManagedSettings[key]; ok && pRule.Locked && (!tRule.Locked || !t3SettingValueEqual(tRule.Value, pRule.Value)) {
			conflicts = append(conflicts, T3PolicyConflict{Field: "managed_settings", Reason: "platform_locked", Key: key})
		}
	}
	sort.Slice(conflicts, func(i, j int) bool {
		if conflicts[i].Field != conflicts[j].Field {
			return conflicts[i].Field < conflicts[j].Field
		}
		if conflicts[i].Key != conflicts[j].Key {
			return conflicts[i].Key < conflicts[j].Key
		}
		return conflicts[i].Reason < conflicts[j].Reason
	})
	settings := make(map[string]T3ManagedSettingRule, len(plat.ManagedSettings)+len(tenant.ManagedSettings))
	for k, pRule := range plat.ManagedSettings {
		if !IsAllowedT3SettingKey(k) {
			continue
		}
		if normVal, ok := normalizeT3SettingValue(k, pRule.Value); ok {
			settings[k] = T3ManagedSettingRule{Value: normVal, Locked: pRule.Locked}
		}
	}
	for k, tRule := range tenant.ManagedSettings {
		if !IsAllowedT3SettingKey(k) {
			continue
		}
		if pRule, ok := plat.ManagedSettings[k]; ok && pRule.Locked {
			continue
		}
		if normVal, ok := normalizeT3SettingValue(k, tRule.Value); ok {
			settings[k] = T3ManagedSettingRule{Value: normVal, Locked: tRule.Locked}
		}
	}
	if dm, ok := settings["defaultRuntimeMode"]; ok {
		if s, ok := dm.Value.(string); ok {
			if r, valid := t3RuntimeModeRanks[s]; valid && r > t3RuntimeModeRanks[maxMode] {
				dm.Value = maxMode
				settings["defaultRuntimeMode"] = dm
			}
		}
	}
	return EffectiveT3Policy{
		Organization:           org,
		SupportURL:             supportURL,
		MaxRuntimeMode:         maxMode,
		Clients:                clients,
		WebhookTasks:           resolveEffectiveToggle(plat.AllowWebhookTasks, tenant.AllowWebhookTasks),
		PreviewTunnel:          resolveEffectiveToggle(plat.AllowPreviewTunnel, tenant.AllowPreviewTunnel),
		WorktreeLayoutCommands: resolveEffectiveToggle(plat.AllowWorktreeLayoutCommands, tenant.AllowWorktreeLayoutCommands),
		LinkedEnvironments:     resolveEffectiveToggle(plat.AllowLinkedEnvironments, tenant.AllowLinkedEnvironments),
		Runnable:               platformValid && slices.Contains(clients, T3PolicyClientLocalBrowser),
		Conflicts:              conflicts,
		ManagedSettings:        settings,
	}
}

func (e EffectiveT3Policy) NormalizeAndValidate() (EffectiveT3Policy, error) {
	out := e
	out.Organization = strings.TrimSpace(out.Organization)
	if out.Organization == "" || utf8.RuneCountInString(out.Organization) > 128 || controlCharPattern.MatchString(out.Organization) {
		return EffectiveT3Policy{}, ErrInvalidT3PolicyOrganization
	}
	out.SupportURL = trimSupportURL(out.SupportURL)
	if out.SupportURL != "" {
		if err := validateHTTPSPolicyURL(out.SupportURL); err != nil {
			return EffectiveT3Policy{}, fmt.Errorf("%w: %v", ErrInvalidT3PolicySupportURL, err)
		}
	}
	out.MaxRuntimeMode = strings.TrimSpace(out.MaxRuntimeMode)
	if _, ok := t3RuntimeModeRanks[out.MaxRuntimeMode]; !ok {
		return EffectiveT3Policy{}, fmt.Errorf("%w: %q", ErrInvalidT3RuntimeMode, out.MaxRuntimeMode)
	}
	clients, err := normalizeT3Clients(out.Clients, false)
	if err != nil {
		return EffectiveT3Policy{}, err
	}
	out.Clients = clients
	settings, err := normalizeT3ManagedSettings(out.ManagedSettings, out.MaxRuntimeMode)
	if err != nil {
		return EffectiveT3Policy{}, err
	}
	out.ManagedSettings = settings
	return out, nil
}

func (e EffectiveT3Policy) Equal(other EffectiveT3Policy) bool {
	return e.Organization == other.Organization &&
		e.SupportURL == other.SupportURL &&
		e.MaxRuntimeMode == other.MaxRuntimeMode &&
		slices.Equal(e.Clients, other.Clients) &&
		e.WebhookTasks == other.WebhookTasks &&
		e.PreviewTunnel == other.PreviewTunnel &&
		e.WorktreeLayoutCommands == other.WorktreeLayoutCommands &&
		e.LinkedEnvironments == other.LinkedEnvironments &&
		equalT3ManagedSettings(e.ManagedSettings, other.ManagedSettings)
}

func ApplyManagedPolicyMCPLocks(doc ManagedPolicyDocument, managedMCPs []ManagedPolicyMCP, managedOnly bool) ManagedPolicyDocument {
	if !managedOnly && len(managedMCPs) == 0 {
		return doc
	}
	out := cloneManagedPolicyDocument(doc)
	if out.Settings == nil {
		out.Settings = map[string]ManagedPolicySetting{}
	}
	applyMCPLocksToSettings(out.Settings, managedMCPs, managedOnly)
	return out
}

func ApplyEffectiveT3PolicyToDocument(
	doc ManagedPolicyDocument,
	effective EffectiveT3Policy,
	managedMCPs []ManagedPolicyMCP,
	managedOnly bool,
) ManagedPolicyDocument {
	out := cloneManagedPolicyDocument(doc)
	out.SchemaVersion = ManagedPolicySchemaVersion
	if org := strings.TrimSpace(effective.Organization); org != "" {
		out.Organization = org
	} else if strings.TrimSpace(out.Organization) == "" {
		out.Organization = DefaultManagedPolicyOrganization
	}
	out.SupportURL = trimSupportURL(effective.SupportURL)

	if out.Limits == nil {
		out.Limits = &ManagedPolicyLimits{}
	}
	if _, ok := t3RuntimeModeRanks[effective.MaxRuntimeMode]; ok {
		out.Limits.MaxRuntimeMode = effective.MaxRuntimeMode
	}
	if clients, err := normalizeT3Clients(effective.Clients, false); err == nil && len(clients) > 0 {
		out.Limits.Clients = clients
	}
	webhookTasks := effective.WebhookTasks
	previewTunnel := effective.PreviewTunnel
	worktreeLayout := effective.WorktreeLayoutCommands
	linkedEnvs := effective.LinkedEnvironments
	out.Limits.WebhookTasks = &webhookTasks
	out.Limits.PreviewTunnel = &previewTunnel
	out.Limits.WorktreeLayoutCommands = &worktreeLayout
	out.Limits.LinkedEnvironments = &linkedEnvs

	if out.Settings == nil {
		out.Settings = map[string]ManagedPolicySetting{}
	}
	for _, key := range AllowedT3SettingKeys {
		rule, ok := effective.ManagedSettings[key]
		if !ok {
			continue
		}
		normVal, valid := normalizeT3SettingValue(key, rule.Value)
		if !valid {
			continue
		}
		if key == "defaultRuntimeMode" && out.Limits.MaxRuntimeMode != "" {
			if s, ok := normVal.(string); ok {
				if t3RuntimeModeRanks[s] > t3RuntimeModeRanks[out.Limits.MaxRuntimeMode] {
					normVal = out.Limits.MaxRuntimeMode
				}
			}
		}
		out.Settings[key] = ManagedPolicySetting{Value: normVal, Locked: rule.Locked}
	}

	applyMCPLocksToSettings(out.Settings, managedMCPs, managedOnly)
	return out
}

func cloneManagedPolicyDocument(doc ManagedPolicyDocument) ManagedPolicyDocument {
	out := doc
	if doc.Settings != nil {
		out.Settings = maps.Clone(doc.Settings)
	}
	if doc.Limits != nil {
		lim := *doc.Limits
		lim.Clients = slices.Clone(lim.Clients)
		if lim.Providers != nil {
			prov := *lim.Providers
			prov.AllowedDrivers = slices.Clone(prov.AllowedDrivers)
			if prov.Instances != nil {
				prov.Instances = maps.Clone(prov.Instances)
			}
			lim.Providers = &prov
		}
		if lim.Updates != nil {
			upd := *lim.Updates
			lim.Updates = &upd
		}
		out.Limits = &lim
	}
	return out
}

func applyMCPLocksToSettings(settings map[string]ManagedPolicySetting, managedMCPs []ManagedPolicyMCP, managedOnly bool) {
	sorted := make([]ManagedPolicyMCP, 0, len(managedMCPs))
	seen := make(map[string]bool, len(managedMCPs))
	for _, m := range managedMCPs {
		name := strings.TrimSpace(m.Name)
		if !ValidT3MCPServerName(name) || seen[name] {
			continue
		}
		if _, ok := buildT3MCPTransport(m); !ok {
			continue
		}
		m.Name = name
		seen[name] = true
		sorted = append(sorted, m)
	}
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })

	if managedOnly {
		servers := make(map[string]any, len(sorted))
		for _, m := range sorted {
			transport, ok := buildT3MCPTransport(m)
			if !ok {
				continue
			}
			servers[m.Name] = map[string]any{
				"enabled":   m.Enabled,
				"transport": transport,
			}
		}
		settings["mcpServers"] = ManagedPolicySetting{Value: servers, Locked: true}
		return
	}

	for _, m := range sorted {
		transport, ok := buildT3MCPTransport(m)
		if !ok {
			continue
		}
		if !m.Enabled {
			settings["mcpServers."+m.Name] = ManagedPolicySetting{
				Value: map[string]any{
					"enabled":   false,
					"transport": transport,
				},
				Locked: true,
			}
			continue
		}
		settings["mcpServers."+m.Name+".transport"] = ManagedPolicySetting{
			Value:  transport,
			Locked: true,
		}
	}
}

func ValidT3MCPServerName(name string) bool {
	return t3MCPServerNamePattern.MatchString(name) && !t3ReservedMCPServerName[name]
}

func BuildT3MCPTransport(m ManagedPolicyMCP) (map[string]any, bool) {
	switch m.Kind {
	case "stdio":
		cmd := strings.TrimSpace(m.Command)
		if cmd == "" || controlCharPattern.MatchString(cmd) {
			return nil, false
		}
		args := make([]string, len(m.Args))
		copy(args, m.Args)
		return map[string]any{
			"type":    "stdio",
			"command": cmd,
			"args":    args,
			"env":     buildT3MCPVariables(m.Env),
		}, true
	case "remote":
		if m.Transport != "streamable_http" && m.Transport != "http" {
			return nil, false
		}
		rawURL := strings.TrimSpace(m.URL)
		if rawURL == "" || controlCharPattern.MatchString(m.URL) {
			return nil, false
		}
		return map[string]any{
			"type":    "http",
			"url":     rawURL,
			"headers": buildT3MCPVariables(m.Headers),
		}, true
	default:
		return nil, false
	}
}

func buildT3MCPTransport(m ManagedPolicyMCP) (map[string]any, bool) {
	return BuildT3MCPTransport(m)
}

func buildT3MCPVariables(vars []ManagedPolicyMCPVar) []map[string]any {
	if len(vars) == 0 {
		return []map[string]any{}
	}
	cp := make([]ManagedPolicyMCPVar, 0, len(vars))
	seen := make(map[string]bool, len(vars))
	for _, v := range vars {
		name := strings.TrimSpace(v.Name)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		cp = append(cp, ManagedPolicyMCPVar{Name: name, Value: v.Value})
	}
	sort.Slice(cp, func(i, j int) bool { return cp[i].Name < cp[j].Name })
	out := make([]map[string]any, 0, len(cp))
	for _, v := range cp {
		out = append(out, map[string]any{
			"name":      v.Name,
			"value":     v.Value,
			"sensitive": false,
		})
	}
	return out
}

func normalizeT3Clients(clients []string, allowEmpty bool) ([]string, error) {
	if len(clients) == 0 {
		if allowEmpty {
			return []string{}, nil
		}
		return nil, fmt.Errorf("%w: must be non-empty", ErrInvalidT3PolicyClients)
	}
	seen := make(map[string]bool, len(clients))
	for _, raw := range clients {
		c := strings.TrimSpace(raw)
		if !slices.Contains(canonicalT3ClientOrder, c) {
			return nil, fmt.Errorf("%w: %q", ErrInvalidT3PolicyClients, raw)
		}
		seen[c] = true
	}
	out := make([]string, 0, len(seen))
	for _, c := range canonicalT3ClientOrder {
		if seen[c] {
			out = append(out, c)
		}
	}
	return out, nil
}

func validateTenantToggle(field, raw string, platformAllowed bool) (string, error) {
	v := strings.TrimSpace(raw)
	if v == "" {
		v = T3PolicyToggleInherit
	}
	switch v {
	case T3PolicyToggleInherit, T3PolicyToggleDisabled:
		return v, nil
	case T3PolicyToggleEnabled:
		if !platformAllowed {
			return "", fmt.Errorf("%w: %s cannot be enabled when disabled by platform policy", ErrT3PolicyExceedsPlatformCeiling, field)
		}
		return v, nil
	default:
		return "", fmt.Errorf("%w: %s=%q", ErrInvalidT3PolicyToggle, field, raw)
	}
}

func resolveEffectiveToggle(platformAllowed bool, tenantToggle string) bool {
	if !platformAllowed {
		return false
	}
	return strings.TrimSpace(tenantToggle) != T3PolicyToggleDisabled
}

func normalizeT3ManagedSettings(in map[string]T3ManagedSettingRule, maxRuntimeMode string) (map[string]T3ManagedSettingRule, error) {
	out := make(map[string]T3ManagedSettingRule, len(in))
	for k, rule := range in {
		if !IsAllowedT3SettingKey(k) {
			return nil, fmt.Errorf("%w: %q", ErrInvalidT3ManagedSettingKey, k)
		}
		normVal, ok := normalizeT3SettingValue(k, rule.Value)
		if !ok {
			return nil, fmt.Errorf("%w: %q", ErrInvalidT3ManagedSettingValue, k)
		}
		if k == "defaultRuntimeMode" && maxRuntimeMode != "" {
			if s, ok := normVal.(string); ok && t3RuntimeModeRanks[s] > t3RuntimeModeRanks[maxRuntimeMode] {
				return nil, fmt.Errorf("%w: defaultRuntimeMode %q exceeds maxRuntimeMode %q",
					ErrT3PolicyExceedsPlatformCeiling, s, maxRuntimeMode)
			}
		}
		out[k] = T3ManagedSettingRule{Value: normVal, Locked: rule.Locked}
	}
	return out, nil
}

func normalizeT3SettingValue(key string, val any) (any, bool) {
	switch key {
	case "defaultRuntimeMode":
		s, ok := val.(string)
		if !ok {
			return nil, false
		}
		_, valid := t3RuntimeModeRanks[s]
		return s, valid
	case "defaultThreadEnvMode":
		s, ok := val.(string)
		if !ok || (s != "local" && s != "worktree") {
			return nil, false
		}
		return s, true
	case "pullRequestMergeMethod":
		if val == nil {
			return nil, true
		}
		s, ok := val.(string)
		if !ok {
			return nil, false
		}
		switch s {
		case "merge", "squash", "rebase", "fast-forward":
			return s, true
		default:
			return nil, false
		}
	case "worktreeSubmodules":
		if val == nil {
			return nil, true
		}
		s, ok := val.(string)
		if !ok {
			return nil, false
		}
		switch s {
		case "recursive", "top-level", "none":
			return s, true
		default:
			return nil, false
		}
	case "branchNamingMode":
		s, ok := val.(string)
		if !ok {
			return nil, false
		}
		switch s {
		case "static", "semantic", "custom":
			return s, true
		default:
			return nil, false
		}
	case "branchNamePrefix":
		s, ok := val.(string)
		if !ok || controlCharPattern.MatchString(s) {
			return nil, false
		}
		trimmed := strings.TrimSpace(s)
		if utf8.RuneCountInString(trimmed) > 128 {
			return nil, false
		}
		return trimmed, true
	case "responseStreamingMode":
		s, ok := val.(string)
		if !ok || (s != "turn" && s != "paragraph") {
			return nil, false
		}
		return s, true
	case "removeAgentCreditsOnMerge",
		"newWorktreesStartFromOrigin",
		"promptSuggestionsEnabled",
		"reviewGuidesEnabled",
		"workflowsEnabled",
		"threadGroupsEnabled":
		b, ok := val.(bool)
		return b, ok
	default:
		return nil, false
	}
}

func t3SettingValueEqual(a, b any) bool {
	return reflect.DeepEqual(a, b)
}

func equalT3ManagedSettings(a, b map[string]T3ManagedSettingRule) bool {
	if len(a) != len(b) {
		return false
	}
	for k, va := range a {
		vb, ok := b[k]
		if !ok || va.Locked != vb.Locked || !t3SettingValueEqual(va.Value, vb.Value) {
			return false
		}
	}
	return true
}
