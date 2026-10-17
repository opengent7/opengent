-- +goose Up
-- 实例快照（需求文档 §5.3.7；M2 S2）。快照内容是实例持久卷的密文，存放在对象存储的租户前缀下；控制面只保存元数据与
-- 被封装的数据密钥（每份快照一个数据密钥，由租户主密钥信封封装，D-047），不保存、不解包快照内容。
-- 实例行在清除后仍保留（state = purged），因此外键不级联删除；清除实例时由生命周期删除它的快照。
CREATE TABLE snapshots (
    id                 text PRIMARY KEY,
    tenant_id          text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    project_id         text NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    instance_id        text NOT NULL REFERENCES agent_instances (id),
    -- 实例所有者：快照计入其成员存储配额。
    owner_id           text NOT NULL REFERENCES users (id),
    type               text NOT NULL CHECK (type IN ('manual', 'pre_rebuild', 'reclaim', 'scheduled')),
    -- pending：已登记，等待实例打包；uploading：实例正在上传；available：可用于恢复；failed：未完成（不可恢复，
    -- 可删除）；deleting：正在删除对象。
    status             text NOT NULL DEFAULT 'pending'
        CHECK (status IN ('pending', 'uploading', 'available', 'failed', 'deleting')),
    -- 对象在租户作用域内的键（objectstore.TenantScope），例如 snapshots/<实例>/<快照>.tar.zst.enc。
    object_key         text NOT NULL DEFAULT '',
    -- 上传完成后的密文大小，计入存储配额。
    size_bytes         bigint NOT NULL DEFAULT 0 CHECK (size_bytes >= 0),
    -- 被封装的数据密钥（internal/secret 信封格式）；快照开始打包时生成。
    wrapped_key        bytea,
    runtime_version_id text REFERENCES runtime_versions (id) ON DELETE SET NULL,
    operation_id       text REFERENCES operations (id) ON DELETE SET NULL,
    error              text NOT NULL DEFAULT '',
    created_by         text REFERENCES users (id) ON DELETE SET NULL,
    created_at         timestamptz NOT NULL DEFAULT now(),
    updated_at         timestamptz NOT NULL DEFAULT now(),
    completed_at       timestamptz,
    -- 定时与回收快照的保留期（P1）；手动与重建前快照为空，表示一直保留到删除。
    expires_at         timestamptz,
    CHECK (status <> 'available' OR completed_at IS NOT NULL)
);
CREATE INDEX snapshots_tenant_instance ON snapshots (tenant_id, instance_id, created_at DESC, id DESC);
CREATE INDEX snapshots_tenant_project ON snapshots (tenant_id, project_id);
CREATE INDEX snapshots_tenant_owner ON snapshots (tenant_id, owner_id);
CREATE INDEX snapshots_project_id ON snapshots (project_id);
CREATE INDEX snapshots_instance_id ON snapshots (instance_id);
CREATE INDEX snapshots_owner_id ON snapshots (owner_id);
CREATE INDEX snapshots_runtime_version_id ON snapshots (runtime_version_id);
CREATE INDEX snapshots_operation_id ON snapshots (operation_id);
CREATE INDEX snapshots_created_by ON snapshots (created_by);

ALTER TABLE snapshots ENABLE ROW LEVEL SECURITY;
ALTER TABLE snapshots FORCE ROW LEVEL SECURITY;
CREATE POLICY snapshots_scope ON snapshots USING (app_platform_scope() OR tenant_id = app_tenant_id());

-- +goose Down
DROP TABLE snapshots;
