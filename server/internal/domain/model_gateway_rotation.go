package domain

import "strconv"

// 写操作 op（对应能力名为 tokens.issue）。
const GatewayManageTokensRotate = "tokens.rotate"

const GatewayManageTokensCleanup = "tokens.cleanup"

const GatewayCapabilityTokensIssue = "tokens.issue"

const (
	GatewayOperationRotateInferenceKey = "rotate_inference_key"

	GatewayOperationPending   = "pending"
	GatewayOperationRunning   = "running"
	GatewayOperationSucceeded = "succeeded"
	GatewayOperationFailed    = "failed"

	GatewayOperationPhaseRotating = "rotating"
	GatewayOperationPhaseDone     = "done"
)

const (
	ManagedRefAdopted = "adopted"
	ManagedRefIssued  = "issued"

	ManagedRefCreating       = "creating"
	ManagedRefActive         = "active"
	ManagedRefRevoking       = "revoking"
	ManagedRefRevoked        = "revoked"
	ManagedRefFailed         = "failed"
	ManagedRefCleanupPending = "cleanup_pending"
	ManagedRefDetached       = "detached"
)

const (
	RotationOldKeyNotFound     = "old_key_not_found"
	RotationOldKeyAmbiguous    = "old_key_ambiguous"
	RotationVersionMismatch    = "version_mismatch"
	RotationVerificationFailed = "verification_failed"
	RotationConnectionChanged  = "connection_changed"
	// 控制面重启致轮换中断，结果不确定；遗留新 Key 由下次轮换清理。
	RotationInterrupted           = "interrupted"
	RotationCapabilityUnavailable = "capability_unavailable"
)

const (
	RotationWarnOldKeyNotRevoked = "old_key_not_revoked"
	RotationWarnCleanupPending   = "cleanup_pending"
	RotationWarnOriginalKeyKept  = "original_key_kept"
)

// 仅清理 OpenGent 自建（issued）且可能尚存的对象；严禁删除管理员原有 Key（adopted）。
func CleanupCandidate(origin, status string) bool {
	return origin == ManagedRefIssued && status != ManagedRefRevoked && status != ManagedRefFailed
}

// 确定性幂等命名（不可改动格式），供中断恢复时定位并清理遗留 Key。
func ManagedTokenName(providerID string, seq int32) string {
	return "opengent-" + providerID + "-" + strconv.Itoa(int(seq))
}

const GatewayCapabilityReasonCredentialScopeMissing = "credential_scope_missing" //nolint:gosec // G101: a reason code, not a credential

// New API 的 tokens.issue 需额外确认 PAT 具备 api_key:reveal 权限。
func CapabilityGrantRequired(pluginKey, capability string) bool {
	return pluginKey == GatewayPluginNewAPI && capability == GatewayCapabilityTokensIssue
}
