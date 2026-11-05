-- +goose Up
-- 成员自助 SSH 机器（D-092，产品负责人 2026-11-04 第 380、382 项）：
-- 1. 规格开关 allow_member_ssh_targets：开启的规格，实例可以放到所有者自己的 SSH 机器上，不受 allowed_target_types 限制。
ALTER TABLE instance_classes ADD COLUMN allow_member_ssh_targets boolean NOT NULL DEFAULT false;
-- 2. 成员发起的 SSH 代装不保存连接信息（主机、端口、用户名只在成员客户端本地），安装记录中这些列为空、port 为 0。
ALTER TABLE target_ssh_installs DROP CONSTRAINT target_ssh_installs_port_check;
ALTER TABLE target_ssh_installs ADD CONSTRAINT target_ssh_installs_port_check CHECK (port BETWEEN 0 AND 65535);
-- 3. 删除账号即清理其机器与节点（实例在账号删除前已不存在：agent_instances.owner_id 不级联）。
ALTER TABLE execution_targets DROP CONSTRAINT execution_targets_owner_id_fkey;
ALTER TABLE execution_targets ADD CONSTRAINT execution_targets_owner_id_fkey
    FOREIGN KEY (owner_id) REFERENCES users (id) ON DELETE CASCADE;

-- +goose Down
ALTER TABLE execution_targets DROP CONSTRAINT execution_targets_owner_id_fkey;
ALTER TABLE execution_targets ADD CONSTRAINT execution_targets_owner_id_fkey
    FOREIGN KEY (owner_id) REFERENCES users (id) ON DELETE SET NULL;
-- 旧版本要求 port 在 1–65535：没有连接信息的成员安装记录无法表达，删除这些记录（只是安装历史）。
DELETE FROM target_ssh_installs WHERE port = 0;
ALTER TABLE target_ssh_installs DROP CONSTRAINT target_ssh_installs_port_check;
ALTER TABLE target_ssh_installs ADD CONSTRAINT target_ssh_installs_port_check CHECK (port BETWEEN 1 AND 65535);
ALTER TABLE instance_classes DROP COLUMN allow_member_ssh_targets;
