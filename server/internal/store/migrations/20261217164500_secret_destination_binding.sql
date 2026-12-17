-- +goose Up
-- D-150: 凭据目标绑定与信封 AAD 升级（向后兼容旧版本：历史密文保持 aad_version=0，新写/轮换按目标签发 aad_version=1）。
ALTER TABLE secrets
  ADD COLUMN bound_destination text NOT NULL DEFAULT '',
  ADD COLUMN aad_version smallint NOT NULL DEFAULT 0;

ALTER TABLE secrets
  ADD CONSTRAINT secrets_aad_version_check CHECK (aad_version IN (0, 1)),
  ADD CONSTRAINT secrets_aad_destination_check CHECK (aad_version = 0 OR bound_destination <> '');

-- D-150: 允许跨目标改址显式 discard_credentials=true 时将停用账户清空凭据（仍禁止启用无凭据 api_key 账户）。
ALTER TABLE model_gateway_accounts
  DROP CONSTRAINT model_gateway_accounts_check1,
  ADD CONSTRAINT model_gateway_accounts_check1
    CHECK (auth_kind <> 'api_key' OR status = 'disabled' OR secret_id IS NOT NULL OR external_account_ref <> '');

SELECT set_config('app.platform_scope', 'on', true);

-- 1. 回填兼容单连接模型供应商（仅当同一 secret_id 对应唯一无冲突且无转义/非 ASCII 的规范目标时回填）。
WITH provider_urls AS (
  SELECT
    tenant_id,
    secret_id,
    CASE
      WHEN btrim(base_url) <> '' THEN btrim(base_url)
      WHEN type = 'anthropic' THEN 'https://api.anthropic.com'
      ELSE 'https://api.openai.com/v1'
    END AS raw_url
  FROM model_providers
  WHERE secret_id IS NOT NULL
    AND (
      btrim(base_url) = ''
      OR btrim(base_url) ~* '^https?://[a-z0-9.-]+(:[0-9]+)?(/[A-Za-z0-9._~!$&''()*+,;=:@/-]*)?$'
    )
),
provider_parts AS (
  SELECT
    tenant_id,
    secret_id,
    lower((regexp_match(raw_url, '^(https?)://', 'i'))[1]) AS scheme,
    rtrim(lower((regexp_match(raw_url, '^https?://([^/:]+)', 'i'))[1]), '.') AS host,
    coalesce((regexp_match(raw_url, '^https?://[^/:]+:([0-9]+)', 'i'))[1], '') AS port,
    rtrim(
      regexp_replace(
        rtrim(coalesce((regexp_match(raw_url, '^https?://[^/]+(.*)$', 'i'))[1], ''), '/'),
        '/(v1beta|v1)$', ''
      ),
      '/'
    ) AS path_prefix
  FROM provider_urls
  WHERE position('..' in raw_url) = 0
    AND raw_url !~ '/\.($|/)'
),
provider_dests AS (
  SELECT
    tenant_id,
    secret_id,
    scheme || '://' || host ||
    CASE
      WHEN port = '' OR (scheme = 'https' AND port = '443') OR (scheme = 'http' AND port = '80') THEN ''
      ELSE ':' || port
    END || path_prefix AS dest
  FROM provider_parts
  WHERE host <> ''
),
unique_provider_dests AS (
  SELECT tenant_id, secret_id, min(dest) AS dest
  FROM provider_dests
  WHERE dest <> ''
  GROUP BY tenant_id, secret_id
  HAVING count(DISTINCT dest) = 1
)
UPDATE secrets s
SET bound_destination = u.dest
FROM unique_provider_dests u
WHERE s.tenant_id = u.tenant_id
  AND s.id = u.secret_id
  AND s.bound_destination = '';

-- 2. 回填外部连接器推理与管理凭据目标绑定（对 new-api 等会将推理密钥发往管理端点的连接器合并排序绑定双目标）。
WITH ext_parts AS (
  SELECT
    p.tenant_id,
    p.inference_secret_id,
    p.management_secret_id,
    p.plugin_key,
    CASE
      WHEN btrim(p.inference_base_url) ~* '^https?://[a-z0-9.-]+(:[0-9]+)?(/[A-Za-z0-9._~!$&''()*+,;=:@/-]*)?$'
        AND position('..' in p.inference_base_url) = 0
        AND btrim(p.inference_base_url) !~ '/\.($|/)'
      THEN (
        SELECT
          CASE
            WHEN host = '' THEN ''
            ELSE scheme || '://' || host ||
              CASE WHEN port = '' OR (scheme = 'https' AND port = '443') OR (scheme = 'http' AND port = '80') THEN '' ELSE ':' || port END ||
              path_prefix
          END
        FROM (
          SELECT
            lower((regexp_match(btrim(p.inference_base_url), '^(https?)://', 'i'))[1]) AS scheme,
            rtrim(lower((regexp_match(btrim(p.inference_base_url), '^https?://([^/:]+)', 'i'))[1]), '.') AS host,
            coalesce((regexp_match(btrim(p.inference_base_url), '^https?://[^/:]+:([0-9]+)', 'i'))[1], '') AS port,
            rtrim(
              regexp_replace(
                rtrim(coalesce((regexp_match(btrim(p.inference_base_url), '^https?://[^/]+(.*)$', 'i'))[1], ''), '/'),
                '/(v1beta|v1)$', ''
              ),
              '/'
            ) AS path_prefix
        ) parts
      )
      ELSE ''
    END AS inf_dest,
    CASE
      WHEN btrim(p.management_base_url) ~* '^https?://[a-z0-9.-]+(:[0-9]+)?(/[A-Za-z0-9._~!$&''()*+,;=:@/-]*)?$'
        AND position('..' in p.management_base_url) = 0
        AND btrim(p.management_base_url) !~ '/\.($|/)'
      THEN (
        SELECT
          CASE
            WHEN host = '' THEN ''
            ELSE scheme || '://' || host ||
              CASE WHEN port = '' OR (scheme = 'https' AND port = '443') OR (scheme = 'http' AND port = '80') THEN '' ELSE ':' || port END ||
              path_prefix
          END
        FROM (
          SELECT
            lower((regexp_match(btrim(p.management_base_url), '^(https?)://', 'i'))[1]) AS scheme,
            rtrim(lower((regexp_match(btrim(p.management_base_url), '^https?://([^/:]+)', 'i'))[1]), '.') AS host,
            coalesce((regexp_match(btrim(p.management_base_url), '^https?://[^/:]+:([0-9]+)', 'i'))[1], '') AS port,
            rtrim(
              regexp_replace(
                rtrim(coalesce((regexp_match(btrim(p.management_base_url), '^https?://[^/]+(.*)$', 'i'))[1], ''), '/'),
                '/(v1beta|v1)$', ''
              ),
              '/'
            ) AS path_prefix
        ) parts
      )
      ELSE ''
    END AS mgmt_dest,
    btrim(p.management_base_url) AS raw_mgmt_url
  FROM model_gateway_providers p
  WHERE p.provider_kind = 'external_connector'
)
UPDATE secrets s
SET bound_destination =
  CASE
    WHEN e.plugin_key = 'new-api' AND e.raw_mgmt_url <> '' THEN
      CASE
        WHEN e.mgmt_dest = '' THEN ''
        WHEN e.inf_dest = e.mgmt_dest THEN e.inf_dest
        WHEN e.inf_dest < e.mgmt_dest THEN e.inf_dest || E'\n' || e.mgmt_dest
        ELSE e.mgmt_dest || E'\n' || e.inf_dest
      END
    ELSE e.inf_dest
  END
FROM ext_parts e
WHERE s.tenant_id = e.tenant_id
  AND s.id = e.inference_secret_id
  AND e.inf_dest <> ''
  AND (e.plugin_key <> 'new-api' OR e.raw_mgmt_url = '' OR e.mgmt_dest <> '')
  AND s.bound_destination = '';

WITH ext_mgmt AS (
  SELECT
    p.tenant_id,
    p.management_secret_id,
    lower((regexp_match(btrim(p.management_base_url), '^(https?)://', 'i'))[1]) AS scheme,
    rtrim(lower((regexp_match(btrim(p.management_base_url), '^https?://([^/:]+)', 'i'))[1]), '.') AS host,
    coalesce((regexp_match(btrim(p.management_base_url), '^https?://[^/:]+:([0-9]+)', 'i'))[1], '') AS port,
    rtrim(
      regexp_replace(
        rtrim(coalesce((regexp_match(btrim(p.management_base_url), '^https?://[^/]+(.*)$', 'i'))[1], ''), '/'),
        '/(v1beta|v1)$', ''
      ),
      '/'
    ) AS path_prefix
  FROM model_gateway_providers p
  WHERE p.provider_kind = 'external_connector'
    AND p.management_secret_id IS NOT NULL
    AND btrim(p.management_base_url) ~* '^https?://[a-z0-9.-]+(:[0-9]+)?(/[A-Za-z0-9._~!$&''()*+,;=:@/-]*)?$'
    AND position('..' in p.management_base_url) = 0
    AND btrim(p.management_base_url) !~ '/\.($|/)'
)
UPDATE secrets s
SET bound_destination = e.scheme || '://' || e.host ||
  CASE WHEN e.port = '' OR (e.scheme = 'https' AND e.port = '443') OR (e.scheme = 'http' AND e.port = '80') THEN '' ELSE ':' || e.port END ||
  e.path_prefix
FROM ext_mgmt e
WHERE s.tenant_id = e.tenant_id
  AND s.id = e.management_secret_id
  AND e.host <> ''
  AND s.bound_destination = '';

-- 3. 回填简单自有供应商（非云项目/订阅/插件、无自定义 models_url；支持全部非空协议地址同归唯一规范目标，及官方默认地址双协议 Gemini）账户凭据。
WITH native_candidates AS (
  SELECT
    p.tenant_id,
    p.id AS provider_id,
    p.upstream_provider,
    (
      btrim(p.upstream_base_url) = ''
      AND btrim(p.chat_base_url) = ''
      AND btrim(p.responses_base_url) = ''
      AND btrim(p.anthropic_base_url) = ''
      AND btrim(p.gemini_base_url) = ''
    ) AS all_urls_empty,
    a.secret_id,
    u.raw_url
  FROM model_gateway_providers p
  JOIN model_gateway_accounts a
    ON a.tenant_id = p.tenant_id AND a.provider_id = p.id
  CROSS JOIN LATERAL (
    SELECT raw_url FROM (VALUES
      (btrim(p.upstream_base_url)),
      (btrim(p.chat_base_url)),
      (btrim(p.responses_base_url)),
      (btrim(p.anthropic_base_url)),
      (btrim(p.gemini_base_url))
    ) AS v(raw_url)
    WHERE raw_url <> ''
    UNION ALL
    SELECT d.default_url FROM (VALUES
      ('openai', 'https://api.openai.com/v1'),
      ('anthropic', 'https://api.anthropic.com'),
      ('gemini', 'https://generativelanguage.googleapis.com'),
      ('gemini', 'https://generativelanguage.googleapis.com/v1beta/openai')
    ) AS d(up, default_url)
    WHERE d.up = p.upstream_provider
      AND btrim(p.upstream_base_url) = ''
      AND btrim(p.chat_base_url) = ''
      AND btrim(p.responses_base_url) = ''
      AND btrim(p.anthropic_base_url) = ''
      AND btrim(p.gemini_base_url) = ''
  ) u
  WHERE p.provider_kind = 'native'
    AND p.upstream_provider NOT IN ('bedrock', 'vertex', 'azure', 'magpie_plugin', 'chatgpt', 'copilot')
    AND btrim(p.models_url) = ''
    AND a.secret_id IS NOT NULL
    AND u.raw_url <> ''
),
native_checked AS (
  SELECT
    tenant_id,
    provider_id,
    upstream_provider,
    all_urls_empty,
    secret_id,
    CASE
      WHEN raw_url ~* '^https?://[a-z0-9.-]+(:[0-9]+)?(/[A-Za-z0-9._~!$&''()*+,;=:@/-]*)?$'
        AND position('..' in raw_url) = 0
        AND raw_url !~ '/\.($|/)'
      THEN (
        SELECT
          CASE
            WHEN host = '' THEN ''
            ELSE scheme || '://' || host ||
              CASE WHEN port = '' OR (scheme = 'https' AND port = '443') OR (scheme = 'http' AND port = '80') THEN '' ELSE ':' || port END ||
              path_prefix
          END
        FROM (
          SELECT
            lower((regexp_match(raw_url, '^(https?)://', 'i'))[1]) AS scheme,
            rtrim(lower((regexp_match(raw_url, '^https?://([^/:]+)', 'i'))[1]), '.') AS host,
            coalesce((regexp_match(raw_url, '^https?://[^/:]+:([0-9]+)', 'i'))[1], '') AS port,
            rtrim(
              regexp_replace(
                rtrim(coalesce((regexp_match(raw_url, '^https?://[^/]+(.*)$', 'i'))[1], ''), '/'),
                '/(v1beta|v1)$', ''
              ),
              '/'
            ) AS path_prefix
        ) parts
      )
      ELSE ''
    END AS dest
  FROM native_candidates
),
native_unique AS (
  SELECT
    tenant_id,
    secret_id,
    string_agg(DISTINCT dest COLLATE "C", E'\n' ORDER BY dest COLLATE "C") AS dest
  FROM native_checked
  GROUP BY tenant_id, secret_id
  HAVING bool_and(dest <> '')
    AND count(DISTINCT provider_id) = 1
    AND (
      count(DISTINCT dest) = 1
      OR (bool_and(upstream_provider = 'gemini') AND bool_and(all_urls_empty))
    )
)
UPDATE secrets s
SET bound_destination = n.dest
FROM native_unique n
WHERE s.tenant_id = n.tenant_id
  AND s.id = n.secret_id
  AND s.bound_destination = '';

SELECT set_config('app.platform_scope', '', true);

-- +goose Down
SELECT set_config('app.platform_scope', 'on', true);

-- +goose StatementBegin
DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM secrets WHERE aad_version > 0) THEN
    RAISE EXCEPTION 'cannot roll back 20261217164500_secret_destination_binding: secrets with aad_version > 0 exist and would become permanently undecryptable; re-seal with secrets.legacy_aad_write=true first';
  END IF;
  IF EXISTS (
    SELECT 1 FROM model_gateway_accounts
    WHERE auth_kind = 'api_key' AND secret_id IS NULL AND external_account_ref = ''
  ) THEN
    RAISE EXCEPTION 'cannot roll back 20261217164500_secret_destination_binding: disabled api_key accounts with discarded credentials exist';
  END IF;
END $$;
-- +goose StatementEnd

SELECT set_config('app.platform_scope', '', true);

ALTER TABLE model_gateway_accounts
  DROP CONSTRAINT model_gateway_accounts_check1,
  ADD CONSTRAINT model_gateway_accounts_check1
    CHECK (auth_kind <> 'api_key' OR secret_id IS NOT NULL OR external_account_ref <> '');

ALTER TABLE secrets
  DROP CONSTRAINT secrets_aad_destination_check,
  DROP CONSTRAINT secrets_aad_version_check,
  DROP COLUMN aad_version,
  DROP COLUMN bound_destination;
