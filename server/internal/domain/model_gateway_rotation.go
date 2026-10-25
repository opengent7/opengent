package domain

import "strconv"

// 托管轮换推理 Key（plan-model-gateway-plugins.md §6.1.1、§9 阶段 2 第 6.7 项，PR E.7）：外部连接的异步操作、托管对象与失败代码。

// GatewayManageTokensRotate 是 Gateway 内部端点上执行一次托管轮换的 op（写操作，不是读取；能力名为 tokens.issue）。
const GatewayManageTokensRotate = "tokens.rotate"

// GatewayManageTokensCleanup 是 Gateway 内部端点上删除连接登记过的、OpenGent 新建的推理 Key 的 op（删除连接时可选，第 186 项；写操作，
// 能力与级别同 tokens.issue）。
const GatewayManageTokensCleanup = "tokens.cleanup"

// GatewayCapabilityTokensIssue 是托管轮换推理 Key 的能力名。
const GatewayCapabilityTokensIssue = "tokens.issue"

// 外部连接的异步操作（model_gateway_operations）。
const (
	// GatewayOperationRotateInferenceKey 标记外部连接的推理 Key 轮换操作。
	GatewayOperationRotateInferenceKey = "rotate_inference_key"

	// GatewayOperationPending 表示网关异步操作等待执行。
	GatewayOperationPending = "pending"
	// GatewayOperationRunning 表示网关异步操作正在执行。
	GatewayOperationRunning = "running"
	// GatewayOperationSucceeded 表示网关异步操作已成功结束。
	GatewayOperationSucceeded = "succeeded"
	// GatewayOperationFailed 表示网关异步操作已失败。
	GatewayOperationFailed = "failed"

	// GatewayOperationPhaseRotating 标记正在轮换推理 Key 的执行阶段。
	GatewayOperationPhaseRotating = "rotating"
	// GatewayOperationPhaseDone 标记网关操作已完成的阶段。
	GatewayOperationPhaseDone = "done"
)

// 托管对象（model_gateway_managed_refs）的来源与状态。
const (
	// ManagedRefAdopted 表示托管对象原先已存在，不属于平台新建对象。
	ManagedRefAdopted = "adopted"
	// ManagedRefIssued 表示托管对象由 OpenGent 新建。
	ManagedRefIssued = "issued"

	// ManagedRefCreating 表示托管对象正在创建。
	ManagedRefCreating = "creating"
	// ManagedRefActive 表示托管对象已生效。
	ManagedRefActive = "active"
	// ManagedRefRevoking 表示托管对象正在撤销。
	ManagedRefRevoking = "revoking"
	// ManagedRefRevoked 表示托管对象已撤销。
	ManagedRefRevoked = "revoked"
	// ManagedRefFailed 表示托管对象创建失败且已清理。
	ManagedRefFailed = "failed"
	// ManagedRefCleanupPending 表示托管对象仍需重试清理。
	ManagedRefCleanupPending = "cleanup_pending"
	// ManagedRefDetached 表示托管关系已解除，后续不再删除该对象。
	ManagedRefDetached = "detached"
)

// 轮换失败的代码（操作的 error_code）：在管理读取的失败分类（management_forbidden、backend_precondition、upstream_http、timeout…）之外。
const (
	// RotationOldKeyNotFound：在后端找不到连接当前的推理 Key（New API 的令牌不属于管理 PAT 的用户等），没有新建任何东西。
	RotationOldKeyNotFound = "old_key_not_found"
	// RotationOldKeyAmbiguous：后端有多个对象与当前的推理 Key 对应，没有新建任何东西。
	RotationOldKeyAmbiguous = "old_key_ambiguous"
	// RotationVersionMismatch：后端报告的版本不是锁定版本，写操作拒绝（产品决定 164），没有写入。
	RotationVersionMismatch = "version_mismatch"
	// RotationVerificationFailed：新 Key 的推理探测没有通过；新 Key 已清理，旧 Key 照常使用。
	RotationVerificationFailed = "verification_failed"
	// RotationConnectionChanged：轮换期间连接的推理 Key 被修改（或连接被停用 / 删除）；新 Key 已清理，不覆盖管理员的修改。
	RotationConnectionChanged = "connection_changed"
	// RotationInterrupted：执行轮换的进程中断（控制面重启后发现操作停在执行中），结果不确定；遗留的新 Key 在下次轮换时清理。
	RotationInterrupted = "interrupted"
	// RotationCapabilityUnavailable：执行时连接已不具备 tokens.issue（级别、插件、隔离条件或凭据权限变化）。
	RotationCapabilityUnavailable = "capability_unavailable"
)

// 轮换的警告（操作的 warnings）。
const (
	// RotationWarnOldKeyNotRevoked：新 Key 已生效，但删除旧 Key 失败；旧 Key 仍可用，下次轮换重试删除。
	RotationWarnOldKeyNotRevoked = "old_key_not_revoked"
	// RotationWarnCleanupPending：之前失败留下的托管对象没有清理掉，下次轮换重试。
	RotationWarnCleanupPending = "cleanup_pending"
	// RotationWarnOriginalKeyKept：连接选择保留原有的推理 Key（rotation_delete_original_key = false，第 182 项）：新 Key 已生效，原 Key
	// 留在后端照常可用（托管对象标为 detached，之后不会删除）。
	RotationWarnOriginalKeyKept = "original_key_kept"
)

// CleanupCandidate 判定一个托管对象是否属于删除连接时的清理范围：只有 OpenGent 新建的（issued），且后端上可能还存在（不是已删除
// revoked、已清理 failed）。管理员原有的推理 Key（adopted）与其他从未登记的 Key 永远不删除。
func CleanupCandidate(origin, status string) bool {
	return origin == ManagedRefIssued && status != ManagedRefRevoked && status != ManagedRefFailed
}

// ManagedTokenName 是托管新建的推理 Key 在后端的名称（幂等命名：同一个托管对象总是同一个名字）。
func ManagedTokenName(providerID string, seq int32) string {
	return "opengent-" + providerID + "-" + strconv.Itoa(int(seq))
}

// GatewayCapabilityReasonCredentialScopeMissing 是能力需要管理凭据另有的权限、级别探测没有确认时的原因（New API 的 PAT 没有勾
// api_key:reveal，产品决定 159）。
const GatewayCapabilityReasonCredentialScopeMissing = "credential_scope_missing" //nolint:gosec // G101: a reason code, not a credential

// CapabilityGrantRequired 判定插件的能力是否另需级别探测确认的凭据权限（model_gateway_providers.management_grants）：New API 的
// tokens.issue 需要 PAT 有 api_key:reveal。
func CapabilityGrantRequired(pluginKey, capability string) bool {
	return pluginKey == GatewayPluginNewAPI && capability == GatewayCapabilityTokensIssue
}
