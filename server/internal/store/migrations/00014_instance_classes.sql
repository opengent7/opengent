-- +goose Up
-- 租户自定义实例规格（M1b 任务 G1，需求文档 §6.6、§10.2.6），替换 M1a 的平台内置规格。
-- 新租户初始化时写入与 M1a 内置规格相同的三个规格；已有租户在第一次读取规格时补齐（服务层，ID 由 ids 生成）。

CREATE TABLE instance_classes (
    id                   text PRIMARY KEY,
    tenant_id            text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    key                  text NOT NULL CHECK (key ~ '^[a-z0-9][a-z0-9-]{0,62}$'),
    name                 text NOT NULL,
    cpu_millis           bigint NOT NULL CHECK (cpu_millis > 0),
    memory_bytes         bigint NOT NULL CHECK (memory_bytes > 0),
    disk_bytes           bigint NOT NULL CHECK (disk_bytes > 0),
    sandbox_level        text NOT NULL DEFAULT 'standard' CHECK (sandbox_level IN ('standard', 'gvisor', 'kata')),
    -- 允许的执行目标类型；M1b 只有 docker。
    allowed_target_types text[] NOT NULL DEFAULT '{docker}',
    -- 可用项目；空数组表示全部项目。
    allowed_project_ids  text[] NOT NULL DEFAULT '{}',
    is_default           boolean NOT NULL DEFAULT false,
    created_at           timestamptz NOT NULL DEFAULT now(),
    updated_at           timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, key)
);
-- 每个租户最多一个默认规格。
CREATE UNIQUE INDEX instance_classes_default ON instance_classes (tenant_id) WHERE is_default;

ALTER TABLE instance_classes ENABLE ROW LEVEL SECURITY;
ALTER TABLE instance_classes FORCE ROW LEVEL SECURITY;
CREATE POLICY instance_classes_scope ON instance_classes USING (app_platform_scope() OR tenant_id = app_tenant_id());

-- 实例记录创建时规格的沙箱等级（规格之后修改不影响已有实例）。
ALTER TABLE agent_instances ADD COLUMN sandbox_level text NOT NULL DEFAULT 'standard'
    CHECK (sandbox_level IN ('standard', 'gvisor', 'kata'));


-- +goose Down
ALTER TABLE agent_instances DROP COLUMN sandbox_level;
DROP TABLE instance_classes;
