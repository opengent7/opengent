-- +goose Up
-- 出站拦截记录（M1b N5，需求文档 §8.6.7"可观测"）：节点合并后上报，保存 7 天。只含目标，不含内容。
CREATE TABLE egress_blocks (
    id            text PRIMARY KEY,
    tenant_id     text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    project_id    text NOT NULL,
    instance_id   text NOT NULL,
    owner_id      text NOT NULL,
    host          text NOT NULL DEFAULT '',
    addr          text NOT NULL DEFAULT '',
    port          integer NOT NULL DEFAULT 0,
    reason        text NOT NULL,
    count         integer NOT NULL DEFAULT 1,
    first_seen_at timestamptz NOT NULL,
    last_seen_at  timestamptz NOT NULL,
    created_at    timestamptz NOT NULL DEFAULT now(),
    updated_at    timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX egress_blocks_tenant_seen ON egress_blocks (tenant_id, last_seen_at DESC, id DESC);
CREATE INDEX egress_blocks_tenant_instance ON egress_blocks (tenant_id, instance_id, last_seen_at DESC);
CREATE INDEX egress_blocks_created_at ON egress_blocks (created_at);

ALTER TABLE egress_blocks ENABLE ROW LEVEL SECURITY;
ALTER TABLE egress_blocks FORCE ROW LEVEL SECURITY;
CREATE POLICY egress_blocks_scope ON egress_blocks USING (app_platform_scope() OR tenant_id = app_tenant_id());

-- +goose Down
DROP TABLE egress_blocks;
