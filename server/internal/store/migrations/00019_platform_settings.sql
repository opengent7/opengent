-- +goose Up
-- 系统设置中可在界面修改的部分（M1b G6，需求文档 §10.2.12）：平台品牌、平台默认语言与时区。单行表。
-- 不属于任何租户，与 plans 一样不启用 RLS；只有超级管理员能修改（service 层授权），平台品牌公开读取。
CREATE TABLE platform_settings (
    id               text PRIMARY KEY DEFAULT 'default' CHECK (id = 'default'),
    branding         jsonb NOT NULL DEFAULT '{}',
    default_locale   text NOT NULL DEFAULT 'zh-CN' CHECK (default_locale IN ('zh-CN', 'en-US')),
    default_timezone text NOT NULL DEFAULT 'Asia/Shanghai',
    created_at       timestamptz NOT NULL DEFAULT now(),
    updated_at       timestamptz NOT NULL DEFAULT now()
);
INSERT INTO platform_settings (id) VALUES ('default');
REVOKE DELETE ON platform_settings FROM opengent_app;

-- +goose Down
DROP TABLE platform_settings;
