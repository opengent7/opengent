-- +goose Up
-- 自定义镜像的管理开关（产品负责人 2026-10-24，待确认第 41–88 项中与镜像相关的项）。租户开关与平台开关分别保存在已有的
-- tenants.image_policy 与 platform_settings.image_build（jsonb，缺省键取默认值），这里只增加需要独立列的三项：
--
-- 1. projects.standard_image_choice（第 77 项）：项目或租户设置了默认镜像时，项目成员能否在创建实例时显式选择平台标准镜像。
--    默认 false（已确认的行为）；项目管理员与租户管理员不受限制。
-- 2. target_nodes.node_settings_hash（第 78 项）：最近一次下发到节点的节点设置（镜像回收阈值）的摘要。节点重连时清空，
--    由出站同步任务按摘要补发（与 egress_policy_hash 相同）。
-- 3. platform_settings.image_build_service_on（第 88 项）：最近一次启动时构建服务是否开启。启动时由关闭变为开启的那个副本
--    （条件更新）按平台设置对已存在的 K8s 凭据告警补发一次通知。
ALTER TABLE projects ADD COLUMN standard_image_choice boolean NOT NULL DEFAULT false;
ALTER TABLE target_nodes ADD COLUMN node_settings_hash text NOT NULL DEFAULT '';
ALTER TABLE platform_settings ADD COLUMN image_build_service_on boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE platform_settings DROP COLUMN image_build_service_on;
ALTER TABLE target_nodes DROP COLUMN node_settings_hash;
ALTER TABLE projects DROP COLUMN standard_image_choice;
