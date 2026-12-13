-- +goose Up
-- 数据库写入层强制串行校验单租户同时活跃构建数上限（queued -> preparing），
-- 覆盖滚动升级窗口内尚未感知新队列/新应用层锁的 N-1 控制面写入路径：超额时返回 NULL 使 ClaimImageBuild 返回 0 行（pgx.ErrNoRows），
-- 与 N-1 及 N 控制面的并发抢占语义完全兼容。
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION enforce_tenant_image_build_concurrency() RETURNS trigger AS $$
DECLARE
    raw_limit text;
    max_concurrent integer := 1;
    active_count integer;
BEGIN
    IF OLD.status = 'queued' AND NEW.status = 'preparing' THEN
        PERFORM pg_advisory_xact_lock(hashtextextended('opengent.image_builds:' || NEW.tenant_id, 0));

        SELECT image_build ->> 'max_concurrent_per_tenant'
        INTO raw_limit
        FROM platform_settings
        WHERE id = 'default';

        IF raw_limit IS NOT NULL AND raw_limit ~ '^[0-9]{1,9}$' AND raw_limit::integer > 0 THEN
            max_concurrent := raw_limit::integer;
        END IF;

        SELECT count(*)::integer INTO active_count
        FROM custom_image_builds
        WHERE tenant_id = NEW.tenant_id
          AND status IN ('preparing', 'building', 'scanning', 'publishing');

        IF active_count >= max_concurrent THEN
            RETURN NULL;
        END IF;
    END IF;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd

DROP TRIGGER IF EXISTS custom_image_builds_concurrency_guard ON custom_image_builds;
CREATE TRIGGER custom_image_builds_concurrency_guard
    BEFORE UPDATE OF status ON custom_image_builds
    FOR EACH ROW
    EXECUTE FUNCTION enforce_tenant_image_build_concurrency();

-- +goose Down
DROP TRIGGER IF EXISTS custom_image_builds_concurrency_guard ON custom_image_builds;
DROP FUNCTION IF EXISTS enforce_tenant_image_build_concurrency();
