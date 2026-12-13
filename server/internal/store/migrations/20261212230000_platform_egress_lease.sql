-- +goose Up
-- 按实例跨副本同步租约与单调围栏版本号：在不长占数据库连接的前提下串行化同一实例的外部平台原生出站策略推送，
-- 并在迟到写入发生时递增 lease_version 使在途提交失效，防止远端与数据库永久不一致。
ALTER TABLE instance_platform_egress
    ADD COLUMN lease_owner text,
    ADD COLUMN lease_until timestamptz,
    ADD COLUMN lease_version bigint NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE instance_platform_egress
    DROP COLUMN lease_version,
    DROP COLUMN lease_until,
    DROP COLUMN lease_owner;
