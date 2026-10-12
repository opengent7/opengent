-- +goose Up
-- 品牌素材（M1b G6，需求文档 §6.8.5、§10.2.12）：租户与平台的 Logo 图片。存放在 PostgreSQL 并限制大小
-- （与 M1b 的 Skill 包存储方式一致，M2 引入对象存储后再迁移）。tenant_id 为空表示平台素材。
-- 素材按 ID 公开读取（未登录的登录页也要显示品牌），因此读取不受租户限制；写入受作用域限制。
CREATE TABLE brand_assets (
    id           text PRIMARY KEY,
    tenant_id    text REFERENCES tenants (id) ON DELETE CASCADE,
    content_type text NOT NULL CHECK (content_type IN ('image/png', 'image/jpeg', 'image/webp')),
    data         bytea NOT NULL,
    size_bytes   bigint NOT NULL,
    sha256       text NOT NULL,
    created_by   text NOT NULL,
    created_at   timestamptz NOT NULL DEFAULT now(),
    updated_at   timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX brand_assets_tenant_created ON brand_assets (tenant_id, created_at DESC);

ALTER TABLE brand_assets ENABLE ROW LEVEL SECURITY;
ALTER TABLE brand_assets FORCE ROW LEVEL SECURITY;
CREATE POLICY brand_assets_read ON brand_assets FOR SELECT USING (true);
CREATE POLICY brand_assets_insert ON brand_assets FOR INSERT
    WITH CHECK ((tenant_id IS NULL AND app_platform_scope()) OR (tenant_id IS NOT NULL AND (app_platform_scope() OR tenant_id = app_tenant_id())));
CREATE POLICY brand_assets_delete ON brand_assets FOR DELETE
    USING ((tenant_id IS NULL AND app_platform_scope()) OR (tenant_id IS NOT NULL AND (app_platform_scope() OR tenant_id = app_tenant_id())));
-- 素材不可变：内容变化时上传新素材（新 ID），因此可以长期缓存。
REVOKE UPDATE ON brand_assets FROM opengent_app;

-- +goose Down
DROP TABLE brand_assets;
