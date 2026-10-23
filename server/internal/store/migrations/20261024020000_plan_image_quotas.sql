-- +goose Up
-- 套餐的自定义镜像配额移出 default_quotas（待确认第 94 项）。20261023150000_custom_images 把 custom_images、image_storage_gib、
-- image_build_minutes 写进了 plans.default_quotas，而早于它的 server 以严格模式（拒绝未知键）解析该列：滚动升级窗口内
-- 旧 server 的 GET /tenants/{tenant}、新建项目等接口返回 500。这三项改存 image_quotas（旧 server 不读取这一列），生效配额 =
-- default_quotas 叠加 image_quotas（domain.ParsePlanQuotas），接口返回与之前相同。
-- 三项原样移动，不区分迁移写入的默认值（10 / 20 / 600）与超级管理员之后修改的值，不丢失也不改变任何配额。
-- 租户、项目与成员的配额覆盖不在此列：迁移与默认值都没有向它们写入新键，只有管理员在新版本中设置的覆盖才包含新键。
ALTER TABLE plans ADD COLUMN image_quotas jsonb NOT NULL DEFAULT '{}';
UPDATE plans
SET image_quotas = jsonb_strip_nulls(jsonb_build_object(
        'custom_images', default_quotas -> 'custom_images',
        'image_storage_gib', default_quotas -> 'image_storage_gib',
        'image_build_minutes', default_quotas -> 'image_build_minutes')),
    default_quotas = default_quotas - 'custom_images' - 'image_storage_gib' - 'image_build_minutes';

-- +goose Down
-- 合并回 default_quotas（image_quotas 中的项优先，与读取时相同），恢复迁移前的形态。
UPDATE plans SET default_quotas = default_quotas || image_quotas WHERE image_quotas <> '{}';
ALTER TABLE plans DROP COLUMN image_quotas;
