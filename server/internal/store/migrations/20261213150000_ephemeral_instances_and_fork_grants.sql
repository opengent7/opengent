-- +goose Up
-- D-144 M1-T2: Ephemeral instance data_class + crash-safe leases + D-058 same-instance pack FK + Fork restore grants.

ALTER TABLE agent_instances
    ADD COLUMN data_class text NOT NULL DEFAULT 'durable' CHECK (data_class IN ('durable', 'ephemeral'));

ALTER TABLE agent_instances
    ADD CONSTRAINT agent_instances_tenant_id_id_uq UNIQUE (tenant_id, id);

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION agent_instances_prevent_data_class_change() RETURNS trigger AS $$
BEGIN
    IF NEW.data_class IS DISTINCT FROM OLD.data_class THEN
        RAISE EXCEPTION 'agent_instances.data_class is immutable after creation (instance %: % -> %)',
            OLD.id, OLD.data_class, NEW.data_class;
    END IF;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd

CREATE TRIGGER agent_instances_immutable_data_class
    BEFORE UPDATE ON agent_instances
    FOR EACH ROW
    EXECUTE FUNCTION agent_instances_prevent_data_class_change();

CREATE TABLE ephemeral_instance_leases (
    id                  text PRIMARY KEY,
    tenant_id           text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    instance_id         text NOT NULL,
    owner_kind          text NOT NULL CHECK (owner_kind IN ('runtime_verification', 'agent_eval')),
    owner_ref_id        text NOT NULL CHECK (owner_ref_id <> ''),
    provider_handle     text NOT NULL DEFAULT '',
    state               text NOT NULL DEFAULT 'active' CHECK (state IN ('active', 'deleting', 'purged', 'cleanup_required')),
    delete_attempts     integer NOT NULL DEFAULT 0 CHECK (delete_attempts >= 0),
    last_error          text NOT NULL DEFAULT '',
    expires_at          timestamptz NOT NULL,
    delete_requested_at timestamptz,
    purge_verified_at   timestamptz,
    created_at          timestamptz NOT NULL DEFAULT now(),
    updated_at          timestamptz NOT NULL DEFAULT now(),
    UNIQUE (instance_id),
    CONSTRAINT ephemeral_leases_instance_fk
        FOREIGN KEY (tenant_id, instance_id) REFERENCES agent_instances (tenant_id, id) ON DELETE RESTRICT,
    CONSTRAINT ephemeral_leases_purged_verified_check
        CHECK (state <> 'purged' OR purge_verified_at IS NOT NULL),
    CONSTRAINT ephemeral_leases_deleting_requested_check
        CHECK (state NOT IN ('deleting', 'purged') OR delete_requested_at IS NOT NULL)
);

CREATE INDEX ephemeral_leases_tenant_state_expires
    ON ephemeral_instance_leases (tenant_id, state, expires_at);
CREATE INDEX ephemeral_leases_state_expires
    ON ephemeral_instance_leases (state, expires_at);
CREATE INDEX ephemeral_leases_owner_lookup
    ON ephemeral_instance_leases (tenant_id, owner_kind, owner_ref_id);

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION ephemeral_leases_prevent_owner_change() RETURNS trigger AS $$
BEGIN
    IF NEW.tenant_id IS DISTINCT FROM OLD.tenant_id
        OR NEW.instance_id IS DISTINCT FROM OLD.instance_id
        OR NEW.owner_kind IS DISTINCT FROM OLD.owner_kind
        OR NEW.owner_ref_id IS DISTINCT FROM OLD.owner_ref_id THEN
        RAISE EXCEPTION 'ephemeral_instance_leases ownership fields are immutable (lease %)', OLD.id;
    END IF;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd

CREATE TRIGGER ephemeral_leases_immutable_owner
    BEFORE UPDATE ON ephemeral_instance_leases
    FOR EACH ROW
    EXECUTE FUNCTION ephemeral_leases_prevent_owner_change();

ALTER TABLE ephemeral_instance_leases ENABLE ROW LEVEL SECURITY;
ALTER TABLE ephemeral_instance_leases FORCE ROW LEVEL SECURITY;
CREATE POLICY ephemeral_instance_leases_scope ON ephemeral_instance_leases
    USING (app_platform_scope() OR tenant_id = app_tenant_id());

-- D-058 reinforcement: composite unique + FK ensuring snapshots and snapshot_packs referenced by
-- snapshot_pack_refs always belong to the exact same instance.
ALTER TABLE snapshots
    ADD CONSTRAINT snapshots_tenant_instance_id_uq UNIQUE (tenant_id, instance_id, id);

ALTER TABLE snapshot_packs
    ADD CONSTRAINT snapshot_packs_tenant_instance_id_uq UNIQUE (tenant_id, instance_id, id);

ALTER TABLE snapshot_pack_refs
    ADD COLUMN instance_id text;

UPDATE snapshot_pack_refs r
SET instance_id = s.instance_id
FROM snapshots s
WHERE r.tenant_id = s.tenant_id
  AND r.snapshot_id = s.id
  AND r.instance_id IS NULL;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION snapshot_pack_refs_fill_and_check_instance() RETURNS trigger AS $$
DECLARE
    snap_inst text;
    pack_inst text;
BEGIN
    SELECT instance_id INTO snap_inst
    FROM snapshots
    WHERE tenant_id = NEW.tenant_id AND id = NEW.snapshot_id;

    SELECT instance_id INTO pack_inst
    FROM snapshot_packs
    WHERE tenant_id = NEW.tenant_id AND id = NEW.pack_id;

    IF snap_inst IS NULL OR pack_inst IS NULL THEN
        RAISE EXCEPTION 'snapshot_pack_refs: snapshot % or pack % not found in tenant %',
            NEW.snapshot_id, NEW.pack_id, NEW.tenant_id;
    END IF;
    IF snap_inst <> pack_inst THEN
        RAISE EXCEPTION 'D-058 violation: snapshot % (instance %) cannot reference pack % (instance %)',
            NEW.snapshot_id, snap_inst, NEW.pack_id, pack_inst;
    END IF;
    IF NEW.instance_id IS NULL THEN
        NEW.instance_id := snap_inst;
    ELSIF NEW.instance_id <> snap_inst THEN
        RAISE EXCEPTION 'D-058 violation: snapshot_pack_refs.instance_id % does not match snapshot instance %',
            NEW.instance_id, snap_inst;
    END IF;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd

CREATE TRIGGER snapshot_pack_refs_same_instance
    BEFORE INSERT OR UPDATE ON snapshot_pack_refs
    FOR EACH ROW
    EXECUTE FUNCTION snapshot_pack_refs_fill_and_check_instance();

ALTER TABLE snapshot_pack_refs
    ADD CONSTRAINT snapshot_pack_refs_snapshot_same_instance_fk
        FOREIGN KEY (tenant_id, instance_id, snapshot_id)
        REFERENCES snapshots (tenant_id, instance_id, id) ON DELETE CASCADE,
    ADD CONSTRAINT snapshot_pack_refs_pack_same_instance_fk
        FOREIGN KEY (tenant_id, instance_id, pack_id)
        REFERENCES snapshot_packs (tenant_id, instance_id, id);

-- D-144 Fork one-time restore key grant: pins source snapshot against deletion/GC until
-- consumed or cancelled, without ever copying parent snapshot_key to child instances.
CREATE TABLE snapshot_restore_grants (
    id                 text PRIMARY KEY,
    tenant_id          text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    owner_id           text NOT NULL REFERENCES users (id),
    source_snapshot_id text NOT NULL,
    source_instance_id text NOT NULL REFERENCES agent_instances (id) ON DELETE RESTRICT,
    dest_instance_id   text NOT NULL REFERENCES agent_instances (id) ON DELETE RESTRICT,
    operation_id       text NOT NULL REFERENCES operations (id) ON DELETE CASCADE,
    scope              text NOT NULL DEFAULT 'restore' CHECK (scope = 'restore'),
    read_only          boolean NOT NULL DEFAULT false,
    expires_at         timestamptz NOT NULL,
    consumed_at        timestamptz,
    cancelled_at       timestamptz,
    created_at         timestamptz NOT NULL DEFAULT now(),
    updated_at         timestamptz NOT NULL DEFAULT now(),
    UNIQUE (operation_id),
    CONSTRAINT snapshot_restore_grants_source_fk
        FOREIGN KEY (tenant_id, source_instance_id, source_snapshot_id)
        REFERENCES snapshots (tenant_id, instance_id, id) ON DELETE CASCADE,
    CONSTRAINT snapshot_restore_grants_cross_instance_check
        CHECK (source_instance_id <> dest_instance_id),
    CONSTRAINT snapshot_restore_grants_terminal_exclusive_check
        CHECK (consumed_at IS NULL OR cancelled_at IS NULL)
);

CREATE INDEX snapshot_restore_grants_source_active
    ON snapshot_restore_grants (tenant_id, source_snapshot_id)
    WHERE consumed_at IS NULL AND cancelled_at IS NULL;
CREATE INDEX snapshot_restore_grants_dest_instance
    ON snapshot_restore_grants (tenant_id, dest_instance_id);
CREATE INDEX snapshot_restore_grants_expires
    ON snapshot_restore_grants (expires_at)
    WHERE consumed_at IS NULL AND cancelled_at IS NULL;

ALTER TABLE snapshot_restore_grants ENABLE ROW LEVEL SECURITY;
ALTER TABLE snapshot_restore_grants FORCE ROW LEVEL SECURITY;
CREATE POLICY snapshot_restore_grants_scope ON snapshot_restore_grants
    USING (app_platform_scope() OR tenant_id = app_tenant_id());

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION snapshots_prevent_delete_with_active_restore_grant() RETURNS trigger AS $$
BEGIN
    IF EXISTS (
        SELECT 1 FROM snapshot_restore_grants g
        WHERE g.tenant_id = OLD.tenant_id
          AND g.source_snapshot_id = OLD.id
          AND g.consumed_at IS NULL
          AND g.cancelled_at IS NULL
    ) THEN
        RAISE EXCEPTION 'snapshot % is pinned by an active cross-instance restore grant', OLD.id;
    END IF;
    RETURN OLD;
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd

CREATE TRIGGER snapshots_block_delete_while_restore_grant_active
    BEFORE DELETE ON snapshots
    FOR EACH ROW
    EXECUTE FUNCTION snapshots_prevent_delete_with_active_restore_grant();

-- +goose Down
DROP TRIGGER snapshots_block_delete_while_restore_grant_active ON snapshots;
DROP FUNCTION snapshots_prevent_delete_with_active_restore_grant();
DROP TABLE snapshot_restore_grants;

ALTER TABLE snapshot_pack_refs
    DROP CONSTRAINT snapshot_pack_refs_pack_same_instance_fk,
    DROP CONSTRAINT snapshot_pack_refs_snapshot_same_instance_fk;
DROP TRIGGER snapshot_pack_refs_same_instance ON snapshot_pack_refs;
DROP FUNCTION snapshot_pack_refs_fill_and_check_instance();
ALTER TABLE snapshot_pack_refs DROP COLUMN instance_id;
ALTER TABLE snapshot_packs DROP CONSTRAINT snapshot_packs_tenant_instance_id_uq;
ALTER TABLE snapshots DROP CONSTRAINT snapshots_tenant_instance_id_uq;

DROP TABLE ephemeral_instance_leases;
DROP FUNCTION ephemeral_leases_prevent_owner_change();

DROP TRIGGER agent_instances_immutable_data_class ON agent_instances;
DROP FUNCTION agent_instances_prevent_data_class_change();
ALTER TABLE agent_instances DROP CONSTRAINT agent_instances_tenant_id_id_uq;
ALTER TABLE agent_instances DROP COLUMN data_class;
