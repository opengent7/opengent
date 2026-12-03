-- name: CreateBrandAsset :one
INSERT INTO brand_assets (id, tenant_id, content_type, data, size_bytes, sha256, created_by)
VALUES ($1, $2, $3, $4, $5, $6, $7)
RETURNING id, tenant_id, content_type, size_bytes, sha256, created_by, created_at, updated_at;

-- name: GetBrandAsset :one
-- scope: public 品牌资源按 ID 公开读取（登录页等未登录页面使用）。
-- 公开读取（RLS 对读取不限制）。
SELECT * FROM brand_assets WHERE id = $1;

-- name: GetTenantBrandAssetMeta :one
-- 设置租户品牌时校验 Logo 属于本租户。
SELECT id FROM brand_assets WHERE tenant_id = $1 AND id = $2;

-- name: GetPlatformBrandAssetMeta :one
-- scope: platform 校验平台级品牌素材（tenant_id IS NULL）。
-- 设置平台品牌时校验 Logo 是平台素材。
SELECT id FROM brand_assets WHERE tenant_id IS NULL AND id = $1;
