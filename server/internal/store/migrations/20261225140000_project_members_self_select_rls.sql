-- +goose Up
-- 用户作用域在 /me 路径下需要跨租户判断自己在各租户是否担任项目管理员（10WH PR 11）。
-- 仅开放 SELECT 策略允许读取自己的 project_members 行；INSERT/UPDATE/DELETE 仍严格受现有
-- project_members_scope（app_platform_scope() OR tenant_id = app_tenant_id()）限制。
CREATE POLICY project_members_self_select_scope ON project_members FOR SELECT
    USING (user_id = app_user_id());

-- 覆盖 (user_id, tenant_id) 上的 project_admin 存在性查询，避免对普通项目成员行回表扫描。
CREATE INDEX project_members_admin_user_tenant
    ON project_members (user_id, tenant_id)
    WHERE role = 'project_admin';

-- +goose Down
DROP INDEX IF EXISTS project_members_admin_user_tenant;
DROP POLICY IF EXISTS project_members_self_select_scope ON project_members;
