-- =============================================================================
-- Multi-cloud Phase 1A: global lock primitives, 5 core tables, credential
-- versions, transition ledger, snapshot cleanup & migration leases.
-- =============================================================================

-- name: LockPlatformSettingsForShare :one
-- ⓪ 级共享锁：受理事务与 BootstrapEnv 读取 multi_cloud_v1_rollout 时与升降级切换互斥。
SELECT multi_cloud_v1_rollout, quarantined_drivers, transition_ledger_installed_at
FROM platform_settings WHERE id = 'default' FOR SHARE;

-- name: LockPlatformSettingsForRollout :one
-- ⓪ 级排他锁：升降级与熔断名单更新。
SELECT multi_cloud_v1_rollout, quarantined_drivers, transition_ledger_installed_at
FROM platform_settings WHERE id = 'default' FOR UPDATE;

-- name: UpdateMultiCloudRollout :one
UPDATE platform_settings
SET multi_cloud_v1_rollout = sqlc.arg('rollout'), updated_at = now()
WHERE id = 'default'
RETURNING multi_cloud_v1_rollout, quarantined_drivers, transition_ledger_installed_at;

-- name: UpdateQuarantinedSandboxDrivers :one
UPDATE platform_settings
SET quarantined_drivers = sqlc.arg('quarantined_drivers'), updated_at = now()
WHERE id = 'default'
RETURNING multi_cloud_v1_rollout, quarantined_drivers, transition_ledger_installed_at;

-- name: LockTenantEvents :exec
-- ③-0 租户事件咨询锁：与 og_emit_event / og_emit_instance_event 共用同一锁键。
SELECT pg_advisory_xact_lock(hashtext('opengent.events:' || sqlc.arg('tenant_id')::text));

-- name: LockInstanceAnyState :one
-- ② 级锁（含已 purged 实例）：供终态清理、未绑定票清扫、外键预锁与隔离租约核销使用。
SELECT * FROM agent_instances WHERE tenant_id = $1 AND id = $2 FOR UPDATE;

-- name: BumpInstanceFenceSeq :one
-- 域 1 实例修订围栏：在 ② LockInstance 事务内递增 agent_instances.revision 并返回新围栏序号。
UPDATE agent_instances
SET updated_at = now()
WHERE tenant_id = $1 AND id = $2
RETURNING revision;

-- name: LockOperationsReferencingSnapshot :many
-- ③a 外键预锁：删除快照行前一次性按 ID ASC 锁定所有通过 snapshot_id / restore_snapshot_id 引用的操作行。
SELECT * FROM operations
WHERE tenant_id = $1 AND (snapshot_id = $2 OR restore_snapshot_id = $2)
ORDER BY id ASC
FOR UPDATE;

-- name: LockInstanceUnconsumedTunnelTokensForUpdate :many
-- ⑦ 级一次性全量预锁：按 id ASC 合并锁定同实例全部未消费引导令牌，避免余票扩锁死锁。
SELECT * FROM instance_tunnel_tokens
WHERE tenant_id = $1 AND instance_id = $2 AND used_at IS NULL
ORDER BY id ASC
FOR UPDATE;

-- name: RevokeInstanceTunnelTokensByIDs :execrows
-- 按已预锁主键子集硬失效余票（expires_at 压至 Unix 纪元兼容跨时钟 N-1 校验）。
UPDATE instance_tunnel_tokens
SET revoked_at = coalesce(revoked_at, clock_timestamp()),
    expires_at = LEAST(expires_at, TIMESTAMPTZ '1970-01-01 00:00:00+00'),
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id')
  AND id = ANY(sqlc.arg('ids')::text[])
  AND used_at IS NULL;

-- name: CreateBoundInstanceTunnelToken :one
INSERT INTO instance_tunnel_tokens (
    id, tenant_id, instance_id, token_hash, expires_at,
    token_role, target_id, data_generation, create_attempt_seq, intent_id, placement_id
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
RETURNING *;

-- name: LockSchedulableTargetNode :one
-- ⑧b-3 节点行锁（兼容租户自有节点与平台资源池节点）。
SELECT * FROM target_nodes
WHERE (tenant_id = $1 OR tenant_id = app_pool_tenant())
  AND target_id = $2 AND id = $3
FOR UPDATE;

-- name: HasActivePoolPlacementGrant :one
-- 校验租户在平台池目标上具备有效实例放置授权且目标角色为 instances。
SELECT EXISTS (
    SELECT 1
    FROM target_pool_grants g
    JOIN execution_targets t ON t.id = g.target_id
    WHERE g.target_id = sqlc.arg('target_id')
      AND g.tenant_id = sqlc.arg('tenant_id')
      AND t.tenant_id = app_pool_tenant()
      AND t.role = 'instances'
)::boolean AS granted;

-- name: HasActiveCopyProofPin :one
-- ⑥ 级检查快照是否仍被未终结 intent / placement / orphan_cleanup / migration 钉选引用。
SELECT (
    EXISTS (
        SELECT 1 FROM sandbox_creation_intents i
        WHERE i.tenant_id = sqlc.arg('tenant_id') AND i.finished_at IS NULL
          AND (i.copy_proof_pin_snapshot_id = sqlc.arg('snapshot_id')
               OR i.p6_copy_proof_snapshot_id = sqlc.arg('snapshot_id'))
    )
    OR EXISTS (
        SELECT 1 FROM sandbox_instance_placements p
        WHERE p.tenant_id = sqlc.arg('tenant_id') AND p.finished_at IS NULL
          AND (p.copy_proof_pin_snapshot_id = sqlc.arg('snapshot_id')
               OR p.p6_copy_proof_snapshot_id = sqlc.arg('snapshot_id'))
    )
    OR EXISTS (
        SELECT 1 FROM sandbox_orphan_cleanups o
        WHERE o.tenant_id = sqlc.arg('tenant_id') AND o.finished_at IS NULL
          AND (o.copy_proof_pin_snapshot_id = sqlc.arg('snapshot_id')
               OR o.p6_copy_proof_snapshot_id = sqlc.arg('snapshot_id'))
    )
    OR EXISTS (
        SELECT 1 FROM instance_target_migrations m
        WHERE m.tenant_id = sqlc.arg('tenant_id') AND m.completed_at IS NULL
          AND (m.recovery_snapshot_id = sqlc.arg('snapshot_id')
               OR m.captured_final_snapshot_id = sqlc.arg('snapshot_id')
               OR m.source_clean_snapshot_id = sqlc.arg('snapshot_id'))
    )
)::boolean AS pinned;

-- name: LockSnapshotPacksForShareOrdered :many
-- ⑤a completeSnapshotV2Locked 已有 pack 去重升序共享预锁，消除 [P2, P1] 逆序锁。
SELECT id, deleting FROM snapshot_packs
WHERE tenant_id = sqlc.arg('tenant_id')
  AND id = ANY(sqlc.arg('pack_ids')::text[])
ORDER BY id ASC
FOR SHARE;

-- name: MarkSnapshotPresigned :one
UPDATE snapshots
SET status = 'uploading',
    presign_state = 'presigned',
    max_upload_url_expires_at = GREATEST(coalesce(max_upload_url_expires_at, '-infinity'::timestamptz), sqlc.arg('batch_expires_at')::timestamptz),
    capture_runtime_track = sqlc.arg('capture_runtime_track'),
    source_boot_epoch = CASE WHEN sqlc.arg('source_boot_epoch')::text <> '' THEN sqlc.arg('source_boot_epoch')::text ELSE source_boot_epoch END,
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id')
  AND id = sqlc.arg('id')
  AND status IN ('pending', 'uploading')
RETURNING *;

-- name: MarkSnapshotObjectCleanupQuiesced :execrows
UPDATE snapshots
SET object_cleanup_pending = false,
    upload_quiesced_at = now(),
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id')
  AND id = sqlc.arg('id')
  AND status = 'failed'
  AND object_cleanup_pending = true;

-- name: ListPendingFailedSnapshotCleanups :many
-- scope: platform 后台巡检扫描待静默清扫的失败快照。
SELECT * FROM snapshots
WHERE status = 'failed'
  AND object_cleanup_pending = true
  AND id > sqlc.arg('after_id')
ORDER BY id ASC
LIMIT sqlc.arg('page_limit');

-- name: ListDeferredDeleteSnapshots :many
-- scope: platform 常驻延迟删除巡检器按键集游标扫描已静默清扫但待最终删行的快照。
SELECT * FROM snapshots
WHERE delete_after_cleanup = true
  AND object_cleanup_pending = false
  AND upload_quiesced_at IS NOT NULL
  AND status IN ('failed', 'deleting')
  AND id > sqlc.arg('after_id')
ORDER BY id ASC
LIMIT sqlc.arg('page_limit');

-- =============================================================================
-- Target sandbox credential versions
-- =============================================================================

-- name: CreateTargetSandboxCredentialVersion :one
INSERT INTO target_sandbox_credential_versions (
    id, tenant_id, target_id, destination_fingerprint, account_scope_digest,
    destination_summary_json, source_credential_revision, previous_credential_revision,
    credential_enc, key_last4
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
RETURNING *;

-- name: GetTargetSandboxCredentialVersion :one
SELECT * FROM target_sandbox_credential_versions
WHERE tenant_id = $1 AND id = $2;

-- name: ListTargetSandboxCredentialVersions :many
SELECT * FROM target_sandbox_credential_versions
WHERE tenant_id = $1 AND target_id = $2
ORDER BY source_credential_revision DESC, created_at DESC, id DESC;

-- name: RetireTargetSandboxCredentialVersion :exec
UPDATE target_sandbox_credential_versions
SET retired_at = coalesce(retired_at, clock_timestamp())
WHERE tenant_id = $1 AND id = $2;

-- name: SetTargetSandboxCurrentCredentialVersion :exec
UPDATE target_sandbox_configs
SET current_credential_version_id = $3, updated_at = now()
WHERE tenant_id = $1 AND target_id = $2;

-- =============================================================================
-- Sandbox creation intents (4-hop single-winner)
-- =============================================================================

-- name: CreateSandboxCreationIntent :one
INSERT INTO sandbox_creation_intents (
    id, tenant_id, original_project_id, project_id, instance_id, operation_id, target_id,
    attempt_seq, data_class, data_generation, state, create_outcome_state,
    expected_ssh_host_pubkey, sandbox_runtime, resolved_sandbox_image,
    resolved_runtime_version_id, resolved_platform_entry, data_owner_op_id,
    destination_fingerprint, account_scope_digest, credential_version_id,
    quota_owner, reserved_compute, reserved_instances, reserved_disk_bytes, fence_seq
) VALUES (
    $1, $2, $3, $4, $5, $6, $7,
    $8, $9, $10, $11, $12,
    $13, $14, $15,
    $16, $17, $18,
    $19, $20, $21,
    $22, $23, $24, $25, $26
) RETURNING *;

-- name: GetSandboxCreationIntentOperationID :one
SELECT operation_id FROM sandbox_creation_intents
WHERE tenant_id = $1 AND id = $2;

-- name: LockSandboxCreationIntentsForInstance :many
SELECT * FROM sandbox_creation_intents
WHERE tenant_id = $1 AND instance_id = $2 AND finished_at IS NULL
ORDER BY id ASC
FOR UPDATE;

-- name: MarkSandboxCreationIntentDispatched :one
UPDATE sandbox_creation_intents
SET state = 'dispatched',
    create_outcome_state = 'dispatched_unknown',
    create_dispatched_at = coalesce(create_dispatched_at, now()),
    updated_at = now()
WHERE tenant_id = $1 AND id = $2 AND finished_at IS NULL
RETURNING *;

-- name: RecordSandboxCreationIntentHandle :one
UPDATE sandbox_creation_intents
SET provider_handle = $3,
    create_outcome_state = 'created_verified',
    updated_at = now()
WHERE tenant_id = $1 AND id = $2 AND finished_at IS NULL
RETURNING *;

-- name: PromoteSandboxCreationIntentTerminal :execrows
UPDATE sandbox_creation_intents
SET state = 'promoted_terminal',
    quota_owner = false,
    reserved_compute = false,
    reserved_instances = 0,
    reserved_disk_bytes = 0,
    credential_version_id = NULL,
    copy_proof_pin_snapshot_id = NULL,
    p6_copy_proof_snapshot_id = NULL,
    finished_at = now(),
    updated_at = now()
WHERE tenant_id = $1 AND id = $2 AND finished_at IS NULL;

-- name: AbandonSandboxCreationIntent :execrows
UPDATE sandbox_creation_intents
SET state = 'abandoned_pending_reconcile',
    retired_unverified_at_retirement = true,
    retirement_reason = sqlc.arg('retirement_reason'),
    origin_resource_kind = 'intent',
    origin_attempt_seq = attempt_seq,
    updated_at = now()
WHERE tenant_id = $1 AND id = $2 AND finished_at IS NULL;

-- =============================================================================
-- Sandbox instance placements
-- =============================================================================

-- name: CreateSandboxInstancePlacement :one
INSERT INTO sandbox_instance_placements (
    id, tenant_id, original_project_id, project_id, instance_id, target_id,
    role, cleanup_state, create_outcome_state, data_class, data_generation,
    provider_handle, expected_ssh_host_pubkey, legacy_untagged, legacy_untagged_volumes,
    destination_fingerprint, account_scope_digest, credential_version_id,
    quota_owner, reserved_compute, reserved_instances, reserved_disk_bytes, fence_seq
) VALUES (
    $1, $2, $3, $4, $5, $6,
    $7, $8, $9, $10, $11,
    $12, $13, $14, $15,
    $16, $17, $18,
    $19, $20, $21, $22, $23
) RETURNING *;

-- name: LockActiveSandboxPlacementForInstance :one
SELECT * FROM sandbox_instance_placements
WHERE tenant_id = $1 AND instance_id = $2 AND role = 'active' AND finished_at IS NULL
FOR UPDATE;

-- name: LockSandboxPlacementsForInstance :many
SELECT * FROM sandbox_instance_placements
WHERE tenant_id = $1 AND instance_id = $2 AND finished_at IS NULL
ORDER BY id ASC
FOR UPDATE;

-- name: GetActiveSandboxPlacementForInstance :one
-- scope: identity Gateway/HTTP 凭据校验按实例读取当前活跃 placement ID。
SELECT id, tenant_id, instance_id, target_id, data_generation, provider_handle,
       legacy_untagged, peer_placement_issued, candidate_identity_purged_at, created_at, updated_at
FROM sandbox_instance_placements
WHERE instance_id = $1 AND role = 'active' AND finished_at IS NULL;

-- name: LockSandboxPlacementByID :one
SELECT * FROM sandbox_instance_placements
WHERE tenant_id = $1 AND id = $2
FOR UPDATE;

-- name: ListReclaimableSandboxPlacementsForTarget :many
SELECT * FROM sandbox_instance_placements
WHERE tenant_id = $1 AND target_id = $2 AND finished_at IS NULL
  AND role IN (
      'retired_awaiting_rebuild_verify', 'retired_awaiting_recovery_release',
      'retired_byoc_pending_confirm', 'abandoned_pending_reconcile'
  )
ORDER BY created_at ASC, id ASC;

-- name: CloseSandboxPlacementTerminal :execrows
UPDATE sandbox_instance_placements
SET role = 'retired_terminal',
    cleanup_state = 'deleted_verified',
    byoc_compute_absent_verified = false,
    quota_owner = false,
    reserved_compute = false,
    reserved_instances = 0,
    reserved_disk_bytes = 0,
    credential_version_id = NULL,
    copy_proof_pin_snapshot_id = NULL,
    p6_copy_proof_snapshot_id = NULL,
    oob_absent_reconciled_at = coalesce(sqlc.narg('oob_absent_reconciled_at'), oob_absent_reconciled_at),
    finished_at = now(),
    updated_at = now()
WHERE tenant_id = $1 AND id = $2 AND finished_at IS NULL
  AND role IN (
      'retired_awaiting_rebuild_verify', 'retired_awaiting_recovery_release',
      'retired_byoc_pending_confirm', 'abandoned_pending_reconcile'
  );

-- =============================================================================
-- Sandbox orphan cleanups
-- =============================================================================

-- name: CreateSandboxOrphanCleanup :one
INSERT INTO sandbox_orphan_cleanups (
    id, tenant_id, original_project_id, project_id, instance_id, target_id,
    cleanup_state, data_class, data_generation, provider_handle,
    legacy_untagged_volumes, placement_coupled_storage_detected,
    destination_fingerprint, account_scope_digest, credential_version_id,
    covered_dispatch_revision, compute_absent_verified_at,
    retired_unverified_at_retirement, retirement_reason,
    origin_resource_kind, origin_attempt_seq, origin_migration_id,
    origin_source_target_id, origin_source_generation,
    superseded_by_op_id, superseded_by_generation, superseded_backup_snapshot_id,
    retained_for_manual_recovery, superseded_verified_at_auth, superseded_verified_at,
    copy_proof_pin_snapshot_id,
    quota_owner, reserved_compute, reserved_instances, reserved_disk_bytes, fence_seq
) VALUES (
    $1, $2, $3, $4, $5, $6,
    $7, $8, $9, $10,
    $11, $12,
    $13, $14, $15,
    $16, $17,
    $18, $19,
    $20, $21, $22,
    $23, $24,
    $25, $26, $27,
    $28, $29, $30,
    $31,
    $32, $33, $34, $35, $36
) RETURNING *;

-- name: LockSandboxOrphanCleanupByID :one
SELECT * FROM sandbox_orphan_cleanups
WHERE tenant_id = $1 AND id = $2
FOR UPDATE;

-- name: ListSandboxOrphanCleanupsForTarget :many
SELECT * FROM sandbox_orphan_cleanups
WHERE tenant_id = $1 AND target_id = $2 AND finished_at IS NULL
ORDER BY created_at ASC, id ASC;

-- name: CloseSandboxOrphanCleanupTerminal :execrows
UPDATE sandbox_orphan_cleanups
SET cleanup_state = 'deleted_verified',
    quota_owner = false,
    reserved_compute = false,
    reserved_instances = 0,
    reserved_disk_bytes = 0,
    credential_version_id = NULL,
    copy_proof_pin_snapshot_id = NULL,
    p6_copy_proof_snapshot_id = NULL,
    oob_absent_reconciled_at = coalesce(sqlc.narg('oob_absent_reconciled_at'), oob_absent_reconciled_at),
    finished_at = now(),
    updated_at = now()
WHERE tenant_id = $1 AND id = $2 AND finished_at IS NULL
  AND cleanup_state IN ('pending_delete', 'pending_stop', 'pending_confirm');

-- =============================================================================
-- Instance target migrations & node migration leases
-- =============================================================================

-- name: CreateInstanceTargetMigration :one
INSERT INTO instance_target_migrations (
    id, tenant_id, original_project_id, project_id, instance_id, operation_id,
    source_target_id, source_node_id, source_generation, source_prior_state,
    destination_target_id, destination_node_id, destination_generation,
    activation_mode, rpo_mode, phase, source_clean_snapshot_id, source_clean_proof_valid
) VALUES (
    $1, $2, $3, $4, $5, $6,
    $7, $8, $9, $10,
    $11, $12, $13,
    $14, $15, $16, $17, $18
) RETURNING *;

-- name: LockInstanceTargetMigration :one
SELECT * FROM instance_target_migrations
WHERE tenant_id = $1 AND id = $2
FOR UPDATE;

-- name: GetInstanceTargetMigration :one
SELECT * FROM instance_target_migrations
WHERE tenant_id = $1 AND id = $2;

-- name: UpdateInstanceTargetMigrationPhase :one
UPDATE instance_target_migrations
SET phase = sqlc.arg('phase'),
    last_error_code = sqlc.arg('last_error_code'),
    last_error_message = sqlc.arg('last_error_message'),
    completed_at = sqlc.narg('completed_at'),
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: CreateNodeMigrationLease :one
INSERT INTO node_migration_leases (
    id, tenant_id, original_project_id, project_id, instance_id, migration_id,
    target_id, node_id, role, state, fence_seq, compute_released
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
RETURNING *;

-- name: LockNodeMigrationLeasesForMigration :many
SELECT * FROM node_migration_leases
WHERE tenant_id = $1 AND migration_id = $2
ORDER BY id ASC
FOR UPDATE;

-- name: LockNodeMigrationLeaseByID :one
SELECT * FROM node_migration_leases
WHERE tenant_id = $1 AND id = $2
FOR UPDATE;

-- name: HasUnfinishedNodeMigrationLeaseForTarget :one
SELECT EXISTS (
    SELECT 1 FROM node_migration_leases
    WHERE tenant_id = $1 AND target_id = $2 AND finished_at IS NULL
)::boolean AS has_unfinished;

-- name: HasUnfinishedNodeMigrationLeaseForNode :one
SELECT EXISTS (
    SELECT 1 FROM node_migration_leases
    WHERE tenant_id = $1 AND node_id = $2 AND finished_at IS NULL
)::boolean AS has_unfinished;

-- name: HasQuarantinedSourceLease :one
SELECT EXISTS (
    SELECT 1 FROM node_migration_leases
    WHERE tenant_id = $1 AND migration_id = $2
      AND role IN ('SOURCE_TEMP_CAPTURE', 'SOURCE_CUTOVER_SEAL_VERIFY')
      AND state = 'quarantined_post_cutover_modified'
      AND finished_at IS NULL
)::boolean AS quarantined;

-- =============================================================================
-- Instance placement transitions (③b)
-- =============================================================================

-- name: LockInstancePlacementTransitionsForInstance :many
SELECT * FROM instance_placement_transitions
WHERE tenant_id = $1 AND instance_id = $2
ORDER BY id ASC
FOR UPDATE;

-- name: ReconcileInstancePlacementTransitionCAS :execrows
UPDATE instance_placement_transitions
SET reconciled_at = now(),
    reconciled_dispatch_revision = sqlc.arg('expected_dispatch_revision'),
    reconcile_outcome = sqlc.arg('reconcile_outcome'),
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id')
  AND id = sqlc.arg('id')
  AND dispatch_revision = sqlc.arg('expected_dispatch_revision')
  AND (reconciled_at IS NULL OR reconciled_dispatch_revision < dispatch_revision);

-- =============================================================================
-- Rollout precheck counters (enable / downgrade 7-zero checks)
-- =============================================================================

-- name: GetMultiCloudRolloutSettings :one
SELECT multi_cloud_v1_rollout, quarantined_drivers, transition_ledger_installed_at
FROM platform_settings WHERE id = 'default';

-- name: ClearInstanceFreshCreateGrantCAS :execrows
UPDATE agent_instances
SET fresh_create_allowed_generation = NULL,
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id')
  AND id = sqlc.arg('id')
  AND fresh_create_allowed_generation = sqlc.arg('expected_generation');

-- name: LockInstancePlacementTransitionByID :one
SELECT * FROM instance_placement_transitions
WHERE tenant_id = $1 AND id = $2
FOR UPDATE;

-- name: ListUnreconciledTransitionsForTarget :many
SELECT * FROM instance_placement_transitions
WHERE tenant_id = $1 AND target_id = $2
  AND (reconciled_at IS NULL OR reconciled_dispatch_revision < dispatch_revision)
ORDER BY created_at ASC, id ASC;

-- name: ListQuarantinedNodeLeasesForTarget :many
SELECT * FROM node_migration_leases
WHERE tenant_id = $1 AND target_id = $2 AND finished_at IS NULL
  AND state = 'quarantined_post_cutover_modified'
ORDER BY created_at ASC, id ASC;

-- name: CloseNodeMigrationLeaseTerminal :execrows
UPDATE node_migration_leases
SET state = sqlc.arg('state'),
    compute_released = true,
    resolution_note = sqlc.arg('resolution_note'),
    finished_at = now(),
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id')
  AND id = sqlc.arg('id')
  AND finished_at IS NULL
  AND state = 'quarantined_post_cutover_modified';

-- name: UpdateNodeMigrationLeaseState :one
UPDATE node_migration_leases
SET state = sqlc.arg('state'),
    role = sqlc.arg('role'),
    compute_released = sqlc.arg('compute_released'),
    expected_source_cr_uid = CASE WHEN sqlc.arg('expected_source_cr_uid')::text <> '' THEN sqlc.arg('expected_source_cr_uid')::text ELSE expected_source_cr_uid END,
    expected_volume_digest = CASE WHEN sqlc.arg('expected_volume_digest')::text <> '' THEN sqlc.arg('expected_volume_digest')::text ELSE expected_volume_digest END,
    last_error = sqlc.arg('last_error'),
    finished_at = sqlc.narg('finished_at'),
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id')
  AND id = sqlc.arg('id')
RETURNING *;

-- name: GetExecutionTargetWithSandboxConfig :one
SELECT t.id, t.tenant_id, t.name, t.type, t.visibility,
       coalesce(s.driver, '')::text AS sandbox_driver,
       coalesce(s.hosting, '')::text AS sandbox_hosting,
       coalesce(s.endpoint, '')::text AS sandbox_endpoint,
       coalesce(s.configuration_revision, 0)::bigint AS configuration_revision,
       s.current_credential_version_id
FROM execution_targets t
LEFT JOIN target_sandbox_configs s ON s.target_id = t.id AND s.tenant_id = t.tenant_id
WHERE t.id = sqlc.arg('target_id')
  AND (t.tenant_id = sqlc.arg('tenant_id') OR t.tenant_id = app_pool_tenant());

-- name: ListTargetNodeMachineIDs :many
SELECT id, linux_machine_id, storage_domain_id, migration_protocol_version
FROM target_nodes
WHERE (tenant_id = sqlc.arg('tenant_id') OR tenant_id = app_pool_tenant())
  AND target_id = sqlc.arg('target_id')
ORDER BY id ASC;

-- name: UpdateTargetNodeMigrationIdentity :exec
-- scope: identity NodeService Hello 上报节点迁移协议版本、物理机标识与存储域。
UPDATE target_nodes
SET migration_protocol_version = sqlc.arg('migration_protocol_version'),
    linux_machine_id = sqlc.arg('linux_machine_id'),
    storage_domain_id = sqlc.arg('storage_domain_id'),
    updated_at = now()
WHERE id = sqlc.arg('id');

-- name: ListOpenTargetMigrations :many
-- scope: platform 后台巡检扫描需要继续推进的未终结跨目标迁移。
SELECT * FROM instance_target_migrations
WHERE completed_at IS NULL
  AND phase NOT IN ('succeeded', 'failed', 'cancelled', 'abandoned_to_rebuild', 'activation_failed')
  AND id > sqlc.arg('after_id')
ORDER BY id ASC
LIMIT sqlc.arg('page_limit');

-- name: CountMultiCloudRolloutBlockers :one
-- scope: platform 升级/降级两阶段门禁只读计数（在 ⓪ platform_settings FOR UPDATE 锁内运行）。
SELECT
    (SELECT count(*) FROM sandbox_creation_intents WHERE finished_at IS NULL)::bigint AS open_intents,
    (SELECT count(*) FROM sandbox_instance_placements
     WHERE (role <> 'active' AND finished_at IS NULL)
        OR (role = 'active' AND finished_at IS NULL AND (
            (peer_placement_issued AND candidate_identity_purged_at IS NULL)
            OR create_outcome_state IN ('compute_reset_volumes_retained', 'temp_capture_dispatched',
                                        'drain_reset_dispatched', 'drain_recreate_dispatched', 'compute_replace_dispatched')
            OR (NOT legacy_untagged AND (provider_handle = '' OR create_outcome_state <> 'created_verified'))
        )))::bigint AS open_placements,
    (SELECT count(*) FROM sandbox_orphan_cleanups WHERE finished_at IS NULL)::bigint AS open_orphan_cleanups,
    (SELECT count(*) FROM instance_target_migrations WHERE completed_at IS NULL)::bigint AS open_migrations,
    (SELECT count(*) FROM node_migration_leases WHERE finished_at IS NULL)::bigint AS open_node_leases,
    (SELECT count(*) FROM instance_placement_transitions
     WHERE reconciled_at IS NULL OR reconciled_dispatch_revision < dispatch_revision)::bigint AS unreconciled_transitions,
    (SELECT count(*) FROM snapshots
     WHERE object_cleanup_pending OR delete_after_cleanup
        OR (status IN ('pending', 'uploading') AND presign_state = 'never_presigned'))::bigint AS pending_snapshot_cleanups,
    (SELECT count(*) FROM instance_tunnel_tokens
     WHERE used_at IS NULL AND (target_id IS NULL OR data_generation IS NULL)
       AND expires_at > TIMESTAMPTZ '1970-01-01 00:00:00+00')::bigint AS open_unbound_n1_tokens,
    (SELECT count(*) FROM instance_tunnel_tokens
     WHERE used_at IS NULL
       AND (token_role <> 'instance_active' OR revoked_at IS NOT NULL OR target_id IS NOT NULL OR data_generation IS NOT NULL)
       AND expires_at > TIMESTAMPTZ '1970-01-01 00:00:00+00')::bigint AS open_bound_or_revoked_n_tokens;
