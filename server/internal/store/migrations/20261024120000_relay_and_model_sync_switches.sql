-- +goose Up
-- 已确认的中继与模型同步默认行为改为管理员开关（产品负责人 2026-10-24，确认事项 34/53、47、49、54）。默认值保持原行为；
-- 向前兼容：只加列与新表，上一版本不读写它们。

-- 平台的中继设置（超级管理员）：谁可以为沙箱目标选择平台入口（platform_entry_chooser）、中继证书在线续期方式（cert_renewal）。
-- 结构不固定的设置放在 JSONB，读取时宽松解析（未知或无效取值按默认值），由 domain.ParseRelaySettings 处理。
ALTER TABLE platform_settings ADD COLUMN relay jsonb NOT NULL DEFAULT '{}';

-- 套餐是否允许租户管理员为沙箱目标选择公网中继（只在 platform_entry_chooser = by_plan 时生效，中继带宽由平台承担）。
ALTER TABLE plans ADD COLUMN allow_relay boolean NOT NULL DEFAULT false;

-- 修改沙箱目标的平台入口后已有实例的处理：keep_until_rebuild（默认，重建前沿用原入口）/ rebuild_on_next_wake（下一次启动或
-- 唤醒时自动重建到新入口，先做重建前快照）。
ALTER TABLE target_sandbox_configs
    ADD COLUMN platform_entry_migration text NOT NULL DEFAULT 'keep_until_rebuild'
        CHECK (platform_entry_migration IN ('keep_until_rebuild', 'rebuild_on_next_wake'));

-- 模型目录同步：上游列表为空时也按"上游下线自动停用"停用条目（默认否）；自动停用时另发邮件给租户管理员（默认否，站内通知始终发送）。
-- 列表被截断（超过 500 个）时始终不停用，不可配置。
ALTER TABLE model_gateway_providers
    ADD COLUMN disable_on_empty_list boolean NOT NULL DEFAULT false,
    ADD COLUMN notify_email boolean NOT NULL DEFAULT false;

-- 中继证书的续期申请（cert_renewal = manual）：Gateway 收到中继的续期请求时登记待确认的申请，超级管理员批准后，中继下一次
-- 请求（每小时）时签发。平台级，与 platform_settings 一样不启用租户 RLS；00002 的默认授权赋予 opengent_app 读写权限，
-- 只保留历史，不能删除。每个中继同时只有一条未结束的申请（pending / approved）。
CREATE TABLE relay_cert_renewals (
    id                 text PRIMARY KEY,
    relay_name         text NOT NULL,
    spki_sha256        text NOT NULL,
    status             text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'approved', 'rejected', 'issued')),
    current_not_after  timestamptz,
    request_count      integer NOT NULL DEFAULT 1,
    last_requested_at  timestamptz NOT NULL,
    requested_by       text NOT NULL DEFAULT '',
    decided_by         text REFERENCES users (id) ON DELETE SET NULL,
    decided_at         timestamptz,
    issued_serial      text NOT NULL DEFAULT '',
    issued_not_after   timestamptz,
    created_at         timestamptz NOT NULL DEFAULT now(),
    updated_at         timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX relay_cert_renewals_open ON relay_cert_renewals (relay_name) WHERE status IN ('pending', 'approved');
CREATE INDEX relay_cert_renewals_created ON relay_cert_renewals (created_at DESC, id DESC);
CREATE INDEX relay_cert_renewals_decided_by ON relay_cert_renewals (decided_by);
REVOKE DELETE ON relay_cert_renewals FROM opengent_app;

-- +goose Down
DROP TABLE relay_cert_renewals;
ALTER TABLE model_gateway_providers DROP COLUMN notify_email, DROP COLUMN disable_on_empty_list;
ALTER TABLE target_sandbox_configs DROP COLUMN platform_entry_migration;
ALTER TABLE plans DROP COLUMN allow_relay;
ALTER TABLE platform_settings DROP COLUMN relay;
