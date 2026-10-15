-- +goose Up
-- 平台级资源，与 runtime_versions / platform_settings 一样不启用租户 RLS；service 只允许超级管理员写入。
-- 策略允许公开读取。00002 的默认授权赋予 opengent_app 读写权限；版本登记只追加，策略不可删除。
CREATE TABLE desktop_releases (
    id                 text PRIMARY KEY,
    version            text NOT NULL,
    channel            text NOT NULL CHECK (channel IN ('stable', 'beta')),
    platform           text NOT NULL CHECK (platform IN ('mac', 'win', 'linux')),
    arch               text NOT NULL,
    files              jsonb NOT NULL CHECK (jsonb_typeof(files) = 'array' AND jsonb_array_length(files) > 0),
    sha256             text NOT NULL CHECK (sha256 ~ '^[A-Fa-f0-9]{64}$'),
    staging_percentage integer NOT NULL DEFAULT 100 CHECK (staging_percentage BETWEEN 0 AND 100),
    created_by         text NOT NULL,
    created_at         timestamptz NOT NULL DEFAULT now(),
    updated_at         timestamptz NOT NULL DEFAULT now(),
    UNIQUE (channel, platform, arch, version)
);
CREATE INDEX desktop_releases_created ON desktop_releases (created_at DESC, id DESC);
CREATE INDEX desktop_releases_channel_created ON desktop_releases (channel, created_at DESC, id DESC);
REVOKE UPDATE, DELETE ON desktop_releases FROM opengent_app;

CREATE TABLE desktop_channel_policies (
    channel             text PRIMARY KEY CHECK (channel IN ('stable', 'beta')),
    recommended_version text NOT NULL DEFAULT '',
    minimum_version     text NOT NULL DEFAULT '',
    updated_by          text NOT NULL DEFAULT '',
    created_at          timestamptz NOT NULL DEFAULT now(),
    updated_at          timestamptz NOT NULL DEFAULT now()
);
INSERT INTO desktop_channel_policies (channel) VALUES ('stable'), ('beta');
REVOKE DELETE ON desktop_channel_policies FROM opengent_app;

-- +goose Down
DROP TABLE desktop_channel_policies;
DROP TABLE desktop_releases;
