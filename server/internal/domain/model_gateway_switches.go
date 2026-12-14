package domain

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

const (
	ModelKeyIssuersAllMembers    = "all_members"
	ModelKeyIssuersProjectAdmins = "project_admins"
	ModelKeyIssuersInherit       = "inherit"
)

const (
	EffortRoundUp      = "up"
	EffortRoundDown    = "down"
	EffortRoundInherit = "inherit"
)

const MaxVirtualKeyMemberLimit = 1000

var (
	ErrInvalidModelKeySwitch       = errors.New("invalid model API key setting")
	ErrInvalidModelGatewaySetting  = errors.New("invalid model gateway setting")
	ErrModelGatewayD129PlatformOff = errors.New("model gateway D-129 capability is disabled at platform level")
)

const (
	MinBodyCaptureMaxBytes      = 1024
	DefaultBodyCaptureMaxBytes  = 16384
	MaxBodyCaptureMaxBytes      = 65536
	MinBodyCaptureRetentionDays = 1
	DefaultBodyCaptureRetention = 7
	MaxBodyCaptureRetentionDays = 30
)

type ModelKeySwitches struct {
	ModelVirtualKeyIssuers             string `json:"model_virtual_key_issuers"`
	ModelVirtualKeyMemberLimit         int    `json:"model_virtual_key_member_limit"`
	ModelVirtualKeyProjectAdminsLoosen bool   `json:"model_virtual_key_project_admins_loosen"`
}

func DefaultModelKeySwitches() ModelKeySwitches {
	return ModelKeySwitches{ModelVirtualKeyIssuers: ModelKeyIssuersAllMembers, ModelVirtualKeyMemberLimit: MaxVirtualKeysPerMember}
}

// 滚动升级宽松读取：未知签发人范围按更严的 project_admins 处理（fail closed），不因未知值放宽。
func (m ModelKeySwitches) lenient() ModelKeySwitches {
	switch m.ModelVirtualKeyIssuers {
	case "":
		m.ModelVirtualKeyIssuers = ModelKeyIssuersAllMembers
	case ModelKeyIssuersAllMembers, ModelKeyIssuersProjectAdmins:
	default:
		m.ModelVirtualKeyIssuers = ModelKeyIssuersProjectAdmins
	}
	if m.ModelVirtualKeyMemberLimit < 1 || m.ModelVirtualKeyMemberLimit > MaxVirtualKeyMemberLimit {
		m.ModelVirtualKeyMemberLimit = MaxVirtualKeysPerMember
	}
	return m
}

func (m ModelKeySwitches) Validate() error {
	if m.ModelVirtualKeyIssuers != "" && m.ModelVirtualKeyIssuers != ModelKeyIssuersAllMembers && m.ModelVirtualKeyIssuers != ModelKeyIssuersProjectAdmins {
		return fmt.Errorf("%w: model_virtual_key_issuers must be all_members or project_admins", ErrInvalidModelKeySwitch)
	}
	if m.ModelVirtualKeyMemberLimit != 0 && (m.ModelVirtualKeyMemberLimit < 1 || m.ModelVirtualKeyMemberLimit > MaxVirtualKeyMemberLimit) {
		return fmt.Errorf("%w: model_virtual_key_member_limit must be between 1 and %d", ErrInvalidModelKeySwitch, MaxVirtualKeyMemberLimit)
	}
	return nil
}

func ModelKeySwitchField(err error) string {
	if errors.Is(err, ErrInvalidModelKeySwitch) && strings.Contains(err.Error(), "member_limit") {
		return "model_virtual_key_member_limit"
	}
	return "model_virtual_key_issuers"
}

func ValidProjectModelKeyIssuers(v string) bool {
	return v == ModelKeyIssuersInherit || v == ModelKeyIssuersAllMembers || v == ModelKeyIssuersProjectAdmins
}

func EffectiveModelKeyIssuers(tenant, project string) string {
	switch project {
	case ModelKeyIssuersAllMembers, ModelKeyIssuersProjectAdmins:
		return project
	case ModelKeyIssuersInherit, "":
		return ModelKeySwitches{ModelVirtualKeyIssuers: tenant}.lenient().ModelVirtualKeyIssuers
	default:
		return ModelKeyIssuersProjectAdmins
	}
}

type ModelKeyIssuer struct {
	ProjectRole    string
	TenantAdmin    bool
	ServiceAccount bool
}

// 服务账号不受 project_admins 限制。
func CanIssueModelKey(issuers string, who ModelKeyIssuer) bool {
	if issuers != ModelKeyIssuersProjectAdmins || who.ServiceAccount || who.TenantAdmin {
		return true
	}
	return who.ProjectRole == "project_admin"
}

// 调用方须已校验项目修改权限。
func CanLoosenModelKeyIssuers(policy ModelKeySwitches, tenantAdmin bool) bool {
	return tenantAdmin || policy.lenient().ModelVirtualKeyIssuers != ModelKeyIssuersProjectAdmins || policy.ModelVirtualKeyProjectAdminsLoosen
}

const (
	ContinuationModelMismatchReject = "reject"
	ContinuationModelMismatchIgnore = "ignore"
)

var ErrInvalidContinuationSwitch = errors.New("invalid model continuation setting")

type ModelContinuationSwitches struct {
	ContinuationModelMismatch string `json:"continuation_model_mismatch"`
}

func DefaultModelContinuationSwitches() ModelContinuationSwitches {
	return ModelContinuationSwitches{ContinuationModelMismatch: ContinuationModelMismatchReject}
}

// 滚动升级宽松读取：未知取值按更严的 reject 处理（fail closed）。
func (m ModelContinuationSwitches) lenient() ModelContinuationSwitches {
	if m.ContinuationModelMismatch != ContinuationModelMismatchIgnore {
		m.ContinuationModelMismatch = ContinuationModelMismatchReject
	}
	return m
}

func (m ModelContinuationSwitches) Validate() error {
	switch m.ContinuationModelMismatch {
	case "", ContinuationModelMismatchReject, ContinuationModelMismatchIgnore:
		return nil
	}
	return fmt.Errorf("%w: continuation_model_mismatch must be reject or ignore", ErrInvalidContinuationSwitch)
}

func (m ModelContinuationSwitches) IgnoreContinuationModelMismatch() bool {
	return m.lenient().ContinuationModelMismatch == ContinuationModelMismatchIgnore
}

// CLIProxyAPI 会将 Responses 转为 Chat 并丢弃 previous_response_id，故仅 New API/Sub2API 支持。
func SingleUpstreamAccountPlugin(pluginKey string) bool {
	return pluginKey == GatewayPluginNewAPI || pluginKey == GatewayPluginSub2API
}

type ModelGatewaySettings struct {
	NewTenantAllowModelVirtualKeys bool `json:"new_tenant_allow_model_virtual_keys"`
	PersonalTokensManageModelKeys  bool `json:"personal_tokens_manage_model_keys"`
	// 虚拟 Key 鉴权成功时记审计，严禁含令牌、哈希或正文。
	AuditVirtualKeyRequests bool   `json:"audit_virtual_key_requests"`
	EffortRounding          string `json:"effort_rounding"`

	// D-129 / D-134 平台级总闸门（全部默认 false，保守基线）。
	AllowBodyCapture                      bool     `json:"allow_body_capture"`
	AllowOTLPBodyExport                   bool     `json:"allow_otlp_body_export"`
	AllowPIIAuditRecords                  bool     `json:"allow_pii_audit_records"`
	AllowUpstreamErrorEcho                bool     `json:"allow_upstream_error_echo"`
	AllowPolicySystemPrompt               bool     `json:"allow_policy_system_prompt"`
	AllowPolicyRegex                      bool     `json:"allow_policy_regex"`
	AllowProviderPlugins                  bool     `json:"allow_provider_plugins"`
	AllowSubscriptionProviders            bool     `json:"allow_subscription_providers"`
	AllowTenantSubscriptionPluginApproval bool     `json:"allow_tenant_subscription_plugin_approval"`
	ProviderPluginAllowedSpecs            []string `json:"provider_plugin_allowed_specs,omitempty"`
	BodyCaptureMaxBytes                   int      `json:"body_capture_max_bytes"`
	BodyCaptureRetentionDays              int      `json:"body_capture_retention_days"`
	// 内部留存策略代次（每次对应总闸门由开转关清库时单调递增），用于拒绝跨关闸窗口的在途流式请求回写历史正文（D-142）。
	BodyCaptureEpoch       int64 `json:"body_capture_epoch,omitempty"`
	PIIAuditEpoch          int64 `json:"pii_audit_epoch,omitempty"`
	UpstreamErrorEchoEpoch int64 `json:"upstream_error_echo_epoch,omitempty"`
}

func DefaultModelGatewaySettings() ModelGatewaySettings {
	return ModelGatewaySettings{
		EffortRounding:             EffortRoundUp,
		ProviderPluginAllowedSpecs: []string{},
		BodyCaptureMaxBytes:        DefaultBodyCaptureMaxBytes,
		BodyCaptureRetentionDays:   DefaultBodyCaptureRetention,
	}
}

func ParseModelGatewaySettings(raw []byte) (ModelGatewaySettings, error) {
	s := DefaultModelGatewaySettings()
	if len(bytes.TrimSpace(raw)) == 0 {
		return s, nil
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		return DefaultModelGatewaySettings(), fmt.Errorf("parse model gateway settings: %w", err)
	}
	if s.EffortRounding != EffortRoundUp && s.EffortRounding != EffortRoundDown {
		s.EffortRounding = EffortRoundUp
	}
	if s.BodyCaptureMaxBytes < MinBodyCaptureMaxBytes || s.BodyCaptureMaxBytes > MaxBodyCaptureMaxBytes {
		s.BodyCaptureMaxBytes = DefaultBodyCaptureMaxBytes
	}
	if s.BodyCaptureRetentionDays < MinBodyCaptureRetentionDays || s.BodyCaptureRetentionDays > MaxBodyCaptureRetentionDays {
		s.BodyCaptureRetentionDays = DefaultBodyCaptureRetention
	}
	if norm, err := NormalizeProviderPluginAllowedSpecs(s.ProviderPluginAllowedSpecs); err == nil {
		s.ProviderPluginAllowedSpecs = norm
	} else {
		s.ProviderPluginAllowedSpecs = []string{}
	}
	return s, nil
}

func (s ModelGatewaySettings) EffectiveBodyCaptureMaxBytes() int {
	if s.BodyCaptureMaxBytes < MinBodyCaptureMaxBytes || s.BodyCaptureMaxBytes > MaxBodyCaptureMaxBytes {
		return DefaultBodyCaptureMaxBytes
	}
	return s.BodyCaptureMaxBytes
}

func (s ModelGatewaySettings) EffectiveBodyCaptureRetentionDays() int {
	if s.BodyCaptureRetentionDays < MinBodyCaptureRetentionDays || s.BodyCaptureRetentionDays > MaxBodyCaptureRetentionDays {
		return DefaultBodyCaptureRetention
	}
	return s.BodyCaptureRetentionDays
}

func (s ModelGatewaySettings) Validate() error {
	if s.EffortRounding != EffortRoundUp && s.EffortRounding != EffortRoundDown {
		return fmt.Errorf("%w: effort_rounding must be up or down", ErrInvalidModelGatewaySetting)
	}
	if s.BodyCaptureMaxBytes != 0 && (s.BodyCaptureMaxBytes < MinBodyCaptureMaxBytes || s.BodyCaptureMaxBytes > MaxBodyCaptureMaxBytes) {
		return fmt.Errorf("%w: body_capture_max_bytes must be between %d and %d", ErrInvalidModelGatewaySetting, MinBodyCaptureMaxBytes, MaxBodyCaptureMaxBytes)
	}
	if s.BodyCaptureRetentionDays != 0 && (s.BodyCaptureRetentionDays < MinBodyCaptureRetentionDays || s.BodyCaptureRetentionDays > MaxBodyCaptureRetentionDays) {
		return fmt.Errorf("%w: body_capture_retention_days must be between %d and %d", ErrInvalidModelGatewaySetting, MinBodyCaptureRetentionDays, MaxBodyCaptureRetentionDays)
	}
	if _, err := NormalizeProviderPluginAllowedSpecs(s.ProviderPluginAllowedSpecs); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidModelGatewaySetting, err)
	}
	return nil
}

// ModelGatewayD129Switches 租户级 D-129 模型网关治理开关（默认全 false，必须与平台总闸门双层开启才生效）。
type ModelGatewayD129Switches struct {
	ModelGatewayBodyCapture           bool                         `json:"model_gateway_body_capture"`
	EvalBodyCapture                   bool                         `json:"eval_body_capture"`
	ModelGatewayPIIAuditRecords       bool                         `json:"model_gateway_pii_audit_records"`
	ModelGatewayUpstreamErrorEcho     bool                         `json:"model_gateway_upstream_error_echo"`
	ModelGatewayPolicySystemPrompt    bool                         `json:"model_gateway_policy_system_prompt"`
	ModelGatewayPolicyRegex           bool                         `json:"model_gateway_policy_regex"`
	ModelGatewayProviderPlugins       bool                         `json:"model_gateway_provider_plugins"`
	ModelGatewaySubscriptionProviders bool                         `json:"model_gateway_subscription_providers"`
	SubscriptionPluginApprovals       []SubscriptionPluginApproval `json:"subscription_plugin_approvals,omitempty"`
	// 内部留存策略代次（每次租户开关由开转关清库时单调递增，D-142 / D-144）。
	ModelGatewayBodyCaptureEpoch       int64 `json:"model_gateway_body_capture_epoch,omitempty"`
	EvalBodyCaptureEpoch               int64 `json:"eval_body_capture_epoch,omitempty"`
	ModelGatewayPIIAuditEpoch          int64 `json:"model_gateway_pii_audit_epoch,omitempty"`
	ModelGatewayUpstreamErrorEchoEpoch int64 `json:"model_gateway_upstream_error_echo_epoch,omitempty"`
}

// EffectiveModelGatewayD129 运行时双层合取结果（platform && tenant）。
type EffectiveModelGatewayD129 struct {
	BodyCapture                    bool
	EvalBodyCapture                bool
	PIIAuditRecords                bool
	UpstreamErrorEcho              bool
	PolicySystemPrompt             bool
	PolicyRegex                    bool
	ProviderPlugins                bool
	SubscriptionProviders          bool
	BodyCaptureMaxBytes            int
	BodyCaptureRetentionDays       int
	PlatformBodyCaptureEpoch       int64
	TenantBodyCaptureEpoch         int64
	TenantEvalBodyCaptureEpoch     int64
	PlatformPIIAuditEpoch          int64
	TenantPIIAuditEpoch            int64
	PlatformUpstreamErrorEchoEpoch int64
	TenantUpstreamErrorEchoEpoch   int64
}

func ComputeEffectiveModelGatewayD129(platform ModelGatewaySettings, tenant ModelGatewayD129Switches) EffectiveModelGatewayD129 {
	return EffectiveModelGatewayD129{
		BodyCapture:                    platform.AllowBodyCapture && tenant.ModelGatewayBodyCapture,
		EvalBodyCapture:                platform.AllowBodyCapture && tenant.EvalBodyCapture,
		PIIAuditRecords:                platform.AllowPIIAuditRecords && tenant.ModelGatewayPIIAuditRecords,
		UpstreamErrorEcho:              platform.AllowUpstreamErrorEcho && tenant.ModelGatewayUpstreamErrorEcho,
		PolicySystemPrompt:             platform.AllowPolicySystemPrompt && tenant.ModelGatewayPolicySystemPrompt,
		PolicyRegex:                    platform.AllowPolicyRegex && tenant.ModelGatewayPolicyRegex,
		ProviderPlugins:                platform.AllowProviderPlugins && tenant.ModelGatewayProviderPlugins,
		SubscriptionProviders:          platform.AllowSubscriptionProviders && tenant.ModelGatewaySubscriptionProviders,
		BodyCaptureMaxBytes:            platform.EffectiveBodyCaptureMaxBytes(),
		BodyCaptureRetentionDays:       platform.EffectiveBodyCaptureRetentionDays(),
		PlatformBodyCaptureEpoch:       platform.BodyCaptureEpoch,
		TenantBodyCaptureEpoch:         tenant.ModelGatewayBodyCaptureEpoch,
		TenantEvalBodyCaptureEpoch:     tenant.EvalBodyCaptureEpoch,
		PlatformPIIAuditEpoch:          platform.PIIAuditEpoch,
		TenantPIIAuditEpoch:            tenant.ModelGatewayPIIAuditEpoch,
		PlatformUpstreamErrorEchoEpoch: platform.UpstreamErrorEchoEpoch,
		TenantUpstreamErrorEchoEpoch:   tenant.ModelGatewayUpstreamErrorEchoEpoch,
	}
}

// EffectiveEvalBodyCapture evaluates the D-144 3-level AND gate independently of model_gateway_body_capture:
// platform.allow_body_capture && tenant.eval_body_capture && eval_suite.capture_enabled.
func EffectiveEvalBodyCapture(platform ModelGatewaySettings, tenant ModelGatewayD129Switches, suiteCaptureEnabled bool) bool {
	return platform.AllowBodyCapture && tenant.EvalBodyCapture && suiteCaptureEnabled
}

// ValidateTenantModelGatewayD129AgainstPlatform 校验租户拟启用的 D-129 开关是否已获平台总闸门放开。
func ValidateTenantModelGatewayD129AgainstPlatform(platform ModelGatewaySettings, prev, next ModelGatewayD129Switches) (string, error) {
	checks := []struct {
		field    string
		platform bool
		prevVal  bool
		nextVal  bool
	}{
		{"model_gateway_body_capture", platform.AllowBodyCapture, prev.ModelGatewayBodyCapture, next.ModelGatewayBodyCapture},
		{"eval_body_capture", platform.AllowBodyCapture, prev.EvalBodyCapture, next.EvalBodyCapture},
		{"model_gateway_pii_audit_records", platform.AllowPIIAuditRecords, prev.ModelGatewayPIIAuditRecords, next.ModelGatewayPIIAuditRecords},
		{"model_gateway_upstream_error_echo", platform.AllowUpstreamErrorEcho, prev.ModelGatewayUpstreamErrorEcho, next.ModelGatewayUpstreamErrorEcho},
		{"model_gateway_policy_system_prompt", platform.AllowPolicySystemPrompt, prev.ModelGatewayPolicySystemPrompt, next.ModelGatewayPolicySystemPrompt},
		{"model_gateway_policy_regex", platform.AllowPolicyRegex, prev.ModelGatewayPolicyRegex, next.ModelGatewayPolicyRegex},
		{"model_gateway_provider_plugins", platform.AllowProviderPlugins, prev.ModelGatewayProviderPlugins, next.ModelGatewayProviderPlugins},
		{"model_gateway_subscription_providers", platform.AllowSubscriptionProviders, prev.ModelGatewaySubscriptionProviders, next.ModelGatewaySubscriptionProviders},
	}
	for _, c := range checks {
		if c.nextVal && !c.platform && !c.prevVal {
			return c.field, fmt.Errorf("%w: %s requires platform switch enabled", ErrModelGatewayD129PlatformOff, c.field)
		}
	}
	return "", nil
}

func (s ModelGatewaySettings) JSON() []byte {
	raw, _ := json.Marshal(s)
	return raw
}

func ValidConnectionEffortRounding(v string) bool {
	return v == EffortRoundInherit || v == EffortRoundUp || v == EffortRoundDown
}

func EffectiveEffortRounding(platform, connection string) string {
	switch connection {
	case EffortRoundUp, EffortRoundDown:
		return connection
	}
	if platform == EffortRoundDown {
		return EffortRoundDown
	}
	return EffortRoundUp
}
