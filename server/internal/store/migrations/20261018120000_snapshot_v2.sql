-- +goose Up
-- 快照格式 v2（需求文档 §5.3.7，D-058；M2 S6）：按内容切块、按实例去重、pack 文件直传。
-- 实例的快照密钥：同一实例的所有 v2 快照共用（才能跨快照识别相同的块），由主密钥信封封装；首次 v2 快照时生成。
ALTER TABLE agent_instances ADD COLUMN snapshot_key bytea;

-- format_version：1 为整体打包（D-055），2 为切块格式。v2 的 size_bytes 是本次新增的字节（新 pack 与索引），
-- referenced_bytes 是本快照引用的全部 pack 与索引的大小；index_bytes 是加密索引的大小。
ALTER TABLE snapshots
    ADD COLUMN format_version integer NOT NULL DEFAULT 1 CHECK (format_version IN (1, 2)),
    ADD COLUMN index_bytes bigint NOT NULL DEFAULT 0 CHECK (index_bytes >= 0),
    ADD COLUMN referenced_bytes bigint NOT NULL DEFAULT 0 CHECK (referenced_bytes >= 0);

-- pack 文件：实例的加密块容器，对象键 tenants/<租户>/instances/<实例>/packs/<名称>。名称由控制面分配（<快照>-<序号>），
-- 不含块 ID。实例清除后仍保留，直到引用它的快照都删除。
CREATE TABLE snapshot_packs (
    id          text PRIMARY KEY,
    tenant_id   text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    project_id  text NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    instance_id text NOT NULL REFERENCES agent_instances (id),
    -- 实例所有者：pack 计入其成员存储配额。
    owner_id    text NOT NULL REFERENCES users (id),
    object_key  text NOT NULL,
    size_bytes  bigint NOT NULL CHECK (size_bytes >= 0),
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX snapshot_packs_tenant_instance ON snapshot_packs (tenant_id, instance_id);
CREATE INDEX snapshot_packs_tenant_project ON snapshot_packs (tenant_id, project_id);
CREATE INDEX snapshot_packs_tenant_owner ON snapshot_packs (tenant_id, owner_id);
CREATE INDEX snapshot_packs_project_id ON snapshot_packs (project_id);
CREATE INDEX snapshot_packs_instance_id ON snapshot_packs (instance_id);
CREATE INDEX snapshot_packs_owner_id ON snapshot_packs (owner_id);
ALTER TABLE snapshot_packs ENABLE ROW LEVEL SECURITY;
ALTER TABLE snapshot_packs FORCE ROW LEVEL SECURITY;
CREATE POLICY snapshot_packs_scope ON snapshot_packs USING (app_platform_scope() OR tenant_id = app_tenant_id());

-- 快照引用的 pack（索引中出现的全部 pack）：删除快照时删除不再被引用的 pack。
CREATE TABLE snapshot_pack_refs (
    tenant_id   text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    snapshot_id text NOT NULL REFERENCES snapshots (id) ON DELETE CASCADE,
    pack_id     text NOT NULL REFERENCES snapshot_packs (id),
    created_at  timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (snapshot_id, pack_id)
);
CREATE INDEX snapshot_pack_refs_tenant_pack ON snapshot_pack_refs (tenant_id, pack_id);
CREATE INDEX snapshot_pack_refs_pack_id ON snapshot_pack_refs (pack_id);
ALTER TABLE snapshot_pack_refs ENABLE ROW LEVEL SECURITY;
ALTER TABLE snapshot_pack_refs FORCE ROW LEVEL SECURITY;
CREATE POLICY snapshot_pack_refs_scope ON snapshot_pack_refs USING (app_platform_scope() OR tenant_id = app_tenant_id());

-- +goose Down
DROP TABLE snapshot_pack_refs;
DROP TABLE snapshot_packs;
ALTER TABLE snapshots DROP COLUMN referenced_bytes, DROP COLUMN index_bytes, DROP COLUMN format_version;
ALTER TABLE agent_instances DROP COLUMN snapshot_key;
