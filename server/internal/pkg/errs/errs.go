package errs

import (
	"errors"
	"net/http"
)

type Code string

const (
	CodeInvalidArgument  Code = "INVALID_ARGUMENT"
	CodeUnauthenticated  Code = "UNAUTHENTICATED"
	CodePermissionDenied Code = "PERMISSION_DENIED"
	CodeNotFound         Code = "NOT_FOUND"
	CodeConflict         Code = "CONFLICT"
	CodeInvalidState     Code = "INVALID_STATE"
	CodeOperationPending Code = "OPERATION_IN_PROGRESS"
	CodeQuotaExceeded    Code = "QUOTA_EXCEEDED"
	CodeRateLimited      Code = "RATE_LIMITED"
	CodeUnavailable      Code = "UNAVAILABLE"
	CodeInternal         Code = "INTERNAL"
	CodePayloadTooLarge  Code = "PAYLOAD_TOO_LARGE"

	CodeInvalidCredentials     Code = "INVALID_CREDENTIALS" //nolint:gosec // 错误码，不是凭据
	CodeInvalidCurrentPassword Code = "INVALID_CURRENT_PASSWORD"
	CodeAccountLocked          Code = "ACCOUNT_LOCKED"
	CodeAccountDisabled        Code = "ACCOUNT_DISABLED"
	CodePasswordChangeRequired Code = "PASSWORD_CHANGE_REQUIRED"
	CodeWeakPassword           Code = "WEAK_PASSWORD"
	CodeSSORequired            Code = "SSO_REQUIRED"

	CodeTenantSuspended Code = "TENANT_SUSPENDED"

	CodeInvitationInvalid Code = "INVITATION_INVALID"

	CodeInstanceWaking         Code = "INSTANCE_WAKING"
	CodeInstanceStopped        Code = "INSTANCE_STOPPED"
	CodeInstanceUnavailable    Code = "INSTANCE_UNAVAILABLE"
	CodeEgressApprovalRequired Code = "EGRESS_APPROVAL_REQUIRED"

	CodeModelGatewayPluginDisabled        Code = "MODEL_GATEWAY_PLUGIN_DISABLED"
	CodeModelGatewayPluginNotAllowed      Code = "MODEL_GATEWAY_PLUGIN_NOT_ALLOWED"
	CodeModelGatewayDedicatedNotAllowed   Code = "MODEL_GATEWAY_DEDICATED_NOT_ALLOWED"
	CodeModelGatewayBackendShared         Code = "MODEL_GATEWAY_BACKEND_SHARED"
	CodeModelGatewayCapabilityUnavailable Code = "MODEL_GATEWAY_CAPABILITY_UNAVAILABLE"
	CodeContinuationExpired               Code = "CONTINUATION_EXPIRED"
	CodeContinuationRevoked               Code = "CONTINUATION_REVOKED"
	CodeContinuationUnsupported           Code = "CONTINUATION_UNSUPPORTED"
	CodePolicyDenied                      Code = "POLICY_DENIED"

	CodeInstanceWakeFailed Code = "INSTANCE_WAKE_FAILED"

	CodeImageSpecInvalid        Code = "IMAGE_SPEC_INVALID"
	CodeImageInUse              Code = "IMAGE_IN_USE"
	CodeBuildServiceUnavailable Code = "BUILD_SERVICE_UNAVAILABLE"
	CodeImageNotReady           Code = "IMAGE_NOT_READY"
	CodeImageScanBlocked        Code = "IMAGE_SCAN_BLOCKED"
	CodeImageApprovalRequired   Code = "IMAGE_APPROVAL_REQUIRED"

	CodeObjectStorageNotConfigured Code = "OBJECT_STORAGE_NOT_CONFIGURED"

	CodeAddressNotAllowed Code = "ADDRESS_NOT_ALLOWED"

	CodeSkillScanBlocked               Code = "SKILL_SCAN_BLOCKED"
	CodeMCPScanBlocked                 Code = "MCP_SCAN_BLOCKED"
	CodeProviderPluginNotAllowed       Code = "PROVIDER_PLUGIN_NOT_ALLOWED"
	CodeSubscriptionProviderNotAllowed Code = "SUBSCRIPTION_PROVIDER_NOT_ALLOWED"
	CodeDeviceSigninExpired            Code = "DEVICE_SIGNIN_EXPIRED"
	CodeDeviceSigninUnavailable        Code = "DEVICE_SIGNIN_UNAVAILABLE"
	CodeUpstreamAccountRevoked         Code = "UPSTREAM_ACCOUNT_REVOKED"
	CodeEphemeralActionNotAllowed      Code = "EPHEMERAL_ACTION_NOT_ALLOWED"
	CodeDataCleanupRequired            Code = "DATA_CLEANUP_REQUIRED"
	CodeSessionChanged                 Code = "SESSION_CHANGED"
	CodeCredentialRebindRequired       Code = "CREDENTIAL_REBIND_REQUIRED" //nolint:gosec // error code identifier, not a credential
	CodeClientPolicyBehind             Code = "CLIENT_POLICY_BEHIND"
	CodeT3PolicyBlocked                Code = "T3_POLICY_BLOCKED"
	CodeClientUpgradeRequired          Code = "CLIENT_UPGRADE_REQUIRED"
	CodeRuntimeUpgradeRequired         Code = "RUNTIME_UPGRADE_REQUIRED"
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

	CodeModelGatewayPluginDisabled:        http.StatusConflict,
	CodeModelGatewayPluginNotAllowed:      http.StatusConflict,
	CodeModelGatewayDedicatedNotAllowed:   http.StatusConflict,
	CodeModelGatewayBackendShared:         http.StatusConflict,
	CodeModelGatewayCapabilityUnavailable: http.StatusConflict,
	CodeContinuationExpired:               http.StatusBadRequest,
	CodeContinuationRevoked:               http.StatusForbidden,
	CodeContinuationUnsupported:           http.StatusBadRequest,
	CodePolicyDenied:                      http.StatusForbidden,

	CodeInvalidCredentials:             http.StatusUnauthorized,
	CodeInvalidCurrentPassword:         http.StatusBadRequest,
	CodeAccountLocked:                  http.StatusForbidden,
	CodeAccountDisabled:                http.StatusForbidden,
	CodePasswordChangeRequired:         http.StatusForbidden,
	CodeWeakPassword:                   http.StatusBadRequest,
	CodeSSORequired:                    http.StatusForbidden,
	CodeTenantSuspended:                http.StatusForbidden,
	CodeInvitationInvalid:              http.StatusGone,
	CodeInstanceWaking:                 http.StatusServiceUnavailable,
	CodeInstanceStopped:                http.StatusConflict,
	CodeInstanceUnavailable:            http.StatusConflict,
	CodeInstanceWakeFailed:             http.StatusConflict,
	CodeEgressApprovalRequired:         http.StatusForbidden,
	CodeImageSpecInvalid:               http.StatusBadRequest,
	CodeImageInUse:                     http.StatusConflict,
	CodeBuildServiceUnavailable:        http.StatusServiceUnavailable,
	CodeImageNotReady:                  http.StatusConflict,
	CodeImageScanBlocked:               http.StatusConflict,
	CodeImageApprovalRequired:          http.StatusConflict,
	CodeAddressNotAllowed:              http.StatusBadRequest,
	CodeObjectStorageNotConfigured:     http.StatusConflict,
	CodeSkillScanBlocked:               http.StatusConflict,
	CodeMCPScanBlocked:                 http.StatusConflict,
	CodeProviderPluginNotAllowed:       http.StatusForbidden,
	CodeSubscriptionProviderNotAllowed: http.StatusForbidden,
	CodeDeviceSigninExpired:            http.StatusGone,
	CodeDeviceSigninUnavailable:        http.StatusServiceUnavailable,
	CodeUpstreamAccountRevoked:         http.StatusConflict,
	CodeEphemeralActionNotAllowed:      http.StatusConflict,
	CodeDataCleanupRequired:            http.StatusConflict,
	CodeSessionChanged:                 http.StatusConflict,
	CodeCredentialRebindRequired:       http.StatusConflict,
	CodeClientPolicyBehind:             http.StatusConflict,
	CodeT3PolicyBlocked:                http.StatusForbidden,
	CodeClientUpgradeRequired:          http.StatusConflict,
	CodeRuntimeUpgradeRequired:         http.StatusConflict,
}

type Error struct {
	Code    Code
	Message string
	Details map[string]any
	cause   error
}

func (e *Error) Error() string {
	if e.cause != nil {
		return string(e.Code) + ": " + e.Message + ": " + e.cause.Error()
	}
	return string(e.Code) + ": " + e.Message
}

func (e *Error) Unwrap() error { return e.cause }

func (e *Error) Status() int {
	if s, ok := statusByCode[e.Code]; ok {
		return s
	}
	return http.StatusInternalServerError
}

func New(code Code, message string) *Error { return &Error{Code: code, Message: message} }

func Wrap(code Code, message string, cause error) *Error {
	return &Error{Code: code, Message: message, cause: cause}
}

func (e *Error) WithDetails(details map[string]any) *Error {
	c := *e
	c.Details = details
	return &c
}

func From(err error) *Error {
	var e *Error
	if errors.As(err, &e) {
		return e
	}
	return Wrap(CodeInternal, "internal error", err)
}

func NotFound(resource string) *Error {
	return New(CodeNotFound, resource+" not found").WithDetails(map[string]any{"resource": resource})
}

type Body struct {
	Error BodyError `json:"error"`
}

type BodyError struct {
	Code      Code           `json:"code"`
	Message   string         `json:"message"`
	Details   map[string]any `json:"details,omitempty"`
	RequestID string         `json:"request_id,omitempty"`
}

func (e *Error) ToBody(requestID string) Body {
	return Body{Error: BodyError{Code: e.Code, Message: e.Message, Details: e.Details, RequestID: requestID}}
}

func Codes() []Code {
	out := make([]Code, 0, len(statusByCode))
	for c := range statusByCode {
		out = append(out, c)
	}
	return out
}
