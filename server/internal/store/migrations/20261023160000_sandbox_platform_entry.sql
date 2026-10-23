-- +goose Up
-- 沙箱目标的平台入口（D-080，plan-e2b-public-relay.md PR3）：direct 为实例直连平台公布的注册 / Hub / 代换地址（默认）；
-- relay 为经部署配置的公网中继地址（tunnel.relay_entry）。只影响之后新建的沙箱。
ALTER TABLE target_sandbox_configs
    ADD COLUMN platform_entry text NOT NULL DEFAULT 'direct' CHECK (platform_entry IN ('direct', 'relay'));
-- 实例的沙箱创建时使用的入口：沙箱的环境变量与出站放行在创建时确定，暂停后恢复沿用原入口；为空表示尚未确定（新实例，
-- 或重建 / 恢复归档清除放置之后），下一次启动时取目标当前的入口并记录。节点型目标的实例始终为空。
-- 向前兼容：只加列；上一版本不读写这两列。
ALTER TABLE agent_instances
    ADD COLUMN platform_entry text CHECK (platform_entry IN ('direct', 'relay'));

-- +goose Down
ALTER TABLE agent_instances DROP COLUMN platform_entry;
ALTER TABLE target_sandbox_configs DROP COLUMN platform_entry;
