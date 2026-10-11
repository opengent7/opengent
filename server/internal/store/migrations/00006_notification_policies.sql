-- +goose Up
-- 站内通知（M1a 任务 A8）：原策略只允许以接收人身份写入，但通知通常由他人的操作产生
-- （例如管理员把用户加入租户）。读取与标记已读仍只限接收人本人；写入允许在同一租户作用域内为该租户的通知创建。
DROP POLICY notifications_scope ON notifications;
CREATE POLICY notifications_read ON notifications FOR SELECT
    USING (app_platform_scope() OR user_id = app_user_id());
CREATE POLICY notifications_update ON notifications FOR UPDATE
    USING (app_platform_scope() OR user_id = app_user_id());
CREATE POLICY notifications_insert ON notifications FOR INSERT
    WITH CHECK (app_platform_scope() OR user_id = app_user_id() OR (tenant_id IS NOT NULL AND tenant_id = app_tenant_id()));

-- +goose Down
DROP POLICY notifications_insert ON notifications;
DROP POLICY notifications_update ON notifications;
DROP POLICY notifications_read ON notifications;
CREATE POLICY notifications_scope ON notifications USING (app_platform_scope() OR user_id = app_user_id());
