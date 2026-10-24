-- +goose Up
-- 外部连接的专属后端级别（dedicated）的隔离条件（plan-model-gateway-plugins.md §6.1.1，PR E.5；产品决定见 用户待确认下.md 第 158、165 项）：
--
-- 1. model_gateway_plugins.allow_dedicated_management：超级管理员按插件打开"允许专属管理"（默认关）。关闭时任何连接都不具备 dedicated
--    级别（已保存为 dedicated 的连接保留设置，读取返回 isolation_required）。
-- 2. model_gateway_providers.dedicated_attested_by / dedicated_attested_at：租户管理员输入连接名确认"该后端只服务本租户"的人与时间；
--    离开 dedicated 时清空，修改地址时须重新确认。没有确认的连接不具备 dedicated 级别。
-- 3. og_backend_host_key 与生成列 inference_host_key / management_host_key：推理 / 管理地址归一后的 `主机:端口`（与 Go 的
--    domain.BackendHostKey 逐字相同，集成测试比对），供跨租户唯一性检查（平台作用域、只读、只返回是否冲突）按索引查找。
--    management_backend_key：dedicated 级别探测时后端报告的对外地址归一后的键（New API server_address、Sub2API api_base_url），
--    用于发现经不同 DNS 名指向同一后端的连接；非秘密。唯一性检查是尽力而为（别名、IP 与端口不同的写法可以绕过）。
-- +goose StatementBegin
CREATE FUNCTION og_backend_host_key(url text) RETURNS text
LANGUAGE sql IMMUTABLE PARALLEL SAFE AS $$
    SELECT CASE
        WHEN m IS NULL OR m[2] = '' OR rtrim(m[2], '.') = '' THEN ''
        ELSE lower(rtrim(m[2], '.')) || ':' ||
             coalesce(nullif(m[3], ''), CASE WHEN lower(m[1]) = 'https' THEN '443' ELSE '80' END)
    END
    FROM (SELECT regexp_match(url, '^([A-Za-z][A-Za-z0-9+.-]*)://(?:[^@/?#]*@)?(\[[^]]*\]|[^:/?#]*)(?::([0-9]*))?') AS m) s
$$;
-- +goose StatementEnd

ALTER TABLE model_gateway_plugins ADD COLUMN allow_dedicated_management boolean NOT NULL DEFAULT false;

ALTER TABLE model_gateway_providers
    ADD COLUMN dedicated_attested_by text,
    ADD COLUMN dedicated_attested_at timestamptz,
    ADD COLUMN management_backend_key text NOT NULL DEFAULT '' CHECK (length(management_backend_key) <= 300),
    ADD COLUMN inference_host_key text GENERATED ALWAYS AS (og_backend_host_key(inference_base_url)) STORED,
    ADD COLUMN management_host_key text GENERATED ALWAYS AS (og_backend_host_key(management_base_url)) STORED,
    ADD CONSTRAINT model_gateway_providers_dedicated_attestation CHECK ((dedicated_attested_by IS NULL) = (dedicated_attested_at IS NULL));

-- 跨租户唯一性检查（平台作用域）按键查找；空键不参与。
CREATE INDEX model_gateway_providers_inference_host_key ON model_gateway_providers (inference_host_key) WHERE inference_host_key <> '';
CREATE INDEX model_gateway_providers_management_host_key ON model_gateway_providers (management_host_key) WHERE management_host_key <> '';
CREATE INDEX model_gateway_providers_backend_key ON model_gateway_providers (management_backend_key) WHERE management_backend_key <> '';

-- +goose Down
DROP INDEX model_gateway_providers_backend_key;
DROP INDEX model_gateway_providers_management_host_key;
DROP INDEX model_gateway_providers_inference_host_key;
ALTER TABLE model_gateway_providers
    DROP CONSTRAINT model_gateway_providers_dedicated_attestation,
    DROP COLUMN management_host_key,
    DROP COLUMN inference_host_key,
    DROP COLUMN management_backend_key,
    DROP COLUMN dedicated_attested_at,
    DROP COLUMN dedicated_attested_by;
ALTER TABLE model_gateway_plugins DROP COLUMN allow_dedicated_management;
DROP FUNCTION og_backend_host_key(text);
