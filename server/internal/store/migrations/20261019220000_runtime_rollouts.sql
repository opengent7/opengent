-- +goose Up
ALTER TABLE tenants ADD COLUMN maintenance_window jsonb;

-- Platform resources are intentionally outside tenant RLS.
CREATE TABLE runtime_rollouts (
    id text PRIMARY KEY,
    runtime_version_id text NOT NULL REFERENCES runtime_versions (id),
    strategy text NOT NULL CHECK (strategy IN ('on_next_start', 'when_idle', 'scheduled', 'canary')),
    canary_percent integer NOT NULL DEFAULT 100 CHECK (canary_percent BETWEEN 1 AND 100),
    failure_threshold_percent integer NOT NULL DEFAULT 20 CHECK (failure_threshold_percent BETWEEN 1 AND 100),
    status text NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'paused', 'completed', 'cancelled')),
    pause_reason text NOT NULL DEFAULT '',
    created_by text NOT NULL REFERENCES users (id),
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    CHECK (strategy = 'canary' OR canary_percent = 100)
);
CREATE UNIQUE INDEX runtime_rollouts_open ON runtime_rollouts ((true)) WHERE status IN ('active', 'paused');
CREATE INDEX runtime_rollouts_version ON runtime_rollouts (runtime_version_id);
CREATE INDEX runtime_rollouts_creator ON runtime_rollouts (created_by);

CREATE TABLE runtime_rollout_instances (
    tenant_id text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    rollout_id text NOT NULL REFERENCES runtime_rollouts (id) ON DELETE CASCADE,
    instance_id text NOT NULL REFERENCES agent_instances (id) ON DELETE CASCADE,
    operation_id text REFERENCES operations (id) ON DELETE SET NULL,
    status text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'upgrading', 'applied', 'failed')),
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (rollout_id, instance_id),
    UNIQUE (tenant_id, rollout_id, instance_id)
);
CREATE INDEX runtime_rollout_instances_tenant_status ON runtime_rollout_instances (tenant_id, rollout_id, status);
CREATE INDEX runtime_rollout_instances_instance ON runtime_rollout_instances (instance_id);
CREATE INDEX runtime_rollout_instances_operation ON runtime_rollout_instances (operation_id);
ALTER TABLE runtime_rollout_instances ENABLE ROW LEVEL SECURITY;
ALTER TABLE runtime_rollout_instances FORCE ROW LEVEL SECURITY;
CREATE POLICY runtime_rollout_instances_scope ON runtime_rollout_instances
    USING (app_platform_scope() OR tenant_id = app_tenant_id());

-- Persist deduplication independently of rollout membership and notification retention.
CREATE TABLE runtime_blocked_notices (
    tenant_id text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    instance_id text NOT NULL REFERENCES agent_instances (id) ON DELETE CASCADE,
    runtime_version_id text NOT NULL REFERENCES runtime_versions (id),
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, instance_id, runtime_version_id)
);
CREATE INDEX runtime_blocked_notices_instance ON runtime_blocked_notices (instance_id);
CREATE INDEX runtime_blocked_notices_version ON runtime_blocked_notices (runtime_version_id);
ALTER TABLE runtime_blocked_notices ENABLE ROW LEVEL SECURITY;
ALTER TABLE runtime_blocked_notices FORCE ROW LEVEL SECURITY;
CREATE POLICY runtime_blocked_notices_scope ON runtime_blocked_notices
    USING (app_platform_scope() OR tenant_id = app_tenant_id());

-- +goose Down
DROP TABLE runtime_blocked_notices;
DROP TABLE runtime_rollout_instances;
DROP TABLE runtime_rollouts;
ALTER TABLE tenants DROP COLUMN maintenance_window;
