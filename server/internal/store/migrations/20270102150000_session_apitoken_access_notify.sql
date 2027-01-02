-- +goose Up
-- 会话与个人/服务账号 API Token 失效通知：吊销、缩短过期时间、变更 API Token 作用域或删除未过期凭据时
-- 向 og_events 发送 access.changed 通知，使打开的 SSE 事件流立即复核权限并关闭或重同步，
-- 避免清理已过期或已吊销记录时产生无关广播，也避免 TouchApiToken (last_used_at) 触发通知。
-- +goose StatementBegin
CREATE FUNCTION og_session_access_changed() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN
        IF OLD.revoked_at IS NULL AND OLD.expires_at > now() THEN
            PERFORM og_notify_access(NULL, OLD.user_id);
        END IF;
        RETURN NULL;
    END IF;
    IF OLD.revoked_at IS NULL AND OLD.expires_at > now()
       AND (NEW.revoked_at IS NOT NULL
            OR NEW.expires_at < OLD.expires_at
            OR NEW.user_id IS DISTINCT FROM OLD.user_id
            OR NEW.family_id IS DISTINCT FROM OLD.family_id) THEN
        PERFORM og_notify_access(NULL, OLD.user_id);
    END IF;
    RETURN NULL;
END
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION og_api_token_access_changed() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN
        IF OLD.revoked_at IS NULL AND (OLD.expires_at IS NULL OR OLD.expires_at > now()) THEN
            PERFORM og_notify_access(NULL, OLD.user_id);
        END IF;
        RETURN NULL;
    END IF;
    IF OLD.revoked_at IS NULL AND (OLD.expires_at IS NULL OR OLD.expires_at > now())
       AND (NEW.revoked_at IS NOT NULL
            OR NEW.scopes IS DISTINCT FROM OLD.scopes
            OR NEW.user_id IS DISTINCT FROM OLD.user_id
            OR (NEW.expires_at IS NOT NULL AND (OLD.expires_at IS NULL OR NEW.expires_at < OLD.expires_at))) THEN
        PERFORM og_notify_access(NULL, OLD.user_id);
    END IF;
    RETURN NULL;
END
$$;
-- +goose StatementEnd

CREATE TRIGGER auth_sessions_access AFTER UPDATE OR DELETE ON auth_sessions
    FOR EACH ROW EXECUTE FUNCTION og_session_access_changed();
CREATE TRIGGER api_tokens_access AFTER UPDATE OR DELETE ON api_tokens
    FOR EACH ROW EXECUTE FUNCTION og_api_token_access_changed();

-- +goose Down
DROP TRIGGER api_tokens_access ON api_tokens;
DROP TRIGGER auth_sessions_access ON auth_sessions;
DROP FUNCTION og_api_token_access_changed();
DROP FUNCTION og_session_access_changed();
