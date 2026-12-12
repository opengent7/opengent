-- +goose Up
-- 模块化 Runtime CLI 层顺序与按需合成变体基座缓存表（D-143）。
-- 平台级资源（无 tenant_id，与 runtime_versions 一致）；新增列均带默认值，向前兼容上一版本控制面。

ALTER TABLE runtime_versions
    ADD COLUMN cli_order text[] NOT NULL DEFAULT '{}'::text[];

CREATE TABLE runtime_version_variants (
    runtime_version_id text NOT NULL REFERENCES runtime_versions (id) ON DELETE CASCADE,
    variant_key        text NOT NULL CHECK (variant_key ~ '^[a-z0-9][a-z0-9+-]{0,127}$'),
    platform           text NOT NULL CHECK (platform IN ('linux/amd64', 'linux/arm64')),
    image_ref          text NOT NULL CHECK (image_ref ~ '^[^@[:space:]]+@sha256:[0-9a-f]{64}$'),
    installed_clis     jsonb NOT NULL DEFAULT '{}'::jsonb,
    features           text[] NOT NULL DEFAULT '{}'::text[],
    created_at         timestamptz NOT NULL DEFAULT now(),
    updated_at         timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (runtime_version_id, variant_key, platform)
);

-- +goose Down
DROP TABLE runtime_version_variants;
ALTER TABLE runtime_versions DROP COLUMN cli_order;
