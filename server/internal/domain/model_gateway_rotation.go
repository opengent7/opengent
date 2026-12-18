package domain

import "strconv"

const GatewayManageTokensRotate = "tokens.rotate"

const GatewayManageTokensCleanup = "tokens.cleanup"

const GatewayCapabilityTokensIssue = "tokens.issue"

const (
	GatewayOperationRotateInferenceKey = "rotate_inference_key"

	GatewayOperationRunning   = "running"
	GatewayOperationSucceeded = "succeeded"
	GatewayOperationFailed    = "failed"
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
	RotationOldKeyNotFound        = "old_key_not_found"
	RotationOldKeyAmbiguous       = "old_key_ambiguous"
	RotationVersionMismatch       = "version_mismatch"
	RotationVerificationFailed    = "verification_failed"
	RotationConnectionChanged     = "connection_changed"
	RotationInterrupted           = "interrupted"
	RotationCapabilityUnavailable = "capability_unavailable"
)

const (
	RotationWarnOldKeyNotRevoked = "old_key_not_revoked"
	RotationWarnCleanupPending   = "cleanup_pending"
	RotationWarnOriginalKeyKept  = "original_key_kept"
)

func CleanupCandidate(origin, status string) bool {
	return origin == ManagedRefIssued && status != ManagedRefRevoked && status != ManagedRefFailed
}

func ManagedTokenName(providerID string, seq int32) string {
	return "opengent-" + providerID + "-" + strconv.Itoa(int(seq))
}

const GatewayCapabilityReasonCredentialScopeMissing = "credential_scope_missing" //nolint:gosec // G101: a reason code, not a credential

func CapabilityGrantRequired(pluginKey, capability string) bool {
	return pluginKey == GatewayPluginNewAPI && capability == GatewayCapabilityTokensIssue
}
