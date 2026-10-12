-- +goose Up
-- 三级配额的管理（M1b 任务 G3，需求文档 §6.6、§10.2.8）：租户上限仍由套餐与超级管理员的覆盖决定；
-- 租户管理员维护成员默认配额（覆盖套餐给出的默认值）与单个成员的配额；项目配额沿用 projects.quota_overrides。
ALTER TABLE tenants ADD COLUMN member_quota_defaults jsonb NOT NULL DEFAULT '{}';
ALTER TABLE memberships ADD COLUMN quota_overrides jsonb NOT NULL DEFAULT '{}';

-- +goose Down
ALTER TABLE memberships DROP COLUMN quota_overrides;
ALTER TABLE tenants DROP COLUMN member_quota_defaults;
