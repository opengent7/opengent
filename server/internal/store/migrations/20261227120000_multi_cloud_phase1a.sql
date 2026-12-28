-- +goose Up
SELECT set_config('app.platform_scope', 'on', true);

-- =============================================================================
-- 1. Platform rollout switch, quarantined drivers & transition ledger anchor
-- =============================================================================
ALTER TABLE platform_settings
    ADD COLUMN multi_cloud_v1_rollout text NOT NULL DEFAULT 'disabled'
        CHECK (multi_cloud_v1_rollout IN ('disabled', 'upgrading', 'enabled', 'draining')),
    ADD COLUMN quarantined_drivers jsonb NOT NULL DEFAULT '[]'::jsonb
        CHECK (jsonb_typeof(quarantined_drivers) = 'array'),
    ADD COLUMN transition_ledger_installed_at timestamptz NOT NULL DEFAULT clock_timestamp();

-- =============================================================================
-- 2. Target sandbox credential versions (FORCE RLS, destination+account AAD)
-- =============================================================================
CREATE TABLE target_sandbox_credential_versions (
    id                           text PRIMARY KEY,
    tenant_id                    text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    target_id                    text NOT NULL REFERENCES execution_targets (id) ON DELETE CASCADE,
    destination_fingerprint      text NOT NULL,
    account_scope_digest         text NOT NULL DEFAULT '',
    destination_summary_json     jsonb NOT NULL DEFAULT '{}'::jsonb
        CHECK (jsonb_typeof(destination_summary_json) = 'object'),
    source_credential_revision   bigint NOT NULL DEFAULT 0,
    previous_credential_revision bigint,
    credential_enc               bytea NOT NULL,
    key_last4                    text NOT NULL DEFAULT '',
    created_at                   timestamptz NOT NULL DEFAULT now(),
    retired_at                   timestamptz
);
CREATE INDEX target_sandbox_credential_versions_tenant_target
    ON target_sandbox_credential_versions (tenant_id, target_id, created_at DESC, id DESC);
CREATE INDEX target_sandbox_credential_versions_target_rev
    ON target_sandbox_credential_versions (tenant_id, target_id, source_credential_revision);

ALTER TABLE target_sandbox_credential_versions ENABLE ROW LEVEL SECURITY;
ALTER TABLE target_sandbox_credential_versions FORCE ROW LEVEL SECURITY;
CREATE POLICY target_sandbox_credential_versions_scope ON target_sandbox_credential_versions
    USING (app_platform_scope() OR tenant_id = app_tenant_id());

ALTER TABLE target_sandbox_configs
    ADD COLUMN current_credential_version_id text REFERENCES target_sandbox_credential_versions (id),
    ADD COLUMN credential_changed_at timestamptz NOT NULL DEFAULT clock_timestamp();

UPDATE target_sandbox_configs SET credential_changed_at = updated_at;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION bump_sandbox_configuration_revision() RETURNS trigger AS $$
BEGIN
    NEW.configuration_revision := OLD.configuration_revision + 1;
    IF NEW.credential_enc IS DISTINCT FROM OLD.credential_enc
        OR (NEW.driver, NEW.hosting, NEW.endpoint, NEW.sandbox_url, NEW.options, NEW.extra_options)
            IS DISTINCT FROM (OLD.driver, OLD.hosting, OLD.endpoint, OLD.sandbox_url, OLD.options, OLD.extra_options) THEN
        NEW.credential_changed_at := clock_timestamp();
    END IF;
    IF NEW.credential_enc IS DISTINCT FROM OLD.credential_enc
        OR (NEW.driver, NEW.hosting, NEW.endpoint, NEW.sandbox_url)
            IS DISTINCT FROM (OLD.driver, OLD.hosting, OLD.endpoint, OLD.sandbox_url) THEN
        NEW.credential_revision := NEW.configuration_revision;
    END IF;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd

-- =============================================================================
-- 3. agent_instances extensions & single-table triggers
-- =============================================================================
ALTER TABLE agent_instances
    ADD COLUMN tunnel_cert_v1_serial text NOT NULL DEFAULT '',
    ADD COLUMN active_migration_id text,
    ADD COLUMN pending_clear_rollback_migration_id text,
    ADD COLUMN winning_create_attempt_seq integer,
    ADD COLUMN creation_closed boolean NOT NULL DEFAULT false,
    ADD COLUMN clean_freeze_active boolean NOT NULL DEFAULT false,
    ADD COLUMN clean_freeze_fence_seq bigint NOT NULL DEFAULT 0,
    ADD COLUMN last_authorized_run_fence_seq bigint NOT NULL DEFAULT 0,
    ADD COLUMN last_allocated_data_generation integer NOT NULL DEFAULT 0,
    ADD COLUMN preallocated_generation integer,
    ADD COLUMN fresh_create_allowed_generation integer,
    ADD COLUMN fresh_create_prior_target_id text,
    ADD COLUMN fresh_create_prior_generation integer,
    ADD COLUMN reconciled_awaiting_fresh_generation integer,
    ADD COLUMN dirty_since_verified_snapshot boolean NOT NULL DEFAULT true,
    ADD COLUMN verified_clean_snapshot_id text,
    ADD COLUMN verified_clean_data_generation integer,
    ADD COLUMN verified_clean_at timestamptz,
    ADD COLUMN verified_clean_boot_marker text,
    ADD COLUMN verified_clean_origin_migration_id text,
    ADD CONSTRAINT agent_instances_clean_snapshot_proof_check CHECK (
        (dirty_since_verified_snapshot AND verified_clean_origin_migration_id IS NULL)
        OR (NOT dirty_since_verified_snapshot
            AND verified_clean_snapshot_id IS NOT NULL
            AND verified_clean_data_generation IS NOT NULL
            AND verified_clean_data_generation = data_generation
            AND verified_clean_at IS NOT NULL
            AND verified_clean_boot_marker IS NOT NULL)
    );

UPDATE agent_instances
SET last_allocated_data_generation = GREATEST(last_allocated_data_generation, data_generation);

-- +goose StatementBegin
CREATE FUNCTION og_agent_instances_clean_snapshot_guard() RETURNS trigger AS $$
DECLARE
    rollout text;
BEGIN
    SELECT multi_cloud_v1_rollout INTO rollout FROM platform_settings WHERE id = 'default';
    IF (NEW.data_generation IS DISTINCT FROM OLD.data_generation
            AND (NEW.dirty_since_verified_snapshot OR NEW.verified_clean_data_generation IS DISTINCT FROM NEW.data_generation))
        OR NEW.state NOT IN ('stopped', 'hibernated')
        OR NEW.desired_state = 'running'
        OR (NEW.actual_state IS NOT NULL AND NEW.actual_state NOT IN ('', 'stopped', 'hibernated'))
        OR coalesce(rollout, 'disabled') <> 'enabled' THEN
        NEW.dirty_since_verified_snapshot := true;
        NEW.verified_clean_snapshot_id := NULL;
        NEW.verified_clean_data_generation := NULL;
        NEW.verified_clean_at := NULL;
        NEW.verified_clean_boot_marker := NULL;
        NEW.verified_clean_origin_migration_id := NULL;
    END IF;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd

CREATE TRIGGER trg_agent_instances_clean_snapshot_guard
    BEFORE UPDATE OF state, desired_state, actual_state, actual_detail, data_generation,
        dirty_since_verified_snapshot, verified_clean_snapshot_id, verified_clean_data_generation,
        verified_clean_at, verified_clean_boot_marker, verified_clean_origin_migration_id
    ON agent_instances
    FOR EACH ROW EXECUTE FUNCTION og_agent_instances_clean_snapshot_guard();

-- +goose StatementBegin
CREATE FUNCTION og_agent_instances_monotonic_data_generation() RETURNS trigger AS $$
BEGIN
    NEW.last_allocated_data_generation := GREATEST(
        OLD.last_allocated_data_generation,
        NEW.last_allocated_data_generation,
        NEW.data_generation
    );
    IF NEW.data_generation IS DISTINCT FROM OLD.data_generation
        AND NEW.reconciled_awaiting_fresh_generation IS DISTINCT FROM NEW.data_generation THEN
        NEW.reconciled_awaiting_fresh_generation := NULL;
    END IF;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd

CREATE TRIGGER trg_agent_instances_monotonic_data_generation
    BEFORE UPDATE OF data_generation, last_allocated_data_generation
    ON agent_instances
    FOR EACH ROW EXECUTE FUNCTION og_agent_instances_monotonic_data_generation();

-- =============================================================================
-- 4. operations extensions
-- =============================================================================
ALTER TABLE operations
    ADD COLUMN migration_id text,
    ADD COLUMN migration_cancellable boolean NOT NULL DEFAULT false,
    ADD COLUMN create_fallback_cancellable boolean NOT NULL DEFAULT false,
    ADD COLUMN creation_attempt_seq integer NOT NULL DEFAULT 0,
    ADD COLUMN requires_v1_placement_ledger boolean NOT NULL DEFAULT false,
    ADD COLUMN clean_freeze_fence_seq bigint NOT NULL DEFAULT 0,
    ADD COLUMN clean_start_snapshot_id text,
    ADD COLUMN clean_start_boot_marker text,
    ADD COLUMN clean_pre_stop_boot_marker text,
    ADD COLUMN clean_proof_ineligible boolean NOT NULL DEFAULT false;

-- =============================================================================
-- 5. snapshots extensions, historical backfill & single-table guard triggers
-- =============================================================================
ALTER TABLE snapshots
    ADD COLUMN presign_state text NOT NULL DEFAULT 'legacy_unknown'
        CHECK (presign_state IN ('never_presigned', 'presigned', 'legacy_unknown')),
    ADD COLUMN max_upload_url_expires_at timestamptz,
    ADD COLUMN object_cleanup_pending boolean NOT NULL DEFAULT false,
    ADD COLUMN delete_after_cleanup boolean NOT NULL DEFAULT false,
    ADD COLUMN upload_quiesced_at timestamptz,
    ADD COLUMN capture_runtime_track text NOT NULL DEFAULT 'legacy_unknown'
        CHECK (capture_runtime_track IN ('track_1', 'track_2a', 'track_2b', 'legacy_unknown')),
    ADD COLUMN source_boot_epoch text NOT NULL DEFAULT '',
    ADD COLUMN source_target_id text,
    ADD COLUMN source_data_generation integer,
    ADD COLUMN quiesced_capture_verified boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT snapshots_deleting_cleanup_pending_check
        CHECK (NOT (status = 'deleting' AND object_cleanup_pending));

-- Historical failed snapshots without quiesce proof must be swept before deletion.
UPDATE snapshots
SET object_cleanup_pending = true
WHERE status = 'failed'
  AND upload_quiesced_at IS NULL
  AND object_cleanup_pending = false;

-- Historical uncompleted snapshots already marked deleting are returned to protected failed
-- with deferred deletion until quiesced cleanup completes.
UPDATE snapshots
SET status = 'failed',
    object_cleanup_pending = true,
    delete_after_cleanup = true
WHERE status = 'deleting'
  AND completed_at IS NULL
  AND upload_quiesced_at IS NULL;

-- +goose StatementBegin
CREATE FUNCTION og_snapshots_presign_state_guard() RETURNS trigger AS $$
BEGIN
    IF NEW.status = 'uploading'
        AND NEW.presign_state = 'never_presigned'
        AND NEW.max_upload_url_expires_at IS NULL THEN
        NEW.presign_state := 'legacy_unknown';
    END IF;
    IF OLD.presign_state IN ('presigned', 'legacy_unknown')
        AND NEW.presign_state = 'never_presigned' THEN
        NEW.presign_state := OLD.presign_state;
    END IF;
    IF OLD.status IN ('pending', 'uploading') AND NEW.status = 'failed' THEN
        NEW.object_cleanup_pending := true;
    END IF;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd

CREATE TRIGGER trg_snapshots_presign_state_guard
    BEFORE UPDATE ON snapshots
    FOR EACH ROW EXECUTE FUNCTION og_snapshots_presign_state_guard();

-- +goose StatementBegin
CREATE FUNCTION og_snapshots_block_delete_while_cleanup_pending() RETURNS trigger AS $$
BEGIN
    IF OLD.object_cleanup_pending THEN
        RAISE EXCEPTION 'SNAPSHOT_CLEANUP_PENDING' USING ERRCODE = '23514';
    END IF;
    RETURN OLD;
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd

CREATE TRIGGER trg_snapshots_block_delete_while_cleanup_pending
    BEFORE DELETE ON snapshots
    FOR EACH ROW EXECUTE FUNCTION og_snapshots_block_delete_while_cleanup_pending();

-- =============================================================================
-- 6. instance_tunnel_tokens & instance_tunnel_renewals extensions
-- =============================================================================
ALTER TABLE instance_tunnel_tokens
    ADD COLUMN token_role text NOT NULL DEFAULT 'instance_active'
        CHECK (token_role IN ('instance_active', 'instance_create_hop', 'placement_candidate')),
    ADD COLUMN target_id text,
    ADD COLUMN data_generation integer,
    ADD COLUMN create_attempt_seq integer,
    ADD COLUMN intent_id text,
    ADD COLUMN placement_id text,
    ADD COLUMN revoked_at timestamptz;

ALTER TABLE instance_tunnel_renewals
    ADD COLUMN issued_at timestamptz;

-- +goose StatementBegin
CREATE FUNCTION og_instance_tunnel_renewals_issued_at() RETURNS trigger AS $$
BEGIN
    NEW.issued_at := clock_timestamp();
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd

CREATE TRIGGER trg_instance_tunnel_renewals_issued_at
    BEFORE INSERT OR UPDATE ON instance_tunnel_renewals
    FOR EACH ROW EXECUTE FUNCTION og_instance_tunnel_renewals_issued_at();

-- =============================================================================
-- 7. Five FORCE RLS core tables + zero-FK instance_placement_transitions
-- =============================================================================

-- 7.1 instance_target_migrations
CREATE TABLE instance_target_migrations (
    id                                  text PRIMARY KEY,
    tenant_id                           text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    original_project_id                 text NOT NULL,
    project_id                          text,
    instance_id                         text NOT NULL REFERENCES agent_instances (id),
    operation_id                        text NOT NULL REFERENCES operations (id),
    source_target_id                    text NOT NULL,
    source_node_id                      text,
    source_generation                   integer NOT NULL DEFAULT 0,
    source_prior_state                  text NOT NULL,
    destination_target_id               text NOT NULL,
    destination_node_id                 text,
    destination_generation              integer NOT NULL DEFAULT 0,
    activation_mode                     text NOT NULL DEFAULT 'online'
        CHECK (activation_mode IN ('online', 'offline_park')),
    rpo_mode                            text NOT NULL DEFAULT 'fresh_capture'
        CHECK (rpo_mode IN ('fresh_capture', 'verified_existing_clean', 'explicit_snapshot')),
    phase                               text NOT NULL DEFAULT 'pending'
        CHECK (phase IN (
            'pending', 'freeze_and_capture', 'provision_candidate', 'restore_candidate',
            'verify_candidate', 'atomic_cutover', 'activating_destination', 'activation_failed',
            'parking_destination', 'rollback_source', 'succeeded', 'failed', 'cancelled',
            'abandoned_to_rebuild'
        )),
    recovery_snapshot_id                text REFERENCES snapshots (id) ON DELETE RESTRICT,
    recovery_pinned                     boolean NOT NULL DEFAULT false,
    captured_final_snapshot_id          text,
    captured_final_operation_id         text,
    source_freeze_boot_epoch            text NOT NULL DEFAULT '',
    source_sealed_volume_digest         text NOT NULL DEFAULT '',
    source_temp_capture_state           text NOT NULL DEFAULT 'none'
        CHECK (source_temp_capture_state IN (
            'none', 'dispatched', 'running_verified', 'frozen_holder_held',
            'stopping_reconcile', 'stopped_verified'
        )),
    source_post_capture_stopped_at      timestamptz,
    source_clean_snapshot_id            text,
    source_clean_proof_valid            boolean NOT NULL DEFAULT false,
    source_k8s_cr_uid                   text NOT NULL DEFAULT '',
    candidate_placement_id              text,
    candidate_node_lease_id             text,
    candidate_attempt_seq               integer NOT NULL DEFAULT 0,
    candidate_fence_seq                 bigint NOT NULL DEFAULT 0,
    candidate_restore_seq               integer NOT NULL DEFAULT 0,
    verified_restore_job_id             text NOT NULL DEFAULT '',
    park_clean_ineligible               boolean NOT NULL DEFAULT false,
    park_start_restore_job_id           text NOT NULL DEFAULT '',
    park_start_boot_marker              text NOT NULL DEFAULT '',
    park_pre_stop_boot_marker           text NOT NULL DEFAULT '',
    park_post_stop_boot_marker          text NOT NULL DEFAULT '',
    last_node_attempt_seq               bigint NOT NULL DEFAULT 0,
    pending_failed_snapshot_cleanup_ids text[] NOT NULL DEFAULT '{}'::text[],
    last_error_code                     text NOT NULL DEFAULT '',
    last_error_message                  text NOT NULL DEFAULT '',
    created_at                          timestamptz NOT NULL DEFAULT now(),
    updated_at                          timestamptz NOT NULL DEFAULT now(),
    completed_at                        timestamptz,
    FOREIGN KEY (tenant_id, project_id) REFERENCES projects (tenant_id, id) ON DELETE SET NULL (project_id)
);
CREATE UNIQUE INDEX instance_target_migrations_one_active
    ON instance_target_migrations (tenant_id, instance_id) WHERE completed_at IS NULL;
CREATE INDEX instance_target_migrations_tenant_instance
    ON instance_target_migrations (tenant_id, instance_id, created_at DESC);
CREATE INDEX instance_target_migrations_tenant_project
    ON instance_target_migrations (tenant_id, project_id) WHERE project_id IS NOT NULL;
CREATE INDEX instance_target_migrations_operation
    ON instance_target_migrations (tenant_id, operation_id);

ALTER TABLE instance_target_migrations ENABLE ROW LEVEL SECURITY;
ALTER TABLE instance_target_migrations FORCE ROW LEVEL SECURITY;
CREATE POLICY instance_target_migrations_scope ON instance_target_migrations
    USING (app_platform_scope() OR tenant_id = app_tenant_id());

-- 7.2 node_migration_leases
CREATE TABLE node_migration_leases (
    id                                text PRIMARY KEY,
    tenant_id                         text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    original_project_id               text NOT NULL,
    project_id                        text,
    instance_id                       text NOT NULL REFERENCES agent_instances (id),
    migration_id                      text NOT NULL REFERENCES instance_target_migrations (id),
    target_id                         text NOT NULL,
    node_id                           text NOT NULL,
    role                              text NOT NULL CHECK (role IN (
        'CANDIDATE_RESTORE_ONLY', 'CANDIDATE_ACTIVATE', 'SOURCE_TEMP_CAPTURE',
        'SOURCE_CUTOVER_SEAL_VERIFY', 'RETIRED_SOURCE_CLEANUP'
    )),
    state                             text NOT NULL CHECK (state IN (
        'provisioning', 'active_restore', 'active_running', 'sealed_active', 'sealed_with_digest',
        'stopping_reconcile', 'deleting', 'quarantined_post_cutover_modified',
        'deleted_verified', 'aborted_terminal', 'parked_terminal',
        'temp_capture_stopped_terminal', 'seal_released_terminal', 'quarantined_resolved_terminal'
    )),
    fence_seq                         bigint NOT NULL DEFAULT 1 CHECK (fence_seq >= 1),
    retired_inst_fence_seq            bigint NOT NULL DEFAULT 0,
    required_stop_inst_fence_seq      bigint NOT NULL DEFAULT 0,
    compute_released                  boolean NOT NULL DEFAULT false,
    ensure_run_op_id                  text NOT NULL DEFAULT '',
    delete_attempt_id                 text NOT NULL DEFAULT '',
    stop_attempt_id                   text NOT NULL DEFAULT '',
    legacy_cr_uid                     text NOT NULL DEFAULT '',
    expected_source_cr_uid            text NOT NULL DEFAULT '',
    expected_volume_digest            text NOT NULL DEFAULT '',
    cr_absent_verified                boolean NOT NULL DEFAULT false,
    provision_barrier_drained         boolean NOT NULL DEFAULT false,
    ensure_dispatched_at              timestamptz,
    secret_write_dispatched_at        timestamptz,
    secret_write_outcome              text NOT NULL DEFAULT 'not_attempted'
        CHECK (secret_write_outcome IN ('not_attempted', 'unknown', 'succeeded', 'definitive_rejected')),
    unconverged_secret_write_attempts text[] NOT NULL DEFAULT '{}'::text[],
    legacy_cr_env_clear_outcome       text NOT NULL DEFAULT 'not_needed'
        CHECK (legacy_cr_env_clear_outcome IN ('not_needed', 'unknown', 'cleared', 'definitive_rejected')),
    last_error                        text NOT NULL DEFAULT '',
    resolution_note                   text NOT NULL DEFAULT '',
    created_at                        timestamptz NOT NULL DEFAULT now(),
    updated_at                        timestamptz NOT NULL DEFAULT now(),
    finished_at                       timestamptz,
    FOREIGN KEY (tenant_id, project_id) REFERENCES projects (tenant_id, id) ON DELETE SET NULL (project_id)
);
CREATE INDEX node_migration_leases_active_node
    ON node_migration_leases (node_id, instance_id) WHERE finished_at IS NULL AND NOT compute_released;
CREATE INDEX node_migration_leases_tenant_migration
    ON node_migration_leases (tenant_id, migration_id, id);
CREATE INDEX node_migration_leases_tenant_instance
    ON node_migration_leases (tenant_id, instance_id) WHERE finished_at IS NULL;
CREATE INDEX node_migration_leases_tenant_target
    ON node_migration_leases (tenant_id, target_id) WHERE finished_at IS NULL;

ALTER TABLE node_migration_leases ENABLE ROW LEVEL SECURITY;
ALTER TABLE node_migration_leases FORCE ROW LEVEL SECURITY;
CREATE POLICY node_migration_leases_scope ON node_migration_leases
    USING (app_platform_scope() OR tenant_id = app_tenant_id());

-- Shared read-only trigger function for P6 target ownership & terminal immutability
-- on sandbox_creation_intents, sandbox_instance_placements, sandbox_orphan_cleanups.
-- +goose StatementBegin
CREATE FUNCTION og_verify_p6_target_owner_scope() RETURNS trigger AS $$
DECLARE
    t_owner text;
BEGIN
    IF TG_OP = 'UPDATE' AND OLD.finished_at IS NOT NULL AND NEW.finished_at IS NULL THEN
        RAISE EXCEPTION 'terminal ledger row cannot be reopened' USING ERRCODE = '23514';
    END IF;
    IF NEW.p6_auth_category = 'admin_explicit_destroy' AND NEW.finished_at IS NULL THEN
        SELECT tenant_id INTO t_owner FROM execution_targets WHERE id = NEW.target_id;
        IF NOT FOUND THEN
            RAISE EXCEPTION 'p6 target does not exist: %', NEW.target_id USING ERRCODE = '23514';
        END IF;
        IF t_owner IS DISTINCT FROM NEW.p6_target_owner_tenant_id THEN
            RAISE EXCEPTION 'p6_target_owner_tenant_id mismatch' USING ERRCODE = '23514';
        END IF;
        IF (t_owner = app_pool_tenant() AND NEW.p6_target_ownership_scope <> 'platform_owned')
            OR (t_owner <> app_pool_tenant() AND NEW.p6_target_ownership_scope <> 'tenant_owned') THEN
            RAISE EXCEPTION 'p6_target_ownership_scope mismatch' USING ERRCODE = '23514';
        END IF;
    END IF;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd

-- 7.3 sandbox_creation_intents
CREATE TABLE sandbox_creation_intents (
    id                             text PRIMARY KEY,
    tenant_id                      text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    original_project_id            text NOT NULL,
    project_id                     text,
    instance_id                    text NOT NULL REFERENCES agent_instances (id),
    operation_id                   text NOT NULL REFERENCES operations (id),
    target_id                      text NOT NULL,
    attempt_seq                    integer NOT NULL CHECK (attempt_seq BETWEEN 1 AND 4),
    data_class                     text NOT NULL DEFAULT 'durable' CHECK (data_class IN ('durable', 'ephemeral')),
    data_generation                integer NOT NULL DEFAULT 0,
    state                          text NOT NULL DEFAULT 'reserved'
        CHECK (state IN (
            'reserved', 'dispatched', 'abandoned_pending_reconcile', 'destroying',
            'promoted_terminal', 'handed_off_byoc_terminal', 'deleted_verified'
        )),
    create_outcome_state           text NOT NULL DEFAULT 'not_dispatched'
        CHECK (create_outcome_state IN ('not_dispatched', 'dispatched_unknown', 'created_verified', 'failed_confirmed')),
    provider_handle                text NOT NULL DEFAULT '',
    expected_ssh_host_pubkey       text NOT NULL DEFAULT '',
    sandbox_runtime                text NOT NULL DEFAULT '',
    resolved_sandbox_image         text,
    resolved_runtime_version_id    text,
    resolved_platform_entry        text,
    data_owner_op_id               text NOT NULL DEFAULT '',
    destination_fingerprint        text NOT NULL,
    account_scope_digest           text NOT NULL DEFAULT '',
    credential_version_id          text REFERENCES target_sandbox_credential_versions (id) ON DELETE RESTRICT,
    covered_dispatch_revision      bigint NOT NULL DEFAULT 0,
    compute_absent_verified_at     timestamptz,
    retired_unverified_at_retirement boolean NOT NULL DEFAULT false,
    retirement_reason              text NOT NULL DEFAULT '',
    origin_resource_kind           text NOT NULL DEFAULT '',
    origin_attempt_seq             integer,
    origin_migration_id            text,
    origin_source_target_id        text,
    origin_source_generation       integer,
    superseded_by_op_id            text,
    superseded_by_generation       integer,
    superseded_backup_snapshot_id  text,
    retained_for_manual_recovery   boolean NOT NULL DEFAULT false,
    superseded_verified_at_auth    boolean NOT NULL DEFAULT false,
    superseded_verified_at         timestamptz,
    copy_proof_pin_snapshot_id     text REFERENCES snapshots (id) ON DELETE RESTRICT,
    p6_auth_category               text,
    p6_authorized_by               text,
    p6_authorized_actor_role       text NOT NULL DEFAULT '',
    p6_authorized_actor_tenant_id  text NOT NULL DEFAULT '',
    p6_target_owner_tenant_id      text NOT NULL DEFAULT '',
    p6_target_ownership_scope      text NOT NULL DEFAULT '',
    p6_audit_event_id              text,
    p6_disposal_conclusion         text NOT NULL DEFAULT '',
    p6_copy_proof_snapshot_id      text REFERENCES snapshots (id) ON DELETE RESTRICT,
    quota_owner                    boolean NOT NULL DEFAULT true,
    reserved_compute               boolean NOT NULL DEFAULT true,
    reserved_instances             integer NOT NULL DEFAULT 1 CHECK (reserved_instances >= 0),
    reserved_disk_bytes            bigint NOT NULL DEFAULT 0 CHECK (reserved_disk_bytes >= 0),
    fence_seq                      bigint NOT NULL DEFAULT 1 CHECK (fence_seq >= 1),
    create_dispatched_at           timestamptz,
    created_at                     timestamptz NOT NULL DEFAULT now(),
    updated_at                     timestamptz NOT NULL DEFAULT now(),
    finished_at                    timestamptz,
    FOREIGN KEY (tenant_id, project_id) REFERENCES projects (tenant_id, id) ON DELETE SET NULL (project_id),
    CHECK (NOT superseded_verified_at_auth OR (
        NOT retained_for_manual_recovery
        AND retirement_reason = 'superseded_by_rebuild'
        AND superseded_by_op_id IS NOT NULL AND superseded_by_op_id <> ''
        AND superseded_backup_snapshot_id IS NOT NULL AND superseded_backup_snapshot_id <> ''
        AND superseded_by_generation IS NOT NULL AND superseded_by_generation > data_generation
        AND superseded_verified_at IS NOT NULL
    )),
    CHECK (p6_auth_category IS DISTINCT FROM 'admin_explicit_destroy' OR (
        p6_authorized_by IS NOT NULL AND p6_authorized_by <> ''
        AND p6_audit_event_id IS NOT NULL AND p6_audit_event_id <> ''
        AND p6_target_owner_tenant_id <> ''
        AND (
            (p6_target_ownership_scope = 'tenant_owned'
                AND p6_target_owner_tenant_id <> app_pool_tenant()
                AND p6_authorized_actor_role = 'tenant_admin'
                AND p6_authorized_actor_tenant_id = p6_target_owner_tenant_id
                AND p6_authorized_actor_tenant_id = tenant_id)
            OR (p6_target_ownership_scope = 'platform_owned'
                AND p6_target_owner_tenant_id = app_pool_tenant()
                AND p6_authorized_actor_role = 'platform_admin'
                AND p6_authorized_actor_tenant_id = '')
        )
    )),
    CHECK (p6_disposal_conclusion = '' OR (
        p6_auth_category IS NOT DISTINCT FROM 'admin_explicit_destroy'
        AND p6_disposal_conclusion IN ('d079_data_exported_or_disposal_authorized')
    )),
    CHECK (finished_at IS NULL OR (copy_proof_pin_snapshot_id IS NULL AND p6_copy_proof_snapshot_id IS NULL))
);
CREATE UNIQUE INDEX sandbox_creation_intents_instance_attempt
    ON sandbox_creation_intents (tenant_id, instance_id, operation_id, attempt_seq);
CREATE INDEX sandbox_creation_intents_active_target
    ON sandbox_creation_intents (tenant_id, target_id) WHERE finished_at IS NULL;
CREATE INDEX sandbox_creation_intents_active_instance
    ON sandbox_creation_intents (tenant_id, instance_id) WHERE finished_at IS NULL;

ALTER TABLE sandbox_creation_intents ENABLE ROW LEVEL SECURITY;
ALTER TABLE sandbox_creation_intents FORCE ROW LEVEL SECURITY;
CREATE POLICY sandbox_creation_intents_scope ON sandbox_creation_intents
    USING (app_platform_scope() OR tenant_id = app_tenant_id());

CREATE TRIGGER trg_verify_p6_target_owner_scope
    BEFORE INSERT OR UPDATE OF p6_auth_category, p6_target_owner_tenant_id, p6_target_ownership_scope, target_id, finished_at
    ON sandbox_creation_intents
    FOR EACH ROW EXECUTE FUNCTION og_verify_p6_target_owner_scope();

-- 7.4 sandbox_instance_placements
CREATE TABLE sandbox_instance_placements (
    id                                          text PRIMARY KEY,
    tenant_id                                   text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    original_project_id                         text NOT NULL,
    project_id                                  text,
    instance_id                                 text NOT NULL REFERENCES agent_instances (id),
    target_id                                   text NOT NULL,
    role                                        text NOT NULL CHECK (role IN (
        'provisioning', 'active', 'migration_candidate', 'retired_awaiting_rebuild_verify',
        'retired_awaiting_recovery_release', 'retired_byoc_pending_confirm',
        'abandoned_pending_reconcile', 'retired_terminal'
    )),
    cleanup_state                               text NOT NULL DEFAULT 'none' CHECK (cleanup_state IN (
        'none', 'pending_stop', 'pending_confirm', 'destroying',
        'aborted_post_retirement_modified', 'deleted_verified'
    )),
    create_outcome_state                        text NOT NULL DEFAULT 'not_dispatched' CHECK (create_outcome_state IN (
        'not_dispatched', 'dispatched_unknown', 'created_verified', 'failed_confirmed',
        'compute_reset_volumes_retained', 'temp_capture_dispatched',
        'drain_reset_dispatched', 'drain_recreate_dispatched', 'compute_replace_dispatched'
    )),
    data_class                                  text NOT NULL DEFAULT 'durable' CHECK (data_class IN ('durable', 'ephemeral')),
    data_generation                             integer NOT NULL DEFAULT 0,
    provider_handle                             text NOT NULL DEFAULT '',
    expected_ssh_host_pubkey                    text NOT NULL DEFAULT '',
    legacy_untagged                             boolean NOT NULL DEFAULT false,
    legacy_untagged_volumes                     boolean NOT NULL DEFAULT false,
    placement_coupled_storage_detected          boolean NOT NULL DEFAULT false,
    legacy_coupled_delete_authorized_op_id      text NOT NULL DEFAULT '',
    legacy_coupled_delete_authorized_handle     text NOT NULL DEFAULT '',
    legacy_coupled_delete_authorized_at         timestamptz,
    peer_placement_issued                       boolean NOT NULL DEFAULT false,
    candidate_identity_purged_at                timestamptz,
    destination_fingerprint                     text NOT NULL,
    account_scope_digest                        text NOT NULL DEFAULT '',
    credential_version_id                       text REFERENCES target_sandbox_credential_versions (id) ON DELETE RESTRICT,
    covered_dispatch_revision                   bigint NOT NULL DEFAULT 0,
    compute_absent_verified_at                  timestamptz,
    retired_unverified_at_retirement            boolean NOT NULL DEFAULT false,
    retirement_reason                           text NOT NULL DEFAULT '',
    origin_resource_kind                        text NOT NULL DEFAULT '',
    origin_attempt_seq                          integer,
    origin_migration_id                         text,
    origin_source_target_id                     text,
    origin_source_generation                    integer,
    superseded_by_op_id                         text,
    superseded_by_generation                    integer,
    superseded_backup_snapshot_id               text,
    retained_for_manual_recovery                boolean NOT NULL DEFAULT false,
    superseded_verified_at_auth                 boolean NOT NULL DEFAULT false,
    superseded_verified_at                      timestamptz,
    copy_proof_pin_snapshot_id                  text REFERENCES snapshots (id) ON DELETE RESTRICT,
    p6_auth_category                            text,
    p6_authorized_by                            text,
    p6_authorized_actor_role                    text NOT NULL DEFAULT '',
    p6_authorized_actor_tenant_id               text NOT NULL DEFAULT '',
    p6_target_owner_tenant_id                   text NOT NULL DEFAULT '',
    p6_target_ownership_scope                   text NOT NULL DEFAULT '',
    p6_audit_event_id                           text,
    p6_disposal_conclusion                      text NOT NULL DEFAULT '',
    p6_copy_proof_snapshot_id                   text REFERENCES snapshots (id) ON DELETE RESTRICT,
    byoc_stop_verified                          boolean NOT NULL DEFAULT false,
    byoc_compute_absent_verified                boolean NOT NULL DEFAULT false,
    byoc_retired_boot_watermark                 text NOT NULL DEFAULT '',
    byoc_retired_disk_ids                       text[] NOT NULL DEFAULT '{}'::text[],
    byoc_retired_attachment_epoch               text NOT NULL DEFAULT '',
    byoc_retired_multi_attach_false             boolean NOT NULL DEFAULT false,
    byoc_delete_vm_op_id                        text NOT NULL DEFAULT '',
    byoc_compute_delete_confirmed_by_precondition boolean NOT NULL DEFAULT false,
    retiring_operation_id                       text NOT NULL DEFAULT '',
    saved_data_owner_op_id                      text NOT NULL DEFAULT '',
    saved_data_dispatched                       boolean NOT NULL DEFAULT false,
    saved_data_verified                         boolean NOT NULL DEFAULT false,
    downgraded_ownership_projected_at           timestamptz,
    oob_absent_reconciled_at                    timestamptz,
    quota_owner                                 boolean NOT NULL DEFAULT true,
    reserved_compute                            boolean NOT NULL DEFAULT true,
    reserved_instances                          integer NOT NULL DEFAULT 1 CHECK (reserved_instances >= 0),
    reserved_disk_bytes                         bigint NOT NULL DEFAULT 0 CHECK (reserved_disk_bytes >= 0),
    fence_seq                                   bigint NOT NULL DEFAULT 1 CHECK (fence_seq >= 1),
    create_dispatched_at                        timestamptz,
    created_at                                  timestamptz NOT NULL DEFAULT now(),
    updated_at                                  timestamptz NOT NULL DEFAULT now(),
    finished_at                                 timestamptz,
    FOREIGN KEY (tenant_id, project_id) REFERENCES projects (tenant_id, id) ON DELETE SET NULL (project_id),
    CHECK (role <> 'active' OR legacy_untagged OR provider_handle <> '' OR create_outcome_state IN (
        'compute_reset_volumes_retained', 'temp_capture_dispatched',
        'drain_reset_dispatched', 'drain_recreate_dispatched', 'compute_replace_dispatched'
    )),
    CHECK (NOT superseded_verified_at_auth OR (
        NOT retained_for_manual_recovery
        AND retirement_reason = 'superseded_by_rebuild'
        AND superseded_by_op_id IS NOT NULL AND superseded_by_op_id <> ''
        AND superseded_backup_snapshot_id IS NOT NULL AND superseded_backup_snapshot_id <> ''
        AND superseded_by_generation IS NOT NULL AND superseded_by_generation > data_generation
        AND superseded_verified_at IS NOT NULL
    )),
    CHECK (p6_auth_category IS DISTINCT FROM 'admin_explicit_destroy' OR (
        p6_authorized_by IS NOT NULL AND p6_authorized_by <> ''
        AND p6_audit_event_id IS NOT NULL AND p6_audit_event_id <> ''
        AND p6_target_owner_tenant_id <> ''
        AND (
            (p6_target_ownership_scope = 'tenant_owned'
                AND p6_target_owner_tenant_id <> app_pool_tenant()
                AND p6_authorized_actor_role = 'tenant_admin'
                AND p6_authorized_actor_tenant_id = p6_target_owner_tenant_id
                AND p6_authorized_actor_tenant_id = tenant_id)
            OR (p6_target_ownership_scope = 'platform_owned'
                AND p6_target_owner_tenant_id = app_pool_tenant()
                AND p6_authorized_actor_role = 'platform_admin'
                AND p6_authorized_actor_tenant_id = '')
        )
    )),
    CHECK (p6_disposal_conclusion = '' OR (
        p6_auth_category IS NOT DISTINCT FROM 'admin_explicit_destroy'
        AND p6_disposal_conclusion IN ('d079_data_exported_or_disposal_authorized')
    )),
    CHECK (finished_at IS NULL OR (copy_proof_pin_snapshot_id IS NULL AND p6_copy_proof_snapshot_id IS NULL)),
    CHECK (
        (legacy_coupled_delete_authorized_at IS NULL
            AND legacy_coupled_delete_authorized_op_id = ''
            AND legacy_coupled_delete_authorized_handle = '')
        OR (legacy_coupled_delete_authorized_at IS NOT NULL
            AND legacy_coupled_delete_authorized_op_id <> ''
            AND legacy_coupled_delete_authorized_handle <> '')
    ),
    CHECK (legacy_coupled_delete_authorized_at IS NULL
        OR (placement_coupled_storage_detected AND legacy_untagged_volumes AND data_class = 'durable')),
    CHECK (NOT (oob_absent_reconciled_at IS NOT NULL AND finished_at IS NULL)),
    CHECK (downgraded_ownership_projected_at IS NULL
        OR saved_data_dispatched OR saved_data_verified OR saved_data_owner_op_id <> ''),
    CHECK (NOT (retired_unverified_at_retirement AND saved_data_verified)),
    CHECK (NOT byoc_compute_absent_verified
        OR (role = 'retired_byoc_pending_confirm' AND byoc_stop_verified AND provider_handle = ''))
);
CREATE UNIQUE INDEX sandbox_instance_placements_one_active
    ON sandbox_instance_placements (tenant_id, instance_id)
    WHERE role = 'active' AND finished_at IS NULL;
CREATE INDEX sandbox_instance_placements_active_target
    ON sandbox_instance_placements (tenant_id, target_id) WHERE finished_at IS NULL;
CREATE INDEX sandbox_instance_placements_active_instance
    ON sandbox_instance_placements (tenant_id, instance_id) WHERE finished_at IS NULL;
CREATE INDEX sandbox_instance_placements_copy_proof_pin
    ON sandbox_instance_placements (tenant_id, copy_proof_pin_snapshot_id)
    WHERE finished_at IS NULL AND copy_proof_pin_snapshot_id IS NOT NULL;
CREATE INDEX sandbox_instance_placements_p6_copy_proof
    ON sandbox_instance_placements (tenant_id, p6_copy_proof_snapshot_id)
    WHERE finished_at IS NULL AND p6_copy_proof_snapshot_id IS NOT NULL;

ALTER TABLE sandbox_instance_placements ENABLE ROW LEVEL SECURITY;
ALTER TABLE sandbox_instance_placements FORCE ROW LEVEL SECURITY;
CREATE POLICY sandbox_instance_placements_scope ON sandbox_instance_placements
    USING (app_platform_scope() OR tenant_id = app_tenant_id());

CREATE TRIGGER trg_verify_p6_target_owner_scope
    BEFORE INSERT OR UPDATE OF p6_auth_category, p6_target_owner_tenant_id, p6_target_ownership_scope, target_id, finished_at
    ON sandbox_instance_placements
    FOR EACH ROW EXECUTE FUNCTION og_verify_p6_target_owner_scope();

-- 7.5 sandbox_orphan_cleanups
CREATE TABLE sandbox_orphan_cleanups (
    id                                          text PRIMARY KEY,
    tenant_id                                   text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    original_project_id                         text NOT NULL,
    project_id                                  text,
    instance_id                                 text NOT NULL,
    target_id                                   text NOT NULL,
    cleanup_state                               text NOT NULL DEFAULT 'pending_delete' CHECK (cleanup_state IN (
        'pending_delete', 'pending_stop', 'pending_confirm', 'destroying',
        'aborted_post_retirement_modified', 'deleted_verified'
    )),
    data_class                                  text NOT NULL DEFAULT 'durable' CHECK (data_class IN ('durable', 'ephemeral')),
    data_generation                             integer NOT NULL DEFAULT 0,
    provider_handle                             text NOT NULL DEFAULT '',
    legacy_untagged_volumes                     boolean NOT NULL DEFAULT false,
    placement_coupled_storage_detected          boolean NOT NULL DEFAULT false,
    legacy_coupled_delete_authorized_op_id      text NOT NULL DEFAULT '',
    legacy_coupled_delete_authorized_handle     text NOT NULL DEFAULT '',
    legacy_coupled_delete_authorized_at         timestamptz,
    destination_fingerprint                     text NOT NULL,
    account_scope_digest                        text NOT NULL DEFAULT '',
    credential_version_id                       text REFERENCES target_sandbox_credential_versions (id) ON DELETE RESTRICT,
    covered_dispatch_revision                   bigint NOT NULL DEFAULT 0,
    compute_absent_verified_at                  timestamptz,
    retired_unverified_at_retirement            boolean NOT NULL DEFAULT false,
    retirement_reason                           text NOT NULL DEFAULT '',
    origin_resource_kind                        text NOT NULL DEFAULT '',
    origin_attempt_seq                          integer,
    origin_migration_id                         text,
    origin_source_target_id                     text,
    origin_source_generation                    integer,
    superseded_by_op_id                         text,
    superseded_by_generation                    integer,
    superseded_backup_snapshot_id               text,
    retained_for_manual_recovery                boolean NOT NULL DEFAULT false,
    superseded_verified_at_auth                 boolean NOT NULL DEFAULT false,
    superseded_verified_at                      timestamptz,
    copy_proof_pin_snapshot_id                  text REFERENCES snapshots (id) ON DELETE RESTRICT,
    p6_auth_category                            text,
    p6_authorized_by                            text,
    p6_authorized_actor_role                    text NOT NULL DEFAULT '',
    p6_authorized_actor_tenant_id               text NOT NULL DEFAULT '',
    p6_target_owner_tenant_id                   text NOT NULL DEFAULT '',
    p6_target_ownership_scope                   text NOT NULL DEFAULT '',
    p6_audit_event_id                           text,
    p6_disposal_conclusion                      text NOT NULL DEFAULT '',
    p6_copy_proof_snapshot_id                   text REFERENCES snapshots (id) ON DELETE RESTRICT,
    byoc_stop_verified                          boolean NOT NULL DEFAULT false,
    byoc_retired_boot_watermark                 text NOT NULL DEFAULT '',
    byoc_retired_disk_ids                       text[] NOT NULL DEFAULT '{}'::text[],
    byoc_retired_attachment_epoch               text NOT NULL DEFAULT '',
    byoc_retired_multi_attach_false             boolean NOT NULL DEFAULT false,
    byoc_delete_vm_op_id                        text NOT NULL DEFAULT '',
    byoc_compute_delete_confirmed_by_precondition boolean NOT NULL DEFAULT false,
    oob_absent_reconciled_at                    timestamptz,
    quota_owner                                 boolean NOT NULL DEFAULT true,
    reserved_compute                            boolean NOT NULL DEFAULT true,
    reserved_instances                          integer NOT NULL DEFAULT 1 CHECK (reserved_instances >= 0),
    reserved_disk_bytes                         bigint NOT NULL DEFAULT 0 CHECK (reserved_disk_bytes >= 0),
    fence_seq                                   bigint NOT NULL DEFAULT 1 CHECK (fence_seq >= 1),
    created_at                                  timestamptz NOT NULL DEFAULT now(),
    updated_at                                  timestamptz NOT NULL DEFAULT now(),
    finished_at                                 timestamptz,
    FOREIGN KEY (tenant_id, project_id) REFERENCES projects (tenant_id, id) ON DELETE SET NULL (project_id),
    CHECK (NOT superseded_verified_at_auth OR (
        NOT retained_for_manual_recovery
        AND retirement_reason = 'superseded_by_rebuild'
        AND superseded_by_op_id IS NOT NULL AND superseded_by_op_id <> ''
        AND superseded_backup_snapshot_id IS NOT NULL AND superseded_backup_snapshot_id <> ''
        AND superseded_by_generation IS NOT NULL AND superseded_by_generation > data_generation
        AND superseded_verified_at IS NOT NULL
    )),
    CHECK (p6_auth_category IS DISTINCT FROM 'admin_explicit_destroy' OR (
        p6_authorized_by IS NOT NULL AND p6_authorized_by <> ''
        AND p6_audit_event_id IS NOT NULL AND p6_audit_event_id <> ''
        AND p6_target_owner_tenant_id <> ''
        AND (
            (p6_target_ownership_scope = 'tenant_owned'
                AND p6_target_owner_tenant_id <> app_pool_tenant()
                AND p6_authorized_actor_role = 'tenant_admin'
                AND p6_authorized_actor_tenant_id = p6_target_owner_tenant_id
                AND p6_authorized_actor_tenant_id = tenant_id)
            OR (p6_target_ownership_scope = 'platform_owned'
                AND p6_target_owner_tenant_id = app_pool_tenant()
                AND p6_authorized_actor_role = 'platform_admin'
                AND p6_authorized_actor_tenant_id = '')
        )
    )),
    CHECK (p6_disposal_conclusion = '' OR (
        p6_auth_category IS NOT DISTINCT FROM 'admin_explicit_destroy'
        AND p6_disposal_conclusion IN ('d079_data_exported_or_disposal_authorized')
    )),
    CHECK (finished_at IS NULL OR (copy_proof_pin_snapshot_id IS NULL AND p6_copy_proof_snapshot_id IS NULL)),
    CHECK (
        (legacy_coupled_delete_authorized_at IS NULL
            AND legacy_coupled_delete_authorized_op_id = ''
            AND legacy_coupled_delete_authorized_handle = '')
        OR (legacy_coupled_delete_authorized_at IS NOT NULL
            AND legacy_coupled_delete_authorized_op_id <> ''
            AND legacy_coupled_delete_authorized_handle <> '')
    ),
    CHECK (legacy_coupled_delete_authorized_at IS NULL
        OR (placement_coupled_storage_detected AND legacy_untagged_volumes AND data_class = 'durable')),
    CHECK (NOT (oob_absent_reconciled_at IS NOT NULL AND finished_at IS NULL))
);
CREATE INDEX sandbox_orphan_cleanups_active_target
    ON sandbox_orphan_cleanups (tenant_id, target_id) WHERE finished_at IS NULL;
CREATE INDEX sandbox_orphan_cleanups_active_instance
    ON sandbox_orphan_cleanups (tenant_id, instance_id) WHERE finished_at IS NULL;
CREATE INDEX sandbox_orphan_cleanups_copy_proof_pin
    ON sandbox_orphan_cleanups (tenant_id, copy_proof_pin_snapshot_id)
    WHERE finished_at IS NULL AND copy_proof_pin_snapshot_id IS NOT NULL;
CREATE INDEX sandbox_orphan_cleanups_p6_copy_proof
    ON sandbox_orphan_cleanups (tenant_id, p6_copy_proof_snapshot_id)
    WHERE finished_at IS NULL AND p6_copy_proof_snapshot_id IS NOT NULL;

ALTER TABLE sandbox_orphan_cleanups ENABLE ROW LEVEL SECURITY;
ALTER TABLE sandbox_orphan_cleanups FORCE ROW LEVEL SECURITY;
CREATE POLICY sandbox_orphan_cleanups_scope ON sandbox_orphan_cleanups
    USING (app_platform_scope() OR tenant_id = app_tenant_id());

CREATE TRIGGER trg_verify_p6_target_owner_scope
    BEFORE INSERT OR UPDATE OF p6_auth_category, p6_target_owner_tenant_id, p6_target_ownership_scope, target_id, finished_at
    ON sandbox_orphan_cleanups
    FOR EACH ROW EXECUTE FUNCTION og_verify_p6_target_owner_scope();

-- 7.6 instance_placement_transitions (ZERO foreign keys by design; FORCE RLS)
CREATE TABLE instance_placement_transitions (
    id                           text PRIMARY KEY,
    tenant_id                    text NOT NULL,
    original_project_id          text NOT NULL,
    instance_id                  text NOT NULL,
    target_id                    text NOT NULL,
    data_generation              integer NOT NULL DEFAULT 0,
    data_class                   text NOT NULL DEFAULT 'durable' CHECK (data_class IN ('durable', 'ephemeral')),
    destination_evidence_state   text NOT NULL DEFAULT 'captured_with_snapshot'
        CHECK (destination_evidence_state IN (
            'captured_with_snapshot', 'pre_trigger_unverified_scope',
            'pre_trigger_seeded_baseline', 'active_placement_synthesized'
        )),
    destination_snapshot_json    jsonb,
    credential_revision          bigint NOT NULL DEFAULT 0,
    first_operation_id           text NOT NULL DEFAULT '',
    first_phase_attempts         integer NOT NULL DEFAULT 0,
    dispatched_at                timestamptz NOT NULL DEFAULT clock_timestamp(),
    last_possible_dispatch_at    timestamptz NOT NULL DEFAULT clock_timestamp(),
    dispatch_revision            bigint NOT NULL DEFAULT 1 CHECK (dispatch_revision >= 1),
    reconciled_dispatch_revision bigint NOT NULL DEFAULT 0 CHECK (reconciled_dispatch_revision >= 0),
    reconciled_at                timestamptz,
    reconcile_outcome            text NOT NULL DEFAULT '',
    created_at                   timestamptz NOT NULL DEFAULT now(),
    updated_at                   timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, instance_id, target_id, data_generation)
);
CREATE INDEX instance_placement_transitions_unreconciled
    ON instance_placement_transitions (tenant_id, target_id)
    WHERE reconciled_at IS NULL OR reconciled_dispatch_revision < dispatch_revision;
CREATE INDEX instance_placement_transitions_instance
    ON instance_placement_transitions (tenant_id, instance_id);

ALTER TABLE instance_placement_transitions ENABLE ROW LEVEL SECURITY;
ALTER TABLE instance_placement_transitions FORCE ROW LEVEL SECURITY;
CREATE POLICY instance_placement_transitions_scope ON instance_placement_transitions
    USING (app_platform_scope() OR tenant_id = app_tenant_id());

-- Trigger recording sandbox ensure dispatches into instance_placement_transitions (③b single-table write lock;
-- lock-free MVCC reads of agent_instances / execution_targets / target_sandbox_configs).
-- +goose StatementBegin
CREATE FUNCTION og_operations_record_sandbox_dispatch() RETURNS trigger AS $$
DECLARE
    inst_target_id  text;
    inst_node_id    text;
    inst_gen        integer;
    inst_project_id text;
    inst_data_class text;
    tgt_type        text;
    cfg_driver      text;
    cfg_hosting     text;
    cfg_endpoint    text;
    cfg_sandbox_url text;
    cfg_options     jsonb;
    cfg_extra       jsonb;
    cfg_cred_rev    bigint;
    snap_json       jsonb;
    trp_id          text;
BEGIN
    IF NOT (
        NEW.phase IN ('ensure', 'await_ensure', 'snapshot_ensure', 'await_snapshot_ensure')
        AND (
            NEW.ensure_dispatched IS DISTINCT FROM OLD.ensure_dispatched
            OR NEW.phase IS DISTINCT FROM OLD.phase
            OR NEW.phase_attempts IS DISTINCT FROM OLD.phase_attempts
        )
    ) THEN
        RETURN NEW;
    END IF;

    SELECT i.target_id, i.node_id, i.data_generation, i.project_id, i.data_class
      INTO inst_target_id, inst_node_id, inst_gen, inst_project_id, inst_data_class
      FROM agent_instances i
     WHERE i.tenant_id = NEW.tenant_id AND i.id = NEW.instance_id;

    IF NOT FOUND OR inst_target_id IS NULL OR inst_node_id IS NOT NULL THEN
        RETURN NEW;
    END IF;

    SELECT t.type INTO tgt_type FROM execution_targets t WHERE t.id = inst_target_id;
    IF NOT FOUND OR tgt_type <> 'sandbox' THEN
        RETURN NEW;
    END IF;

    SELECT c.driver, c.hosting, c.endpoint, c.sandbox_url, c.options, c.extra_options, c.credential_revision
      INTO cfg_driver, cfg_hosting, cfg_endpoint, cfg_sandbox_url, cfg_options, cfg_extra, cfg_cred_rev
      FROM target_sandbox_configs c
     WHERE c.target_id = inst_target_id;

    IF NOT FOUND THEN
        RETURN NEW;
    END IF;

    snap_json := jsonb_build_object(
        'driver', cfg_driver,
        'hosting', cfg_hosting,
        'endpoint', cfg_endpoint,
        'sandbox_url', cfg_sandbox_url,
        'options', cfg_options,
        'extra_options', cfg_extra
    );
    trp_id := 'trp_' || replace(gen_random_uuid()::text, '-', '');

    INSERT INTO instance_placement_transitions (
        id, tenant_id, original_project_id, instance_id, target_id, data_generation, data_class,
        destination_evidence_state, destination_snapshot_json, credential_revision,
        first_operation_id, first_phase_attempts,
        dispatched_at, last_possible_dispatch_at, dispatch_revision, reconciled_dispatch_revision
    ) VALUES (
        trp_id, NEW.tenant_id, inst_project_id, NEW.instance_id, inst_target_id, inst_gen, inst_data_class,
        'captured_with_snapshot', snap_json, cfg_cred_rev,
        NEW.id, NEW.phase_attempts,
        clock_timestamp(), clock_timestamp(), 1, 0
    )
    ON CONFLICT (tenant_id, instance_id, target_id, data_generation) DO UPDATE
    SET last_possible_dispatch_at = GREATEST(instance_placement_transitions.last_possible_dispatch_at, clock_timestamp()),
        dispatch_revision = instance_placement_transitions.dispatch_revision + 1,
        updated_at = now();

    RETURN NEW;
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd

CREATE TRIGGER trg_operations_record_sandbox_dispatch
    AFTER UPDATE OF phase, ensure_dispatched, phase_attempts ON operations
    FOR EACH ROW EXECUTE FUNCTION og_operations_record_sandbox_dispatch();

-- =============================================================================
-- 8. Deduplicated node capacity accounting (agent_instances U node_migration_leases)
-- =============================================================================
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION app_pool_node_claimed(node text, running_states text[], OUT cpu_millis bigint, OUT memory_bytes bigint)
LANGUAGE plpgsql VOLATILE AS $$
DECLARE
    prev text := coalesce(current_setting('app.platform_scope', true), '');
BEGIN
    PERFORM set_config('app.platform_scope', 'on', true);
    WITH direct_claimed AS (
        SELECT i.id AS instance_id, i.cpu_millis, i.memory_bytes
        FROM agent_instances i
        JOIN target_nodes n ON n.id = i.node_id
        WHERE i.node_id = node
          AND n.tenant_id = app_pool_tenant()
          AND i.state = ANY(running_states)
          AND NOT EXISTS (
              SELECT 1 FROM operations o
              WHERE o.tenant_id = i.tenant_id AND o.instance_id = i.id
                AND o.status IN ('pending', 'running')
                AND o.type IN ('create', 'retry', 'start', 'wake')
                AND o.phase IN ('', 'schedule')
          )
    ),
    lease_claimed AS (
        SELECT DISTINCT ON (l.instance_id) i.id AS instance_id, i.cpu_millis, i.memory_bytes
        FROM node_migration_leases l
        JOIN target_nodes n ON n.id = l.node_id
        JOIN agent_instances i ON i.tenant_id = l.tenant_id AND i.id = l.instance_id
        WHERE l.node_id = node
          AND n.tenant_id = app_pool_tenant()
          AND l.finished_at IS NULL
          AND NOT l.compute_released
          AND NOT EXISTS (SELECT 1 FROM direct_claimed d WHERE d.instance_id = l.instance_id)
        ORDER BY l.instance_id, l.id
    ),
    combined AS (
        SELECT cpu_millis, memory_bytes FROM direct_claimed
        UNION ALL
        SELECT cpu_millis, memory_bytes FROM lease_claimed
    )
    SELECT coalesce(sum(c.cpu_millis), 0)::bigint, coalesce(sum(c.memory_bytes), 0)::bigint
      INTO cpu_millis, memory_bytes
      FROM combined c;
    PERFORM set_config('app.platform_scope', prev, true);
END
$$;
-- +goose StatementEnd

-- +goose Down
SELECT set_config('app.platform_scope', 'on', true);

-- Restore previous app_pool_node_claimed definition.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION app_pool_node_claimed(node text, running_states text[], OUT cpu_millis bigint, OUT memory_bytes bigint)
LANGUAGE plpgsql VOLATILE AS $$
DECLARE
    prev text := coalesce(current_setting('app.platform_scope', true), '');
BEGIN
    PERFORM set_config('app.platform_scope', 'on', true);
    SELECT coalesce(sum(i.cpu_millis), 0)::bigint, coalesce(sum(i.memory_bytes), 0)::bigint INTO cpu_millis, memory_bytes
    FROM agent_instances i JOIN target_nodes n ON n.id = i.node_id
    WHERE i.node_id = node AND n.tenant_id = app_pool_tenant() AND i.state = ANY(running_states)
      AND NOT EXISTS (
          SELECT 1 FROM operations o
          WHERE o.tenant_id = i.tenant_id AND o.instance_id = i.id
            AND o.status IN ('pending', 'running')
            AND o.type IN ('create', 'retry', 'start', 'wake')
            AND o.phase IN ('', 'schedule')
      );
    PERFORM set_config('app.platform_scope', prev, true);
END
$$;
-- +goose StatementEnd

DROP TRIGGER trg_operations_record_sandbox_dispatch ON operations;
DROP FUNCTION og_operations_record_sandbox_dispatch();

DROP TABLE instance_placement_transitions;
DROP TABLE sandbox_orphan_cleanups;
DROP TABLE sandbox_instance_placements;
DROP TABLE sandbox_creation_intents;
DROP FUNCTION og_verify_p6_target_owner_scope();
DROP TABLE node_migration_leases;
DROP TABLE instance_target_migrations;

DROP TRIGGER trg_instance_tunnel_renewals_issued_at ON instance_tunnel_renewals;
DROP FUNCTION og_instance_tunnel_renewals_issued_at();
ALTER TABLE instance_tunnel_renewals DROP COLUMN issued_at;

ALTER TABLE instance_tunnel_tokens
    DROP COLUMN revoked_at,
    DROP COLUMN placement_id,
    DROP COLUMN intent_id,
    DROP COLUMN create_attempt_seq,
    DROP COLUMN data_generation,
    DROP COLUMN target_id,
    DROP COLUMN token_role;

DROP TRIGGER trg_snapshots_block_delete_while_cleanup_pending ON snapshots;
DROP FUNCTION og_snapshots_block_delete_while_cleanup_pending();
DROP TRIGGER trg_snapshots_presign_state_guard ON snapshots;
DROP FUNCTION og_snapshots_presign_state_guard();
ALTER TABLE snapshots
    DROP CONSTRAINT snapshots_deleting_cleanup_pending_check,
    DROP COLUMN quiesced_capture_verified,
    DROP COLUMN source_data_generation,
    DROP COLUMN source_target_id,
    DROP COLUMN source_boot_epoch,
    DROP COLUMN capture_runtime_track,
    DROP COLUMN upload_quiesced_at,
    DROP COLUMN delete_after_cleanup,
    DROP COLUMN object_cleanup_pending,
    DROP COLUMN max_upload_url_expires_at,
    DROP COLUMN presign_state;

ALTER TABLE operations
    DROP COLUMN clean_proof_ineligible,
    DROP COLUMN clean_pre_stop_boot_marker,
    DROP COLUMN clean_start_boot_marker,
    DROP COLUMN clean_start_snapshot_id,
    DROP COLUMN clean_freeze_fence_seq,
    DROP COLUMN requires_v1_placement_ledger,
    DROP COLUMN creation_attempt_seq,
    DROP COLUMN create_fallback_cancellable,
    DROP COLUMN migration_cancellable,
    DROP COLUMN migration_id;

DROP TRIGGER trg_agent_instances_monotonic_data_generation ON agent_instances;
DROP FUNCTION og_agent_instances_monotonic_data_generation();
DROP TRIGGER trg_agent_instances_clean_snapshot_guard ON agent_instances;
DROP FUNCTION og_agent_instances_clean_snapshot_guard();
ALTER TABLE agent_instances
    DROP CONSTRAINT agent_instances_clean_snapshot_proof_check,
    DROP COLUMN verified_clean_origin_migration_id,
    DROP COLUMN verified_clean_boot_marker,
    DROP COLUMN verified_clean_at,
    DROP COLUMN verified_clean_data_generation,
    DROP COLUMN verified_clean_snapshot_id,
    DROP COLUMN dirty_since_verified_snapshot,
    DROP COLUMN reconciled_awaiting_fresh_generation,
    DROP COLUMN fresh_create_prior_generation,
    DROP COLUMN fresh_create_prior_target_id,
    DROP COLUMN fresh_create_allowed_generation,
    DROP COLUMN preallocated_generation,
    DROP COLUMN last_allocated_data_generation,
    DROP COLUMN last_authorized_run_fence_seq,
    DROP COLUMN clean_freeze_fence_seq,
    DROP COLUMN clean_freeze_active,
    DROP COLUMN creation_closed,
    DROP COLUMN winning_create_attempt_seq,
    DROP COLUMN pending_clear_rollback_migration_id,
    DROP COLUMN active_migration_id,
    DROP COLUMN tunnel_cert_v1_serial;

-- Restore bump_sandbox_configuration_revision() to 20261224045000 version.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION bump_sandbox_configuration_revision() RETURNS trigger AS $$
BEGIN
    NEW.configuration_revision := OLD.configuration_revision + 1;
    IF NEW.credential_enc IS DISTINCT FROM OLD.credential_enc
        OR (NEW.driver, NEW.hosting, NEW.endpoint, NEW.sandbox_url)
            IS DISTINCT FROM (OLD.driver, OLD.hosting, OLD.endpoint, OLD.sandbox_url) THEN
        NEW.credential_revision := NEW.configuration_revision;
    END IF;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd

ALTER TABLE target_sandbox_configs
    DROP COLUMN credential_changed_at,
    DROP COLUMN current_credential_version_id;
DROP TABLE target_sandbox_credential_versions;

ALTER TABLE platform_settings
    DROP COLUMN transition_ledger_installed_at,
    DROP COLUMN quarantined_drivers,
    DROP COLUMN multi_cloud_v1_rollout;
