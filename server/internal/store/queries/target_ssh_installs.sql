-- name: CreateSSHInstall :one
INSERT INTO target_ssh_installs (id, tenant_id, target_id, host, port, username, auth_method, credential_enc, keep_credential,
                                 host_key_fingerprint, status, created_by)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, 'pending', $11)
RETURNING *;

-- name: GetSSHInstall :one
SELECT * FROM target_ssh_installs WHERE tenant_id = $1 AND target_id = $2 AND id = $3;

-- name: LatestSSHInstallFingerprint :one
-- 同一目标同一主机最近记录的主机密钥指纹（重装时校验）。
SELECT host_key_fingerprint FROM target_ssh_installs
WHERE tenant_id = $1 AND target_id = $2 AND host = $3 AND port = $4 AND host_key_fingerprint <> ''
ORDER BY created_at DESC LIMIT 1;

-- name: CountRunningSSHInstalls :one
SELECT count(*) FROM target_ssh_installs WHERE tenant_id = $1 AND target_id = $2 AND status IN ('pending', 'running');

-- name: StartSSHInstall :exec
UPDATE target_ssh_installs SET status = 'running', updated_at = now() WHERE tenant_id = $1 AND id = $2;

-- name: SetSSHInstallFingerprint :exec
UPDATE target_ssh_installs SET host_key_fingerprint = $3, updated_at = now() WHERE tenant_id = $1 AND id = $2;

-- name: FinishSSHInstall :exec
-- 结束安装：不保留凭据时同时删除密文。
UPDATE target_ssh_installs
SET status = sqlc.arg('status'), error = sqlc.arg('error'), output = sqlc.arg('output'), finished_at = now(), updated_at = now(),
    credential_enc = CASE WHEN keep_credential THEN credential_enc ELSE NULL END
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id');

-- name: FailStaleSSHInstalls :exec
-- scope: platform 定期把超时的 SSH 安装标为失败。
-- 控制面重启等原因中断、超过时限仍未结束的安装标记为失败（并删除不保留的凭据）。
UPDATE target_ssh_installs
SET status = 'failed', error = 'the installation was interrupted', finished_at = now(), updated_at = now(),
    credential_enc = CASE WHEN keep_credential THEN credential_enc ELSE NULL END
WHERE status IN ('pending', 'running') AND updated_at < sqlc.arg('before');
