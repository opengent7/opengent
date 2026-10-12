-- +goose Up
-- 事件流的访问权变化（M1b 审查修复）：成员关系、项目成员、用户状态与租户状态变化时，在提交时向事件频道发送
-- access.changed 通知（不落表）。与实例事件同一频道，保证订阅者先收到权限变化再收到之后的实例事件；
-- 事件流据此立即重新计算可见范围，而不必为每个事件查询数据库。
-- +goose StatementBegin
CREATE FUNCTION og_notify_access(p_tenant text, p_user text) RETURNS void LANGUAGE sql AS $$
    SELECT pg_notify('og_events', jsonb_build_object('type', 'access.changed', 'tenant_id', p_tenant, 'user_id', p_user)::text)
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION og_membership_changed() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    r record;
BEGIN
    -- 只有新增、删除，或角色与状态变化影响访问权（例如 last_active_at 的更新不通知）。
    IF TG_OP = 'UPDATE' AND to_jsonb(NEW) ->> 'role' IS NOT DISTINCT FROM to_jsonb(OLD) ->> 'role'
       AND to_jsonb(NEW) ->> 'status' IS NOT DISTINCT FROM to_jsonb(OLD) ->> 'status' THEN
        RETURN NULL;
    END IF;
    r := CASE WHEN TG_OP = 'DELETE' THEN OLD ELSE NEW END;
    PERFORM og_notify_access(r.tenant_id, r.user_id);
    RETURN NULL;
END
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION og_user_access_changed() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.status IS DISTINCT FROM OLD.status OR NEW.is_super_admin IS DISTINCT FROM OLD.is_super_admin THEN
        PERFORM og_notify_access(NULL, NEW.id);
    END IF;
    RETURN NULL;
END
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION og_tenant_access_changed() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.status IS DISTINCT FROM OLD.status THEN
        PERFORM og_notify_access(NEW.id, NULL);
    END IF;
    RETURN NULL;
END
$$;
-- +goose StatementEnd

CREATE TRIGGER memberships_access AFTER INSERT OR UPDATE OR DELETE ON memberships
    FOR EACH ROW EXECUTE FUNCTION og_membership_changed();
CREATE TRIGGER project_members_access AFTER INSERT OR UPDATE OR DELETE ON project_members
    FOR EACH ROW EXECUTE FUNCTION og_membership_changed();
CREATE TRIGGER users_access AFTER UPDATE ON users
    FOR EACH ROW EXECUTE FUNCTION og_user_access_changed();
CREATE TRIGGER tenants_access AFTER UPDATE ON tenants
    FOR EACH ROW EXECUTE FUNCTION og_tenant_access_changed();

-- +goose Down
DROP TRIGGER tenants_access ON tenants;
DROP TRIGGER users_access ON users;
DROP TRIGGER project_members_access ON project_members;
DROP TRIGGER memberships_access ON memberships;
DROP FUNCTION og_tenant_access_changed();
DROP FUNCTION og_user_access_changed();
DROP FUNCTION og_membership_changed();
DROP FUNCTION og_notify_access(text, text);
