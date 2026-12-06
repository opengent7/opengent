// Package errs 定义对外错误码与统一错误格式（AGENTS.md §3.3）。
//
// 领域与服务层返回 *Error 或包装了 *Error 的错误；HTTP 层只在一个位置把错误
// 映射为状态码与响应体。前端与 SDK 以 Code 判断错误，不解析 Message。
package errs

import (
	"errors"
	"net/http"
)

// Code 是对外错误码，大写下划线常量，永不翻译。
type Code string

// 通用错误码。业务错误码在各自领域中定义并在此处登记 HTTP 状态。
const (
	// CodeInvalidArgument 表示请求参数不合法。
	CodeInvalidArgument Code = "INVALID_ARGUMENT"
	// CodeUnauthenticated 表示缺少有效的认证凭据。
	CodeUnauthenticated Code = "UNAUTHENTICATED"
	// CodePermissionDenied 表示同租户内没有所需权限。
	CodePermissionDenied Code = "PERMISSION_DENIED"
	// CodeNotFound 表示资源不存在或调用者不能获知其存在。
	CodeNotFound Code = "NOT_FOUND"
	// CodeConflict 表示请求与当前资源状态冲突。
	CodeConflict Code = "CONFLICT"
	// CodeInvalidState 表示当前状态不允许执行该操作。
	CodeInvalidState Code = "INVALID_STATE"
	// CodeOperationPending 表示实例已有变更操作正在执行。
	CodeOperationPending Code = "OPERATION_IN_PROGRESS"
	// CodeQuotaExceeded 表示请求超出适用配额。
	CodeQuotaExceeded Code = "QUOTA_EXCEEDED"
	// CodeRateLimited 表示请求达到速率限制。
	CodeRateLimited Code = "RATE_LIMITED"
	// CodeUnavailable 表示所需服务暂时不可用。
	CodeUnavailable Code = "UNAVAILABLE"
	// CodeInternal 表示未分类的内部错误。
	CodeInternal Code = "INTERNAL"
	// CodePayloadTooLarge 表示请求体超过大小上限。
	CodePayloadTooLarge Code = "PAYLOAD_TOO_LARGE"

	// 认证（需求文档 §6.2）。
	// CodeInvalidCredentials 表示登录凭据不匹配。
	CodeInvalidCredentials Code = "INVALID_CREDENTIALS" //nolint:gosec // 错误码，不是凭据
	// CodeInvalidCurrentPassword 表示修改密码时提供的当前密码不匹配。
	CodeInvalidCurrentPassword Code = "INVALID_CURRENT_PASSWORD"
	// CodeAccountLocked 表示账号暂时处于锁定期。
	CodeAccountLocked Code = "ACCOUNT_LOCKED"
	// CodeAccountDisabled 表示账号已被禁用。
	CodeAccountDisabled Code = "ACCOUNT_DISABLED"
	// CodePasswordChangeRequired 表示必须先修改初始密码。
	CodePasswordChangeRequired Code = "PASSWORD_CHANGE_REQUIRED"
	// CodeWeakPassword 表示密码未满足强度要求。
	CodeWeakPassword Code = "WEAK_PASSWORD"
	// CodeSSORequired 表示必须通过单点登录认证。
	CodeSSORequired Code = "SSO_REQUIRED"

	// 租户（需求文档 §6.8.2）。
	// CodeTenantSuspended 表示租户已暂停服务。
	CodeTenantSuspended Code = "TENANT_SUSPENDED"

	// 邀请不存在、已过期、已使用或已吊销（需求文档 §6.8.3）。
	// CodeInvitationInvalid 表示邀请不存在、已过期、已使用或已吊销。
	CodeInvitationInvalid Code = "INVITATION_INVALID"

	// 实例访问（需求文档 §7.4、§5.2.1 的 :connect）：实例正在启动或唤醒，稍后重试；实例已停止，需要手动启动；
	// 实例处于其他不可访问的状态（失败、删除中等）。
	// CodeInstanceWaking 表示实例正在启动或唤醒，应稍后重试。
	CodeInstanceWaking Code = "INSTANCE_WAKING"
	// CodeInstanceStopped 表示实例已停止，需要手动启动。
	CodeInstanceStopped Code = "INSTANCE_STOPPED"
	// CodeInstanceUnavailable 表示实例当前不能接受访问。
	CodeInstanceUnavailable Code = "INSTANCE_UNAVAILABLE"
	// CodeEgressApprovalRequired 表示项目管理员添加的放行规则超出租户白名单，需要提交申请由租户管理员审批（需求文档 §8.6.7）。
	CodeEgressApprovalRequired Code = "EGRESS_APPROVAL_REQUIRED"

	// 模型网关插件目录（plan-model-gateway-plugins.md §8）：插件对当前租户未启用，不能新建 / 修改它的连接；平台禁止了该插件，
	// 租户不能启用（也不能新建 / 修改它的连接）。details.plugin_key 为插件。
	// CodeModelGatewayPluginDisabled 表示租户未启用连接所需的插件。
	CodeModelGatewayPluginDisabled Code = "MODEL_GATEWAY_PLUGIN_DISABLED"
	// CodeModelGatewayPluginNotAllowed 表示平台未允许使用该插件。
	CodeModelGatewayPluginNotAllowed Code = "MODEL_GATEWAY_PLUGIN_NOT_ALLOWED"
	// 外部连接的专属后端级别（plan-model-gateway-plugins.md §6.1.1，PR E.5）：平台没有为该插件打开"允许专属管理"，或连接指向平台自带的
	// Sub2API（details.reason 为 platform_disallowed / bundled_backend）；跨租户唯一性检查发现其他租户的连接指向同一后端（只给出是否
	// 冲突，不给出是哪个租户）。
	// CodeModelGatewayDedicatedNotAllowed 表示外部连接不能启用专属管理。
	CodeModelGatewayDedicatedNotAllowed Code = "MODEL_GATEWAY_DEDICATED_NOT_ALLOWED"
	// CodeModelGatewayBackendShared 表示外部后端已被其他租户的连接使用。
	CodeModelGatewayBackendShared Code = "MODEL_GATEWAY_BACKEND_SHARED"
	// CodeModelGatewayCapabilityUnavailable 表示连接当前不具备操作需要的管理能力（PR E.7 托管轮换推理 Key：tokens.issue）；
	// details.capability 为能力，details.reason 为原因（not_offered、tier_unavailable、credential_scope_missing、shared_backend…）。
	CodeModelGatewayCapabilityUnavailable Code = "MODEL_GATEWAY_CAPABILITY_UNAVAILABLE"
	// 模型网关的有状态 continuation（plan-model-gateway-plugins.md §5.2，只出现在 `/m/` 的协议错误中）：previous_response_id 没有
	// 本调用方可用的绑定（未知、已过期、属于其他调用方，或回复没有被上游保存 / 经协议转换产生），需要新建会话；绑定的连接、账户、
	// 路由组或发布版本已不可用（撤销优先于旧快照，不回退到其他连接或最新版本）；请求使用了模型网关不支持的有状态方式
	// （Responses 的 conversation 对象）。
	// CodeContinuationExpired 表示有状态会话绑定未知或已过期，需要新建会话。
	CodeContinuationExpired Code = "CONTINUATION_EXPIRED"
	// CodeContinuationRevoked 表示会话绑定引用的连接、账户或发布版本已不可用。
	CodeContinuationRevoked Code = "CONTINUATION_REVOKED"
	// CodeContinuationUnsupported 表示模型网关不支持请求使用的有状态会话方式。
	CodeContinuationUnsupported Code = "CONTINUATION_UNSUPPORTED"
	// CodePolicyDenied 表示请求被租户级模型网关声明式策略规则在派发前拒绝（D-127）。
	CodePolicyDenied Code = "POLICY_DENIED"

	// CodeInstanceWakeFailed 表示访问触发的唤醒没有成功（配额不足、项目已归档、节点离线、拉取镜像失败等，需求文档 §7.4）。
	CodeInstanceWakeFailed Code = "INSTANCE_WAKE_FAILED"

	// 自定义镜像（PRD §9.6，D-081）：规范没有通过校验（details.violations）；镜像仍被实例使用（details.instances）；
	// 部署没有开启镜像构建服务（image_build.enabled）。
	// CodeImageSpecInvalid 表示自定义镜像规范未通过校验。
	CodeImageSpecInvalid Code = "IMAGE_SPEC_INVALID"
	// CodeImageInUse 表示镜像仍被实例使用。
	CodeImageInUse Code = "IMAGE_IN_USE"
	// CodeBuildServiceUnavailable 表示部署未开启镜像构建服务。
	CodeBuildServiceUnavailable Code = "BUILD_SERVICE_UNAVAILABLE"
	// 自定义镜像发布（CI4）：修订还没有成功的构建（details.build_status）；最近的构建被漏洞扫描策略阻断
	// （details.build_id，可豁免或重新扫描）；项目自用镜像的修订还没有被租户管理员批准。
	// CodeImageNotReady 表示镜像修订尚无成功构建。
	CodeImageNotReady Code = "IMAGE_NOT_READY"
	// CodeImageScanBlocked 表示构建被漏洞扫描策略阻断。
	CodeImageScanBlocked Code = "IMAGE_SCAN_BLOCKED"
	// CodeImageApprovalRequired 表示项目镜像修订尚未获得租户管理员批准。
	CodeImageApprovalRequired Code = "IMAGE_APPROVAL_REQUIRED"

	// CodeObjectStorageNotConfigured 表示操作需要对象存储而部署没有配置（Agent CLI 来源改为制品，待确认第 276 项）。
	CodeObjectStorageNotConfigured Code = "OBJECT_STORAGE_NOT_CONFIGURED"

	// 管理员配置的出站地址指向云元数据、链路本地等任何规则都不能放行的地址（AGENTS.md §3.6）。
	// CodeAddressNotAllowed 表示地址命中任何规则都不可放行的网络范围。
	CodeAddressNotAllowed Code = "ADDRESS_NOT_ALLOWED"
)

var statusByCode = map[Code]int{
	CodeInvalidArgument:  http.StatusBadRequest,
	CodeUnauthenticated:  http.StatusUnauthorized,
	CodePermissionDenied: http.StatusForbidden,
	CodeNotFound:         http.StatusNotFound,
	CodeConflict:         http.StatusConflict,
	CodeInvalidState:     http.StatusConflict,
	CodeOperationPending: http.StatusConflict,
	CodeQuotaExceeded:    http.StatusUnprocessableEntity,
	CodeRateLimited:      http.StatusTooManyRequests,
	CodeUnavailable:      http.StatusServiceUnavailable,
	CodeInternal:         http.StatusInternalServerError,
	CodePayloadTooLarge:  http.StatusRequestEntityTooLarge,

	// 模型网关插件目录：插件状态与请求冲突。
	CodeModelGatewayPluginDisabled:        http.StatusConflict,
	CodeModelGatewayPluginNotAllowed:      http.StatusConflict,
	CodeModelGatewayDedicatedNotAllowed:   http.StatusConflict,
	CodeModelGatewayBackendShared:         http.StatusConflict,
	CodeModelGatewayCapabilityUnavailable: http.StatusConflict,
	CodeContinuationExpired:               http.StatusBadRequest,
	CodeContinuationRevoked:               http.StatusForbidden,
	CodeContinuationUnsupported:           http.StatusBadRequest,
	CodePolicyDenied:                      http.StatusForbidden,

	// 修改密码时当前密码错误用 400 而不是 401，避免客户端误以为令牌过期而反复刷新。
	CodeInvalidCredentials:      http.StatusUnauthorized,
	CodeInvalidCurrentPassword:  http.StatusBadRequest,
	CodeAccountLocked:           http.StatusForbidden,
	CodeAccountDisabled:         http.StatusForbidden,
	CodePasswordChangeRequired:  http.StatusForbidden,
	CodeWeakPassword:            http.StatusBadRequest,
	CodeSSORequired:             http.StatusForbidden,
	CodeTenantSuspended:         http.StatusForbidden,
	CodeInvitationInvalid:       http.StatusGone,
	CodeInstanceWaking:          http.StatusServiceUnavailable,
	CodeInstanceStopped:         http.StatusConflict,
	CodeInstanceUnavailable:     http.StatusConflict,
	CodeInstanceWakeFailed:      http.StatusConflict,
	CodeEgressApprovalRequired:  http.StatusForbidden,
	CodeImageSpecInvalid:        http.StatusBadRequest,
	CodeImageInUse:              http.StatusConflict,
	CodeBuildServiceUnavailable: http.StatusServiceUnavailable,
	CodeImageNotReady:           http.StatusConflict,
	CodeImageScanBlocked:        http.StatusConflict,
	CodeImageApprovalRequired:   http.StatusConflict,
	CodeAddressNotAllowed:       http.StatusBadRequest,
	// 部署配置不满足：重试不会成功，所以不用 503。
	CodeObjectStorageNotConfigured: http.StatusConflict,
}

// Error 是对外可见的错误。Message 为默认文案，本地化由 HTTP 层按 Accept-Language 完成。
type Error struct {
	Code    Code
	Message string
	Details map[string]any
	cause   error
}

// Error 返回包含底层原因的诊断文本；对外响应应使用 ToBody，避免暴露内部错误。
func (e *Error) Error() string {
	if e.cause != nil {
		return string(e.Code) + ": " + e.Message + ": " + e.cause.Error()
	}
	return string(e.Code) + ": " + e.Message
}

// Unwrap 返回底层原因，供 errors.Is 与 errors.As 沿错误链判定。
func (e *Error) Unwrap() error { return e.cause }

// Status 返回该错误对应的 HTTP 状态码；未登记的错误码按 500 处理。
func (e *Error) Status() int {
	if s, ok := statusByCode[e.Code]; ok {
		return s
	}
	return http.StatusInternalServerError
}

// New 创建错误。
func New(code Code, message string) *Error { return &Error{Code: code, Message: message} }

// Wrap 创建包装了底层原因的错误；底层原因只用于日志，不出现在响应中。
func Wrap(code Code, message string, cause error) *Error {
	return &Error{Code: code, Message: message, cause: cause}
}

// WithDetails 返回附带结构化细节的副本。
func (e *Error) WithDetails(details map[string]any) *Error {
	c := *e
	c.Details = details
	return &c
}

// From 从任意错误中取出 *Error；不是 *Error 的错误视为内部错误。
func From(err error) *Error {
	var e *Error
	if errors.As(err, &e) {
		return e
	}
	return Wrap(CodeInternal, "internal error", err)
}

// NotFound 返回资源不存在错误。跨租户访问也使用它，不泄露资源是否存在。
func NotFound(resource string) *Error {
	return New(CodeNotFound, resource+" not found").WithDetails(map[string]any{"resource": resource})
}

// Body 是统一错误响应体：{"error": {...}}。
type Body struct {
	Error BodyError `json:"error"`
}

// BodyError 是统一错误响应体中的错误对象。
type BodyError struct {
	Code      Code           `json:"code"`
	Message   string         `json:"message"`
	Details   map[string]any `json:"details,omitempty"`
	RequestID string         `json:"request_id,omitempty"`
}

// ToBody 生成响应体。
func (e *Error) ToBody(requestID string) Body {
	return Body{Error: BodyError{Code: e.Code, Message: e.Message, Details: e.Details, RequestID: requestID}}
}

// Codes 返回全部已登记的错误码（用于检查每个错误码都有中英文文案，以及 openapi.yaml 的 ErrorCode 枚举与之一致）。
func Codes() []Code {
	out := make([]Code, 0, len(statusByCode))
	for c := range statusByCode {
		out = append(out, c)
	}
	return out
}
