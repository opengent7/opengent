import type { Page } from "@playwright/test";
import type { components } from "@opengent/sdk";

import type { Persona } from "./mockApi";

type Provider = components["schemas"]["ModelGatewayProvider"];
type Preset = components["schemas"]["ModelGatewayPreset"];
type Account = components["schemas"]["ModelGatewayAccount"];
type Entry = components["schemas"]["ModelCatalogEntry"];
type Group = components["schemas"]["ModelRouteGroup"];
type Member = components["schemas"]["ModelRouteMember"];
type Revision = components["schemas"]["ModelRouteRevision"];
type RouteGroupHealth = components["schemas"]["ModelRouteGroupHealth"];
type Metrics = components["schemas"]["LlmUsageMetrics"];
type Cost = components["schemas"]["LlmUsageCost"];
type TenantPlugin = components["schemas"]["ModelGatewayTenantPlugin"];
type PlatformPlugin = components["schemas"]["ModelGatewayPlatformPlugin"];
type Operation = components["schemas"]["ModelGatewayOperation"];
type PluginKey = Provider["plugin_key"];
type PluginState = {
  status: TenantPlugin["status"];
  status_source: TenantPlugin["status_source"];
  platform_status: TenantPlugin["platform_status"];
  /** D-084 第 91、92 项：租户默认值（缺省为出厂值）与摘要校验结果（缺省 verified）。 */
  tenant_default_status?: "enabled" | "disabled";
  integrity?: "verified" | "digest_mismatch";
  /** PR E.5：平台按插件的"允许专属管理"（缺省 false）。 */
  allow_dedicated_management?: boolean;
};

/**
 * 模型网关与模型用量接口的模拟（叠加在 mockApi 之上，后注册的路由先匹配，未处理的请求交回 mockApi）。
 * 与服务端一致：凭据只保存末 4 位、从不在响应中返回；所有可见角色都返回内部估算费用。
 */
export type GatewayMockState = {
  providers: Provider[];
  accounts: Record<string, Account[]>;
  models: Record<string, Entry[]>;
  groups: Group[];
  revisions: Record<string, Revision[]>;
  /** 写操作的请求体（按 "METHOD path" 记录），供用例断言。 */
  writes: { key: string; body: Record<string, unknown> }[];
  /** 所有响应正文，用于断言凭据明文从未返回给前端。 */
  responses: string[];
  llmRequests: { path: string; params: Record<string, string> }[];
  /** 插件目录：与服务端默认值一致，自有内核启用，外部 connector 未启用。 */
  plugins: Record<PluginKey, PluginState>;
  /** 后端上报的读取（"连接 ID 种类"），供用例断言不支持的能力不读取。 */
  externalReads: string[];
  /** 推理 Key 轮换（PR E.7），新的在前；每个操作被查询两次后结束（成功，推理凭据末 4 位变为 rot<n>）。 */
  operations: Operation[];
  /** 内置供应商预设模板（D-125）。 */
  presets: Preset[];
  /** 可选覆盖某路由组的模拟冷却状态（按 account_id 记录冷却），供健康面板与冷却重置 E2E 断言（D-125）。 */
  routeCooldowns: Record<
    string,
    {
      reason: "rate_limited" | "auth";
      scope: "account" | "model";
      remainingSeconds: number;
      sunk: boolean;
    }
  >;
  /** 可选覆盖某路由组已发布版本的模拟 Drain 游标（按 revision_id 记录），仅当存在游标时 reset-cooldown 才返回 drain_reset=true（D-125）。 */
  routeDrainCursors: Record<string, string>;
  /** 模拟 Gateway 在线状态（默认 true）。 */
  gatewayReachable: boolean;
  /** 模拟当前 Gateway 副本标识（用于 expected_gateway_instance_id 前置校验）。 */
  gatewayInstanceId: string;
};

const PLUGIN_IDS: Record<PluginKey, string> = {
  opengent: "mgp_00000000000000000000000001",
  cliproxyapi: "mgp_00000000000000000000000002",
  "new-api": "mgp_00000000000000000000000003",
  sub2api: "mgp_00000000000000000000000004",
  litellm: "mgp_00000000000000000000000005",
};
const LOCKED: Partial<Record<PluginKey, string>> = {
  cliproxyapi: "v8.0.36",
  litellm: "v1.72.2",
  "new-api": "v1.0.0-rc.44",
  sub2api: "0.2.16",
};
const VERIFIED = ["inference", "health", "models"];
// the known issue codes of the server's compatibility records (catalog/compatibility/<plugin_key>.json)
const KNOWN_ISSUES: Record<PluginKey, string[]> = {
  opengent: [],
  cliproxyapi: [
    "upstream_error_text_logged",
    "unknown_model_bad_request",
    "responses_continuation_unsupported",
  ],
  litellm: ["optional_deployment", "responses_continuation_unsupported"],
  "new-api": [
    "upstream_error_text_logged",
    "messages_stream_missing_stop",
    "responses_continuation_unsupported",
  ],
  sub2api: [
    "upstream_error_text_logged",
    "optional_deployment",
    "messages_dispatch_disabled",
    "responses_continuation_unsupported",
  ],
};

/** 外部连接的管理能力与级别（plan §6.1.1，与服务端 connector 的 CapabilityTiers 一致；只列出 inference 级别已实现的读取为可用）。 */
type Tier = "inference" | "self" | "dedicated";
const TIERS: Record<Exclude<PluginKey, "opengent">, Record<string, Tier>> = {
  cliproxyapi: {
    "quota.read": "dedicated",
    "usage.read": "dedicated",
    "accounts.read": "dedicated",
    "tokens.issue": "dedicated",
    oauth: "dedicated",
  },
  litellm: {
    "quota.read": "inference",
    "pricing.read": "inference",
  },
  "new-api": {
    "quota.read": "inference",
    "usage.read": "self",
    "usage.reconcile": "self",
    "pricing.read": "self",
    "accounts.read": "dedicated",
    "routes.read": "self",
    "routes.write": "dedicated",
    "tokens.issue": "self",
  },
  sub2api: {
    "quota.read": "inference",
    "usage.read": "inference",
    "pricing.read": "inference",
    "usage.reconcile": "dedicated",
    "accounts.read": "dedicated",
    "routes.read": "dedicated",
    "routes.write": "dedicated",
  },
};
const IMPLEMENTED: Record<Exclude<PluginKey, "opengent">, string[]> = {
  cliproxyapi: ["quota.read", "usage.read", "accounts.read", "tokens.issue"],
  litellm: ["quota.read", "pricing.read"],
  "new-api": [
    "quota.read",
    "usage.read",
    "usage.reconcile",
    "pricing.read",
    "accounts.read",
    "routes.read",
    "tokens.issue",
  ],
  sub2api: [
    "quota.read",
    "usage.read",
    "pricing.read",
    "usage.reconcile",
    "accounts.read",
    "routes.read",
  ],
};
const MANAGEMENT = [
  "quota.read",
  "usage.read",
  "usage.reconcile",
  "pricing.read",
  "accounts.read",
  "routes.read",
  "routes.write",
  "tokens.issue",
  "oauth",
];

/**
 * 连接的有效能力（与服务端 domain.EffectiveConnectionCapabilities 一致的简化版本：插件已启用、连接启用）。dedicated 级别要求探测 ok、
 * 平台允许该插件的专属管理且租户已确认（dedicatedAllowed）。
 */
function providerCapabilities(p: Provider, dedicatedAllowed = false) {
  const native = p.plugin_key === "opengent";
  const tiers = native ? {} : TIERS[p.plugin_key as Exclude<PluginKey, "opengent">];
  const implemented = native ? [] : IMPLEMENTED[p.plugin_key as Exclude<PluginKey, "opengent">];
  const available: Tier[] = native
    ? []
    : p.management_scope === "self" && p.management_result === "ok"
      ? ["inference", "self"]
      : p.management_scope === "dedicated" &&
          p.management_result === "ok" &&
          dedicatedAllowed &&
          p.dedicated_attested_at
        ? ["inference", "self", "dedicated"]
        : ["inference"];
  return {
    provider_id: p.id,
    plugin_key: p.plugin_key,
    plugin_version: native
      ? "1.0.0-magpie.48e59c5b8908"
      : p.plugin_key === "new-api"
        ? "1.2.0"
        : "1.1.0",
    available_tiers: available,
    items: [
      ...VERIFIED.map((c) => ({ capability: c, tier: "inference", status: "supported" })),
      ...MANAGEMENT.map((c) => {
        const tier = (tiers as Record<string, Tier>)[c];
        if (!tier) return { capability: c, status: "unsupported", reason: "not_offered" };
        if (!implemented.includes(c)) {
          return { capability: c, tier, status: "unsupported", reason: "not_verified" };
        }
        if (!available.includes(tier)) {
          return { capability: c, tier, status: "unsupported", reason: "tier_unavailable" };
        }
        return { capability: c, tier, status: "supported" };
      }),
    ],
  };
}

/**
 * 级别探测（plan §6.1.1）：假的 New API 上管理 PAT 属于用户 42（普通用户），external_scope_ref 为 42 时 ok，否则身份不一致。
 */
function probeManagement(p: Provider, scope: Provider["management_scope"]) {
  p.management_scope = scope;
  if (scope === "dedicated") {
    // a global management credential: no backend user to compare
    p.management_identity = "";
    p.management_result = "ok";
    p.management_checked_at = "2026-10-25T08:00:00Z";
    return;
  }
  p.management_identity = "42";
  p.management_result = p.external_scope_ref === "42" ? "ok" : "identity_mismatch";
  p.management_checked_at = "2026-10-25T08:00:00Z";
}

/** New API：推理令牌的额度（inference）与普通用户 PAT 的 self 级别读取（只有白名单字段）。 */
const NAPI_META = {
  source: "backend_reported",
  observed_at: "2026-10-25T08:00:00Z",
  backend_version: "v1.0.0-rc.44",
};
const NAPI_REQUESTS = [
  {
    request_id: "20261025NAPIREQ1",
    created_at: "2026-10-25T07:00:00Z",
    model: "gpt-5",
    group: "default",
    token_id: 5,
    prompt_tokens: 700,
    completion_tokens: 300,
    quota: "100",
    use_time_seconds: 2,
    is_stream: true,
  },
  {
    request_id: "20261025NAPIREQ2",
    created_at: "2026-10-25T06:00:00Z",
    model: "gpt-5",
    group: "vip",
    token_id: 5,
    prompt_tokens: 70,
    completion_tokens: 30,
    quota: "15",
    use_time_seconds: 1,
    is_stream: false,
  },
];
function napiExternal(kind: string, p: Provider, requestId: string | null) {
  const self = p.management_scope === "self" && p.management_result === "ok";
  const checked_at = "2026-10-25T08:00:00Z";
  switch (kind) {
    case "quota":
      return {
        ok: true,
        checked_at,
        quota: { ...NAPI_META, scope: "token", unit: "quota_points", unlimited: true, used: "200" },
        ...(self
          ? {
              user_quota: {
                ...NAPI_META,
                scope: "balance",
                unit: "quota_points",
                unlimited: false,
                remaining: "900",
                used: "115",
              },
            }
          : {}),
      };
    case "usage":
      return {
        ok: true,
        checked_at,
        usage: {
          ...NAPI_META,
          unit: "quota_points",
          from: "2026-09-26",
          to: "2026-10-25",
          total_tokens_only: true,
          totals: [
            {
              period: "range",
              requests: 2,
              input_tokens: 0,
              output_tokens: 0,
              cache_read_tokens: 0,
              cache_write_tokens: 0,
              total_tokens: 1100,
              costs: [{ cost_basis: "actual", amount: "115" }],
            },
          ],
          daily: [],
          models: [],
          requests: NAPI_REQUESTS.filter((r) => !requestId || r.request_id === requestId),
        },
      };
    case "pricing":
      return {
        ok: true,
        checked_at,
        pricing: {
          ...NAPI_META,
          billing_scope: "user",
          multipliers: [
            { kind: "group", group: "default", value: "1" },
            { kind: "group", group: "vip", value: "1.5" },
          ],
          models: [
            {
              model: "gpt-5",
              billing_mode: "ratio",
              model_ratio: "0.625",
              completion_ratio: "8",
              groups: ["default", "vip"],
            },
          ],
        },
      };
    default:
      return {
        ok: true,
        checked_at,
        routes: {
          ...NAPI_META,
          groups: [
            { name: "default", ratio: "1" },
            { name: "vip", ratio: "1.5" },
          ],
          models: ["gpt-5", "claude-sonnet-5"],
        },
      };
  }
}

/**
 * New API（self 级别）的对账报告（usage.reconcile，PR E.6）：后端单位是额度点数，因此不比较费用；差异只有请求 ID、时间、模型与两边的数字。
 */
function napiReconciliation(from: string, to: string) {
  return {
    ok: true,
    checked_at: "2026-10-25T08:00:00Z",
    from,
    to,
    report: {
      ...NAPI_META,
      unit: "quota_points",
      compared_since: `${from}T00:00:00Z`,
      compared_until: `${to}T07:58:00Z`,
      cost_compared: false,
      ledger_truncated: false,
      backend_truncated: false,
      counts: {
        ledger_attempts: 4,
        backend_records: 3,
        matched: 1,
        token_mismatch: 1,
        cost_mismatch: 0,
        missing_on_backend: 1,
        missing_in_opengent: 1,
        untraced: 1,
        not_billed: 0,
        not_compared: 0,
      },
      differences: [
        {
          kind: "token_mismatch",
          backend_request_id: "20261025NAPIREQ1",
          request_id: "req_napi_1",
          attempt_id: "att_napi_1",
          at: `${to}T07:00:00Z`,
          model: "gpt-5",
          ledger: { input_tokens: 700, output_tokens: 290, cost: "0.0035" },
          backend: { input_tokens: 700, output_tokens: 300, actual_cost: "100" },
        },
        {
          kind: "missing_on_backend",
          backend_request_id: "20261025NAPIREQ7",
          request_id: "req_napi_7",
          attempt_id: "att_napi_7",
          at: `${to}T06:30:00Z`,
          model: "gpt-5",
          ledger: { input_tokens: 10, output_tokens: 5 },
        },
        {
          kind: "missing_in_opengent",
          backend_request_id: "20261025NAPIREQ9",
          at: `${to}T06:00:00Z`,
          model: "gpt-5",
          backend: { input_tokens: 70, output_tokens: 30, actual_cost: "15" },
        },
      ],
      differences_truncated: false,
    },
  };
}

/** 与服务端 domain.ReconcileDayRange 一致：UTC 日期，结束不晚于今天，起始不晚于结束、不早于今天之前 29 天，范围最多 7 天。 */
function reconcileRangeError(from: string, to: string): string | null {
  const day = 86_400_000;
  const today = Date.parse(new Date().toISOString().slice(0, 10));
  const end = Date.parse(to);
  const start = Date.parse(from);
  if (Number.isNaN(end) || end > today) return "to";
  if (Number.isNaN(start) || start > end || start < today - 29 * day) return "from";
  if (end - start > 6 * day) return "to";
  return null;
}

/** CLIProxyAPI 在 dedicated 级别上报的账户、额度水位与请求数（只有白名单字段：脱敏标签、供应商、状态）。 */
const CPA_META = {
  source: "backend_reported",
  observed_at: "2026-10-25T08:00:00Z",
  backend_version: "v8.0.36",
};
const CPA_EXTERNAL = {
  accounts: {
    ok: true,
    checked_at: "2026-10-25T08:00:00Z",
    accounts: {
      ...CPA_META,
      accounts: [
        {
          id: "3f2a9c0d1e4b5a67",
          label: "d***@e***.com",
          provider: "codex",
          type: "oauth",
          status: "active",
          success_requests: 7,
          failed_requests: 2,
        },
        {
          id: "9b1c7d2e3f4a5b60",
          label: "cl***ey",
          provider: "claude",
          type: "api_key",
          status: "unavailable",
        },
      ],
    },
  },
  quota: {
    ok: true,
    checked_at: "2026-10-25T08:00:00Z",
    quota: {
      ...CPA_META,
      scope: "accounts",
      unit: "signals",
      unlimited: false,
      accounts: [
        {
          account_id: "3f2a9c0d1e4b5a67",
          label: "d***@e***.com",
          provider: "codex",
          signals: [{ name: "x-codex-primary-used-percent", value: "45" }],
        },
      ],
    },
  },
  usage: {
    ok: true,
    checked_at: "2026-10-25T08:00:00Z",
    usage: {
      ...CPA_META,
      unit: "requests",
      request_counts_only: true,
      from: "2026-09-26",
      to: "2026-10-25",
      totals: [
        {
          period: "since_restart",
          requests: 9,
          failed_requests: 2,
          input_tokens: 0,
          output_tokens: 0,
          cache_read_tokens: 0,
          cache_write_tokens: 0,
          total_tokens: 0,
        },
      ],
      daily: [],
      models: [],
    },
  },
};

/** Sub2API 推理 Key 上报的额度 / 用量 / 倍率（只有白名单字段）。 */
const BACKEND_META = {
  source: "backend_reported",
  observed_at: "2026-10-25T08:00:00Z",
  backend_version: "0.2.16",
};
const EXTERNAL = {
  quota: {
    ok: true,
    checked_at: "2026-10-25T08:00:00Z",
    quota: {
      ...BACKEND_META,
      scope: "key",
      unit: "usd",
      unlimited: false,
      limit: "50",
      used: "12.5",
      remaining: "37.5",
      key_status: "active",
      windows: [{ window: "5h", limit: "5", used: "1.25", remaining: "3.75" }],
    },
  },
  usage: {
    ok: true,
    checked_at: "2026-10-25T08:00:00Z",
    usage: {
      ...BACKEND_META,
      unit: "usd",
      from: "2026-09-26",
      to: "2026-10-25",
      totals: [
        {
          period: "all_time",
          requests: 42,
          input_tokens: 4200,
          output_tokens: 420,
          cache_read_tokens: 0,
          cache_write_tokens: 0,
          total_tokens: 4620,
          costs: [
            { cost_basis: "standard", amount: "10.5" },
            { cost_basis: "actual", amount: "5.25" },
          ],
        },
      ],
      daily: [],
      models: [
        {
          model: "claude-sonnet-5",
          requests: 7,
          input_tokens: 700,
          output_tokens: 70,
          cache_read_tokens: 0,
          cache_write_tokens: 0,
          total_tokens: 770,
          costs: [{ cost_basis: "actual", amount: "0.875" }],
        },
      ],
    },
  },
  pricing: {
    ok: true,
    checked_at: "2026-10-25T08:00:00Z",
    pricing: {
      ...BACKEND_META,
      billing_scope: "token",
      multipliers: [
        { kind: "group", value: "1.5" },
        { kind: "effective", value: "1.2" },
      ],
    },
  },
};

function pluginCatalog(key: PluginKey): Pick<TenantPlugin, "manifest" | "compatibility"> {
  const native = key === "opengent";
  const locked = LOCKED[key];
  return {
    manifest: {
      plugin_key: key,
      version: native ? "1.0.0-magpie.48e59c5b8908" : "1.0.0",
      plugin_kind: native ? "native" : "external_connector",
      contract_version: "og-model-gateway-plugin-v1",
      sha256: `sha256:${(native ? "7" : "8").repeat(64)}`,
      connection_mode: native ? "bundled" : "external_service",
      capabilities: VERIFIED,
      optional_capabilities: native ? [] : ["accounts.read", "oauth", "usage.read"],
      ...(native ? {} : { capability_tiers: TIERS[key] }),
      credential_purposes: native
        ? ["upstream_credential"]
        : ["backend_inference", "backend_management"],
      supported_protocols: ["chat", "responses", "anthropic"],
      backend_compatibility_ref: `compatibility/${key}.json`,
      backend_versions: locked ? [locked] : [],
    },
    compatibility: {
      source: native
        ? {
            upstream: "yetone/magpie",
            fork: "opengent7/magpie",
            commit: "48e59c5b8908",
            license: "MIT",
          }
        : { upstream: key, license: "MIT" },
      locked_versions: locked ? [{ version: locked }] : [],
      verified_capabilities: VERIFIED,
      known_issues: native
        ? []
        : KNOWN_ISSUES[key].map((code) => ({ code, summary: `${code} summary` })),
      verified_at: "2026-10-22",
    },
  };
}

const NOW = "2026-10-22T08:00:00Z";

export function nativeProvider(over: Partial<Provider> = {}): Provider {
  return {
    id: "mgw_native",
    plugin_key: "opengent",
    conversion: "opengent",
    provider_kind: "native",
    plugin_version: "",
    name: "Anthropic 自有",
    upstream_provider: "anthropic",
    upstream_base_url: "",
    backend_version: "",
    inference_base_url: "",
    inference_key_last4: "",
    management_base_url: "",
    management_key_last4: "",
    external_scope_ref: "",
    management_scope: "none",
    management_identity: "",
    management_result: "",
    status: "active",
    allowed_project_ids: [],
    model_sync: "off",
    fetch_models: true,
    auto_disable_missing: false,
    disable_on_empty_list: false,
    notify_email: false,
    created_at: NOW,
    updated_at: NOW,
    ...over,
  };
}

export function catalogEntry(over: Partial<Entry> & Pick<Entry, "provider_id">): Entry {
  return {
    id: `mce_${over.provider_id}`,
    backend_model: "claude-sonnet-4-5",
    backend_route_ref: "",
    model_slug: "sonnet",
    display_name: "",
    protocols: ["anthropic"],
    source: "manual",
    enabled: true,
    created_at: NOW,
    updated_at: NOW,
    ...over,
  };
}

const metrics = (requests: number, failed: number, input: number, output: number): Metrics => ({
  request_count: requests,
  attempt_count: requests + failed,
  failed_count: failed,
  denied_count: 0,
  aborted_count: 0,
  usage_reported_count: requests - failed,
  input_tokens: input,
  output_tokens: output,
  cache_read_tokens: 0,
  cache_write_tokens: 0,
  avg_latency_ms: 850,
});

const ALICE = { metrics: metrics(120, 4, 300_000, 60_000), usd: "1.8", unpriced: 6 };
const BOB = { metrics: metrics(30, 1, 50_000, 10_000), usd: "0.3", unpriced: 1 };

function cost(usd: string, unpriced: number): Cost {
  return {
    estimated: [{ currency: "USD", amount: usd, request_count: 100 }],
    unpriced_request_count: unpriced,
  };
}

const sum = (a: Metrics, b: Metrics): Metrics => ({
  request_count: a.request_count + b.request_count,
  attempt_count: a.attempt_count + b.attempt_count,
  failed_count: a.failed_count + b.failed_count,
  denied_count: 0,
  aborted_count: 0,
  usage_reported_count: a.usage_reported_count + b.usage_reported_count,
  input_tokens: a.input_tokens + b.input_tokens,
  output_tokens: a.output_tokens + b.output_tokens,
  cache_read_tokens: 0,
  cache_write_tokens: 0,
  avg_latency_ms: 850,
});

const REQUESTS: components["schemas"]["LlmUsageRequest"][] = [
  {
    request_id: "lrq_1",
    occurred_at: "2026-10-23T02:15:04Z",
    project_id: "prj_web",
    project_label: "Web",
    user_id: "usr_1",
    member_label: "Alice Zhang <alice@example.com>",
    app: "claude_code",
    client_protocol: "anthropic",
    protocol_path: "model_gateway",
    requested_model: "sonnet",
    served_model: "claude-sonnet-4-5",
    input_tokens: 1200,
    output_tokens: 640,
    cache_read_tokens: 48000,
    usage_status: "complete",
    cost_usd: "0.0276",
    tokens_per_second: 71.1,
    first_byte_ms: 820,
    latency_ms: 9820,
    status: "succeeded",
    error_class: "none",
    status_code: 200,
  },
  {
    request_id: "lrq_2",
    occurred_at: "2026-10-23T01:00:00Z",
    project_id: "prj_web",
    project_label: "Web",
    user_id: "usr_2",
    member_label: "Bob Li <bob@example.com>",
    app: "codex",
    client_protocol: "responses",
    protocol_path: "model_gateway",
    requested_model: "gpt-5-codex",
    usage_status: "unknown",
    latency_ms: 430,
    status: "failed",
    error_class: "upstream_http",
    status_code: 502,
  },
];

export async function mockModelGateway(
  page: Page,
  _opts: { persona: Persona },
): Promise<GatewayMockState> {
  const state: GatewayMockState = {
    providers: [],
    accounts: {},
    models: {},
    groups: [],
    revisions: {},
    writes: [],
    responses: [],
    llmRequests: [],
    externalReads: [],
    operations: [],
    presets: [
      {
        id: "anthropic",
        name: "Anthropic",
        category: "vendor",
        upstream_provider: "anthropic",
        base_api: "anthropic",
        anthropic_base_url: "https://api.anthropic.com",
        fetch_models: true,
        note: "Claude Messages API",
        website_url: "https://console.anthropic.com",
        keys_url: "https://console.anthropic.com/settings/keys",
      },
      {
        id: "volcengine",
        name: "Volcengine Ark",
        short_name: "火山方舟",
        category: "vendor",
        upstream_provider: "openai_compatible",
        base_api: "chat",
        chat_base_url: "https://ark.cn-beijing.volces.com/api/coding/v3",
        responses_base_url: "https://ark.cn-beijing.volces.com/api/coding/v3",
        anthropic_base_url: "https://ark.cn-beijing.volces.com/api/coding",
        fetch_models: false,
        note: "Coding Plan · Pay as you go",
        website_url: "https://www.volcengine.com/docs/82379/1925114",
        keys_url: "https://ark.volcengine.com/region:cn-beijing/apikey",
        region_label: "plan",
        recommended_models: ["ark-code-latest", "doubao-seed-2.1-pro"],
        regions: [
          {
            id: "coding",
            name: "Coding Plan",
            chat_base_url: "https://ark.cn-beijing.volces.com/api/coding/v3",
            responses_base_url: "https://ark.cn-beijing.volces.com/api/coding/v3",
            anthropic_base_url: "https://ark.cn-beijing.volces.com/api/coding",
            fetch_models: false,
            recommended_models: ["ark-code-latest", "doubao-seed-2.1-pro"],
          },
          {
            id: "api",
            name: "Pay as you go",
            chat_base_url: "https://ark.cn-beijing.volces.com/api/v3",
            responses_base_url: "https://ark.cn-beijing.volces.com/api/v3",
            fetch_models: true,
          },
        ],
      },
      {
        id: "openrouter",
        name: "OpenRouter",
        category: "relay",
        upstream_provider: "openai_compatible",
        base_api: "chat",
        chat_base_url: "https://openrouter.ai/api/v1",
        anthropic_base_url: "https://openrouter.ai/api",
        fetch_models: true,
        note: "Multi-vendor aggregator",
        website_url: "https://openrouter.ai",
        keys_url: "https://openrouter.ai/keys",
      },
    ],
    routeCooldowns: {},
    routeDrainCursors: {},
    gatewayReachable: true,
    gatewayInstanceId: "mgwinst_e2e_primary",
    plugins: {
      opengent: { status: "enabled", status_source: "default", platform_status: "allowed" },
      cliproxyapi: { status: "disabled", status_source: "default", platform_status: "allowed" },
      litellm: { status: "disabled", status_source: "default", platform_status: "allowed" },
      "new-api": { status: "disabled", status_source: "default", platform_status: "allowed" },
      sub2api: { status: "disabled", status_source: "default", platform_status: "allowed" },
    },
  };
  let seq = 0;
  // 与服务端 domain.EffectiveGatewayCapabilities 一致：声明 ∩ 已验证 ∩ 本租户可用。
  const tenantPlugin = (key: PluginKey): TenantPlugin => {
    const st = state.plugins[key];
    const reason =
      st.integrity === "digest_mismatch"
        ? ("digest_mismatch" as const)
        : st.platform_status === "denied"
          ? ("platform_denied" as const)
          : st.status !== "enabled"
            ? ("tenant_disabled" as const)
            : undefined;
    const cat = pluginCatalog(key);
    return {
      id: PLUGIN_IDS[key],
      plugin_key: key,
      ...cat,
      ...st,
      available: reason === undefined,
      ...(reason ? { unavailable_reason: reason } : {}),
      capabilities: [...cat.manifest.capabilities, ...cat.manifest.optional_capabilities].map(
        (capability) =>
          !VERIFIED.includes(capability)
            ? { capability, status: "unsupported" as const, reason: "not_verified" as const }
            : reason
              ? { capability, status: "unsupported" as const, reason }
              : { capability, status: "supported" as const },
      ),
      connection_count: state.providers.filter((p) => p.plugin_key === key).length,
      default_status: tenantDefault(key),
      integrity: st.integrity ?? "verified",
      allow_dedicated_management: st.allow_dedicated_management ?? false,
    };
  };
  const tenantDefault = (key: PluginKey) =>
    state.plugins[key].tenant_default_status ?? (key === "opengent" ? "enabled" : "disabled");
  const platformPlugin = (key: PluginKey): PlatformPlugin => ({
    id: PLUGIN_IDS[key],
    plugin_key: key,
    ...pluginCatalog(key),
    platform_status: state.plugins[key].platform_status,
    tenants_with_connections: state.providers.some((p) => p.plugin_key === key) ? 1 : 0,
    updated_at: NOW,
    tenant_default_status: tenantDefault(key),
    tenants_using_default: 2,
    integrity: state.plugins[key].integrity ?? "verified",
    allow_dedicated_management: state.plugins[key].allow_dedicated_management ?? false,
    dedicated_connections: state.providers.filter(
      (p) => p.plugin_key === key && p.management_scope === "dedicated",
    ).length,
  });
  const capsOf = (p: Provider) =>
    providerCapabilities(
      p,
      p.plugin_key !== "opengent" &&
        (state.plugins[p.plugin_key].allow_dedicated_management ?? false),
    );
  const pluginByID = (pid: string) =>
    (Object.keys(PLUGIN_IDS) as PluginKey[]).find((k) => PLUGIN_IDS[k] === pid);
  const id = (prefix: string) => `${prefix}_${++seq}`;
  const last4 = (v: unknown) => (typeof v === "string" ? v.slice(-4) : "");

  await page.route("**/api/v1/**", async (route) => {
    const req = route.request();
    const url = new URL(req.url());
    const path = url.pathname.replace(/^\/api\/v1/, "");
    const key = `${req.method()} ${path}`;
    const body = () => {
      const b = (req.postDataJSON() ?? {}) as Record<string, unknown>;
      state.writes.push({ key, body: b });
      return b;
    };
    const json = (status: number, payload?: unknown) => {
      const text = payload === undefined ? "" : JSON.stringify(payload);
      state.responses.push(text);
      return route.fulfill({ status, contentType: "application/json", body: text });
    };
    const notFound = () =>
      json(404, { error: { code: "NOT_FOUND", message: "NOT_FOUND", request_id: "req_test" } });
    const list = <T>(items: T[]) => json(200, { items });
    let m: RegExpExecArray | null;

    // LLM 用量（读取接口）。
    if (key === "GET /usage/llm" || key === "GET /usage/llm/report") {
      state.llmRequests.push({ path, params: Object.fromEntries(url.searchParams) });
      const from = url.searchParams.get("from") ?? "2026-10-20";
      const to = url.searchParams.get("to") ?? "2026-10-21";
      const tz = url.searchParams.get("tz") ?? "Asia/Shanghai";
      const totals = sum(ALICE.metrics, BOB.metrics);
      const totalCost = cost("2.1", ALICE.unpriced + BOB.unpriced);
      const common = { from, to, tz, cost_visible: true, totals };
      if (path === "/usage/llm") {
        return json(200, {
          ...common,
          total_cost: totalCost,
          daily: [
            { date: from, metrics: ALICE.metrics },
            { date: to, metrics: BOB.metrics },
          ],
        });
      }
      return json(200, {
        ...common,
        group_by: url.searchParams.get("group_by") ?? "member",
        total_cost: totalCost,
        items: [
          {
            key: "usr_1",
            label: "Alice Zhang",
            metrics: ALICE.metrics,
            cost: cost(ALICE.usd, ALICE.unpriced),
          },
          {
            key: "usr_2",
            label: "Bob Li",
            metrics: BOB.metrics,
            cost: cost(BOB.usd, BOB.unpriced),
          },
        ],
      });
    }

    // LLM 请求明细：两页（第一页带 next_page_token），按状态筛选；只有元数据。
    if (key === "GET /usage/llm/requests") {
      state.llmRequests.push({ path, params: Object.fromEntries(url.searchParams) });
      const status = url.searchParams.get("status");
      const second = url.searchParams.get("page_token") === "req_p2";
      const rows = status ? REQUESTS.filter((r) => r.status === status) : REQUESTS;
      const items = status ? rows : second ? rows.slice(1) : rows.slice(0, 1);
      return json(200, {
        from: url.searchParams.get("from") ?? "2026-10-22",
        to: url.searchParams.get("to") ?? "2026-10-23",
        tz: url.searchParams.get("tz") ?? "Asia/Shanghai",
        items,
        ...(!status && !second ? { next_page_token: "req_p2" } : {}),
      });
    }

    // 平台插件目录（超级管理员）。
    if (key === "GET /platform/model-gateway/plugins") {
      return list((Object.keys(PLUGIN_IDS) as PluginKey[]).map(platformPlugin));
    }
    if ((m = /^POST \/platform\/model-gateway\/plugins\/([^/:]+):(allow|deny)$/.exec(key))) {
      const k = pluginByID(m[1]!);
      if (!k) return notFound();
      body();
      state.plugins[k].platform_status = m[2] === "allow" ? "allowed" : "denied";
      return json(200, platformPlugin(k));
    }

    // 允许专属管理（PR E.5）。
    if (
      (m = /^POST \/platform\/model-gateway\/plugins\/([^/:]+):set-dedicated-management$/.exec(key))
    ) {
      const k = pluginByID(m[1]!);
      if (!k) return notFound();
      const b = body() as { allow_dedicated_management: boolean };
      state.plugins[k].allow_dedicated_management = b.allow_dedicated_management;
      return json(200, platformPlugin(k));
    }

    // 租户默认值（D-084 第 91 项）：没有设置过的租户随之改变。
    if ((m = /^POST \/platform\/model-gateway\/plugins\/([^/:]+):set-tenant-default$/.exec(key))) {
      const k = pluginByID(m[1]!);
      if (!k) return notFound();
      const b = body() as { tenant_default_status: "enabled" | "disabled" };
      const st = state.plugins[k];
      st.tenant_default_status = b.tenant_default_status;
      if (st.status_source === "default") st.status = b.tenant_default_status;
      return json(200, platformPlugin(k));
    }

    if (!path.startsWith("/model-gateway/") && !path.startsWith("/model-route-groups")) {
      return route.fallback();
    }

    // 本租户的插件目录与启停。
    if (key === "GET /model-gateway/plugins") {
      return list((Object.keys(PLUGIN_IDS) as PluginKey[]).map(tenantPlugin));
    }
    if ((m = /^POST \/model-gateway\/plugins\/([^/:]+):(enable|disable)$/.exec(key))) {
      const k = pluginByID(m[1]!);
      if (!k) return notFound();
      body();
      const st = state.plugins[k];
      if (m[2] === "enable" && st.platform_status === "denied") {
        return json(409, {
          error: { code: "MODEL_GATEWAY_PLUGIN_NOT_ALLOWED", message: "x", request_id: "req_test" },
        });
      }
      Object.assign(st, {
        status: m[2] === "enable" ? "enabled" : "disabled",
        status_source: "tenant",
      });
      return json(200, tenantPlugin(k));
    }

    // 内置预设模板列表（D-125）。
    if (key === "GET /model-gateway/presets") return json(200, { items: state.presets });

    // 供应商配置与外部连接。
    if (key === "GET /model-gateway/providers") return list(state.providers);
    if (key === "POST /model-gateway/providers") {
      const b = body();
      const plugin = tenantPlugin(b.plugin_key as PluginKey);
      if (!plugin.available) {
        const code =
          plugin.unavailable_reason === "platform_denied"
            ? "MODEL_GATEWAY_PLUGIN_NOT_ALLOWED"
            : "MODEL_GATEWAY_PLUGIN_DISABLED";
        return json(409, { error: { code, message: "x", request_id: "req_test" } });
      }
      const native = b.plugin_key === "opengent";
      if (b.management_scope === "dedicated") {
        if (!state.plugins[b.plugin_key as PluginKey].allow_dedicated_management) {
          return json(409, {
            error: {
              code: "MODEL_GATEWAY_DEDICATED_NOT_ALLOWED",
              message: "x",
              details: { reason: "platform_disallowed" },
              request_id: "req_test",
            },
          });
        }
        if (b.dedicated_attestation !== b.name) {
          return json(400, {
            error: {
              code: "INVALID_ARGUMENT",
              message: "x",
              details: { field: "dedicated_attestation" },
              request_id: "req_test",
            },
          });
        }
      }
      const p: Provider = nativeProvider({
        id: id("mgw"),
        plugin_key: b.plugin_key as Provider["plugin_key"],
        provider_kind: native ? "native" : "external_connector",
        name: String(b.name),
        upstream_provider: native
          ? (b.upstream_provider as Provider["upstream_provider"]) || "openai_compatible"
          : "",
        upstream_base_url: String(b.upstream_base_url ?? ""),
        base_api: (b.base_api as Provider["base_api"]) ?? (native ? "chat" : undefined),
        chat_base_url: String(b.chat_base_url ?? ""),
        responses_base_url: String(b.responses_base_url ?? ""),
        anthropic_base_url: String(b.anthropic_base_url ?? ""),
        models_url: String(b.models_url ?? ""),
        auth_header: (b.auth_header as Provider["auth_header"]) ?? "",
        fetch_models: b.fetch_models !== false,
        inference_base_url: String(b.inference_base_url ?? ""),
        inference_key_last4: last4(b.inference_api_key),
        management_base_url: String(b.management_base_url ?? ""),
        management_key_last4: last4(b.management_api_key),
        external_scope_ref: String(b.external_scope_ref ?? ""),
        backend_version: String(b.backend_version ?? ""),
        status: (b.status as Provider["status"]) ?? "active",
        allowed_project_ids: (b.allowed_project_ids as string[]) ?? [],
        model_sync: b.model_sync === "on" ? "on" : "off",
        auto_disable_missing: b.auto_disable_missing === true,
        disable_on_empty_list: b.auto_disable_missing === true && b.disable_on_empty_list === true,
        notify_email: b.auto_disable_missing === true && b.notify_email === true,
      });
      if (b.management_scope === "self") probeManagement(p, "self");
      if (b.management_scope === "dedicated") {
        p.dedicated_attested_at = "2026-10-25T08:00:00Z";
        p.dedicated_attested_by = "usr_admin";
        probeManagement(p, "dedicated");
      }
      state.providers.push(p);
      return json(201, p);
    }
    // 推理 Key 轮换（PR E.7）：202 + 操作；能力不可用 409，进行中的轮换 409。
    if ((m = /^POST \/model-gateway\/providers\/([^/:]+):rotate-inference-key$/.exec(key))) {
      const p = state.providers.find((x) => x.id === m![1]);
      if (!p) return notFound();
      body();
      const cap = capsOf(p).items.find((c) => c.capability === "tokens.issue") as
        | { status: string; reason?: string }
        | undefined;
      if (cap?.status !== "supported") {
        return json(409, {
          error: {
            code: "MODEL_GATEWAY_CAPABILITY_UNAVAILABLE",
            message: "x",
            details: { reason: cap?.reason ?? "not_offered" },
            request_id: "req_test",
          },
        });
      }
      if (
        state.operations.some(
          (o) => o.provider_id === p.id && o.status !== "succeeded" && o.status !== "failed",
        )
      ) {
        return json(409, {
          error: { code: "OPERATION_IN_PROGRESS", message: "x", request_id: "req_test" },
        });
      }
      const o: Operation = {
        id: id("mgo"),
        provider_id: p.id,
        type: "rotate_inference_key",
        status: "pending",
        error_code: "",
        warnings: [],
        created_at: "2026-10-25T08:00:00Z",
      };
      state.operations.unshift(o);
      return json(202, o);
    }
    if ((m = /^GET \/model-gateway\/operations\/([^/]+)$/.exec(key))) {
      const o = state.operations.find((x) => x.id === m![1]);
      if (!o) return notFound();
      if (o.status === "pending") {
        Object.assign(o, { status: "running", started_at: "2026-10-25T08:00:01Z" });
      } else if (o.status === "running") {
        Object.assign(o, { status: "succeeded", finished_at: "2026-10-25T08:00:05Z" });
        const p = state.providers.find((x) => x.id === o.provider_id);
        if (p) p.inference_key_last4 = `rot${state.operations.length}`;
      }
      return json(200, o);
    }
    if ((m = /^GET \/model-gateway\/providers\/([^/]+)\/operations$/.exec(key))) {
      return list(state.operations.filter((o) => o.provider_id === m![1]));
    }
    if ((m = /^POST \/model-gateway\/providers\/([^/:]+):check-management$/.exec(key))) {
      const p = state.providers.find((x) => x.id === m![1]);
      if (!p) return notFound();
      if (p.management_scope === "none") {
        return json(409, {
          error: { code: "INVALID_STATE", message: "x", request_id: "req_test" },
        });
      }
      probeManagement(p, p.management_scope);
      return json(200, p);
    }
    if ((m = /^GET \/model-gateway\/providers\/([^/]+)$/.exec(key))) {
      const p = state.providers.find((x) => x.id === m![1]);
      return p ? json(200, p) : notFound();
    }
    if ((m = /^GET \/model-gateway\/providers\/([^/]+)\/model-sync$/.exec(key))) {
      const p = state.providers.find((x) => x.id === m![1]);
      if (!p) return notFound();
      return json(200, {
        model_sync: p.model_sync,
        auto_disable_missing: p.auto_disable_missing,
        disable_on_empty_list: p.disable_on_empty_list,
        notify_email: p.notify_email,
        truncated: false,
        addable: [],
      });
    }
    // 管理通道（plan §6.1.1）：有效能力与后端上报的读取（记录在 llmRequests 之外的 externalReads 中）。
    if ((m = /^GET \/model-gateway\/providers\/([^/]+)\/capabilities$/.exec(key))) {
      const p = state.providers.find((x) => x.id === m![1]);
      return p ? json(200, capsOf(p)) : notFound();
    }
    if ((m = /^GET \/model-gateway\/providers\/([^/]+)\/reconciliation$/.exec(key))) {
      const p = state.providers.find((x) => x.id === m![1]);
      if (!p) return notFound();
      const today = new Date().toISOString().slice(0, 10);
      const to = url.searchParams.get("to") ?? today;
      const from = url.searchParams.get("from") ?? to;
      const field = reconcileRangeError(from, to);
      if (field) {
        return json(400, {
          error: {
            code: "INVALID_ARGUMENT",
            message: "x",
            details: { field },
            request_id: "req_test",
          },
        });
      }
      state.externalReads.push(`${p.id} reconciliation ${from} ${to}`);
      const supported = capsOf(p).items.some(
        (c) => c.capability === "usage.reconcile" && c.status === "supported",
      );
      if (!supported || p.plugin_key !== "new-api") {
        return json(200, {
          ok: false,
          error_class: "unsupported",
          checked_at: "2026-10-25T08:00:00Z",
          from,
          to,
        });
      }
      return json(200, napiReconciliation(from, to));
    }
    if (
      (m =
        /^GET \/model-gateway\/providers\/([^/]+)\/external-(quota|usage|pricing|routes|accounts)$/.exec(
          key,
        ))
    ) {
      const p = state.providers.find((x) => x.id === m![1]);
      if (!p) return notFound();
      const requestId = url.searchParams.get("request_id");
      state.externalReads.push(`${p.id} ${m[2]}${requestId ? ` ${requestId}` : ""}`);
      const cap = {
        quota: "quota.read",
        usage: "usage.read",
        pricing: "pricing.read",
        routes: "routes.read",
        accounts: "accounts.read",
      }[m[2] as "quota"];
      const supported = capsOf(p).items.some(
        (c) => c.capability === cap && c.status === "supported",
      );
      if (!supported) {
        return json(200, {
          ok: false,
          error_class: "unsupported",
          checked_at: "2026-10-25T08:00:00Z",
        });
      }
      if (p.plugin_key === "new-api") return json(200, napiExternal(m[2]!, p, requestId));
      if (p.plugin_key === "cliproxyapi") {
        return json(200, CPA_EXTERNAL[m[2] as keyof typeof CPA_EXTERNAL]);
      }
      return json(200, EXTERNAL[m[2] as keyof typeof EXTERNAL]);
    }
    if ((m = /^(GET|POST) \/model-gateway\/providers\/([^/]+)\/accounts$/.exec(key))) {
      const pid = m[2]!;
      if (m[1] === "GET") return list(state.accounts[pid] ?? []);
      const b = body();
      const a: Account = {
        id: id("mga"),
        provider_id: pid,
        account_label: String(b.account_label),
        auth_kind: "api_key",
        status: (b.status as Account["status"]) ?? "active",
        credential_last4: last4(b.api_key),
        external_account_ref: "",
        limits: (b.limits as Account["limits"]) ?? {},
        created_at: NOW,
        updated_at: NOW,
      };
      (state.accounts[pid] ??= []).push(a);
      return json(201, a);
    }
    if ((m = /^PATCH \/model-gateway\/providers\/([^/]+)\/accounts\/([^/]+)$/.exec(key))) {
      const a = state.accounts[m[1]!]?.find((x) => x.id === m![2]);
      if (!a) return notFound();
      const b = body();
      if (typeof b.api_key === "string") a.credential_last4 = last4(b.api_key);
      if (typeof b.account_label === "string") a.account_label = b.account_label;
      return json(200, a);
    }
    if ((m = /^(GET|POST) \/model-gateway\/providers\/([^/]+)\/models$/.exec(key))) {
      const pid = m[2]!;
      if (m[1] === "GET") return list(state.models[pid] ?? []);
      const b = body();
      const e = catalogEntry({
        id: id("mce"),
        provider_id: pid,
        backend_model: String(b.backend_model),
        backend_route_ref: String(b.backend_route_ref ?? ""),
        model_slug: String(b.model_slug),
        display_name: String(b.display_name ?? ""),
        protocols: b.protocols as Entry["protocols"],
        enabled: b.enabled !== false,
        ...(b.price ? { price: b.price as Entry["price"] } : {}),
      });
      (state.models[pid] ??= []).push(e);
      return json(201, e);
    }

    // 路由组。
    if (key === "GET /model-route-groups") return list(state.groups);
    if (key === "POST /model-route-groups") {
      const b = body();
      const g: Group = {
        id: id("mrg"),
        name: String(b.name),
        model_slug: String(b.model_slug),
        description: String(b.description ?? ""),
        strategy: "order",
        status: "draft",
        draft_version: 1,
        members: [],
        allowed_project_ids: [],
        created_at: NOW,
        updated_at: NOW,
      };
      state.groups.push(g);
      return json(201, g);
    }
    if ((m = /^POST \/model-route-groups\/([^/:]+):publish$/.exec(key))) {
      const g = state.groups.find((x) => x.id === m![1]);
      if (!g) return notFound();
      const b = body();
      if (b.expected_version !== g.draft_version) {
        return json(409, { error: { code: "CONFLICT", message: "x", request_id: "req_test" } });
      }
      const revs = (state.revisions[g.id] ??= []);
      const plugin = (pid: string) => state.providers.find((p) => p.id === pid)?.plugin_key;
      const r: Revision = {
        id: id("mrr"),
        route_group_id: g.id,
        revision_no: revs.length + 1,
        strategy: g.strategy,
        members: g.members.map((x) => ({ ...x, plugin_key: plugin(x.provider_id) })),
        published_by: "usr_1",
        published_at: NOW,
      };
      revs.unshift(r);
      Object.assign(g, {
        status: "published",
        published_revision_id: r.id,
        published_at: NOW,
        draft_version: g.draft_version + 1,
      });
      return json(200, { route_group: g, revision: r });
    }
    if ((m = /^GET \/model-route-groups\/([^/]+)\/health$/.exec(key))) {
      const g = state.groups.find((x) => x.id === m![1]);
      if (!g) return notFound();
      const rev = state.revisions[g.id]?.find((r) => r.id === g.published_revision_id);
      if (!rev) {
        const emptyHealth: RouteGroupHealth = {
          route_group_id: g.id,
          published: false,
          route_group_status: g.status,
          strategy: g.strategy,
          gateway_reachable: state.gatewayReachable,
          checked_at: new Date().toISOString(),
          members: [],
        };
        return json(200, emptyHealth);
      }
      const members = rev.members.map((mem, idx) => {
        const prov = state.providers.find((p) => p.id === mem.provider_id);
        const accts =
          prov?.provider_kind === "external_connector"
            ? [
                {
                  account_id: "",
                  account_label: prov.name,
                  account_status: "connection" as const,
                  status: state.gatewayReachable ? ("healthy" as const) : ("unknown" as const),
                  inflight: 0,
                  queued: 0,
                  max_concurrency: 0,
                  max_rpm: 0,
                  decayed_tokens: 0,
                  sunk: false,
                  slow_starts: 0,
                },
              ]
            : (state.accounts[mem.provider_id] ?? []).map((a) => {
                const cd = state.gatewayReachable ? state.routeCooldowns[a.id] : undefined;
                return {
                  account_id: a.id,
                  account_label: a.account_label,
                  account_status: a.status,
                  status: !state.gatewayReachable
                    ? ("unknown" as const)
                    : a.status !== "active"
                      ? ("disabled" as const)
                      : cd
                        ? ("cooling" as const)
                        : ("healthy" as const),
                  inflight: 0,
                  queued: 0,
                  max_concurrency: a.limits?.max_concurrency ?? 10,
                  recent_rpm: cd ? 18 : 4,
                  max_rpm: a.limits?.max_rpm ?? 60,
                  decayed_tokens: cd ? 42000 : 12000,
                  sunk: Boolean(cd?.sunk),
                  slow_starts: 0,
                  ttft_ms: state.gatewayReachable ? 380 : undefined,
                  tps: state.gatewayReachable ? 62.5 : undefined,
                  cooldown: cd
                    ? {
                        scope: cd.scope,
                        reason: cd.reason,
                        by: "retry-after" as const,
                        until: new Date(Date.now() + cd.remainingSeconds * 1000).toISOString(),
                        remaining_seconds: cd.remainingSeconds,
                        failures: 2,
                      }
                    : undefined,
                };
              });
        const active = accts.filter(
          (a) => a.account_status === "active" || a.account_status === "connection",
        );
        const cooling = active.filter((a) => a.status === "cooling");
        const memberStatus =
          active.length === 0
            ? ("no_accounts" as const)
            : !state.gatewayReachable
              ? ("unknown" as const)
              : cooling.length === active.length
                ? ("cooling" as const)
                : cooling.length > 0
                  ? ("degraded" as const)
                  : ("healthy" as const);
        return {
          member_index: idx,
          member_id: mem.id,
          provider_id: mem.provider_id,
          provider_name: prov?.name ?? mem.provider_id,
          provider_kind: prov?.provider_kind ?? ("native" as const),
          provider_status: prov?.status ?? ("missing" as const),
          backend_model: mem.backend_model,
          protocol: mem.protocol,
          priority: mem.priority,
          weight: mem.weight,
          enabled: mem.enabled !== false,
          status: memberStatus,
          ttft_ms: state.gatewayReachable && active.length > 0 ? 380 : undefined,
          tps: state.gatewayReachable && active.length > 0 ? 62.5 : undefined,
          accounts: accts,
        };
      });
      const health: RouteGroupHealth = {
        route_group_id: g.id,
        published: true,
        route_group_status: g.status,
        revision_id: rev.id,
        revision_no: rev.revision_no,
        strategy: rev.strategy,
        gateway_reachable: state.gatewayReachable,
        gateway_instance_id: state.gatewayReachable ? state.gatewayInstanceId : undefined,
        checked_at: new Date().toISOString(),
        members,
      };
      return json(200, health);
    }
    if ((m = /^POST \/model-route-groups\/([^/:]+):reset-cooldown$/.exec(key))) {
      const badArg = (field: string, message = `invalid ${field}`) =>
        json(400, {
          error: {
            code: "INVALID_ARGUMENT",
            message,
            details: { field },
            request_id: "req_test",
          },
        });
      const allowedResetFields = new Set([
        "expected_revision_id",
        "expected_gateway_instance_id",
        "member_id",
        "provider_id",
        "account_id",
        "backend_model",
        "protocol",
        "reset_drain",
        "drain_only",
      ]);
      const rawPost = req.postData() ?? "";
      if (rawPost.length > 0 && rawPost.trim().length === 0) {
        return json(400, {
          error: {
            code: "INVALID_ARGUMENT",
            message: "request body must be a JSON object",
            request_id: "req_test",
          },
        });
      }
      const rawText = rawPost.trim();
      let b: Record<string, unknown> = {};
      if (rawText.length > 0) {
        let parsed: unknown;
        try {
          parsed = JSON.parse(rawText);
        } catch {
          return json(400, {
            error: {
              code: "INVALID_ARGUMENT",
              message: "invalid request body",
              request_id: "req_test",
            },
          });
        }
        if (parsed === null || typeof parsed !== "object" || Array.isArray(parsed)) {
          return json(400, {
            error: {
              code: "INVALID_ARGUMENT",
              message: "request body must be a JSON object",
              request_id: "req_test",
            },
          });
        }
        const dupKey = findDuplicateTopLevelJSONKey(rawText);
        if (dupKey !== null) {
          return badArg(dupKey, `duplicate field: ${dupKey}`);
        }
        b = parsed as Record<string, unknown>;
        for (const [k, v] of Object.entries(b)) {
          if (!allowedResetFields.has(k)) {
            return badArg(k, `unknown field: ${k}`);
          }
          if (v === null) {
            return badArg(k, `${k} must not be null`);
          }
        }
      }
      const optFilter = (
        field: string,
        maxLen: number,
      ): { present: boolean; value: string } | "invalid" => {
        if (!(field in b) || b[field] === undefined) return { present: false, value: "" };
        if (typeof b[field] !== "string") return "invalid";
        if ([...b[field]].length > maxLen) return "invalid";
        if (!b[field].trim()) return "invalid";
        return { present: true, value: b[field].trim() };
      };
      const optBool = (field: string): boolean | "invalid" => {
        if (!(field in b) || b[field] === undefined) return false;
        if (typeof b[field] !== "boolean") return "invalid";
        return b[field];
      };
      const expectedRev = optFilter("expected_revision_id", 64);
      const expectedGw = optFilter("expected_gateway_instance_id", 64);
      const memberF = optFilter("member_id", 64);
      const acctF = optFilter("account_id", 64);
      const provF = optFilter("provider_id", 64);
      const modelF = optFilter("backend_model", 256);
      const protoF = optFilter("protocol", 32);
      if (expectedRev === "invalid") return badArg("expected_revision_id");
      if (expectedGw === "invalid") return badArg("expected_gateway_instance_id");
      if (memberF === "invalid") return badArg("member_id");
      if (acctF === "invalid") return badArg("account_id");
      if (provF === "invalid") return badArg("provider_id");
      if (modelF === "invalid") return badArg("backend_model");
      if (protoF === "invalid") return badArg("protocol");
      if (protoF.present && !["chat", "responses", "anthropic"].includes(protoF.value)) {
        return badArg("protocol");
      }
      const drainOnly = optBool("drain_only");
      if (drainOnly === "invalid") return badArg("drain_only");
      const resetDrain = optBool("reset_drain");
      if (resetDrain === "invalid") return badArg("reset_drain");
      const hasFilter =
        memberF.present || acctF.present || provF.present || modelF.present || protoF.present;
      if (drainOnly && hasFilter) {
        return badArg("drain_only");
      }
      if (!drainOnly && acctF.present && !provF.present && !memberF.present) {
        return badArg("provider_id");
      }

      const g = state.groups.find((x) => x.id === m![1]);
      if (!g) return notFound();
      const rev = state.revisions[g.id]?.find((r) => r.id === g.published_revision_id);
      if (!rev) {
        return json(409, {
          error: { code: "INVALID_STATE", message: "unpublished", request_id: "req_test" },
        });
      }
      if (expectedRev.present && expectedRev.value !== rev.id) {
        return json(409, {
          error: {
            code: "CONFLICT",
            message: "published revision changed",
            details: { expected_revision_id: expectedRev.value, current_revision_id: rev.id },
            request_id: "req_test",
          },
        });
      }
      const memberFilter = memberF.value;
      const acctFilter = acctF.value;
      const provFilter = provF.value;
      const modelFilter = modelF.value;
      const protoFilter = protoF.value;
      let matchedTargets = 0;
      const matchedAccountIds = new Set<string>();
      if (!drainOnly) {
        for (const mem of rev.members) {
          if (memberFilter && mem.id !== memberFilter) continue;
          if (provFilter && mem.provider_id !== provFilter) continue;
          if (modelFilter && mem.backend_model !== modelFilter) continue;
          const prov = state.providers.find((p) => p.id === mem.provider_id);
          if (!prov) continue;
          const isBackendExt =
            prov.provider_kind === "external_connector" && prov.conversion === "backend";
          if (protoFilter && !isBackendExt && mem.protocol !== protoFilter) continue;
          if (prov.provider_kind === "external_connector") {
            if (acctFilter) continue;
            matchedTargets += 1;
            continue;
          }
          for (const a of state.accounts[mem.provider_id] ?? []) {
            if (acctFilter && a.id !== acctFilter) continue;
            matchedTargets += 1;
            matchedAccountIds.add(a.id);
          }
        }
        if (hasFilter && matchedTargets === 0) {
          return notFound();
        }
      }
      if (!state.gatewayReachable) {
        return json(503, {
          error: { code: "UNAVAILABLE", message: "offline", request_id: "req_test" },
        });
      }
      if (expectedGw.present && expectedGw.value !== state.gatewayInstanceId) {
        return json(409, {
          error: {
            code: "CONFLICT",
            message: "gateway replica changed",
            request_id: "req_test",
          },
        });
      }
      let cleared = 0;
      let clearedSunk = 0;
      for (const accountId of matchedAccountIds) {
        const cd = state.routeCooldowns[accountId];
        if (cd) {
          cleared += 1;
          if (cd.sunk) clearedSunk += 1;
          delete state.routeCooldowns[accountId];
        }
      }
      let drainReset = false;
      if (resetDrain || drainOnly) {
        if (state.routeDrainCursors[rev.id]) {
          delete state.routeDrainCursors[rev.id];
          drainReset = true;
        }
      }
      return json(200, {
        route_group_id: g.id,
        revision_id: rev.id,
        cleared_cooldowns: cleared,
        cleared_sunk: clearedSunk,
        cleared_slow_starts: 0,
        drain_reset: drainReset,
        reset_at: new Date().toISOString(),
      });
    }
    if ((m = /^GET \/model-route-groups\/([^/]+)\/revisions$/.exec(key))) {
      return list(state.revisions[m[1]!] ?? []);
    }
    if ((m = /^GET \/model-route-groups\/([^/]+)\/revisions\/([^/]+)$/.exec(key))) {
      const r = state.revisions[m[1]!]?.find((x) => x.id === m![2]);
      return r ? json(200, r) : notFound();
    }
    if ((m = /^(GET|PATCH) \/model-route-groups\/([^/:]+)$/.exec(key))) {
      const g = state.groups.find((x) => x.id === m![2]);
      if (!g) return notFound();
      if (m[1] === "PATCH") {
        const b = body();
        if (b.expected_version !== g.draft_version) {
          return json(409, { error: { code: "CONFLICT", message: "x", request_id: "req_test" } });
        }
        if (Array.isArray(b.members)) {
          g.members = (b.members as Member[]).map((x, i) => ({
            ...x,
            backend_route_ref: x.backend_route_ref ?? "",
            priority: i,
            weight: x.weight ?? 1,
          }));
        }
        if (b.strategy) g.strategy = b.strategy as Group["strategy"];
        g.draft_version += 1;
      }
      return json(200, g);
    }
    return notFound();
  });
  return state;
}

/** 扫描合法 JSON 对象顶层键，检测重复键（与后端 strictJSONObject 保持一致）。 */
function findDuplicateTopLevelJSONKey(raw: string): string | null {
  const seen = new Set<string>();
  let i = 0;
  const n = raw.length;
  const skipWS = () => {
    while (i < n && (raw[i] === " " || raw[i] === "\t" || raw[i] === "\n" || raw[i] === "\r")) {
      i += 1;
    }
  };
  const readString = (): string => {
    const start = i;
    i += 1; // skip opening quote
    while (i < n) {
      const ch = raw[i];
      if (ch === "\\") {
        i += 2;
        continue;
      }
      if (ch === '"') {
        i += 1;
        return JSON.parse(raw.slice(start, i)) as string;
      }
      i += 1;
    }
    return "";
  };
  const skipValue = () => {
    skipWS();
    if (i >= n) return;
    const ch = raw[i];
    if (ch === '"') {
      readString();
      return;
    }
    if (ch === "{" || ch === "[") {
      let depth = 0;
      while (i < n) {
        const c = raw[i];
        if (c === '"') {
          readString();
          continue;
        }
        if (c === "{" || c === "[") depth += 1;
        else if (c === "}" || c === "]") {
          depth -= 1;
          i += 1;
          if (depth === 0) return;
          continue;
        }
        i += 1;
      }
      return;
    }
    while (i < n && raw[i] !== "," && raw[i] !== "}" && raw[i] !== "]") {
      i += 1;
    }
  };

  skipWS();
  if (raw[i] !== "{") return null;
  i += 1;
  while (i < n) {
    skipWS();
    if (raw[i] === "}") return null;
    if (raw[i] !== '"') return null;
    const key = readString();
    if (seen.has(key)) return key;
    seen.add(key);
    skipWS();
    if (raw[i] !== ":") return null;
    i += 1;
    skipValue();
    skipWS();
    if (raw[i] === ",") {
      i += 1;
      continue;
    }
    if (raw[i] === "}") return null;
  }
  return null;
}
