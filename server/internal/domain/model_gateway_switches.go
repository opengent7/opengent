package domain

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// 模型网关已确认默认做法的管理员开关（产品负责人 2026-10-24，D-084；待确认第 148、150、151、152、155 项）。默认值保持原行为，
// AGENTS.md §3.6 的安全红线、`/m/` 端点允许列表不做成开关。平台一级的设置在 platform_settings.model_gateway，租户一级的在
// 租户安全策略（ModelKeySwitches，内嵌在 SecurityPolicy），项目与连接的覆盖是独立列。

// 谁能签发模型 API Key（第 151 项）。
const (
	// ModelKeyIssuersAllMembers：任何项目成员都能在所在项目中签发（默认）。
	ModelKeyIssuersAllMembers = "all_members"
	// ModelKeyIssuersProjectAdmins：只有该项目的项目管理员（以及租户管理员）能签发与轮换；服务账号不受限制。
	ModelKeyIssuersProjectAdmins = "project_admins"
	// ModelKeyIssuersInherit：项目不覆盖，取租户策略（只用于项目设置）。
	ModelKeyIssuersInherit = "inherit"
)

// 推理强度的取舍方向（第 155 项）：上游模型家族不接受客户端的取值时换成最近的取值，距离相同时 up 取较高的（默认）、down 取较低的。
const (
	// EffortRoundUp 表示推理强度映射选择不低于请求的支持档位。
	EffortRoundUp = "up"
	// EffortRoundDown 表示推理强度映射选择不高于请求的支持档位。
	EffortRoundDown = "down"
	// EffortRoundInherit：连接不覆盖，取平台设置（只用于连接设置）。
	EffortRoundInherit = "inherit"
)

// MaxVirtualKeyMemberLimit 是租户策略 model_virtual_key_member_limit 可以设置的最大值。
const MaxVirtualKeyMemberLimit = 1000

// 开关的校验错误。
var (
	// ErrInvalidModelKeySwitch 表示模型 API Key 下发开关配置不合法。
	ErrInvalidModelKeySwitch = errors.New("invalid model API key setting")
	// ErrInvalidModelGatewaySetting 表示模型网关全局设置不合法。
	ErrInvalidModelGatewaySetting = errors.New("invalid model gateway setting")
)

// ModelKeySwitches 是租户安全策略中模型 API Key（虚拟 Key）的可选行为。零值表示默认值（旧版本保存的策略没有这些键）。
type ModelKeySwitches struct {
	// ModelVirtualKeyIssuers 是租户默认的签发人范围：all_members（默认）或 project_admins；项目可以覆盖。
	ModelVirtualKeyIssuers string `json:"model_virtual_key_issuers"`
	// ModelVirtualKeyMemberLimit 是每个成员在租户内同时有效的 Key 数上限（1–1000，默认 20）。
	ModelVirtualKeyMemberLimit int `json:"model_virtual_key_member_limit"`
	// ModelVirtualKeyProjectAdminsLoosen 允许项目管理员在租户策略为 project_admins 时把本项目放宽为 all_members（第 157 项，默认
	// false：放宽需要租户管理员）。
	ModelVirtualKeyProjectAdminsLoosen bool `json:"model_virtual_key_project_admins_loosen"`
}

// DefaultModelKeySwitches 是未设置时的取值：与开关出现之前的行为相同。
func DefaultModelKeySwitches() ModelKeySwitches {
	return ModelKeySwitches{ModelVirtualKeyIssuers: ModelKeyIssuersAllMembers, ModelVirtualKeyMemberLimit: MaxVirtualKeysPerMember}
}

// lenient 规范化已保存的取值，读取时不报错（滚动升级或回退后较新版本写入的值也要能读取）：缺少的键取默认值；不认识的签发人
// 范围取更严的 project_admins（不因为看不懂而放宽）；超出范围的上限取默认值。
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

// Validate 校验 API 输入（零值表示默认值）。
func (m ModelKeySwitches) Validate() error {
	if m.ModelVirtualKeyIssuers != "" && m.ModelVirtualKeyIssuers != ModelKeyIssuersAllMembers && m.ModelVirtualKeyIssuers != ModelKeyIssuersProjectAdmins {
		return fmt.Errorf("%w: model_virtual_key_issuers must be all_members or project_admins", ErrInvalidModelKeySwitch)
	}
	if m.ModelVirtualKeyMemberLimit != 0 && (m.ModelVirtualKeyMemberLimit < 1 || m.ModelVirtualKeyMemberLimit > MaxVirtualKeyMemberLimit) {
		return fmt.Errorf("%w: model_virtual_key_member_limit must be between 1 and %d", ErrInvalidModelKeySwitch, MaxVirtualKeyMemberLimit)
	}
	return nil
}

// ModelKeySwitchField 返回校验错误对应的字段名（INVALID_ARGUMENT 的 details.field）。
func ModelKeySwitchField(err error) string {
	if errors.Is(err, ErrInvalidModelKeySwitch) && strings.Contains(err.Error(), "member_limit") {
		return "model_virtual_key_member_limit"
	}
	return "model_virtual_key_issuers"
}

// ValidProjectModelKeyIssuers 判定项目覆盖的取值。
func ValidProjectModelKeyIssuers(v string) bool {
	return v == ModelKeyIssuersInherit || v == ModelKeyIssuersAllMembers || v == ModelKeyIssuersProjectAdmins
}

// EffectiveModelKeyIssuers 是项目实际的签发人范围：项目覆盖优先，inherit（或不认识的取值按 project_admins 处理）时取租户策略。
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

// ModelKeyIssuer 是签发方在项目中的身份。
type ModelKeyIssuer struct {
	ProjectRole    string // project_admin / project_member
	TenantAdmin    bool
	ServiceAccount bool
}

// CanIssueModelKey 判定签发方能否在签发人范围为 issuers 的项目中签发或轮换 Key：all_members 时任何项目成员都可以；
// project_admins 时只有项目管理员与租户管理员可以。服务账号（由管理员创建、要求 write scope，D-066）不受此限制。
func CanIssueModelKey(issuers string, who ModelKeyIssuer) bool {
	if issuers != ModelKeyIssuersProjectAdmins || who.ServiceAccount || who.TenantAdmin {
		return true
	}
	return who.ProjectRole == "project_admin"
}

// CanLoosenModelKeyIssuers 判定把项目的签发人范围设为 all_members 是否被允许（第 151、157 项）：租户管理员总是可以；租户策略
// 不是 project_admins 时与租户策略相同、不算放宽；租户策略为 project_admins 时只有开启了 model_virtual_key_project_admins_loosen
// 的租户里的项目管理员可以。调用方已校验调用者能修改该项目（项目管理员或租户管理员）。
func CanLoosenModelKeyIssuers(policy ModelKeySwitches, tenantAdmin bool) bool {
	return tenantAdmin || policy.lenient().ModelVirtualKeyIssuers != ModelKeyIssuersProjectAdmins || policy.ModelVirtualKeyProjectAdminsLoosen
}

// continuation 请求的模型名与绑定的路由组不同时的处理（第 191 项）。
const (
	// ContinuationModelMismatchReject：拒绝（INVALID_ARGUMENT，默认）。
	ContinuationModelMismatchReject = "reject"
	// ContinuationModelMismatchIgnore：忽略请求中的模型名，按绑定的路由组、发布版本与成员继续。
	ContinuationModelMismatchIgnore = "ignore"
)

// ErrInvalidContinuationSwitch 是 continuation 开关的校验错误。
var ErrInvalidContinuationSwitch = errors.New("invalid model continuation setting")

// ModelContinuationSwitches 是租户安全策略中模型网关有状态 continuation 的可选行为（D-085 之后的第 191 项）。零值表示默认值。
type ModelContinuationSwitches struct {
	// ContinuationModelMismatch 是 reject（默认）或 ignore。
	ContinuationModelMismatch string `json:"continuation_model_mismatch"`
}

// DefaultModelContinuationSwitches 是未设置时的取值：与开关出现之前的行为相同。
func DefaultModelContinuationSwitches() ModelContinuationSwitches {
	return ModelContinuationSwitches{ContinuationModelMismatch: ContinuationModelMismatchReject}
}

// lenient 规范化已保存的取值：缺少或不认识的取值取更严的 reject。
func (m ModelContinuationSwitches) lenient() ModelContinuationSwitches {
	if m.ContinuationModelMismatch != ContinuationModelMismatchIgnore {
		m.ContinuationModelMismatch = ContinuationModelMismatchReject
	}
	return m
}

// Validate 校验 API 输入（空值表示默认值）。
func (m ModelContinuationSwitches) Validate() error {
	switch m.ContinuationModelMismatch {
	case "", ContinuationModelMismatchReject, ContinuationModelMismatchIgnore:
		return nil
	}
	return fmt.Errorf("%w: continuation_model_mismatch must be reject or ignore", ErrInvalidContinuationSwitch)
}

// IgnoreContinuationModelMismatch 报告 continuation 是否忽略请求中与绑定不同的模型名。
func (m ModelContinuationSwitches) IgnoreContinuationModelMismatch() bool {
	return m.lenient().ContinuationModelMismatch == ContinuationModelMismatchIgnore
}

// SingleUpstreamAccountPlugin 报告插件的外部连接能否开启“模型在后端只有一个上游账户”的确认（第 195 项）：New API 与 Sub2API 把
// store 与 previous_response_id 原样转给上游，后端只有一个上游账户时 continuation 一定回到保存回复的账户。CLIProxyAPI 把 Responses
// 转成 Chat Completions（丢弃 previous_response_id，回复 ID 是 chat completion ID），即使只有一个上游账户也不能继续，不提供；自有
// 内核本身就登记绑定。
func SingleUpstreamAccountPlugin(pluginKey string) bool {
	return pluginKey == GatewayPluginNewAPI || pluginKey == GatewayPluginSub2API
}

// ModelGatewaySettings 是模型网关的平台设置（platform_settings.model_gateway，超级管理员）。
type ModelGatewaySettings struct {
	// NewTenantAllowModelVirtualKeys 是新建租户时安全策略 allow_model_virtual_keys 的初值（第 148 项，默认 false）；
	// 只在创建租户时写入，不改变已有租户。
	NewTenantAllowModelVirtualKeys bool `json:"new_tenant_allow_model_virtual_keys"`
	// PersonalTokensManageModelKeys 允许个人 API Token 签发、轮换与吊销模型 API Key（第 150 项，默认 false）。
	PersonalTokensManageModelKeys bool `json:"personal_tokens_manage_model_keys"`
	// AuditVirtualKeyRequests 为每个经虚拟 Key 鉴权成功的推理请求写一条审计（第 152 项，默认 false）；参数不含令牌、哈希与正文。
	AuditVirtualKeyRequests bool `json:"audit_virtual_key_requests"`
	// EffortRounding 是推理强度的默认取舍方向（第 155 项）：up（默认）或 down；连接可以覆盖。
	EffortRounding string `json:"effort_rounding"`
}

// DefaultModelGatewaySettings 是未设置时的取值：与开关出现之前的行为相同。
func DefaultModelGatewaySettings() ModelGatewaySettings {
	return ModelGatewaySettings{EffortRounding: EffortRoundUp}
}

// ParseModelGatewaySettings 读取已保存的设置：忽略未知键，缺少的键取默认值，不认识的取舍方向取默认值 up；空输入为默认值。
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

// Validate 校验 API 输入。
func (s ModelGatewaySettings) Validate() error {
	if s.EffortRounding != EffortRoundUp && s.EffortRounding != EffortRoundDown {
		return fmt.Errorf("%w: effort_rounding must be up or down", ErrInvalidModelGatewaySetting)
	}
	return nil
}

// JSON 返回存储用的 JSON。
func (s ModelGatewaySettings) JSON() []byte {
	raw, _ := json.Marshal(s) // 只含基本类型字段，不会失败
	return raw
}

// ValidConnectionEffortRounding 判定连接覆盖的取值。
func ValidConnectionEffortRounding(v string) bool {
	return v == EffortRoundInherit || v == EffortRoundUp || v == EffortRoundDown
}

// EffectiveEffortRounding 是连接实际的取舍方向：连接覆盖优先，inherit（或不认识的取值）时取平台设置。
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
