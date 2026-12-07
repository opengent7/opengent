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
	ErrInvalidModelKeySwitch      = errors.New("invalid model API key setting")
	ErrInvalidModelGatewaySetting = errors.New("invalid model gateway setting")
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
}

func DefaultModelGatewaySettings() ModelGatewaySettings {
	return ModelGatewaySettings{EffortRounding: EffortRoundUp}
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
	return s, nil
}

func (s ModelGatewaySettings) Validate() error {
	if s.EffortRounding != EffortRoundUp && s.EffortRounding != EffortRoundDown {
		return fmt.Errorf("%w: effort_rounding must be up or down", ErrInvalidModelGatewaySetting)
	}
	return nil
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
